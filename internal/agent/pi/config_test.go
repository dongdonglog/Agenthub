package pi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSyncAgentConfig(t *testing.T) {
	root := t.TempDir()
	agentDir := filepath.Join(root, "agent")
	if err := PrepareAgentDir(AgentConfig{Dir: agentDir, BaseURL: "https://gw/v1", APIKey: "k", Model: "new-model"}); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(root, "workspaces", "abc-g1")
	agentCopy := filepath.Join(ws, ".agenthub-agent")
	if err := os.MkdirAll(agentCopy, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentCopy, "models.json"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SyncAgentConfig(filepath.Join(root, "workspaces"), agentDir); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(agentCopy, "models.json"))
	if string(raw) == "old" || len(raw) < 10 {
		t.Fatalf("models.json 未同步: %s", raw)
	}
}

func TestCleanupExpired(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "workspaces", "old-g1")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	sessions := filepath.Join(root, "sessions")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(sessions, "old-g1.jsonl")
	if err := os.WriteFile(old, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	past := time.Now().AddDate(0, 0, -30)
	if err := os.Chtimes(ws, past, past); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}

	removed, err := CleanupExpired(filepath.Join(root, "workspaces"), sessions, time.Now().AddDate(0, 0, -7))
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Fatalf("removed = %d", removed)
	}
	if _, err := os.Stat(ws); err == nil {
		t.Fatal("工作区未删除")
	}
	if _, err := os.Stat(old); err == nil {
		t.Fatal("会话文件未删除")
	}
}

func TestSyncAgentConfigHardlinkedTarget(t *testing.T) {
	root := t.TempDir()
	agentDir := filepath.Join(root, "agent")
	if err := PrepareAgentDir(AgentConfig{Dir: agentDir, BaseURL: "https://gw/v1", APIKey: "k", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(root, "workspaces", "abc-g1")
	agentCopy := filepath.Join(ws, ".agenthub-agent")
	if err := os.MkdirAll(agentCopy, 0o755); err != nil {
		t.Fatal(err)
	}
	// 模拟备份恢复：工作区文件与 agent 文件是硬链接。
	src := filepath.Join(agentDir, "models.json")
	dst := filepath.Join(agentCopy, "models.json")
	if err := os.Link(src, dst); err != nil {
		t.Fatal(err)
	}
	if err := SyncAgentConfig(filepath.Join(root, "workspaces"), agentDir); err != nil {
		t.Fatal(err)
	}
	srcRaw, _ := os.ReadFile(src)
	dstRaw, _ := os.ReadFile(dst)
	if len(srcRaw) == 0 || len(dstRaw) == 0 {
		t.Fatalf("同步后文件为空: src=%d dst=%d", len(srcRaw), len(dstRaw))
	}
	if string(srcRaw) != string(dstRaw) {
		t.Fatal("同步后内容不一致")
	}
}

// 单次运行有硬超时（PI_TIMEOUT_SECONDS），提示词必须给出收敛策略，
// 否则遇到需要探索的问题就会像日志里那次一样跑到 600s 被中止。
func TestSystemPromptHasTriageDiscipline(t *testing.T) {
	prompt := SystemPrompt()
	for _, want := range []string{
		"排查节奏",
		"先消歧再动手",
		"禁止全量导出后本地过滤",
		"先窄后宽",
		"接近时限时先交付",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("系统提示词缺少「%s」", want)
		}
	}
	// 原始字符串定界符是反引号，正文里不能再出现反引号，否则编译期就崩。
	if strings.Contains(prompt, "`") {
		t.Fatal("系统提示词不能包含反引号")
	}
}

// TestModelsFileDeclaresImageInput 守住「视觉模型在 models.json 里声明 image 输入」。
//
// @remarks pi 的 read 工具会读模型的 input 声明：只声明 text 时它会把图片
// 从请求里丢掉并回一句「当前模型不支持图片」，用户侧表现就是图片没收到。
func TestModelsFileDeclaresImageInput(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "agent")
	if err := PrepareAgentDir(AgentConfig{
		Dir: dir, BaseURL: "https://gw/v1", APIKey: "k",
		Model: "text-only", Vision: "sees-images", SupportsImages: true,
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "models.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file modelsFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("models.json 非法: %v\n%s", err, raw)
	}
	var vision *modelConfig
	for i, m := range file.Providers["agenthub"].Models {
		if m.ID == "sees-images" {
			vision = &file.Providers["agenthub"].Models[i]
		}
	}
	if vision == nil {
		t.Fatalf("models.json 缺少视觉模型: %s", raw)
	}
	if !containsString(vision.Input, "image") {
		t.Fatalf("视觉模型未声明 image 输入: %+v", vision.Input)
	}
}

// TestModelsFileOmitsImageWithoutVision 确认没有视觉模型时不虚报图片能力。
func TestModelsFileOmitsImageWithoutVision(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "agent")
	if err := PrepareAgentDir(AgentConfig{
		Dir: dir, BaseURL: "https://gw/v1", APIKey: "k", Model: "text-only",
	}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "models.json"))
	var file modelsFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	for _, m := range file.Providers["agenthub"].Models {
		if containsString(m.Input, "image") {
			t.Fatalf("没有视觉模型却声明了 image 输入: %+v", m)
		}
	}
}

