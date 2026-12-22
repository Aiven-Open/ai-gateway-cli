// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

// Package idp signs a developer in with the company identity provider and keeps the short-lived gateway token: named
// profiles in ~/.config/aiven/ai-gateway-auth.json, token sets in ~/.cache/aiven/ai-gateway-tokens, and the
// oidc-pkce, entra-az and exec providers that obtain them.
package idp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/fsutil"
)

// ProfilesFile holds the named profiles under the user's home. It holds no secret, but is written 0600 like every
// other launcher file.
const ProfilesFile = ".config/aiven/ai-gateway-auth.json"

const profilesVersion = 1

// Provider names how a profile obtains its token.
type Provider string

const (
	// PKCE signs in through the system browser with RFC 8252 loopback PKCE and refreshes with the rotating
	// refresh token.
	PKCE Provider = "oidc-pkce"
	// EntraAz asks Azure CLI, which can use the OS broker that Intune Conditional Access may require.
	EntraAz Provider = "entra-az"
	// Exec runs a token helper that the user configured locally.
	Exec Provider = "exec"
)

// ModeOIDC is the only profile mode: a short-lived bearer token from an identity provider.
const ModeOIDC = "oidc"

// Profile is one named sign-in: the gateway it calls and how it gets a token. Exactly one of OIDC, EntraAz and Exec
// is set, the one Provider names.
type Profile struct {
	BaseURL        string   `json:"base_url"`
	OrganizationID string   `json:"organization_id,omitempty"`
	Account        string   `json:"account,omitempty"`
	ProjectID      string   `json:"project_id,omitempty"`
	Mode           string   `json:"mode"`
	Provider       Provider `json:"provider"`

	OIDC    *OIDCConfig    `json:"oidc,omitempty"`
	EntraAz *EntraAzConfig `json:"entra_az,omitempty"`
	Exec    *ExecConfig    `json:"exec,omitempty"`
}

// OIDCConfig configures the oidc-pkce provider.
type OIDCConfig struct {
	Issuer   string   `json:"issuer"`
	ClientID string   `json:"client_id"`
	Scopes   []string `json:"scopes"`
	// RedirectHost is the loopback redirect host: empty or 127.0.0.1, or localhost where the app registration
	// allows only that.
	RedirectHost string `json:"redirect_host,omitempty"`
}

// EntraAzConfig configures the entra-az provider.
type EntraAzConfig struct {
	Tenant   string `json:"tenant"`
	Resource string `json:"resource"`
}

// ExecConfig configures the exec provider. Command is an absolute path, so PATH cannot pick another program.
type ExecConfig struct {
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
}

// ErrNoProfile means the profiles file has no profile of that name.
var ErrNoProfile = errors.New("no such sign-in profile")

var (
	profileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	// argText is what a client id, tenant or resource may hold: enough for GUIDs, domains and api:// URIs, and
	// nothing cmd.exe treats specially when az.cmd receives it.
	argText = regexp.MustCompile(`^[A-Za-z0-9._:/-]+$`)
)

// ValidName reports whether name can name a profile. Names stay within [A-Za-z0-9._-], so the token command every
// tool runs needs no quoting.
func ValidName(name string) bool { return profileName.MatchString(name) }

// Validate checks p is complete and names only HTTPS endpoints.
func (p Profile) Validate() error {
	if err := httpsURL("base_url", p.BaseURL, true); err != nil {
		return err
	}
	if p.OrganizationID != "" && !config.ValidOrganizationID(p.OrganizationID) {
		return errors.New("organization_id must be an organization id")
	}
	if p.ProjectID != "" && !config.ValidUUID(p.ProjectID) {
		return errors.New("project_id must be a UUID")
	}
	if p.Mode != ModeOIDC {
		return fmt.Errorf("mode must be %q", ModeOIDC)
	}
	set := 0
	for _, present := range []bool{p.OIDC != nil, p.EntraAz != nil, p.Exec != nil} {
		if present {
			set++
		}
	}
	if set != 1 {
		return errors.New("a profile configures exactly one provider")
	}
	switch p.Provider {
	case PKCE:
		if p.OIDC == nil {
			return errors.New("provider oidc-pkce needs an oidc section")
		}
		return p.OIDC.validate()
	case EntraAz:
		if p.EntraAz == nil {
			return errors.New("provider entra-az needs an entra_az section")
		}
		if !argText.MatchString(p.EntraAz.Tenant) || !argText.MatchString(p.EntraAz.Resource) {
			return errors.New("entra_az tenant and resource must be GUIDs, domains or URIs")
		}
		return nil
	case Exec:
		if p.Exec == nil {
			return errors.New("provider exec needs an exec section")
		}
		if !filepath.IsAbs(p.Exec.Command) {
			return errors.New("exec command must be an absolute path")
		}
		return nil
	default:
		return fmt.Errorf("unknown provider %q", p.Provider)
	}
}

