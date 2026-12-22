// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package idp_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/idp"
)

func TestTokenIsServedFromCacheOnlyWithMoreThanRefreshMarginLeft(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	now := time.Unix(1_800_000_000, 0)
	cached := idp.TokenSet{AccessToken: jwt(now.Add(time.Hour)), RefreshToken: "rt-old"}
	for _, tc := range []struct {
		name      string
		left      time.Duration
		refreshes bool
	}{
		{"well before expiry", time.Hour, false},
		{"just over the margin", idp.RefreshMargin + time.Second, false},
		{"exactly at the margin", idp.RefreshMargin, true},
		{"inside the margin", idp.RefreshMargin - time.Second, true},
		{"expired", -time.Minute, true},
	} {
		c := idp.Cache{UserHome: home, Now: func() time.Time { return now }}
		cached.ExpiresAt = now.Add(tc.left)
		// Store refuses an expired set, so it is stored as it was when signed in, an hour earlier.
		signIn := idp.Cache{UserHome: home, Now: func() time.Time { return now.Add(-time.Hour) }}
		if err := signIn.Store(t.Context(), idp.Key{2}, cached); err != nil {
			t.Fatal(err)
		}
		src := &countingSource{prev: make(chan idp.TokenSet, 1), exp: now.Add(2 * time.Hour)}
		got, err := c.Token(t.Context(), idp.Key{2}, src)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if refreshed := src.calls.Load() == 1; refreshed != tc.refreshes {
			t.Errorf("%s: refreshed = %v, want %v", tc.name, refreshed, tc.refreshes)
		}
		if !tc.refreshes && got != cached.AccessToken {
			t.Errorf("%s: got a token other than the cached one", tc.name)
		}
		if tc.refreshes {
			if prev := <-src.prev; prev.RefreshToken != "rt-old" {
				t.Errorf("%s: source saw refresh token %q, want the cached one", tc.name, prev.RefreshToken)
			}
		}
	}
}

func TestRefreshKeepsTheRefreshTokenWhenTheProviderOmitsIt(t *testing.T) {
	t.Parallel()
	c := idp.Cache{UserHome: t.TempDir()}
	if err := c.Store(
		t.Context(),
		idp.Key{3},
		idp.TokenSet{AccessToken: "old", RefreshToken: "rt-keep"},
	); err != nil {
		t.Fatal(err)
	}
	src := sourceFunc(func(prev idp.TokenSet) (idp.TokenSet, error) {
		return idp.TokenSet{AccessToken: "new", ExpiresAt: time.Now().Add(time.Hour)}, nil
	})
	if _, err := c.Token(t.Context(), idp.Key{3}, src); err != nil {
		t.Fatal(err)
	}
	var seen string
	src = func(prev idp.TokenSet) (idp.TokenSet, error) {
		seen = prev.RefreshToken
		return idp.TokenSet{AccessToken: "newer", ExpiresAt: time.Now().Add(3 * time.Hour)}, nil
	}
	c.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if _, err := c.Token(t.Context(), idp.Key{3}, src); err != nil {
		t.Fatal(err)
	}
	if seen != "rt-keep" {
		t.Fatalf("second refresh saw refresh token %q, want rt-keep", seen)
	}
}

func TestRefreshRefusesAMalformedAccessTokenAndKeepsTheCache(t *testing.T) {
	t.Parallel()
	c := idp.Cache{UserHome: t.TempDir()}
	src := sourceFunc(func(idp.TokenSet) (idp.TokenSet, error) {
		return idp.TokenSet{AccessToken: "two\r\nlines", ExpiresAt: time.Now().Add(time.Hour)}, nil
	})
	if _, err := c.Token(t.Context(), idp.Key{4}, src); err == nil {
		t.Fatal("a token with a line break was accepted")
	}
	matches, _ := filepath.Glob(filepath.Join(c.UserHome, filepath.FromSlash(idp.TokensDir), "*.json"))
	if len(matches) != 0 {
		t.Fatalf("cache files written: %v", matches)
	}
}

