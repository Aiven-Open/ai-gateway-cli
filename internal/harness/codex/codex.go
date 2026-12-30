// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

// Package codex prepares a Codex CLI launch against the gateway.
package codex

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/fsutil"
	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/idp"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

// Setup merges the aiven provider into ~/.codex/config.toml and writes the `aiven` profile beside it, leaving the
// user's default provider alone unless in.Default asks to replace it. The provider runs the key helper, which reads the
// gateway's key file.
func Setup(in harness.Input) (harness.Plan, error) {
	if in.UserHome == "" {
		return harness.Plan{}, config.ErrNoHome
	}
	dir := filepath.Join(in.UserHome, ".codex")
	path := filepath.Join(dir, "config.toml")
	src, cfg, err := readConfig(path)
	if err != nil {
		return harness.Plan{}, err
	}
	profilePath := filepath.Join(dir, "aiven.config.toml")
	profileSrc, profile, err := readConfig(profilePath)
	if err != nil {
		return harness.Plan{}, err
	}
	// Codex refuses any top-level profile; removing one that names another profile would drop the user's choice.
	if p, set := cfg["profile"]; set && p != "aiven" {
		return harness.Plan{}, fmt.Errorf(
			"%s sets profile, which Codex no longer supports; remove it and select that "+
				"profile with `codex --profile <name>`, which reads <name>.config.toml, then retry",
			path,
		)
	}
	// Codex refuses `-p aiven` while config.toml still declares that profile itself, so the legacy forms go, their
	// settings moving to the profile file unless it sets them already.
	delete(cfg, "profile")
	if profiles, ok := cfg["profiles"].(map[string]any); ok {
		legacy, _ := profiles["aiven"].(map[string]any)
		for key, value := range legacy {
			if _, set := profile[key]; !set {
				profile[key] = value
			}
		}
		if delete(profiles, "aiven"); len(profiles) == 0 {
			delete(cfg, "profiles")
		}
	}
	command, args := authCommand(in.BaseURL, in.IdP)
	// Codex runs auth without a shell and again after a 401, so a replaced key file takes effect mid-session.
	auth := map[string]any{"command": command, "args": args}
	if in.IdP != nil {
		// A sign-in token expires within a session, so Codex reruns the token command before the cached one is
		// handed out no longer: the token command serves a token with more than idp.RefreshMargin left.
		// timeout_ms outlasts the cache's 17 s refresh lock wait so slow IdP refreshes do not get killed early.
		auth["refresh_interval_ms"] = refreshIntervalMS
		auth["timeout_ms"] = authTimeoutMS
	}
	provider := map[string]any{
		"name":                 "Aiven AI Gateway",
		"base_url":             in.BaseURL + "/v1",
		"wire_api":             "responses",
		"requires_openai_auth": false,
		"auth":                 auth,
	}
	project := ""
	if in.IdP != nil {
		project = in.IdP.ProjectID
	}
	if err := wireProvider(cfg, path, provider, project); err != nil {
		return harness.Plan{}, err
	}
	if err := wireProvider(profile, profilePath, provider, project); err != nil {
		return harness.Plan{}, err
	}
	chosen, err := in.Selection.ResolveMain(in.Table)
	if err != nil {
		return harness.Plan{}, err
	}
	if chosen != "" {
		profile["model"] = chosen
	} else if model, _ := profile["model"].(string); model == "" {
		profile["model"] = models.CodexOrFirst(in.Table)
	}
	profile["model_provider"] = "aiven"
	// Codex declares its hosted web search on every request to a custom provider, and the gateway refuses it on
	// Gemini models. Canonical config keeps the user's own setting, even when Aiven becomes the default.
	profile["web_search"] = "disabled"
	if in.Default {
		cfg["model_provider"], cfg["model"] = "aiven", profile["model"]
	}
	merged, err := edit(path, src, cfg)
	if err != nil {
		return harness.Plan{}, err
	}
	profileData, err := edit(profilePath, profileSrc, profile)
	if err != nil {
		return harness.Plan{}, err
	}
	ref := authReference(command, args)
	return harness.Plan{
		Files: []harness.File{
			{Path: path, Data: merged, Backup: true, Reference: ref},
			{Path: profilePath, Data: profileData, Backup: true, Reference: ref},
		},
		UsesIdP: in.IdP != nil,
	}, nil
}

