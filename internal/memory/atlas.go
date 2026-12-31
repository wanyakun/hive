package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wanyakun/hive/internal/store"
)

const (
	// MaxAtlasBytes caps the on-disk size of <projectRoot>/.hive/ATLAS.md (8 KiB).
	MaxAtlasBytes = 8 * 1024
	// MaxPromptAtlasBytes caps the ATLAS.md excerpt injected on a member's first turn (4 KiB).
	MaxPromptAtlasBytes = 4 * 1024
)

// AtlasDoc represents a workspace topology atlas persisted at <projectRoot>/.hive/ATLAS.md.
type AtlasDoc struct {
	Exists        bool   `json:"exists"`
	Level         string `json:"level,omitempty"` // "" | "L0" | "L1" | "custom"
	Content       string `json:"content"`
	Path          string `json:"path"`
	UpdatedAt     int64  `json:"updated_at"`
	ByteSize      int    `json:"byte_size"`
	SourceProject string `json:"source_project,omitempty"`
	Building      bool   `json:"building,omitempty"`
}

// AtlasRepoFingerprint records lightweight metadata about a scanned workspace unit.
type AtlasRepoFingerprint struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	IsGit  bool   `json:"is_git"`
	Branch string `json:"branch,omitempty"`
	Stack  string `json:"stack,omitempty"`
}

// AtlasMeta is persisted alongside ATLAS.md at <projectRoot>/.hive/atlas.meta.json.
type AtlasMeta struct {
	Version       int                    `json:"version"`
	Level         string                 `json:"level"`
	GeneratedAt   int64                  `json:"generated_at"`
	SourceProject string                 `json:"source_project,omitempty"`
	Repos         []AtlasRepoFingerprint `json:"repos,omitempty"`
}

// OriginMeta is persisted at <derivedProjectRoot>/.hive/origin.json for derived Worktree projects.
type OriginMeta struct {
	SourceProject string `json:"source_project"`
	CreatedAt     int64  `json:"created_at"`
}

// AtlasPath returns <projectRoot>/.hive/ATLAS.md.
func AtlasPath(projectRoot string) string {
	return filepath.Join(filepath.Clean(strings.TrimSpace(projectRoot)), ".hive", "ATLAS.md")
}

// AtlasMetaPath returns <projectRoot>/.hive/atlas.meta.json.
func AtlasMetaPath(projectRoot string) string {
	return filepath.Join(filepath.Clean(strings.TrimSpace(projectRoot)), ".hive", "atlas.meta.json")
}

// OriginMetaPath returns <projectRoot>/.hive/origin.json.
func OriginMetaPath(projectRoot string) string {
	return filepath.Join(filepath.Clean(strings.TrimSpace(projectRoot)), ".hive", "origin.json")
}

// PromptAtlasExcerpt bounds ATLAS.md content for concise first-turn prompt injection (<= 4 KiB).
func PromptAtlasExcerpt(content string) string {
	norm := normalizeMemoryBody(content)
	if norm == "" {
		return ""
	}
	if len(norm) <= MaxPromptAtlasBytes {
		return norm
	}
	const suffix = "\n[... ATLAS 已按 4 KiB 上限裁剪，完整地图请查阅 .hive/ATLAS.md ...]\n"
	if MaxPromptAtlasBytes <= len(suffix) {
		return TruncateUTF8Bytes(norm, MaxPromptAtlasBytes)
	}
	return strings.TrimRight(TruncateUTF8Bytes(norm, MaxPromptAtlasBytes-len(suffix)), "\r\n") + suffix
}

// EnsureLocalGitExclude idempotently adds `.hive/` to the local git info/exclude file
// when dir is inside a Git repository or linked worktree, never touching tracked .gitignore.
func EnsureLocalGitExclude(dir string) error {
	return EnsureLocalGitExcludePatterns(dir, []string{".hive/"})
}

