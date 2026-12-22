// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/idp"
	"github.com/aiven-open/ai-gateway-cli/internal/redact"
)

// printToken prints the named profile's access token, and only it, for a tool's token helper: stdout gets the token and
// a newline on success and nothing on failure, so a tool can never mistake an error for a token. Tools run this every
// few minutes, so it reads no terminal and only refreshes when the cached token is near expiry, or with --refresh,
// after the gateway refused it. With --gateway it prints nothing unless the profile signs in to that gateway, and it
// never prints a token that expires within idp.MinHelperTTL, for which the tools keep it.
func printToken(ctx context.Context, args []string, env config.Env, deps Deps) int {
	// A tool may start this with a stdin it never closes; nothing here reads it, and nothing it starts may wait on it.
	if c, ok := deps.Stdin.(io.Closer); ok {
		_ = c.Close()
	}
	o, err := parseTokenArgs(deps.command(), args)
	if err != nil {
		return failScrubbed(deps, err.Error())
	}
	name := o.profile
	prof, err := idp.LoadProfile(env.UserHome, name)
	if err != nil {
		return failScrubbed(deps, profileError(deps, name, err))
	}
	if o.gateway != "" {
		origin, err := profileOrigin(prof)
		if err != nil {
			return failScrubbed(deps, fmt.Sprintf("profile %q: %v", name, err))
		}
		if origin != o.gateway {
			return fail(deps, fmt.Sprintf(
				"profile %q signs in to %s, not the gateway this tool was set up for; "+
					"sign in to that gateway under another profile, then run setup again",
				name, origin,
			))
		}
	}
	tok, err := helperToken(ctx, env, deps, name, prof, o.refresh, o.refusedDigest)
	if err != nil {
		return failScrubbed(deps, tokenError(deps, name, prof, err))
	}
	// The tools read stdout as a JWT; a provider can return any bearer value, which the gateway would refuse anyway.
	if !redact.JWSShaped(tok) {
		return fail(deps, fmt.Sprintf(
			"profile %q: the identity provider returned an access token that is not a JWT, "+
				"which the gateway does not accept; check the profile's provider configuration",
			name,
		))
	}
	if _, err := io.WriteString(deps.Stdout, tok+"\n"); err != nil {
		return failScrubbed(deps, "write the token: "+err.Error())
	}
	return 0
}

// parseProfileArgs reads `--profile <name>` or `--profile=<name>` and nothing else; required says whether it must be
// given. The error never repeats an argument, which may be a pasted credential.
func parseProfileArgs(cmd, launcher string, args []string, required bool) (string, error) {
	var name string
	for i := 0; i < len(args); i++ {
		flag, _, _ := strings.Cut(args[i], "=")
		if flag != "--profile" {
			return "", errors.New(cmd + ": unexpected argument. Run: " + launcher + " --help")
		}
		v, next, err := flagValue(args, i, cmd)
		if err != nil {
			return "", err
		}
		name, i = v, next
	}
	if name == "" && required {
		return "", errors.New(cmd + ": --profile <name> is required")
	}
	if name != "" && !idp.ValidName(name) {
		return "", errors.New(cmd + ": a profile name holds only letters, digits, '.', '_' and '-'")
	}
	return name, nil
}

// tokenOptions are the arguments of token: the profile, the gateway origin the calling tool sends the token to,
// normalised as config.Load does, whether the gateway refused the token the tool holds, and optionally the
// non-secret SHA-256 digest of that refused token so concurrent or delayed retries coalesce.
type tokenOptions struct {
	profile, gateway, refusedDigest string
	refresh                         bool
}

// parseTokenArgs reads token's --profile <name>, required, --gateway <url>, --refresh and --refused-digest <sha256>.
// Like parseProfileArgs, its errors never repeat an argument.
func parseTokenArgs(launcher string, args []string) (tokenOptions, error) {
	var o tokenOptions
	var profile []string
	for i := 0; i < len(args); i++ {
		flag, _, _ := strings.Cut(args[i], "=")
		switch {
		case args[i] == "--refresh":
			o.refresh = true
		case flag == "--refused-digest":
			v, next, err := flagValue(args, i, "token")
			if err != nil {
				return o, err
			}
			if !idp.ValidTokenDigest(v) {
				return o, errors.New("token: --refused-digest must be a 64-character lowercase hex SHA-256")
			}
			o.refusedDigest, i = v, next
		case flag == "--profile":
			_, next, err := flagValue(args, i, "token")
			if err != nil {
				return o, err
			}
			profile = append(profile, args[i:next+1]...)
			i = next
		case flag == "--gateway":
			v, next, err := flagValue(args, i, "token")
			if err != nil {
				return o, err
			}
			env, err := config.Load([]string{"AIVEN_AI_GATEWAY_BASE_URL=" + v})
			if err != nil {
				return o, errors.New("token: --gateway needs an HTTPS gateway origin")
			}
			o.gateway, i = env.BaseURL, next
		default:
			return o, errors.New("token: unexpected argument. Run: " + launcher + " --help")
		}
	}
	if o.refusedDigest != "" && !o.refresh {
		return o, errors.New("token: --refused-digest requires --refresh")
	}
	name, err := parseProfileArgs("token", launcher, profile, true)
	o.profile = name
	return o, err
}

