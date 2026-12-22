// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

//go:build darwin || linux

package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
)

var pageEnv = []string{"TERM=xterm-256color", "COLORTERM=truecolor", "COLORFGBG=15;0"}

func sizedPTY(t *testing.T, cols, rows int) *ptyPair {
	t.Helper()
	p := openPTY(t)
	if err := pty.Setsize(p.ptmx, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)}); err != nil {
		t.Fatal(err)
	}
	return p
}

type pageRun struct {
	res pageResult
	err error
}

func startPage(
	p *ptyPair,
	out io.Writer,
	pg *page,
	end func(pageResult, error) *page,
) <-chan pageRun {
	return startPageIn(p, out, pageEnv, false, pg, end)
}

func startPageIn(
	p *ptyPair,
	out io.Writer,
	environ []string,
	plain bool,
	pg *page,
	end func(pageResult, error) *page,
) <-chan pageRun {
	done := make(chan pageRun, 1)
	go func() {
		res, err := showPage(p.tty, out, environ, plain, pg, end)
		done <- pageRun{res, err}
	}()
	return done
}

// failingFrameWriter fails the first frame, then lets the leave sequence through.
type failingFrameWriter struct {
	tty    *os.File
	failed bool
}

func (w *probedWriter) Fd() uintptr { return w.tty.Fd() }

func (w *failingFrameWriter) Fd() uintptr { return w.tty.Fd() }

func (w *failingFrameWriter) Write(b []byte) (int, error) {
	if !w.failed && strings.Contains(string(b), "<Question>") {
		w.failed = true
		return 0, io.ErrClosedPipe
	}
	return w.tty.Write(b)
}

func TestPTYPageLeavesAltScreenOnExitCancelAndError(t *testing.T) {
	for _, tc := range []struct {
		name, keys string
		back       bool
		fail       bool
		choice     int
		err        error
	}{
		{name: "choose second", keys: "\x1b[B\r", choice: 1},
		{name: "esc cancels", keys: "\x1b", err: errCancelled},
		{name: "esc goes back", keys: "\x1b", back: true, err: errBack},
		{name: "ctrl-c", keys: "\x03", err: errCancelled},
		{name: "write error", fail: true, err: io.ErrClosedPipe},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := sizedPTY(t, 80, 24)
			before := *termios(t, p.tty)
			pg := samplePage()
			pg.allowBack = tc.back
			var out io.Writer = p.tty
			if tc.fail {
				out = &failingFrameWriter{tty: p.tty}
			}
			done := startPage(p, out, pg, nil)
			if !tc.fail {
				p.waitFor(t, "<Other choice>")
				p.typeKeys(t, tc.keys)
			}
			r := <-done
			if !errors.Is(r.err, tc.err) || tc.err == nil && r.res.choice != tc.choice {
				t.Fatalf("showPage() = %+v, %v; want choice %d, %v", r.res, r.err, tc.choice, tc.err)
			}
			p.waitFor(t, "\x1b[?1049l")
			shown := p.output()
			enter, leave := strings.Index(shown, "\x1b[?1049h"), strings.LastIndex(shown, "\x1b[?1049l")
			if enter < 0 || leave < enter {
				t.Fatalf("alternate screen not entered then left: %q", shown)
			}
			if !strings.HasSuffix(strings.TrimRight(shown, "\r\n"), "\x1b[?1049l") {
				t.Errorf(
					"output after leaving the alternate screen: %q",
					shown[strings.LastIndex(shown, "\x1b[?1049l"):],
				)
			}
			if after := termios(t, p.tty); *after != before || !cooked(after) {
				t.Errorf("terminal modes not restored")
			}
		})
	}
}

