// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package models_test

import (
	"slices"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

// Mutants: drop FirstAlias(own) from main; use ms instead of own for sonnet; drop the knownPublisher case.
func TestAnthropicPresetUsesOwnership(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ms   []models.Model
		main string
		ok   bool
	}{
		{"uncurated anthropic model", []models.Model{
			{Alias: "claude-fable-5-2", Owner: "anthropic"}, {Alias: "gpt-5.4", Owner: "OpenAI"},
		}, "claude-fable-5-2", true},
		{"private familiar name", []models.Model{{Alias: "claude-sonnet-5-5", Owner: "Aiven"}}, "", false},
		{"unreviewed owner", []models.Model{{Alias: "claude-sonnet-5-5", Owner: "x"}}, "claude-sonnet-5-5", true},
		{"no owner", []models.Model{{Alias: "claude-opus-4-8"}}, "claude-opus-4-8", true},
	} {
		p, ok := models.FindPreset(tc.ms, models.PresetAnthropic)
		if ok != tc.ok || p.Main != tc.main {
			t.Errorf("%s: FindPreset = %q, %v; want %q, %v", tc.name, p.Main, ok, tc.main, tc.ok)
		}
	}
}

func TestPresetsFilterAndResolveByGrantedCatalogue(t *testing.T) {
	t.Parallel()

	t.Run("full catalogue offers all four presets in order", func(t *testing.T) {
		t.Parallel()
		catalogue := []models.Model{
			{Alias: models.Router},
			{Alias: "claude-haiku-5.5"},
			{Alias: "claude-opus-5-5"},
			{Alias: "claude-sonnet-5-5"},
			{Alias: "deepseek-v3.2"},
			{Alias: "deepseek-v4.1-flash"},
			{Alias: "gemini-3.8-flash"},
			{Alias: "gemini-4-argon"},
			{Alias: "glm-4.7-flash"},
			{Alias: "glm-5"},
			{Alias: "gpt-5.4"},
			{Alias: "gpt-6.1-sol"},
			{Alias: "gpt-oss-120b"},
		}
		presets := models.Presets(catalogue)
		var ids []models.PresetID
		for _, p := range presets {
			ids = append(ids, p.ID)
		}
		wantIDs := []models.PresetID{
			models.PresetAnthropic,
			models.PresetOpenAI,
			models.PresetGemini,
			models.PresetOpenWeight,
		}
		if !slices.Equal(ids, wantIDs) {
			t.Fatalf("preset ids = %v, want %v", ids, wantIDs)
		}

		anth := presets[0]
		if anth.Main != "claude-sonnet-5-5" || anth.Opus != "claude-opus-5-5" ||
			anth.Sonnet != "claude-sonnet-5-5" || anth.Haiku != "claude-haiku-5.5" ||
			anth.Fable != "claude-opus-5-5" {
			t.Errorf("Anthropic preset = %+v", anth)
		}

		oai := presets[1]
		if oai.Main != "gpt-6.1-sol" || oai.Opus != "gpt-6.1-sol" || oai.Haiku != "gpt-6.1-sol" {
			t.Errorf("OpenAI preset = %+v", oai)
		}

		gem := presets[2]
		if gem.Main != "gemini-4-argon" || gem.Opus != "gemini-4-argon" ||
			gem.Sonnet != "gemini-4-argon" || gem.Haiku != "gemini-3.8-flash" {
			t.Errorf("Gemini preset = %+v", gem)
		}

		ow := presets[3]
		if ow.Main != "deepseek-v4.1-flash" || ow.Opus != "deepseek-v4.1-flash" ||
			ow.Sonnet != "deepseek-v4.1-flash" || ow.Haiku != "deepseek-v4.1-flash" ||
			ow.Fable != "deepseek-v4.1-flash" {
			t.Errorf("Open-weight preset = %+v", ow)
		}
	})

	t.Run("Gemini-only key resolves Gemini preset and SonnetOrFirst", func(t *testing.T) {
		t.Parallel()
		gemOnly := []models.Model{
			{Alias: "gemini-3.5-flash-lite"},
			{Alias: "gemini-3.8-flash"},
			{Alias: "gemini-4-argon"},
		}
		presets := models.Presets(gemOnly)
		if len(presets) != 1 || presets[0].ID != models.PresetGemini ||
			presets[0].Main != "gemini-4-argon" || presets[0].Haiku != "gemini-3.8-flash" {
			t.Fatalf("Gemini-only presets = %+v", presets)
		}
		if got := models.SonnetOrFirst(gemOnly); got != "gemini-4-argon" {
			t.Errorf("SonnetOrFirst(Gemini-only) = %q, want gemini-4-argon", got)
		}
	})

	t.Run("open-weight-only LA key prefers latest DeepSeek over GLM", func(t *testing.T) {
		t.Parallel()
		la := []models.Model{
			{Alias: "deepseek-v3.2"},
			{Alias: "devstral-2-123b"},
			{Alias: "glm-4.7-flash"},
			{Alias: "glm-5"},
			{Alias: "gpt-oss-120b"},
			{Alias: "qwen3-coder-480b"},
		}
		presets := models.Presets(la)
		if len(presets) != 1 || presets[0].ID != models.PresetOpenWeight {
			t.Fatalf("presets = %+v, want only Open-weight", presets)
		}
		if presets[0].Main != "deepseek-v3.2" || presets[0].Haiku != "glm-4.7-flash" {
			t.Errorf("Open-weight preset = %+v", presets[0])
		}
		if got := models.SonnetOrFirst(la); got != "deepseek-v3.2" {
			t.Errorf("SonnetOrFirst(LA) = %q, want deepseek-v3.2", got)
		}
		if got := models.CodexOrFirst(la); got != "deepseek-v3.2" {
			t.Errorf("CodexOrFirst(LA) = %q, want deepseek-v3.2", got)
		}
	})

	t.Run("OpenAI preset excludes gpt-oss and falls back to sorted gpt-*", func(t *testing.T) {
		t.Parallel()
		if presets := models.Presets(
			[]models.Model{{Alias: "gpt-oss-120b"}},
		); len(presets) != 1 ||
			presets[0].ID != models.PresetOpenWeight {
			t.Fatalf("gpt-oss-120b alone gave presets %+v, want only Open-weight", presets)
		}
		p, ok := models.FindPreset(
			[]models.Model{{Alias: "gpt-oss-120b"}, {Alias: "gpt-5.4"}},
			models.PresetOpenAI,
		)
		if !ok || p.Main != "gpt-5.4" {
			t.Fatalf("FindPreset(OpenAI) = %+v, %v; want gpt-5.4", p, ok)
		}
		p, ok = models.FindPreset(
			[]models.Model{{Alias: "gpt-oss-120b"}, {Alias: "gpt-custom-mini"}},
			models.PresetOpenAI,
		)
		if !ok || p.Main != "gpt-custom-mini" {
			t.Fatalf("FindPreset(OpenAI fallback) = %+v, %v; want gpt-custom-mini", p, ok)
		}
	})

	t.Run("Anthropic preset falls back within tier when sonnet absent", func(t *testing.T) {
		t.Parallel()
		p, ok := models.FindPreset([]models.Model{{Alias: "claude-opus-4-7"}}, models.PresetAnthropic)
		if !ok || p.Main != "claude-opus-4-7" || p.Sonnet != "claude-opus-4-7" ||
			p.Haiku != "claude-opus-4-7" {
			t.Fatalf("Anthropic opus-only = %+v, %v", p, ok)
		}
	})

	t.Run("Anthropic preset prefers curated fable order over opus", func(t *testing.T) {
		t.Parallel()
		p, ok := models.FindPreset([]models.Model{
			{Alias: "claude-opus-5-5"},
			{Alias: "claude-sonnet-5-5"},
			{Alias: "claude-fable-5-2"},
		}, models.PresetAnthropic)
		if !ok || p.Main != "claude-sonnet-5-5" || p.Opus != "claude-opus-5-5" ||
			p.Fable != "claude-fable-5-2" {
			t.Fatalf("Anthropic with fable-5-2 = %+v, %v", p, ok)
		}
	})

	t.Run(
		"Open-weight preset falls back Haiku slot to Main when no fast model granted",
		func(t *testing.T) {
			t.Parallel()
			p, ok := models.FindPreset(
				[]models.Model{{Alias: "qwen3-coder-480b"}, {Alias: "deepseek-v3.2"}},
				models.PresetOpenWeight,
			)
			if !ok || p.Main != "deepseek-v3.2" || p.Haiku != "deepseek-v3.2" {
				t.Fatalf("Open-weight = %+v, %v", p, ok)
			}
		},
	)

	t.Run(
		"fast-only open-weight catalogue omits Open-weight preset without primary model",
		func(t *testing.T) {
			t.Parallel()
			if presets := models.Presets([]models.Model{{Alias: "glm-4.7-flash"}}); len(presets) != 0 {
				t.Fatalf("presets = %+v, want none without a primary model", presets)
			}
			if got := models.OpenWeightOrFirst(
				[]models.Model{{Alias: "a-other"}, {Alias: "glm-4.7-flash"}},
			); got != "glm-4.7-flash" {
				t.Errorf("OpenWeightOrFirst = %q, want glm-4.7-flash", got)
			}
		},
	)
}

