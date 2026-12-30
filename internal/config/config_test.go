package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moying/agenthub/internal/config"
)

func TestLoadDefaults(t *testing.T) {
	cfg, err := config.Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Channel != config.ChannelOff {
		t.Fatalf("channel = %q, want off", cfg.Channel)
	}
	if cfg.HTTP.Addr != "127.0.0.1:8787" {
		t.Fatalf("http.addr = %q", cfg.HTTP.Addr)
	}
	if cfg.Log.Level != "info" || cfg.Log.Format != "json" {
		t.Fatalf("log = %+v", cfg.Log)
	}
}

func TestEnvOverridesFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := []byte("log:\n  level: warn\nhttp:\n  addr: 0.0.0.0:9999\n")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTHUB_LOG_LEVEL", "debug")

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Log.Level != "debug" {
		t.Fatalf("env should override file: %q", cfg.Log.Level)
	}
	if cfg.HTTP.Addr != "0.0.0.0:9999" {
		t.Fatalf("file value lost: %q", cfg.HTTP.Addr)
	}
}

func TestFeishuRequiresCredentials(t *testing.T) {
	t.Setenv("AGENTHUB_CHANNEL", "feishu")
	if _, err := config.Load(""); err == nil {
		t.Fatal("expected error for missing feishu credentials")
	}
}

func TestFeishuAcceptsCredentials(t *testing.T) {
	t.Setenv("AGENTHUB_CHANNEL", "feishu")
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	t.Setenv("FEISHU_ALLOWED_USERS", "ou_a, ou_b")
	cfg, err := config.Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Feishu.AllowedUsers) != 2 {
		t.Fatalf("allowed users = %v", cfg.Feishu.AllowedUsers)
	}
}

func TestFeishuTransportDefaultsToWebsocket(t *testing.T) {
	t.Setenv("AGENTHUB_CHANNEL", "feishu")
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	cfg, err := config.Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Feishu.Transport != "websocket" {
		t.Fatalf("transport = %q, want websocket", cfg.Feishu.Transport)
	}
	if cfg.Feishu.Domain == "" {
		t.Fatal("domain 不能为空")
	}
}

func TestFeishuTransportRejectsUnknown(t *testing.T) {
	t.Setenv("AGENTHUB_CHANNEL", "feishu")
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	t.Setenv("FEISHU_TRANSPORT", "carrier-pigeon")
	if _, err := config.Load(""); err == nil {
		t.Fatal("非法 transport 应报错")
	}
}

func TestFeishuWebhookTransportAccepted(t *testing.T) {
	t.Setenv("AGENTHUB_CHANNEL", "feishu")
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	t.Setenv("FEISHU_TRANSPORT", "webhook")
	if _, err := config.Load(""); err != nil {
		t.Fatalf("webhook 模式应可用: %v", err)
	}
}

func TestRejectsInvalidDBURL(t *testing.T) {
	t.Setenv("AGENTHUB_DB_URL", "mysql://nope")
	if _, err := config.Load(""); err == nil {
		t.Fatal("expected error for non-postgres url")
	}
}

// TestProductionRequiresAdminToken 守住启动闸门：生产环境管理面必须有令牌。
//
// @remarks 管理面有 69 条路由且包含 K8s scale/restart 写操作，令牌全空等于
// 完全放行。允许「忘了配」比拒绝启动危险得多。
func TestProductionRequiresAdminToken(t *testing.T) {
	t.Setenv("AGENTHUB_ENV", "production")
	if _, err := config.Load(""); err == nil {
		t.Fatal("production 无管理面令牌应拒绝启动")
	}

	// 任一令牌存在即可放行。
	for _, name := range []string{"AGENTHUB_ADMIN_TOKEN", "AGENTHUB_ADMIN_OPERATOR_TOKEN", "AGENTHUB_ADMIN_VIEW_TOKEN"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "tok")
			if _, err := config.Load(""); err != nil {
				t.Fatalf("配置了 %s 应允许启动: %v", name, err)
			}
		})
	}
}

// TestDevelopmentAllowsNoAdminToken 开发环境保持宽松，便于本地冒烟。
func TestDevelopmentAllowsNoAdminToken(t *testing.T) {
	t.Setenv("AGENTHUB_ENV", "development")
	if _, err := config.Load(""); err != nil {
		t.Fatalf("开发环境不应强制令牌: %v", err)
	}
}

