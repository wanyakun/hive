package cockpit

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDetectLinkInPaneLines_FilesURLsAndWrappedPaths(t *testing.T) {
	tmp := t.TempDir()
	codeFile := filepath.Join(tmp, "internal", "app.swift")
	mdFile := filepath.Join(tmp, "docs", "guide.md")
	imgFile := filepath.Join(tmp, "assets", "banner_2026_very_long_filename_test.png")
	for _, f := range []string{codeFile, mdFile, imgFile} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("demo\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	roots := []string{tmp}

	// 1. Function-wrapped path with line & column: `Read(internal/app.swift:42:8)`
	line1 := "• Read(internal/app.swift:42:8) 完成"
	hit, ok := DetectLinkInPaneLines([]string{line1}, 80, 0, 14, roots)
	if !ok || hit.Kind != LinkKindFile {
		t.Fatalf("expected file link hit, got ok=%v hit=%+v", ok, hit)
	}
	if hit.Line != 42 || hit.Col != 8 {
		t.Fatalf("expected line=42 col=8, got %d:%d", hit.Line, hit.Col)
	}

	// 2. Markdown link with `#L18`
	line2 := "查看文档 docs/guide.md#L18 获取详情"
	// "查看文档 " = 4*2 + 1 = 9 display columns; click at col 14 lands inside `docs/guide.md#L18`.
	hit2, ok2 := DetectLinkInPaneLines([]string{line2}, 80, 0, 14, roots)
	if !ok2 || hit2.Kind != LinkKindFile || hit2.Line != 18 {
		t.Fatalf("expected md link hit with line=18, got ok=%v hit=%+v", ok2, hit2)
	}

	// 3. Clicking on plain text outside link must NOT trigger false hit!
	if _, bad := DetectLinkInPaneLines([]string{line2}, 80, 0, 2, roots); bad {
		t.Fatalf("expected no link hit on plain Chinese text")
	}

	// 4. Wrapped absolute image path split across 2 rows of width 36
	fullImgLine := "img=" + imgFile
	if len(fullImgLine) > 36 {
		rowA := fullImgLine[:36]
		rowB := fullImgLine[36:]
		hit3, ok3 := DetectLinkInPaneLines([]string{rowA, rowB}, 36, 1, 5, roots)
		if !ok3 || hit3.Kind != LinkKindFile || filepath.Base(hit3.AbsPath) != filepath.Base(imgFile) {
			t.Fatalf("expected wrapped image link hit, got ok=%v hit=%+v", ok3, hit3)
		}
	}

	// 5. Web URL
	lineURL := "开源地址: https://github.com/wanyakun/hive。"
	hitURL, okURL := DetectLinkInPaneLines([]string{lineURL}, 80, 0, 16, roots)
	if !okURL || hitURL.Kind != LinkKindURL || hitURL.URL != "https://github.com/wanyakun/hive" {
		t.Fatalf("expected URL hit, got ok=%v hit=%+v", okURL, hitURL)
	}

	// 6. OSC-8 file:// hyperlink
	hitOsc, okOsc := ResolveClickedHyperlink("file://"+codeFile+"#L9", roots)
	if !okOsc || hitOsc.Kind != LinkKindFile || hitOsc.Line != 9 {
		t.Fatalf("expected OSC-8 file hit, got ok=%v hit=%+v", okOsc, hitOsc)
	}
}