// Every goroutine opens its own lock file handle, so this exercises flock and LockFileEx, not an in-process mutex.
func TestConcurrentCallersRefreshOnce(t *testing.T) {
	t.Parallel()
	c := idp.Cache{UserHome: t.TempDir()}
	src := &countingSource{hold: 100 * time.Millisecond}
	const callers = 20
	start := make(chan struct{})
	tokens := make([]string, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() {
			<-start
			tokens[i], errs[i] = c.Token(t.Context(), idp.Key{5}, src)
		})
	}
	close(start)
	wg.Wait()
	if n := src.calls.Load(); n != 1 {
		t.Fatalf("%d upstream refreshes for %d callers, want 1", n, callers)
	}
	for i := range callers {
		if errs[i] != nil || tokens[i] != tokens[0] {
			t.Fatalf("caller %d: %q, %v; want the one refreshed token", i, tokens[i], errs[i])
		}
	}
}

func TestConcurrentProcessesRefreshOnce(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	log := filepath.Join(t.TempDir(), "refreshes")
	const children = 6
	type child struct {
		cmd *exec.Cmd
		out strings.Builder
		err strings.Builder
	}
	var kids []*child
	var releases []func() error
	for range children {
		k := &child{cmd: exec.Command(os.Args[0], "-test.run=^$")}
		k.cmd.Env = append(os.Environ(), raceExit, modeVar+"=refresh", homeVar+"="+home, logVar+"="+log)
		k.cmd.Stdout, k.cmd.Stderr = &k.out, &k.err
		stdin, err := k.cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := k.cmd.Start(); err != nil {
			t.Fatal(err)
		}
		kids = append(kids, k)
		releases = append(releases, stdin.Close)
	}
	for _, release := range releases {
		_ = release()
	}
	var first string
	for i, k := range kids {
		if err := k.cmd.Wait(); err != nil {
			t.Fatalf("child %d: %v: %s", i, err, k.err.String())
		}
		tok := strings.TrimSpace(k.out.String())
		if first == "" {
			first = tok
		}
		if tok == "" || tok != first {
			t.Errorf("child %d printed %q, want the one refreshed token %q", i, tok, first)
		}
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(string(data), "\n"); lines != 1 {
		t.Fatalf("%d upstream refreshes across %d processes, want 1:\n%s", lines, children, data)
	}
}

func TestTokenGivesUpWhenAnotherRefreshHoldsTheLock(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	holding, release := make(chan struct{}), make(chan struct{})
	slow := sourceFunc(func(idp.TokenSet) (idp.TokenSet, error) {
		close(holding)
		<-release
		return idp.TokenSet{AccessToken: "slow", ExpiresAt: time.Now().Add(time.Hour)}, nil
	})
	done := make(chan error, 1)
	go func() {
		_, err := idp.Cache{UserHome: home}.Token(t.Context(), idp.Key{6}, slow)
		done <- err
	}()
	<-holding
	waiter := idp.Cache{UserHome: home, LockWait: 100 * time.Millisecond}
	_, err := waiter.Token(t.Context(), idp.Key{6}, &countingSource{})
	close(release)
	if !errors.Is(err, idp.ErrLockTimeout) {
		t.Fatalf("waiter: %v, want ErrLockTimeout", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestTokenFilesAreUserOnly(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows carries access in the DACL, which fsutil's own tests check")
	}
	home := t.TempDir()
	c := idp.Cache{UserHome: home}
	if _, err := c.Token(t.Context(), idp.Key{7}, &countingSource{}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, filepath.FromSlash(idp.TokensDir))
	for path, want := range map[string]os.FileMode{
		dir: 0o700, filepath.Join(home, ".cache", "aiven"): 0o700,
		filepath.Join(dir, idp.Key{7}.String()+".json"): 0o600,
		filepath.Join(dir, idp.Key{7}.String()+".lock"): 0o600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s: mode %v, want %v", path, got, want)
		}
	}
}

func TestCacheRefusesASymlinkedTokenDirectoryOrFile(t *testing.T) {
	t.Parallel()
	elsewhere := t.TempDir()
	for name, plant := range map[string]func(home string) error{
		"directory": func(home string) error {
			if err := os.MkdirAll(filepath.Join(home, ".cache", "aiven"), 0o700); err != nil {
				return err
			}
			return os.Symlink(elsewhere, filepath.Join(home, filepath.FromSlash(idp.TokensDir)))
		},
		"lock": func(home string) error {
			dir := filepath.Join(home, filepath.FromSlash(idp.TokensDir))
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return err
			}
			target := filepath.Join(elsewhere, "target.lock")
			if err := os.WriteFile(target, nil, 0o600); err != nil {
				return err
			}
			return os.Symlink(target, filepath.Join(dir, idp.Key{8}.String()+".lock"))
		},
		"file": func(home string) error {
			dir := filepath.Join(home, filepath.FromSlash(idp.TokensDir))
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return err
			}
			target := filepath.Join(elsewhere, "target.json")
			if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
				return err
			}
			return os.Symlink(target, filepath.Join(dir, idp.Key{8}.String()+".json"))
		},
	} {
		home := t.TempDir()
		if err := plant(home); err != nil {
			t.Skipf("cannot create a symlink here: %v", err)
		}
		src := &countingSource{}
		if _, err := (idp.Cache{UserHome: home}).Token(t.Context(), idp.Key{8}, src); err == nil {
			t.Errorf("%s: a symlinked token %s was used", name, name)
		}
		if src.calls.Load() != 0 {
			t.Errorf("%s: refreshed through a symlink", name)
		}
	}
}

