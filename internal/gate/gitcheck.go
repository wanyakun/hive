package gate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/worktree"
)

var (
	writingDocExts = map[string]bool{
		".md":       true,
		".markdown": true,
		".txt":      true,
		".docx":     true,
		".doc":      true,
		".rst":      true,
		".adoc":     true,
		".tex":      true,
		".org":      true,
	}
	explicitFileRefExts = map[string]bool{
		".md":       true,
		".markdown": true,
		".txt":      true,
		".docx":     true,
		".doc":      true,
		".rst":      true,
		".adoc":     true,
		".tex":      true,
		".org":      true,
		".pdf":      true,
		".json":     true,
		".yaml":     true,
		".yml":      true,
		".csv":      true,
		".html":     true,
		".xml":      true,
	}
	binaryDocExts = map[string]bool{
		".docx": true,
		".doc":  true,
		".pdf":  true,
		".xlsx": true,
		".pptx": true,
		".zip":  true,
	}
	ignoredWalkDirs = map[string]bool{
		".git":         true,
		".hive":        true,
		"node_modules": true,
		".venv":        true,
		"venv":         true,
		"target":       true,
		"dist":         true,
		"build":        true,
	}
)

// ResolveMemberWorkDir returns the effective working directory for a member.
func ResolveMemberWorkDir(repoRoot string, m *store.Member) string {
	if m != nil && m.WorkspaceMode == "worktree" && strings.TrimSpace(m.WorktreePath) != "" {
		return m.WorktreePath
	}
	if m != nil && m.WorkspaceMode == "scoped_dir" {
		scope := strings.TrimSpace(m.ScopePath)
		if scope == "" && strings.TrimSpace(m.SessionID) != "" && strings.TrimSpace(m.Name) != "" {
			scope = filepath.Join(".hive", "workspaces", m.SessionID, m.Name)
		}
		if scope != "" && strings.TrimSpace(repoRoot) != "" {
			if resolved, err := store.ResolveScopePath(repoRoot, scope); err == nil && resolved != "" {
				return resolved
			}
		}
	}
	return repoRoot
}

// ResolveMemberRepoWorkDir resolves the effective working directory for a member considering
// an optional repo selector (e.g. LockRepo), the member's PrimaryRepo, ScopePath (scoped_dir), and attached SubRepos.
func ResolveMemberRepoWorkDir(sess *store.Session, m *store.Member, repoSelector string) string {
	if sess == nil {
		return ResolveMemberWorkDir("", m)
	}
	sel := strings.TrimSpace(repoSelector)
	if sel == "" && m != nil {
		sel = strings.TrimSpace(m.PrimaryRepo)
	}
	baseDir := sess.RepoRoot
	if sel != "" {
		if dir, ok := resolveSessionRepoDir(sess, sel); ok {
			baseDir = dir
		}
	}
	if m != nil && m.WorkspaceMode == "scoped_dir" {
		scope := strings.TrimSpace(m.ScopePath)
		if scope == "" {
			scope = filepath.Join(".hive", "workspaces", sess.ID, m.Name)
		}
		if resolved, err := store.ResolveScopePath(baseDir, scope); err == nil && resolved != "" {
			return resolved
		}
	}
	if filepath.Clean(baseDir) == filepath.Clean(sess.RepoRoot) {
		return ResolveMemberWorkDir(sess.RepoRoot, m)
	}
	if m != nil && m.WorkspaceMode == "worktree" && strings.TrimSpace(m.WorktreePath) != "" {
		if isWorktreeOfRepo(m.WorktreePath, baseDir) {
			return m.WorktreePath
		}
	}
	return baseDir
}