func TestGeminiPresetPrefersNeonThenCarbonThenArgon(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		table       []models.Model
		main, haiku string
	}{
		{
			name: "all three and Hydrogen",
			table: []models.Model{
				{Alias: "gemini-4-argon"}, {Alias: "gemini-4-carbon"},
				{Alias: "gemini-4-hydrogen"}, {Alias: "gemini-4-neon"},
			},
			main: "gemini-4-neon", haiku: "gemini-4-hydrogen",
		},
		{
			name:  "Carbon and Argon",
			table: []models.Model{{Alias: "gemini-4-argon"}, {Alias: "gemini-4-carbon"}},
			main:  "gemini-4-carbon", haiku: "gemini-4-carbon",
		},
		{
			name:  "Argon alone",
			table: []models.Model{{Alias: "gemini-4-argon"}},
			main:  "gemini-4-argon", haiku: "gemini-4-argon",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, ok := models.FindPreset(tc.table, models.PresetGemini)
			if !ok || p.Main != tc.main || p.Haiku != tc.haiku {
				t.Errorf("Gemini preset = %+v, %v; want main %s, haiku %s", p, ok, tc.main, tc.haiku)
			}
		})
	}
}

func TestAnthropicTiersTakesFirstGrantedAnthropicModelOfEachTier(t *testing.T) {
	t.Parallel()
	anthropic := models.Preset{ID: models.PresetAnthropic, Name: "Anthropic"}
	for name, tc := range map[string]struct {
		table []models.Model
		want  models.Preset
	}{
		"tier without its own model stays empty": {
			[]models.Model{{Alias: "claude-sonnet-5-5"}, {Alias: "glm-5"}},
			models.Preset{Sonnet: "claude-sonnet-5-5"},
		},
		"date-tagged fable does not outrank reviewed one": {
			[]models.Model{
				{Alias: "claude-fable-20260101"}, {Alias: "claude-fable-5-1", Owner: "anthropic"},
				{Alias: "claude-fable-5-2"},
			},
			models.Preset{Fable: "claude-fable-5-2"},
		},
		"another vendor's claude alias fills no tier": {
			[]models.Model{{Alias: "claude-opus-5-5", Owner: "Aiven"}}, models.Preset{},
		},
		"alias matches in any case and keeps its spelling": {
			[]models.Model{{Alias: "Claude-Opus-5-5"}},
			models.Preset{Opus: "Claude-Opus-5-5", Fable: "Claude-Opus-5-5"},
		},
	} {
		tc.want.ID, tc.want.Name = anthropic.ID, anthropic.Name
		if got := models.AnthropicTiers(tc.table); got != tc.want {
			t.Errorf("%s: tiers = %+v, want %+v", name, got, tc.want)
		}
	}
}

