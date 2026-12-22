// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package idp_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/idp"
)

func TestSaveProfileKeepsSiblingsAndWritesUserOnly(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	work := pkceProfile("https://login.example/tenant/v2.0")
	work.ProjectID = "8e4c2a10-7c4a-4b88-9c12-112233445566"
	az := idp.Profile{
		BaseURL: "https://ai.aiven.io", Mode: idp.ModeOIDC, Provider: idp.EntraAz,
		EntraAz: &idp.EntraAzConfig{Tenant: "contoso.example", Resource: "api://gateway"},
	}
	if err := idp.SaveProfile(t.Context(), home, "work", work); err != nil {
		t.Fatal(err)
	}
	if err := idp.SaveProfile(t.Context(), home, "az", az); err != nil {
		t.Fatal(err)
	}
	all, err := idp.LoadProfiles(home)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(all, map[string]idp.Profile{"work": work, "az": az}) {
		t.Errorf("profiles = %+v", all)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(home, filepath.FromSlash(idp.ProfilesFile)))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("profiles file: %v, %v; want mode 0600", info, err)
		}
	}
	if got, found, err := idp.RemoveProfile(t.Context(), home, "work"); !found || err != nil ||
		!reflect.DeepEqual(got, work) {
		t.Fatalf("remove: %+v, %v, %v", got, found, err)
	}
	if _, err := idp.LoadProfile(home, "work"); !errors.Is(err, idp.ErrNoProfile) {
		t.Errorf("removed profile: %v, want ErrNoProfile", err)
	}
	if got, err := idp.LoadProfile(home, "az"); err != nil || !reflect.DeepEqual(got, az) {
		t.Errorf("sibling after remove: %+v, %v", got, err)
	}
}

func TestConcurrentSavesKeepEveryProfile(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	names := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	var wg sync.WaitGroup
	for _, name := range names {
		wg.Go(func() {
			if err := idp.SaveProfile(
				t.Context(),
				home,
				name,
				pkceProfile("https://issuer.example"),
			); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	all, err := idp.LoadProfiles(home)
	if err != nil || len(all) != len(names) {
		t.Fatalf("%d profiles after %d concurrent saves: %v", len(all), len(names), err)
	}
}

func TestProfileValidationRefusesUnsafeOrIncompleteProfiles(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*idp.Profile){
		"plain HTTP issuer":             func(p *idp.Profile) { p.OIDC.Issuer = "http://issuer.example" },
		"plain HTTP gateway":            func(p *idp.Profile) { p.BaseURL = "http://ai.aiven.io" },
		"gateway with path":             func(p *idp.Profile) { p.BaseURL = "https://ai.aiven.io/v1" },
		"other redirect host":           func(p *idp.Profile) { p.OIDC.RedirectHost = "0.0.0.0" },
		"no scopes":                     func(p *idp.Profile) { p.OIDC.Scopes = nil },
		"scope with a space":            func(p *idp.Profile) { p.OIDC.Scopes = []string{"openid profile"} },
		"project not a UUID":            func(p *idp.Profile) { p.ProjectID = "proj-1" },
		"organization with punctuation": func(p *idp.Profile) { p.OrganizationID = "org-1" },
		"organization without prefix":   func(p *idp.Profile) { p.OrganizationID = "tenant123" },
		"unknown mode":                  func(p *idp.Profile) { p.Mode = "static" },
		"two providers": func(p *idp.Profile) {
			p.Exec = &idp.ExecConfig{Command: "/bin/helper"}
		},
		"provider without its section": func(p *idp.Profile) { p.Provider = idp.EntraAz },
		"relative exec command": func(p *idp.Profile) {
			p.Provider, p.OIDC, p.Exec = idp.Exec, nil, &idp.ExecConfig{Command: "helper"}
		},
	} {
		p := pkceProfile("https://issuer.example")
		oidc := *p.OIDC
		p.OIDC = &oidc
		edit(&p)
		if err := p.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := idp.SaveProfile(
		t.Context(),
		t.TempDir(),
		"bad name",
		pkceProfile("https://i.example"),
	); err == nil {
		t.Error("a profile name with a space was accepted")
	}
}

// Saves replace the profiles file by rename while readers load it: a reader that meets the swap reads again, and
// none fails or sees a partial file.
func TestLoadProfilesDuringConcurrentSaves(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := idp.SaveProfile(
		t.Context(),
		home,
		"p",
		pkceProfile("https://issuer.example"),
	); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		<-start
		for i := range 128 {
			if ctx.Err() != nil {
				return
			}
			issuer := []string{"https://a.example", "https://b.example"}[i%2]
			if err := idp.SaveProfile(ctx, home, "p", pkceProfile(issuer)); err != nil {
				t.Errorf("save: %v", err)
				cancel()
				return
			}
		}
	})
	for range 4 {
		wg.Go(func() {
			<-start
			for range 512 {
				if ctx.Err() != nil {
					return
				}
				if all, err := idp.LoadProfiles(home); err != nil || len(all) != 1 {
					t.Errorf("load during a save: %v, %v", all, err)
					cancel()
					return
				}
			}
		})
	}
	close(start)
	wg.Wait()
}

func TestLoadProfilesRefusesWhatItCannotRewriteFaithfully(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{
		"unknown field":   `{"version":1,"profiles":{},"extra":true}`,
		"unknown version": `{"version":2,"profiles":{}}`,
		"invalid profile": `{"version":1,"profiles":{"p":{"base_url":"https://ai.aiven.io","mode":"oidc","provider":"exec"}}}`,
		"trailing text":   `{"version":1,"profiles":{}} {}`,
	} {
		home := t.TempDir()
		path := filepath.Join(home, filepath.FromSlash(idp.ProfilesFile))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := idp.LoadProfiles(home); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if err := idp.SaveProfile(
			t.Context(),
			home,
			"new",
			pkceProfile("https://i.example"),
		); err == nil {
			t.Errorf("%s: saving over it was accepted", name)
		}
		if data, _ := os.ReadFile(path); string(data) != content {
			t.Errorf("%s: file rewritten", name)
		}
	}
}

func TestProfilesRefuseASymlinkedAivenDirectory(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".config"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(home, ".config", "aiven")); err != nil {
		t.Skipf("cannot create a symlink here: %v", err)
	}
	if err := idp.SaveProfile(t.Context(), home, "p", pkceProfile("https://i.example")); err == nil ||
		!strings.Contains(err.Error(), "not a regular directory") {
		t.Fatalf("got %v, want the symlinked directory refused", err)
	}
	if _, err := idp.LoadProfiles(
		home,
	); err == nil ||
		!strings.Contains(err.Error(), "not a regular directory") {
		t.Fatalf("load: got %v, want the symlinked directory refused", err)
	}
}

