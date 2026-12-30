package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

var prefixRE = regexp.MustCompile(`[^a-zA-Z0-9_]+`)

type upstreamSpec struct {
	Name     string            `json:"name"`
	Command  string            `json:"command"`
	Args     []string          `json:"args"`
	Env      map[string]string `json:"env"`
	Prefix   string            `json:"prefix"`
	ReadOnly bool              `json:"read_only"`
}

type upstream struct {
	spec upstreamSpec
	// Serialize the full call, including reconnect and the handshake.
	mu      sync.Mutex
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	out     *bufio.Reader
	next    int
	tools   []tool
	timeout time.Duration
}

func (s *server) startUpstreams() {
	raw := strings.TrimSpace(os.Getenv("AGENTHUB_MCP_UPSTREAMS"))
	if raw == "" {
		if path := os.Getenv("AGENTHUB_MCP_UPSTREAMS_FILE"); path != "" {
			content, err := os.ReadFile(path)
			if err != nil {
				log.Printf("mcp gateway: read upstream file failed: %v", err)
				return
			}
			raw = strings.TrimSpace(string(content))
		}
	}
	if raw == "" {
		return
	}
	var specs []upstreamSpec
	if err := json.Unmarshal([]byte(raw), &specs); err != nil {
		log.Printf("mcp gateway: invalid AGENTHUB_MCP_UPSTREAMS: %v", err)
		return
	}
	allowWrite := strings.EqualFold(os.Getenv("AGENTHUB_MCP_ALLOW_WRITE"), "true")
	for _, spec := range specs {
		if !allowWrite && !spec.ReadOnly {
			log.Printf("mcp gateway: skip upstream %s (write tools disabled)", spec.Name)
			continue
		}
		u, err := startUpstream(spec)
		if err != nil {
			log.Printf("mcp gateway: upstream %s failed: %v", spec.Name, err)
			continue
		}
		s.upstreams = append(s.upstreams, u)
		log.Printf("mcp gateway: upstream %s ready tools=%d prefix=%s", spec.Name, len(u.tools), u.prefix())
	}
}

func startUpstream(spec upstreamSpec) (*upstream, error) {
	u := &upstream{spec: spec, timeout: 15 * time.Second}
	if err := u.connect(); err != nil {
		return nil, err
	}
	return u, nil
}

func (u *upstream) connect() error {
	spec := u.spec
	if spec.Command == "" {
		return fmt.Errorf("command 为空")
	}
	cmd := exec.Command(spec.Command, spec.Args...)
	env := os.Environ()
	for key, value := range spec.Env {
		env = append(env, key+"="+value)
	}
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	u.cmd, u.stdin, u.out = cmd, stdin, bufio.NewReaderSize(stdout, 1<<20)
	u.next = 1
	if err := u.initialize(); err != nil {
		u.disconnect()
		return err
	}
	return nil
}

func (u *upstream) prefix() string {
	if u.spec.Prefix != "" {
		return prefixRE.ReplaceAllString(u.spec.Prefix, "_")
	}
	return prefixRE.ReplaceAllString(u.spec.Name, "_")
}

func (u *upstream) initialize() error {
	if _, err := u.request("initialize", map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "agenthub-gateway", "version": "0.1.0"},
	}); err != nil {
		return err
	}
	if err := u.notify("notifications/initialized", map[string]any{}); err != nil {
		return err
	}
	raw, err := u.request("tools/list", map[string]any{})
	if err != nil {
		return err
	}
	var result struct {
		Tools []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return err
	}
	u.tools = make([]tool, 0, len(result.Tools))
	for _, item := range result.Tools {
		if item.Name == "" {
			continue
		}
		u.tools = append(u.tools, tool{Name: u.prefix() + "__" + item.Name, Description: item.Description, InputSchema: item.InputSchema})
	}
	return nil
}

func (u *upstream) notify(method string, params any) error {
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	_, err := u.stdin.Write(append(raw, '\n'))
	return err
}

func (u *upstream) request(method string, params any) (json.RawMessage, error) {
	id := u.next
	u.next++
	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	type result struct {
		raw    json.RawMessage
		rpcErr *rpcError
		err    error
	}
	ch := make(chan result, 1)
	// A timed-out goroutine may still be unwinding when the next call connects.
	stdin, out := u.stdin, u.out
	go func() {
		if _, err := stdin.Write(append(raw, '\n')); err != nil {
			ch <- result{err: err}
			return
		}
		for {
			line, err := out.ReadBytes('\n')
			if err != nil {
				ch <- result{err: err}
				return
			}
			var resp struct {
				ID     any             `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  *rpcError       `json:"error"`
			}
			if json.Unmarshal(line, &resp) != nil || fmt.Sprint(resp.ID) != fmt.Sprint(id) {
				continue
			}
			ch <- result{raw: resp.Result, rpcErr: resp.Error}
			return
		}
	}()
	select {
	case got := <-ch:
		if got.err != nil {
			u.disconnect()
			return nil, fmt.Errorf("upstream %s 通信失败: %w", u.spec.Name, got.err)
		}
		// A valid JSON-RPC error rejects this request only. The connection is healthy.
		if got.rpcErr != nil {
			return nil, fmt.Errorf("%s", got.rpcErr.Message)
		}
		return got.raw, nil
	case <-time.After(u.timeout):
		u.disconnect()
		return nil, fmt.Errorf("upstream %s 超时", u.spec.Name)
	}
}

func (u *upstream) call(name string, arguments json.RawMessage) (any, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	// Never replay an in-flight request. Only a new call may open a new session.
	if u.cmd == nil {
		if err := u.connect(); err != nil {
			return nil, fmt.Errorf("upstream %s 重连失败: %w", u.spec.Name, err)
		}
	}
	child := strings.TrimPrefix(name, u.prefix()+"__")
	var result any
	raw, err := u.request("tools/call", map[string]any{"name": child, "arguments": json.RawMessage(arguments)})
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func (u *upstream) close() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.disconnect()
}

func (u *upstream) disconnect() {
	if u.cmd == nil {
		return
	}
	_ = u.cmd.Process.Kill()
	_ = u.cmd.Wait()
	u.cmd, u.stdin, u.out = nil, nil, nil
}
