// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package idp_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/idp"
)

// homeFiles reads every file under home.
func homeFiles(t *testing.T, home string) map[string]string {
	t.Helper()
	files := map[string]string{}
	_ = filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			data, _ := os.ReadFile(p)
			files[p] = string(data)
		}
		return nil
	})
	return files
}

// Peek serves what Token would, and writes nothing under the home: no cache directory, lock or token file, whether
// it used the cached token or called the source.
func TestPeekWritesNothing(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for name, tc := range map[string]struct {
		cached   *idp.TokenSet
		wantCall bool
	}{
		"cold":        {nil, true},
		"near expiry": {&idp.TokenSet{AccessToken: jwt(now.Add(time.Minute)), ExpiresAt: now.Add(time.Minute)}, true},
		"fresh":       {&idp.TokenSet{AccessToken: jwt(now.Add(time.Hour)), ExpiresAt: now.Add(time.Hour)}, false},
	} {
		home := t.TempDir()
		c := idp.Cache{UserHome: home}
		if tc.cached != nil {
			if err := c.Store(t.Context(), idp.Key{7}, *tc.cached); err != nil {
				t.Fatal(err)
			}
		}
		before := homeFiles(t, home)
		src := &countingSource{}
		tok, refreshed, err := c.Peek(t.Context(), idp.Key{7}, src)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if called := src.calls.Load() == 1; called != tc.wantCall || (refreshed != nil) != tc.wantCall {
			t.Errorf(
				"%s: source called %v, refreshed %v; want %v",
				name,
				called,
				refreshed != nil,
				tc.wantCall,
			)
		}
		if !tc.wantCall && tok != tc.cached.AccessToken {
			t.Errorf("%s: Peek returned another token than the fresh cached one", name)
		}
		if after := homeFiles(t, home); !maps.Equal(before, after) {
			t.Errorf("%s: Peek changed files: before %d, after %d", name, len(before), len(after))
		}
		if _, err := os.Stat(
			filepath.Join(home, ".cache"),
		); tc.cached == nil &&
			!errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: Peek created ~/.cache (%v)", name, err)
		}
	}
}

// Publish writes what Peek fetched, but keeps a set another process stored since, and writes nothing for a removed
// identity.
func TestPublishWritesOnlyOverTheSetItWasRefreshedFrom(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	key := idp.Key{8}
	read := func(home string) string {
		data, _ := os.ReadFile(
			filepath.Join(home, filepath.FromSlash(idp.TokensDir), key.String()+".json"),
		)
		return string(data)
	}

	home := t.TempDir()
	c := idp.Cache{UserHome: home}
	tok, refreshed, err := c.Peek(ctx, key, &countingSource{})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Publish(ctx, key, refreshed); err != nil || !strings.Contains(read(home), tok) {
		t.Errorf("publish over a cold cache: %v, cache %q", err, read(home))
	}

	home = t.TempDir()
	c = idp.Cache{UserHome: home}
	_, refreshed, err = c.Peek(ctx, key, &countingSource{})
	if err != nil {
		t.Fatal(err)
	}
	theirs := jwt(time.Now().Add(2 * time.Hour))
	if err := c.Store(
		ctx,
		key,
		idp.TokenSet{AccessToken: theirs, ExpiresAt: time.Now().Add(2 * time.Hour)},
	); err != nil {
		t.Fatal(err)
	}
	if err := c.Publish(ctx, key, refreshed); err != nil || !strings.Contains(read(home), theirs) {
		t.Errorf("publish over a newer set: %v, cache %q, want theirs kept", err, read(home))
	}

	home = t.TempDir()
	c = idp.Cache{UserHome: home, Current: func() error { return idp.ErrNotCurrent }}
	_, refreshed, err = c.Peek(ctx, key, &countingSource{})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Publish(ctx, key, refreshed); !errors.Is(err, idp.ErrNotCurrent) || read(home) != "" {
		t.Errorf("publish for a removed identity: %v, cache %q", err, read(home))
	}
	if err := c.Publish(ctx, key, nil); err != nil {
		t.Errorf("publish of nothing: %v", err)
	}
}

