// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package models_test

import (
	"math"
	"slices"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

func TestModelPriced(t *testing.T) {
	t.Parallel()

	zero, positive := new(0.0), new(0.1)
	for _, tt := range []struct {
		name string
		m    models.Model
		want bool
	}{
		{
			name: "negative input with positive cache rate",
			m:    models.Model{InUSD1M: new(-1.0), OutUSD1M: zero, CacheReadUSD1M: positive},
		},
		{
			name: "NaN output with positive input",
			m:    models.Model{InUSD1M: positive, OutUSD1M: new(math.NaN())},
		},
		{
			name: "positive infinity cache read",
			m:    models.Model{InUSD1M: zero, OutUSD1M: zero, CacheReadUSD1M: new(math.Inf(1))},
		},
		{
			name: "negative infinity cache write with positive cache read",
			m: models.Model{
				InUSD1M: zero, OutUSD1M: zero, CacheReadUSD1M: positive, CacheWriteUSD1M: new(math.Inf(-1)),
			},
		},
		{
			name: "zero base rates with positive cache read",
			m:    models.Model{InUSD1M: zero, OutUSD1M: zero, CacheReadUSD1M: positive},
			want: true,
		},
		{
			name: "all zero rates",
			m:    models.Model{InUSD1M: zero, OutUSD1M: zero, CacheReadUSD1M: zero, CacheWriteUSD1M: zero},
		},
		{
			name: "missing base rate with positive sibling",
			m:    models.Model{OutUSD1M: positive},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.m.Priced(); got != tt.want {
				t.Errorf("Priced() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestModelIsNonChat(t *testing.T) {
	t.Parallel()

	tests := []struct {
		alias string
		want  bool
	}{
		{alias: "qwen3-embedding-8b", want: true},
		{alias: "qwen3-reranker-8b", want: true},
		{alias: "Qwen3-Embedding-8B", want: true},
		{alias: "qwen3_embedding_8b", want: true},
		{alias: "qwen3.reranker.8b", want: true},
		{alias: "accounts/fireworks/models/qwen3-embedding-8b", want: true},
		{alias: "text-embedding-3-large", want: true},
		{alias: "text-embedding-ada-002", want: true},
		{alias: "gemini-embedding-001", want: true},
		{alias: "cohere-embed-v4", want: true},
		{alias: "cohere-rerank-v3.5", want: true},
		{alias: "bge-reranker-v2-m3", want: true},
		{alias: "jina-embeddings-v3", want: true},
		{alias: "nomic-embed-text-v1.5", want: true},
		{alias: "clef", want: true},
		{alias: "clef-flash", want: true},
		{alias: "Clef-Flash", want: true},
		{alias: "glm-5.4", want: false},
		{alias: "glm-5-4", want: false},
		{alias: "kimi-k3.1-pro", want: false},
		{alias: "kimi-k3-1-pro", want: false},
		{alias: "deepseek-v4.1-flash-1017", want: false},
		{alias: "deepseek-4-1-flash-1017", want: false},
		{alias: "qwen4-max", want: false},
		{alias: "muse-spark-open", want: false},
		{alias: "minimax-m3", want: false},
		{alias: "hy4-flash", want: false},
		{alias: "nemotron-lightning-3.5-30b-a3b", want: false},
		{alias: "ultramarine-1-flash", want: false},
		{alias: "claude-sonnet-5-5", want: false},
		{alias: "gpt-6.2-sol", want: false},
		{alias: "gemini-4-neon", want: false},
		{alias: models.Router, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.alias, func(t *testing.T) {
			t.Parallel()
			if got := (models.Model{Alias: tc.alias}).IsNonChat(); got != tc.want {
				t.Errorf("Model{%q}.IsNonChat() = %v, want %v", tc.alias, got, tc.want)
			}
		})
	}
}

func TestModelTypeOverridesAliasInference(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		model models.Model
		want  bool
	}{
		{"embedding", models.Model{Alias: "a-vectorizer", Type: new("embedding")}, true},
		{"rerank over a curated alias", models.Model{Alias: "gpt-6.2-sol", Type: new("rerank")}, true},
		{"decision", models.Model{Alias: "clef-router", Type: new("decision")}, true},
		{"chat", models.Model{Alias: "z-custom-chat", Type: new("chat")}, false},
		{"chat in any case", models.Model{Alias: "z-custom-chat", Type: new(" CHAT ")}, false},
		{"chat over an embed alias", models.Model{Alias: "x-embed", Type: new("chat")}, false},
		{"omitted, embedding alias", models.Model{Alias: "qwen3-embedding-8b"}, true},
		{"omitted, chat alias", models.Model{Alias: "a-vectorizer"}, false},
		{
			"listed empty, chat alias falls back",
			models.Model{Alias: "z-custom-chat", Type: new("")},
			false,
		},
		{
			"listed blank, chat alias falls back",
			models.Model{Alias: "z-custom-chat", Type: new("  ")},
			false,
		},
		{
			"listed empty, embedding alias falls back",
			models.Model{Alias: "qwen3-embedding-8b", Type: new("")},
			true,
		},
		{"listed unknown", models.Model{Alias: "z-custom-chat", Type: new("vision")}, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.model.IsNonChat(); got != tc.want {
				t.Errorf("%+v.IsNonChat() = %v, want %v", tc.model, got, tc.want)
			}
		})
	}
}

// FindChat resolves saved, picked and configured aliases: a granted non-chat model is not found.
func TestFindChatRejectsGrantedNonChatModels(t *testing.T) {
	t.Parallel()

	table := []models.Model{
		{Alias: "a-vectorizer", Type: new("embedding")},
		{Alias: "b-sorter", Type: new("rerank")},
		{Alias: "c-rules", Type: new("decision")},
		{Alias: "d-blank", Type: new("")},
		{Alias: "e-blank-embedding", Type: new("")},
		{Alias: "qwen3-embedding-8b"},
		{Alias: "z-custom-chat", Type: new("chat")},
		{Alias: "y-legacy"},
	}
	for _, tc := range []struct {
		alias string
		want  bool
	}{
		{"a-vectorizer", false},
		{"b-sorter", false},
		{"c-rules", false},
		{"d-blank", true},
		{"e-blank-embedding", false},
		{"qwen3-embedding-8b", false},
		{"not-granted", false},
		{"z-custom-chat", true},
		{"y-legacy", true},
	} {
		if m, ok := models.FindChat(table, tc.alias); ok != tc.want || (ok && m.Alias != tc.alias) {
			t.Errorf("FindChat(%q) = %+v, %v; want found = %v", tc.alias, m, ok, tc.want)
		}
		if _, ok := models.Find(table, tc.alias); ok != (tc.alias != "not-granted") {
			t.Errorf("Find(%q) found = %v; Find must still see every granted model", tc.alias, ok)
		}
	}
}

// A curated alias the catalogue types as non-chat is never chosen as a default or preset main.
func TestDefaultsSkipModelsTypedNonChat(t *testing.T) {
	t.Parallel()

	table := []models.Model{
		{Alias: "a-vectorizer", Type: new("embedding")},
		{Alias: "claude-sonnet-5-5", Type: new("embedding")},
		{Alias: "gpt-6.2-sol", Type: new("rerank")},
		{Alias: "deepseek-v4.1", Type: new("decision")},
		{Alias: "z-custom-chat", Type: new("chat")},
	}
	for name, got := range map[string]string{
		"FirstAlias":        models.FirstAlias(table),
		"SonnetOrFirst":     models.SonnetOrFirst(table),
		"CodexOrFirst":      models.CodexOrFirst(table),
		"OpenWeightOrFirst": models.OpenWeightOrFirst(table),
		"DefaultAlias":      models.DefaultAlias(table, "claude-"),
	} {
		if got != "z-custom-chat" {
			t.Errorf("%s = %q, want z-custom-chat", name, got)
		}
	}
	for _, id := range []models.PresetID{models.PresetOpenAI, models.PresetOpenWeight} {
		if p, ok := models.FindPreset(table, id); ok {
			t.Errorf("FindPreset(%s) = %+v, want none", id, p)
		}
	}
	if p, ok := models.FindPreset(table, models.PresetAnthropic); ok && p.Main != "z-custom-chat" {
		t.Errorf("FindPreset(Anthropic).Main = %q, want z-custom-chat or no preset", p.Main)
	}
	if tiers := models.AnthropicTiers(table); tiers.Sonnet != "" {
		t.Errorf("AnthropicTiers.Sonnet = %q, want \"\"", tiers.Sonnet)
	}
}

func TestDefaultsSkipEmbeddingAndRerankerModels(t *testing.T) {
	t.Parallel()

	t.Run(
		"non-curated open-weight catalog skips decision, embedding and reranker models",
		func(t *testing.T) {
			t.Parallel()
			table := modelList(
				"clef",
				"clef-flash",
				"qwen3-embedding-8b",
				"qwen3-reranker-8b",
				"custom-open-chat",
				"zeta-open-flash",
			)
			if got := models.FirstAlias(table); got != "custom-open-chat" {
				t.Errorf("FirstAlias = %q, want custom-open-chat", got)
			}
			if got := models.SonnetOrFirst(table); got != "custom-open-chat" {
				t.Errorf("SonnetOrFirst = %q, want custom-open-chat", got)
			}
			if got := models.CodexOrFirst(table); got != "custom-open-chat" {
				t.Errorf("CodexOrFirst = %q, want custom-open-chat", got)
			}
			if got := models.OpenWeightOrFirst(table); got != "custom-open-chat" {
				t.Errorf("OpenWeightOrFirst = %q, want custom-open-chat", got)
			}
			if got := models.DefaultAlias(table, "custom"); got != "custom-open-chat" {
				t.Errorf("DefaultAlias(custom) = %q, want custom-open-chat", got)
			}
			if got := models.FirstNotIn(table, "custom-open-chat"); got != "zeta-open-flash" {
				t.Errorf("FirstNotIn(custom-open-chat) = %q, want zeta-open-flash", got)
			}
		},
	)

	t.Run("router beats embedding and reranker when no other chat model exists", func(t *testing.T) {
		t.Parallel()
		table := modelList(models.Router, "qwen3-embedding-8b", "qwen3-reranker-8b")
		if got := models.FirstAlias(table); got != models.Router {
			t.Errorf("FirstAlias = %q, want %q", got, models.Router)
		}
	})

	t.Run("non-chat only table has no chat default", func(t *testing.T) {
		t.Parallel()
		table := modelList("qwen3-reranker-8b", "qwen3-embedding-8b")
		for name, got := range map[string]string{
			"FirstAlias":        models.FirstAlias(table),
			"FirstNotIn":        models.FirstNotIn(table),
			"SonnetOrFirst":     models.SonnetOrFirst(table),
			"CodexOrFirst":      models.CodexOrFirst(table),
			"OpenWeightOrFirst": models.OpenWeightOrFirst(table),
		} {
			if got != "" {
				t.Errorf("%s = %q, want \"\"", name, got)
			}
		}
	})

	t.Run("gemini preset skips gemini embedding model", func(t *testing.T) {
		t.Parallel()
		table := modelList("gemini-embedding-001", "gemini-3.8-flash")
		p, ok := models.FindPreset(table, models.PresetGemini)
		if !ok || p.Main != "gemini-3.8-flash" {
			t.Fatalf("FindPreset(Gemini) = %+v, %v; want gemini-3.8-flash", p, ok)
		}
	})

	t.Run("gemini embedding alone does not unlock Gemini preset", func(t *testing.T) {
		t.Parallel()
		table := modelList("gemini-embedding-001", "glm-5-4")
		if _, ok := models.FindPreset(table, models.PresetGemini); ok {
			t.Fatal("FindPreset(Gemini) matched gemini-embedding-001")
		}
		if got := models.SonnetOrFirst(table); got != "glm-5-4" {
			t.Errorf("SonnetOrFirst = %q, want glm-5-4", got)
		}
	})
}

func TestOpenWeightCatalogSlugVariants(t *testing.T) {
	t.Parallel()

	t.Run("dotted Verda EU catalog resolves Open-weight preset", func(t *testing.T) {
		t.Parallel()
		table := []models.Model{
			{Alias: "glm-5.4", Owner: "Z.ai", Name: "GLM 5.4"},
			{Alias: "kimi-k3.1-pro", Owner: "Moonshot AI", Name: "Kimi K3.1 Pro"},
			{
				Alias: "deepseek-v4.1-flash-1017",
				Owner: "DeepSeek",
				Name:  "DeepSeek V4.1 Flash 1017",
			},
		}
		presets := models.Presets(table)
		if len(presets) != 1 || presets[0].ID != models.PresetOpenWeight {
			t.Fatalf("Presets = %+v, want only Open-weight", presets)
		}
		if presets[0].Main != "deepseek-v4.1-flash-1017" ||
			presets[0].Haiku != "deepseek-v4.1-flash-1017" {
			t.Errorf("Open-weight preset = %+v", presets[0])
		}
		if got := models.SonnetOrFirst(table); got != "deepseek-v4.1-flash-1017" {
			t.Errorf("SonnetOrFirst = %q, want deepseek-v4.1-flash-1017", got)
		}
		if got := models.CodexOrFirst(table); got != "deepseek-v4.1-flash-1017" {
			t.Errorf("CodexOrFirst = %q, want deepseek-v4.1-flash-1017", got)
		}
	})

	t.Run("hyphenated Verda EU catalog falls back cleanly without presets", func(t *testing.T) {
		t.Parallel()
		table := []models.Model{
			{Alias: "glm-5-4", Owner: "Z.ai", Name: "GLM 5.4"},
			{Alias: "kimi-k3-1-pro", Owner: "Moonshot AI", Name: "Kimi K3.1 Pro"},
			{
				Alias: "deepseek-4-1-flash-1017",
				Owner: "DeepSeek",
				Name:  "DeepSeek V4.1 Flash 1017",
			},
		}
		if presets := models.Presets(table); len(presets) != 0 {
			t.Fatalf("Presets = %+v, want empty", presets)
		}
		if got := models.SonnetOrFirst(table); got != "deepseek-4-1-flash-1017" {
			t.Errorf("SonnetOrFirst = %q, want deepseek-4-1-flash-1017", got)
		}
		if got := models.CodexOrFirst(table); got != "deepseek-4-1-flash-1017" {
			t.Errorf("CodexOrFirst = %q, want deepseek-4-1-flash-1017", got)
		}
		var groups []string
		for _, g := range models.Grouped(table) {
			groups = append(groups, g.Name)
		}
		wantGroups := []string{"DeepSeek", "Moonshot AI", "Z.ai"}
		if !slices.Equal(groups, wantGroups) {
			t.Errorf("groups = %v, want %v", groups, wantGroups)
		}
	})
}

func TestBillingSourceAndPriceFormatting(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		model      models.Model
		wantSource models.BillingSource
		wantLabel  string
		wantPriced bool
	}{
		{
			name:       "legacy omitted billing source and nil prices is unpriced not free",
			model:      models.Model{Alias: "glm", Owner: "zai"},
			wantSource: models.BillingSourceAiven,
			wantLabel:  "",
			wantPriced: false,
		},
		{
			name: "aiven-model router with zero prices is unlabelled not Free",
			model: models.Model{
				Alias:    models.Router,
				Owner:    "Aiven",
				InUSD1M:  new(0.0),
				OutUSD1M: new(0.0),
			},
			wantSource: models.BillingSourceAiven,
			wantLabel:  "",
			wantPriced: false,
		},
		{
			name: "explicit aiven billing source with zero prices is unlabelled not Free",
			model: models.Model{
				Alias:         "zero-list-price",
				Owner:         "Aiven",
				BillingSource: models.BillingSourceAiven,
				InUSD1M:       new(0.0),
				OutUSD1M:      new(0.0),
			},
			wantSource: models.BillingSourceAiven,
			wantLabel:  "",
			wantPriced: false,
		},
		{
			name: "unknown billing source with zero prices is unlabelled not Free",
			model: models.Model{
				Alias:         "future-source-zero",
				Owner:         "Aiven",
				BillingSource: models.BillingSource("customer"),
				InUSD1M:       new(0.0),
				OutUSD1M:      new(0.0),
			},
			wantSource: models.BillingSource("customer"),
			wantLabel:  "",
			wantPriced: false,
		},
		{
			name: "unknown billing source with positive prices omits Aiven label and cost",
			model: models.Model{
				Alias:         "future-source-priced",
				Owner:         "OpenAI",
				BillingSource: models.BillingSource("marketplace"),
				InUSD1M:       new(2.0),
				OutUSD1M:      new(8.0),
			},
			wantSource: models.BillingSource("marketplace"),
			wantLabel:  "",
			wantPriced: false,
		},
		{
			name: "aiven billing source with partial nil price never formats Free",
			model: models.Model{
				Alias:         "partial",
				Owner:         "Aiven",
				BillingSource: models.BillingSourceAiven,
				InUSD1M:       new(0.0),
			},
			wantSource: models.BillingSourceAiven,
			wantLabel:  "$0 / M in",
			wantPriced: false,
		},
		{
			name: "aiven billing source with nonzero prices formats per million",
			model: models.Model{
				Alias:         "claude-sonnet-5-5",
				Owner:         "anthropic",
				BillingSource: models.BillingSourceAiven,
				InUSD1M:       new(3.0),
				OutUSD1M:      new(15.0),
			},
			wantSource: models.BillingSourceAiven,
			wantLabel:  "$3 / M in · $15 / M out",
			wantPriced: true,
		},
		{
			name: "legacy omitted billing source with decimal prices formats cleanly",
			model: models.Model{
				Alias:    "gpt-sol",
				Owner:    "OpenAI",
				InUSD1M:  new(1.25),
				OutUSD1M: new(10.0),
			},
			wantSource: models.BillingSourceAiven,
			wantLabel:  "$1.25 / M in · $10 / M out",
			wantPriced: true,
		},
		{
			name: "provider billed anthropic with null prices",
			model: models.Model{
				Alias:         "claude-sonnet-5-5",
				Owner:         "anthropic",
				BillingSource: models.BillingSourceProvider,
			},
			wantSource: models.BillingSourceProvider,
			wantLabel:  "Billed by Anthropic",
			wantPriced: false,
		},
		{
			name: "provider billed anthropic with zero prices never renders Free",
			model: models.Model{
				Alias:         "claude-opus-5-5",
				Owner:         "anthropic",
				BillingSource: models.BillingSourceProvider,
				InUSD1M:       new(0.0),
				OutUSD1M:      new(0.0),
			},
			wantSource: models.BillingSourceProvider,
			wantLabel:  "Billed by Anthropic",
			wantPriced: false,
		},
		{
			name: "provider billed openai with null prices",
			model: models.Model{
				Alias:         "gpt-6.1-sol",
				Owner:         "OpenAI",
				BillingSource: models.BillingSourceProvider,
			},
			wantSource: models.BillingSourceProvider,
			wantLabel:  "Billed by OpenAI",
			wantPriced: false,
		},
		{
			name: "provider billed openai with zero prices never renders Free",
			model: models.Model{
				Alias:         "gpt-6.1-sol",
				Owner:         "openai",
				BillingSource: models.BillingSourceProvider,
				InUSD1M:       new(0.0),
				OutUSD1M:      new(0.0),
			},
			wantSource: models.BillingSourceProvider,
			wantLabel:  "Billed by OpenAI",
			wantPriced: false,
		},
		{
			name: "provider billed reviewed claude under placeholder openai owner derives Anthropic",
			model: models.Model{
				Alias:         "claude-sonnet-5-5",
				Owner:         "openai",
				BillingSource: models.BillingSourceProvider,
			},
			wantSource: models.BillingSourceProvider,
			wantLabel:  "Billed by Anthropic",
			wantPriced: false,
		},
		{
			name: "provider billed unreviewed prefix under placeholder openai owner does not guess",
			model: models.Model{
				Alias:         "claude-next",
				Owner:         "openai",
				BillingSource: models.BillingSourceProvider,
			},
			wantSource: models.BillingSourceProvider,
			wantLabel:  "Billed by provider",
			wantPriced: false,
		},
		{
			name: "aiven billed asymmetric zero input and positive output keeps $0 / M in",
			model: models.Model{
				Alias:    "free-in",
				Owner:    "Aiven",
				InUSD1M:  new(0.0),
				OutUSD1M: new(2.5),
			},
			wantSource: models.BillingSourceAiven,
			wantLabel:  "$0 / M in · $2.5 / M out",
			wantPriced: true,
		},
		{
			name: "aiven billed only zero output keeps $0 / M out",
			model: models.Model{
				Alias:    "free-out-only",
				Owner:    "Aiven",
				OutUSD1M: new(0.0),
			},
			wantSource: models.BillingSourceAiven,
			wantLabel:  "$0 / M out",
			wantPriced: false,
		},
		{
			name: "provider billed explicit provider field overrides owner",
			model: models.Model{
				Alias:         "custom-model",
				Owner:         "Aiven",
				Provider:      "openai",
				BillingSource: models.BillingSourceProvider,
				InUSD1M:       new(5.0),
				OutUSD1M:      new(15.0),
			},
			wantSource: models.BillingSourceProvider,
			wantLabel:  "Billed by OpenAI",
			wantPriced: false,
		},
		{
			name:       "provider billed unknown vendor falls back safely",
			model:      models.Model{Alias: "custom-model", BillingSource: models.BillingSourceProvider},
			wantSource: models.BillingSourceProvider,
			wantLabel:  "Billed by provider",
			wantPriced: false,
		},
		{
			name: "non-finite or negative prices are ignored",
			model: models.Model{
				Alias:    "broken",
				Owner:    "Aiven",
				InUSD1M:  new(math.NaN()),
				OutUSD1M: new(-1.0),
			},
			wantSource: models.BillingSourceAiven,
			wantLabel:  "",
			wantPriced: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := tc.model.EffectiveBillingSource(); got != tc.wantSource {
				t.Errorf("EffectiveBillingSource() = %q, want %q", got, tc.wantSource)
			}
			if got := tc.model.BillingLabel(); got != tc.wantLabel {
				t.Errorf("BillingLabel() = %q, want %q", got, tc.wantLabel)
			}
			if got := tc.model.Priced(); got != tc.wantPriced {
				t.Errorf("Priced() = %v, want %v", got, tc.wantPriced)
			}
		})
	}
}

// Provider billing changes only how a model is labelled: with null Aiven prices it must not move a default, and a
// provider-billed embedding or reranker must not become one.
func TestProviderBillingLeavesDefaultsAndNonChatSkippingAlone(t *testing.T) {
	t.Parallel()

	tables := [][]string{
		{
			"qwen3-embedding-8b",
			"qwen3-reranker-8b",
			"claude-sonnet-5-5",
			"gpt-6.2-sol",
			"glm-5.4",
			"deepseek-v4.1",
		},
		{"qwen3-embedding-8b", "qwen3-reranker-8b", "glm-5.4", "deepseek-v4.1"},
		{"text-embedding-3-large", "gpt-6.2-sol", "kimi-k3"},
		{"qwen3-reranker-8b", "custom-open-chat"},
		{"clef", "qwen3-embedding-8b", "qwen3-reranker-8b", "zeta-open-flash"},
	}
	selectors := map[string]func([]models.Model) string{
		"FirstAlias":        models.FirstAlias,
		"SonnetOrFirst":     models.SonnetOrFirst,
		"CodexOrFirst":      models.CodexOrFirst,
		"OpenWeightOrFirst": models.OpenWeightOrFirst,
	}
	for _, aliases := range tables {
		for parity := range 2 {
			checkProviderBilling(t, aliases, parity, selectors)
		}
	}
}

// checkProviderBilling bills every other model of aliases, starting at parity, by the provider with null prices, and
// gives the rest Aiven prices.
func checkProviderBilling(
	t *testing.T,
	aliases []string,
	parity int,
	selectors map[string]func([]models.Model) string,
) {
	t.Helper()
	price := 1.5
	plain := modelList(aliases...)
	billed := make([]models.Model, len(plain))
	for i, m := range plain {
		if i%2 == parity {
			m.BillingSource, m.Provider = models.BillingSourceProvider, "anthropic"
		} else {
			m.InUSD1M, m.OutUSD1M = &price, &price
		}
		billed[i] = m
	}
	for name, pick := range selectors {
		want, got := pick(plain), pick(billed)
		if got != want {
			t.Errorf("%v: %s = %q with provider billing, %q without", aliases, name, got, want)
		}
		if (models.Model{Alias: got}).IsNonChat() {
			t.Errorf("%v: %s chose non-chat %q", aliases, name, got)
		}
	}
	for _, m := range billed {
		if m.EffectiveBillingSource() != models.BillingSourceProvider {
			continue
		}
		if m.Priced() || m.BillingLabel() != "Billed by Anthropic" {
			t.Errorf("%s: Priced %v, label %q", m.Alias, m.Priced(), m.BillingLabel())
		}
	}
}
