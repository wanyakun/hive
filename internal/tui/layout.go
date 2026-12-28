package tui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

const ansiReset = "\x1b[0m"

// visWidth returns the true terminal display width ignoring ANSI escape sequences.
func visWidth(s string) int {
	return ansi.StringWidth(s)
}

// cleanSingleLine strips line breaks and tabs so a line can never accidentally split across rows.
func cleanSingleLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", "  ")
	return s
}

// truncateANSI truncates an ANSI-styled string to at most maxCols visible columns without ever splitting ANSI escapes.
func truncateANSI(s string, maxCols int) string {
	if maxCols <= 0 {
		return ""
	}
	s = cleanSingleLine(s)
	if ansi.StringWidth(s) <= maxCols {
		return s
	}
	var out string
	if maxCols == 1 {
		out = ansi.Truncate(s, 1, "")
	} else {
		out = ansi.Truncate(s, maxCols, "…")
	}
	if strings.Contains(out, "\x1b[") && !strings.HasSuffix(out, ansiReset) {
		out += ansiReset
	}
	return out
}

// padRightANSI truncates s to <= width visible columns and pads trailing spaces to exact width columns.
func padRightANSI(s string, width int) string {
	if width <= 0 {
		return ""
	}
	out := truncateANSI(s, width)
	w := ansi.StringWidth(out)
	if w < width {
		if strings.Contains(out, "\x1b[") && !strings.HasSuffix(out, ansiReset) {
			out += ansiReset
		}
		out += strings.Repeat(" ", width-w)
	}
	return out
}

// renderHighlightRow renders a full-width selected row with uniform highlight background and zero wrapping.
func renderHighlightRow(text string, width int) string {
	if width <= 0 {
		return ""
	}
	plain := cleanSingleLine(ansi.Strip(text))
	padded := padRightANSI(plain, width)
	return styleSelectedRow.Render(padded)
}

