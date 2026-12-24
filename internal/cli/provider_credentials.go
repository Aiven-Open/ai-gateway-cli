// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/aiven-open/ai-gateway-cli/internal/aivenapi"
	"github.com/aiven-open/ai-gateway-cli/internal/config"
)

const providerCredentialsCommand = "provider-credentials"

var providerCredentialsSubcommands = []string{"list", "set", "pause", "resume", "delete", "test"}

// providerCredentialsFlags are the flags each subcommand takes besides --org and --token-stdin.
var providerCredentialsFlags = map[string][]string{
	"list":   {"--json"},
	"set":    {"--host", "--credential-id", "--secret-stdin", "--test-first"},
	"pause":  {"--credential-id", "--provider"},
	"resume": {"--credential-id", "--provider"},
	"delete": {"--yes"},
	"test":   {"--stored", "--credential-id", "--secret-stdin", "--host"},
}

// valueFlags take a value, as `--flag value` or `--flag=value`.
var valueFlags = []string{"--org", "--host", "--credential-id", "--provider"}

// secretFlags would put a credential in argv, where other users and shell history can read it.
var secretFlags = []string{"--secret", "--token", "--key", "--api-key", "--password"}

type providerCredentialsOptions struct {
	sub          string
	org          string
	provider     aivenapi.Provider
	credentialID string
	host         string
	json         bool
	yes          bool
	tokenStdin   bool
	secretStdin  bool
	testFirst    bool
	stored       bool
}

// needsSecret reports whether the subcommand sends a vendor key.
func (o providerCredentialsOptions) needsSecret() bool {
	return o.sub == "set" || (o.sub == "test" && !o.stored)
}

func (o providerCredentialsOptions) prefix() string {
	return providerCredentialsCommand + " " + o.sub + ": "
}