func TestErrorDoesNotLeakSecret(t *testing.T) {
	t.Setenv("AGENTHUB_CHANNEL", "feishu")
	t.Setenv("FEISHU_APP_ID", "cli_leak_check")
	t.Setenv("FEISHU_APP_SECRET", "")
	_, err := config.Load("")
	if err == nil {
		t.Fatal("expected error")
	}
	if got := err.Error(); contains(got, "cli_leak_check") {
		t.Fatalf("error leaks field value: %s", got)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 || indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestDingtalkChannelRequiresCredentials(t *testing.T) {
	base := func() *config.Config {
		return &config.Config{
			Channel: config.ChannelDingtalk,
			HTTP:    config.HTTPConfig{Addr: "127.0.0.1:1"},
			Admin:   config.AdminConfig{Addr: "127.0.0.1:2"},
			Storage: config.StorageConfig{Dir: t.TempDir()},
			Webhook: config.WebhookConfig{Addr: "127.0.0.1:3"},
			DB:      config.DBConfig{MaxConns: 4},
			Log:     config.LogConfig{Level: "info", Format: "text"},
		}
	}
	c := base()
	if err := c.Validate(); err == nil {
		t.Fatal("缺少 client_id 应报错")
	}
	c.Dingtalk.ClientID = "id"
	c.Dingtalk.ClientSecret = "secret"
	if err := c.Validate(); err != nil {
		t.Fatalf("合法配置不应报错: %v", err)
	}
}

// TestBusinessTimezoneValidated 守住跨天换代的时区不能乱填。
//
// @remarks 非法时区会让 Engine.localDay 退回 UTC，换代点错位 8 小时，
// 这类问题在线上只表现为「上下文又变大了」，很难反查到配置。
func TestBusinessTimezoneValidated(t *testing.T) {
	load := func() *config.Config {
		cfg, err := config.Load("")
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		return cfg
	}

	cfg := load()
	if got := cfg.BusinessTimezone; got != "Asia/Shanghai" {
		t.Fatalf("默认业务时区 = %q，期望 Asia/Shanghai", got)
	}

	cfg = load()
	cfg.BusinessTimezone = "Not/AZone"
	if err := cfg.Validate(); err == nil {
		t.Fatal("非法 business_timezone 应报错")
	}

	cfg = load()
	cfg.BusinessTimezone = ""
	if err := cfg.Validate(); err != nil {
		t.Fatalf("空时区应合法（回落到 Asia/Shanghai）: %v", err)
	}
}

// TestFirstByteTimeoutDefaultsAndValidation 守住首字节超时的默认值与校验。
//
// @remarks 90s 对推理模型太紧（实测 gpt-6.2-sol 在长提示+工具+图片时超过 90s
// 未出首字节），默认放宽到 300s；负数应被拒绝。
func TestFirstByteTimeoutDefaultsAndValidation(t *testing.T) {
	load := func() *config.Config {
		cfg, err := config.Load("")
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		return cfg
	}
	if got := load().Agent.FirstByteTimeoutSeconds; got != 300 {
		t.Fatalf("默认首字节超时 = %d，期望 300", got)
	}
	if got := load().Agent.StreamIdleTimeoutSeconds; got != 120 {
		t.Fatalf("默认块间空闲超时 = %d，期望 120", got)
	}
	cfg := load()
	cfg.Agent.FirstByteTimeoutSeconds = -1
	if err := cfg.Validate(); err == nil {
		t.Fatal("负数应被拒绝")
	}
}

func TestSearchSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("search:\n  provider: searxng\n  endpoint: http://searxng:8080/search\n  limit: 2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTHUB_SEARCH_PROXY", "socks5://proxy.example:1080")
	t.Setenv("AGENTHUB_SEARCH_LIMIT", "3")
	c, e := config.Load(path)
	if e != nil || c.Search.Limit != 3 || !c.Search.Summarize || c.Search.TimeoutSeconds != 12 {
		t.Fatal(e)
	}
	for _, proxy := range []string{"//host", "file:///test", "http://a:0", "https://proxy:8080/path", "socks5://a:99999", "http://host:abc"} {
		c.Search.Proxy = proxy
		if e := c.Validate(); e == nil {
			t.Error("bad proxy accepted")
		}
	}
	c.Search.Proxy = ""
	c.Search.Endpoint = "https://user:secret@example.org"
	if e := c.Validate(); e == nil || strings.Contains(e.Error(), "secret") {
		t.Fatal("unsafe endpoint")
	}
	c.Search.Provider = "brave"
	c.Search.APIKey = ""
	if c.Validate() == nil {
		t.Fatal("missing API key")
	}
}
