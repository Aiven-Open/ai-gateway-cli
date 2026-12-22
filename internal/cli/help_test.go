// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/cli"
)

// plainHelp is the help as a pipe, a file or a plain terminal receives it.
const plainHelp = `usage: aiven-ai-gateway <command> [args]

Commands
  <harness> [native args]
      Start a configured tool, the same as launch <harness>. Arguments after
      the harness name go to the tool unchanged.
  setup [harness] [--key-stdin] [-y|--yes] [--plain]
      Check a key, choose models, preview and approve changes, then save and write.
      List models; send one minimal request per configured protocol and model.
      These basic checks may incur usage; they do not test native tool requests.
      Never starts a session. Without a harness, a terminal offers installed tools.
      Interactive steps support Esc / Shift+Tab to go back before saving.
      Interactive setup sets Aiven as default; --yes leaves tool defaults unchanged.
      Claude Code takes Claude models plus up to five models from other vendors.
  setup [harness] --idp --profile <name> [--project <uuid>] [-y|--yes] [--plain]
      The same with a sign-in profile instead of a key: tools run token for each
      request and send the project as X-Aiven-Project. No key file is read or written.
  launch [--plain] [--profile <name> [--project <uuid>]] [harness] [--] [native args]
      Start one configured tool. Setup is required first; launch writes no
      configuration. Without a harness, a terminal offers one installed tool.
      Arguments after the harness (or after -- when picking) are forwarded literally.
      --profile lists models with that sign-in profile instead of the saved key.
      --project selects that project instead of the profile's own, as setup does.
  login
      Check that a key can list models, then save it. Sends no test request and
      configures no tool.
  login --idp --profile <name> [--issuer <url> --client-id <id> --scope <scope>...]
      [--organization <id>] [--project <uuid>] [--provider oidc-pkce|entra-az|exec]
      [--redirect-host 127.0.0.1|localhost]
      Sign in with your company's identity provider, check the token can list
      models, then save the profile and its tokens. Signing in again needs only
      --idp --profile <name>. Without a browser (as over SSH), use entra-az or exec.
  logout [--profile <name>]
      Remove the key saved for the configured gateway; other gateways' keys stay.
      Does not revoke a server key or unset inherited environment variables.
      --profile removes only that sign-in profile and its cached tokens.
  models
      List your models by publisher, with exact ids for harness flags.
  token --profile <name> [--gateway <url>] [--refresh [--refused-digest <sha256>]]
      Print the profile's access token on stdout, refreshing it when it has 5
      minutes or less left. Tools run this; it prints nothing else on stdout.
      --gateway refuses a profile signed in to another gateway. --refresh
      replaces a token the gateway refused; --refused-digest coalesces retries
      for that token. A token with 4 minutes or less left is refused, since
      tools reuse one for 4 minutes.
  doctor [--profile <name>]
      Check files, the token's claims and expiry, and model access, without
      printing the token.
  provider-credentials list|set|pause|resume|delete|test --org <id> [--token-stdin] [args]
      Organization admins: manage the organization's own Anthropic and OpenAI keys
      in the Aiven API, signed in with AIVEN_TOKEN or --token-stdin. A vendor key is
      read from --secret-stdin or a hidden prompt, never from arguments.
        list [--json]
        set <provider> [--host <host>] [--credential-id <id>] [--secret-stdin] [--test-first]
        pause --credential-id <id> | --provider <provider>
        resume --credential-id <id> | --provider <provider>
        delete <credential-id> [-y|--yes]
        test <provider> --stored --credential-id <id>
        test <provider> [--secret-stdin] [--host <host>]
      provider: anthropic | openai. test exits non-zero unless the key is verified.

Harnesses
  pi        Pi
  opencode  OpenCode
  codex     Codex
  claude    Claude Code
  omp       OMP
  copilot   GitHub Copilot CLI

Output
  Help and the model list go to stdout. Prompts, progress, previews, errors and
  next steps go to stderr. --plain, NO_COLOR or TERM=dumb use numbered prompts
  with no colour or cursor motion. Help needs no credentials or configuration.
  --version prints build metadata without reading credentials or configuration.
  Native launch arguments after a harness (or after --) are forwarded literally.
`

