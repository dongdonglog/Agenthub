package websearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/moying/agenthub/internal/agent"
	"github.com/moying/agenthub/internal/config"
)

const sample = `{"results":[{"title":"<b>Pod</b> &amp; Event","url":"https://example.org/a#fragment","content":"Pending <i>pods</i>"},{"title":"duplicate","url":"https://example.org/a"},{"title":"unsafe","url":"javascript:alert(1)"},{"title":"internal","url":"http://127.0.0.1/"},{"title":"auth","url":"https://user:abc@example.org"},{"title":"B","url":"https://example.com/b"}]}`

func settings(endpoint string) config.SearchConfig {
	return config.SearchConfig{Provider: "searxng", Endpoint: endpoint, TimeoutSeconds: 2, Limit: 5, Summarize: true}
}

func TestProxyIsolationAndCitations(t *testing.T) {
	var hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if !r.URL.IsAbs() || r.Host != "engine.example" || r.URL.Path != "/search" || r.URL.Query().Get("q") != "Pod & 事件" || r.URL.Query().Get("format") != "json" || r.Header.Get("Proxy-Authorization") == "" || r.Header.Get("X-Subscription-Token") != "" {
			t.Error("bad proxy request")
		}
		fmt.Fprint(w, sample)
	}))
	defer proxy.Close()
	c := settings("http://engine.example/search")
	c.Proxy = strings.Replace(proxy.URL, "://", "://tester:private@", 1)
	s, e := New(c, func(_ context.Context, p string) (string, error) {
		if strings.Contains(p, "conversation-private") || strings.Contains(p, "engine.example") || !strings.Contains(p, "Pending pods") {
			t.Fatal("unsafe model input")
		}
		return `[{"text":"查调度事件","source":1}]`, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	b, _ := json.Marshal(s.Status())
	if strings.Contains(string(b), "private") || strings.Contains(string(b), "engine.example") {
		t.Fatal("settings exposed")
	}
	a := s.Wrap(agent.Echo{})
	in := agent.Input{History: []agent.Message{{Text: "conversation-private"}}, Messages: []agent.Message{{WebSearch: true, Text: "/search Pod & 事件"}}}
	out, e := a.Run(context.Background(), in)
	if e != nil || !strings.Contains(out.Text, "查调度事件 [1]") || !strings.Contains(out.Text, "[1] Pod & Event") || strings.Contains(out.Text, "unsafe") || strings.Count(out.Text, "https://") != 2 {
		t.Fatal("unexpected projection", e)
	}
	in.Messages[0].WebSearch = false
	out, e = a.Run(context.Background(), in)
	if e != nil || !strings.Contains(out.Text, "收到") {
		t.Fatal("normal path")
	}
	in.Messages = append(in.Messages, agent.Message{WebSearch: true, Text: "联网搜索：two"})
	if _, e = a.Run(context.Background(), in); e != ErrQuery || hits.Load() != 1 {
		t.Fatal("mixed batch escaped")
	}
}

type httpFunc func(*http.Request) (*http.Response, error)

func (f httpFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestBraveFixedOriginAndDegrade(t *testing.T) {
	c := settings("https://other.example/")
	c.Provider = "brave"
	c.APIKey = "test"
	s, e := New(c, func(context.Context, string) (string, error) { return `[{"text":"fake","source":9}]`, nil })
	if e != nil {
		t.Fatal(e)
	}
	s.client.Transport = httpFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.search.brave.com" || r.URL.Scheme != "https" || r.Header.Get("X-Subscription-Token") != "test" || r.URL.Query().Get("q") != "k8s" {
			t.Fatal("wrong origin")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"web":{"results":[{"title":"A","url":"https://example.org","description":"real snippet"}]}}`))}, nil
	})
	r, e := s.Search(context.Background(), "k8s", true)
	if e != nil || len(r.Points) != 0 || r.Notice == "" || !strings.Contains(r.Text(), "real snippet") {
		t.Fatal("unverified citation accepted")
	}
}

func TestRejectionsAndNoFallback(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/unexpected", 302)
		case "/limit":
			w.WriteHeader(429)
		case "/deny":
			w.WriteHeader(403)
		case "/giant":
			fmt.Fprint(w, strings.Repeat(" ", (2<<20)+1))
		case "/partial":
			fmt.Fprint(w, `{"results":[],"unresponsive_engines":[["a","timeout"]]}`)
		case "/cancel":
			<-r.Context().Done()
		default:
			fmt.Fprint(w, "<html>denied</html>")
		}
	}))
	defer srv.Close()
	for path, want := range map[string]error{"/redirect": ErrUpstream, "/deny": ErrDenied, "/limit": ErrQuota, "/html": ErrFormat, "/giant": ErrFormat, "/partial": ErrUpstream} {
		s, _ := New(settings(srv.URL+path), nil)
		_, err := s.Search(context.Background(), "public", false)
		if err != want {
			t.Errorf("%s: %v", path, err)
		}
	}
	s, _ := New(settings(srv.URL), nil)
	for _, q := range []string{"", "x\ny", strings.Repeat("查", 201), "api_key=hidden", "10.1.2.3", "user@example.org"} {
		if _, e := s.Search(context.Background(), q, false); e != ErrQuery && e != ErrSensitive {
			t.Errorf("accepted %q", q)
		}
	}
	c := settings(srv.URL)
	c.Proxy = "http://127.0.0.1:1"
	s, _ = New(c, nil)
	if _, e := s.Search(context.Background(), "public", false); e != ErrUpstream || calls.Load() != 6 {
		t.Fatal("proxy bypass or redirect")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := s.Search(ctx, "public", true); !errors.Is(e, context.Canceled) {
		t.Fatal("cancellation lost")
	}
	var off *Service
	if _, e := off.Search(ctx, "q", false); e != ErrOff {
		t.Fatal("must opt in")
	}
}
