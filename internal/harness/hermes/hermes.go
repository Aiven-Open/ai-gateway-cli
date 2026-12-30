// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

// Package hermes prepares a Hermes Agent launch against the gateway.
package hermes

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

// Provider is how Hermes names the providers.aiven entry in --provider and model.provider.
const Provider = "custom:aiven"

// transport is the one wire a Hermes provider entry speaks; the gateway serves every model over Chat Completions.
const transport = "chat_completions"

// APIKey makes Hermes run the key helper of the gateway at baseURL: it runs key_cmd through the shell and sends what
// the command prints.
func APIKey(baseURL string) string { return creds.CommandLine(baseURL, runtime.GOOS) }

// ModelFor returns the -m value for sel against table, falling back to SonnetOrFirst.
func ModelFor(table []models.Model, sel harness.ModelSelection) string {
	return harness.AliasFor(table, sel)
}

// conflict names what would make Hermes use something other than providers.aiven with the key helper. Setup and
// launch both refuse it: neither can tell which endpoint or key Hermes would then use.
func conflict(n native, home, baseURL string) error {
	for _, key := range slices.Sorted(maps.Keys(n.providers)) {
		other := n.providers[key]
		e, _ := other.(map[string]any)
		// Hermes skips a disabled entry before it compares names.
		if key != "aiven" && !disabled(e) && (names(key) || names(e["name"])) {
			return fmt.Errorf(
				"%s: providers.%s also answers to %s; rename or remove it, then retry",
				n.path,
				key,
				Provider,
			)
		}
	}
	for _, other := range n.customProviders {
		if e, _ := other.(map[string]any); names(e["name"]) {
			return fmt.Errorf(
				"%s: a custom_providers entry also answers to %s; rename or remove it, then retry",
				n.path,
				Provider,
			)
		}
	}
	if mode, _ := n.model["openai_runtime"].(string); slug(mode) == "codex_app_server" {
		return fmt.Errorf(
			"%s: model.openai_runtime sends custom providers through Codex; remove it, then retry",
			n.path,
		)
	}
	for _, at := range []struct {
		name    string
		headers any
	}{
		{"model.default_headers", n.model["default_headers"]},
		{"model.extra_headers", n.model["extra_headers"]},
		{"providers.aiven.extra_headers", n.entry()["extra_headers"]},
	} {
		headers, _ := at.headers.(map[string]any)
		for _, header := range slices.Sorted(maps.Keys(headers)) {
			if h := slug(header); h == "authorization" || strings.HasSuffix(h, "api-key") {
				return fmt.Errorf(
					"%s: %s sends its own %s header in place of the gateway key; remove it, then retry",
					n.path,
					at.name,
					header,
				)
			}
		}
	}
	if verify, present := n.entry()["ssl_verify"]; present && verify != true {
		return fmt.Errorf(
			"%s: providers.aiven sets ssl_verify to something other than true; "+
				"Hermes would not verify the gateway's certificate; set it to true or remove it, then retry",
			n.path,
		)
	}
	if err := siblingTLS(n, baseURL); err != nil {
		return err
	}
	if err := modelSeed(n, baseURL); err != nil {
		return err
	}
	name, _ := n.entry()["name"].(string)
	if err := pooled(filepath.Join(filepath.Dir(n.path), "auth.json"), name); err != nil {
		return err
	}
	if err := inheritedPool(n, home, name); err != nil {
		return err
	}
	return nil
}

// modelSeed refuses the custom model whose inline key Hermes would seed into its credential pool for the gateway's
// endpoint: Hermes sends that key before key_cmd, so the session uses another account than the one setup tested.
func modelSeed(n native, baseURL string) error {
	provider, _ := n.model["provider"].(string)
	if strings.ToLower(strings.TrimSpace(provider)) != "custom" {
		return nil
	}
	value, present := n.model["base_url"]
	if !present || value == nil {
		return nil
	}
	raw, ok := value.(string)
	if !ok {
		return fmt.Errorf("%s: model.base_url is not a URL; fix or remove it, then retry", n.path)
	}
	// Hermes strips the value and every trailing slash before it compares routes.
	route := strings.TrimRight(strings.TrimSpace(raw), "/")
	want := normalizeRoute(strings.TrimRight(strings.TrimSpace(baseURL+"/v1"), "/"))
	if route == "" || normalizeRoute(route) != want {
		return nil
	}
	for _, field := range []string{"api_key", "api"} {
		value, present := n.model[field]
		if !present || value == nil {
			continue
		}
		secret, ok := value.(string)
		if !ok {
			return fmt.Errorf(
				"%s: model.%s is not a credential; fix or remove it, then retry",
				n.path,
				field,
			)
		}
		if strings.TrimSpace(secret) != "" {
			return fmt.Errorf(
				"%s: model.%s seeds a credential Hermes sends in place of the gateway key; "+
					"remove model.%s, then retry",
				n.path,
				field,
				field,
			)
		}
	}
	return nil
}

