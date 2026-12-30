// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/creds"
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

// setupTools describe additive persistent wiring and its direct native invocation, which quotes every token taken
// from the catalogue: the printed command is meant to be pasted into a shell.
// A tool with a bin can also be made to use the gateway by default, after which bin alone starts it on Aiven.
// moved lists variables that redirect the native configuration away from the supported destinations.
var setupTools = map[string]struct {
	prepare func(
		config.Env, []models.Model, bool, harness.ModelSelection, *harness.IdP,
	) (harness.Plan, error)
	run         func(config.Env, []models.Model, harness.ModelSelection) string
	bin         string
	moved       []string
	supportsIdP bool
}{
	"pi": {
		userConfig(pi.Setup),
		func(_ config.Env, t []models.Model, sel harness.ModelSelection) string {
			return modelCommand(runtime.GOOS, "pi --model ", pi.ModelFor(t, sel))
		},
		"pi",
		[]string{"PI_CODING_AGENT_DIR"},
		true,
	},
	"opencode": {
		userConfig(opencode.Setup),
		// OpenCode v2 rejects -m/--model on the root command and reads `model` from global
		// opencode.json, so directCommand prints bare `opencode` when Aiven is the default and
		// omits a line otherwise.
		nil,
		"opencode",
		[]string{"OPENCODE_CONFIG", "OPENCODE_CONFIG_DIR"},
		false,
	},
	"codex": {
		userConfig(codex.Setup),
		func(config.Env, []models.Model, harness.ModelSelection) string { return "codex -p aiven" },
		"codex",
		[]string{"CODEX_HOME"},
		true,
	},
	"copilot": {
		userConfig(copilot.Setup),
		func(_ config.Env, t []models.Model, sel harness.ModelSelection) string {
			return modelCommand(runtime.GOOS, "copilot --model ", copilot.ModelFor(t, sel))
		},
		"copilot",
		[]string{
			"COPILOT_HOME", "COPILOT_PROVIDERS_CONFIG", "COPILOT_PROVIDER_BASE_URL",
		},
		false,
	},
	"claude": {
		connectClaude,
		func(env config.Env, _ []models.Model, _ harness.ModelSelection) string {
			return claudeDirectCommand(runtime.GOOS, env.UserHome)
		},
		"claude",
		[]string{"CLAUDE_CONFIG_DIR"},
		true,
	},
	"hermes": {
		userConfig(hermes.Setup),
		func(_ config.Env, t []models.Model, sel harness.ModelSelection) string {
			return modelCommand(
				runtime.GOOS,
				"hermes --provider "+hermes.Provider+" -m ",
				hermes.ModelFor(t, sel),
			)
		},
		"hermes",
		[]string{
			"HERMES_HOME", "HERMES_DATA_DIR_SUFFIX", "HERMES_MANAGED_DIR",
			"HERMES_CONFIG_BACKEND", "HERMES_IGNORE_USER_CONFIG", "HERMES_MANAGED",
			"HERMES_TUI_GATEWAY_URL", "HERMES_SAFE_MODE",
		},
		false,
	},
	"omp": {
		userConfig(omp.Setup),
		func(_ config.Env, t []models.Model, sel harness.ModelSelection) string {
			return modelCommand(runtime.GOOS, "omp --model ", omp.ModelFor(t, sel))
		},
		"omp",
		[]string{"PI_CODING_AGENT_DIR", "OMP_PROFILE", "PI_PROFILE", "PI_CONFIG_DIR"},
		true,
	},
}

// supportsSignIn reports whether tool has a sign-in profile adapter.
func supportsSignIn(tool string) bool {
	return setupTools[tool].supportsIdP
}

