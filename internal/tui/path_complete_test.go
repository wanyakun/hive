package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompleteDirectoryPathsAndDrillDown(t *testing.T) {
	home := t.TempDir()
	docsGit := filepath.Join(home, "Documents", "git")
	projAlpha := filepath.Join(docsGit, "alpha-app")
	projAlphaTwo := filepath.Join(docsGit, "Alpha-Service")
	projBeta := filepath.Join(docsGit, "beta-tool")
	hiddenDir := filepath.Join(docsGit, ".secret-dir")
	plainFile := filepath.Join(docsGit, "alpha-readme.txt")

	for _, d := range []string{projAlpha, projAlphaTwo, projBeta, hiddenDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(plainFile, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Empty input offers existing starting seeds (cwd parent, cwd, ~/Documents/git, etc.) collapsed with ~.
	seeds, suf := CompleteDirectoryPaths("", projAlpha, home, 8)
	if suf != "" {
		t.Fatalf("expected empty inline suffix for empty input, got %q", suf)
	}
	if len(seeds) < 2 {
		t.Fatalf("expected curated seed directories, got %v", seeds)
	}
	if seeds[0] != "~/Documents/git" {
		t.Fatalf("expected parent dir ~/Documents/git as first seed, got %v", seeds)
	}

	// 2. Trailing slash lists immediate non-hidden directories only (excludes plain files & hidden dirs).
	cands, suf := CompleteDirectoryPaths("~/Documents/git/", projAlpha, home, 8)
	if len(cands) != 3 {
		t.Fatalf("expected 3 visible subdirectories under ~/Documents/git/, got %v", cands)
	}
	for _, c := range cands {
		if strings.Contains(c, "alpha-readme.txt") || strings.Contains(c, ".secret-dir") {
			t.Fatalf("unexpected file or hidden dir in candidates: %v", cands)
		}
	}
	if suf == "" {
		t.Fatalf("expected inline suffix for trailing-slash directory listing, got empty (cands=%v)", cands)
	}

	// 3. Case-insensitive prefix matching ("~/Documents/git/alp") yields both alpha-app and Alpha-Service plus inline suffix.
	cands, suf = CompleteDirectoryPaths("~/Documents/git/alp", projAlpha, home, 8)
	if len(cands) != 2 {
		t.Fatalf("expected 2 case-insensitive matches for 'alp', got %v", cands)
	}
	if suf == "" || !strings.HasPrefix(strings.ToLower("~/Documents/git/alp"+suf), "~/documents/git/alpha-") {
		t.Fatalf("unexpected inline suffix %q for matches %v", suf, cands)
	}

	// 4. Hidden dot prefix shows hidden directory.
	hiddenCands, _ := CompleteDirectoryPaths("~/Documents/git/.", projAlpha, home, 8)
	if len(hiddenCands) != 1 || !strings.HasSuffix(hiddenCands[0], ".secret-dir") {
		t.Fatalf("expected hidden dir match for dot prefix, got %v", hiddenCands)
	}

	// 5. ApplyPathCompletion appends trailing slash for Tab drill-down without duplicating slash.
	if got := ApplyPathCompletion("~/Documents/git/alpha-app", true); got != "~/Documents/git/alpha-app/" {
		t.Fatalf("ApplyPathCompletion(addSlash=true) = %q", got)
	}
	if got := ApplyPathCompletion("~/Documents/git/alpha-app/", true); got != "~/Documents/git/alpha-app/" {
		t.Fatalf("ApplyPathCompletion must not duplicate trailing slash, got %q", got)
	}
	if got := ApplyPathCompletion("~/Documents/git/alpha-app", false); got != "~/Documents/git/alpha-app" {
		t.Fatalf("ApplyPathCompletion(addSlash=false) = %q", got)
	}
}
