package modelcfg

import "testing"

// sampleConfig 构造一份两候选 + 视觉的样本配置。
func sampleConfig(apiKey string) Config {
	return Config{
		Version:   2,
		Providers: []Provider{{Name: "p", BaseURL: "https://gw/v1", APIKey: apiKey}},
		Models: []Model{
			{ID: "primary", Provider: "p", Model: "primary-model", Capabilities: []string{"text", "tools"}},
			{ID: "fallback", Provider: "p", Model: "fallback-model", Capabilities: []string{"text", "tools"}},
			{ID: "vision", Provider: "p", Model: "vision-model", Capabilities: []string{"text", "vision", "tools"}},
		},
		Routes: []Route{
			{Name: "main", Candidates: []string{"primary", "fallback"}},
			{Name: "vision", Candidates: []string{"vision"}},
		},
	}
}

func TestSampleConfigRoutes(t *testing.T) {
	cfg := sampleConfig("sk")
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	main, ok := cfg.Route("main")
	if !ok || len(main.Candidates) != 2 {
		t.Fatalf("main route = %+v", main)
	}
	vision, ok := cfg.Route("vision")
	if !ok || len(vision.Candidates) != 1 {
		t.Fatalf("vision route = %+v", vision)
	}
	// Primary 供卡片页脚与管理台概览使用，必须指向 main 的首个候选。
	model, provider, ok := cfg.Primary()
	if !ok || model.ID != "primary" || provider.Name != "p" {
		t.Fatalf("Primary = %+v %+v %v", model, provider, ok)
	}
}

func TestValidateRejectsUnknownCandidate(t *testing.T) {
	cfg := Config{Version: 2,
		Providers: []Provider{{Name: "p", BaseURL: "https://gw/v1"}},
		Models:    []Model{{ID: "m", Provider: "p", Model: "up"}},
		Routes:    []Route{{Name: "main", Candidates: []string{"missing"}}},
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("应拒绝不存在的候选")
	}
}

// TestHasCredentials 决定装配时是否退回回显执行器。
//
// @remarks 没配密钥时若仍走 pi + 模型网关，每次运行都会失败；本地冒烟和演示
// 应该能直接看到链路跑通。
func TestHasCredentials(t *testing.T) {
	if sampleConfig("sk-test").HasCredentials() {
		// 有密钥应判定为可用，这里反向断言避免写反。
	} else {
		t.Fatal("配了密钥应判定为有凭据")
	}
	if sampleConfig("").HasCredentials() {
		t.Fatal("空密钥不应判定为有凭据")
	}
	// 没有 main 线路（例如配置残缺）也应判定为无凭据。
	if (Config{Version: 2}).HasCredentials() {
		t.Fatal("缺少 main 线路不应判定为有凭据")
	}
	// 候选指向不存在的供应商。
	broken := Config{Version: 2,
		Models: []Model{{ID: "m", Provider: "missing"}},
		Routes: []Route{{Name: "main", Candidates: []string{"m"}}},
	}
	if broken.HasCredentials() {
		t.Fatal("供应商不存在不应判定为有凭据")
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir + "/settings.yaml")
	cfg := sampleConfig("sk")
	if err := store.Save(cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Providers) != 1 || loaded.Providers[0].APIKey != "sk" {
		t.Fatalf("loaded = %+v", loaded)
	}
}
