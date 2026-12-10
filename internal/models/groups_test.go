// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package models_test

import (
	"slices"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

func TestGroupTrustsTheCatalogueOwnerThenReviewedIDsAndNeverAPrefix(t *testing.T) {
	for _, tc := range []struct {
		m           models.Model
		group, name string
	}{
		{models.Model{Alias: models.Router, Owner: "Aiven"}, models.RoutingGroup, models.Router},
		// The lowercase "openai" placeholder owner states no publisher; the reviewed id wins.
		{models.Model{Alias: "claude-sonnet-5-5", Owner: "openai"}, "Anthropic", "Claude Sonnet 5.5"},
		{models.Model{Alias: "glm-5"}, "Z.ai", "GLM 5"},
		// A private alias that reuses a public id belongs to its owner and keeps its id.
		{models.Model{Alias: "claude-opus-5-5", Owner: "Aiven"}, "Aiven", "claude-opus-5-5"},
		{models.Model{Alias: "claude-opus-5-5", Owner: "anthropic"}, "Anthropic", "Claude Opus 5.5"},
		{models.Model{Alias: "gpt-oss-20b", Owner: "openai"}, "OpenAI", "gpt-oss 20B"},
		{models.Model{Alias: "claude-next", Owner: "openai"}, models.UnknownGroup, "claude-next"},
		{models.Model{Alias: "claude-next"}, models.UnknownGroup, "claude-next"},
		{models.Model{Alias: "gpt-next", Owner: "OpenAI"}, "OpenAI", "gpt-next"},
		{models.Model{Alias: "private-customer-model", Owner: "Aiven"}, "Aiven", "private-customer-model"},
		{models.Model{Alias: "qwen-x", Owner: "Alibaba Cloud"}, "Alibaba Cloud", "qwen-x"},
		// The catalogue files Qwen under its vendor; the reviewed name still applies.
		{models.Model{Alias: "qwen3-32b", Owner: "Alibaba"}, "Alibaba", "Qwen3 32B"},
		{models.Model{Alias: "m", Owner: "zai", Name: "Catalogue Name"}, "Z.ai", "Catalogue Name"},
		{models.Model{Alias: "glm-5", Name: "GLM-5 (catalogue)"}, "Z.ai", "GLM-5 (catalogue)"},
	} {
		if g, n := tc.m.Group(), tc.m.DisplayName(); g != tc.group || n != tc.name {
			t.Errorf("%+v: group %q, name %q; want %q, %q", tc.m, g, n, tc.group, tc.name)
		}
	}
	for _, tc := range []struct{ alias, group, name string }{
		{"claude-fable-5-1", "Anthropic", "Claude Fable 5.1"},
		{"claude-fable-5-2", "Anthropic", "Claude Fable 5.2"},
		{"deepseek-v4.1-flash-1017", "DeepSeek", "DeepSeek V4.1 Flash 1017"},
		{"gemini-4-carbon", "Google", "Gemini 4 Carbon"},
		{"gemini-4-hydrogen", "Google", "Gemini 4 Hydrogen"},
		{"gemini-4-neon", "Google", "Gemini 4 Neon"},
		{"gpt-6.1-terra", "OpenAI", "GPT-6.1 Terra"},
		{"gpt-6.2-astra", "OpenAI", "GPT-6.2 Astra"},
		{"gpt-6.2-sol", "OpenAI", "GPT-6.2 Sol"},
	} {
		for _, owner := range []string{"", "openai"} {
			m := models.Model{Alias: tc.alias, Owner: owner}
			if g, n := m.Group(), m.DisplayName(); g != tc.group || n != tc.name {
				t.Errorf("%+v: group %q, name %q; want %q, %q", m, g, n, tc.group, tc.name)
			}
		}
	}
}

func TestGroupedPutsPublishersFirstThenRoutingThenUnknown(t *testing.T) {
	got := models.Grouped([]models.Model{
		{
			Alias: "mystery",
		},
		{Alias: models.Router},
		{Alias: "gpt-5.4"},
		{Alias: "claude-opus-5-5"},
		{Alias: "claude-haiku-4-5"},
	})
	var names []string
	for _, g := range got {
		names = append(names, g.Name)
	}
	if want := []string{
		"Anthropic",
		"OpenAI",
		models.RoutingGroup,
		models.UnknownGroup,
	}; !slices.Equal(
		names,
		want,
	) {
		t.Fatalf("groups %q, want %q", names, want)
	}
	if a := got[0].Models; len(a) != 2 || a[0].Alias != "claude-haiku-4-5" ||
		a[1].Alias != "claude-opus-5-5" {
		t.Errorf("Anthropic models %v, want sorted by id", a)
	}
}

// A listing with the lowercase "openai" placeholder owner still groups every reviewed public id; an id that is not
// reviewed, such as a private alias, stays unknown rather than borrowing a publisher.
func TestEveryReviewedIDHasAPublisherUnderThePlaceholderOwner(t *testing.T) {
	ids := []string{
		"claude-haiku-4-5",
		"claude-haiku-5-5",
		"claude-opus-4-5",
		"claude-opus-4-6",
		"claude-opus-4-7",
		"claude-opus-4-8",
		"claude-opus-5",
		"claude-opus-5-5",
		"claude-sonnet-4-5",
		"claude-sonnet-4-6",
		"claude-sonnet-5",
		"claude-sonnet-5-5",
		"deepseek-v3.1",
		"deepseek-v3.2",
		"deepseek-v4.1-flash",
		"devstral-2-123b",
		"private-customer-model",
		"gemini-3.5-flash-lite",
		"gemini-3.8-flash",
		"gemini-4-argon",
		"gemma-3-12b",
		"gemma-3-27b",
		"gemma-3-4b",
		"glm-4.7",
		"glm-4.7-flash",
		"glm-5",
		"glm-5.3",
		"glm-5.3-flash",
		"glm-5.4",
		"gpt-5.4",
		"gpt-5.5",
		"gpt-5.6-luna",
		"gpt-5.6-sol",
		"gpt-5.6-terra",
		"gpt-6-astra",
		"gpt-6-luna",
		"gpt-6-sol",
		"gpt-6.1-sol",
		"gpt-oss-120b",
		"gpt-oss-20b",
		"gpt-oss-safeguard-120b",
		"gpt-oss-safeguard-20b",
		"grok-4.6",
		"grok-4.7",
		"hy4-flash",
		"inkling-2-mini",
		"inkling-2-small",
		"kimi-k2.5",
		"kimi-k3",
		"kimi-k3.1-pro",
		"magistral-small",
		"minimax-m2",
		"minimax-m2.1",
		"minimax-m2.5",
		"minimax-m3",
		"minimax-m3.1-flash",
		"ministral-3-14b",
		"ministral-3-3b",
		"ministral-3-8b",
		"mistral-7b",
		"mistral-large-2402",
		"mistral-pixtral-large",
		"mixtral-8x7b",
		"muse-spark-open",
		"nemotron-lightning-3.5-30b-a3b",
		"nemotron-nano-12b-v2-vl",
		"nemotron-nano-3-30b",
		"nemotron-nano-9b-v2",
		"nemotron-super-3-120b",
		"nova-2-lite",
		"nova-lite",
		"nova-micro",
		"nova-pro",
		"qwen3-235b",
		"qwen3-32b",
		"qwen3-coder-30b",
		"qwen3-coder-480b",
		"qwen3-embedding-8b",
		"qwen3-next-80b",
		"qwen3-reranker-8b",
		"qwen3-vl-235b",
		"qwen3.8-max",
		"qwen4-max",
		"ultramarine-1-flash",
		"voxtral-mini-3b",
		"voxtral-small-24b",
	}
	for _, id := range ids {
		m := models.Model{Alias: id, Owner: "openai"}
		g := m.Group()
		if id == "private-customer-model" {
			if g != models.UnknownGroup {
				t.Errorf("%s grouped under %q, want unknown", id, g)
			}
			continue
		}
		if g == models.UnknownGroup || g == "" {
			t.Errorf("%s has no reviewed publisher", id)
		}
	}
}

func TestOpenWeightCatalogNamesAndGroups(t *testing.T) {
	t.Parallel()

	cases := []struct {
		id        string
		creator   string
		variant   string
		wantGroup string
		wantName  string
	}{
		{"deepseek-v4.1-flash-1017", "DeepSeek", "deepseek", "DeepSeek", "DeepSeek V4.1 Flash 1017"},
		{"glm-5.3", "Z.ai", "z.ai", "Z.ai", "GLM 5.3"},
		{"glm-5.3-flash", "Z.ai", "zai", "Z.ai", "GLM 5.3 Flash"},
		{"glm-5.4", "Z.ai", "z-ai", "Z.ai", "GLM 5.4"},
		{"hy4-flash", "Tencent", "tencent", "Tencent", "HY4 Flash"},
		{
			"inkling-2-mini",
			"Thinking Machines",
			"thinking machines",
			"Thinking Machines",
			"Inkling 2 Mini",
		},
		{
			"inkling-2-small",
			"Thinking Machines",
			"thinking machines",
			"Thinking Machines",
			"Inkling 2 Small",
		},
		{"kimi-k3", "Moonshot AI", "moonshot", "Moonshot AI", "Kimi K3"},
		{"kimi-k3.1-pro", "Moonshot AI", "moonshotai", "Moonshot AI", "Kimi K3.1 Pro"},
		{"minimax-m3", "MiniMax", "minimax", "MiniMax", "MiniMax M3"},
		{"minimax-m3.1-flash", "MiniMax", "minimax", "MiniMax", "MiniMax M3.1 Flash"},
		{"muse-spark-open", "Meta", "meta", "Meta", "Muse Spark Open"},
		{
			"nemotron-lightning-3.5-30b-a3b",
			"NVIDIA",
			"nvidia",
			"NVIDIA",
			"Nemotron Lightning 3.5 30B A3B",
		},
		{"qwen3.8-max", "Qwen", "qwen", "Alibaba", "Qwen3.8 Max"},
		{"qwen4-max", "Qwen", "alibaba", "Alibaba", "Qwen4 Max"},
		{
			"ultramarine-1-flash",
			"Paper Instruments",
			"paper instruments",
			"Paper Instruments",
			"Ultramarine 1 Flash",
		},
		{"qwen3-embedding-8b", "Qwen", "alibaba", "Alibaba", "Qwen3 Embedding 8B"},
		{"qwen3-reranker-8b", "Qwen", "alibaba", "Alibaba", "Qwen3 Reranker 8B"},
	}

	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			for _, owner := range []string{"", "openai", tc.creator, tc.variant} {
				m := models.Model{Alias: tc.id, Owner: owner}
				if gotGroup := m.Group(); gotGroup != tc.wantGroup {
					t.Errorf("%s (owner=%q): Group() = %q, want %q", tc.id, owner, gotGroup, tc.wantGroup)
				}
				if gotName := m.DisplayName(); gotName != tc.wantName {
					t.Errorf("%s (owner=%q): DisplayName() = %q, want %q", tc.id, owner, gotName, tc.wantName)
				}
			}
		})
	}
}
