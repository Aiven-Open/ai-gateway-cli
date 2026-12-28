// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package hermes_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

// Hermes reads a slash or colon in a native default as a provider route, so setup refuses one rather than writing it.
// The launcher's explicit --provider keeps the chosen ID literal, which a qualified Aiven default cannot rely on.
func TestHermesQualifiedDefault(t *testing.T) {
	qualified := []string{"corp/fast", "openai:gpt-5", "custom:corp:fast"}
	corp := `{"corp":{"api":"https://corp.example/v1"}}`
	for _, model := range qualified {
		t.Run("chosen "+model, func(t *testing.T) {
			in := input(t)
			in.Default = true
			in.Table = []models.Model{{Alias: model}}
			path := configPath(in.UserHome)
			answer(t, path, map[string]string{"providers": corp, "model": "{}"})
			plan, err := hermes.Setup(in)
			if err == nil || !strings.Contains(err.Error(), path) ||
				!strings.Contains(err.Error(), "run setup without making Aiven the default") ||
				len(plan.Files) != 0 {
				t.Fatalf("plan = %+v, err = %v", plan, err)
			}
		})
	}
	for _, model := range qualified {
		t.Run("retained "+model, func(t *testing.T) {
			in := input(t)
			in.Selection.Model = "glm"
			path := configPath(in.UserHome)
			answer(t, path, map[string]string{
				"providers": corp,
				"model":     `{"provider":"custom:aiven","default":"` + model + `"}`,
			})
			plan, err := hermes.Setup(in)
			if err == nil || !strings.Contains(err.Error(), path) ||
				!strings.Contains(err.Error(), "replace or clear that default") ||
				len(plan.Files) != 0 {
				t.Fatalf("plan = %+v, err = %v", plan, err)
			}
		})
	}
	t.Run("chosen qualified behind retained qualified", func(t *testing.T) {
		in := input(t)
		in.Default = true
		in.Table = []models.Model{{Alias: "openai:gpt-5"}}
		path := configPath(in.UserHome)
		answer(t, path, map[string]string{
			"providers": corp,
			"model":     `{"provider":"custom:aiven","default":"custom:corp:fast"}`,
		})
		plan, err := hermes.Setup(in)
		if err == nil || !strings.Contains(err.Error(), path) ||
			!strings.Contains(err.Error(), `"custom:corp:fast"`) ||
			!strings.Contains(err.Error(), "replace or clear that default first") ||
			len(plan.Files) != 0 {
			t.Fatalf("plan = %+v, err = %v", plan, err)
		}
	})
	t.Run("unrelated retained provider", func(t *testing.T) {
		in := input(t)
		in.Table = []models.Model{{Alias: "corp/fast"}}
		in.Selection.Model = "corp/fast"
		write(t, configPath(in.UserHome), `providers:
  corp:
    api: https://corp.example/v1
model:
  provider: openrouter
  default: corp/fast
`)
		plan := setUp(t, in)
		if got := decode(
			t,
			plan.Files[0],
		).Model; got["provider"] != "openrouter" ||
			got["default"] != "corp/fast" {
			t.Errorf("model = %v", got)
		}
		launch, err := hermes.Launch(in)
		want := []string{"hermes", "--provider", "custom:aiven", "-m", "corp/fast"}
		if err != nil || !slices.Equal(launch.Argv, want) {
			t.Fatalf("plan = %+v, err = %v, want argv %v", launch, err, want)
		}
	})
	t.Run("plain chosen", func(t *testing.T) {
		in := input(t)
		in.Default = true
		in.Selection.Model = "glm"
		path := configPath(in.UserHome)
		answer(t, path, map[string]string{"providers": corp, "model": "{}"})
		plan := setUp(t, in)
		if got := decode(t, plan.Files[0]).Model["default"]; got != "glm" {
			t.Errorf("model.default = %q, want glm", got)
		}
	})
}
