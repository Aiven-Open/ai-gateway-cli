// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/claude"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/codex"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/opencode"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

const shownProject = "0f8fad5b-d9cb-469f-a165-70867728950e"

// signInJWT is shaped like an identity provider's access token: base64url header, payload and signature. It is built
// here, not written out, so secret scanners do not read the fixture as a leaked token.
var signInJWT = func() string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc(
		[]byte(`{"alg":"RS256","typ":"JWT"}`),
	) + "." + enc(
		[]byte(`{"sub":"user"}`),
	) + "." + enc(
		[]byte("signature"),
	)
}()

// A setup preview must show which project a tool selects, so X-Aiven-Project and its UUID stay visible where a headers
// field would otherwise hide every value; every other header value, and a selector holding anything but one UUID,
// stays hidden.
func TestPreviewShowsTheProjectSelectorAndHidesOtherHeaders(t *testing.T) {
	t.Parallel()
	kept := []string{
		`"headers": {"X-Aiven-Project": "` + shownProject + `"}`,
		`"headers": {"x-aiven-project": "` + strings.ToUpper(shownProject) + `"}`,
		`"ANTHROPIC_CUSTOM_HEADERS": "X-Aiven-Project: ` + shownProject + `"`,
		`ANTHROPIC_CUSTOM_HEADERS = "X-Aiven-Project: ` + shownProject + `"`,
		`http_headers = { "X-Aiven-Project" = "` + shownProject + `" }`,
		`model_providers.aiven.http_headers.X-Aiven-Project = "` + shownProject + `"`,
		`model_providers.aiven.http_headers."X-Aiven-Project" = "` + shownProject + `"`,
	}
	for _, line := range kept {
		if got := newRedactor(harness.ProjectSelector).redact(line); got != line {
			t.Errorf("redact(%s) = %s, want it unchanged", line, got)
		}
	}
	hidden := map[string]string{
		`"headers": {"Authorization": "Bearer opaque-value"}`:                           "opaque-value",
		`"headers": {"x-api-key": "` + shownProject + `"}`:                              shownProject,
		`"headers": {"X-Aiven-Project": "not-a-project"}`:                               "not-a-project",
		`"ANTHROPIC_CUSTOM_HEADERS": "X-Aiven-Project: ` + shownProject + `\nX-Key: k"`: shownProject,
		`"ANTHROPIC_CUSTOM_HEADERS": "Authorization: Bearer ` + shownProject + `"`:      shownProject,
		`http_headers = { "Authorization" = "Bearer opaque-value" }`:                    "opaque-value",
		`model_providers.aiven.http_headers.x-api-key = "` + shownProject + `"`:         shownProject,
		`"model": "` + signInJWT + `"`:                                                  signInJWT,
		`token_command = "printf ` + signInJWT + `"`:                                    signInJWT,
	}
	for line, secret := range hidden {
		if got := newRedactor(harness.ProjectSelector).redact(line); strings.Contains(got, secret) {
			t.Errorf("redact(%s) = %s, want %q hidden", line, got, secret)
		}
	}
}

// The selector's UUID is only shown while nothing else in the diff hides the same text, or keeping it would give the
// hidden value away.
func TestPreviewHidesTheProjectSelectorWhenItsIDIsHiddenElsewhere(t *testing.T) {
	t.Parallel()
	text := `"api_key": "` + shownProject + `"` + "\n" +
		`"headers": {"X-Aiven-Project": "` + shownProject + `"}`
	if got := newRedactor(harness.ProjectSelector).redact(text); strings.Contains(got, shownProject) {
		t.Errorf("redact(%s) = %s, want the id hidden on both lines", text, got)
	}
	// The preview's first pass records what the second hides, so the order of the lines does not matter.
	for _, path := range []string{"settings.json", "config.yaml"} {
		data := `{"headers": {"X-Aiven-Project": "` + shownProject + `"}, "api_key": "` + shownProject + `"}`
		if path == "config.yaml" {
			data = "headers:\n  X-Aiven-Project: " + shownProject + "\napi_key: " + shownProject + "\n"
		}
		_, got := shown(
			harness.File{Path: path, Data: []byte(data), Reference: harness.ProjectSelector},
			nil,
			nil,
		)
		if strings.Contains(got, shownProject) {
			t.Errorf("%s: shown(%s) = %s, want the id hidden on both lines", path, data, got)
		}
	}
	data := `{"headers": {"X-Aiven-Project": "` + shownProject + `", "Authorization": "Bearer x"}}`
	if _, got := shown(
		harness.File{Path: "settings.json", Data: []byte(data), Reference: harness.ProjectSelector},
		nil,
		nil,
	); !strings.Contains(
		got, `"X-Aiven-Project": "`+shownProject+`"`,
	) ||
		strings.Contains(got, "Bearer x") {
		t.Errorf("shown(%s) = %s, want the project shown and the authorization hidden", data, got)
	}
}

