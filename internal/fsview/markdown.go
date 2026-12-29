package fsview

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// RenderMarkdownDocument renders a Markdown file into a clean terminal reading view:
// colored headings & rules, syntax-highlighted fenced code blocks, Unicode box tables,
// blockquotes, task checkboxes, bullet/numbered lists, inline code/bold/links, and soft wrapping.
func RenderMarkdownDocument(preview *FilePreview, pal Palette, width int) []string {
	if preview == nil {
		return nil
	}
	if len(preview.Lines) == 0 {
		return []string{fgHex(pal.Comment, false, "(空文档)")}
	}
	if width < 28 {
		width = 28
	}

	lines := preview.Lines
	out := make([]string, 0, len(lines)+16)
	i := 0
	for i < len(lines) {
		raw := expandTabs(lines[i], 4)
		trimmed := strings.TrimSpace(raw)

		// Empty line (collapse consecutive blank lines to 1)
		if trimmed == "" {
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			i++
			continue
		}

		// Fenced code block (``` or ~~~)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence := trimmed[:3]
			lang := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trimmed, fence)))
			if sp := strings.IndexAny(lang, " \t{"); sp >= 0 {
				lang = lang[:sp]
			}
			header := "code"
			if lang != "" {
				header = lang
			}
			borderW := width - 2
			if borderW < 12 {
				borderW = 12
			}
			topRule := "╭─ " + header + " "
			rem := borderW - runeDisplayWidth(topRule)
			if rem < 2 {
				rem = 2
			}
			out = append(out, fgHex(pal.Gutter, false, topRule+strings.Repeat("─", rem)))
			st := highlightState{lang: lang}
			i++
			for i < len(lines) {
				cl := expandTabs(lines[i], 4)
				if strings.HasPrefix(strings.TrimSpace(cl), fence) {
					i++
					break
				}
				var hl string
				switch {
				case lang == "diff" || lang == "patch":
					hl = RenderDiffLines([]string{cl}, pal, 4)[0]
				case lang == "json":
					hl = highlightJSONLine(cl, pal)
				case lang == "toml" || lang == "yaml" || lang == "yml":
					hl = highlightConfigLine(cl, lang, pal)
				case lang != "":
					hl = st.highlightCodeLine(cl, lang, pal)
				default:
					hl = fgHex(pal.Plain, false, cl)
				}
				out = append(out, fgHex(pal.Gutter, false, "│ ")+hl)
				i++
			}
			out = append(out, fgHex(pal.Gutter, false, "╰"+strings.Repeat("─", borderW)))
			continue
		}

		// Horizontal rule
		if isMarkdownRule(trimmed) {
			out = append(out, fgHex(pal.Gutter, false, strings.Repeat("─", width-2)))
			i++
			continue
		}

		// ATX Headings (# .. ######)
		if level, title, ok := parseMarkdownHeading(trimmed); ok {
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			switch level {
			case 1:
				out = append(out, fgHex(pal.Heading, true, "█ "+title))
				out = append(out, fgHex(pal.Heading, false, strings.Repeat("━", minInt(width-2, maxInt(16, runeDisplayWidth(title)+4)))))
			case 2:
				out = append(out, fgHex(pal.Key, true, "## "+title))
				out = append(out, fgHex(pal.Gutter, false, strings.Repeat("─", minInt(width-2, maxInt(14, runeDisplayWidth(title)+3)))))
			case 3:
				out = append(out, fgHex(pal.Func, true, "### "+title))
			default:
				out = append(out, fgHex(pal.Keyword, true, strings.Repeat("#", level)+" "+title))
			}
			i++
			continue
		}

		// GFM Table (header row + separator row)
		if i+1 < len(lines) && isMarkdownTableRow(trimmed) && isMarkdownTableSep(strings.TrimSpace(lines[i+1])) {
			var tblRows [][]string
			tblRows = append(tblRows, splitMarkdownTableRow(trimmed))
			i += 2
			for i < len(lines) && isMarkdownTableRow(strings.TrimSpace(lines[i])) {
				tblRows = append(tblRows, splitMarkdownTableRow(strings.TrimSpace(lines[i])))
				i++
			}
			out = append(out, renderMarkdownTable(tblRows, pal, width)...)
			continue
		}

		// Blockquote (> ...)
		if strings.HasPrefix(trimmed, ">") {
			quoteText := strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))
			wrapped := wrapPlainText(quoteText, maxInt(16, width-4))
			for _, wl := range wrapped {
				out = append(out, fgHex(pal.Heading, true, "▎ ")+fgHex(pal.Comment, false, wl))
			}
			i++
			continue
		}

		// Task list / Unordered list / Ordered list
		if indent, bullet, body, ok := parseMarkdownListItem(raw); ok {
			prefix := strings.Repeat(" ", indent)
			var styledBullet string
			switch bullet {
			case "[x]", "[X]":
				styledBullet = fgHex(pal.DiffAdd, true, "☑ ")
			case "[ ]":
				styledBullet = fgHex(pal.Comment, false, "☐ ")
			case "•":
				styledBullet = fgHex(pal.Keyword, true, "• ")
			default:
				styledBullet = fgHex(pal.Number, true, bullet+" ")
			}
			leadW := indent + runeDisplayWidth(bullet) + 2
			if bullet == "[x]" || bullet == "[X]" || bullet == "[ ]" || bullet == "•" {
				leadW = indent + 2
			}
			wrapped := wrapPlainText(body, maxInt(16, width-leadW-2))
			for wi, wl := range wrapped {
				if wi == 0 {
					out = append(out, prefix+styledBullet+styleMarkdownInlineRich(wl, pal))
				} else {
					out = append(out, strings.Repeat(" ", leadW)+styleMarkdownInlineRich(wl, pal))
				}
			}
			i++
			continue
		}

		// Regular paragraph
		wrapped := wrapPlainText(trimmed, maxInt(18, width-2))
		for _, wl := range wrapped {
			out = append(out, styleMarkdownInlineRich(wl, pal))
		}
		i++
	}

	if preview.Truncated && preview.TruncateReason != "" {
		out = append(out, "", fgHex(pal.Number, true, "… "+preview.TruncateReason))
	}
	return out
}