func TestPTYPageRestoresTerminalThenPrintsSummary(t *testing.T) {
	p := sizedPTY(t, 80, 24)
	if _, err := p.tty.WriteString("$ earlier output\r\n"); err != nil {
		t.Fatal(err)
	}
	w := &probedWriter{t: t, tty: p.tty}
	done := startPage(p, w, samplePage(), func(res pageResult, err error) *page {
		return &page{heading: "Done", note: fmt.Sprintf("Picked choice %d", res.choice+1)}
	})
	p.waitFor(t, "<Other choice>")
	p.typeKeys(t, "\r")
	if r := <-done; r.err != nil {
		t.Fatal(r.err)
	}
	p.waitFor(t, "Picked choice 1")
	shown := p.output()
	left, summary := strings.LastIndex(shown, "\x1b[?1049l"), strings.Index(shown, "Picked choice 1")
	if left < 0 || summary < left {
		t.Fatalf("summary is not after leaving the alternate screen")
	}
	if !strings.HasPrefix(shown, "$ earlier output") {
		t.Errorf("earlier output lost: %q", shown[:min(40, len(shown))])
	}
	for i, s := range w.writes {
		if strings.Contains(s, "Picked choice 1") && !cooked(w.modes[i]) {
			t.Errorf("summary written before the terminal was restored")
		}
	}
}

func TestPTYPageRedrawsOnResize(t *testing.T) {
	p := sizedPTY(t, 80, 24)
	done := startPage(p, p.tty, samplePage(), nil)
	p.waitFor(t, "<Other choice>")
	if strings.Contains(p.output(), "\x1b[32;1H") {
		t.Fatal("first frame already 32 rows tall")
	}
	if err := pty.Setsize(p.ptmx, &pty.Winsize{Cols: 120, Rows: 32}); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGWINCH); err != nil {
		t.Fatal(err)
	}
	p.waitFor(t, "\x1b[32;1H")
	p.typeKeys(t, "\r")
	if r := <-done; r.err != nil {
		t.Fatal(r.err)
	}
}

func TestPTYTallPageScrolls(t *testing.T) {
	p := sizedPTY(t, 80, 12)
	pg := samplePage()
	pg.choices = &choiceList{}
	for i := range 14 {
		pg.choices.items = append(
			pg.choices.items,
			choiceItem{cells: []string{fmt.Sprintf("choice %02d", i+1)}},
		)
	}
	done := startPage(p, p.tty, pg, nil)
	p.waitFor(t, "choice 01")
	if strings.Contains(p.output(), "choice 14") {
		t.Fatal("whole page shown in a 12-row window")
	}
	// The hints take two rows, so a page key moves 8 lines and two of them reach the end.
	p.typeKeys(t, "\x1b[6~\x1b[6~")
	p.waitFor(t, "choice 14")
	p.typeKeys(t, "\x1b[5~\x1b[5~")
	p.waitForCount(t, "choice 01", 2)
	questions := strings.Count(p.output(), "<Question>")
	// The hints stay while the arrows reach the panel's end, then the question above the first choice.
	if !strings.Contains(p.output(), "back") || !strings.Contains(p.output(), "more") {
		t.Fatal("a tall page shows neither its hints nor that there is more")
	}
	p.typeKeys(t, strings.Repeat("\x1b[B", 13+4))
	p.typeKeys(t, strings.Repeat("\x1b[A", 13+12))
	p.waitForCount(t, "<Question>", questions+1)
	p.typeKeys(t, strings.Repeat("\x1b[B", 13))
	p.typeKeys(t, "\r")
	r := <-done
	if r.err != nil || r.res.choice != 13 {
		t.Fatalf("showPage() = %+v, %v; want the 14th choice", r.res, r.err)
	}
}

// bareEnv has no COLORFGBG, so the page asks the terminal for its background.
var bareEnv = []string{"TERM=xterm-256color", "COLORTERM=truecolor"}

const (
	lightReply = "\x1b]11;rgb:ffff/ffff/ffff\x1b\\"
	darkReply  = "\x1b]11;rgb:0000/0000/0000\x1b\\"
)

// A dark answer is used: the page paints its canvas, which an unknown background never gets.
func TestPTYDarkBackgroundReplyPaintsCanvas(t *testing.T) {
	resetBackgroundCache()
	t.Cleanup(resetBackgroundCache)
	p := sizedPTY(t, 80, 24)
	done := startPageIn(p, p.tty, bareEnv, false, samplePage(), nil)
	p.waitFor(t, backgroundQuery)
	p.typeKeys(t, darkReply)
	p.waitFor(t, "<Other choice>")
	if !strings.Contains(p.output(), "48;") {
		t.Errorf("canvas not painted though the terminal answered dark: %q", p.output())
	}
	p.typeKeys(t, "\r")
	if r := <-done; r.err != nil {
		t.Fatal(r.err)
	}
}

