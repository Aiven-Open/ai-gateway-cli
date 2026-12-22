// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"
)

var (
	// errInputEnded is end of input where an answer was needed; it never counts as consent.
	errInputEnded = errors.New("no answer: input ended")
	// errCancelled is Esc (when allowBack is false) or Ctrl-C in an inline choice.
	errCancelled = errors.New("cancelled")
	// errBack is Esc or Shift+Tab in an inline choice with allowBack enabled.
	errBack = errors.New("back")
)

// DetectTerminal checks each stream on its own, so a redirected stdout does not change how stderr is drawn.
func DetectTerminal(in, out, errOut *os.File) Terminal {
	width := func(f *os.File) func() int {
		return func() int {
			w, _, err := term.GetSize(int(f.Fd()))
			if err != nil {
				return 0
			}
			return w
		}
	}
	stdinTTY := term.IsTerminal(int(in.Fd()))
	stdoutTTY := term.IsTerminal(int(out.Fd()))
	stderrTTY := term.IsTerminal(int(errOut.Fd()))
	noVT := stderrTTY && !probeConsoleVT(in, errOut)
	stdoutNoVT := stdoutTTY && !probeOutputVT(out)
	return Terminal{
		StdinTTY:    stdinTTY,
		StdoutTTY:   stdoutTTY,
		StderrTTY:   stderrTTY,
		NoVT:        noVT,
		StdoutNoVT:  stdoutNoVT,
		StdoutWidth: width(out),
		StderrWidth: width(errOut),
	}
}

type terminalPrompter struct {
	in     *os.File
	stderr io.Writer
	lines  *bufio.Reader
}

// TerminalPrompter returns a silent prompter when in is a terminal, else nil (stdin is read as a line).
func TerminalPrompter(in *os.File, stderr io.Writer) Prompter {
	if !term.IsTerminal(int(in.Fd())) {
		return nil
	}
	return terminalPrompter{in: in, stderr: stderr, lines: bufio.NewReader(in)}
}

func (p terminalPrompter) ReadSecret(prompt string) (string, error) {
	fd := int(p.in.Fd())
	state, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	defer p.interruptible(fd, state)()
	// Disable echo before inviting a paste, not once the prompt is already showing.
	if err := silence(fd); err != nil {
		return "", err
	}
	defer func() { restoreModes(fd, state) }()
	if _, err := fmt.Fprint(p.stderr, prompt); err != nil {
		return "", err
	}
	b, err := readHidden(fd)
	// Restore before the newline, so it is shown in the mode the next output assumes.
	restoreModes(fd, state)
	_, _ = fmt.Fprintln(p.stderr)
	if errors.Is(err, io.EOF) {
		return "", errInputEnded
	}
	return string(b), err
}

func (p terminalPrompter) ReadLine(prompt string) (string, error) {
	if _, err := fmt.Fprint(p.stderr, prompt); err != nil {
		return "", err
	}
	// A line cut short by end of input still reports io.EOF, so a confirmation never reads it as consent.
	line, err := p.lines.ReadString('\n')
	return strings.TrimRight(line, "\r\n"), err
}

// size queries terminal dimensions from stderr when it is an *os.File TTY (required on Windows where
// STD_INPUT_HANDLE has no screen buffer size), falling back to stdin otherwise.
func (p terminalPrompter) size() (int, int) {
	if f, ok := p.stderr.(*os.File); ok {
		if w, h, err := term.GetSize(int(f.Fd())); err == nil && (w > 0 || h > 0) {
			return w, h
		}
	}
	if p.in != nil {
		if w, h, err := term.GetSize(int(p.in.Fd())); err == nil {
			return w, h
		}
	}
	return 0, 0
}