func TestPreviewShowsTheProjectSelectorInYAML(t *testing.T) {
	t.Parallel()
	kept := "headers:\n  X-Aiven-Project: " + shownProject + "\n"
	if got := newRedactor(harness.ProjectSelector).yaml(kept); got != kept {
		t.Errorf("yaml(%q) = %q, want it unchanged", kept, got)
	}
	for _, text := range []string{
		"headers:\n  Authorization: Bearer opaque-value\n",
		"headers:\n  x-api-key: opaque-value\n",
		"headers:\n  X-Custom: opaque-value\n",
		"headers:\n  X-Aiven-Project: opaque-value\n",
		"headers: {X-Custom: opaque-value}\n",
		"headers:\n  nested:\n    X-Aiven-Project: opaque-value\n",
	} {
		if got := newRedactor(harness.ProjectSelector).yaml(text); strings.Contains(got, "opaque-value") {
			t.Errorf("yaml(%q) = %q, want the value hidden", text, got)
		}
	}
	both := "headers:\n  X-Aiven-Project: " + shownProject + "\n  Authorization: Bearer opaque-value\n"
	got := newRedactor(harness.ProjectSelector).yaml(both)
	if !strings.Contains(got, "X-Aiven-Project: "+shownProject) ||
		strings.Contains(got, "opaque-value") {
		t.Errorf("yaml(%q) = %q, want the project shown and the authorization hidden", both, got)
	}
}

// The selector exception belongs to the file and to the header itself: a file whose Reference does not accept it, a
// sibling header holding the selector's text, a selector under a credential name other than headers, and one nested
// deeper than the headers container all stay hidden.
func TestPreviewKeepsTheProjectSelectorOnlyWhereTheFileAndHeaderAllowIt(t *testing.T) {
	t.Parallel()
	kept := []string{
		`"headers": {"X-Aiven-Project": "` + shownProject + `"}`,
		`"ANTHROPIC_CUSTOM_HEADERS": "X-Aiven-Project: ` + shownProject + `"`,
		`model_providers.aiven.http_headers.X-Aiven-Project = "` + shownProject + `"`,
	}
	for _, line := range kept {
		for name, reference := range map[string]func(string, string) bool{
			"no Reference":       nil,
			"OpenCode Reference": opencode.Reference,
		} {
			if got := newRedactor(reference).redact(line); strings.Contains(got, shownProject) {
				t.Errorf("%s: redact(%s) = %s, want the id hidden", name, line, got)
			}
		}
	}
	for _, line := range []string{
		`"headers": {"X-Other": "X-Aiven-Project: ` + shownProject + `"}`,
		`http_headers = { "X-Other" = "X-Aiven-Project: ` + shownProject + `" }`,
		`"api_key": {"X-Aiven-Project": "` + shownProject + `"}`,
		`"headers": {"X-Aiven-Project": ["` + shownProject + `"]}`,
		`"headers": {"nested": {"X-Aiven-Project": "` + shownProject + `"}}`,
		`"headers": ["X-Aiven-Project", "` + shownProject + `"]`,
		`model_providers.aiven.api_key.X-Aiven-Project = "` + shownProject + `"`,
	} {
		if got := newRedactor(harness.ProjectSelector).redact(line); strings.Contains(got, shownProject) {
			t.Errorf("redact(%s) = %s, want the id hidden", line, got)
		}
	}
	for _, text := range []string{
		"headers:\n  X-Aiven-Project: " + shownProject + "\n",
	} {
		if got := newRedactor(nil).yaml(text); strings.Contains(got, shownProject) {
			t.Errorf("no Reference: yaml(%q) = %q, want the id hidden", text, got)
		}
	}
	for _, text := range []string{
		"headers:\n  X-Other: 'X-Aiven-Project: " + shownProject + "'\n",
		"auth:\n  X-Aiven-Project: " + shownProject + "\n",
		"headers:\n  nested:\n    X-Aiven-Project: " + shownProject + "\n",
	} {
		if got := newRedactor(harness.ProjectSelector).yaml(text); strings.Contains(got, shownProject) {
			t.Errorf("yaml(%q) = %q, want the id hidden", text, got)
		}
	}
}

