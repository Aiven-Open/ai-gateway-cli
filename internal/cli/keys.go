// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import "time"

type pageKey int

const (
	keyNone pageKey = iota
	keyUp
	keyDown
	keyBack
	keyPageUp
	keyPageDown
	keyEnter
	keySpace
	keyEscape
	keyInterrupt
	keyEnd
)

// maxEscape is the longest escape sequence taken for one; a longer one is a runaway and cancels.
const maxEscape = 64

// escapeWait is how long a lone Escape waits for the rest of a sequence before it counts as the key.
const escapeWait = 100 * time.Millisecond

// loneEscape times a lone Escape that may start a longer key: keep starts it once and keeps it while bytes
// arrive, clear ends it when the key is complete, and expired reports the time ran out, so it counts as Escape.
type loneEscape struct{ from, at time.Time }

func (e *loneEscape) keep(wait time.Duration) {
	if e.from.IsZero() {
		e.from = time.Now()
	}
	e.at = e.from.Add(wait)
}

func (e *loneEscape) clear() { *e = loneEscape{} }

// deadline is when it runs out, or the zero time when no Escape waits.
func (e *loneEscape) deadline() time.Time { return e.at }

func (e *loneEscape) expired() bool { return !e.at.IsZero() && time.Now().After(e.at) }

// decodeEscape decodes the key sequence at the start of b, which begins with Escape, and how many bytes it took.
// partial is a sequence still arriving. Select lists and pages share it and differ only in what they do with the
// keys; Escape twice reports keyEscape with n == 2, Escape then another byte with n == 1.
func decodeEscape(b []byte) (k pageKey, n int, partial bool) {
	switch {
	case len(b) == 1:
		return keyNone, 0, true
	case b[1] == 0x1b:
		return keyEscape, 2, false
	case b[1] == 0x04:
		return keyEnd, 2, false
	case b[1] != '[' && b[1] != 'O':
		return keyEscape, 1, false
	}
	i := 2
	for i < len(b) && b[i] >= 0x20 && b[i] <= 0x3f {
		i++
	}
	switch {
	case i == len(b) && i >= maxEscape:
		return keyInterrupt, len(b), false
	case i == len(b):
		return keyNone, 0, true
	case b[i] == 0x04:
		return keyEnd, i + 1, false
	case b[i] < 0x40 || b[i] > 0x7e:
		return keyInterrupt, i, false
	}
	switch string(b[2 : i+1]) {
	case "5~":
		return keyPageUp, i + 1, false
	case "6~":
		return keyPageDown, i + 1, false
	}
	switch b[i] {
	case 'A':
		return keyUp, i + 1, false
	case 'B':
		return keyDown, i + 1, false
	case 'Z':
		return keyBack, i + 1, false
	}
	return keyNone, i + 1, false
}
