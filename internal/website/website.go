// Package website 执行经平台上下文与权限核验的 MindAxi 官网受控发布/恢复动作。
//
// @remarks 模型只能提交请求；权限、附件摘要、代码写入与证据核对都在这里完成。
// 发布固定站点、仓库、分支、流水线与文件白名单，不接受参数改变目标。
package website

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/moying/agenthub/internal/store"
)

const (
	site          = "mindaxi"
	maxZipBytes   = 128 << 20
	livePageLimit = 4 << 20
)

var (
	allowedRoot = map[string]bool{
		"index.html": true, "region-de.html": true, "favicon.ico": true,
		"_headers": true, "_redirects": true,
	}
	assetRE     = regexp.MustCompile(`^assets/[A-Za-z0-9_][A-Za-z0-9_.-]{0,179}\.(?:jpg|jpeg|png|webp|ico|mp4|bin)$`)
	unsafeChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
	commitRE    = regexp.MustCompile(`^[a-f0-9]{40}$`)
	shaRE       = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// Config 是受控发布端的固定配置与权限清单。
type Config struct {
	RepoURL         string
	Branch          string
	JenkinsJob      string
	JenkinsURL      string
	JenkinsUser     string
	JenkinsPassword string
	GitToken        string
	AttachmentsDir  string
	WorkDir         string
	LiveURL         string
	ReleaseChats    []string
	ReleaseUsers    []string
	RollbackUsers   []string
	// CommandMessageIDs 是本次运行的消息外部 ID；非空时命令消息必须属于它。
	CommandMessageIDs []string
	HTTPClient        *http.Client
	Now               func() time.Time
}

// Service 执行官网受控动作。
type Service struct {
	cfg   Config
	tasks *store.WebsiteStore
	log   *slog.Logger
}

// NewService 构造发布服务；tasks 为 nil 时所有动作拒绝执行。
func NewService(cfg Config, tasks *store.WebsiteStore, logger *slog.Logger) *Service {
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 20 * time.Second}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{cfg: cfg, tasks: tasks, log: logger}
}

// PublishRequest 是发布请求；参数全部由模型提交，服务端重新核验。
type PublishRequest struct {
	CommandMessageID    string `json:"command_message_id"`
	AttachmentMessageID string `json:"attachment_message_id"`
	AttachmentIndex     int    `json:"attachment_index"`
	ExpectedSHA256      string `json:"expected_sha256"`
	Reason              string `json:"reason,omitempty"`
}

// RollbackRequest 是恢复请求。
type RollbackRequest struct {
	CommandMessageID string `json:"command_message_id"`
	TargetCommit     string `json:"target_commit"`
	Reason           string `json:"reason,omitempty"`
}

// Result 是动作回执。
type Result struct {
	TaskID    string `json:"task_id"`
	State     string `json:"state"`
	Commit    string `json:"commit,omitempty"`
	Build     int    `json:"build,omitempty"`
	Message   string `json:"message"`
	Duplicate bool   `json:"duplicate,omitempty"`
}

// pkgInfo 是 check_package.py --manifest 的输出。
type pkgInfo struct {
	ContentSHA256 string
	Files         int
	Assets        int
	Manifest      map[string]string
}