// A YAML preview records both sides before rendering either, so an id the new side hides as a credential is hidden
// on the old side's selector too, and the other way round.
func TestYAMLPreviewHidesTheSelectorWhenEitherSideHidesItsID(t *testing.T) {
	t.Parallel()
	header := "headers:\n  X-Aiven-Project: " + shownProject + "\n"
	leaked := header + "api_key: " + shownProject + "\n"
	for name, sides := range map[string][2]string{
		"hidden on the new side": {header, leaked},
		"hidden on the old side": {leaked, header},
	} {
		f := harness.File{Path: "config.yaml", Data: []byte(sides[1]), Reference: harness.ProjectSelector}
		old, data := shown(f, []byte(sides[0]), nil)
		if strings.Contains(old, shownProject) || strings.Contains(data, shownProject) ||
			strings.Contains(old+data, `\x00`) || !strings.Contains(old+data, `"<redacted `) {
			t.Errorf("%s: old %q, new %q, want the id hidden on both", name, old, data)
		}
	}
	f := harness.File{Path: "config.yaml", Data: []byte(header), Reference: harness.ProjectSelector}
	if old, data := shown(f, []byte(header), nil); old != header || data != header {
		t.Errorf("selector on both sides: old %q, new %q, want both unchanged", old, data)
	}
}

// A TOML table named like a credential, as Codex's http_headers, holds credential fields: below its header the
// selector is kept only where the file accepts it, and every other value is hidden, up to the next table.
func TestTOMLPreviewScopesValuesToTheirTable(t *testing.T) {
	t.Parallel()
	const custom = "opaque-header-value"
	text := "[model_providers.aiven]\nname = \"Aiven\"\n\n" +
		"[model_providers.aiven.http_headers]\n" +
		"X-Aiven-Project = \"" + shownProject + "\"\n" +
		"\"X-Custom\" = \"" + custom + "\"\n" +
		"X-Count = 42 # " + custom + "\n" +
		"X-List = [\"" + custom + "\"]\n\n" +
		"[tui]\ntheme = \"dark\"\n"
	for name, tc := range map[string]struct {
		reference func(string, string) bool
		wantID    bool
	}{
		"without the file's opt-in": {nil, false},
		"with the file's opt-in":    {harness.ProjectSelector, true},
	} {
		f := harness.File{Path: "config.toml", Data: []byte(text), Reference: tc.reference}
		_, got := shown(f, nil, nil)
		if strings.Contains(got, shownProject) != tc.wantID {
			t.Errorf("%s: project shown = %t, want %t:\n%s", name, !tc.wantID, tc.wantID, got)
		}
		if strings.Contains(got, custom) || strings.Contains(got, "= 42") {
			t.Errorf("%s: another header value shown:\n%s", name, got)
		}
		if !strings.Contains(got, `name = "Aiven"`) || !strings.Contains(got, `theme = "dark"`) {
			t.Errorf("%s: values outside the headers table hidden:\n%s", name, got)
		}
	}
	// A file written on Windows ends its lines with CRLF, which must not end a table's scope on either side.
	crlf := strings.ReplaceAll(text, "\n", "\r\n")
	for name, reference := range map[string]func(string, string) bool{
		"CRLF without the file's opt-in": nil,
		"CRLF with the file's opt-in":    harness.ProjectSelector,
	} {
		f := harness.File{Path: "config.toml", Data: []byte(crlf), Reference: reference}
		old, data := shown(f, []byte(crlf), nil)
		for side, got := range map[string]string{"old": old, "new": data} {
			if strings.Contains(got, custom) || strings.Contains(got, "= 42") {
				t.Errorf("%s: another header value shown on the %s side:\n%s", name, side, got)
			}
			if strings.Contains(got, shownProject) != (reference != nil) {
				t.Errorf("%s: project shown on the %s side = %t:\n%s", name, side, reference == nil, got)
			}
			if !strings.Contains(got, `theme = "dark"`) {
				t.Errorf("%s: values outside the headers table hidden on the %s side:\n%s", name, side, got)
			}
		}
	}
	// The same text in a file that is not TOML has no tables.
	f := harness.File{Path: "settings.json", Data: []byte(text), Reference: harness.ProjectSelector}
	if _, got := shown(f, nil, nil); !strings.Contains(got, custom) {
		t.Errorf("non-TOML file read as TOML:\n%s", got)
	}
}

