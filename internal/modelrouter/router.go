// Package modelrouter 提供 OpenAI 兼容的主备模型路由。
package modelrouter

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moying/agenthub/internal/modelcfg"
)

// Metrics 是路由上报的最小指标接口。
type Metrics interface {
	Inc(name string, labels map[string]string)
	Add(name string, delta float64, labels map[string]string)
	Set(name string, value float64, labels map[string]string)
}

// CandidateHealth 是单个候选的健康快照。
type CandidateHealth struct {
	Route         string    `json:"route"`
	Candidate     string    `json:"candidate"`
	Open          bool      `json:"open"`
	Failures      int       `json:"failures"`
	OpenUntil     time.Time `json:"open_until"`
	LastError     string    `json:"last_error"`
	LastLatencyMS int64     `json:"last_latency_ms"`
}

// Router 是回环 OpenAI 兼容路由。
type Router struct {
	cfg     atomic.Value // modelcfg.Config
	token   string
	metrics Metrics
	log     *slog.Logger
	client  *http.Client

	mu       sync.Mutex
	circuits map[string]*circuit

	// firstByteTimeout 是等待上游首字节的上限，构造时可覆盖。
	firstByteTimeout time.Duration
	// streamIdleTimeout 是流式响应两块之间的最长静默，构造时可覆盖。
	streamIdleTimeout time.Duration

	server   *http.Server
	listener net.Listener
	url      string
}

const (
	// defaultFirstByteTimeout 是等待上游首个字节的上限。
	//
	// @remarks 90s 对推理模型太紧：gpt-6.2-sol 在「长系统提示 + 28 个工具 + 图片」
	// 的场景下经常 90s 还没吐第一个字节，于是每轮都被判失败、攒够阈值即熔断，
	// 表现为「pi 运行失败: error」。默认放宽到 300s，并允许按需覆盖。
	defaultFirstByteTimeout = 300 * time.Second
	// defaultStreamIdleTimeout 是流式响应「块间空闲」的上限。
	//
	// @remarks 只有首字节超时不够：上游可能已经吐了第一块然后卡死，那会一直挂到
	// totalTimeout（10 分钟）。LiteLLM 的 stream_timeout / Envoy 的 idle_timeout
	// 都是这个语义——每收到一块就重新计时，超时就判定上游失速。
	defaultStreamIdleTimeout = 120 * time.Second
	totalTimeout             = 10 * time.Minute
	maxBodyBytes             = 32 << 20
)

// SetFirstByteTimeout 覆盖等待上游首字节的上限。
//
// @remarks 推理模型首字节慢，固定 90s 会让它们被误判成故障并熔断。
// 传 <=0 表示保持默认。
func (r *Router) SetFirstByteTimeout(d time.Duration) {
	if d > 0 {
		r.firstByteTimeout = d
	}
}

// SetStreamIdleTimeout 覆盖流式响应块间空闲的上限。
func (r *Router) SetStreamIdleTimeout(d time.Duration) {
	if d > 0 {
		r.streamIdleTimeout = d
	}
}

// New 构造路由。
func New(cfg modelcfg.Config, token string, metrics Metrics, log *slog.Logger) *Router {
	if log == nil {
		log = slog.Default()
	}
	router := &Router{
		token:             token,
		metrics:           metrics,
		log:               log,
		client:            &http.Client{},
		circuits:          map[string]*circuit{},
		firstByteTimeout:  defaultFirstByteTimeout,
		streamIdleTimeout: defaultStreamIdleTimeout,
	}
	router.cfg.Store(cfg)
	return router
}

// Update 热更新线路配置。
func (r *Router) Update(cfg modelcfg.Config) {
	r.cfg.Store(cfg)
}

// Config 返回当前配置。
func (r *Router) Config() modelcfg.Config { return r.cfg.Load().(modelcfg.Config) }

// URL 返回 pi 使用的 base URL。
func (r *Router) URL() string { return r.url }

// Token 返回内部鉴权 token。
func (r *Router) Token() string { return r.token }