func (c OIDCConfig) validate() error {
	if err := httpsURL("issuer", c.Issuer, false); err != nil {
		return err
	}
	if !argText.MatchString(c.ClientID) {
		return errors.New("oidc client_id must be a GUID or URI")
	}
	if len(c.Scopes) == 0 {
		return errors.New("oidc scopes must not be empty")
	}
	for _, s := range c.Scopes {
		if s == "" ||
			strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == '"' || r == '\\' }) {
			return fmt.Errorf("oidc scope %q is not a valid scope", s)
		}
	}
	if _, err := redirectHost(c.RedirectHost); err != nil {
		return err
	}
	return nil
}

// httpsURL checks raw is an absolute HTTPS URL without credentials, query or fragment; origin also refuses a path.
func httpsURL(field, raw string, origin bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" ||
		u.ForceQuery || u.Fragment != "" || (origin && u.Path != "" && u.Path != "/") {
		return fmt.Errorf("%s must be an HTTPS URL without credentials, query or fragment", field)
	}
	return nil
}

// Source returns the provider that refreshes p's token. hc carries discovery and token calls; environ is the
// environment a command provider runs with, the process environment when nil.
func (p Profile) Source(hc *http.Client, environ []string) (Source, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	switch p.Provider {
	case PKCE:
		return OIDCClient{
			HTTP:     hc,
			Issuer:   p.OIDC.Issuer,
			ClientID: p.OIDC.ClientID,
			Scopes:   p.OIDC.Scopes,
		}, nil
	case EntraAz:
		return EntraAzSource{
			Tenant:   p.EntraAz.Tenant,
			Resource: p.EntraAz.Resource,
			Environ:  environ,
		}, nil
	default:
		return ExecSource{Command: p.Exec.Command, Args: p.Exec.Args, Environ: environ}, nil
	}
}

type profilesFile struct {
	Version  int                `json:"version"`
	Profiles map[string]Profile `json:"profiles"`
}

// LoadProfiles returns every profile in userHome's profiles file; a missing file has none. A file with unknown
// fields, an unknown version or an invalid profile is refused rather than partly read, so a later rewrite cannot
// drop what a newer launcher stored. It creates nothing, not even the save lock: a missing ~/.config/aiven has no
// profiles, so a lookup before setup's approval writes nothing under the home, and a read that keeps meeting a
// concurrent save returns fsutil.ErrChanged, whose message asks for a retry.
func LoadProfiles(userHome string) (map[string]Profile, error) {
	d, err := openExisting(userHome, ".config", "aiven", othersWrite)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]Profile{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	return loadProfiles(d, readProfiles)
}

// loadProfiles reads the profiles in d with read, retrying a read that met an atomic replacement.
func loadProfiles(
	d *fsutil.Dir,
	read func(*fsutil.Dir) (map[string]Profile, error),
) (map[string]Profile, error) {
	return settled(func() (map[string]Profile, error) { return read(d) })
}

// LoadProfile returns the profile called name, or ErrNoProfile.
func LoadProfile(userHome, name string) (Profile, error) {
	all, err := LoadProfiles(userHome)
	if err != nil {
		return Profile{}, err
	}
	p, ok := all[name]
	if !ok {
		return Profile{}, fmt.Errorf("%w %q", ErrNoProfile, name)
	}
	return p, nil
}

// SaveProfile adds or replaces the profile called name, keeping every other profile. Concurrent saves are
// serialised by a lock beside the file, so neither loses the other's profile.
func SaveProfile(ctx context.Context, userHome, name string, p Profile) error {
	if !ValidName(name) {
		return fmt.Errorf("profile name %q may hold only letters, digits, '.', '_' and '-'", name)
	}
	if err := p.Validate(); err != nil {
		return fmt.Errorf("profile %q: %w", name, err)
	}
	return updateProfiles(ctx, userHome, func(all map[string]Profile) bool {
		all[name] = p
		return true
	})
}

// RemoveProfile deletes the profile called name and returns it along with whether there was one.
func RemoveProfile(ctx context.Context, userHome, name string) (Profile, bool, error) {
	var (
		removed Profile
		found   bool
	)
	err := updateProfiles(ctx, userHome, func(all map[string]Profile) bool {
		removed, found = all[name]
		delete(all, name)
		return found
	})
	return removed, found, err
}

