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
			if EnsureOuterAgentsEntry(normDerived) {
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

	// 7. For non-Git multi-repo outer container directories, generate/upgrade concise root
	//    AGENTS.md + CLAUDE.md pointers so any native CLI started in Solo mode loads the
	//    workspace topology and elastic delegation contract on Turn 1.
	if !singleWorktree && !HasGitDir(normDerived) {
		if EnsureOuterAgentsEntry(normDerived) {
			res.GeneratedAgentsEntry = true
		}
	}
	return res, nil
}

// OuterAgentsEntryHeader is the stable Hive-owned header used to identify and safely
// upgrade or clean up Hive-generated outer workspace entry files without touching user files.
const OuterAgentsEntryHeader = "# Workspace Context Entry (Hive Multi-Repo Workspace)"

const outerAgentsEntryBody = OuterAgentsEntryHeader + `

本目录是由 Hive 管理的多仓库 / 多目录复合工作区，已配置工作区拓扑索引与弹性协作准则：

1. **首轮必读拓扑图谱（Turn 1 路由）**：开始任何跨模块检索前，**必须先读取 [.hive/ATLAS.md](.hive/ATLAS.md)**，掌握各子仓/子目录的职责边界、技术栈、测试脚本与本地运行环境（` + "`.venv`" + ` / ` + "`venv`" + ` / ` + "`node_modules`" + `），再按图索骥查阅对应子目录的 ` + "`AGENTS.md`" + ` / ` + "`CLAUDE.md`" + `；严禁盲扫无关仓库或满盘 ` + "`find`" + ` 搜寻 Python/构建环境。
2. **查阅跨会话长期记忆**：如需核查历史架构决策与踩坑红线，请查阅 [.hive/MEMORY.md](.hive/MEMORY.md)。
3. **硬性「反温水煮青蛙（Anti-Creep）」爬坡熔断阈值（满足任一条立即触发）**：
   即使初始报错看似指向单个文件，一旦排查过程触发以下任一客观条件，**必须立刻停止主上下文串行深挖**，转为并行只读子探针扇出：
   - **跨界阈值**：检索跨入 **第 2 个及以上** 子仓库或独立业务子目录；
   - **考古阈值**：需要回溯对比 **超过 3 条** ` + "`git log -p`" + ` / ` + "`git diff`" + ` 核查历史分支状态；
   - **体积阈值**：单轮定位累计读取 **超过 8 个文件** 仍未闭合根因。
4. **双层弹性探针协同（主上下文稳控在 < 60K 低熵区间，杜绝长上下文超时）**：
   - **优先层 · 宿主原生同步子探针（如 ` + "`invoke_subagent(research)`" + ` / 原生子任务）**：规划（Plan Mode）与代码定位阶段**首选**！单轮并行派出多个只读探针分仓核查（例如探针 A 查客户端调用链与测试脚本、探针 B 查服务端产物链路与测试入口），要求每个探针仅回传 ` + "`< 1200 字`" + ` 带 ` + "`path:line`" + ` 的精简结构化结论，在同轮内同步收敛。
   - **隔离层 · Hive 即用即毁 Worker（MCP ` + "`hive_worker_spawn`" + `）**：需要跨子仓独立编译/跑重型单测、异构驱动交叉审校或按 ` + "`primary_repo`" + ` / ` + "`scope_path`" + ` 并行分片改码时，调用 ` + "`hive_worker_spawn(workspace=\"readonly\"|\"worktree\"|\"scoped_dir\", lifecycle=\"ephemeral\", wait=true)`" + `；设置 ` + "`wait=true`" + ` 会在单次工具调用内同步阻塞等待该临时 Worker 完成并直接返回其 ` + "`deliverables`" + ` 汇报（随后自动退役释放配额）。
`

// EnsureOuterAgentsEntry idempotently creates or upgrades Hive-owned root AGENTS.md and
// CLAUDE.md entry files on a non-Git outer container directory, never overwriting user-authored files.
func EnsureOuterAgentsEntry(projectDir string) bool {
	if strings.TrimSpace(projectDir) == "" || HasGitDir(projectDir) {
		return false
	}
	changed := false
	for _, filename := range []string{"AGENTS.md", "CLAUDE.md"} {
		target := filepath.Join(projectDir, filename)
		existing, err := os.ReadFile(target)
		if err == nil {
			// Respect user-authored files that do not carry Hive's managed header.
			if !strings.HasPrefix(string(existing), OuterAgentsEntryHeader) {
				continue
			}
			if string(existing) == outerAgentsEntryBody {
				continue
			}
		} else if !os.IsNotExist(err) {
			continue
		}
		if werr := os.WriteFile(target, []byte(outerAgentsEntryBody), 0o644); werr == nil {
			changed = true
		}
	}
	return changed
}