// Token rechecks the identity under the lock before writing a refreshed set.
func TestTokenWritesNothingForARemovedIdentity(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	c := idp.Cache{UserHome: home, Current: func() error { return idp.ErrNotCurrent }}
	if _, err := c.Token(
		t.Context(),
		idp.Key{9},
		&countingSource{},
	); !errors.Is(
		err,
		idp.ErrNotCurrent,
	) {
		t.Errorf("Token: %v, want ErrNotCurrent", err)
	}
	if _, err := os.Stat(
		filepath.Join(home, filepath.FromSlash(idp.TokensDir), idp.Key{9}.String()+".json"),
	); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("token file: %v, want none", err)
	}
}

// A cache file holding a token that cannot be sent, as a hand edit may leave, is refreshed rather than served.
func TestTokenRefreshesAnUnsendableCachedToken(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	c := idp.Cache{UserHome: home}
	key := idp.Key{10}
	if err := c.Store(
		t.Context(),
		key,
		idp.TokenSet{AccessToken: jwt(time.Now().Add(time.Hour))},
	); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, filepath.FromSlash(idp.TokensDir), key.String()+".json")
	bad := `{"access_token":"two\r\nlines","expires_at":"` + time.Now().
		Add(time.Hour).
		Format(time.RFC3339) +
		`"}`
	if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	src := &countingSource{}
	tok, err := c.Token(t.Context(), key, src)
	if err != nil || strings.ContainsAny(tok, "\r\n") || src.calls.Load() != 1 {
		t.Errorf("Token = %q, %v after %d refreshes; want one refresh", tok, err, src.calls.Load())
	}
}

// The gateway accepts only JWTs, so a fresh cached bearer value that is not one, which an earlier provider may have
// returned, is refreshed rather than served.
func TestTokenRefreshesAFreshOpaqueCachedToken(t *testing.T) {
	t.Parallel()
	c := idp.Cache{UserHome: t.TempDir()}
	key := idp.Key{11}
	if err := c.Store(
		t.Context(),
		key,
		idp.TokenSet{AccessToken: "opaque-bearer", ExpiresAt: time.Now().Add(time.Hour)},
	); err != nil {
		t.Fatal(err)
	}
	src := &countingSource{}
	tok, err := c.Token(t.Context(), key, src)
	if err != nil || tok == "opaque-bearer" || src.calls.Load() != 1 {
		t.Errorf("Token = %q, %v after %d refreshes; want one refresh", tok, err, src.calls.Load())
	}
}

// grantSource is a provider whose refresh grant is single use, as a rotating OIDC provider's is: it refuses a call
// without the grant as needing sign-in, and records each grant it is sent.
type grantSource struct{ spent []string }

func (s *grantSource) Token(_ context.Context, prev idp.TokenSet) (idp.TokenSet, error) {
	if prev.RefreshToken == "" {
		return idp.TokenSet{}, idp.ErrLoginRequired
	}
	s.spent = append(s.spent, prev.RefreshToken)
	exp := time.Now().Add(time.Hour)
	return idp.TokenSet{AccessToken: jwt(exp), RefreshToken: "rt-rotated", ExpiresAt: exp}, nil
}

