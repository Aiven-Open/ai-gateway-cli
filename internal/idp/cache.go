// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package idp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/fsutil"
	"github.com/aiven-open/ai-gateway-cli/internal/redact"
)

// TokensDir holds one token set per cache key under the user's home, each file mode 0600.
const TokensDir = ".cache/aiven/ai-gateway-tokens"

// RefreshMargin is how long before expiry a cached token stops being handed out. The tools re-run the token command
// every 4 minutes, so a token returned with more than 5 minutes left outlives every request made with it.
const RefreshMargin = 300 * time.Second

// MinHelperTTL is how long the tools reuse a token the token command printed: Codex's refresh
// interval and Claude Code's helper TTL. A token that expires sooner would expire while a tool
// still sends it, so the token command refuses one.
const MinHelperTTL = 240 * time.Second

// lockWait bounds the wait for another process's refresh. It outlasts a full PKCE refresh
// (discovery plus token exchange, each bounded by requestTimeout) and exec/entra-az
// commandTimeout, so a waiter gives up only on a refresh that is itself stuck.
const lockWait = 2*requestTimeout + time.Second

const lockPoll = 20 * time.Millisecond

// ErrLockTimeout means another process held the refresh lock for the whole wait.
var ErrLockTimeout = errors.New("another process is still refreshing this token; retry")

// TokenSet is what the cache keeps for one identity.
type TokenSet struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	// ExpiresAt is when AccessToken expires; zero when unknown, which never counts as fresh.
	ExpiresAt time.Time `json:"expires_at"`
}

// same reports whether t and u are the same token set, wherever their expiry times were decoded.
func (t TokenSet) same(u TokenSet) bool {
	return t.AccessToken == u.AccessToken && t.RefreshToken == u.RefreshToken &&
		t.ExpiresAt.Equal(u.ExpiresAt)
}

// fresh reports whether t may be handed out at now: it holds a sendable compact JWS, which a hand-edited or damaged
// cache file, or an opaque bearer value a provider once returned, may not, that expires more than RefreshMargin
// later. Any other cached value is refreshed rather than served, since the gateway accepts only JWTs.
func (t TokenSet) fresh(now time.Time) bool {
	return t.live(now) && t.ExpiresAt.Sub(now) > RefreshMargin
}

// live reports whether t holds a sendable compact JWS that has not yet expired at now.
func (t TokenSet) live(now time.Time) bool {
	return validAccessToken(t.AccessToken) && redact.JWSShaped(t.AccessToken) &&
		!t.ExpiresAt.IsZero() && t.ExpiresAt.After(now)
}

// Source obtains a new token set. prev is the cached set, possibly expired or empty, whose refresh token a source
// may use; a source that cannot refresh without the user returns ErrLoginRequired.
type Source interface {
	Token(ctx context.Context, prev TokenSet) (TokenSet, error)
}

// ErrLoginRequired means only an interactive sign-in can produce a token.
var ErrLoginRequired = errors.New("sign-in required")

// Key names one cached identity. It is a SHA-256, so it is safe as a file name whatever the profile holds.
type Key [sha256.Size]byte

func (k Key) String() string { return hex.EncodeToString(k[:]) }

// CacheKey partitions the cache by everything that decides whose token it is and what it grants, so changing the
// account, organization, issuer, client, audience or scopes of a profile never reuses another identity's token.
func CacheKey(name string, p Profile) Key {
	id := struct {
		Name, BaseURL, Organization, Account string
		Provider                             Provider
		Issuer, ClientID, Tenant, Resource   string
		Scopes                               []string
		Command                              []string
	}{
		Name:         name,
		BaseURL:      p.BaseURL,
		Organization: p.OrganizationID,
		Account:      p.Account,
		Provider:     p.Provider,
	}
	if p.OIDC != nil {
		id.Issuer, id.ClientID = p.OIDC.Issuer, p.OIDC.ClientID
		id.Scopes = slices.Sorted(slices.Values(p.OIDC.Scopes))
	}
	if p.EntraAz != nil {
		id.Tenant, id.Resource = p.EntraAz.Tenant, p.EntraAz.Resource
	}
	if p.Exec != nil {
		id.Command = append([]string{p.Exec.Command}, p.Exec.Args...)
	}
	data, _ := json.Marshal(id)
	return sha256.Sum256(data)
}

