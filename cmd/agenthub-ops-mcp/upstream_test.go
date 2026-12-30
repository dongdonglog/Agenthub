package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fakeMCP = `import sys,json,os,time
for line in sys.stdin:
    req=json.loads(line)
    method=req.get("method")
    if method=="initialize":
        print(json.dumps({"jsonrpc":"2.0","id":req["id"],"result":{"protocolVersion":"2024-11-05","capabilities":{"tools":{}},"serverInfo":{"name":"demo","version":"1"}}}),flush=True)
    elif method=="tools/list":
        print(json.dumps({"jsonrpc":"2.0","id":req["id"],"result":{"tools":[{"name":"echo","description":"echo","inputSchema":{"type":"object"}}]}}),flush=True)
    elif method=="tools/call":
        mode=req["params"]["arguments"].get("mode","ok")
        if "TEST_CALL_LOG" in os.environ:
            with open(os.environ["TEST_CALL_LOG"],"a") as out:
                out.write(mode+"\n")
        if mode in ("invalid","context"):
            code=-32602 if mode=="invalid" else -32603
            print(json.dumps({"jsonrpc":"2.0","id":req["id"],"error":{"code":code,"message":mode}}),flush=True)
            continue
        if mode=="exit":
            sys.exit(1)
        if mode=="timeout":
            time.sleep(60)
        print(json.dumps({"jsonrpc":"2.0","id":req["id"],"result":{"content":[{"type":"text","text":"pong"}]}}),flush=True)
`

func TestUpstreamGateway(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	path := filepath.Join(t.TempDir(), "fake.py")
	if err := os.WriteFile(path, []byte(fakeMCP), 0o755); err != nil {
		t.Fatal(err)
	}
	spec, _ := json.Marshal([]map[string]any{{
		"name": "demo", "command": "python3", "args": []string{path}, "prefix": "demo", "read_only": true,
	}})
	t.Setenv("AGENTHUB_MCP_UPSTREAMS", string(spec))
	s := &server{}
	s.startUpstreams()
	if len(s.upstreams) != 1 {
		t.Fatalf("upstreams=%d", len(s.upstreams))
	}
	t.Cleanup(s.upstreams[0].close)
	tools := s.listTools()
	found := false
	for _, tool := range tools {
		if tool.Name == "demo__echo" {
			found = true
		}
	}
	if !found {
		t.Fatalf("tools=%+v", tools)
	}
	raw, _ := json.Marshal(map[string]any{"name": "demo__echo", "arguments": map[string]any{}})
	got, err := s.call(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("empty result")
	}
}

func testUpstream(t *testing.T) (*upstream, string) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	logPath := filepath.Join(t.TempDir(), "calls")
	u, err := startUpstream(upstreamSpec{
		Name: "demo", Command: "python3", Args: []string{"-c", fakeMCP},
		Env: map[string]string{"TEST_CALL_LOG": logPath}, ReadOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(u.close)
	return u, logPath
}

func requirePong(t *testing.T, u *upstream) {
	t.Helper()
	got, err := u.call("demo__echo", json.RawMessage(`{}`))
	raw, _ := json.Marshal(got)
	if err != nil || !strings.Contains(string(raw), "pong") {
		t.Fatalf("next call failed: %s err=%v", raw, err)
	}
}

func TestRPCErrorKeepsSession(t *testing.T) {
	u, _ := testUpstream(t)
	first := u.cmd
	for _, mode := range []string{"invalid", "context"} {
		args, _ := json.Marshal(map[string]string{"mode": mode})
		if _, err := u.call("demo__echo", args); err == nil || err.Error() != mode {
			t.Fatalf("missing original error: %v", err)
		}
		requirePong(t, u)
		if u.cmd != first {
			t.Fatal("a JSON-RPC error replaced the upstream")
		}
	}
}

func TestRecoverOnNextCallWithoutReplay(t *testing.T) {
	for _, mode := range []string{"exit", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			u, calls := testUpstream(t)
			first := u.cmd
			u.timeout = 250 * time.Millisecond
			args, _ := json.Marshal(map[string]string{"mode": mode})
			_, err := u.call("demo__echo", args)
			if err == nil || (mode == "timeout" && !strings.Contains(err.Error(), "超时")) {
				t.Fatalf("expected %s failure, got %v", mode, err)
			}
			if u.cmd != nil || first.ProcessState == nil {
				t.Fatal("failed process was not reaped")
			}
			u.timeout = 5 * time.Second
			command := u.spec.Command
			u.spec.Command = filepath.Join(t.TempDir(), "unavailable")
			if _, err := u.call("demo__echo", json.RawMessage(`{}`)); err == nil {
				t.Fatal("missing reconnect error")
			}
			u.spec.Command = command
			requirePong(t, u)
			if len(u.tools) != 1 {
				t.Fatal("reconnection duplicated tools")
			}
			data, err := os.ReadFile(calls)
			if err != nil || string(data) != mode+"\nok\n" {
				t.Fatalf("unexpected calls %q, err=%v", data, err)
			}
		})
	}
}
