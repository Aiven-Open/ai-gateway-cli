// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package harness_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

func TestModelArgsInjectsUnlessExplicitModelMetaOrSubcommand(t *testing.T) {
	for _, tc := range []struct{ args, want []string }{
		{nil, []string{"--model", "m"}},
		{[]string{}, []string{"--model", "m"}},
		{[]string{"--continue"}, []string{"--model", "m", "--continue"}},
		{[]string{"-p", "hi"}, []string{"--model", "m", "-p", "hi"}},
		{[]string{"--model", "other/x", "-p", "hi"}, []string{"--model", "other/x", "-p", "hi"}},
		{[]string{"-m=other/x"}, []string{"-m=other/x"}},
		{[]string{"--provider", "anthropic"}, []string{"--provider", "anthropic"}},
		{[]string{"--help"}, []string{"--help"}},
		{[]string{"-v"}, []string{"-v"}},
		{[]string{"update"}, []string{"update"}},
		{[]string{"uninstall", "npm:x"}, []string{"--model", "m", "uninstall", "npm:x"}},
		{[]string{"config", "list"}, []string{"config", "list"}},
		{[]string{"--", "--model"}, []string{"--", "--model"}},
	} {
		if got := harness.ModelArgs(tc.args, "m", "--model"); !slices.Equal(got, tc.want) {
			t.Errorf("ModelArgs(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestReadObjectAcceptsJSONCAndKeepsNumbersVerbatim(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	src := "\xef\xbb\xbf{\n" +
		"  // line comment\r\n" +
		"  \"url\": \"http://host/*not a comment*/\", /* block */\n" +
		"  \"n\": 1.50,\n" +
		"  \"list\": [1, 2, /* last */ ],\n" +
		"  \"comma\": \"a,]\",\n" +
		"  \"dir\": \"C:\\\\\", // after an escaped backslash\n" +
		"  \"esc\": \"a\\\"//b\", // last\r\n" +
		"}\n"
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	obj, err := harness.ReadObject(path)
	if err != nil {
		t.Fatal(err)
	}
	if obj["url"] != "http://host/*not a comment*/" || obj["n"] != json.Number("1.50") ||
		obj["esc"] != `a"//b` ||
		obj["comma"] != "a,]" ||
		obj["dir"] != `C:\` {
		t.Errorf("object = %v", obj)
	}
	if list, ok := obj["list"].([]any); !ok || len(list) != 2 {
		t.Errorf("list = %v, want two entries", obj["list"])
	}
}

func TestReadObjectTreatsAMissingFileAsEmpty(t *testing.T) {
	obj, err := harness.ReadObject(filepath.Join(t.TempDir(), "absent.json"))
	if err != nil || obj == nil || len(obj) != 0 {
		t.Fatalf("ReadObject = %v, %v; want an empty object", obj, err)
	}
}

func TestReadObjectRefusesWhatIsNotOneObject(t *testing.T) {
	for name, src := range map[string]string{
		"array":                "[]",
		"null":                 "null",
		"two objects":          "{} {}",
		"unterminated comment": `{"a": 1} /* rest`,
		"comment joins tokens": `{"a": [1/**/2]}`,
		"data after a comment": `{"a": 1} // fine` + "\n" + `{"b": 2}`,
	} {
		path := filepath.Join(t.TempDir(), "f.json")
		if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := harness.ReadObject(
			path,
		); err == nil ||
			!strings.Contains(err.Error(), "is not a JSON object") {
			t.Errorf("%s: err = %v, want refusal", name, err)
		}
	}
	if _, err := harness.ReadObject(
		t.TempDir(),
	); err == nil ||
		!strings.Contains(err.Error(), "is not a regular file") {
		t.Errorf("directory: err = %v, want a refusal", err)
	}
}

func TestObjectAddsAnAbsentObjectAndRefusesAnotherType(t *testing.T) {
	parent := map[string]any{"set": map[string]any{"a": 1}, "str": "x"}
	if got, err := harness.Object(parent, "set", "f"); err != nil || got["a"] != 1 {
		t.Errorf("existing = %v, %v", got, err)
	}
	got, err := harness.Object(parent, "new", "f")
	if err != nil {
		t.Fatal(err)
	}
	got["b"] = 2
	if inner, ok := parent["new"].(map[string]any); !ok || inner["b"] != 2 {
		t.Errorf("absent key not added to parent: %v", parent)
	}
	if _, err := harness.Object(
		parent,
		"str",
		"f",
	); err == nil ||
		!strings.Contains(err.Error(), `f: "str" is not a JSON object`) {
		t.Errorf("string: err = %v", err)
	}
}

// gatewayOrigin is a gateway origin with a port, as config.Load normalises one.
const gatewayOrigin = "https://gateway.example:8443"

// sh runs the token command line as the launcher at its path with the token arguments, whatever the path holds.
func TestCommandLineRunsTheLauncherThroughSh(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("sh is not the shell tools use on Windows")
	}
	dir := filepath.Join(t.TempDir(), `it's "my" $HOME tools`)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(dir, "aiven-ai-gateway")
	if err := os.WriteFile(
		launcher,
		[]byte("#!/bin/sh\nprintf '%s\\n' \"$0\" \"$@\"\n"),
		0o700,
	); err != nil {
		t.Fatal(err)
	}
	line, err := harness.IdP{Profile: "work", Command: launcher, Gateway: gatewayOrigin}.CommandLine(
		runtime.GOOS,
	)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("sh", "-c", line).Output()
	if want := launcher + "\ntoken\n--profile\nwork\n--gateway\n" + gatewayOrigin + "\n"; err != nil ||
		string(out) != want {
		t.Errorf("sh -c %q = %q, %v; want %q", line, out, err, want)
	}
}

