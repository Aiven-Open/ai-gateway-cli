// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"os"
	"strings"
	"testing"
)

// The gateway lists embedding, rerank and decision models with their type and refuses them on the
// chat endpoints, so chat setup must neither choose nor probe them, whatever their alias says.
func TestChatSetupProbesOnlyModelsTypedChat(t *testing.T) {
	t.Parallel()

	vectorizer := `{"id":"a-vectorizer","type":"embedding","owned_by":"Alibaba","billing_source":"aiven",` +
		`"input_usd_per_million_tokens":0.1,"output_usd_per_million_tokens":0}`
	tests := []struct {
		name    string
		tool    string
		entries []string
		want    []recordedProbe
	}{
		{
			name: "pi with a provider-billed chat model",
			tool: "pi",
			entries: []string{
				vectorizer,
				`{"id":"gpt-6.2-sol","type":"chat","owned_by":"OpenAI","billing_source":"provider",` +
					`"input_usd_per_million_tokens":null,"output_usd_per_million_tokens":null}`,
			},
			want: []recordedProbe{{path: "/v1/responses", model: "gpt-6.2-sol"}},
		},
		{
			name: "opencode with an uncurated chat model",
			tool: "opencode",
			entries: []string{
				vectorizer,
				`{"id":"z-custom-chat","type":"chat","owned_by":"Alibaba","billing_source":"provider",` +
					`"input_usd_per_million_tokens":null,"output_usd_per_million_tokens":null}`,
			},
			want: []recordedProbe{{path: "/v1/chat/completions", model: "z-custom-chat"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gw := newCatalogMockGateway(t, catalogGatewayOpts{entries: tc.entries})
			result := newCatalogSession(t, gw).
				stdin("sk-mixed-key").
				run("setup", tc.tool, "--key-stdin", "--yes", "--plain")
			if result.code != 0 {
				t.Fatalf("setup %s exit = %d, stderr:\n%s", tc.tool, result.code, result.stderr)
			}
			got := gw.recordedProbes()
			if len(got) != len(tc.want) {
				t.Fatalf("probes = %+v, want %+v", got, tc.want)
			}
			for i, p := range got {
				if p.path != tc.want[i].path || p.model != tc.want[i].model {
					t.Errorf("probe %d = %+v, want %+v", i, p, tc.want[i])
				}
			}
		})
	}
}

// A key that grants only non-chat models is refused before any probe, file write or key save.
func TestChatSetupRefusesACatalogueWithoutAChatModel(t *testing.T) {
	t.Parallel()

	entries := []string{
		`{"id":"qwen3-embedding-8b","type":"embedding","owned_by":"Alibaba"}`,
		`{"id":"qwen3-reranker-8b","type":"rerank","owned_by":"Alibaba"}`,
		`{"id":"a-vectorizer","type":"embedding","owned_by":"Alibaba"}`,
	}
	for _, tool := range []string{"pi", "opencode"} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			gw := newCatalogMockGateway(t, catalogGatewayOpts{entries: entries})
			s := newCatalogSession(t, gw).stdin("sk-embedding-key")
			result := s.run("setup", tool, "--key-stdin", "--yes", "--plain")
			if probes := gw.recordedProbes(); len(probes) != 0 {
				t.Errorf("setup %s sent chat probes %+v, want none", tool, probes)
			}
			if result.code == 0 || !strings.Contains(result.stderr, "the key grants no chat models") {
				t.Errorf("setup %s exit = %d, stderr:\n%s\nwant a refusal naming no chat models",
					tool, result.code, result.stderr)
			}
			if entries, err := os.ReadDir(s.fakeHome); err != nil || len(entries) != 0 {
				t.Errorf("setup %s left %v (err %v) in $HOME, want nothing written", tool, entries, err)
			}
		})
	}
}
