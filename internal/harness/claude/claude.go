// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

// Package claude prepares a Claude Code launch against the gateway.
package claude

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

// Claude Code assumes 200K for model ids it does not know; the `[1m]` suffix declares 1M and is stripped before the request.
const (
	suffixFloor = 1_000_000
	suffix      = "[1m]"
)

// suffixes matches the `[1m]` suffix as Claude Code strips it: in any case, and repeated.
var suffixes = regexp.MustCompile(`(?i)(\[1m\])+$`)

// bare is model as Claude Code names it, without surrounding space or the `[1m]` suffix.
func bare(model string) string {
	return strings.TrimSpace(suffixes.ReplaceAllString(strings.TrimSpace(model), ""))
}

// Input is everything setup and launch need; the table is non-empty.
type Input struct {
	Table   []models.Model
	BaseURL string
	// UserHome holds SettingsFile, which setup writes.
	UserHome string
	// Default wires the user's own settings.json too.
	Default bool
	// WorkDir is where project `.claude/settings*.json` pins are read from.
	WorkDir string
	// Args are forwarded to claude after `--settings`.
	Args []string
	// Selection overrides the model or preset chosen during setup; zero value preserves automatic defaults.
	Selection harness.ModelSelection
	// IdP, when set, is the sign-in profile Claude Code authenticates with instead of the gateway key file.
	IdP *harness.IdP
}

// slots are the aliases chosen for each Claude model slot, before the `[1m]` suffix.
type slots struct{ main, opus, sonnet, haiku, fable, custom string }

// wiring computes the suffixed main model id and slot ids for the chosen slots.
func wiring(t []models.Model, s slots) (string, map[string]string) {
	ids := map[string]string{
		"OPUS":   withSuffix(t, s.opus),
		"SONNET": withSuffix(t, s.sonnet),
		"HAIKU":  withSuffix(t, s.haiku),
		"FABLE":  withSuffix(t, s.fable),
		"CUSTOM": withSuffix(t, s.custom),
	}
	return withSuffix(t, s.main), ids
}

// MaxOtherModels is how many models from vendors other than Anthropic Claude Code holds: its custom option and its
// four tiers.
const MaxOtherModels = 5

// IsClaude reports whether alias is a granted Anthropic model. An Aiven-owned claude-opus-5-5 is Aiven's model.
func IsClaude(t []models.Model, alias string) bool {
	m, ok := models.Find(t, alias)
	return ok && m.IsClaude()
}

// tierVars are Claude Code's tier slots in the order models from other vendors take them.
var tierVars = []string{
	"ANTHROPIC_DEFAULT_FABLE_MODEL",
	"ANTHROPIC_DEFAULT_OPUS_MODEL",
	"ANTHROPIC_DEFAULT_SONNET_MODEL",
	"ANTHROPIC_DEFAULT_HAIKU_MODEL",
}

// tier points at the slot the tier variable v names.
func (s *slots) tier(v string) *string {
	switch v {
	case "ANTHROPIC_DEFAULT_FABLE_MODEL":
		return &s.fable
	case "ANTHROPIC_DEFAULT_OPUS_MODEL":
		return &s.opus
	case "ANTHROPIC_DEFAULT_SONNET_MODEL":
		return &s.sonnet
	}
	return &s.haiku
}

const (
	maxContextTokens  = "CLAUDE_CODE_MAX_CONTEXT_TOKENS"
	autoCompactWindow = "CLAUDE_CODE_AUTO_COMPACT_WINDOW"
)

// windowEnv blanks both window variables, which Claude Code reads as unset, so a ceiling inherited from the
// environment or another settings file cannot lower the window; then it declares the active one.
func windowEnv(name, window string) map[string]string {
	env := map[string]string{maxContextTokens: "", autoCompactWindow: ""}
	if name != "" {
		env[name] = window
	}
	return env
}

// recognised matches the shape of the ids Claude Code has built-in metadata for, such as claude-sonnet-5-5 or a dated
// claude-haiku-4-5-20251001, and not gateway aliases such as claude-opus or claude-haiku-5.5. An id of that shape that
// a Claude Code release does not know yet gets the 200K it assumes, which is short of the window but never past it.
var recognised = regexp.MustCompile(`^claude-(?:opus|sonnet|haiku|fable|mythos)(?:-\d+)+$`)