var escapes = regexp.MustCompile("\x1b\\[[0-9;]*m")

// Help is styled only when stdout is a terminal and plain text was not asked for; stderr's capability never decides
// it. Every form carries the same words.
func TestHelpIsStyledOnlyOnAStdoutTerminal(t *testing.T) {
	for _, tc := range []struct {
		name    string
		term    cli.Terminal
		environ []string
		styled  bool
	}{
		{name: "redirected", term: cli.Terminal{StdinTTY: true, StderrTTY: true}},
		{name: "stdout terminal", term: cli.Terminal{StdoutTTY: true}, styled: true},
		{name: "legacy console without VT", term: cli.Terminal{StdoutTTY: true, StderrTTY: true, NoVT: true}},
		{name: "stdout-only legacy console without VT", term: cli.Terminal{StdoutTTY: true, StdoutNoVT: true}},
		{name: "NO_COLOR", term: cli.Terminal{StdoutTTY: true}, environ: []string{"NO_COLOR=1"}},
		{name: "TERM=dumb", term: cli.Terminal{StdoutTTY: true}, environ: []string{"TERM=dumb"}},
		{name: "empty NO_COLOR", term: cli.Terminal{StdoutTTY: true}, environ: []string{"NO_COLOR="}, styled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, args := range [][]string{nil, {"--help"}, {"setup", "--help"}} {
				var out, errb strings.Builder
				handled, code := cli.Informational(
					args,
					tc.environ,
					cli.Deps{Stdout: &out, Stderr: &errb, Term: tc.term},
				)
				if !handled || code != 0 || errb.Len() != 0 {
					t.Fatalf("%q: handled %v, exit %d, stderr %q", args, handled, code, errb.String())
				}
				got := out.String()
				if plain := escapes.ReplaceAllString(got, ""); plain != plainHelp {
					t.Errorf("%q: words differ from the plain help:\n%s", args, plain)
				}
				if tc.styled {
					for _, want := range []string{"\x1b[1mCommands\x1b[0m", "\x1b[1mHarnesses\x1b[0m", "  \x1b[1;36mclaude\x1b[0m    Claude Code", "  \x1b[1;36msetup\x1b[0m [harness]", "\x1b[1musage:\x1b[0m"} {
						if !strings.Contains(got, want) {
							t.Errorf("%q: styled help lacks %q: %q", args, want, got)
						}
					}
				} else if got != plainHelp {
					t.Errorf("%q: help has escapes: %q", args, got)
				}
			}
		})
	}
}

// Every harness the help lists has a product name, and the argument check accepts it as a command, after launch and
// after setup; it refuses a name the help does not list.
func TestHelpListsEveryLaunchableHarness(t *testing.T) {
	t.Parallel()
	informational := func(args ...string) (bool, int) {
		var out, errb strings.Builder
		return cli.Informational(args, nil, cli.Deps{Stdout: &out, Stderr: &errb})
	}
	var help strings.Builder
	cli.Informational(nil, nil, cli.Deps{Stdout: &help, Stderr: &strings.Builder{}})
	_, section, _ := strings.Cut(help.String(), "\nHarnesses\n")
	section, _, _ = strings.Cut(section, "\n\n")
	entries := strings.Split(section, "\n")
	if len(entries) != 6 {
		t.Fatalf("help lists %d harnesses: %q", len(entries), section)
	}
	for _, entry := range entries {
		name, label, _ := strings.Cut(strings.TrimSpace(entry), " ")
		if label = strings.TrimSpace(label); label == "" || label == name {
			t.Errorf("%q has no product name", entry)
		}
		for _, args := range [][]string{{name}, {"launch", name}, {"setup", name}} {
			if handled, code := informational(args...); handled {
				t.Errorf("%q refused with exit %d", args, code)
			}
		}
	}
	for _, args := range [][]string{{"vim"}, {"launch", "vim"}, {"setup", "vim"}} {
		if handled, code := informational(args...); !handled || code == 0 {
			t.Errorf("%q accepted: handled %v, exit %d", args, handled, code)
		}
	}
}
