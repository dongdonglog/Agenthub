package pi

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moying/agenthub/internal/agent"
	"github.com/moying/agenthub/internal/channel"
)

func buildFakePi(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "fakepi")
	cmd := exec.Command("go", "build", "-o", out, "./testdata/fakepi")
	cmd.Dir = "."
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("构建 fake pi 失败: %v\n%s", err, raw)
	}
	return out
}

func newTestRuntime(t *testing.T, mode string, timeout time.Duration) (*Runtime, string, string) {
	t.Helper()
	root := t.TempDir()
	agentDir := filepath.Join(root, "agent")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "SYSTEM.md"), []byte("system"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_PI_MODE", mode)
	rt := New(Config{
		Bin:          buildFakePi(t),
		AgentDir:     agentDir,
		SessionDir:   filepath.Join(root, "sessions"),
		WorkspaceDir: filepath.Join(root, "workspaces"),
		Timeout:      timeout,
		AbortGrace:   200 * time.Millisecond,
		Isolation:    "process_group",
	})
	return rt, filepath.Join(root, "sessions"), filepath.Join(root, "workspaces")
}

func input(conv string) agent.Input {
	return agent.Input{
		ConversationID: conv,
		Generation:     1,
		RunID:          "run_test",
		Messages: []agent.Message{
			{Text: "第一问"},
			{Text: "第二问"},
		},
	}
}

func TestRuntimePassesReadOnlyEnv(t *testing.T) {
	rt, _, _ := newTestRuntime(t, "env", 5*time.Second)
	// 生产装配里 cmd/agentd 会设置 Model="main"；测试运行时默认空，这里补齐。
	rt.cfg.Model = "main"
	in := input("feishu:chat:user")
	in.ReadOnly = true
	in.CaseID = "case_env_1"
	out, err := rt.Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	// 这里守的是真实踩过的坑：runProcess 曾把 cmd.Env 赋值两次，
	// 第二次覆盖第一次，导致只读 guard 在子进程里根本看不到 AGENTHUB_READONLY。
	for _, want := range []string{
		"READONLY=1",
		"CASE=case_env_1",
		"PROVIDER=agenthub",
		"MODEL=main",
	} {
		if !strings.Contains(out.Text, want) {
			t.Fatalf("子进程环境缺少 %q: %s", want, out.Text)
		}
	}
}

func TestRuntimeCompleted(t *testing.T) {
	rt, sessions, workspaces := newTestRuntime(t, "completed", 5*time.Second)
	out, err := rt.Run(context.Background(), input("feishu:chat:user"))
	if err != nil {
		t.Fatal(err)
	}
	if out.Text != "这是 pi 的回答" {
		t.Fatalf("text = %q", out.Text)
	}
	if out.Usage.InputTokens != 12 || out.Usage.OutputTokens != 7 {
		t.Fatalf("usage = %+v", out.Usage)
	}

	matches, _ := filepath.Glob(filepath.Join(sessions, "*.jsonl"))
	if len(matches) != 1 {
		t.Fatalf("session files = %v", matches)
	}
	raw, _ := os.ReadFile(matches[0])
	if !strings.Contains(string(raw), `"version":3`) {
		t.Fatalf("缺少会话头: %s", raw)
	}
	if strings.Count(string(raw), `"role":"user"`) != 1 || !strings.Contains(string(raw), "第一问") {
		t.Fatalf("应预置 1 条 user 消息（最后一条走 prompt）: %s", raw)
	}
	if !strings.Contains(string(raw), `"customType":"agenthub.batch"`) {
		t.Fatalf("缺少批次标记")
	}

	wsMatches, _ := filepath.Glob(filepath.Join(workspaces, "*", ".agenthub-agent", "SYSTEM.md"))
	if len(wsMatches) != 1 {
		t.Fatalf("工作区未复制 agent dir: %v", wsMatches)
	}
	agentsMD, _ := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(wsMatches[0])), "AGENTS.md"))
	if !strings.Contains(string(agentsMD), "---SPLIT---") {
		t.Fatalf("AGENTS.md 缺少输出约定")
	}
}

