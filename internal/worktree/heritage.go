package worktree

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wanyakun/hive/internal/memory"
	"github.com/wanyakun/hive/internal/store"
)

var commonUntrackedEnvFiles = []string{
	".env",
	".env.local",
	".env.development",
	".env.test",
	".env.preview",
	".env.prod",
	".env.production",
}

// EnsureLinkedSharedExcluded adds symlinked shared cache names (e.g. `/.venv`, `/node_modules`)
// to local git info/exclude so trailing-slash `.gitignore` rules (like `.venv/`) never leave
// symlinked cache entries showing up as untracked in `git status`.
func EnsureLinkedSharedExcluded(wtDir string, linked []string) {
	if len(linked) == 0 {
		return
	}
	pats := make([]string, 0, len(linked))
	for _, name := range linked {
		clean := strings.Trim(strings.TrimSpace(name), "/")
		if clean != "" {
			pats = append(pats, "/"+clean)
		}
	}
	_ = memory.EnsureLocalGitExcludePatterns(wtDir, pats)
}

// LinkGitIgnoredEnvFiles symlinks git-ignored local environment files (e.g. .env.local) from srcRepo
// into wtPath without ever touching tracked files or dirtying `git status`.
func LinkGitIgnoredEnvFiles(srcRepo, wtPath string) []string {
	normSrc, err := NormalizePath(srcRepo)
	if err != nil || normSrc == "" {
		return nil
	}
	normWT, err := NormalizePath(wtPath)
	if err != nil || normWT == "" {
		return nil
	}
	var linked []string
	for _, name := range commonUntrackedEnvFiles {
		srcFile := filepath.Join(normSrc, name)
		fi, serr := os.Stat(srcFile)
		if serr != nil || fi.IsDir() {
			continue
		}
		dstFile := filepath.Join(normWT, name)
		if _, lerr := os.Lstat(dstFile); lerr == nil {
			continue
		}
		// Only symlink files explicitly ignored by git in the source repository.
		if _, ignErr := runGit(normSrc, "check-ignore", "-q", name); ignErr != nil {
			continue
		}
		if err := os.Symlink(srcFile, dstFile); err == nil {
			linked = append(linked, name)
		}
	}
	return linked
}

// InferSourceProjectRoot derives the logical source project root for a Worktree creation request:
// - Single-repo worktree: the source repository's main root.
// - Multi-repo worktree: the common outer parent directory when all source repos share one.
func InferSourceProjectRoot(plans []RepoWorktreePlan, singleWorktree bool) string {
	if len(plans) == 0 {
		return ""
	}
	if singleWorktree {
		normSrc, err := NormalizePath(plans[0].SourcePath)
		if err != nil {
			return ""
		}
		if HasGitDir(normSrc) && IsGitRepo(normSrc) {
			if mainRepo, merr := ResolveMainRepoRoot(normSrc); merr == nil && mainRepo != "" {
				return mainRepo
			}
		}
		return normSrc
	}

	homeDir, _ := os.UserHomeDir()
	normHome, _ := NormalizePath(homeDir)

	parentCounts := map[string]int{}
	bestParent := ""
	bestCount := 0
	for _, p := range plans {
		normSrc, err := NormalizePath(p.SourcePath)
		if err != nil || normSrc == "" {
			continue
		}
		parent := filepath.Clean(filepath.Dir(normSrc))
		if parent == "" || parent == "/" || parent == "." || (normHome != "" && parent == normHome) {
			continue
		}
		parentCounts[parent]++
		if parentCounts[parent] > bestCount {
			bestCount = parentCounts[parent]
			bestParent = parent
		}
	}
	if bestCount >= 2 || (len(plans) == 1 && bestCount == 1) {
		return bestParent
	}
	return ""
}

// HeritageResult reports what workspace knowledge was backfilled and inherited into a derived Worktree project.
type HeritageResult struct {
	SourceProjectRoot     string
	BackfilledSourceAtlas bool
	LinkedFiles           []string
	GeneratedAgentsEntry  bool
}

