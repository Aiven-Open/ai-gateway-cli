// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

// Package cli dispatches aiven-ai-gateway commands.
package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
)

// Run executes one invocation and returns the process exit code.
func Run(ctx context.Context, args []string, env config.Env, deps Deps) int {
	if !deps.Term.NoVT {
		defer enableOutputVT(deps.Stdout, deps.Stderr)()
	}
	if handled, code := Informational(args, env.Environ, deps); handled {
		return code
	}
	// A harness name or leading --profile/--project is short for launch.
	if slices.Contains(toolNames, args[0]) || isLaunchShorthand(args[0]) {
		return launchCommand(ctx, args, env, deps)
	}
	switch args[0] {
	case "--version", "version":
		_, _ = fmt.Fprint(deps.Stdout, formatVersion(deps.Build))
		return 0
	case "login":
		return login(ctx, args[1:], env, deps)
	case "setup":
		return setup(ctx, args[1:], env, deps)
	case "launch":
		return launchCommand(ctx, args[1:], env, deps)
	case "models":
		return listModels(ctx, env, deps)
	case "logout":
		return logout(ctx, args[1:], env, deps)
	case "token":
		return printToken(ctx, args[1:], env, deps)
	case "doctor":
		return doctor(ctx, args[1:], env, deps)
	case providerCredentialsCommand:
		return providerCredentials(ctx, args[1:], env, deps)
	default:
		return fail(deps, "unknown command. Run: "+deps.command()+" --help")
	}
}

// Informational handles help and rejects malformed invocations before configuration, cwd or credential access.
// environ is read only for NO_COLOR and TERM.
func Informational(args, environ []string, deps Deps) (bool, int) {
	if !deps.Term.NoVT {
		defer enableOutputVT(deps.Stdout, deps.Stderr)()
	}
	presentation, _, _ := splitNative(args)
	plain := slices.Contains(presentation, "--plain")
	if len(args) >= 2 && args[0] == "help" && args[1] == providerCredentialsCommand {
		writeProviderCredentialsHelp(deps, environ, plain)
		return true, 0
	}
	if len(args) == 0 || slices.Contains([]string{"help", "-h", "--help"}, args[0]) {
		writeHelp(deps, environ, plain)
		return true, 0
	}
	if handled, code := rejectedForm(args, deps); handled {
		return true, code
	}
	cmd := args[0]
	if cmd == "--version" || cmd == "version" || slices.Contains(toolNames, cmd) {
		return false, 0
	}
	if isLaunchShorthand(cmd) {
		return checkCommandArgs("launch", args, environ, deps)
	}
	if !slices.Contains(commandNames, cmd) {
		return true, fail(deps, "unknown command. Run: "+deps.command()+" --help")
	}
	return checkCommandArgs(cmd, args[1:], environ, deps)
}

// isLaunchShorthand reports whether arg starts a profile-scoped launch invocation without `launch`.
func isLaunchShorthand(arg string) bool {
	head, _, _ := strings.Cut(arg, "=")
	return head == "--profile" || head == "--project"
}

// rejectedForm refuses a key on the command line and the removed connect command.
func rejectedForm(args []string, deps Deps) (bool, int) {
	head, _, _ := strings.Cut(args[0], "=")
	switch {
	case head == "--key" || head == "--api-key":
		return true, fail(
			deps,
			"do not pass API keys on the command line; use login or setup --key-stdin",
		)
	case args[0] == "connect":
		return true, fail(deps, "connect was removed. Run: "+deps.command()+" setup <harness>")
	}
	return false, 0
}