// refreshIntervalMS is how often Codex reruns the sign-in token command. It is shorter than idp.RefreshMargin, so a
// token Codex holds always outlives the requests it sends with it.
const refreshIntervalMS = 240000

// authTimeoutMS is how long Codex waits for the sign-in token command to finish: above the cache's
// 17 s lock wait so a concurrent or slow PKCE refresh completes cleanly.
const authTimeoutMS = 20000

// authCommand is the command Codex runs for a credential: the key helper reading the gateway's key file, or with a
// sign-in profile the launcher's token command.
func authCommand(baseURL string, signIn *harness.IdP) (string, []string) {
	if signIn != nil {
		return signIn.Command, signIn.TokenArgs()
	}
	return creds.Command(baseURL, runtime.GOOS)
}

// authTable is the provider's auth table as a setup preview names it.
const authTable = "model_providers.aiven.auth"

// authReference is the File.Reference of the files holding the provider's auth table: the command, arguments and
// refresh interval the launcher writes there say how Codex gets a credential, not the credential, so a preview shows
// them, as it shows the project selector header.
func authReference(command string, args []string) func(field, value string) bool {
	return func(field, value string) bool {
		return harness.ProjectSelector(field, value) || field == authTable &&
			(value == command || slices.Contains(args, value) ||
				value == strconv.Itoa(refreshIntervalMS) || value == strconv.Itoa(authTimeoutMS))
	}
}

func readConfig(path string) ([]byte, map[string]any, error) {
	data, err := fsutil.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	cfg := map[string]any{}
	if err := toml.Unmarshal(data, &cfg); err != nil {
		return nil, nil, fmt.Errorf("%s is not valid TOML; fix or move it, then retry", path)
	}
	return data, cfg, nil
}

// wireProvider sets the owned fields of cfg's aiven provider, and its X-Aiven-Project header to project, or removes
// that header without one; the provider's other headers stay.
func wireProvider(cfg map[string]any, path string, owned map[string]any, project string) error {
	if cfg["model_providers"] == nil {
		cfg["model_providers"] = map[string]any{}
	}
	providers, ok := cfg["model_providers"].(map[string]any)
	if !ok {
		return fmt.Errorf(
			"%s: %q is not a TOML table; fix or move it, then retry",
			path,
			"model_providers",
		)
	}
	if providers["aiven"] == nil {
		providers["aiven"] = map[string]any{}
	}
	provider, ok := providers["aiven"].(map[string]any)
	if !ok {
		return fmt.Errorf(
			"%s: %q is not a TOML table; fix or move it, then retry",
			path,
			"model_providers.aiven",
		)
	}
	for field, value := range owned {
		provider[field] = value
	}
	// Codex refuses auth beside another key source, and the helper is to be the only one.
	delete(provider, "env_key")
	delete(provider, "experimental_bearer_token")
	headers, ok := provider["http_headers"].(map[string]any)
	if provider["http_headers"] != nil && !ok {
		return fmt.Errorf(
			"%s: %q is not a TOML table; fix or move it, then retry",
			path,
			"model_providers.aiven.http_headers",
		)
	}
	for name := range headers {
		// Header names are case-insensitive, so any spelling of the selector is replaced.
		if strings.EqualFold(name, gateway.ProjectHeader) {
			delete(headers, name)
		}
	}
	if project != "" {
		if headers == nil {
			headers = map[string]any{}
		}
		headers[gateway.ProjectHeader] = project
	}
	if len(headers) == 0 {
		delete(provider, "http_headers")
	} else {
		provider["http_headers"] = headers
	}
	return nil
}

// Launch selects the configured Aiven profile without rewriting provider metadata or defaults. With a sign-in profile
// the provider runs its token command, which Ready has checked.
func Launch(in harness.Input) (harness.Plan, error) {
	return harness.Plan{
		Argv:    append([]string{"codex", "-p", "aiven"}, in.Args...),
		UsesIdP: in.IdP != nil,
	}, nil
}