// ApplyWorkspaceHeritage implements the zero-pollution Workspace Heritage Protocol when creating
// a single-repo or multi-repo Worktree project:
// 1. Auto-backfills L0 ATLAS.md on sourceProjectRoot if it does not yet exist.
// 2. Initializes empty MEMORY.md on sourceProjectRoot if absent so symlinks never dangle.
// 3. Writes origin.json and symlinks ATLAS.md & MEMORY.md into derivedProjectRoot/.hive/.
// 4. Copies .hive/roles/*.md and .hive.toml if present in sourceProjectRoot.
// 5. Adds `.hive/` to local git info/exclude (never modifies tracked .gitignore).
// 6. For non-Git multi-repo outer container directories, writes a concise root AGENTS.md pointer
//    when none exists so native Solo CLIs immediately inherit workspace topology on Turn 1.
func ApplyWorkspaceHeritage(
	sourceProjectRoot string,
	derivedProjectRoot string,
	singleWorktree bool,
	subRepos []store.SubRepoSpec,
) (*HeritageResult, error) {
	normDerived, err := NormalizePath(derivedProjectRoot)
	if err != nil || normDerived == "" {
		normDerived = filepath.Clean(strings.TrimSpace(derivedProjectRoot))
	}
	res := &HeritageResult{}

	normSource := ""
	if strings.TrimSpace(sourceProjectRoot) != "" {
		if ns, nerr := NormalizePath(sourceProjectRoot); nerr == nil {
			normSource = ns
		} else {
			normSource = filepath.Clean(strings.TrimSpace(sourceProjectRoot))
		}
	}
	res.SourceProjectRoot = normSource

	// If no distinct source project exists, build L0 Atlas directly on derivedProjectRoot.
	if normSource == "" || normSource == normDerived {
		if _, err := os.Stat(memory.AtlasPath(normDerived)); os.IsNotExist(err) {
			if _, berr := memory.BuildL0Atlas(normDerived, subRepos); berr == nil {
				res.BackfilledSourceAtlas = true
			}
		}
		_ = memory.EnsureLocalGitExclude(normDerived)
		if !singleWorktree && !HasGitDir(normDerived) {
			if ensureOuterAgentsEntry(normDerived) {
				res.GeneratedAgentsEntry = true
			}
		}
		return res, nil
	}

	// 1. Auto-backfill L0 Atlas on the source project if missing.
	srcAtlasPath := memory.AtlasPath(normSource)
	if _, err := os.Stat(srcAtlasPath); os.IsNotExist(err) {
		if _, berr := memory.BuildL0Atlas(normSource, nil); berr != nil {
			return res, fmt.Errorf("auto-backfill source atlas (%s): %w", normSource, berr)
		}
		res.BackfilledSourceAtlas = true
	}
	_ = memory.EnsureLocalGitExclude(normSource)

	// 2. Ensure source MEMORY.md exists so shared symlinks never dangle.
	srcMemPath := memory.MemoryPath(normSource)
	if _, err := os.Stat(srcMemPath); os.IsNotExist(err) {
		_, _ = memory.WriteMemory(normSource, "", 0)
		_ = memory.EnsureLocalGitExclude(normSource)
	}

	// 3. Provision derivedProjectRoot/.hive/ and origin.json.
	derivedHiveDir := filepath.Join(normDerived, ".hive")
	if err := os.MkdirAll(derivedHiveDir, 0o755); err != nil {
		return res, fmt.Errorf("mkdir derived .hive: %w", err)
	}
	origin := memory.OriginMeta{
		SourceProject: normSource,
		CreatedAt:     time.Now().Unix(),
	}
	if raw, merr := json.MarshalIndent(origin, "", "  "); merr == nil {
		_ = os.WriteFile(memory.OriginMetaPath(normDerived), append(raw, '\n'), 0o644)
	}

	// 4. Symlink shared ATLAS.md & MEMORY.md into derived .hive/.
	for _, pair := range [][2]string{
		{srcAtlasPath, memory.AtlasPath(normDerived)},
		{srcMemPath, memory.MemoryPath(normDerived)},
	} {
		src, dst := pair[0], pair[1]
		if _, serr := os.Stat(src); serr != nil {
			continue
		}
		if _, lerr := os.Lstat(dst); lerr == nil {
			continue
		}
		if err := os.Symlink(src, dst); err == nil {
			res.LinkedFiles = append(res.LinkedFiles, filepath.Base(dst))
		}
	}

	// 5. Copy role SOUL templates (.hive/roles/*.md) and .hive.toml if present in source.
	srcRolesDir := filepath.Join(normSource, ".hive", "roles")
	if entries, rerr := os.ReadDir(srcRolesDir); rerr == nil && len(entries) > 0 {
		dstRolesDir := filepath.Join(derivedHiveDir, "roles")
		if os.MkdirAll(dstRolesDir, 0o755) == nil {
			for _, ent := range entries {
				if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".md") {
					continue
				}
				dstFile := filepath.Join(dstRolesDir, ent.Name())
				if _, existsErr := os.Stat(dstFile); existsErr == nil {
					continue
				}
				if data, readErr := os.ReadFile(filepath.Join(srcRolesDir, ent.Name())); readErr == nil {
					_ = os.WriteFile(dstFile, data, 0o644)
				}
			}
		}
	}
	srcHiveToml := filepath.Join(normSource, ".hive.toml")
	dstHiveToml := filepath.Join(normDerived, ".hive.toml")
	if data, rerr := os.ReadFile(srcHiveToml); rerr == nil {
		if _, existsErr := os.Lstat(dstHiveToml); os.IsNotExist(existsErr) {
			_ = os.WriteFile(dstHiveToml, data, 0o644)
		}
	}

	// 6. Keep Git status 100% clean via local info/exclude on single-repo worktrees.
	_ = memory.EnsureLocalGitExclude(normDerived)

	// 7. For non-Git multi-repo outer container directories, generate a concise root AGENTS.md pointer
	//    so any native CLI started in Solo mode loads the workspace topology immediately.
	if !singleWorktree && !HasGitDir(normDerived) {
		if ensureOuterAgentsEntry(normDerived) {
			res.GeneratedAgentsEntry = true
		}
	}
	return res, nil
}