// Cache keeps token sets under UserHome and serialises their refresh across processes.
type Cache struct {
	UserHome string
	// Now defaults to time.Now.
	Now func() time.Time
	// LockWait defaults to 17 seconds.
	LockWait time.Duration
	// Current, when set, is called under the key's lock just before Token or Publish writes a refreshed token set, and
	// its error stops the write. It rechecks that the identity still exists: deleting a profile and then its key
	// under that lock means a refresh that started before the deletion cannot publish a token after it.
	Current func() error
	// MinRemaining, when positive, makes Token and Refresh refuse a token whose known expiry is MinRemaining or less
	// away with ErrShortLived. The check follows the write, so a refresh token the provider rotated is kept.
	MinRemaining time.Duration
}

// ErrNotCurrent means the identity a token was being refreshed for no longer exists, so the token was not cached.
var ErrNotCurrent = errors.New("the sign-in profile was removed or changed; no token was cached")

// ErrShortLived means the provider issued an access token that expires before a caller would stop reusing it.
var ErrShortLived = errors.New("the identity provider issued an access token that expires too soon")

// ErrUnchanged means a forced refresh returned the exact same access token that was already cached.
var ErrUnchanged = errors.New("the identity provider returned the same access token on refresh")

// TokenDigest returns the lowercase hex SHA-256 digest of accessToken, or "" when empty.
// Callers pass this non-secret identity to Cache.Refresh so concurrent or delayed retries
// for the same refused token share one upstream refresh without carrying the token.
func TokenDigest(accessToken string) string {
	if accessToken == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(accessToken))
	return hex.EncodeToString(sum[:])
}