// Start 在随机回环端口启动。
func (r *Router) Start() error {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	r.listener = listener
	r.url = "http://" + listener.Addr().String() + "/v1"
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", r.handleChat)
	mux.HandleFunc("GET /v1/models", r.handleModels)
	r.server = &http.Server{Handler: r.auth(mux), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := r.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			r.log.Error("model router stopped", "error", err)
		}
	}()
	r.log.Info("model router listening", "url", r.url)
	return nil
}

// Close 停止路由。
func (r *Router) Close(ctx context.Context) error {
	if r.server == nil {
		return nil
	}
	return r.server.Shutdown(ctx)
}

// Health 返回候选健康快照。
func (r *Router) Health() []CandidateHealth {
	cfg := r.Config()
	out := make([]CandidateHealth, 0, len(cfg.Routes)*2)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, route := range cfg.Routes {
		for _, id := range route.Candidates {
			c := r.circuits[route.Name+"|"+id]
			item := CandidateHealth{Route: route.Name, Candidate: id}
			if c != nil {
				c.mu.Lock()
				item.Open = time.Now().Before(c.openUntil)
				item.Failures = c.failures
				item.OpenUntil = c.openUntil
				item.LastError = c.lastError
				item.LastLatencyMS = c.lastMS
				c.mu.Unlock()
			}
			out = append(out, item)
		}
	}
	return out
}

func (r *Router) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if r.token != "" && req.Header.Get("Authorization") != "Bearer "+r.token {
			writeOpenAIError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next.ServeHTTP(w, req)
	})
}

func (r *Router) handleModels(w http.ResponseWriter, _ *http.Request) {
	cfg := r.Config()
	data := make([]map[string]any, 0, len(cfg.Routes))
	for _, route := range cfg.Routes {
		data = append(data, map[string]any{"id": route.Name, "object": "model", "owned_by": "agenthub"})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (r *Router) handleChat(w http.ResponseWriter, req *http.Request) {
	ctx, cancel := context.WithTimeout(req.Context(), totalTimeout)
	defer cancel()

	body, err := io.ReadAll(io.LimitReader(req.Body, maxBodyBytes))
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "读取请求失败")
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	routeName, _ := payload["model"].(string)
	cfg := r.Config()
	route, ok := cfg.Route(routeName)
	if !ok {
		writeOpenAIError(w, http.StatusBadRequest, "未知的模型线路："+routeName)
		return
	}
	vision := hasImagePart(payload)
	route, candidates := r.pickRoute(cfg, route, vision)
	if len(candidates) == 0 {
		writeOpenAIError(w, http.StatusBadRequest, "没有满足请求能力的候选模型")
		return
	}

	stream, _ := payload["stream"].(bool)
	var lastErr string
	attempts := 0
	for _, model := range candidates {
		provider, ok := cfg.Provider(model.Provider)
		if !ok {
			continue
		}
		circuit := r.circuitFor(route.Name, model.ID)
		if !circuit.allow(time.Now()) {
			lastErr = "候选处于熔断冷却中"
			r.record(route.Name, model.ID, "circuit_open", 0)
			continue
		}
		attempts++
		started := time.Now()
		payload["model"] = model.Model
		upstreamBody, _ := json.Marshal(payload)

		if stream {
			failed, committed, errMsg := r.tryStream(ctx, w, req, provider, model, upstreamBody, route.Name, attempts, started)
			if !failed {
				circuit.success(time.Since(started).Milliseconds())
				r.metricsAdd(route.Name, model.ID, started)
				return
			}
			if errMsg == errClientCanceled {
				// 请求方已断开，没有对端可写，也不该惩罚模型。
				r.log.Debug("model request canceled by client", "route", route.Name, "model", model.Model)
				return
			}
			circuit.failure(route.Circuit.Failures, time.Duration(route.Circuit.CooldownSeconds)*time.Second, errMsg, time.Since(started).Milliseconds())
			if committed {
				// 响应头已经发出，换候选只会破坏协议（重复 200／错乱的事件流）。
				// 这里给客户端留了 SSE 错误帧，直接结束。
				r.log.Warn("stream failed after response committed", "route", route.Name, "model", model.Model, "error", errMsg)
				return
			}
			lastErr = errMsg
			// 候选间退避：立即重打下一家会在上游偶发故障时放大压力。
			if backoff := time.Duration(route.Retry.BackoffMS) * time.Millisecond; backoff > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(backoff):
				}
			}
		} else {
			respBody, status, err := r.tryJSON(ctx, provider, model, upstreamBody)
			if err != nil {
				if ctx.Err() != nil {
					r.record(route.Name, model.ID, "canceled", time.Since(started).Milliseconds())
					r.log.Debug("model request canceled by client", "route", route.Name, "model", model.Model)
					return
				}
				circuit.failure(route.Circuit.Failures, time.Duration(route.Circuit.CooldownSeconds)*time.Second, err.Error(), time.Since(started).Milliseconds())
				lastErr = err.Error()
				r.record(route.Name, model.ID, "error", time.Since(started).Milliseconds())
				if !retryable(err) {
					break
				}
				continue
			}
			circuit.success(time.Since(started).Milliseconds())
			r.metricsAdd(route.Name, model.ID, started)
			if attempts > 1 {
				r.metrics.Inc("model_router_fallbacks_total", map[string]string{"route": route.Name})
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-AgentHub-Route", route.Name)
			w.Header().Set("X-AgentHub-Model", model.Model)
			w.Header().Set("X-AgentHub-Attempts", fmt.Sprintf("%d", attempts))
			w.WriteHeader(status)
			_, _ = w.Write(respBody)
			return
		}
		if attempts > 1 {
			r.metrics.Inc("model_router_fallbacks_total", map[string]string{"route": route.Name})
		}
	}
	r.log.Warn("model route exhausted", "route", route.Name, "attempts", attempts, "error", lastErr)
	writeOpenAIError(w, http.StatusBadGateway, "所有候选模型均失败："+lastErr)
}