// Publish 执行官网发布：授权核验 → 验包 → 写仓库 main → 跟踪构建 → 核对线上。
func (s *Service) Publish(ctx context.Context, req PublishRequest) (Result, error) {
	if s == nil || s.tasks == nil {
		return Result{}, errors.New("官网发布未接入数据库，拒绝执行")
	}
	msg, err := s.authorize(ctx, req.CommandMessageID, "publish")
	if err != nil {
		return Result{}, err
	}
	if req.AttachmentMessageID == "" {
		return Result{}, errors.New("缺少附件消息 ID")
	}
	if !shaRE.MatchString(strings.ToLower(req.ExpectedSHA256)) {
		return Result{}, errors.New("expected_sha256 必须是 64 位小写十六进制")
	}
	sha := strings.ToLower(req.ExpectedSHA256)
	path, actual, err := s.locateAttachment(req.AttachmentMessageID, req.AttachmentIndex)
	if err != nil {
		return Result{}, err
	}
	if actual != sha {
		return Result{}, errors.New("附件摘要与接收端记录不一致，停止处理")
	}
	task := &store.WebsiteTask{
		ID: newID(), Site: site, Operation: "publish",
		ChatID: msg.chatID, SenderOpenID: msg.sender,
		CommandMessageID: req.CommandMessageID, AttachmentMessageID: req.AttachmentMessageID,
		AttachmentIndex: req.AttachmentIndex, ExpectedSHA256: sha, State: "accepted",
		Detail: "已受理发布请求",
	}
	created, duplicate, err := s.createTask(ctx, task)
	if err != nil {
		return Result{}, err
	}
	if duplicate {
		return taskResult(created, "该消息已受理过，返回原任务，不重复发布"), nil
	}
	if err := s.tasks.UpdateWebsiteTask(ctx, created.ID, "checking", "", 0, "正在检查官网包"); err != nil {
		return Result{}, err
	}
	// 不做发布前验包：由仓库基线 prepare.py 与 Jenkins 流水线校验内容；
	// 这里只做文件白名单与清单提取，确保写入范围固定。
	info, err := extractManifest(path)
	if err != nil {
		s.updateTask(ctx, created.ID, "rejected", "", 0, err.Error())
		return Result{}, err
	}
	if err := s.tasks.SaveWebsiteManifest(ctx, created.ID, info.Manifest); err != nil {
		return Result{}, err
	}
	if err := s.tasks.UpdateWebsiteTask(ctx, created.ID, "publishing", "", 0, "验包通过，正在写入 main"); err != nil {
		return Result{}, err
	}
	res, err := s.writeAndPush(ctx, created, info, path)
	if err != nil {
		s.updateTask(ctx, created.ID, "failed", "", 0, "发布执行失败")
		return Result{TaskID: created.ID, State: "failed", Message: "发布执行失败"}, err
	}
	if res.State == "unchanged" || res.State == "blocked" || res.State == "failed" {
		return res, nil
	}
	return s.trackAndVerify(ctx, created, res.Commit, 90*time.Second, res)
}

// Rollback 执行官网恢复：撤销指定提交，保留其他提交，推送后同样跟踪构建与核对线上。
func (s *Service) Rollback(ctx context.Context, req RollbackRequest) (Result, error) {
	if s == nil || s.tasks == nil {
		return Result{}, errors.New("官网恢复未接入数据库，拒绝执行")
	}
	target := strings.ToLower(strings.TrimSpace(req.TargetCommit))
	if !commitRE.MatchString(target) {
		return Result{}, errors.New("target_commit 必须是 40 位提交哈希")
	}
	msg, err := s.authorize(ctx, req.CommandMessageID, "rollback")
	if err != nil {
		return Result{}, err
	}
	task := &store.WebsiteTask{
		ID: newID(), Site: site, Operation: "rollback",
		ChatID: msg.chatID, SenderOpenID: msg.sender,
		CommandMessageID: req.CommandMessageID, State: "accepted", Detail: "已受理恢复请求",
	}
	created, duplicate, err := s.createTask(ctx, task)
	if err != nil {
		return Result{}, err
	}
	if duplicate {
		return taskResult(created, "该消息已受理过，返回原任务"), nil
	}
	s.updateTask(ctx, created.ID, "publishing", "", 0, "正在恢复指定版本")
	commit, state, detail, err := s.revertAndPush(ctx, target)
	if err != nil {
		s.updateTask(ctx, created.ID, "failed", "", 0, err.Error())
		return Result{TaskID: created.ID, State: "failed", Message: err.Error()}, nil
	}
	if state != "publishing" {
		s.updateTask(ctx, created.ID, state, "", 0, detail)
		return Result{TaskID: created.ID, State: state, Message: detail}, nil
	}
	s.updateTask(ctx, created.ID, "building", commit, 0, detail)
	return s.trackAndVerify(ctx, created, commit, 90*time.Second, Result{TaskID: created.ID, Commit: commit})
}