// On Windows the line is read by Git Bash or cmd.exe, so a path is double-quoted and one either shell would change
// inside double quotes is refused rather than written.
func TestCommandLineOnWindowsQuotesOnlyWhatBothShellsReadAlike(t *testing.T) {
	t.Parallel()
	const args = " token --profile work --gateway " + gatewayOrigin
	for path, want := range map[string]string{
		`C:\Users\a\AppData\Roaming\npm\aiven-ai-gateway.cmd`: `"C:\Users\a\AppData\Roaming\npm\aiven-ai-gateway.cmd"` + args,
		`C:\Program Files (x86)\aiven\aiven-ai-gateway.exe`:   `"C:\Program Files (x86)\aiven\aiven-ai-gateway.exe"` + args,
		`C:/tools/aiven-ai-gateway.exe`:                       `C:/tools/aiven-ai-gateway.exe` + args,
		`C:\Users\100%\aiven-ai-gateway.cmd`:                  "",
		`C:\Users\$x\aiven-ai-gateway.cmd`:                    "",
		`C:\Users\a"b\aiven-ai-gateway.cmd`:                   "",
		`C:\Users\a!b\aiven-ai-gateway.cmd`:                   "",
		"C:\\Users\\a`b\\aiven-ai-gateway.cmd":                "",
		`\\server\share\aiven-ai-gateway.cmd`:                 "",
		"C:\\Users\\a\nb\\aiven-ai-gateway.cmd":               "",
	} {
		got, err := harness.IdP{
			Profile: "work",
			Command: path,
			Gateway: gatewayOrigin,
		}.CommandLine(
			"windows",
		)
		if got != want || (want == "") != (err != nil) {
			t.Errorf("%q: %q, %v; want %q", path, got, err, want)
		}
	}
	if _, err := (harness.IdP{Profile: "work", Command: "/opt/a\tb/aiven-ai-gateway"}).CommandLine(
		"linux",
	); err == nil {
		t.Error("a control character in a POSIX path was written")
	}
}

func TestJSONKeepsShellOperatorsReadable(t *testing.T) {
	got := string(harness.JSON(map[string]string{"helper": "[ -f k ] && cat k <in >out"}))
	if want := "{\n  \"helper\": \"[ -f k ] && cat k <in >out\"\n}\n"; got != want {
		t.Errorf("JSON = %q, want %q", got, want)
	}
}

func TestModelSelectionResolveMain(t *testing.T) {
	t.Parallel()
	table := []models.Model{{Alias: "glm-5"}, {Alias: "gpt-5.4"}}
	if got, err := (harness.ModelSelection{}).ResolveMain(table); err != nil || got != "" {
		t.Errorf("zero = %q, %v", got, err)
	}
	if got, err := (harness.ModelSelection{Model: "gpt-5.4"}).ResolveMain(
		table,
	); err != nil ||
		got != "gpt-5.4" {
		t.Errorf("model = %q, %v", got, err)
	}
	if got, err := (harness.ModelSelection{Preset: models.PresetOpenWeight}).ResolveMain(
		table,
	); err != nil ||
		got != "glm-5" {
		t.Errorf("preset = %q, %v", got, err)
	}
	if got, err := (harness.ModelSelection{Preset: models.PresetAnthropic}).ResolveMain(
		nil,
	); err != nil ||
		got != "" {
		t.Errorf("empty table preset = %q, %v", got, err)
	}
	if _, err := (harness.ModelSelection{Preset: models.PresetAnthropic}).ResolveMain(
		table,
	); err == nil {
		t.Error("expected error for unsatisfied preset on non-empty table")
	}
}

func TestModelSelectionWithModelsIsChoiceWhoseDefaultIsItsModel(t *testing.T) {
	t.Parallel()
	picks := harness.ModelSelection{Models: []string{"glm-5", "gpt-6-sol"}}
	if picks.IsZero() {
		t.Error("a list of models counts as no choice")
	}
	if got, err := picks.ResolveMain(nil); err != nil || got != "glm-5" {
		t.Errorf("ResolveMain without a default = %q, %v; want glm-5", got, err)
	}
	withDefault := harness.ModelSelection{Model: "gpt-6-sol", Models: picks.Models}
	if got, err := withDefault.ResolveMain(nil); err != nil || got != "gpt-6-sol" {
		t.Errorf("ResolveMain = %q, %v; want gpt-6-sol", got, err)
	}
}