func resolveSessionRepoDir(sess *store.Session, selector string) (string, bool) {
	if sess == nil {
		return "", false
	}
	sel := strings.TrimSpace(selector)
	if sel == "" {
		return sess.RepoRoot, sess.RepoRoot != ""
	}
	cleanSel := filepath.Clean(sel)
	primaryClean := filepath.Clean(sess.RepoRoot)
	if sel == sess.RepoRoot || cleanSel == primaryClean {
		return sess.RepoRoot, true
	}

	for _, sr := range sess.SubRepos {
		eff := strings.TrimSpace(sr.EffectivePath)
		if eff == "" {
			eff = strings.TrimSpace(sr.Path)
		}
		if eff == "" {
			continue
		}
		effClean := filepath.Clean(eff)
		origClean := filepath.Clean(strings.TrimSpace(sr.Path))
		if sr.Name == sel || strings.EqualFold(sr.Name, sel) {
			return effClean, true
		}
		if cleanSel == effClean || (strings.TrimSpace(sr.Path) != "" && cleanSel == origClean) {
			return effClean, true
		}
		if filepath.Base(effClean) == sel || (strings.TrimSpace(sr.Path) != "" && filepath.Base(origClean) == sel) {
			return effClean, true
		}
	}

	if filepath.Base(primaryClean) == sel {
		return sess.RepoRoot, true
	}
	if filepath.IsAbs(cleanSel) {
		if fi, err := os.Stat(cleanSel); err == nil && fi.IsDir() {
			return cleanSel, true
		}
	}
	return "", false
}

func isWorktreeOfRepo(wtPath, repoDir string) bool {
	wtClean := filepath.Clean(strings.TrimSpace(wtPath))
	repoClean := filepath.Clean(strings.TrimSpace(repoDir))
	if wtClean == "" || repoClean == "" {
		return false
	}
	if wtClean == repoClean {
		return true
	}
	if mainRoot, err := worktree.ResolveMainRepoRoot(wtClean); err == nil && mainRoot != "" {
		if filepath.Clean(mainRoot) == repoClean {
			return true
		}
		if repoMain, rerr := worktree.ResolveMainRepoRoot(repoClean); rerr == nil && repoMain != "" {
			return filepath.Clean(mainRoot) == filepath.Clean(repoMain)
		}
	}
	return false
}