// windowVar is the variable that declares model's window below 1M, and its value; at 1M the `[1m]` suffix declares it,
// and a model missing from the table declares none. Claude Code ignores CLAUDE_CODE_MAX_CONTEXT_TOKENS for an id it
// recognises, whose window CLAUDE_CODE_AUTO_COMPACT_WINDOW lowers instead, to no less than 100K. That variable cannot
// raise the 200K Claude Code assumes for any other id.
func windowVar(t []models.Model, model string) (string, string) {
	m, ok := models.Find(t, model)
	if !ok || m.Context == nil || *m.Context >= suffixFloor {
		return "", ""
	}
	if recognised.MatchString(model) {
		return autoCompactWindow, strconv.Itoa(*m.Context)
	}
	return maxContextTokens, strconv.Itoa(*m.Context)
}

// running is the model a session started with args runs: the last --model before `--`, else model. Claude Code's
// aliases name slot models; opusplan runs Sonnet outside plan mode.
func running(s slots, model string, args []string) string {
	for i := 0; i < len(args) && args[i] != "--"; i++ {
		if v, ok := strings.CutPrefix(args[i], "--model="); ok {
			model = v
		} else if args[i] == "--model" && i+1 < len(args) {
			i++
			model = args[i]
		}
	}
	model = bare(model)
	switch strings.ToLower(model) {
	case "opus":
		return s.opus
	case "sonnet", "opusplan":
		return s.sonnet
	case "haiku":
		return s.haiku
	case "fable":
		return s.fable
	}
	return model
}

// APIKeyHelper is the key helper Claude Code runs through its shell for the gateway at baseURL, which prints that
// gateway's key file. Claude Code caches its output for five minutes and runs it again after a 401 or 403.
func APIKeyHelper(baseURL string) string { return creds.CommandLine(baseURL, runtime.GOOS) }

// helperTTLVar is how long Claude Code reuses its key helper's output. The token command hands out a token with more
// than 5 minutes left, so 4 minutes keeps Claude Code from sending an expired one; its default of 5 could.
const (
	helperTTLVar = "CLAUDE_CODE_API_KEY_HELPER_TTL_MS"
	helperTTL    = "240000"
)

// keyHelper is the apiKeyHelper for the gateway at baseURL: the token command of signIn, or without one APIKeyHelper.
func keyHelper(baseURL string, signIn *harness.IdP) (string, error) {
	if signIn == nil {
		return APIKeyHelper(baseURL), nil
	}
	return signIn.CommandLine(runtime.GOOS)
}

// credentialEnv are the env entries that follow the credential: the project selector, blank without one so a header
// inherited from elsewhere sends nothing, and with a sign-in profile the helper's TTL.
func credentialEnv(signIn *harness.IdP) map[string]string {
	env := map[string]string{"ANTHROPIC_CUSTOM_HEADERS": ""}
	if signIn != nil {
		env[helperTTLVar] = helperTTL
		if signIn.ProjectID != "" {
			env["ANTHROPIC_CUSTOM_HEADERS"] = gateway.ProjectHeader + ": " + signIn.ProjectID
		}
	}
	return env
}

// reference lets a setup preview show the sign-in wiring of a settings file: the token command, its TTL and the
// project selector, none of which is a credential.
func reference(helper string) func(field, value string) bool {
	return func(field, value string) bool {
		return harness.ProjectSelector(field, value) ||
			field == "apikeyhelper" && value == helper ||
			field == strings.ToLower(helperTTLVar) && value == helperTTL
	}
}

// SettingsFile is the dedicated setup destination; claude --settings adds it to a session.
const SettingsFile = ".claude/aiven.settings.json"

// discoveryVar makes Claude Code list the gateway's Claude models in /model, including one a pick moved out of its
// tier. Observed in Claude Code, not documented.
const discoveryVar = "CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY"

