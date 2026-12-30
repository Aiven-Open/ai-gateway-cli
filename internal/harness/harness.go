// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

// Package harness holds what a launch command hands to the exec step.
package harness

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/aiven-open/ai-gateway-cli/internal/fsutil"
	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

// ModelSelection overrides automatic model defaults during setup. Its zero value
// keeps existing configured models and uses automatic defaults for fresh setups.
type ModelSelection struct {
	Preset models.PresetID
	// Model is the default; with Models it is one of them.
	Model string
	// Models are several models chosen at once, in the order chosen.
	// Only Claude Code takes more than one.
	Models []string
}

// IsZero reports whether no explicit preset or model was chosen.
func (s ModelSelection) IsZero() bool {
	return s.Preset == "" && s.Model == "" && len(s.Models) == 0
}

// ResolveMain returns the chosen main alias against table, or "" when zero or table is empty.
func (s ModelSelection) ResolveMain(table []models.Model) (string, error) {
	if s.Model != "" {
		return s.Model, nil
	}
	if len(s.Models) > 0 {
		return s.Models[0], nil
	}
	if s.Preset != "" {
		if len(table) == 0 {
			return "", nil
		}
		p, ok := models.FindPreset(table, s.Preset)
		if !ok {
			return "", fmt.Errorf("preset %q has no granted models", s.Preset)
		}
		return p.Main, nil
	}
	return "", nil
}

// AliasFor returns the granted chat model alias for sel against table, falling back to SonnetOrFirst.
func AliasFor(table []models.Model, sel ModelSelection) string {
	if chosen, err := sel.ResolveMain(table); err == nil && chosen != "" {
		if _, granted := models.FindChat(table, chosen); granted {
			return chosen
		}
	}
	return models.SonnetOrFirst(table)
}

// Input is what the table-driven harnesses (codex, pi, opencode) need; the table is non-empty.
type Input struct {
	Table   []models.Model
	BaseURL string
	// UserHome is $HOME, which holds the harness's own configuration.
	UserHome string
	// ConfigHome is XDG_CONFIG_HOME; empty means UserHome/.config.
	ConfigHome string
	// Args are forwarded to the harness untouched; without any, ModelArgs adds a model choice.
	Args []string
	// Default makes the gateway the native default only during explicitly selected setup.
	Default bool
	// Selection overrides the model or preset chosen during setup; zero value preserves automatic defaults.
	Selection ModelSelection
	// Command is the invoked launcher command for user-facing notes, followed by launch and the sign-in flags when the
	// launch uses a profile, so a note's command keeps the profile (empty defaults to aiven-ai-gateway).
	Command string
	// IdP, when set, is the sign-in profile the harness authenticates with instead of the gateway key file.
	IdP *IdP
}

// IdP is a sign-in profile as a harness uses it: the harness runs Command with TokenArgs for a short-lived token and
// sends ProjectID as gateway.ProjectHeader when one is set.
type IdP struct {
	// Profile names the profile in ~/.config/aiven/ai-gateway-auth.json.
	Profile string
	// ProjectID is the Aiven project UUID to select; empty lets the gateway pick the caller's only project.
	ProjectID string
	// Command is the launcher's absolute path as found on PATH, not resolved through symlinks, so a package upgrade
	// that replaces the target keeps it valid.
	Command string
	// Gateway is the profile's gateway origin, as config.Load normalises one, which the tool sends the token to.
	Gateway string
}

// TokenArgs are the arguments that make Command print the profile's token, and nothing else, on stdout. They name the
// gateway the tool was set up for, so the command refuses to print the token of a profile now signed in to another,
// such as a profile name reused after logout --profile.
func (p IdP) TokenArgs() []string {
	return []string{"token", "--profile", p.Profile, "--gateway", p.Gateway}
}

// shellSafe are the characters a word may hold unquoted in sh, bash, zsh and cmd.exe.
const shellSafe = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@+:,./-"

