package fsview

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

const ansiReset = "\x1b[0m"

// Palette defines hex colors (#RRGGBB) for lightweight ANSI 24-bit syntax and diff highlighting.
type Palette struct {
	LineNum  string
	Gutter   string
	Plain    string
	Keyword  string
	Type     string
	String   string
	Comment  string
	Number   string
	Func     string
	Heading  string
	Key      string
	DiffAdd  string
	DiffDel  string
	DiffHunk string
	DiffMeta string
}

// DarkPalette returns the default Hive Dark syntax palette.
func DarkPalette() Palette {
	return Palette{
		LineNum:  "#6B7280",
		Gutter:   "#334155",
		Plain:    "#E5E7EB",
		Keyword:  "#C084FC",
		Type:     "#38BDF8",
		String:   "#86EFAC",
		Comment:  "#6B7280",
		Number:   "#FDBA74",
		Func:     "#60A5FA",
		Heading:  "#2DD4BF",
		Key:      "#7DD3FC",
		DiffAdd:  "#4ADE80",
		DiffDel:  "#F87171",
		DiffHunk: "#2DD4BF",
		DiffMeta: "#94A3B8",
	}
}

// LightPalette returns the Hive Light syntax palette.
func LightPalette() Palette {
	return Palette{
		LineNum:  "#9CA3AF",
		Gutter:   "#D1D5DB",
		Plain:    "#171717",
		Keyword:  "#7C3AED",
		Type:     "#0369A1",
		String:   "#15803D",
		Comment:  "#6B7280",
		Number:   "#C2410C",
		Func:     "#1D4ED8",
		Heading:  "#0F766E",
		Key:      "#0284C7",
		DiffAdd:  "#15803D",
		DiffDel:  "#B91C1C",
		DiffHunk: "#0F766E",
		DiffMeta: "#525252",
	}
}

// PaletteForTheme returns a syntax highlighting palette tuned to the named Hive theme.
func PaletteForTheme(themeID string) Palette {
	switch strings.ToLower(strings.TrimSpace(themeID)) {
	case "hive-light", "light":
		return LightPalette()
	case "tokyo-night", "tokyonight":
		return Palette{
			LineNum:  "#565F89",
			Gutter:   "#3B4261",
			Plain:    "#C0CAF5",
			Keyword:  "#BB9AF7",
			Type:     "#2AC3DE",
			String:   "#9ECE6A",
			Comment:  "#565F89",
			Number:   "#FF9E64",
			Func:     "#7AA2F7",
			Heading:  "#7DCFFF",
			Key:      "#73DACA",
			DiffAdd:  "#9ECE6A",
			DiffDel:  "#F7768E",
			DiffHunk: "#7AA2F7",
			DiffMeta: "#A9B1D6",
		}
	case "catppuccin", "catppuccin-mocha":
		return Palette{
			LineNum:  "#6C7086",
			Gutter:   "#45475A",
			Plain:    "#CDD6F4",
			Keyword:  "#CBA6F7",
			Type:     "#89DCEB",
			String:   "#A6E3A1",
			Comment:  "#6C7086",
			Number:   "#FAB387",
			Func:     "#89B4FA",
			Heading:  "#94E2D5",
			Key:      "#74C7EC",
			DiffAdd:  "#A6E3A1",
			DiffDel:  "#F38BA8",
			DiffHunk: "#89B4FA",
			DiffMeta: "#A6ADC8",
		}
	case "catppuccin-latte":
		return Palette{
			LineNum:  "#8C8FA1",
			Gutter:   "#CCD0DA",
			Plain:    "#4C4F69",
			Keyword:  "#8839EF",
			Type:     "#04A5E5",
			String:   "#40A02B",
			Comment:  "#8C8FA1",
			Number:   "#FE640B",
			Func:     "#1E66F5",
			Heading:  "#179299",
			Key:      "#209FB5",
			DiffAdd:  "#40A02B",
			DiffDel:  "#D20F39",
			DiffHunk: "#1E66F5",
			DiffMeta: "#6C6F85",
		}
	case "nord":
		return Palette{
			LineNum:  "#616E88",
			Gutter:   "#434C5E",
			Plain:    "#ECEFF4",
			Keyword:  "#81A1C1",
			Type:     "#8FBCBB",
			String:   "#A3BE8C",
			Comment:  "#616E88",
			Number:   "#B48EAD",
			Func:     "#88C0D0",
			Heading:  "#88C0D0",
			Key:      "#8FBCBB",
			DiffAdd:  "#A3BE8C",
			DiffDel:  "#BF616A",
			DiffHunk: "#88C0D0",
			DiffMeta: "#D8DEE9",
		}
	case "gruvbox", "gruvbox-dark":
		return Palette{
			LineNum:  "#7C6F64",
			Gutter:   "#504945",
			Plain:    "#EBDBB2",
			Keyword:  "#FB4934",
			Type:     "#FABD2F",
			String:   "#B8BB26",
			Comment:  "#928374",
			Number:   "#D3869B",
			Func:     "#8EC07C",
			Heading:  "#FE8019",
			Key:      "#83A598",
			DiffAdd:  "#B8BB26",
			DiffDel:  "#FB4934",
			DiffHunk: "#83A598",
			DiffMeta: "#BDAE93",
		}
	case "gruvbox-light":
		return Palette{
			LineNum:  "#928374",
			Gutter:   "#D5C4A1",
			Plain:    "#3C3836",
			Keyword:  "#9D0006",
			Type:     "#B57614",
			String:   "#79740E",
			Comment:  "#928374",
			Number:   "#8F3F71",
			Func:     "#427B58",
			Heading:  "#AF3A03",
			Key:      "#076678",
			DiffAdd:  "#79740E",
			DiffDel:  "#9D0006",
			DiffHunk: "#076678",
			DiffMeta: "#665C54",
		}
	default:
		return DarkPalette()
	}
}

