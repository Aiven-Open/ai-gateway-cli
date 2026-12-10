// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/claude"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

// Show file changes prints every pending tool's full redacted diff once, then asks the same question again.
func TestReviewShowsFileChangesThenAsksAgain(t *testing.T) {
	for _, tools := range [][]string{{"pi"}, {"pi", "opencode"}} {
		sel := &scriptedSelector{answers: []selectAnswer{{picked: []int{1}}, {picked: []int{0}}}}
		var stderr strings.Builder
		deps := inlineDeps(sel, &stderr)
		p := newPresenter(config.Env{}, deps, false)
		var pending []pendingPreview
		for _, tool := range tools {
			files := []harness.File{{
				Path: filepath.Join(t.TempDir(), tool+".json"),
				Data: []byte(`{"models":["m1","m2","m3"],"apiKey":"SYNTHETIC_SECRET"}` + "\n"),
			}}
			pending = append(pending, pendingPreview{
				target: &setupTarget{out: &targetOutcome{tool: tool}},
				files:  files, write: files,
				names: backupNames{time.Unix(0, 0), map[string]string{}},
			})
		}
		approved, outcome := approveInteractive(deps, p, pending, nil, false)
		if len(approved) != len(tools) || outcome != reviewApproved || len(sel.asked) != 2 {
			t.Fatalf(
				"%v: approved %d, outcome %v, questions %d",
				tools,
				len(approved),
				outcome,
				len(sel.asked),
			)
		}
		want := []string{"Apply", "Show file changes", "Cancel"}
		if len(tools) > 1 {
			want[0] = "Apply all"
		}
		labels := optionLabels(sel.asked[0])
		// The question after Show file changes offers the same options again.
		again := optionLabels(sel.asked[1])
		out := stderr.String()
		if !slices.Equal(labels, want) || !slices.Equal(again, want) ||
			strings.Count(out, "+++ ") != len(tools) ||
			!strings.Contains(out, `"m3"`) ||
			strings.Contains(out, "SYNTHETIC_SECRET") ||
			!strings.Contains(out, "Values that look like credentials are shown as redacted placeholders.") {
			t.Errorf("%v: options %q then %q, stderr %q", tools, labels, again, out)
		}
	}
}

// Show file changes can be pressed any number of times; only Apply, Back or Cancel ends the question.
func TestReviewKeepsShowingFileChangesPressAfterPress(t *testing.T) {
	const presses = 12
	var answers []selectAnswer
	for range presses {
		answers = append(answers, selectAnswer{picked: []int{1}})
	}
	sel := &scriptedSelector{answers: append(answers, selectAnswer{picked: []int{0}})}
	var stderr strings.Builder
	deps := inlineDeps(sel, &stderr)
	p := newPresenter(config.Env{}, deps, false)
	files := []harness.File{{Path: filepath.Join(t.TempDir(), "pi.json"), Data: []byte("{}\n")}}
	pending := []pendingPreview{{
		target: &setupTarget{out: &targetOutcome{tool: "pi"}},
		files:  files, write: files,
		names: backupNames{time.Unix(0, 0), map[string]string{}},
	}}
	approved, outcome := approveInteractive(deps, p, pending, nil, false)
	if len(approved) != 1 || outcome != reviewApproved || len(sel.asked) != presses+1 ||
		strings.Contains(stderr.String(), "no answer") {
		t.Fatalf("approved %d, outcome %v, questions %d, stderr %q",
			len(approved), outcome, len(sel.asked), stderr.String())
	}
}

// Show file changes prints file content as written, even when it holds text that looks like a command hint.
func TestShowChangesLeavesHintTextInFilesAlone(t *testing.T) {
	const content = "aiven-ai-gateway launch claude"
	var stderr strings.Builder
	deps := inlineDeps(&scriptedSelector{}, &stderr)
	deps.Command = "avn-aig"
	p := newPresenter(config.Env{}, deps, false)
	files := []harness.File{{
		Path: filepath.Join(t.TempDir(), "settings.json"),
		Data: []byte(`{"note":"` + content + `"}` + "\n"),
	}}
	pending := []pendingPreview{{
		target: &setupTarget{out: &targetOutcome{tool: "claude"}},
		files:  files, write: files,
		names: backupNames{time.Unix(0, 0), map[string]string{}},
	}}
	if err := showChanges(p, pending, nil); err != nil {
		t.Fatal(err)
	}
	if out := stderr.String(); !strings.Contains(out, content) ||
		strings.Contains(out, "avn-aig launch") {
		t.Errorf("stderr %q", out)
	}
}

func TestReviewHidesShowFileChangesWhenNoFilesWrite(t *testing.T) {
	pending := []pendingPreview{{
		target:      &setupTarget{out: &targetOutcome{tool: "pi"}},
		prefChanged: true,
		prefAlias:   "claude-sonnet",
	}}
	_, opts, acts := reviewMenu(pending, true)
	labels := make([]string, len(opts))
	for i, o := range opts {
		labels[i] = o.label
	}
	if want := []string{"Apply", "Back", "Cancel"}; !slices.Equal(labels, want) {
		t.Fatalf("options = %q, want %q", labels, want)
	}
	for _, ans := range []string{"v", "view"} {
		if _, ok := reviewAnswer(ans, acts); ok {
			t.Errorf("reviewAnswer(%q) accepted without file writes", ans)
		}
	}

	// In a mixed batch, showChanges skips tools that only update launcher preferences.
	var stderr strings.Builder
	deps := inlineDeps(&scriptedSelector{}, &stderr)
	p := newPresenter(config.Env{}, deps, false)
	files := []harness.File{{
		Path: filepath.Join(t.TempDir(), "settings.json"),
		Data: []byte("{\"model\":\"claude-sonnet\"}\n"),
	}}
	mixed := append(pending, pendingPreview{
		target: &setupTarget{out: &targetOutcome{tool: "claude"}},
		files:  files, write: files,
		names: backupNames{time.Unix(0, 0), map[string]string{}},
	})
	if err := showChanges(p, mixed, nil); err != nil {
		t.Fatal(err)
	}
	if out := stderr.String(); strings.Contains(out, "Pi") || !strings.Contains(out, "Claude Code") {
		t.Errorf("mixed showChanges output = %q", out)
	}
}