// pickRoute 按请求能力挑选实际执行的线路与候选。
//
// @remarks pi 始终只用 models.json 里的单条线路，因此「看图」不可能由调用方
// 自己切到 vision 线路上来；请求里带图片而主线路没有视觉候选时，这里回落到
// vision 线路，否则带图请求会直接 400。
// @returns 实际生效的线路与其候选模型
func (r *Router) pickRoute(cfg modelcfg.Config, route modelcfg.Route, vision bool) (modelcfg.Route, []modelcfg.Model) {
	candidates := filterByCapability(cfg, route, vision)
	if len(candidates) > 0 || !vision {
		return route, candidates
	}
	fallback, ok := cfg.Route("vision")
	if !ok || fallback.Name == route.Name {
		return route, nil
	}
	fallbackCandidates := filterByCapability(cfg, fallback, true)
	if len(fallbackCandidates) == 0 {
		return route, nil
	}
	r.metrics.Inc("model_router_route_fallbacks_total", map[string]string{
		"from": route.Name, "to": fallback.Name,
	})
	r.log.Info("model route fallback by capability", "from", route.Name, "to", fallback.Name)
	return fallback, fallbackCandidates
}

// filterByCapability 按请求能力过滤候选；vision 为 false 时不做能力过滤。
func filterByCapability(cfg modelcfg.Config, route modelcfg.Route, vision bool) []modelcfg.Model {
	candidates := make([]modelcfg.Model, 0, len(route.Candidates))
	for _, id := range route.Candidates {
		model, ok := cfg.Model(id)
		if !ok {
			continue
		}
		if vision && !model.Supports("vision") {
			continue
		}
		candidates = append(candidates, model)
	}
	return candidates
}

