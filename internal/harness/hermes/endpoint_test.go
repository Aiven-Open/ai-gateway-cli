// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package hermes_test

import (
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes"
)

// Setup plans the key helper for the route Hermes resolves for providers.aiven: a managed or env-expanded endpoint
// pointing elsewhere is refused before any write, while an absent provider or a stale literal route matching the
// user's file is replaced with the canonical pair.
func TestHermesEndpoint(t *testing.T) {
	matching := "providers:\n  aiven:\n    api: " + baseURL + "/v1\n"
	for name, tc := range map[string]struct {
		raw, providers, want string
	}{
		"clean first install": {providers: "{}"},
		"missing provider": {
			raw:       "providers:\n  local:\n    api: http://localhost:8080/v1\n",
			providers: "{}",
		},
		"null provider": {providers: `{"aiven":null}`},
		"matching route": {
			raw:       matching,
			providers: `{"aiven":{"api":"` + baseURL + `/v1"}}`,
		},
		"replaces literal route from user file": {
			raw:       "providers:\n  aiven:\n    api: https://old.example/v1\n",
			providers: `{"aiven":{"api":"https://old.example/v1"}}`,
		},
		"replaces literal base_url from user file": {
			raw:       "providers:\n  aiven:\n    base_url: https://old.example/v1\n",
			providers: `{"aiven":{"base_url":"https://old.example/v1"}}`,
		},
		"managed foreign api": {
			raw:       matching,
			providers: `{"aiven":{"api":"https://other.example/v1"}}`,
			want:      "differs from the file",
		},
		"managed foreign api with no raw entry": {
			providers: `{"aiven":{"api":"https://other.example/v1"}}`,
			want:      "differs from the file",
		},
		"env expanded foreign api": {
			raw:       "providers:\n  aiven:\n    api: ${OLD_GATEWAY}\n",
			providers: `{"aiven":{"api":"https://other.example/v1"}}`,
			want:      "differs from the file",
		},
		"conflicting url": {
			raw:       matching,
			providers: `{"aiven":{"api":"` + baseURL + `/v1","url":"https://other.example/v1"}}`,
			want:      "differs from the file",
		},
		"conflicting base_url": {
			raw:       matching,
			providers: `{"aiven":{"api":"` + baseURL + `/v1","base_url":"https://other.example/v1"}}`,
			want:      "differs from the file",
		},
		"malformed api": {
			providers: `{"aiven":{"api":7}}`,
			want:      "providers.aiven.api is not a URL",
		},
		"non-table provider": {
			providers: `{"aiven":7}`,
			want:      "providers.aiven is not a table",
		},
	} {
		t.Run(name, func(t *testing.T) {
			in := input(t)
			path := configPath(in.UserHome)
			if tc.raw != "" {
				write(t, path, tc.raw)
			}
			answer(t, path, map[string]string{"providers": tc.providers})
			plan, err := hermes.Setup(in)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) ||
					!strings.Contains(err.Error(), path) {
					t.Fatalf("plan = %+v, err = %v, want %q naming %s", plan, err, tc.want, path)
				}
				if len(plan.Files) != 0 || plan.Argv != nil || plan.Env != nil {
					t.Errorf("refused setup returned a plan: %+v", plan)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Files) != 1 || plan.Files[0].Path != path {
				t.Fatalf("plan = %+v", plan)
			}
			if got := decode(t, plan.Files[0]).Providers["aiven"]; got.API != baseURL+"/v1" ||
				got.KeyCmd != hermes.APIKey(baseURL) {
				t.Errorf(
					"aiven = %+v, want api %q and key_cmd %q",
					got,
					baseURL+"/v1",
					hermes.APIKey(baseURL),
				)
			}
		})
	}
}