// checkCommandArgs answers --help for a known command and rejects arguments it would not accept; rest follows cmd.
func checkCommandArgs(cmd string, rest, environ []string, deps Deps) (bool, int) {
	var before []string
	if cmd == "launch" {
		before, _, _ = splitLaunch(rest)
	} else {
		before, _, _ = splitNative(rest)
	}
	if slices.ContainsFunc(before, func(a string) bool { return a == "--help" || a == "-h" }) {
		if cmd == providerCredentialsCommand {
			writeProviderCredentialsHelp(deps, environ, slices.Contains(before, "--plain"))
		} else {
			writeHelp(deps, environ, slices.Contains(before, "--plain"))
		}
		return true, 0
	}
	switch cmd {
	case "setup":
		if o, err := parseSetup(rest, deps.command()); err != nil {
			return true, fail(deps, err.Error())
		} else if o.tool == "" && deps.Prompter == nil {
			return true, fail(
				deps,
				"setup: a harness is required without a terminal; use login for credential-only input",
			)
		}
	case "launch":
		if o, err := parseLaunch(rest, deps.command()); err != nil {
			return true, fail(deps, err.Error())
		} else if o.tool == "" && deps.Prompter == nil {
			return true, fail(deps, "launch: a harness is required without a terminal")
		}
	case "login":
		if _, err := parseLogin(rest, deps.command()); err != nil {
			return true, fail(deps, err.Error())
		}
	case "logout", "doctor":
		if _, err := parseProfileArgs(cmd, deps.command(), rest, false); err != nil {
			return true, fail(deps, err.Error())
		}
	case "token":
		if _, err := parseTokenArgs(deps.command(), rest); err != nil {
			return true, failScrubbed(deps, err.Error())
		}
	case providerCredentialsCommand:
		o, err := parseProviderCredentials(rest, deps.command())
		if err == nil {
			err = checkProviderCredentialsInput(o, deps)
		}
		if err != nil {
			return true, fail(deps, err.Error())
		}
	case "models":
		if len(rest) != 0 {
			return true, fail(deps, cmd+": unexpected argument. Run: "+deps.command()+" --help")
		}
	}
	return false, 0
}

func formatVersion(b Build) string {
	var meta []string
	if b.Commit != "" && b.Commit != "none" {
		meta = append(meta, "commit "+b.Commit)
	}
	if b.Date != "" && b.Date != "unknown" {
		meta = append(meta, "built "+b.Date)
	}
	if len(meta) == 0 {
		return fmt.Sprintf("aiven-ai-gateway %s\n", b.Version)
	}
	return fmt.Sprintf("aiven-ai-gateway %s (%s)\n", b.Version, strings.Join(meta, ", "))
}

func splitNative(args []string) ([]string, []string, bool) {
	if i := slices.Index(args, "--"); i >= 0 {
		return args[:i], args[i+1:], true
	}
	return args, nil, false
}

// helpCommand is one entry of the help: the command and its arguments, then what it does.
type helpCommand struct {
	name, args string
	about      []string
}

var helpCommands = []helpCommand{
	{"<harness>", "[native args]", []string{
		"Start a configured tool, the same as launch <harness>. Arguments after",
		"the harness name go to the tool unchanged.",
	}},
	{
		"setup",
		"[harness] [--key-stdin] [-y|--yes] [--plain]",
		[]string{
			"Check a key, choose models, preview and approve changes, then save and write.",
			"List models; send one minimal request per configured protocol and model.",
			"These basic checks may incur usage; they do not test native tool requests.",
			"Never starts a session. Without a harness, a terminal offers installed tools.",
			"Interactive steps support Esc / Shift+Tab to go back before saving.",
			"Interactive setup sets Aiven as default; --yes leaves tool defaults unchanged.",
			"Claude Code takes Claude models plus up to five models from other vendors.",
		},
	},
	{"setup", "[harness] --idp --profile <name> [--project <uuid>] [-y|--yes] [--plain]", []string{
		"The same with a sign-in profile instead of a key: tools run token for each",
		"request and send the project as X-Aiven-Project. No key file is read or written.",
	}},
	{
		"launch",
		"[--plain] [--profile <name> [--project <uuid>]] [harness] [--] [native args]",
		[]string{
			"Start one configured tool. Setup is required first; launch writes no",
			"configuration. Without a harness, a terminal offers one installed tool.",
			"Arguments after the harness (or after -- when picking) are forwarded literally.",
			"--profile lists models with that sign-in profile instead of the saved key.",
			"--project selects that project instead of the profile's own, as setup does.",
		},
	},
	{"login", "", []string{
		"Check that a key can list models, then save it. Sends no test request and",
		"configures no tool.",
	}},
	{
		"login",
		"--idp --profile <name> [--issuer <url> --client-id <id> --scope <scope>...]",
		[]string{
			"[--organization <id>] [--project <uuid>] [--provider oidc-pkce|entra-az|exec]",
			"[--redirect-host 127.0.0.1|localhost]",
			"Sign in with your company's identity provider, check the token can list",
			"models, then save the profile and its tokens. Signing in again needs only",
			"--idp --profile <name>. Without a browser (as over SSH), use entra-az or exec.",
		},
	},
	{"logout", "[--profile <name>]", []string{
		"Remove the key saved for the configured gateway; other gateways' keys stay.",
		"Does not revoke a server key or unset inherited environment variables.",
		"--profile removes only that sign-in profile and its cached tokens.",
	}},
	{"models", "", []string{"List your models by publisher, with exact ids for harness flags."}},
	{"token", "--profile <name> [--gateway <url>] [--refresh [--refused-digest <sha256>]]", []string{
		"Print the profile's access token on stdout, refreshing it when it has 5",
		"minutes or less left. Tools run this; it prints nothing else on stdout.",
		"--gateway refuses a profile signed in to another gateway. --refresh",
		"replaces a token the gateway refused; --refused-digest coalesces retries",
		"for that token. A token with 4 minutes or less left is refused, since",
		"tools reuse one for 4 minutes.",
	}},
	{"doctor", "[--profile <name>]", []string{
		"Check files, the token's claims and expiry, and model access, without",
		"printing the token.",
	}},
	{
		"provider-credentials",
		"list|set|pause|resume|delete|test --org <id> [--token-stdin] [args]",
		[]string{
			"Organization admins: manage the organization's own Anthropic and OpenAI keys",
			"in the Aiven API, signed in with AIVEN_TOKEN or --token-stdin. A vendor key is",
			"read from --secret-stdin or a hidden prompt, never from arguments.",
			"  list [--json]",
			"  set <provider> [--host <host>] [--credential-id <id>] [--secret-stdin] [--test-first]",
			"  pause --credential-id <id> | --provider <provider>",
			"  resume --credential-id <id> | --provider <provider>",
			"  delete <credential-id> [-y|--yes]",
			"  test <provider> --stored --credential-id <id>",
			"  test <provider> [--secret-stdin] [--host <host>]",
			"provider: anthropic | openai. test exits non-zero unless the key is verified.",
		},
	},
}