// Setup merges the gateway wiring into ~/.claude/aiven.settings.json, keeping every other setting and env entry.
// The user's own settings.json is left alone, so only sessions started with --settings use the gateway, unless
// in.Default asks to wire it the same way.
func Setup(in Input) (harness.Plan, error) {
	if in.UserHome == "" {
		return harness.Plan{}, config.ErrNoHome
	}
	settings := filepath.Join(in.UserHome, ".claude", "settings.json")
	native, err := harness.ReadObject(settings)
	if err != nil {
		return harness.Plan{}, err
	}
	if in.WorkDir != "" {
		if _, err := withPins(nil, slots{}, nil, in.UserHome, in.WorkDir); err != nil {
			return harness.Plan{}, err
		}
	}
	plan := harness.Plan{UsesIdP: in.IdP != nil}
	names := []string{SettingsFile}
	if in.Default {
		names = append(names, filepath.Join(".claude", "settings.json"))
	}
	// On Keep current both files end with one set of slots and one model: those of the dedicated file when it
	// existed before this run, else the native file's.
	var sibling map[string]any
	if src, _, _ := harness.ReadJSON(
		filepath.Join(in.UserHome, SettingsFile),
	); src == nil &&
		in.Default {
		sibling = native
	}
	for _, name := range names {
		f, kept, err := wire(in, filepath.Join(in.UserHome, name), sibling)
		if err != nil {
			return harness.Plan{}, err
		}
		plan.Files = append(plan.Files, f)
		sibling = kept
	}
	return plan, nil
}

// siblingSlots is env with its tier pins and custom option replaced, as a set, by those of the dedicated file's
// settings: the native file's own pins do not win, and nothing else crosses.
func siblingSlots(sibling, env map[string]any) map[string]any {
	merged := maps.Clone(env)
	siblingEnv, _ := sibling["env"].(map[string]any)
	for _, k := range append([]string{"ANTHROPIC_CUSTOM_MODEL_OPTION"}, tierVars...) {
		delete(merged, k)
		if v, ok := siblingEnv[k]; ok {
			merged[k] = v
		}
	}
	return merged
}

