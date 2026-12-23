// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/term"
)

// The screen template: a page a screen fills with words, and the parts it is laid out from. docs/screens.md has the
// rules every screen follows.

// pageCols and panelInset are the design's grid: an 80-column page, its panel 76 columns, both centred.
const pageCols, panelInset = 80, 2

// resizeSettle is how long a window keeps its size before the page redraws for it.
const resizeSettle = 50 * time.Millisecond

// stringWait is escapeWait for an OSC or APC string, whose reply may arrive in slow pieces.
const stringWait = 2 * time.Second

type align int

const (
	alignLeft align = iota
	alignCentre
	// alignSplit puts segs at the panel's left edge and right at its right edge.
	alignSplit
)

type segKind int

const (
	segWords segKind = iota
	// segChip is the current step or the primary action: accent fill, canvas ink.
	segChip
	// segTag marks a new thing: link colour on the tag fill, or "[new]" without the brand.
	segTag
)

// seg is a run of text in one style.
type seg struct {
	text string
	fg   tone
	bold bool
	kind segKind
}

func words(s string) seg  { return seg{text: s, kind: segWords} }
func strong(s string) seg { return seg{text: s, bold: true} }
func quiet(s string) seg  { return seg{text: s, fg: tokMuted} }
func accent(s string) seg { return seg{text: s, fg: tokAccent} }
func linked(s string) seg { return seg{text: s, fg: tokLink} }
func chip(s string) seg   { return seg{text: s, bold: true, kind: segChip} }
func tag(s string) seg    { return seg{text: s, bold: true, kind: segTag} }

// rule is a run of n rule glyphs, such as a divider or the line between steps.
func rule(p profile, n int) seg {
	return seg{text: strings.Repeat(p.marks().rule, n), fg: tokRule}
}

// shownText is what s shows as under p: a tag is " NEW " on its fill, "[new]" elsewhere.
func (s seg) shownText(p profile) string {
	if s.kind == segTag {
		if p.brand() {
			return " " + oneLine(strings.ToUpper(s.text)) + " "
		}
		return "[" + oneLine(strings.ToLower(s.text)) + "]"
	}
	return oneLine(s.text)
}

var breaks = strings.NewReplacer("\r\n", " ", "\n", " ", "\t", " ")

// oneLine is safe(s) with line breaks and tabs as spaces: safe drops a break, which would join the words around it,
// cells gives a tab no width, and a terminal jumps to a tab stop.
func oneLine(s string) string {
	return safe(breaks.Replace(s))
}

// row is one line of a page. A row with logo > 0 takes that many lines, the logo image in the first.
type row struct {
	panel       bool
	lit         bool
	align       align
	segs, right []seg
	logo        int
}

// part is anything a page lays out: a screen adds its own rows, such as setup's steps, by implementing it. width is
// the cells a row has: the panel's for a part above it, the panel's inside for a part in it.
type part interface {
	rows(p profile, width int) []row
}

type hint struct{ key, word string }

type markKind int

const (
	markNone markKind = iota
	markStar
)

type choiceItem struct {
	cells   []string
	mark    markKind
	muted   bool
	primary bool
}

// choiceList is a page's choices; at is the highlighted one, the first by default. multi lets Space pick several.
type choiceList struct {
	items  []choiceItem
	at     int
	multi  bool
	picked []bool
}

// page is one screen: its words, and where it is scrolled to.
type page struct {
	heading string
	// tall is the header of a screen that opens or ends a flow; status items follow the heading there.
	tall      bool
	status    [][]seg
	above     []part
	question  string
	line      string
	body      []part
	choices   *choiceList
	note      string
	hints     []hint
	allowBack bool

	scroll int
	// scrolled is set once the user scrolls by hand; until then the highlighted choice stays in view.
	scrolled bool
	// snap is set by a page key; the next frame moves the highlight onto a choice in view.
	snap bool
}

type pageResult struct {
	choice int
	picked []int
}

