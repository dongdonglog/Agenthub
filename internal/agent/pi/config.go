package pi

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// AgentConfig 描述部署级 pi 配置的生成参数。
type AgentConfig struct {
	Dir          string
	BaseURL      string
	APIKey       string
	Model        string
	Fallback     string
	Vision       string
	SystemPrompt string
	SkillsSrc    string
	MCPFile      string
	// BuiltinMCP 是平台内置的 MCP server（例如 ops 观测工具），会与管理台配置合并。
	BuiltinMCP []MCPServerConfig
	// RouterURL/RouterToken 非空时使用内置模型路由。
	RouterURL      string
	RouterToken    string
	RouteName      string
	ContextWindow  int
	MaxTokens      int
	SupportsImages bool
	// CompactionReserveTokens 是 pi 自动压缩前的预留 token 数。
	//
	// @remarks pi 的压缩条件是 contextTokens > contextWindow - reserveTokens。
	// 默认 reserve 16384，配 128000 的窗口意味着要涨到 111,616 才开始压缩——
	// 实测每次运行都在 10~11 万 token 上跑，每轮都是全量上下文。
	// 调大 reserve 让压缩更早发生，把单轮上下文压下来。
	CompactionReserveTokens int
	// CompactionKeepRecentTokens 是压缩时保留的最近 token 数。
	CompactionKeepRecentTokens int
}

// MCPServerConfig 是一个 MCP stdio/http server 配置。
type MCPServerConfig struct {
	Name      string   `yaml:"name"`
	Transport string   `yaml:"transport"`
	Command   string   `yaml:"command"`
	Args      []string `yaml:"args"`
	URL       string   `yaml:"url"`
	Enabled   bool     `yaml:"enabled"`
}

type modelsFile struct {
	Schema    string                    `json:"$schema,omitempty"`
	Providers map[string]providerConfig `json:"providers"`
}

type providerConfig struct {
	BaseURL string        `json:"baseUrl"`
	API     string        `json:"api"`
	APIKey  string        `json:"apiKey"`
	Models  []modelConfig `json:"models"`
}

type modelConfig struct {
	ID            string   `json:"id"`
	ContextWindow int      `json:"contextWindow,omitempty"`
	MaxTokens     int      `json:"maxTokens,omitempty"`
	Input         []string `json:"input,omitempty"`
}