// wire plans the gateway wiring of the settings file at path, and returns the planned settings when the file
// existed. On Keep current the file takes the slots and model of sibling, the other file's settings, unless nil.
func wire(in Input, path string, sibling map[string]any) (harness.File, map[string]any, error) {
	src, cfg, err := harness.ReadJSON(path)
	var env map[string]any
	if err == nil {
		env, err = harness.Object(cfg, "env", path)
	}
	if err != nil {
		return harness.File{}, nil, err
	}
	var userSettings map[string]any
	if !in.Selection.IsZero() && !in.Default {
		userSettings, _ = harness.ReadObject(filepath.Join(in.UserHome, ".claude", "settings.json"))
	}
	if !in.Selection.IsZero() {
		sibling = nil
	}
	tierEnv := env
	if sibling != nil {
		tierEnv = siblingSlots(sibling, env)
	}
	if in.Selection.Model != "" && !in.Default && userSettings != nil {
		if userEnv, ok := userSettings["env"].(map[string]any); ok && len(userEnv) > 0 {
			merged := make(map[string]any, len(userEnv)+len(env))
			maps.Copy(merged, userEnv)
			maps.Copy(merged, env)
			tierEnv = merged
		}
	}
	s, explicit, err := resolveSlots(in.Table, in.Selection, tierEnv)
	if err != nil {
		return harness.File{}, nil, err
	}
	// The sibling's model is the one it runs: its ANTHROPIC_MODEL over its model.
	if _, granted := models.Find(in.Table, pinned(slots{}, sibling).main); granted {
		s.main = pinned(slots{}, sibling).main
	}
	main, ids := wiring(in.Table, s)
	helper, err := keyHelper(in.BaseURL, in.IdP)
	if err != nil {
		return harness.File{}, nil, err
	}
	cfg["apiKeyHelper"] = helper
	if explicit {
		cfg["model"] = main
		if !in.Default && (layerSelectsModel(userSettings) || layerPinsTier(userSettings) ||
			layerHasCustomOption(userSettings)) {
			// Signal explicit launcher-only override with a blank ANTHROPIC_MODEL so aiven.settings.json wins over user
			// settings, including their model and slot pins.
			env["ANTHROPIC_MODEL"] = ""
		} else if v, ok := env["ANTHROPIC_MODEL"].(string); ok && bare(v) != "" {
			env["ANTHROPIC_MODEL"] = main
		} else if in.Default {
			if v, ok := env["ANTHROPIC_MODEL"].(string); ok && bare(v) == "" {
				delete(env, "ANTHROPIC_MODEL")
			}
		}
	} else if model, ok := cfg["model"].(string); cfg["model"] == nil || ok && bare(model) == "" {
		// A model the user chose in this file stays, and so does an ANTHROPIC_MODEL, which Claude Code runs over it. Setup
		// never sets ANTHROPIC_MODEL, since it would outrank the user's choice. A blank one chooses nothing.
		cfg["model"] = main
	}
	for k, v := range map[string]string{
		"ANTHROPIC_BASE_URL":             in.BaseURL,
		"ANTHROPIC_DEFAULT_OPUS_MODEL":   ids["OPUS"],
		"ANTHROPIC_DEFAULT_SONNET_MODEL": ids["SONNET"],
		"ANTHROPIC_DEFAULT_HAIKU_MODEL":  ids["HAIKU"],
		"ANTHROPIC_DEFAULT_FABLE_MODEL":  ids["FABLE"],
		"ANTHROPIC_AUTH_TOKEN":           "",
		"ANTHROPIC_API_KEY":              "",
		"CLAUDE_CODE_USE_BEDROCK":        "",
		"CLAUDE_CODE_USE_VERTEX":         "",
		"CLAUDE_CODE_USE_FOUNDRY":        "",
		"AWS_BEARER_TOKEN_BEDROCK":       "",
		discoveryVar:                     "1",
	} {
		env[k] = v
	}
	// A key's helper keeps Claude Code's default TTL; one a user set themselves stays.
	if in.IdP == nil && env[helperTTLVar] == helperTTL {
		delete(env, helperTTLVar)
	}
	maps.Copy(env, toAny(credentialEnv(in.IdP)))
	if ids["CUSTOM"] != "" {
		env["ANTHROPIC_CUSTOM_MODEL_OPTION"] = ids["CUSTOM"]
	} else if explicit && !in.Default && layerHasCustomOption(userSettings) {
		// Blank an inherited user-level custom option so launcher-only preset/tier picks do not re-import it.
		env["ANTHROPIC_CUSTOM_MODEL_OPTION"] = ""
	} else if env["ANTHROPIC_CUSTOM_MODEL_OPTION"] != "" || !in.Selection.IsZero() {
		// On Keep current a blank one stays: it suppresses a custom option inherited from the user's settings.
		delete(env, "ANTHROPIC_CUSTOM_MODEL_OPTION")
	}
	for _, chosen := range []struct {
		in  map[string]any
		key string
	}{{cfg, "model"}, {env, "ANTHROPIC_MODEL"}} {
		if v, ok := chosen.in[chosen.key].(string); ok {
			chosen.in[chosen.key] = current(in.Table, s, v)
		}
	}
	// The window follows the model this file runs.
	effective := pinned(s, cfg)
	name, window := windowVar(in.Table, running(effective, effective.main, nil))
	for k, v := range windowEnv(name, window) {
		env[k] = v
	}
	// Claude Code ignores a settings file holding comments or trailing commas.
	data, err := harness.Edit(path, harness.Strip(src, harness.Strict), cfg)
	if err != nil {
		return harness.File{}, nil, err
	}
	if src == nil {
		cfg = nil
	}
	f := harness.File{Path: path, Data: data, Backup: true}
	if in.IdP != nil {
		f.Reference = reference(helper)
	}
	return f, cfg, nil
}

// toAny is m as a JSON object's values.
func toAny(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// current drops a `[1m]` from model when the catalogue window of the model it runs is under 1M: one kept from an
// earlier catalogue would make Claude Code run a model whose window has shrunk as 1M. It never adds one, since model
// may be the user's own choice, and leaves a model the catalogue does not size alone.
func current(t []models.Model, s slots, model string) string {
	m, ok := models.Find(t, running(s, model, nil))
	if bare(model) != strings.TrimSpace(model) && ok && m.Context != nil && *m.Context < suffixFloor {
		return bare(model)
	}
	return model
}

// SelectedSetting returns the model a session started from data runs and the setting that chose it
// ("env.ANTHROPIC_MODEL", "model", or "").
func SelectedSetting(data []byte) (alias, setting string, err error) {
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		return "", "", err
	}
	s, _, setting := pinnedFrom(nil, slots{}, layer{kind: layerProject, settings: cfg})
	return cmp.Or(running(s, s.main, nil), s.main), setting, nil
}

