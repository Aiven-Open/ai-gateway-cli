// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
	"github.com/aiven-open/ai-gateway-cli/internal/idp"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

const (
	keyPrompt   = "Paste your gateway key: "
	consoleHint = "Create a key in Aiven Console and run: "
)

// login lists the key's models and saves it, or with --idp signs in to a profile. It sends no inference request and
// configures no harness.
func login(ctx context.Context, args []string, env config.Env, deps Deps) int {
	o, err := parseLogin(args, deps.command())
	if err != nil {
		return fail(deps, err.Error())
	}
	if o.idp {
		return loginIdP(ctx, o, env, deps)
	}
	p := newPresenter(env, deps, false)
	p.ui.line(0, "Gateway: "+safe(env.BaseURL))
	key, err := readKey(deps, keyPrompt)
	if err != nil {
		return fail(deps, err.Error())
	}
	table, err := fetchCatalogue(ctx, deps.gateway(env.BaseURL), key, p)
	if err != nil {
		return failGateway(deps, err)
	}
	p.begin("Saving the key")
	where, err := saveKey(env, deps, key)
	if err != nil {
		p.failed("the key was not saved")
		return fail(deps, err.Error())
	}
	p.passed("saved to " + where)
	p.ui.line(2, "Login checked model access only: no inference request was sent and no tool")
	p.ui.line(2, "was configured. Configure one before launching it:")
	p.ui.command(4, deps.command()+" setup <harness>")
	stdoutPlain := deps.Term.NoVT || deps.Term.StdoutNoVT
	renderModels(
		newUIWithEnv(
			deps.Stdout,
			deps.Term.StdoutTTY && !stdoutPlain,
			deps.Term.StdoutWidth,
			stdoutPlain || plainRequested(env.Environ),
			env.Environ,
		),
		table,
	)
	return 0
}

// listModels writes the granted catalogue to stdout, grouped by owner or publisher; it changes nothing. It lists
// embedding, rerank and decision models too, even when the key grants no chat model.
func listModels(ctx context.Context, env config.Env, deps Deps) int {
	p := newPresenter(env, deps, false)
	p.ui.line(0, "Gateway: "+safe(env.BaseURL))
	key, err := storedKey(env)
	if err != nil {
		return fail(deps, err.Error())
	} else if key == "" {
		return fail(deps, "no key stored. Run: "+deps.command()+" login")
	}
	table, err := listCatalogue(ctx, deps.gateway(env.BaseURL), key, p)
	if err != nil {
		return failGateway(deps, err)
	}
	stdoutPlain := deps.Term.NoVT || deps.Term.StdoutNoVT
	renderModels(
		newUIWithEnv(
			deps.Stdout,
			deps.Term.StdoutTTY && !stdoutPlain,
			deps.Term.StdoutWidth,
			stdoutPlain || plainRequested(env.Environ),
			env.Environ,
		),
		table,
	)
	return 0
}

// logout removes the gateway's key file, or with --profile only that sign-in profile and its cached tokens.
func logout(ctx context.Context, args []string, env config.Env, deps Deps) int {
	name, err := parseProfileArgs("logout", deps.command(), args, false)
	if err != nil {
		return fail(deps, err.Error())
	}
	if name != "" {
		return logoutProfile(ctx, name, env, deps)
	}
	if err := removeKey(env, deps); err != nil {
		return fail(deps, err.Error())
	}
	_, _ = fmt.Fprintln(
		deps.Stderr,
		"Local key removed. Inherited environment credentials remain; no server key was revoked.",
	)
	profiles, err := idp.LoadProfiles(env.UserHome)
	switch {
	case err != nil:
		_, _ = fmt.Fprintf(deps.Stderr,
			"Could not read sign-in profiles. Run %s doctor to check the profiles file.\n", deps.command())
	case len(profiles) > 0:
		_, _ = fmt.Fprintf(
			deps.Stderr,
			"Sign-in profiles: %s.\n"+
				"Run %s logout --profile <name> to remove a profile and its cached tokens.\n",
			strings.Join(slices.Sorted(maps.Keys(profiles)), ", "),
			deps.command(),
		)
	}
	return 0
}