// helperToken returns name's access token from the cache, refreshing it through its provider when near expiry,
// enforcing idp.MinHelperTTL so tokens expiring sooner are refused. refresh replaces a fresh cached token, which the
// gateway has refused.
func helperToken(
	ctx context.Context,
	env config.Env,
	deps Deps,
	name string,
	p idp.Profile,
	refresh bool,
	refusedDigest string,
) (string, error) {
	src, err := profileSource(env, deps, p)
	if err != nil {
		return "", err
	}
	key := idp.CacheKey(name, p)
	c := profileCache(env, deps, name, key)
	c.MinRemaining = idp.MinHelperTTL
	if refresh {
		return c.Refresh(ctx, key, src, refusedDigest)
	}
	return c.Token(ctx, key, src)
}

// profileCache is the token cache for profile name's identity key. It writes a refreshed token only while the
// profiles file still holds that identity, so a token request racing logout --profile cannot leave a token behind.
func profileCache(env config.Env, deps Deps, name string, key idp.Key) idp.Cache {
	return idp.Cache{UserHome: env.UserHome, Now: deps.Now, Current: func() error {
		p, err := idp.LoadProfile(env.UserHome, name)
		if errors.Is(err, idp.ErrNoProfile) || err == nil && idp.CacheKey(name, p) != key {
			return idp.ErrNotCurrent
		}
		return err
	}}
}

// profileSource is p's provider, running commands with toolPATH so az is found from an IDE started outside a shell.
func profileSource(env config.Env, deps Deps, p idp.Profile) (idp.Source, error) {
	environ := toolPATH(signInChildEnv(env.Environ), runtime.GOOS)
	src, err := p.Source(deps.HTTP, environ)
	if err != nil {
		return nil, err
	}
	// exec.Command looks a bare name up on this process's PATH, not the one the command gets, so az is found here.
	if az, ok := src.(idp.EntraAzSource); ok && az.Program == "" && runtime.GOOS != "windows" {
		if path := lookPathIn("az", pathOf(environ)); path != "" {
			az.Program = path
			src = az
		}
	}
	return src, nil
}

func signInChildEnv(environ []string) []string {
	// A nil Env would make exec inherit the process environment.
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if !config.SameVar(name, config.TokenVar) && !config.SameVar(name, creds.EnvVar) {
			out = append(out, kv)
		}
	}
	return out
}

// guiToolDirs are where Homebrew and most installers put az and token helpers. An IDE started from the macOS Dock
// or Finder runs its tools with launchd's PATH, which has neither.
var guiToolDirs = []string{"/opt/homebrew/bin", "/usr/local/bin"}

// toolPATH is environ with each of guiToolDirs it lacks put first on PATH. Windows installers register their own
// directories on PATH, so it is unchanged there.
func toolPATH(environ []string, goos string) []string {
	if goos == "windows" {
		return environ
	}
	out := slices.Clone(environ)
	at, current := -1, ""
	for i, kv := range out {
		if name, v, _ := strings.Cut(kv, "="); name == "PATH" {
			at, current = i, v
		}
	}
	var dirs []string
	if current != "" {
		dirs = strings.Split(current, ":")
	}
	var missing []string
	for _, d := range guiToolDirs {
		if !slices.Contains(dirs, d) {
			missing = append(missing, d)
		}
	}
	if len(missing) == 0 {
		return out
	}
	path := "PATH=" + strings.Join(append(missing, dirs...), ":")
	if at < 0 {
		return append(out, path)
	}
	out[at] = path
	return out
}

// pathOf is the last PATH value in environ.
func pathOf(environ []string) string {
	var path string
	for _, kv := range environ {
		if name, v, _ := strings.Cut(kv, "="); name == "PATH" {
			path = v
		}
	}
	return path
}

// lookPathIn finds name as an executable regular file in an absolute directory of path, or returns "". Relative
// entries are skipped, so the working directory cannot supply the program.
func lookPathIn(name, path string) string {
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() &&
			info.Mode().Perm()&0o111 != 0 {
			return candidate
		}
	}
	return ""
}