func (r *Router) tryJSON(ctx context.Context, provider modelcfg.Provider, model modelcfg.Model, body []byte) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(provider.BaseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if provider.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+provider.APIKey)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, 0, &attemptError{message: err.Error(), retry: true}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 400 {
		return nil, resp.StatusCode, &attemptError{message: fmt.Sprintf("上游 %d：%s", resp.StatusCode, truncate(string(raw), 200)), retry: retryableStatus(resp.StatusCode)}
	}
	return raw, resp.StatusCode, nil
}

// errClientCanceled 表示请求方主动断开（用户点了停止，或上下文超时取消）。
//
// @remarks 这不是模型故障，绝不能计入熔断：否则用户点几次停止就会把候选
// 打进冷却，之后所有同类请求直接失败（实测 route=vision 因此熔断，
// 带图请求全部报「候选处于熔断冷却中」）。
const errClientCanceled = "客户端已取消"

func (r *Router) tryStream(ctx context.Context, w http.ResponseWriter, req *http.Request, provider modelcfg.Provider, model modelcfg.Model, body []byte, route string, attempts int, started time.Time) (failed bool, committed bool, errMsg string) {
	// 整体只受 totalTimeout 约束；首字节超时用独立看门狗。
	//
	// @remarks 旧实现把 firstByteTimeout 套在整个请求上，等于给整段流式响应
	// 设了 90s 上限。推理模型带图 + 大量工具时总耗时经常超过 90s，流被腰斩，
	// pi 收到「Stream ended without finish_reason」后报 error（实测 durationMs
	// 稳定在 90,0xx）。首字节到达后必须撤掉这个限制。
	reqCtx, cancel := context.WithTimeout(ctx, totalTimeout)
	defer cancel()
	var firstByteTimeout atomic.Bool
	guard := time.AfterFunc(r.firstByteTimeout, func() {
		firstByteTimeout.Store(true)
		cancel()
	})
	defer guard.Stop()
	upstream, err := http.NewRequestWithContext(reqCtx, http.MethodPost, strings.TrimRight(provider.BaseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return true, false, err.Error()
	}
	upstream.Header.Set("Content-Type", "application/json")
	if provider.APIKey != "" {
		upstream.Header.Set("Authorization", "Bearer "+provider.APIKey)
	}
	resp, err := r.client.Do(upstream)
	if err != nil {
		if ctx.Err() != nil {
			r.record(route, model.ID, "canceled", time.Since(started).Milliseconds())
			return true, false, errClientCanceled
		}
		if firstByteTimeout.Load() {
			r.record(route, model.ID, "first_byte", time.Since(started).Milliseconds())
			return true, false, fmt.Sprintf("上游 %s 内未返回首字节", r.firstByteTimeout)
		}
		r.record(route, model.ID, "error", time.Since(started).Milliseconds())
		return true, false, err.Error()
	}
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		resp.Body.Close()
		retry := retryableStatus(resp.StatusCode)
		r.record(route, model.ID, "http_error", time.Since(started).Milliseconds())
		if retry {
			return true, false, fmt.Sprintf("上游 %d：%s", resp.StatusCode, truncate(string(raw), 200))
		}
		return true, false, fmt.Sprintf("上游 %d（不可重试）：%s", resp.StatusCode, truncate(string(raw), 200))
	}

	reader := bufio.NewReader(resp.Body)
	if _, err := reader.Peek(1); err != nil {
		resp.Body.Close()
		if ctx.Err() != nil {
			r.record(route, model.ID, "canceled", time.Since(started).Milliseconds())
			return true, false, errClientCanceled
		}
		firstByteTimeout.Store(true)
		r.record(route, model.ID, "first_byte", time.Since(started).Milliseconds())
		return true, false, "首字节前失败：" + err.Error()
	}
	// 首字节已到：撤掉首字节看门狗，改为「块间空闲」看门狗。
	guard.Stop()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-AgentHub-Route", route)
	w.Header().Set("X-AgentHub-Model", model.Model)
	w.Header().Set("X-AgentHub-Attempts", fmt.Sprintf("%d", attempts))
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32*1024)

	// 块间空闲看门狗：每收到一块就重置。上游吐完首块后卡死时，
	// 不能一直挂到 totalTimeout，否则客户端只能干等 10 分钟。
	var stalled atomic.Bool
	idle := time.AfterFunc(r.streamIdleTimeout, func() {
		stalled.Store(true)
		_ = resp.Body.Close()
	})
	defer idle.Stop()

	clientGone := false
	for {
		n, err := reader.Read(buf)
		if n > 0 {
			idle.Reset(r.streamIdleTimeout)
			if _, werr := w.Write(buf[:n]); werr != nil {
				clientGone = true
				break
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			break
		}
	}
	resp.Body.Close()

	// 响应头早已发出，无法再换候选或改状态码。此时必须给客户端一个
	// 明确的中途失败信令，否则它只看到「没有 finish_reason 的流」——
	// pi 会把它当成 error 且无从判断原因。
	if stalled.Load() {
		r.record(route, model.ID, "stream_idle", time.Since(started).Milliseconds())
		writeStreamError(w, flusher, fmt.Sprintf("上游超过 %s 没有输出新数据", r.streamIdleTimeout))
		return true, true, fmt.Sprintf("流式响应中途空闲超过 %s", r.streamIdleTimeout)
	}
	if !clientGone {
		r.record(route, model.ID, "ok", time.Since(started).Milliseconds())
	}
	if attempts > 1 {
		r.metrics.Inc("model_router_fallbacks_total", map[string]string{"route": route})
	}
	return false, true, ""
}