func TestRuntimeLinksAttachments(t *testing.T) {
	rt, _, workspaces := newTestRuntime(t, "completed", 5*time.Second)
	dir := t.TempDir()
	file := filepath.Join(dir, "现场日志.txt")
	if err := os.WriteFile(file, []byte("日志内容"), 0o644); err != nil {
		t.Fatal(err)
	}
	in := input("feishu:chat:attach")
	in.Messages[0].Attachments = []channel.Attachment{{Kind: "file", Name: "现场日志.txt", Path: file}}

	if _, err := rt.Run(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(workspaces, "*", "attachments", "*"))
	if len(matches) != 1 {
		t.Fatalf("附件未链接: %v", matches)
	}
	if raw, err := os.ReadFile(matches[0]); err != nil || string(raw) != "日志内容" {
		t.Fatalf("附件内容不一致: %s %v", raw, err)
	}
}

func TestRuntimeFailed(t *testing.T) {
	rt, _, _ := newTestRuntime(t, "failed", 5*time.Second)
	out, err := rt.Run(context.Background(), input("feishu:chat:user"))
	if err == nil || !strings.Contains(err.Error(), "pi 运行失败") {
		t.Fatalf("err = %v", err)
	}
	if out.Text != "" {
		t.Fatalf("失败不应产出文本: %q", out.Text)
	}
}

func TestRuntimeTimeout(t *testing.T) {
	rt, _, _ := newTestRuntime(t, "hang", 300*time.Millisecond)
	start := time.Now()
	_, err := rt.Run(context.Background(), input("feishu:chat:user"))
	if err == nil {
		t.Fatal("超时应返回错误")
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("中止耗时过长: %s", time.Since(start))
	}
	// 超时和人工停止都会走 errAborted，用户只能靠文本区分，所以文案必须带「超时」。
	if !errors.Is(err, errAborted) {
		t.Fatalf("应包装 errAborted，实际 %v", err)
	}
	if !strings.Contains(err.Error(), "超过") || strings.Contains(err.Error(), "收到停止指令") {
		t.Fatalf("超时文案不正确: %v", err)
	}
	if !strings.Contains(err.Error(), "300ms") {
		t.Fatalf("超时文案应写明时限: %v", err)
	}
}

// 超时文案要能反映「已经跑了多少工具」，帮助判断是探索过久还是卡死。
func TestRuntimeTimeoutReportsToolCalls(t *testing.T) {
	rt, _, _ := newTestRuntime(t, "hang_with_tools", 400*time.Millisecond)
	_, err := rt.Run(context.Background(), input("feishu:chat:tools"))
	if err == nil {
		t.Fatal("超时应返回错误")
	}
	if !strings.Contains(err.Error(), "3 次工具调用") {
		t.Fatalf("超时文案应包含工具调用次数: %v", err)
	}
}

// 人工停止不能显示成超时，否则排障时无法判断是谁停的。
func TestRuntimeCancelReportsStop(t *testing.T) {
	rt, _, _ := newTestRuntime(t, "hang", 30*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	_, err := rt.Run(ctx, input("feishu:chat:cancel"))
	if err == nil {
		t.Fatal("取消应返回错误")
	}
	if !errors.Is(err, errAborted) {
		t.Fatalf("应包装 errAborted，实际 %v", err)
	}
	if !strings.Contains(err.Error(), "收到停止指令") || strings.Contains(err.Error(), "超过") {
		t.Fatalf("停止文案不正确: %v", err)
	}
}

func TestCleanupRemovesGeneration(t *testing.T) {
	rt, _, workspaces := newTestRuntime(t, "completed", 5*time.Second)
	if _, err := rt.Run(context.Background(), input("feishu:chat:cleanup")); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(workspaces, "*"))
	if len(matches) == 0 {
		t.Fatal("工作区未创建")
	}
	if err := rt.Cleanup("feishu:chat:cleanup", 1); err != nil {
		t.Fatal(err)
	}
	matches, _ = filepath.Glob(filepath.Join(workspaces, "*"))
	if len(matches) != 0 {
		t.Fatalf("工作区未清理: %v", matches)
	}
	// 会话文件也应删除。
	sessions, _ := filepath.Glob(filepath.Join(filepath.Dir(workspaces), "sessions", "*"))
	if len(sessions) != 0 {
		t.Fatalf("会话文件未清理: %v", sessions)
	}
}

