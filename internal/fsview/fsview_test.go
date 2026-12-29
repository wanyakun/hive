package fsview

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSafeResolvePathPreventsTraversalAndSymlinkEscape(t *testing.T) {
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	subDir := filepath.Join(root, "src")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	insideFile := filepath.Join(subDir, "main.go")
	if err := os.WriteFile(insideFile, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Safe resolution works and normalizes to slash paths.
	abs, rel, err := SafeResolvePath(root, "src/main.go")
	if err != nil {
		t.Fatalf("expected valid path, got err: %v", err)
	}
	if rel != "src/main.go" || !strings.HasSuffix(abs, filepath.Join("src", "main.go")) {
		t.Fatalf("unexpected resolved result: abs=%q rel=%q", abs, rel)
	}

	// Lexical traversal, absolute paths, and drive-prefixed paths must all be blocked.
	for _, bad := range []string{
		"..",
		"../secret.txt",
		"src/../../secret.txt",
		"/etc/passwd",
		`\Windows\System32`,
		`C:\Windows\win.ini`,
	} {
		if _, _, err := SafeResolvePath(root, bad); !errors.Is(err, ErrPathEscape) {
			t.Fatalf("expected ErrPathEscape for %q, got err=%v", bad, err)
		}
	}

	// Symlink pointing outside root must be blocked.
	if runtime.GOOS != "windows" {
		escapeLink := filepath.Join(root, "escape_link.txt")
		if err := os.Symlink(outsideFile, escapeLink); err != nil {
			t.Fatalf("symlink failed: %v", err)
		}
		if _, _, err := SafeResolvePath(root, "escape_link.txt"); !errors.Is(err, ErrPathEscape) {
			t.Fatalf("expected ErrPathEscape for escaping symlink, got err=%v", err)
		}

		// Symlink pointing INSIDE root is permitted.
		safeLink := filepath.Join(root, "safe_link.go")
		if err := os.Symlink(insideFile, safeLink); err != nil {
			t.Fatalf("safe symlink failed: %v", err)
		}
		if _, _, err := SafeResolvePath(root, "safe_link.go"); err != nil {
			t.Fatalf("expected in-root symlink to succeed, got err=%v", err)
		}
	}
}

func TestLazyTreeListingExpandCollapseAndIgnore(t *testing.T) {
	root := t.TempDir()
	mustMkdir := func(rel string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustMkdir(".git")
	mustMkdir("node_modules/pkg")
	mustWrite(".DS_Store", "junk")
	mustWrite(".secret_hidden", "hidden")
	mustWrite(".hive.toml", "version = 1\n")
	mustWrite("README.md", "# Demo\n")
	mustWrite("cmd/app/main.go", "package main\n")
	mustWrite("alpha/a.txt", "hello\n")

	tree, err := NewTree(root, ListOptions{})
	if err != nil {
		t.Fatalf("NewTree failed: %v", err)
	}

	rows := tree.VisibleRows()
	// Expect dirs first (alpha, cmd), then files (.hive.toml, README.md). Ignored & generic dotfiles excluded.
	var names []string
	for _, r := range rows {
		names = append(names, r.Name)
	}
	wantTop := []string{"alpha", "cmd", ".hive.toml", "README.md"}
	if strings.Join(names, ",") != strings.Join(wantTop, ",") {
		t.Fatalf("unexpected top-level rows: got %v want %v", names, wantTop)
	}

	// Verify lazy loading: cmd children not expanded yet.
	if tree.IsExpanded("cmd") {
		t.Fatal("cmd should start collapsed")
	}
	expanded, err := tree.Toggle("cmd")
	if err != nil || !expanded {
		t.Fatalf("expected cmd expanded, expanded=%v err=%v", expanded, err)
	}
	rows = tree.VisibleRows()
	foundApp := false
	for _, r := range rows {
		if r.RelPath == "cmd/app" && r.Depth == 1 && r.IsDir {
			foundApp = true
		}
	}
	if !foundApp {
		t.Fatalf("expected cmd/app at depth 1 after expanding cmd, rows=%+v", rows)
	}

	// Expand nested cmd/app and verify depth 2 main.go.
	if err := tree.Expand("cmd/app"); err != nil {
		t.Fatalf("Expand cmd/app failed: %v", err)
	}
	rows = tree.VisibleRows()
	foundMain := false
	for _, r := range rows {
		if r.RelPath == "cmd/app/main.go" && r.Depth == 2 && !r.IsDir {
			foundMain = true
		}
	}
	if !foundMain {
		t.Fatalf("expected cmd/app/main.go at depth 2, rows=%+v", rows)
	}

	// Collapse cmd hides nested children.
	tree.Collapse("cmd")
	for _, r := range tree.VisibleRows() {
		if strings.HasPrefix(r.RelPath, "cmd/") {
			t.Fatalf("expected cmd children hidden after collapse, saw %+v", r)
		}
	}

	// Verify MaxEntries truncation sentinel.
	limited, trunc, err := ListDir(root, "", ListOptions{MaxEntries: 2})
	if err != nil || !trunc || len(limited) != 2 {
		t.Fatalf("expected truncated=true len=2, got trunc=%v len=%d err=%v", trunc, len(limited), err)
	}
}

func TestReadFileBinaryAndTruncationGuards(t *testing.T) {
	root := t.TempDir()

	// 1. Binary by extension (.png)
	if err := os.WriteFile(filepath.Join(root, "logo.png"), []byte("not even png bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	pngPrev, err := ReadFile(root, "logo.png", ReadOptions{})
	if err != nil || !pngPrev.IsBinary || len(pngPrev.Lines) != 0 {
		t.Fatalf("expected binary preview for .png, got %+v err=%v", pngPrev, err)
	}

	// 2. Binary by NUL byte sniffing on unknown extension
	binData := append([]byte("hello"), 0x00, 0x01, 0x02)
	if err := os.WriteFile(filepath.Join(root, "blob.dat"), binData, 0o644); err != nil {
		t.Fatal(err)
	}
	blobPrev, err := ReadFile(root, "blob.dat", ReadOptions{})
	if err != nil || !blobPrev.IsBinary {
		t.Fatalf("expected NUL-sniffed binary preview, got %+v err=%v", blobPrev, err)
	}

	// 3. Large file byte truncation (UTF-8 multi-byte safe)
	var bigBuf bytes.Buffer
	for i := 0; i < 200; i++ {
		bigBuf.WriteString(fmt.Sprintf("第 %03d 行：这是一段用于测试大文件字节截断安全性的中文内容\n", i+1))
	}
	if err := os.WriteFile(filepath.Join(root, "big.txt"), bigBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	bytePrev, err := ReadFile(root, "big.txt", ReadOptions{MaxBytes: 512, MaxLines: 500})
	if err != nil {
		t.Fatalf("ReadFile big.txt failed: %v", err)
	}
	if bytePrev.IsBinary || !bytePrev.Truncated || !strings.Contains(bytePrev.TruncateReason, "上限") {
		t.Fatalf("expected byte-truncated non-binary preview, got %+v", bytePrev)
	}

	// 4. Line truncation
	linePrev, err := ReadFile(root, "big.txt", ReadOptions{MaxBytes: 1024 * 1024, MaxLines: 15})
	if err != nil {
		t.Fatalf("ReadFile line limit failed: %v", err)
	}
	if !linePrev.Truncated || len(linePrev.Lines) != 15 {
		t.Fatalf("expected 15 truncated lines, got trunc=%v len=%d", linePrev.Truncated, len(linePrev.Lines))
	}
}

func TestHighlightAndNumberedLines(t *testing.T) {
	goCode := `package demo

/* multi-line
   block comment */
func Hello(name string) int {
	// inline comment
	msg := "hello " + name
	return 42
}
`
	prev := &FilePreview{
		RelPath:    "demo.go",
		Language:   DetectLanguage("demo.go"),
		Lines:      strings.Split(strings.TrimSuffix(goCode, "\n"), "\n"),
		TotalLines: 9,
	}
	lines := RenderNumberedLines(prev, DarkPalette(), 4)
	if len(lines) != 9 {
		t.Fatalf("expected 9 numbered lines, got %d", len(lines))
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"  1", "package", "func", "Hello", "string", "42", "\x1b[0m"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in highlighted output:\n%s", want, joined)
		}
	}

	// Test Markdown + JSON + TOML + Diff with LightPalette.
	mdPrev := &FilePreview{
		RelPath:  "README.md",
		Language: "markdown",
		Lines:    []string{"# Title", "- item `code` **bold**", "```go", "return 1", "```"},
	}
	mdLines := RenderNumberedLines(mdPrev, LightPalette(), 4)
	if len(mdLines) != 5 {
		t.Fatalf("expected 5 markdown lines, got %d", len(mdLines))
	}

	diffLines := RenderDiffLines([]string{
		"diff --git a/a.go b/a.go",
		"@@ -1,2 +1,2 @@",
		"-old",
		"+new",
		" ctx",
	}, DarkPalette(), 4)
	if len(diffLines) != 5 || !strings.Contains(diffLines[2], "\x1b[38;2;") || !strings.Contains(diffLines[3], "\x1b[38;2;") {
		t.Fatalf("expected colored diff lines, got %+v", diffLines)
	}
}

func TestReadFileDiffInGitRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=tester",
			"GIT_AUTHOR_EMAIL=tester@example.com",
			"GIT_COMMITTER_NAME=tester",
			"GIT_COMMITTER_EMAIL=tester@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
	}

	runGit("init")
	if err := os.WriteFile(filepath.Join(repo, "app.go"), []byte("package app\n\nfunc Run() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "app.go")
	runGit("commit", "-m", "init")

	// Modify tracked file and create untracked file.
	if err := os.WriteFile(filepath.Join(repo, "app.go"), []byte("package app\n\nfunc Run() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("hello world\nsecond line\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	diffPrev, err := ReadFileDiff(repo, "app.go", 200)
	if err != nil {
		t.Fatalf("ReadFileDiff tracked failed: %v", err)
	}
	joined := strings.Join(diffPrev.Lines, "\n")
	if !strings.Contains(joined, "-func Run() int { return 1 }") || !strings.Contains(joined, "+func Run() int { return 2 }") {
		t.Fatalf("unexpected tracked file diff:\n%s", joined)
	}

	untrackedPrev, err := ReadFileDiff(repo, "new.txt", 200)
	if err != nil {
		t.Fatalf("ReadFileDiff untracked failed: %v", err)
	}
	uJoined := strings.Join(untrackedPrev.Lines, "\n")
	if !strings.Contains(uJoined, "+hello world") || !strings.Contains(uJoined, "new file (untracked)") {
		t.Fatalf("unexpected untracked diff:\n%s", uJoined)
	}

	// Path traversal in ReadFileDiff must be rejected.
	if _, err := ReadFileDiff(repo, "../etc/passwd", 200); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("expected ErrPathEscape for ReadFileDiff traversal, got %v", err)
	}
}

func TestSearchFilesAndThemePalettes(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{
		"cmd/hive/main.go",
		"internal/tui/app.go",
		"docs/README.md",
		"node_modules/ignored.js",
	} {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	hits, err := SearchFiles(root, "app.go", 10)
	if err != nil {
		t.Fatalf("SearchFiles failed: %v", err)
	}
	if len(hits) != 1 || hits[0].RelPath != "internal/tui/app.go" {
		t.Fatalf("expected internal/tui/app.go hit, got %+v", hits)
	}

	// Fuzzy subsequence match.
	fuzzyHits, err := SearchFiles(root, "chmgo", 10)
	if err != nil || len(fuzzyHits) != 1 || fuzzyHits[0].RelPath != "cmd/hive/main.go" {
		t.Fatalf("expected fuzzy match cmd/hive/main.go, got %+v err=%v", fuzzyHits, err)
	}

	// Ignored dirs must never appear in search.
	ignoredHits, err := SearchFiles(root, "ignored", 10)
	if err != nil || len(ignoredHits) != 0 {
		t.Fatalf("expected 0 hits for ignored dir, got %+v err=%v", ignoredHits, err)
	}

	// Theme palettes return distinct valid hex colors.
	for _, themeID := range []string{"hive-dark", "hive-light", "tokyo-night", "catppuccin", "nord", "gruvbox"} {
		pal := PaletteForTheme(themeID)
		if !strings.HasPrefix(pal.Keyword, "#") || !strings.HasPrefix(pal.DiffAdd, "#") {
			t.Fatalf("invalid palette for theme %q: %+v", themeID, pal)
		}
	}
}

func TestSwiftHighlightMarkdownReadingAndMediaHalfBlock(t *testing.T) {
	tmp := t.TempDir()
	pal := DarkPalette()

	// 1. Swift syntax highlighting
	swiftPath := filepath.Join(tmp, "ViewModel.swift")
	swiftSrc := "import SwiftUI\nstruct AppView: View {\n    let title: String = \"Hive\"\n}\n"
	if err := os.WriteFile(swiftPath, []byte(swiftSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	swPrev, err := ReadAbsoluteFile(swiftPath, ReadOptions{})
	if err != nil {
		t.Fatalf("ReadAbsoluteFile swift failed: %v", err)
	}
	if swPrev.Language != "swift" {
		t.Fatalf("expected swift language, got %q", swPrev.Language)
	}
	swLines := RenderNumberedLinesWithTarget(swPrev, pal, 4, 2)
	if len(swLines) < 3 || !strings.Contains(swLines[1], "▶") || !strings.Contains(swLines[1], "\x1b[1;38;2;") {
		t.Fatalf("expected highlighted swift target line, got: %q", swLines[1])
	}

	// 2. Markdown rich reading view (headings, table, task list, code block)
	mdPath := filepath.Join(tmp, "README.md")
	mdSrc := "# Hive Guide\n\n- [x] Done item\n- [ ] Todo item\n\n| Name | Status |\n| --- | --- |\n| Core | OK |\n\n```go\nfunc main() {}\n```\n"
	if err := os.WriteFile(mdPath, []byte(mdSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	mdPrev, err := ReadAbsoluteFile(mdPath, ReadOptions{})
	if err != nil {
		t.Fatalf("ReadAbsoluteFile md failed: %v", err)
	}
	mdRendered := strings.Join(RenderMarkdownDocument(mdPrev, pal, 64), "\n")
	if !strings.Contains(mdRendered, "Hive Guide") ||
		!strings.Contains(mdRendered, "☑") ||
		!strings.Contains(mdRendered, "☐") ||
		!strings.Contains(mdRendered, "┌") ||
		!strings.Contains(mdRendered, "╭─ go") {
		t.Fatalf("markdown reading view missing expected rich elements:\n%s", mdRendered)
	}

	// 3. Multimedia PNG half-block TrueColor rendering
	pngPath := filepath.Join(tmp, "sample.png")
	img := image.NewRGBA(image.Rect(0, 0, 16, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{R: 60, G: 180, B: 240, A: 255})
		}
	}
	f, err := os.Create(pngPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	if DetectMediaKind(pngPath) != MediaImage {
		t.Fatalf("expected MediaImage for png")
	}
	mp, err := BuildMediaPreview(pngPath, 60, 20)
	if err != nil {
		t.Fatalf("BuildMediaPreview failed: %v", err)
	}
	if mp.WidthPx != 16 || mp.HeightPx != 12 || len(mp.CanvasRows) == 0 {
		t.Fatalf("unexpected media preview: %+v", mp)
	}
	if !strings.Contains(mp.CanvasRows[0], "▀") || !strings.Contains(mp.CanvasRows[0], "\x1b[38;2;") {
		t.Fatalf("expected 24-bit TrueColor half-block row, got: %q", mp.CanvasRows[0])
	}
}