// panelSpan is the panel's left offset and width within a page width wide.
func panelSpan(width int) (left, w int) {
	if width < 6*panelInset {
		return 0, width
	}
	return panelInset, width - 2*panelInset
}

func (pg *page) rows(p profile, width int) []row {
	_, pw := panelSpan(width)
	rs := pg.header(p, width)
	for _, a := range pg.above {
		rs = append(rs, row{})
		rs = append(rs, a.rows(p, pw)...)
	}
	var in []row
	if pg.question != "" {
		in = append(in, row{segs: []seg{strong(pg.question)}})
		if pg.line != "" {
			in = append(in, row{segs: []seg{quiet(pg.line)}})
		}
	}
	for _, b := range pg.body {
		if len(in) > 0 {
			in = append(in, row{})
		}
		in = append(in, b.rows(p, max(pw-1-2*panelInset, 0))...)
	}
	if pg.choices != nil && len(pg.choices.items) > 0 {
		if len(in) > 0 {
			in = append(in, row{})
		}
		in = append(in, pg.choices.rows(p)...)
	}
	if pg.note != "" {
		if len(in) > 0 {
			in = append(in, row{})
		}
		in = append(in, row{segs: []seg{quiet(pg.note)}})
	}
	if len(in) > 0 {
		rs = append(rs, row{})
		in = append(append([]row{{}}, in...), row{})
		for i := range in {
			in[i].panel = true
		}
		rs = append(rs, in...)
	}
	if len(pg.hints) > 0 {
		rs = append(rs, row{}, pg.hintRow(p))
	}
	return rs
}

// textLogo is the logo where there is no image.
func textLogo() []seg {
	return []seg{strong("AIVEN"), words(" "), accent("/")}
}

// header is the logo and heading. With the logo image: tall, 3 rows centred over the heading row; slim, 2 rows at
// the panel's left edge with the heading at its right edge. Without it, the text AIVEN / in its place.
func (pg *page) header(p profile, width int) []row {
	_, pw := panelSpan(width)
	heading := []seg{}
	if pg.heading != "" {
		heading = append(heading, accent(pg.heading))
	}
	if pg.tall {
		for _, item := range pg.status {
			heading = append(append(heading, words("  "+p.marks().dot+"  ")), item...)
		}
		logo := row{align: alignCentre, segs: textLogo()}
		if p.showsLogo() && logoCols(3) <= pw {
			logo = row{align: alignCentre, logo: 3}
		}
		if len(heading) == 0 {
			return []row{logo}
		}
		return []row{logo, {}, {align: alignCentre, segs: heading}}
	}
	if p.showsLogo() && logoCols(2)+2+segsWidth(p, heading) <= pw {
		return []row{{align: alignSplit, logo: 2, right: heading}}
	}
	text := textLogo()
	if len(heading) > 0 {
		text = append(append(text, words(" ")), heading...)
	}
	return []row{{align: alignCentre, segs: text}}
}

func (pg *page) hintRow(p profile) row {
	m := p.marks()
	var segs []seg
	for i, h := range pg.hints {
		if i > 0 {
			segs = append(segs, words("  "+m.dot+"  "))
		}
		segs = append(segs, strong(m.key(h.key)), words(" "), quiet(h.word))
	}
	return row{align: alignCentre, segs: segs}
}