// Peek never sends the cached refresh grant, which a rotating provider would replace and may revoke: a token that
// has not yet expired is used as it is, and an expired one needs sign-in. The grant stays for Token.
func TestPeekSpendsNoRefreshGrant(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for name, tc := range map[string]struct {
		expires time.Time
		wantErr error
	}{
		"near expiry": {now.Add(time.Minute), nil},
		"expired":     {now.Add(-time.Minute), idp.ErrLoginRequired},
	} {
		c := idp.Cache{UserHome: t.TempDir(), Now: func() time.Time { return now }}
		key := idp.Key{12}
		cached := idp.TokenSet{
			AccessToken:  jwt(tc.expires),
			RefreshToken: "rt-original",
			ExpiresAt:    tc.expires,
		}
		if err := c.Store(t.Context(), key, idp.TokenSet{
			AccessToken: cached.AccessToken, RefreshToken: cached.RefreshToken,
			ExpiresAt: now.Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
		// Store refuses an expired set, so the expiry is set by rewriting the file.
		path := filepath.Join(c.UserHome, filepath.FromSlash(idp.TokensDir), key.String()+".json")
		data, _ := json.Marshal(cached)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		src := &grantSource{}
		tok, refreshed, err := c.Peek(t.Context(), key, src)
		if !errors.Is(err, tc.wantErr) || len(src.spent) != 0 || refreshed != nil {
			t.Errorf("%s: Peek = %v, spent %q, refreshed %v; want %v and no grant spent",
				name, err, src.spent, refreshed != nil, tc.wantErr)
		}
		if tc.wantErr == nil && tok != cached.AccessToken {
			t.Errorf("%s: Peek returned another token than the cached one", name)
		}
		if _, err := c.Token(t.Context(), key, src); err != nil ||
			!slices.Equal(src.spent, []string{"rt-original"}) {
			t.Errorf("%s: Token after Peek = %v, spent %q; want the original grant", name, err, src.spent)
		}
	}
}

// Peek enforces MinRemaining on newly fetched tokens and on cached tokens (including those with a
// saved rotating refresh grant) while continuing not to spend the refresh grant before approval.
func TestPeekEnforcesMinRemainingWithoutSpendingRotatingGrant(t *testing.T) {
	t.Parallel()
	now := time.Now()
	shortSrc := sourceFunc(func(idp.TokenSet) (idp.TokenSet, error) {
		exp := now.Add(2 * time.Minute)
		return idp.TokenSet{AccessToken: jwt(exp), ExpiresAt: exp}, nil
	})
	c := idp.Cache{
		UserHome:     t.TempDir(),
		Now:          func() time.Time { return now },
		MinRemaining: idp.MinHelperTTL,
	}
	if _, _, err := c.Peek(t.Context(), idp.Key{19}, shortSrc); !errors.Is(err, idp.ErrShortLived) {
		t.Errorf("Peek with 120s helper token = %v, want ErrShortLived", err)
	}

	// A cached PKCE token below MinRemaining is refused without spending its rotating refresh grant.
	shortKey := idp.Key{20}
	if err := c.Store(t.Context(), shortKey, idp.TokenSet{
		AccessToken: jwt(now.Add(2 * time.Minute)), RefreshToken: "rt-keep",
		ExpiresAt: now.Add(2 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	gs := &grantSource{}
	tok, refreshed, err := c.Peek(t.Context(), shortKey, gs)
	if !errors.Is(err, idp.ErrShortLived) || refreshed != nil || tok != "" || len(gs.spent) != 0 {
		t.Errorf(
			"Peek rotating grant (120s left) = %q, %v, %v (spent %q); want ErrShortLived and no grant spent",
			tok,
			refreshed,
			err,
			gs.spent,
		)
	}

	// A cached PKCE token within RefreshMargin (5m) but above MinHelperTTL (4m) is still returned
	// without spending its rotating refresh grant.
	usableKey := idp.Key{21}
	usableExp := now.Add(270 * time.Second)
	usableTok := jwt(usableExp)
	if err := c.Store(t.Context(), usableKey, idp.TokenSet{
		AccessToken: usableTok, RefreshToken: "rt-keep-usable", ExpiresAt: usableExp,
	}); err != nil {
		t.Fatal(err)
	}
	gs2 := &grantSource{}
	tok, refreshed, err = c.Peek(t.Context(), usableKey, gs2)
	if err != nil || refreshed != nil || tok != usableTok || len(gs2.spent) != 0 {
		t.Errorf(
			"Peek rotating grant (270s left) = %q, %v, %v (spent %q); want cached token and no grant spent",
			tok,
			refreshed,
			err,
			gs2.spent,
		)
	}
}