// ValidateWritingDeliverable validates document deliverables in writing/research sessions:
// - Explicit files must exist, be non-empty, valid UTF-8 (for text docs), and free of "<<<<<<<" conflict markers.
// - When no explicit files are given, checks non-empty documents (.md/.txt/.docx/...) under workDir or falls back to non-empty body.
// Returns a deterministic "doc-sha256:<12hex>" snapshot fingerprint.
func ValidateWritingDeliverable(workDir string, explicitFiles []string, body string) (string, error) {
	hasher := sha256.New()

	if len(explicitFiles) > 0 {
		cleaned := make([]string, 0, len(explicitFiles))
		seen := make(map[string]bool, len(explicitFiles))
		for _, raw := range explicitFiles {
			f := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "file:"))
			if f == "" {
				continue
			}
			fullPath := f
			if !filepath.IsAbs(fullPath) && strings.TrimSpace(workDir) != "" {
				fullPath = filepath.Join(workDir, fullPath)
			}
			fullPath = filepath.Clean(fullPath)
			if seen[fullPath] {
				continue
			}
			seen[fullPath] = true
			cleaned = append(cleaned, fullPath)
		}
		if len(cleaned) == 0 {
			return "", fmt.Errorf("%w: 显式指定的产出物文件列表为空", store.ErrPatchGateFailed)
		}
		sort.Strings(cleaned)
		for _, fullPath := range cleaned {
			data, err := validateSingleDeliverableFile(fullPath)
			if err != nil {
				return "", err
			}
			label := fullPath
			if workDir != "" {
				if rel, rerr := filepath.Rel(workDir, fullPath); rerr == nil && !strings.HasPrefix(rel, "..") {
					label = filepath.ToSlash(rel)
				}
			}
			hasher.Write([]byte(label))
			hasher.Write([]byte{0})
			hasher.Write(data)
			hasher.Write([]byte{0})
		}
		return formatDocSHA(hasher.Sum(nil)), nil
	}

	// No explicit files specified: scan workDir for documents (.md/.txt/.docx/...) first.
	var docFiles []string
	if strings.TrimSpace(workDir) != "" {
		baseClean := filepath.Clean(workDir)
		baseDepth := strings.Count(baseClean, string(filepath.Separator))
		_ = filepath.WalkDir(baseClean, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if path != baseClean {
					if ignoredWalkDirs[d.Name()] || strings.HasPrefix(d.Name(), ".") {
						return filepath.SkipDir
					}
					if strings.Count(path, string(filepath.Separator))-baseDepth > 3 {
						return filepath.SkipDir
					}
				}
				return nil
			}
			ext := strings.ToLower(filepath.Ext(d.Name()))
			if writingDocExts[ext] {
				docFiles = append(docFiles, path)
			}
			return nil
		})
	}
	sort.Strings(docFiles)

	nonEmptyDocs := 0
	for _, path := range docFiles {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if err := validateDeliverableContent(path, data, false); err != nil {
			return "", err
		}
		if len(bytes.TrimSpace(data)) == 0 {
			continue
		}
		nonEmptyDocs++
		label := path
		if workDir != "" {
			if rel, rerr := filepath.Rel(workDir, path); rerr == nil && !strings.HasPrefix(rel, "..") {
				label = filepath.ToSlash(rel)
			}
		}
		hasher.Write([]byte(label))
		hasher.Write([]byte{0})
		hasher.Write(data)
		hasher.Write([]byte{0})
	}
	if nonEmptyDocs > 0 {
		return formatDocSHA(hasher.Sum(nil)), nil
	}

	// Fallback to non-empty body submission.
	trimmedBody := strings.TrimSpace(body)
	if trimmedBody == "" {
		return "", fmt.Errorf("%w: 写作/研究模式发布 PATCH 需要至少一个非空产出文档（.md/.txt/.docx）或非空正文", store.ErrPatchGateFailed)
	}
	if !utf8.ValidString(trimmedBody) {
		return "", fmt.Errorf("%w: 提交正文不是有效的 UTF-8 编码", store.ErrPatchGateFailed)
	}
	if strings.Contains(trimmedBody, "<<<<<<<") {
		return "", fmt.Errorf("%w: 提交正文包含未解决的冲突标记 (<<<<<<<)", store.ErrPatchGateFailed)
	}
	hasher.Write([]byte("body"))
	hasher.Write([]byte{0})
	hasher.Write([]byte(trimmedBody))
	return formatDocSHA(hasher.Sum(nil)), nil
}

func validateSingleDeliverableFile(fullPath string) ([]byte, error) {
	fi, err := os.Stat(fullPath)
	if err != nil {
		return nil, fmt.Errorf("%w: 产出物文件不存在或无法访问 (%s): %v", store.ErrPatchGateFailed, fullPath, err)
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("%w: 产出物路径是目录而非文件 (%s)", store.ErrPatchGateFailed, fullPath)
	}
	data, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, fmt.Errorf("%w: 读取产出物文件失败 (%s): %v", store.ErrPatchGateFailed, fullPath, err)
	}
	if err := validateDeliverableContent(fullPath, data, true); err != nil {
		return nil, err
	}
	return data, nil
}

func validateDeliverableContent(path string, data []byte, requireNonEmpty bool) error {
	if requireNonEmpty && len(bytes.TrimSpace(data)) == 0 {
		return fmt.Errorf("%w: 产出物文件为空 (%s)", store.ErrPatchGateFailed, path)
	}
	ext := strings.ToLower(filepath.Ext(path))
	if binaryDocExts[ext] {
		return nil
	}
	if !utf8.Valid(data) {
		return fmt.Errorf("%w: 产出物文件不是有效的 UTF-8 文本 (%s)", store.ErrPatchGateFailed, path)
	}
	if bytes.Contains(data, []byte("<<<<<<<")) {
		return fmt.Errorf("%w: 产出物文件包含未解决的合并冲突标记 (<<<<<<<): %s", store.ErrPatchGateFailed, path)
	}
	return nil
}