// rows lays the choices out with their cells aligned in columns; a choice's last cell after the first is muted.
func (c *choiceList) rows(p profile) []row {
	m := p.marks()
	markW := 0
	for _, it := range c.items {
		if c.multi {
			markW = max(cells(m.picked), cells(m.unpicked))
		} else if it.mark == markStar {
			markW = max(markW, cells(m.star))
		}
	}
	width := func(it choiceItem, j int) int {
		if j == 0 && it.primary {
			return cells(oneLine(it.cells[j])) + 2
		}
		return cells(oneLine(it.cells[j]))
	}
	var cols []int
	for _, it := range c.items {
		for j := 0; j < len(it.cells)-1; j++ {
			if j >= len(cols) {
				cols = append(cols, 0)
			}
			cols[j] = max(cols[j], width(it, j))
		}
	}
	out := make([]row, len(c.items))
	for i, it := range c.items {
		lit := i == c.at
		segs := []seg{words(strings.Repeat(" ", cells(m.cursor)) + " ")}
		if lit {
			segs[0] = seg{text: m.cursor, fg: tokAccent, bold: true}
			segs = append(segs, words(" "))
		}
		if markW > 0 {
			glyph := ""
			switch {
			case c.multi && i < len(c.picked) && c.picked[i]:
				glyph = m.picked
			case c.multi:
				glyph = m.unpicked
			case it.mark == markStar:
				glyph = m.star
			}
			segs = append(segs, accent(glyph), words(strings.Repeat(" ", markW-cells(glyph)+1)))
		}
		for j, cell := range it.cells {
			if j > 0 {
				segs = append(segs, words("  "))
			}
			s := words(cell)
			switch {
			case it.muted || j > 0 && j == len(it.cells)-1:
				s = quiet(cell)
			case j == 0 && it.primary:
				s = chip(" " + cell + " ")
			case lit && j == 0 && it.mark == markStar:
				s = seg{text: cell, fg: tokAccent, bold: true}
			case lit:
				s = strong(cell)
			}
			segs = append(segs, s)
			if j < len(it.cells)-1 {
				segs = append(segs, words(strings.Repeat(" ", cols[j]-width(it, j))))
			}
		}
		out[i] = row{lit: lit, segs: segs}
	}
	return out
}

func segsWidth(p profile, segs []seg) int {
	n := 0
	for _, s := range segs {
		n += cells(s.shownText(p))
	}
	return n
}

// imagePlace is where a frame shows the logo, in cells from the window's top left.
type imagePlace struct{ row, col, rows int }

type frame struct {
	lines  []string
	images []imagePlace
	// top is the page's first line in the window: its centring offset, or minus how far it is scrolled.
	top int
}

// line builds one terminal line, writing an SGR sequence only when the style changes.
type line struct {
	p   profile
	b   strings.Builder
	cur string
	n   int
}

func (l *line) sgr(bg, fg tone, heavy bool, extra string) string {
	if l.p.plain {
		return ""
	}
	params := []string{"0"}
	if heavy {
		params = append(params, bold)
	}
	if extra != "" {
		params = append(params, extra)
	}
	if c := l.p.bgCode(bg); c != "" {
		params = append(params, c)
	}
	if c := l.p.fgCode(fg); c != "" {
		params = append(params, c)
	}
	return "\x1b[" + strings.Join(params, ";") + "m"
}

func (l *line) put(s, style string) {
	if s == "" {
		return
	}
	if style != l.cur {
		l.b.WriteString(style)
		l.cur = style
	}
	l.b.WriteString(s)
	l.n += cells(s)
}

func (l *line) space(n int, bg tone) {
	if n > 0 {
		l.put(strings.Repeat(" ", n), l.sgr(bg, tokText, false, ""))
	}
}

func (l *line) seg(s seg, bg tone, text string) {
	fg, extra := s.fg, ""
	if fg == tokNone {
		fg = tokText
	}
	switch s.kind {
	case segChip:
		if l.p.brand() {
			bg, fg = tokAccent, tokCanvas
		} else {
			extra, fg = "7", tokAccent
		}
	case segTag:
		fg = tokLink
		if l.p.brand() {
			bg = tokTagFill
		}
	}
	l.put(text, l.sgr(bg, fg, s.bold, extra))
}

func (l *line) segs(segs []seg, bg tone, avail int) {
	ellipsis := l.p.marks().ellipsis
	for _, s := range segs {
		text := s.shownText(l.p)
		if avail <= 0 {
			return
		}
		if w := cells(text); w > avail {
			text = fitWith(text, avail, ellipsis)
		}
		l.seg(s, bg, text)
		avail -= cells(text)
	}
}