// PrepareAgentDir 生成 models.json / SYSTEM.md 并迁移技能目录。
func PrepareAgentDir(cfg AgentConfig) error {
	if cfg.Dir == "" {
		return fmt.Errorf("agent dir 为空")
	}
	if err := os.MkdirAll(cfg.Dir, 0o755); err != nil {
		return err
	}

	if cfg.RouterURL != "" {
		route := cfg.RouteName
		if route == "" {
			route = "main"
		}
		window := cfg.ContextWindow
		if window <= 0 {
			window = 128000
		}
		maxTokens := cfg.MaxTokens
		if maxTokens <= 0 {
			maxTokens = 8192
		}
		input := []string{"text"}
		if cfg.SupportsImages {
			input = append(input, "image")
		}
		file := modelsFile{
			Schema: "https://pi.dev/schemas/models.schema.json",
			Providers: map[string]providerConfig{
				"agenthub": {
					BaseURL: cfg.RouterURL,
					API:     "openai-completions",
					APIKey:  cfg.RouterToken,
					Models: []modelConfig{{
						ID: route, ContextWindow: window, MaxTokens: maxTokens, Input: input,
					}},
				},
			},
		}
		raw, _ := json.MarshalIndent(file, "", "  ")
		if err := os.WriteFile(filepath.Join(cfg.Dir, "models.json"), raw, 0o600); err != nil {
			return err
		}
		_ = os.Remove(filepath.Join(cfg.Dir, "models-store.json"))
	} else {
		seen := map[string]bool{}
		var models []modelConfig
		for _, id := range []string{cfg.Model, cfg.Fallback, cfg.Vision} {
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			model := modelConfig{ID: id}
			// 视觉模型必须显式声明 image 输入，否则 pi 会把图片从请求里丢掉。
			if id == cfg.Vision && cfg.SupportsImages {
				model.Input = []string{"text", "image"}
			}
			models = append(models, model)
		}
		if len(models) > 0 {
			file := modelsFile{
				Schema: "https://pi.dev/schemas/models.schema.json",
				Providers: map[string]providerConfig{
					"agenthub": {BaseURL: cfg.BaseURL, API: "openai-completions", APIKey: cfg.APIKey, Models: models},
				},
			}
			raw, _ := json.MarshalIndent(file, "", "  ")
			if err := os.WriteFile(filepath.Join(cfg.Dir, "models.json"), raw, 0o600); err != nil {
				return err
			}
			_ = os.Remove(filepath.Join(cfg.Dir, "models-store.json"))
		}
	}

	servers := append([]MCPServerConfig(nil), cfg.BuiltinMCP...)
	if cfg.MCPFile != "" {
		if raw, err := os.ReadFile(cfg.MCPFile); err == nil {
			var configured []MCPServerConfig
			if err := yaml.Unmarshal(raw, &configured); err == nil {
				servers = append(configured, servers...)
			}
		}
	}
	if len(servers) > 0 {
		if err := writeMCPConfig(filepath.Join(cfg.Dir, "mcp.json"), servers); err != nil {
			return err
		}
	}

	// 压缩阈值必须显式写下来，否则 pi 用默认 reserveTokens=16384：
	// 128000 的窗口要涨到 111,616 token 才压缩，而单次运行通常停在 10~11 万，
	// 于是每轮都带着接近满窗的上下文重算，输出 token 与耗时一起失控。
	if err := writeCompactionSettings(cfg); err != nil {
		return err
	}

	if cfg.SystemPrompt != "" {
		if err := os.WriteFile(filepath.Join(cfg.Dir, "SYSTEM.md"), []byte(cfg.SystemPrompt), 0o644); err != nil {
			return err
		}
	}

	skillsDir := filepath.Join(cfg.Dir, "skills")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		return err
	}
	if cfg.SkillsSrc != "" && cfg.SkillsSrc != skillsDir {
		if entries, err := os.ReadDir(skillsDir); err == nil && len(entries) == 0 {
			if _, err := os.Stat(cfg.SkillsSrc); err == nil {
				if err := copyTree(cfg.SkillsSrc, skillsDir); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// SystemPrompt 返回内置的角色与输出约定。
func SystemPrompt() string {
	return `你是部署在飞书/钉钉里的团队 AI 助手。

## 角色
- 面向同事，用中文回答；先给结论，再给必要依据。
- 不确定时说明缺少什么，不要编造。

## 输出约定
- 不要输出内部运行编号、工具参数或调试信息。
- 需要多条回复时，用单独一行 ---SPLIT--- 分隔。
- 附件在 attachments/ 下，只读；需要交付的文件写入 outbox/。
- 回答尽量简短；长内容用 Markdown 列表或表格。

## 排查节奏（单次运行有时限，超时会被强制中止）

一次运行最多 10 分钟。真实数据：一次失败运行的 40 次工具调用全花在反复查询
同一个 ConfigMap（7 次）和翻 scheduler 日志（8 次）上，41 轮模型思考吃掉 560 秒，
直到被中止仍未下结论。**超时的主因几乎总是「反复自我推翻」，不是工具慢。**

- **先消歧再动手**：指代不明确（"184"、"那台机器"、"这个任务"）时，
  先用一次最省的查询确认对象（如 「kubectl get nodes | grep 184」），
  仍不确定就直接问，不要靠猜试探多个可能。
- **禁止全量导出后本地过滤**：不要用 「kubectl get pods -A -o json」、
  「get events -A -o json」、「get nodes -o json」 这类整集群 JSON 再交给 python 过滤——
  输出极大会占满上下文并显著拖慢后续每一轮。改用：
  「-o custom-columns」、「--field-selector」、「-l <label>」、「--no-headers」 + 「awk」，
  或先 count 再精确取对象。
- **先窄后宽**：从具体命名空间/单节点/单 Pod 开始，确认方向后再扩大范围。
- **同一查询不许重复**：同一个对象（ConfigMap、Pod、日志）只查一次就该拿到答案。
  换参数（如把 --since 从 2h 改 24h）重查同一份数据不算新证据。
- **两次无新信息即下结论**：连续 2 次查询得不到新事实，就停止探索、直接输出结论，
  并写明「已确认 X，未确认 Y」。**「我还没确定全部原因」是合法且被鼓励的输出**——
  给出 60% 的结论远好于超时后给 0%。
- **不要反复推翻自己**：一旦发现某条证据支持某个解释，除非出现**直接的反证**，
  否则就采用它并继续。不要在「A 还是 B」之间来回猜测——两个都写上，
  标注倾向哪个、还缺什么证据，然后结束。
- **接近时限时先交付**：若已消耗约 1/2 的时间预算，立即用已知证据给出结论，
  不要继续探索到被中止。
`
}

type mcpServerFile struct {
	Command  string   `json:"command,omitempty"`
	Args     []string `json:"args,omitempty"`
	URL      string   `json:"url,omitempty"`
	Exposure string   `json:"exposure,omitempty"`
}

type mcpFile struct {
	MCPServers map[string]mcpServerFile `json:"mcpServers"`
}

// piSettings 只声明我们需要覆盖的字段；其余沿用 pi 的默认值。
type piSettings struct {
	Compaction compactionSettings `json:"compaction"`
}

type compactionSettings struct {
	Enabled          bool `json:"enabled"`
	ReserveTokens    int  `json:"reserveTokens"`
	KeepRecentTokens int  `json:"keepRecentTokens"`
}

// writeCompactionSettings 生成 settings.json，把自动压缩提前触发。
//
// @remarks 不动 pi 的默认值就等于接受「涨到 11 万 token 才压缩」。
// 预留越大压缩越早，单轮上下文越小、每轮越快；但预留过大会压缩过于频繁，
// 反而丢掉有用的中间结论。默认取 contextWindow 的 45% 作为预留。
func writeCompactionSettings(cfg AgentConfig) error {
	window := cfg.ContextWindow
	if window <= 0 {
		window = 128000
	}
	reserve := cfg.CompactionReserveTokens
	if reserve <= 0 {
		// 128000 窗口 → 约 57,600，压缩阈值降到 ~70,400。
		// 实测那次超时跑到 108,800 token，新阈值能提前一半触发。
		reserve = window * 45 / 100
	}
	if reserve >= window {
		return fmt.Errorf("compaction reserveTokens 必须小于 contextWindow")
	}
	keep := cfg.CompactionKeepRecentTokens
	if keep <= 0 {
		keep = 20000
	}
	file := piSettings{Compaction: compactionSettings{
		Enabled: true, ReserveTokens: reserve, KeepRecentTokens: keep,
	}}
	raw, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(cfg.Dir, "settings.json"), raw, 0o600)
}

// writeMCPConfig 把管理台的 MCP 配置转换为 pi 的 mcp.json。
func writeMCPConfig(path string, servers []MCPServerConfig) error {
	out := mcpFile{MCPServers: map[string]mcpServerFile{}}
	for _, srv := range servers {
		if srv.Name == "" || !srv.Enabled {
			continue
		}
		if srv.Transport == "http" && srv.URL != "" {
			out.MCPServers[srv.Name] = mcpServerFile{URL: srv.URL, Exposure: "deferred"}
			continue
		}
		if srv.Command != "" {
			args := make([]string, len(srv.Args))
			for i, arg := range srv.Args {
				// 相对文件路径按部署目录解析，避免 pi 在会话工作区里找不到脚本。
				if arg != "" && !filepath.IsAbs(arg) && !strings.HasPrefix(arg, "-") {
					if _, err := os.Stat(arg); err == nil {
						if abs, err := filepath.Abs(arg); err == nil {
							arg = abs
						}
					}
				}
				args[i] = arg
			}
			out.MCPServers[srv.Name] = mcpServerFile{Command: srv.Command, Args: args, Exposure: "deferred"}
		}
	}
	raw, _ := json.MarshalIndent(out, "", "  ")
	return os.WriteFile(path, raw, 0o600)
}

// SyncAgentConfig 把部署配置同步到已有会话工作区（模型/系统提示/MCP/技能）。
func SyncAgentConfig(workspacesDir, agentDir string) error {
	entries, err := os.ReadDir(workspacesDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	files := []string{"models.json", "SYSTEM.md", "mcp.json"}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		target := filepath.Join(workspacesDir, entry.Name(), ".agenthub-agent")
		if _, err := os.Stat(target); err != nil {
			continue
		}
		for _, name := range files {
			src := filepath.Join(agentDir, name)
			if _, err := os.Stat(src); err != nil {
				continue
			}
			if err := copyFile(src, filepath.Join(target, name)); err != nil {
				return err
			}
		}
		_ = os.Remove(filepath.Join(target, "models-store.json"))
		srcSkills := filepath.Join(agentDir, "skills")
		if _, err := os.Stat(srcSkills); err == nil {
			if err := copyTree(srcSkills, filepath.Join(target, "skills")); err != nil {
				return err
			}
		}
	}
	return nil
}

// CleanupExpired 删除超过保留期的工作区与会话文件。
func CleanupExpired(workspacesDir, sessionDir string, cutoff time.Time) (int, error) {
	removed := 0
	entries, err := os.ReadDir(workspacesDir)
	if err != nil && !os.IsNotExist(err) {
		return 0, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(workspacesDir, entry.Name())); err == nil {
			removed++
		}
	}
	sessions, err := os.ReadDir(sessionDir)
	if err != nil && !os.IsNotExist(err) {
		return removed, err
	}
	for _, entry := range sessions {
		info, err := entry.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(sessionDir, entry.Name())); err == nil {
			removed++
		}
	}
	return removed, nil
}
