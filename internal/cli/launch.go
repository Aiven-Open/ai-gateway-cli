// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/execx"
	"github.com/aiven-open/ai-gateway-cli/internal/fsutil"
	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/claude"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/codex"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/copilot"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/omp"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/opencode"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/pi"
	"github.com/aiven-open/ai-gateway-cli/internal/idp"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

type launchOptions struct {
	tool   string
	native []string
	plain  bool
	// profile names the sign-in profile the session uses instead of the key file.
	profile string
	// project, with profile, selects that project instead of the profile's own, as setup --project does.
	project string
}

// splitLaunch splits launch arguments into launcher flags before the harness name (or --), the
// optional harness name, and literal native arguments forwarded to the harness. A single leading --
// immediately after the harness name is stripped so both forms work identically across shells.
// The value after --profile or --project is never a harness name, so a profile may be called codex.
func splitLaunch(args []string) (before []string, tool string, native []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--profile" || a == "--project" {
			i++
			continue
		}
		if a == "--" {
			return args[:i], "", args[i+1:]
		}
		if setupTools[a].prepare != nil {
			rest := args[i+1:]
			if len(rest) > 0 && rest[0] == "--" {
				rest = rest[1:]
			}
			return args[:i], a, rest
		}
	}
	return args, "", nil
}

// parseLaunch reads launch's arguments; cmd is the launcher as the user ran it, for the hint in its error.
func parseLaunch(args []string, cmd string) (launchOptions, error) {
	before, tool, native := splitLaunch(args)
	o := launchOptions{tool: tool, native: native}
	for i := 0; i < len(before); i++ {
		a := before[i]
		if a == "--plain" {
			o.plain = true
			continue
		}
		if name, _, _ := strings.Cut(a, "="); name == "--profile" {
			v, next, err := flagValue(before, i, "launch")
			if err != nil {
				return launchOptions{}, err
			}
			if !idp.ValidName(v) {
				return launchOptions{}, errors.New(
					"launch: a profile name holds only letters, digits, '.', '_' and '-'",
				)
			}
			o.profile, i = v, next
			continue
		}
		if name, _, _ := strings.Cut(a, "="); name == "--project" {
			v, next, err := flagValue(before, i, "launch")
			if err != nil {
				return launchOptions{}, err
			}
			if !gateway.ValidProject(v) {
				return launchOptions{}, errors.New("launch: --project must be a project UUID")
			}
			o.project, i = v, next
			continue
		}
		return launchOptions{}, errors.New("launch: pass launcher flags before one harness, " +
			"or put native arguments after -- when picking a harness. Run: " + cmd + " launch --help")
	}
	if o.project != "" && o.profile == "" {
		return launchOptions{}, errors.New("launch: --project needs --profile")
	}
	return o, nil
}

func launchCommand(ctx context.Context, args []string, env config.Env, deps Deps) int {
	o, err := parseLaunch(args, deps.command())
	if err != nil {
		return fail(deps, err.Error())
	}
	tool, native := o.tool, o.native
	p := newPresenter(env, deps, o.plain)
	if tool == "" {
		if deps.Prompter == nil {
			return fail(deps, "launch: a harness is required without a terminal")
		}
		picked, err := pickLaunch(deps, p)
		if errors.Is(err, errCancelled) || err == nil && picked == "" {
			p.ui.line(0, "Nothing launched.")
			return 0
		} else if err != nil {
			return fail(deps, err.Error())
		}
		tool = picked
	}
	if o.profile != "" && !supportsSignIn(tool) {
		if _, err := idp.LoadProfile(env.UserHome, o.profile); err != nil {
			return fail(deps, profileError(deps, o.profile, err))
		}
		return fail(deps, errNoSignIn(deps.command(), tool).Error())
	}
	if _, err := deps.Runner.LookPath(tool); err != nil {
		return fail(
			deps,
			tool+" is required but not installed; install it, then run "+
				setupLine(deps.command(), tool, o.profile, o.project),
		)
	}
	if err := moved(env, tool); err != nil {
		return fail(deps, err.Error())
	}
	auth := launchAuth{project: o.project}
	if o.profile != "" {
		if env, auth.profile, auth.signIn, err = loadSignIn(env, deps, o.profile, o.project); err != nil {
			return fail(deps, err.Error())
		}
	}
	p.ui.line(0, "Gateway: "+safe(env.BaseURL))
	switch tool {
	case "claude":
		return launchClaude(ctx, native, env, deps, p, auth)
	case "codex":
		return launchCodex(ctx, native, env, deps, p, auth)
	case "copilot":
		return launchCopilot(ctx, native, env, deps, p, auth)
	case "pi":
		return launchPi(ctx, native, env, deps, p, auth)
	case "opencode":
		return launchOpencode(ctx, native, env, deps, p, auth)
	case "hermes":
		return launchHermes(ctx, native, env, deps, p)
	case "omp":
		return launchOmp(ctx, native, env, deps, p, auth)
	}
	return fail(deps, "unknown harness")
}