func (l *line) String() string {
	if !l.p.plain && l.cur != "" {
		return l.b.String() + "\x1b[0m"
	}
	return l.b.String()
}

// render lays r out width cells wide on base, the page's background.
func render(p profile, r row, width int, base tone) string {
	l := &line{p: p}
	left, pw := panelSpan(width)
	if r.panel {
		fill := tokPanel
		if r.lit {
			fill = tokTint
		}
		if !p.brand() {
			fill = base
		}
		l.space(left, base)
		if p.brand() {
			l.put(" ", l.sgr(tokAccent, tokText, false, ""))
		} else {
			l.put(p.marks().edge, l.sgr(base, tokAccent, false, ""))
		}
		inner := pw - 1 - 2*panelInset
		l.space(panelInset, fill)
		start := l.n
		l.place(r, inner, fill)
		l.space(inner-(l.n-start)+panelInset, fill)
		l.space(width-l.n, base)
		return l.String()
	}
	if r.align == alignCentre {
		l.place(r, width, base)
	} else {
		l.space(left, base)
		l.place(r, pw, base)
	}
	l.space(width-l.n, base)
	return l.String()
}

// place writes r's segs in the next w cells by its align.
func (l *line) place(r row, w int, fill tone) {
	start := l.n
	switch r.align {
	case alignCentre:
		l.space((w-min(segsWidth(l.p, r.segs), w))/2, fill)
		l.segs(r.segs, fill, w)
	case alignSplit:
		rw := min(segsWidth(l.p, r.right), w)
		l.segs(r.segs, fill, w-rw)
		l.space(w-rw-(l.n-start), fill)
		l.segs(r.right, fill, rw)
	default:
		l.segs(r.segs, fill, w)
	}
}

// layout renders the page width cells wide: its lines, the logo's places in them and the highlighted choice's line.
func (pg *page) layout(
	p profile,
	width int,
	base tone,
) (lines []string, images []imagePlace, cursor int) {
	cursor = -1
	left, _ := panelSpan(width)
	for _, r := range pg.rows(p, width) {
		if r.lit && cursor < 0 {
			cursor = len(lines)
		}
		if r.logo == 0 {
			lines = append(lines, render(p, r, width, base))
			continue
		}
		col := left
		if r.align == alignCentre {
			col = (width - logoCols(r.logo)) / 2
		}
		images = append(images, imagePlace{row: len(lines), col: col, rows: r.logo})
		for i := range r.logo {
			blank := row{align: r.align}
			if i == r.logo-1 {
				blank.right = r.right
			}
			lines = append(lines, render(p, blank, width, base))
		}
	}
	return lines, images, cursor
}

// footerRows are the rows a scrolled page keeps fixed: what is below, then the hints.
const footerRows = 2

// moreRow says what is below a view that ends before line end of total: how many choices, when the highlighted one
// is on line cursor.
func (pg *page) moreRow(p profile, cursor, end, total int) row {
	if end >= total {
		return row{}
	}
	text := p.marks().down + " more"
	if c := pg.choices; c != nil && cursor >= 0 {
		last := cursor - c.at + len(c.items) - 1
		switch n := min(last-end+1, len(c.items)); {
		case n > 0:
			text = p.marks().down + " " + strconv.Itoa(n) + " more"
		case pg.note == "":
			// Only the panel's padding is below.
			return row{}
		}
	}
	return row{align: alignCentre, segs: []seg{quiet(text)}}
}

