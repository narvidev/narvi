package platform

// This file counts the refusals more than one package makes (technical plan
// §51.4): a rejected webhook delivery, a refused MCP call and a sandbox
// requirement the provider cannot honor. Each left a log line only, so a
// webhook secret rotated on one side alone, or a client refused on every
// call, was learned from whoever noticed the silence.
//
// Every attribute is a constant declared here, so its values are one closed
// list (§51.7): never a token, a grant, a client, a repository or a
// delivery id. A refusal on a public endpoint costs a caller nothing, so a
// count says how often a door was tried, not that anything was at risk.

import (
	"context"
	"log/slog"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/narvidev/narvi/internal/domain/environment"
)

// refusalMeterName is this file's meter (§5.3: one per subsystem).
const refusalMeterName = "narvi/refusals"

// WebhookProvider is the source a webhook route serves.
type WebhookProvider string

// The four webhook sources.
const (
	WebhookGitHub WebhookProvider = "github"
	WebhookSlack  WebhookProvider = "slack"
	WebhookLinear WebhookProvider = "linear"
	// WebhookAutomation is an automation's own webhook, authenticated by a
	// bearer token rather than a signature.
	WebhookAutomation WebhookProvider = "automation"
)

// WebhookRejection is why a webhook delivery was refused.
type WebhookRejection string

// The reasons a delivery is refused.
const (
	// WebhookBadSignature: no signature, or one the secret does not make.
	WebhookBadSignature WebhookRejection = "signature"
	// WebhookStale: signed, with a timestamp outside its window.
	WebhookStale WebhookRejection = "timestamp"
	// WebhookBadToken: no bearer token, or none of this automation's.
	WebhookBadToken WebhookRejection = "token"
	// WebhookTooLarge: a body over the route's limit, never read whole.
	WebhookTooLarge WebhookRejection = "too_large"
	// WebhookMalformed: a body that cannot be read or decoded or lacks what
	// its event must name, or a delivery that names no id.
	WebhookMalformed WebhookRejection = "malformed"
	// WebhookPaused: the automation the token names is paused.
	WebhookPaused WebhookRejection = "paused"
)

// MCPRefusal is why the MCP surface refused a request.
type MCPRefusal string

// The reasons an MCP request is refused: the bearer's (§43.16), the brakes'
// (§43.6, §43.8, §43.14, §43.15) and the origin check's (§43.2).
const (
	// MCPNoCredential: no Authorization header, which is how a client that
	// has not signed in yet asks where to.
	MCPNoCredential        MCPRefusal = "no_credential"
	MCPMalformedCredential MCPRefusal = "malformed_credential"
	MCPUnknownToken        MCPRefusal = "unknown_token"
	MCPTokenExpired        MCPRefusal = "token_expired"
	MCPGrantExpired        MCPRefusal = "grant_expired"
	MCPClientDisabled      MCPRefusal = "client_disabled"
	MCPMechanismOff        MCPRefusal = "mechanism_off"
	MCPUserDisabled        MCPRefusal = "user_disabled"
	MCPOtherResource       MCPRefusal = "other_resource"
	// MCPCreateBrake: one authorization started sessions too fast.
	MCPCreateBrake MCPRefusal = "create_brake"
	// MCPRateLimited: one client network on an OAuth endpoint, or one
	// authorization on /mcp, asked too fast.
	MCPRateLimited MCPRefusal = "rate_limited"
	// MCPUntrustedOrigin: a browser page of another origin.
	MCPUntrustedOrigin MCPRefusal = "untrusted_origin"
)

// Each counter is resolved on first use, against the meter provider
// registered by then, as wshub's and httpapi's are.
var (
	webhookRejectedTotal = sync.OnceValue(func() metric.Int64Counter {
		c, err := otel.Meter(refusalMeterName).Int64Counter(
			"webhook_rejected_total",
			metric.WithDescription("Webhook deliveries refused without being handled (technical plan §51.4), by provider (github, slack, linear, automation) and reason: signature (none, or one the secret does not make), timestamp (signed, outside its window), token (an automation's bearer token missing or not its own), too_large, malformed (unreadable, undecodable, lacking what its event must name, or naming no delivery id), paused (the automation is paused). A delivery this control plane failed to handle is no refusal: it is a 5xx on http.server.request.duration, or a 404 when the platform switches could not be read (platform_switch_refused_total)."),
			metric.WithUnit("{delivery}"),
		)
		logCounterError("webhook_rejected_total", err)
		return c
	})
	mcpRefusedTotal = sync.OnceValue(func() metric.Int64Counter {
		c, err := otel.Meter(refusalMeterName).Int64Counter(
			"mcp_refused_total",
			metric.WithDescription("Requests the MCP surface refused (technical plan §43.16 to §43.19, §51.4), by reason. The bearer's: no_credential (the ordinary first call of a client that has not signed in), malformed_credential, unknown_token, token_expired, grant_expired, client_disabled, mechanism_off, user_disabled, other_resource. The brakes': create_brake (one authorization starting sessions too fast), rate_limited (one client network on an OAuth endpoint, or one authorization on /mcp). untrusted_origin: a page of another origin. Never a token, a grant or a client; the WARN line beside each names the grant."),
			metric.WithUnit("{request}"),
		)
		logCounterError("mcp_refused_total", err)
		return c
	})
	sandboxCapabilityRefusedTotal = sync.OnceValue(func() metric.Int64Counter {
		c, err := otel.Meter(refusalMeterName).Int64Counter(
			"sandbox_capability_refused_total",
			metric.WithDescription("Sandboxes refused because the configured provider does not offer what their environment requires (technical plan §27.5, §27.6, §51.4), by capability: docker, egress_policy. Counted at a session's creation, answered 422, and at each spawn, which ends the session's open turns, once that has committed. A refusal that lacks both counts docker, the first checked."),
			metric.WithUnit("{refusal}"),
		)
		logCounterError("sandbox_capability_refused_total", err)
		return c
	})
)

// logCounterError logs a counter that could not be built, which only a
// malformed static name can cause: the counter is then a no-op.
func logCounterError(name string, err error) {
	if err != nil {
		slog.Error("platform: construct "+name+" counter failed", "error", err)
	}
}

// CountWebhookRejected counts one webhook delivery refused.
func CountWebhookRejected(ctx context.Context, provider WebhookProvider, reason WebhookRejection) {
	webhookRejectedTotal().Add(ctx, 1, metric.WithAttributes(
		attribute.String("provider", string(provider)),
		attribute.String("reason", string(reason)),
	))
}

// CountMCPRefused counts one request the MCP surface refused.
func CountMCPRefused(ctx context.Context, reason MCPRefusal) {
	mcpRefusedTotal().Add(ctx, 1, metric.WithAttributes(attribute.String("reason", string(reason))))
}

// CountSandboxCapabilityRefused counts one sandbox refused for capability,
// which its provider does not offer.
func CountSandboxCapabilityRefused(ctx context.Context, capability environment.Capability) {
	sandboxCapabilityRefusedTotal().Add(ctx, 1, metric.WithAttributes(attribute.String("capability", string(capability))))
}