func updateProfiles(
	ctx context.Context,
	userHome string,
	edit func(map[string]Profile) bool,
) error {
	d, err := openConfigDir(userHome)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	unlock, err := acquire(ctx, d, profilesLock, lockWait)
	if err != nil {
		return err
	}
	defer unlock()
	all, err := readProfiles(d)
	if err != nil {
		return err
	}
	if !edit(all) {
		return nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(profilesFile{Version: profilesVersion, Profiles: all}); err != nil {
		return err
	}
	return writeReplacing(d, filepath.Base(ProfilesFile), buf.Bytes())
}

func readProfiles(d *fsutil.Dir) (map[string]Profile, error) {
	path := filepath.Join(d.Path, filepath.Base(ProfilesFile))
	data, perm, exists, err := d.Read(filepath.Base(ProfilesFile))
	if err != nil {
		return nil, err
	}
	if !exists {
		return map[string]Profile{}, nil
	}
	// Its exec profiles name commands the token path runs, so another user must not be able to change it.
	if err := private(path, perm, privateMask, "600"); err != nil {
		return nil, err
	}
	malformed := fmt.Errorf(
		"%s is not a valid sign-in profile file; fix or remove it, then retry",
		path,
	)
	var f profilesFile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil || dec.More() || f.Version != profilesVersion {
		return nil, malformed
	}
	if f.Profiles == nil {
		f.Profiles = map[string]Profile{}
	}
	for _, name := range slices.Sorted(maps.Keys(f.Profiles)) {
		if !ValidName(name) {
			return nil, malformed
		}
		if err := f.Profiles[name].Validate(); err != nil {
			return nil, fmt.Errorf("%s: profile %q: %w", path, name, err)
		}
	}
	return f.Profiles, nil
}

// openConfigDir opens ~/.config/aiven as config.SaveModelPrefs does: ~/.config may be a symlink, while a symlinked
// or non-directory ~/.config/aiven is refused. The directory is shared with the gateway key files and may predate
// this launcher with the umask's mode, so it only must not be writable by other users, who could otherwise replace
// the profiles file.
func openConfigDir(userHome string) (*fsutil.Dir, error) {
	return openUnder(userHome, ".config", "aiven", othersWrite)
}

const (
	// privateMask is every permission bit of group and others: none may be set on the token directory, a token file
	// or the profiles file.
	privateMask os.FileMode = 0o077
	// othersWrite is the write bits of group and others.
	othersWrite os.FileMode = 0o022
)

var profilesLock = filepath.Base(ProfilesFile) + ".lock"

// private refuses a path whose permission bits perm include any in mask, naming the chmod that fixes it. Windows
// keeps access in the DACL, which fsutil writes, and reports no such bits.
func private(path string, perm, mask os.FileMode, chmod string) error {
	if runtime.GOOS == "windows" || perm&mask == 0 {
		return nil
	}
	return fmt.Errorf(
		"%s is open to other users (mode %04o); run chmod %s %s, then retry",
		path, uint32(perm), chmod, path,
	)
}

// openUnder opens rel below userHome/base, creating what is missing 0700, and refuses the directory if its mode has
// any bit of mask.
func openUnder(userHome, base, rel string, mask os.FileMode) (*fsutil.Dir, error) {
	if userHome == "" {
		return nil, config.ErrNoHome
	}
	dir := filepath.Join(userHome, base)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create %s: %w", dir, err)
	}
	d, err := fsutil.OpenDir(dir, filepath.FromSlash(rel))
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", filepath.Join(dir, filepath.FromSlash(rel)), err)
	}
	return checked(d, mask)
}

// openExisting is openUnder without creating anything: a missing directory is an error matching os.ErrNotExist.
func openExisting(userHome, base, rel string, mask os.FileMode) (*fsutil.Dir, error) {
	if userHome == "" {
		return nil, config.ErrNoHome
	}
	dir := filepath.Join(userHome, base)
	d, err := fsutil.OpenExistingDir(dir, filepath.FromSlash(rel))
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", filepath.Join(dir, filepath.FromSlash(rel)), err)
	}
	return checked(d, mask)
}

// checked returns d, or closes it and refuses it when its mode has any bit of mask.
func checked(d *fsutil.Dir, mask os.FileMode) (*fsutil.Dir, error) {
	chmod := "700"
	if mask == othersWrite {
		chmod = "go-w"
	}
	info, err := d.Stat()
	if err != nil {
		err = fmt.Errorf("inspect %s: %w", d.Path, err)
	} else {
		err = private(d.Path, info.Mode().Perm(), mask, chmod)
	}
	if err != nil {
		_ = d.Close()
		return nil, err
	}
	return d, nil
}