func TestPTYBackgroundReplyNeverReadsAsKeys(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after string
		late  bool
	}{
		{name: "key typed before the reply", after: "\x1b[B"},
		{name: "reply after the deadline", late: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetBackgroundCache()
			t.Cleanup(resetBackgroundCache)
			p := sizedPTY(t, 80, 24)
			done := startPageIn(p, p.tty, bareEnv, false, samplePage(), nil)
			p.waitFor(t, backgroundQuery)
			if tc.late {
				p.waitFor(t, "<Other choice>")
				p.typeKeys(t, lightReply)
			} else {
				p.typeKeys(t, tc.after+lightReply)
				p.waitFor(t, "<Other choice>")
			}
			if strings.Contains(p.output(), "48;") {
				t.Errorf("canvas painted though the terminal answered light: %q", p.output())
			}
			select {
			case r := <-done:
				t.Fatalf("page ended on the terminal's reply: %+v, %v", r.res, r.err)
			case <-time.After(300 * time.Millisecond):
			}
			if tc.late {
				p.typeKeys(t, "\x1b[B")
			}
			p.typeKeys(t, "\r")
			r := <-done
			if r.err != nil || r.res.choice != 1 {
				t.Fatalf("showPage() = %+v, %v; want the second choice", r.res, r.err)
			}
		})
	}
}

func TestPTYPlainPageDoesNotSwitchScreens(t *testing.T) {
	for _, tc := range []struct {
		name    string
		environ []string
		plain   bool
	}{
		{name: "--plain", environ: pageEnv, plain: true},
		{name: "TERM=dumb", environ: []string{"TERM=dumb"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := sizedPTY(t, 80, 24)
			before := *termios(t, p.tty)
			r := <-startPageIn(p, p.tty, tc.environ, tc.plain, samplePage(), nil)
			if !errors.Is(r.err, errPlainPage) {
				t.Fatalf("showPage() error = %v, want errPlainPage", r.err)
			}
			p.waitFor(t, "<Question>")
			shown := p.output()
			if strings.Contains(shown, "\x1b") {
				t.Errorf("plain page wrote escapes: %q", shown)
			}
			if after := termios(t, p.tty); *after != before {
				t.Errorf("terminal modes changed")
			}
		})
	}
}

func TestPTYRedirectedPageIsPlainLines(t *testing.T) {
	p := sizedPTY(t, 80, 24)
	var out bytes.Buffer
	r := <-startPageIn(p, &out, pageEnv, false, samplePage(), nil)
	if !errors.Is(r.err, errPlainPage) {
		t.Fatalf("showPage() error = %v, want errPlainPage", r.err)
	}
	if strings.Contains(out.String(), "\x1b") || !strings.Contains(out.String(), "<Question>") {
		t.Errorf("redirected page = %q, want plain lines", out.String())
	}
}

// macOS cannot poll /dev/tty, so a page reading it asks in plain lines instead of failing.
func TestPTYPageFallsBackWhenInputCannotBePolled(t *testing.T) {
	if os.Getenv("AIG_PTY_CHILD") == "1" {
		tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
		if err != nil {
			os.Exit(1)
		}
		_, err = showPage(tty, os.Stderr, pageEnv, false, samplePage(), nil)
		_, _ = fmt.Fprintf(os.Stderr, "ended: %v\n", err)
		os.Exit(0)
	}
	if runtime.GOOS != "darwin" {
		t.Skip("/dev/tty can be polled here")
	}
	p := openPTY(t)
	startPTYChild(t, p, "TestPTYPageFallsBackWhenInputCannotBePolled", true)
	p.waitFor(t, "ended: "+errPlainPage.Error())
	if shown := p.output(); strings.Contains(shown, "\x1b[?1049h") ||
		!strings.Contains(shown, "<Question>") {
		t.Errorf("page = %q, want plain lines", shown)
	}
}