// EnsureLocalGitExcludePatterns idempotently adds local-only patterns to git info/exclude
// (resolved via `git rev-parse --git-path info/exclude`), never modifying tracked .gitignore.
func EnsureLocalGitExcludePatterns(dir string, patterns []string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" || len(patterns) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--git-path", "info/exclude")
	out, err := cmd.Output()
	if err != nil {
		// Not a Git repository: nothing to exclude.
		return nil
	}
	excludePath := strings.TrimSpace(string(out))
	if excludePath == "" {
		return nil
	}
	if !filepath.IsAbs(excludePath) {
		excludePath = filepath.Join(dir, excludePath)
	}
	excludePath = filepath.Clean(excludePath)

	mu := pathLock(excludePath)
	mu.Lock()
	defer mu.Unlock()

	existing, readErr := os.ReadFile(excludePath)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}
	present := map[string]bool{}
	for _, line := range strings.Split(strings.ReplaceAll(string(existing), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			present[trimmed] = true
		}
	}
	var toAdd []string
	for _, raw := range patterns {
		pat := strings.TrimSpace(raw)
		if pat == "" {
			continue
		}
		if pat == ".hive/" && (present[".hive/"] || present[".hive"] || present["/.hive/"] || present["/.hive"]) {
			continue
		}
		if present[pat] || present["/"+strings.TrimPrefix(pat, "/")] {
			continue
		}
		present[pat] = true
		toAdd = append(toAdd, pat)
	}
	if len(toAdd) == 0 {
		return nil
	}

	var buf bytes.Buffer
	buf.Write(existing)
	if len(existing) > 0 && existing[len(existing)-1] != '\n' {
		buf.WriteByte('\n')
	}
	buf.WriteString("# Hive local workspace metadata (auto-added, untracked)\n")
	for _, pat := range toAdd {
		buf.WriteString(pat)
		buf.WriteByte('\n')
	}
	if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil {
		return err
	}
	return atomicWriteFile(excludePath, buf.Bytes(), 0o644)
}

// ReadOriginProject returns the linked source project root if <projectRoot>/.hive/origin.json exists.
func ReadOriginProject(projectRoot string) string {
	raw, err := os.ReadFile(OriginMetaPath(projectRoot))
	if err != nil {
		return ""
	}
	var origin OriginMeta
	if json.Unmarshal(raw, &origin) != nil {
		return ""
	}
	return strings.TrimSpace(origin.SourceProject)
}

// ReadAtlas reads <projectRoot>/.hive/ATLAS.md and accompanying metadata.
func ReadAtlas(projectRoot string) (*AtlasDoc, error) {
	if strings.TrimSpace(projectRoot) == "" {
		return nil, fmt.Errorf("projectRoot must not be empty")
	}
	atlasPath := AtlasPath(projectRoot)
	mu := pathLock(atlasPath)
	mu.Lock()
	defer mu.Unlock()

	doc := &AtlasDoc{
		Exists:        false,
		Path:          atlasPath,
		SourceProject: ReadOriginProject(projectRoot),
	}

	data, err := os.ReadFile(atlasPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return doc, nil
		}
		return nil, fmt.Errorf("read atlas %s: %w", atlasPath, err)
	}
	doc.Exists = true
	doc.Content = normalizeMemoryBody(string(data))
	doc.ByteSize = len(data)
	if info, serr := os.Stat(atlasPath); serr == nil {
		doc.UpdatedAt = info.ModTime().Unix()
	}

	// Read meta from the real target directory if ATLAS.md is symlinked to a source project.
	metaPath := AtlasMetaPath(projectRoot)
	if resolved, rerr := filepath.EvalSymlinks(atlasPath); rerr == nil && resolved != "" {
		candidate := filepath.Join(filepath.Dir(resolved), "atlas.meta.json")
		if _, serr := os.Stat(candidate); serr == nil {
			metaPath = candidate
		}
	}
	if metaRaw, merr := os.ReadFile(metaPath); merr == nil {
		var meta AtlasMeta
		if json.Unmarshal(metaRaw, &meta) == nil {
			doc.Level = strings.TrimSpace(meta.Level)
			if doc.SourceProject == "" {
				doc.SourceProject = strings.TrimSpace(meta.SourceProject)
			}
		}
	}
	if doc.Level == "" {
		doc.Level = inferAtlasLevel(doc.Content)
	}
	return doc, nil
}

func inferAtlasLevel(content string) string {
	first := content
	if idx := strings.IndexByte(content, '\n'); idx >= 0 {
		first = content[:idx]
	}
	switch {
	case strings.Contains(first, "L1"):
		return "L1"
	case strings.Contains(first, "L0"):
		return "L0"
	default:
		return "custom"
	}
}

