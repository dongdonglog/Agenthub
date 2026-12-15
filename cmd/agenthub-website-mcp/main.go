// agenthub-website-mcp 暴露官网受控发布/恢复/查询工具，供 pi 的 MCP 客户端调用。
//
// @remarks 模型只能提交请求；权限、附件摘要、代码写入、构建跟踪与线上核对
// 都在本进程（Go）内完成，不接受参数改变站点、仓库、分支或流水线。
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/moying/agenthub/internal/config"
	"github.com/moying/agenthub/internal/store"
	"github.com/moying/agenthub/internal/website"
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
	svc   *website.Service
	tools []tool
	msgID string
}

func main() {
	cfg, err := config.Load(os.Getenv("AGENTHUB_CONFIG"))
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	ctx := context.Background()
	tasks := (*store.WebsiteStore)(nil)
	if cfg.DB.URL != "" {
		db, err := store.Open(ctx, cfg.DB.URL, cfg.DB.MaxConns)
		if err != nil {
			log.Fatalf("open db: %v", err)
		}
		defer db.Close()
		tasks = store.NewWebsiteStore(db)
	}
	dataDir := cfg.Storage.Dir
	workDir := cfg.Website.WorkDir
	if workDir == "" {
		workDir = filepath.Join(dataDir, "website-release")
	}
	msgIDs := splitCSV(os.Getenv("AGENTHUB_MESSAGE_IDS"))
	svc := website.NewService(website.Config{
		RepoURL:           cfg.Website.RepoURL,
		Branch:            cfg.Website.Branch,
		JenkinsJob:        cfg.Website.JenkinsJob,
		JenkinsURL:        os.Getenv("JENKINS_URL"),
		JenkinsUser:       os.Getenv("JENKINS_USER"),
		JenkinsPassword:   os.Getenv("JENKINS_PASSWORD"),
		GitToken:          os.Getenv(cfg.Website.GitTokenEnv),
		AttachmentsDir:    filepath.Join(dataDir, "attachments"),
		WorkDir:           workDir,
		SkillDir:          filepath.Join(dataDir, "pi", "agent", "skills", "mindaxi-website-release"),
		LiveURL:           cfg.Website.LiveURL,
		ReleaseChats:      cfg.Website.ReleaseChats,
		ReleaseUsers:      cfg.Website.ReleaseUsers,
		RollbackUsers:     cfg.Website.RollbackUsers,
		CommandMessageIDs: msgIDs,
	}, tasks, slog.Default())

	// 默认命令消息取本批最后一条（通常是触发本次运行的最新消息）。
	single := ""
	if len(msgIDs) > 0 {
		single = msgIDs[len(msgIDs)-1]
	}
	s := &server{svc: svc, msgID: single}
	s.tools = listTools()
	log.SetOutput(os.Stderr)
	log.Printf("website-mcp ready: tools=%d", len(s.tools))

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 4<<20)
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
			"serverInfo":      map[string]any{"name": "agenthub-website", "version": "0.1.0"},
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
	case "website_publish":
		var req website.PublishRequest
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &req)
		}
		req.CommandMessageID = defaultCommand(req.CommandMessageID, s.msgID)
		res, err := s.svc.Publish(ctx, req)
		if err != nil {
			return "", err
		}
		return jsonText(res), nil
	case "website_rollback":
		var req website.RollbackRequest
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &req)
		}
		req.CommandMessageID = defaultCommand(req.CommandMessageID, s.msgID)
		res, err := s.svc.Rollback(ctx, req)
		if err != nil {
			return "", err
		}
		return jsonText(res), nil
	case "website_status":
		var req struct {
			CommandMessageID string `json:"command_message_id"`
			TaskID           string `json:"task_id"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &req)
		}
		if req.CommandMessageID == "" && s.msgID != "" {
			req.CommandMessageID = s.msgID
		}
		res, err := s.svc.Status(ctx, req.CommandMessageID, req.TaskID)
		if err != nil {
			return "", err
		}
		return jsonText(res), nil
	default:
		return "", fmt.Errorf("未知工具 %s", name)
	}
}

func defaultCommand(arg, env string) string {
	if arg != "" {
		return arg
	}
	return env
}

func jsonText(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func listTools() []tool {
	return []tool{
		{
			Name:        "website_publish",
			Description: "发布已验包的官网双语 ZIP：服务端重新核验群/发送者权限、附件摘要与包结构，写入官网前端 main 并跟踪构建与线上核对。仅当用户明确要求发布官网时调用。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command_message_id":    map[string]any{"type": "string", "description": "命令消息 ID（默认当前消息）"},
					"attachment_message_id": map[string]any{"type": "string", "description": "ZIP 附件所属消息 ID（来自附件元数据）"},
					"attachment_index":      map[string]any{"type": "integer", "description": "ZIP 附件在所属消息内的序号（来自附件元数据）"},
					"expected_sha256":       map[string]any{"type": "string", "description": "附件原始 SHA-256（来自附件元数据）"},
					"reason":                map[string]any{"type": "string", "description": "请求依据"},
				},
				"required": []string{"attachment_message_id", "attachment_index", "expected_sha256"},
			},
		},
		{
			Name:        "website_rollback",
			Description: "恢复官网到指定的成功提交：撤销该提交并保留其他提交，存在冲突时停止。由 Go 执行并跟踪构建与线上核对。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command_message_id": map[string]any{"type": "string", "description": "命令消息 ID（默认当前消息）"},
					"target_commit":      map[string]any{"type": "string", "description": "要撤销的 40 位提交哈希"},
					"reason":             map[string]any{"type": "string", "description": "请求依据"},
				},
				"required": []string{"target_commit"},
			},
		},
		{
			Name:        "website_status",
			Description: "查询官网发布/恢复任务进度：按目标提交刷新 Jenkins 构建与线上核对结果。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command_message_id": map[string]any{"type": "string", "description": "受理消息 ID"},
					"task_id":            map[string]any{"type": "string", "description": "任务 ID"},
				},
			},
		},
	}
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

var _ = time.Second
var _ io.Reader
