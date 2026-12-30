package ptyhost

import (
	"bytes"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mattn/go-runewidth"
)

const (
	vteAttrBold uint8 = 1 << iota
	vteAttrDim
	vteAttrItalic
	vteAttrUnderline
	vteAttrInverse
	vteAttrStrike
)

const (
	vteColorTagIdx uint32 = 0x01000000
	vteColorTagRGB uint32 = 0x02000000
	vteColorTagMsk uint32 = 0xff000000
)

type vteStyle struct {
	fg    uint32
	bg    uint32
	attrs uint8
}

type vteCell struct {
	ch    rune
	comb  string
	width uint8 // 1 = narrow, 2 = wide lead, 0 = wide trailing spacer
	style vteStyle
}

type vteRow struct {
	cells       []vteCell
	softWrapped bool
}

type vteParserState uint8

const (
	psGround vteParserState = iota
	psEsc
	psEscCharset
	psCSI
	psOSC
	psOSCEsc
	psStrSkip
	psStrSkipEsc
)

const passiveVTEMaxScrollback = 400

// passiveVTE is a lightweight, streaming ANSI/UTF-8 virtual terminal grid sized to the
// authoritative shared PTY `(cols, rows)`. When Terminal is passive (Desktop owns the PTY),
// all incoming `FRAME_STDOUT` bytes advance `passiveVTE` on the exact `(ptyCols, ptyRows)` grid
// so relative cursor-up redraws (`\x1b[<K>A\r\x1b[J`) self-erase cleanly with zero duplicated
// wrapped lines, and `RenderDiff` emits tear-free synchronized (`?2026h/?2026l`) row-level
// diffs cleanly wrapped onto Terminal's physical `(outCols, outRows)` pane.
type passiveVTE struct {
	cols int
	rows int

	curCol      int
	curRow      int
	pendingWrap bool

	scrollTop    int
	scrollBottom int

	autoWrap            bool
	cursorVisible       bool
	appWantsFocusEvents bool
	g0LineDrawing       bool
	charsetTarget       byte

	style vteStyle

	savedCol         int
	savedRow         int
	savedStyle       vteStyle
	savedPendingWrap bool

	grid       []vteRow
	scrollback []vteRow

	altActive           bool
	primaryGrid         []vteRow
	primaryCol          int
	primaryRow          int
	primaryStyle        vteStyle
	primaryPendingWrap  bool
	primaryScrollTop    int
	primaryScrollBottom int

	state   vteParserState
	utf8Buf [4]byte
	utf8Len int
	csiBuf  []byte

	prevRows    []string
	prevOutCols int
	prevOutRows int
	prevCurCol  int
	prevCurRow  int
	prevCurVis  bool
}

func makeBlankVTERow(cols int, bg uint32) vteRow {
	cells := make([]vteCell, cols)
	st := vteStyle{bg: bg}
	for i := range cells {
		cells[i] = vteCell{ch: ' ', width: 1, style: st}
	}
	return vteRow{cells: cells}
}

