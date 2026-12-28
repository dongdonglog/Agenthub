// Package skillmgr 提供经平台上下文授权的共享技能库读写能力。
//
// @remarks 模型只能提交文件变更请求；权限、路径白名单、frontmatter 校验、
// 备份、原子替换与审计都在本进程内完成。会话工作区的 .agenthub-agent/skills
// 只是每轮从共享技能库复制的临时副本，修改它不会持久化。
package skillmgr

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	maxFileBytes    = 512 << 10
	maxTotalBytes   = 2 << 20
	maxFilesPerSave = 100
	backupKeep      = 30
)

var skillNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

var allowedExt = map[string]bool{
	".md": true, ".py": true, ".sh": true, ".json": true, ".yaml": true, ".yml": true,
	".txt": true, ".toml": true, ".js": true, ".ts": true, ".cjs": true, ".mjs": true,
	".cfg": true, ".ini": true, ".csv": true, ".xml": true, ".html": true, ".css": true,
	".sql": true, ".svg": true, ".groovy": true, ".jsonnet": true,
}

// Config 是共享技能库读写所需配置。
type Config struct {
	// Root 是共享技能库目录（/data/pi/agent/skills）。
	Root string
	// BackupDir 是备份与本地审计目录。
	BackupDir string
	// UpdateChats 允许发起技能更新的群/会话白名单。
	UpdateChats []string
	// UpdateUsers 允许发起技能更新的发送者 open_id 白名单。
	UpdateUsers []string
	// CommandMessageIDs 是本次运行携带的消息 ID；非空时命令消息必须属于其中。
	CommandMessageIDs []string
}

// MessageLookup 按通道原始消息 ID 取可信上下文。
type MessageLookup func(ctx context.Context, externalID string) (chatID, sender, text string, ok bool, err error)

// Auditor 写入审计记录。
type Auditor func(ctx context.Context, actor, action, target, detail string) error

// Service 是技能库读写服务。
type Service struct {
	cfg    Config
	lookup MessageLookup
	audit  Auditor
	log    *slog.Logger
	mu     sync.Mutex
	now    func() time.Time
}

// NewService 构造技能库服务。
func NewService(cfg Config, lookup MessageLookup, audit Auditor, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	if cfg.BackupDir == "" {
		cfg.BackupDir = filepath.Join(filepath.Dir(cfg.Root), "..", "skill-backups")
	}
	return &Service{cfg: cfg, lookup: lookup, audit: audit, log: log, now: time.Now}
}

// SaveRequest 是一次技能保存请求。
type SaveRequest struct {
	CommandMessageID string            `json:"command_message_id"`
	Name             string            `json:"name"`
	Reason           string            `json:"reason"`
	Files            map[string]string `json:"files"`
	Remove           []string          `json:"remove"`
}

// SaveResult 是保存结果。Added/Changed/Removed 相对保存前的共享技能库计算。
type SaveResult struct {
	Name        string   `json:"name"`
	Added       []string `json:"added,omitempty"`
	Changed     []string `json:"changed,omitempty"`
	Removed     []string `json:"removed,omitempty"`
	Unchanged   []string `json:"unchanged,omitempty"`
	Backup      string   `json:"backup,omitempty"`
	SKILLSHA256 string   `json:"skill_sha256"`
	Note        string   `json:"note"`
}

// Summary 是技能列表条目。
type Summary struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Files       int    `json:"files"`
}

