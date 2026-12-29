package gate

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/store"
)

func TestWritingAndResearchDeliverableGates(t *testing.T) {
	ctx := context.Background()
	gatesCfg := config.DefaultConfig().Gates

	// Non-git directory in writing mode.
	docDir := t.TempDir()
	writingSess := &store.Session{
		ID:       "hs_write_1",
		RepoRoot: docDir,
		Mode:     "writing",
	}

	// 1. Empty directory + empty body rejected.
	if _, _, err := ValidateMultiRepoPatchSubmission(ctx, writingSess, nil, gatesCfg, "", nil, ""); !errors.Is(err, store.ErrPatchGateFailed) {
		t.Fatalf("expected ErrPatchGateFailed for empty writing dir & empty body, got %v", err)
	}

	// 2. Empty directory + non-empty clean body succeeds with deterministic doc-sha256:<12hex>.
	hashBody1, _, err := ValidateMultiRepoPatchSubmission(ctx, writingSess, nil, gatesCfg, "", nil, "第一章节初稿已完成审阅。")
	if err != nil {
		t.Fatalf("expected non-empty body in writing mode to pass, got %v", err)
	}
	if !strings.HasPrefix(hashBody1, "doc-sha256:") || len(hashBody1) != len("doc-sha256:")+12 {
		t.Fatalf("unexpected doc-sha256 format: %q", hashBody1)
	}

	// 3. Explicit missing file MUST fail.
	if _, _, err := ValidateMultiRepoPatchSubmission(ctx, writingSess, nil, gatesCfg, "", nil, "nonexistent.md"); !errors.Is(err, store.ErrPatchGateFailed) {
		t.Fatalf("expected ErrPatchGateFailed for missing explicit file, got %v", err)
	}

	// 4. Explicit empty file MUST fail.
	emptyPath := filepath.Join(docDir, "empty.md")
	if err := os.WriteFile(emptyPath, []byte("   \n\t "), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ValidateMultiRepoPatchSubmission(ctx, writingSess, nil, gatesCfg, "", nil, emptyPath); !errors.Is(err, store.ErrPatchGateFailed) {
		t.Fatalf("expected ErrPatchGateFailed for empty file, got %v", err)
	}

	// 5. Explicit file containing Git conflict marker '<<<<<<<' MUST fail.
	conflictPath := filepath.Join(docDir, "conflict.md")
	if err := os.WriteFile(conflictPath, []byte("# Draft\n<<<<<<< HEAD\nversion A\n=======\nversion B\n>>>>>>> branch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ValidateMultiRepoPatchSubmission(ctx, writingSess, nil, gatesCfg, "", nil, conflictPath); !errors.Is(err, store.ErrPatchGateFailed) {
		t.Fatalf("expected ErrPatchGateFailed for conflict marker, got %v", err)
	}
	_ = os.Remove(conflictPath)

	// 6. Explicit file containing invalid UTF-8 bytes MUST fail.
	badUTF8Path := filepath.Join(docDir, "bad.txt")
	if err := os.WriteFile(badUTF8Path, []byte{0xff, 0xfe, 0xfd, 'a', 'b'}, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ValidateMultiRepoPatchSubmission(ctx, writingSess, nil, gatesCfg, "", nil, badUTF8Path); !errors.Is(err, store.ErrPatchGateFailed) {
		t.Fatalf("expected ErrPatchGateFailed for invalid UTF-8 file, got %v", err)
	}
	_ = os.Remove(badUTF8Path)
	_ = os.Remove(emptyPath)

	// 7. Valid UTF-8 Markdown file passes with deterministic snapshot hash and changes when edited.
	draftPath := filepath.Join(docDir, "report.md")
	if err := os.WriteFile(draftPath, []byte("# 调研报告\n\n完整结论与数据支撑。\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	researchSess := &store.Session{ID: "hs_res_1", RepoRoot: docDir, Mode: "research"}
	h1, _, err := ValidateMultiRepoPatchSubmission(ctx, researchSess, nil, gatesCfg, "", nil, draftPath)
	if err != nil {
		t.Fatalf("expected valid report.md to pass, got %v", err)
	}
	h2, _, err := ValidateMultiRepoPatchSubmission(ctx, researchSess, nil, gatesCfg, "", nil, "report.md")
	if err != nil || h1 != h2 {
		t.Fatalf("expected deterministic hash for same deliverable, got h1=%q h2=%q err=%v", h1, h2, err)
	}

	// Implicit directory scan picks up report.md cleanly even with empty body.
	hScan, _, err := ValidateMultiRepoPatchSubmission(ctx, researchSess, nil, gatesCfg, "", nil, "")
	if err != nil || hScan != h1 {
		t.Fatalf("expected directory scan to hash report.md identically, got hScan=%q h1=%q err=%v", hScan, h1, err)
	}

	// Editing report.md produces a different doc-sha256 fingerprint.
	if err := os.WriteFile(draftPath, []byte("# 调研报告 v2\n\n更新后的结论。\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h3, _, err := ValidateMultiRepoPatchSubmission(ctx, researchSess, nil, gatesCfg, "", nil, draftPath)
	if err != nil || h3 == h1 {
		t.Fatalf("expected updated document to yield new fingerprint, got h3=%q h1=%q err=%v", h3, h1, err)
	}
}

func TestMultiRepoGitPatchSubmissionGates(t *testing.T) {
	ctx := context.Background()
	gatesCfg := config.DefaultConfig().Gates

	mainRepo := initTestRepo(t)
	apiRepo := initTestRepo(t)
	iosRepo := initTestRepo(t)

	sess := &store.Session{
		ID:       "hs_multi_1",
		RepoRoot: mainRepo,
		Mode:     "team",
		SubRepos: []store.SubRepoSpec{
			{Name: "api-py", Path: apiRepo, IsGit: true, EffectivePath: apiRepo},
			{Name: "ios", Path: iosRepo, IsGit: true, EffectivePath: iosRepo},
		},
	}

	// 1. Multi-repo commitsMap validates both repos and returns canonical 40-char SHAs.
	primarySHA, resolvedMap, err := ValidateMultiRepoPatchSubmission(
		ctx, sess, &store.Member{Name: "fullstack", PrimaryRepo: "api-py"}, gatesCfg,
		"", map[string]string{"api-py": "HEAD", "ios": "HEAD"}, "both repos updated",
	)
	if err != nil {
		t.Fatalf("multi-repo clean commitsMap should pass, got %v", err)
	}
	if len(primarySHA) != 40 || len(resolvedMap["api-py"]) != 40 || len(resolvedMap["ios"]) != 40 {
		t.Fatalf("expected 40-char canonical SHAs, got primary=%q map=%+v", primarySHA, resolvedMap)
	}
	if primarySHA != resolvedMap["api-py"] {
		t.Fatalf("expected primarySHA to follow author primary_repo api-py, got primary=%q api=%q", primarySHA, resolvedMap["api-py"])
	}

	// 2. Dirty file in ios sub-repo rejects the entire multi-repo PATCH.
	if err := os.WriteFile(filepath.Join(iosRepo, "src", "app.go"), []byte("package src\n// dirty ios\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ValidateMultiRepoPatchSubmission(
		ctx, sess, nil, gatesCfg,
		"", map[string]string{"api-py": "HEAD", "ios": "HEAD"}, "dirty ios",
	); !errors.Is(err, store.ErrPatchGateFailed) {
		t.Fatalf("expected ErrPatchGateFailed when ios sub-repo is dirty, got %v", err)
	}

	// Restore clean ios repo.
	_ = exec.Command("git", "-C", iosRepo, "checkout", "--", "src/app.go").Run()

	// 3. Unknown sub-repo key in commitsMap MUST fail.
	if _, _, err := ValidateMultiRepoPatchSubmission(
		ctx, sess, nil, gatesCfg,
		"", map[string]string{"unknown-repo": "HEAD"}, "bad key",
	); !errors.Is(err, store.ErrPatchGateFailed) {
		t.Fatalf("expected ErrPatchGateFailed for unknown sub-repo key, got %v", err)
	}

	// 4. Single-repo backwards compatibility: member with PrimaryRepo="api-py" validates against apiRepo.
	shaSingle, mapSingle, err := ValidateMultiRepoPatchSubmission(
		ctx, sess, &store.Member{Name: "py", PrimaryRepo: "api-py"}, gatesCfg,
		"HEAD", nil, "single repo patch",
	)
	if err != nil || len(shaSingle) != 40 || mapSingle != nil {
		t.Fatalf("expected single-repo primary_repo patch to pass, got sha=%q map=%+v err=%v", shaSingle, mapSingle, err)
	}
}
