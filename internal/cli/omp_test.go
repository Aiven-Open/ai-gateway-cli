// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/omp"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/pi"
)

func (s *session) ompModelsYML() string { return filepath.Join(s.fakeHome, ".omp/agent/models.yml") }

func TestOmpConsumedYMLWinsAndInvalidStopsBeforeNetwork(t *testing.T) {
	for _, file := range []string{"models", "config"} {
		t.Run(file, func(t *testing.T) {
			g := newGatewayDouble(t)
			s := newSession(t, g).stdin(keyValid)
			path := filepath.Join(s.fakeHome, ".omp/agent", file+".yml")
			writeFile(t, path, "[invalid mapping")
			writeFile(t, filepath.Join(s.fakeHome, ".omp/agent", file+".yaml"), "{}\n")
			r := s.run("setup", "omp", "--key-stdin", "--yes")
			if r.code != 1 || len(g.journal()) != 0 || !strings.Contains(r.stderr, path) {
				t.Fatalf("%d %s requests=%d", r.code, r.stderr, len(g.journal()))
			}
			if got, _ := os.ReadFile(path); string(got) != "[invalid mapping" {
				t.Fatal("malformed consumed YAML changed")
			}
		})
	}
}

func TestOmpMigrationRerunUsesNativeConsumedYAML(t *testing.T) {
	for _, suffix := range []string{".yml", ".yaml"} {
		t.Run(suffix, func(t *testing.T) {
			s := newSession(t, newGatewayDouble(t)).stdin(keyValid)
			dir := filepath.Join(s.fakeHome, ".omp/agent")
			writeFile(t, filepath.Join(dir, "models.json"), `{"preserve":"old"}`)
			writeFile(t, filepath.Join(dir, "settings.json"), `{"preserve":"old"}`)
			writeFile(t, filepath.Join(dir, "models"+suffix), "providers: {}\n")
			writeFile(t, filepath.Join(dir, "config"+suffix), "theme: native-migrated\n")
			if r := s.run("setup", "omp", "--key-stdin", "--yes"); r.code != 0 {
				t.Fatalf("%d %s", r.code, r.stderr)
			}
		})
	}
}

func TestOmpNativeArgumentsKeepTheirPrecedence(t *testing.T) {
	for _, args := range [][]string{{"--model", "other/literal model", "-p", "hi"}, {"--model=other/model"}, {"config", "list"}, {"plugin", "list"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			s := newSession(t, newGatewayDouble(t)).loggedIn(keyValid)
			if r := s.setupAndLaunch("omp", args...); r.code != 0 {
				t.Fatalf("%d %s", r.code, r.stderr)
			}
			if got := s.launched().argv; !slices.Equal(got, append([]string{"omp"}, args...)) {
				t.Fatalf("native override/subcommand changed: %q", got)
			}
		})
	}
}

func TestOmpNoAndYesFlagLeaveConfigBytesUnchanged(t *testing.T) {
	for _, yesFlag := range []bool{false, true} {
		t.Run(map[bool]string{false: "default no", true: "yes flag"}[yesFlag], func(t *testing.T) {
			s := newSession(t, newGatewayDouble(t)).stdin(keyValid)
			path := filepath.Join(s.fakeHome, ".omp/agent/config.yml")
			original := "# exact preserved bytes\nmodelRoles: {default: other/model}\nenabledModels: [other/*]\n"
			writeFile(t, path, original)
			args := []string{"setup", "omp", "--key-stdin"}
			if yesFlag {
				args = append(args, "--yes")
			} else {
				s.deps.Prompter = &callbackPrompter{answers: []string{"", "n", "y"}}
			}
			if r := s.run(args...); r.code != 0 {
				t.Fatalf("%d %s", r.code, r.stderr)
			}
			if got, _ := os.ReadFile(path); string(got) != original {
				t.Fatal("default-no changed settings bytes")
			}
		})
	}
}

func TestOmpOwnedYAMLMappingBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, original string
		wantFailure    bool
	}{
		{"quoted keys", "'providers':\n  'aiven': {old: value}\n  unrelated: {apiKey: SYNTHETIC_keep}\n", false},
		{"anchored providers", "providers: &all\n  unrelated: {apiKey: SYNTHETIC_keep}\n", false},
		{"shared anchored providers", "providers: &all\n  unrelated: {apiKey: SYNTHETIC_keep}\ncopy: *all\n", true},
		{"aliased providers", "source: &all\n  unrelated: {apiKey: SYNTHETIC_keep}\nproviders: *all\n", true},
		{"owned anchor referenced elsewhere", "providers:\n  aiven: &old {apiKey: SYNTHETIC_keep}\ncopy: *old\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGatewayDouble(t)
			s := newSession(t, g).stdin(keyValid)
			path := s.ompModelsYML()
			writeFile(t, path, tc.original)
			r := s.run("setup", "omp", "--key-stdin", "--yes")
			if (r.code != 0) != tc.wantFailure || strings.Contains(r.stderr, "SYNTHETIC_keep") {
				t.Fatalf("%d %s", r.code, r.stderr)
			}
			if tc.wantFailure {
				if len(g.journal()) != 0 {
					t.Fatal("unsafe YAML edit reached the gateway")
				}
				if got, _ := os.ReadFile(path); string(got) != tc.original {
					t.Fatal("unsafe YAML edit changed the original")
				}
			} else {
				providers := readYAML(t, path)["providers"].(map[string]any)
				if providers["unrelated"].(map[string]any)["apiKey"] != "SYNTHETIC_keep" {
					t.Fatal("unrelated provider changed")
				}
			}
		})
	}
}

func TestOmpRelocationRefusesBeforeCredentialsAndNetwork(t *testing.T) {
	for _, name := range []string{"PI_CODING_AGENT_DIR", "OMP_PROFILE", "PI_PROFILE", "PI_CONFIG_DIR"} {
		for _, verb := range []string{"setup", "launch"} {
			t.Run(name+"/"+verb, func(t *testing.T) {
				g := newGatewayDouble(t)
				s := newSession(t, g).stdin(keyValid)
				s.env.Environ = append(s.env.Environ, name+"=relocated")
				if r := s.run(verb, "omp"); r.code != 1 || !strings.Contains(r.stderr, name+" is set") {
					t.Fatalf("%d %s", r.code, r.stderr)
				}
				if len(g.journal()) != 0 || len(s.runner.calls) != 0 || len(s.homeFiles()) != 0 {
					t.Fatal("relocation refusal has side effects")
				}
			})
		}
	}
}

func TestOmpRequiresNormalSetupBeforeRequests(t *testing.T) {
	g := newGatewayDouble(t)
	s := newSession(t, g).loggedIn(keyValid)
	if r := s.run("launch", "omp"); r.code != 1 || !strings.Contains(r.stderr, "setup omp") {
		t.Fatalf("%d %s", r.code, r.stderr)
	}
	if len(g.journal()) != 0 || len(s.runner.calls) != 0 || len(s.homeFiles()) != 0 {
		t.Fatal("missing setup contacted gateway, launched, or wrote files")
	}
}

func TestOmpYAMLSuffixCommentsAnchorsAndScopePreserved(t *testing.T) {
	s := newSession(t, newGatewayDouble(t)).stdin(keyValid)
	dir := filepath.Join(s.fakeHome, ".omp/agent")
	modelsPath, configPath := filepath.Join(dir, "models.yaml"), filepath.Join(dir, "config.yaml")
	modelsBefore := "# provider heading\nproviders:\n  unrelated:\n    apiKey: &credential SYNTHETIC_secret\n    values: [*credential] # alias comment\n    baseUrl: https://example.invalid/v1\n"
	configBefore := "# scope heading\nenabledModels: [other/*] # scope comment\ndisabledProviders: [aiven]\nmodelRoles:\n  default: other/model # default comment\n  architect: &role other/architect\n  task: *role\n"
	writeFile(t, modelsPath, modelsBefore)
	writeFile(t, configPath, configBefore)
	s.deps.Prompter = &callbackPrompter{answers: []string{"", "y", "y"}}
	r := s.run("setup", "omp", "--key-stdin")
	if r.code != 0 || strings.Contains(r.stderr, "SYNTHETIC_secret") ||
		!strings.Contains(r.stderr, "scope can override") {
		t.Fatalf("%d %s", r.code, r.stderr)
	}
	config := readYAML(t, configPath)
	roles := config["modelRoles"].(map[string]any)
	if roles["default"] != "aiven/claude-sonnet" || roles["task"] != "other/architect" ||
		!slices.Equal(config["enabledModels"].([]any), []any{"other/*"}) ||
		!slices.Equal(config["disabledProviders"].([]any), []any{"aiven"}) {
		t.Fatalf("owned default or unrelated settings: %v", config)
	}
	for path, comments := range map[string][]string{
		modelsPath: {"# provider heading", "&credential", "*credential", "# alias comment", "SYNTHETIC_secret"},
		configPath: {"# scope heading", "# scope comment", "# default comment", "&role", "*role"},
	} {
		data, _ := os.ReadFile(path)
		for _, want := range comments {
			if !strings.Contains(string(data), want) {
				t.Errorf("%s lost %s", path, want)
			}
		}
	}
	for _, name := range []string{"models.yml", "config.yml"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("shadowed .yaml: %s %v", name, err)
		}
	}
}

