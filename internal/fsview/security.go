package fsview

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

var (
	// ErrPathEscape is returned when a requested path attempts to traverse outside the workspace root.
	ErrPathEscape = errors.New("path escapes workspace root")
	// ErrInvalidRoot is returned when the workspace root is empty or not an existing directory.
	ErrInvalidRoot = errors.New("invalid workspace root")
)

var defaultIgnoredNames = map[string]bool{
	".git":         true,
	".DS_Store":    true,
	"node_modules": true,
	"target":       true,
	"__pycache__":  true,
	".pytest_cache": true,
	".mypy_cache":  true,
	".ruff_cache":  true,
	".next":        true,
	".nuxt":        true,
	".venv":        true,
	"venv":         true,
}

var binaryExtensions = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".bmp": true, ".ico": true, ".icns": true, ".tif": true, ".tiff": true, ".heic": true, ".heif": true,
	".pdf": true, ".zip": true, ".tar": true, ".gz": true, ".tgz": true, ".bz2": true, ".xz": true, ".7z": true, ".rar": true,
	".wasm": true, ".exe": true, ".dll": true, ".dylib": true, ".so": true, ".o": true, ".a": true, ".bin": true,
	".db": true, ".sqlite": true, ".sqlite3": true, ".db-wal": true, ".db-shm": true,
	".ttf": true, ".otf": true, ".woff": true, ".woff2": true,
	".mp3": true, ".wav": true, ".flac": true, ".ogg": true, ".m4a": true, ".aac": true, ".opus": true,
	".mp4": true, ".mov": true, ".m4v": true, ".webm": true, ".mkv": true, ".avi": true,
	".class": true, ".jar": true, ".pyc": true, ".pyo": true,
}

// CanonicalRoot resolves root to a clean absolute path with symlinks evaluated.
func CanonicalRoot(root string) (string, error) {
	trimmed := strings.TrimSpace(root)
	if trimmed == "" {
		return "", ErrInvalidRoot
	}
	absRoot, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidRoot, err)
	}
	fi, err := os.Stat(absRoot)
	if err != nil || !fi.IsDir() {
		return "", fmt.Errorf("%w: %s", ErrInvalidRoot, absRoot)
	}
	if realRoot, err := filepath.EvalSymlinks(absRoot); err == nil {
		return filepath.Clean(realRoot), nil
	}
	return filepath.Clean(absRoot), nil
}