// launchAuth is how a launch lists models: the key file when signIn is nil, else the sign-in profile.
type launchAuth struct {
	signIn  *harness.IdP
	profile idp.Profile
	// project is the --project given to launch, which commands it prints repeat.
	project string
}

func launchClaude(
	ctx context.Context,
	args []string,
	env config.Env,
	deps Deps,
	p presenter,
	auth launchAuth,
) int {
	if err := claude.Ready(env.UserHome, env.BaseURL, auth.signIn); err != nil {
		return setupRequired(deps, "claude", err, auth)
	}
	_, table, code := grantedModels(ctx, "claude", env, deps, p, auth)
	if code != 0 {
		return code
	}
	plan, err := claude.Launch(
		claude.Input{
			Table:    table,
			BaseURL:  env.BaseURL,
			UserHome: env.UserHome,
			WorkDir:  env.WorkDir,
			Args:     args,
			IdP:      auth.signIn,
		},
	)
	if err != nil {
		return setupRequired(deps, "claude", err, auth)
	}
	return launch(plan, env, deps, p)
}

func launchCodex(
	ctx context.Context,
	args []string,
	env config.Env,
	deps Deps,
	p presenter,
	auth launchAuth,
) int {
	ready := func(home, baseURL string) (bool, error) {
		return codex.Ready(home, baseURL, auth.signIn)
	}
	return launchTable(ctx, "codex", args, env, deps, p, auth, ready, codex.Launch)
}

func launchCopilot(
	ctx context.Context,
	args []string,
	env config.Env,
	deps Deps,
	p presenter,
	auth launchAuth,
) int {
	return launchTable(ctx, "copilot", args, env, deps, p, auth, copilot.Ready, copilot.Launch)
}

func launchPi(
	ctx context.Context,
	args []string,
	env config.Env,
	deps Deps,
	p presenter,
	auth launchAuth,
) int {
	if env.UserHome != "" {
		if err := pi.SavedCredential(env.UserHome); err != nil {
			return fail(deps, err.Error())
		}
	}
	ready := func(home, baseURL string) (bool, error) {
		return pi.Ready(home, baseURL, auth.signIn)
	}
	return launchTable(ctx, "pi", args, env, deps, p, auth, ready, pi.Launch)
}

func launchOpencode(
	ctx context.Context,
	args []string,
	env config.Env,
	deps Deps,
	p presenter,
	auth launchAuth,
) int {
	ready := func(home, baseURL string) (bool, error) {
		return opencode.Ready(home, env.ConfigHome, baseURL)
	}
	return launchTable(ctx, "opencode", args, env, deps, p, auth, ready, opencode.Launch)
}

func launchOmp(
	ctx context.Context,
	args []string,
	env config.Env,
	deps Deps,
	p presenter,
	auth launchAuth,
) int {
	ready := func(home, baseURL string) (bool, error) {
		return omp.Ready(home, baseURL, auth.signIn)
	}
	return launchTable(ctx, "omp", args, env, deps, p, auth, ready, omp.Launch)
}

