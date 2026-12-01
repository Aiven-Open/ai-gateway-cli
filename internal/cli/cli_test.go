// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"bytes"
	"cmp"
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/cli"
	"github.com/aiven-open/ai-gateway-cli/internal/config"
)

type result struct {
	code           int
	stdout, stderr string
}

func run(t *testing.T, args ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	deps := cli.Deps{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb}
	code := cli.Run(context.Background(), args, config.Env{BaseURL: "https://gw.test"}, deps)
	return result{code, out.String(), errb.String()}
}

func TestHelpExitsZero(t *testing.T) {
	for _, arg := range []string{"help", "-h", "--help"} {
		t.Run(arg, func(t *testing.T) {
			r := run(t, arg)
			if r.code != 0 {
				t.Fatalf("exit code = %d, want 0", r.code)
			}
			if !strings.HasPrefix(r.stdout, "usage: aiven-ai-gateway <command> [args]\n") {
				t.Fatalf("stdout = %q, want usage", r.stdout)
			}
		})
	}
}

func TestNoArgsPrintsHelpExitsZero(t *testing.T) {
	r := run(t)
	if r.code != 0 {
		t.Fatalf("exit code = %d, want 0", r.code)
	}
	if !strings.HasPrefix(r.stdout, "usage: aiven-ai-gateway <command> [args]\n") {
		t.Fatalf("stdout = %q, want usage", r.stdout)
	}
	if r.stderr != "" {
		t.Fatalf("stderr = %q, want empty", r.stderr)
	}
}

func TestUnknownCommand(t *testing.T) {
	r := run(t, "frobnicate", "--x")
	if r.code != 1 {
		t.Fatalf("exit code = %d, want 1", r.code)
	}
	if r.stderr != "aiven-ai-gateway: unknown command. Run: aiven-ai-gateway --help\n" {
		t.Fatalf("stderr = %q", r.stderr)
	}
	if r.stdout != "" {
		t.Fatalf("stdout = %q, want empty", r.stdout)
	}
}

func TestUsageListsEveryCommand(t *testing.T) {
	r := run(t, "help")
	for _, cmd := range []string{"login", "setup", "launch", "models", "logout", "claude", "omp", "codex", "pi", "opencode"} {
		if !strings.Contains(r.stdout, cmd) {
			t.Errorf("usage lacks %q:\n%s", cmd, r.stdout)
		}
	}
}

func TestVersionPrintsBuildInfo(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		build cli.Build
		want  string
	}{
		{
			name:  "release build with commit and date",
			build: cli.Build{Version: "0.1.0-rc.1", Commit: "abc1234", Date: "2026-10-15T18:08:57Z"},
			want:  "aiven-ai-gateway 0.1.0-rc.1 (commit abc1234, built 2026-10-15T18:08:57Z)\n",
		},
		{
			name:  "module zip build with default sentinels",
			build: cli.Build{Version: "0.2.0", Commit: "none", Date: "unknown"},
			want:  "aiven-ai-gateway 0.2.0\n",
		},
		{
			name:  "bare version without vcs metadata",
			build: cli.Build{Version: "0.2.0"},
			want:  "aiven-ai-gateway 0.2.0\n",
		},
		{
			name:  "pseudo-version without vcs metadata",
			build: cli.Build{Version: "0.0.0-20261110135510-9f344f7f3132", Commit: "none", Date: "unknown"},
			want:  "aiven-ai-gateway 0.0.0-20261110135510-9f344f7f3132\n",
		},
		{
			name:  "commit only",
			build: cli.Build{Version: "dev", Commit: "abc1234", Date: "unknown"},
			want:  "aiven-ai-gateway dev (commit abc1234)\n",
		},
		{
			name:  "date only",
			build: cli.Build{Version: "dev", Commit: "none", Date: "2026-10-15T18:08:57Z"},
			want:  "aiven-ai-gateway dev (built 2026-10-15T18:08:57Z)\n",
		},
	}
	for _, arg := range []string{"version", "--version"} {
		t.Run(arg, func(t *testing.T) {
			t.Parallel()
			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					var out bytes.Buffer
					deps := cli.Deps{Stdout: &out, Build: tc.build}
					code := cli.Run(context.Background(), []string{arg}, config.Env{}, deps)
					if code != 0 || out.String() != tc.want {
						t.Fatalf("code = %d, stdout = %q, want 0, %q", code, out.String(), tc.want)
					}
				})
			}
		})
	}
}