const outerAgentsEntryHeader = "# Workspace Context Entry (Hive Multi-Repo Workspace)"

func ensureOuterAgentsEntry(projectDir string) bool {
	agentsPath := filepath.Join(projectDir, "AGENTS.md")
	if _, err := os.Lstat(agentsPath); err == nil {
		return false
	}
	const content = outerAgentsEntryHeader + `

本目录是由 Hive 创建的多仓库复合工作区，已自动继承源项目拓扑与长期记忆：

1. **优先阅读工作区拓扑图谱**：开始跨模块检索前，先读取 [.hive/ATLAS.md](.hive/ATLAS.md) 了解各子仓库/子目录的职责边界、技术栈、文档入口与运行环境，避免盲搜无关仓库。
2. **查阅跨会话长期记忆**：如需了解历史架构决策与踩坑红线，请查阅 [.hive/MEMORY.md](.hive/MEMORY.md)。
3. **弹性并行分治准则**：
   - 局部明确改动（单目录且检索 <= 5 个文件）直接原地处理；
   - 跨 2 个及以上子仓库/子目录的未知定位或大日志排查，优先通过 MCP ` + "`hive_worker_spawn(workspace_mode=\"readonly\", lifecycle=\"ephemeral\")`" + ` 并发派出即用即毁只读探针汇总精简结论，严控主会话上下文体积防止超时与压缩失忆；
   - 互不重叠的多子仓/子目录修改任务，可按需派生绑定各自 ` + "`primary_repo`" + ` 或 ` + "`scope_path`" + ` 的临时 Worker 并行执行，完成后自动退役。
`
	if err := os.WriteFile(agentsPath, []byte(content), 0o644); err != nil {
		return false
	}
	return true
}
