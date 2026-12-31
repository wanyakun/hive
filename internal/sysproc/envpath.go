package sysproc

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	hivePathMarkerStart  = "__HIVE_PATH_START__"
	hivePathMarkerEnd    = "__HIVE_PATH_END__"
	hiveProxyMarkerStart = "__HIVE_PROXY_START__"
	hiveProxyMarkerEnd   = "__HIVE_PROXY_END__"
)

var loginShellProxyEnvKeys = []string{
	"HTTP_PROXY",
	"HTTPS_PROXY",
	"ALL_PROXY",
	"NO_PROXY",
	"http_proxy",
	"https_proxy",
	"all_proxy",
	"no_proxy",
}

var (
	enrichedPathOnce  sync.Once
	enrichedPathVal   string
	enrichedProxyVals map[string]string
)

// ExtractMarkedPath extracts the `$PATH` payload enclosed between `__HIVE_PATH_START__` and
// `__HIVE_PATH_END__`, ignoring any interactive shell banner noise written by `.zshrc`.
func ExtractMarkedPath(raw string) (string, bool) {
	start := strings.Index(raw, hivePathMarkerStart)
	if start < 0 {
		return "", false
	}
	rest := raw[start+len(hivePathMarkerStart):]
	end := strings.Index(rest, hivePathMarkerEnd)
	if end < 0 {
		return "", false
	}
	val := strings.TrimSpace(rest[:end])
	if val == "" {
		return "", false
	}
	return val, true
}

// ExtractMarkedLoginEnv parses both `$PATH` and standard proxy variables captured from the
// user's login/interactive shell while ignoring any `.zshrc` banner output outside markers.
func ExtractMarkedLoginEnv(raw string) (string, map[string]string, bool) {
	pathVal, hasPath := ExtractMarkedPath(raw)
	proxies := make(map[string]string)
	if start := strings.Index(raw, hiveProxyMarkerStart); start >= 0 {
		rest := raw[start+len(hiveProxyMarkerStart):]
		if end := strings.Index(rest, hiveProxyMarkerEnd); end >= 0 {
			block := rest[:end]
			allowed := make(map[string]bool, len(loginShellProxyEnvKeys))
			for _, k := range loginShellProxyEnvKeys {
				allowed[k] = true
			}
			for _, line := range strings.Split(block, "\n") {
				line = strings.TrimSpace(line)
				if line == "" {
					continue
				}
				eq := strings.IndexByte(line, '=')
				if eq <= 0 {
					continue
				}
				k := strings.TrimSpace(line[:eq])
				v := strings.TrimSpace(line[eq+1:])
				if allowed[k] && v != "" {
					proxies[k] = v
				}
			}
		}
	}
	return pathVal, proxies, hasPath || len(proxies) > 0
}

func resolveLoginShellEnvUnix() (string, map[string]string) {
	shell := strings.TrimSpace(os.Getenv("SHELL"))
	if shell == "" {
		if runtime.GOOS == "darwin" {
			shell = "/bin/zsh"
		} else {
			shell = "/bin/bash"
		}
	}
	if _, err := os.Stat(shell); err != nil {
		for _, fallback := range []string{"/bin/zsh", "/bin/bash", "/bin/sh"} {
			if _, ferr := os.Stat(fallback); ferr == nil {
				shell = fallback
				break
			}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// Use `-lic` so both login profiles (`~/.zprofile`) and interactive RC files (`~/.zshrc`,
	// where NVM / fnm / Volta and user proxy env vars are initialized) are evaluated with a
	// strict 2s timeout and Stdin=nil so GUI startup can never block on interactive prompts.
	script := `printf '__HIVE_PATH_START__%s__HIVE_PATH_END____HIVE_PROXY_START__\nHTTP_PROXY=%s\nHTTPS_PROXY=%s\nALL_PROXY=%s\nNO_PROXY=%s\nhttp_proxy=%s\nhttps_proxy=%s\nall_proxy=%s\nno_proxy=%s\n__HIVE_PROXY_END__' "$PATH" "$HTTP_PROXY" "$HTTPS_PROXY" "$ALL_PROXY" "$NO_PROXY" "$http_proxy" "$https_proxy" "$all_proxy" "$no_proxy"`
	cmd := exec.CommandContext(ctx, shell, "-lic", script)
	cmd.Stdin = nil
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = nil
	SetHeadlessTurnProcessGroup(cmd)
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return KillProcessGroup(cmd.Process.Pid)
		}
		return nil
	}
	cmd.WaitDelay = 300 * time.Millisecond
	if err := cmd.Run(); err != nil && stdout.Len() == 0 {
		return "", nil
	}
	pathVal, proxies, _ := ExtractMarkedLoginEnv(stdout.String())
	return pathVal, proxies
}