func newPassiveVTE(cols, rows int) *passiveVTE {
	cols = clampInt(cols, 20, 400)
	rows = clampInt(rows, 6, 200)
	grid := make([]vteRow, rows)
	for i := range grid {
		grid[i] = makeBlankVTERow(cols, 0)
	}
	return &passiveVTE{
		cols:          cols,
		rows:          rows,
		scrollTop:     0,
		scrollBottom:  rows - 1,
		autoWrap:      true,
		cursorVisible: true,
		grid:          grid,
		csiBuf:        make([]byte, 0, 64),
	}
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (v *passiveVTE) AppWantsFocusEvents() bool {
	return v.appWantsFocusEvents
}

func (v *passiveVTE) InvalidateRenderCache() {
	v.prevRows = nil
	v.prevOutCols = 0
	v.prevOutRows = 0
}

func (v *passiveVTE) Resize(cols, rows int) {
	cols = clampInt(cols, 20, 400)
	rows = clampInt(rows, 6, 200)
	if cols == v.cols && rows == v.rows {
		return
	}
	resizeGrid := func(old []vteRow, newCols, newRows int) []vteRow {
		out := make([]vteRow, newRows)
		copyRows := len(old)
		startSrc := 0
		if copyRows > newRows {
			startSrc = copyRows - newRows
			copyRows = newRows
		}
		for i := 0; i < copyRows; i++ {
			src := old[startSrc+i]
			row := makeBlankVTERow(newCols, 0)
			n := len(src.cells)
			if n > newCols {
				n = newCols
			}
			copy(row.cells[:n], src.cells[:n])
			// Clean orphan wide-char lead cell at right edge.
			if newCols > 0 && row.cells[newCols-1].width == 2 {
				row.cells[newCols-1] = vteCell{ch: ' ', width: 1, style: row.cells[newCols-1].style}
			}
			row.softWrapped = src.softWrapped && newCols >= len(src.cells)
			out[i] = row
		}
		for i := copyRows; i < newRows; i++ {
			out[i] = makeBlankVTERow(newCols, 0)
		}
		return out
	}

	v.grid = resizeGrid(v.grid, cols, rows)
	if v.altActive && len(v.primaryGrid) > 0 {
		v.primaryGrid = resizeGrid(v.primaryGrid, cols, rows)
	}
	v.cols = cols
	v.rows = rows
	v.scrollTop = 0
	v.scrollBottom = rows - 1
	v.curCol = clampInt(v.curCol, 0, cols-1)
	v.curRow = clampInt(v.curRow, 0, rows-1)
	v.pendingWrap = false
}

func (v *passiveVTE) Feed(data []byte) {
	for _, b := range data {
		v.feedByte(b)
	}
}

func (v *passiveVTE) feedByte(b byte) {
	switch v.state {
	case psGround:
		if v.utf8Len > 0 {
			if b&0xc0 == 0x80 && v.utf8Len < len(v.utf8Buf) {
				v.utf8Buf[v.utf8Len] = b
				v.utf8Len++
				if utf8.FullRune(v.utf8Buf[:v.utf8Len]) {
					r, _ := utf8.DecodeRune(v.utf8Buf[:v.utf8Len])
					v.utf8Len = 0
					if r != utf8.RuneError {
						v.putRune(r)
					}
				}
				return
			}
			// Malformed continuation: flush broken buffer and re-process current byte.
			v.utf8Len = 0
		}
		if b < 0x20 || b == 0x7f {
			v.handleControl(b)
			return
		}
		if b < 0x80 {
			v.putRune(rune(b))
			return
		}
		// Start of multi-byte UTF-8 sequence.
		if b >= 0xc2 && b <= 0xf4 {
			v.utf8Buf[0] = b
			v.utf8Len = 1
		}
	case psEsc:
		v.handleEsc(b)
	case psEscCharset:
		if v.charsetTarget == '(' {
			v.g0LineDrawing = (b == '0')
		}
		v.state = psGround
	case psCSI:
		if b == 0x1b {
			v.csiBuf = v.csiBuf[:0]
			v.state = psEsc
			return
		}
		if b < 0x20 {
			// C0 controls can execute inline inside CSI sequences.
			v.handleControl(b)
			return
		}
		if b >= 0x40 && b <= 0x7e {
			v.execCSI(b)
			v.csiBuf = v.csiBuf[:0]
			v.state = psGround
			return
		}
		if len(v.csiBuf) < 256 {
			v.csiBuf = append(v.csiBuf, b)
		}
	case psOSC:
		if b == 0x07 {
			v.state = psGround
		} else if b == 0x1b {
			v.state = psOSCEsc
		}
	case psOSCEsc:
		if b == '\\' {
			v.state = psGround
		} else {
			v.state = psGround
			v.handleEsc(b)
		}
	case psStrSkip:
		if b == 0x1b {
			v.state = psStrSkipEsc
		}
	case psStrSkipEsc:
		if b == '\\' {
			v.state = psGround
		} else if b != 0x1b {
			v.state = psStrSkip
		}
	}
}

func (v *passiveVTE) handleControl(b byte) {
	switch b {
	case 0x1b: // ESC
		v.state = psEsc
	case '\r':
		v.curCol = 0
		v.pendingWrap = false
	case '\n', '\v', '\f':
		v.lineFeed()
	case '\b':
		if v.pendingWrap {
			v.pendingWrap = false
		} else if v.curCol > 0 {
			v.curCol--
		}
	case '\t':
		v.pendingWrap = false
		next := ((v.curCol / 8) + 1) * 8
		if next >= v.cols {
			next = v.cols - 1
		}
		v.curCol = next
	}
}

func (v *passiveVTE) handleEsc(b byte) {
	switch b {
	case '[':
		v.csiBuf = v.csiBuf[:0]
		v.state = psCSI
	case ']':
		v.state = psOSC
	case 'P', '_', '^', 'X': // DCS, APC, PM, SOS
		v.state = psStrSkip
	case '(', ')', '*', '+':
		v.charsetTarget = b
		v.state = psEscCharset
	case '7': // DECSC
		v.savedCol = v.curCol
		v.savedRow = v.curRow
		v.savedStyle = v.style
		v.savedPendingWrap = v.pendingWrap
		v.state = psGround
	case '8': // DECRC
		v.curCol = clampInt(v.savedCol, 0, v.cols-1)
		v.curRow = clampInt(v.savedRow, 0, v.rows-1)
		v.style = v.savedStyle
		v.pendingWrap = v.savedPendingWrap
		v.state = psGround
	case 'D': // IND
		v.lineFeed()
		v.state = psGround
	case 'E': // NEL
		v.curCol = 0
		v.lineFeed()
		v.state = psGround
	case 'M': // RI (Reverse Index)
		v.pendingWrap = false
		if v.curRow == v.scrollTop {
			v.scrollDownRegion(v.scrollTop, v.scrollBottom, 1)
		} else if v.curRow > 0 {
			v.curRow--
		}
		v.state = psGround
	case 'c': // RIS (Reset)
		v.resetAll()
		v.state = psGround
	default:
		v.state = psGround
	}
}

func (v *passiveVTE) resetAll() {
	v.altActive = false
	v.primaryGrid = nil
	v.curCol = 0
	v.curRow = 0
	v.pendingWrap = false
	v.scrollTop = 0
	v.scrollBottom = v.rows - 1
	v.autoWrap = true
	v.cursorVisible = true
	v.g0LineDrawing = false
	v.style = vteStyle{}
	for i := range v.grid {
		v.grid[i] = makeBlankVTERow(v.cols, 0)
	}
	v.scrollback = v.scrollback[:0]
}

func mapDECLineDrawing(r rune) rune {
	switch r {
	case 'j':
		return '┘'
	case 'k':
		return '┐'
	case 'l':
		return '┌'
	case 'm':
		return '└'
	case 'n':
		return '┼'
	case 'q':
		return '─'
	case 't':
		return '├'
	case 'u':
		return '┤'
	case 'v':
		return '┴'
	case 'w':
		return '┬'
	case 'x':
		return '│'
	case 'a':
		return '▒'
	case 'f':
		return '°'
	case 'g':
		return '±'
	case '~':
		return '·'
	default:
		return r
	}
}

func (v *passiveVTE) putRune(r rune) {
	if v.g0LineDrawing && r >= 0x5f && r <= 0x7e {
		r = mapDECLineDrawing(r)
	}
	// Combining / zero-width marks attach to the previous cell.
	if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || r == '\u200d' || (r >= 0xfe00 && r <= 0xfe0f) {
		targetCol := v.curCol - 1
		if v.pendingWrap {
			targetCol = v.cols - 1
		}
		if targetCol >= 0 && targetCol < v.cols && v.curRow >= 0 && v.curRow < v.rows {
			if v.grid[v.curRow].cells[targetCol].width == 0 && targetCol > 0 {
				targetCol--
			}
			v.grid[v.curRow].cells[targetCol].comb += string(r)
		}
		return
	}

	w := runewidth.RuneWidth(r)
	if w <= 0 {
		w = 1
	}
	if w > 2 {
		w = 2
	}

	if v.pendingWrap {
		if v.autoWrap {
			v.grid[v.curRow].softWrapped = true
			v.curCol = 0
			v.lineFeed()
		} else {
			v.curCol = v.cols - 1
		}
		v.pendingWrap = false
	}

	if w == 2 && v.curCol == v.cols-1 {
		if v.autoWrap {
			// Wide char does not fit in last single column -> clear trailing cell and wrap cleanly.
			v.grid[v.curRow].cells[v.curCol] = vteCell{ch: ' ', width: 1, style: vteStyle{bg: v.style.bg}}
			v.grid[v.curRow].softWrapped = true
			v.curCol = 0
			v.lineFeed()
		} else {
			w = 1
		}
	}

	row := &v.grid[v.curRow]
	// Clean any wide-char partner we are overwriting.
	v.clearWideOverlap(row, v.curCol)
	if w == 2 && v.curCol+1 < v.cols {
		v.clearWideOverlap(row, v.curCol+1)
	}

	row.cells[v.curCol] = vteCell{
		ch:    r,
		width: uint8(w),
		style: v.style,
	}
	if w == 2 && v.curCol+1 < v.cols {
		row.cells[v.curCol+1] = vteCell{
			ch:    0,
			width: 0,
			style: v.style,
		}
	}

	if v.curCol+w >= v.cols {
		if v.autoWrap {
			v.pendingWrap = true
			v.curCol = v.cols - 1
		} else {
			v.curCol = v.cols - 1
		}
	} else {
		v.curCol += w
	}
}

func (v *passiveVTE) clearWideOverlap(row *vteRow, col int) {
	if col < 0 || col >= len(row.cells) {
		return
	}
	if row.cells[col].width == 0 && col > 0 {
		row.cells[col-1] = vteCell{ch: ' ', width: 1, style: vteStyle{bg: row.cells[col-1].style.bg}}
	} else if row.cells[col].width == 2 && col+1 < len(row.cells) {
		row.cells[col+1] = vteCell{ch: ' ', width: 1, style: vteStyle{bg: row.cells[col+1].style.bg}}
	}
}

func (v *passiveVTE) lineFeed() {
	v.pendingWrap = false
	if v.curRow == v.scrollBottom {
		v.scrollUpRegion(v.scrollTop, v.scrollBottom, 1)
	} else if v.curRow < v.rows-1 {
		v.curRow++
	}
}

func (v *passiveVTE) pushScrollback(row vteRow) {
	if v.altActive {
		return
	}
	cp := vteRow{
		cells:       make([]vteCell, len(row.cells)),
		softWrapped: row.softWrapped,
	}
	copy(cp.cells, row.cells)
	v.scrollback = append(v.scrollback, cp)
	if len(v.scrollback) > passiveVTEMaxScrollback {
		drop := len(v.scrollback) - passiveVTEMaxScrollback
		v.scrollback = append(v.scrollback[:0], v.scrollback[drop:]...)
	}
}

func (v *passiveVTE) scrollUpRegion(top, bottom, n int) {
	if top < 0 {
		top = 0
	}
	if bottom >= v.rows {
		bottom = v.rows - 1
	}
	if top > bottom || n <= 0 {
		return
	}
	span := bottom - top + 1
	if n > span {
		n = span
	}
	if top == 0 && bottom == v.rows-1 {
		for i := 0; i < n; i++ {
			v.pushScrollback(v.grid[i])
		}
	}
	copy(v.grid[top:bottom+1-n], v.grid[top+n:bottom+1])
	for i := bottom + 1 - n; i <= bottom; i++ {
		v.grid[i] = makeBlankVTERow(v.cols, v.style.bg)
	}
}

func (v *passiveVTE) scrollDownRegion(top, bottom, n int) {
	if top < 0 {
		top = 0
	}
	if bottom >= v.rows {
		bottom = v.rows - 1
	}
	if top > bottom || n <= 0 {
		return
	}
	span := bottom - top + 1
	if n > span {
		n = span
	}
	copy(v.grid[top+n:bottom+1], v.grid[top:bottom+1-n])
	for i := top; i < top+n; i++ {
		v.grid[i] = makeBlankVTERow(v.cols, v.style.bg)
	}
}

func parseCSIParams(raw []byte) (priv byte, params []int) {
	s := string(raw)
	if len(s) > 0 && (s[0] == '?' || s[0] == '>' || s[0] == '=' || s[0] == '<') {
		priv = s[0]
		s = s[1:]
	}
	// Strip intermediate bytes (e.g. space, '$', '"') at the end of params.
	for len(s) > 0 && s[len(s)-1] >= 0x20 && s[len(s)-1] <= 0x2f {
		s = s[:len(s)-1]
	}
	if s == "" {
		return priv, nil
	}
	parts := strings.Split(s, ";")
	params = make([]int, 0, len(parts))
	for _, p := range parts {
		if idx := strings.IndexByte(p, ':'); idx >= 0 {
			// Support colon-separated subparams (e.g., SGR 4:3, 38:2:r:g:b) cleanly.
			sub := strings.Split(p, ":")
			for _, sp := range sub {
				if sp == "" {
					params = append(params, 0)
				} else {
					n, _ := strconv.Atoi(sp)
					params = append(params, n)
				}
			}
			continue
		}
		if p == "" {
			params = append(params, 0)
			continue
		}
		n, _ := strconv.Atoi(p)
		params = append(params, n)
	}
	return priv, params
}

func csiParamDefault(params []int, idx, def int) int {
	if idx >= len(params) || params[idx] <= 0 {
		return def
	}
	return params[idx]
}

func (v *passiveVTE) execCSI(final byte) {
	priv, params := parseCSIParams(v.csiBuf)
	if priv == '?' {
		switch final {
		case 'h':
			v.setDECPrivateMode(params, true)
		case 'l':
			v.setDECPrivateMode(params, false)
		}
		return
	}
	if priv != 0 {
		// Ignore '>' / '=' / '<' queries (DA2, kitty keyboard, etc.).
		return
	}

	switch final {
	case 'A': // CUU
		n := csiParamDefault(params, 0, 1)
		v.pendingWrap = false
		v.curRow -= n
		if v.curRow < 0 {
			v.curRow = 0
		}
	case 'B', 'e': // CUD
		n := csiParamDefault(params, 0, 1)
		v.pendingWrap = false
		v.curRow += n
		if v.curRow >= v.rows {
			v.curRow = v.rows - 1
		}
	case 'C', 'a': // CUF
		n := csiParamDefault(params, 0, 1)
		v.pendingWrap = false
		v.curCol += n
		if v.curCol >= v.cols {
			v.curCol = v.cols - 1
		}
	case 'D': // CUB
		n := csiParamDefault(params, 0, 1)
		v.pendingWrap = false
		v.curCol -= n
		if v.curCol < 0 {
			v.curCol = 0
		}
	case 'E': // CNL
		n := csiParamDefault(params, 0, 1)
		v.pendingWrap = false
		v.curCol = 0
		v.curRow = clampInt(v.curRow+n, 0, v.rows-1)
	case 'F': // CPL
		n := csiParamDefault(params, 0, 1)
		v.pendingWrap = false
		v.curCol = 0
		v.curRow = clampInt(v.curRow-n, 0, v.rows-1)
	case 'G', '`': // CHA
		c := csiParamDefault(params, 0, 1) - 1
		v.pendingWrap = false
		v.curCol = clampInt(c, 0, v.cols-1)
	case 'd': // VPA
		r := csiParamDefault(params, 0, 1) - 1
		v.pendingWrap = false
		v.curRow = clampInt(r, 0, v.rows-1)
	case 'H', 'f': // CUP
		r := csiParamDefault(params, 0, 1) - 1
		c := csiParamDefault(params, 1, 1) - 1
		v.pendingWrap = false
		v.curRow = clampInt(r, 0, v.rows-1)
		v.curCol = clampInt(c, 0, v.cols-1)
	case 'J': // ED
		mode := 0
		if len(params) > 0 {
			mode = params[0]
		}
		v.eraseDisplay(mode)
	case 'K': // EL
		mode := 0
		if len(params) > 0 {
			mode = params[0]
		}
		v.eraseLine(mode)
	case 'L': // IL
		n := csiParamDefault(params, 0, 1)
		if v.curRow >= v.scrollTop && v.curRow <= v.scrollBottom {
			v.scrollDownRegion(v.curRow, v.scrollBottom, n)
		}
	case 'M': // DL
		n := csiParamDefault(params, 0, 1)
		if v.curRow >= v.scrollTop && v.curRow <= v.scrollBottom {
			v.scrollUpRegion(v.curRow, v.scrollBottom, n)
		}
	case 'S': // SU
		v.scrollUpRegion(v.scrollTop, v.scrollBottom, csiParamDefault(params, 0, 1))
	case 'T': // SD
		v.scrollDownRegion(v.scrollTop, v.scrollBottom, csiParamDefault(params, 0, 1))
	case '@': // ICH
		n := csiParamDefault(params, 0, 1)
		row := &v.grid[v.curRow]
		if v.curCol+n >= v.cols {
			for c := v.curCol; c < v.cols; c++ {
				row.cells[c] = vteCell{ch: ' ', width: 1, style: vteStyle{bg: v.style.bg}}
			}
		} else {
			copy(row.cells[v.curCol+n:], row.cells[v.curCol:v.cols-n])
			for c := v.curCol; c < v.curCol+n; c++ {
				row.cells[c] = vteCell{ch: ' ', width: 1, style: vteStyle{bg: v.style.bg}}
			}
		}
		row.softWrapped = false
	case 'P': // DCH
		n := csiParamDefault(params, 0, 1)
		row := &v.grid[v.curRow]
		if v.curCol+n >= v.cols {
			for c := v.curCol; c < v.cols; c++ {
				row.cells[c] = vteCell{ch: ' ', width: 1, style: vteStyle{bg: v.style.bg}}
			}
		} else {
			copy(row.cells[v.curCol:], row.cells[v.curCol+n:])
			for c := v.cols - n; c < v.cols; c++ {
				row.cells[c] = vteCell{ch: ' ', width: 1, style: vteStyle{bg: v.style.bg}}
			}
		}
		row.softWrapped = false
	case 'X': // ECH
		n := csiParamDefault(params, 0, 1)
		row := &v.grid[v.curRow]
		end := v.curCol + n
		if end > v.cols {
			end = v.cols
		}
		for c := v.curCol; c < end; c++ {
			row.cells[c] = vteCell{ch: ' ', width: 1, style: vteStyle{bg: v.style.bg}}
		}
	case 'r': // DECSTBM
		top := csiParamDefault(params, 0, 1) - 1
		bot := csiParamDefault(params, 1, v.rows) - 1
		top = clampInt(top, 0, v.rows-1)
		bot = clampInt(bot, 0, v.rows-1)
		if top < bot {
			v.scrollTop = top
			v.scrollBottom = bot
		} else {
			v.scrollTop = 0
			v.scrollBottom = v.rows - 1
		}
		v.curCol = 0
		v.curRow = 0
		v.pendingWrap = false
	case 's': // SCOSC
		v.savedCol = v.curCol
		v.savedRow = v.curRow
		v.savedStyle = v.style
		v.savedPendingWrap = v.pendingWrap
	case 'u': // SCORC
		v.curCol = clampInt(v.savedCol, 0, v.cols-1)
		v.curRow = clampInt(v.savedRow, 0, v.rows-1)
		v.style = v.savedStyle
		v.pendingWrap = v.savedPendingWrap
	case 'm': // SGR
		v.applySGR(params)
	case 'c', 'n': // DA / DSR queries: never respond from passive VTE.
	}
}

func (v *passiveVTE) setDECPrivateMode(params []int, enable bool) {
	for _, p := range params {
		switch p {
		case 7:
			v.autoWrap = enable
		case 25:
			v.cursorVisible = enable
		case 1004:
			v.appWantsFocusEvents = enable
		case 47, 1047, 1049:
			if enable && !v.altActive {
				v.primaryGrid = v.grid
				v.primaryCol = v.curCol
				v.primaryRow = v.curRow
				v.primaryStyle = v.style
				v.primaryPendingWrap = v.pendingWrap
				v.primaryScrollTop = v.scrollTop
				v.primaryScrollBottom = v.scrollBottom
				v.grid = make([]vteRow, v.rows)
				for i := range v.grid {
					v.grid[i] = makeBlankVTERow(v.cols, 0)
				}
				v.curCol = 0
				v.curRow = 0
				v.pendingWrap = false
				v.scrollTop = 0
				v.scrollBottom = v.rows - 1
				v.altActive = true
			} else if !enable && v.altActive {
				if len(v.primaryGrid) == v.rows {
					v.grid = v.primaryGrid
				} else {
					v.grid = make([]vteRow, v.rows)
					for i := range v.grid {
						v.grid[i] = makeBlankVTERow(v.cols, 0)
					}
				}
				v.primaryGrid = nil
				v.curCol = clampInt(v.primaryCol, 0, v.cols-1)
				v.curRow = clampInt(v.primaryRow, 0, v.rows-1)
				v.style = v.primaryStyle
				v.pendingWrap = v.primaryPendingWrap
				v.scrollTop = clampInt(v.primaryScrollTop, 0, v.rows-1)
				v.scrollBottom = clampInt(v.primaryScrollBottom, v.scrollTop, v.rows-1)
				v.altActive = false
			}
		}
	}
}

func (v *passiveVTE) eraseDisplay(mode int) {
	blank := vteCell{ch: ' ', width: 1, style: vteStyle{bg: v.style.bg}}
	switch mode {
	case 0: // cursor to end
		row := &v.grid[v.curRow]
		for c := v.curCol; c < v.cols; c++ {
			row.cells[c] = blank
		}
		row.softWrapped = false
		for r := v.curRow + 1; r < v.rows; r++ {
			v.grid[r] = makeBlankVTERow(v.cols, v.style.bg)
		}
	case 1: // start to cursor
		for r := 0; r < v.curRow; r++ {
			v.grid[r] = makeBlankVTERow(v.cols, v.style.bg)
		}
		row := &v.grid[v.curRow]
		for c := 0; c <= v.curCol && c < v.cols; c++ {
			row.cells[c] = blank
		}
	case 2: // entire screen
		for r := 0; r < v.rows; r++ {
			v.grid[r] = makeBlankVTERow(v.cols, v.style.bg)
		}
	case 3: // clear scrollback
		v.scrollback = v.scrollback[:0]
	}
}

func (v *passiveVTE) eraseLine(mode int) {
	blank := vteCell{ch: ' ', width: 1, style: vteStyle{bg: v.style.bg}}
	row := &v.grid[v.curRow]
	switch mode {
	case 0:
		for c := v.curCol; c < v.cols; c++ {
			row.cells[c] = blank
		}
		row.softWrapped = false
	case 1:
		for c := 0; c <= v.curCol && c < v.cols; c++ {
			row.cells[c] = blank
		}
	case 2:
		for c := 0; c < v.cols; c++ {
			row.cells[c] = blank
		}
		row.softWrapped = false
	}
}

func (v *passiveVTE) applySGR(params []int) {
	if len(params) == 0 {
		v.style = vteStyle{}
		return
	}
	for i := 0; i < len(params); i++ {
		p := params[i]
		switch {
		case p == 0:
			v.style = vteStyle{}
		case p == 1:
			v.style.attrs |= vteAttrBold
		case p == 2:
			v.style.attrs |= vteAttrDim
		case p == 3:
			v.style.attrs |= vteAttrItalic
		case p == 4:
			v.style.attrs |= vteAttrUnderline
		case p == 7:
			v.style.attrs |= vteAttrInverse
		case p == 9:
			v.style.attrs |= vteAttrStrike
		case p == 22:
			v.style.attrs &^= (vteAttrBold | vteAttrDim)
		case p == 23:
			v.style.attrs &^= vteAttrItalic
		case p == 24:
			v.style.attrs &^= vteAttrUnderline
		case p == 27:
			v.style.attrs &^= vteAttrInverse
		case p == 29:
			v.style.attrs &^= vteAttrStrike
		case p >= 30 && p <= 37:
			v.style.fg = vteColorTagIdx | uint32(p-30)
		case p == 39:
			v.style.fg = 0
		case p >= 40 && p <= 47:
			v.style.bg = vteColorTagIdx | uint32(p-40)
		case p == 49:
			v.style.bg = 0
		case p >= 90 && p <= 97:
			v.style.fg = vteColorTagIdx | uint32(8+p-90)
		case p >= 100 && p <= 107:
			v.style.bg = vteColorTagIdx | uint32(8+p-100)
		case p == 38 || p == 48:
			isFg := (p == 38)
			if i+1 < len(params) {
				mode := params[i+1]
				if mode == 5 && i+2 < len(params) {
					c := vteColorTagIdx | uint32(clampInt(params[i+2], 0, 255))
					if isFg {
						v.style.fg = c
					} else {
						v.style.bg = c
					}
					i += 2
				} else if mode == 2 && i+4 < len(params) {
					r := uint32(clampInt(params[i+2], 0, 255))
					g := uint32(clampInt(params[i+3], 0, 255))
					b := uint32(clampInt(params[i+4], 0, 255))
					c := vteColorTagRGB | (r << 16) | (g << 8) | b
					if isFg {
						v.style.fg = c
					} else {
						v.style.bg = c
					}
					i += 4
				}
			}
		}
	}
}

func isHorizontalRuleRune(r rune) bool {
	return r == '─' || r == '━' || r == '═' || r == '┄' || r == '┅' || r == '┈' || r == '┉' || r == '╌' || r == '╍'
}

func vteRowHasContent(row vteRow) bool {
	for _, c := range row.cells {
		if c.width == 0 {
			continue
		}
		if (c.ch != ' ' && c.ch != 0) || c.style.bg != 0 || (c.style.attrs&(vteAttrInverse|vteAttrUnderline|vteAttrStrike)) != 0 {
			return true
		}
	}
	return false
}

func appendSGRDiff(sb *strings.Builder, prev, cur vteStyle) {
	if prev == cur {
		return
	}
	if cur == (vteStyle{}) {
		sb.WriteString("\x1b[0m")
		return
	}
	sb.WriteString("\x1b[0")
	if cur.attrs&vteAttrBold != 0 {
		sb.WriteString(";1")
	}
	if cur.attrs&vteAttrDim != 0 {
		sb.WriteString(";2")
	}
	if cur.attrs&vteAttrItalic != 0 {
		sb.WriteString(";3")
	}
	if cur.attrs&vteAttrUnderline != 0 {
		sb.WriteString(";4")
	}
	if cur.attrs&vteAttrInverse != 0 {
		sb.WriteString(";7")
	}
	if cur.attrs&vteAttrStrike != 0 {
		sb.WriteString(";9")
	}
	if cur.fg != 0 {
		tag := cur.fg & vteColorTagMsk
		if tag == vteColorTagIdx {
			idx := cur.fg & 0xff
			if idx < 8 {
				sb.WriteString(";")
				sb.WriteString(strconv.Itoa(int(30 + idx)))
			} else if idx < 16 {
				sb.WriteString(";")
				sb.WriteString(strconv.Itoa(int(90 + idx - 8)))
			} else {
				sb.WriteString(";38;5;")
				sb.WriteString(strconv.Itoa(int(idx)))
			}
		} else if tag == vteColorTagRGB {
			r := (cur.fg >> 16) & 0xff
			g := (cur.fg >> 8) & 0xff
			b := cur.fg & 0xff
			sb.WriteString(";38;2;")
			sb.WriteString(strconv.Itoa(int(r)))
			sb.WriteString(";")
			sb.WriteString(strconv.Itoa(int(g)))
			sb.WriteString(";")
			sb.WriteString(strconv.Itoa(int(b)))
		}
	}
	if cur.bg != 0 {
		tag := cur.bg & vteColorTagMsk
		if tag == vteColorTagIdx {
			idx := cur.bg & 0xff
			if idx < 8 {
				sb.WriteString(";")
				sb.WriteString(strconv.Itoa(int(40 + idx)))
			} else if idx < 16 {
				sb.WriteString(";")
				sb.WriteString(strconv.Itoa(int(100 + idx - 8)))
			} else {
				sb.WriteString(";48;5;")
				sb.WriteString(strconv.Itoa(int(idx)))
			}
		} else if tag == vteColorTagRGB {
			r := (cur.bg >> 16) & 0xff
			g := (cur.bg >> 8) & 0xff
			b := cur.bg & 0xff
			sb.WriteString(";48;2;")
			sb.WriteString(strconv.Itoa(int(r)))
			sb.WriteString(";")
			sb.WriteString(strconv.Itoa(int(g)))
			sb.WriteString(";")
			sb.WriteString(strconv.Itoa(int(b)))
		}
	}
	sb.WriteByte('m')
}

func serializeDisplayRow(cells []vteCell) string {
	if len(cells) == 0 {
		return ""
	}
	var sb strings.Builder
	var curStyle vteStyle
	for _, c := range cells {
		if c.width == 0 {
			continue
		}
		if c.style != curStyle {
			appendSGRDiff(&sb, curStyle, c.style)
			curStyle = c.style
		}
		ch := c.ch
		if ch == 0 {
			ch = ' '
		}
		sb.WriteRune(ch)
		if c.comb != "" {
			sb.WriteString(c.comb)
		}
	}
	if curStyle != (vteStyle{}) {
		sb.WriteString("\x1b[0m")
	}
	return sb.String()
}

type projectedVTERow struct {
	cells []vteCell
}

func reflowLogicalCells(
	cells []vteCell,
	termCols, outCols int,
	singlePhysLine bool,
	cursorIdx int, // -1 if cursor not in this logical line
) ([]projectedVTERow, int, int) {
	outCols = clampInt(outCols, 1, 400)
	lastNonEmpty := -1
	for i := len(cells) - 1; i >= 0; i-- {
		c := cells[i]
		if c.width == 0 {
			continue
		}
		if (c.ch != ' ' && c.ch != 0) || c.style.bg != 0 || (c.style.attrs&(vteAttrInverse|vteAttrUnderline|vteAttrStrike)) != 0 {
			lastNonEmpty = i
			break
		}
	}

	// Semantic full-width horizontal rule: adapt cleanly to a single `outCols` row so narrow
	// passive terminals never wrap orphan dashes onto a second row.
	if singlePhysLine && cursorIdx < 0 && lastNonEmpty >= 0 {
		slice := cells[:lastNonEmpty+1]
		minRuleLen := termCols - 2
		if minRuleLen < 20 {
			minRuleLen = 20
		}
		if len(slice) >= minRuleLen && slice[0].width == 1 && slice[0].style.bg == 0 && isHorizontalRuleRune(slice[0].ch) {
			first := slice[0]
			allSame := true
			for _, c := range slice {
				if c.ch != first.ch || c.width != 1 || c.style != first.style {
					allSame = false
					break
				}
			}
			if allSame {
				ruleCells := make([]vteCell, outCols)
				for i := 0; i < outCols; i++ {
					ruleCells[i] = first
				}
				return []projectedVTERow{{cells: ruleCells}}, -1, -1
			}
		}
	}

	keepLen := lastNonEmpty + 1
	if cursorIdx >= 0 && cursorIdx+1 > keepLen {
		keepLen = cursorIdx + 1
	}
	if keepLen == 0 {
		return []projectedVTERow{{}}, -1, -1
	}

	var out []projectedVTERow
	var cur []vteCell
	curCol := 0
	curHitRow, curHitCol := -1, -1

	for i := 0; i < keepLen && i < len(cells); i++ {
		c := cells[i]
		if c.width == 0 {
			continue
		}
		w := int(c.width)
		if w <= 0 {
			w = 1
		}
		if w > outCols {
			w = outCols
		}
		if curCol > 0 && curCol+w > outCols {
			out = append(out, projectedVTERow{cells: cur})
			cur = nil
			curCol = 0
		}
		if i == cursorIdx {
			curHitRow = len(out)
			curHitCol = curCol
		}
		cur = append(cur, c)
		curCol += w
	}
	out = append(out, projectedVTERow{cells: cur})
	return out, curHitRow, curHitCol
}

// RenderDiff projects `passiveVTE`'s authoritative `(cols, rows)` screen onto Terminal's physical
// `(outCols, outRows)` pane and returns a synchronized-output (`\x1b[?2026h`..`\x1b[?2026l`)
// incremental ANSI diff updating ONLY rows whose content changed. Returns nil when nothing changed.
func (v *passiveVTE) RenderDiff(outCols, outRows int, forceFull bool) []byte {
	outCols = clampInt(outCols, 20, 400)
	outRows = clampInt(outRows, 6, 200)

	// Build unified backing line list: scrollback (when primary screen) + active grid.
	var allPhys []vteRow
	baseGridIdx := 0
	if !v.altActive && len(v.scrollback) > 0 {
		allPhys = make([]vteRow, 0, len(v.scrollback)+len(v.grid))
		allPhys = append(allPhys, v.scrollback...)
		baseGridIdx = len(v.scrollback)
		allPhys = append(allPhys, v.grid...)
	} else {
		allPhys = v.grid
	}

	absCursorLine := baseGridIdx + v.curRow
	bottomIdx := len(allPhys) - 1
	if !v.altActive {
		found := baseGridIdx
		for i := len(allPhys) - 1; i >= baseGridIdx; i-- {
			if i == absCursorLine || vteRowHasContent(allPhys[i]) {
				found = i
				break
			}
		}
		bottomIdx = found
	}

	minIdx := 0
	if v.altActive {
		minIdx = baseGridIdx
	}

	// Scan backwards collecting enough reflowed display rows to fill `outRows`.
	needRows := outRows + 4
	var chunksRev [][]projectedVTERow
	totalCollected := 0
	cursorFromBottom := -1
	cursorOutCol := 0

	for curLine := bottomIdx; curLine >= minIdx; {
		endLine := curLine
		startLine := endLine
		if !v.altActive {
			for startLine > minIdx && allPhys[startLine-1].softWrapped {
				startLine--
			}
		}

		// Concatenate logical line cells.
		var logical []vteCell
		cursorCellIdx := -1
		for ln := startLine; ln <= endLine; ln++ {
			row := allPhys[ln]
			for cIdx, cell := range row.cells {
				if ln == absCursorLine && cIdx == v.curCol {
					cursorCellIdx = len(logical)
				}
				logical = append(logical, cell)
			}
		}
		rowsChunk, hitRow, hitCol := reflowLogicalCells(
			logical,
			v.cols,
			outCols,
			startLine == endLine,
			cursorCellIdx,
		)
		if hitRow >= 0 {
			cursorFromBottom = totalCollected + (len(rowsChunk) - 1 - hitRow)
			cursorOutCol = hitCol
		}
		totalCollected += len(rowsChunk)
		chunksRev = append(chunksRev, rowsChunk)

		if startLine == minIdx {
			break
		}
		curLine = startLine - 1
		if totalCollected >= needRows && (cursorFromBottom >= 0 || startLine <= absCursorLine) {
			break
		}
	}

	allDisplay := make([]projectedVTERow, 0, totalCollected)
	for i := len(chunksRev) - 1; i >= 0; i-- {
		allDisplay = append(allDisplay, chunksRev[i]...)
	}

	startWin := 0
	if len(allDisplay) > outRows {
		startWin = len(allDisplay) - outRows
	}
	visible := allDisplay[startWin:]
	rendered := make([]string, outRows)
	for r := 0; r < outRows; r++ {
		if r < len(visible) {
			rendered[r] = serializeDisplayRow(visible[r].cells)
		}
	}

	targetCurRow := outRows - 1
	targetCurCol := 0
	if cursorFromBottom >= 0 {
		absDispRow := len(allDisplay) - 1 - cursorFromBottom
		rel := absDispRow - startWin
		targetCurRow = clampInt(rel, 0, outRows-1)
		targetCurCol = clampInt(cursorOutCol, 0, outCols-1)
	} else if len(visible) > 0 {
		targetCurRow = clampInt(len(visible)-1, 0, outRows-1)
	}

	fullRepaint := forceFull || len(v.prevRows) != outRows || v.prevOutCols != outCols || v.prevOutRows != outRows
	changedCount := 0
	for r := 0; r < outRows; r++ {
		if fullRepaint || rendered[r] != v.prevRows[r] {
			changedCount++
		}
	}
	cursorMoved := fullRepaint || targetCurRow != v.prevCurRow || targetCurCol != v.prevCurCol || v.cursorVisible != v.prevCurVis
	if changedCount == 0 && !cursorMoved {
		return nil
	}

	var buf bytes.Buffer
	buf.Grow(changedCount*64 + 64)
	// Synchronized Output (BSU): prevents partial-frame tearing/flicker in Ghostty & tmux.
	buf.WriteString("\x1b[?2026h\x1b[?25l")
	for r := 0; r < outRows; r++ {
		if fullRepaint || rendered[r] != v.prevRows[r] {
			buf.WriteString("\x1b[")
			buf.WriteString(strconv.Itoa(r + 1))
			buf.WriteString(";1H")
			buf.WriteString(rendered[r])
			buf.WriteString("\x1b[0m\x1b[K")
		}
	}
	// Restore cursor position and visibility.
	buf.WriteString("\x1b[")
	buf.WriteString(strconv.Itoa(targetCurRow + 1))
	buf.WriteByte(';')
	buf.WriteString(strconv.Itoa(targetCurCol + 1))
	buf.WriteByte('H')
	if v.cursorVisible {
		buf.WriteString("\x1b[?25h")
	}
	buf.WriteString("\x1b[?2026l")

	v.prevRows = rendered
	v.prevOutCols = outCols
	v.prevOutRows = outRows
	v.prevCurCol = targetCurCol
	v.prevCurRow = targetCurRow
	v.prevCurVis = v.cursorVisible
	return buf.Bytes()
}

// classifyTerminalStdinChunk inspects raw bytes read from Terminal `os.Stdin`:
// - Extracts XTerm Focus-In (`\x1b[I`) and Focus-Out (`\x1b[O`) events so switching away from
//   Ghostty/tmux (`\x1b[O`) NEVER falsely triggers human input / focus stealing!
// - Strips `\x1b[I` / `\x1b[O` from `forward` unless the hosted app itself enabled `?1004h`.
// - Detects automatic terminal query responses (DSR CPR `\x1b[r;cR`, DA1/DA2 `\x1b[?...c` /
//   `\x1b[>...c`, DECRPM `\x1b[?...$y`, OSC 10/11 color replies) so they never falsely claim focus
//   and can be dropped when Terminal is passive.
func classifyTerminalStdinChunk(chunk []byte, appWantsFocusEvents bool) (forward []byte, humanInput bool, focusIn bool, focusOut bool, onlyAutoReply bool) {
	if len(chunk) == 0 {
		return nil, false, false, false, false
	}
	out := make([]byte, 0, len(chunk))
	hasHuman := false
	hasAutoReply := false

	i := 0
	for i < len(chunk) {
		// Focus-In: ESC [ I
		if i+2 < len(chunk) && chunk[i] == 0x1b && chunk[i+1] == '[' && chunk[i+2] == 'I' {
			focusIn = true
			if appWantsFocusEvents {
				out = append(out, 0x1b, '[', 'I')
			}
			i += 3
			continue
		}
		// Focus-Out: ESC [ O
		if i+2 < len(chunk) && chunk[i] == 0x1b && chunk[i+1] == '[' && chunk[i+2] == 'O' {
			focusOut = true
			if appWantsFocusEvents {
				out = append(out, 0x1b, '[', 'O')
			}
			i += 3
			continue
		}
		// Detect automatic CSI terminal query responses:
		// - CPR: ESC [ <digits> ; <digits> R
		// - DA1 / DA2: ESC [ ? ... c  or  ESC [ > ... c
		// - DECRPM: ESC [ ? ... $ y
		if i+2 < len(chunk) && chunk[i] == 0x1b && chunk[i+1] == '[' {
			if seqEnd, isReply := matchTerminalCSIReply(chunk, i); isReply {
				hasAutoReply = true
				out = append(out, chunk[i:seqEnd]...)
				i = seqEnd
				continue
			}
		}
		// Detect automatic OSC 10/11/12 color query replies: ESC ] 10;... (BEL | ESC \)
		if i+4 < len(chunk) && chunk[i] == 0x1b && chunk[i+1] == ']' {
			if seqEnd, isReply := matchTerminalOSCColorReply(chunk, i); isReply {
				hasAutoReply = true
				out = append(out, chunk[i:seqEnd]...)
				i = seqEnd
				continue
			}
		}

		hasHuman = true
		out = append(out, chunk[i])
		i++
	}
	onlyAutoReply = !hasHuman && hasAutoReply
	return out, hasHuman, focusIn, focusOut, onlyAutoReply
}

func matchTerminalCSIReply(buf []byte, start int) (end int, ok bool) {
	if start+2 >= len(buf) || buf[start] != 0x1b || buf[start+1] != '[' {
		return start, false
	}
	j := start + 2
	priv := byte(0)
	if buf[j] == '?' || buf[j] == '>' {
		priv = buf[j]
		j++
	}
	paramStart := j
	hasSemi := false
	hasDollar := false
	for j < len(buf) && j-start < 64 {
		c := buf[j]
		if c >= '0' && c <= '9' {
			j++
			continue
		}
		if c == ';' {
			hasSemi = true
			j++
			continue
		}
		if c == '$' {
			hasDollar = true
			j++
			continue
		}
		// Final byte
		if priv == 0 && c == 'R' && hasSemi && j > paramStart {
			return j + 1, true
		}
		if (priv == '?' || priv == '>') && c == 'c' && j > paramStart {
			return j + 1, true
		}
		if priv == '?' && c == 'y' && hasDollar && j > paramStart {
			return j + 1, true
		}
		return start, false
	}
	return start, false
}

func matchTerminalOSCColorReply(buf []byte, start int) (end int, ok bool) {
	if start+5 >= len(buf) || buf[start] != 0x1b || buf[start+1] != ']' {
		return start, false
	}
	rest := buf[start+2:]
	if !(bytes.HasPrefix(rest, []byte("10;")) || bytes.HasPrefix(rest, []byte("11;")) || bytes.HasPrefix(rest, []byte("12;"))) {
		return start, false
	}
	for j := start + 5; j < len(buf) && j-start < 128; j++ {
		if buf[j] == 0x07 {
			return j + 1, true
		}
		if buf[j] == 0x1b && j+1 < len(buf) && buf[j+1] == '\\' {
			return j + 2, true
		}
	}
	return start, false
}