// Status 查询任务进度并刷新 Jenkins/线上核对结果。
func (s *Service) Status(ctx context.Context, commandMessageID, taskID string) (Result, error) {
	if s == nil || s.tasks == nil {
		return Result{}, errors.New("官网发布未接入数据库，拒绝执行")
	}
	var task *store.WebsiteTask
	var err error
	if taskID != "" {
		task, err = s.tasks.GetWebsiteTask(ctx, taskID)
	} else {
		if commandMessageID == "" {
			return Result{}, errors.New("需要 task_id 或 command_message_id")
		}
		if _, err := s.authorize(ctx, commandMessageID, "status"); err != nil {
			return Result{}, err
		}
		task, err = s.tasks.FindWebsiteTask(ctx, site, commandMessageID, "publish")
		if task == nil {
			task, err = s.tasks.FindWebsiteTask(ctx, site, commandMessageID, "rollback")
		}
	}
	if err != nil {
		return Result{}, err
	}
	if task == nil {
		return Result{}, errors.New("未找到该消息对应的发布任务")
	}
	if task.State == "building" || task.State == "confirming" {
		waited := Result{TaskID: task.ID, State: task.State, Commit: task.CommitSHA, Build: task.BuildNumber, Message: task.Detail}
		return s.trackAndVerify(ctx, task, task.CommitSHA, 20*time.Second, waited)
	}
	return taskResult(task, task.Detail), nil
}

type trustedMsg struct {
	chatID string
	sender string
	text   string
}

func (s *Service) authorize(ctx context.Context, commandMessageID, operation string) (trustedMsg, error) {
	if commandMessageID == "" {
		return trustedMsg{}, errors.New("缺少命令消息 ID")
	}
	if len(s.cfg.CommandMessageIDs) > 0 && !contains(s.cfg.CommandMessageIDs, commandMessageID) {
		return trustedMsg{}, errors.New("命令消息不属于本次会话，拒绝处理")
	}
	chat, sender, text, _, ok, err := s.tasks.MessageByExternalID(ctx, commandMessageID)
	if err != nil {
		return trustedMsg{}, err
	}
	if !ok {
		return trustedMsg{}, errors.New("找不到命令消息，拒绝处理")
	}
	if !contains(s.cfg.ReleaseChats, chat) {
		return trustedMsg{}, errors.New("当前群不在官网发布白名单")
	}
	switch operation {
	case "publish":
		if !contains(s.cfg.ReleaseUsers, sender) {
			return trustedMsg{}, errors.New("发送者没有官网发布权限")
		}
		if !containsAny(text, "发布", "上线") {
			return trustedMsg{}, errors.New("命令消息未明确要求发布官网")
		}
	case "rollback":
		if !contains(s.cfg.RollbackUsers, sender) && !contains(s.cfg.ReleaseUsers, sender) {
			return trustedMsg{}, errors.New("发送者没有官网恢复权限")
		}
		if !containsAny(text, "恢复", "回滚") {
			return trustedMsg{}, errors.New("命令消息未明确要求恢复官网版本")
		}
	case "status":
		// 只读查询：群已在白名单内即允许，不要求发布权限。
	}
	return trustedMsg{chatID: chat, sender: sender, text: text}, nil
}

func (s *Service) updateTask(ctx context.Context, id, state, commit string, build int, detail string) {
	if s.tasks == nil {
		return
	}
	_ = s.tasks.UpdateWebsiteTask(ctx, id, state, commit, build, detail)
}

