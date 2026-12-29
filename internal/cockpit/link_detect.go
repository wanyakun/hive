package cockpit

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// LinkKind classifies a clicked hyperlink or file path inside a terminal pane.
type LinkKind string

const (
	LinkKindURL  LinkKind = "url"
	LinkKindFile LinkKind = "file"
)

// DetectedClickLink represents a resolved clickable URL or local file target under the mouse cursor.
type DetectedClickLink struct {
	Kind      LinkKind
	RawText   string
	URL       string
	AbsPath   string
	Line      int
	Col       int
	IsDir     bool
	Display   string
}

var (
	reURLSpan      = regexp.MustCompile(`https?://[^\s<>"'` + "`" + `)\]}]+`)
	reFileLineHash = regexp.MustCompile(`^(.*?)#L(\d+)(?:-L?\d+)?$`)
	reFileLineCol  = regexp.MustCompile(`^(.*?):(\d+)(?::(\d+))?$`)
)

// ResolveClickedHyperlink parses an explicit OSC-8 hyperlink (such as `file:///path:line` or `https://...`).
func ResolveClickedHyperlink(rawHyperlink string, searchRoots []string) (*DetectedClickLink, bool) {
	h := strings.TrimSpace(rawHyperlink)
	if h == "" {
		return nil, false
	}
	lower := strings.ToLower(h)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		clean := trimTrailingLinkPunct(h)
		return &DetectedClickLink{
			Kind:    LinkKindURL,
			RawText: h,
			URL:     clean,
			Display: clean,
		}, true
	}
	if strings.HasPrefix(lower, "file://") {
		u, err := url.Parse(h)
		if err == nil && u.Path != "" {
			decoded, uerr := url.PathUnescape(u.Path)
			if uerr != nil {
				decoded = u.Path
			}
			rawTarget := decoded
			if u.Fragment != "" {
				rawTarget += "#" + u.Fragment
			}
			return ResolveCandidateFileToken(rawTarget, searchRoots)
		}
	}
	if strings.HasPrefix(lower, "vscode://file/") || strings.HasPrefix(lower, "cursor://file/") {
		idx := strings.Index(lower, "://file/")
		rawPath := "/" + strings.TrimPrefix(h[idx+len("://file/"):], "/")
		if decoded, err := url.PathUnescape(rawPath); err == nil {
			rawPath = decoded
		}
		return ResolveCandidateFileToken(rawPath, searchRoots)
	}
	return ResolveCandidateFileToken(h, searchRoots)
}

// DetectLinkInPaneLines locates a clickable URL or local file path at `(mouseCol, targetRowIdx)`
// inside raw captured lines (handling wrapped multi-line paths that continue across rows).
func DetectLinkInPaneLines(rawLines []string, paneWidth, targetRowIdx, mouseCol int, searchRoots []string) (*DetectedClickLink, bool) {
	if targetRowIdx < 0 || targetRowIdx >= len(rawLines) || mouseCol < 0 {
		return nil, false
	}

	// Build logical unwrapped line spanning contiguous wrapped rows around targetRowIdx.
	startRow := targetRowIdx
	for startRow > 0 && isLikelyWrappedRow(rawLines[startRow-1], paneWidth) {
		startRow--
	}
	endRow := targetRowIdx
	for endRow+1 < len(rawLines) && isLikelyWrappedRow(rawLines[endRow], paneWidth) {
		endRow++
	}

	var logical strings.Builder
	clickByteOffset := -1
	for r := startRow; r <= endRow; r++ {
		line := rawLines[r]
		if r == targetRowIdx {
			clickByteOffset = logical.Len() + byteOffsetAtDisplayCol(line, mouseCol)
		}
		logical.WriteString(line)
	}
	full := logical.String()
	if full == "" || clickByteOffset < 0 || clickByteOffset > len(full) {
		return nil, false
	}

	// 1. Check URL matches spanning clickByteOffset.
	for _, loc := range reURLSpan.FindAllStringIndex(full, -1) {
		if clickByteOffset >= loc[0] && clickByteOffset <= loc[1] {
			raw := trimTrailingLinkPunct(full[loc[0]:loc[1]])
			if raw != "" {
				return &DetectedClickLink{
					Kind:    LinkKindURL,
					RawText: raw,
					URL:     raw,
					Display: raw,
				}, true
			}
		}
	}

	// 2. Extract whitespace-delimited and delimiter-split tokens around clickByteOffset.
	candidates := extractTokensAtOffset(full, clickByteOffset)
	for _, cand := range candidates {
		if hit, ok := ResolveCandidateFileToken(cand, searchRoots); ok {
			return hit, true
		}
	}
	return nil, false
}