// launcherPath is the absolute path tools run for a token: this launcher as found on PATH, so a Homebrew or npm
// symlink stays valid across upgrades. npx runs it from a cache it may delete, which tools cannot rely on.
func launcherPath(deps Deps) (string, error) {
	const install = "install aiven-ai-gateway (npm install -g @aivenio/ai-gateway, or Homebrew), " +
		"then retry"
	cmd := deps.command()
	if cmd == npxName {
		return "", errors.New(
			"sign-in profiles need an installed launcher: npx runs it from a temporary cache; " + install,
		)
	}
	path, err := deps.Runner.LookPath(cmd)
	if err != nil {
		return "", fmt.Errorf("%s is not on PATH, so tools cannot run it for a token; %s", cmd, install)
	}
	if !filepath.IsAbs(path) {
		if path, err = filepath.Abs(path); err != nil {
			return "", err
		}
	}
	if slices.Contains(strings.Split(filepath.ToSlash(path), "/"), "_npx") {
		return "", errors.New("the launcher on PATH is in npx's temporary cache; " + install)
	}
	return path, nil
}

// signInFor is the harness view of profile name: its launcher command, its gateway and the project its requests
// select, project when given, else the profile's.
func signInFor(deps Deps, name string, p idp.Profile, project string) (*harness.IdP, error) {
	command, err := launcherPath(deps)
	if err != nil {
		return nil, err
	}
	origin, err := profileOrigin(p)
	if err != nil {
		return nil, err
	}
	if project == "" {
		project = p.ProjectID
	}
	return &harness.IdP{Profile: name, ProjectID: project, Command: command, Gateway: origin}, nil
}

// profileOrigin is p's gateway as config.Load normalises one: lower case, no default port and no trailing slash, so
// files written for it name the same gateway as AIVEN_AI_GATEWAY_BASE_URL does.
func profileOrigin(p idp.Profile) (string, error) {
	env, err := config.Load([]string{"AIVEN_AI_GATEWAY_BASE_URL=" + p.BaseURL})
	if err != nil {
		return "", fmt.Errorf("profile base_url: %w", err)
	}
	return env.BaseURL, nil
}

// signInFlags repeat a sign-in selection in a printed command: --profile and, when one was given, --project, so the
// command authenticates as and selects what this run checked. Both values hold no character a shell treats specially.
func signInFlags(profile, project string) string {
	if profile == "" {
		return ""
	}
	flags := " --profile " + profile
	if project != "" {
		flags += " --project " + project
	}
	return flags
}

// setupLine is the setup command for tool, with --idp and signInFlags when profile is set and tool supports sign-in.
func setupLine(cmd, tool, profile, project string) string {
	line := cmd + " setup " + tool
	if profile != "" && supportsSignIn(tool) {
		line += " --idp" + signInFlags(profile, project)
	}
	return line
}

// loadSignIn loads profile name for setup or launch and points env at its gateway.
func loadSignIn(
	env config.Env,
	deps Deps,
	name, project string,
) (config.Env, idp.Profile, *harness.IdP, error) {
	p, err := idp.LoadProfile(env.UserHome, name)
	if err != nil {
		return env, idp.Profile{}, nil, errors.New(profileError(deps, name, err))
	}
	if env.BaseURL, err = profileOrigin(p); err != nil {
		return env, idp.Profile{}, nil, err
	}
	signIn, err := signInFor(deps, name, p, project)
	if err != nil {
		return env, idp.Profile{}, nil, err
	}
	return env, p, signIn, nil
}

func profileError(deps Deps, name string, err error) string {
	if errors.Is(err, idp.ErrNoProfile) {
		return fmt.Sprintf(
			"no sign-in profile %q. Run: %s login --idp --profile %s "+
				"--issuer <url> --client-id <id> --scope <scope>",
			name,
			deps.command(),
			name,
		)
	}
	return err.Error()
}

// tokenError adds the next step to a failed token request. Azure CLI keeps its own sign-in, which its error names.
func tokenError(deps Deps, name string, p idp.Profile, err error) string {
	if errors.Is(err, idp.ErrLoginRequired) && p.Provider != idp.EntraAz {
		return fmt.Sprintf(
			"profile %q: %v. Run: %s login --idp --profile %s",
			name, err, deps.command(), name,
		)
	}
	return fmt.Sprintf("profile %q: %v", name, err)
}

// scrub hides anything shaped like a credential, JWTs included, in a message for stderr. Terminal control sequences
// and control/bidi characters go first, so a coloured or split token cannot evade redaction and be reassembled by
// safe() afterwards.
func scrub(s string) string {
	return redact.SanitizeLine(s, "[redacted]")
}

func failScrubbed(deps Deps, msg string) int {
	return fail(deps, scrub(strings.ReplaceAll(msg, "\n", "; ")))
}