// frame is the page in a w by h window: centred both ways when it fits, else scrolled, following the highlighted
// choice after it moves.
func (pg *page) frame(p profile, w, h int) frame {
	pw := min(pageCols, w)
	base := tokNone
	if p.brand() {
		base = tokCanvas
	}
	lines, images, cursor := pg.layout(p, pw, base)
	top, view := 0, h
	// A taller page keeps its hints on the last row, under a row that says what is below.
	var hints string
	if len(lines) > h && len(pg.hints) > 0 && h > footerRows {
		hints, lines = lines[len(lines)-1], lines[:len(lines)-footerRows]
		view = h - footerRows
	}
	if len(lines) <= view && hints == "" {
		top, pg.scroll = (h-len(lines))/2, 0
	} else {
		if !pg.scrolled && cursor >= 0 {
			pg.scroll = min(pg.scroll, cursor)
			pg.scroll = max(pg.scroll, cursor-view+1)
		}
		pg.scroll = max(0, min(pg.scroll, len(lines)-view))
		top = -pg.scroll
		if pg.snap && pg.choices != nil && cursor >= 0 {
			pg.snap = false
			first := cursor - pg.choices.at
			lo, hi := max(first, pg.scroll), min(first+len(pg.choices.items)-1, pg.scroll+view-1)
			if want := min(max(cursor, lo), hi); lo <= hi && want != cursor {
				pg.choices.at += want - cursor
				return pg.frame(p, w, h)
			}
		}
	}
	margin := (w - pw) / 2
	f := frame{lines: make([]string, h), top: top}
	for y := range h {
		l := &line{p: p}
		l.space(margin, base)
		text := ""
		switch i := y - top; {
		case y >= view && y == h-1:
			text = hints
		case y >= view:
			text = render(p, pg.moreRow(p, cursor, pg.scroll+view, len(lines)), pw, base)
		case i >= 0 && i < len(lines):
			text = lines[i]
		}
		if text != "" {
			l.b.WriteString(text)
			l.cur, l.n = "", l.n+pw
		}
		l.space(w-l.n, base)
		f.lines[y] = l.String()
	}
	for _, img := range images {
		if r := img.row + top; r >= 0 && r+img.rows <= view {
			f.images = append(f.images, imagePlace{row: r, col: margin + img.col, rows: img.rows})
		}
	}
	return f
}

// output draws f over prev, the frame on the screen. Only lines that changed are rewritten and the logo is sent
// again only where it moved or a line under it was rewritten; a nil prev draws everything and, for kitty, uploads
// the logo, and a prev with no lines, as after a resize, draws everything.
func (f frame) output(p profile, prev *frame) string {
	full := prev == nil || prev.top != f.top || len(prev.lines) != len(f.lines)
	var old []imagePlace
	if prev != nil {
		old = prev.images
	}
	rewrite := make([]bool, len(f.lines))
	for y, l := range f.lines {
		rewrite[y] = full || l != prev.lines[y]
	}
	for _, img := range old {
		if !slices.Contains(f.images, img) {
			for y := img.row; y < min(img.row+img.rows, len(rewrite)); y++ {
				rewrite[y] = true
			}
		}
	}
	place := !slices.Equal(f.images, old)
	for _, img := range f.images {
		for y := img.row; y < img.row+img.rows; y++ {
			place = place || rewrite[y]
		}
	}
	var b strings.Builder
	if prev == nil && p.images == kittyImages {
		b.WriteString(kittyTransmit)
	}
	if place && p.images == kittyImages {
		b.WriteString(kittyUnplace)
	}
	for y, l := range f.lines {
		if rewrite[y] {
			b.WriteString("\x1b[" + strconv.Itoa(y+1) + ";1H" + l)
		}
	}
	if place {
		for _, img := range f.images {
			b.WriteString("\x1b[" + strconv.Itoa(img.row+1) + ";" + strconv.Itoa(img.col+1) + "H")
			b.WriteString(logoEscape(p.images, img.rows))
		}
	}
	return b.String()
}