var helpOutput = []string{
	"Help and the model list go to stdout. Prompts, progress, previews, errors and",
	"next steps go to stderr. --plain, NO_COLOR or TERM=dumb use numbered prompts",
	"with no colour or cursor motion. Help needs no credentials or configuration.",
	"--version prints build metadata without reading credentials or configuration.",
	"Native launch arguments after a harness (or after --) are forwarded literally.",
}

// flagValue returns the value of the flag at args[i], given as --flag=value or as the next argument, and the index
// of the last argument it used.
func flagValue(args []string, i int, cmd string) (string, int, error) {
	flag, v, inline := strings.Cut(args[i], "=")
	if inline {
		if v == "" {
			return "", i, fmt.Errorf("%s: %s needs a value", cmd, flag)
		}
		return v, i, nil
	}
	if i+1 >= len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "--") {
		return "", i, fmt.Errorf("%s: %s needs a value", cmd, flag)
	}
	return args[i+1], i + 1, nil
}

// helpUI styles only terminal stdout when neither the launcher flag nor the environment requests plain text.
func helpUI(deps Deps, environ []string, plain bool) ui {
	stdoutPlain := deps.Term.NoVT || deps.Term.StdoutNoVT
	return newUIWithEnv(
		deps.Stdout,
		deps.Term.StdoutTTY && !stdoutPlain,
		nil,
		plain || stdoutPlain || plainRequested(environ),
		environ,
	)
}

// writeHelp writes the launcher's help to stdout.
func writeHelp(deps Deps, environ []string, plain bool) {
	u := helpUI(deps, environ, plain)
	u.printf("%s %s <command> [args]\n", u.paint(bold, "usage:"), deps.command())
	u.heading("Commands")
	for _, c := range helpCommands {
		head := "  " + u.paint(bold+";"+cyan, c.name)
		if c.args != "" {
			head += " " + c.args
		}
		u.printf("%s\n", head)
		for _, l := range c.about {
			u.line(6, l)
		}
	}
	u.heading("Harnesses")
	width := 0
	for _, t := range toolNames {
		width = max(width, len(t))
	}
	for _, t := range toolNames {
		name := u.paint(bold+";"+cyan, t) + strings.Repeat(" ", width-len(t))
		u.printf("  %s  %s\n", name, toolLabel(t))
	}
	u.heading("Output")
	for _, l := range helpOutput {
		u.line(2, l)
	}
}
