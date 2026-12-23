// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"bytes"
	"errors"
	"fmt"
	"image/png"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/term"
)

var escapes = regexp.MustCompile(
	`\x1b(\[[0-9;?]*[A-Za-z]|\][^\x07\x1b]*(\x07|\x1b\\)|_[^\x1b]*\x1b\\|[78])`,
)

func stripANSI(s string) string { return escapes.ReplaceAllString(s, "") }

var (
	iterm2      = profile{depth: trueColor, images: itermImages, bg: bgDark, utf8: true}
	terminalApp = profile{depth: color256, bg: bgDark, utf8: true}
	ansiTerm    = profile{depth: color16, bg: bgDark, utf8: true}
)

func samplePage() *page {
	return &page{
		heading:  "<Heading>",
		question: "<Question>",
		line:     "<Line under the question>",
		choices: &choiceList{items: []choiceItem{
			{cells: []string{"<Recommended choice>", "<detail>", "<note>"}},
			{cells: []string{"<Other choice>", "<detail>"}},
		}},
		hints: []hint{{"Enter", "choose"}, {"Esc", "back"}},
	}
}

// onScreen is the frame as the terminal shows it, without escapes.
func onScreen(f frame) []string {
	out := make([]string, len(f.lines))
	for i, l := range f.lines {
		out[i] = strings.TrimRight(stripANSI(l), " ")
	}
	return out
}

func lineWith(t *testing.T, lines []string, s string) (int, string) {
	t.Helper()
	for i, l := range lines {
		if strings.Contains(l, s) {
			return i, l
		}
	}
	t.Fatalf("no line shows %q in\n%s", s, strings.Join(lines, "\n"))
	return 0, ""
}

func TestScreenRulesNoteStatesRules(t *testing.T) {
	b, err := os.ReadFile("../../docs/screens.md")
	if err != nil {
		t.Fatal(err)
	}
	note := string(b)
	for _, rule := range []string{
		"One heading",
		"At most one question",
		"recommended choice first",
		"Short labels",
		"key hints line",
		"alternate screen",
	} {
		if !strings.Contains(note, rule) {
			t.Errorf("docs/screens.md does not state %q", rule)
		}
	}
}

func TestPageDrawsLogoHeadingChoicesAndHints(t *testing.T) {
	f := samplePage().frame(iterm2, 80, 24)
	lines := onScreen(f)
	if len(f.images) != 1 || f.images[0].rows != 2 {
		t.Fatalf("images = %+v, want the 2-row logo", f.images)
	}
	_, l := lineWith(t, lines, "<Heading>")
	if !strings.HasSuffix(l, "<Heading>") || cells(l) != 78 {
		t.Errorf("heading line %q does not end at the panel's right edge", l)
	}
	lineWith(t, lines, "<Question>")
	lineWith(t, lines, "› <Recommended choice>")
	lineWith(t, lines, "<Other choice>")
	lineWith(t, lines, "Enter choose  ·  Esc back")

	text := onScreen(samplePage().frame(terminalApp, 80, 24))
	lineWith(t, text, "AIVEN / <Heading>")
}

func TestPageHighlightsFirstChoice(t *testing.T) {
	pg := samplePage()
	f := pg.frame(iterm2, 80, 24)
	lines := onScreen(f)
	i, _ := lineWith(t, lines, "<Recommended choice>")
	j, other := lineWith(t, lines, "<Other choice>")
	if !strings.Contains(lines[i], "›") || strings.Contains(other, "›") {
		t.Fatalf("highlight is not on the first choice:\n%s\n%s", lines[i], other)
	}
	tint := "48;2;26;48;41"
	if !strings.Contains(f.lines[i], tint) || strings.Contains(f.lines[j], tint) {
		t.Errorf("only the first choice should carry the highlight tint")
	}
}

func TestPageIsPlainLinesForPlainDumbAndNoColor(t *testing.T) {
	var plain bytes.Buffer
	printPage(&plain, profileOf([]string{"TERM=xterm-256color"}, true, true, bgDark), samplePage(), 80)
	if strings.Contains(plain.String(), "\x1b") {
		t.Fatalf("plain mode wrote escapes: %q", plain.String())
	}
	for _, env := range []string{"TERM=dumb", "NO_COLOR=1"} {
		var b bytes.Buffer
		printPage(&b, profileOf([]string{env}, true, false, bgDark), samplePage(), 80)
		if b.String() != plain.String() {
			t.Errorf("%s differs from --plain:\n%s\n%s", env, b.String(), plain.String())
		}
	}
}

