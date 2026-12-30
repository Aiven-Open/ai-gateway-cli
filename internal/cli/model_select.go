// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/claude"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/codex"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/copilot"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/omp"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/opencode"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/pi"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

func isLauncherPrefTool(tool string) bool {
	return tool == "pi" || tool == "opencode" || tool == "omp" || tool == "copilot" || tool == "hermes"
}

// grantedModelPref returns the persisted launcher alias for tool when table still grants it as a chat model.
func grantedModelPref(env config.Env, table []models.Model, tool string) string {
	if !isLauncherPrefTool(tool) {
		return ""
	}
	pref, err := config.LoadModelPref(env.UserHome, env.BaseURL, tool)
	if err != nil || pref == "" {
		return ""
	}
	if _, ok := models.FindChat(table, pref); ok {
		return pref
	}
	return ""
}

// effectiveToolSelection resolves the selection used for planning, review display, and protocol probes:
// an explicit selection wins; otherwise for launcher-preference tools, a persisted launcher preference that table
// grants as a chat model is reused so native defaults, review output, and probes stay aligned.
func effectiveToolSelection(
	tool string,
	table []models.Model,
	sel harness.ModelSelection,
	currentPref string,
) harness.ModelSelection {
	if !sel.IsZero() || !isLauncherPrefTool(tool) || currentPref == "" {
		return sel
	}
	if _, ok := models.FindChat(table, currentPref); ok {
		return harness.ModelSelection{Model: currentPref}
	}
	return harness.ModelSelection{}
}

type configuredModel struct {
	present bool
	granted bool
	file    string
	setting string
	model   string
	// overrideFile and overrideModel are a project Claude file's ungranted model, which setup never writes.
	overrideFile  string
	overrideModel string
}

func (c configuredModel) overridden() bool { return c.overrideFile != "" }

// projectOverrideWarning is the models-step line for a project file that selects a model the key does not grant.
func projectOverrideWarning(env config.Env, tool string, c configuredModel) string {
	return fmt.Sprintf(
		"%s: this folder has its own settings in %s. They select %s, which this key does not grant. "+
			"Setup does not change project files.",
		toolLabel(tool),
		safe(shortHomePath(env.UserHome, c.overrideFile)),
		shownModel(c.overrideModel),
	)
}

// projectOverrideNote is kept on the tool's outcome line; launchCmd is how the user launches Claude Code.
func projectOverrideNote(env config.Env, launchCmd string, c configuredModel) string {
	return fmt.Sprintf("this folder has its own settings in %s that select %s, which this key does "+
		"not grant; %s ignores that model, plain claude started here uses it",
		safe(shortHomePath(env.UserHome, c.overrideFile)), shownModel(c.overrideModel), launchCmd)
}

// inspectConfiguredModel is the model tool is configured with, and for Claude Code the ungranted model a project
// file selects beside it: setup cannot repair that file, so it is carried alongside and not as the configured model.
func inspectConfiguredModel(
	tool string,
	env config.Env,
	table []models.Model,
	snapshot, plan0 harness.Plan,
) configuredModel {
	c := configuredIn(tool, env, table, snapshot, plan0)
	if tool == "claude" {
		if path, alias, _, bad := claude.ProjectUngranted(table, env.UserHome, env.WorkDir); bad {
			c.overrideFile, c.overrideModel = path, alias
		}
	}
	return c
}