// WriteAtlas atomically persists bounded ATLAS.md content (<= 8 KiB) and updates atlas.meta.json.
// If ATLAS.md is a symlink to a shared source project atlas, updates the real target in place
// so the symlink relationship stays intact.
func WriteAtlas(projectRoot, content, level string) (*AtlasDoc, error) {
	return writeAtlasWithMeta(projectRoot, content, level, nil)
}

func writeAtlasWithMeta(projectRoot, content, level string, repos []AtlasRepoFingerprint) (*AtlasDoc, error) {
	if strings.TrimSpace(projectRoot) == "" {
		return nil, fmt.Errorf("projectRoot must not be empty")
	}
	atlasPath := AtlasPath(projectRoot)
	targetPath := atlasPath
	targetRoot := filepath.Clean(strings.TrimSpace(projectRoot))
	if fi, lerr := os.Lstat(atlasPath); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		if resolved, rerr := filepath.EvalSymlinks(atlasPath); rerr == nil && resolved != "" {
			targetPath = resolved
			targetRoot = filepath.Dir(filepath.Dir(resolved))
		}
	}

	mu := pathLock(targetPath)
	mu.Lock()
	defer mu.Unlock()

	norm := normalizeMemoryBody(content)
	if len(norm) > MaxAtlasBytes {
		const notice = "\n[... ATLAS 已按 8 KiB 上限自动裁剪 ...]\n"
		if MaxAtlasBytes > len(notice) {
			norm = strings.TrimRight(TruncateUTF8Bytes(norm, MaxAtlasBytes-len(notice)), "\r\n") + notice
		} else {
			norm = TruncateUTF8Bytes(norm, MaxAtlasBytes)
		}
	}
	if err := atomicWriteFile(targetPath, []byte(norm), 0o644); err != nil {
		return nil, err
	}

	lvl := strings.TrimSpace(level)
	if lvl == "" {
		lvl = "custom"
	}
	nowUnix := nowFunc().Unix()
	meta := AtlasMeta{
		Version:       1,
		Level:         lvl,
		GeneratedAt:   nowUnix,
		SourceProject: ReadOriginProject(projectRoot),
		Repos:         repos,
	}
	if metaBytes, merr := json.MarshalIndent(meta, "", "  "); merr == nil {
		_ = atomicWriteFile(filepath.Join(filepath.Dir(targetPath), "atlas.meta.json"), append(metaBytes, '\n'), 0o644)
	}
	_ = EnsureLocalGitExclude(targetRoot)
	if targetRoot != filepath.Clean(strings.TrimSpace(projectRoot)) {
		_ = EnsureLocalGitExclude(projectRoot)
	}

	return &AtlasDoc{
		Exists:        true,
		Level:         lvl,
		Content:       norm,
		Path:          atlasPath,
		UpdatedAt:     nowUnix,
		ByteSize:      len(norm),
		SourceProject: meta.SourceProject,
	}, nil
}

type scannedAtlasUnit struct {
	Name        string
	RelPath     string
	AbsPath     string
	IsGit       bool
	IsWorktree  bool
	Branch      string
	Stacks      []string
	BuildHints  []string
	DocLinks    []string
	RuntimeDirs []string
	TopDirs     []string
}

var atlasIgnoredDirs = map[string]bool{
	".git":          true,
	".hive":         true,
	"node_modules":  true,
	".venv":         true,
	"venv":          true,
	"target":        true,
	"dist":          true,
	"build":         true,
	"vendor":        true,
	"__pycache__":   true,
	"pods":          true,
	"deriveddata":   true,
	"unpackage":     true,
	".gradle":       true,
	".idea":         true,
	".vscode":       true,
	".build":        true,
	".build-cache":  true,
	".pytest_cache": true,
	"coverage":      true,
}

