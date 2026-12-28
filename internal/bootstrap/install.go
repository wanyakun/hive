package bootstrap

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/worktree"
)

// InstallOptions controls user-level installation of binary, global config, global skills, and MCP registrations.
type InstallOptions struct {
	Version        string
	SourceExe      string
	BinDir         string
	HiveHome       string
	AgentsHome     string
	SkipBinaryCopy bool
	SkipSkills     bool
	SkipMCP        bool
}

type BootstrapState struct {
	Version       string          `json:"version"`
	BinaryPath    string          `json:"binary_path"`
	SkillsDir     string          `json:"skills_dir"`
	MCPRegistered map[string]bool `json:"mcp_registered"`
	InstalledAt   int64           `json:"installed_at"`
}

type InstallReport struct {
	BinaryPath      string            `json:"binary_path"`
	BinaryInstalled bool              `json:"binary_installed"`
	ConfigPath      string            `json:"config_path"`
	ConfigCreated   bool              `json:"config_created"`
	SkillsInstalled []string          `json:"skills_installed"`
	MCPResults      map[string]string `json:"mcp_results"`
	InPATH          bool              `json:"in_path"`
}

type DoctorCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

type DoctorReport struct {
	Version string        `json:"version"`
	AllOK   bool          `json:"all_ok"`
	Checks  []DoctorCheck `json:"checks"`
}

func resolveBinDir(explicit string) (string, error) {
	if s := strings.TrimSpace(explicit); s != "" {
		return filepath.Abs(s)
	}
	if env := strings.TrimSpace(os.Getenv("HIVE_BIN_DIR")); env != "" {
		return filepath.Abs(env)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "bin"), nil
}

func resolveAgentsHome(explicit string) (string, error) {
	if s := strings.TrimSpace(explicit); s != "" {
		return filepath.Abs(s)
	}
	if env := strings.TrimSpace(os.Getenv("HIVE_AGENTS_HOME")); env != "" {
		return filepath.Abs(env)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".agents"), nil
}