func configuredIn(
	tool string,
	env config.Env,
	table []models.Model,
	snapshot, plan0 harness.Plan,
) configuredModel {
	switch tool {
	case "codex":
		if len(snapshot.Files) < 2 {
			return configuredModel{}
		}
		var file, setting, model string
		if snapshot.Files[1].Existed {
			var profile map[string]any
			if err := toml.Unmarshal(snapshot.Files[1].Before, &profile); err == nil {
				if m, ok := profile["model"].(string); ok && m != "" {
					file, setting, model = snapshot.Files[1].Path, "model", m
				}
			}
		}
		if model == "" && snapshot.Files[0].Existed {
			var cfg map[string]any
			if err := toml.Unmarshal(snapshot.Files[0].Before, &cfg); err == nil {
				if profiles, ok := cfg["profiles"].(map[string]any); ok {
					if legacy, ok := profiles["aiven"].(map[string]any); ok {
						if m, ok := legacy["model"].(string); ok && m != "" {
							file, setting, model = snapshot.Files[0].Path, "profiles.aiven.model", m
						}
					}
				}
			}
		}
		if model == "" {
			return configuredModel{}
		}
		_, granted := models.FindChat(table, model)
		return configuredModel{
			present: true,
			granted: granted,
			file:    file,
			setting: setting,
			model:   model,
		}
	case "claude":
		planned := make(map[string][]byte, len(plan0.Files))
		for _, f := range plan0.Files {
			planned[f.Path] = f.Data
		}
		snapByPath := make(map[string]harness.File, len(snapshot.Files))
		for _, f := range snapshot.Files {
			snapByPath[f.Path] = f
		}
		// Check effective layered model (covers dedicated, ~/.claude/settings.json and project layers).
		if effPath, effAlias, effSetting, err := claude.Effective(
			table,
			env.UserHome,
			env.WorkDir,
			planned,
		); err == nil &&
			effAlias != "" {
			_, granted := models.FindChat(table, effAlias)
			if !granted {
				return configuredModel{
					present: true,
					granted: false,
					file:    effPath,
					setting: cmp.Or(effSetting, "model"),
					model:   effAlias,
				}
			}
			if effPath != "" && effSetting != "" {
				snap, inSnap := snapByPath[effPath]
				setting := effSetting
				existed := !inSnap
				if inSnap && snap.Existed {
					if _, diskSetting, err := claude.SelectedSetting(
						harness.Strip(snap.Before, harness.Strict),
					); err == nil &&
						diskSetting != "" {
						setting = diskSetting
						existed = true
					}
				}
				if existed {
					return configuredModel{
						present: true,
						granted: true,
						file:    effPath,
						setting: setting,
						model:   effAlias,
					}
				}
			}
		}
		// Also inspect every existing snapshot file (dedicated + user settings.json) for ungranted models.
		var firstGranted configuredModel
		for _, snap := range snapshot.Files {
			if !snap.Existed {
				continue
			}
			effective, setting, err := claude.SelectedSetting(harness.Strip(snap.Before, harness.Strict))
			if err != nil || effective == "" || setting == "" {
				continue
			}
			_, granted := models.FindChat(table, effective)
			cur := configuredModel{
				present: true,
				granted: granted,
				file:    snap.Path,
				setting: setting,
				model:   effective,
			}
			if !granted {
				return cur
			}
			if !firstGranted.present {
				firstGranted = cur
			}
		}
		return firstGranted
	}
	return launcherPrefModel(env, table, tool)
}

// shortHomePath renders path with a leading "~" when it lies under userHome.
func shortHomePath(userHome, path string) string {
	if userHome == "" || path == "" {
		return path
	}
	rel, err := filepath.Rel(userHome, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		return path
	}
	return "~/" + filepath.ToSlash(rel)
}

// toolBadge returns the Beat 1 live status badge for tool using read-only snapshot & gateway state. With signIn, a
// tool counts as configured only when it already authenticates with that sign-in profile.
func toolBadge(
	tool string,
	env config.Env,
	existing configuredModel,
	hermesView *hermes.Inspection,
	signIn *harness.IdP,
) string {
	if existing.present && !existing.granted {
		return fmt.Sprintf(
			"! ungranted: %s in %s",
			shownModel(existing.model),
			safe(shortHomePath(env.UserHome, existing.file)),
		)
	}
	if existing.overridden() {
		return fmt.Sprintf(
			"! ungranted: %s in %s",
			shownModel(existing.overrideModel),
			safe(shortHomePath(env.UserHome, existing.overrideFile)),
		)
	}
	var ready bool
	switch tool {
	case "pi":
		_, err := pi.Ready(env.UserHome, env.BaseURL, signIn)
		ready = err == nil
	case "opencode":
		_, err := opencode.Ready(env.UserHome, env.ConfigHome, env.BaseURL)
		ready = err == nil && signIn == nil
	case "omp":
		_, err := omp.Ready(env.UserHome, env.BaseURL, signIn)
		ready = err == nil
	case "hermes":
		ready = signIn == nil && hermesView != nil && hermesView.Ready(env.BaseURL) == nil
	case "claude":
		ready = claude.Ready(env.UserHome, env.BaseURL, signIn) == nil
	case "codex":
		_, err := codex.Ready(env.UserHome, env.BaseURL, signIn)
		ready = err == nil
	case "copilot":
		_, err := copilot.Ready(env.UserHome, env.BaseURL)
		ready = err == nil && signIn == nil
	}
	if !ready {
		return "new"
	}
	if existing.present && existing.model != "" {
		return fmt.Sprintf("configured (%s)", shownModel(existing.model))
	}
	return "configured"
}

// resolvedToolModel returns the effective model alias for tool given its planned config and resolved selection.
func resolvedToolModel(
	tool string,
	env config.Env,
	table []models.Model,
	plan harness.Plan,
	sel harness.ModelSelection,
) string {
	switch tool {
	case "claude":
		planned := make(map[string][]byte, len(plan.Files))
		for _, f := range plan.Files {
			planned[f.Path] = f.Data
		}
		if _, alias, _, err := claude.Effective(
			table,
			env.UserHome,
			env.WorkDir,
			planned,
		); err == nil &&
			alias != "" {
			return alias
		}
		if len(plan.Files) > 0 {
			if alias, err := claude.Selected(plan.Files[0].Data); err == nil && alias != "" {
				return alias
			}
		}
	case "codex":
		if len(plan.Files) > 0 {
			var cfg map[string]any
			if err := toml.Unmarshal(plan.Files[len(plan.Files)-1].Data, &cfg); err == nil {
				if m, _ := cfg["model"].(string); m != "" {
					return m
				}
			}
		}
		return models.CodexOrFirst(table)
	case "pi", "opencode", "omp", "copilot", "hermes":
		return harness.AliasFor(table, sel)
	}
	return models.SonnetOrFirst(table)
}