// Selected is the model a session started from the settings file data runs, through Claude Code's aliases: its
// env.ANTHROPIC_MODEL, else its model.
func Selected(data []byte) (string, error) {
	alias, _, err := SelectedSetting(data)
	return alias, err
}

// DefaultModel returns the main model alias that Claude Code setup selects by default for t.
func DefaultModel(t []models.Model) string { return defaultSlots(t).main }

// defaultPresets are the presets defaultSlots and Recommended defaults try, in order.
var defaultPresets = []models.PresetID{
	models.PresetAnthropic, models.PresetOpenAI, models.PresetGemini, models.PresetOpenWeight,
}

// defaultSlots keeps Claude Code on Claude models whenever Anthropic models are granted, falling back through
// curated presets (OpenAI, Gemini, Open-weight latest DeepSeek) otherwise. It never injects an unsolicited
// cross-vendor ANTHROPIC_CUSTOM_MODEL_OPTION.
func defaultSlots(t []models.Model) slots {
	for _, id := range defaultPresets {
		if p, ok := models.FindPreset(t, id); ok {
			return slots{main: p.Main, opus: p.Opus, sonnet: p.Sonnet, haiku: p.Haiku, fable: p.Fable}
		}
	}
	main := models.SonnetOrFirst(t)
	return slots{main: main, opus: main, sonnet: main, haiku: main, fable: main}
}

// RecommendedSelection is Recommended defaults as an explicit choice: the slots defaultSlots gives, replacing a
// model chosen earlier.
func RecommendedSelection(t []models.Model) harness.ModelSelection {
	for _, id := range defaultPresets {
		if _, ok := models.FindPreset(t, id); ok {
			return harness.ModelSelection{Preset: id}
		}
	}
	return harness.ModelSelection{Model: models.SonnetOrFirst(t)}
}

func keepGrantedClaudeTier(t []models.Model, env map[string]any, key, fallback string) string {
	if alias := grantedPin(t, env, key, ""); alias != "" && IsClaude(t, alias) {
		return alias
	}
	return fallback
}

func resolveSlots(
	t []models.Model,
	sel harness.ModelSelection,
	existingEnv map[string]any,
) (slots, bool, error) {
	if sel.IsZero() || len(t) == 0 {
		// Keep current and --yes leave each granted model the settings pin in its slot, so a chosen mix stays.
		s := defaultSlots(t)
		for _, v := range tierVars {
			*s.tier(v) = grantedPin(t, existingEnv, v, *s.tier(v))
		}
		s.custom = grantedPin(t, existingEnv, "ANTHROPIC_CUSTOM_MODEL_OPTION", "")
		return s, false, nil
	}
	if len(sel.Models) > 0 {
		s, err := fillSlots(t, sel)
		return s, err == nil, err
	}
	if sel.Model != "" {
		chosen := bare(sel.Model)
		if p, ok := models.FindPreset(t, models.PresetAnthropic); ok {
			// A granted model of a tier's own keeps that tier (a claude-fable the preset does not name); only a tier
			// the key grants none of takes the preset's stand-in.
			own := claudeTiers(t)
			s := slots{main: chosen, opus: p.Opus, sonnet: p.Sonnet, haiku: p.Haiku, fable: p.Fable}
			for _, v := range tierVars {
				*s.tier(v) = keepGrantedClaudeTier(t, existingEnv, v, cmp.Or(*own.tier(v), *s.tier(v)))
			}
			if chosen != s.opus && chosen != s.sonnet && chosen != s.haiku && chosen != s.fable {
				s.custom = chosen
			}
			return s, true, nil
		}
		return slots{
			main:   chosen,
			opus:   chosen,
			sonnet: chosen,
			haiku:  chosen,
			fable:  chosen,
		}, true, nil
	}
	p, ok := models.FindPreset(t, sel.Preset)
	if !ok {
		return slots{}, false, fmt.Errorf("preset %q has no granted models", sel.Preset)
	}
	return slots{
		main:   p.Main,
		opus:   p.Opus,
		sonnet: p.Sonnet,
		haiku:  p.Haiku,
		fable:  p.Fable,
	}, true, nil
}