// Loading profiles creates nothing, so setup can look a profile up before approval: a home without ~/.config, or
// with ~/.config but no aiven directory, has no profiles and stays as it was.
func TestLoadProfilesCreatesNothing(t *testing.T) {
	t.Parallel()
	for name, existing := range map[string]string{"no .config": "", "no .config/aiven": ".config"} {
		home := t.TempDir()
		if existing != "" {
			if err := os.Mkdir(filepath.Join(home, existing), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		all, err := idp.LoadProfiles(home)
		if err != nil || len(all) != 0 {
			t.Errorf("%s: LoadProfiles = %v, %v; want none", name, all, err)
		}
		if _, err := idp.LoadProfile(home, "work"); !errors.Is(err, idp.ErrNoProfile) {
			t.Errorf("%s: LoadProfile = %v, want ErrNoProfile", name, err)
		}
		entries, _ := os.ReadDir(home)
		if want := min(len(existing), 1); len(entries) != want {
			t.Errorf("%s: home holds %d entries after loading, want %d", name, len(entries), want)
		}
		if existing != "" {
			if entries, _ := os.ReadDir(filepath.Join(home, existing)); len(entries) != 0 {
				t.Errorf("%s: created %v", name, entries)
			}
		}
	}
}

func TestProfileSourceMatchesItsProvider(t *testing.T) {
	t.Parallel()
	cmd := filepath.Join(t.TempDir(), "helper")
	exec := idp.Profile{
		BaseURL: "https://ai.aiven.io", Mode: idp.ModeOIDC, Provider: idp.Exec,
		Exec: &idp.ExecConfig{Command: cmd, Args: []string{"-q"}},
	}
	src, err := exec.Source(nil, []string{"A=1"})
	if err != nil {
		t.Fatal(err)
	}
	want := idp.ExecSource{
		Command: cmd,
		Args:    []string{"-q"},
		Environ: []string{"A=1"},
	}
	if !reflect.DeepEqual(src, want) {
		t.Errorf("source = %#v, want %#v", src, want)
	}
	if _, err := pkceProfile("https://i.example").Source(nil, nil); err != nil {
		t.Error(err)
	}
}