type modelMenuItem struct {
	option       option
	refuse       bool
	custom       bool
	customize    bool
	fixConflicts bool
	sel          harness.ModelSelection
}

type multiModelDecision struct {
	shared       harness.ModelSelection
	perTool      map[string]harness.ModelSelection
	customize    bool
	summaryLabel string
}

// selectMultiToolModels runs Beat 2 when 2+ tools are selected, resolving ungranted conflicts inline
// alongside presets rather than forcing [1/N]..[N/N] prompts across healthy tools.
func selectMultiToolModels(
	deps Deps,
	p presenter,
	env config.Env,
	eligible []*setupTarget,
	table []models.Model,
	allowBack bool,
) (multiModelDecision, error) {
	var conflicted []*setupTarget
	fixMap := map[string]harness.ModelSelection{}
	var fixParts []string
	allFixable := true
	for _, t := range eligible {
		if t.existing.present && !t.existing.granted {
			conflicted = append(conflicted, t)
			if alias := models.ProviderAlias(table, t.existing.model); alias != "" {
				fixMap[t.out.tool] = harness.ModelSelection{Model: alias}
				fixParts = append(fixParts, fmt.Sprintf("%s -> %s", toolLabel(t.out.tool), safe(alias)))
			} else {
				allFixable = false
			}
		}
	}

	var items []modelMenuItem
	if len(conflicted) > 0 {
		for _, t := range conflicted {
			p.ui.railWarn(fmt.Sprintf(
				"%s: %s (%s) selects %s, which this key does not grant.",
				toolLabel(t.out.tool),
				shortHomePath(env.UserHome, t.existing.file),
				t.existing.setting,
				shownModel(t.existing.model),
			))
		}
		if allFixable && len(fixParts) > 0 {
			items = append(items, modelMenuItem{
				option: option{
					label:  "Switch " + strings.Join(fixParts, ", ") + " & use Recommended defaults",
					detail: recommendedDefaultsDetail(env, eligible, table),
				},
				fixConflicts: true,
			})
		} else {
			items = append(items, modelMenuItem{
				option: option{
					label: "Leave unchanged (cancel setup)",
					detail: "refuse setup without changing " + safe(shortHomePath(
						env.UserHome,
						conflicted[0].existing.file,
					)),
				},
				refuse: true,
			})
		}
	} else {
		items = append(items, modelMenuItem{
			option: option{
				label:  "Recommended defaults",
				detail: recommendedDefaultsDetail(env, eligible, table),
			},
		})
	}
	for _, pr := range models.Presets(table) {
		items = append(items, modelMenuItem{
			option: option{label: pr.Name, detail: safe(pr.Main)},
			sel:    harness.ModelSelection{Preset: pr.ID},
		})
	}
	items = append(items, modelMenuItem{
		option:    option{label: "Customize per tool…", detail: "pick separately for each tool"},
		customize: true,
	})
	if len(conflicted) > 0 && allFixable && len(fixParts) > 0 {
		items = append(items, modelMenuItem{
			option: option{
				label: "Leave unchanged (cancel setup)",
				detail: "refuse setup without changing " + safe(shortHomePath(
					env.UserHome,
					conflicted[0].existing.file,
				)),
			},
			refuse: true,
		})
	}

	subtitle := multiToolSubtitle(eligible, table)
	opts := make([]option, len(items))
	for i, it := range items {
		opts[i] = it.option
	}
	pickedIdx, err := selectMenuOption(deps, p, "Default model", subtitle, opts, 0, allowBack)
	if err != nil {
		return multiModelDecision{}, err
	}
	chosen := items[pickedIdx]
	if chosen.refuse {
		c0 := conflicted[0]
		return multiModelDecision{}, notGranted(env.UserHome, c0.existing.file, c0.existing.model, table)
	}
	if chosen.customize {
		return multiModelDecision{customize: true}, nil
	}
	if chosen.fixConflicts {
		return multiModelDecision{
			perTool:      fixMap,
			summaryLabel: chosen.option.label,
		}, nil
	}
	return multiModelDecision{
		shared:       chosen.sel,
		summaryLabel: chosen.option.label,
	}, nil
}

type customizeHubAction int

const (
	customizeHubTool customizeHubAction = iota
	customizeHubSequential
	customizeHubDone
	customizeHubRefuse
)