func TestPartsFallBackPerCapability(t *testing.T) {
	t.Run("no inline images", func(t *testing.T) {
		f := samplePage().frame(terminalApp, 80, 24)
		if len(f.images) != 0 {
			t.Fatalf("Terminal.app got images %+v", f.images)
		}
		lineWith(t, onScreen(f), "AIVEN / <Heading>")
	})
	t.Run("light background", func(t *testing.T) {
		p := iterm2
		p.bg = bgLight
		f := samplePage().frame(p, 80, 24)
		if len(f.images) != 0 || strings.Contains(strings.Join(f.lines, ""), "48;2;5;8;15") {
			t.Fatalf("light background got the white logo or the canvas")
		}
	})
	t.Run("no UTF-8", func(t *testing.T) {
		p := terminalApp
		p.utf8 = false
		lines := onScreen(samplePage().frame(p, 80, 24))
		lineWith(t, lines, "> <Recommended choice>")
		lineWith(t, lines, "Enter choose  |  Esc back")
	})
	t.Run("16 colours", func(t *testing.T) {
		p := profile{depth: color16, bg: bgDark, utf8: true}
		all := strings.Join(samplePage().frame(p, 80, 24).lines, "")
		if strings.Contains(all, "38;2;") || strings.Contains(all, "38;5;") ||
			!strings.Contains(all, ";32") {
			t.Fatalf("16-colour frame should use the terminal's own green only")
		}
	})
}

func TestCanvasPaintedOnlyOnDark256(t *testing.T) {
	cases := []struct {
		name string
		p    profile
		want string
	}{
		{"true colour on dark", iterm2, "48;2;5;8;15"},
		{"256 on dark", terminalApp, "48;5;232"},
		{"16 colours", profile{depth: color16, bg: bgDark, utf8: true}, ""},
		{"light", profile{depth: trueColor, bg: bgLight, utf8: true}, ""},
		{"unknown", profile{depth: trueColor, utf8: true}, ""},
	}
	for _, c := range cases {
		f := samplePage().frame(c.p, 80, 24)
		for i, l := range f.lines {
			if c.want != "" && !strings.HasPrefix(l, "\x1b[0;"+c.want) {
				t.Errorf("%s: line %d does not start on the canvas: %q", c.name, i, l)
				break
			}
			if c.want == "" && strings.Contains(l, "48;") {
				t.Errorf("%s: line %d paints a background: %q", c.name, i, l)
				break
			}
		}
	}
}

// stepStrip stands in for a screen's own part, such as setup's steps.
type stepStrip struct{}

func (stepStrip) rows(p profile, _ int) []row {
	return []row{
		{
			align: alignCentre,
			segs: []seg{
				chip(" 1 Tools "), words(" "), rule(p, 3), words(" "), quiet(p.marks().unpicked + " Model"),
			},
		},
	}
}

// panelCount is a screen's own part inside the panel.
type panelCount struct{}

func (panelCount) rows(profile, int) []row { return []row{{segs: []seg{strong("3 files")}}} }

func TestPagePlacesScreenPart(t *testing.T) {
	pg := samplePage()
	pg.above = []part{stepStrip{}}
	pg.body = []part{panelCount{}}
	f := pg.frame(iterm2, 80, 24)
	lines := onScreen(f)
	s, strip := lineWith(t, lines, "1 Tools")
	q, _ := lineWith(t, lines, "<Question>")
	if s >= q {
		t.Errorf("screen part above the panel is at line %d, panel question at %d", s, q)
	}
	if left := len(strip) - len(strings.TrimLeft(strip, " ")); left < 20 {
		t.Errorf("step strip is not centred: %q", strip)
	}
	c, _ := lineWith(t, lines, "3 files")
	if !strings.Contains(f.lines[c], "48;2;95;250;116") {
		t.Errorf("part in the panel has no panel edge: %q", f.lines[c])
	}
}

func TestPageCentresInWindow(t *testing.T) {
	f := samplePage().frame(iterm2, 120, 32)
	lines := onScreen(f)
	if len(lines) != 32 {
		t.Fatalf("frame has %d lines, want the window's 32", len(lines))
	}
	_, hints := lineWith(t, lines, "Enter choose")
	q, question := lineWith(t, lines, "<Question>")
	if got := strings.Index(question, "<Question>"); got != 20+2+1+2 {
		t.Errorf("question starts at column %d, want the centred panel's", got)
	}
	hintsLeft, hintsRight := strings.Index(hints, "Enter"), 120-cells(hints)
	if hintsLeft-hintsRight > 1 || hintsRight-hintsLeft > 1 {
		t.Errorf("hints are not centred: %d left, %d right", hintsLeft, hintsRight)
	}
	if f.images[0].row >= q {
		t.Fatalf("logo row %d is not above the question at %d", f.images[0].row, q)
	}
	last := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "Enter choose") })
	top := f.images[0].row
	if bottom := len(lines) - 1 - last; top-bottom > 1 || bottom-top > 1 {
		t.Errorf("page is not centred vertically: %d rows above, %d below", top, bottom)
	}
	if f.images[0].col != 20+2 {
		t.Errorf("logo at column %d, want the panel's left edge %d", f.images[0].col, 22)
	}
}

func TestHeaderPlacementPerProfile(t *testing.T) {
	slim := samplePage().frame(iterm2, 80, 24)
	if img := slim.images[0]; img.col != 2 || img.rows != 2 {
		t.Errorf("slim logo = %+v, want 2 rows at the panel's left edge", img)
	}
	tall := samplePage()
	tall.tall = true
	f := tall.frame(iterm2, 80, 24)
	if img := f.images[0]; img.rows != 3 || img.col != (80-logoCols(3))/2 {
		t.Errorf("tall logo = %+v, want 3 rows centred", img)
	}
	_, text := lineWith(t, onScreen(samplePage().frame(terminalApp, 80, 24)), "AIVEN / <Heading>")
	if left, right := strings.Index(text, "AIVEN"), 80-cells(text); left-right > 1 || right-left > 1 {
		t.Errorf("text header is not centred: %q", text)
	}
}