// Select draws an inline list below the cursor and redraws it in place on each key; nothing switches to the
// alternate screen. The list is erased before returning, so the caller prints the durable outcome.
func (p terminalPrompter) Select(c choice) ([]int, error) {
	fd := int(p.in.Fd())
	cooked, release, err := p.rawMode()
	if err != nil {
		return nil, err
	}
	defer release()
	defer cooked()
	s := newSelectState(c)
	drawn := 0
	write := func(operation, text string) error {
		n, err := io.WriteString(p.stderr, text)
		if err != nil {
			return fmt.Errorf("%s choice: %w", operation, err)
		}
		if n != len(text) {
			return fmt.Errorf("%s choice: %w", operation, io.ErrShortWrite)
		}
		return nil
	}
	erase := func() error {
		if drawn > 0 {
			if err := write("erase", fmt.Sprintf("\r\x1b[%dA\x1b[J", drawn)); err != nil {
				return err
			}
			drawn = 0
		}
		return nil
	}
	draw := func() error {
		width, height := p.size()
		if err := erase(); err != nil {
			return err
		}
		lines := s.render(width, height)
		// Output processing is off in raw mode, so each line ends with an explicit carriage return.
		text := strings.Join(lines, "\r\n") + "\r\n"
		if err := write("draw", text); err != nil {
			return err
		}
		drawn = len(lines)
		return nil
	}
	if err := draw(); err != nil {
		return nil, err
	}
	pending := make([]byte, p.lines.Buffered())
	_, _ = io.ReadFull(p.lines, pending)
	buf := make([]byte, 64)
	var lone loneEscape
	for {
		chunk := pending
		pending = nil
		if len(chunk) == 0 {
			var timedOut bool
			var err error
			chunk, timedOut, err = readInput(fd, p.in, buf, lone.deadline())
			if timedOut {
				if s.handleStandaloneEscape() {
					lone.clear()
					if err := draw(); err != nil {
						return nil, err
					}
					continue
				}
				return nil, errors.Join(s.cancelError(), erase())
			}
			if err != nil {
				return nil, errors.Join(err, erase())
			}
		}
		picked, finished, err := s.keys(chunk)
		if finished {
			if eraseErr := erase(); eraseErr != nil {
				return nil, errors.Join(err, eraseErr)
			}
			return picked, err
		}
		if !s.pendingEscape() {
			lone.clear()
		} else {
			// A fixed suffix window keeps standalone Escape responsive even if a prefix trickles in.
			lone.keep(escapeWait)
		}
		if err := draw(); err != nil {
			return nil, err
		}
	}
}

// rawMode puts the terminal in raw mode with virtual terminal processing on and a signal watcher running. cooked
// restores the modes; release then ends VT processing and the watcher, so a summary can print in between.
func (p terminalPrompter) rawMode() (cooked, release func(), err error) {
	fd := int(p.in.Fd())
	state, err := term.GetState(fd)
	if err != nil {
		return nil, nil, err
	}
	stop := p.interruptible(fd, state)
	restoreVT, ok := enableVT(p.in, p.stderr)
	if !ok {
		stop()
		return nil, nil, errors.New("virtual terminal mode unavailable; use --plain")
	}
	if _, err := term.MakeRaw(fd); err != nil {
		restoreVT()
		stop()
		return nil, nil, err
	}
	return func() { restoreModes(fd, state) }, func() { restoreVT(); stop() }, nil
}

// readInput reads what the terminal sends, waiting at most until deadline unless it is zero. timedOut reports that
// the deadline passed with nothing to read; end of input is errInputEnded.
func readInput(
	fd int,
	in io.Reader,
	buf []byte,
	deadline time.Time,
) (chunk []byte, timedOut bool, err error) {
	if !deadline.IsZero() {
		ready, err := waitChoiceInput(fd, deadline)
		if err != nil || !ready {
			return nil, err == nil, err
		}
	}
	n, err := in.Read(buf)
	switch {
	case n > 0:
		return buf[:n], false, nil
	case errors.Is(err, io.EOF), err == nil:
		return nil, false, errInputEnded
	}
	return nil, false, err
}

// interruptible restores the terminal and exits 130 on SIGINT or SIGTERM until the returned stop runs. A signal
// ends the run before any answer is taken, so an interrupted question never counts as consent. stop waits for the
// watcher, so no goroutine outlives the question.
func (p terminalPrompter) interruptible(fd int, state *term.State) (stop func()) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		select {
		case <-sig:
			restoreModes(fd, state)
			restoreAllVT()
			_, _ = fmt.Fprintln(p.stderr)
			os.Exit(130)
		case <-done:
		}
	}()
	return func() {
		signal.Stop(sig)
		close(done)
		<-finished
	}
}

// restoreModes puts back the modes saved before a question, including the kernel's own pending-input flag.
func restoreModes(fd int, state *term.State) {
	_ = term.Restore(fd, state)
	settle(fd)
}