func TestPrepareAgentDirMCP(t *testing.T) {
	dir := t.TempDir()
	mcpFile := filepath.Join(dir, "mcp.yaml")
	if err := os.WriteFile(mcpFile, []byte("- name: demo\n  transport: stdio\n  command: python3\n  args: [\"server.py\"]\n  enabled: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	agentDir := filepath.Join(dir, "agent")
	if err := PrepareAgentDir(AgentConfig{
		Dir: agentDir, BaseURL: "https://gw/v1", APIKey: "k", Model: "m", MCPFile: mcpFile,
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(agentDir, "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"demo"`) || !strings.Contains(string(raw), `"python3"`) {
		t.Fatalf("mcp.json 不正确: %s", raw)
	}
}

func TestPrepareAgentDirBuiltinMCP(t *testing.T) {
	dir := t.TempDir()
	agentDir := filepath.Join(dir, "agent")
	if err := PrepareAgentDir(AgentConfig{
		Dir: agentDir, BaseURL: "https://gw/v1", APIKey: "k", Model: "m",
		BuiltinMCP: []MCPServerConfig{{Name: "ops", Transport: "stdio", Command: "/app/agenthub-ops-mcp", Enabled: true}},
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(agentDir, "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"ops"`) || !strings.Contains(string(raw), `agenthub-ops-mcp`) {
		t.Fatalf("mcp.json = %s", raw)
	}
}

func TestRuntimeRealPiUsage(t *testing.T) {
	key := os.Getenv("PI_E2E_API_KEY")
	if key == "" {
		t.Skip("未设置 PI_E2E_API_KEY，跳过真实 pi 用例")
	}
	base := os.Getenv("PI_E2E_BASE_URL")
	if base == "" {
		base = "https://llm-gateway.moyingrobotics.com/v1"
	}
	model := os.Getenv("PI_E2E_MODEL")
	if model == "" {
		model = "my-deepseek-flash"
	}

	root := t.TempDir()
	agentDir := filepath.Join(root, "agent")
	if err := PrepareAgentDir(AgentConfig{Dir: agentDir, BaseURL: base, APIKey: key, Model: model}); err != nil {
		t.Fatal(err)
	}
	rt := New(Config{
		Bin:          "pi",
		AgentDir:     agentDir,
		SessionDir:   filepath.Join(root, "sessions"),
		WorkspaceDir: filepath.Join(root, "workspaces"),
		Provider:     "agenthub",
		Model:        model,
		Isolation:    "process_group",
		Timeout:      90 * time.Second,
	})
	out, err := rt.Run(context.Background(), agent.Input{
		ConversationID: "e2e:pi:usage",
		Generation:     1,
		RunID:          "run_e2e",
		Messages:       []agent.Message{{Text: "只回答两个字：你好"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.Text) == "" {
		t.Fatal("真实 pi 未返回文本")
	}
	if out.Usage.InputTokens == 0 && out.Usage.OutputTokens == 0 {
		t.Fatalf("未解析到 token 用量: %+v", out.Usage)
	}
	t.Logf("text=%q usage=%+v", out.Text, out.Usage)
}

func TestRuntimeNormalizesResourcePaths(t *testing.T) {
	dir := t.TempDir()
	rt := New(Config{
		AgentDir: dir, SessionDir: dir, WorkspaceDir: dir,
		Extensions: []string{"pi-package/extensions/agenthub-guard.ts"},
		Skills:     []string{"pi-package/skills"},
		Prompts:    []string{"pi-package/prompts"},
	})
	if !filepath.IsAbs(rt.cfg.Extensions[0]) || !filepath.IsAbs(rt.cfg.Skills[0]) || !filepath.IsAbs(rt.cfg.Prompts[0]) {
		t.Fatalf("paths = %+v %+v %+v", rt.cfg.Extensions, rt.cfg.Skills, rt.cfg.Prompts)
	}
}

func TestDistillHasNoToolsOrConversation(t *testing.T) {
	rt, sessions, workspaces := newTestRuntime(t, "must-not-inherit", 5*time.Second)
	rt.cfg.Extensions = []string{"ops.ts"}
	rt.cfg.Skills = []string{"ops"}
	rt.cfg.Prompts = []string{"prompt"}
	if err := os.WriteFile(filepath.Join(rt.cfg.AgentDir, "models.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := rt.Distill(context.Background(), "学习测试")
	if err != nil || result != "这是 pi 的回答" {
		t.Fatalf("distillation failed: %v", err)
	}
	for _, path := range []string{sessions, workspaces} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("wrote to a live session")
		}
	}
}
