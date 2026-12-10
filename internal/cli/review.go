// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"errors"
	"fmt"
	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/claude"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/opencode"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// diffNote follows every diff Show file changes prints.
const diffNote = "Values that look like credentials are shown as redacted placeholders."

// reviewAction is one answer to the review question.
type reviewAction int

const (
	actApply reviewAction = iota
	actShowChanges
	actBack
	actCancel
	// actDecline is a typed no: one tool is declined, which exits zero; several are cancelled.
	actDecline
)

// reviewMenu is the review question for pending: its title, options and the action of each.
func reviewMenu(pending []pendingPreview, allowBack bool) (string, []option, []reviewAction) {
	title := "Apply these changes to " + toolLabel(pending[0].target.out.tool) + "?"
	apply := option{label: "Apply", detail: "write the files shown"}
	back := option{label: "Back", detail: "change default provider or model"}
	if len(pending) > 1 {
		title = "Apply configuration changes?"
		apply = option{
			label:  "Apply all",
			detail: fmt.Sprintf("write all %d tool configurations", len(pending)),
		}
		back.detail = "change default provider or models"
	}
	opts := []option{apply}
	acts := []reviewAction{actApply}
	if slices.ContainsFunc(pending, func(item pendingPreview) bool { return len(item.write) > 0 }) {
		opts = append(
			opts,
			option{label: "Show file changes", detail: "print the redacted diff, then ask again"},
		)
		acts = append(acts, actShowChanges)
	}
	if allowBack {
		opts, acts = append(opts, back), append(acts, actBack)
	}
	opts = append(opts, option{label: "Cancel", detail: "leave keys and files unchanged"})
	return title, opts, append(acts, actCancel)
}

// approveInteractive asks until the answer is Apply, Back or Cancel, printing the file changes when asked.
func approveInteractive(
	deps Deps,
	p presenter,
	pending []pendingPreview,
	table []models.Model,
	allowBack bool,
) ([]approvedWrite, reviewOutcome) {
	for {
		act, err := askReview(deps, p, pending, allowBack)
		switch {
		case errors.Is(err, errBack), err == nil && act == actBack:
			return nil, reviewBack
		case err != nil:
			return nil, stopReview(deps, pending, err)
		case act == actApply:
			return approvedFrom(pending), reviewApproved
		case act == actCancel:
			return nil, cancelReview(pending)
		case act == actDecline:
			return nil, declineReview(pending)
		}
		if err := showChanges(p, pending, table); err != nil {
			return nil, failReview(deps, pending, err)
		}
	}
}

func askReview(
	deps Deps,
	p presenter,
	pending []pendingPreview,
	allowBack bool,
) (reviewAction, error) {
	title, opts, acts := reviewMenu(pending, allowBack)
	p.ui.printf("\n")
	if p.inline != nil {
		picked, err := p.inline.Select(
			choice{title: title, options: opts, allowBack: allowBack, theme: &p.ui.th},
		)
		if err != nil {
			return 0, err
		}
		return acts[picked[0]], nil
	}
	p.ui.line(2, strings.TrimSuffix(title, "?")+":")
	for i, o := range opts {
		p.ui.line(4, fmt.Sprintf("%d) %s", i+1, o.label))
	}
	prompt := "Choose apply option (Enter for 1): "
	if len(pending) == 1 {
		prompt = fmt.Sprintf("Apply option for %s (Enter for 1): ", pending[0].target.out.tool)
	}
	for range 10 {
		answer, err := deps.Prompter.ReadLine(prompt)
		if errors.Is(err, io.EOF) || errors.Is(err, errInputEnded) {
			return 0, errInputEnded
		}
		if err != nil {
			return 0, err
		}
		if act, ok := reviewAnswer(strings.ToLower(strings.TrimSpace(answer)), acts); ok {
			return act, nil
		}
		p.ui.line(2, fmt.Sprintf("Choose a number from 1 to %d.", len(opts)))
	}
	return 0, errors.New("no answer: expected apply option number")
}

// reviewAnswer reads a plain answer: a number, or the words the numbered prompts have always taken.
func reviewAnswer(answer string, acts []reviewAction) (reviewAction, bool) {
	switch answer {
	case "", "y", "yes":
		return actApply, true
	case "v", "view":
		return actShowChanges, slices.Contains(acts, actShowChanges)
	case "n", "no":
		return actDecline, true
	case "c", "cancel":
		return actCancel, true
	case "b", "back":
		return actBack, slices.Contains(acts, actBack)
	}
	if n, err := strconv.Atoi(answer); err == nil && n >= 1 && n <= len(acts) {
		return acts[n-1], true
	}
	return 0, false
}

