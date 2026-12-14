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

	t.Run("non-chat only table still returns a non-empty fallback", func(t *testing.T) {
		t.Parallel()
		table := modelList("qwen3-reranker-8b", "qwen3-embedding-8b")
		if got := models.FirstAlias(table); got != "qwen3-embedding-8b" {
			t.Errorf("FirstAlias = %q, want qwen3-embedding-8b", got)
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