// BuildL0Atlas performs a fast, deterministic, zero-token structural scan of projectRoot
// (supporting single Git repo, multi-repo composite workspace, and non-Git multi-folder projects)
// and writes a bounded <= 8 KiB .hive/ATLAS.md with zero git status pollution.
func BuildL0Atlas(projectRoot string, subRepos []store.SubRepoSpec) (*AtlasDoc, error) {
	cleanRoot := filepath.Clean(strings.TrimSpace(projectRoot))
	if cleanRoot == "" {
		return nil, fmt.Errorf("projectRoot must not be empty")
	}
	fi, err := os.Stat(cleanRoot)
	if err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("项目目录不存在: %s", cleanRoot)
	}

	type unitTarget struct {
		name string
		path string
	}
	var targets []unitTarget
	seen := make(map[string]bool)
	addTarget := func(name, p string) {
		cp := filepath.Clean(strings.TrimSpace(p))
		if cp == "" || seen[cp] {
			return
		}
		if st, serr := os.Stat(cp); serr != nil || !st.IsDir() {
			return
		}
		seen[cp] = true
		if strings.TrimSpace(name) == "" {
			name = filepath.Base(cp)
		}
		targets = append(targets, unitTarget{name: name, path: cp})
	}

	if len(subRepos) > 0 {
		for _, sr := range subRepos {
			eff := strings.TrimSpace(sr.EffectivePath)
			if eff == "" {
				eff = strings.TrimSpace(sr.Path)
			}
			addTarget(sr.Name, eff)
		}
	} else {
		rootHasGit := dirHasGit(cleanRoot)
		if rootHasGit {
			addTarget(filepath.Base(cleanRoot), cleanRoot)
		} else {
			entries, _ := os.ReadDir(cleanRoot)
			var gitChildren, plainChildren []unitTarget
			for _, ent := range entries {
				name := ent.Name()
				if name == "" || strings.HasPrefix(name, ".") || atlasIgnoredDirs[strings.ToLower(name)] {
					continue
				}
				childPath := filepath.Join(cleanRoot, name)
				if st, serr := os.Stat(childPath); serr != nil || !st.IsDir() {
					continue
				}
				if dirHasGit(childPath) {
					gitChildren = append(gitChildren, unitTarget{name: name, path: childPath})
				} else {
					plainChildren = append(plainChildren, unitTarget{name: name, path: childPath})
				}
			}
			if len(gitChildren) > 0 {
				for _, c := range gitChildren {
					addTarget(c.name, c.path)
				}
				// Also include up to 4 top-level non-Git business folders alongside Git repos (e.g. doc/, specs/).
				for i, c := range plainChildren {
					if i >= 4 {
						break
					}
					addTarget(c.name, c.path)
				}
			} else if len(plainChildren) > 0 {
				for i, c := range plainChildren {
					if i >= 16 {
						break
					}
					addTarget(c.name, c.path)
				}
			} else {
				addTarget(filepath.Base(cleanRoot), cleanRoot)
			}
		}
	}
	if len(targets) == 0 {
		addTarget(filepath.Base(cleanRoot), cleanRoot)
	}

	units := make([]scannedAtlasUnit, len(targets))
	var wg sync.WaitGroup
	for i, tgt := range targets {
		wg.Add(1)
		go func(idx int, t unitTarget) {
			defer wg.Done()
			units[idx] = scanSingleAtlasUnit(cleanRoot, t.name, t.path)
		}(i, tgt)
	}
	wg.Wait()

	sort.Slice(units, func(i, j int) bool {
		if units[i].IsGit != units[j].IsGit {
			return units[i].IsGit
		}
		return strings.ToLower(units[i].Name) < strings.ToLower(units[j].Name)
	})

	rendered := renderL0AtlasMarkdown(cleanRoot, units)
	fps := make([]AtlasRepoFingerprint, 0, len(units))
	for _, u := range units {
		fps = append(fps, AtlasRepoFingerprint{
			Name:   u.Name,
			Path:   u.AbsPath,
			IsGit:  u.IsGit,
			Branch: u.Branch,
			Stack:  strings.Join(u.Stacks, "/"),
		})
	}
	return writeAtlasWithMeta(cleanRoot, rendered, "L0", fps)
}