// showChanges prints the redacted diff of every pending tool, generated model lists collapsed, then diffNote.
func showChanges(p presenter, pending []pendingPreview, table []models.Model) error {
	for _, item := range pending {
		if len(item.write) == 0 {
			continue
		}
		_, diff, err := changes(item.files, table, item.names, true)
		if err != nil {
			return err
		}
		if len(pending) > 1 {
			p.ui.heading(toolLabel(item.target.out.tool))
		}
		p.ui.printf("\n")
		p.ui.block(diff)
	}
	p.ui.note(2, diffNote)
	return nil
}

// declineReview declines a single tool, which exits zero, and cancels several.
func declineReview(pending []pendingPreview) reviewOutcome {
	if len(pending) != 1 {
		return cancelReview(pending)
	}
	pending[0].target.out.status, pending[0].target.out.reason = statusDeclined, "no files written"
	return reviewApproved
}

// cancelReview marks every pending tool cancelled, which exits nonzero.
func cancelReview(pending []pendingPreview) reviewOutcome {
	for _, item := range pending {
		item.target.out.status, item.target.out.reason = statusCancelled, "no files written"
	}
	return reviewCancelled
}

func stopReview(deps Deps, pending []pendingPreview, err error) reviewOutcome {
	if len(pending) == 1 {
		err = fmt.Errorf("%s: %w", pending[0].target.out.tool, err)
	}
	_ = fail(deps, err.Error())
	for _, item := range pending {
		item.target.out.status, item.target.out.reason = statusCancelled, "no files written"
	}
	return reviewCancelled
}

func failReview(deps Deps, pending []pendingPreview, err error) reviewOutcome {
	for _, item := range pending {
		item.target.out.status, item.target.out.reason = statusFailed, err.Error()
		_ = fail(deps, item.target.out.tool+": "+err.Error())
	}
	return reviewApproved
}

func approvedFrom(pending []pendingPreview) []approvedWrite {
	approved := make([]approvedWrite, 0, len(pending))
	for _, item := range pending {
		approved = append(approved, approvedWrite{
			target:      item.target,
			write:       item.write,
			names:       item.names,
			prefAlias:   item.prefAlias,
			prefChanged: item.prefChanged,
		})
	}
	return approved
}

const (
	summaryLabelWidth = len("Default provider")
	backupNote        = "previous version kept as a backup beside it"
)

// summaryRow is one label of the review table and its values, the first beside the label, the rest below it.
type summaryRow struct {
	label  string
	values []string
	paths  bool
}

// printSummary shows what setup will configure for item, read from the plan it will write.
func printSummary(u ui, item pendingPreview, env config.Env, table []models.Model) {
	u.heading(toolLabel(item.target.out.tool))
	for _, row := range summaryRows(item, env, table) {
		label := row.label
		for _, v := range row.values {
			if row.paths {
				v = u.th.dim(v)
			}
			u.printf("  %s  %s\n", pad(label, summaryLabelWidth), v)
			label = ""
		}
	}
	if item.target.out.tool != "claude" {
		return
	}
	notes, warning := claudeSlotNotes(table, item.target.planSel)
	for _, n := range append(notes, warning) {
		if n != "" {
			u.line(2, n)
		}
	}
}

func summaryRows(item pendingPreview, env config.Env, table []models.Model) []summaryRow {
	t := item.target
	model := resolvedToolModel(t.out.tool, env, table, t.plan, t.planSel)
	rows := []summaryRow{{label: "Default model", values: []string{shownModel(model)}}}
	switch t.out.tool {
	case "claude":
		rows = claudeRows(item, env, table, model)
	case "opencode":
		native := ""
		if len(t.plan.Files) > 0 {
			native = opencode.NativeModel(t.plan.Files[0].Data)
		}
		if native != "aiven/"+model {
			rows = []summaryRow{{label: "Run/mini model", values: []string{shownModel(model)}}}
			if native != "" {
				rows = append(
					rows,
					summaryRow{label: "Plain opencode", values: []string{shownModel(native)}},
				)
			}
		}
	}
	provider := "not changed"
	if t.out.asDefault {
		provider = "Aiven"
	}
	rows = append(rows, summaryRow{label: "Default provider", values: []string{provider}})
	if len(item.write) > 0 {
		rows = append(rows, fileRow(item, env))
	}
	if item.prefChanged {
		// No diff shows this file, so it is not listed among the files Show file changes prints.
		prefs := safe(shortHomePath(env.UserHome, config.ModelPrefsPath(env.UserHome)))
		rows = append(
			rows,
			summaryRow{
				label:  "Launcher model",
				values: []string{shownModel(item.prefAlias) + ", saved in " + prefs},
			},
		)
	}
	return rows
}