// parseProviderCredentials checks the arguments after provider-credentials. Its errors never repeat an argument, which
// may be a pasted secret.
func parseProviderCredentials(args []string, command string) (providerCredentialsOptions, error) {
	usage := ". Run: " + command + " " + providerCredentialsCommand + " --help"
	if len(args) == 0 || !slices.Contains(providerCredentialsSubcommands, args[0]) {
		return providerCredentialsOptions{}, errors.New(
			providerCredentialsCommand +
				": name a subcommand: list, set, pause, resume, delete or test" + usage,
		)
	}
	o := providerCredentialsOptions{sub: args[0]}
	bad := func(msg string) (providerCredentialsOptions, error) {
		return providerCredentialsOptions{}, errors.New(o.prefix() + msg)
	}
	var positional []string
	seen := map[string]bool{}
	for i := 1; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			positional = append(positional, a)
			continue
		}
		name, value, hasValue := strings.Cut(a, "=")
		if name == "-y" {
			name = "--yes"
		}
		if slices.Contains(secretFlags, name) {
			return bad("do not pass secrets or tokens on the command line; use --secret-stdin, " +
				"--token-stdin, " + config.TokenVar + " or the terminal prompt")
		}
		if name != "--org" && name != "--token-stdin" &&
			!slices.Contains(providerCredentialsFlags[o.sub], name) {
			return bad("unknown flag" + usage)
		}
		if seen[name] {
			return bad(name + " is given more than once" + usage)
		}
		seen[name] = true
		switch {
		case slices.Contains(valueFlags, name):
			v, next, err := flagValue(args, i, providerCredentialsCommand+" "+o.sub)
			if err != nil {
				return providerCredentialsOptions{}, errors.New(err.Error() + usage)
			}
			value, i = v, next
		case hasValue:
			return bad(name + " takes no value" + usage)
		}
		switch name {
		case "--org":
			if !aivenapi.ValidOrganizationID(value) {
				return bad("--org must be an organization id, such as org1a2b3c4d5e6")
			}
			o.org = value
		case "--host":
			o.host = value
		case "--credential-id":
			id, ok := aivenapi.ParseCredentialID(value)
			if !ok {
				return bad("--credential-id must be a provider credential id, such as aigc01ab23cd45e")
			}
			o.credentialID = id
		case "--provider":
			p, ok := aivenapi.ParseProvider(value)
			if !ok {
				return bad("--provider must be anthropic or openai")
			}
			o.provider = p
		case "--json":
			o.json = true
		case "--yes":
			o.yes = true
		case "--token-stdin":
			o.tokenStdin = true
		case "--secret-stdin":
			o.secretStdin = true
		case "--test-first":
			o.testFirst = true
		case "--stored":
			o.stored = true
		}
	}
	want := map[string]int{
		"list": 0, "set": 1, "pause": 0, "resume": 0, "delete": 1, "test": 1,
	}[o.sub]
	switch {
	case len(positional) > want:
		return bad("unexpected argument" + usage)
	case len(positional) < want && o.sub == "delete":
		return bad("a credential id is required" + usage)
	case len(positional) < want:
		return bad("a provider is required: anthropic or openai" + usage)
	}
	switch o.sub {
	case "set", "test":
		p, ok := aivenapi.ParseProvider(positional[0])
		if !ok {
			return bad("the provider must be anthropic or openai")
		}
		o.provider = p
	case "delete":
		id, ok := aivenapi.ParseCredentialID(positional[0])
		if !ok {
			return bad(
				"the credential id must be a provider credential id " +
					"(such as aigc01ab23cd45e), as list shows it",
			)
		}
		o.credentialID = id
	}
	if o.org == "" {
		return bad("--org <organization_id> is required" + usage)
	}
	if o.tokenStdin && o.secretStdin {
		return bad(
			"--token-stdin and --secret-stdin cannot share stdin; set " + config.TokenVar + " instead",
		)
	}
	if o.sub == "pause" || o.sub == "resume" {
		switch {
		case o.credentialID == "" && o.provider == "":
			return bad("pass --credential-id <id> or --provider <provider>" + usage)
		case o.credentialID != "" && o.provider != "":
			return bad("pass either --credential-id or --provider, not both" + usage)
		}
	}
	if o.sub == "test" {
		switch {
		case o.stored && o.credentialID == "":
			return bad("--stored needs --credential-id" + usage)
		case o.stored && (o.secretStdin || o.host != ""):
			return bad("--stored tests the saved key; --secret-stdin and --host test a new one" + usage)
		case !o.stored && o.credentialID != "":
			return bad("--credential-id needs --stored" + usage)
		}
	}
	if o.needsSecret() {
		if o.host != "" {
			if !aivenapi.ValidHost(o.provider, o.host) {
				return bad("--host must be one of " + strings.Join(aivenapi.Hosts(o.provider), ", "))
			}
		} else if o.sub == "test" {
			o.host = aivenapi.Hosts(o.provider)[0]
		}
	}
	return o, nil
}

func stdinIsTTY(deps Deps) bool {
	return deps.Term.StdinTTY || deps.Prompter != nil
}

// checkProviderCredentialsInput refuses terminal stdin for --*-stdin flags and invocations that would need a
// terminal they do not have.
func checkProviderCredentialsInput(o providerCredentialsOptions, deps Deps) error {
	if stdinIsTTY(deps) {
		if o.tokenStdin {
			return errors.New(
				o.prefix() + "--token-stdin reads from piped or redirected stdin, not a terminal; " +
					"pipe the token or set " + config.TokenVar,
			)
		}
		if o.secretStdin {
			return errors.New(
				o.prefix() + "--secret-stdin reads from piped or redirected stdin, not a terminal; " +
					"pipe the key or omit --secret-stdin for a hidden prompt",
			)
		}
	}
	if deps.Prompter != nil {
		return nil
	}
	switch {
	case o.needsSecret() && !o.secretStdin:
		return errors.New(o.prefix() + "pass the key with --secret-stdin without a terminal")
	case o.sub == "delete" && !o.yes:
		return errors.New(o.prefix() + "pass --yes to delete without a terminal")
	}
	return nil
}