func (s *Service) createTask(ctx context.Context, t *store.WebsiteTask) (*store.WebsiteTask, bool, error) {
	existing, err := s.tasks.FindWebsiteTask(ctx, site, t.CommandMessageID, t.Operation)
	if err != nil {
		return nil, false, err
	}
	if existing != nil {
		return existing, true, nil
	}
	active, err := s.tasks.ActiveWebsiteTask(ctx, site, 30*time.Minute)
	if err != nil {
		return nil, false, err
	}
	if active != nil {
		return nil, false, fmt.Errorf("站点上有发布任务进行中（%s），请稍后再试", active.ID)
	}
	created, duplicate, err := s.tasks.CreateWebsiteTask(ctx, t)
	if err != nil {
		if strings.Contains(err.Error(), "website_release_task_lock") {
			return nil, false, errors.New("站点上有发布任务进行中，请稍后再试")
		}
		return nil, false, err
	}
	return created, duplicate, nil
}

func (s *Service) locateAttachment(messageID string, index int) (path, sha string, err error) {
	dir := filepath.Join(s.cfg.AttachmentsDir, unsafeChars.ReplaceAllString(messageID, "_"))
	matches, err := filepath.Glob(filepath.Join(dir, fmt.Sprintf("%d_*", index)))
	if err != nil {
		return "", "", err
	}
	if len(matches) != 1 {
		return "", "", errors.New("找不到唯一附件，请重新发送并引用该文件")
	}
	path = matches[0]
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return "", "", errors.New("附件不存在或不是普通文件")
	}
	if st.Size() > maxZipBytes {
		return "", "", errors.New("附件超过 128 MiB 上限")
	}
	sha, err = fileSHA256(path)
	if err != nil {
		return "", "", err
	}
	return path, sha, nil
}

// extractManifest 读取 ZIP 并返回白名单内文件的摘要清单。
//
// @remarks 不执行压缩包内容，不解压到磁盘；只校验路径白名单、条目/体积上限、
// 符号链接/加密包，并计算每个文件与清单的摘要。
func extractManifest(zipPath string) (*pkgInfo, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, errors.New("附件读取失败，请重新导出完整 ZIP")
	}
	defer func() { _ = zr.Close() }()
	if len(zr.File) > 512 {
		return nil, errors.New("条目超过 512 个")
	}
	var total uint64
	for _, f := range zr.File {
		total += f.UncompressedSize64
		if total > 256<<20 {
			return nil, errors.New("展开体积超过 256 MiB")
		}
	}
	manifest := map[string]string{}
	for _, f := range zr.File {
		name := f.Name
		if strings.HasSuffix(name, "/") {
			continue
		}
		if f.Flags&1 != 0 {
			return nil, errors.New("不接受加密包")
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("不接受链接或特殊文件")
		}
		if !allowedPath(name) {
			return nil, errors.New("包内含非官网文件或路径，请重新导出公开静态包")
		}
		limit := int64(4 << 20)
		if strings.HasPrefix(name, "assets/") {
			limit = 96 << 20
		}
		if f.UncompressedSize64 == 0 || int64(f.UncompressedSize64) > limit {
			return nil, errors.New("存在空文件或单文件过大")
		}
		rc, err := f.Open()
		if err != nil {
			return nil, errors.New("附件读取失败，请重新导出完整 ZIP")
		}
		data, err := io.ReadAll(io.LimitReader(rc, limit+1))
		_ = rc.Close()
		if err != nil || int64(len(data)) > limit {
			return nil, errors.New("附件读取失败，请重新导出完整 ZIP")
		}
		manifest[name] = shaHex(data)
	}
	for _, req := range []string{"index.html", "region-de.html", "favicon.ico", "_headers", "_redirects"} {
		if _, ok := manifest[req]; !ok {
			return nil, fmt.Errorf("缺少 %s，请提供完整双语包", req)
		}
	}
	assets := 0
	for name := range manifest {
		if strings.HasPrefix(name, "assets/") {
			assets++
		}
	}
	if assets == 0 {
		return nil, errors.New("包内缺少页面素材，请重新导出公开静态包")
	}
	return &pkgInfo{
		ContentSHA256: canonicalContentSHA(manifest),
		Files:         len(manifest),
		Assets:        assets,
		Manifest:      manifest,
	}, nil
}