// Placement is where a Choose models answer puts its models: each slot a model from another vendor holds, as slot
// name and alias in slot order, the one in the haiku tier, and the chosen Claude models no tier holds.
func Placement(
	t []models.Model,
	sel harness.ModelSelection,
) (held [][2]string, haiku string, unslotted []string) {
	if len(sel.Models) == 0 {
		return nil, "", nil
	}
	s, err := fillSlots(t, sel)
	if err != nil {
		return nil, "", nil
	}
	if !IsClaude(t, s.haiku) {
		haiku = s.haiku
	}
	tiers := []string{s.fable, s.opus, s.sonnet, s.haiku}
	names := []string{"custom model option", "fable tier", "opus tier", "sonnet tier", "haiku tier"}
	for i, alias := range append([]string{s.custom}, tiers...) {
		if alias != "" && !IsClaude(t, alias) {
			held = append(held, [2]string{names[i], alias})
		}
	}
	for _, p := range sel.Models {
		if alias := bare(p); IsClaude(t, alias) && !slices.Contains(tiers, alias) {
			unslotted = append(unslotted, alias)
		}
	}
	return held, haiku, unslotted
}

// fillSlots places a Choose models answer from the catalogue alone, so the same picks always give the same slots.
// Ticked Claude models take the tiers their names say, the first other model the custom option, the rest tiers
// in three passes. A tier nothing took keeps its Claude model, else a Claude stand-in, else the default pick.
func fillSlots(t []models.Model, sel harness.ModelSelection) (slots, error) {
	s := slots{main: bare(cmp.Or(sel.Model, sel.Models[0]))}
	held := claudeTiers(t)
	var others, ticked []string
	isPick := false
	for _, p := range sel.Models {
		alias := bare(p)
		isPick = isPick || alias == s.main
		if !IsClaude(t, alias) {
			if !slices.Contains(others, alias) {
				others = append(others, alias)
			}
		} else if v := namedTier(alias); v != "" && !slices.Contains(ticked, v) {
			ticked = append(ticked, v)
			*held.tier(v) = alias
		}
	}
	if !isPick {
		return slots{}, fmt.Errorf("default model %q is not one of the chosen models", s.main)
	}
	if len(others) > MaxOtherModels {
		return slots{}, fmt.Errorf("%d models from other vendors chosen; Claude Code holds at most %d",
			len(others), MaxOtherModels)
	}
	if len(others) > 0 {
		s.custom, others = others[0], others[1:]
	}
	// Tiers the key grants no Claude model for go first, then those whose Claude model was not ticked.
	for pass := range 3 {
		for _, v := range tierVars {
			rank := 1
			if slices.Contains(ticked, v) {
				rank = 2
			} else if *held.tier(v) == "" {
				rank = 0
			}
			if rank == pass && len(others) > 0 {
				*s.tier(v), others = others[0], others[1:]
			}
		}
	}
	p, _ := models.FindPreset(t, models.PresetAnthropic)
	spare := slots{fable: p.Fable, opus: p.Opus, sonnet: p.Sonnet, haiku: p.Haiku}
	for _, v := range tierVars {
		if *s.tier(v) == "" {
			*s.tier(v) = cmp.Or(*held.tier(v), *spare.tier(v), s.main)
		}
	}
	return s, nil
}

// namedTier is the tier slot the name of alias says, in any case (claude-fable-5-2 names
// ANTHROPIC_DEFAULT_FABLE_MODEL), or "" when it names none.
func namedTier(alias string) string {
	for _, v := range tierVars {
		name := strings.TrimSuffix(strings.TrimPrefix(v, "ANTHROPIC_DEFAULT_"), "_MODEL")
		if strings.Contains(strings.ToUpper(alias), name) {
			return v
		}
	}
	return ""
}

// claudeTiers holds the granted Anthropic model of each tier; empty where the key grants none.
func claudeTiers(t []models.Model) slots {
	own := models.AnthropicTiers(t)
	return slots{fable: own.Fable, opus: own.Opus, sonnet: own.Sonnet, haiku: own.Haiku}
}

