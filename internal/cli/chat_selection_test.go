// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
)

// Each typed non-chat entry the gateway lists, with the type it refuses on the chat endpoints.
var nonChatEntries = []struct{ alias, kind string }{
	{"a-vectorizer", "embedding"},
	{"b-sorter", "rerank"},
	{"c-rules", "decision"},
}

func nonChatEntry(alias, kind string) string {
	return `{"id":"` + alias + `","type":"` + kind + `","owned_by":"Alibaba"}`
}

const customChatEntry = `{"id":"z-custom-chat","type":"chat","owned_by":"Alibaba"}`

// The models command is inventory: it lists every granted model, even a key that grants no chat model.
func TestModelsListsAKeyThatGrantsOnlyNonChatModels(t *testing.T) {
	t.Parallel()

	var entries []string
	for _, e := range nonChatEntries {
		entries = append(entries, nonChatEntry(e.alias, e.kind))
	}
	gw := newCatalogMockGateway(t, catalogGatewayOpts{entries: entries})
	result := newCatalogSession(t, gw).loggedIn(keyValid).run("models")
	if result.code != 0 {
		t.Fatalf("models exit = %d, stderr:\n%s", result.code, result.stderr)
	}
	for _, e := range nonChatEntries {
		if !strings.Contains(result.stdout, e.alias) {
			t.Errorf("models omits %s model %q; stdout:\n%s", e.kind, e.alias, result.stdout)
		}
	}
	if probes := gw.recordedProbes(); len(probes) != 0 {
		t.Errorf("models sent chat probes %+v, want none", probes)
	}
}

// A preference saved for Pi that names a granted non-chat model is neither probed nor kept: setup
// falls back to the chat model, and launch does not pass the saved model to Pi.
func TestSavedNonChatPreferenceIsNotUsed(t *testing.T) {
	t.Parallel()

	for _, e := range nonChatEntries {
		t.Run("setup/"+e.kind, func(t *testing.T) {
			t.Parallel()
			gw := newCatalogMockGateway(t, catalogGatewayOpts{
				entries: []string{nonChatEntry(e.alias, e.kind), customChatEntry},
			})
			s := newCatalogSession(t, gw).stdin(keyValid)
			if err := config.SaveModelPrefs(
				s.fakeHome, s.env.BaseURL, map[string]string{"pi": e.alias}, nil,
			); err != nil {
				t.Fatal(err)
			}
			result := s.run("setup", "pi", "--key-stdin", "--yes", "--plain")
			if result.code != 0 {
				t.Fatalf("setup pi exit = %d, stderr:\n%s", result.code, result.stderr)
			}
			probes := gw.recordedProbes()
			if len(probes) == 0 {
				t.Fatal("setup pi sent no probe, want one for z-custom-chat")
			}
			for _, p := range probes {
				if p.model != "z-custom-chat" {
					t.Errorf("setup pi probed %q on %s, want only z-custom-chat", p.model, p.path)
				}
			}
			// The preference stays saved, as an ungranted one does, but setup neither shows nor uses it.
			if strings.Contains(result.stderr, e.alias) ||
				!strings.Contains(result.stderr, "z-custom-chat") {
				t.Errorf("setup pi output names the saved %s model or omits z-custom-chat:\n%s",
					e.kind, result.stderr)
			}
		})
	}

	t.Run("launch", func(t *testing.T) {
		t.Parallel()
		gw := newCatalogMockGateway(t, catalogGatewayOpts{
			entries: []string{nonChatEntry("a-vectorizer", "embedding"), customChatEntry},
		})
		s := newCatalogSession(t, gw).loggedIn(keyValid).configured("pi")
		if err := config.SaveModelPrefs(
			s.fakeHome, s.env.BaseURL, map[string]string{"pi": "a-vectorizer"}, nil,
		); err != nil {
			t.Fatal(err)
		}
		result := s.run("launch", "pi")
		if result.code != 0 || len(s.runner.calls) != 1 {
			t.Fatalf("launch pi exit = %d, calls %+v, stderr:\n%s",
				result.code, s.runner.calls, result.stderr)
		}
		argv := s.runner.calls[0].argv
		if slices.Contains(argv, "aiven/a-vectorizer") || !slices.Contains(argv, "aiven/z-custom-chat") {
			t.Errorf("launch pi argv = %q, want aiven/z-custom-chat and no saved embedding", argv)
		}
	})
}

