package gate

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/store"
)

func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.email", "gate@hive.local"},
		{"config", "user.name", "Hive Gate Test"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "app.go"), []byte("package src\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "."},
		{"commit", "-m", "initial"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	return dir
}

func TestValidatePatchSubmissionGates(t *testing.T) {
	ctx := context.Background()
	repo := initTestRepo(t)
	gatesCfg := config.DefaultConfig().Gates

	// 1. Missing SHA rejected.
	if _, err := ValidatePatchSubmission(ctx, repo, gatesCfg, ""); !errors.Is(err, store.ErrPatchGateFailed) {
		t.Fatalf("expected ErrPatchGateFailed for empty commit SHA, got %v", err)
	}

	// 2. Non-existent SHA rejected.
	if _, err := ValidatePatchSubmission(ctx, repo, gatesCfg, "deadbeef123456"); !errors.Is(err, store.ErrPatchGateFailed) {
		t.Fatalf("expected ErrPatchGateFailed for fake SHA, got %v", err)
	}

	// 3. Clean commit passes and resolves full 40-char SHA.
	sha, err := ValidatePatchSubmission(ctx, repo, gatesCfg, "HEAD")
	if err != nil || len(sha) != 40 {
		t.Fatalf("expected clean HEAD to pass with 40-char sha, got sha=%q err=%v", sha, err)
	}

	// 4. Dirty protected path rejected.
	if err := os.WriteFile(filepath.Join(repo, "src", "app.go"), []byte("package src\n// dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidatePatchSubmission(ctx, repo, gatesCfg, "HEAD"); !errors.Is(err, store.ErrPatchGateFailed) {
		t.Fatalf("expected ErrPatchGateFailed for dirty src/app.go, got %v", err)
	}

	// Commit dirty change, then verify pre_patch_cmd failure rejects.
	_ = exec.Command("git", "-C", repo, "add", ".").Run()
	_ = exec.Command("git", "-C", repo, "commit", "-m", "clean").Run()
	gatesCfg.PrePatchCmd = "echo lint failed >&2; exit 2"
	if _, err := ValidatePatchSubmission(ctx, repo, gatesCfg, "HEAD"); !errors.Is(err, store.ErrPatchGateFailed) {
		t.Fatalf("expected ErrPatchGateFailed when pre_patch_cmd fails, got %v", err)
	}

	gatesCfg.PrePatchCmd = "echo all ok"
	if _, err := ValidatePatchSubmission(ctx, repo, gatesCfg, "HEAD"); err != nil {
		t.Fatalf("expected passing pre_patch_cmd to succeed, got %v", err)
	}
}

func TestPolicyThresholds(t *testing.T) {
	gatesCfg := config.DefaultConfig().Gates
	if ShouldForceFixOnReview(gatesCfg, 1) {
		t.Fatal("round 1 should not trigger fix-on-review")
	}
	if !ShouldForceFixOnReview(gatesCfg, 2) {
		t.Fatal("round 2 should trigger fix-on-review")
	}
	if ShouldEscalateToHuman(gatesCfg, &store.BoardPost{Type: "REVIEW", Verdict: "CHANGES_REQUESTED", ReviewRound: 4}) {
		t.Fatal("round 4 should not trigger escalation")
	}
	if !ShouldEscalateToHuman(gatesCfg, &store.BoardPost{Type: "REVIEW", Verdict: "CHANGES_REQUESTED", ReviewRound: 5}) {
		t.Fatal("round 5 CHANGES_REQUESTED should trigger escalation")
	}
}
