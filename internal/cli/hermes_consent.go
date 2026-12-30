// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes"
)

// hermesConsentWarning says what running Hermes may do before Apply asks about the files.
const hermesConsentWarning = "Hermes may install dependencies and write files on its first run, " +
	"even if you cancel setup later."

// hermesConsentPrompt asks once before anything runs the Hermes binary; an empty answer refuses.
const hermesConsentPrompt = "Run Hermes to inspect its configuration? [y/N]: "

// errHermesConsent says how to approve Hermes when setup has no terminal to ask on.
var errHermesConsent = errors.New(
	"hermes needs your permission to run before setup inspects it; " +
		"run setup from a terminal, or pass --yes",
)

// authorizeDeferred obtains permission for every target whose snapshot was deferred, inspecting and preparing each one
// afterwards. When allowSkip is true and the user declines permission, that target is marked declined and skipped so
// other selected tools can continue.
func (s *setupSession) authorizeDeferred(targets []*setupTarget, allowSkip bool) error {
	for _, t := range targets {
		if !t.deferred {
			continue
		}
		if err := s.authorizeHermes(t, allowSkip); err != nil {
			return err
		}
	}
	return nil
}

// authorizeHermes asks for permission to run Hermes, which may install dependencies or write a data directory before
// Apply. When allowSkip is true, a refusal or empty answer skips Hermes and leaves other selected tools running;
// otherwise it cancels the run. End of input always cancels; --yes grants permission.
func (s *setupSession) authorizeHermes(t *setupTarget, allowSkip bool) error {
	s.p.ui.railWarn(hermesConsentWarning)
	if !s.opts.yes {
		if s.deps.Prompter == nil {
			return errHermesConsent
		}
		approved := false
		for range 3 {
			answer, err := s.deps.Prompter.ReadLine(hermesConsentPrompt)
			if errors.Is(err, io.EOF) || errors.Is(err, errInputEnded) {
				return errInputEnded
			}
			if err != nil {
				return err
			}
			switch strings.ToLower(strings.TrimSpace(answer)) {
			case "y", "yes":
				approved = true
			case "", "n", "no", "cancel":
				if allowSkip {
					t.out.status = statusDeclined
					t.out.reason = "skipped: permission to run Hermes was declined"
					return nil
				}
				return errCancelled
			default:
				s.p.ui.line(2, "Choose y or n.")
				continue
			}
			break
		}
		if !approved {
			return errors.New("no answer: expected y or n")
		}
	}
	inspected, err := hermes.Inspect(s.env.UserHome)
	t.deferred = false
	if err != nil {
		t.preflightErr = err
		t.badge = "! config error"
		return nil
	}
	t.hermes = inspected
	t.out.hermesUnselected = inspected.Unselected()
	snapshot, nativeErr, err := prepareSnapshotWith(s.env, t.prepare, s.signIn)
	if err != nil {
		t.preflightErr = err
		t.badge = "! config error"
		return nil
	}
	// Tie the write baseline directly to the bytes read during inspection: if config.yaml changed while Hermes
	// answered the config queries, refuse instead of silently overwriting that edit with a plan built from older bytes.
	srcPath, srcData, srcExisted := inspected.Source()
	for i := range snapshot.Files {
		f := &snapshot.Files[i]
		if f.Path != srcPath {
			continue
		}
		if f.Existed != srcExisted || !bytes.Equal(f.Before, srcData) {
			t.preflightErr = fmt.Errorf(
				"%s changed while Hermes was inspected; run setup again, then retry",
				srcPath,
			)
			t.badge = "! config error"
			return nil
		}
		f.Before, f.Existed = srcData, srcExisted
	}
	t.snapshot, t.nativeErr = snapshot, nativeErr
	return nil
}