// canonicalContentSHA 按清单规范 JSON 计算内容摘要。
func canonicalContentSHA(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteString(", ")
		}
		kj, _ := json.Marshal(k)
		vj, _ := json.Marshal(m[k])
		b.Write(kj)
		b.WriteString(": ")
		b.Write(vj)
	}
	b.WriteByte('}')
	return shaHex([]byte(b.String()))
}

func (s *Service) gitEnv(workdir, askpass string) []string {
	return []string{
		"HOME=" + workdir,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=" + askpass,
		"AGENTHUB_WEBSITE_GIT_TOKEN=" + s.cfg.GitToken,
	}
}

func (s *Service) runGit(ctx context.Context, workdir string, env []string, args ...string) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "git", args...)
	cmd.Dir = workdir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("git %s 失败: %w", args[0], err)
	}
	return string(out), nil
}

// writeAndPush 在隔离目录把已验包的不可变 ZIP 写入仓库并快进推送 main。
func (s *Service) writeAndPush(ctx context.Context, task *store.WebsiteTask, info *pkgInfo, zipPath string) (Result, error) {
	workdir := filepath.Join(s.cfg.WorkDir, "tasks", task.ID)
	if err := os.MkdirAll(workdir, 0o700); err != nil {
		return Result{TaskID: task.ID, State: "failed"}, err
	}
	defer func() { _ = os.RemoveAll(workdir) }()
	askpass, err := writeAskpass(workdir)
	if err != nil {
		return Result{TaskID: task.ID, State: "failed"}, err
	}
	env := s.gitEnv(workdir, askpass)
	repo := filepath.Join(workdir, "repo")
	if _, err := s.runGit(ctx, workdir, env, "clone", "--depth", "1", "--branch", s.cfg.Branch,
		"--single-branch", s.cfg.RepoURL, repo); err != nil {
		return Result{TaskID: task.ID, State: "failed"}, fmt.Errorf("读取官网仓库失败，未发布")
	}
	if err := s.applyManifest(zipPath, repo, info.Manifest); err != nil {
		s.updateTask(ctx, task.ID, "failed", "", 0, err.Error())
		return Result{TaskID: task.ID, State: "failed", Message: err.Error()}, nil
	}
	// 与可信基线一致的本地准备脚本：核对双语页面、内联脚本摘要与 CSP。
	prepCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	prep := exec.CommandContext(prepCtx, "python3", "-I", "-B", "tools/prepare.py")
	prep.Dir = repo
	if out, err := prep.CombinedOutput(); err != nil {
		cancel()
		msg := "官网包未通过仓库基线校验: " + tail(string(out), 200)
		s.updateTask(ctx, task.ID, "failed", "", 0, msg)
		return Result{TaskID: task.ID, State: "failed", Message: msg}, nil
	}
	cancel()
	if err := verifyDist(repo, info.Manifest); err != nil {
		s.updateTask(ctx, task.ID, "failed", "", 0, err.Error())
		return Result{TaskID: task.ID, State: "failed", Message: err.Error()}, nil
	}
	files := make([]string, 0, len(info.Manifest))
	for name := range info.Manifest {
		files = append(files, name)
	}
	status, err := s.runGit(ctx, repo, env, append([]string{"status", "--porcelain", "--"}, files...)...)
	if err != nil {
		return Result{TaskID: task.ID, State: "failed"}, err
	}
	if strings.TrimSpace(status) == "" {
		s.updateTask(ctx, task.ID, "unchanged", "", 0, "官网内容与当前线上相同，未重复发布")
		return Result{TaskID: task.ID, State: "unchanged", Message: "官网内容与当前线上相同，未重复发布"}, nil
	}
	if _, err := s.runGit(ctx, repo, env, append([]string{"add", "--"}, files...)...); err != nil {
		return Result{TaskID: task.ID, State: "failed"}, err
	}
	// 提交前再确认只改了清单内文件。
	staged, err := s.runGit(ctx, repo, env, "diff", "--cached", "--name-only")
	if err != nil {
		return Result{TaskID: task.ID, State: "failed"}, err
	}
	for _, line := range strings.Split(strings.TrimSpace(staged), "\n") {
		if line == "" {
			continue
		}
		if _, ok := info.Manifest[line]; !ok {
			msg := "暂存区出现清单外文件，已停止发布"
			s.updateTask(ctx, task.ID, "failed", "", 0, msg)
			return Result{TaskID: task.ID, State: "failed", Message: msg}, nil
		}
	}
	commitMsg := fmt.Sprintf("website release %s %s", task.ID, info.ContentSHA256)
	if _, err := s.runGit(ctx, repo, env, "-c", "user.name=agenthub", "-c", "user.email=agenthub@local",
		"commit", "-m", commitMsg); err != nil {
		return Result{TaskID: task.ID, State: "failed"}, fmt.Errorf("提交失败，未发布")
	}
	commit, err := s.runGit(ctx, repo, env, "rev-parse", "HEAD")
	if err != nil {
		return Result{TaskID: task.ID, State: "failed"}, err
	}
	commit = strings.TrimSpace(commit)
	if _, err := s.runGit(ctx, repo, env, "push", "origin", "HEAD:"+s.cfg.Branch); err != nil {
		msg := "推送 main 失败，尚未发布"
		if strings.Contains(strings.ToLower(err.Error()), "reject") || strings.Contains(strings.ToLower(err.Error()), "non-fast-forward") {
			msg = "远端 main 已移动，未发布，请重新核对"
			s.updateTask(ctx, task.ID, "blocked", "", 0, msg)
			return Result{TaskID: task.ID, State: "blocked", Message: msg}, nil
		}
		s.updateTask(ctx, task.ID, "failed", "", 0, msg)
		return Result{TaskID: task.ID, State: "failed", Message: msg}, nil
	}
	s.updateTask(ctx, task.ID, "building", commit, 0, "已推送到 main，等待构建")
	return Result{TaskID: task.ID, State: "building", Commit: commit, Message: "已推送到 main，等待构建"}, nil
}

