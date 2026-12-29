package fsview

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	DefaultMaxFileBytes = 512 * 1024 // 512 KiB
	DefaultMaxFileLines = 2000
)

// ReadOptions configures byte and line truncation guardrails for safe file previews.
type ReadOptions struct {
	MaxBytes int64
	MaxLines int
}

// FilePreview holds safely read file content or binary/truncation metadata.
type FilePreview struct {
	RelPath        string
	AbsPath        string
	Size           int64
	Language       string
	IsBinary       bool
	Truncated      bool
	TruncateReason string
	Lines          []string
	TotalLines     int
}

// ReadFile safely reads a workspace file with path-traversal protection, binary detection,
// and strict memory-bounded byte & line truncation.
func ReadFile(root, relPath string, opts ReadOptions) (*FilePreview, error) {
	absPath, normRel, err := SafeResolvePath(root, relPath)
	if err != nil {
		return nil, err
	}
	return readResolvedFile(absPath, normRel, opts)
}

// ReadAbsoluteFile reads an explicit local file path clicked by the user (for example
// pasted screenshots under ~/.hive/pasted-images/ or files in sibling repositories).
func ReadAbsoluteFile(absPath string, opts ReadOptions) (*FilePreview, error) {
	cleaned := strings.TrimSpace(absPath)
	if cleaned == "" {
		return nil, fmt.Errorf("文件路径为空")
	}
	resolved, err := filepath.Abs(cleaned)
	if err != nil {
		return nil, err
	}
	if realP, serr := filepath.EvalSymlinks(resolved); serr == nil {
		resolved = realP
	}
	return readResolvedFile(resolved, filepath.Base(resolved), opts)
}

func readResolvedFile(absPath, normRel string, opts ReadOptions) (*FilePreview, error) {
	fi, err := os.Stat(absPath)
	if err != nil {
		return nil, err
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("%q is a directory", normRel)
	}

	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxFileBytes
	}
	maxLines := opts.MaxLines
	if maxLines <= 0 {
		maxLines = DefaultMaxFileLines
	}

	preview := &FilePreview{
		RelPath:  normRel,
		AbsPath:  absPath,
		Size:     fi.Size(),
		Language: DetectLanguage(normRel),
	}

	if IsBinaryExtension(normRel) {
		preview.IsBinary = true
		return preview, nil
	}

	f, err := os.Open(absPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	// Read at most maxBytes + 1 bytes so huge files never blow memory.
	buf, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}

	byteTruncated := false
	if int64(len(buf)) > maxBytes {
		buf = trimTrailingPartialUTF8(buf[:maxBytes])
		byteTruncated = true
	}

	if IsLikelyBinary(buf) {
		preview.IsBinary = true
		return preview, nil
	}

	normalized := strings.ReplaceAll(string(buf), "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	normalized = strings.TrimSuffix(normalized, "\n")

	var lines []string
	if len(buf) > 0 {
		lines = strings.Split(normalized, "\n")
	}

	lineTruncated := false
	if len(lines) > maxLines {
		lines = lines[:maxLines]
		lineTruncated = true
	}

	preview.Lines = lines
	preview.TotalLines = len(lines)
	if byteTruncated && lineTruncated {
		preview.Truncated = true
		preview.TruncateReason = fmt.Sprintf("文件超过 %s 且超过 %d 行，已安全截断", FormatByteSize(maxBytes), maxLines)
	} else if byteTruncated {
		preview.Truncated = true
		preview.TruncateReason = fmt.Sprintf("文件大小 %s 超过 %s 上限，已安全截断", FormatByteSize(fi.Size()), FormatByteSize(maxBytes))
	} else if lineTruncated {
		preview.Truncated = true
		preview.TruncateReason = fmt.Sprintf("内容超过 %d 行上限，已安全截断", maxLines)
	}
	return preview, nil
}

// ReadFileDiff retrieves the unified Git diff (unstaged + staged) for a single file inside root.
// If the file is untracked and non-binary, it synthesizes a green "+" unified preview.
func ReadFileDiff(root, relPath string, maxLines int) (*FilePreview, error) {
	realRoot, err := CanonicalRoot(root)
	if err != nil {
		return nil, err
	}
	// Validate relPath safely even if file was deleted from working tree (evalSymlinksOrNearestParent handles missing leaves).
	absPath, normRel, err := SafeResolvePath(realRoot, relPath)
	if err != nil {
		return nil, err
	}
	if maxLines <= 0 {
		maxLines = DefaultMaxFileLines
	}

	var diffBuilder strings.Builder
	runGitDiff := func(extraArgs ...string) string {
		args := append([]string{"-C", realRoot, "diff", "--no-color"}, extraArgs...)
		args = append(args, "--", normRel)
		cmd := exec.Command("git", args...)
		out, gerr := cmd.Output()
		if gerr != nil {
			return ""
		}
		return strings.TrimRight(string(out), "\n")
	}

	if d1 := runGitDiff(); d1 != "" {
		diffBuilder.WriteString(d1)
	}
	if d2 := runGitDiff("--cached"); d2 != "" {
		if diffBuilder.Len() > 0 {
			diffBuilder.WriteString("\n")
		}
		diffBuilder.WriteString(d2)
	}

	raw := strings.TrimRight(diffBuilder.String(), "\n")
	if raw == "" {
		// Check if it's an untracked file on disk -> synthesize added lines preview.
		if fi, serr := os.Stat(absPath); serr == nil && !fi.IsDir() {
			fp, rerr := ReadFile(realRoot, normRel, ReadOptions{MaxBytes: DefaultMaxFileBytes, MaxLines: maxLines})
			if rerr == nil {
				if fp.IsBinary {
					return &FilePreview{
						RelPath:  normRel,
						AbsPath:  absPath,
						Size:     fp.Size,
						Language: "diff",
						IsBinary: true,
					}, nil
				}
				synth := make([]string, 0, len(fp.Lines)+4)
				synth = append(synth,
					fmt.Sprintf("diff --git a/%s b/%s", normRel, normRel),
					"new file (untracked)",
					"--- /dev/null",
					"+++ b/"+normRel,
					fmt.Sprintf("@@ -0,0 +1,%d @@", len(fp.Lines)),
				)
				for _, l := range fp.Lines {
					synth = append(synth, "+"+l)
				}
				return &FilePreview{
					RelPath:        normRel,
					AbsPath:        absPath,
					Size:           fp.Size,
					Language:       "diff",
					Truncated:      fp.Truncated,
					TruncateReason: fp.TruncateReason,
					Lines:          synth,
					TotalLines:     len(synth),
				}, nil
			}
		}
		return &FilePreview{
			RelPath:  normRel,
			AbsPath:  absPath,
			Language: "diff",
			Lines:    nil,
		}, nil
	}

	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	truncated := false
	reason := ""
	if len(lines) > maxLines {
		lines = lines[:maxLines]
		truncated = true
		reason = fmt.Sprintf("Diff 超过 %d 行上限，已安全截断", maxLines)
	}
	return &FilePreview{
		RelPath:        normRel,
		AbsPath:        absPath,
		Size:           int64(len(raw)),
		Language:       "diff",
		Truncated:      truncated,
		TruncateReason: reason,
		Lines:          lines,
		TotalLines:     len(lines),
	}, nil
}

// FormatByteSize renders a human-readable byte size string (e.g. "12.4 KB").
func FormatByteSize(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024.0)
	case n < 1024*1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024.0*1024.0))
	default:
		return fmt.Sprintf("%.2f GB", float64(n)/(1024.0*1024.0*1024.0))
	}
}
