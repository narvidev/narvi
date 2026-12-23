// This file (metrics.go) implements the client socket's access-check
// counter (technical plan §6.2, §13.3): every session read check the
// client socket makes, at subscribe and on an open socket, is counted by
// phase and outcome. And the sandbox socket's rejections (§51.4): every
// handshake refused before the socket opens, by reason.

package wshub

import (
	"context"
	"log/slog"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/narvidev/narvi/internal/app/actorauthz"
)

// wshubMeterName is this package's OTel meter name (§5.3: one named meter
// per major subsystem).
const wshubMeterName = "narvi/wshub"

// The phase attribute's values: the check before the socket is registered
// (NewClientHandler's step 5b) and the periodic one on an open socket
// (recheckClientAccessLoop).
const (
	accessCheckPhaseSubscribe = "subscribe"
	accessCheckPhaseRecheck   = "recheck"
)

// clientWSAccessCheckTotal is resolved lazily, on first use, against
// whatever MeterProvider is registered globally by then -- the
// sync.OnceValue shape httpapi's cloudIdentityMintTotalCounter uses, for
// the same reason: this package has no constructor that runs after the
// process installs its provider.
var clientWSAccessCheckTotal = sync.OnceValue(newClientWSAccessCheckTotal)

func newClientWSAccessCheckTotal() metric.Int64Counter {
	c, err := otel.Meter(wshubMeterName).Int64Counter(
		"client_ws_access_check_total",
		metric.WithDescription("Count of every session read check the client socket makes (technical plan §6.2, §13.3): phase is subscribe (before the socket is registered) or recheck (on an open socket, every ClientWSAccessRecheckInterval); outcome is allowed, denied (the socket is closed 4001) or error (the check could not be made; the socket is closed 1011). A recheck cut short because the connection was already ending is not counted."),
		metric.WithUnit("{check}"),
	)
	if err != nil {
		// Only a malformed static instrument name can fail here; logged
		// rather than swallowed, as httpapi's counters do.
		slog.Error("wshub: construct client_ws_access_check_total counter failed", "error", err)
	}
	return c
}

// accessCheckOutcome is the outcome attribute for v. A value outside the
// three verdicts is counted as an error, the way the caller treats it.
func accessCheckOutcome(v actorauthz.LinkedActorVerdict) string {
	switch v {
	case actorauthz.LinkedActorAllowed:
		return "allowed"
	case actorauthz.LinkedActorDenied:
		return "denied"
	default:
		return "error"
	}
}

// recordAccessCheck counts one access check: phase is
// accessCheckPhaseSubscribe or accessCheckPhaseRecheck. No user or session
// id is attached (cardinality).
func recordAccessCheck(ctx context.Context, phase string, v actorauthz.LinkedActorVerdict) {
	clientWSAccessCheckTotal().Add(ctx, 1, metric.WithAttributes(
		attribute.String("phase", phase),
		attribute.String("outcome", accessCheckOutcome(v)),
	))
}

// The reason attribute of sandbox_ws_rejected_total, one per refusal of
// NewSandboxHandler's handshake.
const (
	// rejectedMalformedHandshake: no ws type, no bearer token, no sandbox
	// id, or a gen that is no number.
	rejectedMalformedHandshake = "malformed_handshake"
	// rejectedUnknownSession: no such session, or one with no sandbox.
	rejectedUnknownSession = "unknown_session"
	// rejectedSandboxStopped: the session's sandbox is stopped, stale or
	// failed.
	rejectedSandboxStopped = "sandbox_stopped"
	// rejectedStaleGen: a gen that is not the session's current one (§3.2).
	rejectedStaleGen = "stale_gen"
	// rejectedInvalidToken: the current gen, with a token not its own.
	rejectedInvalidToken = "invalid_token"
	// rejectedActorElsewhere and rejectedActorUnavailable: this replica
	// does not hold the session's actor, or could not hydrate it in time.
	// The sandbox tries again.
	rejectedActorElsewhere   = "actor_elsewhere"
	rejectedActorUnavailable = "actor_unavailable"
	// rejectedError: the handshake could not be checked.
	rejectedError = "error"
)

// sandboxWSRejectedTotal is resolved lazily, as clientWSAccessCheckTotal
// is.
var sandboxWSRejectedTotal = sync.OnceValue(func() metric.Int64Counter {
	c, err := otel.Meter(wshubMeterName).Int64Counter(
		"sandbox_ws_rejected_total",
		metric.WithDescription("Sandbox socket handshakes refused before the socket opened (technical plan §3.2, §51.4), by reason: malformed_handshake, unknown_session, sandbox_stopped, stale_gen (a superseded sandbox still trying, ordinary until it is stopped), invalid_token, actor_elsewhere and actor_unavailable (another replica holds the session, or this one could not take it in time; the sandbox tries again), error (the handshake could not be checked). A sandbox agent retries on its own backoff, so one sandbox can count many times."),
		metric.WithUnit("{handshake}"),
	)
	if err != nil {
		slog.Error("wshub: construct sandbox_ws_rejected_total counter failed", "error", err)
	}
	return c
})

// recordSandboxRejected counts one handshake refused for reason. No session
// or sandbox id is attached (cardinality).
func recordSandboxRejected(ctx context.Context, reason string) {
	sandboxWSRejectedTotal().Add(ctx, 1, metric.WithAttributes(attribute.String("reason", reason)))
}
