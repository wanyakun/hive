package bootstrap

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/gate"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/sysproc"
)

var codexNoDaemonCache sync.Map

// codexSupportsNoDaemon probes (and caches per binary path) whether the installed `codex` CLI
// supports `--no-daemon`, allowing interactive Hive attach commands to bypass any wedged global
// `~/.codex/app-server-control/app-server-control.sock` daemon.
func codexSupportsNoDaemon(bin string) bool {
	trimmed := strings.TrimSpace(bin)
	if trimmed == "" {
		return false
	}
	resolved, err := exec.LookPath(trimmed)
	if err != nil {
		return false
	}
	if cached, ok := codexNoDaemonCache.Load(resolved); ok {
		return cached.(bool)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	out, _ := exec.CommandContext(ctx, resolved, "--help").CombinedOutput()
	supported := strings.Contains(string(out), "--no-daemon")
	codexNoDaemonCache.Store(resolved, supported)
	return supported
}

// BuildCoordCommand constructs the native CLI argv and working directory to launch or resume @coord.
func BuildCoordCommand(sess store.Session, coord store.Member) ([]string, string, error) {
	workDir := sess.RepoRoot
	model := strings.TrimSpace(coord.Model)
	nativeID := strings.TrimSpace(coord.NativeSessionID)
	extraDirs := sess.EffectiveExtraDirs(workDir)
	isSolo := sess.IsSolo()

	switch coord.Driver {
	case "agy":
		bin := driver.ResolveDriverBinary("agy", "HIVE_AGY_BIN")
		var args []string
		if nativeID != "" {
			args = []string{bin, "--resume", nativeID}
		} else if !isSolo {
			args = []string{bin, "--prompt-interactive", driver.BuildCoordBootstrapPrompt(sess, coord)}
		} else {
			args = []string{bin}
		}
		if model != "" {
			args = append(args, "--model", model)
		}
		for _, d := range extraDirs {
			args = append(args, "--add-dir", d)
		}
		return args, workDir, nil

	case "codex":
		bin := driver.ResolveDriverBinary("codex", "HIVE_CODEX_BIN")
		args := []string{bin}
		if codexSupportsNoDaemon(bin) {
			args = append(args, "--no-daemon")
		}
		if nativeID != "" {
			args = append(args, "resume", "--include-non-interactive")
			if workDir != "" {
				args = append(args, "-C", workDir)
			}
			for _, d := range extraDirs {
				args = append(args, "--add-dir", d)
			}
			if model != "" {
				args = append(args, "-m", model)
			}
			args = append(args, nativeID)
		} else {
			if workDir != "" {
				args = append(args, "-C", workDir)
			}
			for _, d := range extraDirs {
				args = append(args, "--add-dir", d)
			}
			if model != "" {
				args = append(args, "-m", model)
			}
			if !isSolo {
				args = append(args, driver.BuildCoordBootstrapPrompt(sess, coord))
			}
		}
		return args, workDir, nil

	case "claude":
		bin := driver.ResolveDriverBinary("claude", "HIVE_CLAUDE_BIN")
		args := []string{bin}
		if nativeID != "" {
			args = append(args, "--resume", nativeID)
		}
		if model != "" {
			args = append(args, "--model", model)
		}
		for _, d := range extraDirs {
			args = append(args, "--add-dir", d)
		}
		if nativeID == "" && !isSolo {
			args = append(args, driver.BuildCoordBootstrapPrompt(sess, coord))
		}
		return args, workDir, nil

	default:
		return nil, "", fmt.Errorf("unsupported coordinator driver %q", coord.Driver)
	}
}

// BuildAttachCommand constructs the native CLI argv and working directory to interactively open/attach a member.
func BuildAttachCommand(sess store.Session, m store.Member) ([]string, string, error) {
	workDir := gate.ResolveMemberWorkDir(sess.RepoRoot, &m)
	model := strings.TrimSpace(m.Model)
	nativeID := strings.TrimSpace(m.NativeSessionID)
	extraDirs := sess.EffectiveExtraDirs(workDir)

	switch m.Driver {
	case "agy":
		bin := driver.ResolveDriverBinary("agy", "HIVE_AGY_BIN")
		args := []string{bin}
		if nativeID != "" {
			args = append(args, "--resume", nativeID)
		}
		if model != "" {
			args = append(args, "--model", model)
		}
		for _, d := range extraDirs {
			args = append(args, "--add-dir", d)
		}
		return args, workDir, nil

	case "codex":
		bin := driver.ResolveDriverBinary("codex", "HIVE_CODEX_BIN")
		args := []string{bin}
		if codexSupportsNoDaemon(bin) {
			args = append(args, "--no-daemon")
		}
		if nativeID != "" {
			args = append(args, "resume", "--include-non-interactive")
			if workDir != "" {
				args = append(args, "-C", workDir)
			}
			for _, d := range extraDirs {
				args = append(args, "--add-dir", d)
			}
			if model != "" {
				args = append(args, "-m", model)
			}
			args = append(args, nativeID)
		} else {
			if workDir != "" {
				args = append(args, "-C", workDir)
			}
			for _, d := range extraDirs {
				args = append(args, "--add-dir", d)
			}
			if model != "" {
				args = append(args, "-m", model)
			}
		}
		return args, workDir, nil

	case "claude":
		bin := driver.ResolveDriverBinary("claude", "HIVE_CLAUDE_BIN")
		args := []string{bin}
		if nativeID != "" {
			args = append(args, "--resume", nativeID)
		}
		if model != "" {
			args = append(args, "--model", model)
		}
		for _, d := range extraDirs {
			args = append(args, "--add-dir", d)
		}
		return args, workDir, nil

	default:
		return nil, "", fmt.Errorf("unsupported member driver %q", m.Driver)
	}
}

// ExecInteractive replaces the current process with argv in workDir using syscall.Exec.
func ExecInteractive(argv []string, workDir string) error {
	if len(argv) == 0 {
		return fmt.Errorf("empty command")
	}
	binPath, err := exec.LookPath(argv[0])
	if err != nil {
		return fmt.Errorf("找不到可执行文件 %q（请确认已安装并在 PATH 中）: %w", argv[0], err)
	}
	if workDir != "" {
		if err := os.Chdir(workDir); err != nil {
			return fmt.Errorf("chdir %s: %w", workDir, err)
		}
	}
	return sysproc.ExecReplace(binPath, argv, os.Environ())
}

// RunInteractive runs argv as a foreground interactive child process (preserving TTY) so caller can run cleanup on exit.
func RunInteractive(argv []string, workDir string) error {
	return RunInteractiveWithEnv(argv, workDir, nil)
}

// RunInteractiveWithEnv runs argv as a foreground interactive child process with overridden environment variables.
func RunInteractiveWithEnv(argv []string, workDir string, extraEnv map[string]string) error {
	if len(argv) == 0 {
		return fmt.Errorf("empty command")
	}
	binPath, err := exec.LookPath(argv[0])
	if err != nil {
		return fmt.Errorf("找不到可执行文件 %q: %w", argv[0], err)
	}
	cmd := exec.Command(binPath, argv[1:]...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	if len(extraEnv) > 0 {
		cmd.Env = mergeEnv(os.Environ(), extraEnv)
	}
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func mergeEnv(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			if _, ok := overrides[kv[:idx]]; ok {
				continue
			}
		}
		out = append(out, kv)
	}
	for k, v := range overrides {
		if strings.TrimSpace(k) != "" {
			out = append(out, k+"="+v)
		}
	}
	return out
}

// InstallMCPCommands returns the exact commands to register `hive mcp` with agy and/or codex.
func InstallMCPCommands(hiveBin, targetDriver string) ([][]string, error) {
	if strings.TrimSpace(hiveBin) == "" {
		exe, err := os.Executable()
		if err != nil {
			hiveBin = "hive"
		} else {
			hiveBin = exe
		}
	}
	switch strings.ToLower(strings.TrimSpace(targetDriver)) {
	case "", "all":
		return [][]string{
			{"agy", "mcp", "add", "hive", hiveBin, "mcp"},
			{"codex", "mcp", "add", "hive", "--", hiveBin, "mcp"},
		}, nil
	case "agy":
		return [][]string{
			{"agy", "mcp", "add", "hive", hiveBin, "mcp"},
		}, nil
	case "codex":
		return [][]string{
			{"codex", "mcp", "add", "hive", "--", hiveBin, "mcp"},
		}, nil
	case "claude":
		return [][]string{
			{"claude", "mcp", "add", "hive", "--", hiveBin, "mcp"},
		}, nil
	default:
		return nil, fmt.Errorf("unsupported driver %q (allowed: agy, codex, claude, all)", targetDriver)
	}
}

// CheckMCPRegistration inspects whether agy and codex already list a "hive" MCP server (bounded timeout).
func CheckMCPRegistration() map[string]bool {
	status := map[string]bool{"agy": false, "codex": false}
	checkOne := func(binName string) bool {
		bin, err := exec.LookPath(binName)
		if err != nil {
			return false
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, bin, "mcp", "list").CombinedOutput()
		if err != nil {
			return false
		}
		return strings.Contains(strings.ToLower(string(out)), "hive")
	}
	status["agy"] = checkOne("agy")
	status["codex"] = checkOne("codex")
	return status
}
