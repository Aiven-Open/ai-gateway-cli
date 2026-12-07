// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/claude"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

const maxConcurrentProbes = 4

// probeBudget is how long all basic checks of one round may take together.
var probeBudget = 60 * time.Second

var errNotAttempted = errors.New("not attempted after authentication failure or cancellation")

// errNotGranted is a configured model the key does not grant. The tool would keep requesting it, so setup checks
// nothing else and saves neither the key nor any tool.
var errNotGranted = errors.New("which this key does not grant")

// errNotChat is a configured model the key grants as an embedding, rerank or decision model. The gateway refuses it on
// the chat endpoints the tool calls, so setup refuses it as it does an ungranted model.
var errNotChat error = notChatError{}

type notChatError struct{}

func (notChatError) Error() string { return "which is not a chat model" }

func (notChatError) Is(target error) bool { return target == errNotGranted }

// notGranted explains why a configured model fails models.FindChat: the key does not grant it, or grants it as a
// model that cannot serve chat.
func notGranted(userHome, path, model string, table []models.Model) error {
	m, granted := models.Find(table, model)
	path, model = shortHomePath(userHome, path), shownModel(model)
	if granted && m.IsNonChat() {
		return fmt.Errorf("%s selects %s, %w; choose a chat model there (the models command lists "+
			"the granted models), then rerun setup", path, model, errNotChat)
	}
	if alias := models.ProviderAlias(table, model); alias != "" {
		return fmt.Errorf("%s selects %s, %w (try %s; the models command lists granted "+
			"models), then update it or rerun setup interactively", path, model, errNotGranted, alias)
	}
	return fmt.Errorf("%s selects %s, %w; choose a granted model there "+
		"(the models command lists them), then rerun setup", path, model, errNotGranted)
}

type probeKey struct {
	protocol models.Protocol
	model    string
}

type probeResult struct {
	status   int
	err      error
	duration time.Duration
}

type protocolCheck struct {
	key      probeKey
	status   int
	err      error
	duration time.Duration
}

type protocolPlan struct {
	deps   map[string][]probeKey
	checks []protocolCheck
}

// toolChecks derives the protocols from the configuration this run will write.
func toolChecks(
	env config.Env,
	tool string,
	table []models.Model,
	plan harness.Plan,
	sel harness.ModelSelection,
) ([]probeKey, error) {
	chosen, err := sel.ResolveMain(table)
	if err != nil {
		return nil, err
	}
	switch tool {
	case "pi", "omp":
		byProtocol := map[models.Protocol]string{}
		for _, m := range models.Sorted(table) {
			if m.IsNonChat() {
				continue
			}
			protocol := models.ModelProtocol(m.Alias)
			if byProtocol[protocol] == "" {
				byProtocol[protocol] = m.Alias
			}
		}
		for _, alias := range []string{models.CodexOrFirst(table), models.SonnetOrFirst(table)} {
			if alias == "" {
				continue
			}
			byProtocol[models.ModelProtocol(alias)] = alias
		}
		if chosen != "" {
			byProtocol[models.ModelProtocol(chosen)] = chosen
		}
		var checks []probeKey
		protocols := []models.Protocol{models.ChatCompletions, models.Messages, models.Responses}
		for _, protocol := range protocols {
			if alias := byProtocol[protocol]; alias != "" {
				checks = append(checks, probeKey{protocol: protocol, model: alias})
			}
		}
		return checks, nil
	case "codex":
		var cfg map[string]any
		if err := toml.Unmarshal(plan.Files[len(plan.Files)-1].Data, &cfg); err != nil {
			return nil, fmt.Errorf("read proposed Codex profile: %w", err)
		}
		alias, _ := cfg["model"].(string)
		if _, granted := models.FindChat(table, alias); !granted {
			return nil, notGranted(env.UserHome, plan.Files[len(plan.Files)-1].Path, alias, table)
		}
		return []probeKey{{protocol: models.Responses, model: alias}}, nil
	case "claude":
		planned := make(map[string][]byte, len(plan.Files))
		var configured []string
		for _, f := range plan.Files {
			alias, err := claude.Selected(f.Data)
			if err != nil {
				return nil, fmt.Errorf("read proposed Claude settings: %w", err)
			}
			if _, granted := models.FindChat(table, alias); !granted {
				return nil, notGranted(env.UserHome, f.Path, alias, table)
			}
			planned[f.Path] = f.Data
			configured = append(configured, alias)
		}
		// Plain claude started here reads the project files, so Aiven as its default is refused over a model
		// there that the key does not grant. The launcher ignores that model, and setup only reports it.
		native := filepath.Join(env.UserHome, ".claude", "settings.json")
		isDefault := slices.ContainsFunc(
			plan.Files,
			func(f harness.File) bool { return f.Path == native },
		)
		if cfg, err := harness.ReadObject(native); err == nil && !isDefault {
			// An earlier run made Aiven the default; this one may replace the key plain claude uses.
			wired, _ := cfg["env"].(map[string]any)
			isDefault = wired["ANTHROPIC_BASE_URL"] == env.BaseURL
		}
		if isDefault {
			if p, a, _, bad := claude.ProjectUngranted(table, env.UserHome, env.WorkDir); bad {
				return nil, notGranted(env.UserHome, p, a, table)
			}
		}
		path, alias, _, err := claude.Effective(table, env.UserHome, env.WorkDir, planned)
		if err != nil {
			return nil, fmt.Errorf("read effective Claude settings: %w", err)
		}
		if _, granted := models.FindChat(table, alias); !granted {
			return nil, notGranted(env.UserHome, path, alias, table)
		}
		return claudePickChecks(env.UserHome, table, sel, path, append([]string{alias}, configured...))
	case "opencode", "copilot":
		model := cmp.Or(chosen, models.SonnetOrFirst(table))
		if model == "" {
			// The catalogue grants no chat-capable model; a probe would only be refused.
			return nil, nil
		}
		protocol := models.ChatCompletions
		// OpenCode sends Claude models over Messages and every other model over Chat Completions.
		if tool == "opencode" && models.ModelProtocol(model) == models.Messages {
			protocol = models.Messages
		}
		return []probeKey{{protocol: protocol, model: model}}, nil
	case "hermes":
		model := cmp.Or(chosen, models.SonnetOrFirst(table))
		var checks []probeKey
		if model != "" {
			checks = append(checks, probeKey{protocol: models.ChatCompletions, model: model})
		}
		// A resolved config that already starts on Aiven keeps its own default model, which the key must still grant as
		// a chat model.
		if alias := plan.RetainedModel; alias != "" && alias != model {
			if _, granted := models.FindChat(table, alias); !granted {
				return nil, notGranted(env.UserHome, plan.Files[0].Path, alias, table)
			}
			checks = append(checks, probeKey{protocol: models.ChatCompletions, model: alias})
		}
		return checks, nil
	}
	return nil, fmt.Errorf("unresolved configured protocols for %s", tool)
}