type customizeHubChoice struct {
	action    customizeHubAction
	toolIndex int
}

type customizeHubItem struct {
	option option
	choice customizeHubChoice
}

// selectCustomizeHub lets the user pick a single harness to customize (returning here to finish or
// customize another) or choose to step through all selected harnesses one by one.
func selectCustomizeHub(
	deps Deps,
	p presenter,
	env config.Env,
	eligible []*setupTarget,
	table []models.Model,
	draft map[string]toolDraft,
) (customizeHubChoice, error) {
	hasUnresolved := false
	firstUnresolved := -1
	customizedAny := false
	items := make([]customizeHubItem, 0, len(eligible)+2)
	for idx, t := range eligible {
		entry := draft[t.out.tool]
		var detail string
		switch {
		case entry.set:
			customizedAny = true
			detail = safe(entry.label)
		case t.existing.present && !t.existing.granted:
			hasUnresolved = true
			if firstUnresolved < 0 {
				firstUnresolved = idx
			}
			detail = fmt.Sprintf(
				"! ungranted: %s in %s",
				shownModel(t.existing.model),
				safe(shortHomePath(env.UserHome, t.existing.file)),
			)
		case t.existing.present && t.existing.granted:
			detail = shownModel(t.existing.model) + " (current)"
		default:
			detail = safe(defaultToolPreviewModel(t.out.tool, env, table)) + " (default)"
		}
		items = append(items, customizeHubItem{
			option: option{label: toolLabel(t.out.tool), detail: detail},
			choice: customizeHubChoice{action: customizeHubTool, toolIndex: idx},
		})
	}
	items = append(items, customizeHubItem{
		option: option{
			label:  "Customize one by one…",
			detail: fmt.Sprintf("step through all %d tools in order", len(eligible)),
		},
		choice: customizeHubChoice{action: customizeHubSequential},
	})

	doneIdx := len(items)
	if hasUnresolved {
		items = append(items, customizeHubItem{
			option: option{
				label:  "Leave unchanged (cancel setup)",
				detail: "refuse setup without modifying ungranted configs",
			},
			choice: customizeHubChoice{action: customizeHubRefuse},
		})
	} else {
		items = append(items, customizeHubItem{
			option: option{
				label:  "Done — continue",
				detail: "keep remaining defaults and continue",
			},
			choice: customizeHubChoice{action: customizeHubDone},
		})
	}

	cursor := 0
	if firstUnresolved >= 0 {
		cursor = firstUnresolved
	} else if customizedAny {
		cursor = doneIdx
	}

	subtitle := "Pick a harness to customize, or select Done — continue"
	if hasUnresolved {
		subtitle = "Resolve ungranted models before continuing"
	}

	opts := make([]option, len(items))
	for i, it := range items {
		opts[i] = it.option
	}
	pickedIdx, err := selectMenuOption(
		deps,
		p,
		"Customize default model per tool",
		subtitle,
		opts,
		cursor,
		true,
	)
	if err != nil {
		return customizeHubChoice{}, err
	}
	return items[pickedIdx].choice, nil
}

func defaultToolPreviewModel(tool string, env config.Env, table []models.Model) string {
	switch tool {
	case "claude":
		return claude.DefaultModel(table)
	case "codex":
		return models.CodexOrFirst(table)
	case "pi", "opencode", "omp", "copilot", "hermes":
		if pref := grantedModelPref(env, table, tool); pref != "" {
			return pref
		}
		return models.SonnetOrFirst(table)
	default:
		return models.SonnetOrFirst(table)
	}
}

func multiToolSubtitle(eligible []*setupTarget, table []models.Model) string {
	var names, catalogues []string
	for _, t := range eligible {
		names = append(names, toolLabel(t.out.tool))
		if isLauncherPrefTool(t.out.tool) {
			catalogues = append(catalogues, toolLabel(t.out.tool))
		}
	}
	sub := strings.Join(names, ", ")
	if len(catalogues) > 0 {
		sub += fmt.Sprintf(" · %s register all %d granted models",
			strings.Join(catalogues, "/"), len(table))
	}
	return sub
}

func recommendedDefaultsDetail(
	env config.Env,
	eligible []*setupTarget,
	table []models.Model,
) string {
	var order []string
	grouped := map[string][]string{}
	for _, t := range eligible {
		alias := ""
		if t.existing.present && t.existing.granted {
			alias = t.existing.model
		} else {
			alias = defaultToolPreviewModel(t.out.tool, env, table)
		}
		if alias == "" {
			continue
		}
		if _, seen := grouped[alias]; !seen {
			order = append(order, alias)
		}
		grouped[alias] = append(grouped[alias], toolLabel(t.out.tool))
	}
	if len(order) == 0 {
		return "keep existing granted models; apply defaults"
	}
	if len(order) == 1 {
		return "keep existing; default: " + safe(order[0])
	}
	// Lead with the shared default alias, naming only tools whose effective default differs.
	primary := order[0]
	for _, alias := range order[1:] {
		if len(grouped[alias]) > len(grouped[primary]) {
			primary = alias
		}
	}
	parts := []string{safe(primary)}
	for _, alias := range order {
		if alias == primary {
			continue
		}
		parts = append(parts, strings.Join(grouped[alias], ", ")+": "+safe(alias))
	}
	return "keep existing; defaults: " + strings.Join(parts, " / ")
}