// grantedPin is the granted alias env pins under key, without its [1m] suffix, else fallback.
func grantedPin(t []models.Model, env map[string]any, key, fallback string) string {
	if v, ok := env[key].(string); ok {
		if _, granted := models.Find(t, bare(v)); granted {
			return bare(v)
		}
	}
	return fallback
}

// overlayJSON outranks native settings only for launcher-owned fields; it never holds the key.
func overlayJSON(
	baseURL, main string,
	ids map[string]string,
	name, window string,
	signIn *harness.IdP,
) []byte {
	env := map[string]string{
		"ANTHROPIC_BASE_URL":             baseURL,
		"ANTHROPIC_MODEL":                main,
		"ANTHROPIC_DEFAULT_OPUS_MODEL":   ids["OPUS"],
		"ANTHROPIC_DEFAULT_SONNET_MODEL": ids["SONNET"],
		"ANTHROPIC_DEFAULT_HAIKU_MODEL":  ids["HAIKU"],
		"ANTHROPIC_DEFAULT_FABLE_MODEL":  ids["FABLE"],
		"ANTHROPIC_CUSTOM_MODEL_OPTION":  ids["CUSTOM"],
		"ANTHROPIC_API_KEY":              "",
		"ANTHROPIC_AUTH_TOKEN":           "",
		"CLAUDE_CODE_USE_BEDROCK":        "",
		"CLAUDE_CODE_USE_VERTEX":         "",
		"CLAUDE_CODE_USE_FOUNDRY":        "",
		"AWS_BEARER_TOKEN_BEDROCK":       "",
	}
	maps.Copy(env, windowEnv(name, window))
	maps.Copy(env, credentialEnv(signIn))
	return harness.JSON(map[string]any{"model": main, "env": env})
}

// slot renders `<prefix>`, `<prefix>_NAME` and `<prefix>_DESCRIPTION`; the last two are blank without an alias.
func slot(t []models.Model, prefix, alias, id string) []string {
	name, desc := "", ""
	if alias != "" {
		m, _ := models.Find(t, alias)
		m.Alias = alias
		name, desc = alias+" (gateway)", m.DisplayName()+" via Aiven AI Gateway"
	}
	return []string{prefix + "=" + id, prefix + "_NAME=" + name, prefix + "_DESCRIPTION=" + desc}
}

func withSuffix(t []models.Model, alias string) string {
	if m, ok := models.Find(t, alias); ok && m.Context != nil && *m.Context >= suffixFloor {
		return alias + suffix
	}
	return alias
}

// Ready accepts actual Aiven wiring in the dedicated or canonical user settings: the gateway and the key helper of the
// credential, the token command of signIn or without one the key file's. Launch sets the rest of what follows the
// credential itself, so a file from a key setup does not start a sign-in session, nor the reverse.
func Ready(home, baseURL string, signIn *harness.IdP) error {
	_, err := configuredSettings(home, baseURL, signIn)
	return err
}

func configuredSettings(home, baseURL string, signIn *harness.IdP) (map[string]any, error) {
	// An empty home would make the paths relative, naming the project's own .claude files.
	if home == "" {
		return nil, config.ErrNoHome
	}
	helper, err := keyHelper(baseURL, signIn)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{SettingsFile, ".claude/settings.json"} {
		cfg, err := harness.ReadObject(filepath.Join(home, name))
		if err != nil {
			return nil, err
		}
		env, _ := cfg["env"].(map[string]any)
		if env["ANTHROPIC_BASE_URL"] == baseURL && cfg["apiKeyHelper"] == helper {
			return cfg, nil
		}
	}
	return nil, errors.New("settings have incompatible Aiven gateway or credential helper")
}