// RunInstall performs a standalone user-level installation (no fragile symlinks to source build dirs):
// 1. Atomically installs a real standalone binary into BinDir (with macOS ad-hoc codesign to prevent arm64 SIGKILL).
// 2. Creates ~/.hive/config.toml if absent.
// 3. Installs global hive-{status,spawn,lock} skills into ~/.agents/skills/ (zero pollution in project repos).
// 4. Idempotently registers `hive mcp` with local `agy` and `codex` CLIs.
// 5. Records ~/.hive/state.json for <1ms subsequent auto-bootstrap fast-path.
func RunInstall(ctx context.Context, opts InstallOptions) (*InstallReport, error) {
	sourceExe := strings.TrimSpace(opts.SourceExe)
	if sourceExe == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("locate current hive binary: %w", err)
		}
		sourceExe = exe
	}
	normSource, _ := worktree.NormalizePath(sourceExe)
	if normSource == "" {
		normSource = sourceExe
	}

	var paths config.HomePaths
	if strings.TrimSpace(opts.HiveHome) != "" {
		absH, err := filepath.Abs(opts.HiveHome)
		if err != nil {
			return nil, err
		}
		paths = config.HomePathsFromRoot(absH)
	} else {
		var err error
		paths, err = config.ResolveHomePaths()
		if err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(paths.Root, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir %s: %w", paths.Root, err)
	}

	report := &InstallReport{
		BinaryPath: normSource,
		ConfigPath: paths.GlobalConfigPath,
		MCPResults: map[string]string{},
	}

	// 1. Standalone atomic binary install.
	if !opts.SkipBinaryCopy {
		binDir, err := resolveBinDir(opts.BinDir)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			return nil, fmt.Errorf("mkdir %s: %w", binDir, err)
		}
		targetBin := filepath.Join(binDir, "hive")
		normTarget, _ := worktree.NormalizePath(targetBin)
		if normTarget != normSource {
			if err := atomicInstallBinary(normSource, targetBin); err != nil {
				return nil, err
			}
			report.BinaryInstalled = true
		}
		report.BinaryPath = targetBin
		report.InPATH = dirInPATH(binDir)
	} else {
		report.InPATH = dirInPATH(filepath.Dir(normSource))
	}

	// 2. Global ~/.hive/config.toml (also seamlessly upgrades unmodified legacy default config or invalid default model ID)
	if existing, err := os.ReadFile(paths.GlobalConfigPath); os.IsNotExist(err) {
		if err := os.WriteFile(paths.GlobalConfigPath, []byte(config.RenderDefaultTOML()), 0o644); err != nil {
			return nil, fmt.Errorf("write global config %s: %w", paths.GlobalConfigPath, err)
		}
		report.ConfigCreated = true
	} else if err == nil {
		content := string(existing)
		if isUnmodifiedLegacyDefaultConfig(content) {
			if err := os.WriteFile(paths.GlobalConfigPath, []byte(config.RenderDefaultTOML()), 0o644); err != nil {
				return nil, fmt.Errorf("upgrade legacy default config %s: %w", paths.GlobalConfigPath, err)
			}
			report.ConfigCreated = true
		} else if strings.Contains(content, `model = "gemini-neon-high"`) {
			fixed := strings.ReplaceAll(content, `model = "gemini-neon-high"`, `model = ""`)
			if err := os.WriteFile(paths.GlobalConfigPath, []byte(fixed), 0o644); err != nil {
				return nil, fmt.Errorf("migrate legacy model in config %s: %w", paths.GlobalConfigPath, err)
			}
		}
	}

	// 3. Global ~/.agents/skills/hive-{status,spawn,lock}/SKILL.md
	agentsHome, err := resolveAgentsHome(opts.AgentsHome)
	if err != nil {
		return nil, err
	}
	skillsRoot := filepath.Join(agentsHome, "skills")
	if !opts.SkipSkills {
		for _, skillName := range []string{"hive-status", "hive-spawn", "hive-lock"} {
			skillPath := filepath.Join(skillsRoot, skillName, "SKILL.md")
			if err := os.MkdirAll(filepath.Dir(skillPath), 0o755); err != nil {
				return nil, fmt.Errorf("mkdir skill dir %s: %w", skillPath, err)
			}
			if err := os.WriteFile(skillPath, []byte(skillTemplates[skillName]), 0o644); err != nil {
				return nil, fmt.Errorf("write global skill %s: %w", skillPath, err)
			}
			report.SkillsInstalled = append(report.SkillsInstalled, skillPath)
		}
	}

	// 4. Idempotent MCP registration for agy & codex pointing to stable report.BinaryPath.
	mcpRegistered := map[string]bool{}
	if !opts.SkipMCP {
		if agyBin, err := exec.LookPath("agy"); err == nil {
			cmdCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			out, rerr := exec.CommandContext(cmdCtx, agyBin, "mcp", "add", "hive", report.BinaryPath, "mcp").CombinedOutput()
			cancel()
			if rerr == nil {
				mcpRegistered["agy"] = true
				report.MCPResults["agy"] = "registered (" + report.BinaryPath + " mcp)"
			} else {
				report.MCPResults["agy"] = fmt.Sprintf("skipped/error: %v (%s)", rerr, strings.TrimSpace(string(out)))
			}
		} else {
			report.MCPResults["agy"] = "not installed"
		}

		if codexBin, err := exec.LookPath("codex"); err == nil {
			// Remove stale entry first (ignore error if absent) so re-install updates binary path cleanly.
			rmCtx, rmCancel := context.WithTimeout(ctx, 5*time.Second)
			_ = exec.CommandContext(rmCtx, codexBin, "mcp", "remove", "hive").Run()
			rmCancel()

			addCtx, addCancel := context.WithTimeout(ctx, 10*time.Second)
			out, rerr := exec.CommandContext(addCtx, codexBin, "mcp", "add", "hive", "--", report.BinaryPath, "mcp").CombinedOutput()
			addCancel()
			if rerr == nil {
				mcpRegistered["codex"] = true
				report.MCPResults["codex"] = "registered (" + report.BinaryPath + " mcp)"
			} else {
				report.MCPResults["codex"] = fmt.Sprintf("skipped/error: %v (%s)", rerr, strings.TrimSpace(string(out)))
			}
		} else {
			report.MCPResults["codex"] = "not installed"
		}
	}

	// 5. Persist state.json so subsequent `hive` startups skip auto-bootstrap in <1ms.
	state := BootstrapState{
		Version:       opts.Version,
		BinaryPath:    report.BinaryPath,
		SkillsDir:     skillsRoot,
		MCPRegistered: mcpRegistered,
		InstalledAt:   time.Now().Unix(),
	}
	if b, err := json.MarshalIndent(state, "", "  "); err == nil {
		_ = os.WriteFile(paths.StatePath, b, 0o644)
	}

	return report, nil
}

// atomicInstallBinary copies src into a fresh inode in dst's directory, re-signs on macOS arm64,
// unlinks any old dst inode, and renames atomically (prevents macOS Apple Silicon SIGKILL on overwrite).
func atomicInstallBinary(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open source binary %s: %w", src, err)
	}
	defer in.Close()

	tmpPath := fmt.Sprintf("%s.tmp.%d", dst, os.Getpid())
	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return fmt.Errorf("create temp binary %s: %w", tmpPath, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("copy binary to %s: %w", tmpPath, err)
	}
	if err := out.Chmod(0o755); err != nil {
		_ = out.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	if runtime.GOOS == "darwin" {
		if codesign, err := exec.LookPath("codesign"); err == nil {
			_ = exec.Command(codesign, "--force", "--sign", "-", tmpPath).Run()
		}
	}

	// Remove old binary inode before rename so macOS vnode signature cache never collides.
	_ = os.Remove(dst)
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("install binary %s -> %s: %w", tmpPath, dst, err)
	}
	return nil
}