func TestChoicesAlignDetailColumns(t *testing.T) {
	lines := onScreen(samplePage().frame(iterm2, 80, 24))
	_, a := lineWith(t, lines, "<Recommended choice>")
	_, b := lineWith(t, lines, "<Other choice>")
	col := func(s, sub string) int { return cells(s[:strings.Index(s, sub)]) }
	if col(a, "<detail>") != col(b, "<detail>") {
		t.Errorf("detail cells are not aligned:\n%s\n%s", a, b)
	}
	if col(a, "<note>") <= col(a, "<detail>") {
		t.Errorf("note does not follow the detail: %s", a)
	}
}

func TestQuestionLineIsMuted(t *testing.T) {
	f := samplePage().frame(iterm2, 80, 24)
	i, _ := lineWith(t, onScreen(f), "<Line under the question>")
	if !strings.Contains(f.lines[i], "38;2;154;161;175") {
		t.Errorf("line under the question is not muted: %q", f.lines[i])
	}
	q, _ := lineWith(t, onScreen(f), "<Question>")
	if !strings.Contains(f.lines[q], ";1;") && !strings.Contains(f.lines[q], ";1m") {
		t.Errorf("question is not bold: %q", f.lines[q])
	}
}

func TestTallHeaderCarriesStatusItems(t *testing.T) {
	pg := samplePage()
	pg.tall = true
	pg.heading = "AI GATEWAY SETUP"
	pg.status = [][]seg{
		{accent("●"), words(" connected to "), linked("localhost:8443")},
		{strong("26"), words(" models")},
	}
	for _, p := range []profile{iterm2, terminalApp} {
		f := pg.frame(p, 80, 24)
		lines := onScreen(f)
		i, l := lineWith(t, lines, "AI GATEWAY SETUP  ·  ● connected to localhost:8443  ·  26 models")
		if left, right := strings.Index(l, "AI"), 80-cells(l); left-right > 1 || right-left > 1 {
			t.Errorf("heading row is not centred: %q", l)
		}
		if p == iterm2 && !strings.Contains(f.lines[i], "38;2;46;208;205") {
			t.Errorf("host is not in the link colour: %q", f.lines[i])
		}
		if p == terminalApp {
			a, _ := lineWith(t, lines, "AIVEN /")
			if a >= i {
				t.Errorf("text logo is not above the heading row")
			}
		}
	}
}

func TestChoiceMarksAndMutedChoice(t *testing.T) {
	pg := samplePage()
	pg.choices = &choiceList{multi: true, picked: []bool{true, false}, items: []choiceItem{
		{cells: []string{"OpenCode", "not set up yet"}},
		{cells: []string{"Claude Code", "not set up yet"}},
	}}
	lines := onScreen(pg.frame(iterm2, 80, 24))
	lineWith(t, lines, "› ◉ OpenCode")
	lineWith(t, lines, "  ○ Claude Code")

	pg.choices = &choiceList{items: []choiceItem{
		{cells: []string{"Recommended", "claude-sonnet-5-5"}, mark: markStar},
		{cells: []string{"Pick per tool…", "a different model for each tool"}, muted: true},
	}}
	f := pg.frame(iterm2, 80, 24)
	lineWith(t, onScreen(f), "› ★ Recommended")
	i, l := lineWith(t, onScreen(f), "Pick per tool…")
	_, starred := lineWith(t, onScreen(f), "Recommended")
	before := func(s, sub string) int { return cells(s[:strings.Index(s, sub)]) }
	pickAt, starAt := before(l, "Pick"), before(starred, "Recommended")
	if pickAt != starAt {
		t.Errorf("muted choice starts at column %d, want %d, the starred choice's: %q", pickAt, starAt, l)
	}
	if !strings.Contains(f.lines[i], "38;2;154;161;175") {
		t.Errorf("muted choice is not muted: %q", f.lines[i])
	}
	pg.choices = &choiceList{items: []choiceItem{{cells: []string{"A"}}, {cells: []string{"B"}}}}
	lineWith(t, onScreen(pg.frame(iterm2, 80, 24)), "› A")
}

func TestChipAndTagWithoutBrand(t *testing.T) {
	pg := samplePage()
	pg.above = []part{stepStrip{}}
	pg.body = []part{tagged{}}
	brand := pg.frame(iterm2, 80, 24)
	i, _ := lineWith(t, onScreen(brand), "1 Tools")
	if !strings.Contains(brand.lines[i], "48;2;95;250;116;38;2;5;8;15;1m 1 Tools ") &&
		!strings.Contains(brand.lines[i], "1;48;2;95;250;116;38;2;5;8;15m 1 Tools ") {
		t.Errorf("chip is not accent on canvas ink: %q", brand.lines[i])
	}
	lineWith(t, onScreen(brand), "opencode.json  NEW")
	lines := onScreen(pg.frame(ansiTerm, 80, 24))
	lineWith(t, lines, " 1 Tools ")
	lineWith(t, lines, "opencode.json [new]")
}