func fgHex(hex string, bold bool, text string) string {
	if text == "" {
		return ""
	}
	r, g, b, ok := parseHexColor(hex)
	if !ok {
		if bold {
			return "\x1b[1m" + text + ansiReset
		}
		return text
	}
	if bold {
		return fmt.Sprintf("\x1b[1;38;2;%d;%d;%dm%s%s", r, g, b, text, ansiReset)
	}
	return fmt.Sprintf("\x1b[38;2;%d;%d;%dm%s%s", r, g, b, text, ansiReset)
}

func parseHexColor(hex string) (int, int, int, bool) {
	s := strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(s) != 6 {
		return 0, 0, 0, false
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return 0, 0, 0, false
	}
	return int((v >> 16) & 0xff), int((v >> 8) & 0xff), int(v & 0xff), true
}

// RenderNumberedLines highlights preview lines and prefixes each line with aligned line numbers.
func RenderNumberedLines(preview *FilePreview, pal Palette, tabWidth int) []string {
	return RenderNumberedLinesWithTarget(preview, pal, tabWidth, 0)
}

// RenderNumberedLinesWithTarget highlights preview lines, prefixing each line with aligned
// line numbers and highlighting `targetLine` (1-indexed) when > 0.
func RenderNumberedLinesWithTarget(preview *FilePreview, pal Palette, tabWidth, targetLine int) []string {
	if preview == nil {
		return nil
	}
	if tabWidth <= 0 {
		tabWidth = 4
	}
	if preview.IsBinary {
		return []string{
			fgHex(pal.Comment, true, fmt.Sprintf("[二进制文件 · %s · 已跳过文本预览以保护终端]", FormatByteSize(preview.Size))),
		}
	}
	if len(preview.Lines) == 0 {
		return []string{fgHex(pal.Comment, false, "(空文件)")}
	}

	if preview.Language == "diff" {
		return RenderDiffLines(preview.Lines, pal, tabWidth)
	}

	digits := len(strconv.Itoa(len(preview.Lines)))
	if digits < 3 {
		digits = 3
	}
	numFmt := fmt.Sprintf("%%%dd", digits)
	sep := fgHex(pal.Gutter, false, " │ ")
	hitSep := fgHex(pal.Heading, true, " ▶ ")

	state := highlightState{lang: preview.Language}
	out := make([]string, 0, len(preview.Lines)+1)
	for i, raw := range preview.Lines {
		lineNo := i + 1
		expanded := expandTabs(raw, tabWidth)
		hl := state.highlightLine(expanded, pal)
		if targetLine > 0 && lineNo == targetLine {
			numStr := fgHex(pal.Heading, true, fmt.Sprintf(numFmt, lineNo))
			out = append(out, "\x1b[48;2;34;52;74m"+numStr+hitSep+hl+"\x1b[0m")
		} else {
			numStr := fgHex(pal.LineNum, false, fmt.Sprintf(numFmt, lineNo))
			out = append(out, numStr+sep+hl)
		}
	}
	if preview.Truncated && preview.TruncateReason != "" {
		out = append(out, fgHex(pal.Number, true, "… "+preview.TruncateReason))
	}
	return out
}