// Ready checks the provider and native profile consumed by Codex, including compatible manual configuration. Without
// signIn the provider reads the gateway's key, from the key helper or env_key, the bool reporting env_key; with it the
// provider runs signIn's token command, refreshed at least every 5 minutes, and sends exactly signIn's project, if any,
// as the X-Aiven-Project header.
func Ready(home, baseURL string, signIn *harness.IdP) (bool, error) {
	// An empty home would make the paths relative, naming files in the working directory.
	if home == "" {
		return false, config.ErrNoHome
	}
	var provider map[string]any
	for _, name := range []string{"config.toml", "aiven.config.toml"} {
		data, err := fsutil.ReadFile(filepath.Join(home, ".codex", name))
		if errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("read %s: %w", name, err)
		} else if err != nil {
			return false, err
		}
		cfg := map[string]any{}
		if err := toml.Unmarshal(data, &cfg); err != nil {
			return false, fmt.Errorf("%s is not valid TOML", name)
		}
		profiles, _ := cfg["profiles"].(map[string]any)
		if _, legacy := profiles["aiven"]; name == "config.toml" &&
			(cfg["profile"] == "aiven" || legacy) {
			return false, errors.New(
				"config.toml declares the aiven profile itself, which makes Codex refuse -p aiven",
			)
		}
		providers, _ := cfg["model_providers"].(map[string]any)
		if p, exists := providers["aiven"]; exists {
			fields, ok := p.(map[string]any)
			if !ok {
				return false, fmt.Errorf("%s has incompatible Aiven provider wiring", name)
			}
			if provider == nil {
				provider = map[string]any{}
			}
			for key, value := range fields {
				provider[key] = value
			}
		}
		model, _ := cfg["model"].(string)
		if name == "aiven.config.toml" && (cfg["model_provider"] != "aiven" || model == "") {
			return false, errors.New("aiven.config.toml has no Aiven model selection")
		}
	}
	auth, _ := provider["auth"].(map[string]any)
	args, _ := auth["args"].([]any)
	command, want := authCommand(baseURL, signIn)
	helper := auth["command"] == command &&
		slices.EqualFunc(args, want, func(a any, w string) bool { return a == w })
	envKey, hasAuth := provider["env_key"], provider["auth"] != nil
	incompatible := errors.New(
		"config.toml or aiven.config.toml has incompatible Aiven provider wiring",
	)
	// Codex refuses a provider whose auth command comes with env_key, a bearer token or requires_openai_auth.
	if provider["base_url"] != baseURL+"/v1" || provider["wire_api"] != "responses" ||
		envKey != nil && envKey != creds.EnvVar || hasAuth && !helper || (envKey != nil) == hasAuth ||
		hasAuth &&
			(provider["experimental_bearer_token"] != nil || provider["requires_openai_auth"] == true) {
		return false, incompatible
	}
	if signIn == nil {
		return provider["env_key"] == creds.EnvVar, nil
	}
	// A token only ever comes from the command, and is handed out with more than idp.MinHelperTTL left; Codex's
	// default interval, or a longer one, could keep a token past its expiry.
	if envKey != nil || !refreshedInTime(auth["refresh_interval_ms"]) {
		return false, errors.New(
			"config.toml or aiven.config.toml does not refresh the sign-in token from the token command",
		)
	}
	got, err := projectHeader(provider)
	if err != nil {
		return false, err
	}
	if got != signIn.ProjectID {
		return false, fmt.Errorf(
			"config.toml or aiven.config.toml selects project %q, not %q",
			got,
			signIn.ProjectID,
		)
	}
	return false, nil
}

// refreshedInTime reports whether v, a decoded refresh_interval_ms, reruns the token command within
// idp.MinHelperTTL, the least time a token it prints has left.
func refreshedInTime(v any) bool {
	ms, ok := v.(int64)
	return ok && ms > 0 && ms <= int64(idp.MinHelperTTL/time.Millisecond)
}

// projectHeader is the X-Aiven-Project header the provider sends, in any spelling of its name, or "" without one.
// Header names are case-insensitive, so several spellings are refused rather than one read as the selector.
func projectHeader(provider map[string]any) (string, error) {
	headers, _ := provider["http_headers"].(map[string]any)
	var values []string
	for name, v := range headers {
		if strings.EqualFold(name, gateway.ProjectHeader) {
			s, _ := v.(string)
			values = append(values, s)
		}
	}
	switch len(values) {
	case 0:
		return "", nil
	case 1:
		return values[0], nil
	}
	return "", fmt.Errorf(
		"config.toml or aiven.config.toml sends %s more than once, in different spellings; "+
			"keep one, then retry",
		gateway.ProjectHeader,
	)
}