type tagged struct{}

func (tagged) rows(profile, int) []row {
	return []row{{segs: []seg{words("opencode.json "), tag("new")}}}
}

func showPage(
	in *os.File,
	out io.Writer,
	environ []string,
	plain bool,
	pg *page,
	end func(pageResult, error) *page,
) (pageResult, error) {
	return terminalPrompter{in: in, stderr: out}.ShowPage(environ, plain, pg, end)
}

// TestPreviewPage shows the template's pages in the terminal that runs it, which must be the test binary's own
// stdin and stderr (see the skip message).
func TestPreviewPage(t *testing.T) {
	if os.Getenv("AIG_PREVIEW_PAGE") == "" {
		t.Skip("set AIG_PREVIEW_PAGE=1 to look at the template in this terminal")
	}
	// macOS cannot poll /dev/tty, so the page reads the test binary's own stdin: run the binary, not go test.
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stderr.Fd())) {
		t.Skip("stdin and stderr must be a terminal: go test -c -o page.test ./internal/cli && " +
			"AIG_PREVIEW_PAGE=1 ./page.test -test.run TestPreviewPage")
	}
	pages := []*page{samplePage(), previewTools(), previewReview()}
	for _, pg := range pages {
		res, err := showPage(
			os.Stdin,
			os.Stderr,
			os.Environ(),
			false,
			pg,
			func(res pageResult, err error) *page {
				return previewSummary(pg, res, err)
			},
		)
		t.Logf("%s: %+v %v", pg.heading, res, err)
		if err != nil && !errors.Is(err, errBack) {
			return
		}
	}
}

func previewTools() *page {
	return &page{
		heading: "AI GATEWAY SETUP",
		tall:    true,
		status: [][]seg{
			{accent("●"), words(" connected to "), linked("localhost:8443")},
			{strong("26"), words(" models")},
		},
		above:    []part{stepStrip{}},
		question: "Which coding tools should use Aiven?",
		line:     "Pick one or more. Nothing is written until you apply.",
		choices: &choiceList{multi: true, picked: []bool{true, true}, items: []choiceItem{
			{cells: []string{"OpenCode", "not set up yet"}},
			{cells: []string{"Claude Code", "not set up yet"}},
		}},
		note:  "Not installed  Pi · Codex · OMP · Copilot",
		hints: []hint{{"↑↓", "move"}, {"Space", "pick"}, {"Enter", "next"}, {"Esc", "cancel"}},
	}
}

func previewReview() *page {
	items := []choiceItem{
		{cells: []string{"Apply", "write both tools' settings, then check them"}, primary: true},
		{cells: []string{"Show details", "the full diff, keys hidden"}},
		{cells: []string{"Back", "change tools or model"}},
		{cells: []string{"Cancel", "change nothing"}},
	}
	var body []part
	for range 3 {
		body = append(body, tagged{})
	}
	return &page{
		heading:   "AI GATEWAY SETUP",
		question:  "Review what will be written",
		body:      body,
		choices:   &choiceList{items: items},
		hints:     []hint{{"↑↓", "move"}, {"Enter", "choose"}, {"Esc", "back"}},
		allowBack: true,
	}
}

func previewSummary(pg *page, res pageResult, err error) *page {
	word := "nothing chosen"
	if err != nil {
		word = err.Error()
	} else if pg.choices != nil {
		var names []string
		chosen := res.picked
		if len(chosen) == 0 {
			chosen = []int{res.choice}
		}
		for _, i := range chosen {
			if i >= 0 && i < len(pg.choices.items) {
				names = append(names, pg.choices.items[i].cells[0])
			}
		}
		word = "chose " + strings.Join(names, ", ")
	}
	return &page{heading: pg.heading, tall: true, note: word}
}

// filler fills the width it is given with x, so a width that is too big shows as an ellipsis.
type filler struct{ widths *[]int }

func (f filler) rows(_ profile, width int) []row {
	*f.widths = append(*f.widths, width)
	return []row{{segs: []seg{words(strings.Repeat("x", width))}}}
}

func TestPartsGetTheWidthOfWhereTheyAreDrawn(t *testing.T) {
	var above, body []int
	pg := samplePage()
	pg.above = []part{filler{&above}}
	pg.body = []part{filler{&body}}
	lines := onScreen(pg.frame(iterm2, 80, 24))
	if above[0] != 76 || body[0] != 71 {
		t.Fatalf("part widths = %d above, %d in the panel; want 76 and 71", above[0], body[0])
	}
	for _, w := range []int{76, 71} {
		var found bool
		exact, longer := strings.Repeat("x", w), strings.Repeat("x", w+1)
		for _, l := range lines {
			if strings.Contains(l, exact) && !strings.Contains(l, longer) {
				found = !strings.Contains(l, "…")
			}
		}
		if !found {
			t.Errorf("no line shows %d cells of a part, uncut:\n%s", w, strings.Join(lines, "\n"))
		}
	}
}