// ResolveCandidateFileToken parses optional `:line:col` / `#L123` suffixes and resolves a local
// file or directory path against `searchRoots` and `$HOME`.
func ResolveCandidateFileToken(rawToken string, searchRoots []string) (*DetectedClickLink, bool) {
	tok := cleanPathToken(rawToken)
	if tok == "" || len(tok) > 1024 {
		return nil, false
	}

	// Strip optional `file://` prefix inside plain text.
	if strings.HasPrefix(strings.ToLower(tok), "file://") {
		if u, err := url.Parse(tok); err == nil && u.Path != "" {
			if dec, derr := url.PathUnescape(u.Path); derr == nil {
				tok = dec
			} else {
				tok = u.Path
			}
			if u.Fragment != "" {
				tok += "#" + u.Fragment
			}
		}
	}

	pathPart := tok
	lineNo := 0
	colNo := 0

	if m := reFileLineHash.FindStringSubmatch(pathPart); len(m) == 3 {
		pathPart = m[1]
		lineNo, _ = strconv.Atoi(m[2])
	} else if m := reFileLineCol.FindStringSubmatch(pathPart); len(m) >= 3 {
		pathPart = m[1]
		lineNo, _ = strconv.Atoi(m[2])
		if len(m) >= 4 && m[3] != "" {
			colNo, _ = strconv.Atoi(m[3])
		}
	}

	pathPart = strings.TrimSpace(strings.ReplaceAll(pathPart, `\ `, " "))
	if pathPart == "" || pathPart == "." || pathPart == ".." || pathPart == "/" {
		return nil, false
	}

	// Expand ~/ prefix
	if strings.HasPrefix(pathPart, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			pathPart = filepath.Join(home, pathPart[2:])
		}
	}

	// Avoid false positives on plain English words without path separator or file extension.
	if !filepath.IsAbs(pathPart) && !strings.Contains(pathPart, "/") && !strings.Contains(pathPart, ".") {
		return nil, false
	}

	checkAndBuild := func(candidate string) (*DetectedClickLink, bool) {
		fi, err := os.Stat(candidate)
		if err != nil {
			return nil, false
		}
		abs, aerr := filepath.Abs(candidate)
		if aerr != nil {
			abs = candidate
		}
		if realP, rerr := filepath.EvalSymlinks(abs); rerr == nil {
			abs = realP
		}
		disp := abs
		if home, herr := os.UserHomeDir(); herr == nil && home != "" && strings.HasPrefix(abs, home+"/") {
			disp = "~/" + strings.TrimPrefix(abs, home+"/")
		}
		if lineNo > 0 {
			disp = disp + ":" + strconv.Itoa(lineNo)
		}
		return &DetectedClickLink{
			Kind:    LinkKindFile,
			RawText: tok,
			AbsPath: abs,
			Line:    lineNo,
			Col:     colNo,
			IsDir:   fi.IsDir(),
			Display: disp,
		}, true
	}

	if filepath.IsAbs(pathPart) {
		return checkAndBuild(pathPart)
	}

	// Relative path: try every search root (pane cwd -> repo root -> sub-repos).
	seen := map[string]bool{}
	cleanRel := strings.TrimPrefix(pathPart, "./")
	for _, root := range searchRoots {
		r := strings.TrimSpace(root)
		if r == "" || seen[r] {
			continue
		}
		seen[r] = true
		if hit, ok := checkAndBuild(filepath.Join(r, cleanRel)); ok {
			return hit, true
		}
	}
	return nil, false
}