// claudeDirectCommand formats Claude's direct --settings invocation for the target OS. On Windows it uses the
// resolved userHome path when one literal form works identically in both cmd.exe and PowerShell, and returns ""
// otherwise so callers rely on `aiven-ai-gateway launch claude`.
func claudeDirectCommand(goos, userHome string) string {
	if goos == "windows" {
		path := strings.ReplaceAll(claude.SettingsFile, "/", `\`)
		if userHome != "" {
			path = strings.TrimRight(userHome, `\/`) + `\` + path
		}
		quoted, ok := windowsSharedQuote(path)
		if !ok {
			return ""
		}
		return "claude --settings " + quoted
	}
	return "claude --settings ~/" + claude.SettingsFile
}

// moved refuses redirects that would make setup and the Console's native instructions name different files.
func moved(env config.Env, tool string) error {
	for _, kv := range env.Environ {
		name, v, _ := strings.Cut(kv, "=")
		matches := func(m string) bool { return config.SameVar(name, m) }
		if v != "" && slices.ContainsFunc(setupTools[tool].moved, matches) {
			return fmt.Errorf("%s is set, so %s would not read the config aiven-ai-gateway writes; "+
				"clear %s in your environment and rerun, or configure %s by hand", name, tool, name, tool)
		}
	}
	return nil
}

func userConfig(
	prepare func(harness.Input) (harness.Plan, error),
) func(
	config.Env, []models.Model, bool, harness.ModelSelection, *harness.IdP,
) (harness.Plan, error) {
	return func(
		env config.Env,
		t []models.Model,
		asDefault bool,
		sel harness.ModelSelection,
		signIn *harness.IdP,
	) (harness.Plan, error) {
		return prepare(setupInput(env, t, asDefault, sel, signIn))
	}
}

// setupInput is the harness input a setup target plans from.
func setupInput(
	env config.Env,
	table []models.Model,
	asDefault bool,
	sel harness.ModelSelection,
	signIn *harness.IdP,
) harness.Input {
	return harness.Input{
		Table:      table,
		BaseURL:    env.BaseURL,
		UserHome:   env.UserHome,
		ConfigHome: env.ConfigHome,
		Default:    asDefault,
		Selection:  sel,
		IdP:        signIn,
	}
}

func connectClaude(
	env config.Env,
	t []models.Model,
	asDefault bool,
	sel harness.ModelSelection,
	signIn *harness.IdP,
) (harness.Plan, error) {
	return claude.Setup(
		claude.Input{
			Table:     t,
			BaseURL:   env.BaseURL,
			UserHome:  env.UserHome,
			WorkDir:   env.WorkDir,
			Default:   asDefault,
			Selection: sel,
			IdP:       signIn,
		},
	)
}

// errNoSignIn refuses a sign-in profile for a tool whose setup or launch does not use one yet, rather than
// configuring it with the key file.
func errNoSignIn(cmd, tool string) error {
	return fmt.Errorf(
		"%s cannot use a sign-in profile yet; set it up with a gateway key instead: %s setup %s",
		tool, cmd, tool,
	)
}

const connectPrompt = "Paste your Aiven AI Gateway API key (hidden): "

type setupOptions struct {
	tool                  string
	fromStdin, yes, plain bool
	// idp sets the tools up with sign-in profile, sending project when it is set, instead of a key.
	idp              bool
	profile, project string
}

// parseSetup rejects unknown inputs without echoing a possible pasted credential.
func parseSetup(args []string, cmd string) (setupOptions, error) {
	var o setupOptions
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch name, _, _ := strings.Cut(a, "="); {
		case a == "--key-stdin":
			o.fromStdin = true
		case a == "--yes" || a == "-y":
			o.yes = true
		case a == "--plain":
			o.plain = true
		case a == "--idp":
			o.idp = true
		case name == "--profile" || name == "--project":
			v, next, err := flagValue(args, i, "setup")
			if err != nil {
				return setupOptions{}, err
			}
			i = next
			if name == "--profile" {
				o.profile = v
			} else {
				o.project = v
			}
		case setupTools[a].prepare != nil && o.tool == "":
			o.tool = a
		case name == "--key" || name == "--api-key":
			return setupOptions{}, errors.New(
				"do not pass API keys on the command line; use --key-stdin or interactive prompt",
			)
		default:
			return setupOptions{}, errors.New(
				"setup: unexpected argument. Run: " + cmd + " setup --help",
			)
		}
	}
	switch {
	case !o.idp && (o.profile != "" || o.project != ""):
		return setupOptions{}, errors.New("setup: --profile and --project need --idp")
	case !o.idp:
		return o, nil
	case o.fromStdin:
		return setupOptions{}, errors.New("setup: --idp uses a sign-in profile, not --key-stdin")
	case o.profile == "":
		return setupOptions{}, errors.New("setup --idp: --profile <name> is required")
	case !idp.ValidName(o.profile):
		return setupOptions{}, errors.New(
			"setup --idp: a profile name holds only letters, digits, '.', '_' and '-'",
		)
	case o.project != "" && !gateway.ValidProject(o.project):
		return setupOptions{}, errors.New("setup --idp: --project must be a project UUID")
	}
	return o, nil
}

type setupStep int

const (
	stepHarnesses setupStep = iota
	stepModels
	stepDirect
	stepReview
)

type toolDraft struct {
	selection harness.ModelSelection
	label     string
	set       bool
}

type setupTarget struct {
	out          *targetOutcome
	snapshot     harness.Plan
	plan         harness.Plan
	nativeFile   string
	nativeErr    error
	planSel      harness.ModelSelection
	currentPref  string
	existing     configuredModel
	badge        string
	preflightErr error
	missing      bool
	// hermes is the single per-run inspection of Hermes's version and resolved configuration.
	hermes hermes.Inspection
	// deferred means the binary may have side effects, so its snapshot waits for the user's approval.
	deferred bool
}

func (t *setupTarget) prepare(
	env config.Env,
	table []models.Model,
	asDefault bool,
	sel harness.ModelSelection,
	signIn *harness.IdP,
) (harness.Plan, error) {
	if t.out.tool == "hermes" {
		return t.hermes.Setup(setupInput(env, table, asDefault, sel, signIn))
	}
	return setupTools[t.out.tool].prepare(env, table, asDefault, sel, signIn)
}

type setupSession struct {
	ctx        context.Context
	env        config.Env
	deps       Deps
	opts       setupOptions
	p          presenter
	run        *setupRun
	gw         gateway.Client
	key        string
	table      []models.Model
	missing    []string
	candidates []*setupTarget
	selected   []*setupTarget
	modelDraft map[string]toolDraft
	probeCache map[probeKey]probeResult
	// signIn, with --idp, is the profile the tools are set up with; key then holds its access token, which is
	// used for the checks and never saved as a key.
	signIn  *harness.IdP
	profile idp.Profile
	// refreshed is the token set the sign-in check obtained without writing the cache, published only once a
	// change is approved.
	refreshed *idp.Refreshed
}

func setup(ctx context.Context, args []string, env config.Env, deps Deps) int {
	o, err := parseSetup(args, deps.command())
	if err != nil {
		return fail(deps, err.Error())
	}
	if env.UserHome == "" {
		return fail(deps, config.ErrNoHome.Error())
	}
	p := newPresenter(env, deps, o.plain)
	if o.tool == "" && deps.Prompter == nil {
		return fail(
			deps,
			"setup: a harness is required without a terminal; use login for credential-only input",
		)
	}
	var (
		prof   idp.Profile
		signIn *harness.IdP
	)
	if o.idp {
		// Reading the profile writes nothing, so a missing or broken one fails before any prompt.
		if env, prof, signIn, err = loadSignIn(env, deps, o.profile, o.project); err != nil {
			return fail(deps, err.Error())
		}
		p.profile, p.project = o.profile, o.project
	}
	printIntro(p.ui, signIn != nil)
	credential := "not saved by this run; no key was checked"
	if signIn != nil {
		credential = "sign-in profile " + signIn.Profile + "; no key file is read or written"
	}
	s := &setupSession{
		ctx:  ctx,
		env:  env,
		deps: deps,
		opts: o,
		p:    p,
		run: &setupRun{
			env: env, p: p, credential: credential,
			profile: o.profile, project: o.project,
		},
		gw:         deps.gateway(env.BaseURL),
		modelDraft: map[string]toolDraft{},
		probeCache: map[probeKey]probeResult{},
		signIn:     signIn,
		profile:    prof,
	}
	if signIn != nil {
		s.gw.Project = signIn.ProjectID
	}
	return s.execute()
}

// signInToken returns the profile's access token from the cache, or from its provider without a prompt when the cached
// one is near expiry or missing. It runs before approval, so it writes nothing, not even the token cache, and spends
// no oidc-pkce refresh grant, which the provider may revoke once rotated: a near-expiry oidc-pkce token that still
// satisfies idp.MinHelperTTL is used as it is, and an expired one needs login first. A token an exec or entra-az
// provider returned waits in s.refreshed for publishSignIn.
func (s *setupSession) signInToken() (string, error) {
	if !s.p.ui.color {
		s.p.ui.heading("Sign-in check")
	}
	project := s.signIn.ProjectID
	if project == "" {
		project = "none; the gateway uses your only project"
	}
	s.p.ui.line(2, "Using sign-in profile "+s.signIn.Profile+" ("+string(s.profile.Provider)+
		"), project: "+project)
	src, err := profileSource(s.env, s.deps, s.profile)
	if err != nil {
		return "", errors.New(tokenError(s.deps, s.signIn.Profile, s.profile, err))
	}
	key := idp.CacheKey(s.signIn.Profile, s.profile)
	c := profileCache(s.env, s.deps, s.signIn.Profile, key)
	c.MinRemaining = idp.MinHelperTTL
	tok, refreshed, err := c.Peek(s.ctx, key, src)
	if errors.Is(err, idp.ErrLoginRequired) && s.profile.Provider == idp.PKCE {
		// Peek spends no refresh grant before approval, so an expired oidc-pkce sign-in needs one first.
		return "", fmt.Errorf(
			"profile %q: the cached sign-in token is missing or expired, and setup does not refresh "+
				"a sign-in before you approve a change. Run: %s login --idp --profile %s first",
			s.signIn.Profile, s.p.cmd, s.signIn.Profile,
		)
	}
	if err != nil {
		return "", errors.New(tokenError(s.deps, s.signIn.Profile, s.profile, err))
	}
	s.refreshed = refreshed
	return tok, nil
}

// publishSignIn caches the token the sign-in check obtained, once the run may write. The tools refresh a token
// themselves, so a failure costs only a refresh and is reported as a warning.
func (s *setupSession) publishSignIn() {
	if s.refreshed == nil {
		return
	}
	key := idp.CacheKey(s.signIn.Profile, s.profile)
	if err := profileCache(
		s.env,
		s.deps,
		s.signIn.Profile,
		key,
	).Publish(s.ctx, key, s.refreshed); err != nil {
		msg := "warning: caching the sign-in token failed: " + err.Error()
		_, _ = fmt.Fprintln(s.deps.Stderr, scrub(msg))
	}
	s.refreshed = nil
}

// signInFailure ends a run whose sign-in or model listing failed, as sharedFailure does for a key.
func (s *setupSession) signInFailure(stage string, err error) int {
	if errors.Is(err, gateway.ErrUnauthorized) || errors.As(err, new(*gateway.HTTPError)) ||
		errors.Is(err, gateway.ErrNoModels) {
		_ = failSignInGateway(s.deps, s.signIn.ProjectID, s.profile.OrganizationID, err)
	} else {
		_ = failScrubbed(s.deps, err.Error())
	}
	for _, o := range s.run.targets {
		if o.status == statusPending {
			o.reason = "not attempted: " + stage + " failed"
		}
	}
	s.run.finish()
	return 1
}

func (s *setupSession) execute() int {
	// Step 1: Local discovery first (zero network, 1 ms).
	if s.opts.tool != "" {
		t := s.preflightTool(s.opts.tool)
		s.run.targets = []*targetOutcome{t.out}
		if t.preflightErr != nil {
			return s.failNamed(t)
		}
		s.candidates = []*setupTarget{t}
		s.selected = []*setupTarget{t}
	} else {
		installed, missing := discoverTools(s.deps)
		s.missing = missing
		if len(installed) == 0 {
			s.p.ui.line(0, "No supported coding harnesses found on PATH.")
			s.p.ui.line(0, "Supported harnesses: "+strings.Join(toolNames, ", ")+".")
			s.p.ui.line(0, "Install one, then run: "+s.p.cmd+" setup")
			s.p.ui.line(0, "Run '"+s.p.cmd+" login' to save your key now.")
			return 0
		}
		for _, tool := range installed {
			s.candidates = append(s.candidates, s.preflightTool(tool))
		}
	}

	// Step 2: Opening rail header + obtain & validate key + fetch /v1/models.
	if s.p.ui.color {
		s.p.ui.railStart("Aiven AI Gateway " + s.p.ui.th.g.dot + " " + safe(s.env.BaseURL))
	} else {
		s.p.ui.line(0, "Gateway: "+safe(s.env.BaseURL))
	}
	var (
		key   string
		table []models.Model
		err   error
	)
	if s.signIn != nil {
		if key, err = s.signInToken(); err != nil {
			return s.signInFailure("the sign-in", err)
		}
	} else if key, table, err = obtainKey(s.ctx, s.env, s.deps, s.p, s.opts); err != nil {
		return s.run.sharedFailure(s.deps, "reading the key", err)
	}
	s.key = key
	if table == nil {
		if table, err = fetchCatalogue(s.ctx, s.gw, s.key, s.p); err != nil {
			if s.signIn != nil {
				return s.signInFailure("the model access check", err)
			}
			return s.run.sharedFailure(s.deps, "the model access check", err)
		}
	}
	s.table = table
	s.run.table = table
	if note := providerBillingNote(table); note != "" {
		s.p.ui.railNote(note)
	}

	// Step 3: Obtain permission for a binary with side effects, then populate read-only baselines and live Beat 1
	// badges for every candidate.
	if s.opts.tool != "" {
		if err := s.authorizeDeferred(s.candidates, false); err != nil {
			if errors.Is(err, errHermesConsent) {
				return fail(s.deps, err.Error())
			}
			return s.run.cancelAfterKey(s.deps, s.table, err)
		}
	}
	s.inspectCandidates()
	if s.opts.tool != "" {
		if t := s.candidates[0]; t.preflightErr != nil {
			return s.failNamed(t)
		}
	}

	// Step 4: Reversible 3-Beat + Review loop.
	approved, exitCode, done := s.runBeats()
	if done {
		return exitCode
	}

	// Step 5: Guarded save & write (never save key or prefs when 0 configurations were approved).
	return s.commitApproved(approved)
}

func (s *setupSession) preflightTool(tool string) *setupTarget {
	t := &setupTarget{out: &targetOutcome{tool: tool}}
	if s.signIn != nil && !supportsSignIn(tool) {
		t.preflightErr = errNoSignIn(s.p.cmd, tool)
		t.badge = "! config error"
		return t
	}
	err := moved(s.env, tool)
	if err == nil && tool == "pi" && runtime.GOOS == "windows" {
		_, err = pi.WindowsShell(
			s.env.Environ,
			func(path string) bool { _, err := os.Stat(path); return err == nil },
			s.deps.Runner.LookPath,
		)
	}
	if _, lookup := s.deps.Runner.LookPath(tool); err == nil && lookup != nil {
		t.missing = true
		err = fmt.Errorf(
			"%s is required but not installed; install it, then run %s",
			tool,
			setupLine(s.p.cmd, tool, s.opts.profile, s.opts.project),
		)
	}
	if err != nil {
		t.preflightErr = err
		t.badge = "! config error"
		return t
	}
	if tool == "hermes" {
		// Running hermes (--version and config queries) may prepare its runtime on first use, so inspection waits for
		// consent.
		t.deferred = true
		t.badge = "checks after selection"
		return t
	}
	t.snapshot, t.nativeErr, err = prepareSnapshot(s.env, tool, s.signIn)
	if err == nil && s.signIn != nil && !t.snapshot.UsesIdP {
		err = errNoSignIn(s.p.cmd, tool)
	}
	if err != nil {
		t.preflightErr = err
		t.badge = "! config error"
	}
	return t
}

// failNamed ends a named setup run whose only tool cannot be inspected.
func (s *setupSession) failNamed(t *setupTarget) int {
	if t.missing {
		t.out.status = statusMissing
	} else {
		t.out.status = statusFailed
	}
	t.out.reason = t.preflightErr.Error()
	_ = fail(s.deps, t.out.tool+": "+t.preflightErr.Error())
	return s.run.finish()
}

func (s *setupSession) inspectCandidates() {
	for _, t := range s.candidates {
		if t.preflightErr != nil || t.deferred {
			continue
		}
		s.inspectTarget(t)
	}
}

// planTarget plans the target from its prepared snapshot. A plan that ignores the sign-in profile is refused, so a
// tool is never configured with the key file in its place.
func (s *setupSession) planTarget(
	t *setupTarget,
	asDefault bool,
	sel harness.ModelSelection,
) (harness.Plan, error) {
	plan, err := t.prepare(s.env, s.table, asDefault, sel, s.signIn)
	if err != nil {
		return harness.Plan{}, err
	}
	if s.signIn != nil && !plan.UsesIdP {
		return harness.Plan{}, errNoSignIn(s.p.cmd, t.out.tool)
	}
	return attachSnapshot(plan, t.snapshot)
}

// inspectTarget plans the target from its prepared snapshot and records its badge and configured model.
func (s *setupSession) inspectTarget(t *setupTarget) {
	plan0, err := s.planTarget(t, false, harness.ModelSelection{})
	if err != nil {
		t.preflightErr = err
		t.badge = "! config error"
		return
	}
	t.plan = plan0
	t.nativeFile = nativeFileOf(t.snapshot, plan0)
	t.existing = inspectConfiguredModel(t.out.tool, s.env, s.table, t.snapshot, plan0)
	var hermesView *hermes.Inspection
	if t.out.tool == "hermes" {
		hermesView = &t.hermes
	}
	t.badge = toolBadge(t.out.tool, s.env, t.existing, hermesView, s.signIn)
	if t.existing.overridden() {
		t.out.note = projectOverrideNote(s.env, s.p.launchCmd(t.out.tool), t.existing)
	}
}

func (s *setupSession) runBeats() (approved []approvedWrite, exitCode int, done bool) {
	interactive := !s.opts.yes && s.deps.Prompter != nil
	hasBeat1 := s.opts.tool == ""
	step := stepModels
	if hasBeat1 {
		step = stepHarnesses
	} else if !interactive {
		s.warnProjectOverrides(s.eligible())
		step = stepReview
	}

	var prevPicked map[string]bool
	for {
		switch step {
		case stepHarnesses:
			picked, err := pickToolsBeat1(s.deps, s.p, s.candidates, s.missing, prevPicked)
			if errors.Is(err, errCancelled) || errors.Is(err, errInputEnded) {
				s.p.ui.line(0, "Setup cancelled; nothing was changed.")
				return nil, 1, true
			}
			if err != nil {
				return nil, fail(s.deps, err.Error()), true
			}
			if len(picked) == 0 {
				s.p.ui.line(0, laterHint(s.p.cmd))
				return nil, 0, true
			}
			prevPicked = map[string]bool{}
			s.selected = nil
			s.run.targets = nil
			byTool := map[string]*setupTarget{}
			for _, t := range s.candidates {
				byTool[t.out.tool] = t
			}
			for _, name := range picked {
				prevPicked[name] = true
				t := byTool[name]
				if t == nil {
					t = s.preflightTool(name)
				}
				// Reset per-selection state cleanly on re-entry.
				t.out.status = statusPending
				t.out.reason = ""
				s.selected = append(s.selected, t)
				s.run.targets = append(s.run.targets, t.out)
				// A binary with side effects is prepared only after its approval, which is reused on backtracking.
				deferred := t.deferred
				if err := s.authorizeDeferred([]*setupTarget{t}, len(picked) > 1); err != nil {
					return nil, s.run.cancelAfterKey(s.deps, s.table, err), true
				}
				if deferred && !t.deferred && t.preflightErr == nil {
					s.inspectTarget(t)
				}
				if t.preflightErr != nil {
					if t.missing {
						t.out.status = statusMissing
					} else {
						t.out.status = statusFailed
					}
					t.out.reason = t.preflightErr.Error()
					_ = fail(s.deps, t.out.tool+": "+t.preflightErr.Error())
				}
			}
			for tool := range s.modelDraft {
				if !prevPicked[tool] {
					delete(s.modelDraft, tool)
				}
			}
			if len(s.eligible()) == 0 {
				return nil, s.run.finish(), true
			}
			if !interactive {
				s.warnProjectOverrides(s.eligible())
				step = stepReview
			} else {
				step = stepModels
			}

		case stepModels:
			eligible := s.eligible()
			if len(eligible) == 0 {
				return nil, s.run.finish(), true
			}
			code, nextStep, stop := s.runBeatModels(eligible, hasBeat1)
			if stop {
				return nil, code, true
			}
			step = nextStep

		case stepDirect:
			eligible := s.eligible()
			summary, err := selectDirectInvocation(s.deps, s.p, s.env, eligible)
			if errors.Is(err, errBack) {
				step = stepModels
				continue
			}
			if errors.Is(err, errCancelled) || errors.Is(err, errInputEnded) {
				return nil, s.run.cancelAfterKey(s.deps, s.table, err), true
			}
			if err != nil {
				return nil, s.run.cancelAfterKey(s.deps, s.table, err), true
			}
			s.p.ui.railDone("Default provider", summary)
			step = stepReview

		case stepReview:
			// Reset pending targets before re-planning (in case we looped back from Review).
			var active []*setupTarget
			for _, t := range s.selected {
				if t.preflightErr != nil || t.deferred {
					continue
				}
				t.out.status = statusPending
				t.out.reason = ""
				t.currentPref = ""
				if isLauncherPrefTool(t.out.tool) {
					pref, err := config.LoadModelPref(s.env.UserHome, s.env.BaseURL, t.out.tool)
					if err != nil {
						t.out.status, t.out.reason = statusFailed, err.Error()
						_ = fail(s.deps, t.out.tool+": "+err.Error())
						continue
					}
					t.currentPref = pref
				}
				t.planSel = effectiveToolSelection(t.out.tool, s.table, t.out.selection, t.currentPref)
				plan, err := s.planTarget(t, t.out.asDefault, t.planSel)
				if err != nil {
					t.out.status, t.out.reason = statusFailed, err.Error()
					continue
				}
				t.plan = plan
				if t.out.tool == "opencode" && len(plan.Files) > 0 {
					t.out.nativeModel = opencode.NativeModel(plan.Files[0].Data)
					t.out.nativeFile = filepath.Base(plan.Files[0].Path)
				}
				active = append(active, t)
			}
			protoPlan, refused := collectProtocolChecks(s.env, active, s.table)
			if refused {
				s.run.credential = "not saved by this run; existing key files unchanged; " +
					"a selected tool's configured model is not granted by this key"
				return nil, s.run.finish(), true
			}
			ready := checkProtocols(s.ctx, s.gw, s.key, active, protoPlan, s.run, s.probeCache)
			if len(ready) == 0 {
				s.run.credential = "not saved by this run; existing key files unchanged; " +
					"no selected tool passed its basic protocol checks"
				return nil, s.run.finish(), true
			}
			if err := s.ctx.Err(); err != nil {
				return nil, s.run.sharedFailure(s.deps, "the basic protocol checks", err), true
			}
			// Close the vertical rail BEFORE Review table, unified diffs and closing launch commands.
			if s.p.ui.color {
				s.p.ui.railEnd("Review")
			}
			app, outcome := reviewAndApprove(
				s.deps,
				s.p,
				s.env,
				s.opts.yes,
				interactive,
				ready,
				s.table,
			)
			switch outcome {
			case reviewBack:
				step = stepDirect
				continue
			case reviewCancelled:
				s.run.credential = "not saved by this run; existing key files unchanged; setup was cancelled"
				return nil, s.run.finish(), true
			default:
				return app, 0, false
			}
		}
	}
}

func (s *setupSession) eligible() []*setupTarget {
	var out []*setupTarget
	for _, t := range s.selected {
		if t.preflightErr == nil && !t.deferred {
			out = append(out, t)
		}
	}
	return out
}

func (s *setupSession) commitModelDraft(eligible []*setupTarget, draft map[string]toolDraft) {
	s.modelDraft = make(map[string]toolDraft, len(eligible))
	for _, t := range eligible {
		entry := draft[t.out.tool]
		if entry.set {
			s.modelDraft[t.out.tool] = entry
			t.out.selection = entry.selection
		} else {
			t.out.selection = harness.ModelSelection{}
		}
	}
}

func draftSummary(eligible []*setupTarget, draft map[string]toolDraft) string {
	var parts []string
	for _, t := range eligible {
		if entry := draft[t.out.tool]; entry.set && entry.label != "" {
			parts = append(parts, toolLabel(t.out.tool)+": "+entry.label)
		}
	}
	if len(eligible) == 1 && len(parts) == 1 {
		return strings.TrimPrefix(parts[0], toolLabel(eligible[0].out.tool)+": ")
	}
	if len(parts) == 0 {
		return "Recommended defaults"
	}
	if len(parts) == len(eligible) {
		return strings.Join(parts, ", ")
	}
	return strings.Join(parts, ", ") + " (others: defaults)"
}

// warnProjectOverrides says once per tool what setup leaves alone that changes what the tool runs or sends: a project
// file that keeps its own model, and with a sign-in profile a key OMP saved for aiven.
func (s *setupSession) warnProjectOverrides(eligible []*setupTarget) {
	for _, t := range eligible {
		if t.existing.overridden() {
			s.p.ui.railWarn(projectOverrideWarning(s.env, t.out.tool, t.existing))
		}
		if t.out.tool == "omp" && s.signIn != nil {
			if msg := ompStoredKeyWarning(s.env.UserHome); msg != "" {
				s.p.ui.railWarn(msg)
			}
		}
	}
}

// ompStoredKeyWarning names a key OMP saved for aiven, which OMP may send in place of the sign-in token after the
// gateway refuses a request, or "" when its store holds none. A store it cannot read is named too, as unchecked.
func ompStoredKeyWarning(home string) string {
	path := safe(filepath.Join(home, filepath.FromSlash(omp.AgentDB)))
	found, err := omp.StoredKey(home)
	switch {
	case err != nil:
		return "OMP: could not check " + path + " for a saved aiven key: " + err.Error()
	case found:
		return "OMP: " + path + " may hold an API key saved for aiven, which OMP can send " +
			"instead of the sign-in token after the gateway refuses a request. " +
			"Remove it in omp with /logout, choosing aiven."
	}
	return ""
}

func (s *setupSession) runBeatModels(
	eligible []*setupTarget,
	hasBeat1 bool,
) (exitCode int, nextStep setupStep, stop bool) {
	s.warnProjectOverrides(eligible)
	if len(eligible) >= 2 {
		decision, err := selectMultiToolModels(s.deps, s.p, s.env, eligible, s.table, hasBeat1)
		if errors.Is(err, errBack) && hasBeat1 {
			return 0, stepHarnesses, false
		}
		if errors.Is(err, errNotGranted) {
			return s.refuseUngranted(eligible, err), 0, true
		}
		if err != nil {
			return s.run.cancelAfterKey(s.deps, s.table, err), 0, true
		}
		if !decision.customize {
			draft := make(map[string]toolDraft, len(eligible))
			for _, t := range eligible {
				sel := sharedSelection(t.out.tool, s.table, decision.shared)
				label := decision.summaryLabel
				set := !sel.IsZero()
				if per, ok := decision.perTool[t.out.tool]; ok {
					sel = per
					set = true
					if per.Model != "" {
						label = per.Model
					}
				}
				if set {
					draft[t.out.tool] = toolDraft{selection: sel, label: label, set: true}
				}
			}
			s.commitModelDraft(eligible, draft)
			s.p.ui.railDone("Default model", decision.summaryLabel)
			return 0, stepDirect, false
		}
		return s.runCustomizePerTool(eligible, hasBeat1)
	}

	return s.runSequentialModels(eligible, hasBeat1, false)
}

func (s *setupSession) runCustomizePerTool(
	eligible []*setupTarget,
	hasBeat1 bool,
) (exitCode int, nextStep setupStep, stop bool) {
	draft := maps.Clone(s.modelDraft)
	if draft == nil {
		draft = map[string]toolDraft{}
	}
	for {
		pick, err := selectCustomizeHub(s.deps, s.p, s.env, eligible, s.table, draft)
		if errors.Is(err, errBack) {
			return 0, stepModels, false
		}
		if err != nil {
			return s.run.cancelAfterKey(s.deps, s.table, err), 0, true
		}
		switch pick.action {
		case customizeHubRefuse:
			for _, t := range eligible {
				if t.existing.present && !t.existing.granted && !draft[t.out.tool].set {
					return s.refuseUngranted(
						eligible,
						notGranted(s.env.UserHome, t.existing.file, t.existing.model, s.table),
					), 0, true
				}
			}
			return s.run.cancelAfterKey(s.deps, s.table, errCancelled), 0, true
		case customizeHubSequential:
			code, next, done := s.runSequentialModels(eligible, hasBeat1, true)
			if done || next != stepModels {
				return code, next, done
			}
			continue
		case customizeHubDone:
			s.commitModelDraft(eligible, draft)
			s.p.ui.railDone("Default model", draftSummary(eligible, draft))
			return 0, stepDirect, false
		case customizeHubTool:
			t := eligible[pick.toolIndex]
			sel, label, err := selectToolModel(
				s.deps,
				s.p,
				s.env,
				t.out.tool,
				s.table,
				t.existing,
				1,
				1,
				true,
			)
			if errors.Is(err, errBack) {
				continue
			}
			if errors.Is(err, errNotGranted) {
				return s.refuseUngranted(eligible, err), 0, true
			}
			if err != nil {
				return s.run.cancelAfterKey(s.deps, s.table, err), 0, true
			}
			draft[t.out.tool] = toolDraft{selection: sel, label: label, set: true}
		}
	}
}

func (s *setupSession) runSequentialModels(
	eligible []*setupTarget,
	hasBeat1, backToHub bool,
) (exitCode int, nextStep setupStep, stop bool) {
	draft := map[string]toolDraft{}
	i := 0
	for i < len(eligible) {
		t := eligible[i]
		allowBack := hasBeat1 || backToHub || len(eligible) >= 2 || i > 0
		sel, label, err := selectToolModel(
			s.deps,
			s.p,
			s.env,
			t.out.tool,
			s.table,
			t.existing,
			i+1,
			len(eligible),
			allowBack,
		)
		if errors.Is(err, errBack) {
			if i > 0 {
				i--
				delete(draft, eligible[i].out.tool)
				continue
			}
			if backToHub || len(eligible) >= 2 {
				return 0, stepModels, false
			}
			if hasBeat1 {
				return 0, stepHarnesses, false
			}
			return s.run.cancelAfterKey(s.deps, s.table, errCancelled), 0, true
		}
		if errors.Is(err, errNotGranted) {
			return s.refuseUngranted(eligible, err), 0, true
		}
		if err != nil {
			return s.run.cancelAfterKey(s.deps, s.table, err), 0, true
		}
		draft[t.out.tool] = toolDraft{selection: sel, label: label, set: true}
		i++
	}
	s.commitModelDraft(eligible, draft)
	s.p.ui.railDone("Default model", draftSummary(eligible, draft))
	return 0, stepDirect, false
}

func (s *setupSession) refuseUngranted(eligible []*setupTarget, err error) int {
	for _, t := range eligible {
		if t.existing.present && !t.existing.granted {
			t.out.status, t.out.reason = statusFailed, err.Error()
		} else if t.out.status == statusPending {
			t.out.reason = "the key was not saved, since another selected tool's model is not granted"
		}
	}
	s.run.credential = "not saved by this run; existing key files unchanged; " +
		"a selected tool's configured model is not granted by this key"
	return s.run.finish()
}

func (s *setupSession) commitApproved(approved []approvedWrite) int {
	if err := s.recheckHermes(); err != nil {
		return fail(s.deps, err.Error())
	}
	// Populate resolvedModel for ready targets (including unchanged ones).
	for _, t := range s.selected {
		if t.preflightErr == nil && !t.deferred {
			t.out.resolvedModel = resolvedToolModel(t.out.tool, s.env, s.table, t.plan, t.planSel)
		}
	}
	prefUpdates := map[string]string{}
	for _, item := range approved {
		writeApproved(s.deps, item)
		if item.target.out.tool == "hermes" && item.target.out.status == statusConfigured &&
			item.target.hermes.ReplacesRoute(s.env.BaseURL) {
			if err := item.target.hermes.VerifySwitched(s.env.BaseURL); err != nil {
				if restoreErr := restoreApproved(s.deps, item); restoreErr != nil {
					err = fmt.Errorf("%w; rollback failed: %w", err, restoreErr)
				}
				item.target.out.status = statusFailed
				item.target.out.reason = err.Error()
				item.target.out.written = nil
				_ = fail(s.deps, item.target.out.tool+": "+err.Error())
				continue
			}
		}
		if item.target.out.status == statusConfigured && item.prefChanged && item.prefAlias != "" {
			prefUpdates[item.target.out.tool] = item.prefAlias
		}
	}
	if len(prefUpdates) > 0 {
		if err := config.SaveModelPrefs(
			s.env.UserHome,
			s.env.BaseURL,
			prefUpdates,
			s.deps.WriteFile,
		); err != nil {
			_ = fail(s.deps, "saving launcher model preferences: "+err.Error())
			for _, item := range approved {
				if _, ok := prefUpdates[item.target.out.tool]; !ok {
					continue
				}
				if len(item.target.out.written) > 0 {
					item.target.out.status = statusPartial
				} else {
					item.target.out.status = statusFailed
				}
				item.target.out.reason = "saving launcher model preferences failed: " + err.Error()
			}
		}
	}
	if s.signIn != nil {
		// The tools run the token command for each request, so there is no key to save. The sign-in check's token
		// is cached under the rule that saves a key.
		if s.credentialNeeded(approved) {
			s.publishSignIn()
		}
		return s.run.finish()
	}
	return s.saveKeyLast(approved)
}

// recheckHermes verifies each selected Hermes target at the Apply boundary before any file or key is written:
// active profile, config.yaml bytes, and local/inherited auth.json stores must still match the inspected view.
func (s *setupSession) recheckHermes() error {
	for _, t := range s.selected {
		if t.out.tool != "hermes" || t.preflightErr != nil || t.deferred {
			continue
		}
		switch t.out.status {
		case statusPending, statusUnchanged:
		default:
			continue
		}
		if err := t.hermes.Recheck(); err != nil {
			return err
		}
	}
	return nil
}

// restoreApproved rolls back files written by item to their pre-write state when post-write verification fails.
// A backup is removed only after its original file is successfully restored, so recovery data is never discarded on a
// failed rollback.
func restoreApproved(deps Deps, item approvedWrite) error {
	writeFile := deps.WriteFile
	if writeFile == nil {
		writeFile = fsutil.WriteAtomic
	}
	var errs []error
	for _, f := range item.write {
		if f.Existed {
			mode := f.Perm
			if mode == 0 {
				mode = 0o600
			}
			if err := writeFile(f.Path, f.Before, mode); err != nil {
				if f.Backup {
					errs = append(errs, fmt.Errorf(
						"could not restore %s (%w); backup kept at %s",
						f.Path,
						err,
						item.names.name(f.Path),
					))
				} else {
					errs = append(errs, fmt.Errorf("could not restore %s: %w", f.Path, err))
				}
				continue
			}
			if f.Backup {
				if err := os.Remove(item.names.name(f.Path)); err != nil &&
					!errors.Is(err, os.ErrNotExist) {
					errs = append(errs, fmt.Errorf(
						"restored %s but could not remove backup %s: %w",
						f.Path,
						item.names.name(f.Path),
						err,
					))
				}
			}
			continue
		}
		if err := os.Remove(f.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("could not remove %s: %w", f.Path, err))
		}
	}
	return errors.Join(errs...)
}

// credentialNeeded reports whether the run may save its credential: an approved tool was configured or wrote a
// file, or nothing needed a change, every selected tool is up to date and the run was approved with --yes or at a
// terminal.
func (s *setupSession) credentialNeeded(approved []approvedWrite) bool {
	if len(approved) > 0 {
		return slices.ContainsFunc(approved, func(item approvedWrite) bool {
			return item.target.out.status == statusConfigured || len(item.target.out.written) > 0
		})
	}
	unchanged := 0
	for _, o := range s.run.targets {
		if o.status == statusUnchanged {
			unchanged++
		}
	}
	return (s.opts.yes || s.deps.Prompter != nil) && unchanged > 0 && unchanged == len(s.run.targets)
}

// saveKeyLast saves the run's key after the tool files, so a run that configures nothing leaves the key file as it
// was. The key is saved when an approved tool was configured or wrote a file, or when nothing needed a change, every
// selected tool is up to date and the run was approved with --yes or at a terminal. A tool is not reported as ready
// when the key file does not hold the key it was checked with, or when saving the key failed.
func (s *setupSession) saveKeyLast(approved []approvedWrite) int {
	data, mode, err := fsutil.ReadRegular(creds.Path(s.env.UserHome, s.env.BaseURL))
	usable := err == nil && creds.Parse(data) == s.key
	needed := s.credentialNeeded(approved)
	unchanged := 0
	for _, o := range s.run.targets {
		if o.status == statusUnchanged {
			unchanged++
		}
	}
	var saveErr error
	switch {
	// Windows has no permission bits to inspect, so the file is always written there, which sets its access.
	case needed && usable && runtime.GOOS != "windows" && mode.Perm() == 0o600:
		s.run.credential = "unchanged; existing key files unchanged"
	case needed:
		s.p.begin("Saving the key")
		where, err := saveKey(s.env, s.deps, s.key)
		if saveErr = err; err != nil {
			s.p.failed("the key was not saved")
		} else {
			s.p.passed("saved to " + where)
			s.run.credential, usable = "saved to "+where, true
		}
	case usable && unchanged > 0:
		s.run.credential = "unchanged; existing key files unchanged"
	case len(approved) == 0:
		s.run.credential = "not saved by this run; existing key files unchanged; " +
			"no configuration changes were approved"
	default:
		s.run.credential = "not saved by this run; existing key files unchanged; no tool was configured"
	}
	if !usable || saveErr != nil {
		for _, o := range s.run.targets {
			switch {
			case o.status == statusUnchanged && saveErr == nil:
				o.status, o.reason = statusSkipped, "the key was not saved"
			case o.status == statusUnchanged:
				o.status, o.reason = statusFailed, "the key was not updated: saving the key failed"
			case o.status == statusConfigured && len(o.written) > 0:
				o.status, o.reason = statusPartial, "the key was not saved"
			case o.status == statusConfigured:
				o.status, o.reason = statusFailed, "the key was not saved"
			}
		}
	}
	if saveErr != nil {
		return s.run.sharedFailure(s.deps, "saving the key", saveErr)
	}
	return s.run.finish()
}

// obtainKey reads explicit stdin, a working saved key, a confirmed environment key or hidden terminal input.
// A non-nil table means the key already passed model listing.
func obtainKey(
	ctx context.Context,
	env config.Env,
	deps Deps,
	p presenter,
	o setupOptions,
) (string, []models.Model, error) {
	if !p.ui.color {
		p.ui.heading("Key check")
	}
	if o.fromStdin {
		stdin := deps
		stdin.Prompter = nil
		key, err := readKey(stdin, "")
		return key, nil, err
	}
	fileKey, err := storedKey(env)
	if err != nil {
		return "", nil, err
	}
	if fileKey != "" {
		if !p.ui.color {
			p.ui.line(2, "Checking your saved key.")
		}
		table, err := checkCandidate(ctx, env, deps, p, fileKey)
		if err != nil {
			return "", nil, err
		}
		if table != nil {
			if p.ui.color {
				p.ui.railOK(fmt.Sprintf(
					"Key %s %s %d models (%s)",
					maskKey(fileKey),
					p.ui.th.g.dot,
					len(table),
					catalogueFamilies(table),
				))
			} else {
				p.ui.line(
					2,
					fmt.Sprintf(
						"Using saved key %s (run '"+p.cmd+" login' to replace).",
						maskKey(fileKey),
					),
				)
			}
			return fileKey, table, nil
		}
	}
	envKey := creds.FromEnv(env.Environ)
	if envKey != "" && envKey != fileKey && deps.Prompter != nil {
		approved, err := confirmEnvKey(deps, p, env, envKey)
		if err != nil {
			return "", nil, err
		}
		if approved {
			table, err := checkCandidate(ctx, env, deps, p, envKey)
			if err != nil {
				return "", nil, err
			}
			if table != nil {
				if p.ui.color {
					p.ui.railOK(fmt.Sprintf(
						"Key %s %s %d models (%s)",
						maskKey(envKey),
						p.ui.th.g.dot,
						len(table),
						catalogueFamilies(table),
					))
				}
				return envKey, table, nil
			}
		}
	}
	if deps.Prompter == nil {
		return "", nil, errors.New("no usable saved key; use --key-stdin to supply one, or run login")
	}
	key, err := readKey(deps, connectPrompt)
	return key, nil, err
}

func confirmEnvKey(deps Deps, p presenter, env config.Env, envKey string) (bool, error) {
	if p.inline != nil {
		c := choice{
			title:    "Use " + creds.EnvVar + " (" + maskKey(envKey) + ")?",
			subtitle: "Gateway: " + safe(env.BaseURL),
			options: []option{
				{label: "Use " + creds.EnvVar, detail: maskKey(envKey) + " with " + safe(env.BaseURL)},
				{label: "Enter a different key", detail: "paste key with hidden input"},
				{label: "Cancel", detail: "exit without reading or saving a key"},
			},
			// The environment's key names no gateway, so sending it takes a deliberate choice.
			cursor: 1,
			rail:   true,
			theme:  &p.ui.th,
		}
		picked, err := p.inline.Select(c)
		if err != nil {
			return false, err
		}
		if picked[0] == 2 {
			return false, errCancelled
		}
		return picked[0] == 0, nil
	}
	p.ui.line(2, "Key source: "+creds.EnvVar)
	p.ui.line(2, "Key: "+maskKey(envKey))
	p.ui.line(2, "Use this key with "+safe(env.BaseURL)+"?")
	p.ui.line(4, "1) Use "+creds.EnvVar)
	p.ui.line(4, "2) Enter a different key (default)")
	p.ui.line(4, "3) Cancel")
	for range 3 {
		answer, err := deps.Prompter.ReadLine("Choose key option (Enter for 2): ")
		if errors.Is(err, io.EOF) || errors.Is(err, errInputEnded) {
			return false, errInputEnded
		}
		if err != nil {
			return false, err
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "1", "y", "yes":
			return true, nil
		case "", "2", "n", "no":
			return false, nil
		case "3", "c", "cancel":
			return false, errCancelled
		}
		p.ui.line(2, "Choose a number from 1 to 3.")
	}
	return false, errors.New("no answer: expected key option number")
}

func catalogueFamilies(table []models.Model) string {
	groups := models.Grouped(table)
	var names []string
	for _, g := range groups {
		if g.Name != "" {
			names = append(names, g.Name)
		}
		if len(names) == 3 {
			break
		}
	}
	if len(groups) > 3 {
		names = append(names, fmt.Sprintf("+%d more", len(groups)-3))
	}
	return strings.Join(names, ", ")
}

// maskKey shows a known key-type prefix, and the last 4 characters only when at least 12 others stay hidden.
func maskKey(key string) string {
	prefix := ""
	for _, p := range []string{"AVNS_", "sk-"} {
		if strings.HasPrefix(key, p) {
			prefix = p
			break
		}
	}
	if len(key)-len(prefix)-4 < 12 {
		return prefix + "…"
	}
	return prefix + "…" + key[len(key)-4:]
}

// errNoChatModels is a catalogue of only embedding, rerank or decision models, which no harness can
// use. It matches gateway.ErrNoModels so key replacement and login hints treat both alike.
var errNoChatModels error = noChatModelsError{}

type noChatModelsError struct{}

func (noChatModelsError) Error() string { return "key grants no chat models" }

func (noChatModelsError) Is(target error) bool { return target == gateway.ErrNoModels }

// chatCatalogue lists the key's models and refuses a catalogue without a chat-capable model.
func chatCatalogue(ctx context.Context, gw gateway.Client, key string) ([]models.Model, error) {
	table, err := gw.Models(ctx, key)
	if err == nil && models.FirstAlias(table) == "" {
		return nil, errNoChatModels
	}
	return table, err
}

// fetchCatalogue lists the key's models for a coding command, refusing a catalogue without a chat model.
func fetchCatalogue(
	ctx context.Context,
	gw gateway.Client,
	key string,
	p presenter,
) ([]models.Model, error) {
	return retrieveModels(p, func() ([]models.Model, error) { return chatCatalogue(ctx, gw, key) })
}

// listCatalogue lists every model the key grants, whatever its type, for the read-only models command.
func listCatalogue(
	ctx context.Context,
	gw gateway.Client,
	key string,
	p presenter,
) ([]models.Model, error) {
	return retrieveModels(p, func() ([]models.Model, error) { return gw.Models(ctx, key) })
}

// retrieveModels runs list, using a live spinner on styled terminals and durable announcement in plain mode.
func retrieveModels(p presenter, list func() ([]models.Model, error)) ([]models.Model, error) {
	if p.ui.color {
		var table []models.Model
		err := p.ui.runWithProgress(p.ui.railPrefix(), "Retrieving available models…", func() error {
			var e error
			table, e = list()
			return e
		})
		if err != nil {
			p.ui.railFail(gatewayCategory(err))
			return nil, err
		}
		return table, nil
	}
	p.begin("Retrieving available models")
	table, err := list()
	if err != nil {
		p.failed(gatewayCategory(err))
		return nil, err
	}
	p.passed(fmt.Sprintf("%d models available", len(table)))
	return table, nil
}

// rejected classifies gateway key authentication (401) only; org policy, upstream auth, quota and
// rate-limit errors must never trigger re-login or key replacement prompts.
func rejected(err error) bool {
	return errors.Is(err, gateway.ErrUnauthorized)
}

// checkCandidate lets setup replace a rejected or no-model key, but never switches on other request failures.
func checkCandidate(
	ctx context.Context,
	env config.Env,
	deps Deps,
	p presenter,
	key string,
) ([]models.Model, error) {
	table, err := fetchCatalogue(ctx, deps.gateway(env.BaseURL), key, p)
	if err == nil {
		return table, nil
	}
	if errors.Is(err, errNoChatModels) {
		p.ui.line(2, "That key grants no chat models; it is not used.")
	} else if errors.Is(err, gateway.ErrNoModels) {
		p.ui.line(2, "That key grants no models; it is not used.")
	} else if rejected(err) {
		p.ui.line(2, "The gateway refused that key; it is not used.")
	} else {
		return nil, err
	}
	return nil, nil
}

// modelBillingDetail returns a terminal-safe billing label for m.
func modelBillingDetail(m models.Model) string {
	return safe(m.BillingLabel())
}

// providerBillingNote summarizes distinct provider-billed labels present in table, or "" when all
// models use Aiven billing.
func providerBillingNote(table []models.Model) string {
	var labels []string
	for _, m := range models.Sorted(table) {
		if m.EffectiveBillingSource() != models.BillingSourceProvider {
			continue
		}
		if lbl := modelBillingDetail(m); lbl != "" && !slices.Contains(labels, lbl) {
			labels = append(labels, lbl)
		}
	}
	if len(labels) == 0 {
		return ""
	}
	slices.Sort(labels)
	return "Provider billing: " + strings.Join(labels, ", ") +
		" (usage is billed directly by the provider)."
}

// gatewayCategory names a failed request's cause without its details, which the error line that follows gives.
func gatewayCategory(err error) string {
	var unreachable *gateway.UnreachableError
	var he *gateway.HTTPError
	switch {
	case errors.Is(err, gateway.ErrUnauthorized):
		return "the gateway rejected the key"
	case errors.Is(err, gateway.ErrProviderCredentialDisabled):
		return "the organization's provider API key is paused"
	case errors.Is(err, gateway.ErrUpstreamProviderAuth):
		return "the upstream provider rejected the organization's credential"
	case errors.Is(err, gateway.ErrUpstreamQuotaExceeded):
		return "the quota or budget is exhausted"
	case errors.Is(err, gateway.ErrBudgetExceeded):
		return "the gateway budget is exceeded"
	case errors.Is(err, errNoChatModels):
		return "the key grants no chat models"
	case errors.Is(err, gateway.ErrNoModels):
		return "the key grants no models"
	case errors.As(err, &unreachable) && unreachable.Timeout():
		return "the gateway did not answer in time"
	case errors.As(err, &unreachable):
		return "the gateway could not be reached"
	case errors.As(err, &he) && he.Status == http.StatusTooManyRequests && he.RetryAfter > 0:
		return fmt.Sprintf("the gateway is rate limiting requests (retry after %s)", he.RetryAfter)
	case errors.As(err, &he) && he.Status == http.StatusTooManyRequests:
		return "the gateway is rate limiting requests"
	case errors.As(err, &he) && he.Status >= 500:
		return "the gateway reported a server error"
	case errors.As(err, &he):
		return fmt.Sprintf("the gateway refused the request (HTTP %d)", he.Status)
	case errors.Is(err, gateway.ErrUnexpected):
		return "the gateway sent an unexpected response"
	}
	return "the request failed"
}

// setupIntro is what a static-key setup run prints first, before any check or prompt.
const setupIntro = "Aiven AI Gateway setup\n" +
	"Connects your coding tools to Aiven AI Gateway. Checks your key, adds an Aiven\n" +
	"profile to each tool, then saves the key. No tool settings change until you apply.\n" +
	"Source: https://github.com/Aiven-Open/ai-gateway-cli\n"

// setupIntroIdP is what a federated sign-in setup run prints first: no static key is checked or saved.
const setupIntroIdP = "Aiven AI Gateway setup\n" +
	"Connects your coding tools to Aiven AI Gateway using your corporate sign-in.\n" +
	"Checks model access and adds an Aiven profile to each tool; no API key is saved.\n" +
	"No tool settings change until you apply.\n" +
	"Source: https://github.com/Aiven-Open/ai-gateway-cli\n"

// printIntro prints the setup intro banner, its first line bold on a styled terminal, then a blank line.
func printIntro(u ui, idpMode bool) {
	text := setupIntro
	if idpMode {
		text = setupIntroIdP
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	u.printf("%s\n", u.th.bold(lines[0]))
	for _, l := range lines[1:] {
		u.line(0, l)
	}
	u.printf("\n")
}