func buildModelMenu(
	tool string,
	env config.Env,
	table []models.Model,
	existing configuredModel,
	index, total int,
) (title, subtitle string, items []modelMenuItem, defaultIdx int) {
	prefix := ""
	if total > 1 {
		prefix = fmt.Sprintf("[%d/%d] ", index, total)
	}
	title = "Default model for " + toolLabel(tool)
	if tool != "codex" {
		subtitle = fmt.Sprintf(
			"Registers all %d granted models; sets default for the launcher CLI",
			len(table),
		)
	}
	title, items = ungrantedItems(prefix+title, env, table, existing)
	if existing.present && existing.granted {
		items = append(items, modelMenuItem{
			option: option{
				label:  fmt.Sprintf("Keep current (%s)", shownModel(existing.model)),
				detail: "leave current model unchanged",
			},
		})
	}
	var defaultModel string
	if !existing.present && tool == "codex" {
		defaultModel = models.CodexOrFirst(table)
	}
	presets := models.Presets(table)
	for _, pr := range presets {
		if defaultModel != "" && pr.Main == defaultModel {
			defaultIdx = len(items)
		}
		items = append(items, modelMenuItem{
			option: option{label: pr.Name, detail: safe(pr.Main)},
			sel:    harness.ModelSelection{Preset: pr.ID},
		})
	}
	// Without a curated preset, offer the catalogue default by name: a zero selection would keep the
	// current model, and the saved launcher preference is what Keep current already offers.
	if len(presets) == 0 {
		def := models.SonnetOrFirst(table)
		if tool == "codex" {
			def = models.CodexOrFirst(table)
		}
		if def != "" {
			items = append(items, modelMenuItem{
				option: option{label: "Recommended defaults", detail: safe(def)},
				sel:    harness.ModelSelection{Model: def},
			})
		}
	}
	if n := countCustomModels(table); n > 0 {
		items = append(items, modelMenuItem{
			option: option{
				label:  "Custom model…",
				detail: fmt.Sprintf("pick from %d granted models", n),
			},
			custom: true,
		})
	}
	return title, subtitle, items, defaultIdx
}

func modelDisplayDetail(table []models.Model, alias string) string {
	if m, ok := models.Find(table, alias); ok {
		if name := safe(m.DisplayName()); name != "" && name != safe(alias) {
			return name
		}
	}
	return ""
}

// sharedSelection is the shared Default model answer as tool takes it. Claude Code takes a vendor
// preset as its default model only, so its tier slots stay on granted Claude models; without any,
// it takes the whole preset, fast tier included.
func sharedSelection(
	tool string,
	table []models.Model,
	sel harness.ModelSelection,
) harness.ModelSelection {
	if tool != "claude" || sel.Preset == "" || !grantsClaude(table) {
		return sel
	}
	main, err := sel.ResolveMain(table)
	if err != nil || main == "" {
		return sel
	}
	return harness.ModelSelection{Model: main}
}

func selectToolModel(
	deps Deps,
	p presenter,
	env config.Env,
	tool string,
	table []models.Model,
	existing configuredModel,
	index, total int,
	allowBack bool,
) (harness.ModelSelection, string, error) {
	if existing.present && !existing.granted {
		p.ui.railWarn(fmt.Sprintf("%s: %s (%s) selects %s, which this key does not grant.",
			toolLabel(tool), shortHomePath(env.UserHome, existing.file), existing.setting,
			shownModel(existing.model)))
	}
	if tool == "claude" {
		return selectClaudeModels(deps, p, env, table, existing, index, total, allowBack)
	}
	title, subtitle, items, defaultIdx := buildModelMenu(tool, env, table, existing, index, total)
	if len(items) == 0 {
		return harness.ModelSelection{}, "", nil
	}
	opts := make([]option, len(items))
	for i, it := range items {
		opts[i] = it.option
	}
	for {
		pickedIdx, err := selectMenuOption(deps, p, title, subtitle, opts, defaultIdx, allowBack)
		if err != nil {
			return harness.ModelSelection{}, "", err
		}
		chosen := items[pickedIdx]
		if chosen.refuse {
			return harness.ModelSelection{}, "", notGranted(
				env.UserHome,
				existing.file,
				existing.model,
				table,
			)
		}
		if !chosen.custom {
			return chosen.sel, chosen.option.label, nil
		}
		alias, err := pickSpecificModel(deps, p, tool, table)
		if errors.Is(err, errBack) {
			continue
		}
		if err != nil {
			return harness.ModelSelection{}, "", err
		}
		return harness.ModelSelection{Model: alias}, alias, nil
	}
}

