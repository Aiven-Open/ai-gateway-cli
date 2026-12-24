// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/fsutil"
	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/pi"
	"github.com/aiven-open/ai-gateway-cli/internal/idp"
	"github.com/aiven-open/ai-gateway-cli/internal/redact"
)

// doctor checks what the tools' requests depend on and reports it on stdout: files, the launcher path, the token's
// claims and expiry, and model access. It never prints a token or key, and changes nothing but, like the token
// command, a token cache that needed a refresh.
func doctor(ctx context.Context, args []string, env config.Env, deps Deps) int {
	name, err := parseProfileArgs("doctor", deps.command(), args, false)
	if err != nil {
		return fail(deps, err.Error())
	}
	if env.UserHome == "" {
		return fail(deps, config.ErrNoHome.Error())
	}
	stdoutPlain := deps.Term.NoVT || deps.Term.StdoutNoVT
	r := &checkReport{u: newUIWithEnv(
		deps.Stdout,
		deps.Term.StdoutTTY && !stdoutPlain,
		deps.Term.StdoutWidth,
		stdoutPlain || plainRequested(env.Environ),
		env.Environ,
	)}
	if name == "" {
		r.overview(ctx, env, deps)
	} else {
		r.profile(ctx, name, env, deps)
	}
	r.u.heading("Summary")
	if r.failed {
		r.fail("one or more checks failed")
		return 1
	}
	r.ok("all checks passed")
	return 0
}

// checkReport prints one doctor report; any failed check makes the command fail.
type checkReport struct {
	u      ui
	failed bool
}

func (r *checkReport) ok(s string)   { r.u.status(2, green, "OK", scrub(s)) }
func (r *checkReport) warn(s string) { r.u.status(2, yellow, "WARN", scrub(s)) }
func (r *checkReport) info(s string) { r.u.line(4, scrub(s)) }

func (r *checkReport) fail(s string) {
	r.failed = true
	r.u.status(2, red, "FAILED", scrub(s))
}

// overview lists the sign-in profiles and checks the gateway key, when no profile is named.
func (r *checkReport) overview(ctx context.Context, env config.Env, deps Deps) {
	r.launcher(env, deps)
	r.u.heading("Sign-in profiles")
	all, err := idp.LoadProfiles(env.UserHome)
	switch {
	case err != nil:
		r.fail(err.Error())
	case len(all) == 0:
		r.info("none; sign in with: " + deps.command() + " login --idp --profile <name> ...")
	default:
		r.ok(
			shortHomePath(
				env.UserHome,
				filepath.Join(env.UserHome, filepath.FromSlash(idp.ProfilesFile)),
			) + " " + privateText(),
		)
		for _, name := range slices.Sorted(maps.Keys(all)) {
			origin, err := profileOrigin(all[name])
			if err != nil {
				origin = all[name].BaseURL
			}
			r.info(name + ": " + string(all[name].Provider) + " for " + origin)
		}
		r.info("Check one with: " + deps.command() + " doctor --profile <name>")
	}
	r.u.heading("Gateway key")
	key, err := storedKey(env)
	switch {
	case err != nil:
		r.fail(err.Error())
	case key == "":
		r.info("none saved for " + env.BaseURL)
	default:
		r.ok("saved for " + env.BaseURL + " " + privateText())
		r.models(ctx, deps.gateway(env.BaseURL), key, false, deps.command(), "")
	}
}

// profile checks the sign-in profile name end to end.
func (r *checkReport) profile(ctx context.Context, name string, env config.Env, deps Deps) {
	r.u.heading("Profile " + name)
	prof, err := idp.LoadProfile(env.UserHome, name)
	if err != nil {
		r.fail(profileError(deps, name, err))
		return
	}
	origin, err := profileOrigin(prof)
	if err != nil {
		r.fail(err.Error())
		return
	}
	r.ok(
		shortHomePath(
			env.UserHome,
			filepath.Join(env.UserHome, filepath.FromSlash(idp.ProfilesFile)),
		) + " " + privateText(),
	)
	r.info("provider: " + string(prof.Provider))
	r.info("gateway: " + origin)
	if prof.OrganizationID != "" {
		r.info("organization: " + prof.OrganizationID)
	}
	if prof.ProjectID != "" {
		r.info("project: " + prof.ProjectID + ", sent as " + gateway.ProjectHeader)
	} else {
		r.info("project: none; the gateway uses your only project")
	}
	r.launcher(env, deps)
	if msg := ompStoredKeyWarning(env.UserHome); msg != "" {
		r.u.heading("OMP")
		r.warn(msg)
	}
	if err := pi.SavedCredential(env.UserHome); err != nil {
		r.u.heading("Pi")
		r.warn(err.Error())
	}
	if prof.Provider == idp.EntraAz {
		r.azureHints(env)
	}
	r.u.heading("Token")
	tok, err := helperToken(ctx, env, deps, name, prof, false, "")
	if err != nil {
		r.fail(tokenError(deps, name, prof, err))
		return
	}
	r.claims(tok, deps.now())
	gw := deps.gateway(origin)
	gw.Project = prof.ProjectID
	r.models(ctx, gw, tok, true, deps.command(), prof.OrganizationID)
}