func scanSingleAtlasUnit(projectRoot, name, absPath string) scannedAtlasUnit {
	rel, err := filepath.Rel(projectRoot, absPath)
	if err != nil || rel == "" {
		rel = "."
	}
	rel = filepath.ToSlash(rel)

	u := scannedAtlasUnit{
		Name:    name,
		RelPath: rel,
		AbsPath: absPath,
	}

	if fi, lerr := os.Lstat(filepath.Join(absPath, ".git")); lerr == nil {
		u.IsGit = true
		if !fi.IsDir() {
			u.IsWorktree = true
		}
		u.Branch = quickGitBranch(absPath)
	}

	hasFile := func(relFile string) bool {
		st, serr := os.Stat(filepath.Join(absPath, relFile))
		return serr == nil && !st.IsDir()
	}
	hasDir := func(relDir string) bool {
		st, serr := os.Stat(filepath.Join(absPath, relDir))
		return serr == nil && st.IsDir()
	}

	// Detect local dependency/runtime directories first so command hints can reference exact venvs.
	for _, rt := range []string{".venv", "venv", "node_modules", "Pods"} {
		if hasDir(rt) {
			u.RuntimeDirs = append(u.RuntimeDirs, rt)
		}
	}

	stackSet := map[string]bool{}
	addStack := func(s string) {
		if s != "" && !stackSet[s] {
			stackSet[s] = true
			u.Stacks = append(u.Stacks, s)
		}
	}
	hintSet := map[string]bool{}
	addHint := func(h string) {
		if h != "" && !hintSet[h] {
			hintSet[h] = true
			u.BuildHints = append(u.BuildHints, h)
		}
	}

	// Detect stacks and concise build/test command hints (root level).
	if hasFile("go.mod") {
		addStack("Go")
		addHint("`go test ./...`")
	}
	if hasFile("Cargo.toml") {
		addStack("Rust")
		addHint("`cargo test`")
	}
	if hasFile("package.json") {
		addStack("Node/TS")
		for _, sc := range extractPackageJSONScripts(filepath.Join(absPath, "package.json")) {
			addHint(sc)
		}
	}
	if hasFile("pyproject.toml") || hasFile("requirements.txt") || hasFile("manage.py") {
		addStack("Python")
		if hasFile("manage.py") {
			switch {
			case hasFile("venv/bin/python"):
				addHint("`venv/bin/python manage.py test`")
			case hasFile(".venv/bin/python"):
				addHint("`.venv/bin/python manage.py test`")
			default:
				addHint("`python manage.py test`")
			}
		} else {
			switch {
			case hasFile(".venv/bin/pytest"):
				addHint("`.venv/bin/pytest`")
			case hasFile("venv/bin/pytest"):
				addHint("`venv/bin/pytest`")
			default:
				addHint("`pytest`")
			}
		}
	}
	if hasFile("build.gradle") || hasFile("build.gradle.kts") || hasFile("settings.gradle") || hasFile("settings.gradle.kts") {
		addStack("Gradle/JVM")
		addHint("`./gradlew test`")
	} else if hasFile("pom.xml") {
		addStack("Maven/Java")
		addHint("`mvn test`")
	}
	if hasFile("Package.swift") || hasFile("Podfile") || hasGlobMatch(absPath, "*.xcodeproj") || hasGlobMatch(absPath, "*.xcworkspace") {
		addStack("Swift/Apple")
	}
	if hasFile("Makefile") {
		if targets := extractMakefileTargets(filepath.Join(absPath, "Makefile")); len(targets) > 0 {
			addHint(fmt.Sprintf("Make: %s", strings.Join(targets, "/")))
		}
	}

	// Capture concise top-level directory skeleton and perform 2nd-level project/runtime detection
	// for nested structures (e.g. `perf-ios/perf-ios/*.xcodeproj`, `js-dam/server/package.json`).
	entries, _ := os.ReadDir(absPath)
	rtSet := map[string]bool{}
	for _, rt := range u.RuntimeDirs {
		rtSet[rt] = true
	}
	for _, ent := range entries {
		dn := ent.Name()
		if dn == "" || strings.HasPrefix(dn, ".") || atlasIgnoredDirs[strings.ToLower(dn)] {
			continue
		}
		if !ent.IsDir() {
			continue
		}
		if len(u.TopDirs) < 8 {
			u.TopDirs = append(u.TopDirs, dn)
		}
		subPath := filepath.Join(absPath, dn)
		subHasFile := func(f string) bool {
			st, serr := os.Stat(filepath.Join(subPath, f))
			return serr == nil && !st.IsDir()
		}
		subHasDir := func(d string) bool {
			st, serr := os.Stat(filepath.Join(subPath, d))
			return serr == nil && st.IsDir()
		}
		if !stackSet["Swift/Apple"] && (subHasFile("Package.swift") || subHasFile("Podfile") || hasGlobMatch(subPath, "*.xcodeproj") || hasGlobMatch(subPath, "*.xcworkspace")) {
			addStack("Swift/Apple")
		}
		if !stackSet["Node/TS"] && subHasFile("package.json") {
			addStack("Node/TS")
		}
		if !stackSet["Python"] && (subHasFile("pyproject.toml") || subHasFile("requirements.txt") || subHasFile("manage.py")) {
			addStack("Python")
		}
		if !stackSet["Rust"] && subHasFile("Cargo.toml") {
			addStack("Rust")
		}
		if !stackSet["Go"] && subHasFile("go.mod") {
			addStack("Go")
		}
		if !stackSet["Gradle/JVM"] && (subHasFile("build.gradle") || subHasFile("build.gradle.kts")) {
			addStack("Gradle/JVM")
		} else if !stackSet["Maven/Java"] && subHasFile("pom.xml") {
			addStack("Maven/Java")
		}
		if len(u.RuntimeDirs) < 3 {
			for _, rt := range []string{".venv", "venv", "node_modules", "Pods"} {
				if !rtSet[rt] && subHasDir(rt) {
					relRT := filepath.ToSlash(filepath.Join(dn, rt))
					if !rtSet[relRT] {
						rtSet[relRT] = true
						u.RuntimeDirs = append(u.RuntimeDirs, relRT)
					}
				}
			}
		}
	}

	// Discover key build/test helper shell scripts under `scripts/` (up to 3, preferring test scripts).
	for _, sc := range extractUnitTestScripts(absPath) {
		addHint(sc)
	}

	if len(u.Stacks) == 0 {
		addStack("通用目录")
	}

	// Index local guidance & key docs (pointers only — avoid bloating context).
	for _, docName := range []string{"AGENTS.md", "CLAUDE.md", "GEMINI.md", "README.md", "README.zh-CN.md"} {
		if hasFile(docName) {
			u.DocLinks = append(u.DocLinks, docName)
		}
	}
	for _, docDir := range []string{"docs", "doc"} {
		if hasDir(docDir) {
			docEntries, _ := os.ReadDir(filepath.Join(absPath, docDir))
			added := 0
			for _, ent := range docEntries {
				if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".md") {
					continue
				}
				u.DocLinks = append(u.DocLinks, filepath.ToSlash(filepath.Join(docDir, ent.Name())))
				added++
				if added >= 3 {
					break
				}
			}
		}
	}
	return u
}