// ValidTokenDigest reports whether s is a lowercase 64-hex-digit SHA-256 digest.
func ValidTokenDigest(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Token returns a cached access token with more than RefreshMargin left, or refreshes it through src. A refresh holds
// a lock file for key and reads the cache again once it has it, so of many callers racing on an expiring token, in
// this or other processes, one calls src and the rest return what it stored. A live token src returns with
// RefreshMargin or less left still goes to that caller, unless MinRemaining refuses it; the next caller refreshes it
// again.
func (c Cache) Token(ctx context.Context, key Key, src Source) (string, error) {
	return c.token(ctx, key, src, false, "")
}

// Refresh is Token for a caller whose token the gateway refused: it calls src even when the cached token is fresh.
// refusedDigest, when nonempty, is TokenDigest of the refused access token; if the cache already holds a fresh token
// with a different access-token digest (before or under the lock), Refresh returns it without calling src, so
// concurrent or delayed retries for the same refused token share one upstream refresh. When refusedDigest is empty,
// callers racing on the lock compare against the access-token digest read before waiting.
func (c Cache) Refresh(
	ctx context.Context,
	key Key,
	src Source,
	refusedDigest string,
) (string, error) {
	return c.token(ctx, key, src, true, refusedDigest)
}

func (c Cache) token(
	ctx context.Context,
	key Key,
	src Source,
	force bool,
	refusedDigest string,
) (string, error) {
	d, err := c.open()
	if err != nil {
		return "", err
	}
	defer func() { _ = d.Close() }()
	seen, err := settled(func() (TokenSet, error) { return readTokens(d, key) })
	switch {
	case errors.Is(err, fsutil.ErrChanged):
		// Writers kept replacing the file; under the lock none can.
	case err != nil:
		return "", err
	case c.reusableFor(seen, c.now(), force, refusedDigest):
		return c.lasting(seen)
	}
	unlock, err := acquire(ctx, d, key.String()+".lock", c.lockWait())
	if err != nil {
		return "", err
	}
	defer unlock()
	cached, err := readTokens(d, key)
	if err != nil {
		return "", err
	}
	target := refusedDigest
	if target == "" {
		target = TokenDigest(seen.AccessToken)
	}
	if c.reusableFor(cached, c.now(), force, target) {
		return c.lasting(cached)
	}
	next, err := src.Token(ctx, cached)
	if err != nil {
		return "", err
	}
	if err := c.usable(next); err != nil {
		return "", err
	}
	if next.RefreshToken == "" {
		// A refresh response may omit the refresh token, which then stays valid.
		next.RefreshToken = cached.RefreshToken
	}
	if err := c.current(); err != nil {
		return "", err
	}
	if err := writeTokens(d, key, next); err != nil {
		return "", err
	}
	// Compare access-token identity independently of rotated refresh tokens or expiry metadata.
	baseline := refusedDigest
	if baseline == "" {
		baseline = TokenDigest(cached.AccessToken)
	}
	if force && baseline != "" && TokenDigest(next.AccessToken) == baseline {
		return "", ErrUnchanged
	}
	return c.lasting(next)
}

// reusableFor reports whether t satisfies a normal read (fresh beyond RefreshMargin) or a forced
// refresh whose refused token has already been replaced by a token this cache's helper contract accepts.
func (c Cache) reusableFor(t TokenSet, now time.Time, force bool, refused string) bool {
	if !force {
		return t.fresh(now)
	}
	if refused == "" || TokenDigest(t.AccessToken) == refused {
		return false
	}
	if t.fresh(now) {
		return true
	}
	return c.MinRemaining > 0 && t.AccessToken != "" && !t.ExpiresAt.IsZero() &&
		t.ExpiresAt.Sub(now) > c.MinRemaining
}

// lasting returns t's access token unless MinRemaining refuses it. An unknown expiry is not refused: it is never
// cached as fresh, so the next caller refreshes it.
func (c Cache) lasting(t TokenSet) (string, error) {
	if c.MinRemaining <= 0 || t.ExpiresAt.IsZero() {
		return t.AccessToken, nil
	}
	if left := t.ExpiresAt.Sub(c.now()); left <= c.MinRemaining {
		return "", fmt.Errorf(
			"%w: it has %s left, and tools reuse a token for %s; "+
				"raise the access token lifetime at the identity provider",
			ErrShortLived, max(left, 0).Round(time.Second), c.MinRemaining,
		)
	}
	return t.AccessToken, nil
}

// Refreshed is a token set Peek obtained from a source and has not written; Publish writes it.
type Refreshed struct {
	prev, next TokenSet
}

// Peek returns key's access token as Token does, but changes nothing: it creates and writes nothing under UserHome,
// no directory, lock file or token file, and spends no refresh grant at the provider. A fresh cached token is
// returned as it is, with a nil Refreshed. Otherwise src is called, unlocked, with the cached set less its refresh
// token, and its token is returned with the Refreshed set, which the caller may Publish once writing is allowed. A
// provider that rotates its refresh token, such as oidc-pkce, then needs the user: an identity provider may revoke a
// grant once its replacement is issued, and an unpublished replacement would be lost. Such a source returns
// ErrLoginRequired, after which a cached token that has not yet expired and satisfies MinRemaining is returned as it
// is; otherwise the error is.
func (c Cache) Peek(ctx context.Context, key Key, src Source) (string, *Refreshed, error) {
	cached, err := c.peek(key)
	if err != nil {
		return "", nil, err
	}
	if cached.fresh(c.now()) {
		tok, err := c.lasting(cached)
		return tok, nil, err
	}
	unspent := cached
	unspent.RefreshToken = ""
	next, err := src.Token(ctx, unspent)
	if errors.Is(err, ErrLoginRequired) && cached.live(c.now()) {
		tok, err := c.lasting(cached)
		return tok, nil, err
	}
	if err != nil {
		return "", nil, err
	}
	if err := c.usable(next); err != nil {
		return "", nil, err
	}
	if _, err := c.lasting(next); err != nil {
		return "", nil, err
	}
	if next.RefreshToken == "" {
		next.RefreshToken = cached.RefreshToken
	}
	return next.AccessToken, &Refreshed{prev: cached, next: next}, nil
}

// Publish writes r, from Peek, as key's token set, unless another process has replaced the set r was refreshed from
// since, whose newer set then stays, or r's token has expired. A nil r writes nothing.
func (c Cache) Publish(ctx context.Context, key Key, r *Refreshed) error {
	if r == nil {
		return nil
	}
	d, err := c.open()
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	unlock, err := acquire(ctx, d, key.String()+".lock", c.lockWait())
	if err != nil {
		return err
	}
	defer unlock()
	cached, err := readTokens(d, key)
	if err != nil {
		return err
	}
	if !cached.same(r.prev) || c.usable(r.next) != nil {
		return nil
	}
	if err := c.current(); err != nil {
		return err
	}
	return writeTokens(d, key, r.next)
}

// peek reads key's token set without creating anything: a missing cache directory is an empty set.
func (c Cache) peek(key Key) (TokenSet, error) {
	d, err := openExisting(c.UserHome, ".cache", "aiven/ai-gateway-tokens", privateMask)
	if errors.Is(err, os.ErrNotExist) {
		return TokenSet{}, nil
	}
	if err != nil {
		return TokenSet{}, err
	}
	defer func() { _ = d.Close() }()
	cached, err := settled(func() (TokenSet, error) { return readTokens(d, key) })
	if errors.Is(err, fsutil.ErrChanged) {
		// Another process keeps replacing it; refreshing from nothing is still correct, and Publish then keeps theirs.
		return TokenSet{}, nil
	}
	return cached, err
}

func (c Cache) current() error {
	if c.Current == nil {
		return nil
	}
	return c.Current()
}

// Store saves t, from an interactive sign-in, as key's token set.
func (c Cache) Store(ctx context.Context, key Key, t TokenSet) error {
	return c.StoreCommit(ctx, key, t, nil)
}

// StoreCommit saves t as key's token set and runs commit while holding key's lock, so a concurrent
// Delete cannot remove t before commit publishes the profile that names key. When commit fails,
// StoreCommit removes key's token file unless Current still reports the identity as current.
func (c Cache) StoreCommit(
	ctx context.Context,
	key Key,
	t TokenSet,
	commit func() error,
) error {
	if err := c.usable(t); err != nil {
		return err
	}
	d, err := c.open()
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	unlock, err := acquire(ctx, d, key.String()+".lock", c.lockWait())
	if err != nil {
		return err
	}
	defer unlock()
	if err := c.usable(t); err != nil {
		return err
	}
	if err := writeTokens(d, key, t); err != nil {
		return err
	}
	if commit == nil {
		return nil
	}
	if err := commit(); err != nil {
		if c.Current == nil || errors.Is(c.Current(), ErrNotCurrent) {
			_ = d.Remove(key.String() + ".json")
		}
		return err
	}
	return nil
}

// Delete removes key's token set; an absent one is not an error. When Current is set, Delete
// rechecks it under the key's lock and keeps the token set if the identity is still current, so a
// logout racing a new sign-in for the same profile cannot erase the new login's tokens. The lock
// file stays: removing it while another process holds it would let a third lock a new file and
// refresh alongside.
func (c Cache) Delete(ctx context.Context, key Key) error {
	d, err := c.open()
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	unlock, err := acquire(ctx, d, key.String()+".lock", c.lockWait())
	if err != nil {
		return err
	}
	defer unlock()
	if c.Current != nil {
		if err := c.Current(); err == nil {
			return nil
		} else if !errors.Is(err, ErrNotCurrent) {
			return err
		}
	}
	name := key.String() + ".json"
	if err := d.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", filepath.Join(d.Path, name), err)
	}
	return nil
}

