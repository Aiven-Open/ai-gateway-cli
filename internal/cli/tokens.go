// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"fmt"
	"strings"
)

// tone names a colour of the screen template. Values are the Aiven brand's, from the design's boards.
type tone int

const (
	tokNone tone = iota
	tokCanvas
	tokPanel
	tokText
	tokMuted
	tokAccent
	tokLink
	tokRule
	// tokTint is the highlighted row: accent at 12% over the panel.
	tokTint
	// tokTagFill is a tag's background: link at 16% over the panel.
	tokTagFill
)

type rgb [3]uint8

var brandColors = [...]rgb{
	tokCanvas:  {0x05, 0x08, 0x0F},
	tokPanel:   {0x11, 0x15, 0x1F},
	tokText:    {0xFF, 0xFF, 0xFF},
	tokMuted:   {0x9A, 0xA1, 0xAF},
	tokAccent:  {0x5F, 0xFA, 0x74},
	tokLink:    {0x2E, 0xD0, 0xCD},
	tokRule:    {0x2B, 0x32, 0x42},
	tokTint:    {0x1A, 0x30, 0x29},
	tokTagFill: {0x16, 0x33, 0x3B},
}

// ansi16 are the foregrounds without the brand: the terminal's own palette, which follows its theme.
var ansi16 = [...]string{
	tokText: "39", tokMuted: dim, tokAccent: green, tokLink: cyan, tokRule: dim,
}

// fgCode is the SGR parameters for t as a foreground, or "" where the profile has no colour.
func (p profile) fgCode(t tone) string {
	switch {
	case p.plain || t == tokNone:
		return ""
	case p.brand():
		return "38;" + p.color(t)
	case int(t) < len(ansi16):
		return ansi16[t]
	}
	return ""
}

// bgCode is the SGR parameters for t as a background; backgrounds are only painted with the brand.
func (p profile) bgCode(t tone) string {
	if !p.brand() || t == tokNone {
		return ""
	}
	return "48;" + p.color(t)
}

func (p profile) color(t tone) string {
	c := brandColors[t]
	if p.depth == trueColor {
		return fmt.Sprintf("2;%d;%d;%d", c[0], c[1], c[2])
	}
	return fmt.Sprintf("5;%d", nearest256(c))
}

// nearest256 is the xterm 256-colour index closest to c: the 6x6x6 cube or the grey ramp.
func nearest256(c rgb) int {
	levels := []int{0, 95, 135, 175, 215, 255}
	best, bestDist := 16, -1
	try := func(i int, r, g, b int) {
		d := (r-int(c[0]))*(r-int(c[0])) + (g-int(c[1]))*(g-int(c[1])) + (b-int(c[2]))*(b-int(c[2]))
		if bestDist < 0 || d < bestDist {
			best, bestDist = i, d
		}
	}
	for i := range 216 {
		try(16+i, levels[i/36], levels[i/6%6], levels[i%6])
	}
	for i := range 24 {
		v := 8 + 10*i
		try(232+i, v, v, v)
	}
	return best
}

// marks are the template's glyphs; each has an ASCII stand-in for terminals without UTF-8.
type marks struct {
	cursor, ok, fail, picked, unpicked, status, group, star string
	command, dot, rule, ellipsis, keys, edge, down          string
}

// Shared glyphs come from theme.go's sets; only the template's own marks are literals here.
var utf8Marks = marks{
	cursor:   "›",
	ok:       utf8Glyphs.ok,
	fail:     utf8Glyphs.fail,
	picked:   "◉",
	unpicked: "○",
	status:   "●",
	group:    utf8Glyphs.active,
	star:     "★",
	command:  utf8Glyphs.cursor,
	dot:      utf8Glyphs.dot,
	rule:     "─",
	ellipsis: utf8Glyphs.ellipsis,
	keys:     utf8Glyphs.up + utf8Glyphs.down,
	edge:     "▌",
	down:     utf8Glyphs.down,
}

var asciiMarks = marks{
	cursor: asciiGlyphs.cursor, ok: asciiGlyphs.ok, fail: asciiGlyphs.fail, picked: "[x]",
	unpicked: "[ ]", status: "*", group: asciiGlyphs.active, star: "*", command: "$",
	dot: asciiGlyphs.dot, rule: "-", ellipsis: asciiGlyphs.ellipsis, edge: "|",
	keys: asciiGlyphs.up + asciiGlyphs.down, down: asciiGlyphs.down,
}

// asciiKeys maps the arrow glyphs a hint names its key with to their ASCII stand-ins.
var asciiKeys = strings.NewReplacer(
	utf8Marks.keys, asciiMarks.keys, "←→", "<>", utf8Glyphs.up, asciiGlyphs.up,
	utf8Glyphs.down, asciiGlyphs.down, "←", "<", "→", ">",
)

// key is a hint's key as these marks show it.
func (m marks) key(s string) string {
	if m == asciiMarks {
		return asciiKeys.Replace(s)
	}
	return s
}

// marks is ASCII in plain mode, as the rest of the CLI is there.
func (p profile) marks() marks {
	if p.utf8 && !p.plain {
		return utf8Marks
	}
	return asciiMarks
}