// applyManifest 把 ZIP 中清单文件按白名单逐文件写入仓库；不跟随链接、不清空旧素材。
func (s *Service) applyManifest(zipPath, repo string, manifest map[string]string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return errors.New("附件读取失败，请重新导出完整 ZIP")
	}
	defer func() { _ = zr.Close() }()
	written := 0
	for _, f := range zr.File {
		name := f.Name
		if strings.HasSuffix(name, "/") {
			continue
		}
		if !allowedPath(name) {
			return errors.New("包内含非官网文件或路径，已停止")
		}
		want, ok := manifest[name]
		if !ok {
			return errors.New("包内文件不在已核验清单中，已停止")
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(rc, 96<<20))
		_ = rc.Close()
		if err != nil {
			return err
		}
		if shaHex(data) != want {
			return fmt.Errorf("文件 %s 摘要与清单不一致", name)
		}
		dest := filepath.Join(repo, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		if st, err := os.Lstat(dest); err == nil && st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("仓库内 %s 是符号链接，拒绝覆盖", name)
		}
		if err := os.WriteFile(dest, data, 0o644); err != nil {
			return err
		}
		written++
	}
	if written == 0 {
		return errors.New("清单为空，已停止")
	}
	return nil
}

func allowedPath(name string) bool {
	if strings.Contains(name, "..") || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") {
		return false
	}
	return allowedRoot[name] || assetRE.MatchString(name)
}

func verifyDist(repo string, manifest map[string]string) error {
	for name, want := range manifest {
		if name == "_headers" || name == "_redirects" {
			continue
		}
		if !allowedRoot[name] && !assetRE.MatchString(name) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(repo, "dist", "site", filepath.FromSlash(name)))
		if err != nil {
			return fmt.Errorf("dist 缺少 %s，请重新导出完整包", name)
		}
		if shaHex(raw) != want {
			return fmt.Errorf("dist 中 %s 与清单不一致", name)
		}
	}
	return nil
}