// usable refuses a token set a provider returned that cannot be sent or has already expired. An unknown expiry is
// accepted, since the cache never serves it.
func (c Cache) usable(t TokenSet) error {
	if !validAccessToken(t.AccessToken) {
		return errors.New("identity provider returned a malformed access token")
	}
	if !t.ExpiresAt.IsZero() && !t.ExpiresAt.After(c.now()) {
		return errors.New("identity provider returned an access token that has already expired")
	}
	return nil
}

func (c Cache) open() (*fsutil.Dir, error) {
	return openUnder(c.UserHome, ".cache", "aiven/ai-gateway-tokens", privateMask)
}

func (c Cache) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c Cache) lockWait() time.Duration {
	if c.LockWait > 0 {
		return c.LockWait
	}
	return lockWait
}

// settledReads bounds how often settled reads a file that another process keeps replacing.
const settledReads = 3

// settled runs read again while an atomic replacement swaps the file between its inspection and its open, up to
// settledReads times in all. Each read checks what it finds, so a symlink or special file swapped in is still refused.
func settled[T any](read func() (T, error)) (T, error) {
	var (
		v   T
		err error
	)
	for range settledReads {
		if v, err = read(); !errors.Is(err, fsutil.ErrChanged) {
			break
		}
	}
	return v, err
}