// printPage writes pg into the normal screen, such as the summary a screen leaves behind, or as plain lines in
// plain mode. kitty would keep an image there after it scrolls away, so it gets the text logo.
func printPage(w io.Writer, p profile, pg *page, width int) {
	width = min(pageCols, max(width, 1))
	if p.images == kittyImages {
		p.images = noImages
	}
	if p.plain {
		for _, r := range pg.rows(p, width) {
			var b strings.Builder
			if r.panel {
				b.WriteString("  ")
			}
			for _, s := range append(append([]seg{}, r.segs...), r.right...) {
				b.WriteString(s.shownText(p))
			}
			_, _ = io.WriteString(w, strings.TrimRight(b.String(), " ")+"\n")
		}
		return
	}
	lines, images, _ := pg.layout(p, width, tokNone)
	var b strings.Builder
	for i, l := range lines {
		b.WriteString(trimRight(l) + "\n")
		for _, img := range images {
			if img.row+img.rows-1 == i {
				n := strconv.Itoa(img.rows)
				b.WriteString("\x1b[" + n + "A\r" + forward(img.col) + "\x1b7" + logoEscape(p.images, img.rows))
				b.WriteString("\x1b8\x1b[" + n + "B\r")
			}
		}
	}
	_, _ = io.WriteString(w, b.String())
}

var trailingBlank = regexp.MustCompile(` +(?:\x1b\[[0-9;]*m)*$`)

// trimRight drops the pad after a line's text, which layout ends in spaces under a reset. A panel row's fill is
// under a style of its own, so it stays.
func trimRight(l string) string {
	l = trailingBlank.ReplaceAllString(l, "")
	if strings.Contains(l, "\x1b") {
		l += "\x1b[0m"
	}
	return l
}

// forward moves the cursor n columns right; CSI 0 C would move it one.
func forward(n int) string {
	if n <= 0 {
		return ""
	}
	return "\x1b[" + strconv.Itoa(n) + "C"
}

const (
	enterScreen = "\x1b[?1049h\x1b[?25l\x1b[?7l"
	leaveScreen = "\x1b[?7h\x1b[?25h\x1b[?1049l"
)

// isTerminalWriter reports whether w is a terminal file.
func isTerminalWriter(w io.Writer) bool {
	f, ok := w.(interface{ Fd() uintptr })
	return ok && term.IsTerminal(int(f.Fd()))
}

// pollProbe is long enough for waitChoiceInput to poll, which it does not do for a deadline already past.
const pollProbe = time.Millisecond

// pager is a Prompter that can run a page.
type pager interface {
	ShowPage(
		environ []string,
		plain bool,
		pg *page,
		end func(pageResult, error) *page,
	) (pageResult, error)
}

var _ pager = terminalPrompter{}

// errPlainPage is what ShowPage returns after printing pg as plain lines, for --plain, TERM=dumb, a stream that is
// not a terminal and input that cannot be polled, such as /dev/tty on macOS: the caller asks its question through its plain prompter.
var errPlainPage = errors.New("page printed as plain lines")

