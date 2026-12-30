package admin_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moying/agenthub/internal/admin"
	"github.com/moying/agenthub/internal/config"
	"github.com/moying/agenthub/internal/websearch"
)

func TestSearchAPI(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") != "kubernetes" {
			t.Error("wrong keyword")
		}
		fmt.Fprint(w, `{"results":[{"title":"Kubernetes","url":"https://kubernetes.io/"}]}`)
	}))
	defer provider.Close()
	cfg := &config.Config{Admin: config.AdminConfig{Token: "admin", OperatorToken: "op", ViewToken: "viewer"}, Search: config.SearchConfig{Provider: "searxng", Endpoint: provider.URL, Limit: 3, TimeoutSeconds: 2}}
	svc, err := websearch.New(cfg.Search, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := admin.New(cfg, nil, nil, admin.Options{Search: svc}, nil).Handler()
	for _, tc := range []struct {
		method, role string
		csrf         bool
		want         int
	}{
		{"GET", "", false, 401}, {"GET", "viewer", false, 200}, {"POST", "viewer", true, 403}, {"POST", "op", false, 403}, {"POST", "op", true, 200}, {"POST", "admin", true, 200},
	} {
		req := httptest.NewRequest(tc.method, "/admin/api/v1/search", strings.NewReader(`{"query":"kubernetes","endpoint":"http://ignored.invalid"}`))
		req.Header.Set("Authorization", "Bearer "+tc.role)
		if tc.csrf {
			req.Header.Set("X-Requested-With", "agenthub")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.want || strings.Contains(w.Body.String(), provider.URL) {
			t.Fatalf("search request %+v got %d", tc, w.Code)
		}
		if tc.want == 200 && tc.method == "POST" && !strings.Contains(w.Body.String(), "kubernetes.io") {
			t.Fatal("missing sources")
		}
	}
}
