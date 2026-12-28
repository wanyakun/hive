package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/spf13/cobra"

	"github.com/wanyakun/hive/internal/bootstrap"
	"github.com/wanyakun/hive/internal/config"
)

func newDesktopCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "desktop",
		Aliases: []string{"ui", "app"},
		Short:   "启动原生跨平台桌面工作台（Rust GPUI + alacritty_terminal + hive-pty-host + 按需局部 wry WebView）",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			bootstrap.EnsureAutoBootstrapped(ctx, Version)

			client, err := ensureClient(ctx)
			if err != nil {
				return err
			}
			paths, err := config.ResolveHomePaths()
			if err != nil {
				return err
			}

			sid := ""
			if sel := currentSelector(""); sel != "" {
				sess, rerr := resolveSession(ctx, client, sel)
				if rerr != nil {
					return rerr
				}
				sid = sess.ID
			} else if sess, rerr := resolveSession(ctx, client, ""); rerr == nil && sess != nil {
				sid = sess.ID
			}

			launcher, err := launchNativeDesktop(paths.Root, sid)
			if err != nil {
				return err
			}

			if flagJSON {
				return printJSON(map[string]any{
					"opened":     true,
					"launcher":   launcher,
					"hive_home":  paths.Root,
					"session_id": sid,
				})
			}
			fmt.Printf("已启动 Hive Desktop 原生工作台 (%s)：\n  HIVE_HOME: %s\n", launcher, paths.Root)
			if sid != "" {
				fmt.Printf("  会话: %s\n", sid)
			}
			fmt.Println("提示: 关闭桌面窗口不会中断后台 hived 与托管终端会话，再次打开即可零中断恢复现场。")
			return nil
		},
	}

	return cmd
}

func launchNativeDesktop(hiveHome, sessionID string) (string, error) {
	home, _ := os.UserHomeDir()
	exePath, _ := os.Executable()
	exeDir := filepath.Dir(exePath)

	env := append(os.Environ(), "HIVE_HOME="+hiveHome)
	if sessionID != "" {
		env = append(env, "HIVE_SESSION_ID="+sessionID)
	}

	if runtime.GOOS == "darwin" {
		appCandidates := []string{
			filepath.Join(home, "Applications", "Hive.app"),
			"/Applications/Hive.app",
			filepath.Join(exeDir, "Hive.app"),
			filepath.Join(exeDir, "..", "bin", "Hive.app"),
		}
		for _, appPath := range appCandidates {
			if st, err := os.Stat(appPath); err == nil && st.IsDir() {
				openArgs := []string{"-a", appPath}
				if sessionID != "" {
					openArgs = append(openArgs, "--args", "--session", sessionID)
				}
				c := exec.Command("open", openArgs...)
				c.Env = env
				if err := c.Run(); err != nil {
					return "", fmt.Errorf("通过 open 启动 %s 失败: %w", appPath, err)
				}
				return appPath, nil
			}
		}
	}

	binCandidates := []string{
		filepath.Join(exeDir, "hive-desktop"),
		filepath.Join(home, ".local", "bin", "hive-desktop"),
	}
	if p, err := exec.LookPath("hive-desktop"); err == nil && p != "" {
		binCandidates = append(binCandidates, p)
	}
	for _, binPath := range binCandidates {
		if st, err := os.Stat(binPath); err == nil && !st.IsDir() {
			var launchArgs []string
			if sessionID != "" {
				launchArgs = append(launchArgs, "--session", sessionID)
			}
			c := exec.Command(binPath, launchArgs...)
			c.Env = env
			if err := c.Start(); err != nil {
				return "", fmt.Errorf("启动 %s 失败: %w", binPath, err)
			}
			return binPath, nil
		}
	}

	return "", fmt.Errorf("未找到已安装的 Hive Desktop（请先运行 `bash scripts/build-macos-app.sh` 或从 GitHub Releases 安装 Hive.app）")
}