// aliased reports whether Hermes resolves model to another model through an alias it applies to this configuration.
// A managed overlay can add aliases the file does not show, so only what Hermes resolves counts.
func aliased(n native, model string) bool {
	for _, table := range []any{n.modelAliases, n.model["aliases"]} {
		entries, _ := table.(map[string]any)
		for name := range entries {
			if slug(name) == strings.ToLower(model) {
				return true
			}
		}
	}
	return false
}

// aliasError refuses a model Hermes would replace through an alias, which sends the request elsewhere.
func aliasError(path, model string) error {
	return fmt.Errorf(
		"%s: a model alias named %s would replace the gateway model; rename it, then retry",
		path,
		model,
	)
}

// Setup merges the aiven provider into the user's config.yaml, leaving the user's model alone unless in.Default asks
// to replace it. The provider reads the gateway's key file.
func Setup(in harness.Input) (harness.Plan, error) {
	inspected, err := Inspect(in.UserHome)
	if err != nil {
		return harness.Plan{}, err
	}
	return inspected.Setup(in)
}

func setupFrom(n native, home string, in harness.Input) (harness.Plan, error) {
	if err := conflict(n, home, in.BaseURL); err != nil {
		return harness.Plan{}, err
	}
	if err := setupEndpoint(n, in.BaseURL); err != nil {
		return harness.Plan{}, err
	}
	path, data := n.path, n.data
	// A native default may name the entry by its display name, so an existing one is kept.
	name := displayName
	if existing, _ := n.rawEntry()["name"].(string); strings.TrimSpace(existing) != "" {
		name = existing
	}
	if _, err := in.Selection.ResolveMain(in.Table); err != nil {
		return harness.Plan{}, err
	}
	chosen := ModelFor(in.Table, in.Selection)
	list := map[string]any{}
	for _, m := range in.Table {
		// The provider entry has one transport, Chat Completions, which these models are not served on.
		if m.IsNonChat() {
			continue
		}
		entry := map[string]any{}
		if m.Context != nil {
			entry["context_length"] = *m.Context
		}
		list[m.Alias] = entry
	}
	type edit struct {
		parent, key string
		value       any
	}
	edits := []edit{
		{
			"providers",
			"aiven",
			map[string]any{
				"name":      name,
				"api":       in.BaseURL + "/v1",
				"transport": transport,
				"key_cmd":   APIKey(in.BaseURL),
				"models":    list,
			},
		},
	}
	// The launcher passes the chosen model to -m even when the native default stays as it was.
	if aliased(n, chosen) {
		return harness.Plan{}, aliasError(path, chosen)
	}
	var keep string
	var err error
	if !in.Default {
		// A managed overlay may supply the default the file does not show; the new key must still grant it.
		if keep, err = retained(n, name); err != nil {
			return harness.Plan{}, err
		}
		if keep != "" && aliased(n, keep) {
			return harness.Plan{}, aliasError(path, keep)
		}
	}
	// Hermes resolves "/" or ":" in a model ID to another provider, so a native default with either sends a bare
	// launch elsewhere; only the launcher's explicit --provider keeps a qualified ID literal.
	nativeID := keep
	if in.Default {
		nativeID = chosen
	}
	if strings.ContainsAny(nativeID, "/:") {
		if !in.Default {
			return harness.Plan{}, fmt.Errorf(
				"%s: the native default %q names a provider in Hermes, so a bare hermes can route it "+
					"elsewhere: replace or clear that default, then retry",
				path,
				nativeID,
			)
		}
		// Launch-only setup keeps the retained default, so it is the offered path only when that one is literal too.
		kept, err := retained(n, name)
		if err != nil {
			return harness.Plan{}, err
		}
		if strings.ContainsAny(kept, "/:") {
			return harness.Plan{}, fmt.Errorf(
				"%s: the native default %q names a provider in Hermes: replace or clear that default first, "+
					"then run setup without making Aiven the default, so the launcher passes --provider",
				path,
				kept,
			)
		}
		return harness.Plan{}, fmt.Errorf(
			"%s: %q names a provider in Hermes, so setup will not make it the native default: "+
				"run setup without making Aiven the default, so the launcher passes --provider, then retry",
			path,
			nativeID,
		)
	}
	if in.Default {
		edits = append(edits, edit{"model", "provider", Provider}, edit{"model", "default", chosen})
		// Hermes prefers model.context_length to the provider's own, so the previous model's limit must not stay.
		if model, _ := n.raw["model"].(map[string]any); model["context_length"] != nil {
			known, _ := list[chosen].(map[string]any)
			limit := known["context_length"]
			// The first plan is made before the key has listed any model; the limit is settled once the table is known.
			if limit == nil && len(in.Table) > 0 {
				return harness.Plan{}, fmt.Errorf(
					"%s: model.context_length is the previous model's limit; remove it, then retry",
					path,
				)
			}
			if limit != nil {
				edits = append(edits, edit{"model", "context_length", limit})
			}
		}
	}
	for _, e := range edits {
		if data, err = harness.MergeYAML(path, data, e.parent, e.key, e.value); err != nil {
			return harness.Plan{}, err
		}
	}
	return harness.Plan{
		Files:         []harness.File{{Path: path, Data: data, Backup: true, Models: true}},
		RetainedModel: keep,
	}, nil
}

