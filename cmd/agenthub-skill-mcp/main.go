// agenthub-skill-mcp 暴露共享技能库读写工具，供 pi 在飞书聊天中更新 skill。
//
// @remarks 模型只能提交文件；权限核对（平台消息里的群/发送者）、路径白名单、
// frontmatter 校验、备份、原子替换与审计都在本进程完成。工作区副本只是每轮
// 从共享技能库复制的临时目录，不能用于持久化。
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/moying/agenthub/internal/config"
	"github.com/moying/agenthub/internal/skillmgr"
	"github.com/moying/agenthub/internal/store"
)

const protocolVersion = "2024-11-05"

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id,omitempty"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type server struct {
	svc   *skillmgr.Service
	tools []tool
	msgID string
}

func main() {
	cfg, err := config.Load(os.Getenv("AGENTHUB_CONFIG"))
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	ctx := context.Background()
	var skillsStore *store.SkillStore
	if cfg.DB.URL != "" {
		db, err := store.Open(ctx, cfg.DB.URL, cfg.DB.MaxConns)
		if err != nil {
			log.Fatalf("open db: %v", err)
		}
		defer db.Close()
		skillsStore = store.NewSkillStore(db)
	}
	msgIDs := splitCSV(os.Getenv("AGENTHUB_MESSAGE_IDS"))
	var lookup skillmgr.MessageLookup
	var audit skillmgr.Auditor
	if skillsStore != nil {
		lookup = skillsStore.MessageByExternalID
		audit = skillsStore.Audit
	}
	svc := skillmgr.NewService(skillmgr.Config{
		Root:              filepath.Join(cfg.Storage.Dir, "pi", "agent", "skills"),
		BackupDir:         filepath.Join(cfg.Storage.Dir, "skill-backups"),
		UpdateChats:       cfg.Skills.UpdateChats,
		UpdateUsers:       cfg.Skills.UpdateUsers,
		CommandMessageIDs: msgIDs,
	}, lookup, audit, slog.Default())
	cmd := ""
	if len(msgIDs) > 0 {
		cmd = msgIDs[len(msgIDs)-1]
	}
	s := &server{svc: svc, msgID: cmd}
	s.tools = listTools()
	log.SetOutput(os.Stderr)
	log.Printf("skill-mcp ready: tools=%d", len(s.tools))

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 16<<20)
	enc := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}})
			continue
		}
		if len(req.ID) == 0 {
			continue
		}
		var id any
		_ = json.Unmarshal(req.ID, &id)
		result, err := s.dispatch(ctx, req)
		resp := rpcResponse{JSONRPC: "2.0", ID: id}
		if err != nil {
			resp.Error = &rpcError{Code: -32603, Message: err.Error()}
		} else {
			resp.Result = result
		}
		_ = enc.Encode(resp)
	}
}

func (s *server) dispatch(ctx context.Context, req rpcRequest) (any, error) {
	switch req.Method {
	case "initialize":
		return map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "agenthub-skills", "version": "0.1.0"},
		}, nil
	case "notifications/initialized", "notifications/cancelled":
		return nil, nil
	case "tools/list":
		return map[string]any{"tools": s.tools}, nil
	case "tools/call":
		return s.call(ctx, req.Params)
	default:
		return nil, fmt.Errorf("unknown method %s", req.Method)
	}
}

func (s *server) call(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, err
	}
	text, err := s.runTool(ctx, params.Name, params.Arguments)
	if err != nil {
		return map[string]any{"content": []any{map[string]string{"type": "text", "text": "工具执行失败: " + err.Error()}}, "isError": true}, nil
	}
	return map[string]any{"content": []any{map[string]string{"type": "text", "text": text}}}, nil
}

func (s *server) runTool(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	switch name {
	case "skill_save":
		var req skillmgr.SaveRequest
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				return "", err
			}
		}
		if req.CommandMessageID == "" {
			req.CommandMessageID = s.msgID
		}
		res, err := s.svc.Save(ctx, req)
		if err != nil {
			return "", err
		}
		return jsonText(res), nil
	case "skill_read":
		var req struct {
			Name string `json:"name"`
			Path string `json:"path"`
		}
		_ = json.Unmarshal(raw, &req)
		content, err := s.svc.Read(ctx, req.Name, req.Path)
		if err != nil {
			return "", err
		}
		return content, nil
	case "skill_list":
		items, err := s.svc.List(ctx)
		if err != nil {
			return "", err
		}
		return jsonText(items), nil
	default:
		return "", fmt.Errorf("未知工具 %s", name)
	}
}

func listTools() []tool {
	return []tool{
		{
			Name:        "skill_save",
			Description: "保存/更新 AgentHub 共享技能库中的技能（持久化，下一轮运行起生效）。用户在飞书聊天里明确要求创建、优化或修改 skill 时必须用本工具写入；不要改工作区 .agenthub-agent/skills 副本，那只是每轮的只读快照。files 只提交新增或修改的文件（相对路径→完整内容），其余文件保持不变；remove 显式删除文件。SKILL.md 必须包含合法 frontmatter（name 与技能名一致、description 非空）。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":               map[string]any{"type": "string", "description": "技能目录名，小写字母/数字/点/下划线/短横线"},
					"command_message_id": map[string]any{"type": "string", "description": "触发本次更新的用户消息 ID；默认取本批最后一条"},
					"reason":             map[string]any{"type": "string", "description": "修改依据或用户原话摘要"},
					"files": map[string]any{
						"type":                 "object",
						"additionalProperties": map[string]any{"type": "string"},
						"description":          "相对技能目录的路径（如 SKILL.md、references/xxx.md）到完整文件内容；允许 .md/.py/.sh/.json/.yaml/.txt 等文本文件",
					},
					"remove": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "要删除的相对路径（可选）",
					},
				},
				"required": []string{"name"},
			},
		},
		{
			Name:        "skill_read",
			Description: "读取 AgentHub 共享技能库中的技能文件（默认 SKILL.md）。用于修改前确认当前已部署版本，而不是只看工作区副本。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name": map[string]any{"type": "string", "description": "技能目录名"},
					"path": map[string]any{"type": "string", "description": "相对路径，默认 SKILL.md"},
				},
				"required": []string{"name"},
			},
		},
		{
			Name:        "skill_list",
			Description: "列出 AgentHub 共享技能库中的技能及描述。",
			InputSchema: map[string]any{"type": "object"},
		},
	}
}

func jsonText(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func splitCSV(v string) []string {
	var out []string
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