// selectMenuOption presents a single-choice rail menu via the inline selector or numbered plain prompt,
// keeping the default cursor / Enter choice and Back behavior aligned across both renderers.
func selectMenuOption(
	deps Deps,
	p presenter,
	title, subtitle string,
	opts []option,
	defaultIdx int,
	allowBack bool,
) (int, error) {
	if defaultIdx < 0 || defaultIdx >= len(opts) {
		defaultIdx = 0
	}
	if p.inline != nil {
		picked, err := p.inline.Select(choice{
			title:     title,
			subtitle:  subtitle,
			options:   opts,
			cursor:    defaultIdx,
			allowBack: allowBack,
			rail:      true,
			theme:     &p.ui.th,
		})
		if err != nil {
			return 0, err
		}
		return picked[0], nil
	}
	p.ui.line(2, title+":")
	if subtitle != "" {
		p.ui.note(2, subtitle)
	}
	for i, o := range opts {
		line := fmt.Sprintf("%d) %s", i+1, o.label)
		if o.detail != "" {
			line += " (" + o.detail + ")"
		}
		p.ui.line(4, line)
	}
	prompt := fmt.Sprintf("Choose model option (Enter for %d): ", defaultIdx+1)
	if allowBack {
		prompt = fmt.Sprintf(`Choose model option (Enter for %d, or "back"): `, defaultIdx+1)
	}
	for range 3 {
		answer, err := deps.Prompter.ReadLine(prompt)
		if errors.Is(err, io.EOF) || errors.Is(err, errInputEnded) {
			return 0, errInputEnded
		}
		if err != nil {
			return 0, err
		}
		trimmed := strings.TrimSpace(answer)
		if trimmed == "" {
			return defaultIdx, nil
		}
		if allowBack && (strings.EqualFold(trimmed, "b") || strings.EqualFold(trimmed, "back")) {
			return 0, errBack
		}
		if n, err := strconv.Atoi(trimmed); err == nil && n >= 1 && n <= len(opts) {
			return n - 1, nil
		}
		p.ui.line(2, fmt.Sprintf("Choose a number from 1 to %d.", len(opts)))
	}
	return 0, errors.New("no answer: expected model option number")
}

// customModelGroups are the models the Custom model… picker offers: every granted chat model but the router.
func customModelGroups(table []models.Model) []models.Group {
	var nonRouter []models.Model
	for _, m := range table {
		if m.Alias != models.Router && !m.IsNonChat() {
			nonRouter = append(nonRouter, m)
		}
	}
	if len(nonRouter) == 0 {
		return nil
	}
	return models.Grouped(nonRouter)
}

func countCustomModels(table []models.Model) int {
	n := 0
	for _, m := range table {
		if m.Alias != models.Router && !m.IsNonChat() {
			n++
		}
	}
	return n
}

func pickSpecificModel(
	deps Deps,
	p presenter,
	tool string,
	table []models.Model,
) (string, error) {
	groups := customModelGroups(table)
	var flat []models.Model
	for _, g := range groups {
		flat = append(flat, g.Models...)
	}
	if len(flat) == 0 {
		return "", errors.New("no models available to choose")
	}
	if p.inline != nil {
		c := choice{
			title:         "Select a model for " + toolLabel(tool),
			allowBack:     true,
			filterDefault: true,
			rail:          true,
			theme:         &p.ui.th,
		}
		for _, g := range groups {
			for _, m := range g.Models {
				c.options = append(c.options, option{label: safe(m.Alias), detail: modelDetail(m)})
			}
		}
		picked, err := p.inline.Select(c)
		if err != nil {
			return "", err
		}
		return flat[picked[0]].Alias, nil
	}
	p.ui.line(2, "Select a model for "+toolLabel(tool)+":")
	printGroupedModels(p, groups)
	for range 3 {
		answer, err := deps.Prompter.ReadLine(`Choose model number or id (or "back"): `)
		if errors.Is(err, io.EOF) || errors.Is(err, errInputEnded) {
			return "", errInputEnded
		}
		if err != nil {
			return "", err
		}
		trimmed := strings.TrimSpace(answer)
		if strings.EqualFold(trimmed, "b") || strings.EqualFold(trimmed, "back") {
			return "", errBack
		}
		if n, err := strconv.Atoi(trimmed); err == nil && n >= 1 && n <= len(flat) {
			return flat[n-1].Alias, nil
		}
		for _, m := range flat {
			if m.Alias == trimmed {
				return m.Alias, nil
			}
		}
		p.ui.line(2, "Choose a number or model id from the list.")
	}
	return "", errors.New("no answer: expected model number or id")
}