func TestPiAndOmpDefaultQuestionsAreIndependent(t *testing.T) {
	for _, piDefault := range []bool{false, true} {
		t.Run(
			map[bool]string{false: "pi no omp yes", true: "pi yes omp no"}[piDefault],
			func(t *testing.T) {
				s := newSession(t, newGatewayDouble(t)).stdin(keyValid)
				directChoice := "omp"
				if piDefault {
					directChoice = "pi"
				}
				// Beat 1: pi,omp; Beat 2: Recommended defaults; Beat 3: 3 (Choose per tool), then directChoice; Review: Apply all.
				p := &scriptedPrompter{answers: []string{"pi,omp", "", "3", directChoice, "1"}}
				s.deps.Prompter = p
				if r := s.run("setup", "--key-stdin"); r.code != 0 {
					t.Fatalf("%d %s prompts=%q", r.code, r.stderr, p.prompts)
				}
				for tool, path := range map[string]string{"pi": ".pi/agent/settings.json", "omp": ".omp/agent/config.yml"} {
					_, err := os.Stat(filepath.Join(s.fakeHome, path))
					want := piDefault
					if tool == "omp" {
						want = !want
					}
					if (err == nil) != want {
						t.Fatalf("%s default write: %v want=%v", tool, err, want)
					}
				}
			},
		)
	}
}

func TestOmpInitForwardsLikeLaunch(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"init"}, []string{"omp", "--model", "aiven/claude-sonnet", "init"}},
		{[]string{"init", "--help"}, []string{"omp", "init", "--help"}},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			s := newSession(t, newGatewayDouble(t)).loggedIn(keyValid)
			if r := s.run("setup", "omp", "--yes"); r.code != 0 {
				t.Fatalf("setup: %d %s", r.code, r.stderr)
			}
			project := filepath.Join(s.env.WorkDir, ".omp/config.yml")
			writeFile(t, project, "modelRoles:\n  architect: aiven-gateway/x\n")
			before := configurationSnapshot(t, s.fakeHome, s.env.WorkDir)
			if r := s.run(append([]string{"omp"}, tc.args...)...); r.code != 0 {
				t.Fatalf("short form: %d %s", r.code, r.stderr)
			}
			if r := s.run(append([]string{"launch", "omp"}, tc.args...)...); r.code != 0 {
				t.Fatalf("launch form: %d %s", r.code, r.stderr)
			}
			if len(s.runner.calls) != 2 {
				t.Fatalf("exec calls = %d, want 2", len(s.runner.calls))
			}
			shortArgv, launchArgv := s.runner.calls[0].argv, s.runner.calls[1].argv
			if !slices.Equal(shortArgv, tc.want) {
				t.Errorf("omp %q launched %q, want %q", tc.args, shortArgv, tc.want)
			}
			if !slices.Equal(shortArgv, launchArgv) {
				t.Errorf(
					"omp %q launched %q, launch omp %q launched %q",
					tc.args,
					shortArgv,
					tc.args,
					launchArgv,
				)
			}
			after := configurationSnapshot(t, s.fakeHome, s.env.WorkDir)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("omp init modified configuration files")
			}
		})
	}
}

