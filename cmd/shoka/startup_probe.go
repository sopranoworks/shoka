package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/libconfig"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// Startup verification for DECLARED capabilities (the 2026-07-30 enablement +
// fail-fast directive).
//
// Two guarantees shape this file:
//
//  1. NOTHING SERVES UNTIL EVERY DECLARED CAPABILITY HAS PASSED. These probes run
//     synchronously, before any listener is bound, so a server can never accept a
//     connection, answer a few calls and then abort — the most confusing possible
//     outcome. (An INFERRED-active librarian, i.e. the migration path, keeps the
//     old non-blocking goroutine probe and never aborts, so an existing config is
//     neither delayed nor broken.)
//  2. A SILENT WAIT IS A DEFECT. The bounded "unreachable" retry can take up to
//     the configured budget; sitting mute that long is indistinguishable from a
//     hang to an operator or a process supervisor. Every phase reports: an Info
//     line naming what is being verified and that no ports are open yet, and a
//     Warn line per failed attempt carrying capability, kind, attempt number and
//     the remaining budget.
//
// This is a ONE-SHOT startup wait, not a recurring health poll.

// probeInterval is the delay between "unreachable" retry attempts. It is a fixed,
// short cadence rather than a growing backoff: the budget is already bounded and
// small, and a steady beat gives the operator a predictable progress line.
//
// DERIVED, and it sits between two measured ends.
//
// Below it is the cost of one failed probe. An "unreachable" verdict is a refused connect or
// a dial that never completed; a refused loopback connect returns in microseconds, and the
// slowest complete HTTP round trip ever measured against a live Shoka server on this machine
// is 35.363ms (2026-09-11, 51 trips). A cadence near either would be a busy loop against an
// address that is not answering. Five seconds is two to five orders of magnitude above them.
//
// Above it is the budget the retries spend: `librarian.startup_probe_timeout`, resolved by
// internal/config's defaultStartupProbeTimeout to 90 s. The cadence has to divide that into
// enough attempts that a backend which comes up part-way through is caught rather than
// missed, and few enough that the operator reads a progress line rather than a scroll. Five
// seconds gives eighteen attempts in the default budget, and it is a cadence and not a
// ceiling: it ALWAYS costs its whole length on every retry, which is why it is not larger.
const probeInterval = 5 * time.Second

// capabilityProbe is one declared capability to verify before serving.
type capabilityProbe struct {
	name  string        // "librarian" | "classifier" — named in every log line and in the abort
	cfg   llm.LLMConfig // provider/model/base_url actually probed (never a secret)
	check func(context.Context, llm.LLMConfig) llm.HealthResult
}

// endpointLabel renders the probed endpoint for humans without inventing one: an
// empty base_url means the SDK's own default for that provider.
func endpointLabel(baseURL string) string {
	if strings.TrimSpace(baseURL) == "" {
		return "provider default"
	}
	return baseURL
}

// abortsImmediately reports whether a health kind is a permanent misconfiguration
// that will never self-heal, so retrying it only delays an inevitable failure.
// "unreachable" is the sole retryable kind — a backend can still be coming up.
// "ready" (which already absorbs the 429 rate-limited case) is a pass.
func abortsImmediately(kind llm.HealthKind) bool {
	switch kind {
	case llm.HealthModelNotFound, llm.HealthAuthFailed, llm.HealthMisconfigured:
		return true
	default:
		return false
	}
}

// probeFailure is a declared capability that could not be verified. Its message is
// the operator-facing abort text: capability, kind, provider, model, endpoint and
// the secret-free detail — everything needed to fix the config without opening the
// Web UI.
type probeFailure struct {
	capability string
	result     llm.HealthResult
	cfg        llm.LLMConfig
}

func (e *probeFailure) Error() string {
	return fmt.Sprintf("%s declared enabled but not usable: %s (provider=%s model=%s endpoint=%s): %s",
		e.capability, e.result.Kind, e.cfg.Provider, e.cfg.Model, endpointLabel(e.cfg.BaseURL), e.result.Detail)
}

// verifyDeclaredCapabilities probes every declared capability in order and returns
// a *probeFailure the caller turns into a non-zero exit. It returns nil when there
// is nothing declared (the common case: no work, no noise) or when all pass.
//
// budget bounds the TOTAL retry time spent on "unreachable" per capability. now/
// sleep are injected so tests drive the retry deterministically without real time.
func verifyDeclaredCapabilities(
	ctx context.Context,
	probes []capabilityProbe,
	budget time.Duration,
	logger *slog.Logger,
	sleep func(context.Context, time.Duration) error,
) error {
	if len(probes) == 0 {
		return nil
	}
	names := make([]string, 0, len(probes))
	for _, p := range probes {
		names = append(names, p.name)
	}
	// Requirement 2: say what is happening BEFORE the first (possibly slow) call,
	// and say plainly that nothing is listening yet.
	logger.Info("startup: verifying declared capabilities before opening any port",
		"capabilities", strings.Join(names, ","), "retry_budget", budget.String(), "ports_open", false)

	for _, p := range probes {
		if err := verifyOne(ctx, p, budget, logger, sleep); err != nil {
			return err
		}
	}
	logger.Info("startup: all declared capabilities verified; opening ports",
		"capabilities", strings.Join(names, ","))
	return nil
}