func parseMarkdownHeading(trimmed string) (int, string, bool) {
	level := 0
	for level < len(trimmed) && level < 6 && trimmed[level] == '#' {
		level++
	}
	if level == 0 || level >= len(trimmed) || trimmed[level] != ' ' {
		return 0, "", false
	}
	title := strings.TrimSpace(strings.TrimRight(trimmed[level+1:], "# "))
	return level, title, title != ""
}

func isMarkdownRule(trimmed string) bool {
	if len(trimmed) < 3 {
		return false
	}
	ch := trimmed[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	cnt := 0
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] == ' ' {
			continue
		}
		if trimmed[i] != ch {
			return false
		}
		cnt++
	}
	return cnt >= 3
}

func parseMarkdownListItem(raw string) (indent int, bullet string, body string, ok bool) {
	trimmed := strings.TrimLeft(raw, " ")
	indent = len(raw) - len(trimmed)
	if indent > 8 {
		indent = 8
	}
	if strings.HasPrefix(trimmed, "- [x] ") || strings.HasPrefix(trimmed, "- [X] ") || strings.HasPrefix(trimmed, "* [x] ") {
		return indent, "[x]", strings.TrimSpace(trimmed[6:]), true
	}
	if strings.HasPrefix(trimmed, "- [ ] ") || strings.HasPrefix(trimmed, "* [ ] ") {
		return indent, "[ ]", strings.TrimSpace(trimmed[6:]), true
	}
	if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || strings.HasPrefix(trimmed, "+ ") {
		return indent, "•", strings.TrimSpace(trimmed[2:]), true
	}
	// Ordered list: digits followed by ". "
	j := 0
	for j < len(trimmed) && trimmed[j] >= '0' && trimmed[j] <= '9' {
		j++
	}
	if j > 0 && j+1 < len(trimmed) && trimmed[j] == '.' && trimmed[j+1] == ' ' {
		return indent, trimmed[:j+1], strings.TrimSpace(trimmed[j+2:]), true
	}
	return 0, "", "", false
}