// selectDirectInvocation runs Beat 3 in plain English, allowing step-back to Beat 2.
func selectDirectInvocation(
	deps Deps,
	p presenter,
	env config.Env,
	eligible []*setupTarget,
) (string, error) {
	if eligible = withholdUneditable(p, eligible); len(eligible) == 0 {
		return "none", nil
	}
	if len(eligible) == 1 {
		t := eligible[0]
		tool := t.out.tool
		nativeFile := nativeDefaultFile(t, env)
		yesDetail := "updates " + nativeFile
		if tool == "claude" && t.existing.present && !t.existing.granted &&
			t.existing.file == filepath.Join(env.UserHome, ".claude", "settings.json") {
			yesDetail += " (fixes ungranted model)"
		}
		launchLabel := fmt.Sprintf("No — only via '"+p.cmd+" %s'", tool)
		launchDetail := "keeps existing " + nativeFile + " default"
		if tool == "opencode" {
			launchLabel = fmt.Sprintf("No — only via '%s opencode run' (v2: mini)", p.cmd)
			launchDetail = "keeps existing " + nativeFile + " default for interactive opencode"
		}
		opts := []option{
			{
				label:  fmt.Sprintf("Yes — make Aiven the default for %s", toolLabel(tool)),
				detail: yesDetail,
			},
			{
				label:  launchLabel,
				detail: launchDetail,
			},
		}
		pickedIdx, err := chooseDirectOption(
			deps,
			p,
			fmt.Sprintf("Use Aiven AI Gateway as the default for %s?", toolLabel(tool)),
			opts,
		)
		if err != nil {
			return "", err
		}
		t.out.asDefault = pickedIdx == 0
		if t.out.asDefault {
			return fmt.Sprintf("%s (%s)", toolLabel(tool), nativeFile), nil
		}
		return "launch command only", nil
	}

	multiDetail := "keeps your current defaults"
	for _, t := range eligible {
		if t.out.tool == "opencode" {
			ocFile := "opencode.json"
			if t.nativeFile != "" {
				ocFile = filepath.Base(t.nativeFile)
			}
			multiDetail = "keeps current defaults " +
				"(interactive opencode uses global " + ocFile + "; run/v2 mini use Aiven)"
			break
		}
	}
	opts := []option{
		{
			label:  fmt.Sprintf("Yes — all %d tools", len(eligible)),
			detail: "running tools directly uses Aiven automatically",
		},
		{
			label:  "No — only via '" + p.cmd + " <tool>'",
			detail: multiDetail,
		},
		{
			label:  "Choose per tool…",
			detail: "pick which tool configs to update",
		},
	}
	for {
		pickedIdx, err := chooseDirectOption(deps, p, "Use Aiven AI Gateway as the default?", opts)
		if err != nil {
			return "", err
		}
		switch pickedIdx {
		case 0:
			for _, t := range eligible {
				t.out.asDefault = true
			}
			return fmt.Sprintf("all %d tools", len(eligible)), nil
		case 1:
			for _, t := range eligible {
				t.out.asDefault = false
			}
			return "launch command only", nil
		case 2:
			summary, err := selectDirectPerTool(deps, p, env, eligible)
			if errors.Is(err, errBack) {
				continue
			}
			return summary, err
		}
	}
}

func chooseDirectOption(deps Deps, p presenter, title string, opts []option) (int, error) {
	if p.inline != nil {
		c := choice{
			title:     title,
			options:   opts,
			allowBack: true,
			rail:      true,
			theme:     &p.ui.th,
		}
		picked, err := p.inline.Select(c)
		if err != nil {
			return 0, err
		}
		return picked[0], nil
	}
	p.ui.line(2, title)
	for i, o := range opts {
		line := fmt.Sprintf("%d) %s", i+1, o.label)
		if o.detail != "" {
			line += " (" + o.detail + ")"
		}
		p.ui.line(4, line)
	}
	for range 3 {
		answer, err := deps.Prompter.ReadLine(
			`Choose default-provider option (Enter for 1, or "back"): `,
		)
		if errors.Is(err, io.EOF) || errors.Is(err, errInputEnded) {
			return 0, errInputEnded
		}
		if err != nil {
			return 0, err
		}
		trimmed := strings.ToLower(strings.TrimSpace(answer))
		switch trimmed {
		case "", "y", "yes":
			return 0, nil
		case "n", "no":
			return 1, nil
		case "b", "back":
			return 0, errBack
		}
		if n, err := strconv.Atoi(trimmed); err == nil && n >= 1 && n <= len(opts) {
			return n - 1, nil
		}
		p.ui.line(2, fmt.Sprintf("Choose a number from 1 to %d.", len(opts)))
	}
	return 0, errors.New("no answer: expected default-provider option")
}