func TestRuleSegPerProfile(t *testing.T) {
	for _, c := range []struct {
		name, glyph, fg string
		p               profile
	}{
		{"256 colours", "───", "38;5;236", profile{depth: color256, bg: bgDark, utf8: true}},
		{"16 colours", "───", "2", profile{depth: color16, bg: bgDark, utf8: true}},
		{"plain", "---", "", profile{plain: true}},
	} {
		s := rule(c.p, 3)
		if s.text != c.glyph || c.p.fgCode(s.fg) != c.fg {
			t.Errorf("%s: rule = %q in %q, want %q in %q", c.name, s.text, c.p.fgCode(s.fg), c.glyph, c.fg)
		}
	}
}

func TestPageTextIsSanitised(t *testing.T) {
	const dirty = "a\x1b[31mb\x07"
	pg := &page{
		heading:  dirty + "heading",
		question: dirty + "question",
		body:     []part{dirtyPart{dirty}},
		choices:  &choiceList{items: []choiceItem{{cells: []string{dirty + "choice", dirty + "cell"}}}},
		hints:    []hint{{dirty + "key", dirty + "word"}},
	}
	for _, p := range []profile{iterm2, ansiTerm, {plain: true}} {
		var b bytes.Buffer
		printPage(&b, p, pg, 80)
		got := b.String()
		if strings.Contains(got, "a\x1b") || strings.Contains(got, "b\x07") {
			t.Errorf("page kept a control character under %+v: %q", p, got)
		}
	}
}

type dirtyPart struct{ text string }

func (d dirtyPart) rows(profile, int) []row {
	return []row{{segs: []seg{words(d.text + "words"), tag(d.text + "tag")}}}
}

func TestLineBreaksBecomeSpaces(t *testing.T) {
	for _, in := range []string{"first line\nsecond line", "first line\r\nsecond line"} {
		if got := words(in).shownText(terminalApp); got != "first line second line" {
			t.Errorf("%q shows as %q", in, got)
		}
	}
}

func TestTallPageKeepsHintsAndCountsChoicesBelow(t *testing.T) {
	pg := samplePage()
	pg.choices = &choiceList{}
	for i := range 20 {
		label := fmt.Sprintf("choice %02d", i)
		pg.choices.items = append(pg.choices.items, choiceItem{cells: []string{label}})
	}
	lines := onScreen(pg.frame(terminalApp, 80, 24))
	if !strings.Contains(lines[23], "Enter choose") {
		t.Errorf("hints are not on the last row:\n%s", strings.Join(lines, "\n"))
	}
	shown := strings.Count(strings.Join(lines, "\n"), "choice ")
	if want := fmt.Sprintf("↓ %d more", 20-shown); !strings.Contains(lines[22], want) {
		t.Errorf("row above the hints = %q, want %q", lines[22], want)
	}
	pg.choices.at = 19
	lines = onScreen(pg.frame(terminalApp, 80, 24))
	if strings.Contains(lines[22], "more") || !strings.Contains(lines[23], "Enter choose") {
		t.Errorf("footer at the last choice = %q, %q", lines[22], lines[23])
	}
}

func TestHintKeysFallBackToASCII(t *testing.T) {
	pg := samplePage()
	pg.hints = []hint{{"↑↓", "move"}, {"←→", "tab"}, {"Enter", "choose"}}
	ascii := profile{depth: color256, bg: bgDark}
	lineWith(t, onScreen(pg.frame(ascii, 80, 24)), "^v move  |  <> tab  |  Enter choose")
	lineWith(t, onScreen(pg.frame(terminalApp, 80, 24)), "↑↓ move  ·  ←→ tab  ·  Enter choose")
}

func TestNextKey(t *testing.T) {
	for _, c := range []struct {
		name    string
		in      string
		key     pageKey
		n       int
		partial bool
	}{
		{name: "enter", in: "\r", key: keyEnter, n: 1},
		{name: "arrow up", in: "\x1b[A", key: keyUp, n: 3},
		{name: "application arrow down", in: "\x1bOB", key: keyDown, n: 3},
		{name: "arrow with modifier", in: "\x1b[1;2B", key: keyDown, n: 6},
		{name: "k moves up", in: "k", key: keyUp, n: 1},
		{name: "j moves down", in: "j", key: keyDown, n: 1},
		{name: "shift tab", in: "\x1b[Z", key: keyBack, n: 3},
		{name: "page up", in: "\x1b[5~", key: keyPageUp, n: 4},
		{name: "page down", in: "\x1b[6~", key: keyPageDown, n: 4},
		{name: "double escape", in: "\x1b\x1b[A", key: keyEscape, n: 2},
		{name: "escape then letter", in: "\x1bx", key: keyEscape, n: 1},
		{name: "end of input after escape", in: "\x1b\x04", key: keyEnd, n: 2},
		{name: "lone escape waits", in: "\x1b", partial: true},
		{name: "half an arrow waits", in: "\x1b[", partial: true},
		{name: "unknown sequence is no key", in: "\x1b[3~", key: keyNone, n: 4},
		{name: "invalid sequence cancels", in: "\x1b[\x01", key: keyInterrupt, n: 2},
		{name: "runaway sequence cancels", in: "\x1b[" + strings.Repeat("1", 70), key: keyInterrupt, n: 72},
		{name: "osc with bell", in: "\x1b]11;rgb:0/0/0\a\r", key: keyNone, n: 15},
		{name: "osc with string terminator", in: "\x1b]11;rgb:0/0/0\x1b\\\r", key: keyNone, n: 16},
		{name: "apc with string terminator", in: "\x1b_Gi=1;OK\x1b\\", key: keyNone, n: 11},
		{name: "partial osc waits", in: "\x1b]11;rgb:0/", partial: true},
		{name: "osc string terminator split", in: "\x1b]11;rgb:0/0/0\x1b", partial: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			key, n, partial := nextKey([]byte(c.in))
			if got, want := [3]any{key, n, partial}, [3]any{c.key, c.n, c.partial}; got != want {
				t.Errorf("nextKey(%q) = %v, want %v", c.in, got, want)
			}
		})
	}
}

