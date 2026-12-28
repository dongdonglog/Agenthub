package pi

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/moying/agenthub/internal/agent"
	"github.com/moying/agenthub/internal/channel"
)

// ensureWorkspace 创建工作区并复制只读部署配置。
func ensureWorkspace(ws, agentDir, agentsMD string) error {
	agentCopy := filepath.Join(ws, ".agenthub-agent")
	if _, err := os.Stat(agentCopy); err == nil {
		return ensureAgentsFile(ws, agentsMD)
	}
	if _, err := os.Stat(agentDir); err != nil {
		return errors.New("部署 agent dir 不存在：" + agentDir)
	}
	if err := os.MkdirAll(ws, 0o755); err != nil {
		return err
	}
	if err := copyTree(agentDir, agentCopy); err != nil {
		return err
	}
	for _, dir := range []string{"outbox", "attachments"} {
		if err := os.MkdirAll(filepath.Join(ws, dir), 0o755); err != nil {
			return err
		}
	}
	return ensureAgentsFile(ws, agentsMD)
}

func ensureAgentsFile(ws, content string) error {
	path := filepath.Join(ws, "AGENTS.md")
	if content == "" {
		return nil
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

// copyTree 复制目录；优先硬链接，失败退化为普通复制。
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return copyFile(path, target)
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".copy-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// linkedAttachment 是链接到工作区后的附件元数据。
//
// @remarks message_id/index/sha256 是受控动作（如官网发布）定位附件的可信参数，
// 需要暴露给模型原样传递，而不是让模型从文件名猜测。
type linkedAttachment struct {
	Name      string
	MessageID string
	Index     int
	SHA256    string
}

// buildAgentsMD 生成会话级 AGENTS.md。
func buildAgentsMD(conv string, generation int, attachments []linkedAttachment, senders []string) string {
	var b strings.Builder
	b.WriteString("# 会话上下文\n\n")
	b.WriteString("本文件由 AgentHub 生成，描述本次会话的输入与约束。\n\n")
	b.WriteString("## 输出约定\n\n")
	b.WriteString("- 直接给出结论，不要输出内部运行编号或工具细节；\n")
	b.WriteString("- 需要多条回复时用单独一行 `---SPLIT---` 分隔；\n")
	b.WriteString("- 附件位于 `attachments/`，只读；\n")
	b.WriteString("- 需要交付给用户的文件写入 `submit/`（本次运行的产物目录），文件名直接可读；\n")
	b.WriteString("- 附件元数据里的 message_id / index / sha256 用于受控动作参数，必须原样传递；\n")
	b.WriteString("- 不要使用历史运行产生的 outbox 绝对路径；\n")
	b.WriteString("- 要持久化技能修改必须调用 skill_save 写入共享技能库；工作区 `.agenthub-agent/skills` 是每轮复制的临时副本，直接修改不会保存，也不能据此声称技能已更新。\n")
	b.WriteString("- 飞书 lark-cli 操作默认使用机器人身份 `--as bot`（本部署未登录用户身份；共享 Base/文档已对机器人授权），不要为了读写表格发起用户 OAuth 授权或反复让用户重新授权；\n")
	b.WriteString("- 若确需用户身份，按 lark-shared 两步流程：先 `--no-wait --json` 保存 device_code 并把授权链接发给用户；用户确认后下一轮必须用已保存的 device_code 执行 `lark-cli auth login --device-code <code>` 完成授权，不能重新发起新的授权链接；\n")
	if len(senders) > 0 {
		b.WriteString("\n## 本批发送者\n\n")
		for _, name := range senders {
			b.WriteString("- " + name + "\n")
		}
	}
	if len(attachments) > 0 {
		b.WriteString("\n## 附件\n\n")
		for _, a := range attachments {
			line := "- attachments/" + a.Name
			if a.MessageID != "" {
				line += fmt.Sprintf("（message_id=%s, index=%d, sha256=%s）", a.MessageID, a.Index, a.SHA256)
			}
			b.WriteString(line + "\n")
		}
	}
	return b.String()
}

// linkAttachments 把入站附件链接到工作区只读目录，返回附件元数据列表。
func linkAttachments(ws string, messages []agent.Message) []linkedAttachment {
	dir := filepath.Join(ws, "attachments")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil
	}
	seen := map[string]bool{}
	var names []linkedAttachment
	for _, m := range messages {
		for _, a := range m.Attachments {
			if a.Path == "" {
				continue
			}
			name := filepath.Base(a.Name)
			if name == "" || name == "." || name == string(filepath.Separator) {
				name = filepath.Base(a.Path)
			}
			name = sanitizeName(name)
			if name == "" {
				continue
			}
			base := name
			for i := 2; seen[name]; i++ {
				ext := filepath.Ext(base)
				name = strings.TrimSuffix(base, ext) + fmt.Sprintf("-%d", i) + ext
			}
			seen[name] = true
			dest := filepath.Join(dir, name)
			if _, err := os.Stat(dest); err != nil {
				if err := os.Link(a.Path, dest); err != nil {
					if err := copyFile(a.Path, dest); err != nil {
						continue
					}
				}
			}
			names = append(names, linkedAttachment{Name: name, MessageID: a.MessageID, Index: a.Index, SHA256: a.SHA256})
		}
	}
	return names
}

// prepareRunOutbox 为本次运行创建独立产物目录，并把 submit 原子指向它。
func prepareRunOutbox(ws, runID string) error {
	safe := sanitizeName(runID)
	if safe == "" {
		safe = "run"
	}
	dir := filepath.Join(ws, "outbox", safe)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	link := filepath.Join(ws, "submit")
	if info, err := os.Lstat(link); err == nil && info.IsDir() {
		return errors.New("工作区存在同名 submit 目录，无法建立交付链接")
	}
	tmp := filepath.Join(ws, ".submit-"+safe)
	_ = os.Remove(tmp)
	if err := os.Symlink(filepath.Join("outbox", safe), tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// collectRunArtifacts 读取本次运行目录中的产物。
//
// @remarks 只接受普通文件；本次目录为空时，按修改时间回收旧目录中本次写入的文件，
// 兼容 agent 复用历史 submit 绝对路径的情况。
func collectRunArtifacts(ws, runID string, started time.Time) []channel.Artifact {
	safe := sanitizeName(runID)
	if safe == "" {
		safe = "run"
	}
	current := filepath.Join(ws, "outbox", safe)
	arts := readArtifactDir(current)
	if len(arts) == 0 {
		arts = recoverArtifacts(filepath.Join(ws, "outbox"), safe, started)
	}
	sort.Slice(arts, func(i, j int) bool { return arts[i].Name < arts[j].Name })
	return arts
}

func readArtifactDir(dir string) []channel.Artifact {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []channel.Artifact
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		out = append(out, channel.Artifact{
			Name: sanitizeName(entry.Name()),
			Path: filepath.Join(dir, entry.Name()),
			Kind: artifactKind(entry.Name()),
			Size: info.Size(),
		})
	}
	return out
}

func recoverArtifacts(root, current string, started time.Time) []channel.Artifact {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []channel.Artifact
	for _, dir := range entries {
		if !dir.IsDir() || dir.Name() == current || strings.HasPrefix(dir.Name(), ".") {
			continue
		}
		files, err := os.ReadDir(filepath.Join(root, dir.Name()))
		if err != nil {
			continue
		}
		for _, entry := range files {
			if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() || info.ModTime().Before(started) {
				continue
			}
			out = append(out, channel.Artifact{
				Name: sanitizeName(entry.Name()),
				Path: filepath.Join(root, dir.Name(), entry.Name()),
				Kind: artifactKind(entry.Name()),
				Size: info.Size(),
			})
		}
	}
	return out
}

func artifactKind(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp":
		return "image"
	default:
		return "file"
	}
}

func sanitizeName(name string) string {
	name = strings.ReplaceAll(name, "/", "_")
	name = strings.ReplaceAll(name, "\\", "_")
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return ""
	}
	return name
}