// readKey takes the key from the terminal prompt, else the first line of stdin, and checks its charset.
func readKey(deps Deps, prompt string) (string, error) {
	var key string
	var err error
	if deps.Prompter != nil {
		key, err = deps.Prompter.ReadSecret(prompt)
	} else {
		key, err = bufio.NewReader(deps.Stdin).ReadString('\n')
		if errors.Is(err, io.EOF) {
			err = nil
		}
	}
	if err != nil {
		return "", err
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return "", errors.New("empty key")
	}
	if !creds.ValidKey(key) {
		return "", errors.New("that does not look like a gateway key")
	}
	return key, nil
}

// resumeCredentialHint returns a runnable resume command using any known org, credential or
// provider selectors and angle-bracket placeholders for unknown ones.
func resumeCredentialHint(cmd, org, credentialID, provider string) string {
	orgArg := "<organization-id>"
	if org != "" {
		orgArg = org
	}
	selector := "--provider <provider>"
	switch {
	case credentialID != "":
		selector = "--credential-id " + credentialID
	case provider != "":
		selector = "--provider " + provider
	}
	return ". Resume it in Aiven Console or run: " + cmd +
		" provider-credentials resume --org " + orgArg + " " + selector
}

func gatewayErrorText(cmd string, err error) string {
	return gatewayErrorTextFor(cmd, "", err)
}

func gatewayErrorTextFor(cmd, org string, err error) string {
	msg := err.Error()
	if errors.Is(err, gateway.ErrProviderCredentialDisabled) {
		return strings.TrimSuffix(msg, ".") + resumeCredentialHint(cmd, org, "", "")
	}
	return msg
}

func failGateway(deps Deps, err error) int {
	if errors.Is(err, gateway.ErrUnauthorized) || errors.Is(err, gateway.ErrNoModels) {
		// A gateway message may end its own sentence.
		return fail(deps, strings.TrimSuffix(err.Error(), ".")+". "+consoleHint+deps.command()+" login")
	}
	return fail(deps, gatewayErrorText(deps.command(), err))
}

func fail(deps Deps, msg string) int {
	// errors.Join separates its errors with newlines, which safe drops; keep the messages apart on one line.
	_, _ = fmt.Fprintf(
		deps.Stderr,
		"aiven-ai-gateway: %s\n",
		safe(strings.ReplaceAll(msg, "\n", "; ")),
	)
	return 1
}

// idpLogin is what login was given. set records which value flags were, so a stored profile supplies the rest.
type idpLogin struct {
	idp                                                                      bool
	profile, issuer, clientID, organization, project, provider, redirectHost string
	scopes                                                                   []string
	set                                                                      map[string]bool
}

var loginValueFlags = []string{
	"--profile", "--issuer", "--client-id", "--scope", "--organization", "--project", "--provider",
	"--redirect-host",
}

// loginProviders are the --provider values; empty keeps the stored profile's, or oidc-pkce.
var loginProviders = []string{"", string(idp.PKCE), string(idp.EntraAz), string(idp.Exec)}

// parseLogin reads login's arguments: none for a key, or --idp and its flags. An error never repeats an argument.
func parseLogin(args []string, cmd string) (idpLogin, error) {
	o := idpLogin{set: map[string]bool{}}
	for i := 0; i < len(args); i++ {
		flag, _, _ := strings.Cut(args[i], "=")
		switch {
		case args[i] == "--idp":
			o.idp = true
		case args[i] == "--sso":
			return idpLogin{}, errors.New(
				"login: company sign-in is --idp; --sso is Aiven Console sign-in, which this does not use",
			)
		case slices.Contains(loginValueFlags, flag):
			v, next, err := flagValue(args, i, "login")
			if err != nil {
				return idpLogin{}, err
			}
			i = next
			o.set[flag] = true
			switch flag {
			case "--profile":
				o.profile = v
			case "--issuer":
				o.issuer = v
			case "--client-id":
				o.clientID = v
			case "--scope":
				o.scopes = append(o.scopes, strings.Fields(v)...)
			case "--organization":
				o.organization = v
			case "--project":
				o.project = v
			case "--provider":
				o.provider = v
			case "--redirect-host":
				o.redirectHost = v
			}
		default:
			return idpLogin{}, errors.New("login: unexpected argument. Run: " + cmd + " --help")
		}
	}
	switch {
	case !o.idp && len(o.set) > 0:
		return idpLogin{}, errors.New("login: --profile and the other sign-in flags need --idp")
	case !o.idp:
		return o, nil
	case o.profile == "":
		return idpLogin{}, errors.New("login --idp: --profile <name> is required")
	case !idp.ValidName(o.profile):
		return idpLogin{}, errors.New(
			"login --idp: a profile name holds only letters, digits, '.', '_' and '-'",
		)
	case o.project != "" && !gateway.ValidProject(o.project):
		return idpLogin{}, errors.New("login --idp: --project must be a project UUID")
	case o.organization != "" && !config.ValidOrganizationID(o.organization):
		return idpLogin{}, errors.New("login --idp: --organization must be an organization id")
	case !slices.Contains(loginProviders, o.provider):
		return idpLogin{}, errors.New("login --idp: --provider is oidc-pkce, entra-az or exec")
	case !slices.Contains([]string{"", "127.0.0.1", "localhost"}, o.redirectHost):
		return idpLogin{}, errors.New("login --idp: --redirect-host is 127.0.0.1 or localhost")
	}
	return o, nil
}

