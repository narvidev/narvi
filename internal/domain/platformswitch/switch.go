// Package platformswitch is the pure rule behind technical plan §40.2's
// platform switches: each of the environment's platform
// switches -- the ingress surfaces, GitHub outbound, the MCP surface and
// its two client-registration mechanisms -- can be turned off at runtime,
// and never on beyond what the environment configures.
//
// A runtime off is a row (migrations/000183); clearing it deletes the row.
// Effective folds the environment's value, the runtime offs and whether
// they could be read into the one answer every gate acts on, so the rules
// "never on beyond configuration" and "a read that fails is off" live in
// one table-tested function. No I/O here: the read is
// internal/app/platformswitch.Reader's.
package platformswitch

import "slices"

// Switch names one platform switch, as platform_switch_off.switch stores
// it and as the REST contract's PlatformSwitchName enum spells it.
type Switch string

const (
	// IngressSlack is Slack's ingress, and the Slack outbound that rides on
	// it (NARVI_INGRESS_ENABLED's "slack").
	IngressSlack Switch = "ingress_slack"
	// IngressLinear is Linear's ingress, its workspace installation, and
	// the Linear outbound that rides on it (NARVI_INGRESS_ENABLED's
	// "linear").
	IngressLinear Switch = "ingress_linear"
	// IngressGitHub is GitHub's webhook ingress (NARVI_INGRESS_ENABLED's
	// "github"). GitHub outbound off turns it off too (impliedBy).
	IngressGitHub Switch = "ingress_github"
	// OutboundGitHub is every write and read this deployment makes on
	// GitHub as its bot (NARVI_OUTBOUND_ENABLED's "github").
	OutboundGitHub Switch = "outbound_github"
	// MCP is the MCP surface: /mcp, the authorization server and both
	// discovery documents (NARVI_MCP_ENABLED).
	MCP Switch = "mcp"
	// MCPCIMD is client ID metadata documents (NARVI_MCP_CIMD_ENABLED).
	MCPCIMD Switch = "mcp_cimd"
	// MCPDCR is dynamic client registration (NARVI_MCP_DCR_ENABLED).
	MCPDCR Switch = "mcp_dcr"
)

// all is every switch, in the order the contract and the Settings card
// list them.
var all = []Switch{IngressSlack, IngressLinear, IngressGitHub, OutboundGitHub, MCP, MCPCIMD, MCPDCR}

// All returns every switch, in display order.
func All() []Switch { return slices.Clone(all) }

// Parse returns the switch name spells, exactly: a mistyped case or an
// unknown name is not a switch.
func Parse(name string) (Switch, bool) {
	s := Switch(name)
	if slices.Contains(all, s) {
		return s, true
	}
	return "", false
}

// impliedBy lists, for a switch, the switches whose runtime off turns it
// off with them. GitHub ingress needs GitHub outbound, as platform.Load
// refuses GitHub ingress without it (GitHubIngressRequiresOutboundError):
// turning outbound off turns ingress off, derived here and never written
// as a second row, so clearing outbound brings ingress back unless ingress
// has its own row.
var impliedBy = map[Switch][]Switch{
	IngressGitHub: {OutboundGitHub},
}

// ImpliedBy returns the switches whose runtime off turns s off with them.
func ImpliedBy(s Switch) []Switch { return slices.Clone(impliedBy[s]) }

// Implies returns the switches s's runtime off turns off with it, in
// display order.
func Implies(s Switch) []Switch {
	var out []Switch
	for _, t := range all {
		if slices.Contains(impliedBy[t], s) {
			out = append(out, t)
		}
	}
	return out
}

// Offs is the set of switches turned off at runtime. A name the store
// holds that is not a switch of this binary's (one a newer binary wrote)
// is never in it: it gates nothing here.
type Offs map[Switch]bool

// OffsOf returns the Offs names spells, dropping a name that is not a
// switch.
func OffsOf(names []string) Offs {
	offs := make(Offs, len(names))
	for _, name := range names {
		if s, ok := Parse(name); ok {
			offs[s] = true
		}
	}
	return offs
}