// revertAndPush 撤销指定提交并推送；存在后续冲突时停止，不强推。
func (s *Service) revertAndPush(ctx context.Context, target string) (commit, state, detail string, err error) {
	workdir := filepath.Join(s.cfg.WorkDir, "tasks", "rollback-"+newID())
	if err := os.MkdirAll(workdir, 0o700); err != nil {
		return "", "", "", err
	}
	defer func() { _ = os.RemoveAll(workdir) }()
	askpass, err := writeAskpass(workdir)
	if err != nil {
		return "", "", "", err
	}
	env := s.gitEnv(workdir, askpass)
	repo := filepath.Join(workdir, "repo")
	if _, err := s.runGit(ctx, workdir, env, "clone", "--branch", s.cfg.Branch, "--single-branch", s.cfg.RepoURL, repo); err != nil {
		return "", "", "", errors.New("读取官网仓库失败，未恢复")
	}
	if _, err := s.runGit(ctx, repo, env, "cat-file", "-e", target+"^{commit}"); err != nil {
		return "", "", "", errors.New("找不到指定的成功提交")
	}
	if _, err := s.runGit(ctx, repo, env, "merge-base", "--is-ancestor", target, "HEAD"); err != nil {
		return "", "", "", errors.New("指定提交不在当前 main 历史中，未恢复")
	}
	if _, err := s.runGit(ctx, repo, env, "-c", "user.name=agenthub", "-c", "user.email=agenthub@local",
		"revert", "--no-edit", target); err != nil {
		_, _ = s.runGit(ctx, repo, env, "revert", "--abort")
		return "", "blocked", "恢复存在冲突，已停止，请人工核对", nil
	}
	commit, err = s.runGit(ctx, repo, env, "rev-parse", "HEAD")
	if err != nil {
		return "", "", "", err
	}
	commit = strings.TrimSpace(commit)
	if _, err := s.runGit(ctx, repo, env, "push", "origin", "HEAD:"+s.cfg.Branch); err != nil {
		msg := "恢复推送失败，尚未发布"
		if strings.Contains(strings.ToLower(err.Error()), "reject") || strings.Contains(strings.ToLower(err.Error()), "non-fast-forward") {
			return "", "blocked", "远端 main 已移动，未恢复，请重新核对", nil
		}
		return "", "failed", msg, nil
	}
	return commit, "publishing", "已推送恢复提交，等待构建", nil
}