// SafeResolvePath resolves rel inside root and guarantees the final target (including symlinks)
// cannot escape root. Returns (realAbsPath, normalizedSlashRelPath, error).
func SafeResolvePath(root, rel string) (string, string, error) {
	realRoot, err := CanonicalRoot(root)
	if err != nil {
		return "", "", err
	}

	cleaned := strings.TrimSpace(rel)
	if cleaned == "" || cleaned == "." {
		return realRoot, "", nil
	}

	// Reject explicit absolute paths or Windows drive-prefixed paths immediately.
	if filepath.IsAbs(cleaned) || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, `\`) {
		return "", "", fmt.Errorf("%w: absolute path %q", ErrPathEscape, rel)
	}
	if len(cleaned) >= 2 && cleaned[1] == ':' {
		return "", "", fmt.Errorf("%w: drive path %q", ErrPathEscape, rel)
	}

	// Normalize separators and check lexical traversal before touching the filesystem.
	normRel := filepath.Clean(filepath.FromSlash(strings.ReplaceAll(cleaned, `\`, "/")))
	if normRel == "." {
		return realRoot, "", nil
	}
	if normRel == ".." || strings.HasPrefix(normRel, ".."+string(filepath.Separator)) || filepath.IsAbs(normRel) {
		return "", "", fmt.Errorf("%w: %q", ErrPathEscape, rel)
	}

	candidate := filepath.Join(realRoot, normRel)

	// Verify lexical containment first.
	if !isWithinRoot(realRoot, candidate) {
		return "", "", fmt.Errorf("%w: %q", ErrPathEscape, rel)
	}

	// Evaluate symlinks to block symlink escapes pointing outside realRoot.
	resolved, err := evalSymlinksOrNearestParent(candidate)
	if err != nil {
		return "", "", err
	}
	if !isWithinRoot(realRoot, resolved) {
		return "", "", fmt.Errorf("%w: symlink escapes root (%q)", ErrPathEscape, rel)
	}

	relOut, err := filepath.Rel(realRoot, candidate)
	if err != nil || relOut == ".." || strings.HasPrefix(relOut, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("%w: %q", ErrPathEscape, rel)
	}
	if relOut == "." {
		relOut = ""
	}
	return resolved, filepath.ToSlash(relOut), nil
}

func isWithinRoot(realRoot, target string) bool {
	rel, err := filepath.Rel(realRoot, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func evalSymlinksOrNearestParent(path string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved), nil
	}
	// If the leaf does not exist, walk up to the nearest existing ancestor and evaluate symlinks there.
	cur := filepath.Clean(path)
	var suffix []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(path), nil
		}
		suffix = append([]string{filepath.Base(cur)}, suffix...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, suffix...)
			return filepath.Clean(filepath.Join(parts...)), nil
		}
	}
}

// IsDefaultIgnored reports whether a directory/file entry name is noise that should be skipped by default.
func IsDefaultIgnored(name string) bool {
	return defaultIgnoredNames[name]
}

// DetectLanguage infers a lightweight syntax language tag from a filename or path.
func DetectLanguage(path string) string {
	base := strings.ToLower(filepath.Base(path))
	switch base {
	case "makefile", "gnumakefile":
		return "makefile"
	case "dockerfile":
		return "shell"
	case "go.mod", "go.sum":
		return "go"
	case "cargo.toml", "cargo.lock":
		return "toml"
	}

	ext := strings.ToLower(filepath.Ext(base))
	switch ext {
	case ".go":
		return "go"
	case ".rs":
		return "rust"
	case ".py", ".pyi":
		return "python"
	case ".ts", ".tsx", ".mts", ".cts":
		return "typescript"
	case ".js", ".jsx", ".mjs", ".cjs":
		return "javascript"
	case ".json", ".jsonc":
		return "json"
	case ".toml":
		return "toml"
	case ".yaml", ".yml":
		return "yaml"
	case ".md", ".markdown", ".mdx":
		return "markdown"
	case ".sh", ".bash", ".zsh", ".fish":
		return "shell"
	case ".sql":
		return "sql"
	case ".c", ".h":
		return "c"
	case ".cc", ".cpp", ".cxx", ".hpp", ".hh":
		return "cpp"
	case ".m", ".mm":
		return "objc"
	case ".swift":
		return "swift"
	case ".kt", ".kts":
		return "kotlin"
	case ".java":
		return "java"
	case ".cs":
		return "csharp"
	case ".rb":
		return "ruby"
	case ".php":
		return "php"
	case ".dart":
		return "dart"
	case ".vue", ".svelte":
		return "html"
	case ".html", ".htm", ".xml", ".svg":
		return "html"
	case ".css", ".scss", ".less":
		return "css"
	case ".diff", ".patch":
		return "diff"
	default:
		return "text"
	}
}

// IsBinaryExtension reports whether path has a known binary file extension.
func IsBinaryExtension(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return binaryExtensions[ext]
}

// IsLikelyBinary sniffs up to the first 8 KiB of data to detect binary files reliably.
func IsLikelyBinary(sample []byte) bool {
	if len(sample) == 0 {
		return false
	}
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}

	// Trim trailing incomplete UTF-8 sequence that may result from slicing at 8192 bytes.
	validSample := trimTrailingPartialUTF8(sample)
	if len(validSample) == 0 {
		return false
	}

	nonTextBytes := 0
	for i := 0; i < len(validSample); {
		r, size := utf8.DecodeRune(validSample[i:])
		if r == utf8.RuneError && size == 1 {
			nonTextBytes++
			i++
			continue
		}
		if r < 0x20 && r != '\n' && r != '\r' && r != '\t' && r != '\f' && r != '\v' && r != '\b' && r != 0x1b {
			nonTextBytes++
		}
		i += size
	}
	// If > 15% of bytes are invalid UTF-8 or non-text control characters, treat as binary.
	return nonTextBytes*100 > len(validSample)*15
}

func trimTrailingPartialUTF8(b []byte) []byte {
	n := len(b)
	for cut := 0; cut < 4 && n-cut > 0; cut++ {
		if utf8.Valid(b[:n-cut]) {
			return b[:n-cut]
		}
	}
	return b
}
