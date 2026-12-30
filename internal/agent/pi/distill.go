package pi

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/moying/agenthub/internal/agent"
)

// Distill 用已配置的模型路由进行一次无工具推理，不加载会话、技能或部署环境。
func (r *Runtime) Distill(ctx context.Context, prompt string) (string, error) {
	ws, err := os.MkdirTemp("", "agenthub-review-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(ws)
	dir := filepath.Join(ws, ".agenthub-agent")
	if err = os.Mkdir(dir, 0700); err != nil {
		return "", err
	}
	data, err := os.ReadFile(filepath.Join(r.cfg.AgentDir, "models.json"))
	if err != nil {
		return "", err
	}
	if err = os.WriteFile(filepath.Join(dir, "models.json"), data, 0600); err != nil {
		return "", err
	}
	session := filepath.Join(ws, "review.jsonl")
	if _, err = ensureSessionFile(session, ws); err != nil {
		return "", err
	}
	isolated := *r
	isolated.plain = true
	isolated.cfg.Extensions = nil
	isolated.cfg.Skills = nil
	isolated.cfg.Prompts = nil
	isolated.cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	out, err := isolated.runProcess(ctx, ws, session, prompt, agent.Input{ReadOnly: true}, "")
	return out.Text, err
}