// writeStreamError 在响应已开始后补一个可读的 SSE 错误帧并收尾。
//
// @remarks OpenAI 兼容客户端（pi 在内）遇到没有 finish_reason 的流只会报
// 含糊的 error；显式发一帧错误 + [DONE] 才能让调用方知道是上游失速。
func writeStreamError(w http.ResponseWriter, flusher http.Flusher, message string) {
	payload, _ := json.Marshal(map[string]any{
		"error": map[string]any{"message": message, "type": "upstream_stream_error"},
	})
	_, _ = w.Write([]byte("data: " + string(payload) + "\n\n"))
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
	if flusher != nil {
		flusher.Flush()
	}
}

func (r *Router) circuitFor(route, candidate string) *circuit {
	key := route + "|" + candidate
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.circuits[key]
	if !ok {
		c = &circuit{}
		r.circuits[key] = c
	}
	return c
}

func (r *Router) record(route, candidate, result string, latencyMS int64) {
	r.metrics.Inc("model_router_requests_total", map[string]string{"route": route, "candidate": candidate, "result": result})
	if latencyMS > 0 {
		r.metrics.Add("model_router_latency_ms_total", float64(latencyMS), map[string]string{"route": route, "candidate": candidate})
	}
}

func (r *Router) metricsAdd(route, candidate string, started time.Time) {
	r.metrics.Inc("model_router_requests_total", map[string]string{"route": route, "candidate": candidate, "result": "ok"})
	r.metrics.Add("model_router_latency_ms_total", float64(time.Since(started).Milliseconds()), map[string]string{"route": route, "candidate": candidate})
}

type attemptError struct {
	message string
	retry   bool
}

func (e *attemptError) Error() string { return e.message }

func retryable(err error) bool {
	var ae *attemptError
	if errors.As(err, &ae) {
		return ae.retry
	}
	return true
}

func retryableStatus(status int) bool {
	switch {
	case status == 408, status == 409, status == 429:
		return true
	case status == 401, status == 403:
		return true
	case status >= 500:
		return true
	default:
		return false
	}
}

func hasImagePart(payload map[string]any) bool {
	messages, _ := payload["messages"].([]any)
	for _, item := range messages {
		message, _ := item.(map[string]any)
		content, ok := message["content"].([]any)
		if !ok {
			continue
		}
		for _, part := range content {
			block, _ := part.(map[string]any)
			if block["type"] == "image_url" {
				return true
			}
		}
	}
	return false
}

func writeOpenAIError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"message": message, "type": "model_router_error"}})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit] + "…"
}