func TestShiftTabGoesBackOnlyWhenAllowed(t *testing.T) {
	pg := samplePage()
	if _, done, _ := pg.key(keyBack, pg.choices, nil); done {
		t.Fatal("Shift+Tab ended a page that cannot go back")
	}
	pg.allowBack = true
	if _, done, err := pg.key(keyBack, pg.choices, nil); !done || !errors.Is(err, errBack) {
		t.Fatalf("Shift+Tab = done %v, %v; want errBack", done, err)
	}
}

// rewrittenLines matches the cursor move that starts each line a frame rewrites.
var rewrittenLines = regexp.MustCompile(`\x1b\[\d+;1H`)

func TestOutputRewritesOnlyWhatChanged(t *testing.T) {
	p := terminalApp
	p.images = kittyImages
	pg := samplePage()
	first := pg.frame(p, 80, 24)
	full := first.output(p, nil)
	if strings.Count(full, "a=t,") != 1 || strings.Count(full, "a=p,") != 1 {
		t.Fatalf("first draw should upload and place the logo once: %q", full)
	}
	pg.choices.at = 1
	second := pg.frame(p, 80, 24)
	again := second.output(p, &first)
	for _, logoCommand := range []string{"a=t,", "a=p,", "a=d,"} {
		if strings.Contains(again, logoCommand) {
			t.Errorf("logo untouched by a key was sent again: %q", again)
		}
	}
	if got := len(rewrittenLines.FindAllString(again, -1)); got != 2 {
		t.Errorf("moving the highlight rewrote %d lines, want the 2 whose highlight changed", got)
	}
	if same := second.output(p, &second); same != "" {
		t.Errorf("an unchanged frame wrote %q", same)
	}
	forced := second.output(p, &frame{})
	uploads, places := strings.Contains(forced, "a=t,"), strings.Contains(forced, "a=p,")
	if len(rewrittenLines.FindAllString(forced, -1)) != 24 || uploads || !places {
		t.Errorf("forced redraw: every line rewritten and the logo placed, not uploaded again")
	}
}

func TestLogoSizeMatchesEmbeddedPNG(t *testing.T) {
	cfg, err := png.DecodeConfig(bytes.NewReader(logoPNG))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Width != logoW || cfg.Height != logoH {
		t.Errorf("logoW, logoH = %d, %d; the PNG is %d by %d", logoW, logoH, cfg.Width, cfg.Height)
	}
}

func TestTabsBecomeSpacesInEveryCell(t *testing.T) {
	pg := samplePage()
	pg.choices.items[0].cells[0] = "a\tb"
	pg.choices.items[0].cells = append(pg.choices.items[0].cells, "c\td")
	for _, p := range []profile{terminalApp, {plain: true}} {
		f := pg.frame(p, 80, 24)
		for i, l := range f.lines {
			if strings.Contains(l, "\t") || cells(stripANSI(l)) != 80 {
				t.Errorf("line %d = %q, want no tab and 80 cells", i, l)
			}
		}
	}
	lines := onScreen(pg.frame(terminalApp, 80, 24))
	_, a := lineWith(t, lines, "a b")
	_, b := lineWith(t, lines, "<Other choice>")
	if col := func(s, sub string) int { return cells(s[:strings.Index(s, sub)]) }; col(
		a,
		"<detail>",
	) != col(
		b,
		"<detail>",
	) {
		t.Errorf("a tab shifted the columns:\n%s\n%s", a, b)
	}
	if got := tag("a\tb").shownText(terminalApp); strings.Contains(got, "\t") {
		t.Errorf("tag text kept a tab: %q", got)
	}
}

func TestTallPageOpensWithHighlightInView(t *testing.T) {
	pg := samplePage()
	pg.body = nil
	pg.choices = &choiceList{at: 10}
	for i := range 12 {
		label := fmt.Sprintf("choice %02d", i)
		pg.choices.items = append(pg.choices.items, choiceItem{cells: []string{label}})
	}
	text := strings.Join(onScreen(pg.frame(terminalApp, 80, 10)), "\n")
	if !strings.Contains(text, "choice 10") {
		t.Errorf("highlighted choice not in a 10-row window:\n%s", text)
	}
}