// ShowPage runs pg in the alternate screen until a choice, Esc or Ctrl-C, always leaves it and restores the
// terminal, then prints the summary `end` returns for the outcome, if any. A stream that is not a terminal counts as
// plain mode, where it prints pg with printPage and returns errPlainPage, without switching screens. Callers pass
// `--plain || deps.Term.NoVT` as plain; NO_COLOR and TERM=dumb are read from environ.
func (p terminalPrompter) ShowPage(
	environ []string,
	plain bool,
	pg *page,
	end func(pageResult, error) *page,
) (pageResult, error) {
	in, out, prompter := p.in, p.stderr, p
	fd := int(in.Fd())
	size := func() (int, int) {
		if w, h := prompter.size(); w > 0 && h > 0 {
			return w, h
		}
		return pageCols, 24
	}
	tty := term.IsTerminal(fd) && isTerminalWriter(out)
	prof := profileOf(environ, tty, plain, backgroundOf(envMap(environ)))
	if !prof.plain {
		_, err := waitChoiceInput(fd, time.Now().Add(pollProbe))
		prof.plain = err != nil
	}
	if prof.plain {
		w, _ := size()
		printPage(out, prof, pg, w)
		return pageResult{}, errPlainPage
	}
	cooked, release, err := prompter.rawMode()
	if err != nil {
		return pageResult{}, err
	}
	defer release()
	// A signal leaves the screen through restoreAllVT, after interruptible restored the modes.
	var entered, awaiting atomic.Bool
	leave := registerVTRestore(func() {
		if awaiting.Load() {
			// interruptible has turned echo back on; a reply landing in the wait must not show.
			if st, err := term.MakeRaw(fd); err == nil {
				defer restoreModes(fd, st)
			}
			time.Sleep(replyWait) // a reply still in flight must land before the flush
			flushInput(fd)
		}
		if !entered.Load() {
			return
		}
		if prof.images == kittyImages {
			_, _ = io.WriteString(out, kittyDelete)
		}
		_, _ = io.WriteString(out, leaveScreen)
	})
	// Input a line read has already buffered is typed ahead of the page.
	var typed []byte
	if p.lines != nil {
		typed = make([]byte, p.lines.Buffered())
		_, _ = io.ReadFull(p.lines, typed)
	}
	if prof.bg == bgUnknown && (prof.depth >= color256 || prof.images != noImages) {
		var bg background
		var unanswered bool
		awaiting.Store(true)
		var early []byte
		bg, early, unanswered = queryBackground(fd, in, out)
		typed = append(typed, early...)
		awaiting.Store(unanswered)
		prof = profileOf(environ, tty, plain, bg)
	}
	res, err := func() (pageResult, error) {
		defer cooked()
		defer leave()
		defer func() {
			if awaiting.Load() {
				readReplies(fd, in)
				flushInput(fd)
				awaiting.Store(false)
			}
		}()
		entered.Store(true)
		if _, err := io.WriteString(out, enterScreen); err != nil {
			return pageResult{}, err
		}
		return pg.interact(fd, in, out, prof, size, typed, func() { awaiting.Store(false) })
	}()
	if end != nil {
		if summary := end(res, err); summary != nil {
			w, _ := size()
			printPage(out, prof, summary, w)
		}
	}
	return res, err
}

// nextKey decodes the key at the start of b and how many bytes it took; partial is an escape sequence still
// arriving, or a lone Escape that may be its start. Keys match docs/reference.md: arrows and j/k move, Shift+Tab
// is back. Whole OSC and APC strings, such as a late background reply, are consumed as no key.
func nextKey(b []byte) (k pageKey, n int, partial bool) {
	switch {
	case len(b) == 0:
		return keyNone, 0, false
	case b[0] == '\r' || b[0] == '\n':
		return keyEnter, 1, false
	case b[0] == ' ':
		return keySpace, 1, false
	case b[0] == 'j':
		return keyDown, 1, false
	case b[0] == 'k':
		return keyUp, 1, false
	case b[0] == 0x03:
		return keyInterrupt, 1, false
	case b[0] == 0x04:
		return keyEnd, 1, false
	case b[0] != 0x1b:
		return keyNone, 1, false
	case len(b) > 1 && (b[1] == ']' || b[1] == '_'):
		return skipString(b)
	}
	return decodeEscape(b)
}

// skipString consumes an OSC or APC string, such as a terminal's reply to a query, as no key.
func skipString(b []byte) (pageKey, int, bool) {
	for i := 2; i < len(b); i++ {
		if b[i] == 0x07 && b[1] == ']' {
			return keyNone, i + 1, false
		}
		if b[i] == 0x1b && i+1 < len(b) && b[i+1] == '\\' {
			return keyNone, i + 2, false
		}
	}
	if len(b) >= maxEscape {
		return keyInterrupt, len(b), false
	}
	return keyNone, 0, true
}

// inReply reports whether b starts a terminal reply that is still arriving: an OSC or APC string, or the device
// attributes reply ESC [ ?, which no key sends.
func inReply(b []byte) bool {
	osc := len(b) >= 2 && (b[1] == ']' || b[1] == '_')
	attrs := len(b) >= 3 && b[1] == '[' && b[2] == '?'
	if len(b) < 2 || b[0] != 0x1b || !osc && !attrs {
		return false
	}
	_, _, partial := nextKey(b)
	return partial
}