// Arguments the launcher does not take are refused before configuration or credentials are read, without echoing them.
func TestMalformedInvocationsAreRefusedWithoutEcho(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"login", "sk-pasted"}, "login: unexpected argument. Run: aiven-ai-gateway --help"},
		{[]string{"logout", "now"}, "logout: unexpected argument. Run: aiven-ai-gateway --help"},
		{[]string{"models", "--all"}, "models: unexpected argument. Run: aiven-ai-gateway --help"},
		{[]string{"launch", "unknown-tool"}, "launch: pass launcher flags before one harness, or put native arguments after -- when picking a harness. Run: aiven-ai-gateway launch --help"},
		{[]string{"launch", "--model", "x"}, "launch: pass launcher flags before one harness, or put native arguments after -- when picking a harness. Run: aiven-ai-gateway launch --help"},
		{[]string{"launch", "--key=sk-pasted", "claude"}, "launch: pass launcher flags before one harness, or put native arguments after -- when picking a harness. Run: aiven-ai-gateway launch --help"},
		{[]string{"launch"}, "launch: a harness is required without a terminal"},
		{[]string{"setup", "pi", "codex"}, "setup: unexpected argument. Run: aiven-ai-gateway setup --help"},
		{[]string{"setup", "--key=sk-pasted"}, "do not pass API keys on the command line; use --key-stdin or interactive prompt"},
		{[]string{"setup", "--key", "sk-pasted"}, "do not pass API keys on the command line; use --key-stdin or interactive prompt"},
		{[]string{"setup"}, "setup: a harness is required without a terminal; use login for credential-only input"},
		{[]string{"sk-pasted"}, "unknown command. Run: aiven-ai-gateway --help"},
		{[]string{"connect", "claude", "sk-pasted"}, "connect was removed. Run: aiven-ai-gateway setup <harness>"},
		{[]string{"omp", "init", "-h"}, "omp init was removed; existing project files are left as they are. Run: aiven-ai-gateway setup omp"},
	} {
		var out, errb bytes.Buffer
		handled, code := cli.Informational(tc.args, nil, cli.Deps{Stdout: &out, Stderr: &errb})
		if !handled || code != 1 || out.Len() != 0 || errb.String() != "aiven-ai-gateway: "+tc.want+"\n" {
			t.Errorf(
				"%q: handled %v, exit %d, stdout %q, stderr %q",
				tc.args,
				handled,
				code,
				out.String(),
				errb.String(),
			)
		}
	}
	for _, args := range [][]string{
		{"--version"},
		{"version"},
		{"claude", "--help"},
		{"codex", "sk-pasted"},
		{"launch", "pi", "--", "--help"},
		{"launch", "pi", "--help"},
		{"launch", "claude", "--dangerously-skip-permissions"},
		{"setup", "pi"},
		{"login"},
	} {
		var out, errb bytes.Buffer
		if handled, _ := cli.Informational(
			args,
			nil,
			cli.Deps{Stdout: &out, Stderr: &errb},
		); handled ||
			out.Len()+errb.Len() != 0 {
			t.Errorf("%q: handled before dispatch: stdout %q, stderr %q", args, out.String(), errb.String())
		}
	}
}

func TestCommandNameFollowsInvocation(t *testing.T) {
	for _, tc := range []struct {
		argv0   string
		environ []string
		want    string
	}{
		{"/opt/homebrew/bin/avn-aig", nil, "avn-aig"},
		{`C:\npm\AVN-AIG.EXE`, nil, "avn-aig"},
		{"/Users/x/go/bin/aiven-ai-gateway", nil, "aiven-ai-gateway"},
		{"avn-aig-old", nil, "aiven-ai-gateway"},
		{"/n/bin/aiven-ai-gateway", []string{cli.InvokedAsVar + "=avn-aig"}, "avn-aig"},
		{"/n/bin/aiven-ai-gateway", []string{cli.InvokedAsVar + "=npx"}, "npx -p @aivenio/ai-gateway avn-aig"},
		{"/n/bin/avn-aig", []string{cli.InvokedAsVar + "=rm -rf ~"}, "avn-aig"},
		{"/n/bin/avn-aig", []string{cli.InvokedAsVar + "=aiven-ai-gateway"}, "aiven-ai-gateway"},
		{"/n/bin/aiven-ai-gateway", []string{cli.InvokedAsVar + "=ai-gateway"}, "aiven-ai-gateway"},
	} {
		if got := cli.CommandName(tc.argv0, tc.environ); got != tc.want {
			t.Errorf("CommandName(%q, %q) = %q, want %q", tc.argv0, tc.environ, got, tc.want)
		}
	}
}