func modelList(aliases ...string) []models.Model {
	out := make([]models.Model, len(aliases))
	for i, a := range aliases {
		out[i] = models.Model{Alias: a}
	}
	return out
}

func TestOpenAIPresetAndCodexOrder(t *testing.T) {
	t.Parallel()
	order := []string{
		"gpt-6.2-sol", "gpt-6.1-sol", "gpt-6-sol",
		"gpt-6.2-astra", "gpt-6.1-terra", "gpt-5.4", "gpt-5.5",
	}
	for i, want := range order {
		rev := slices.Clone(order[i:])
		slices.Reverse(rev)
		ms := modelList(rev...)
		p, ok := models.FindPreset(ms, models.PresetOpenAI)
		if !ok || p.Main != want || p.Opus != want || p.Sonnet != want ||
			p.Haiku != want || p.Fable != want {
			t.Errorf("%v: OpenAI preset = %+v, %v; want %q", rev, p, ok, want)
		}
		if got := models.CodexOrFirst(ms); got != want {
			t.Errorf("%v: CodexOrFirst = %q, want %q", rev, got, want)
		}
		if got := models.SonnetOrFirst(ms); got != want {
			t.Errorf("%v: SonnetOrFirst = %q, want %q", rev, got, want)
		}
		withClaude := append(modelList("claude-sonnet-5-5"), ms...)
		if got := models.CodexOrFirst(withClaude); got != want {
			t.Errorf("%v + claude: CodexOrFirst = %q, want %q", rev, got, want)
		}
	}
	nonCurated := modelList("gpt-6-terra", "gpt-6-luna", "gpt-oss-120b")
	if got := models.CodexOrFirst(nonCurated); got != "gpt-6-luna" {
		t.Errorf("CodexOrFirst(non-curated) = %q, want gpt-6-luna", got)
	}
	for _, tc := range []struct {
		aliases []string
		want    string
	}{
		{[]string{"claude-sonnet-5-5", "gpt-oss-120b"}, "claude-sonnet-5-5"},
		{[]string{"deepseek-v4.1-flash-1017", "gpt-oss-120b"}, "deepseek-v4.1-flash-1017"},
	} {
		ms := modelList(tc.aliases...)
		if _, ok := models.FindPreset(ms, models.PresetOpenAI); ok {
			t.Errorf("%v: FindPreset(OpenAI) unexpectedly matched gpt-oss", tc.aliases)
		}
		if got := models.CodexOrFirst(ms); got != tc.want {
			t.Errorf("%v: CodexOrFirst = %q, want %q", tc.aliases, got, tc.want)
		}
	}
}

