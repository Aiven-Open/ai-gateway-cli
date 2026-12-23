// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"bytes"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type colorDepth int

const (
	noColor colorDepth = iota
	color16
	color256
	trueColor
)

type background int

const (
	bgUnknown background = iota
	bgDark
	bgLight
)

type imageProtocol int

const (
	noImages imageProtocol = iota
	// itermImages is the OSC 1337 inline file of iTerm2 and WezTerm.
	itermImages
	// kittyImages is the APC G graphics protocol of kitty and Ghostty.
	kittyImages
)

// profile is what one terminal can show. Every screen part draws from it, each with its own fallback per missing
// capability, so no screen checks the terminal itself.
type profile struct {
	// plain is --plain, NO_COLOR, TERM=dumb or a stream that is not a terminal: plain lines, no screen of its own.
	plain  bool
	depth  colorDepth
	images imageProtocol
	bg     background
	utf8   bool
}

// profileOf reads a terminal's capabilities from its environment. bg comes from backgroundOf or the terminal's reply to a query.
func profileOf(environ []string, tty, plain bool, bg background) profile {
	env := envMap(environ)
	if plain || !tty || plainRequested(environ) {
		return profile{plain: true}
	}
	p := profile{depth: color16, bg: bg, utf8: utf8Locale(environ), images: imagesOf(env)}
	switch ct := strings.ToLower(env["COLORTERM"]); {
	case ct == "truecolor" || ct == "24bit":
		p.depth = trueColor
	case strings.Contains(env["TERM"], "256color"):
		p.depth = color256
	}
	return p
}

// imagesOf picks the image escape. A terminal started from another's shell inherits its variables, KITTY_WINDOW_ID
// included, so TERM decides first; tmux and screen pass neither escape through.
func imagesOf(env map[string]string) imageProtocol {
	term, program := env["TERM"], env["TERM_PROGRAM"]
	switch {
	case env["TMUX"] != "" || strings.HasPrefix(term, "screen") || strings.HasPrefix(term, "tmux"):
		return noImages
	case term == "xterm-kitty" || program == "ghostty":
		return kittyImages
	case program == "iTerm.app" || program == "WezTerm":
		return itermImages
	case program == "" && env["KITTY_WINDOW_ID"] != "":
		return kittyImages
	}
	return noImages
}

// brand reports whether the brand colours show: only on a canvas the page paints itself, which needs 256 colours
// and a dark background. Elsewhere the terminal's own palette is used, so text stays readable on any theme.
func (p profile) brand() bool { return !p.plain && p.depth >= color256 && p.bg == bgDark }

// showsLogo reports whether the white logo image can be shown: an image protocol on a dark background.
func (p profile) showsLogo() bool { return !p.plain && p.images != noImages && p.bg == bgDark }

// backgroundOf reads COLORFGBG ("fg;bg" or "fg;default;bg"), which rxvt, Konsole and others set.
func backgroundOf(env map[string]string) background {
	v := env["COLORFGBG"]
	if v == "" {
		return bgUnknown
	}
	parts := strings.Split(v, ";")
	n, err := strconv.Atoi(parts[len(parts)-1])
	switch {
	case err != nil:
		return bgUnknown
	case n == 7 || n >= 9 && n <= 15:
		return bgLight
	}
	return bgDark
}

// backgroundQuery asks the terminal for its background colour (OSC 11), then for its device attributes. Terminals
// answer in order, so the attributes reply marks the end of whatever answer the colour question gets.
const backgroundQuery = "\x1b]11;?\x1b\\" + "\x1b[c"

// asked remembers the terminal's answer for the life of the process, so only the first page sends the query.
var asked struct {
	sync.Mutex
	done bool
	bg   background
}

// resetBackgroundCache forgets the answer; tests only.
func resetBackgroundCache() {
	asked.Lock()
	defer asked.Unlock()
	asked.done, asked.bg = false, bgUnknown
}