// RenderDiffLines highlights unified diff lines with red/green additions/deletions and hunk headers.
func RenderDiffLines(lines []string, pal Palette, tabWidth int) []string {
	if tabWidth <= 0 {
		tabWidth = 4
	}
	out := make([]string, 0, len(lines))
	for _, raw := range lines {
		line := expandTabs(raw, tabWidth)
		switch {
		case strings.HasPrefix(line, "diff --git"), strings.HasPrefix(line, "index "),
			strings.HasPrefix(line, "new file"), strings.HasPrefix(line, "deleted file"),
			strings.HasPrefix(line, "--- "), strings.HasPrefix(line, "+++ "):
			out = append(out, fgHex(pal.DiffMeta, true, line))
		case strings.HasPrefix(line, "@@"):
			out = append(out, fgHex(pal.DiffHunk, true, line))
		case strings.HasPrefix(line, "+"):
			out = append(out, fgHex(pal.DiffAdd, false, line))
		case strings.HasPrefix(line, "-"):
			out = append(out, fgHex(pal.DiffDel, false, line))
		default:
			out = append(out, fgHex(pal.Plain, false, line))
		}
	}
	return out
}

func expandTabs(s string, tabWidth int) string {
	if !strings.ContainsRune(s, '\t') {
		return s
	}
	return strings.ReplaceAll(s, "\t", strings.Repeat(" ", tabWidth))
}

type highlightState struct {
	lang           string
	inBlockComment bool
	inMDFence      bool
	mdFenceLang    string
}

func (st *highlightState) highlightLine(line string, pal Palette) string {
	switch st.lang {
	case "markdown":
		return st.highlightMarkdownLine(line, pal)
	case "json":
		return highlightJSONLine(line, pal)
	case "toml", "yaml":
		return highlightConfigLine(line, st.lang, pal)
	case "diff":
		res := RenderDiffLines([]string{line}, pal, 4)
		if len(res) > 0 {
			return res[0]
		}
		return line
	case "text", "":
		return fgHex(pal.Plain, false, line)
	default:
		return st.highlightCodeLine(line, st.lang, pal)
	}
}

func (st *highlightState) highlightMarkdownLine(line string, pal Palette) string {
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "```") {
		if !st.inMDFence {
			st.inMDFence = true
			st.mdFenceLang = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trimmed, "```")))
		} else {
			st.inMDFence = false
			st.mdFenceLang = ""
		}
		return fgHex(pal.DiffMeta, true, line)
	}
	if st.inMDFence {
		if st.mdFenceLang == "diff" || st.mdFenceLang == "patch" {
			return RenderDiffLines([]string{line}, pal, 4)[0]
		}
		if st.mdFenceLang != "" {
			sub := highlightState{lang: st.mdFenceLang}
			return sub.highlightCodeLine(line, st.mdFenceLang, pal)
		}
		return fgHex(pal.String, false, line)
	}
	if strings.HasPrefix(trimmed, "#") {
		return fgHex(pal.Heading, true, line)
	}
	if strings.HasPrefix(trimmed, ">") {
		return fgHex(pal.Comment, false, line)
	}
	if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || strings.HasPrefix(trimmed, "+ ") {
		idx := strings.IndexAny(line, "-*+")
		return line[:idx] + fgHex(pal.Keyword, true, line[idx:idx+1]) + highlightInlineMarkdown(line[idx+1:], pal)
	}
	return highlightInlineMarkdown(line, pal)
}