func TestOpenWeightPresetPrefersDatedDeepSeekFlash(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		aliases         []string
		wantMain, haiku string
	}{
		{[]string{"deepseek-v3.2", "deepseek-v4.1-flash", "deepseek-v4.1-flash-1017", "glm-4.7-flash", "glm-5.3"}, "deepseek-v4.1-flash-1017", "deepseek-v4.1-flash-1017"},
		{[]string{"deepseek-v3.2", "deepseek-v4.1-flash-1017", "glm-5"}, "deepseek-v4.1-flash-1017", "deepseek-v4.1-flash-1017"},
		{[]string{"deepseek-v3.2", "deepseek-v4.1-flash", "glm-4.7-flash"}, "deepseek-v4.1-flash", "deepseek-v4.1-flash"},
		{[]string{"deepseek-v4.1", "deepseek-v4.1-flash", "deepseek-v4.1-flash-1017", "glm-4.7-flash"}, "deepseek-v4.1", "deepseek-v4.1-flash-1017"},
	} {
		ms := modelList(tc.aliases...)
		p, ok := models.FindPreset(ms, models.PresetOpenWeight)
		if !ok || p.Main != tc.wantMain || p.Haiku != tc.haiku {
			t.Errorf("%v: preset = %+v, %v; want %q/%q", tc.aliases, p, ok, tc.wantMain, tc.haiku)
		}
		if got := models.OpenWeightOrFirst(ms); got != tc.wantMain {
			t.Errorf("%v: OpenWeightOrFirst = %q, want %q", tc.aliases, got, tc.wantMain)
		}
		if got := models.SonnetOrFirst(ms); got != tc.wantMain {
			t.Errorf("%v: SonnetOrFirst = %q, want %q", tc.aliases, got, tc.wantMain)
		}
	}
}