// launchHermes checks a stored key before Hermes may run, inspects Hermes once to check its version and wiring, lists
// the catalogue, and re-validates the active profile, config bytes and credential stores at handoff before exec.
func launchHermes(ctx context.Context, args []string, env config.Env, deps Deps, p presenter) int {
	// Reading Hermes's config may prepare its runtime, so a missing key fails before it runs.
	key, code := storedLaunchKey(deps, env)
	if code != 0 {
		return code
	}
	inspected, err := hermes.Inspect(env.UserHome)
	if err != nil {
		return setupRequired(deps, "hermes", err, launchAuth{})
	}
	if err := inspected.Ready(env.BaseURL); err != nil {
		return setupRequired(deps, "hermes", err, launchAuth{})
	}
	table, code := catalogueFor(ctx, key, env, deps, p)
	if code != 0 {
		return code
	}
	var sel harness.ModelSelection
	alias, err := config.LoadModelPref(env.UserHome, env.BaseURL, "hermes")
	if err != nil {
		return fail(deps, err.Error())
	}
	// A preference saved before the catalogue typed its models may name one that cannot serve chat.
	if _, ok := models.FindChat(table, alias); ok {
		sel = harness.ModelSelection{Model: alias}
	}
	plan, err := inspected.Confirm(harness.Input{
		Table:      table,
		BaseURL:    env.BaseURL,
		UserHome:   env.UserHome,
		ConfigHome: env.ConfigHome,
		Args:       args,
		Selection:  sel,
		Command:    deps.command(),
	})
	if err != nil {
		return setupRequired(deps, "hermes", err, launchAuth{})
	}
	return launch(plan, env, deps, p)
}

// launchTable launches a harness whose launch needs only the key, the table and pass-through args.
func launchTable(
	ctx context.Context,
	bin string,
	args []string,
	env config.Env,
	deps Deps,
	p presenter,
	auth launchAuth,
	ready func(string, string) (bool, error),
	prepare func(harness.Input) (harness.Plan, error),
) int {
	needsEnv, err := ready(env.UserHome, env.BaseURL)
	if err != nil {
		return setupRequired(deps, bin, err, auth)
	}
	if bin == "opencode" && auth.signIn == nil {
		if _, err := os.Stat(creds.Path(env.UserHome, env.BaseURL)); err != nil {
			return fail(
				deps,
				"OpenCode requires a key saved for this gateway. Run: "+deps.command()+" login",
			)
		}
	}
	key, table, code := grantedModels(ctx, bin, env, deps, p, auth)
	if code != 0 {
		return code
	}
	var sel harness.ModelSelection
	if isLauncherPrefTool(bin) {
		alias, err := config.LoadModelPref(env.UserHome, env.BaseURL, bin)
		if err != nil {
			return fail(deps, err.Error())
		}
		// A preference saved before the catalogue typed its models may name one that cannot serve chat.
		if _, ok := models.FindChat(table, alias); ok {
			sel = harness.ModelSelection{Model: alias}
		}
	}
	// A note that names a command must keep the sign-in profile: the short form reads the key file.
	relaunch := deps.command()
	if auth.signIn != nil {
		relaunch += " launch" + signInFlags(auth.signIn.Profile, auth.project)
	}
	plan, err := prepare(
		harness.Input{
			Table:      table,
			BaseURL:    env.BaseURL,
			UserHome:   env.UserHome,
			ConfigHome: env.ConfigHome,
			Args:       args,
			Selection:  sel,
			Command:    relaunch,
			IdP:        auth.signIn,
		},
	)
	if err != nil {
		return setupRequired(deps, bin, err, auth)
	}
	if auth.signIn != nil && !plan.UsesIdP {
		return fail(deps, errNoSignIn(deps.command(), bin).Error())
	}
	// A sign-in token expires within the session, so the harness runs the token command instead of reading it here.
	if needsEnv && auth.signIn == nil {
		plan.Env = append(plan.Env, creds.EnvVar+"="+key)
	}
	return launch(plan, env, deps, p)
}

