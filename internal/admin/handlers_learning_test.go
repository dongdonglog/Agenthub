package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/moying/agenthub/internal/channel"
	"github.com/moying/agenthub/internal/config"
	"github.com/moying/agenthub/internal/learning"
	"github.com/moying/agenthub/internal/store"
)

func TestReviewAuth(t *testing.T) {
	ctx := context.Background()
	raw := os.Getenv("AGENTHUB_TEST_DATABASE_URL")
	u, e := url.Parse(raw)
	if e != nil || !strings.HasSuffix(u.Path, "_test") {
		t.Skip("需要独立测试库")
	}
	db, err := store.Open(ctx, raw, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = store.Migrate(ctx, db, "../../migrations"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Pool().Exec(ctx, "TRUNCATE learning_user,learning_note"); err != nil {
		t.Fatal(err)
	}
	svc := learning.New(db, learning.Config{Channel: "feishu", AppID: "test"})
	cfg := &config.Config{}
	cfg.Admin.Token = "admin"
	cfg.Admin.ViewToken = "viewer"
	handler := New(cfg, nil, nil, Options{Learning: svc}, nil).Handler()
	_, reply := svc.Handle(ctx, channel.Inbound{Channel: "feishu", Tenant: "org", Chat: channel.Chat{Kind: "p2p", ID: "dm"}, Sender: channel.Sender{OpenID: "a"}, Text: "/review bind", MsgType: "text"})
	fields := strings.Split(reply, "\n")
	body := `{"code":"` + fields[len(fields)-1] + `"}`
	var cookie *http.Cookie
	req := func(method, path, role string, csrf bool, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, reviewPath+path, strings.NewReader(body))
		if csrf {
			r.Header.Set("X-Requested-With", "agenthub")
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		r.Header.Set("Authorization", "Bearer "+role)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s expected %d got %d", method, path, want, w.Code)
		}
		return w
	}
	if strings.Contains(req("GET", "?owner=a", "admin", true, 200).Body.String(), "settings") {
		t.Fatal("admin identity is not personal identity")
	}
	req("POST", "/bind", "viewer", true, 403)
	req("POST", "/bind", "admin", false, 403)
	w := req("POST", "/bind", "admin", true, 200)
	cookie = w.Result().Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != reviewPath {
		t.Fatal("unsafe session cookie")
	}
	req("POST", "/bind", "admin", true, 403)
	if !strings.Contains(req("GET", "", "admin", true, 200).Body.String(), `"bound":true`) {
		t.Fatal("missing identity")
	}
	req("POST", "/logout", "admin", true, 200)
	req("PUT", "/settings", "admin", true, 403)
}