// wrapTextANSI wraps text to lines strictly <= maxCols visible columns.
func wrapTextANSI(s string, maxCols int) []string {
	if maxCols < 4 {
		maxCols = 4
	}
	raw := strings.ReplaceAll(s, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	srcLines := strings.Split(raw, "\n")
	var out []string
	for _, line := range srcLines {
		if line == "" {
			out = append(out, "")
			continue
		}
		if ansi.StringWidth(line) <= maxCols {
			out = append(out, line)
			continue
		}
		wrapped := ansi.Hardwrap(line, maxCols, true)
		for _, wl := range strings.Split(wrapped, "\n") {
			out = append(out, truncateANSI(wl, maxCols))
		}
	}
	return out
}

// renderPanelBox renders a rounded-border box whose exact geometry is always width columns by height lines.
func renderPanelBox(title string, focused bool, contentLines []string, width, height int) string {
	if width <= 0 || height <= 0 {
		return ""
	}
	if width < 6 || height < 3 {
		var fallback []string
		for i := 0; i < height; i++ {
			line := ""
			if i < len(contentLines) {
				line = contentLines[i]
			}
			fallback = append(fallback, padRightANSI(line, width))
		}
		return strings.Join(fallback, "\n")
	}

	bStyle := styleBorderMuted
	tStyle := styleTitleMuted
	prefix := " "
	if focused {
		bStyle = styleBorderFocused
		tStyle = styleTitleFocused
		prefix = " ▸ "
	}

	// Build top border: ╭─ ▸ Title ─────╮ with exact total visible width == width.
	maxTitleCols := width - 6
	if maxTitleCols < 1 {
		maxTitleCols = 1
	}
	cleanTitle := truncateANSI(cleanSingleLine(ansi.Strip(title)), maxTitleCols)
	titleSeg := ""
	titleCols := 0
	if cleanTitle != "" {
		rawLabel := prefix + cleanTitle + " "
		if ansi.StringWidth(rawLabel) > width-3 {
			rawLabel = truncateANSI(rawLabel, width-3)
		}
		titleCols = ansi.StringWidth(rawLabel)
		titleSeg = tStyle.Render(rawLabel)
	}
	fillDash := width - 3 - titleCols
	if fillDash < 0 {
		fillDash = 0
	}
	topLine := bStyle.Render("╭─") + titleSeg + bStyle.Render(strings.Repeat("─", fillDash)+"╮")
	topLine = padRightANSI(topLine, width)

	bottomLine := bStyle.Render("╰" + strings.Repeat("─", width-2) + "╯")

	innerW := width - 4 // "│ " + content + " │"
	innerH := height - 2
	leftEdge := bStyle.Render("│") + " "
	rightEdge := " " + bStyle.Render("│")

	rows := make([]string, 0, height)
	rows = append(rows, topLine)
	for i := 0; i < innerH; i++ {
		line := ""
		if i < len(contentLines) {
			line = contentLines[i]
		}
		rows = append(rows, leftEdge+padRightANSI(line, innerW)+rightEdge)
	}
	rows = append(rows, bottomLine)
	return strings.Join(rows, "\n")
}

// renderFlatPanel renders a completely frameless panel (zero ╭╮╰╯ / │ box borders) with a clean
// focus-aware title line and subtle horizontal divider, used by all 3 columns of the tmux cockpit.
func renderFlatPanel(title string, focused bool, contentLines []string, width, height int) string {
	if width <= 0 || height <= 0 {
		return ""
	}
	if height == 1 {
		return padRightANSI(cleanSingleLine(ansi.Strip(title)), width)
	}

	dot := styleMuted.Render("○")
	tStyle := styleTitleMuted
	if focused {
		dot = styleTitleFocused.Render("●")
		tStyle = styleTitleFocused
	}
	cleanTitle := truncateANSI(cleanSingleLine(ansi.Strip(title)), maxInt(1, width-3))
	titleLine := padRightANSI(dot+" "+tStyle.Render(cleanTitle), width)
	dividerLine := padRightANSI(styleDivider.Render(strings.Repeat("─", width)), width)

	rows := make([]string, 0, height)
	rows = append(rows, titleLine)
	if height >= 2 {
		rows = append(rows, dividerLine)
	}
	bodyH := height - len(rows)
	for i := 0; i < bodyH; i++ {
		line := ""
		if i < len(contentLines) {
			line = contentLines[i]
		}
		rows = append(rows, padRightANSI(line, width))
	}
	return strings.Join(rows, "\n")
}

// renderFramelessBody renders pure content lines with exact width x height geometry and zero title/border overhead.
func renderFramelessBody(contentLines []string, width, height int) string {
	if width <= 0 || height <= 0 {
		return ""
	}
	rows := make([]string, 0, height)
	for i := 0; i < height; i++ {
		line := ""
		if i < len(contentLines) {
			line = contentLines[i]
		}
		rows = append(rows, padRightANSI(line, width))
	}
	return strings.Join(rows, "\n")
}

// attachVerticalDragHandle appends a 1-column centered 3-dot drag handle (`•` on mid-1, mid, mid+1;
// spaces elsewhere) along either the "right" edge (left pane) or "left" edge (right pane).
func attachVerticalDragHandle(contentFrame, side string, totalWidth, totalHeight int, highlighted bool) string {
	if totalWidth <= 1 || totalHeight <= 0 {
		return clampFrame(contentFrame, totalWidth, totalHeight)
	}
	contentW := totalWidth - 1
	srcLines := strings.Split(contentFrame, "\n")
	mid := totalHeight / 2
	dotGlyph := styleMuted.Render("•")
	if highlighted {
		dotGlyph = styleTitleFocused.Render("•")
	}

	out := make([]string, 0, totalHeight)
	for row := 0; row < totalHeight; row++ {
		body := ""
		if row < len(srcLines) {
			body = srcLines[row]
		}
		body = padRightANSI(body, contentW)
		handleCell := " "
		if row == mid-1 || row == mid || row == mid+1 {
			handleCell = dotGlyph
		}
		if side == "left" {
			out = append(out, handleCell+body)
		} else {
			out = append(out, body+handleCell)
		}
	}
	return strings.Join(out, "\n")
}

// joinColumnsExact joins two exact-height rendered boxes horizontally with `gap` spaces between them.
func joinColumnsExact(leftBox, rightBox string, leftW, rightW, gap, height int) string {
	leftLines := strings.Split(leftBox, "\n")
	rightLines := strings.Split(rightBox, "\n")
	spacer := strings.Repeat(" ", maxInt(0, gap))
	out := make([]string, 0, height)
	for i := 0; i < height; i++ {
		l := ""
		if i < len(leftLines) {
			l = leftLines[i]
		}
		r := ""
		if i < len(rightLines) {
			r = rightLines[i]
		}
		out = append(out, padRightANSI(l, leftW)+spacer+padRightANSI(r, rightW))
	}
	return strings.Join(out, "\n")
}

// centerOverlayBox renders a responsive modal box centered inside screenW x screenH without ever overflowing.
func centerOverlayBox(title string, contentLines []string, screenW, screenH, preferredW int) string {
	if screenW < 10 {
		screenW = 10
	}
	if screenH < 6 {
		screenH = 6
	}
	boxW := preferredW
	if boxW > screenW-4 {
		boxW = screenW - 4
	}
	if boxW < 24 && screenW >= 24 {
		boxW = 24
	}
	if boxW > screenW {
		boxW = screenW
	}

	boxH := len(contentLines) + 4 // border (2) + top/bottom inner blank padding (2)
	if boxH > screenH-2 {
		boxH = screenH - 2
	}
	if boxH < 5 {
		boxH = minInt(screenH, 5)
	}

	innerH := boxH - 2
	padded := make([]string, 0, innerH)
	if innerH >= len(contentLines)+2 {
		padded = append(padded, "")
		padded = append(padded, contentLines...)
		padded = append(padded, "")
	} else {
		padded = append(padded, contentLines...)
	}

	boxStr := renderPanelBox(title, true, padded, boxW, boxH)
	boxLines := strings.Split(boxStr, "\n")

	padTop := maxInt(0, (screenH-len(boxLines))/2)
	padLeft := maxInt(0, (screenW-boxW)/2)
	leftSpace := strings.Repeat(" ", padLeft)

	frame := make([]string, 0, screenH)
	for i := 0; i < padTop; i++ {
		frame = append(frame, "")
	}
	for _, bl := range boxLines {
		if len(frame) >= screenH {
			break
		}
		frame = append(frame, truncateANSI(leftSpace+bl, screenW))
	}
	for len(frame) < screenH {
		frame = append(frame, "")
	}
	return strings.Join(frame, "\n")
}

// clampFrame enforces final frame geometry: <= height lines and every line <= width visible columns.
func clampFrame(frame string, width, height int) string {
	if width <= 0 || height <= 0 {
		return ""
	}
	lines := strings.Split(frame, "\n")
	if len(lines) > height {
		lines = lines[:height]
	}
	for i, l := range lines {
		lines[i] = truncateANSI(l, width)
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}