// CommandLine is Command with TokenArgs as one shell line, for a tool that runs its token command through a shell:
// sh on Unix, and on Windows Git Bash or cmd.exe, which read a double-quoted path the same way. A word holding a
// control character, or on Windows a character either shell expands inside double quotes or a doubled or trailing
// backslash, which bash would read as an escape, has no such line and is refused.
func (p IdP) CommandLine(goos string) (string, error) {
	words := append([]string{p.Command}, p.TokenArgs()...)
	for i, w := range words {
		quoted, err := shellWord(goos, w)
		if err != nil {
			return "", err
		}
		words[i] = quoted
	}
	return strings.Join(words, " "), nil
}

func shellWord(goos, s string) (string, error) {
	if s != "" && strings.Trim(s, shellSafe) == "" {
		return s, nil
	}
	unsafe := strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
	if goos != "windows" && !unsafe {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'", nil
	}
	if unsafe || s == "" || strings.ContainsAny(s, "\"$`!%") || strings.Contains(s, `\\`) ||
		strings.HasSuffix(s, `\`) {
		return "", fmt.Errorf(
			"%q holds characters a tool's shell would change, so it cannot run the token command; "+
				"install aiven-ai-gateway under a plainer path",
			s,
		)
	}
	return `"` + s + `"`, nil
}

// ProjectSelector is a File.Reference for a file that sends gateway.ProjectHeader: it accepts the header's name, lower
// case, with a project UUID, so a setup preview shows which project the file selects. The preview asks only at that
// header inside a headers field; every other header value stays hidden. A file with a Reference of its own includes
// this one.
func ProjectSelector(field, value string) bool {
	return field == strings.ToLower(gateway.ProjectHeader) && gateway.ValidProject(value)
}

// CommandReference is a File.Reference for a file whose apiKey field holds key, a token command: the command and the
// project selector are shown, and nothing else is.
func CommandReference(key string) func(field, value string) bool {
	return func(field, value string) bool {
		return ProjectSelector(field, value) || field == "apikey" && value == key
	}
}

// HeaderValue is the value of header name, matched ignoring case, in headers, a decoded headers object: "" without
// one, and the values joined when several spellings are present, so no single one is read as the header.
func HeaderValue(headers any, name string) string {
	m, _ := headers.(map[string]any)
	var values []string
	for k, v := range m {
		if strings.EqualFold(k, name) {
			s, _ := v.(string)
			values = append(values, s)
		}
	}
	slices.Sort(values)
	return strings.Join(values, ", ")
}

// File is generated harness configuration. It never carries the gateway key.
type File struct {
	Path string
	Data []byte
	// Backup copies a file the user already has to <Path>.aiven-<UTC time>.bak before it is replaced.
	Backup bool
	// Models marks a file that lists every gateway model; a preview names a few models instead of diffing it.
	Models bool
	// Reference reports whether value, in a field named like a credential (field, lower case), names where a key is
	// in this file's own syntax rather than holding one, so a preview may show it. Nil means no value does.
	Reference func(field, value string) bool
	// Before and Existed identify the inspected version; setup refuses a changed file before publication.
	Before    []byte
	Existed   bool
	Inspected bool
	// Perm holds the inspected file's permission bits, which its replacement keeps.
	Perm os.FileMode
	// Parents are checked again at apply, so a directory swapped for a symlink cannot redirect the write.
	Parents []string
}

// Plan describes either setup files or a launch argv/environment. Launch refuses plans with files.
type Plan struct {
	Files    []File
	Argv     []string
	Env      []string
	Warnings []string
	// RetainedModel is the harness's existing default model that setup keeps, or "" when setup replaces it or has
	// none. Only setup knows that choice, so it travels on the plan.
	RetainedModel string
	// UsesIdP reports that the plan authenticates with Input.IdP. Setup and launch refuse a plan for an IdP without
	// it, so a harness not yet wired for sign-in profiles is never configured with the key file in their place.
	UsesIdP bool
}

// IsModelOrMetaFlag reports whether arg is a model/provider override or help/version flag.
func IsModelOrMetaFlag(arg string) bool {
	switch arg {
	case "--model", "-m", "--provider", "-h", "--help", "-v", "--version":
		return true
	}
	return strings.HasPrefix(arg, "--model=") || strings.HasPrefix(arg, "-m=") ||
		strings.HasPrefix(arg, "--provider=")
}

func hasExplicitModelOrMeta(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if IsModelOrMetaFlag(a) {
			return true
		}
	}
	return false
}

// ModelArgs prepends flag and model when args do not already specify a model, provider, help/version flag,
// or non-session management subcommand.
func ModelArgs(args []string, model, flag string) []string {
	return ModelArgsExcept(args, model, flag,
		[]string{"update", "install", "remove", "list", "config", "plugin", "commit"})
}

// ModelArgsExcept is ModelArgs with the management subcommands that must reach the tool first.
func ModelArgsExcept(args []string, model, flag string, management []string) []string {
	if len(args) == 0 {
		return []string{flag, model}
	}
	if args[0] == "--" || hasExplicitModelOrMeta(args) {
		return args
	}
	for _, command := range management {
		if args[0] == command {
			return args
		}
	}
	out := make([]string, 0, len(args)+2)
	out = append(out, flag, model)
	return append(out, args...)
}

// ReadObject parses the JSON/JSONC object at path, keeping numbers verbatim; a missing file is an empty object.
func ReadObject(path string) (map[string]any, error) {
	_, obj, err := ReadJSON(path)
	return obj, err
}

// ReadJSON is ReadObject that also returns the content of the file, for Edit; a missing file has none.
func ReadJSON(path string) ([]byte, map[string]any, error) {
	data, err := fsutil.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, map[string]any{}, nil
	} else if err != nil {
		return nil, nil, err
	}
	v, err := decodeJSON(data)
	if obj, ok := v.(map[string]any); err == nil && ok {
		return data, obj, nil
	}
	return nil, nil, fmt.Errorf("%s is not a JSON object; fix or move it, then retry", path)
}

func stripJSONC(src []byte) []byte {
	src = bytes.TrimPrefix(src, []byte("\xef\xbb\xbf"))
	out := make([]byte, 0, len(src))
	for i, inStr := 0, false; i < len(src); i++ {
		switch c := src[i]; {
		case inStr && c == '\\' && i+1 < len(src):
			out = append(out, c, src[i+1])
			i++
		case c == '"':
			inStr, out = !inStr, append(out, c)
		case !inStr && c == '/' && i+1 < len(src) && src[i+1] == '/':
			for i += 2; i < len(src) && src[i] != '\n'; i++ {
			}
			i--
		case !inStr && c == '/' && i+1 < len(src) && src[i+1] == '*':
			// A comment separates tokens like whitespace; an unterminated one stays in so decoding fails rather than
			// silently dropping the rest of the file.
			end := bytes.Index(src[i+2:], []byte("*/"))
			if end < 0 {
				return append(out, src[i:]...)
			}
			out = append(out, ' ')
			i += end + 3
		default:
			closes := !inStr && (c == '}' || c == ']')
			for j := len(out) - 1; closes && j >= 0 && out[j] <= ',' &&
				(out[j] == ',' || out[j] <= ' '); j-- {
				if out[j] == ',' {
					out[j] = ' '
					break
				}
			}
			out = append(out, c)
		}
	}
	return out
}

// Object returns parent[key] of the file at path as an object, adding an empty one when absent.
func Object(parent map[string]any, key, path string) (map[string]any, error) {
	if parent[key] == nil {
		parent[key] = map[string]any{}
	}
	if v, ok := parent[key].(map[string]any); ok {
		return v, nil
	}
	return nil, fmt.Errorf("%s: %q is not a JSON object; fix or move it, then retry", path, key)
}

// JSON renders v as 2-space indented JSON with a trailing newline. '&', '<' and '>' stay unescaped, so a key
// helper's && reads as written.
func JSON(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v) // plain structs and maps cannot fail to marshal
	return b.Bytes()
}