// HeritageBackfillResult summarizes what environment symlinks, metadata, and entry files were
// backfilled on an existing single-repo, multi-repo worktree, or multi-folder workspace.
type HeritageBackfillResult struct {
	SourceProjectRoot string              `json:"source_project_root,omitempty"`
	LinkedShared      map[string][]string `json:"linked_shared,omitempty"`
	LinkedEnv         map[string][]string `json:"linked_env,omitempty"`
	UpdatedOuterEntry bool                `json:"updated_outer_entry,omitempty"`
}

// BackfillExistingWorkspaceHeritage idempotently repairs legacy derived worktrees and existing
// multi-repo / multi-folder workspaces with zero git pollution:
// 1. For each linked Git worktree unit, resolves its canonical main repository via git common-dir
//    and backfills missing shared cache symlinks (.venv, venv, node_modules) + git-ignored .env*
//    files while adding them to local git info/exclude.
// 2. Infers/persists .hive/origin.json and symlinks missing MEMORY.md / copies roles & .hive.toml.
// 3. Ensures non-Git multi-unit outer container directories have up-to-date root AGENTS.md + CLAUDE.md.
func BackfillExistingWorkspaceHeritage(
	projectRoot string,
	subRepos []store.SubRepoSpec,
	sharedDirs []string,
) (*HeritageBackfillResult, error) {
	normRoot, err := NormalizePath(projectRoot)
	if err != nil || normRoot == "" {
		normRoot = filepath.Clean(strings.TrimSpace(projectRoot))
	}
	if normRoot == "" {
		return nil, fmt.Errorf("projectRoot must not be empty")
	}
	fi, err := os.Stat(normRoot)
	if err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("工作区目录不存在: %s", normRoot)
	}

	effShared := sharedDirs
	if len(effShared) == 0 {
		effShared = []string{".venv", "venv", "node_modules"}
	}

	res := &HeritageBackfillResult{
		LinkedShared: map[string][]string{},
		LinkedEnv:    map[string][]string{},
	}

	rootHasGit := HasGitDir(normRoot)
	var gitUnits []string
	var plainUnitCount int
	seenUnits := map[string]bool{}
	addGitUnit := func(p string) {
		cp := filepath.Clean(strings.TrimSpace(p))
		if cp == "" || seenUnits[cp] {
			return
		}
		if st, serr := os.Stat(cp); serr != nil || !st.IsDir() {
			return
		}
		if HasGitDir(cp) {
			seenUnits[cp] = true
			gitUnits = append(gitUnits, cp)
		}
	}

	if len(subRepos) > 0 {
		for _, sr := range subRepos {
			eff := strings.TrimSpace(sr.EffectivePath)
			if eff == "" {
				eff = strings.TrimSpace(sr.Path)
			}
			addGitUnit(eff)
		}
	} else if rootHasGit {
		addGitUnit(normRoot)
	} else {
		if entries, rerr := os.ReadDir(normRoot); rerr == nil {
			for _, ent := range entries {
				name := ent.Name()
				if name == "" || strings.HasPrefix(name, ".") || ignoredChildDirs[strings.ToLower(name)] {
					continue
				}
				childPath := filepath.Join(normRoot, name)
				if st, serr := os.Stat(childPath); serr != nil || !st.IsDir() {
					continue
				}
				if HasGitDir(childPath) {
					addGitUnit(childPath)
				} else {
					plainUnitCount++
				}
			}
		}
	}

	homeDir, _ := os.UserHomeDir()
	normHome, _ := NormalizePath(homeDir)
	parentVotes := map[string]int{}
	bestParent := ""
	bestVotes := 0
	singleMainRepo := ""

	for _, unitDir := range gitUnits {
		gitEntry := filepath.Join(unitDir, ".git")
		gfi, lerr := os.Lstat(gitEntry)
		if lerr != nil || gfi.IsDir() {
			// Only linked worktrees have a `.git` file pointing back to their main repo.
			continue
		}
		mainRepo, merr := ResolveMainRepoRoot(unitDir)
		if merr != nil || mainRepo == "" || mainRepo == unitDir {
			continue
		}
		if len(gitUnits) == 1 && rootHasGit {
			singleMainRepo = mainRepo
		} else {
			parent := filepath.Clean(filepath.Dir(mainRepo))
			if parent != "" && parent != "/" && parent != "." && (normHome == "" || parent != normHome) {
				parentVotes[parent]++
				if parentVotes[parent] > bestVotes {
					bestVotes = parentVotes[parent]
					bestParent = parent
				}
			}
		}
		if linked, linkErr := LinkSharedDirs(mainRepo, unitDir, effShared); linkErr == nil && len(linked) > 0 {
			EnsureLinkedSharedExcluded(unitDir, linked)
			res.LinkedShared[filepath.Base(unitDir)] = linked
		}
		if envLinked := LinkGitIgnoredEnvFiles(mainRepo, unitDir); len(envLinked) > 0 {
			res.LinkedEnv[filepath.Base(unitDir)] = envLinked
		}
		_ = memory.EnsureLocalGitExclude(unitDir)
	}

	sourceProjectRoot := memory.ReadOriginProject(normRoot)
	if sourceProjectRoot == "" {
		if singleMainRepo != "" {
			sourceProjectRoot = singleMainRepo
		} else if bestParent != "" && (bestVotes >= 2 || (len(gitUnits) == 1 && bestVotes == 1)) {
			sourceProjectRoot = bestParent
		}
	}
	if sourceProjectRoot != "" {
		if ns, nerr := NormalizePath(sourceProjectRoot); nerr == nil && ns != "" {
			sourceProjectRoot = ns
		}
	}
	if sourceProjectRoot != "" && sourceProjectRoot != normRoot {
		res.SourceProjectRoot = sourceProjectRoot
		derivedHiveDir := filepath.Join(normRoot, ".hive")
		if os.MkdirAll(derivedHiveDir, 0o755) == nil {
			originPath := memory.OriginMetaPath(normRoot)
			if _, serr := os.Stat(originPath); os.IsNotExist(serr) {
				origin := memory.OriginMeta{
					SourceProject: sourceProjectRoot,
					CreatedAt:     time.Now().Unix(),
				}
				if raw, merr := json.MarshalIndent(origin, "", "  "); merr == nil {
					_ = os.WriteFile(originPath, append(raw, '\n'), 0o644)
				}
			}
			// Ensure source MEMORY.md exists and link into derived .hive/MEMORY.md if absent.
			srcMemPath := memory.MemoryPath(sourceProjectRoot)
			if _, serr := os.Stat(srcMemPath); os.IsNotExist(serr) {
				_, _ = memory.WriteMemory(sourceProjectRoot, "", 0)
				_ = memory.EnsureLocalGitExclude(sourceProjectRoot)
			}
			dstMemPath := memory.MemoryPath(normRoot)
			if _, lerr := os.Lstat(dstMemPath); os.IsNotExist(lerr) {
				if _, serr := os.Stat(srcMemPath); serr == nil {
					_ = os.Symlink(srcMemPath, dstMemPath)
				}
			}
			// Copy missing role SOUL files and .hive.toml from source project.
			srcRolesDir := filepath.Join(sourceProjectRoot, ".hive", "roles")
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
			srcHiveToml := filepath.Join(sourceProjectRoot, ".hive.toml")
			dstHiveToml := filepath.Join(normRoot, ".hive.toml")
			if data, rerr := os.ReadFile(srcHiveToml); rerr == nil {
				if _, existsErr := os.Lstat(dstHiveToml); os.IsNotExist(existsErr) {
					_ = os.WriteFile(dstHiveToml, data, 0o644)
				}
			}
		}
	}

	_ = memory.EnsureLocalGitExclude(normRoot)
	if !rootHasGit && (len(subRepos) > 0 || len(gitUnits) >= 2 || plainUnitCount >= 2) {
		res.UpdatedOuterEntry = EnsureOuterAgentsEntry(normRoot)
	}
	return res, nil
}
