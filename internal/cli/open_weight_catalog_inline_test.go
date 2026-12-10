// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

func TestInlineSetupOpenWeightCatalogs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name             string
		catalogue        string
		wantDefault      string
		wantSingleLabels []string
		wantMultiLabels  []string
		wantClaudeSlots  string
	}{
		{
			name: "verda-eu-dotted",
			catalogue: `[
				{"id":"glm-5.4","owned_by":"Z.ai","display_name":"GLM 5.4"},
				{"id":"kimi-k3.1-pro","owned_by":"Moonshot AI","display_name":"Kimi K3.1 Pro"},
				{"id":"deepseek-v4.1-flash-1017","owned_by":"DeepSeek","display_name":"DeepSeek V4.1 Flash 1017"}
			]`,
			wantDefault:      "deepseek-v4.1-flash-1017",
			wantSingleLabels: []string{"Open-weight", "Custom model…"},
			wantMultiLabels:  []string{"Recommended defaults", "Open-weight", "Customize per tool…"},
			wantClaudeSlots:  "deepseek-v4.1-flash-1017 - deepseek-v4.1-flash-1017 deepseek-v4.1-flash-1017 deepseek-v4.1-flash-1017 deepseek-v4.1-flash-1017",
		},
		{
			name: "verda-eu-hyphenated",
			catalogue: `[
				{"id":"glm-5-4","owned_by":"Z.ai","display_name":"GLM 5.4"},
				{"id":"kimi-k3-1-pro","owned_by":"Moonshot AI","display_name":"Kimi K3.1 Pro"},
				{"id":"deepseek-4-1-flash-1017","owned_by":"DeepSeek","display_name":"DeepSeek V4.1 Flash 1017"}
			]`,
			wantDefault:      "deepseek-4-1-flash-1017",
			wantSingleLabels: []string{"Recommended defaults", "Custom model…"},
			wantMultiLabels:  []string{"Recommended defaults", "Customize per tool…"},
			wantClaudeSlots:  "deepseek-4-1-flash-1017 - deepseek-4-1-flash-1017 deepseek-4-1-flash-1017 deepseek-4-1-flash-1017 deepseek-4-1-flash-1017",
		},
		{
			name: "curated-qwen4-ultramarine",
			catalogue: `[
				{"id":"qwen3-embedding-8b","owned_by":"Alibaba","display_name":"Qwen3 Embedding 8B"},
				{"id":"qwen3-reranker-8b","owned_by":"Alibaba","display_name":"Qwen3 Reranker 8B"},
				{"id":"qwen4-max","owned_by":"Alibaba","display_name":"Qwen4 Max"},
				{"id":"ultramarine-1-flash","owned_by":"Paper Instruments","display_name":"Ultramarine 1 Flash"}
			]`,
			wantDefault:      "qwen4-max",
			wantSingleLabels: []string{"Open-weight", "Custom model…"},
			wantMultiLabels:  []string{"Recommended defaults", "Open-weight", "Customize per tool…"},
			wantClaudeSlots:  "qwen4-max - qwen4-max qwen4-max qwen4-max qwen4-max",
		},
		{
			name: "open-non-curated-embeddings-first",
			catalogue: `[
				{"id":"qwen3-embedding-8b","owned_by":"Alibaba","display_name":"Qwen3 Embedding 8B"},
				{"id":"qwen3-reranker-8b","owned_by":"Alibaba","display_name":"Qwen3 Reranker 8B"},
				{"id":"custom-open-chat","owned_by":"Vendor"},
				{"id":"zeta-open-flash","owned_by":"Vendor"}
			]`,
			wantDefault:      "custom-open-chat",
			wantSingleLabels: []string{"Recommended defaults", "Custom model…"},
			wantMultiLabels:  []string{"Recommended defaults", "Customize per tool…"},
			wantClaudeSlots:  "custom-open-chat - custom-open-chat custom-open-chat custom-open-chat custom-open-chat",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/single-tool-codex", func(t *testing.T) {
			t.Parallel()
			srv, probes := inlineGateway(t, tc.catalogue)
			env, home := inlineSetupEnv(t, srv.URL)
			p := &inlineSetupPrompter{
				secret: "synthetic-key",
				// Model: first choice; Default provider: launch only; Review: Apply.
				scriptedSelector: scriptedSelector{answers: []selectAnswer{pick(0), pick(1), pick(0)}},
			}
			var stderr strings.Builder
			deps := inlineDeps(p, &stderr)
			deps.HTTP = srv.Client()
			if code := Run(
				t.Context(),
				[]string{"setup", "codex"},
				env,
				deps,
			); code != 0 ||
				len(p.answers) != 0 {
				t.Fatalf("exit %d, %d answers left:\n%s", code, len(p.answers), stderr.String())
			}
			if got := optionLabels(p.asked[0]); !slices.Equal(got, tc.wantSingleLabels) {
				t.Errorf("single codex menu = %q, want %q", got, tc.wantSingleLabels)
			}
			if got := p.asked[0].options[0].detail; got != tc.wantDefault {
				t.Errorf("first choice detail = %q, want %q", got, tc.wantDefault)
			}
			if got := codexProfileModel(t, home); got != tc.wantDefault {
				t.Errorf("codex profile model = %q, want %q", got, tc.wantDefault)
			}
			for path, list := range probes() {
				for _, m := range list {
					if (models.Model{Alias: m}).IsNonChat() {
						t.Errorf("probed non-chat model %q on %s", m, path)
					}
				}
			}
		})

		t.Run(tc.name+"/multi-tool-bare", func(t *testing.T) {
			t.Parallel()
			srv, probes := inlineGateway(t, tc.catalogue)
			env, home := inlineSetupEnv(t, srv.URL)
			p := &inlineSetupPrompter{
				secret: "synthetic-key",
				// Beat 1: all 5 tools; Beat 2: Recommended defaults; Beat 3: launch only; Review: Apply all.
				scriptedSelector: scriptedSelector{
					answers: []selectAnswer{pick(0, 1, 2, 3, 4), pick(0), pick(1), pick(0)},
				},
			}
			var stderr strings.Builder
			deps := inlineDeps(p, &stderr)
			deps.HTTP = srv.Client()
			if code := Run(t.Context(), []string{"setup"}, env, deps); code != 0 || len(p.answers) != 0 {
				t.Fatalf("exit %d, %d answers left:\n%s", code, len(p.answers), stderr.String())
			}
			if got := optionLabels(p.asked[1]); !slices.Equal(got, tc.wantMultiLabels) {
				t.Errorf("multi-tool menu = %q, want %q", got, tc.wantMultiLabels)
			}
			if got := claudeSlots(t, home); got != tc.wantClaudeSlots {
				t.Errorf("claude slots = %q, want %q", got, tc.wantClaudeSlots)
			}
			if got := codexProfileModel(t, home); got != tc.wantDefault {
				t.Errorf("codex profile model = %q, want %q", got, tc.wantDefault)
			}
			if strings.Contains(stderr.String(), "every Claude model your key grants") {
				t.Errorf("Review promised Claude models on open-weight key:\n%s", stderr.String())
			}
			for path, list := range probes() {
				for _, m := range list {
					if (models.Model{Alias: m}).IsNonChat() {
						t.Errorf("probed non-chat model %q on %s", m, path)
					}
				}
			}
		})
	}
}
