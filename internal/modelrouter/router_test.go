package modelrouter

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moying/agenthub/internal/modelcfg"
)

type stubMetrics struct{ counts map[string]int }

func (m *stubMetrics) Inc(name string, labels map[string]string) {
	if m.counts == nil {
		m.counts = map[string]int{}
	}
	m.counts[name]++
}
func (m *stubMetrics) Add(string, float64, map[string]string) {}
func (m *stubMetrics) Set(string, float64, map[string]string) {}

func upstream(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
}

func newRouter(t *testing.T, servers []*httptest.Server, failures int) (*Router, *stubMetrics) {
	t.Helper()
	cfg := modelcfg.Config{Version: 2}
	for i, srv := range servers {
		name := string(rune('a' + i))
		cfg.Providers = append(cfg.Providers, modelcfg.Provider{Name: name, BaseURL: srv.URL})
		cfg.Models = append(cfg.Models, modelcfg.Model{ID: name, Provider: name, Model: "m-" + name, Capabilities: []string{"text"}})
	}
	ids := make([]string, 0, len(servers))
	for _, m := range cfg.Models {
		ids = append(ids, m.ID)
	}
	cfg.Routes = []modelcfg.Route{{
		Name: "main", Candidates: ids,
		Retry:   modelcfg.Retry{MaxAttempts: 1},
		Circuit: modelcfg.Circuit{Failures: failures, CooldownSeconds: 60},
	}}
	metrics := &stubMetrics{}
	router := New(cfg, "tok", metrics, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := router.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = router.Close(context.Background()) })
	return router, metrics
}

func chat(t *testing.T, router *Router, stream bool) *http.Response {
	t.Helper()
	body := `{"model":"main","messages":[{"role":"user","content":"hi"}],"stream":` + map[bool]string{true: "true", false: "false"}[stream] + `}`
	req, _ := http.NewRequest(http.MethodPost, router.URL()+"/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestRouteSuccess(t *testing.T) {
	srv := upstream(t, 200, `{"choices":[{"message":{"content":"ok"}}]}`)
	defer srv.Close()
	router, _ := newRouter(t, []*httptest.Server{srv}, 3)
	resp := chat(t, router, false)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(raw), "ok") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
	}
	if resp.Header.Get("X-AgentHub-Model") != "m-a" {
		t.Fatalf("model header = %s", resp.Header.Get("X-AgentHub-Model"))
	}
}

func TestFallbackOn429(t *testing.T) {
	bad := upstream(t, 429, `{"error":"rate limited"}`)
	defer bad.Close()
	good := upstream(t, 200, `{"choices":[{"message":{"content":"fallback"}}]}`)
	defer good.Close()
	router, _ := newRouter(t, []*httptest.Server{bad, good}, 3)
	resp := chat(t, router, false)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(raw), "fallback") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
	}
	if resp.Header.Get("X-AgentHub-Attempts") != "2" {
		t.Fatalf("attempts = %s", resp.Header.Get("X-AgentHub-Attempts"))
	}
}