func renderL0AtlasMarkdown(projectRoot string, units []scannedAtlasUnit) string {
	var sb strings.Builder
	gitCount := 0
	plainCount := 0
	for _, u := range units {
		if u.IsGit {
			gitCount++
		} else {
			plainCount++
		}
	}

	fmt.Fprintf(&sb, "# Workspace Atlas (L0 · 自动拓扑图谱)\n\n")
	fmt.Fprintf(&sb, "- **工作区名称**: `%s` (`%s`)\n", filepath.Base(projectRoot), projectRoot)
	fmt.Fprintf(&sb, "- **拓扑构成**: 共 `%d` 个单元（Git 仓库 `%d` · 普通目录 `%d`）\n", len(units), gitCount, plainCount)
	fmt.Fprintf(&sb, "- **生成时间**: `%s`（L0 确定性静态扫描；可通过 `hive project atlas build --deep` 或菜单刷新语义升级至 L1）\n\n",
		nowFunc().Format("2006-01-02 15:04"))

	sb.WriteString("## 模块与仓库索引\n\n")
	sb.WriteString("| 模块 / 仓库 | 相对路径 | 形态与分支 | 技术栈 | 规范与文档入口 | 本地运行环境 |\n")
	sb.WriteString("| --- | --- | --- | --- | --- | --- |\n")
	for _, u := range units {
		kind := "普通目录"
		if u.IsGit {
			br := u.Branch
			if br == "" {
				br = "HEAD"
			}
			if u.IsWorktree {
				kind = fmt.Sprintf("Worktree (`%s`)", br)
			} else {
				kind = fmt.Sprintf("Git (`%s`)", br)
			}
		}
		docsStr := "-"
		if len(u.DocLinks) > 0 {
			limit := len(u.DocLinks)
			if limit > 3 {
				limit = 3
			}
			docsStr = "`" + strings.Join(u.DocLinks[:limit], "`, `") + "`"
		}
		rtStr := "-"
		if len(u.RuntimeDirs) > 0 {
			rtStr = "`" + strings.Join(u.RuntimeDirs, "`, `") + "`"
		}
		fmt.Fprintf(&sb, "| `%s` | `%s` | %s | %s | %s | %s |\n",
			u.Name, u.RelPath, kind, strings.Join(u.Stacks, "/"), docsStr, rtStr)
	}

	sb.WriteString("\n## 核心目录与命令速查\n\n")
	for _, u := range units {
		fmt.Fprintf(&sb, "- **`%s`** (`%s`)", u.Name, u.RelPath)
		if len(u.TopDirs) > 0 {
			fmt.Fprintf(&sb, "：目录 `%s`", strings.Join(u.TopDirs, "`, `"))
		}
		if len(u.BuildHints) > 0 {
			fmt.Fprintf(&sb, "；命令 %s", strings.Join(u.BuildHints, " · "))
		}
		sb.WriteString("\n")
	}

	sb.WriteString("\n## 多仓 / 多目录高效协作准则\n")
	sb.WriteString("- **先路由再读码**：先依据上方拓扑表定位相关模块，直接使用已标注的测试脚本与虚拟环境路径（如 `.venv/bin/pytest`、`bash scripts/...`），按需查阅目标子目录的 `AGENTS.md` / `CLAUDE.md`，避免盲扫无关仓库与环境。\n")
	sb.WriteString("- **反温水煮青蛙熔断与团队成员优先**：凡检索跨入 `>= 2` 个子仓库/目录、需对比 `> 3` 条 `git log -p / diff` 或累计读超 `8` 个文件仍未闭合，立刻停止主上下文串行追查。在多智能体 Team 模式下若会话已配备 `@scout` / `@builder` / `@verifier` 等常驻团队成员，**必须优先通过 `hive_post(type=\"BRIEF\", mentions=[...])` 将探路、实现与验收派发给现有常驻成员**；仅在 Solo 模式或现有常驻成员不足以覆盖多路并发分片时，使用 `hive_worker_spawn(..., lifecycle=\"ephemeral\", wait=true)` 补充临时探针或分片 Worker。\n")
	sb.WriteString("- **隔离与收敛**：跨目录并行写入可按子仓（`primary_repo`）或普通子文件夹（`scoped_dir`）分片；当前任务因果链闭环后即收敛汇报，大规模外围普查或长历史考古先通过决策卡请示人类确认。\n")
	return sb.String()
}

