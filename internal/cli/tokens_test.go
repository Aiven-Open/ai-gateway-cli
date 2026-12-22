// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import "testing"

func TestTokensResolvePerProfile(t *testing.T) {
	want256 := map[tone]int{
		tokCanvas:  232,
		tokPanel:   233,
		tokText:    231,
		tokMuted:   248,
		tokAccent:  84,
		tokLink:    44,
		tokRule:    236,
		tokTint:    235,
		tokTagFill: 236,
	}
	for tok, idx := range want256 {
		if got := nearest256(brandColors[tok]); got != idx {
			t.Errorf("nearest256(%v) = %d, want %d", tok, got, idx)
		}
	}
	dark := func(d colorDepth) profile { return profile{depth: d, bg: bgDark, utf8: true} }
	cases := []struct {
		name string
		p    profile
		fg   string
		bg   string
	}{
		{"true colour", dark(trueColor), "38;2;95;250;116", "48;2;17;21;31"},
		{"256 colours", dark(color256), "38;5;84", "48;5;233"},
		{"16 colours", dark(color16), "32", ""},
		{"light background", profile{depth: trueColor, bg: bgLight}, "32", ""},
		{"plain", profile{plain: true}, "", ""},
	}
	for _, c := range cases {
		if got := c.p.fgCode(tokAccent); got != c.fg {
			t.Errorf("%s: accent foreground = %q, want %q", c.name, got, c.fg)
		}
		if got := c.p.bgCode(tokPanel); got != c.bg {
			t.Errorf("%s: panel background = %q, want %q", c.name, got, c.bg)
		}
	}
}

func TestGlyphsFallBackToASCII(t *testing.T) {
	m := profile{depth: trueColor}.marks()
	if m.cursor != ">" || m.ok != "+" || m.picked != "[x]" || m.unpicked != "[ ]" || m.edge != "|" {
		t.Fatalf("ASCII marks = %+v", m)
	}
	if m := (profile{plain: true, utf8: true}).marks(); m.cursor != ">" {
		t.Fatalf("plain mode cursor = %q, want ASCII", m.cursor)
	}
}
