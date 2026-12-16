// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package hermes_test

import (
	"encoding/json"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes"
)

// gatewayAnswer is a resolved providers.aiven entry a passing Ready accepts. set is the ssl_verify value the
// resolved settings carry; a nil set leaves the key out.
func gatewayAnswer(t *testing.T, set *any) map[string]any {
	t.Helper()
	e := map[string]any{
		"api":       baseURL + "/v1",
		"transport": "chat_completions",
		"key_cmd":   hermes.APIKey(baseURL),
		"models":    map[string]any{"glm": map[string]any{}},
	}
	if set != nil {
		e["ssl_verify"] = *set
	}
	return e
}

// jsonAnswer is what Hermes prints for a section it resolves to value.
func jsonAnswer(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}

func tlsValue(value any) *any { return &value }

const (
	directTLS = "providers.aiven sets ssl_verify to something other than true; Hermes would not verify " +
		"the gateway's certificate; set it to true or remove it, then retry"
	siblingTLS = "providers.corp sets ssl_verify to something other than true on the gateway endpoint; " +
		"Hermes would not verify its certificate; set it to true or remove it, then retry"
	legacyTLS = "a custom_providers entry sets ssl_verify to something other than true on the gateway " +
		"endpoint; Hermes would not verify its certificate; set it to true or remove it, then retry"
)

// Certificate verification is read from the settings Hermes resolves, not from the file, and a matching entry
// beside providers.aiven can turn it off even when providers.aiven verifies, so both Setup and Ready refuse any
// such match. Absent or boolean true values leave verification on.
func TestHermesTLS(t *testing.T) {
	for name, tc := range map[string]struct {
		ssl      *any
		siblings map[string]map[string]any
		legacy   string
		want     string
	}{
		"resolved false":  {ssl: tlsValue(false), want: directTLS},
		"resolved null":   {ssl: tlsValue(nil), want: directTLS},
		"resolved string": {ssl: tlsValue("true"), want: directTLS},
		"resolved true":   {ssl: tlsValue(true)},
		"resolved absent": {},
		"sibling with uppercase host, default port and trailing slash": {
			ssl: tlsValue(true),
			siblings: map[string]map[string]any{
				"corp": {"base_url": "HTTPS://GATEWAY.EXAMPLE:443/v1/", "ssl_verify": false},
			},
			want: siblingTLS,
		},
		"sibling in api field": {
			ssl: tlsValue(true),
			siblings: map[string]map[string]any{
				"corp": {"api": baseURL + "/v1", "ssl_verify": false},
			},
			want: siblingTLS,
		},
		"sibling with invalid first route": {
			ssl: tlsValue(true),
			siblings: map[string]map[string]any{
				"corp": {"base_url": "not a url", "api": baseURL + "/v1", "ssl_verify": false},
			},
			want: siblingTLS,
		},
		"sibling on another route": {
			ssl: tlsValue(true),
			siblings: map[string]map[string]any{
				"corp": {"base_url": "https://other.example/v1", "ssl_verify": false},
			},
		},
		"sibling that verifies": {
			ssl: tlsValue(true),
			siblings: map[string]map[string]any{
				"corp": {"base_url": baseURL + "/v1", "ssl_verify": true},
			},
		},
		"legacy match": {
			ssl:    tlsValue(true),
			legacy: `[{"name":"corp","base_url":"https://gateway.example/v1","ssl_verify":false}]`,
			want:   legacyTLS,
		},
		"legacy on another route": {
			ssl:    tlsValue(true),
			legacy: `[{"name":"corp","base_url":"https://other.example/v1","ssl_verify":false}]`,
		},
		"legacy string": {
			ssl:    tlsValue(true),
			legacy: `"corp"`,
			want:   "hermes config get custom_providers printed an unsupported JSON string",
		},
		"legacy object": {
			ssl:    tlsValue(true),
			legacy: `{}`,
			want:   "hermes config get custom_providers printed an unsupported JSON object",
		},
		"legacy null": {
			ssl:    tlsValue(true),
			legacy: "null",
			want:   "hermes config get custom_providers printed an unsupported JSON null",
		},
		"legacy empty list": {ssl: tlsValue(true), legacy: "[]"},
	} {
		t.Run(name, func(t *testing.T) {
			in := input(t)
			path := configPath(in.UserHome)
			// The file says true; only what Hermes resolves counts.
			write(t, path, "providers:\n  aiven:\n    ssl_verify: true\n")
			providers := map[string]any{"aiven": gatewayAnswer(t, tc.ssl)}
			for key, entry := range tc.siblings {
				providers[key] = entry
			}
			sections := map[string]string{"providers": jsonAnswer(t, providers)}
			if tc.legacy != "" {
				sections["custom_providers"] = tc.legacy + "\n"
			}
			answer(t, path, sections)
			_, setupErr := hermes.Setup(in)
			ready, readyErr := hermes.Ready(in.UserHome, baseURL)
			for _, err := range []error{setupErr, readyErr} {
				if tc.want == "" && err != nil {
					t.Errorf("err = %v, want the settings accepted", err)
				}
				if tc.want != "" && (err == nil || err.Error() != path+": "+tc.want) {
					t.Errorf("err = %v, want %q", err, path+": "+tc.want)
				}
			}
			if tc.want == "" && ready {
				t.Error("Ready wanted the gateway key from the environment")
			}
		})
	}
}