func extractUnitTestScripts(unitPath string) []string {
	scriptsDir := filepath.Join(unitPath, "scripts")
	entries, err := os.ReadDir(scriptsDir)
	if err != nil {
		return nil
	}
	var primary, secondary []string
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		lower := strings.ToLower(name)
		if !strings.HasSuffix(lower, ".sh") {
			continue
		}
		cmd := fmt.Sprintf("`bash scripts/%s`", name)
		switch {
		case strings.Contains(lower, "test") || strings.Contains(lower, "verify"):
			primary = append(primary, cmd)
		case strings.Contains(lower, "check") || strings.Contains(lower, "build"):
			secondary = append(secondary, cmd)
		}
	}
	sort.Strings(primary)
	sort.Strings(secondary)
	combined := append(primary, secondary...)
	if len(combined) > 3 {
		combined = combined[:3]
	}
	return combined
}

func dirHasGit(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

func quickGitBranch(dir string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "branch", "--show-current").Output()
	if err == nil {
		if br := strings.TrimSpace(string(out)); br != "" {
			return br
		}
	}
	out, err = exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--short", "HEAD").Output()
	if err == nil {
		return strings.TrimSpace(string(out))
	}
	return ""
}

func hasGlobMatch(dir, pattern string) bool {
	matches, err := filepath.Glob(filepath.Join(dir, pattern))
	return err == nil && len(matches) > 0
}

func extractPackageJSONScripts(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if json.Unmarshal(raw, &pkg) != nil || len(pkg.Scripts) == 0 {
		return nil
	}
	var found []string
	for _, key := range []string{"dev", "build", "test", "lint"} {
		if _, ok := pkg.Scripts[key]; ok {
			found = append(found, fmt.Sprintf("`npm run %s`", key))
		}
	}
	return found
}

func extractMakefileTargets(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	interesting := map[string]bool{"build": true, "test": true, "install": true, "lint": true, "dev": true, "run": true}
	var found []string
	seen := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		if idx := strings.IndexByte(line, ':'); idx > 0 && !strings.HasPrefix(line, "\t") && !strings.HasPrefix(line, "#") {
			tgt := strings.TrimSpace(line[:idx])
			if interesting[tgt] && !seen[tgt] {
				seen[tgt] = true
				found = append(found, "`make "+tgt+"`")
			}
		}
	}
	sort.Strings(found)
	return found
}