func highlightInlineMarkdown(line string, pal Palette) string {
	var b strings.Builder
	i := 0
	for i < len(line) {
		if line[i] == '`' {
			end := strings.IndexByte(line[i+1:], '`')
			if end >= 0 {
				seg := line[i : i+end+2]
				b.WriteString(fgHex(pal.Number, false, seg))
				i += end + 2
				continue
			}
		}
		if i+1 < len(line) && line[i] == '*' && line[i+1] == '*' {
			end := strings.Index(line[i+2:], "**")
			if end >= 0 {
				seg := line[i : i+end+4]
				b.WriteString(fgHex(pal.Key, true, seg))
				i += end + 4
				continue
			}
		}
		// Advance by one UTF-8 rune.
		next := i + 1
		for next < len(line) && (line[next]&0xC0) == 0x80 {
			next++
		}
		b.WriteString(line[i:next])
		i = next
	}
	return b.String()
}

func highlightJSONLine(line string, pal Palette) string {
	var b strings.Builder
	i := 0
	for i < len(line) {
		ch := line[i]
		if ch == '"' {
			end := scanQuoted(line, i, '"')
			tok := line[i:end]
			// Check if followed by ':' -> JSON key.
			rest := strings.TrimLeft(line[end:], " \t")
			if strings.HasPrefix(rest, ":") {
				b.WriteString(fgHex(pal.Key, false, tok))
			} else {
				b.WriteString(fgHex(pal.String, false, tok))
			}
			i = end
			continue
		}
		if isDigitStart(line, i) {
			end := scanNumber(line, i)
			b.WriteString(fgHex(pal.Number, false, line[i:end]))
			i = end
			continue
		}
		if isIdentStart(line[i]) {
			end := scanIdent(line, i)
			word := line[i:end]
			if word == "true" || word == "false" || word == "null" {
				b.WriteString(fgHex(pal.Keyword, true, word))
			} else {
				b.WriteString(word)
			}
			i = end
			continue
		}
		b.WriteByte(ch)
		i++
	}
	return b.String()
}

func highlightConfigLine(line, lang string, pal Palette) string {
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "#") {
		return fgHex(pal.Comment, false, line)
	}
	if lang == "toml" && strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
		return fgHex(pal.Heading, true, line)
	}
	sepChar := ":"
	if lang == "toml" {
		sepChar = "="
	}
	if idx := strings.Index(line, sepChar); idx > 0 {
		keyPart := line[:idx]
		valPart := line[idx+1:]
		// Preserve inline # comment in value part.
		commentIdx := findInlineHashComment(valPart)
		commentPart := ""
		if commentIdx >= 0 {
			commentPart = valPart[commentIdx:]
			valPart = valPart[:commentIdx]
		}
		hlVal := highlightJSONLine(valPart, pal)
		res := fgHex(pal.Key, false, keyPart) + sepChar + hlVal
		if commentPart != "" {
			res += fgHex(pal.Comment, false, commentPart)
		}
		return res
	}
	return fgHex(pal.Plain, false, line)
}

func findInlineHashComment(s string) int {
	inSingle := false
	inDouble := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if inDouble {
				i++
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '#':
			if !inSingle && !inDouble {
				return i
			}
		}
	}
	return -1
}