func TestHintsUseInvokedCommand(t *testing.T) {
	for _, command := range []string{"", "avn-aig", "ai-gateway", "npx @aivenio/ai-gateway"} {
		want := cmp.Or(command, "aiven-ai-gateway")
		var out, errb bytes.Buffer
		cli.Informational(
			[]string{"frobnicate"},
			nil,
			cli.Deps{Stdout: &out, Stderr: &errb, Command: command},
		)
		if got := errb.String(); got != "aiven-ai-gateway: unknown command. Run: "+want+" --help\n" {
			t.Errorf("%q: stderr %q", command, got)
		}
		s := newSession(t, newGatewayDouble(t)).loggedIn(keyValid)
		s.deps.Command = command
		s.runner.missing = []string{"claude"}
		r := s.run("setup", "claude", "--yes")
		if !strings.Contains(r.stderr, "install it, then run "+want+" setup claude") ||
			!strings.Contains(r.stderr, "\n  "+want+" setup claude\n") ||
			command != "" && strings.Contains(r.stderr, "aiven-ai-gateway setup") {
			t.Errorf("%q: stderr %q", command, r.stderr)
		}
	}
}

// A session started through npx must not tell a launcher run inside it to print npx hints.
func TestLaunchKeepsInvocationOutOfSession(t *testing.T) {
	s := newSession(t, newGatewayDouble(t)).loggedIn(keyValid)
	s.env.Environ = append(s.env.Environ, cli.InvokedAsVar+"=npx")
	if r := s.setupAndLaunch("codex"); r.code != 0 {
		t.Fatalf("launch: %s", r.stderr)
	}
	if _, found := s.launched().envVar(cli.InvokedAsVar); found {
		t.Errorf("%s reached the session", cli.InvokedAsVar)
	}
}

// Hints on the launch and login paths come out in the short form, each through its own caller.
func TestErrorPathHintsUseShortName(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*session) *session
		args  []string
		want  string
	}{
		{
			"harness missing",
			func(s *session) *session { s.runner.missing = []string{"claude"}; return s.loggedIn(keyValid) },
			[]string{"launch", "claude"},
			"install it, then run avn-aig setup claude",
		},
		{
			"setup missing",
			func(s *session) *session { return s.loggedIn(keyValid) },
			[]string{"launch", "claude"},
			"Run: avn-aig setup claude",
		},
		{
			"no key stored",
			func(s *session) *session { return s },
			[]string{"models"},
			"no key stored. Run: avn-aig login",
		},
		{
			"login next step",
			func(s *session) *session { return s.stdin(keyValid + "\n") },
			[]string{"login"},
			"avn-aig setup <harness>",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.setup(newSession(t, newGatewayDouble(t)))
			s.deps.Command = "avn-aig"
			r := s.run(tc.args...)
			out := r.stdout + r.stderr
			if !strings.Contains(out, tc.want) || strings.Contains(out, "aiven-ai-gateway setup") ||
				strings.Contains(out, "aiven-ai-gateway login") {
				t.Errorf("exit %d, output %q, want %q", r.code, out, tc.want)
			}
		})
	}
}

// ansiCodes is written apart from the production styling code so that a change there cannot hide a code in the test.
var ansiCodes = regexp.MustCompile("\x1b\\[[0-9;]*m")