func privateText() string {
	if runtime.GOOS == "windows" {
		// The profile and token reads skip the permission check on Windows, where the DACL holds access.
		return "(readable; its ACL is not verified on Windows)"
	}
	return "(not open to other users)"
}

// launcher reports the path tools run for a token, which setup --idp writes into their configuration.
func (r *checkReport) launcher(env config.Env, deps Deps) {
	r.u.heading("Launcher")
	path, err := launcherPath(deps)
	if err != nil {
		r.warn(err.Error())
		return
	}
	r.ok("tools run " + shortHomePath(env.UserHome, path))
}

func tokenUserClaim(c map[string]any) string {
	for _, key := range []string{"preferred_username", "upn", "email", "name"} {
		if v, ok := c[key].(string); ok {
			if s := claimText(v); s != "" {
				return s
			}
		}
	}
	return ""
}

// azureHints names the Azure CLI settings that corporate networks and Intune commonly need.
func (r *checkReport) azureHints(env config.Env) {
	r.u.heading("Azure CLI")
	if bundle := config.Lookup(env.Environ, "REQUESTS_CA_BUNDLE"); bundle != "" {
		r.ok("REQUESTS_CA_BUNDLE is " + bundle)
	} else {
		r.info("REQUESTS_CA_BUNDLE is not set. Behind a TLS-inspecting proxy, set it to your")
		r.info("company's CA bundle, or az cannot reach the identity provider.")
	}
	if runtime.GOOS != "darwin" {
		return
	}
	if azureMacBroker(env) {
		r.ok("core.enable_broker_on_mac is true")
		return
	}
	r.warn("core.enable_broker_on_mac is not set to true")
	r.info("If your company requires a compliant device, run:")
	r.info("az config set core.enable_broker_on_mac=true")
}

// azureMacBroker reports whether Azure CLI's config enables the macOS broker: [core] enable_broker_on_mac.
func azureMacBroker(env config.Env) bool {
	dir := config.Lookup(env.Environ, "AZURE_CONFIG_DIR")
	if dir == "" {
		dir = filepath.Join(env.UserHome, ".azure")
	}
	data, _, err := fsutil.ReadRegular(filepath.Join(dir, "config"))
	if err != nil || len(data) > 1<<20 {
		return false
	}
	section := ""
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if ok && section == "core" && strings.TrimSpace(name) == "enable_broker_on_mac" {
			v := strings.ToLower(strings.TrimSpace(value))
			return v == "true" || v == "yes" || v == "1" || v == "on"
		}
	}
	return false
}