func TestEnterOnEmptyChoiceListChoosesNothing(t *testing.T) {
	pg := samplePage()
	pg.choices = &choiceList{}
	res, done, err := pg.key(keyEnter, pg.choices, nil)
	if !done || err != nil || res.choice != -1 {
		t.Errorf("Enter = %+v, %v, %v; want done with choice -1", res, done, err)
	}
}

func TestSummaryLinesKeepNoPad(t *testing.T) {
	for _, p := range []profile{terminalApp, {depth: color16, utf8: true}} {
		var b bytes.Buffer
		printPage(&b, p, samplePage(), 80)
		for _, l := range strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n") {
			if strings.HasSuffix(strings.TrimSuffix(l, "\x1b[0m"), " ") && !strings.Contains(l, "\x1b[48") {
				t.Errorf("summary line ends in pad: %q", l)
			}
		}
	}
}

// splitCentred is a screen's own part with a split row and a centred row, inside the panel.
type splitCentred struct{}

func (splitCentred) rows(profile, int) []row {
	return []row{
		{align: alignSplit, segs: []seg{strong("left")}, right: []seg{quiet("right")}},
		{align: alignCentre, segs: []seg{strong("mid")}},
	}
}

func TestPanelRowsHonourSplitAndCentre(t *testing.T) {
	pg := samplePage()
	pg.body = []part{splitCentred{}}
	lines := onScreen(pg.frame(iterm2, 80, 24))
	_, split := lineWith(t, lines, "left")
	_, centred := lineWith(t, lines, "mid")
	// Panel text spans cells 5 to 76: 2 of margin, the edge, 2 of inset, then 71 inside.
	r := []rune(split)
	if len(r) != 76 || !strings.HasSuffix(split, "right") || strings.Index(split, "left") < 5 {
		t.Errorf("split row = %q, want right text ending at cell 76", split)
	}
	if got, want := len([]rune(centred[:strings.Index(centred, "mid")])), 5+(71-3)/2; got != want {
		t.Errorf("centred row starts at cell %d, want %d: %q", got, want, centred)
	}
}

func TestPageKeysPickWithSpace(t *testing.T) {
	for _, tc := range []struct {
		name   string
		picked []bool
		keys   []pageKey
		want   []int
	}{
		{name: "space then enter", keys: []pageKey{keySpace, keyEnter}, want: []int{0}},
		{name: "move then space", keys: []pageKey{keyDown, keySpace, keyEnter}, want: []int{1}},
		{name: "space twice unpicks", keys: []pageKey{keySpace, keySpace, keyEnter}},
		{
			name: "short picked grows", picked: []bool{true},
			keys: []pageKey{keyDown, keyDown, keySpace, keyEnter}, want: []int{0, 2},
		},
		{
			name: "picked longer than items is ignored past the list", picked: []bool{false, true, false, true},
			keys: []pageKey{keyEnter}, want: []int{1},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pg := &page{choices: &choiceList{multi: true, picked: tc.picked, items: []choiceItem{
				{cells: []string{"a"}}, {cells: []string{"b"}}, {cells: []string{"c"}},
			}}}
			var res pageResult
			for _, k := range tc.keys {
				var done bool
				var err error
				if res, done, err = pg.key(k, pg.choices, nil); done != (k == keyEnter) || err != nil {
					t.Fatalf("key %v: done %v, err %v", k, done, err)
				}
			}
			if !slices.Equal(res.picked, tc.want) {
				t.Errorf("picked = %v, want %v", res.picked, tc.want)
			}
		})
	}
	pg := samplePage()
	if res, _, _ := pg.key(keyEnter, pg.choices, nil); res.picked != nil {
		t.Errorf("single list returned picks %v", res.picked)
	}
}

var iTermLogo = regexp.MustCompile(
	`\x1b\[(\d+)A\r(?:\x1b\[\d+C)?\x1b7\x1b\]1337;[^\a\x1b]*\a\x1b8\x1b\[(\d+)B\r`,
)

func TestPrintPageMovesCursorAroundITermLogo(t *testing.T) {
	var out bytes.Buffer
	printPage(&out, iterm2, samplePage(), 80)
	m := iTermLogo.FindStringSubmatch(out.String())
	if m == nil || m[1] != m[2] {
		t.Fatalf("logo not drawn between a move up and the same move down: %q", out.String())
	}
	if strings.Count(out.String(), "\x1b]1337;") != 1 {
		t.Errorf("logo drawn %d times, want 1", strings.Count(out.String(), "\x1b]1337;"))
	}
}

// pageLabel and listLabel name what a decoder's outcome means, so the page and the list can be compared.
func pageLabel(in string, allowBack bool) string {
	k, _, partial := nextKey([]byte(in))
	pg := &page{allowBack: allowBack, choices: samplePage().choices}
	if partial {
		return "wait"
	}
	_, done, err := pg.key(k, pg.choices, func() (int, int) { return 80, 24 })
	switch {
	case errors.Is(err, errBack):
		return "back"
	case errors.Is(err, errCancelled):
		return "cancel"
	case errors.Is(err, errInputEnded):
		return "end"
	case done:
		return "chosen"
	}
	if l, ok := map[pageKey]string{
		keyUp: "up", keyDown: "down", keyPageUp: "pageup", keyPageDown: "pagedown",
	}[k]; ok {
		return l
	}
	return "none"
}