// The Custom model… picker offers only chat models and refuses a typed non-chat id.
func TestCustomModelPickerOffersOnlyChatModels(t *testing.T) {
	t.Parallel()

	gw := newCatalogMockGateway(t, catalogGatewayOpts{
		entries: []string{nonChatEntry("a-vectorizer", "embedding"), customChatEntry},
	})
	s := newCatalogSession(t, gw).stdin(keyValid)
	// Custom model…, the embedding id (refused), the only listed model, launch-only, approve.
	s.deps.Prompter = &scriptedPrompter{answers: []string{"2", "a-vectorizer", "1", "2", "y"}}
	result := s.run("setup", "opencode", "--key-stdin", "--plain")
	if result.code != 0 {
		t.Fatalf("setup opencode exit = %d, stderr:\n%s", result.code, result.stderr)
	}
	_, picker, found := strings.Cut(result.stderr, "Select a model for OpenCode")
	if !found {
		t.Fatalf("the Custom model… picker was not reached; stderr:\n%s", result.stderr)
	}
	listing, _, _ := strings.Cut(picker, "Choose a number or model id")
	if strings.Contains(listing, "a-vectorizer") {
		t.Errorf("the picker lists the embedding:\n%s", listing)
	}
	if !strings.Contains(picker, "Choose a number or model id from the list.") {
		t.Errorf("the picker accepted the embedding id; stderr:\n%s", result.stderr)
	}
	probes := gw.recordedProbes()
	if len(probes) != 1 || probes[0].model != "z-custom-chat" {
		t.Errorf("probes = %+v, want one for z-custom-chat", probes)
	}
}

// An entry that omits type or sends null or a blank string falls back to its alias, while an
// explicit non-chat or malformed non-string type is refused before any probe or save.
func TestMissingOrBlankCatalogueTypeFallsBackToTheAlias(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, entry string
		chat        bool
	}{
		{"omitted", `{"id":"a-vectorizer","owned_by":"Alibaba"}`, true},
		{"empty", `{"id":"a-vectorizer","owned_by":"Alibaba","type":""}`, true},
		{"null", `{"id":"a-vectorizer","owned_by":"Alibaba","type":null}`, true},
		{"null embedding alias", `{"id":"qwen3-embedding-8b","owned_by":"Alibaba","type":null}`, false},
		{"non-string", `{"id":"a-vectorizer","owned_by":"Alibaba","type":7}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gw := newCatalogMockGateway(t, catalogGatewayOpts{entries: []string{tc.entry}})
			s := newCatalogSession(t, gw).stdin(keyValid)
			result := s.run("setup", "pi", "--key-stdin", "--yes", "--plain")
			_, statErr := os.Stat(s.keyPath())
			probes := gw.recordedProbes()
			if tc.chat {
				if result.code != 0 || len(probes) != 1 || statErr != nil {
					t.Errorf("exit = %d, probes %+v, key saved err %v; want the alias taken for chat\n%s",
						result.code, probes, statErr, result.stderr)
				}
				return
			}
			if result.code == 0 || len(probes) != 0 || !os.IsNotExist(statErr) ||
				!strings.Contains(result.stderr, "the key grants no chat models") {
				t.Errorf("exit = %d, probes %+v, key saved err %v; want a refusal with no probe or save\n%s",
					result.code, probes, statErr, result.stderr)
			}
		})
	}
}

// A Claude Code setting that selects a granted non-chat model is refused, with that reason, before
// any probe or save.
func TestSetupRefusesAClaudeSettingThatSelectsANonChatModel(t *testing.T) {
	t.Parallel()

	gw := newCatalogMockGateway(t, catalogGatewayOpts{entries: []string{
		`{"id":"a-vectorizer","type":"embedding","owned_by":"Anthropic"}`,
		`{"id":"claude-sonnet-5-5","type":"chat","owned_by":"Anthropic"}`,
	}})
	s := newCatalogSession(t, gw).stdin(keyValid)
	writeFile(t, filepath.Join(s.fakeHome, ".claude", "settings.json"), `{"model":"a-vectorizer"}`)
	result := s.run("setup", "claude", "--key-stdin", "--yes", "--plain")
	const refusal = "selects a-vectorizer, which is not a chat model"
	if result.code == 0 || !strings.Contains(result.stderr, refusal) {
		t.Errorf("setup claude exit = %d, want a refusal naming the non-chat model; stderr:\n%s",
			result.code, result.stderr)
	}
	if probes := gw.recordedProbes(); len(probes) != 0 {
		t.Errorf("setup claude sent probes %+v, want none", probes)
	}
	if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
		t.Errorf("key file stat err = %v, want the key unsaved", err)
	}
}

// A sign-in whose project grants only non-chat models is refused before any probe, and the refusal
// says the project grants no chat model rather than no model at all.
func TestSignInSetupNamesAProjectWithoutChatModels(t *testing.T) {
	t.Parallel()

	gw := newCatalogMockGateway(t, catalogGatewayOpts{
		entries: []string{nonChatEntry("a-vectorizer", "embedding")},
	})
	s := newCatalogSession(t, gw)
	profile := s.pkceProfile()
	profile.ProjectID = signInProject
	s.signedIn("work", profile, signInProjects, signInExpiry)
	result := s.run("setup", "pi", "--idp", "--profile", "work", "--yes", "--plain")
	if result.code == 0 || len(gw.recordedProbes()) != 0 {
		t.Errorf("setup pi --idp exit = %d, probes %+v; want a refusal before any probe",
			result.code, gw.recordedProbes())
	}
	if !strings.Contains(result.stderr, "the sign-in grants no chat models in this project") ||
		strings.Contains(result.stderr, "the sign-in grants no models") {
		t.Errorf("setup pi --idp stderr does not name the missing chat model:\n%s", result.stderr)
	}
	if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
		t.Errorf("key file stat err = %v, want no key written", err)
	}
}