func TestNoFallbackOn400(t *testing.T) {
	called := false
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"error":"bad request"}`)
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		_, _ = io.WriteString(w, `{}`)
	}))
	defer good.Close()
	router, _ := newRouter(t, []*httptest.Server{bad, good}, 3)
	resp := chat(t, router, false)
	defer resp.Body.Close()
	if called {
		t.Fatal("400 不应触发备选")
	}
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestStreamFallbackBeforeFirstByte(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, "data: hello\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	defer good.Close()
	router, _ := newRouter(t, []*httptest.Server{bad, good}, 3)
	resp := chat(t, router, true)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(raw), "data: hello") {
		t.Fatalf("stream body = %s", raw)
	}
	if resp.Header.Get("X-AgentHub-Attempts") != "2" {
		t.Fatalf("attempts = %s", resp.Header.Get("X-AgentHub-Attempts"))
	}
}

func TestCircuitOpensAndSkips(t *testing.T) {
	bad := upstream(t, 500, `{"error":"boom"}`)
	defer bad.Close()
	good := upstream(t, 200, `{"choices":[]}`)
	defer good.Close()
	router, _ := newRouter(t, []*httptest.Server{bad, good}, 1)

	for i := 0; i < 2; i++ {
		resp := chat(t, router, false)
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	health := router.Health()
	open := false
	for _, item := range health {
		if item.Candidate == "a" && item.Open {
			open = true
		}
	}
	if !open {
		t.Fatalf("候选 a 应该熔断: %+v", health)
	}

	// 熔断后直接走 b，不再请求 a。
	start := time.Now()
	resp := chat(t, router, false)
	defer resp.Body.Close()
	if resp.Header.Get("X-AgentHub-Attempts") != "1" {
		t.Fatalf("熔断后 attempts = %s", resp.Header.Get("X-AgentHub-Attempts"))
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("熔断未生效")
	}
}

func TestVisionFilter(t *testing.T) {
	srv := upstream(t, 200, `{"choices":[]}`)
	defer srv.Close()
	router, _ := newRouter(t, []*httptest.Server{srv}, 3)
	body := `{"model":"main","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,x"}}]}]}`
	req, _ := http.NewRequest(http.MethodPost, router.URL()+"/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("既无视觉候选也无 vision 线路时应 400，实际 %d", resp.StatusCode)
	}
}

// TestVisionRouteFallback 守住「main 没有视觉候选时回落到 vision 线路」。
//
// @remarks pi 只用 models.json 里的单条线路，调用方无法自己切线路；
// 不回落到 vision 线路的话，用户发图必然 400，表现出来就是「图片没收到」。
func TestVisionRouteFallback(t *testing.T) {
	var gotModel string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var payload struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(raw, &payload)
		mu.Lock()
		gotModel = payload.Model
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[]}`)
	}))
	defer srv.Close()

	cfg := modelcfg.Config{Version: 2}
	cfg.Providers = []modelcfg.Provider{{Name: "p", BaseURL: srv.URL}}
	cfg.Models = []modelcfg.Model{
		{ID: "primary", Provider: "p", Model: "text-only", Capabilities: []string{"text"}},
		{ID: "vision", Provider: "p", Model: "sees-images", Capabilities: []string{"text", "vision"}},
	}
	cfg.Routes = []modelcfg.Route{
		{Name: "main", Candidates: []string{"primary"}, Retry: modelcfg.Retry{MaxAttempts: 1}, Circuit: modelcfg.Circuit{Failures: 3, CooldownSeconds: 60}},
		{Name: "vision", Candidates: []string{"vision"}, Retry: modelcfg.Retry{MaxAttempts: 1}, Circuit: modelcfg.Circuit{Failures: 3, CooldownSeconds: 60}},
	}
	metrics := &stubMetrics{}
	router := New(cfg, "tok", metrics, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := router.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = router.Close(context.Background()) })

	body := `{"model":"main","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,x"}}]}]}`
	req, _ := http.NewRequest(http.MethodPost, router.URL()+"/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("带图请求应回落到 vision 线路，实际 %d", resp.StatusCode)
	}
	if got := resp.Header.Get("X-AgentHub-Route"); got != "vision" {
		t.Fatalf("响应线路 = %q，期望 vision", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotModel != "sees-images" {
		t.Fatalf("上游收到 model = %q，期望视觉模型", gotModel)
	}
	if metrics.counts["model_router_route_fallbacks_total"] == 0 {
		t.Fatal("未记录按能力回落指标")
	}
}

// TestVisionRouteFallbackKeepsTextOnMain 确认纯文本请求仍走主线路。
func TestVisionRouteFallbackKeepsTextOnMain(t *testing.T) {
	srv := upstream(t, 200, `{"choices":[]}`)
	defer srv.Close()
	cfg := modelcfg.Config{Version: 2}
	cfg.Providers = []modelcfg.Provider{{Name: "p", BaseURL: srv.URL}}
	cfg.Models = []modelcfg.Model{
		{ID: "primary", Provider: "p", Model: "text-only", Capabilities: []string{"text"}},
		{ID: "vision", Provider: "p", Model: "sees-images", Capabilities: []string{"text", "vision"}},
	}
	cfg.Routes = []modelcfg.Route{
		{Name: "main", Candidates: []string{"primary"}, Retry: modelcfg.Retry{MaxAttempts: 1}, Circuit: modelcfg.Circuit{Failures: 3, CooldownSeconds: 60}},
		{Name: "vision", Candidates: []string{"vision"}, Retry: modelcfg.Retry{MaxAttempts: 1}, Circuit: modelcfg.Circuit{Failures: 3, CooldownSeconds: 60}},
	}
	router := New(cfg, "tok", &stubMetrics{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := router.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = router.Close(context.Background()) })

	resp := chat(t, router, false)
	defer resp.Body.Close()
	if got := resp.Header.Get("X-AgentHub-Route"); got != "main" {
		t.Fatalf("纯文本请求不应回落，实际线路 %q", got)
	}
}

func TestMetricsAndHeaders(t *testing.T) {
	srv := upstream(t, 200, `{"choices":[]}`)
	defer srv.Close()
	router, metrics := newRouter(t, []*httptest.Server{srv}, 3)
	resp := chat(t, router, false)
	resp.Body.Close()
	if metrics.counts["model_router_requests_total"] == 0 {
		t.Fatal("未记录指标")
	}
	if router.URL() == "" || router.Token() != "tok" {
		t.Fatal("URL/token 未初始化")
	}
	var payload map[string]any
	_ = json.Unmarshal([]byte(`{"model":"main"}`), &payload)
}

func TestUnknownRoute(t *testing.T) {
	srv := upstream(t, 200, `{}`)
	defer srv.Close()
	router, _ := newRouter(t, []*httptest.Server{srv}, 3)
	req, _ := http.NewRequest(http.MethodPost, router.URL()+"/chat/completions", strings.NewReader(`{"model":"nope","messages":[]}`))
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

// TestClientCancelDoesNotTripCircuit 守住「用户取消不算模型故障」。
//
// @remarks 钉死的坑：tryStream 里 client.Do 一失败就计入熔断，用户点几次停止
// 就把候选打进冷却，之后同类请求全部报「候选处于熔断冷却中」。
// 线上 route=vision 就是这样熔断的，带图请求接连失败。
func TestClientCancelDoesNotTripCircuit(t *testing.T) {
	// 上游故意慢，保证请求是在自己取消的
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, "data: late\n\n")
	}))
	defer slow.Close()
	router, _ := newRouter(t, []*httptest.Server{slow}, 1) // 失败 1 次即熔断

	for i := 0; i < 3; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
		body := `{"model":"main","messages":[{"role":"user","content":"hi"}],"stream":true}`
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, router.URL()+"/chat/completions", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		cancel()
	}

	// 客户端取消多次后，候选不应处于熔断状态
	for _, item := range router.Health() {
		if item.Open {
			t.Fatalf("客户端取消不应触发熔断，候选 %s 处于冷却中", item.Candidate)
		}
	}
}