// MergeEnrichedPathParts combines login-shell PATH entries, deterministic user/system CLI
// search directories (including NVM, Volta, Bun, Cargo, Go, Homebrew, ~/.local/bin), and
// existing process PATH entries in priority order without duplicates.
func MergeEnrichedPathParts(loginShellPath, currentPath, homeDir string) string {
	if runtime.GOOS == "windows" {
		if strings.TrimSpace(currentPath) != "" {
			return currentPath
		}
		return loginShellPath
	}

	var parts []string
	seen := make(map[string]struct{}, 32)
	pushDir := func(dir string, mustExist bool) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		if _, dup := seen[dir]; dup {
			return
		}
		if mustExist {
			fi, err := os.Stat(dir)
			if err != nil || !fi.IsDir() {
				return
			}
		}
		seen[dir] = struct{}{}
		parts = append(parts, dir)
	}

	// 1. User login/interactive shell PATH comes first (preserves active `nvm alias default`).
	for _, entry := range filepath.SplitList(loginShellPath) {
		pushDir(entry, true)
	}

	// 2. Deterministic user tool & version-manager directories under $HOME.
	if homeDir != "" {
		for _, rel := range []string{
			".local/bin",
			".volta/bin",
			".bun/bin",
			".cargo/bin",
			"go/bin",
			".npm-global/bin",
			".pnpm-global/bin",
			"Library/pnpm",
			".fnm/current/bin",
			".asdf/shims",
			".mise/shims",
			".pyenv/shims",
			"bin",
		} {
			pushDir(filepath.Join(homeDir, rel), true)
		}

		// Scan `~/.nvm/versions/node/*/bin` sorted newest version first as fallback when
		// `.zshrc` failed or timed out.
		nvmNodesDir := filepath.Join(homeDir, ".nvm", "versions", "node")
		if entries, err := os.ReadDir(nvmNodesDir); err == nil {
			var nvmBins []string
			for _, ent := range entries {
				if !ent.IsDir() {
					continue
				}
				binDir := filepath.Join(nvmNodesDir, ent.Name(), "bin")
				if fi, statErr := os.Stat(binDir); statErr == nil && fi.IsDir() {
					nvmBins = append(nvmBins, binDir)
				}
			}
			sort.Sort(sort.Reverse(sort.StringSlice(nvmBins)))
			for _, binDir := range nvmBins {
				pushDir(binDir, true)
			}
		}
	}

	// 3. Standard macOS/Linux system & Homebrew locations.
	for _, fixed := range []string{
		"/opt/homebrew/bin",
		"/opt/homebrew/sbin",
		"/usr/local/bin",
		"/usr/local/sbin",
		"/usr/bin",
		"/bin",
		"/usr/sbin",
		"/sbin",
	} {
		pushDir(fixed, true)
	}

	// 4. Preserve any remaining entries from the caller's existing PATH.
	for _, entry := range filepath.SplitList(currentPath) {
		pushDir(entry, false)
	}

	return strings.Join(parts, string(os.PathListSeparator))
}

// EnsureFastProcessPath immediately enriches PATH with deterministic local tool/NVM/Homebrew
// directories without spawning a login shell (~1ms). Suitable for CLI startup and daemon socket
// bootstrap so `hived` becomes reachable immediately while full login-shell env warms up async.
func EnsureFastProcessPath() string {
	if runtime.GOOS == "windows" {
		return os.Getenv("PATH")
	}
	homeDir, _ := os.UserHomeDir()
	fast := MergeEnrichedPathParts("", os.Getenv("PATH"), homeDir)
	if fast != "" {
		_ = os.Setenv("PATH", fast)
	}
	return fast
}

// ResolveEnrichedPath computes (once per process) a complete PATH containing the user's login
// shell PATH plus standard NVM/Homebrew/Cargo/Go/~/.local/bin directories, and captures any
// login-shell proxy variables so GUI-launched hived headless workers inherit proxy settings.
func ResolveEnrichedPath() string {
	enrichedPathOnce.Do(func() {
		if runtime.GOOS == "windows" {
			enrichedPathVal = os.Getenv("PATH")
			return
		}
		homeDir, _ := os.UserHomeDir()
		loginPath, proxies := resolveLoginShellEnvUnix()
		enrichedPathVal = MergeEnrichedPathParts(loginPath, os.Getenv("PATH"), homeDir)
		enrichedProxyVals = proxies
	})
	return enrichedPathVal
}

// EnsureEnrichedProcessPath enriches the current process's `PATH` (and missing login-shell proxy
// environment variables) so `exec.LookPath` and spawned headless workers discover NVM / Homebrew /
// `~/.local/bin` CLIs and reach external model APIs even when `hived` is launched by macOS GUI.
func EnsureEnrichedProcessPath() string {
	enriched := ResolveEnrichedPath()
	if enriched != "" && runtime.GOOS != "windows" {
		_ = os.Setenv("PATH", enriched)
	}
	if runtime.GOOS != "windows" {
		for k, v := range enrichedProxyVals {
			if strings.TrimSpace(v) != "" && strings.TrimSpace(os.Getenv(k)) == "" {
				_ = os.Setenv(k, v)
			}
		}
	}
	return enriched
}