func (st *highlightState) highlightCodeLine(line, lang string, pal Palette) string {
	kwMap := keywordsForLang(lang)
	typeMap := typesForLang(lang)
	hashComments := lang == "python" || lang == "shell" || lang == "makefile"
	dashComments := lang == "sql"
	slashComments := !hashComments && !dashComments

	var b strings.Builder
	i := 0
	n := len(line)
	for i < n {
		if st.inBlockComment {
			endIdx := strings.Index(line[i:], "*/")
			if endIdx < 0 {
				b.WriteString(fgHex(pal.Comment, false, line[i:]))
				return b.String()
			}
			b.WriteString(fgHex(pal.Comment, false, line[i:i+endIdx+2]))
			st.inBlockComment = false
			i += endIdx + 2
			continue
		}

		if slashComments && i+1 < n && line[i] == '/' && line[i+1] == '/' {
			b.WriteString(fgHex(pal.Comment, false, line[i:]))
			return b.String()
		}
		if slashComments && i+1 < n && line[i] == '/' && line[i+1] == '*' {
			endIdx := strings.Index(line[i+2:], "*/")
			if endIdx < 0 {
				st.inBlockComment = true
				b.WriteString(fgHex(pal.Comment, false, line[i:]))
				return b.String()
			}
			b.WriteString(fgHex(pal.Comment, false, line[i:i+2+endIdx+2]))
			i += 2 + endIdx + 2
			continue
		}
		if hashComments && line[i] == '#' {
			b.WriteString(fgHex(pal.Comment, false, line[i:]))
			return b.String()
		}
		if dashComments && i+1 < n && line[i] == '-' && line[i+1] == '-' {
			b.WriteString(fgHex(pal.Comment, false, line[i:]))
			return b.String()
		}

		if line[i] == '"' || line[i] == '\'' || line[i] == '`' {
			end := scanQuoted(line, i, line[i])
			b.WriteString(fgHex(pal.String, false, line[i:end]))
			i = end
			continue
		}

		if isDigitStart(line, i) && (i == 0 || !isIdentPart(line[i-1])) {
			end := scanNumber(line, i)
			b.WriteString(fgHex(pal.Number, false, line[i:end]))
			i = end
			continue
		}

		if isIdentStart(line[i]) {
			end := scanIdent(line, i)
			word := line[i:end]
			checkWord := word
			if lang == "sql" {
				checkWord = strings.ToLower(word)
			}
			switch {
			case kwMap[checkWord]:
				b.WriteString(fgHex(pal.Keyword, true, word))
			case typeMap[checkWord]:
				b.WriteString(fgHex(pal.Type, false, word))
			case end < n && line[end] == '(':
				b.WriteString(fgHex(pal.Func, false, word))
			default:
				b.WriteString(word)
			}
			i = end
			continue
		}

		// Copy single UTF-8 rune.
		next := i + 1
		for next < n && (line[next]&0xC0) == 0x80 {
			next++
		}
		b.WriteString(line[i:next])
		i = next
	}
	return b.String()
}

func scanQuoted(s string, start int, quote byte) int {
	i := start + 1
	for i < len(s) {
		if s[i] == '\\' && quote != '`' && i+1 < len(s) {
			i += 2
			continue
		}
		if s[i] == quote {
			return i + 1
		}
		i++
	}
	return len(s)
}

func isDigitStart(s string, i int) bool {
	if i >= len(s) {
		return false
	}
	return s[i] >= '0' && s[i] <= '9'
}

func scanNumber(s string, start int) int {
	i := start
	for i < len(s) {
		c := s[i]
		if (c >= '0' && c <= '9') || c == '.' || c == '_' || c == 'x' || c == 'X' || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			i++
			continue
		}
		break
	}
	return i
}

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentPart(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9') || unicode.IsDigit(rune(b))
}

func scanIdent(s string, start int) int {
	i := start + 1
	for i < len(s) && isIdentPart(s[i]) {
		i++
	}
	return i
}