// providerCredentialsHelpSections are the headed sections of the provider-credentials help.
var providerCredentialsHelpSections = []struct {
	heading string
	entries []helpCommand
}{
	{
		"Subcommands",
		[]helpCommand{
			{"list", "[--json]", []string{
				"Each provider's stored credential status (Active or Paused), id, host",
				"and last four key characters. --json prints the API's providers document.",
			}},
			{
				"set",
				"<provider> [--host <host>] [--credential-id <id>] [--secret-stdin] [--test-first]",
				[]string{
					"Store or rotate the organization's key for the provider. The API verifies",
					"the key before saving it; --test-first runs an explicit pre-check first.",
				},
			},
			{"pause", "--credential-id <id> | --provider <provider>", []string{
				"Pause a stored credential without deleting it.",
			}},
			{"resume", "--credential-id <id> | --provider <provider>", []string{
				"Resume a paused credential.",
			}},
			{"delete", "<credential-id> [-y|--yes]", []string{
				"Delete a stored credential.",
				"Without --yes it asks on a terminal and refuses without one.",
			}},
			{"test", "<provider> --stored --credential-id <id>", []string{
				"Test the stored credential with the given id.",
			}},
			{"test", "<provider> [--secret-stdin] [--host <host>]", []string{
				"Test a key with the provider without storing it.",
			}},
		},
	},
	{
		"Arguments",
		[]helpCommand{
			{"--org", "<id>", []string{"Required. An Aiven organization id, such as org1a2b3c4d5e6."}},
			{"--token-stdin", "", []string{
				"Read the Aiven API token from piped or redirected stdin instead of AIVEN_TOKEN.",
			}},
			{"<provider>", "", []string{"anthropic | openai"}},
			{"--provider", "<provider>", []string{
				"Resolve the stored credential id for anthropic or openai (pause/resume).",
			}},
			{"<credential-id>", "", []string{
				"A provider credential id (such as aigc01ab23cd45e), as list shows it.",
			}},
			{"--host", "<host>", []string{
				"api.anthropic.com for anthropic; api.openai.com (default on create) or",
				"eu.api.openai.com for openai. Omitting --host on rotation keeps the existing host.",
			}},
		},
	},
}

var providerCredentialsHelpCredentials = []string{
	"The Aiven API token comes from AIVEN_TOKEN, or with --token-stdin from the",
	"first line of piped or redirected stdin; there is no token prompt. A provider",
	"key comes from --secret-stdin or a hidden terminal prompt, never from",
	"arguments; without a terminal, --secret-stdin is required. --token-stdin",
	"cannot be combined with set or candidate test; set AIVEN_TOKEN instead.",
	"AIVEN_WEB_URL overrides the Aiven API origin, https://api.aiven.io.",
	"No gateway key or configuration is read.",
}

var providerCredentialsHelpOutput = []string{
	"Results go to stdout. The API origin, progress and errors go to stderr.",
	"test exits non-zero unless the provider verified the key.",
}

// writeProviderCredentialsHelp writes the provider-credentials help to stdout, styled as writeHelp styles its own.
func writeProviderCredentialsHelp(deps Deps, environ []string, plain bool) {
	u := helpUI(deps, environ, plain)
	u.printf("%s %s %s <subcommand> --org <id> [--token-stdin] [args]\n",
		u.paint(bold, "usage:"), deps.command(), providerCredentialsCommand)
	u.line(0, "")
	u.line(0, "Organization admins: manage the organization's own Anthropic and OpenAI")
	u.line(0, "keys in the Aiven API, which the gateway sends instead of Aiven's.")
	for _, s := range providerCredentialsHelpSections {
		u.heading(s.heading)
		for _, c := range s.entries {
			head := "  " + u.paint(bold+";"+cyan, c.name)
			if c.args != "" {
				head += " " + c.args
			}
			u.printf("%s\n", head)
			for _, l := range c.about {
				u.line(6, l)
			}
		}
	}
	u.heading("Credentials")
	for _, l := range providerCredentialsHelpCredentials {
		u.line(2, l)
	}
	u.heading("Output")
	for _, l := range providerCredentialsHelpOutput {
		u.line(2, l)
	}
}