// managedConfigPath is Hermes's default managed-scope config file (managed_scope.py:33-37): /etc/hermes/config.yaml
// on POSIX and absent on Windows. Tests replace it to exercise managed pins without writing to /etc.
var managedConfigPath = func() string {
	if runtime.GOOS == "windows" {
		return ""
	}
	return "/etc/hermes/config.yaml"
}

// managedAivenRoute checks whether Hermes's managed config file pins a route field on providers.aiven (or cannot be
// read to confirm it does not), so gateway switching refuses before writing when writability is blocked or unknown.
func managedAivenRoute(userPath string) error {
	path := managedConfigPath()
	if path == "" {
		return nil
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	_, cfg, err := harness.ReadYAML(path)
	if err != nil {
		return fmt.Errorf(
			"%s: cannot verify managed Hermes settings at %s (%w); correct the managed endpoint, then retry",
			userPath,
			path,
			err,
		)
	}
	providers, _ := cfg["providers"].(map[string]any)
	aiven, _ := providers["aiven"].(map[string]any)
	for _, field := range []string{"api", "url", "base_url"} {
		if aiven[field] != nil {
			return fmt.Errorf(
				"%s: providers.aiven.%s is pinned by managed settings at %s; "+
					"correct the managed endpoint, then retry",
				userPath,
				field,
				path,
			)
		}
	}
	return nil
}

// setupEndpoint refuses to plan the key helper unless every effective route field of providers.aiven either names the
// gateway setup would write or matches the literal value in the user's file without a managed pin. A managed overlay
// or environment reference that redirects elsewhere stays refused.
func setupEndpoint(n native, baseURL string) error {
	value, present := n.providers["aiven"]
	if !present || value == nil {
		return nil
	}
	entry, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("%s: providers.aiven is not a table; fix or remove it, then retry", n.path)
	}
	want := baseURL + "/v1"
	raw := n.rawEntry()
	replacing := false
	for _, field := range []string{"api", "url", "base_url"} {
		v := entry[field]
		if v == nil {
			continue
		}
		text, isText := v.(string)
		if !isText {
			return fmt.Errorf(
				"%s: providers.aiven.%s is not a URL; fix or remove it, then retry",
				n.path,
				field,
			)
		}
		if text == want {
			continue
		}
		if rawText, ok := raw[field].(string); ok && rawText == text {
			replacing = true
			continue
		}
		return fmt.Errorf(
			"%s: providers.aiven.%s is not the gateway endpoint and differs from the file; "+
				"correct the managed endpoint or environment reference, then retry",
			n.path,
			field,
		)
	}
	if replacing {
		return managedAivenRoute(n.path)
	}
	return nil
}