func formatDocSHA(sum []byte) string {
	return "doc-sha256:" + hex.EncodeToString(sum)[:12]
}

func looksLikeExplicitFileRef(raw, workDir string) bool {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, "\r\n") {
		return false
	}
	if strings.HasPrefix(s, "file:") {
		return strings.TrimSpace(strings.TrimPrefix(s, "file:")) != ""
	}
	if strings.HasPrefix(s, "doc-sha256:") {
		return false
	}
	if filepath.IsAbs(s) {
		if fi, err := os.Stat(s); err == nil && !fi.IsDir() {
			return true
		}
		ext := strings.ToLower(filepath.Ext(s))
		if explicitFileRefExts[ext] || (!strings.ContainsAny(s, " \t") && strings.Count(filepath.ToSlash(s), "/") >= 2) {
			return true
		}
		return false
	}
	if strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") {
		return true
	}
	if !strings.ContainsAny(s, " \t") {
		ext := strings.ToLower(filepath.Ext(s))
		if explicitFileRefExts[ext] {
			return true
		}
		if strings.Contains(s, "/") && ext != "" {
			return true
		}
		if workDir != "" {
			if fi, err := os.Stat(filepath.Join(workDir, s)); err == nil && !fi.IsDir() {
				return true
			}
		}
	}
	return false
}

func extractExplicitFilesAndBody(workDir, commitSHA string, commitsMap map[string]string, bodyOrFiles string) ([]string, string) {
	var files []string
	if strings.TrimSpace(commitSHA) != "" && looksLikeExplicitFileRef(commitSHA, workDir) {
		files = append(files, commitSHA)
	}
	if len(commitsMap) > 0 {
		keys := make([]string, 0, len(commitsMap))
		for k := range commitsMap {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v := strings.TrimSpace(commitsMap[k])
			if v != "" && looksLikeExplicitFileRef(v, workDir) {
				files = append(files, v)
			} else if v == "" && looksLikeExplicitFileRef(k, workDir) {
				files = append(files, k)
			}
		}
	}

	trimmed := strings.TrimSpace(bodyOrFiles)
	if trimmed == "" {
		return files, ""
	}
	if looksLikeExplicitFileRef(trimmed, workDir) {
		files = append(files, trimmed)
		return files, ""
	}
	// Support newline-separated explicit file list when every non-empty line is a file ref.
	lines := strings.Split(trimmed, "\n")
	if len(lines) > 1 {
		var lineFiles []string
		allRefs := true
		for _, ln := range lines {
			ln = strings.TrimSpace(ln)
			if ln == "" {
				continue
			}
			if !looksLikeExplicitFileRef(ln, workDir) {
				allRefs = false
				break
			}
			lineFiles = append(lineFiles, ln)
		}
		if allRefs && len(lineFiles) > 0 {
			files = append(files, lineFiles...)
			return files, ""
		}
	}
	return files, bodyOrFiles
}