// loginIdP signs in with the identity provider, checks the token can list models, then saves the token and the
// profile, keeping every other profile and every key file.
func loginIdP(ctx context.Context, o idpLogin, env config.Env, deps Deps) int {
	if env.UserHome == "" {
		return fail(deps, config.ErrNoHome.Error())
	}
	old, err := idp.LoadProfile(env.UserHome, o.profile)
	found := err == nil
	if err != nil && !errors.Is(err, idp.ErrNoProfile) {
		return fail(deps, err.Error())
	}
	prof, err := o.profileFrom(env.BaseURL, old, found)
	if err != nil {
		return fail(deps, "login --idp: "+err.Error())
	}
	p := newPresenter(env, deps, false)
	p.ui.line(0, "Gateway: "+safe(env.BaseURL))
	p.ui.line(0, "Sign-in profile: "+o.profile+" ("+string(prof.Provider)+")")
	if prof.ProjectID != "" {
		p.ui.line(0, "Project: "+prof.ProjectID)
	}
	tokens, err := acquireSignIn(ctx, prof, env, deps, p)
	if err != nil {
		return failScrubbed(deps, "sign-in failed: "+err.Error())
	}
	if summary := tokenIdentitySummary(tokens.AccessToken); summary != "" {
		p.ui.line(0, "Signed in as: "+summary)
	}
	gw := deps.gateway(env.BaseURL)
	gw.Project = prof.ProjectID
	table, err := listCatalogue(ctx, gw, tokens.AccessToken, p)
	if err != nil {
		return failSignInGateway(deps, prof.ProjectID, prof.OrganizationID, err)
	}
	p.begin("Saving the sign-in profile")
	if err := saveSignIn(ctx, env, deps, o.profile, old, found, prof, tokens); err != nil {
		p.failed("the profile was not saved")
		return failScrubbed(deps, err.Error())
	}
	p.passed(
		"saved to " + shortHomePath(
			env.UserHome,
			filepath.Join(env.UserHome, filepath.FromSlash(idp.ProfilesFile)),
		),
	)
	p.ui.line(2, "Login checked model access only: no inference request was sent and no tool")
	p.ui.line(2, "was configured. Inspect the profile or print a token with:")
	p.ui.command(4, deps.command()+" doctor --profile "+o.profile)
	p.ui.command(4, deps.command()+" token --profile "+o.profile)
	stdoutPlain := deps.Term.NoVT || deps.Term.StdoutNoVT
	chatModels, nonChatCount := splitChatModels(table)
	if len(chatModels) == 0 {
		chatModels = table
		nonChatCount = 0
	}
	outUI := newUIWithEnv(
		deps.Stdout,
		deps.Term.StdoutTTY && !stdoutPlain,
		deps.Term.StdoutWidth,
		stdoutPlain || plainRequested(env.Environ),
		env.Environ,
	)
	renderModels(outUI, chatModels)
	if nonChatCount > 0 {
		noun := "non-chat models"
		if nonChatCount == 1 {
			noun = "non-chat model"
		}
		outUI.note(
			2,
			fmt.Sprintf(
				"(+ %d %s omitted; coding harnesses use chat models only)",
				nonChatCount,
				noun,
			),
		)
	}
	return 0
}