// A signal at any point of a page leaves the alternate screen and restores the terminal before exiting 130.
func TestPTYSignalDuringPageRestoresTheTerminalAndExits130(t *testing.T) {
	if os.Getenv("AIG_PTY_CHILD") == "1" {
		res, err := showPage(os.Stdin, os.Stderr, pageEnv, false, samplePage(), nil)
		_, _ = fmt.Fprintf(os.Stderr, "answered %v %v\n", res, err)
		os.Exit(0)
	}
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			p := openPTY(t)
			before := *termios(t, p.ptmx)
			cmd := startPTYChild(t, p, "TestPTYSignalDuringPageRestoresTheTerminalAndExits130", true)
			p.waitFor(t, "<Other choice>")
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			err := cmd.Wait()
			wantExit130(t, err)
			if after := *termios(t, p.ptmx); after != before {
				t.Errorf("modes after %v = %+v, want %+v", sig, after, before)
			}
			p.waitFor(t, "\x1b[?1049l")
			shown := p.output()
			if !strings.Contains(shown, "\x1b[?1049h") || !strings.Contains(shown, "\x1b[?1049l") {
				t.Errorf("alternate screen not entered then left: %q", shown)
			}
			if strings.Contains(shown, "answered") {
				t.Errorf("an interrupted page returned an answer: %q", shown)
			}
		})
	}
}

func TestPTYBackgroundIsAskedOncePerProcess(t *testing.T) {
	resetBackgroundCache()
	t.Cleanup(resetBackgroundCache)
	p := sizedPTY(t, 80, 24)
	done := startPageIn(p, p.tty, bareEnv, false, samplePage(), nil)
	p.waitFor(t, backgroundQuery)
	p.typeKeys(t, lightReply)
	p.waitFor(t, "<Other choice>")
	p.typeKeys(t, "\r")
	if r := <-done; r.err != nil {
		t.Fatal(r.err)
	}
	done = startPageIn(p, p.tty, bareEnv, false, samplePage(), nil)
	p.waitForCount(t, "<Other choice>", 2)
	p.typeKeys(t, "\r")
	if r := <-done; r.err != nil {
		t.Fatal(r.err)
	}
	if n := strings.Count(p.output(), backgroundQuery); n != 1 {
		t.Errorf("terminal asked %d times, want once", n)
	}
}

// A reply that arrives in slow pieces, even after a lone Escape, is one string, not an Escape key that goes back.
func TestPTYSlowSplitReplyIsNotEscape(t *testing.T) {
	for _, tc := range []struct {
		name   string
		pieces []string
		rest   string
	}{
		{"reply in pieces", []string{"\x1b]11;rgb:ffff/"}, "ffff/ffff\x1b\\\r"},
		{"lone Escape then reply", []string{"\x1b", "]11;rgb:ffff/"}, "ffff/ffff\x1b\\\r"},
		{"device attributes reply in pieces", []string{"\x1b[?6"}, "2c\r"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := sizedPTY(t, 80, 24)
			pg := samplePage()
			pg.allowBack = true
			done := startPage(p, p.tty, pg, nil)
			p.waitFor(t, "<Other choice>")
			for i, piece := range tc.pieces {
				if i > 0 {
					time.Sleep(escapeWait / 10)
				}
				p.typeKeys(t, piece)
			}
			select {
			case r := <-done:
				t.Fatalf("page ended on part of a reply: %+v, %v", r.res, r.err)
			case <-time.After(3 * escapeWait):
			}
			p.typeKeys(t, tc.rest)
			if r := <-done; r.err != nil || r.res.choice != 0 {
				t.Fatalf("showPage() = %+v, %v; want the first choice", r.res, r.err)
			}
		})
	}
}

func TestPTYFlushInputDiscardsUnreadInput(t *testing.T) {
	p := sizedPTY(t, 80, 24)
	p.typeKeys(t, "late reply")
	if !p.inputPending(t, time.Second) {
		t.Fatal("typed input not readable")
	}
	flushInput(int(p.tty.Fd()))
	if p.inputPending(t, 50*time.Millisecond) {
		t.Error("input still pending after flush")
	}
}

