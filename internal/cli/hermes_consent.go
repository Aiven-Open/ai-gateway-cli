// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"errors"
	"io"
	"strings"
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

// authorizeDeferred obtains permission for every target whose snapshot was deferred, preparing each one afterwards.
// The caller inspects the prepared snapshot, so a failure there keeps the existing per-tool error path.
func (s *setupSession) authorizeDeferred(targets []*setupTarget) error {
	for _, t := range targets {
		if !t.deferred {
			continue
		}
		if err := s.authorizeHermes(t); err != nil {
			return err
		}
	}
	return nil
}

// authorizeHermes asks for permission to run Hermes, which may install dependencies or write a data directory before
// Apply. A refusal, an empty answer or end of input cancels the whole run; --yes grants permission.
func (s *setupSession) authorizeHermes(t *setupTarget) error {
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
	snapshot, nativeErr, err := prepareSnapshot(s.env, t.out.tool)
	t.deferred = false
	if err != nil {
		t.preflightErr = err
		t.badge = "! config error"
		return nil
	}
	t.snapshot, t.nativeErr = snapshot, nativeErr
	return nil
}