func tokenIdentitySummary(tok string) string {
	claims, ok := jwtClaims(tok)
	if !ok {
		return ""
	}
	user := tokenUserClaim(claims)
	roles := ""
	if v, present := claims["roles"]; present {
		roles = claimText(v)
	}
	switch {
	case user != "" && roles != "":
		return user + " (roles: " + roles + ")"
	case user != "":
		return user
	case roles != "":
		return "roles: " + roles
	default:
		return ""
	}
}

func splitChatModels(table []models.Model) ([]models.Model, int) {
	chat := make([]models.Model, 0, len(table))
	nonChat := 0
	for _, m := range table {
		if m.IsNonChat() {
			nonChat++
			continue
		}
		chat = append(chat, m)
	}
	return chat, nonChat
}

// profileFrom builds the profile o describes for the gateway at baseURL. A stored profile of the same provider
// supplies what o leaves out, so signing in again needs only --idp --profile.
func (o idpLogin) profileFrom(baseURL string, old idp.Profile, found bool) (idp.Profile, error) {
	if found {
		origin, err := profileOrigin(old)
		if err == nil && origin != baseURL {
			return idp.Profile{}, fmt.Errorf(
				"profile %q is for the gateway at %s; set AIVEN_AI_GATEWAY_BASE_URL to it, "+
					"or run logout --profile %s first",
				o.profile, origin, o.profile,
			)
		}
	}
	provider := idp.Provider(o.provider)
	if provider == "" {
		provider = idp.PKCE
		if found {
			provider = old.Provider
		}
	}
	keep := found && old.Provider == provider
	p := idp.Profile{BaseURL: baseURL, Mode: idp.ModeOIDC, Provider: provider}
	if found {
		p.OrganizationID, p.ProjectID, p.Account = old.OrganizationID, old.ProjectID, old.Account
	}
	if o.organization != "" {
		p.OrganizationID = o.organization
	}
	if o.project != "" {
		p.ProjectID = o.project
	}
	switch provider {
	case idp.PKCE:
		var c idp.OIDCConfig
		if keep && old.OIDC != nil {
			c = *old.OIDC
			c.Scopes = slices.Clone(c.Scopes)
		}
		if o.issuer != "" {
			c.Issuer = o.issuer
		}
		if o.clientID != "" {
			c.ClientID = o.clientID
		}
		if len(o.scopes) > 0 {
			c.Scopes = withSignInScopes(o.scopes)
		}
		if o.redirectHost != "" {
			c.RedirectHost = o.redirectHost
		}
		if c.Issuer == "" || c.ClientID == "" || len(c.Scopes) == 0 {
			return idp.Profile{}, errors.New(
				"oidc-pkce needs --issuer, --client-id and --scope with the gateway API scope",
			)
		}
		p.OIDC = &c
	case idp.EntraAz:
		if o.set["--client-id"] || o.set["--redirect-host"] {
			return idp.Profile{}, errors.New(
				"--client-id and --redirect-host do not apply to entra-az, " +
					"since Azure CLI signs in with its own client",
			)
		}
		var c idp.EntraAzConfig
		if keep && old.EntraAz != nil {
			c = *old.EntraAz
		}
		if o.issuer != "" {
			tenant, err := entraTenant(o.issuer)
			if err != nil {
				return idp.Profile{}, err
			}
			c.Tenant = tenant
		}
		if len(o.scopes) > 0 {
			resource, err := entraResource(o.scopes)
			if err != nil {
				return idp.Profile{}, err
			}
			c.Resource = resource
		}
		if c.Tenant == "" || c.Resource == "" {
			return idp.Profile{}, errors.New(
				"entra-az needs --issuer https://login.microsoftonline.com/<tenant>/v2.0 " +
					"and --scope <application-id-uri>/<scope>",
			)
		}
		p.EntraAz = &c
	case idp.Exec:
		if o.set["--issuer"] || o.set["--client-id"] || o.set["--scope"] || o.set["--redirect-host"] {
			return idp.Profile{}, errors.New("an exec profile takes no issuer, client, scope or redirect")
		}
		if !keep || old.Exec == nil {
			return idp.Profile{}, fmt.Errorf(
				"an exec profile runs a local command, so it is added to ~/%s by hand, "+
					"not by login; login then checks it",
				idp.ProfilesFile,
			)
		}
		c := *old.Exec
		c.Args = slices.Clone(c.Args)
		p.Exec = &c
	}
	return p, p.Validate()
}