// interact draws pg and handles keys and resizes until it has an outcome. replied is called when the device
// attributes reply is read.
func (pg *page) interact(
	fd int,
	in io.Reader,
	out io.Writer,
	p profile,
	size func() (int, int),
	pending []byte,
	replied func(),
) (pageResult, error) {
	resized, stopResizes := resizes(size)
	defer stopResizes()
	var shown *frame
	draw := func(everything bool) error {
		w, h := size()
		f := pg.frame(p, w, h)
		prev := shown
		if everything && prev != nil {
			prev = &frame{images: shown.images}
		}
		text := f.output(p, prev)
		n, err := io.WriteString(out, text)
		if err == nil && n != len(text) {
			err = io.ErrShortWrite
		}
		if err != nil {
			return fmt.Errorf("draw page: %w", err)
		}
		shown = &f
		return nil
	}
	if err := draw(true); err != nil {
		return pageResult{}, err
	}
	c := pg.choices
	buf := make([]byte, 64)
	var lone loneEscape
	for {
		for len(pending) > 0 {
			k, n, partial := nextKey(pending)
			if partial {
				wait := escapeWait
				if inReply(pending) {
					wait = stringWait
				}
				lone.keep(wait)
				break
			}
			pending = pending[n:]
			lone.clear()
			if res, done, err := pg.key(k, c, size); done {
				return res, err
			}
			if err := draw(false); err != nil {
				return pageResult{}, err
			}
		}
		if lone.expired() {
			if res, done, err := pg.key(keyEscape, c, size); done {
				return res, err
			}
		}
		select {
		case <-resized:
			if err := draw(true); err != nil {
				return pageResult{}, err
			}
		default:
		}
		chunk, timedOut, err := readInput(fd, in, buf, time.Now().Add(50*time.Millisecond))
		if err != nil {
			return pageResult{}, err
		}
		if timedOut {
			continue
		}
		pending = append(pending, chunk...)
		if i, _ := deviceReply(pending); i >= 0 {
			replied()
		}
	}
}

// key applies k; done reports an outcome. A page key scrolls by less than the window shows, so each keeps context. An
// arrow with nowhere further to move the highlight scrolls one line, so a tall page's ends can be reached.
func (pg *page) key(
	k pageKey,
	c *choiceList,
	size func() (int, int),
) (res pageResult, done bool, err error) {
	switch k {
	case keyUp, keyDown:
		step := 1
		if k == keyUp {
			step = -1
		}
		if c != nil && c.at+step >= 0 && c.at+step < len(c.items) {
			c.at += step
			pg.scrolled = false
		} else {
			pg.scroll += step
			pg.scrolled = true
		}
	case keyPageUp, keyPageDown:
		_, h := size()
		step := max(1, h-2)
		if len(pg.hints) > 0 {
			step = max(1, h-footerRows-2)
		}
		if k == keyPageUp {
			step = -step
		}
		pg.scroll += step
		pg.scrolled = true
		pg.snap = true
	case keySpace:
		if c != nil && c.multi && len(c.items) > 0 {
			if len(c.picked) < len(c.items) {
				c.picked = append(c.picked, make([]bool, len(c.items)-len(c.picked))...)
			}
			c.picked[c.at] = !c.picked[c.at]
		}
	case keyEnter:
		res.choice = -1
		if c != nil {
			if len(c.items) > 0 {
				res.choice = c.at
			}
			for i, on := range c.picked {
				if on && i < len(c.items) {
					res.picked = append(res.picked, i)
				}
			}
		}
		return res, true, nil
	case keyBack:
		if pg.allowBack {
			return res, true, errBack
		}
	case keyEscape:
		if pg.allowBack {
			return res, true, errBack
		}
		return res, true, errCancelled
	case keyInterrupt:
		return res, true, errCancelled
	case keyEnd:
		return res, true, errInputEnded
	}
	return res, false, nil
}