// Next-step commands keep the form the person typed on a styled terminal, where the command is also coloured.
func TestStyledHintsUseInvokedForm(t *testing.T) {
	for _, cmd := range []string{"avn-aig", "npx @aivenio/ai-gateway"} {
		for _, tc := range []struct {
			name    string
			prepare func(*session)
			args    []string
			want    string
		}{
			{"start a session", func(*session) {}, []string{"setup", "claude", "--yes"}, "\nStart a session\n  %s claude\n"},
			{
				"setup again after a decline",
				func(s *session) { s.deps.Prompter = &answerPrompter{answer: "n"} },
				[]string{"setup", "codex"},
				"\nConfigure later\n  %s setup codex\n",
			},
			{
				"setup again after an error",
				func(s *session) { s.runner.missing = []string{"codex"} },
				[]string{"setup", "codex", "--yes"},
				"\nNeeds attention\n  %s setup codex\n",
			},
			{"login next step", func(s *session) { s.stdin(keyValid + "\n") }, []string{"login"}, "\n    %s setup <harness>\n"},
		} {
			t.Run(tc.name+" as "+cmd, func(t *testing.T) {
				s := newSession(t, newGatewayDouble(t))
				if tc.args[0] != "login" {
					s.loggedIn(keyValid)
				}
				s.deps.Command = cmd
				s.deps.Term = cli.Terminal{StdoutTTY: true, StderrTTY: true}
				tc.prepare(s)
				r := s.run(tc.args...)
				raw := r.stdout + r.stderr
				if !strings.Contains(raw, "\x1b[") {
					t.Fatalf("output is not styled: %q", raw)
				}
				out := ansiCodes.ReplaceAllString(raw, "")
				if want := strings.Replace(tc.want, "%s", cmd, 1); !strings.Contains(out, want) {
					t.Errorf("exit %d, output %q, want %q", r.code, out, want)
				}
				if strings.Contains(out, "aiven-ai-gateway ") {
					t.Errorf("output %q still names the long command", out)
				}
			})
		}
	}
}

// avn-aig <harness> [native args] is launch <harness> [native args]; flags after the name belong to the tool.
func TestHarnessNameLaunchesLikeLaunch(t *testing.T) {
	g := newGatewayDouble(t)
	for _, tool := range []string{"claude", "codex", "pi", "opencode", "omp"} {
		for _, native := range [][]string{nil, {"--plain"}, {"--help"}, {"--", "resume"}, {"two words", ""}} {
			long, short := newSession(t, g).loggedIn(keyValid), newSession(t, g).loggedIn(keyValid)
			for _, s := range []*session{long, short} {
				if r := s.run("setup", tool, "--yes"); r.code != 0 {
					t.Fatalf("%s setup: %s", tool, r.stderr)
				}
			}
			if r := long.run(append([]string{"launch", tool}, native...)...); r.code != 0 {
				t.Fatalf("launch %s %q: %s", tool, native, r.stderr)
			}
			if r := short.run(append([]string{tool}, native...)...); r.code != 0 {
				t.Fatalf("%s %q: %s", tool, native, r.stderr)
			}
			argv := func(s *session) string {
				return strings.ReplaceAll(strings.Join(s.launched().argv, "\x00"), s.fakeHome, "HOME")
			}
			if got, want := argv(short), argv(long); got != want {
				t.Errorf("%s %q: argv %q, want %q", tool, native, got, want)
			}
		}
	}
}

// The bare command prints the help in a terminal too, and reads no key or configuration.
func TestBareCommandPrintsHelpInTerminal(t *testing.T) {
	g := newGatewayDouble(t)
	s := newSession(t, g)
	s.deps.Prompter = &scriptedPrompter{answers: []string{""}}
	r := s.run()
	if r.code != 0 || !strings.HasPrefix(r.stdout, "usage: aiven-ai-gateway ") || r.stderr != "" ||
		len(s.runner.calls) != 0 || len(g.journal()) != 0 {
		t.Fatalf(
			"exit %d, stdout %q, stderr %q, calls %d",
			r.code,
			r.stdout,
			r.stderr,
			len(s.runner.calls),
		)
	}
}

func TestHelpLeadsWithInvokedCommand(t *testing.T) {
	var out bytes.Buffer
	cli.Informational([]string{"--help"}, nil, cli.Deps{Stdout: &out, Command: "avn-aig"})
	if !strings.HasPrefix(
		out.String(),
		"usage: avn-aig <command> [args]\n\nCommands\n  <harness> [native args]\n",
	) {
		t.Errorf("help starts %q", out.String()[:min(out.Len(), 120)])
	}
}