// collectProtocolChecks gathers each pending tool's required probes once. If any selected tool's
// configured model is not granted, it fails those tools, marks the others not attempted, and returns refused=true
// so no probes run and no key is saved.
func collectProtocolChecks(
	env config.Env,
	targets []*setupTarget,
	table []models.Model,
) (protocolPlan, bool) {
	plan := protocolPlan{deps: map[string][]probeKey{}}
	seen := map[probeKey]bool{}
	refused := false
	for _, t := range targets {
		if t.out.status != statusPending {
			continue
		}
		required, err := toolChecks(env, t.out.tool, table, t.plan, t.planSel)
		if err != nil {
			t.out.status, t.out.reason = statusFailed, err.Error()
			if errors.Is(err, errNotGranted) {
				refused = true
			}
			continue
		}
		plan.deps[t.out.tool] = required
		for _, pk := range required {
			if !seen[pk] {
				seen[pk] = true
				plan.checks = append(plan.checks, protocolCheck{key: pk})
			}
		}
	}
	if refused {
		for _, t := range targets {
			if t.out.status == statusPending {
				t.out.reason = "the key was not saved, since another selected tool's model is not granted"
			}
		}
		return protocolPlan{}, true
	}
	slices.SortFunc(plan.checks, func(a, b protocolCheck) int {
		return cmp.Or(
			strings.Compare(string(a.key.protocol), string(b.key.protocol)),
			strings.Compare(a.key.model, b.key.model),
		)
	})
	return plan, false
}

