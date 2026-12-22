// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import "testing"

func TestProfileByTerminal(t *testing.T) {
	tests := []struct {
		name    string
		environ []string
		tty     bool
		plain   bool
		want    profile
	}{
		{
			name:    "iTerm2",
			environ: []string{"TERM_PROGRAM=iTerm.app", "TERM=xterm-256color", "COLORTERM=truecolor"},
			tty:     true,
			want:    profile{depth: trueColor, images: itermImages, utf8: true},
		},
		{
			name:    "WezTerm",
			environ: []string{"TERM_PROGRAM=WezTerm", "TERM=xterm-256color", "COLORTERM=truecolor"},
			tty:     true,
			want:    profile{depth: trueColor, images: itermImages, utf8: true},
		},
		{
			name:    "kitty",
			environ: []string{"TERM=xterm-kitty", "COLORTERM=truecolor"},
			tty:     true,
			want:    profile{depth: trueColor, images: kittyImages, utf8: true},
		},
		{
			name:    "Ghostty",
			environ: []string{"TERM_PROGRAM=ghostty", "TERM=xterm-ghostty", "COLORTERM=truecolor"},
			tty:     true,
			want:    profile{depth: trueColor, images: kittyImages, utf8: true},
		},
		{
			name:    "Terminal.app",
			environ: []string{"TERM_PROGRAM=Apple_Terminal", "TERM=xterm-256color"},
			tty:     true,
			want:    profile{depth: color256, utf8: true},
		},
		{
			name:    "plain xterm",
			environ: []string{"TERM=xterm"},
			tty:     true,
			want:    profile{depth: color16, utf8: true},
		},
		{
			name: "tmux inside iTerm2",
			environ: []string{
				"TERM_PROGRAM=iTerm.app", "TERM=tmux-256color", "COLORTERM=truecolor", "TMUX=/tmp/tmux",
			},
			tty:  true,
			want: profile{depth: trueColor, utf8: true},
		},
		{
			name:    "NO_COLOR is plain",
			environ: []string{"TERM_PROGRAM=iTerm.app", "COLORTERM=truecolor", "NO_COLOR=1"},
			tty:     true,
			want:    profile{plain: true},
		},
		{
			name:    "C locale",
			environ: []string{"TERM=xterm-256color", "LANG=C"},
			tty:     true,
			want:    profile{depth: color256},
		},
		{name: "TERM=dumb", environ: []string{"TERM=dumb"}, tty: true, want: profile{plain: true}},
		{
			name:    "--plain",
			environ: []string{"TERM_PROGRAM=iTerm.app"},
			tty:     true,
			plain:   true,
			want:    profile{plain: true},
		},
		{name: "not a terminal", environ: []string{"TERM_PROGRAM=iTerm.app"}, want: profile{plain: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := profileOf(tt.environ, tt.tty, tt.plain, bgUnknown)
			if got != tt.want {
				t.Fatalf("profileOf() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestBackgroundFromEnvironmentAndReply(t *testing.T) {
	if got := backgroundOf(map[string]string{"COLORFGBG": "15;0"}); got != bgDark {
		t.Errorf("COLORFGBG=15;0 is %v, want dark", got)
	}
	if got := backgroundOf(map[string]string{"COLORFGBG": "0;default;15"}); got != bgLight {
		t.Errorf("COLORFGBG=0;default;15 is %v, want light", got)
	}
	if got := backgroundOf(nil); got != bgUnknown {
		t.Errorf("no COLORFGBG is %v, want unknown", got)
	}
	replies := []struct {
		reply string
		want  background
	}{
		{"\x1b]11;rgb:0505/0808/0f0f\x1b\\", bgDark},
		{"\x1b]11;rgb:ff/ff/ff\a", bgLight},
		{"\x1b]11;rgb:1e1e/1e1e/1e1e\a", bgDark},
		{"garbage", bgUnknown},
	}
	for _, r := range replies {
		got, n := parseBackgroundReply([]byte(r.reply + "rest"))
		if got != r.want {
			t.Errorf("reply %q is %v, want %v", r.reply, got, r.want)
		}
		if r.want != bgUnknown && n != len(r.reply) {
			t.Errorf("reply %q used %d bytes, want %d", r.reply, n, len(r.reply))
		}
	}
}