// providerCredentials runs one provider-credentials subcommand against the Aiven API. Results go to stdout; the API
// origin, progress and errors go to stderr.
func providerCredentials(ctx context.Context, args []string, env config.Env, deps Deps) int {
	o, err := parseProviderCredentials(args, deps.command())
	if err == nil {
		err = checkProviderCredentialsInput(o, deps)
	}
	if err != nil {
		return fail(deps, err.Error())
	}
	origin, err := config.APIOrigin(env.Environ)
	if err != nil {
		return fail(deps, err.Error())
	}
	p := newPresenter(env, deps, false)
	p.ui.line(0, "Aiven API: "+origin+", organization "+o.org)
	token, err := readAPIToken(o, env, deps)
	if err != nil {
		return fail(deps, o.prefix()+err.Error())
	}
	var secret string
	if o.needsSecret() {
		if secret, err = readProviderSecret(o, deps); err != nil {
			return fail(deps, o.prefix()+err.Error())
		}
	}
	c := deps.aivenAPI(origin, token)
	switch o.sub {
	case "list":
		return listProviderCredentials(ctx, c, o, deps)
	case "set":
		return setProviderCredential(ctx, c, o, secret, p, deps)
	case "pause":
		return setProviderCredentialDisabled(ctx, c, o, true, deps)
	case "resume":
		return setProviderCredentialDisabled(ctx, c, o, false, deps)
	case "delete":
		return deleteProviderCredential(ctx, c, o, deps)
	default:
		return testProviderCredential(ctx, c, o, secret, deps)
	}
}

func findProviderCredential(l aivenapi.Listing, provider aivenapi.Provider) *aivenapi.Credential {
	for _, p := range l.Providers {
		if aivenapi.Provider(p.Provider) == provider {
			return p.Credential
		}
	}
	return nil
}

func credentialStatus(c aivenapi.Credential) string {
	if !c.Paused() {
		return "Active"
	}
	if c.DisableTime != nil && *c.DisableTime != "" {
		return "Paused (since " + safe(*c.DisableTime) + ")"
	}
	return "Paused"
}

func listProviderCredentials(
	ctx context.Context,
	c aivenapi.Client,
	o providerCredentialsOptions,
	deps Deps,
) int {
	l, err := c.List(ctx, o.org)
	if err != nil {
		return failAPI(deps, o, err)
	}
	if o.json {
		enc := json.NewEncoder(deps.Stdout)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		if err := enc.Encode(l); err != nil {
			return fail(deps, o.prefix()+err.Error())
		}
		return 0
	}
	w := deps.Stdout
	if len(l.Providers) == 0 {
		_, _ = fmt.Fprintln(w, "No providers listed.")
	}
	for _, p := range l.Providers {
		_, _ = fmt.Fprintf(w, "%s:\n", safe(p.Provider))
		if p.Credential == nil {
			_, _ = fmt.Fprintln(w, "  no credential stored")
			continue
		}
		_, _ = fmt.Fprintf(w, "  Status: %s\n", credentialStatus(*p.Credential))
		_, _ = fmt.Fprintf(w, "  credential %s, %s, key ending %s\n",
			safe(p.Credential.CredentialID),
			safe(p.Credential.CanonicalHost), safe(p.Credential.KeySuffix))
		_, _ = fmt.Fprintf(w, "  created %s by %s, updated %s\n",
			safe(p.Credential.CreateTime), safe(p.Credential.CreatedBy), safe(p.Credential.UpdateTime))
	}
	return 0
}

func setProviderCredential(
	ctx context.Context,
	c aivenapi.Client,
	o providerCredentialsOptions,
	secret string,
	p presenter,
	deps Deps,
) int {
	replaceID := o.credentialID
	host := o.host
	// Resolve any existing credential before defaulting an omitted --host and before --test-first
	// so rotating a regional credential (such as eu.api.openai.com) never silently moves it.
	if replaceID == "" || host == "" {
		l, err := c.List(ctx, o.org)
		if err != nil {
			return failAPI(deps, o, err)
		}
		existing := findProviderCredential(l, o.provider)
		if replaceID == "" && existing != nil {
			replaceID = existing.CredentialID
		}
		if host == "" {
			if existing != nil &&
				(o.credentialID == "" || existing.CredentialID == o.credentialID) {
				host = existing.CanonicalHost
			} else {
				host = aivenapi.Hosts(o.provider)[0]
			}
		}
	}
	if o.testFirst {
		p.begin("Testing the key against " + host + " before saving it")
		r, err := c.TestCandidate(ctx, o.org, o.provider, host, secret)
		if err != nil {
			p.failed("the key test failed")
			return failAPI(deps, o, err)
		}
		if !r.Verified() {
			p.failed(describeTest(r))
			return fail(deps, o.prefix()+"the test found "+describeTest(r)+"; the key was not saved")
		}
		p.passed(describeTest(r))
	}
	var (
		cred aivenapi.Credential
		err  error
	)
	if replaceID == "" {
		cred, err = c.Create(ctx, o.org, o.provider, host, secret)
	} else {
		cred, err = c.Replace(ctx, o.org, replaceID, o.provider, host, secret)
	}
	if err != nil {
		return failAPI(deps, o, err)
	}
	savedLabel := "saved"
	if cred.Paused() {
		savedLabel = "saved (paused)"
	}
	_, _ = fmt.Fprintf(
		deps.Stdout,
		"%s credential %s %s: %s, key ending %s\n",
		o.provider,
		safe(cred.CredentialID),
		savedLabel,
		safe(cred.CanonicalHost),
		safe(cred.KeySuffix),
	)
	return 0
}