func listLabel(in string, allowBack bool) string {
	c := toolChoice(false)
	c.allowBack = allowBack
	s := newSelectState(c)
	s.cursor = 1
	_, finished, err := s.keys([]byte(in))
	switch {
	case errors.Is(err, errBack):
		return "back"
	case errors.Is(err, errCancelled):
		return "cancel"
	case errors.Is(err, errInputEnded):
		return "end"
	case finished:
		return "chosen"
	case s.pendingEscape():
		return "wait"
	case s.cursor == 0:
		return "up"
	case s.cursor == 2:
		return "down"
	}
	return "none"
}

// The page and the list share decodeEscape; this pins what each does with the same bytes.
func TestPageAndListDecodeKeysAlike(t *testing.T) {
	for _, tc := range []struct {
		name, in  string
		allowBack bool
		page      string
		list      string // empty: same as the page; "none" is no key
	}{
		{name: "arrow up", in: "\x1b[A", page: "up"},
		{name: "application arrow down", in: "\x1bOB", page: "down"},
		{name: "arrow with modifier", in: "\x1b[1;2B", page: "down"},
		{name: "j", in: "j", page: "down"},
		{name: "k", in: "k", page: "up"},
		{name: "enter", in: "\r", page: "chosen"},
		{name: "ctrl-c", in: "\x03", page: "cancel"},
		{name: "ctrl-d", in: "\x04", page: "end"},
		{name: "escape ctrl-d", in: "\x1b\x04", page: "end"},
		{name: "csi ctrl-d", in: "\x1b[\x04", page: "end"},
		{name: "invalid sequence", in: "\x1b[\x01", page: "cancel"},
		{name: "runaway sequence", in: "\x1b[" + strings.Repeat("1", 70), page: "cancel"},
		{name: "lone escape waits", in: "\x1b", page: "wait"},
		{name: "half an arrow waits", in: "\x1b[", page: "wait"},
		{name: "shift tab without back", in: "\x1b[Z", page: "none"},
		{name: "shift tab", in: "\x1b[Z", allowBack: true, page: "back"},
		{name: "double escape", in: "\x1b\x1b", page: "cancel"},
		{name: "double escape goes back", in: "\x1b\x1b", allowBack: true, page: "back"},
		{name: "escape then letter cancels", in: "\x1bx", page: "cancel"},
		// Intended differences: a page goes back on a lone Escape, and only it knows page keys and strings.
		{name: "escape then letter goes back on a page", in: "\x1bx", allowBack: true, page: "back", list: "cancel"},
		{name: "page up", in: "\x1b[5~", page: "pageup", list: "none"},
		{name: "reply string", in: "\x1b]11;rgb:0/0/0\a", page: "none", list: "cancel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := tc.list
			if want == "" {
				want = tc.page
			}
			if got := pageLabel(tc.in, tc.allowBack); got != tc.page {
				t.Errorf("page: %q = %q, want %q", tc.in, got, tc.page)
			}
			if got := listLabel(tc.in, tc.allowBack); got != want {
				t.Errorf("list: %q = %q, want %q", tc.in, got, want)
			}
		})
	}
}

func TestPageKeysMoveHighlightOntoVisibleChoice(t *testing.T) {
	pg := samplePage()
	pg.choices = &choiceList{}
	for i := range 40 {
		label := fmt.Sprintf("choice %02d", i)
		pg.choices.items = append(pg.choices.items, choiceItem{cells: []string{label}})
	}
	size := func() (int, int) { return 80, 12 }
	for _, k := range []pageKey{keyPageDown, keyPageDown, keyPageUp} {
		if _, done, _ := pg.key(k, pg.choices, size); done {
			t.Fatal("page key ended the page")
		}
		text := strings.Join(onScreen(pg.frame(terminalApp, 80, 12)), "\n")
		if want := fmt.Sprintf("choice %02d", pg.choices.at); !strings.Contains(text, want) {
			t.Fatalf("highlighted %q is off screen after %v:\n%s", want, k, text)
		}
	}
	if pg.choices.at == 0 {
		t.Error("highlight stayed on the first choice")
	}
}

func TestOutputUnplacesKittyLogoAfterResizeToFrameWithoutIt(t *testing.T) {
	p := terminalApp
	p.images = kittyImages
	pg := samplePage()
	shown := pg.frame(p, 80, 30)
	if len(shown.images) == 0 {
		t.Fatal("no logo in the tall frame")
	}
	short := pg.frame(p, 80, 6)
	if len(short.images) != 0 {
		t.Fatal("logo still in the short frame")
	}
	if got := short.output(p, &frame{images: shown.images}); !strings.Contains(got, kittyUnplace) {
		t.Errorf("logo not unplaced: %q", got)
	}
}