// TestFirstByteTimeoutCountsAsFailure 守住「上游首字节超时要算故障」。
//
// @remarks 慢模型必须能被熔断摘掉；如果把它当成客户端取消而静默返回，
// pi 会收到空响应并报无意义的「error」，问题被掩盖。
func TestFirstByteTimeoutCountsAsFailure(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(600 * time.Millisecond)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, "data: late\n\n")
	}))
	defer slow.Close()
	bad := upstream(t, 500, `{"error":"boom"}`)
	_ = bad
	router, _ := newRouter(t, []*httptest.Server{slow}, 1)
	router.SetFirstByteTimeout(100 * time.Millisecond)

	resp := chat(t, router, true)
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("首字节超时应返回 502，实际 %d", resp.StatusCode)
	}

	// 阈值 1，一次超时后就应处于熔断
	open := false
	for _, item := range router.Health() {
		if item.Open {
			open = true
		}
	}
	if !open {
		t.Fatal("上游首字节超时应计入熔断，否则慢模型永远不会被摘掉")
	}
}

// TestClientCancelKeepsCircuitClosed 确认客户端取消仍然不算故障（与超时区分）。
func TestClientCancelKeepsCircuitClosed(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, "data: late\n\n")
	}))
	defer slow.Close()
	router, _ := newRouter(t, []*httptest.Server{slow}, 1)
	router.SetFirstByteTimeout(5 * time.Second)

	for i := 0; i < 3; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
		body := `{"model":"main","messages":[{"role":"user","content":"hi"}],"stream":true}`
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, router.URL()+"/chat/completions", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		cancel()
	}
	for _, item := range router.Health() {
		if item.Open {
			t.Fatalf("客户端取消不应触发熔断，候选 %s 冷却中", item.Candidate)
		}
	}
}

// TestFirstByteTimeoutDoesNotCapWholeStream 守住「首字节时限不能约束整段流」。
//
// @remarks 钉死的坑：旧实现把 firstByteTimeout 套在整个请求上，等于给流式响应
// 设了硬上限。推理模型带图 + 大量工具时总耗时超过 90s，流被腰斩，pi 收到
// 「Stream ended without finish_reason」后报 error（线上 durationMs 稳定 90,0xx）。
func TestFirstByteTimeoutDoesNotCapWholeStream(t *testing.T) {
	streamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		// 首字节立刻给，证明首字节很快
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"思\"}}]}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// 但整段流要跑 400ms，远超首字节时限
		time.Sleep(400 * time.Millisecond)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	defer streamSrv.Close()

	router, _ := newRouter(t, []*httptest.Server{streamSrv}, 3)
	router.SetFirstByteTimeout(120 * time.Millisecond)

	resp := chat(t, router, true)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("首字节很快时不应失败，status=%d body=%s", resp.StatusCode, raw)
	}
	if !strings.Contains(string(raw), "finish_reason") {
		t.Fatalf("流应完整结束（含 finish_reason），实际 %s", raw)
	}
}

// TestStreamIdleTimeoutSignalsClient 守住「上游吐完首块后卡死要主动收尾」。
//
// @remarks 参照 LiteLLM 的 stream_timeout 语义：每收到一块重新计时，超时判定
// 上游失速。响应头已发出，不能再换候选，必须给客户端明确的 SSE 错误帧，
// 否则调用方只能看到「没有 finish_reason 的流」。
func TestStreamIdleTimeoutSignalsClient(t *testing.T) {
	stall := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"开头\"}}]}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		time.Sleep(3 * time.Second) // 之后长时间不再输出
	}))
	defer stall.Close()

	router, _ := newRouter(t, []*httptest.Server{stall}, 3)
	router.SetStreamIdleTimeout(150 * time.Millisecond)

	started := time.Now()
	resp := chat(t, router, true)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("卡死后应及时收尾，实际耗时 %s", elapsed)
	}
	body := string(raw)
	if !strings.Contains(body, "upstream_stream_error") {
		t.Fatalf("应给客户端明确的错误帧，实际 %s", body)
	}
	if !strings.Contains(body, "[DONE]") {
		t.Fatalf("应补 [DONE] 收尾，实际 %s", body)
	}
}