// ImpliedOffBy returns the first switch whose runtime off turns s off with
// it, when one is off.
func ImpliedOffBy(s Switch, offs Offs) (Switch, bool) {
	for _, t := range impliedBy[s] {
		if offs[t] {
			return t, true
		}
	}
	return "", false
}

// Effective reports whether s is on: configured by the environment, the
// runtime offs read, s not turned off at runtime, and no switch that
// implies it turned off. Every gate acts on this one answer:
//   - a switch the environment has off is off, whatever the runtime holds,
//     so nothing at runtime turns a switch on beyond its configuration;
//   - a read that failed (read false) is off, whatever offs holds -- as is
//     a process with nothing read, since it has no cache that could be
//     empty.
func Effective(s Switch, configured bool, offs Offs, read bool) bool {
	if !configured || !read || offs[s] {
		return false
	}
	_, implied := ImpliedOffBy(s, offs)
	return !implied
}

// writable is every switch an administrator may turn off or clear at
// runtime: a switch joins it once every site it gates reads it at
// runtime, so that its runtime off stops all the environment's off stops.
// GitHub outbound joined last, once the auto-merge and release-manifest
// workers' ticks and every request-time bot call read it
// (internal/ops.GitHubOutboundSites).
var writable = map[Switch]bool{
	IngressSlack:   true,
	IngressLinear:  true,
	IngressGitHub:  true,
	OutboundGitHub: true,
	MCP:            true,
	MCPCIMD:        true,
	MCPDCR:         true,
}

// Writable reports whether an administrator may turn s off or clear it at
// runtime.
func Writable(s Switch) bool { return writable[s] }

// Site names where a switch is read, for the refusal counter's site label.
type Site string

const (
	// SiteWebhook is an ingress route's gate (httpapi.RequireSwitchOn).
	SiteWebhook Site = "webhook"
	// SiteMCPGate is the MCP surface's route gate (mcp.RequireEnabled).
	SiteMCPGate Site = "mcp_gate"
	// SiteMCPAuthorization is the authorization server's reading of the
	// client-registration mechanisms (mcpauth).
	SiteMCPAuthorization Site = "mcp_authorization"
	// SiteMCPBearer is /mcp's bearer gate's reading of them
	// (auth.RequireMCPBearer).
	SiteMCPBearer Site = "mcp_bearer"
	// SiteOutbox is the outbox's delivery attempt (outboxworker).
	SiteOutbox Site = "outbox"

	// The sites that read GitHub outbound beyond the outbox: the two
	// workers' ticks, then each request-time bot call.

	// SiteAutoMergeTick is the auto-merge worker's tick (automerge).
	SiteAutoMergeTick Site = "automerge_tick"
	// SiteReleaseManifestTick is the release-manifest check worker's tick
	// (releasereview).
	SiteReleaseManifestTick Site = "release_manifest_tick"
	// SiteSentinelFixPR is a sentinel fix session opening its pull request
	// after its push (sessionactor).
	SiteSentinelFixPR Site = "sentinel_fix_pr"
	// SiteReviewContextCheck is a queued review attempt's live context
	// check (sessionactor).
	SiteReviewContextCheck Site = "review_context_check"
	// SiteAutoReReview is the automatic re-review's live pull request read
	// (sessionactor).
	SiteAutoReReview Site = "auto_rereview"
	// SiteSessionResult is a session result's verdict freshness read
	// (httpapi).
	SiteSessionResult Site = "session_result"
	// SiteReviewReadout is the review readout's pull request and diff reads
	// (httpapi).
	SiteReviewReadout Site = "review_readout"
	// SiteReviewRetrigger is the re-review button's prefetch (httpapi).
	SiteReviewRetrigger Site = "review_retrigger"
	// SiteReviewVerdict is the verdict tool's diff read for anchoring
	// findings (httpapi).
	SiteReviewVerdict Site = "review_verdict"
	// SiteDecisionInbox is the decision inbox's required-checks reads
	// (decisioninbox).
	SiteDecisionInbox Site = "decision_inbox"
)