func TestOpenWeightCatalogsPresetAndFallbackSelection(t *testing.T) {
	t.Parallel()

	fullOpenWeight := []string{
		"clef",
		"qwen3-embedding-8b",
		"qwen3-reranker-8b",
		"deepseek-v4.1-flash-1017",
		"glm-5.4",
		"glm-5.3",
		"glm-5.3-flash",
		"hy4-flash",
		"inkling-2-mini",
		"inkling-2-small",
		"kimi-k3",
		"kimi-k3.1-pro",
		"minimax-m3",
		"minimax-m3.1-flash",
		"muse-spark-open",
		"nemotron-lightning-3.5-30b-a3b",
		"qwen3.8-max",
		"qwen4-max",
		"ultramarine-1-flash",
	}

	cases := []struct {
		name       string
		aliases    []string
		wantPreset bool
		wantMain   string
		wantHaiku  string
		wantFirst  string
	}{
		{
			name:       "full open-weight catalog with non-chat models",
			aliases:    fullOpenWeight,
			wantPreset: true,
			wantMain:   "deepseek-v4.1-flash-1017",
			wantHaiku:  "deepseek-v4.1-flash-1017",
			wantFirst:  "deepseek-v4.1-flash-1017",
		},
		{
			name: "open-weight subset without DeepSeek picks Kimi K3.1 Pro and GLM 5.3 Flash",
			aliases: []string{
				"qwen3-embedding-8b",
				"qwen3-reranker-8b",
				"glm-5.3",
				"glm-5.3-flash",
				"hy4-flash",
				"inkling-2-mini",
				"inkling-2-small",
				"kimi-k3",
				"kimi-k3.1-pro",
				"minimax-m3",
				"minimax-m3.1-flash",
				"muse-spark-open",
				"nemotron-lightning-3.5-30b-a3b",
				"qwen3.8-max",
				"qwen4-max",
				"ultramarine-1-flash",
			},
			wantPreset: true,
			wantMain:   "kimi-k3.1-pro",
			wantHaiku:  "glm-5.3-flash",
			wantFirst:  "kimi-k3.1-pro",
		},
		{
			name:       "flagship subset without DeepSeek prefers GLM 5.4 over Kimi K3.1 Pro and GLM 5.3",
			aliases:    []string{"glm-5.3", "kimi-k3.1-pro", "glm-5.4"},
			wantPreset: true,
			wantMain:   "glm-5.4",
			wantHaiku:  "glm-5.4",
			wantFirst:  "glm-5.4",
		},
		{
			name: "Qwen4 Max beats Qwen3.8 Max and Ultramarine is excluded from fast tier",
			aliases: []string{
				"qwen3-embedding-8b",
				"qwen3-reranker-8b",
				"qwen3.8-max",
				"qwen4-max",
				"ultramarine-1-flash",
			},
			wantPreset: true,
			wantMain:   "qwen4-max",
			wantHaiku:  "qwen4-max",
			wantFirst:  "qwen4-max",
		},
		{
			name:       "MiniMax M3.1 Flash outranks Inkling 2 Mini and Ultramarine",
			aliases:    []string{"qwen4-max", "ultramarine-1-flash", "minimax-m3.1-flash", "inkling-2-mini"},
			wantPreset: true,
			wantMain:   "qwen4-max",
			wantHaiku:  "minimax-m3.1-flash",
			wantFirst:  "qwen4-max",
		},
		{
			name:       "Inkling 2 Mini wins fast tier when no higher-ranked fast model is present",
			aliases:    []string{"qwen4-max", "glm-4.7-flash", "hy4-flash", "inkling-2-mini"},
			wantPreset: true,
			wantMain:   "qwen4-max",
			wantHaiku:  "inkling-2-mini",
			wantFirst:  "qwen4-max",
		},
		{
			name:       "HY4 Flash outranks GLM 4.7 Flash for fast tier",
			aliases:    []string{"qwen4-max", "glm-4.7-flash", "hy4-flash"},
			wantPreset: true,
			wantMain:   "qwen4-max",
			wantHaiku:  "hy4-flash",
			wantFirst:  "qwen4-max",
		},
		{
			name: "Nemotron Lightning 3.5 outranks Nemotron Nano 3 and Ultramarine",
			aliases: []string{
				"muse-spark-open",
				"ultramarine-1-flash",
				"nemotron-nano-3-30b",
				"nemotron-lightning-3.5-30b-a3b",
			},
			wantPreset: true,
			wantMain:   "muse-spark-open",
			wantHaiku:  "nemotron-lightning-3.5-30b-a3b",
			wantFirst:  "muse-spark-open",
		},
		{
			name:       "MiniMax M3 outranks MiniMax M2.5 and Inkling 2 Small",
			aliases:    []string{"inkling-2-small", "minimax-m2.5", "minimax-m3"},
			wantPreset: true,
			wantMain:   "minimax-m3",
			wantHaiku:  "minimax-m3",
			wantFirst:  "minimax-m3",
		},
		{
			name: "fast-only open-weight subset skips preset and falls back to GLM 5.3 Flash",
			aliases: []string{
				"qwen3-embedding-8b",
				"hy4-flash",
				"glm-5.3-flash",
				"minimax-m3.1-flash",
				"inkling-2-mini",
				"ultramarine-1-flash",
			},
			wantPreset: false,
			wantFirst:  "glm-5.3-flash",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ms := modelList(tc.aliases...)
			presets := models.Presets(ms)
			p, ok := models.FindPreset(ms, models.PresetOpenWeight)
			if ok != tc.wantPreset {
				t.Fatalf("FindPreset(OpenWeight) ok = %v, want %v (presets=%+v)", ok, tc.wantPreset, presets)
			}
			if tc.wantPreset {
				if len(presets) != 1 || presets[0].ID != models.PresetOpenWeight {
					t.Fatalf("Presets = %+v, want only PresetOpenWeight", presets)
				}
				if p.Main != tc.wantMain || p.Haiku != tc.wantHaiku {
					t.Errorf("OpenWeight = %+v, want main=%q haiku=%q", p, tc.wantMain, tc.wantHaiku)
				}
			}
			if got := models.OpenWeightOrFirst(ms); got != tc.wantFirst {
				t.Errorf("OpenWeightOrFirst = %q, want %q", got, tc.wantFirst)
			}
		})
	}

	// Verify SonnetOrFirst and CodexOrFirst delegate to OpenWeightOrFirst on pure open-weight catalogs
	// while still preferring Anthropic/OpenAI when granted.
	pureOpen := modelList("qwen4-max", "glm-5.3-flash")
	if got := models.SonnetOrFirst(pureOpen); got != "qwen4-max" {
		t.Errorf("SonnetOrFirst(pure open) = %q, want qwen4-max", got)
	}
	if got := models.CodexOrFirst(pureOpen); got != "qwen4-max" {
		t.Errorf("CodexOrFirst(pure open) = %q, want qwen4-max", got)
	}
	mixed := modelList("qwen4-max", "claude-sonnet-5-5", "gpt-6.2-sol")
	if got := models.SonnetOrFirst(mixed); got != "claude-sonnet-5-5" {
		t.Errorf("SonnetOrFirst(mixed) = %q, want claude-sonnet-5-5", got)
	}
	if got := models.CodexOrFirst(mixed); got != "gpt-6.2-sol" {
		t.Errorf("CodexOrFirst(mixed) = %q, want gpt-6.2-sol", got)
	}
}