// CapturePaneLinesForClick captures a small slice of rows around `mouseY` from the target tmux pane.
func CapturePaneLinesForClick(paneID string, mouseY int) ([]string, int, int, error) {
	if !IsSupported() || strings.TrimSpace(paneID) == "" {
		return nil, 0, 0, nil
	}
	wStr, _ := runTmux("display-message", "-p", "-t", paneID, "#{pane_width}")
	paneW, _ := strconv.Atoi(strings.TrimSpace(wStr))
	startY := mouseY - 2
	if startY < 0 {
		startY = 0
	}
	endY := mouseY + 2
	out, err := runTmux("capture-pane", "-p", "-t", paneID, "-S", strconv.Itoa(startY), "-E", strconv.Itoa(endY))
	if err != nil {
		return nil, paneW, 0, err
	}
	lines := strings.Split(out, "\n")
	return lines, paneW, mouseY - startY, nil
}

func isLikelyWrappedRow(line string, paneWidth int) bool {
	if paneWidth <= 0 {
		return false
	}
	// A wrapped line fills almost the full pane width without trailing spaces trimmed below paneWidth-2.
	return cellDisplayWidth(line) >= paneWidth-1
}

func byteOffsetAtDisplayCol(line string, targetCol int) int {
	col := 0
	for idx, r := range line {
		rw := runeCellWidth(r)
		if col+rw > targetCol {
			return idx
		}
		col += rw
	}
	return len(line)
}

func cellDisplayWidth(s string) int {
	w := 0
	for _, r := range s {
		w += runeCellWidth(r)
	}
	return w
}

func runeCellWidth(r rune) int {
	if r < 0x20 {
		return 0
	}
	if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) ||
		(r >= 0xFF00 && r <= 0xFF60) || (r >= 0xFFE0 && r <= 0xFFE6) ||
		(r >= 0x1F300 && r <= 0x1FAFF) {
		return 2
	}
	return 1
}

func extractTokensAtOffset(line string, offset int) []string {
	if offset < 0 || offset > len(line) {
		return nil
	}
	// If offset is right at the end or on whitespace, step left 1 byte if adjacent to a token.
	pos := offset
	if pos >= len(line) && len(line) > 0 {
		pos = len(line) - 1
	}
	if pos < len(line) && unicode.IsSpace(rune(line[pos])) && pos > 0 && !unicode.IsSpace(rune(line[pos-1])) {
		pos--
	}
	if pos >= len(line) || unicode.IsSpace(rune(line[pos])) {
		return nil
	}

	// 1) Broad whitespace-delimited span
	wsStart := pos
	for wsStart > 0 && !unicode.IsSpace(rune(line[wsStart-1])) {
		wsStart--
	}
	wsEnd := pos
	for wsEnd < len(line) && !unicode.IsSpace(rune(line[wsEnd])) {
		wsEnd++
	}
	broad := line[wsStart:wsEnd]

	// 2) Delimiter-narrowed span (handles `Read(/path/to/file.go)`, `[label](docs/a.md)`, `"src/a.rs:10"`, `file=/tmp/x.png`)
	isDelim := func(b byte) bool {
		switch b {
		case '(', ')', '[', ']', '{', '}', '<', '>', '"', '\'', '`', ',', ';', '|', '=':
			return true
		default:
			return false
		}
	}
	nStart := pos
	for nStart > wsStart && !isDelim(line[nStart-1]) {
		nStart--
	}
	nEnd := pos
	for nEnd < wsEnd && !isDelim(line[nEnd]) {
		nEnd++
	}
	narrow := line[nStart:nEnd]

	var out []string
	if narrow != "" {
		out = append(out, narrow)
	}
	if broad != "" && broad != narrow {
		out = append(out, broad)
	}
	return out
}

func cleanPathToken(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, `"'`+"`"+`<>()[]{}`)
	s = strings.TrimRight(s, ".,;!?")
	// Handle Markdown link syntax `[text](path)` if captured whole
	if idx := strings.Index(s, "]("); idx >= 0 && strings.HasSuffix(s, ")") {
		s = s[idx+2 : len(s)-1]
	}
	return strings.TrimSpace(s)
}

func trimTrailingLinkPunct(s string) string {
	return strings.TrimRight(strings.TrimSpace(s), ".,;:!?)'\"`>]}）】》。，；！？、")
}