// queryBackground is askBackground once per process. unanswered reports a query whose end marker has not arrived,
// so a reply may still come and must be drained from the input before the terminal is restored.
func queryBackground(
	fd int,
	in io.Reader,
	out io.Writer,
) (bg background, typed []byte, unanswered bool) {
	asked.Lock()
	defer asked.Unlock()
	if asked.done {
		return asked.bg, nil, false
	}
	bg, typed, unanswered = askBackground(fd, in, out)
	asked.done, asked.bg = true, bg
	return bg, typed, unanswered
}

// replyWait bounds each wait for a terminal's answer to backgroundQuery.
const replyWait = 150 * time.Millisecond

// deviceReply finds the attributes reply "ESC [ ? params c" in b and returns where it starts and its length.
func deviceReply(b []byte) (int, int) {
	for from := 0; ; {
		i := bytes.Index(b[from:], []byte("\x1b[?"))
		if i < 0 {
			return -1, 0
		}
		i += from
		j := i + 3
		for j < len(b) && (b[j] >= '0' && b[j] <= '9' || b[j] == ';') {
			j++
		}
		if j < len(b) && b[j] == 'c' {
			return i, j + 1 - i
		}
		from = i + 1
	}
}

// readReplies reads input until the attributes reply arrives or replyWait passes. It returns what it read and where
// the reply starts and its length; i < 0 when it did not come. fd must be in raw mode.
func readReplies(fd int, in io.Reader) (got []byte, i, n int) {
	buf := make([]byte, 64)
	deadline := time.Now().Add(replyWait)
	for {
		if i, n = deviceReply(got); i >= 0 {
			return got, i, n
		}
		chunk, timedOut, err := readInput(fd, in, buf, deadline)
		got = append(got, chunk...)
		if err != nil || timedOut {
			return got, -1, 0
		}
	}
}

// askBackground sends the query and reads the reply for up to replyWait, wherever it falls among the input,
// returning the bytes before and after it as keys. unanswered reports that the attributes reply did not arrive.
// fd must be in raw mode.
func askBackground(
	fd int,
	in io.Reader,
	out io.Writer,
) (bg background, typed []byte, unanswered bool) {
	if _, err := io.WriteString(out, backgroundQuery); err != nil {
		return bgUnknown, nil, false
	}
	got, i, n := readReplies(fd, in)
	if i < 0 {
		bg, rest := takeBackground(got)
		return bg, rest, true
	}
	bg, rest := takeBackground(slices.Concat(got[:i], got[i+n:]))
	return bg, rest, false
}

// takeBackground parses the colour reply out of got and returns it with the other bytes.
func takeBackground(got []byte) (background, []byte) {
	if i := bytes.Index(got, []byte("\x1b]11;")); i >= 0 {
		if bg, n := parseBackgroundReply(got[i:]); bg != bgUnknown {
			return bg, slices.Concat(got[:i], got[i+n:])
		}
	}
	return bgUnknown, got
}

// parseBackgroundReply reads "ESC ] 11 ; rgb:R/G/B" ended by BEL or ST at the start of b, each component 1 to 4
// hex digits, and returns how many bytes it took.
func parseBackgroundReply(b []byte) (background, int) {
	const head = "\x1b]11;rgb:"
	if !bytes.HasPrefix(b, []byte(head)) {
		return bgUnknown, 0
	}
	end, term := bytes.IndexByte(b, '\a'), 1
	if st := bytes.Index(b, []byte("\x1b\\")); st >= 0 && (end < 0 || st < end) {
		end, term = st, 2
	}
	if end < 0 {
		return bgUnknown, 0
	}
	parts := strings.Split(string(b[len(head):end]), "/")
	if len(parts) != 3 {
		return bgUnknown, 0
	}
	var lum float64
	for i, weight := range []float64{0.299, 0.587, 0.114} {
		v, err := strconv.ParseUint(parts[i], 16, 16)
		if err != nil || parts[i] == "" || len(parts[i]) > 4 {
			return bgUnknown, 0
		}
		lum += weight * float64(v) / float64(uint64(1)<<(4*len(parts[i]))-1)
	}
	if lum < 0.5 {
		return bgDark, end + term
	}
	return bgLight, end + term
}