// ValidateMultiRepoPatchSubmission enforces dual-mode PATCH validation:
// - In "writing" or "research" session mode, validates document deliverables via ValidateWritingDeliverable
//   and returns a "doc-sha256:<12hex>" fingerprint.
// - In Git team/solo mode, validates multi-repo commitsMap (keyed by sub-repo name or path) returning
//   canonical 40-char commit SHAs, while staying 100% backwards compatible with single-repo commitSHA.
func ValidateMultiRepoPatchSubmission(
	ctx context.Context,
	sess *store.Session,
	authorMember *store.Member,
	gatesCfg config.GatesConfig,
	commitSHA string,
	commitsMap map[string]string,
	bodyOrFiles string,
) (string, map[string]string, error) {
	workDir := ResolveMemberRepoWorkDir(sess, authorMember, "")

	var effGov string
	if sess != nil {
		effGov = sess.EffectiveGovernance(gatesCfg.EnforceLockHandoff)
	}

	if effGov == "open" {
		// Open board governance skips blocking PATCH gates; canonicalize commit SHA only if explicitly supplied on a Git repo.
		if strings.TrimSpace(commitSHA) != "" && workDir != "" && worktree.IsGitRepo(workDir) {
			if shaOut, err := runGit(ctx, workDir, "rev-parse", "--verify", strings.TrimSpace(commitSHA)+"^{commit}"); err == nil {
				return strings.TrimSpace(shaOut), commitsMap, nil
			}
		}
		return strings.TrimSpace(commitSHA), commitsMap, nil
	}

	isGitScope := workDir != "" && worktree.IsGitRepo(workDir)

	if (sess != nil && sess.IsWritingOrResearch()) || (!isGitScope && (effGov == "cooperative" || effGov == "autonomous" || effGov == "adversarial")) {
		explicitFiles, fallbackBody := extractExplicitFilesAndBody(workDir, commitSHA, commitsMap, bodyOrFiles)
		docHash, err := ValidateWritingDeliverable(workDir, explicitFiles, fallbackBody)
		if err != nil {
			return "", nil, err
		}
		var outCommits map[string]string
		if len(commitsMap) > 0 {
			outCommits = make(map[string]string, len(commitsMap))
			for k := range commitsMap {
				outCommits[k] = docHash
			}
		}
		return docHash, outCommits, nil
	}

	// Cooperative / autonomous mode on a Git scope: non-blocking when no commit SHA is supplied;
	// validates & canonicalizes SHAs if explicitly provided.
	if (effGov == "cooperative" || effGov == "autonomous") && strings.TrimSpace(commitSHA) == "" && len(commitsMap) == 0 {
		return "", nil, nil
	}

	// Multi-repo Git validation path when commitsMap is provided.
	if len(commitsMap) > 0 {
		keys := make([]string, 0, len(commitsMap))
		for k := range commitsMap {
			keys = append(keys, k)
		}
		sort.Strings(keys)

		resolvedMap := make(map[string]string, len(commitsMap))
		for _, repoKey := range keys {
			rawSHA := strings.TrimSpace(commitsMap[repoKey])
			repoDir, ok := resolveSessionRepoDir(sess, repoKey)
			if !ok || repoDir == "" {
				return "", nil, fmt.Errorf("%w: 无法定位多仓提交中的目标仓库 %q", store.ErrPatchGateFailed, repoKey)
			}
			// If member uses a worktree belonging to this repo, validate inside that worktree.
			if authorMember != nil && authorMember.WorkspaceMode == "worktree" && strings.TrimSpace(authorMember.WorktreePath) != "" {
				if isWorktreeOfRepo(authorMember.WorktreePath, repoDir) {
					repoDir = authorMember.WorktreePath
				}
			}
			canonicalSHA, err := ValidatePatchSubmission(ctx, repoDir, gatesCfg, rawSHA)
			if err != nil {
				return "", nil, fmt.Errorf("%w (repo=%s)", err, repoKey)
			}
			resolvedMap[repoKey] = canonicalSHA
		}

		primarySHA := strings.TrimSpace(commitSHA)
		if primarySHA == "" {
			if authorMember != nil && strings.TrimSpace(authorMember.PrimaryRepo) != "" {
				if s, ok := resolvedMap[strings.TrimSpace(authorMember.PrimaryRepo)]; ok {
					primarySHA = s
				}
			}
			if primarySHA == "" && len(keys) > 0 {
				primarySHA = resolvedMap[keys[0]]
			}
		} else {
			// If primarySHA matches one of the validated repos (or prefix), canonicalize it; otherwise validate on workDir.
			matched := false
			for _, full := range resolvedMap {
				if full == primarySHA || (len(primarySHA) >= 4 && strings.HasPrefix(full, primarySHA)) {
					primarySHA = full
					matched = true
					break
				}
			}
			if !matched {
				validated, err := ValidatePatchSubmission(ctx, workDir, gatesCfg, primarySHA)
				if err != nil {
					return "", nil, err
				}
				primarySHA = validated
			}
		}
		return primarySHA, resolvedMap, nil
	}

	// Single-repo Git validation path (100% backwards compatible).
	canonicalSHA, err := ValidatePatchSubmission(ctx, workDir, gatesCfg, commitSHA)
	if err != nil {
		return "", nil, err
	}
	return canonicalSHA, nil, nil
}