// readTokens returns key's cached set; a missing or malformed file is an empty set, which the refresh replaces. A
// file other users can open is refused rather than served, since its token may already have leaked.
func readTokens(d *fsutil.Dir, key Key) (TokenSet, error) {
	name := key.String() + ".json"
	data, perm, exists, err := d.Read(name)
	if err != nil || !exists {
		return TokenSet{}, err
	}
	if err := private(filepath.Join(d.Path, name), perm, privateMask, "600"); err != nil {
		return TokenSet{}, err
	}
	var t TokenSet
	if json.Unmarshal(data, &t) != nil {
		return TokenSet{}, nil
	}
	return t, nil
}

func writeTokens(d *fsutil.Dir, key Key, t TokenSet) error {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(t); err != nil {
		return err
	}
	return writeReplacing(d, key.String()+".json", buf.Bytes())
}

// writeReplacing writes data to name 0600 through a rename, refusing to replace a symlink, a FIFO or anything else
// not a regular file, which the rename would silently drop.
func writeReplacing(d *fsutil.Dir, name string, data []byte) error {
	inspect := func() error {
		perm, exists, err := d.Inspect(name)
		if err != nil || !exists {
			return err
		}
		return private(filepath.Join(d.Path, name), perm, privateMask, "600")
	}
	if err := inspect(); err != nil {
		return err
	}
	return d.WriteAtomic(name, data, 0o600, inspect)
}

// acquire takes the exclusive lock on the file name in d, polling until wait passes or ctx ends. The lock is on a file
// of its own because the token file is replaced by rename, and a lock on a replaced file guards nothing. It is opened
// through d, so it guards the directory the data is read from and written to.
func acquire(ctx context.Context, d *fsutil.Dir, name string, wait time.Duration) (func(), error) {
	path := filepath.Join(d.Path, name)
	f, perm, err := d.OpenLock(name)
	if err != nil {
		return nil, fmt.Errorf("lock: %w", err)
	}
	if err := private(path, perm, privateMask, "600"); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock: %w", err)
	}
	release := func() {
		_ = unlockFile(f)
		_ = f.Close()
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	tick := time.NewTicker(lockPoll)
	defer tick.Stop()
	for {
		locked, err := tryLock(f)
		if err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		if locked {
			return release, nil
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-deadline.C:
			_ = f.Close()
			return nil, ErrLockTimeout
		case <-tick.C:
		}
	}
}

// accessToken is RFC 6750's b64token, which every JWT matches: nothing that could split a header or a line.
var accessToken = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)

func validAccessToken(s string) bool { return len(s) <= 16<<10 && accessToken.MatchString(s) }

// jwtExpiry reads the exp claim of token without verifying it: the gateway verifies the token, and the cache only
// needs to know when to stop handing it out.
func jwtExpiry(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp *json.Number `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Exp == nil {
		return time.Time{}, false
	}
	exp, err := claims.Exp.Int64()
	if err != nil {
		f, ferr := claims.Exp.Float64()
		if ferr != nil || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 || f >= float64(math.MaxInt64) {
			return time.Time{}, false
		}
		exp = int64(math.Floor(f))
	}
	if exp <= 0 {
		return time.Time{}, false
	}
	return time.Unix(exp, 0), true
}

// maxExpiresIn caps a provider's expires_in, so an absurd value neither overflows nor keeps a token cached longer than
// any real one lives.
const maxExpiresIn = 24 * time.Hour

// expiry is the earliest of now+expiresIn, when positive, and the token's exp claim, when it has one.
func expiry(now time.Time, expiresIn int64, token string) time.Time {
	var at time.Time
	if expiresIn > 0 {
		at = now.Add(seconds(expiresIn, maxExpiresIn))
	}
	if exp, ok := jwtExpiry(token); ok && (at.IsZero() || exp.Before(at)) {
		at = exp
	}
	return at
}

// seconds converts a positive n seconds, capped at limit, so a provider's oversized number cannot overflow
// time.Duration.
func seconds(n int64, limit time.Duration) time.Duration {
	if n >= int64(limit/time.Second) {
		return limit
	}
	return time.Duration(n) * time.Second
}
