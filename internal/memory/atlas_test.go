package memory

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func runGitForAtlasTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return string(out)
}

func TestBuildL0AtlasMultiLanguagePlainFolderBoundsAndCleanGit(t *testing.T) {
	// 1. Multi-language Git repository: verify fast L0 scan (< 200ms) and clean git status via info/exclude.
	gitRepo := t.TempDir()
	runGitForAtlasTest(t, gitRepo, "init", "-b", "main")
	runGitForAtlasTest(t, gitRepo, "config", "user.email", "test@example.com")
	runGitForAtlasTest(t, gitRepo, "config", "user.name", "Test")

	files := map[string]string{
		"go.mod":             "module example.com/demo\n\ngo 1.23\n",
		"README.md":          "# Demo Multi-Lang Repo\n核心后端与移动端一体化演示仓库。\n",
		"pyproject.toml":     "[project]\nname = \"svc\"\n",
		"package.json":       `{"name":"web-ui"}`,
		"ios/App.xcodeproj/project.pbxproj": "// xcodeproj\n",
		"android/build.gradle":              "plugins {}\n",
	}
	for rel, body := range files {
		full := filepath.Join(gitRepo, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGitForAtlasTest(t, gitRepo, "add", ".")
	runGitForAtlasTest(t, gitRepo, "commit", "-m", "initial")

	start := time.Now()
	doc, err := BuildL0Atlas(gitRepo, nil)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("BuildL0Atlas on git repo failed: %v", err)
	}
	if elapsed > 200*time.Millisecond {
		t.Logf("note: L0 scan took %v (race detector overhead may apply)", elapsed)
	}
	if !doc.Exists || doc.Level != "L0" || doc.ByteSize == 0 || doc.ByteSize > MaxAtlasBytes {
		t.Fatalf("unexpected L0 atlas doc: exists=%v level=%q bytes=%d", doc.Exists, doc.Level, doc.ByteSize)
	}
	if !strings.Contains(doc.Content, "README.md") {
		t.Fatalf("expected README.md entry in L0 atlas:\n%s", doc.Content)
	}

	// Verify `.git/info/exclude` hides `.hive/` so git status is 100% clean.
	statusOut := runGitForAtlasTest(t, gitRepo, "status", "--porcelain")
	if strings.TrimSpace(statusOut) != "" {
		t.Fatalf("expected zero dirty files after BuildL0Atlas, got:\n%s", statusOut)
	}

	// 2. Pure non-Git plain folder with multiple subfolders.
	plainDir := t.TempDir()
	for _, sub := range []string{"chapter-1", "chapter-2", "assets"} {
		if err := os.MkdirAll(filepath.Join(plainDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(plainDir, sub, "notes.md"), []byte("# "+sub+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	plainStart := time.Now()
	plainDoc, err := BuildL0Atlas(plainDir, nil)
	plainElapsed := time.Since(plainStart)
	if err != nil {
		t.Fatalf("BuildL0Atlas on plain folder failed: %v", err)
	}
	if plainElapsed > 200*time.Millisecond {
		t.Fatalf("expected plain folder L0 scan < 200ms, got %v", plainElapsed)
	}
	if !plainDoc.Exists || !strings.Contains(plainDoc.Content, "chapter-1") || !strings.Contains(plainDoc.Content, "chapter-2") {
		t.Fatalf("expected plain subfolders in L0 atlas:\n%s", plainDoc.Content)
	}

	// 3. UTF-8 safe 8 KiB disk bound and 4 KiB prompt excerpt bound + symlink preservation.
	hugeCJK := "# 拓扑图谱\n" + strings.Repeat("模块职责边界与接口契约说明——支持中英文混合截断。", 400)
	written, err := WriteAtlas(plainDir, hugeCJK, "L1")
	if err != nil {
		t.Fatalf("WriteAtlas oversized failed: %v", err)
	}
	if written.ByteSize > MaxAtlasBytes || !utf8.ValidString(written.Content) {
		t.Fatalf("WriteAtlas violated 8KiB/UTF-8 invariant: bytes=%d valid=%v", written.ByteSize, utf8.ValidString(written.Content))
	}
	excerpt := PromptAtlasExcerpt(written.Content)
	if len(excerpt) > MaxPromptAtlasBytes || !utf8.ValidString(excerpt) {
		t.Fatalf("PromptAtlasExcerpt violated 4KiB/UTF-8 invariant: bytes=%d valid=%v", len(excerpt), utf8.ValidString(excerpt))
	}

	// Symlink preservation test: writing through symlink keeps symlink intact and updates target.
	linkedDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(linkedDir, ".hive"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(AtlasPath(plainDir), AtlasPath(linkedDir)); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteAtlas(linkedDir, "# Shared Updated L1 Atlas\n", "L1"); err != nil {
		t.Fatalf("WriteAtlas through symlink failed: %v", err)
	}
	fi, lerr := os.Lstat(AtlasPath(linkedDir))
	if lerr != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("WriteAtlas broke symlink on derived directory: err=%v mode=%v", lerr, fi)
	}
	reRead, err := ReadAtlas(plainDir)
	if err != nil || !strings.Contains(reRead.Content, "Shared Updated L1 Atlas") || reRead.Level != "L1" {
		t.Fatalf("expected source atlas updated through symlink, got err=%v doc=%+v", err, reRead)
	}
}

func TestBuildL0AtlasTwoLevelSwiftVenvAndTestScripts(t *testing.T) {
	ws := t.TempDir()
	iosRepo := filepath.Join(ws, "perf-ios")
	pyRepo := filepath.Join(ws, "polygenix")
	damRepo := filepath.Join(ws, "js-dam")

	for _, r := range []string{iosRepo, pyRepo, damRepo} {
		if err := os.MkdirAll(r, 0o755); err != nil {
			t.Fatal(err)
		}
		runGitForAtlasTest(t, r, "init", "-b", "main")
		runGitForAtlasTest(t, r, "config", "user.email", "test@example.com")
		runGitForAtlasTest(t, r, "config", "user.name", "Test")
	}

	// Nested 2nd-level Xcode project & scripts/*.sh inside perf-ios
	for rel, body := range map[string]string{
		"perf-ios/perf-ios/perf-ios.xcodeproj/project.pbxproj": "// xcodeproj\n",
		"perf-ios/scripts/run_loopi_device_tests.sh":           "#!/usr/bin/env bash\n",
		"perf-ios/scripts/clean_stage.sh":                      "#!/usr/bin/env bash\n",
		"polygenix/pyproject.toml":                             "[project]\nname = \"polygenix\"\n",
		"polygenix/.venv/bin/pytest":                           "#!/usr/bin/env bash\n",
		"js-dam/server/package.json":                           `{"name":"dam-server"}`,
	} {
		full := filepath.Join(ws, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	doc, err := BuildL0Atlas(ws, nil)
	if err != nil {
		t.Fatalf("BuildL0Atlas failed: %v", err)
	}
	for _, want := range []string{
		"| `perf-ios` | `perf-ios` | Git (`main`) | Swift/Apple |",
		"| `js-dam` | `js-dam` | Git (`main`) | Node/TS |",
		"`.venv/bin/pytest`",
		"`bash scripts/run_loopi_device_tests.sh`",
		"反温水煮青蛙熔断",
		"wait=true",
	} {
		if !strings.Contains(doc.Content, want) {
			t.Fatalf("expected %q in L0 atlas, got:\n%s", want, doc.Content)
		}
	}
}