// EnsureAutoBootstrapped silently initializes global config, global skills, and MCP on first run (<1ms fast-path thereafter).
func EnsureAutoBootstrapped(ctx context.Context, version string) {
	paths, err := config.ResolveHomePaths()
	if err != nil {
		return
	}
	if _, err := os.Stat(paths.StatePath); err == nil {
		return
	}
	bootCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, _ = RunInstall(bootCtx, InstallOptions{
		Version:        version,
		SkipBinaryCopy: true,
	})
}

// RunDoctor checks binary installation, global config, hived daemon, global skills, and agy/codex MCP readiness.
func RunDoctor(ctx context.Context, version string) (*DoctorReport, error) {
	rep := &DoctorReport{Version: version, AllOK: true}
	add := func(name string, ok bool, detail string) {
		if !ok {
			rep.AllOK = false
		}
		rep.Checks = append(rep.Checks, DoctorCheck{Name: name, OK: ok, Detail: detail})
	}

	exe, err := os.Executable()
	if err != nil {
		add("hive 二进制", false, err.Error())
	} else {
		fi, lerr := os.Lstat(exe)
		isSymlink := lerr == nil && fi.Mode()&os.ModeSymlink != 0
		inPath := dirInPATH(filepath.Dir(exe))
		if isSymlink {
			add("hive 二进制", false, fmt.Sprintf("%s 是软链接，建议运行 `make install` 或 `hive install` 安装为独立实体文件", exe))
		} else {
			pathNote := "已在 PATH 中"
			if !inPath {
				pathNote = fmt.Sprintf("目录 %s 尚未加入 PATH", filepath.Dir(exe))
			}
			add("hive 二进制", inPath, fmt.Sprintf("%s（独立实体文件，%s）", exe, pathNote))
		}
	}

	paths, err := config.ResolveHomePaths()
	if err != nil {
		add("全局目录 HIVE_HOME", false, err.Error())
	} else {
		_, cfgErr := os.Stat(paths.GlobalConfigPath)
		add("全局配置 config.toml", cfgErr == nil, paths.GlobalConfigPath)

		client := daemon.NewClient(paths)
		if err := client.EnsureRunning(ctx); err != nil {
			add("守护进程 hived", false, err.Error())
		} else {
			var ping daemon.PingResult
			if err := client.Call(ctx, "daemon.ping", nil, &ping); err != nil {
				add("守护进程 hived", false, err.Error())
			} else {
				add("守护进程 hived", true, fmt.Sprintf("PID=%d, Socket=%s", ping.PID, ping.SocketPath))
			}
		}
	}

	agentsHome, err := resolveAgentsHome("")
	if err != nil {
		add("全局技能 ~/.agents/skills", false, err.Error())
	} else {
		missing := []string{}
		for _, name := range []string{"hive-status", "hive-spawn", "hive-lock"} {
			p := filepath.Join(agentsHome, "skills", name, "SKILL.md")
			if _, statErr := os.Stat(p); statErr != nil {
				missing = append(missing, name)
			}
		}
		if len(missing) == 0 {
			add("全局技能 ~/.agents/skills", true, filepath.Join(agentsHome, "skills", "hive-{status,spawn,lock}"))
		} else {
			add("全局技能 ~/.agents/skills", false, fmt.Sprintf("缺少 %v（运行 `hive install` 自动修复）", missing))
		}
	}

	mcpStatus := CheckMCPRegistration()
	for _, drv := range []string{"agy", "codex"} {
		bin, lerr := exec.LookPath(drv)
		if lerr != nil {
			// Optional driver not installed: informational OK.
			add(drv+" CLI & MCP", true, "未安装 "+drv+"（可选）")
			continue
		}
		if mcpStatus[drv] {
			add(drv+" CLI & MCP", true, fmt.Sprintf("%s（已注册 hive MCP）", bin))
		} else {
			add(drv+" CLI & MCP", false, fmt.Sprintf("%s（未检测到 hive MCP，运行 `hive install` 自动注册）", bin))
		}
	}

	return rep, nil
}

func dirInPATH(dir string) bool {
	normDir, err := worktree.NormalizePath(dir)
	if err != nil {
		normDir = filepath.Clean(dir)
	}
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		normEntry, err := worktree.NormalizePath(entry)
		if err != nil {
			normEntry = filepath.Clean(entry)
		}
		if normEntry == normDir {
			return true
		}
	}
	return false
}

func isUnmodifiedLegacyDefaultConfig(content string) bool {
	return strings.Contains(content, "# 新建 Hive Session 时默认实例化的成员编制模板") &&
		strings.Contains(content, "\n[[roster_template]]\nname = \"gpt\"") &&
		strings.Contains(content, "\n[[roster_template]]\nname = \"verifier\"") &&
		strings.Contains(content, "pre_patch_cmd = \"\"")
}
