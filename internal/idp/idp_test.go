// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package idp_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/idp"
)

const (
	modeVar   = "AIVEN_IDP_TEST_MODE"
	homeVar   = "AIVEN_IDP_TEST_HOME"
	logVar    = "AIVEN_IDP_TEST_LOG"
	recordVar = "AIVEN_IDP_TEST_RECORD"
	outputVar = "AIVEN_IDP_TEST_OUTPUT"
	// raceExit skips the race runtime's one-second pause as each child exits.
	raceExit = "GORACE=atexit_sleep_ms=0"
)

// TestMain turns the test binary into the child processes the tests need: a launcher refreshing a shared cache, a
// fake az and a token helper.
func TestMain(m *testing.M) {
	switch os.Getenv(modeVar) {
	case "refresh":
		os.Exit(refreshChild())
	case "az", "helper":
		os.Exit(commandChild())
	}
	os.Exit(m.Run())
}

// refreshChild waits for stdin to close, so every child starts together, then asks the cache for a token whose
// refresh appends a line to the shared log.
func refreshChild() int {
	_, _ = io.Copy(io.Discard, os.Stdin)
	c := idp.Cache{UserHome: os.Getenv(homeVar)}
	src := &countingSource{log: os.Getenv(logVar), hold: 200 * time.Millisecond}
	tok, err := c.Token(context.Background(), idp.Key{1}, src)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	fmt.Println(tok)
	return 0
}

// commandChild records what it was started with and prints AIVEN_IDP_TEST_OUTPUT.
func commandChild() int {
	stdin, err := io.ReadAll(os.Stdin)
	rec := commandRecord{
		Args:     os.Args[1:],
		Env:      os.Environ(),
		Stdin:    string(stdin),
		StdinErr: err != nil,
	}
	if path := os.Getenv(recordVar); path != "" {
		data, _ := json.Marshal(rec)
		if os.WriteFile(path, data, 0o600) != nil {
			return 2
		}
	}
	out := os.Getenv(outputVar)
	if n, err := strconv.Atoi(
		strings.TrimPrefix(out, "repeat:"),
	); err == nil &&
		strings.HasPrefix(out, "repeat:") {
		out = strings.Repeat("x", n)
	}
	if strings.HasPrefix(out, "fail:") {
		fmt.Fprintln(os.Stderr, "progress")
		fmt.Fprintln(os.Stderr, strings.TrimPrefix(out, "fail:"))
		return 1
	}
	fmt.Print(out)
	return 0
}

type commandRecord struct {
	Args     []string
	Env      []string
	Stdin    string
	StdinErr bool
}

// countingSource stands in for an identity provider: each refresh appends a line to log, or counts in calls, holds
// for hold so racing callers overlap, and returns a fresh token.
type countingSource struct {
	log   string
	hold  time.Duration
	calls atomic.Int32
	exp   time.Time
	prev  chan idp.TokenSet
}

func (s *countingSource) Token(_ context.Context, prev idp.TokenSet) (idp.TokenSet, error) {
	if s.prev != nil {
		s.prev <- prev
	}
	s.calls.Add(1)
	if s.log != "" {
		f, err := os.OpenFile(s.log, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			return idp.TokenSet{}, err
		}
		_, err = fmt.Fprintln(f, os.Getpid())
		_ = f.Close()
		if err != nil {
			return idp.TokenSet{}, err
		}
	}
	time.Sleep(s.hold)
	exp := s.exp
	if exp.IsZero() {
		exp = time.Now().Add(time.Hour)
	}
	return idp.TokenSet{AccessToken: jwt(exp), RefreshToken: "rt-next", ExpiresAt: exp}, nil
}

// jwt is an unsigned token expiring at exp, built here so no token-shaped literal sits in the source.
func jwt(exp time.Time) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"none"}`)) + "." +
		enc(fmt.Appendf(nil, `{"exp":%d,"n":%d}`, exp.Unix(), time.Now().UnixNano())) + ".sig"
}