func TestDeleteRemovesOnlyThatTokenSet(t *testing.T) {
	t.Parallel()
	c := idp.Cache{UserHome: t.TempDir()}
	for _, k := range []idp.Key{{9}, {10}} {
		if err := c.Store(
			t.Context(),
			k,
			idp.TokenSet{AccessToken: jwt(time.Now().Add(time.Hour)), ExpiresAt: time.Now().Add(time.Hour)},
		); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Delete(t.Context(), idp.Key{9}); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(t.Context(), idp.Key{9}); err != nil {
		t.Fatalf("deleting an absent set: %v", err)
	}
	gone := &countingSource{}
	if _, err := c.Token(t.Context(), idp.Key{9}, gone); err != nil || gone.calls.Load() != 1 {
		t.Errorf("deleted set still served: %v, %d refreshes", err, gone.calls.Load())
	}
	kept := &countingSource{}
	if _, err := c.Token(t.Context(), idp.Key{10}, kept); err != nil || kept.calls.Load() != 0 {
		t.Errorf("sibling set lost: %v, %d refreshes", err, kept.calls.Load())
	}
}

func TestCacheKeySeparatesIdentitiesButNotScopeOrder(t *testing.T) {
	t.Parallel()
	base := pkceProfile("https://issuer.example/v2.0")
	key := idp.CacheKey("work", base)
	same := base
	same.OIDC = &idp.OIDCConfig{
		Issuer: base.OIDC.Issuer, ClientID: base.OIDC.ClientID,
		Scopes: []string{base.OIDC.Scopes[1], base.OIDC.Scopes[0]},
	}
	if idp.CacheKey("work", same) != key {
		t.Error("reordering scopes changed the cache key")
	}
	for name, edit := range map[string]func(*idp.Profile){
		"organization": func(p *idp.Profile) { p.OrganizationID = "org2b3c4d5e6f7" },
		"account":      func(p *idp.Profile) { p.Account = "someone-else" },
		"origin":       func(p *idp.Profile) { p.BaseURL = "https://other.example" },
		"issuer": func(p *idp.Profile) {
			p.OIDC = &idp.OIDCConfig{Issuer: "https://other.example", ClientID: "c", Scopes: p.OIDC.Scopes}
		},
		"scopes": func(p *idp.Profile) {
			p.OIDC = &idp.OIDCConfig{Issuer: p.OIDC.Issuer, ClientID: p.OIDC.ClientID, Scopes: []string{"openid"}}
		},
	} {
		p := base
		edit(&p)
		if idp.CacheKey("work", p) == key {
			t.Errorf("changing %s kept the cache key", name)
		}
	}
	if idp.CacheKey("home", base) == key {
		t.Error("another profile name kept the cache key")
	}
}

// One writer keeps replacing a fresh token set by rename while readers ask for it: a reader that meets the swap
// between inspecting and opening the file reads again, and none fails or refreshes.
func TestTokenReadsDuringAtomicStore(t *testing.T) {
	t.Parallel()
	c := idp.Cache{UserHome: t.TempDir()}
	key := idp.Key{11}
	set := idp.TokenSet{
		AccessToken: jwt(time.Now().Add(time.Hour)),
		ExpiresAt:   time.Now().Add(time.Hour),
	}
	if err := c.Store(t.Context(), key, set); err != nil {
		t.Fatal(err)
	}
	refresh := sourceFunc(func(idp.TokenSet) (idp.TokenSet, error) {
		return idp.TokenSet{}, errors.New("refreshed a fresh token")
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		<-start
		for range 256 {
			if ctx.Err() != nil {
				return
			}
			if err := c.Store(ctx, key, set); err != nil {
				t.Errorf("store: %v", err)
				cancel()
				return
			}
		}
	})
	for range 4 {
		wg.Go(func() {
			<-start
			for range 1024 {
				if ctx.Err() != nil {
					return
				}
				if got, err := c.Token(ctx, key, refresh); err != nil || got != set.AccessToken {
					t.Errorf("read during a store: %q, %v", got, err)
					cancel()
					return
				}
			}
		})
	}
	close(start)
	wg.Wait()
}

func TestRefreshRefusesAnExpiredTokenButReturnsAShortLivedOne(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	c := idp.Cache{UserHome: t.TempDir(), Now: func() time.Time { return now }}
	expired := sourceFunc(func(idp.TokenSet) (idp.TokenSet, error) {
		return idp.TokenSet{AccessToken: jwt(now), ExpiresAt: now}, nil
	})
	if _, err := c.Token(t.Context(), idp.Key{12}, expired); err == nil ||
		!strings.Contains(err.Error(), "already expired") {
		t.Fatalf("expired refresh: %v, want it refused", err)
	}
	matches, _ := filepath.Glob(filepath.Join(c.UserHome, filepath.FromSlash(idp.TokensDir), "*.json"))
	if len(matches) != 0 {
		t.Fatalf("expired token cached: %v", matches)
	}
	short := &countingSource{exp: now.Add(idp.RefreshMargin)}
	for i := range 2 {
		if got, err := c.Token(t.Context(), idp.Key{12}, short); err != nil || got == "" {
			t.Fatalf("short-lived refresh %d: %q, %v; want the new token", i, got, err)
		}
	}
	if n := short.calls.Load(); n != 2 {
		t.Errorf(
			"%d refreshes, want 2: a token with RefreshMargin left is returned once, never served from the cache",
			n,
		)
	}
}

// A caller that reuses a token for MinRemaining gets none that expires within it, and the refresh token the provider
// rotated while issuing the refused one is still cached for the next refresh.
func TestTokenRefusesATokenThatExpiresWithinMinRemaining(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	for _, tc := range []struct {
		name    string
		left    time.Duration
		refused bool
	}{
		{"inside the reuse window", idp.MinHelperTTL - time.Second, true},
		{"exactly at the reuse window", idp.MinHelperTTL, true},
		{"just past the reuse window", idp.MinHelperTTL + time.Second, false},
	} {
		c := idp.Cache{
			UserHome:     t.TempDir(),
			Now:          func() time.Time { return now },
			MinRemaining: idp.MinHelperTTL,
		}
		short := &countingSource{exp: now.Add(tc.left)}
		got, err := c.Token(t.Context(), idp.Key{14}, short)
		if refused := errors.Is(err, idp.ErrShortLived); refused != tc.refused || refused != (got == "") {
			t.Fatalf("%s: %q, %v; want refused = %t", tc.name, got, err, tc.refused)
		}
		var seen string
		next := sourceFunc(func(prev idp.TokenSet) (idp.TokenSet, error) {
			seen = prev.RefreshToken
			return idp.TokenSet{AccessToken: jwt(now.Add(time.Hour)), ExpiresAt: now.Add(time.Hour)}, nil
		})
		if _, err := c.Token(t.Context(), idp.Key{14}, next); err != nil || seen != "rt-next" {
			t.Errorf("%s: next refresh saw refresh token %q, %v; want the rotated one", tc.name, seen, err)
		}
	}
}

func TestTokenRequiresKnownExpiryWhenMinRemainingIsPositive(t *testing.T) {
	t.Parallel()
	c := idp.Cache{UserHome: t.TempDir()}
	key := idp.Key{14}
	const access = "e30.e30.sig"
	initial := sourceFunc(func(idp.TokenSet) (idp.TokenSet, error) {
		return idp.TokenSet{AccessToken: access, RefreshToken: "rt-first"}, nil
	})
	if got, err := c.Token(t.Context(), key, initial); err != nil || got != access {
		t.Fatalf("Token without a minimum returned %d bytes, %v; want the access token", len(got), err)
	}

	c.MinRemaining = idp.MinHelperTTL
	rotate := sourceFunc(func(prev idp.TokenSet) (idp.TokenSet, error) {
		if prev.RefreshToken != "rt-first" {
			t.Error("source did not receive the original refresh grant")
		}
		return idp.TokenSet{AccessToken: access, RefreshToken: "rt-rotated"}, nil
	})
	if got, err := c.Token(t.Context(), key, rotate); got != "" || err == nil ||
		!strings.Contains(err.Error(), "unknown expiry") {
		t.Errorf(
			"Token with a minimum returned %d bytes, %v; want an unknown-expiry error",
			len(got),
			err,
		)
	}

	future := time.Now().Add(time.Hour)
	next := sourceFunc(func(prev idp.TokenSet) (idp.TokenSet, error) {
		if prev.RefreshToken != "rt-rotated" {
			t.Error("source did not receive the rotated refresh grant")
		}
		return idp.TokenSet{AccessToken: jwt(future), ExpiresAt: future}, nil
	})
	if got, err := c.Token(t.Context(), key, next); err != nil || got == "" {
		t.Errorf(
			"Token after rotation returned %d bytes, %v; want a token with a usable expiry",
			len(got),
			err,
		)
	}
}

func TestRefreshCallsTheSourcePastAFreshToken(t *testing.T) {
	t.Parallel()
	c := idp.Cache{UserHome: t.TempDir()}
	src := &countingSource{}
	first, err := c.Token(t.Context(), idp.Key{15}, src)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := c.Token(t.Context(), idp.Key{15}, src); err != nil || again != first {
		t.Fatalf("Token = %q, %v; want the fresh cached token", again, err)
	}
	refreshed, err := c.Refresh(t.Context(), idp.Key{15}, src)
	if err != nil || refreshed == first || src.calls.Load() != 2 {
		t.Fatalf(
			"Refresh = %v after %d source calls; want a new token from a second call",
			err,
			src.calls.Load(),
		)
	}
	if got, err := c.Token(t.Context(), idp.Key{15}, src); err != nil || got != refreshed {
		t.Errorf("Token after Refresh = %v; want the refreshed token", err)
	}

	// Returning the same access token with rotated refresh token and different expiry still
	// reports ErrUnchanged while persisting the rotated refresh token.
	sameAccess := refreshed
	rotatedSrc := sourceFunc(func(_ idp.TokenSet) (idp.TokenSet, error) {
		return idp.TokenSet{
			AccessToken:  sameAccess,
			RefreshToken: "rt-rotated",
			ExpiresAt:    time.Now().Add(2 * time.Hour),
		}, nil
	})
	if _, err := c.Refresh(t.Context(), idp.Key{15}, rotatedSrc); !errors.Is(err, idp.ErrUnchanged) {
		t.Fatalf("Refresh with unchanged access token and rotated metadata = %v, want ErrUnchanged", err)
	}
	var seenRT string
	nextSrc := sourceFunc(func(prev idp.TokenSet) (idp.TokenSet, error) {
		seenRT = prev.RefreshToken
		exp := time.Now().Add(3 * time.Hour)
		return idp.TokenSet{AccessToken: jwt(exp), ExpiresAt: exp}, nil
	})
	if _, err := c.Refresh(t.Context(), idp.Key{15}, nextSrc); err != nil ||
		seenRT != "rt-rotated" {
		t.Errorf("subsequent refresh saw refresh token %q, err=%v; want rt-rotated", seenRT, err)
	}
}

func TestForcedRefreshReusesReplacementWhileWaitingForLock(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	c := idp.Cache{
		UserHome:     t.TempDir(),
		Now:          func() time.Time { return now },
		MinRemaining: idp.MinHelperTTL,
	}
	key := idp.Key{16}
	oldExpiry := now.Add(time.Hour)
	if err := c.Store(t.Context(), key, idp.TokenSet{
		AccessToken: jwt(oldExpiry), ExpiresAt: oldExpiry,
	}); err != nil {
		t.Fatal(err)
	}
	expiry := now.Add(270 * time.Second)
	replacement := jwt(expiry)
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	src := sourceFunc(func(_ idp.TokenSet) (idp.TokenSet, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return idp.TokenSet{AccessToken: replacement, ExpiresAt: expiry}, nil
	})
	refresh := func(ctx context.Context, result chan<- error) {
		got, err := c.Refresh(ctx, key, src)
		if err == nil && got != replacement {
			err = errors.New("refresh returned an unexpected access token")
		}
		result <- err
	}
	first := make(chan error, 1)
	go refresh(t.Context(), first)
	select {
	case <-entered:
	case err := <-first:
		t.Fatalf("first refresh returned before calling the source: %v", err)
	}
	waitCtx := &lockWaitContext{Context: t.Context(), waiting: make(chan struct{})}
	waiter := make(chan error, 1)
	go refresh(waitCtx, waiter)
	select {
	case <-waitCtx.waiting:
	case err := <-waiter:
		close(release)
		firstErr := <-first
		t.Fatalf(
			"second refresh returned before waiting for the lock: %v (first refresh: %v)",
			err,
			firstErr,
		)
	}
	close(release)
	if err := <-first; err != nil {
		t.Errorf("first refresh: %v", err)
	}
	if err := <-waiter; err != nil {
		t.Errorf("waiting refresh: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("upstream refreshes = %d, want one", got)
	}
}

// acquire checks Done after a failed lock attempt, after the refresh has read the previous token.
type lockWaitContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *lockWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestStoreRefusesAnExpiredToken(t *testing.T) {
	t.Parallel()
	c := idp.Cache{UserHome: t.TempDir()}
	past := time.Now().Add(-time.Second)
	if err := c.Store(
		t.Context(),
		idp.Key{13},
		idp.TokenSet{AccessToken: jwt(past), ExpiresAt: past},
	); err == nil {
		t.Fatal("an expired sign-in was stored")
	}
}

type sourceFunc func(prev idp.TokenSet) (idp.TokenSet, error)

func (f sourceFunc) Token(
	_ context.Context,
	prev idp.TokenSet,
) (idp.TokenSet, error) {
	return f(prev)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A healthy PKCE refresh runs discovery and token exchange sequentially. The cache lock wait
// outlasts both together, so a concurrent waiter receives the holder's token instead of timing out.
func TestPKCERefreshWaiterOutlastsSlowDiscoveryAndExchange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Now()
	cache := idp.Cache{UserHome: t.TempDir()}
	key := idp.Key{16}
	if err := cache.Store(ctx, key, idp.TokenSet{
		AccessToken:  jwt(now.Add(30 * time.Second)),
		RefreshToken: "fixture-refresh",
		ExpiresAt:    now.Add(30 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	wantTok := jwt(now.Add(time.Hour))
	started := make(chan struct{})
	delay := func(r *http.Request, d time.Duration) error {
		tmr := time.NewTimer(d)
		defer tmr.Stop()
		select {
		case <-r.Context().Done():
			return r.Context().Err()
		case <-tmr.C:
			return nil
		}
	}
	src := idp.OIDCClient{
		Issuer:   "https://issuer.example",
		ClientID: "fixture",
		Scopes:   []string{"openid"},
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodGet {
				close(started)
				if err := delay(r, 5*time.Second); err != nil {
					return nil, err
				}
				body := `{"issuer":"https://issuer.example",` +
					`"authorization_endpoint":"https://issuer.example/auth",` +
					`"token_endpoint":"https://issuer.example/token"}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(body)),
				}, nil
			}
			if err := delay(r, 5*time.Second); err != nil {
				return nil, err
			}
			body := `{"access_token":"` + wantTok + `","expires_in":3600}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		})},
	}
	holderErr := make(chan error, 1)
	go func() {
		_, err := cache.Token(ctx, key, src)
		holderErr <- err
	}()
	select {
	case <-started:
	case err := <-holderErr:
		t.Fatalf("refresh ended before discovery: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	unused := sourceFunc(func(idp.TokenSet) (idp.TokenSet, error) {
		return idp.TokenSet{}, errors.New("waiter must reuse the holder's token")
	})
	got, err := cache.Token(ctx, key, unused)
	if err != nil {
		t.Fatalf("waiter: %v", err)
	}
	if got != wantTok {
		t.Errorf("waiter token mismatch")
	}
	if err := <-holderErr; err != nil {
		t.Fatalf("holder: %v", err)
	}
}

// Delete keeps the cached token set when Current reports the identity is still active, and fails
// closed on an unexpected Current error. StoreCommit holds the key's lock across commit and rolls
// back an uncommitted token file on failure.
func TestDeleteAndStoreCommitCoordinateUnderKeyLock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	home := t.TempDir()
	key := idp.Key{17}
	tok := idp.TokenSet{
		AccessToken: jwt(time.Now().Add(time.Hour)),
		ExpiresAt:   time.Now().Add(time.Hour),
	}
	file := filepath.Join(home, filepath.FromSlash(idp.TokensDir), key.String()+".json")

	// StoreCommit rolls back when commit fails and identity is not current.
	cNotCurrent := idp.Cache{UserHome: home, Current: func() error { return idp.ErrNotCurrent }}
	commitErr := errors.New("disk full")
	if err := cNotCurrent.StoreCommit(
		ctx,
		key,
		tok,
		func() error { return commitErr },
	); !errors.Is(
		err,
		commitErr,
	) {
		t.Fatalf("StoreCommit err = %v, want %v", err, commitErr)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("token file after rolled-back StoreCommit: %v, want none", err)
	}

	// StoreCommit keeps key.lock held across commit, so a concurrent Delete waits until commit
	// publishes the identity and then leaves the token file in place.
	entered, release := make(chan struct{}), make(chan struct{})
	var published atomic.Bool
	currentFn := func() error {
		if published.Load() {
			return nil
		}
		return idp.ErrNotCurrent
	}
	c := idp.Cache{UserHome: home, Current: currentFn}
	storeErr := make(chan error, 1)
	go func() {
		storeErr <- c.StoreCommit(ctx, key, tok, func() error {
			close(entered)
			<-release
			published.Store(true)
			return nil
		})
	}()
	<-entered
	delErr := make(chan error, 1)
	go func() {
		delErr <- c.Delete(ctx, key)
	}()
	select {
	case err := <-delErr:
		t.Fatalf("Delete returned (%v) while StoreCommit held the key lock", err)
	case <-time.After(60 * time.Millisecond):
	}
	close(release)
	if err := <-storeErr; err != nil {
		t.Fatalf("StoreCommit: %v", err)
	}
	if err := <-delErr; err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("token file erased despite Current reporting active: %v", err)
	}

	// Unexpected Current error fails closed without removing the token file.
	ioErr := errors.New("permission denied")
	cFail := idp.Cache{UserHome: home, Current: func() error { return ioErr }}
	if err := cFail.Delete(ctx, key); !errors.Is(err, ioErr) {
		t.Fatalf("Delete with I/O error = %v, want %v", err, ioErr)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("token file removed on Current error: %v", err)
	}

	// Once identity is gone, Delete removes the token file.
	published.Store(false)
	if err := c.Delete(ctx, key); err != nil {
		t.Fatalf("Delete after removal: %v", err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("token file after Delete: %v, want none", err)
	}
}
