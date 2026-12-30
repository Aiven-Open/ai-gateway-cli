// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/claude"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

type recordedProbe struct {
	path   string
	model  string
	budget int
}

type catalogGatewayOpts struct {
	entries      []string
	geoHeader    string
	modelsStatus int
	modelsBody   string
}

type catalogMockGateway struct {
	*httptest.Server
	mu     sync.Mutex
	probes []recordedProbe
}

func newCatalogMockGateway(t *testing.T, opts catalogGatewayOpts) *catalogMockGateway {
	t.Helper()
	g := &catalogMockGateway{}
	// Like the gateway, a non-empty listed type decides chat-endpoint eligibility; omitted, null
	// and blank types fall back to the alias.
	types := map[string]string{}
	for _, e := range opts.entries {
		var entry struct {
			ID   string
			Type json.RawMessage
		}
		if err := json.Unmarshal([]byte(e), &entry); err != nil {
			t.Fatalf("catalogue entry %s: %v", e, err)
		}
		if trimmed := strings.TrimSpace(string(entry.Type)); trimmed != "" && trimmed != "null" {
			var typ string
			if err := json.Unmarshal(entry.Type, &typ); err != nil {
				types[entry.ID] = "invalid"
			} else if clean := strings.TrimSpace(typ); clean != "" {
				types[entry.ID] = clean
			}
		}
	}
	g.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if opts.geoHeader != "" {
			w.Header().Set("X-Aiven-Inference-Geo", opts.geoHeader)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			if opts.modelsStatus != 0 {
				w.WriteHeader(opts.modelsStatus)
				_, _ = w.Write([]byte(opts.modelsBody))
				return
			}
			_, _ = w.Write([]byte(`{"object":"list","data":[` + strings.Join(opts.entries, ",") + `]}`))
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid json"}}`))
			return
		}
		modelID, _ := payload["model"].(string)
		budgetField := "max_tokens"
		if r.URL.Path == "/v1/responses" {
			budgetField = "max_output_tokens"
		}
		budgetFloat, _ := payload[budgetField].(float64)
		budget := int(budgetFloat)
		g.mu.Lock()
		g.probes = append(g.probes, recordedProbe{path: r.URL.Path, model: modelID, budget: budget})
		g.mu.Unlock()

		typ, listed := types[modelID]
		if listed && typ != "chat" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"model_type_mismatch","message":"model is of type ` +
				typ + `"}}`))
			return
		}
		if !listed && (models.Model{Alias: modelID}).IsNonChat() {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"model does not support chat completions"}}`))
			return
		}
		if budget < gateway.ProbeMaxTokens {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"minimum output budget not met"}}`))
			return
		}
		switch r.URL.Path {
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"id":"synthetic","choices":[]}`))
		case "/v1/messages":
			_, _ = w.Write([]byte(`{"id":"synthetic","type":"message","content":[]}`))
		case "/v1/responses":
			_, _ = w.Write(
				[]byte(
					`{"id":"synthetic","object":"response","status":"completed","error":null,"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi","annotations":[]}]}]}`,
				),
			)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(g.Close)
	return g
}

func (g *catalogMockGateway) recordedProbes() []recordedProbe {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]recordedProbe(nil), g.probes...)
}

func newCatalogSession(t *testing.T, g *catalogMockGateway) *session {
	t.Helper()
	return newSession(t, &gatewayDouble{Server: g.Server})
}

var (
	dottedOpenWeightEntries = []string{
		`{"id":"glm-5.4","object":"model","created":0,"owned_by":"Z.ai","display_name":"GLM 5.4","context_window_tokens":200000,"max_output_tokens":16384}`,
		`{"id":"kimi-k3.1-pro","object":"model","created":0,"owned_by":"Moonshot AI","display_name":"Kimi K3.1 Pro","context_window_tokens":262144,"max_output_tokens":32768}`,
		`{"id":"deepseek-v4.1-flash-1017","object":"model","created":0,"owned_by":"DeepSeek","display_name":"DeepSeek V4.1 Flash 1017","context_window_tokens":131072,"max_output_tokens":16384}`,
	}
	hyphenatedOpenWeightEntries = []string{
		`{"id":"glm-5-4","object":"model","created":0,"owned_by":"Z.ai","display_name":"GLM 5.4","context_window_tokens":200000,"max_output_tokens":16384}`,
		`{"id":"kimi-k3-1-pro","object":"model","created":0,"owned_by":"Moonshot AI","display_name":"Kimi K3.1 Pro","context_window_tokens":262144,"max_output_tokens":32768}`,
		`{"id":"deepseek-4-1-flash-1017","object":"model","created":0,"owned_by":"DeepSeek","display_name":"DeepSeek V4.1 Flash 1017","context_window_tokens":131072,"max_output_tokens":16384}`,
	}
	mixedOpenWeightEntries = append(
		append([]string(nil), dottedOpenWeightEntries...),
		`{"id":"qwen3-embedding-8b","object":"model","created":0,"owned_by":"Alibaba","display_name":"Qwen3 Embedding 8B"}`,
		`{"id":"qwen3-reranker-8b","object":"model","created":0,"owned_by":"Alibaba","display_name":"Qwen3 Reranker 8B"}`,
		`{"id":"kimi-k3","object":"model","created":0,"owned_by":"Moonshot AI","context_window_tokens":262144}`,
		`{"id":"qwen3.8-max","object":"model","created":0,"owned_by":"Qwen","context_window_tokens":262144}`,
		`{"id":"qwen4-max","object":"model","created":0,"owned_by":"Alibaba","context_window_tokens":262144}`,
		`{"id":"muse-spark-open","object":"model","created":0,"owned_by":"Meta"}`,
		`{"id":"glm-5.3","object":"model","created":0,"owned_by":"Z.ai","context_window_tokens":200000}`,
		`{"id":"glm-5.3-flash","object":"model","created":0,"owned_by":"Z.ai","context_window_tokens":200000}`,
		`{"id":"minimax-m3","object":"model","created":0,"owned_by":"MiniMax","context_window_tokens":200000}`,
		`{"id":"minimax-m3.1-flash","object":"model","created":0,"owned_by":"MiniMax","context_window_tokens":1040000}`,
		`{"id":"inkling-2-mini","object":"model","created":0,"owned_by":"Thinking Machines","context_window_tokens":1040000}`,
		`{"id":"inkling-2-small","object":"model","created":0,"owned_by":"Thinking Machines","context_window_tokens":1040000}`,
		`{"id":"hy4-flash","object":"model","created":0,"owned_by":"Tencent"}`,
		`{"id":"nemotron-lightning-3.5-30b-a3b","object":"model","created":0,"owned_by":"NVIDIA"}`,
		`{"id":"ultramarine-1-flash","object":"model","created":0,"owned_by":"Paper Instruments"}`,
	)
	curatedQwen4UltramarineEntries = []string{
		`{"id":"qwen3-embedding-8b","object":"model","created":0,"owned_by":"Alibaba","display_name":"Qwen3 Embedding 8B"}`,
		`{"id":"qwen3-reranker-8b","object":"model","created":0,"owned_by":"Alibaba","display_name":"Qwen3 Reranker 8B"}`,
		`{"id":"qwen4-max","object":"model","created":0,"owned_by":"Alibaba","display_name":"Qwen4 Max","context_window_tokens":262144}`,
		`{"id":"ultramarine-1-flash","object":"model","created":0,"owned_by":"Paper Instruments","display_name":"Ultramarine 1 Flash"}`,
	}
	openNonCuratedWithEmbeddings = []string{
		`{"id":"qwen3-embedding-8b","object":"model","created":0,"owned_by":"Alibaba","display_name":"Qwen3 Embedding 8B"}`,
		`{"id":"qwen3-reranker-8b","object":"model","created":0,"owned_by":"Alibaba","display_name":"Qwen3 Reranker 8B"}`,
		`{"id":"custom-open-chat","object":"model","created":0,"owned_by":"Vendor","context_window_tokens":262144}`,
		`{"id":"zeta-open-flash","object":"model","created":0,"owned_by":"Vendor"}`,
	}
	// Synthetic 1040000 context_window_tokens on glm-5.3 / glm-5.3-flash exercises [1m] suffix propagation.
	openWeightNoDeepSeekEntries = []string{
		`{"id":"qwen3-embedding-8b","object":"model","created":0,"owned_by":"Alibaba"}`,
		`{"id":"qwen3-reranker-8b","object":"model","created":0,"owned_by":"Alibaba"}`,
		`{"id":"glm-5.3","object":"model","created":0,"owned_by":"Z.ai","context_window_tokens":1040000}`,
		`{"id":"glm-5.3-flash","object":"model","created":0,"owned_by":"Z.ai","context_window_tokens":1040000}`,
		`{"id":"hy4-flash","object":"model","created":0,"owned_by":"Tencent"}`,
		`{"id":"inkling-2-mini","object":"model","created":0,"owned_by":"Thinking Machines"}`,
		`{"id":"inkling-2-small","object":"model","created":0,"owned_by":"Thinking Machines"}`,
		`{"id":"kimi-k3","object":"model","created":0,"owned_by":"Moonshot AI"}`,
		`{"id":"kimi-k3.1-pro","object":"model","created":0,"owned_by":"Moonshot AI"}`,
		`{"id":"minimax-m3","object":"model","created":0,"owned_by":"MiniMax"}`,
		`{"id":"minimax-m3.1-flash","object":"model","created":0,"owned_by":"MiniMax"}`,
		`{"id":"muse-spark-open","object":"model","created":0,"owned_by":"Meta"}`,
		`{"id":"nemotron-lightning-3.5-30b-a3b","object":"model","created":0,"owned_by":"NVIDIA"}`,
		`{"id":"qwen3.8-max","object":"model","created":0,"owned_by":"Qwen"}`,
		`{"id":"qwen4-max","object":"model","created":0,"owned_by":"Qwen"}`,
		`{"id":"ultramarine-1-flash","object":"model","created":0,"owned_by":"Paper Instruments"}`,
	}
)

func assertProbeInvariants(t *testing.T, probes []recordedProbe, wantModel, wantPath string) {
	t.Helper()
	if len(probes) == 0 {
		t.Fatal("expected at least one protocol probe")
	}
	seen := false
	for _, p := range probes {
		if (models.Model{Alias: p.model}).IsNonChat() {
			t.Errorf("probed non-chat model %q on %s", p.model, p.path)
		}
		if p.budget < gateway.ProbeMaxTokens {
			t.Errorf(
				"probe %s (%s) sent budget %d, want >= %d",
				p.path,
				p.model,
				p.budget,
				gateway.ProbeMaxTokens,
			)
		}
		if p.model == wantModel && p.path == wantPath {
			seen = true
		}
	}
	if !seen {
		t.Errorf("probes = %+v, want %s with model %q", probes, wantPath, wantModel)
	}
}

func assertConfiguredToolModel(t *testing.T, s *session, tool, wantModel, wantHaiku string) {
	t.Helper()
	if wantHaiku == "" {
		wantHaiku = wantModel
	}
	switch tool {
	case "claude":
		cfg := readJSON(t, filepath.Join(s.fakeHome, claude.SettingsFile))
		if got, _ := cfg["model"].(string); got != wantModel {
			t.Errorf("claude model = %q, want %q", got, wantModel)
		}
		envMap, _ := cfg["env"].(map[string]any)
		for _, k := range []string{
			"ANTHROPIC_DEFAULT_OPUS_MODEL",
			"ANTHROPIC_DEFAULT_SONNET_MODEL",
			"ANTHROPIC_DEFAULT_HAIKU_MODEL",
			"ANTHROPIC_DEFAULT_FABLE_MODEL",
		} {
			wantSlot := wantModel
			if k == "ANTHROPIC_DEFAULT_HAIKU_MODEL" {
				wantSlot = wantHaiku
			}
			if got, _ := envMap[k].(string); got != wantSlot {
				t.Errorf("claude %s = %q, want %q", k, got, wantSlot)
			}
		}
	case "codex":
		if got := codexConfigOf(t, s).Model; got != wantModel {
			t.Errorf("codex model = %q, want %q", got, wantModel)
		}
	case "opencode":
		if lr := s.run("launch", "opencode", "run", "hi"); lr.code != 0 {
			t.Fatalf("launch opencode run failed (exit %d):\n%s", lr.code, lr.stderr)
		}
		if len(s.runner.calls) == 0 {
			t.Fatalf("launch opencode run did not exec")
		}
		wantArgv := []string{"opencode", "run", "-m", "aiven/" + wantModel, "hi"}
		if got := s.runner.calls[len(s.runner.calls)-1].argv; !slices.Equal(got, wantArgv) {
			t.Errorf("launch opencode run argv = %v, want %v", got, wantArgv)
		}
	case "pi", "omp":
		if lr := s.run("launch", tool); lr.code != 0 {
			t.Fatalf("launch %s failed (exit %d):\n%s", tool, lr.code, lr.stderr)
		}
		if len(s.runner.calls) == 0 {
			t.Fatalf("launch %s did not exec", tool)
		}
		wantArgv := []string{tool, "--model", "aiven/" + wantModel}
		if got := s.runner.calls[len(s.runner.calls)-1].argv; !slices.Equal(got, wantArgv) {
			t.Errorf("launch %s argv = %v, want %v", tool, got, wantArgv)
		}
	}
}

func expectedProbePath(tool string) string {
	switch tool {
	case "claude":
		return "/v1/messages"
	case "codex":
		return "/v1/responses"
	default:
		return "/v1/chat/completions"
	}
}

func TestSetupOpenWeightCatalogsAcrossHarnesses(t *testing.T) {
	t.Parallel()

	catalogs := []struct {
		name            string
		entries         []string
		geoHeader       string
		wantDefault     string
		wantHaiku       string
		wantMenuFirst   string
		wantClaudeFirst string
	}{
		{
			name:            "dotted-open-weight",
			entries:         dottedOpenWeightEntries,
			geoHeader:       "eu",
			wantDefault:     "deepseek-v4.1-flash-1017",
			wantMenuFirst:   "1) Open-weight (deepseek-v4.1-flash-1017)",
			wantClaudeFirst: "1) Recommended defaults (deepseek-v4.1-flash-1017)",
		},
		{
			name:            "hyphenated-open-weight",
			entries:         hyphenatedOpenWeightEntries,
			geoHeader:       "eu",
			wantDefault:     "deepseek-4-1-flash-1017",
			wantMenuFirst:   "1) Recommended defaults (deepseek-4-1-flash-1017)",
			wantClaudeFirst: "1) Recommended defaults (deepseek-4-1-flash-1017)",
		},
		{
			name:            "mixed-open-weight-with-embeddings",
			entries:         mixedOpenWeightEntries,
			geoHeader:       "eu",
			wantDefault:     "deepseek-v4.1-flash-1017",
			wantMenuFirst:   "1) Open-weight (deepseek-v4.1-flash-1017)",
			wantClaudeFirst: "1) Recommended defaults (deepseek-v4.1-flash-1017)",
		},
		{
			name:            "curated-qwen4-ultramarine",
			entries:         curatedQwen4UltramarineEntries,
			wantDefault:     "qwen4-max",
			wantMenuFirst:   "1) Open-weight (qwen4-max)",
			wantClaudeFirst: "1) Recommended defaults (qwen4-max)",
		},
		{
			name:            "open-weight-no-deepseek",
			entries:         openWeightNoDeepSeekEntries,
			wantDefault:     "kimi-k3.1-pro",
			wantHaiku:       "glm-5.3-flash[1m]",
			wantMenuFirst:   "1) Open-weight (kimi-k3.1-pro)",
			wantClaudeFirst: "1) Recommended defaults (kimi-k3.1-pro)",
		},
		{
			name:            "open-non-curated-embeddings-first",
			entries:         openNonCuratedWithEmbeddings,
			wantDefault:     "custom-open-chat",
			wantMenuFirst:   "1) Recommended defaults (custom-open-chat)",
			wantClaudeFirst: "1) Recommended defaults (custom-open-chat)",
		},
	}

	tools := []string{"claude", "codex", "pi", "opencode", "omp"}

	for _, cat := range catalogs {
		t.Run(cat.name, func(t *testing.T) {
			t.Parallel()
			for _, tool := range tools {
				t.Run(tool+"/non-interactive", func(t *testing.T) {
					t.Parallel()
					gw := newCatalogMockGateway(t, catalogGatewayOpts{
						entries:   cat.entries,
						geoHeader: cat.geoHeader,
					})
					s := newCatalogSession(t, gw).stdin("sk-la-public-org-key")
					r := s.run("setup", tool, "--key-stdin", "--yes", "--plain")
					if r.code != 0 {
						t.Fatalf("setup %s --yes failed (exit %d):\n%s", tool, r.code, r.stderr)
					}
					if tool == "claude" && strings.Contains(r.stderr, "every Claude model your key grants") {
						t.Errorf("Claude Review promised Claude models on open-weight key:\n%s", r.stderr)
					}
					assertProbeInvariants(t, gw.recordedProbes(), cat.wantDefault, expectedProbePath(tool))
					assertConfiguredToolModel(t, s, tool, cat.wantDefault, cat.wantHaiku)
				})

				t.Run(tool+"/interactive-plain", func(t *testing.T) {
					t.Parallel()
					gw := newCatalogMockGateway(t, catalogGatewayOpts{
						entries:   cat.entries,
						geoHeader: cat.geoHeader,
					})
					s := newCatalogSession(t, gw).stdin("sk-la-public-org-key")
					// 1=Recommended defaults or Open-weight, n=launcher-only, y=Apply.
					s.deps.Prompter = &scriptedPrompter{answers: []string{"1", "n", "y"}}
					r := s.run("setup", tool, "--key-stdin", "--plain")
					if r.code != 0 {
						t.Fatalf("interactive setup %s failed (exit %d):\n%s", tool, r.code, r.stderr)
					}
					assertNoProprietaryPreset(t, r.stderr)
					wantFirst := cat.wantMenuFirst
					if tool == "claude" {
						wantFirst = cat.wantClaudeFirst
						if strings.Contains(r.stderr, "every Claude model your key grants") {
							t.Errorf("Claude Review promised Claude models on open-weight key:\n%s", r.stderr)
						}
					}
					if !strings.Contains(r.stderr, wantFirst) {
						t.Errorf("expected menu option %q in stderr:\n%s", wantFirst, r.stderr)
					}
					assertProbeInvariants(t, gw.recordedProbes(), cat.wantDefault, expectedProbePath(tool))
					assertConfiguredToolModel(t, s, tool, cat.wantDefault, cat.wantHaiku)
				})
			}
		})
	}
}

func TestSetupBareInteractiveOpenWeightCatalogs(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		entries     []string
		wantDefault string
		wantHaiku   string
	}{
		{"dotted-open-weight", dottedOpenWeightEntries, "deepseek-v4.1-flash-1017", ""},
		{"hyphenated-open-weight", hyphenatedOpenWeightEntries, "deepseek-4-1-flash-1017", ""},
		{"open-weight-no-deepseek", openWeightNoDeepSeekEntries, "kimi-k3.1-pro", "glm-5.3-flash[1m]"},
		{"open-non-curated-embeddings-first", openNonCuratedWithEmbeddings, "custom-open-chat", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gw := newCatalogMockGateway(t, catalogGatewayOpts{
				entries:   tc.entries,
				geoHeader: "eu",
			})
			s := newCatalogSession(t, gw).stdin("sk-la-public-org-key")
			// Beat 1: all; Hermes permission: y; Beat 2: 1 (Recommended defaults); Beat 3: n (launch only); Review: y.
			s.deps.Prompter = &scriptedPrompter{answers: []string{"all", "y", "1", "n", "y"}}
			r := s.run("setup", "--key-stdin", "--plain")
			if r.code != 0 {
				t.Fatalf("bare setup failed (exit %d):\n%s", r.code, r.stderr)
			}
			assertNoProprietaryPreset(t, r.stderr)
			if strings.Contains(r.stderr, "every Claude model your key grants") {
				t.Errorf("bare setup promised Claude models on open-weight key:\n%s", r.stderr)
			}
			probes := gw.recordedProbes()
			for _, path := range []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"} {
				assertProbeInvariants(t, probes, tc.wantDefault, path)
			}
			for _, tool := range []string{"claude", "codex", "pi", "opencode", "omp"} {
				assertConfiguredToolModel(t, s, tool, tc.wantDefault, tc.wantHaiku)
			}
		})
	}
}

func TestSetupPiAndOmpSkipNonChatModelsInProtocolProbes(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		entries    []string
		wantProbes []string
	}{
		{
			name: "skips decision (clef), embeddings and rerankers and picks chat-completions chat model",
			entries: []string{
				`{"id":"claude-opus-5-5","object":"model","owned_by":"Anthropic"}`,
				`{"id":"clef","object":"model","owned_by":"Aiven"}`,
				`{"id":"clef-flash","object":"model","owned_by":"Aiven"}`,
				`{"id":"gpt-6.1-sol","object":"model","owned_by":"OpenAI"}`,
				`{"id":"qwen3-embedding-8b","object":"model","owned_by":"Alibaba"}`,
				`{"id":"qwen3-reranker-8b","object":"model","owned_by":"Alibaba"}`,
				`{"id":"qwen4-max","object":"model","owned_by":"Alibaba"}`,
			},
			wantProbes: []string{
				"/v1/chat/completions:qwen4-max",
				"/v1/messages:claude-opus-5-5",
				"/v1/responses:gpt-6.1-sol",
			},
		},
		{
			name: "omits chat-completions probe when only decision or embedding models use that route",
			entries: []string{
				`{"id":"claude-sonnet-5-5","object":"model","owned_by":"Anthropic"}`,
				`{"id":"clef","object":"model","owned_by":"Aiven"}`,
				`{"id":"qwen3-embedding-8b","object":"model","owned_by":"Alibaba"}`,
				`{"id":"qwen3-reranker-8b","object":"model","owned_by":"Alibaba"}`,
			},
			wantProbes: []string{
				"/v1/messages:claude-sonnet-5-5",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, tool := range []string{"pi", "omp"} {
				t.Run(tool, func(t *testing.T) {
					t.Parallel()
					gw := newCatalogMockGateway(t, catalogGatewayOpts{entries: tc.entries})
					s := newCatalogSession(t, gw).stdin("sk-mixed-key")
					r := s.run("setup", tool, "--key-stdin", "--yes", "--plain")
					if r.code != 0 {
						t.Fatalf("setup %s failed (exit %d):\n%s", tool, r.code, r.stderr)
					}
					var got []string
					for _, p := range gw.recordedProbes() {
						got = append(got, p.path+":"+p.model)
					}
					slices.Sort(got)
					if !slices.Equal(got, tc.wantProbes) {
						t.Errorf("probes = %v, want %v", got, tc.wantProbes)
					}
				})
			}
		})
	}
}

func TestSetupInferenceGeoAndEmptyCatalogResponses(t *testing.T) {
	t.Parallel()

	t.Run(
		"empty /v1/models with X-Aiven-Inference-Geo fails cleanly without writes",
		func(t *testing.T) {
			t.Parallel()
			gw := newCatalogMockGateway(t, catalogGatewayOpts{
				entries:   nil,
				geoHeader: "eu",
			})
			s := newCatalogSession(t, gw).stdin("sk-empty-eu-org")
			r := s.run("setup", "codex", "--key-stdin", "--yes", "--plain")
			if r.code == 0 {
				t.Fatalf("expected nonzero exit for empty /v1/models, got 0:\n%s", r.stderr)
			}
			if !strings.Contains(r.stderr, "grants no models") {
				t.Errorf("stderr missing no-models diagnostic:\n%s", r.stderr)
			}
			if probes := gw.recordedProbes(); len(probes) != 0 {
				t.Errorf("unexpected probes on empty catalog: %+v", probes)
			}
			if _, err := os.Stat(s.keyPath()); err == nil {
				t.Error("key file was saved despite empty /v1/models")
			}
			if files := s.homeFiles(); len(files) != 0 {
				t.Errorf("unexpected files written on empty catalog: %v", files)
			}
		},
	)

	t.Run(
		"geo-restricted 403 on /v1/models surfaces redacted error without writes",
		func(t *testing.T) {
			t.Parallel()
			gw := newCatalogMockGateway(t, catalogGatewayOpts{
				geoHeader:    "eu",
				modelsStatus: http.StatusForbidden,
				modelsBody:   `{"error":{"message":"no models available for X-Aiven-Inference-Geo: eu"}}`,
			})
			s := newCatalogSession(t, gw).stdin("sk-geo-restricted")
			r := s.run("setup", "claude", "--key-stdin", "--yes", "--plain")
			if r.code == 0 {
				t.Fatalf("expected nonzero exit on 403, got 0:\n%s", r.stderr)
			}
			if !strings.Contains(r.stderr, "no models available for X-Aiven-Inference-Geo: eu") {
				t.Errorf("stderr missing gateway geo diagnostic:\n%s", r.stderr)
			}
			if _, err := os.Stat(s.keyPath()); err == nil {
				t.Error("key file was saved despite 403")
			}
			if files := s.homeFiles(); len(files) != 0 {
				t.Errorf("unexpected files written on 403: %v", files)
			}
		},
	)

	t.Run(
		"extra model fields and X-Aiven-Inference-Geo response header are tolerated",
		func(t *testing.T) {
			t.Parallel()
			entries := []string{
				`{"id":"glm-5.4","object":"model","created":0,"owned_by":"Z.ai","display_name":"GLM 5.4","inference_geo":"eu","provider":"verda","capabilities":["chat","tools"]}`,
				`{"id":"kimi-k3.1-pro","object":"model","created":0,"owned_by":"Moonshot AI","display_name":"Kimi K3.1 Pro","inference_geo":"eu","provider":"verda"}`,
				`{"id":"deepseek-v4.1-flash-1017","object":"model","created":0,"owned_by":"DeepSeek","display_name":"DeepSeek V4.1 Flash 1017","inference_geo":"eu","provider":"verda"}`,
			}
			gw := newCatalogMockGateway(t, catalogGatewayOpts{
				entries:   entries,
				geoHeader: "eu",
			})
			s := newCatalogSession(t, gw).stdin("sk-verda-eu")
			r := s.run("setup", "opencode", "--key-stdin", "--yes", "--plain")
			if r.code != 0 {
				t.Fatalf("setup opencode failed (exit %d):\n%s", r.code, r.stderr)
			}
			if got, err := config.LoadModelPref(
				s.fakeHome,
				s.env.BaseURL,
				"opencode",
			); err != nil ||
				got != "" {
				// --yes does not persist a manual override; launch uses SonnetOrFirst.
				t.Errorf("LoadModelPref = %q, %v; want empty on --yes", got, err)
			}
			assertConfiguredToolModel(t, s, "opencode", "deepseek-v4.1-flash-1017", "")

			mr := s.run("models")
			if mr.code != 0 {
				t.Fatalf("models failed (exit %d):\n%s", mr.code, mr.stderr)
			}
			for _, want := range []string{"GLM 5.4", "glm-5.4", "Kimi K3.1 Pro", "kimi-k3.1-pro", "DeepSeek V4.1 Flash 1017", "deepseek-v4.1-flash-1017"} {
				if !strings.Contains(mr.stdout, want) {
					t.Errorf("models stdout missing %q:\n%s", want, mr.stdout)
				}
			}
		},
	)
}

func TestModelsListsAllOpenWeightSlugsWithReviewedNamesAndGroups(t *testing.T) {
	t.Parallel()

	// Realistic /v1/models listing carrying placeholder owned_by="openai" and no display_name:
	// every open-weight chat slug resolves to a reviewed display name and publisher group.
	slugs := []string{
		"deepseek-v4.1-flash-1017",
		"glm-5.3",
		"glm-5.3-flash",
		"glm-5.4",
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
		"qwen3-embedding-8b",
		"qwen3-reranker-8b",
	}
	entries := make([]string, len(slugs))
	for i, id := range slugs {
		entries[i] = `{"id":"` + id + `","object":"model","created":0,"owned_by":"openai"}`
	}
	gw := newCatalogMockGateway(t, catalogGatewayOpts{entries: entries, geoHeader: "eu"})
	s := newCatalogSession(t, gw).loggedIn("sk-open-weight-placeholder-owners")
	mr := s.run("models")
	if mr.code != 0 {
		t.Fatalf("models failed (exit %d):\n%s", mr.code, mr.stderr)
	}
	if strings.Contains(mr.stdout, models.UnknownGroup) {
		t.Errorf("models stdout put open-weight model under %q:\n%s", models.UnknownGroup, mr.stdout)
	}
	sections := map[string][]string{}
	heading := ""
	for _, line := range strings.Split(mr.stdout, "\n") {
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "  ") {
			if heading == "" {
				t.Fatalf("model line %q before any publisher heading:\n%s", line, mr.stdout)
			}
			sections[heading] = append(sections[heading], line)
			continue
		}
		heading = line
	}
	wantByGroup := map[string][][2]string{
		"Alibaba": {
			{"Qwen3 Embedding 8B", "qwen3-embedding-8b"},
			{"Qwen3 Reranker 8B", "qwen3-reranker-8b"},
			{"Qwen3.8 Max", "qwen3.8-max"},
			{"Qwen4 Max", "qwen4-max"},
		},
		"DeepSeek": {
			{"DeepSeek V4.1 Flash 1017", "deepseek-v4.1-flash-1017"},
		},
		"Meta": {
			{"Muse Spark Open", "muse-spark-open"},
		},
		"MiniMax": {
			{"MiniMax M3", "minimax-m3"},
			{"MiniMax M3.1 Flash", "minimax-m3.1-flash"},
		},
		"Moonshot AI": {
			{"Kimi K3", "kimi-k3"},
			{"Kimi K3.1 Pro", "kimi-k3.1-pro"},
		},
		"NVIDIA": {
			{"Nemotron Lightning 3.5 30B A3B", "nemotron-lightning-3.5-30b-a3b"},
		},
		"Paper Instruments": {
			{"Ultramarine 1 Flash", "ultramarine-1-flash"},
		},
		"Tencent": {
			{"HY4 Flash", "hy4-flash"},
		},
		"Thinking Machines": {
			{"Inkling 2 Mini", "inkling-2-mini"},
			{"Inkling 2 Small", "inkling-2-small"},
		},
		"Z.ai": {
			{"GLM 5.3", "glm-5.3"},
			{"GLM 5.3 Flash", "glm-5.3-flash"},
			{"GLM 5.4", "glm-5.4"},
		},
	}
	for group, wantEntries := range wantByGroup {
		lines := sections[group]
		if len(lines) != len(wantEntries) {
			t.Errorf(
				"group %q has %d lines %v, want %d\n%s",
				group,
				len(lines),
				lines,
				len(wantEntries),
				mr.stdout,
			)
			continue
		}
		for i, want := range wantEntries {
			fields := strings.Fields(lines[i])
			gotID := fields[len(fields)-1]
			gotName := strings.Join(fields[:len(fields)-1], " ")
			if gotName != want[0] || gotID != want[1] {
				t.Errorf(
					"group %q row %d = (%q, %q), want (%q, %q)",
					group,
					i,
					gotName,
					gotID,
					want[0],
					want[1],
				)
			}
		}
	}
}

func TestSetupOpenWeightPresetAssignsFastTierWithoutDeepSeek(t *testing.T) {
	t.Parallel()
	gw := newCatalogMockGateway(t, catalogGatewayOpts{entries: openWeightNoDeepSeekEntries})
	s := newCatalogSession(t, gw).stdin("sk-open-weight-no-ds")
	// Bare setup: Beat 1 all tools, Hermes permission y, Beat 2 index 2 (Open-weight preset), Beat 3 no default,
	// Review y.
	s.deps.Prompter = &scriptedPrompter{answers: []string{"all", "y", "2", "n", "y"}}
	r := s.run("setup", "--key-stdin", "--plain")
	if r.code != 0 {
		t.Fatalf("bare setup failed (exit %d):\n%s", r.code, r.stderr)
	}
	cfg := readJSON(t, filepath.Join(s.fakeHome, claude.SettingsFile))
	if got := cfg["model"]; got != "kimi-k3.1-pro" {
		t.Errorf("claude model = %v, want kimi-k3.1-pro", got)
	}
	envMap, _ := cfg["env"].(map[string]any)
	if got := envMap["ANTHROPIC_DEFAULT_HAIKU_MODEL"]; got != "glm-5.3-flash[1m]" {
		t.Errorf("claude haiku = %v, want glm-5.3-flash[1m]", got)
	}
}