// Save 校验并保存一个技能。
func (s *Service) Save(ctx context.Context, req SaveRequest) (SaveResult, error) {
	chat, sender, err := s.authorize(ctx, req.CommandMessageID)
	if err != nil {
		return SaveResult{}, err
	}
	name := strings.TrimSpace(req.Name)
	if err := validateName(name); err != nil {
		return SaveResult{}, err
	}
	if len(req.Files) == 0 && len(req.Remove) == 0 {
		return SaveResult{}, errors.New("files 与 remove 不能同时为空")
	}
	if len(req.Files) > maxFilesPerSave {
		return SaveResult{}, fmt.Errorf("单次最多提交 %d 个文件", maxFilesPerSave)
	}
	total := 0
	clean := make(map[string]string, len(req.Files))
	for rel, content := range req.Files {
		if err := validatePath(rel); err != nil {
			return SaveResult{}, err
		}
		if strings.ContainsRune(content, 0) {
			return SaveResult{}, fmt.Errorf("%s 含 NUL 字节，拒绝写入", rel)
		}
		if len(content) > maxFileBytes {
			return SaveResult{}, fmt.Errorf("%s 超过单文件大小上限", rel)
		}
		total += len(content)
		clean[rel] = content
	}
	if total > maxTotalBytes {
		return SaveResult{}, errors.New("本次提交内容超过总大小上限")
	}
	removeSet := make(map[string]struct{}, len(req.Remove))
	for _, rel := range req.Remove {
		if err := validatePath(rel); err != nil {
			return SaveResult{}, err
		}
		removeSet[rel] = struct{}{}
	}
	if _, removing := removeSet["SKILL.md"]; removing {
		if _, providing := clean["SKILL.md"]; !providing {
			return SaveResult{}, errors.New("不能删除 SKILL.md")
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := lockFile(filepath.Join(filepath.Dir(s.cfg.Root), ".skills-update.lock"))
	if err != nil {
		return SaveResult{}, err
	}
	defer unlock()

	if err := os.MkdirAll(s.cfg.Root, 0o755); err != nil {
		return SaveResult{}, err
	}
	existing := filepath.Join(s.cfg.Root, name)
	oldFiles := map[string]string{}
	exists := false
	if info, err := os.Lstat(existing); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return SaveResult{}, errors.New("目标不是普通目录，拒绝修改")
		}
		exists = true
		if oldFiles, err = snapshotDir(existing); err != nil {
			return SaveResult{}, err
		}
	} else if !os.IsNotExist(err) {
		return SaveResult{}, err
	}

	tmpRoot, err := os.MkdirTemp(filepath.Dir(s.cfg.Root), ".skill-tmp-")
	if err != nil {
		return SaveResult{}, err
	}
	defer func() { _ = os.RemoveAll(tmpRoot) }()
	tmpSkill := filepath.Join(tmpRoot, name)
	if err := os.MkdirAll(tmpSkill, 0o755); err != nil {
		return SaveResult{}, err
	}
	if exists {
		if err := copyTreeSafe(existing, tmpSkill); err != nil {
			return SaveResult{}, err
		}
	}
	for rel := range removeSet {
		if err := os.Remove(filepath.Join(tmpSkill, filepath.FromSlash(rel))); err != nil && !os.IsNotExist(err) {
			return SaveResult{}, err
		}
	}
	rels := make([]string, 0, len(clean))
	for rel := range clean {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		target := filepath.Join(tmpSkill, filepath.FromSlash(rel))
		mode := os.FileMode(0o644)
		if st, err := os.Lstat(target); err == nil {
			if !st.Mode().IsRegular() {
				return SaveResult{}, fmt.Errorf("%s 不是普通文件，拒绝覆盖", rel)
			}
			mode = st.Mode().Perm()
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return SaveResult{}, err
		}
		if err := os.WriteFile(target, []byte(clean[rel]), mode); err != nil {
			return SaveResult{}, err
		}
	}
	skillMD, err := os.ReadFile(filepath.Join(tmpSkill, "SKILL.md"))
	if err != nil {
		return SaveResult{}, errors.New("技能缺少 SKILL.md，拒绝保存")
	}
	if _, err := validateFrontmatter(name, string(skillMD)); err != nil {
		return SaveResult{}, err
	}
	newFiles, err := snapshotDir(tmpSkill)
	if err != nil {
		return SaveResult{}, err
	}
	if len(newFiles) > 300 {
		return SaveResult{}, errors.New("技能文件数超过上限")
	}

	res := SaveResult{Name: name}
	for rel, sum := range newFiles {
		oldSum, ok := oldFiles[rel]
		switch {
		case !ok:
			res.Added = append(res.Added, rel)
		case oldSum != sum:
			res.Changed = append(res.Changed, rel)
		default:
			res.Unchanged = append(res.Unchanged, rel)
		}
	}
	for rel := range oldFiles {
		if _, ok := newFiles[rel]; !ok {
			res.Removed = append(res.Removed, rel)
		}
	}
	sort.Strings(res.Added)
	sort.Strings(res.Changed)
	sort.Strings(res.Removed)
	sort.Strings(res.Unchanged)
	res.SKILLSHA256 = newFiles["SKILL.md"]

	if exists {
		backup, err := s.backup(existing, name)
		if err != nil {
			return SaveResult{}, err
		}
		res.Backup = backup
	}
	if exists {
		oldPath := filepath.Join(filepath.Dir(s.cfg.Root), ".skill-old-"+randHex(6))
		if err := os.Rename(existing, oldPath); err != nil {
			return SaveResult{}, err
		}
		if err := os.Rename(tmpSkill, existing); err != nil {
			_ = os.Rename(oldPath, existing)
			return SaveResult{}, err
		}
		_ = os.RemoveAll(oldPath)
	} else {
		if err := os.Rename(tmpSkill, existing); err != nil {
			return SaveResult{}, err
		}
	}

	s.recordAudit(ctx, chat, sender, req, res)
	res.Note = "已写入共享技能库，下一轮运行起生效；当前会话的技能副本不会更新，不要声称已立即生效。修改记录见 .agenthub-agent/skills 外的备份与审计。"
	return res, nil
}