func setProviderCredentialDisabled(
	ctx context.Context,
	c aivenapi.Client,
	o providerCredentialsOptions,
	disabled bool,
	deps Deps,
) int {
	credID := o.credentialID
	if credID == "" {
		l, err := c.List(ctx, o.org)
		if err != nil {
			return failAPI(deps, o, err)
		}
		existing := findProviderCredential(l, o.provider)
		if existing == nil {
			return fail(deps, o.prefix()+"no stored credential for "+string(o.provider))
		}
		credID = existing.CredentialID
	}
	cred, err := c.SetDisabled(ctx, o.org, credID, disabled)
	if err != nil {
		return failAPI(deps, o, err)
	}
	action := "resumed"
	if disabled {
		action = "paused"
	}
	_, _ = fmt.Fprintf(
		deps.Stdout,
		"%s credential %s %s: %s, key ending %s\n",
		safe(cred.Provider),
		safe(cred.CredentialID),
		action,
		safe(cred.CanonicalHost),
		safe(cred.KeySuffix),
	)
	return 0
}

func deleteProviderCredential(
	ctx context.Context,
	c aivenapi.Client,
	o providerCredentialsOptions,
	deps Deps,
) int {
	if !o.yes {
		answer, err := deps.Prompter.ReadLine(
			"Delete provider credential " + o.credentialID + " from organization " + o.org + "? [y/N] ",
		)
		if a := strings.ToLower(strings.TrimSpace(answer)); err != nil || (a != "y" && a != "yes") {
			return fail(deps, o.prefix()+"not confirmed; nothing was deleted")
		}
	}
	if err := c.Delete(ctx, o.org, o.credentialID); err != nil {
		return failAPI(deps, o, err)
	}
	_, _ = fmt.Fprintf(deps.Stdout, "provider credential %s deleted\n", o.credentialID)
	return 0
}

// testProviderCredential prints the outcome and exits zero only when the vendor accepted the key.
func testProviderCredential(
	ctx context.Context,
	c aivenapi.Client,
	o providerCredentialsOptions,
	secret string,
	deps Deps,
) int {
	var r aivenapi.TestResult
	var err error
	if o.stored {
		r, err = c.TestStored(ctx, o.org, o.provider, o.credentialID)
	} else {
		r, err = c.TestCandidate(ctx, o.org, o.provider, o.host, secret)
	}
	if err != nil {
		return failAPI(deps, o, err)
	}
	_, _ = fmt.Fprintf(deps.Stdout, "%s: %s\n", o.provider, describeTest(r))
	if !r.Verified() {
		return 1
	}
	return 0
}

// describeTest formats the outcome and includes the vendor's HTTP status and message when available.
func describeTest(r aivenapi.TestResult) string {
	text := safe(r.Outcome)
	if r.StatusCode != nil {
		text += " (provider HTTP " + strconv.Itoa(*r.StatusCode) + ")"
	}
	if r.Message != nil && *r.Message != "" {
		text += ": " + safe(*r.Message)
	}
	return text
}

