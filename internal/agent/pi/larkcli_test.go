package pi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEnsureLarkCLIConfigSkipsWithoutCredentials 守住「没有飞书凭据时静默跳过」。
//
// @remarks 本地冒烟与 CI 不该因为没有飞书凭据而启动失败。
func TestEnsureLarkCLIConfigSkipsWithoutCredentials(t *testing.T) {
	if err := EnsureLarkCLIConfig(context.Background(), "", ""); err != nil {
		t.Fatalf("无凭据应跳过，实际 %v", err)
	}
}

// TestEnsureLarkCLIConfigSkipsWhenBinaryMissing 守住「没装 lark-cli 不阻断启动」。
func TestEnsureLarkCLIConfigSkipsWhenBinaryMissing(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := EnsureLarkCLIConfig(context.Background(), "cli_x", "secret"); err != nil {
		t.Fatalf("缺少 lark-cli 时应跳过，实际 %v", err)
	}
}

// TestEnsureLarkCLIConfigRunsInit 守住「有凭据且未初始化时执行一次 init」。
//
// @remarks 用假 CLI 记录调用参数，同时确认凭据是从 stdin 传的
// （不出现在参数里，否则会暴露在进程列表）。
func TestEnsureLarkCLIConfigRunsInit(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(filepath.Join(home, ".lark-cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 假 CLI：把参数与 stdin 写入文件，并生成配置文件让函数认为成功。
	argsFile := filepath.Join(dir, "args.txt")
	bin := filepath.Join(dir, "lark-cli")
	script := "#!/bin/sh\n" +
		"echo \"$*\" > " + argsFile + "\n" +
		"cat > " + filepath.Join(dir, "stdin.txt") + "\n" +
		"printf '{}' > " + filepath.Join(home, ".lark-cli", "config.json") + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil { //nolint:gosec // 测试桩
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)

	if err := EnsureLarkCLIConfig(context.Background(), "cli_test", "s3cret"); err != nil {
		t.Fatalf("初始化失败: %v", err)
	}
	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("假 CLI 未被调用: %v", err)
	}
	got := string(args)
	if !strings.Contains(got, "--app-id cli_test") || !strings.Contains(got, "--app-secret-stdin") {
		t.Fatalf("调用参数不对: %s", got)
	}
	if strings.Contains(got, "s3cret") {
		t.Fatalf("凭据不得出现在命令行参数里: %s", got)
	}
	secret, err := os.ReadFile(filepath.Join(dir, "stdin.txt"))
	if err != nil || string(secret) != "s3cret" {
		t.Fatalf("凭据应通过 stdin 传入，实际 %q (%v)", string(secret), err)
	}
}

// TestEnsureLarkCLIConfigIdempotent 守住「已初始化就不再覆盖」。
func TestEnsureLarkCLIConfigIdempotent(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(filepath.Join(home, ".lark-cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".lark-cli", "config.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	argsFile := filepath.Join(dir, "args.txt")
	bin := filepath.Join(dir, "lark-cli")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho called > "+argsFile+"\n"), 0o755); err != nil { //nolint:gosec // 测试桩
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("HOME", home)

	if err := EnsureLarkCLIConfig(context.Background(), "cli_test", "s3cret"); err != nil {
		t.Fatalf("已初始化时应跳过: %v", err)
	}
	if _, err := os.Stat(argsFile); err == nil {
		t.Fatal("配置已存在时不应再调用 init（会覆盖人工改动）")
	}
}
