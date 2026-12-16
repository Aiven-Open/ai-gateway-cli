// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package hermes_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes"
)

// Hermes seeds its credential pool from a custom model's inline key before it runs key_cmd, so setup would test the
// gateway while the launched session uses the model's account. Both setup modes and ready refuse it.
func TestHermesModelSeed(t *testing.T) {
	helper, err := json.Marshal(hermes.APIKey(baseURL))
	if err != nil {
		t.Fatal(err)
	}
	ready := `{"aiven":{"api":"` + baseURL + `/v1","key_cmd":` + string(
		helper,
	) + `,"models":{"glm":{}}}}`
	seeded := func(model string) string {
		return `{"provider":"custom","base_url":"` + baseURL + `/v1",` + model + `}`
	}
	const (
		apiKeySecret  = "sk-synthetic-api-key"
		apiSecret     = "sk-synthetic-api"
		emptySecret   = "sk-synthetic-empty"
		normalSecret  = "sk-synthetic-normalized"
		paddedSecret  = "sk-synthetic-padded"
		slashSecret   = "sk-synthetic-slash"
		managedSecret = "sk-synthetic-managed"
		poolSecret    = "sk-synthetic-pool"
		unrelated     = "sk-synthetic-unrelated"
	)
	sentinels := []string{
		apiKeySecret,
		apiSecret,
		emptySecret,
		normalSecret,
		paddedSecret,
		slashSecret,
		managedSecret,
		poolSecret,
		unrelated,
	}
	for name, tc := range map[string]struct {
		providers string
		raw       string
		pool      string
		model     string
		want      string
	}{
		"api key": {
			providers: ready,
			model:     seeded(`"api_key":"` + apiKeySecret + `"`),
			want:      "model.api_key",
		},
		"api": {
			providers: ready,
			model:     seeded(`"api":"` + apiSecret + `"`),
			want:      "model.api",
		},
		"api after blank api key": {
			providers: ready,
			model:     seeded(`"api_key":"  ","api":"` + emptySecret + `"`),
			want:      "model.api",
		},
		"padded endpoint": {
			providers: ready,
			model: `{"provider":"custom","base_url":" ` + baseURL + `/v1 ",` +
				`"api_key":"` + paddedSecret + `"}`,
			want: "model.api_key",
		},
		"repeated trailing slash": {
			providers: ready,
			model: `{"provider":"custom","base_url":"` + baseURL + `/v1//",` +
				`"api_key":"` + slashSecret + `"}`,
			want: "model.api_key",
		},
		"normalized endpoint": {
			providers: ready,
			model: `{"provider":"custom","base_url":"HTTPS://Gateway.Example:443/v1/",` +
				`"api_key":"` + normalSecret + `"}`,
			want: "model.api_key",
		},
		"managed model over clean file": {
			providers: ready,
			raw:       "model:\n  provider: openrouter\n",
			model:     seeded(`"api_key":"` + managedSecret + `"`),
			want:      "model.api_key",
		},
		"empty credential pool": {
			providers: ready,
			pool:      `{"credential_pool":{}}`,
			model:     seeded(`"api_key":"` + poolSecret + `"`),
			want:      "model.api_key",
		},
		"unrelated endpoint": {
			providers: ready,
			model: `{"provider":"custom","base_url":"https://other.example/v1",` +
				`"api_key":"` + unrelated + `"}`,
		},
		"unrelated provider": {
			providers: ready,
			model: `{"provider":"openrouter","base_url":"` + baseURL + `/v1",` +
				`"api_key":"` + unrelated + `"}`,
		},
		"no credential": {
			providers: ready,
			model:     `{"provider":"custom","base_url":"` + baseURL + `/v1"}`,
		},
		"blank credential": {
			providers: ready,
			model:     seeded(`"api_key":"  "`),
		},
		"malformed base url": {
			providers: ready,
			model:     `{"provider":"custom","base_url":7,"api_key":"` + unrelated + `"}`,
			want:      "model.base_url is not a URL",
		},
		"malformed api key": {
			providers: ready,
			model:     `{"provider":"custom","base_url":"` + baseURL + `/v1","api_key":7}`,
			want:      "model.api_key is not a credential",
		},
		"unrelated provider keeps its malformed key": {
			providers: ready,
			model:     `{"provider":"openrouter","base_url":"` + baseURL + `/v1","api_key":7}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			calls := map[string]func() error{
				"setup": func() error {
					in := input(t)
					return setupErr(t, in, tc.raw, tc.pool, tc.providers, tc.model)
				},
				"setup with a default": func() error {
					in := input(t)
					in.Default = true
					return setupErr(t, in, tc.raw, tc.pool, tc.providers, tc.model)
				},
				"ready": func() error {
					home := t.TempDir()
					path := configPath(home)
					if tc.raw != "" {
						write(t, path, tc.raw)
					}
					if tc.pool != "" {
						write(t, filepath.Join(filepath.Dir(path), "auth.json"), tc.pool)
					}
					answer(t, path, map[string]string{"providers": tc.providers, "model": tc.model})
					_, err := hermes.Ready(home, baseURL)
					return err
				},
			}
			for call, run := range calls {
				err := run()
				if tc.want == "" {
					if err != nil {
						t.Errorf("%s: err = %v, want success", call, err)
					}
					continue
				}
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("%s: err = %v, want %q", call, err, tc.want)
				}
				for _, secret := range sentinels {
					if strings.Contains(err.Error(), secret) {
						t.Errorf("%s: err = %v prints a credential", call, err)
					}
				}
			}
		})
	}
}

// setupErr runs Setup for one case, with Hermes answering the given resolved sections.
func setupErr(t *testing.T, in harness.Input, raw, pool, providers, model string) error {
	t.Helper()
	path := configPath(in.UserHome)
	if raw != "" {
		write(t, path, raw)
	}
	if pool != "" {
		write(t, filepath.Join(filepath.Dir(path), "auth.json"), pool)
	}
	answer(t, path, map[string]string{"providers": providers, "model": model})
	_, err := hermes.Setup(in)
	return err
}