// TestModelsFileRouteDeclaresImage 覆盖内置路由分支的图片能力声明。
func TestModelsFileRouteDeclaresImage(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "agent")
	if err := PrepareAgentDir(AgentConfig{
		Dir: dir, RouterURL: "http://127.0.0.1:1/v1", RouterToken: "t",
		SupportsImages: true,
	}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "models.json"))
	var file modelsFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	models := file.Providers["agenthub"].Models
	if len(models) != 1 || !containsString(models[0].Input, "image") {
		t.Fatalf("路由模式应声明 image 输入: %+v", models)
	}
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

// TestSettingsFileCompactsEarlier 守住压缩阈值：默认 16384 的预留会让
// 128000 的窗口涨到 111,616 token 才压缩，而实测运行停在 10~11 万。
func TestSettingsFileCompactsEarlier(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agent")
	if err := PrepareAgentDir(AgentConfig{
		Dir: dir, RouterURL: "http://127.0.0.1:1/v1", RouterToken: "k",
		ContextWindow: 128000,
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatalf("未生成 settings.json: %v", err)
	}
	var file piSettings
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("settings.json 非法: %v\n%s", err, raw)
	}
	if !file.Compaction.Enabled {
		t.Fatal("压缩必须启用")
	}
	threshold := 128000 - file.Compaction.ReserveTokens
	if threshold >= 111616 {
		t.Fatalf("压缩阈值 %d 没有低于 pi 默认的 111616，等于没改", threshold)
	}
	if file.Compaction.ReserveTokens >= 128000 {
		t.Fatalf("reserveTokens 必须小于窗口: %d", file.Compaction.ReserveTokens)
	}
	if file.Compaction.KeepRecentTokens <= 0 {
		t.Fatalf("keepRecentTokens 必须为正: %d", file.Compaction.KeepRecentTokens)
	}
}

// TestSettingsReserveOverride 守住显式配置优先于默认比例。
func TestSettingsReserveOverride(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agent")
	if err := PrepareAgentDir(AgentConfig{
		Dir: dir, RouterURL: "http://127.0.0.1:1/v1", RouterToken: "k",
		ContextWindow: 128000, CompactionReserveTokens: 80000,
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file piSettings
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("settings.json 非法: %v", err)
	}
	if file.Compaction.ReserveTokens != 80000 {
		t.Fatalf("reserveTokens = %d，期望 80000", file.Compaction.ReserveTokens)
	}
}

// TestSettingsReserveRejectedWhenTooLarge 守住非法配置不被写成「永不压缩」。
func TestSettingsReserveRejectedWhenTooLarge(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agent")
	err := PrepareAgentDir(AgentConfig{
		Dir: dir, RouterURL: "http://127.0.0.1:1/v1", RouterToken: "k",
		ContextWindow: 128000, CompactionReserveTokens: 128000,
	})
	if err == nil {
		t.Fatal("reserveTokens 等于窗口时应报错，否则永不压缩")
	}
}

// TestSystemPromptTellsWhenToStop 守住「敢于下结论」的提示词约束。
//
// @remarks 超时的真实形态是反复自我推翻直到中止，而不是工具慢；
// 这些约束一旦被删掉，同样的问题会复现。
func TestSystemPromptTellsWhenToStop(t *testing.T) {
	p := SystemPrompt()
	for _, want := range []string{
		"同一查询不许重复",
		"两次无新信息即下结论",
		"不要反复推翻自己",
		"是合法且被鼓励的输出",
	} {
		if !strings.Contains(p, want) {
			t.Fatalf("系统提示词缺少 %q", want)
		}
	}
}