func setupRequired(deps Deps, tool string, err error, auth launchAuth) int {
	if auth.signIn != nil && !supportsSignIn(tool) {
		return fail(deps, errNoSignIn(deps.command(), tool).Error())
	}
	profile := ""
	if auth.signIn != nil {
		profile = auth.signIn.Profile
	}
	return fail(
		deps,
		tool+" setup is missing or incompatible: "+err.Error()+". Run: "+
			setupLine(deps.command(), tool, profile, auth.project),
	)
}

// grantedModels checks harnessBin (unless empty) is installed, then reads the stored key, or with a sign-in profile
// its token, and its model table; a nonzero code means the failure is already reported.
func grantedModels(
	ctx context.Context,
	harnessBin string,
	env config.Env,
	deps Deps,
	p presenter,
	auth launchAuth,
) (string, []models.Model, int) {
	if harnessBin != "" {
		if _, err := deps.Runner.LookPath(harnessBin); err != nil {
			return "", nil, fail(deps, err.Error())
		}
	}
	if auth.signIn != nil {
		tok, err := helperToken(ctx, env, deps, auth.signIn.Profile, auth.profile, false)
		if err != nil {
			return "", nil, failScrubbed(deps, tokenError(deps, auth.signIn.Profile, auth.profile, err))
		}
		gw := deps.gateway(env.BaseURL)
		gw.Project = auth.signIn.ProjectID
		table, err := fetchCatalogue(ctx, gw, tok, p)
		if err != nil {
			return "", nil, failSignInGateway(deps, gw.Project, auth.profile.OrganizationID, err)
		}
		return tok, table, 0
	}
	key, code := storedLaunchKey(deps, env)
	if code != 0 {
		return "", nil, code
	}
	table, code := catalogueFor(ctx, key, env, deps, p)
	if code != 0 {
		return "", nil, code
	}
	return key, table, 0
}

// storedLaunchKey reads the stored key a launch needs; a nonzero code means the failure is already reported.
func storedLaunchKey(deps Deps, env config.Env) (string, int) {
	key, err := storedKey(env)
	if err != nil {
		return "", fail(deps, err.Error())
	}
	if key == "" {
		return "", fail(deps, "no key stored. Run: "+deps.command()+" login")
	}
	return key, 0
}

// catalogueFor lists the key's models; a nonzero code means the failure is already reported.
func catalogueFor(
	ctx context.Context,
	key string,
	env config.Env,
	deps Deps,
	p presenter,
) ([]models.Model, int) {
	table, err := fetchCatalogue(ctx, deps.gateway(env.BaseURL), key, p)
	if err != nil {
		return nil, failGateway(deps, err)
	}
	return table, 0
}

// launch accepts only a session plan, making persistent writes an error at the execution boundary. No inference
// request precedes the exec: the session's own first request is the test.
func launch(plan harness.Plan, env config.Env, deps Deps, p presenter) int {
	if len(plan.Files) != 0 {
		return fail(deps, "launch preparation attempted a persistent configuration write")
	}
	childEnv := make([]string, 0, len(env.Environ))
	for _, kv := range env.Environ {
		name, _, _ := strings.Cut(kv, "=")
		if !config.SameVar(name, creds.EnvVar) &&
			!config.SameVar(name, config.TokenVar) &&
			!config.SameVar(name, InvokedAsVar) {
			childEnv = append(childEnv, kv)
		}
	}
	for _, w := range plan.Warnings {
		p.ui.line(2, w)
	}
	p.ui.line(2, "Starting "+toolLabel(plan.Argv[0])+"; the session now owns this terminal.")
	restoreAllVT()
	if err := deps.Runner.Exec(plan.Argv[0], plan.Argv, execx.Merge(childEnv, plan.Env)); err != nil {
		return fail(deps, err.Error())
	}
	return 0
}

// backupNames picks each file's backup name once per run, so the previews, the write and the report all name the copy
// that is made, even if another run takes the next name meanwhile.
type backupNames struct {
	now    time.Time
	picked map[string]string
}

func (b backupNames) name(path string) string {
	if b.picked[path] == "" {
		b.picked[path] = fsutil.BackupPath(path, b.now)
	}
	return b.picked[path]
}