func TestReviewSummaryMasksKeyShapedModels(t *testing.T) {
	const keyLike = "sk-ant-api03-12345678901234567890"
	dir := t.TempDir()
	dedPath := filepath.Join(dir, ".claude", "aiven.settings.json")
	natPath := filepath.Join(dir, ".claude", "settings.json")
	claudeFiles := []harness.File{
		{
			Path: dedPath,
			Data: []byte(
				`{"model":"` + keyLike + `","env":{"ANTHROPIC_CUSTOM_MODEL_OPTION":"` + keyLike + `-other"}}`,
			),
		},
		{
			Path: natPath,
			Data: []byte(`{"model":"` + keyLike + `-plain"}`),
		},
	}
	for _, tc := range []struct {
		name  string
		item  pendingPreview
		table []models.Model
		want  []string
	}{
		{
			name: "claude summary rows and placement notes",
			item: pendingPreview{
				target: &setupTarget{
					out: &targetOutcome{tool: "claude"},
					planSel: harness.ModelSelection{
						Model:  keyLike,
						Models: []string{keyLike, keyLike + "-other"},
					},
				},
				files: claudeFiles,
			},
			table: []models.Model{{Alias: keyLike}, {Alias: keyLike + "-other"}},
			want: []string{
				"Default model     <redacted>",
				"Plain claude      <redacted>",
				"Also in /model    <redacted>",
				"<redacted> takes the custom model option",
				"<redacted> takes the fable tier",
				"<redacted> takes the haiku tier",
				"they go to <redacted>.",
			},
		},
		{
			name: "claude unslotted placement note",
			item: pendingPreview{
				target: &setupTarget{
					out: &targetOutcome{tool: "claude"},
					planSel: harness.ModelSelection{
						Model:  "claude-sonnet-5-5",
						Models: []string{"claude-sonnet-5-5", keyLike + "-sonnet"},
					},
				},
				files: claudeFiles,
			},
			table: []models.Model{
				{Alias: "claude-sonnet-5-5", Owner: "Anthropic"},
				{Alias: keyLike + "-sonnet", Owner: "Anthropic"},
			},
			want: []string{claudeNoTierNote + "<redacted>"},
		},
		{
			name: "launcher model and non-claude default",
			item: pendingPreview{
				target: &setupTarget{
					out:     &targetOutcome{tool: "pi"},
					planSel: harness.ModelSelection{Model: keyLike},
				},
				prefChanged: true,
				prefAlias:   keyLike,
			},
			table: []models.Model{{Alias: keyLike}},
			want:  []string{"Default model     <redacted>", "Launcher model    <redacted>, saved in"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			u := newUI(&out, false, nil, true)
			printSummary(u, tc.item, config.Env{UserHome: dir}, tc.table)
			got := out.String()
			if strings.Contains(got, keyLike) {
				t.Errorf("summary leaked key-shaped model:\n%s", got)
			}
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("summary missing %q:\n%s", w, got)
				}
			}
		})
	}
}

// Review promises discovered Claude models only when the key grants one.
func TestReviewNamesDiscoveredClaudeModelsOnlyWhenGranted(t *testing.T) {
	t.Parallel()
	withClaude := []models.Model{{Alias: "claude-sonnet-5-5", Owner: "Anthropic"}, {Alias: "glm-5"}}
	openOnly := []models.Model{{Alias: "glm-5"}, {Alias: "kimi-k3"}}
	for _, tc := range []struct {
		name   string
		table  []models.Model
		others []string
		want   []string
	}{
		{"Claude granted", withClaude, nil, []string{"every Claude model your key grants"}},
		{"Claude granted with others", withClaude, []string{"glm-5"}, []string{"glm-5", "and every Claude model your key grants"}},
		{"no Claude with others", openOnly, []string{"kimi-k3"}, []string{"kimi-k3"}},
		{"no Claude and no others", openOnly, nil, nil},
	} {
		row, ok := claudeMenuRow(claude.Menu{Others: tc.others, Discovery: true}, true, tc.table)
		if ok != (tc.want != nil) || !slices.Equal(row.values, tc.want) {
			t.Errorf("%s: row %v (shown %v), want %v", tc.name, row.values, ok, tc.want)
		}
	}
}

func TestOpencodeUsesAivenDefaultNormalizesVariants(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		native, resolved string
		want             bool
	}{
		{"aiven/claude-sonnet", "claude-sonnet", true},
		{"aiven/claude-sonnet#high", "claude-sonnet", true},
		{"aiven/claude-opus#high", "claude-sonnet", false},
		{"anthropic/claude-sonnet", "claude-sonnet", false},
		{"", "claude-sonnet", false},
		{"aiven/", "", false},
	} {
		if got := opencodeUsesAivenDefault(tc.native, tc.resolved); got != tc.want {
			t.Errorf("opencodeUsesAivenDefault(%q, %q) = %v, want %v", tc.native, tc.resolved, got, tc.want)
		}
	}
}