// The terminal answers after the page has closed on an Enter typed ahead; the reply must not stay in the input.
func TestPTYLateBackgroundReplyIsNotLeftInInput(t *testing.T) {
	resetBackgroundCache()
	t.Cleanup(resetBackgroundCache)
	p := sizedPTY(t, 80, 24)
	done := startPageIn(p, p.tty, bareEnv, false, samplePage(), nil)
	p.waitFor(t, backgroundQuery)
	p.typeKeys(t, "\r")
	time.Sleep(replyWait + replyWait/3)
	p.typeKeys(t, lightReply+"\x1b[?62c")
	if r := <-done; r.err != nil || r.res.choice != 0 {
		t.Fatalf("showPage() = %+v, %v; want the first choice", r.res, r.err)
	}
	if p.inputPending(t, 100*time.Millisecond) {
		t.Error("late reply left in the input")
	}
}

// A reply that comes late but while the page is open is read by the page, so closing must not wait for it or
// swallow a key typed right after.
func TestPTYLateBackgroundReplyDuringPageDoesNotEatKeyAfterClose(t *testing.T) {
	resetBackgroundCache()
	t.Cleanup(resetBackgroundCache)
	p := sizedPTY(t, 80, 24)
	done := startPageIn(p, p.tty, bareEnv, false, samplePage(), nil)
	p.waitFor(t, backgroundQuery)
	p.waitFor(t, "<Other choice>")
	p.typeKeys(t, lightReply+"\x1b[?62c")
	time.Sleep(100 * time.Millisecond)
	enter := time.Now()
	p.typeKeys(t, "\r")
	p.waitFor(t, "\x1b[?1049l")
	if d := time.Since(enter); d >= replyWait {
		t.Errorf("page took %v to close; it waited for a reply it had already read", d)
	}
	p.typeKeys(t, "y")
	if r := <-done; r.err != nil || r.res.choice != 0 {
		t.Fatalf("showPage() = %+v, %v; want the first choice", r.res, r.err)
	}
	if !p.inputPending(t, 200*time.Millisecond) {
		t.Fatal("key typed after close was thrown away")
	}
	buf := make([]byte, 8)
	if n, _ := p.tty.Read(buf); string(buf[:n]) != "y" {
		t.Errorf("read %q after close, want %q", buf[:n], "y")
	}
}

// A signal while the colour question is open or after it timed out must not leave a reply that arrives just
// later for the shell. The child is not a session leader, so the pty survives its exit as under a shell.
func TestPTYLateBackgroundReplyAfterSignalIsNotLeftForShell(t *testing.T) {
	if os.Getenv("AIG_PTY_CHILD") == "1" {
		_, _ = showPage(os.Stdin, os.Stderr, bareEnv, false, samplePage(), nil)
		os.Exit(0)
	}
	for _, tc := range []struct{ name, waitFor string }{
		{"while asking", backgroundQuery},
		{"on page with question unanswered", "<Other choice>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := openPTY(t)
			cmd := startPTYChild(t, p, "TestPTYLateBackgroundReplyAfterSignalIsNotLeftForShell", false)
			p.waitFor(t, tc.waitFor)
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond)
			p.typeKeys(t, lightReply+"\x1b[?62c")
			wantExit130(t, cmd.Wait())
			if p.inputPending(t, 100*time.Millisecond) {
				t.Error("late reply left for the shell")
			}
			if strings.Contains(p.output(), "11;rgb") {
				t.Error("late reply echoed on screen")
			}
		})
	}
}

func TestPTYResizeUnplacesKittyLogoThatNoLongerFits(t *testing.T) {
	p := sizedPTY(t, 80, 30)
	env := []string{"TERM=xterm-kitty", "COLORTERM=truecolor", "COLORFGBG=15;0"}
	done := startPageIn(p, p.tty, env, false, samplePage(), nil)
	p.waitFor(t, "<Other choice>")
	if err := pty.Setsize(p.ptmx, &pty.Winsize{Cols: 80, Rows: 6}); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGWINCH); err != nil {
		t.Fatal(err)
	}
	p.waitForCount(t, kittyUnplace, 2)
	p.typeKeys(t, "\r")
	if r := <-done; r.err != nil {
		t.Fatal(r.err)
	}
}