func keywordsForLang(lang string) map[string]bool {
	switch lang {
	case "go":
		return wordSet("break", "case", "chan", "const", "continue", "default", "defer", "else", "fallthrough", "for", "func", "go", "goto", "if", "import", "interface", "map", "package", "range", "return", "select", "struct", "switch", "type", "var", "true", "false", "nil", "iota")
	case "rust":
		return wordSet("as", "async", "await", "break", "const", "continue", "crate", "dyn", "else", "enum", "extern", "false", "fn", "for", "if", "impl", "in", "let", "loop", "match", "mod", "move", "mut", "pub", "ref", "return", "self", "Self", "static", "struct", "super", "trait", "true", "type", "unsafe", "use", "where", "while")
	case "python":
		return wordSet("and", "as", "assert", "async", "await", "break", "class", "continue", "def", "del", "elif", "else", "except", "False", "finally", "for", "from", "global", "if", "import", "in", "is", "lambda", "None", "nonlocal", "not", "or", "pass", "raise", "return", "True", "try", "while", "with", "yield")
	case "typescript", "javascript":
		return wordSet("async", "await", "break", "case", "catch", "class", "const", "continue", "default", "delete", "do", "else", "enum", "export", "extends", "false", "finally", "for", "from", "function", "if", "implements", "import", "in", "instanceof", "interface", "let", "new", "null", "of", "private", "protected", "public", "readonly", "return", "static", "super", "switch", "this", "throw", "true", "try", "type", "typeof", "undefined", "var", "void", "while", "yield")
	case "swift":
		return wordSet("actor", "any", "as", "associatedtype", "async", "await", "break", "case", "catch", "class", "continue", "default", "defer", "deinit", "do", "else", "enum", "extension", "fallthrough", "false", "fileprivate", "for", "func", "guard", "if", "import", "in", "indirect", "infix", "init", "inout", "internal", "is", "isolated", "lazy", "let", "mutating", "nil", "nonisolated", "open", "operator", "optional", "override", "postfix", "prefix", "private", "protocol", "public", "repeat", "required", "rethrows", "return", "self", "Self", "some", "static", "struct", "subscript", "super", "switch", "throw", "throws", "true", "try", "typealias", "unowned", "var", "weak", "where", "while")
	case "kotlin":
		return wordSet("abstract", "actual", "annotation", "as", "break", "by", "catch", "class", "companion", "const", "constructor", "continue", "crossinline", "data", "do", "else", "enum", "expect", "external", "false", "final", "finally", "for", "fun", "if", "import", "in", "infix", "init", "inline", "inner", "interface", "internal", "is", "lateinit", "noinline", "null", "object", "open", "operator", "out", "override", "package", "private", "protected", "public", "reified", "return", "sealed", "super", "suspend", "tailrec", "this", "throw", "true", "try", "typealias", "val", "var", "vararg", "when", "where", "while")
	case "java", "csharp":
		return wordSet("abstract", "async", "await", "boolean", "break", "byte", "case", "catch", "char", "class", "const", "continue", "default", "do", "double", "else", "enum", "extends", "false", "final", "finally", "float", "for", "if", "implements", "import", "instanceof", "int", "interface", "long", "namespace", "new", "null", "override", "package", "private", "protected", "public", "readonly", "record", "return", "sealed", "short", "static", "struct", "super", "switch", "synchronized", "this", "throw", "throws", "true", "try", "using", "var", "virtual", "void", "volatile", "while")
	case "c", "cpp", "objc":
		return wordSet("auto", "break", "case", "catch", "class", "const", "constexpr", "continue", "default", "delete", "do", "else", "enum", "explicit", "extern", "false", "for", "friend", "goto", "if", "inline", "mutable", "namespace", "new", "nil", "NO", "noexcept", "nullptr", "operator", "override", "private", "protected", "public", "register", "return", "self", "sizeof", "static", "struct", "super", "switch", "template", "this", "throw", "true", "try", "typedef", "typename", "union", "unsigned", "using", "virtual", "void", "volatile", "while", "YES")
	case "dart":
		return wordSet("abstract", "as", "assert", "async", "await", "break", "case", "catch", "class", "const", "continue", "default", "deferred", "do", "dynamic", "else", "enum", "export", "extends", "extension", "external", "factory", "false", "final", "finally", "for", "get", "if", "implements", "import", "in", "is", "late", "library", "mixin", "new", "null", "on", "operator", "part", "required", "rethrow", "return", "sealed", "set", "static", "super", "switch", "sync", "this", "throw", "true", "try", "typedef", "var", "void", "while", "with", "yield")
	case "ruby", "php":
		return wordSet("and", "as", "begin", "break", "case", "catch", "class", "const", "continue", "def", "default", "do", "echo", "else", "elsif", "elseif", "end", "ensure", "extends", "false", "finally", "fn", "for", "foreach", "function", "if", "implements", "import", "in", "interface", "match", "module", "namespace", "new", "nil", "next", "not", "null", "or", "private", "protected", "public", "raise", "rescue", "return", "self", "static", "super", "switch", "then", "throw", "trait", "true", "try", "unless", "until", "use", "when", "while", "yield")
	case "shell", "makefile":
		return wordSet("if", "then", "else", "elif", "fi", "for", "in", "do", "done", "while", "case", "esac", "function", "local", "export", "return", "exit", "set", "unset", "true", "false")
	case "sql":
		return wordSet("select", "from", "where", "insert", "into", "values", "update", "set", "delete", "create", "table", "index", "alter", "drop", "join", "left", "right", "inner", "outer", "on", "group", "by", "order", "limit", "as", "and", "or", "not", "null", "primary", "key", "unique", "default", "begin", "commit", "rollback")
	default:
		return wordSet("if", "else", "for", "while", "return", "struct", "class", "enum", "func", "fn", "def", "const", "let", "var", "import", "export", "true", "false", "null", "nil", "switch", "case", "break", "continue")
	}
}

