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
	hivePathMarkerStart = "__HIVE_PATH_START__"
	hivePathMarkerEnd   = "__HIVE_PATH_END__"
)

var (
	enrichedPathOnce sync.Once
	enrichedPathVal  string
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

func resolveLoginShellPathUnix() string {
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
	// where NVM / fnm / Volta initialize PATH) are evaluated, with Stdin=nil (/dev/null) and
	// a strict 2s timeout so GUI startup can never block on interactive prompts.
	cmd := exec.CommandContext(
		ctx,
		shell,
		"-lic",
		`printf '__HIVE_PATH_START__%s__HIVE_PATH_END__' "$PATH"`,
	)
	cmd.Stdin = nil
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = nil
	if err := cmd.Run(); err != nil && stdout.Len() == 0 {
		return ""
	}
	if extracted, ok := ExtractMarkedPath(stdout.String()); ok {
		return extracted
	}
	return ""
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

// ResolveEnrichedPath computes (once per process) a complete PATH containing the user's login
// shell PATH plus standard NVM/Homebrew/Cargo/Go/~/.local/bin directories.
func ResolveEnrichedPath() string {
	enrichedPathOnce.Do(func() {
		if runtime.GOOS == "windows" {
			enrichedPathVal = os.Getenv("PATH")
			return
		}
		homeDir, _ := os.UserHomeDir()
		loginPath := resolveLoginShellPathUnix()
		enrichedPathVal = MergeEnrichedPathParts(loginPath, os.Getenv("PATH"), homeDir)
	})
	return enrichedPathVal
}

// EnsureEnrichedProcessPath enriches the current process's `PATH` environment variable so
// `exec.LookPath` and spawned subprocesses discover NVM / Homebrew / `~/.local/bin` CLIs even
// when `hived` is launched by macOS GUI (`launchd` / `HiveDesktop` / MCP hosts).
func EnsureEnrichedProcessPath() string {
	enriched := ResolveEnrichedPath()
	if enriched != "" && runtime.GOOS != "windows" {
		_ = os.Setenv("PATH", enriched)
	}
	return enriched
}