// Codex's auth table is named like a credential, but the command and arguments the launcher writes there say how Codex
// gets a key, so its preview shows them.
func TestTOMLPreviewShowsTheCodexAuthCommand(t *testing.T) {
	t.Parallel()
	const origin = "https://gateway.example"
	plan, err := codex.Setup(harness.Input{
		Table: []models.Model{{Alias: "gpt-sol"}}, BaseURL: origin, UserHome: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	command, args := creds.Command(origin, runtime.GOOS)
	for _, f := range plan.Files {
		_, got := shown(f, nil, nil)
		if !strings.Contains(got, "command = '"+command+"'") || strings.Contains(got, "<redacted") ||
			!strings.Contains(got, "'"+args[0]+"'") {
			t.Errorf("%s preview hides the auth command:\n%s", f.Path, got)
		}
	}
}

// A Claude Code setup preview for a sign-in profile shows the token command, its TTL and the pinned project, none of
// which is a credential, and still hides a key the user's own settings hold.
func TestPreviewShowsTheClaudeSignInWiring(t *testing.T) {
	t.Parallel()
	in := claude.Input{
		Table: []models.Model{
			{Alias: "claude-sonnet"},
		},
		BaseURL:  "https://gateway.example",
		UserHome: t.TempDir(),
		IdP: &harness.IdP{
			Profile:   "work",
			ProjectID: shownProject,
			Command:   "/opt/my tools/aiven-ai-gateway",
			Gateway:   "https://gateway.example",
		},
	}
	plan, err := claude.Setup(in)
	if err != nil {
		t.Fatal(err)
	}
	helper, err := in.IdP.CommandLine(runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}
	f := plan.Files[0]
	old, got := shown(f, []byte(`{"env":{"OTHER_API_KEY":"sk-user-own-secret-1"}}`), nil)
	for _, want := range []string{
		`"apiKeyHelper": ` + strconv.Quote(helper),
		`"CLAUDE_CODE_API_KEY_HELPER_TTL_MS": "240000"`,
		`"ANTHROPIC_CUSTOM_HEADERS": "X-Aiven-Project: ` + shownProject + `"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("preview lacks %s:\n%s", want, got)
		}
	}
	if strings.Contains(old+got, "sk-user-own-secret-1") {
		t.Errorf("preview shows the user's key:\n%s\n%s", old, got)
	}
}

// Values are compared decoded, so an id hidden on one side as an escaped JSON string hides the selector holding the
// same id on the other side.
func TestPreviewHidesTheSelectorWhenTheOtherSideHidesItsIDEscaped(t *testing.T) {
	t.Parallel()
	escaped := strings.ReplaceAll(shownProject, "-", `\u002d`)
	selector := `{"headers":{"X-Aiven-Project":"` + shownProject + `"}}`
	leaked := `{"api_key":"` + escaped + `"}`
	for name, sides := range map[string][2]string{
		"escaped on the new side": {selector, leaked},
		"escaped on the old side": {leaked, selector},
	} {
		f := harness.File{
			Path:      "settings.json",
			Data:      []byte(sides[1]),
			Reference: harness.ProjectSelector,
		}
		old, data := shown(f, []byte(sides[0]), nil)
		if strings.Contains(old+data, shownProject) || strings.Contains(old+data, escaped) {
			t.Errorf("%s: old %q, new %q, want the id hidden in both spellings", name, old, data)
		}
		if !strings.Contains(old, "<redacted 1>") || !strings.Contains(data, "<redacted 1>") {
			t.Errorf("%s: old %q, new %q, want one placeholder for the one value", name, old, data)
		}
	}
}

// Messages for stderr hide a sign-in token whatever surrounds it.
func TestScrubHidesSignInTokens(t *testing.T) {
	t.Parallel()
	for _, msg := range []string{
		signInJWT,
		"token helper failed: " + signInJWT + " was refused",
		"Bearer " + signInJWT,
		`{"access_token":"` + signInJWT + `"}`,
		"helper failed: \x1b[31m" + signInJWT + "\x1b[0m",
	} {
		if got := scrub(msg); strings.Contains(got, signInJWT) || !strings.Contains(got, "[redacted]") {
			t.Errorf("scrub(%q) = %q, want the token replaced", msg, got)
		}
	}
	// A header that is not encoded as {" does not start eyJ, and is still a JWT.
	enc := base64.RawURLEncoding.EncodeToString
	payload, signature := enc([]byte(`{"sub":"user"}`)), enc([]byte("signature"))
	for _, header := range []string{`{ "alg": "RS256" }`, "{\n  \"alg\": \"RS256\"\n}", ` {"alg":"RS256"}`} {
		tok := enc([]byte(header)) + "." + payload + "." + signature
		msg := "helper failed: " + tok + "."
		if got := scrub(msg); strings.Contains(got, payload) || strings.Contains(got, signature) ||
			got != "helper failed: [redacted]." {
			t.Errorf("scrub(%q) = %q, want the token replaced", msg, got)
		}
	}
	for _, msg := range []string{"GET https://api.example.com/v1.2.3 failed", "version 1.27.4"} {
		if got := scrub(msg); got != msg {
			t.Errorf("scrub(%q) = %q, want it unchanged", msg, got)
		}
	}
}

// Control, bidi and CSI sequences embedded inside credentials in non-secret config fields must not
// reconstruct a raw secret on either side of a rendered unified diff when shown() and ui.block() run.
func TestRenderedDiffNormalizesBeforeFinalCredentialRedaction(t *testing.T) {
	t.Parallel()
	enc := base64.RawURLEncoding.EncodeToString
	nonEyJHeader := enc([]byte(`{ "alg": "RS256" }`))
	jwtClaims := enc([]byte(`{"sub":"alice"}`))
	jwtFull := nonEyJHeader + "." + jwtClaims + ".signature123456"

	cases := []struct {
		name      string
		split     string
		forbidden string
	}{
		{
			name:      "nul inside sk key",
			split:     "sk-12345\x0067890abcdef",
			forbidden: "sk-1234567890abcdef",
		},
		{
			name:      "cr inside AVNS key",
			split:     "AVNS_\rsecretkey123456",
			forbidden: "AVNS" + "_secretkey123456",
		},
		{
			name:      "bidi override inside non-eyJ JWT",
			split:     nonEyJHeader[:4] + "\u202e" + nonEyJHeader[4:] + "." + jwtClaims + ".signature123456",
			forbidden: jwtFull,
		},
		{
			name:      "csi inside sk key",
			split:     "sk-1234\x1b[31m567890abcdef\x1b[0m",
			forbidden: "sk-1234567890abcdef",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			oldCfg := "{\n  \"note\": \"" + tc.split + "\",\n  \"api_key\": \"raw-field-secret\"\n}\n"
			newCfg := "{\n  \"label\": \"" + tc.split + "\",\n  \"api_key\": \"raw-field-secret\"\n}\n"
			path := filepath.Join(t.TempDir(), "settings.json")
			if err := os.WriteFile(path, []byte(oldCfg), 0o600); err != nil {
				t.Fatal(err)
			}
			f := harness.File{
				Path:   path,
				Data:   []byte(newCfg),
				Before: []byte(oldCfg),
			}
			_, diff, err := changes([]harness.File{f}, nil, backupNames{}, true)
			if err != nil {
				t.Fatalf("changes: %v", err)
			}
			var rendered bytes.Buffer
			p := newPresenter(config.Env{}, Deps{Stderr: &rendered}, true)
			if err := showChanges(p, []pendingPreview{{
				target: &setupTarget{out: &targetOutcome{tool: "claude"}},
				files:  []harness.File{f},
				write:  []harness.File{f},
			}}, nil); err != nil {
				t.Fatalf("showChanges: %v", err)
			}
			for label, out := range map[string]string{"diff": diff, "rendered": rendered.String()} {
				if strings.Contains(out, tc.forbidden) {
					t.Errorf("%s reconstructed secret %q:\n%s", label, tc.forbidden, out)
				}
				if strings.Contains(out, "raw-field-secret") {
					t.Errorf("%s leaked structural api_key value:\n%s", label, out)
				}
				if !strings.Contains(out, "-  \"note\": \"<redacted ") ||
					!strings.Contains(out, "+  \"label\": \"<redacted ") {
					t.Errorf("%s did not redact both old and new sides:\n%s", label, out)
				}
			}
		})
	}
}