// verifyOne probes a single capability, retrying ONLY the "unreachable" kind until
// the budget is exhausted. Every attempt that fails logs its own progress line.
func verifyOne(
	ctx context.Context,
	p capabilityProbe,
	budget time.Duration,
	logger *slog.Logger,
	sleep func(context.Context, time.Duration) error,
) error {
	remaining := budget
	for attempt := 1; ; attempt++ {
		res := p.check(ctx, p.cfg)
		if res.Kind == llm.HealthReady {
			logger.Info("startup: capability ready",
				"capability", p.name, "provider", p.cfg.Provider, "model", p.cfg.Model,
				"endpoint", endpointLabel(p.cfg.BaseURL), "attempts", attempt)
			return nil
		}
		fail := &probeFailure{capability: p.name, result: res, cfg: p.cfg}
		if abortsImmediately(res.Kind) {
			// Permanent: fail now rather than burning the budget on a certainty.
			logger.Error("startup: capability cannot be used and will not self-heal; aborting",
				"capability", p.name, "kind", string(res.Kind), "provider", p.cfg.Provider,
				"model", p.cfg.Model, "endpoint", endpointLabel(p.cfg.BaseURL), "detail", res.Detail)
			return fail
		}
		// Unreachable: retryable, but bounded.
		if remaining <= 0 {
			logger.Error("startup: capability still unreachable after the retry budget; aborting",
				"capability", p.name, "kind", string(res.Kind), "provider", p.cfg.Provider,
				"model", p.cfg.Model, "endpoint", endpointLabel(p.cfg.BaseURL),
				"detail", res.Detail, "attempts", attempt, "retry_budget", budget.String())
			return fail
		}
		wait := probeInterval
		if wait > remaining {
			wait = remaining
		}
		// Requirement 2: a visible heartbeat naming capability, kind, attempt and
		// what is left — so a slow start is distinguishable from a hang.
		logger.Warn("startup: capability not ready yet; retrying (no ports are open)",
			"capability", p.name, "kind", string(res.Kind), "attempt", attempt,
			"remaining_budget", remaining.String(), "retry_in", wait.String(),
			"endpoint", endpointLabel(p.cfg.BaseURL), "detail", res.Detail)
		if err := sleep(ctx, wait); err != nil {
			return fail
		}
		remaining -= wait
	}
}

// sleepCtx is the production sleep: interruptible by shutdown so a Ctrl-C during
// the retry window exits promptly instead of waiting out the budget.
//
// DERIVED, by the caller. There is no number in this function: d is probeInterval, or the
// remaining budget when that is smaller, and probeInterval says where its own figure came
// from. What this function contributes is that the wait is interruptible at all — the
// alternative, time.Sleep, is a wait a Ctrl-C cannot reach, which is the defect the census
// exists to find.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// declaredProbes builds the probe list from config: only EXPLICITLY declared
// capabilities are included, because only those fail-fast. An inferred-active
// librarian (the migration path) is deliberately absent — it keeps the legacy
// non-blocking behaviour and must never abort or delay startup.
//
// Both the configuration to probe and the call that probes it come from the owner. They
// used to be assembled here: `llmConfig(cfg)` for the chat backend (the file's values
// without the web UI's persisted overrides folded in) and an inline provider/base-URL
// inheritance for the embedding one, written a second time and agreeing with the owner's
// by luck. This is a verifier, not a second owner: it decides "serve" or "exit", never
// what is installed, and the result it obtains is recorded through the owner.
func declaredProbes(cfg *config.Config, owner *libconfig.Owner) []capabilityProbe {
	var probes []capabilityProbe
	if cfg.Librarian.LibrarianDeclared() && cfg.Librarian.LibrarianActive() {
		probes = append(probes, capabilityProbe{
			name:  "librarian",
			cfg:   owner.Resolve(cfg),
			check: owner.CheckBackend,
		})
	}
	if cfg.Librarian.Classifier.Enabled {
		probes = append(probes, capabilityProbe{
			name:  "classifier",
			cfg:   owner.ResolveClassifier(cfg),
			check: owner.CheckEmbedBackend,
		})
	}
	return probes
}