// ValidatePatchSubmission enforces Git commit SHA validity, clean working tree checks on
// protected_paths (falling back to the full tree if none of protected_paths exist), and
// optional pre_patch_cmd validation. Returns the canonical 40-char commit SHA.
func ValidatePatchSubmission(ctx context.Context, workDir string, gatesCfg config.GatesConfig, commitSHA string) (string, error) {
	resolvedSHA := strings.TrimSpace(commitSHA)
	isGit := workDir != "" && worktree.IsGitRepo(workDir)

	if gatesCfg.RequireCleanGitOnPatch && isGit {
		if resolvedSHA == "" {
			return "", fmt.Errorf("%w: 发布 PATCH 必须先在本地 git commit 并提供有效的 commit SHA（--commit）", store.ErrPatchGateFailed)
		}
		shaOut, err := runGit(ctx, workDir, "rev-parse", "--verify", resolvedSHA+"^{commit}")
		if err != nil {
			return "", fmt.Errorf("%w: commit SHA %q 无效或不存在于仓库 %s: %v", store.ErrPatchGateFailed, resolvedSHA, workDir, err)
		}
		resolvedSHA = strings.TrimSpace(shaOut)

		// Determine which protected_paths exist in workDir; if none exist, check full tree.
		var checkPaths []string
		for _, p := range gatesCfg.ProtectedPaths {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			abs := filepath.Join(workDir, p)
			if _, err := os.Stat(abs); err == nil {
				checkPaths = append(checkPaths, p)
			}
		}

		statusArgs := []string{"status", "--porcelain"}
		if len(checkPaths) > 0 {
			statusArgs = append(statusArgs, "--")
			statusArgs = append(statusArgs, checkPaths...)
		}
		dirtyOut, err := runGit(ctx, workDir, statusArgs...)
		if err != nil {
			return "", fmt.Errorf("%w: 检查 git 工作树洁净度失败: %v", store.ErrPatchGateFailed, err)
		}
		repoRoot, _ := worktree.ResolveRepoRoot(workDir)
		var dirtyLines []string
		for _, line := range strings.Split(strings.TrimRight(dirtyOut, "\n"), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			if repoRoot != "" && worktree.IsSharedSymlinkStatusLine(repoRoot, workDir, line) {
				continue
			}
			dirtyLines = append(dirtyLines, line)
		}
		if len(dirtyLines) > 0 {
			return "", fmt.Errorf("%w: 工作树 %s 存在未提交改动，请先 git commit 后再发布 PATCH:\n%s",
				store.ErrPatchGateFailed, workDir, strings.Join(dirtyLines, "\n"))
		}
	}

	if cmdStr := strings.TrimSpace(gatesCfg.PrePatchCmd); cmdStr != "" && workDir != "" {
		cmdCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(cmdCtx, "sh", "-c", cmdStr)
		cmd.Dir = workDir
		var combined bytes.Buffer
		cmd.Stdout = &combined
		cmd.Stderr = &combined
		if err := cmd.Run(); err != nil {
			out := strings.TrimSpace(combined.String())
			if len(out) > 600 {
				out = out[len(out)-600:]
			}
			return "", fmt.Errorf("%w: pre_patch_cmd (%s) 校验未通过: %v\n%s",
				store.ErrPatchGateFailed, cmdStr, err, out)
		}
	}

	return resolvedSHA, nil
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	fullArgs := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %v (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}