// Launch passes only launcher-owned settings inline. Native user/project settings remain additive;
// arbitrary extras in SettingsFile are retained by setup for direct native invocation.
func Launch(in Input) (harness.Plan, error) {
	cfg, err := configuredSettings(in.UserHome, in.BaseURL, in.IdP)
	if err != nil {
		return harness.Plan{}, err
	}
	s, err := withPins(in.Table, defaultSlots(in.Table), cfg, in.UserHome, in.WorkDir)
	if err != nil {
		return harness.Plan{}, err
	}
	main, ids := wiring(in.Table, s)
	// The window follows the model a native --model runs instead.
	name, window := windowVar(in.Table, running(s, s.main, in.Args))
	child := []string{
		"ANTHROPIC_BASE_URL=" + in.BaseURL,
		"ANTHROPIC_AUTH_TOKEN=",
		"ANTHROPIC_API_KEY=",
		"CLAUDE_CODE_USE_BEDROCK=",
		"CLAUDE_CODE_USE_VERTEX=",
		"CLAUDE_CODE_USE_FOUNDRY=",
		"AWS_BEARER_TOKEN_BEDROCK=",
		"ANTHROPIC_CUSTOM_HEADERS=" + credentialEnv(in.IdP)["ANTHROPIC_CUSTOM_HEADERS"],
		"ANTHROPIC_MODEL=" + main,
	}
	if in.IdP != nil {
		child = append(child, helperTTLVar+"="+helperTTL)
	}
	w := windowEnv(name, window)
	child = append(
		child,
		maxContextTokens+"="+w[maxContextTokens],
		autoCompactWindow+"="+w[autoCompactWindow],
	)
	child = append(child, slot(in.Table, "ANTHROPIC_DEFAULT_OPUS_MODEL", s.opus, ids["OPUS"])...)
	child = append(child, slot(in.Table, "ANTHROPIC_DEFAULT_SONNET_MODEL", s.sonnet, ids["SONNET"])...)
	child = append(child, slot(in.Table, "ANTHROPIC_DEFAULT_HAIKU_MODEL", s.haiku, ids["HAIKU"])...)
	child = append(child, slot(in.Table, "ANTHROPIC_DEFAULT_FABLE_MODEL", s.fable, ids["FABLE"])...)
	child = append(child, slot(in.Table, "ANTHROPIC_CUSTOM_MODEL_OPTION", s.custom, ids["CUSTOM"])...)
	var inline map[string]any
	if err := json.Unmarshal(
		overlayJSON(in.BaseURL, main, ids, name, window, in.IdP),
		&inline,
	); err != nil {
		return harness.Plan{}, err
	}
	// Setup turned gateway model discovery on; a file from an older setup lacks it until setup runs again.
	if env, _ := cfg["env"].(map[string]any); env[discoveryVar] == "1" {
		child = append(child, discoveryVar+"=1")
		inline["env"].(map[string]any)[discoveryVar] = "1"
	}
	if inline["apiKeyHelper"], err = keyHelper(in.BaseURL, in.IdP); err != nil {
		return harness.Plan{}, err
	}
	// One line, since cmd.exe cannot pass a newline to a batch file such as npm's claude.cmd.
	settings, err := json.Marshal(inline)
	if err != nil {
		return harness.Plan{}, err
	}
	return harness.Plan{
		Argv:    append([]string{"claude", "--settings", string(settings)}, in.Args...),
		Env:     child,
		UsesIdP: in.IdP != nil,
	}, nil
}

// menuVars put a model in /model beside the default: the custom option, then the tiers in fill order.
var menuVars = append([]string{"ANTHROPIC_CUSTOM_MODEL_OPTION"}, tierVars...)

// Menu is what a settings file setup writes offers in Claude Code's /model.
type Menu struct {
	// Default is the model a session starts on, without the [1m] suffix.
	Default string
	// Others are the distinct models the custom option and tier slots name, other than Default, in menuVars order.
	Others []string
	// Discovery is set when gateway discovery adds the key's granted Claude models.
	Discovery bool
}

// ReadMenu reads the menu from data, a settings file as setup writes it.
func ReadMenu(data []byte) (Menu, error) {
	var cfg map[string]any
	if err := json.Unmarshal(harness.Strip(data, harness.Strict), &cfg); err != nil {
		return Menu{}, fmt.Errorf("read Claude settings: %w", err)
	}
	env, _ := cfg["env"].(map[string]any)
	s, _, _ := pinnedFrom(nil, slots{}, layer{kind: layerProject, settings: cfg})
	def := cmp.Or(running(s, s.main, nil), s.main)
	menu := Menu{Default: bare(def), Discovery: env[discoveryVar] == "1"}
	for _, name := range menuVars {
		v, _ := env[name].(string)
		if m := bare(v); m != "" && m != menu.Default && !slices.Contains(menu.Others, m) {
			menu.Others = append(menu.Others, m)
		}
	}
	return menu, nil
}