// checkProtocols sends at most one minimal request for each distinct uncached (protocol, model)
// concurrently under one stderr owner, memoizing successes and terminal quota errors across Back
// navigation and failing each tool only on its own dependencies (unless authentication fails).
func checkProtocols(
	ctx context.Context,
	gw gateway.Client,
	key string,
	targets []*setupTarget,
	plan protocolPlan,
	run *setupRun,
	cache map[probeKey]probeResult,
) []*setupTarget {
	checks := plan.checks
	var uncached []int
	for i := range checks {
		if res, ok := cache[checks[i].key]; ok {
			checks[i].status, checks[i].err, checks[i].duration = res.status, res.err, res.duration
		} else {
			uncached = append(uncached, i)
		}
	}

	var authFailed atomic.Bool
	for _, c := range checks {
		if rejected(c.err) {
			authFailed.Store(true)
			break
		}
	}

	if len(uncached) > 0 && !authFailed.Load() {
		run.p.ui.railNote(
			fmt.Sprintf(
				"Sending one %d-token check per configured protocol and model (may incur usage).",
				gateway.ProbeMaxTokens,
			),
		)
		probeCtx, cancelProbes := context.WithTimeout(ctx, probeBudget)
		defer cancelProbes()
		results := make([]probeResult, len(uncached))
		sem := make(chan struct{}, maxConcurrentProbes)
		var wg sync.WaitGroup
		for slot, idx := range uncached {
			pk := checks[idx].key
			wg.Add(1)
			go func(slot int, pk probeKey) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-probeCtx.Done():
					results[slot] = probeResult{
						err: errNotAttempted,
					}
					return
				}
				if authFailed.Load() || probeCtx.Err() != nil {
					results[slot] = probeResult{
						err: errNotAttempted,
					}
					return
				}
				start := time.Now()
				status, err := gw.Probe(probeCtx, key, pk.model, pk.protocol)
				dur := time.Since(start)
				if rejected(err) {
					authFailed.Store(true)
					cancelProbes()
				}
				results[slot] = probeResult{status: status, err: err, duration: dur}
			}(slot, pk)
		}
		label := fmt.Sprintf("Checking %d protocol(s)…", len(uncached))
		if len(uncached) == 1 {
			c := checks[uncached[0]]
			label = fmt.Sprintf("Checking %s (%s)…", c.key.protocol.Label(), c.key.model)
		}
		_ = run.p.ui.runWithProgress(run.p.ui.railPrefix(), label, func() error {
			wg.Wait()
			return nil
		})
		for slot, idx := range uncached {
			res := results[slot]
			if authFailed.Load() && res.err != nil && !rejected(res.err) &&
				errors.Is(res.err, context.Canceled) {
				res.err = errNotAttempted
			}
			if ctx.Err() == nil && errors.Is(probeCtx.Err(), context.DeadlineExceeded) &&
				(errors.Is(res.err, errNotAttempted) || errors.Is(res.err, context.DeadlineExceeded)) {
				res.err = fmt.Errorf(
					"not finished: the basic checks together took longer than %.0f seconds",
					probeBudget.Seconds(),
				)
			}
			checks[idx].status = res.status
			checks[idx].err = res.err
			checks[idx].duration = res.duration
			if cache != nil && cacheableProbeResult(res.err) {
				cache[checks[idx].key] = res
			}
		}
	}

	for _, check := range checks {
		printProtocolResult(run.p.ui, run.p.cmd, check)
	}
	run.checks = checks

	var ready []*setupTarget
	for _, t := range targets {
		if t.out.status != statusPending {
			continue
		}
		if err := ctx.Err(); err != nil {
			t.out.status, t.out.reason = statusFailed, "basic checks cancelled: "+err.Error()
			continue
		}
		for _, check := range checks {
			if (authFailed.Load() || slices.Contains(plan.deps[t.out.tool], check.key)) &&
				check.err != nil {
				t.out.status = statusFailed
				t.out.reason = check.key.protocol.Label() + " basic check failed: " +
					gatewayErrorText(run.p.cmd, check.err)
				break
			}
		}
		if t.out.status == statusPending {
			ready = append(ready, t)
		}
	}
	return ready
}

// cacheableProbeResult retains successes and terminal non-retryable 429 quota/budget failures
// across Back navigation while allowing transient errors (such as 5xx or retryable 429) to be
// retried.
func cacheableProbeResult(err error) bool {
	if err == nil || errors.Is(err, gateway.ErrUpstreamQuotaExceeded) ||
		errors.Is(err, gateway.ErrBudgetExceeded) {
		return true
	}
	var he *gateway.HTTPError
	return errors.As(err, &he) && he.Status == http.StatusTooManyRequests && !he.Retryable()
}

func printProtocolResult(u ui, cmd string, check protocolCheck) {
	ms := max(0, check.duration.Milliseconds())
	if u.color {
		statusText := fmt.Sprintf("HTTP %d (%dms)", check.status, ms)
		if check.status == 0 {
			statusText = "no HTTP response"
		}
		line := fmt.Sprintf(
			"%s %s %s %s %s",
			check.key.protocol.Label(),
			u.th.g.dot,
			check.key.model,
			u.th.g.dot,
			statusText,
		)
		if check.err != nil {
			u.railFail(line + "; " + gatewayErrorText(cmd, check.err))
		} else {
			u.railOK(line)
		}
		return
	}
	text := fmt.Sprintf(
		"%s with %s: HTTP %d (%dms)",
		check.key.protocol.Label(),
		check.key.model,
		check.status,
		ms,
	)
	if check.status == 0 {
		text = check.key.protocol.Label() + " with " + check.key.model + ": no HTTP response"
	}
	if check.err != nil {
		u.status(2, red, "FAILED", text+"; "+gatewayErrorText(cmd, check.err))
	} else {
		u.status(2, green, "OK", text+"; basic check passed")
	}
}

// claudePickChecks is the Messages check of each model in aliases (the one Claude Code runs, then those the files
// setup writes or keeps select) and of every other model chosen with it, each once.
func claudePickChecks(
	userHome string,
	table []models.Model,
	sel harness.ModelSelection,
	path string,
	aliases []string,
) ([]probeKey, error) {
	var checks []probeKey
	for _, m := range slices.Concat(aliases, sel.Models) {
		if _, granted := models.FindChat(table, m); !granted {
			return nil, notGranted(userHome, path, m, table)
		}
		if pk := (probeKey{protocol: models.Messages, model: m}); !slices.Contains(checks, pk) {
			checks = append(checks, pk)
		}
	}
	return checks, nil
}