// Read 读取共享技能库中的文件。
func (s *Service) Read(_ context.Context, name, rel string) (string, error) {
	name = strings.TrimSpace(name)
	if err := validateName(name); err != nil {
		return "", err
	}
	if rel == "" {
		rel = "SKILL.md"
	}
	if err := validatePath(rel); err != nil {
		return "", err
	}
	target := filepath.Join(s.cfg.Root, name, filepath.FromSlash(rel))
	info, err := os.Lstat(target)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("目标不是普通文件")
	}
	if info.Size() > 2<<20 {
		return "", errors.New("文件过大，拒绝读取")
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// List 列出共享技能库中的技能。
func (s *Service) List(_ context.Context) ([]Summary, error) {
	entries, err := os.ReadDir(s.cfg.Root)
	if err != nil {
		return nil, err
	}
	var out []Summary
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		dir := filepath.Join(s.cfg.Root, name)
		raw, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
		if err != nil {
			continue
		}
		desc, _ := frontmatter(string(raw))
		files, _ := snapshotDir(dir)
		out = append(out, Summary{Name: name, Description: desc, Files: len(files)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *Service) authorize(ctx context.Context, commandID string) (chat, sender string, err error) {
	commandID = strings.TrimSpace(commandID)
	if commandID == "" {
		return "", "", errors.New("缺少 command_message_id")
	}
	if len(s.cfg.CommandMessageIDs) > 0 && !contains(s.cfg.CommandMessageIDs, commandID) {
		return "", "", errors.New("命令消息不属于本次会话")
	}
	if s.lookup == nil {
		return "", "", errors.New("无法核对消息上下文")
	}
	chat, sender, text, ok, err := s.lookup(ctx, commandID)
	if err != nil {
		return "", "", err
	}
	if !ok {
		return "", "", errors.New("找不到命令消息，拒绝更新")
	}
	if !contains(s.cfg.UpdateChats, chat) {
		return "", "", errors.New("当前会话不在技能更新白名单")
	}
	if !contains(s.cfg.UpdateUsers, sender) {
		return "", "", errors.New("发送者没有更新技能的权限")
	}
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "skill") && !strings.Contains(text, "技能") {
		return "", "", errors.New("命令消息未明确要求更新技能")
	}
	return chat, sender, nil
}

func (s *Service) recordAudit(ctx context.Context, chat, sender string, req SaveRequest, res SaveResult) {
	entry := map[string]any{
		"time":               s.now().Format(time.RFC3339),
		"chat_id":            chat,
		"sender_open_id":     sender,
		"command_message_id": req.CommandMessageID,
		"name":               res.Name,
		"added":              res.Added,
		"changed":            res.Changed,
		"removed":            res.Removed,
		"backup":             res.Backup,
		"reason":             req.Reason,
	}
	if err := os.MkdirAll(s.cfg.BackupDir, 0o755); err == nil {
		if raw, err := json.Marshal(entry); err == nil {
			if f, err := os.OpenFile(filepath.Join(s.cfg.BackupDir, "audit.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
				_, _ = f.Write(append(raw, '\n'))
				_ = f.Close()
			}
		}
	}
	if s.audit != nil {
		detail := fmt.Sprintf("chat=%s sender=%s command=%s added=%d changed=%d removed=%d backup=%s",
			chat, sender, req.CommandMessageID, len(res.Added), len(res.Changed), len(res.Removed), res.Backup)
		if err := s.audit(ctx, "feishu:"+sender, "skill.save", res.Name, detail); err != nil {
			s.log.Warn("skill audit failed", "error", err)
		}
	}
	s.log.Info("skill saved", "skill", res.Name, "chat", chat, "sender", sender,
		"added", len(res.Added), "changed", len(res.Changed), "removed", len(res.Removed))
}

func (s *Service) backup(dir, name string) (string, error) {
	if err := os.MkdirAll(s.cfg.BackupDir, 0o755); err != nil {
		return "", err
	}
	target := filepath.Join(s.cfg.BackupDir, fmt.Sprintf("%s-%s-%s.tgz", name, s.now().Format("20060102-150405"), randHex(3)))
	f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = rel
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if _, err := tw.Write(data); err != nil {
				return err
			}
		}
		return nil
	})
	if cerr := tw.Close(); err == nil {
		err = cerr
	}
	if cerr := gz.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(target)
		return "", err
	}
	pruneBackups(s.cfg.BackupDir, name, backupKeep)
	return target, nil
}

