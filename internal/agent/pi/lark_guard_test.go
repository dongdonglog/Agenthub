package pi

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// larkGuard 返回一个把真实二进制替换为记账脚本的护栏副本。
//
// @remarks 护栏是 shell 脚本，直接执行仓库里的那份会把调用转发给真正的
// lark-cli；测试里替换 REAL 指向一个只回显参数的桩，既能验证放行/拦截，
// 又不会碰网络。
func larkGuard(t *testing.T) (script string) {
	t.Helper()
	src := filepath.Join("..", "..", "..", "pi-package", "scripts", "lark-cli-guard.sh")
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("读取护栏脚本失败: %v", err)
	}
	dir := t.TempDir()
	stub := filepath.Join(dir, "lark-cli-real")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\necho \"REAL $*\"\n"), 0o755); err != nil { //nolint:gosec // 测试桩
		t.Fatal(err)
	}
	script = filepath.Join(dir, "lark-cli")
	body := strings.Replace(string(raw), `REAL="/usr/local/bin/lark-cli-real"`, `REAL="`+stub+`"`, 1)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil { //nolint:gosec // 测试桩
		t.Fatal(err)
	}
	return script
}

func runGuard(t *testing.T, script string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(script, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		var exitErr *exec.ExitError
		if ok := asExitError(err, &exitErr); ok {
			return exitErr.ExitCode(), string(out)
		}
		t.Fatalf("执行护栏失败: %v", err)
	}
	return 0, string(out)
}

func asExitError(err error, target **exec.ExitError) bool {
	if e, ok := err.(*exec.ExitError); ok {
		*target = e
		return true
	}
	return false
}

// TestLarkGuardAllowsReads 守住读操作不被误拦。
//
// @remarks 只读查询是数字同事的日常动作；一旦被拦，排查能力立刻退化。
func TestLarkGuardAllowsReads(t *testing.T) {
	script := larkGuard(t)
	cases := [][]string{
		{"docs", "+fetch", "--token", "abc"},
		{"wiki", "+node-list"},
		{"task", "+get-my-tasks"},
		{"im", "+chat-list"},
		{"im", "+message-search", "--q", "x"},
		{"base", "record-list"},
		{"drive", "+download"},
		{"sheets", "+read", "--range", "A1"},
	}
	for _, args := range cases {
		code, out := runGuard(t, script, args...)
		if code != 0 {
			t.Fatalf("%v 应放行，实际 exit=%d out=%s", args, code, out)
		}
		if !strings.Contains(out, "REAL") {
			t.Fatalf("%v 应转发给真实命令，实际 out=%s", args, out)
		}
	}
}

// TestLarkGuardAllowsDocTaskAndBaseWrites 守住「文档/任务/多维表格可写」这条策略。
func TestLarkGuardAllowsDocTaskAndBaseWrites(t *testing.T) {
	script := larkGuard(t)
	cases := [][]string{
		{"docs", "+create", "--title", "t"},
		{"doc", "document-create"},
		{"wiki", "+node-create"},
		{"markdown", "file-create"},
		{"task", "+create"},
		// 多维表格（base）：用户明确要求 pi 能写入表格数据
		{"base", "record-update", "--id", "1"},
		{"base", "+record-create"},
	}
	for _, args := range cases {
		code, out := runGuard(t, script, args...)
		if code != 0 {
			t.Fatalf("%v 应放行（文档/任务/表格可写），实际 exit=%d out=%s", args, code, out)
		}
	}
}

// TestLarkGuardBlocksOtherWrites 守住「其余域只读」。
//
// @remarks 直连 lark-cli 发消息会绕过 Go 侧的投递幂等与限流，
// 改多维表格/建群则绕过审批；这些必须在 CLI 层就拦住。
func TestLarkGuardBlocksOtherWrites(t *testing.T) {
	script := larkGuard(t)
	cases := [][]string{
		{"im", "+send", "--text", "hi"},
		{"im", "chat-create"},
		{"sheets", "+add-row"},
		{"sheets", "+batch-update"},
		{"calendar", "event-create"},
		{"drive", "file-delete"},
		{"contact", "user-create"},
	}
	for _, args := range cases {
		code, out := runGuard(t, script, args...)
		if code != 3 {
			t.Fatalf("%v 应被拦截（exit=3），实际 exit=%d out=%s", args, code, out)
		}
		if !strings.Contains(out, "已阻断") {
			t.Fatalf("%v 的拦截提示不明确: %s", args, out)
		}
		if strings.Contains(out, "REAL") {
			t.Fatalf("%v 被拦截后不得转发给真实命令", args)
		}
	}
}

// TestLarkGuardEmptyArgsPassThrough 守住无参数调用（如 --version）不被误判。
func TestLarkGuardEmptyArgsPassThrough(t *testing.T) {
	script := larkGuard(t)
	code, out := runGuard(t, script)
	if code != 0 || !strings.Contains(out, "REAL") {
		t.Fatalf("无参数应直接转发，实际 exit=%d out=%s", code, out)
	}
}