// withSignInScopes adds openid and offline_access to the requested scopes: without offline_access the provider
// issues no refresh token, and every expiry would need the browser again.
func withSignInScopes(scopes []string) []string {
	out := []string{}
	for _, s := range append([]string{"openid", "offline_access"}, scopes...) {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// entraTenant is the tenant in an Entra issuer, https://login.microsoftonline.com/<tenant>/v2.0.
func entraTenant(issuer string) (string, error) {
	parts := strings.Split(strings.TrimPrefix(issuer, "https://"), "/")
	if !strings.HasPrefix(issuer, "https://") || len(parts) < 2 || parts[1] == "" ||
		len(parts) > 3 || len(parts) == 3 && parts[2] != "v2.0" {
		return "", errors.New(
			"entra-az needs an Entra issuer, https://login.microsoftonline.com/<tenant>/v2.0",
		)
	}
	return parts[1], nil
}

// entraResource is the application ID URI of the one API scope among scopes: api://<app>/inference names the
// resource api://<app>, which az requests a token for.
func entraResource(scopes []string) (string, error) {
	var api []string
	for _, s := range scopes {
		if !slices.Contains([]string{"openid", "offline_access", "profile", "email"}, s) {
			api = append(api, s)
		}
	}
	if len(api) != 1 {
		return "", errors.New("entra-az needs exactly one --scope naming the gateway API")
	}
	resource, start := api[0], 0
	if i := strings.Index(resource, "://"); i >= 0 {
		start = i + len("://")
	}
	if j := strings.LastIndex(resource[start:], "/"); j > 0 {
		resource = resource[:start+j]
	}
	return resource, nil
}

// acquireSignIn runs the profile's interactive sign-in, or asks its command provider for a token.
func acquireSignIn(
	ctx context.Context,
	prof idp.Profile,
	env config.Env,
	deps Deps,
	p presenter,
) (idp.TokenSet, error) {
	if prof.Provider != idp.PKCE {
		src, err := profileSource(env, deps, prof)
		if err != nil {
			return idp.TokenSet{}, err
		}
		return src.Token(ctx, idp.TokenSet{})
	}
	client := idp.OIDCClient{
		HTTP:     deps.HTTP,
		Issuer:   prof.OIDC.Issuer,
		ClientID: prof.OIDC.ClientID,
		Scopes:   prof.OIDC.Scopes,
		Now:      deps.Now,
	}
	headless := headlessSession(env.Environ, runtime.GOOS)
	waiting := false
	finishWait := func(err error) {
		if !waiting {
			return
		}
		if err != nil {
			p.failed("sign-in did not finish")
			return
		}
		p.passed("signed in")
	}
	if headless {
		p.ui.line(2, "This looks like an SSH or headless session, where no browser opens.")
		p.ui.line(
			2,
			"Without a browser that can reach this host, use --provider entra-az or a local exec profile.",
		)
	}
	tokens, err := client.Login(ctx, idp.Loopback{
		RedirectHost: prof.OIDC.RedirectHost,
		Open: func(authURL string) error {
			p.ui.line(2, "Sign in on this page:")
			p.ui.line(4, authURL)
			if !headless {
				if err := deps.openURL(authURL, env.Environ); err != nil {
					p.ui.line(2, "No browser could be opened; open the page yourself.")
				}
			}
			waiting = true
			p.begin("Waiting for the sign-in to finish")
			return nil
		},
	})
	finishWait(err)
	return tokens, err
}

// headlessSession reports whether no browser can open here: an SSH session, or a Unix desktop-less session.
func headlessSession(environ []string, goos string) bool {
	get := func(name string) string { return config.Lookup(environ, name) }
	if get("SSH_CONNECTION") != "" || get("SSH_TTY") != "" {
		return true
	}
	return goos != "darwin" && goos != "windows" && get("DISPLAY") == "" &&
		get("WAYLAND_DISPLAY") == ""
}

// openBrowser starts the system browser on u and does not wait for it.
func openBrowser(u string, environ []string) error {
	cmd := browserCommand(u, environ)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func browserCommand(u string, environ []string) *exec.Cmd {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	cmd.Env = signInChildEnv(environ)
	return cmd
}

// saveSignIn caches t and saves the profile under the key's lock, so a saved profile always has its
// tokens and a concurrent logout cannot erase them before publication. Replacing a profile with
// another identity removes the previous one's tokens if no active profile still names that key.
func saveSignIn(
	ctx context.Context,
	env config.Env,
	deps Deps,
	name string,
	old idp.Profile,
	found bool,
	prof idp.Profile,
	t idp.TokenSet,
) error {
	key := idp.CacheKey(name, prof)
	replaced := found && idp.CacheKey(name, old) != key
	cache := profileCache(env, deps, name, key)
	var saveErr error
	if err := cache.StoreCommit(ctx, key, t, func() error {
		saveErr = idp.SaveProfile(ctx, env.UserHome, name, prof)
		return saveErr
	}); err != nil {
		if saveErr != nil {
			return fmt.Errorf("save the profile: %w", saveErr)
		}
		return fmt.Errorf("cache the token: %w", err)
	}
	if replaced {
		oldKey := idp.CacheKey(name, old)
		if err := profileCache(env, deps, name, oldKey).Delete(ctx, oldKey); err != nil {
			return fmt.Errorf("profile saved; removing the previous sign-in's tokens failed: %w", err)
		}
	}
	return nil
}

// failSignInGateway reports a model listing the gateway refused for a sign-in token, with the next step that fits.
func failSignInGateway(deps Deps, project, org string, err error) int {
	var he *gateway.HTTPError
	switch {
	case errors.As(err, &he) && he.Status == http.StatusUnauthorized:
		msg := "the gateway rejected the sign-in token (401)"
		if he.Message != "" {
			msg += ": " + he.Message
		}
		return failScrubbed(deps, msg+". Check that your company's sign-in is enrolled with Aiven "+
			"for this organization, or sign in again")
	case errors.Is(err, gateway.ErrProviderCredentialDisabled):
		return failScrubbed(deps, gatewayErrorTextFor(deps.command(), org, err))
	case errors.As(err, &he) && he.Status == http.StatusForbidden && project == "":
		return failScrubbed(deps, err.Error()+
			". If you can use several projects, pass --project <project-uuid>")
	case errors.Is(err, errNoChatModels):
		// errNoChatModels also matches gateway.ErrNoModels, but the project does grant models.
		return failScrubbed(deps, "the sign-in grants no chat models in this project, "+
			"only embedding, rerank or decision models")
	case errors.Is(err, gateway.ErrNoModels):
		return failScrubbed(deps, "the sign-in grants no models in this project")
	}
	return failScrubbed(deps, err.Error())
}

// logoutProfile removes profile name and its cached tokens; key files and other profiles stay.
func logoutProfile(ctx context.Context, name string, env config.Env, deps Deps) int {
	return logoutProfileAfterRemove(ctx, name, env, deps, nil)
}

func logoutProfileAfterRemove(
	ctx context.Context,
	name string,
	env config.Env,
	deps Deps,
	afterRemove func(),
) int {
	// Read-only check first so removing an unknown profile creates neither directories nor locks.
	if _, err := idp.LoadProfile(env.UserHome, name); errors.Is(err, idp.ErrNoProfile) {
		return fail(deps, fmt.Sprintf("no sign-in profile %q; nothing was removed", name))
	} else if err != nil {
		return fail(deps, err.Error())
	}
	// The profile goes first. A token request already past loading it rechecks the profiles file
	// under the cache lock before writing, and Delete takes that lock and rechecks Current too, so
	// neither can a racing refresh leave a token behind nor can this logout erase tokens from a
	// concurrent same-name login.
	prof, found, err := idp.RemoveProfile(ctx, env.UserHome, name)
	if err != nil {
		return fail(deps, "remove the profile: "+err.Error())
	}
	if !found {
		return fail(deps, fmt.Sprintf("no sign-in profile %q; nothing was removed", name))
	}
	if afterRemove != nil {
		afterRemove()
	}
	key := idp.CacheKey(name, prof)
	if err := profileCache(env, deps, name, key).Delete(ctx, key); err != nil {
		return fail(deps, fmt.Sprintf(
			"profile %q removed, but removing its cached tokens failed: %v; delete %s",
			name, err, filepath.Join(env.UserHome, filepath.FromSlash(idp.TokensDir),
				key.String()+".json"),
		))
	}
	_, _ = fmt.Fprintf(
		deps.Stderr,
		"Sign-in profile %q and its cached tokens removed. Key files and other profiles are unchanged;\n"+
			"the identity provider session was not revoked.\n",
		name,
	)
	return 0
}