func selectDirectPerTool(
	deps Deps,
	p presenter,
	env config.Env,
	eligible []*setupTarget,
) (string, error) {
	if p.inline != nil {
		c := choice{
			title:     "Default provider per tool",
			multi:     true,
			allowBack: true,
			rail:      true,
			theme:     &p.ui.th,
		}
		for _, t := range eligible {
			detail := nativeDefaultFile(t, env)
			if t.out.tool == "claude" && t.existing.present && !t.existing.granted &&
				t.existing.file == filepath.Join(env.UserHome, ".claude", "settings.json") {
				detail += " (fixes ungranted model)"
			}
			c.options = append(c.options, option{
				label:  toolLabel(t.out.tool),
				detail: detail,
				picked: t.out.asDefault,
			})
		}
		picked, err := p.inline.Select(c)
		if err != nil {
			return "", err
		}
		pickedSet := map[int]bool{}
		for _, i := range picked {
			pickedSet[i] = true
		}
		var names []string
		for i, t := range eligible {
			t.out.asDefault = pickedSet[i]
			if t.out.asDefault {
				names = append(names, toolLabel(t.out.tool))
			}
		}
		if len(names) == 0 {
			return "via '" + p.cmd + " <tool>'", nil
		}
		return strings.Join(names, ", ") + " directly", nil
	}
	var names []string
	offered := make([]string, len(eligible))
	p.ui.line(2, "Choose tools to use Aiven AI Gateway as the default:")
	for i, t := range eligible {
		offered[i] = t.out.tool
		p.ui.line(
			4,
			fmt.Sprintf("%d) %s (%s)", i+1, toolLabel(t.out.tool), nativeDefaultFile(t, env)),
		)
	}
	for range 3 {
		answer, err := deps.Prompter.ReadLine(
			`Numbers or names separated by commas, "all", Enter for none, or "back": `,
		)
		if errors.Is(err, io.EOF) || errors.Is(err, errInputEnded) {
			return "", errInputEnded
		}
		if err != nil {
			return "", err
		}
		trimmed := strings.TrimSpace(answer)
		if strings.EqualFold(trimmed, "b") || strings.EqualFold(trimmed, "back") {
			return "", errBack
		}
		picked, ok := parsePickOffered(trimmed, offered)
		if !ok {
			p.ui.line(2, "Choose from the list, for example 1,2 or pi,codex.")
			continue
		}
		for _, t := range eligible {
			t.out.asDefault = slices.Contains(picked, t.out.tool)
			if t.out.asDefault {
				names = append(names, toolLabel(t.out.tool))
			}
		}
		if len(names) == 0 {
			return "via '" + p.cmd + " <tool>'", nil
		}
		return strings.Join(names, ", ") + " directly", nil
	}
	return "", errors.New("no answer: expected tool numbers or names")
}

// launcherPrefModel is a Pi, OpenCode, OMP, Copilot or Hermes launcher preference the key still grants as a chat
// model, as a configured model, so a single-tool rerun offers to keep it as the multi-tool path already does. Other
// tools have none.
func launcherPrefModel(env config.Env, table []models.Model, tool string) configuredModel {
	pref := grantedModelPref(env, table, tool)
	if pref == "" {
		return configuredModel{}
	}
	return configuredModel{
		present: true,
		granted: true,
		file:    config.ModelPrefsPath(env.UserHome),
		setting: tool,
		model:   pref,
	}
}

// nativeFileOf is the file setup edits to make Aiven a tool's default, as inspection found it: the file only that
// choice adds to the write set, else the first file setup edits, which is the native one for OpenCode and Codex.
func nativeFileOf(snapshot, launcherOnly harness.Plan) string {
	dedicated := make(map[string]bool, len(launcherOnly.Files))
	for _, f := range launcherOnly.Files {
		dedicated[f.Path] = true
	}
	for _, f := range snapshot.Files {
		if !dedicated[f.Path] {
			return f.Path
		}
	}
	if len(snapshot.Files) > 0 {
		return snapshot.Files[0].Path
	}
	return ""
}

// withholdUneditable drops the tools whose native default cannot be edited, since choosing Aiven as their default
// would fail, and says why in one line each. It never names the file, which setup will not write.
func withholdUneditable(p presenter, eligible []*setupTarget) []*setupTarget {
	var offered []*setupTarget
	for _, t := range eligible {
		if t.nativeErr == nil {
			offered = append(offered, t)
			continue
		}
		p.ui.line(
			2,
			toolLabel(
				t.out.tool,
			)+" default config cannot be edited, so Aiven is available through the launch command only.",
		)
	}
	return offered
}

// nativeDefaultFile names t's native default file for the default-provider prompt, with ~ for the home.
func nativeDefaultFile(t *setupTarget, env config.Env) string {
	return safe(shortHomePath(env.UserHome, t.nativeFile))
}
