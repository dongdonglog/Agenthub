package pi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// EnsureLarkCLIConfig 用部署凭据初始化 lark-cli 的本地配置。
//
// @remarks lark-cli 不读环境变量里的 app 凭据，只认 $HOME/.lark-cli/config.json
// （appSecret 还会再加密一层）。而容器启动时我们只有 FEISHU_APP_ID/APP_SECRET，
// 所以这里在启动期做一次幂等初始化：配置已存在就跳过，不覆盖人工改动。
// 凭据走 stdin 传入，避免出现在进程列表里。
// 没有安装 lark-cli 时直接跳过——飞书技能是增强项，不该阻断主流程。
func EnsureLarkCLIConfig(ctx context.Context, appID, appSecret string) error {
	if strings.TrimSpace(appID) == "" || strings.TrimSpace(appSecret) == "" {
		return nil
	}
	bin, err := exec.LookPath("lark-cli")
	if err != nil {
		return nil // 没装 CLI，静默跳过
	}
	home := os.Getenv("HOME")
	if home == "" {
		return nil
	}
	cfgPath := filepath.Join(home, ".lark-cli", "config.json")
	if _, err := os.Stat(cfgPath); err == nil {
		return nil // 已初始化
	}

	cmd := exec.CommandContext(ctx, bin, "config", "init",
		"--app-id", appID, "--app-secret-stdin", "--brand", "feishu")
	cmd.Stdin = strings.NewReader(appSecret)
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	if err != nil {
		// 侧信道：只回显命令输出里的短片段，不含凭据本身
		tail := strings.TrimSpace(string(out))
		if len(tail) > 200 {
			tail = tail[:200]
		}
		return fmt.Errorf("初始化 lark-cli 失败: %w (%s)", err, tail)
	}
	if _, statErr := os.Stat(cfgPath); statErr != nil {
		return errors.New("lark-cli 初始化后仍未生成配置")
	}
	return nil
}