func typesForLang(lang string) map[string]bool {
	switch lang {
	case "go":
		return wordSet("any", "bool", "byte", "comparable", "error", "float32", "float64", "int", "int8", "int16", "int32", "int64", "rune", "string", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr")
	case "rust":
		return wordSet("bool", "char", "str", "u8", "u16", "u32", "u64", "u128", "usize", "i8", "i16", "i32", "i64", "i128", "isize", "f32", "f64", "String", "Vec", "Option", "Result", "Box", "Arc", "Rc")
	case "typescript":
		return wordSet("string", "number", "boolean", "any", "unknown", "never", "object", "Promise", "Record", "Array", "Map", "Set")
	case "python":
		return wordSet("int", "float", "str", "bool", "list", "dict", "tuple", "set", "bytes", "Any", "Optional", "List", "Dict")
	case "swift":
		return wordSet("Any", "AnyObject", "Array", "Bool", "CGFloat", "CGRect", "CGSize", "Character", "Data", "Date", "Dictionary", "Double", "Error", "Float", "Int", "Int32", "Int64", "NSObject", "Optional", "Result", "Set", "String", "Task", "UInt", "UIView", "UIViewController", "URL", "UUID", "View", "Void")
	case "kotlin", "java", "csharp":
		return wordSet("Any", "Array", "Boolean", "Byte", "Char", "Double", "Float", "Int", "Integer", "List", "Long", "Map", "MutableList", "MutableMap", "Object", "Pair", "Result", "Set", "Short", "String", "Task", "Unit", "Void")
	case "c", "cpp", "objc":
		return wordSet("BOOL", "CGFloat", "NSArray", "NSData", "NSDictionary", "NSError", "NSInteger", "NSNumber", "NSObject", "NSString", "NSURL", "bool", "char", "double", "float", "int", "int32_t", "int64_t", "long", "short", "size_t", "std", "string", "uint32_t", "uint64_t", "uint8_t", "unique_ptr", "vector")
	case "dart":
		return wordSet("bool", "BuildContext", "double", "dynamic", "Future", "int", "Iterable", "List", "Map", "num", "Object", "Set", "State", "StatefulWidget", "StatelessWidget", "Stream", "String", "Widget")
	default:
		return map[string]bool{}
	}
}

func wordSet(words ...string) map[string]bool {
	m := make(map[string]bool, len(words))
	for _, w := range words {
		m[w] = true
	}
	return m
}