func failAPI(deps Deps, o providerCredentialsOptions, err error) int {
	msg := o.prefix() + err.Error()
	if errors.Is(err, aivenapi.ErrUnauthorized) {
		msg += "; check " + config.TokenVar + " or --token-stdin"
	}
	var he *aivenapi.HTTPError
	if o.sub == "test" && o.stored && errors.As(err, &he) &&
		he.Status == http.StatusConflict && he.Code == aivenapi.CodeConflict {
		msg = strings.TrimSuffix(msg, ".") +
			resumeCredentialHint(deps.command(), o.org, o.credentialID, string(o.provider)) +
			" (if paused), or check the current credential id with: " +
			deps.command() + " " + providerCredentialsCommand + " list --org " + o.org
	}
	if o.sub == "set" && errors.As(err, &he) && he.Status == http.StatusUnprocessableEntity &&
		!strings.Contains(msg, "the key was not saved") {
		msg += "; the key was not saved"
	}
	return fail(deps, msg)
}

// readAPIToken takes the token strictly from --token-stdin or AIVEN_TOKEN.
func readAPIToken(o providerCredentialsOptions, env config.Env, deps Deps) (string, error) {
	var token string
	switch {
	case o.tokenStdin:
		if stdinIsTTY(deps) {
			return "", errors.New("--token-stdin reads from piped or redirected stdin, not a terminal")
		}
		line, err := readLine(deps.Stdin)
		if err != nil {
			return "", err
		}
		token = line
	case config.Lookup(env.Environ, config.TokenVar) != "":
		token = config.Lookup(env.Environ, config.TokenVar)
	default:
		return "", errors.New(
			"an Aiven API token is required: set " + config.TokenVar + " or pass --token-stdin",
		)
	}
	token = strings.TrimSpace(token)
	if token == "" || strings.EqualFold(token, "bearer") || strings.EqualFold(token, "aivenv1") {
		return "", errors.New("empty Aiven API token")
	}
	scheme, body := "", token
	switch {
	case len(token) >= len("Bearer ") && strings.EqualFold(token[:len("Bearer ")], "bearer "):
		scheme, body = "Bearer ", token[len("Bearer "):]
	case len(token) >= len("aivenv1 ") && strings.EqualFold(token[:len("aivenv1 ")], "aivenv1 "):
		scheme, body = "aivenv1 ", token[len("aivenv1 "):]
	}
	if body == "" {
		return "", errors.New("empty Aiven API token")
	}
	if len(token) > 4096 ||
		strings.ContainsFunc(body, func(r rune) bool { return r < 0x21 || r > 0x7e }) {
		return "", errors.New("the Aiven API token must be printable ASCII without spaces")
	}
	return scheme + body, nil
}

// readProviderSecret takes the vendor key from stdin with --secret-stdin, else a hidden terminal prompt, and checks
// it offline. Only the line ending is removed: other surrounding whitespace is refused, as the API refuses it.
func readProviderSecret(o providerCredentialsOptions, deps Deps) (string, error) {
	var secret string
	var err error
	switch {
	case o.secretStdin:
		if stdinIsTTY(deps) {
			return "", errors.New("--secret-stdin reads from piped or redirected stdin, not a terminal")
		}
		secret, err = readLine(deps.Stdin)
	case deps.Prompter != nil:
		secret, err = deps.Prompter.ReadSecret("Paste the " + vendorName(o.provider) + " API key: ")
		if withoutLF, ok := strings.CutSuffix(secret, "\n"); ok {
			secret = strings.TrimSuffix(withoutLF, "\r")
		}
	default:
		err = errors.New("pass the key with --secret-stdin without a terminal")
	}
	if err != nil {
		return "", err
	}
	if secret == "" {
		return "", errors.New("empty key")
	}
	if err := aivenapi.ValidateSecret(o.provider, secret); err != nil {
		return "", fmt.Errorf("key not sent: %w", err)
	}
	return secret, nil
}

// readLine is the first line of r without its LF or CRLF delimiter; input ending without one is returned as-is so
// a bare trailing CR is never stripped silently.
func readLine(r io.Reader) (string, error) {
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if withoutLF, ok := strings.CutSuffix(line, "\n"); ok {
		return strings.TrimSuffix(withoutLF, "\r"), nil
	}
	return line, nil
}

func vendorName(p aivenapi.Provider) string {
	if p == aivenapi.Anthropic {
		return "Anthropic"
	}
	return "OpenAI"
}