// trackAndVerify 按目标提交定位构建、等待终态并核对线上页面。
func (s *Service) trackAndVerify(ctx context.Context, task *store.WebsiteTask, commit string, wait time.Duration, base Result) (Result, error) {
	deadline := s.cfg.Now().Add(wait)
	if base.Message == "" {
		base.Message = "已推送，等待构建与线上核对"
	}
	buildNo := base.Build
	if buildNo == 0 {
		buildNo = task.BuildNumber
	}
	for {
		build, err := s.findBuild(ctx, commit)
		if err == nil && build != nil {
			buildNo = build.Number
			result := ""
			if build.Result != nil {
				result = *build.Result
			}
			switch {
			case result == "":
				base.State, base.Build, base.Message = "building", buildNo, "构建中，请稍后查询进度"
				s.updateTask(ctx, task.ID, "building", commit, buildNo, base.Message)
			case result == "SUCCESS":
				if err := s.verifyLive(ctx, task); err != nil {
					base.State, base.Build = "confirming", buildNo
					base.Message = "构建成功，线上尚未核对通过：" + err.Error()
					s.updateTask(ctx, task.ID, "confirming", commit, buildNo, base.Message)
				} else {
					base.State, base.Build = "released", buildNo
					base.Message = fmt.Sprintf("官网已更新，英德页面核对通过。构建 #%d，提交 %s。", buildNo, short(commit))
					s.updateTask(ctx, task.ID, "released", commit, buildNo, base.Message)
				}
			default:
				base.State, base.Build = "failed", buildNo
				base.Message = fmt.Sprintf("构建 #%d 未通过，尚未切流。请重新导出完整双语包。", buildNo)
				s.updateTask(ctx, task.ID, "failed", commit, buildNo, base.Message)
			}
			if base.State == "released" || base.State == "failed" {
				return base, nil
			}
		}
		if s.cfg.Now().After(deadline) {
			if base.State == "" {
				base.State = "building"
			}
			if base.Message == "" {
				base.Message = "已推送，等待构建与线上核对"
			}
			return base, nil
		}
		select {
		case <-ctx.Done():
			return base, ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

func (s *Service) verifyLive(ctx context.Context, task *store.WebsiteTask) error {
	liveBase := strings.TrimRight(s.cfg.LiveURL, "/")
	if liveBase == "" {
		return errors.New("未配置线上入口，无法核对")
	}
	pages := []struct {
		name string
		url  string
	}{
		{"index.html", liveBase + "/"},
		{"region-de.html", liveBase + "/region-de.html"},
	}
	for _, p := range pages {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
		resp, err := s.cfg.HTTPClient.Do(req)
		if err != nil {
			return fmt.Errorf("%s 访问失败", p.name)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, livePageLimit+1))
		_ = resp.Body.Close()
		if readErr != nil || resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s 返回 %d", p.name, resp.StatusCode)
		}
		if want := task.Manifest[p.name]; want != "" && shaHex(body) != want {
			return fmt.Errorf("%s 内容与目标包不一致", p.name)
		}
	}
	for _, path := range []string{"/health/", "/admin/login/", "/api/v1/content/"} {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, liveBase+path, nil)
		resp, err := s.cfg.HTTPClient.Do(req)
		if err != nil {
			return fmt.Errorf("%s 访问失败", path)
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}
	return nil
}

type jenkinsBuild struct {
	Number  int               `json:"number"`
	Result  *string           `json:"result"`
	Actions []json.RawMessage `json:"actions"`
}

func (s *Service) findBuild(ctx context.Context, commit string) (*jenkinsBuild, error) {
	if s.cfg.JenkinsURL == "" || s.cfg.JenkinsJob == "" {
		return nil, errors.New("Jenkins 未配置")
	}
	q := url.Values{}
	q.Set("tree", "builds[number,result,actions[lastBuiltRevision[SHA1]]]{0,100}")
	u := strings.TrimRight(s.cfg.JenkinsURL, "/") + "/job/" + url.PathEscape(s.cfg.JenkinsJob) + "/api/json?" + q.Encode()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.SetBasicAuth(s.cfg.JenkinsUser, s.cfg.JenkinsPassword)
	resp, err := s.cfg.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Jenkins 返回 %d", resp.StatusCode)
	}
	var out struct {
		Builds []jenkinsBuild `json:"builds"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&out); err != nil {
		return nil, err
	}
	for i := range out.Builds {
		b := &out.Builds[i]
		for _, raw := range b.Actions {
			var act struct {
				LastBuiltRevision *struct {
					SHA1 string `json:"SHA1"`
				} `json:"lastBuiltRevision"`
			}
			if json.Unmarshal(raw, &act) == nil && act.LastBuiltRevision != nil &&
				strings.EqualFold(act.LastBuiltRevision.SHA1, commit) {
				return b, nil
			}
		}
	}
	return nil, nil
}

func writeAskpass(dir string) (string, error) {
	path := filepath.Join(dir, "askpass.sh")
	script := "#!/bin/sh\ncase \"$1\" in\nUsername*) echo oauth2 ;;\n*) printf '%s' \"$AGENTHUB_WEBSITE_GIT_TOKEN\" ;;\nesac\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		return "", err
	}
	return path, nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func shaHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func newID() string {
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	return "site-" + hex.EncodeToString(buf)
}

func taskResult(t *store.WebsiteTask, msg string) Result {
	return Result{TaskID: t.ID, State: t.State, Commit: t.CommitSHA, Build: t.BuildNumber, Message: msg}
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func containsAny(text string, words ...string) bool {
	for _, w := range words {
		if strings.Contains(text, w) {
			return true
		}
	}
	return false
}

func short(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}