// fileRow names each file setup writes and, under each one it replaces, that a backup is kept.
func fileRow(item pendingPreview, env config.Env) summaryRow {
	var values []string
	for _, f := range item.write {
		values = append(values, safe(shortHomePath(env.UserHome, f.Path)))
		if f.Existed && f.Backup {
			values = append(values, backupNote)
		}
	}
	label := "File"
	if len(item.write) > 1 {
		label = "Files"
	}
	return summaryRow{label: label, values: values, paths: true}
}

// claudeRows are the review rows for Claude Code up to the provider: the default the settings file holds, the project
// pin beside it when one overrides it here, and the models the file adds to /model. effective is the model Claude Code
// would run in this directory, used only when the file names no default.
func claudeRows(
	item pendingPreview,
	env config.Env,
	table []models.Model,
	effective string,
) []summaryRow {
	menu, ok := claudeFileMenu(item.files, filepath.Base(claude.SettingsFile))
	written := menu.Default
	if !ok || written == "" {
		written = effective
	}
	rows := []summaryRow{{label: "Default model", values: []string{shownModel(written)}}}
	// Keep current can leave the user's own settings file on a model of its own, which plain claude then runs.
	if native, ok := claudeFileMenu(
		item.files,
		"settings.json",
	); ok && native.Default != "" &&
		native.Default != written {
		rows = append(
			rows,
			summaryRow{label: "Plain claude", values: []string{shownModel(native.Default)}},
		)
	}
	if row, ok := projectPinRow(item, env, table, written); ok {
		rows = append(rows, row)
	}
	if row, ok := claudeMenuRow(menu, ok, table); ok {
		rows = append(rows, row)
	}
	return rows
}

// claudeFileMenu reads the menu from the settings file called name among files.
func claudeFileMenu(files []harness.File, name string) (claude.Menu, bool) {
	i := slices.IndexFunc(files, func(f harness.File) bool { return filepath.Base(f.Path) == name })
	if i < 0 {
		return claude.Menu{}, false
	}
	menu, err := claude.ReadMenu(files[i].Data)
	return menu, err == nil
}

// projectPinRow names a model that a settings file under the working directory pins over the written default.
func projectPinRow(
	item pendingPreview,
	env config.Env,
	table []models.Model,
	written string,
) (summaryRow, bool) {
	planned := make(map[string][]byte, len(item.target.plan.Files))
	for _, f := range item.target.plan.Files {
		planned[f.Path] = f.Data
	}
	path, alias, _, err := claude.Effective(table, env.UserHome, env.WorkDir, planned)
	if err != nil || alias == "" || alias == written || env.WorkDir == "" {
		return summaryRow{}, false
	}
	rel, err := filepath.Rel(env.WorkDir, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return summaryRow{}, false
	}
	return summaryRow{
		label:  "In this project",
		values: []string{shownModel(alias) + " from " + safe(filepath.ToSlash(rel))},
	}, true
}

// claudeMenuRow lists the other models the dedicated settings file puts in /model. Discovery adds
// nothing to name when table grants no Claude model.
func claudeMenuRow(menu claude.Menu, ok bool, table []models.Model) (summaryRow, bool) {
	if !ok {
		return summaryRow{}, false
	}
	var values []string
	if len(menu.Others) > 0 {
		values = append(values, shownModel(strings.Join(menu.Others, ", ")))
	}
	discovery := menu.Discovery && grantsClaude(table)
	switch {
	case discovery && len(values) > 0:
		values = append(values, "and every Claude model your key grants")
	case discovery:
		values = append(values, "every Claude model your key grants")
	}
	return summaryRow{label: "Also in /model", values: values}, len(values) > 0
}
