// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package idp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// commandTimeout bounds a token command. Under lockWait, so a process waiting on another's refresh outlasts it.
const commandTimeout = 8 * time.Second

// maxOutput caps what is kept of a token command's stdout, and of the end of its stderr; a token response is a few
// kilobytes, so an error line quoting one fits whole and is masked before it is shortened.
const maxOutput = 64 << 10

// ExecSource runs a token helper the user configured: a command printing a raw JWT, or a JSON object with
// access_token and, optionally, expires_in seconds.
type ExecSource struct {
	Command string
	Args    []string
	// Environ is the command's environment; nil means the process environment.
	Environ []string
	// Now defaults to time.Now.
	Now func() time.Time
}

// Token runs the helper, as Source; it never needs prev.
func (s ExecSource) Token(ctx context.Context, _ TokenSet) (TokenSet, error) {
	out, err := runCommand(ctx, s.Command, s.Args, s.Environ)
	if err != nil {
		return TokenSet{}, fmt.Errorf("token helper %s: %w", s.Command, err)
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	text := strings.TrimSpace(string(out))
	if !strings.HasPrefix(text, "{") {
		if _, ok := jwtExpiry(text); !ok || !validAccessToken(text) {
			return TokenSet{}, fmt.Errorf(
				"token helper %s printed neither a JWT with exp nor a JSON object with access_token",
				s.Command,
			)
		}
		return TokenSet{AccessToken: text, ExpiresAt: expiry(now, 0, text)}, nil
	}
	var resp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal([]byte(text), &resp); err != nil || !validAccessToken(resp.AccessToken) {
		return TokenSet{}, fmt.Errorf("token helper %s printed no usable access_token", s.Command)
	}
	return TokenSet{
		AccessToken: resp.AccessToken,
		ExpiresAt:   expiry(now, resp.ExpiresIn, resp.AccessToken),
	}, nil
}

// runCommand runs name with no stdin, so a helper that prompts fails instead of hanging, for at most
// commandTimeout, and returns its stdout. A failure reports the end of its stderr with credentials masked.
func runCommand(ctx context.Context, name string, args, environ []string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = environ
	cmd.Stdin = nil
	// A grandchild left holding stdout, as python under az.cmd on Windows, must not keep Wait from returning.
	cmd.WaitDelay = time.Second
	stdout := &capped{limit: maxOutput}
	stderr := &capped{limit: maxOutput, keepTail: true}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("did not finish within %s", commandTimeout)
	} else if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		if detail := stderr.lastLine(); detail != "" {
			return nil, fmt.Errorf("%w: %s", err, detail)
		}
		return nil, err
	}
	if stdout.over {
		return nil, fmt.Errorf("printed more than %d bytes", maxOutput)
	}
	return stdout.buf.Bytes(), nil
}

// lastLine is the last complete line kept, made printable: masked, then shortened. A line whose start was dropped
// is not shown, since what remains of a credential cut there no longer has the shape that masks it.
func (c *capped) lastLine() string {
	s := strings.TrimSpace(c.buf.String())
	i := strings.LastIndexByte(s, '\n')
	if i < 0 && c.over {
		return ""
	}
	return printable(s[i+1:])
}

// capped keeps at most limit bytes written to it, the first or, with keepTail, the last, and always accepts the
// write, so a chatty command never blocks on a full pipe. over records that some was dropped.
type capped struct {
	buf      bytes.Buffer
	limit    int
	keepTail bool
	over     bool
}

func (c *capped) Write(p []byte) (int, error) {
	n := len(p)
	if c.keepTail {
		c.buf.Write(p)
		if extra := c.buf.Len() - c.limit; extra > 0 {
			c.buf.Next(extra)
			c.over = true
		}
		return n, nil
	}
	if room := c.limit - c.buf.Len(); len(p) > room {
		p, c.over = p[:max(room, 0)], true
	}
	c.buf.Write(p)
	return n, nil
}
