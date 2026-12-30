// Package websearch implements explicit, bounded search. Only the deployment
// config supplies network destinations. We never fetch returned links.
package websearch

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/moying/agenthub/internal/config"
)

var (
	ErrOff       = errors.New("联网搜索未启用，请在部署配置中选择 SearXNG 或 Brave")
	ErrQuery     = errors.New("请提供 1 到 200 字的单行公开关键词，例如 /search Kubernetes Pod Pending")
	ErrSensitive = errors.New("关键词可能含有敏感信息，已停止搜索。请去掉凭据、内网地址或个人标识")
	ErrBusy      = errors.New("搜索繁忙，请稍后重试")
	ErrUpstream  = errors.New("搜索服务暂不可用，请检查网络、代理和服务地址")
	ErrFormat    = errors.New("搜索服务未返回有效结果，请确认已启用 JSON 格式")
	ErrDenied    = errors.New("搜索服务拒绝访问，请检查授权和 JSON 格式设置")
	ErrQuota     = errors.New("搜索服务限流，请稍后再试")
)

type Summarizer func(context.Context, string) (string, error)
type Service struct {
	cfg       config.SearchConfig
	client    *http.Client
	summarize Summarizer
	slots     chan struct{}
}
type Status struct {
	Provider string `json:"provider"`
	Enabled  bool   `json:"enabled"`
	Proxy    bool   `json:"proxy"`
	Summary  bool   `json:"summary"`
	Limit    int    `json:"limit"`
	Timeout  int    `json:"timeoutSeconds"`
}
type Item struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
}
type Result struct {
	Items  []Item  `json:"items"`
	Points []Point `json:"points,omitempty"`
	Notice string  `json:"notice,omitempty"`
}

func New(c config.SearchConfig, summarize Summarizer) (*Service, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if !c.Summarize {
		summarize = nil
	}
	// Never change DefaultTransport or inherit a process-wide proxy.
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	if c.Proxy != "" {
		proxy, err := url.Parse(c.Proxy)
		if err != nil {
			return nil, errors.New("search.proxy 无效")
		}
		tr.Proxy = http.ProxyURL(proxy)
	}
	tr.MaxResponseHeaderBytes = 64 << 10
	return &Service{cfg: c, summarize: summarize, slots: make(chan struct{}, 4), client: &http.Client{
		Transport: tr, Timeout: time.Duration(c.TimeoutSeconds) * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}
func (s *Service) Status() Status {
	if s == nil || s.cfg.Provider == "" || s.cfg.Provider == "off" {
		return Status{Provider: "off"}
	}
	return Status{Provider: s.cfg.Provider, Enabled: true, Proxy: s.cfg.Proxy != "", Summary: s.summarize != nil, Limit: s.cfg.Limit, Timeout: s.cfg.TimeoutSeconds}
}

var sensitive = regexp.MustCompile(`(?i)(-----BEGIN |\b(?:sk-|gh[pousr]_|ou_|oc_|om_)[a-z0-9_-]{12,}|\b(?:bearer\s+|(?:token|password|passwd|secret|cookie|api[_-]?key|authorization)\s*[:=])|[^\s/@]+@[^\s/@]+\.|\b(?:127|10)\.\d+\.\d+\.\d+\b|\b(?:192\.168|169\.254|172\.(?:1[6-9]|2\d|3[01]))\.\d+\.\d+\b|\b[a-z0-9-]+\.(?:local|internal|corp)\b)`)

func validateQuery(q string) error {
	if q == "" || utf8.RuneCountInString(q) > 200 || strings.IndexFunc(q, unicode.IsControl) >= 0 {
		return ErrQuery
	}
	if sensitive.MatchString(q) {
		return ErrSensitive
	}
	return nil
}

func (s *Service) Search(ctx context.Context, q string, withSummary bool) (Result, error) {
	if !s.Status().Enabled {
		return Result{}, ErrOff
	}
	q = strings.TrimSpace(q)
	if e := validateQuery(q); e != nil {
		return Result{}, e
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		return Result{}, ErrBusy
	}
	items, err := s.lookup(ctx, q)
	if err != nil {
		return Result{}, err
	}
	r := Result{Items: items}
	if len(items) == 0 {
		r.Notice = "没有找到匹配的公开资料，试试更具体的关键词。"
		return r, nil
	}
	if withSummary && s.summarize != nil {
		r.Points = s.points(ctx, q, items)
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		if len(r.Points) == 0 {
			r.Notice = "暂时无法生成有出处的摘要，已保留搜索结果。"
		}
	}
	return r, nil
}

type hit struct{ Title, URL, Content, Description string }

func (s *Service) lookup(ctx context.Context, q string) ([]Item, error) {
	endpoint := s.cfg.Endpoint
	brave := s.cfg.Provider == "brave"
	if brave {
		endpoint = "https://api.search.brave.com/res/v1/web/search"
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if e != nil {
		return nil, ErrUpstream
	}
	args := url.Values{"q": {q}}
	if brave {
		req.Header.Set("X-Subscription-Token", s.cfg.APIKey)
		args.Set("text_decorations", "false")
	} else {
		args.Set("format", "json")
	}
	req.URL.RawQuery = args.Encode()
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "AgentHub/0.7 (explicit web search)")
	resp, e := s.client.Do(req)
	if e != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrUpstream
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case 401, 403:
		return nil, ErrDenied
	case 429:
		return nil, ErrQuota
	default:
		return nil, ErrUpstream
	}
	const maxBody = 2 << 20
	raw, e := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if e != nil || len(raw) > maxBody {
		return nil, ErrFormat
	}
	var body struct {
		Results     []hit
		Web         *struct{ Results []hit }
		Unavailable []json.RawMessage `json:"unresponsive_engines"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return nil, ErrFormat
	}
	hits := body.Results
	if brave {
		if body.Web == nil {
			return nil, ErrFormat
		}
		hits = body.Web.Results
	}
	if hits == nil {
		return nil, ErrFormat
	}
	if len(hits) == 0 && len(body.Unavailable) > 0 {
		return nil, ErrUpstream
	}
	items := []Item{}
	seen := map[string]bool{}
	for _, h := range hits {
		link := publicURL(h.URL)
		title := plain(h.Title, 120)
		if title == "" || link == "" || seen[link] {
			continue
		}
		seen[link] = true
		snippet := h.Content
		if brave {
			snippet = h.Description
		}
		items = append(items, Item{title, link, plain(snippet, 320)})
		if len(items) == s.cfg.Limit {
			break
		}
	}
	return items, nil
}

var tags = regexp.MustCompile(`<[^>]*>`)

func plain(s string, limit int) string {
	s = html.UnescapeString(tags.ReplaceAllString(s, " "))
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > limit {
		return string([]rune(s)[:limit]) + "…"
	}
	return s
}

func publicURL(raw string) string {
	if len(raw) > 1024 || strings.ContainsAny(raw, "<>\\ \"") || sensitive.MatchString(raw) {
		return ""
	}
	u, e := url.Parse(raw)
	if e != nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if ip, err := netip.ParseAddr(host); err == nil {
		if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" {
			return ""
		}
	} else if !strings.Contains(host, ".") || strings.HasSuffix(host, ".localhost") {
		return ""
	}
	u.Fragment = ""
	return u.String()
}