func pruneBackups(dir, name string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.HasPrefix(e.Name(), name+"-") && strings.HasSuffix(e.Name(), ".tgz") {
			names = append(names, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	for i := keep; i < len(names); i++ {
		_ = os.Remove(filepath.Join(dir, names[i]))
	}
}

func lockFile(p string) (func(), error) {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func validateName(name string) error {
	if !skillNameRE.MatchString(name) || name == ".system" || strings.Contains(name, "..") {
		return errors.New("技能名不合法：只允许小写字母、数字、点、下划线和短横线，且不能以点开头")
	}
	return nil
}

func validatePath(rel string) error {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") || strings.ContainsRune(rel, 0) {
		return fmt.Errorf("路径不合法: %q", rel)
	}
	if path.Clean(rel) != rel {
		return fmt.Errorf("路径必须规范化: %q", rel)
	}
	for _, part := range strings.Split(rel, "/") {
		if part == "" || part == "." || part == ".." || strings.HasPrefix(part, ".") {
			return fmt.Errorf("路径不允许隐藏或越界: %q", rel)
		}
	}
	ext := strings.ToLower(path.Ext(rel))
	if !allowedExt[ext] {
		return fmt.Errorf("不支持的文件类型: %q", rel)
	}
	return nil
}

func validateFrontmatter(expected, content string) (string, error) {
	if !strings.HasPrefix(content, "---") {
		return "", errors.New("SKILL.md 缺少 YAML frontmatter")
	}
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return "", errors.New("SKILL.md 缺少 YAML frontmatter")
	}
	rest := normalized[4:]
	idx := strings.Index(rest, "\n---")
	if idx < 0 {
		return "", errors.New("SKILL.md frontmatter 未闭合")
	}
	var fm struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	if err := yaml.Unmarshal([]byte(rest[:idx]), &fm); err != nil {
		return "", fmt.Errorf("frontmatter 解析失败: %v", err)
	}
	if fm.Name != expected {
		return "", fmt.Errorf("frontmatter 的 name=%q 与技能目录名 %q 不一致", fm.Name, expected)
	}
	if strings.TrimSpace(fm.Description) == "" {
		return "", errors.New("frontmatter 的 description 不能为空")
	}
	return strings.TrimSpace(fm.Description), nil
}

func frontmatter(content string) (string, bool) {
	_, err := validateFrontmatter("", content)
	if err != nil {
		// name 不匹配时仍尽量取出 description 用于列表展示
		normalized := strings.ReplaceAll(content, "\r\n", "\n")
		if !strings.HasPrefix(normalized, "---\n") {
			return "", false
		}
		rest := normalized[4:]
		idx := strings.Index(rest, "\n---")
		if idx < 0 {
			return "", false
		}
		var fm struct {
			Description string `yaml:"description"`
		}
		if yaml.Unmarshal([]byte(rest[:idx]), &fm) != nil {
			return "", false
		}
		return strings.TrimSpace(fm.Description), true
	}
	var fm struct {
		Description string `yaml:"description"`
	}
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	rest := normalized[4:]
	idx := strings.Index(rest, "\n---")
	_ = yaml.Unmarshal([]byte(rest[:idx]), &fm)
	return strings.TrimSpace(fm.Description), true
}

func snapshotDir(dir string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("技能目录含符号链接，拒绝修改: %s", p)
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = shaHex(data)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func copyTreeSafe(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("技能目录含符号链接，拒绝修改: %s", p)
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("技能目录含特殊文件，拒绝修改: %s", p)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
}

func shaHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func randHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	}
	return hex.EncodeToString(buf)
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