// ompKeyRecord is an auth_credentials record as SQLite stores it in agent.db: a header of serial types for id (the
// rowid, stored NULL), provider, credential_type, data, disabled_cause, identity_key and the two times, then the values.
func ompKeyRecord(provider, kind, disabled string) []byte {
	data := `{"key":"placeholder"}`
	text := func(s string) byte {
		if s == "" {
			return 0
		}
		return byte(13 + 2*len(s))
	}
	header := []byte{0, text(provider), text(kind), text(data), text(disabled), 0, 1, 1}
	record := append([]byte{byte(len(header) + 1)}, header...)
	return append(record, []byte(provider+kind+data+disabled+"\x01\x01")...)
}

// setup --idp writes pi's and OMP's provider to run the token command for the profile and select its project, and
// launch starts them with no key in the environment and no key file anywhere.
func TestPiAndOmpWithASignInProfileRunTheTokenCommand(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"pi", "omp"} {
		g := newGatewayDouble(t)
		s := newSession(t, g)
		p := s.pkceProfile()
		p.ProjectID = signInProject
		s.signedIn("work", p, signInProjects, signInExpiry)
		if r := s.run("setup", tool, "--idp", "--profile", "work", "--yes"); r.code != 0 ||
			strings.Contains(r.stdout+r.stderr, signInProjects) {
			t.Fatalf("%s: setup exit %d, stderr %q", tool, r.code, r.stderr)
		}
		signIn := &harness.IdP{
			Profile: "work", ProjectID: signInProject, Command: launcher(t), Gateway: g.URL,
		}
		ready := map[string]func(string, string, *harness.IdP) (bool, error){"pi": pi.Ready, "omp": omp.Ready}[tool]
		if needsEnv, err := ready(s.fakeHome, g.URL, signIn); err != nil || needsEnv {
			t.Errorf("%s: written wiring Ready = %v, %v", tool, needsEnv, err)
		}
		if r := s.run("launch", "--profile", "work", tool); r.code != 0 {
			t.Fatalf("%s: launch exit %d, stderr %q", tool, r.code, r.stderr)
		}
		c := s.launched()
		if c.name != tool || strings.Contains(strings.Join(c.env, "\n"), signInProjects) {
			t.Errorf("%s: exec %q with a token in its environment", tool, c.name)
		}
		if _, ok := c.envVar(creds.EnvVar); ok {
			t.Errorf("%s: %s set", tool, creds.EnvVar)
		}
		if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
			t.Errorf("%s: a key file exists: %v", tool, err)
		}
	}
}

// OMP may send a key saved for aiven with /login instead of the sign-in token after the gateway refuses a request, so
// setup --idp omp and doctor --profile warn about one; a disabled key, another provider's key and a key setup do not.
func TestSignInWarnsAboutAKeyOMPSavedForAiven(t *testing.T) {
	t.Parallel()
	const warning = "may hold an API key saved for aiven"
	for name, tc := range map[string]struct {
		record []byte
		idp    bool
		want   bool
	}{
		"saved aiven key":      {ompKeyRecord("aiven", "api_key", ""), true, true},
		"disabled aiven key":   {ompKeyRecord("aiven", "api_key", "revoked"), true, false},
		"another provider key": {ompKeyRecord("openai", "api_key", ""), true, false},
		"key setup":            {ompKeyRecord("aiven", "api_key", ""), false, false},
	} {
		s := newSession(t, newGatewayDouble(t))
		args := []string{"setup", "omp", "--yes"}
		if tc.idp {
			s.signedIn("work", s.pkceProfile(), signInToken, signInExpiry)
			args = append(args, "--idp", "--profile", "work")
		} else {
			s.loggedIn(keyValid)
		}
		db := filepath.Join(s.fakeHome, filepath.FromSlash(omp.AgentDB))
		if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(db, append(make([]byte, 100), tc.record...), 0o600); err != nil {
			t.Fatal(err)
		}
		r := s.run(args...)
		if r.code != 0 || strings.Contains(r.stderr, warning) != tc.want ||
			strings.Contains(r.stderr, "placeholder") {
			t.Errorf("%s: setup exit %d, stderr %q", name, r.code, r.stderr)
		}
		if tc.idp {
			r = s.run("doctor", "--profile", "work")
			if strings.Contains(r.stdout, warning) != tc.want || strings.Contains(r.stdout, "placeholder") {
				t.Errorf("%s: doctor stdout %q", name, r.stdout)
			}
		}
	}
}