func isMarkdownTableRow(trimmed string) bool {
	return strings.Contains(trimmed, "|") && (strings.HasPrefix(trimmed, "|") || strings.Count(trimmed, "|") >= 2)
}

func isMarkdownTableSep(trimmed string) bool {
	if !strings.Contains(trimmed, "-") || !strings.Contains(trimmed, "|") {
		return false
	}
	for _, r := range trimmed {
		if r != '|' && r != '-' && r != ':' && r != ' ' && r != '\t' {
			return false
		}
	}
	return true
}

func splitMarkdownTableRow(trimmed string) []string {
	s := strings.TrimPrefix(trimmed, "|")
	s = strings.TrimSuffix(s, "|")
	parts := strings.Split(s, "|")
	cells := make([]string, len(parts))
	for i, p := range parts {
		cells[i] = strings.TrimSpace(p)
	}
	return cells
}

func renderMarkdownTable(rows [][]string, pal Palette, maxWidth int) []string {
	if len(rows) == 0 {
		return nil
	}
	cols := 0
	for _, r := range rows {
		if len(r) > cols {
			cols = len(r)
		}
	}
	if cols == 0 {
		return nil
	}
	colW := make([]int, cols)
	for _, r := range rows {
		for c := 0; c < cols && c < len(r); c++ {
			w := runeDisplayWidth(r[c])
			if w > colW[c] {
				colW[c] = w
			}
		}
	}
	// Cap total table width to fit terminal cleanly.
	avail := maxWidth - (cols*3 + 1)
	if avail < cols*4 {
		avail = cols * 4
	}
	sumW := 0
	for _, w := range colW {
		sumW += w
	}
	if sumW > avail {
		maxPerCol := maxInt(6, avail/cols)
		for c := range colW {
			if colW[c] > maxPerCol {
				colW[c] = maxPerCol
			}
		}
	}

	buildBorder := func(left, mid, right string) string {
		var sb strings.Builder
		sb.WriteString(left)
		for c, w := range colW {
			if c > 0 {
				sb.WriteString(mid)
			}
			sb.WriteString(strings.Repeat("─", w+2))
		}
		sb.WriteString(right)
		return fgHex(pal.Gutter, false, sb.String())
	}

	out := make([]string, 0, len(rows)+3)
	out = append(out, buildBorder("┌", "┬", "┐"))
	for ri, r := range rows {
		var sb strings.Builder
		sb.WriteString(fgHex(pal.Gutter, false, "│"))
		for c := 0; c < cols; c++ {
			cell := ""
			if c < len(r) {
				cell = r[c]
			}
			cell = truncateDisplayWidth(cell, colW[c])
			pad := colW[c] - runeDisplayWidth(cell)
			if pad < 0 {
				pad = 0
			}
			styled := styleMarkdownInlineRich(cell, pal)
			if ri == 0 {
				styled = fgHex(pal.Heading, true, cell)
			}
			sb.WriteString(" " + styled + strings.Repeat(" ", pad) + " ")
			sb.WriteString(fgHex(pal.Gutter, false, "│"))
		}
		out = append(out, sb.String())
		if ri == 0 {
			out = append(out, buildBorder("├", "┼", "┤"))
		}
	}
	out = append(out, buildBorder("└", "┴", "┘"))
	return out
}