// claims shows what the gateway checks in the token, decoded without verification, and how long it lasts.
func (r *checkReport) claims(tok string, now time.Time) {
	c, ok := jwtClaims(tok)
	if !ok {
		r.warn("the token is not a JWT, so its claims cannot be shown")
		return
	}
	r.ok("obtained a JWT; its claims, which the gateway verifies:")
	if user := tokenUserClaim(c); user != "" {
		r.info("user: " + user)
	}
	for _, name := range []string{"iss", "aud", "ver", "tid", "azp", "appid", "scp", "roles"} {
		if v, present := c[name]; present {
			r.info(name + ": " + claimText(v))
		}
	}
	if groups, ok := c["groups"].([]any); ok {
		r.info(fmt.Sprintf("groups: %d listed", len(groups)))
	}
	if overage(c) {
		r.warn("group overage: the token lists no groups, since the user is in too many;")
		r.info("mappings by group cannot match it, so map the users or an app role instead")
	}
	exp, hasExp := claimTime(c, "exp")
	if !hasExp {
		r.warn("the token has no exp claim")
		return
	}
	// Compared before rounding for display, so a token with under a second left is not reported expired.
	leftExact := exp.Sub(now)
	left := leftExact.Truncate(time.Second)
	r.info("expires: " + exp.UTC().Format(time.RFC3339))
	if iat, ok := claimTime(c, "iat"); ok {
		r.info("lifetime: " + exp.Sub(iat).String())
	}
	switch {
	case leftExact <= 0:
		r.fail("the token expired " + (-left).String() + " ago")
	case leftExact <= idp.RefreshMargin:
		r.warn(fmt.Sprintf(
			"the token has %s left, within the %s refresh margin; the provider issued a "+
				"short-lived token, so tools may see 401s",
			left, idp.RefreshMargin,
		))
	default:
		r.ok(fmt.Sprintf("%s left, more than the %s refresh margin", left, idp.RefreshMargin))
	}
}

// overage reports Entra's markers for a group list too long to include: groups among _claim_names, hasgroups true,
// or _claim_sources with no groups claim and no _claim_names saying which claims it holds. _claim_names that name
// only other claims, such as roles, say the groups are not distributed.
func overage(c map[string]any) bool {
	if has, _ := c["hasgroups"].(bool); has {
		return true
	}
	if names, ok := c["_claim_names"].(map[string]any); ok {
		_, distributed := names["groups"]
		return distributed
	}
	_, listed := c["groups"]
	_, sources := c["_claim_sources"]
	return sources && !listed
}

// jwtClaims decodes token's payload without verifying it.
func jwtClaims(token string) (map[string]any, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var c map[string]any
	if dec.Decode(&c) != nil || c == nil {
		return nil, false
	}
	return c, true
}

func claimTime(c map[string]any, name string) (time.Time, bool) {
	n, ok := c[name].(json.Number)
	if !ok {
		return time.Time{}, false
	}
	s, err := n.Int64()
	if err != nil {
		f, ferr := n.Float64()
		if ferr != nil || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 || f >= float64(math.MaxInt64) {
			return time.Time{}, false
		}
		s = int64(math.Floor(f))
	}
	if s <= 0 {
		return time.Time{}, false
	}
	return time.Unix(s, 0), true
}

// claimText shows a claim value on one line, normalized and scrubbed of credentials before clipping
// to at most 200 runes.
func claimText(v any) string {
	var s string
	switch v := v.(type) {
	case string:
		s = v
	case []any:
		parts := make([]string, len(v))
		for i, e := range v {
			parts[i] = fmt.Sprint(e)
		}
		s = strings.Join(parts, ", ")
	default:
		s = fmt.Sprint(v)
	}
	s = strings.TrimSpace(redact.Sanitize(s, "[redacted]"))
	if r := []rune(s); len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return s
}

// models lists models with tok, as each tool's first request would, and names the next step for a refusal.
func (r *checkReport) models(
	ctx context.Context,
	gw gateway.Client,
	tok string,
	signIn bool,
	cmd, org string,
) {
	r.u.heading("Gateway")
	table, err := gw.Models(ctx, tok)
	var he *gateway.HTTPError
	switch {
	case err == nil:
		r.ok(fmt.Sprintf("GET /v1/models: %d models", len(table)))
	case errors.Is(err, gateway.ErrProviderCredentialDisabled):
		r.fail("GET /v1/models: " + gatewayErrorTextFor(cmd, org, err))
	case errors.As(err, &he) && he.Status == http.StatusUnauthorized && signIn:
		r.fail("GET /v1/models: 401; the gateway does not accept this token: " + he.Message)
		r.info("Check its issuer, audience and expiry above against your company's enrolment.")
	case errors.As(err, &he) && he.Status == http.StatusForbidden && signIn:
		r.fail("GET /v1/models: 403; " + he.Message)
		if gw.Project == "" {
			r.info("If you can use several projects, set one with login --idp --project <uuid>.")
		} else {
			r.info("Check that project " + gw.Project + " is mapped to your sign-in.")
		}
	default:
		r.fail("GET /v1/models: " + gatewayErrorTextFor(cmd, org, err))
	}
}