// retained is the model a resolved configuration that already starts on the aiven provider keeps as its default, or
// "". Hermes names the provider by its key or a display name, and the model as default, model or name.
func retained(n native, plannedName string) (string, error) {
	value, present := n.model["provider"]
	if !present || value == nil {
		return "", nil
	}
	provider, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("%s: model.provider is not a name; fix or remove it, then retry", n.path)
	}
	if strings.TrimSpace(provider) == "" {
		return "", nil
	}
	if !names(provider) {
		entry, _ := n.entry()["name"].(string)
		if slug(provider) != "custom:"+slug(cmp.Or(strings.TrimSpace(entry), plannedName)) {
			return "", nil
		}
	}
	// A present routing field must be a name even when a higher-precedence one decides, so nothing is skipped.
	var models [3]string
	for i, field := range []string{"default", "model", "name"} {
		value, present := n.model[field]
		if !present || value == nil {
			continue
		}
		name, ok := value.(string)
		if !ok {
			return "", fmt.Errorf("%s: model.%s is not a name; fix or remove it, then retry", n.path, field)
		}
		models[i] = name
	}
	for _, name := range models {
		if strings.TrimSpace(name) != "" {
			return name, nil
		}
	}
	return "", nil
}

// Launch selects the aiven provider and the gateway default model when there are no native args, and passes native
// args unchanged.
func Launch(in harness.Input) (harness.Plan, error) {
	if len(in.Args) > 0 {
		return launchPlan(native{}, in)
	}
	inspected, err := Inspect(in.UserHome)
	if err != nil {
		return harness.Plan{}, err
	}
	return launchPlan(inspected.n, in)
}

// launchPlan builds the argv. Without native arguments it checks, on n, that the chosen model is in the configured
// catalogue and reaches it unaliased.
func launchPlan(n native, in harness.Input) (harness.Plan, error) {
	args := in.Args
	if len(args) == 0 {
		model := ModelFor(in.Table, in.Selection)
		if list, _ := n.entry()["models"].(map[string]any); list[model] == nil {
			return harness.Plan{}, errors.New(
				"selected default is absent from the configured catalogue; refresh with setup",
			)
		}
		if aliased(n, model) {
			return harness.Plan{}, fmt.Errorf(
				"%s: a model alias named %s would replace the gateway model; "+
					"rename it, or pass hermes arguments yourself",
				n.path,
				model,
			)
		}
		args = []string{"--provider", Provider, "-m", model}
	}
	return harness.Plan{Argv: append([]string{"hermes"}, args...)}, nil
}

// agrees reports whether every present field of entry is want, and — when required — that one of them is present. It
// returns the first field that disagrees, so a caller can name it. Hermes picks among these fields in its own order,
// so all of them have to agree; an absent entry is no route at all.
func agrees(entry map[string]any, want string, required bool, fields ...string) (string, bool) {
	set := false
	for _, name := range fields {
		value := entry[name]
		if value == nil {
			continue
		}
		if text, ok := value.(string); !ok || text != want {
			return name, false
		}
		set = true
	}
	return "", set || !required
}

// Ready checks existing wiring. It never asks for the key in the environment: Hermes's own .env overrides it.
func Ready(home, baseURL string) (bool, error) {
	inspected, err := Inspect(home)
	if err != nil {
		return false, err
	}
	return false, inspected.Ready(baseURL)
}

// ready checks existing wiring in one inspected configuration.
func ready(n native, home, baseURL string) error {
	p := n.entry()
	// Hermes picks among api, url and base_url, and among api_mode and transport, in its own order, so every one
	// that is set has to agree.
	_, route := agrees(p, baseURL+"/v1", true, "api", "url", "base_url")
	_, wire := agrees(p, transport, false, "transport", "api_mode")
	if !route || !wire ||
		p["key_cmd"] != APIKey(baseURL) || disabled(p) ||
		// Hermes stores an inline or environment key in its credential pool, which it reads before key_cmd.
		p["api_key"] != nil || p["key_env"] != nil || p["api_key_env"] != nil ||
		len(listed(p)) == 0 {
		return fmt.Errorf("%s has no compatible Aiven provider", n.path)
	}
	return conflict(n, home, baseURL)
}

func listed(p map[string]any) map[string]any {
	list, _ := p["models"].(map[string]any)
	return list
}