func styleMarkdownInlineRich(line string, pal Palette) string {
	var b strings.Builder
	i := 0
	n := len(line)
	for i < n {
		// Inline code `...`
		if line[i] == '`' {
			if end := strings.IndexByte(line[i+1:], '`'); end >= 0 {
				code := line[i+1 : i+1+end]
				b.WriteString(fgHex(pal.Number, false, "`"+code+"`"))
				i += end + 2
				continue
			}
		}
		// Bold **...**
		if i+1 < n && line[i] == '*' && line[i+1] == '*' {
			if end := strings.Index(line[i+2:], "**"); end >= 0 {
				inner := line[i+2 : i+2+end]
				b.WriteString(fgHex(pal.Key, true, inner))
				i += end + 4
				continue
			}
		}
		// Markdown link [text](url)
		if line[i] == '[' {
			if closeBr := strings.IndexByte(line[i+1:], ']'); closeBr >= 0 {
				after := i + 1 + closeBr + 1
				if after < n && line[after] == '(' {
					if closePar := strings.IndexByte(line[after+1:], ')'); closePar >= 0 {
						label := line[i+1 : i+1+closeBr]
						target := line[after+1 : after+1+closePar]
						b.WriteString(fgHex(pal.Func, false, label))
						if target != "" {
							b.WriteString(fgHex(pal.Comment, false, " ("+target+")"))
						}
						i = after + 1 + closePar + 1
						continue
					}
				}
			}
		}
		_, sz := utf8.DecodeRuneInString(line[i:])
		if sz <= 0 {
			sz = 1
		}
		b.WriteString(fgHex(pal.Plain, false, line[i:i+sz]))
		i += sz
	}
	return b.String()
}

func wrapPlainText(s string, maxCols int) []string {
	if maxCols < 12 || runeDisplayWidth(s) <= maxCols {
		return []string{s}
	}
	var out []string
	var cur strings.Builder
	curW := 0
	for _, r := range s {
		rw := singleRuneDisplayWidth(r)
		if curW+rw > maxCols && curW > 0 {
			out = append(out, cur.String())
			cur.Reset()
			curW = 0
			if r == ' ' {
				continue
			}
		}
		cur.WriteRune(r)
		curW += rw
	}
	if cur.Len() > 0 || len(out) == 0 {
		out = append(out, cur.String())
	}
	return out
}

func runeDisplayWidth(s string) int {
	w := 0
	for _, r := range s {
		w += singleRuneDisplayWidth(r)
	}
	return w
}

func singleRuneDisplayWidth(r rune) int {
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

func truncateDisplayWidth(s string, maxCols int) string {
	if runeDisplayWidth(s) <= maxCols {
		return s
	}
	if maxCols <= 1 {
		return "…"
	}
	var b strings.Builder
	w := 0
	for _, r := range s {
		rw := singleRuneDisplayWidth(r)
		if w+rw > maxCols-1 {
			break
		}
		b.WriteRune(r)
		w += rw
	}
	b.WriteRune('…')
	return b.String()
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// WrapRenderedLine softly wraps a single ANSI-colored line to fit `maxCols` display cells.
func WrapRenderedLine(ansiLine string, maxCols int) []string {
	if maxCols < 12 {
		return []string{ansiLine}
	}
	var out []string
	var cur strings.Builder
	curW := 0
	i := 0
	n := len(ansiLine)
	for i < n {
		if ansiLine[i] == 0x1b && i+1 < n && ansiLine[i+1] == '[' {
			j := i + 2
			for j < n && !((ansiLine[j] >= 'A' && ansiLine[j] <= 'Z') || (ansiLine[j] >= 'a' && ansiLine[j] <= 'z')) {
				j++
			}
			if j < n {
				j++
			}
			cur.WriteString(ansiLine[i:j])
			i = j
			continue
		}
		r, sz := utf8.DecodeRuneInString(ansiLine[i:])
		if sz <= 0 {
			sz = 1
		}
		rw := singleRuneDisplayWidth(r)
		if curW+rw > maxCols && curW > 0 {
			cur.WriteString(ansiReset)
			out = append(out, cur.String())
			cur.Reset()
			curW = 0
		}
		cur.WriteRune(r)
		curW += rw
		i += sz
	}
	if cur.Len() > 0 || len(out) == 0 {
		out = append(out, cur.String())
	}
	return out
}

// FormatMarkdownHint returns a concise hint line for Markdown reading/source views.
func FormatMarkdownHint(readingMode bool) string {
	if readingMode {
		return fmt.Sprintf("阅读视图")
	}
	return fmt.Sprintf("源码视图")
}
