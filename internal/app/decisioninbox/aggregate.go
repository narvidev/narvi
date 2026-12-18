// This file (aggregate.go) implements Build -- the decision inbox's own
// read-model aggregation ("decision inbox: read model + API",
// §16). A READ MODEL, not new state (§16.2): every fact below is derived
// from Postgres rows and SourceControl reads that already exist for other
// reasons; this package writes NOTHING back to Postgres and introduces no
// new table.
//
// # The four kinds, and exactly how each is decided
//
//   - KindReadyToMerge: an open, non-draft PR the actor is assigned to
//     (directly, as requested reviewer, or via CODEOWNERS), authored by a
//     platform session (an artifacts row of type 'pr' exists for this
//     PR's own URL -- internal/app/sessionactor/pushpr.go's own
//     recordPRArtifact, §9.3), CI green at head, and passing this
//     Step's own INTERIM auto-approval-eligibility stand-in (internal/
//     domain/decisioninbox.ComputeAutoApprovalEligible -- see that
//     function's own doc comment for the full justification: §21's real
//     engine, and review_verdicts to back it, do not exist yet as of this
//     Step, confirmed empirically before writing this file).
//   - KindNeedsReview: every OTHER open, non-draft, non-handoff,
//     non-§17-excluded PR the actor is assigned to -- i.e. the residual
//     bucket for an assigned PR that is not (yet) ready_to_merge. §16.1's
//     own prose names "verdict >= medium or a formal review is gated" as
//     the typical case; this Step reads that as descriptive of why a PR
//     usually lands here, not as an additional AND-gate that could leave
//     a PR the user is genuinely assigned to invisible in their own
//     inbox merely because, say, it has never been reviewed at all yet
//     (no risk label whatsoever) -- every legitimately assigned PR
//     appears SOMEWHERE.
//   - KindAwaitingApproval: plan-mode plans the actor is entitled to
//     approve (authz.Authorize(ActionApprovePlan, ...), the exact same
//     verdict httpapi.canActOnPlan already renders for the real approve/
//     reject endpoints) PLUS handoff items (§14.4): a PR the actor is
//     assigned to that also carries the "handoff" label rides this kind
//     instead of needs_review/ready_to_merge, since a handoff decision
//     ("send to engineering?") is not an ordinary code-review action.
//     KNOWN SCOPE LIMIT, documented rather than silently left a gap: this
//     Step discovers handoff PRs via the SAME assignee/requested-reviewer
//     mechanism as any other PR -- a handoff PR whose deciding PM is
//     neither assigned nor a requested reviewer on the resulting GitHub
//     PR will not surface here. §14.4's own v2 (a dedicated child-session
//     escalation) is explicitly deferred already ("only if handoff volume
//     justifies it"); building a SEPARATE discovery mechanism ahead of
//     that need would be speculative scope this Step does not add.
//   - KindNeedsAttention (ADMIN ONLY, §16.1's own parenthetical, enforced
//     by Build itself -- never populated for a non-admin actor): failed,
//     resumable sessions; automations auto-paused (consecutive_failures
//     at or past automation.AutoPauseThreshold when status is 'paused' --
//     the ONLY durable signal that distinguishes an auto-pause from a
//     direct admin PauseAutomation call, since both write the identical
//     status='paused' transition and this table carries no separate
//     pause-reason column); dead-lettered outbox deliveries.
//
// # Structural exclusion (§17)
//
// Every PR candidate is checked against sentinel_fixes.fix_pr_number
// (SentinelFixStore.ExistsByFixPRNumber) BEFORE it is ever classified into
// a kind -- a sentinel-auto-fix follow-up PR is excluded outright, never
// merely filtered by a label or a convention someone could forget to
// apply consistently (§16.1: "Make this a structural exclusion, not a
// filter someone can forget").

package decisioninbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/guardcount"
	"github.com/narvidev/narvi/internal/app/platformswitch"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/reviewfreshness"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	"github.com/narvidev/narvi/internal/domain/automation"
	"github.com/narvidev/narvi/internal/domain/decisioninbox"
	"github.com/narvidev/narvi/internal/domain/framecut"
	"github.com/narvidev/narvi/internal/domain/handoff"
	domainplatformswitch "github.com/narvidev/narvi/internal/domain/platformswitch"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
	"github.com/narvidev/narvi/internal/platform"
)

// maxAttentionRowsPerSource bounds each of the three needs_attention
// sub-scans (failed sessions, paused automations, dead-letter outbox) --
// §21.1's own "bounded from day one" discipline.
const maxAttentionRowsPerSource = 100

// Deps bundles every dependency Build needs -- constructed once at
// process wiring time (cmd/control-plane/main.go), mirroring every other
// app-layer Deps struct in this codebase.
type Deps struct {
	Plans    *postgres.PlanStore
	Sessions *postgres.SessionStore

	// Turns and Events back each awaiting plan's cut report (Item.PlanCut,
	// buildPlanItems): the plan's own turn window and its token frames,
	// read as the approval reads them. Optional (nil-safe, like
	// GitHubPRSessions below): without either, no row reports a cut, and
	// the server still refuses to approve a cut plan.
	Turns  *postgres.TurnStore
	Events *postgres.EventStore

	Participants   *postgres.ParticipantStore
	Automations    *postgres.AutomationStore
	Outbox         *postgres.OutboxStore
	ReviewFindings *postgres.ReviewFindingStore
	SentinelFixes  *postgres.SentinelFixStore
	Artifacts      *postgres.ArtifactStore
	Identities     *postgres.IdentityStore

	// GitHubPRSessions backs the "open review" action: the forward,
	// non-claiming (repoFullName, prNumber) -> session_id lookup a PR row
	// needs to link to Narvi's own review readout instead of GitHub, when
	// -- and ONLY when -- Narvi has actually been mentioned on that exact
	// PR. Optional (nil-safe, mirroring ReleaseManifestChecks below): a
	// caller that never wires this simply never resolves a session id for
	// any PR row, which degrades the affordance (external GitHub link
	// only) without ever failing the read.
	GitHubPRSessions *postgres.GitHubPRSessionStore
	// ReleaseManifestChecks backs release-cut rows (§15): the ALREADY-computed,
	// ALREADY-persisted manifest check for a PR that internal/domain/
	// intent.DetectRelease identified as a release PR at review-session-
	// creation time (internal/adapters/inbound/github's own
	// triggerReleaseManifestCheckBestEffort) and internal/app/
	// releasereview.Run has since finished computing. A PR with no
	// persisted check -- never mentioned at all, or mentioned but not yet
	// processed by that background worker -- is simply not tagged as a
	// release cut; this package never fabricates one. Optional (nil-safe,
	// mirroring GitHubPRSessions above).
	ReleaseManifestChecks *postgres.ReleaseManifestCheckStore

	// PlatformSettings backs the autonomy freeze's banner and held rows
	// (technical plan §40.2, freeze.go): Build reads the freeze once per
	// load, with no cache. nil reads as a freeze that could not be read
	// (Result.AutonomyFreezeUnread), never as "not frozen".
	PlatformSettings *postgres.PlatformSettingsStore
	// Workflows backs Result.HeldWorkflowAdvances (§40.2, §25.9): the
	// workflow runs whose automatic advance the freeze holds. Optional
	// (nil-safe, mirroring GitHubPRSessions above): without it, no held
	// advance is listed.
	Workflows *postgres.WorkflowStore

	SCMCache *SCMCache

	// GitHubOutbound is §12.5's GitHub outbound axis: the bot credential
	// the read model reads a base branch's required checks with (§21.2's
	// "CI green means the required checks" amendment, requiredchecks.go),
	// so one cached answer per base branch serves every actor. nil when
	// the axis is off: the read model then reads no requirements, shows no
	// row ready to merge, and says so (Result.RequiredChecksNotRead) --
	// never "requires nothing", never degraded. The merge path does not
	// use it: a Merge click reads the requirements with the person's own
	// token and the auto-merge worker with the bot token it merges with.
	GitHubOutbound *platform.GitHubOutboundConfig
	// Switches reads GitHub outbound's runtime off (technical plan §40.2's
	// amendment) once per Build, before any row is read: off at runtime,
	// the load reads as GitHubOutbound nil throughout.
	// *platformswitch.Reader in production; nil reads GitHubOutbound as
	// configured (tests only).
	Switches platformswitch.GitHubOutboundSwitch

	TokenEncryptionKey []byte
	Timeouts           platform.Timeouts

	// ReviewVerdict bundles the (§21.1/§21.2) stores the REAL
	// auto-approval eligibility engine needs -- review_verdicts history
	// (the latest verdict per PR), repo_settings' own auto-approval
	// config, and the contradiction-rate outcome table. Replaces §16's
	// own interim internal/domain/decisioninbox.
	// ComputeAutoApprovalEligible, deleted by this Step -- see
	// buildPROpenItem/revalidateCore below for the two call sites.
	ReviewVerdict appreviewverdict.Deps

	// GuardCount (§33.6) records the merge criteria each live
	// re-validation evaluated, once per pull request and live head, under
	// the host that ran it: the Merge click (RevalidateForMerge) or the
	// auto-merge worker's tick (RevalidateForAutoMerge). The inbox's own
	// rows, which refuse no action, are never recorded. Nil records
	// nothing.
	GuardCount *guardcount.Recorder
}

// Result is Build's own return shape.
type Result struct {
	Items []Item

	// SCMAsOf is when the PR-derived items (ready_to_merge/needs_review)
	// were actually fetched from GitHub -- nil when the actor has no
	// usable linked GitHub credential (no PR items were attempted at
	// all), never a silent "now" standing in for a cache hit's own real,
	// earlier fetch instant (§16.2: "the response carries its as-of
	// timestamp... never presented as live truth").
	SCMAsOf *time.Time

	// SCMFetchFailed is the third state SCMAsOf==nil alone cannot express:
	// true iff the actor's PR-derived rows in
	// this Result are a known-incomplete or degraded picture. ONE channel,
	// fed by several independent producers (deliberately reusing this SAME
	// field rather than adding a second one, so a client only ever has one
	// boolean to check):
	//
	//  1. The live PR fetch failed outright (buildPRItems returned an
	//     error -- a revoked token, a GitHub incident, a timeout). SCMAsOf
	//     stays nil here: no PR items were attempted at all.
	//  2. resolveActorGitHubCredential hit a genuine identity-store DB
	//     error or token-decrypt failure (P2-1) -- distinct from simply
	//     having no linked GitHub identity at all (a legitimate,
	//     NON-degraded empty state, which leaves this field false). SCMAsOf
	//     also stays nil here: no fetch was even attempted.
	//  3. SCMCache.ListOpenPRsForUser's own truncated return (P1-2): one of
	//     GitHub's two discovery queries itself failed while the other
	//     still returned a real, if partial, result. SCMAsOf IS set here
	//     (a genuine, if partial, fetch happened) and Items MAY be
	//     non-empty.
	//  4. buildPRItems' own per-PR §17 SentinelFixStore exclusion check
	//     erroring (P1-3): that ONE row is dropped (fails closed, excluded)
	//     but the overall read is no longer a complete picture either.
	//     SCMAsOf is set here too, same as (3).
	//  5. A per-PR ports.OpenPR.ReviewDecisionDegraded: githubapi.fetchReviewDecision
	//     itself failed for that ONE
	//     PR. Unlike (4), the row is NOT dropped -- buildPROpenItem still
	//     renders it, demoted out of ready_to_merge (that field's own doc
	//     comment) -- but the overall read is, again, no longer a complete
	//     picture. SCMAsOf is set here too, same as (3)/(4).
	//  6. assessRow's own live SCM reads for that ONE PR --
	//     the live freshness read (reviewfreshness.ReadLive, through
	//     SCMCache.FreshnessReads: the base branch's tip, the ancestor
	//     link's, or either fast-forward-ancestry confirmation) failing at
	//     any step (E5, third adversarial-review round), or the read of
	//     the base branch's required checks (SCMCache.ListRequiredChecks,
	//     §21.2's "CI green means the required checks"). Before this
	//     producer existed, a row demoted out of ready_to_merge by either
	//     failure's own fail-closed reason (ReasonBaseSHAUnknown/
	//     ReasonBaseMoved) rendered identically to a row the engine
	//     genuinely judged ineligible -- exactly the "failure rendering as
	//     a confident normal state" shape this codebase has repeatedly had
	//     to fix elsewhere. Same shape as (5): the row is NOT dropped, only
	//     demoted, and SCMAsOf is set here too. Since the merge assessment
	//     lists every criterion, the read counts as degraded only when such
	//     a failed read is all that refuses the row, the path conditions
	//     and the label aside (rowAssessment.Degraded): a retry could then
	//     make it eligible.
	//  7. A per-PR ports.OpenPR.CIConclusionDegraded (F2/F4): githubapi.fetchCIConclusionLive itself could not fully
	//     read that ONE PR's CI composite (either GET failed, or a
	//     decoded check-runs page was a confirmed truncated prefix, F1).
	//     Exactly the same shape as (5): the row is NOT dropped --
	//     buildPROpenItem/assessRow still demote it out of
	//     ready_to_merge (ReasonCIConclusionDegraded) -- but the overall
	//     read is, again, no longer a complete picture. Before this
	//     producer existed, this was the ONE per-PR degraded signal that
	//     never raised this field at all: a half-read CI composite
	//     demoted its own row correctly while the inbox as a whole kept
	//     reporting a confident, complete picture -- the "failure
	//     rendering as a confident normal state" shape (6) already
	//     describes, left open for this one field alone. SCMAsOf is set
	//     here too, same as (3)/(4)/(5).
	//
	// UNLIKE this field's own previous doc comment claimed, SCMAsOf
	// non-nil and SCMFetchFailed true are NOT mutually exclusive as of
	// producers (3)/(4) above -- a partial-but-real fetch can legitimately
	// carry both a real as-of instant and a flag telling the caller not to
	// present the rows present as complete. The contract (dtos.schema.
	// json) previously documented scmAsOf==null as the ONLY signal here --
	// an outage was indistinguishable from "you have no GitHub linked" to
	// a contract-abiding client, which would render the wrong empty state.
	SCMFetchFailed bool

	// RequiredChecksNotRead is true when this deployment's GitHub outbound
	// is off (Deps.GitHubOutbound nil, or off at runtime for this load):
	// the inbox then reads no base
	// branch's required checks (§21.2), so no pull request is shown ready
	// to merge. A configuration, stable across loads, never a failure --
	// SCMFetchFailed says nothing about it. A person's Merge click reads
	// the requirements with their own token and is not affected.
	RequiredChecksNotRead bool

	// DecisionLatencyMedian/DecisionLatencySampleSize/
	// DecisionLatencyComputed mirror §21.1's own "not yet computed
	// sentinel, distinct from a real zero" discipline for every other
	// analytics rollup in this codebase -- DecisionLatencyComputed=false
	// means "no data in the window", never rendered identically to a
	// real, computed zero-second median.
	DecisionLatencyMedian     time.Duration
	DecisionLatencySampleSize int
	DecisionLatencyComputed   bool

	// AutonomyFreeze is the autonomy freeze as this load read it (technical
	// plan §40.2, freeze.go), once and with no cache, the same for every
	// role: a client shows one banner while it is frozen. Its zero value
	// reads not frozen.
	AutonomyFreeze sqlcgen.GetAutonomyFreezeRow
	// AutonomyFreezeUnread is true when the freeze could not be read for
	// this load: AutonomyFreeze then reads not frozen only because nothing
	// was read, and a client says the state is unknown -- a failed read
	// never renders as "not frozen". No row is marked held then
	// (Item.HeldByFreeze), since nothing says the freeze holds it.
	AutonomyFreezeUnread bool
	// HeldWorkflowAdvances are the workflow runs whose automatic advance the
	// freeze holds (§40.2, §25.9), on sessions the actor may decide
	// workflow steps on, oldest first, at most maxHeldWorkflowAdvances --
	// see buildHeldWorkflowAdvances. HeldWorkflowAdvancesTotal is how many
	// there are: more than the list holds when the bound cut it.
	HeldWorkflowAdvances      []HeldWorkflowAdvance
	HeldWorkflowAdvancesTotal int
}

// Build assembles, ranks, and returns the full decision inbox for
// (actorUserID, actorRole) as of now -- see this file's own top doc
// comment for the full per-kind design.
func Build(ctx context.Context, deps Deps, actorUserID pgtype.UUID, actorRole authz.Role, now time.Time) (Result, error) {
	logger := platform.Logger(ctx)

	// The freeze is read once, first, for the whole load (§40.2): the
	// banner and every row's held mark come from this one read.
	freeze, freezeUnread := readAutonomyFreeze(ctx, deps)
	// So is GitHub outbound's runtime off (§40.2's amendment): off, every
	// row of this load reads as GitHub outbound off, with no bot read.
	deps.GitHubOutbound = platformswitch.GitHubOutbound(ctx, deps.Switches, deps.GitHubOutbound, domainplatformswitch.SiteDecisionInbox)

	var items []Item
	var scmAsOf *time.Time
	var scmFetchFailed bool

	login, token, ok, credDegraded := resolveActorGitHubCredential(ctx, deps, actorUserID)
	switch {
	case ok:
		prItems, asOf, degraded, err := buildPRItems(ctx, deps, login, token, now)
		if err != nil {
			logger.Error("decisioninbox: build pr items failed", "error", err)
			scmFetchFailed = true
		} else {
			items = append(items, prItems...)
			scmAsOf = &asOf
			if degraded {
				// P1-2/P1-3: a truncated (partial) GitHub read, or a
				// per-PR §17 exclusion-check error -- see Result.
				// SCMFetchFailed's own doc comment for the full producer
				// list. The fetch itself still succeeded (asOf above is a
				// real instant), so this is deliberately NOT an `else`
				// branch of the `err != nil` check above.
				scmFetchFailed = true
			}
		}
	case credDegraded:
		// P2-1: a genuine identity-store DB error or token-decrypt
		// failure resolving the actor's OWN GitHub credential -- routed
		// into the SAME degraded signal, never silently rendered
		// identically to "you have no GitHub linked" (ok=false,
		// credDegraded=false, which leaves scmFetchFailed correctly
		// false below).
		scmFetchFailed = true
	}

	planItems, err := buildPlanItems(ctx, deps, actorUserID, actorRole, now, logger)
	if err != nil {
		logger.Error("decisioninbox: build plan items failed", "error", err)
	} else {
		items = append(items, planItems...)
	}

	if actorRole == authz.RoleAdmin {
		items = append(items, buildAttentionItems(ctx, deps, now, logger)...)
	}
	items = append(items, buildHeldAutomationItems(ctx, deps, actorUserID, actorRole, now, logger)...)

	markHeldByFreeze(ctx, deps, items, freeze.AutonomyFrozen)
	heldAdvances, heldAdvancesTotal := buildHeldWorkflowAdvances(ctx, deps, actorUserID, actorRole, logger)

	items = rank(items)

	median, sampleSize, computed, err := Metrics(ctx, deps, now)
	if err != nil {
		logger.Error("decisioninbox: compute decision latency failed", "error", err)
	}

	return Result{
		Items:                     items,
		SCMAsOf:                   scmAsOf,
		SCMFetchFailed:            scmFetchFailed,
		RequiredChecksNotRead:     deps.GitHubOutbound == nil,
		DecisionLatencyMedian:     median,
		DecisionLatencySampleSize: sampleSize,
		DecisionLatencyComputed:   computed,
		AutonomyFreeze:            freeze,
		AutonomyFreezeUnread:      freezeUnread,
		HeldWorkflowAdvances:      heldAdvances,
		HeldWorkflowAdvancesTotal: heldAdvancesTotal,
	}, nil
}

// rank sorts items by internal/domain/decisioninbox's own decision-cost-
// then-age ordering (§16.1).
func rank(items []Item) []Item {
	keys := make([]decisioninbox.RankKey, len(items))
	for i, it := range items {
		keys[i] = decisioninbox.RankKey{Kind: it.Kind, EnteredQueueAt: it.EnteredQueueAt}
	}
	order := decisioninbox.SortIndex(keys)
	sorted := make([]Item, len(items))
	for i, idx := range order {
		sorted[i] = items[idx]
	}
	return sorted
}

// resolveActorGitHubCredential fetches actorUserID's own linked GitHub
// identity and decrypts its stored OAuth token -- mirrors httpapi.
// ApplySuggestion's own identical decrypt-and-use pattern
// (reviewfindings.go) exactly, applied here to the CURRENT actor rather
// than an acting maintainer on a specific finding.
//
// ok=false means this actor's PR-derived items are simply skipped --
// never an error that fails the whole Build call, since plan/attention
// items still have plenty to show independent of any GitHub credential.
// degraded distinguishes WHY:
//
//   - ok=false, degraded=false: no linked GitHub identity exists at all
//     (pgx.ErrNoRows from the identity lookup) or the linked identity
//     carries no stored token -- a legitimate, common, NON-degraded empty
//     state. Build renders this identically to "no GitHub linked",
//     exactly as before this fix.
//   - ok=false, degraded=true: the lookup or decrypt ITSELF could not be
//     completed -- a genuine identity-store DB error (anything other than
//     pgx.ErrNoRows) or a token-decrypt failure. Before this fix, this
//     collapsed into the exact same ok=false as "no linked identity",
//     so a client rendered "you have no GitHub linked" for what was
//     actually an outage. Build (below) now routes this into the SAME
//     Result.SCMFetchFailed degraded signal P1-2/P1-3 use (see that
//     field's own doc comment for the full producer list) -- ONE channel,
//     several producers, not a second one.
func resolveActorGitHubCredential(ctx context.Context, deps Deps, actorUserID pgtype.UUID) (externalID, token string, ok bool, degraded bool) {
	identity, err := deps.Identities.GetByUserAndProvider(ctx, actorUserID, sqlcgen.IdentityProviderGithub)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", false, false
		}
		platform.Logger(ctx).Error("decisioninbox: resolve actor github credential: identity lookup failed", "error", err)
		return "", "", false, true
	}
	if identity.AccessTokenEncrypted == nil {
		return "", "", false, false
	}
	plaintext, err := platform.DecryptToken(deps.TokenEncryptionKey, identity.AccessTokenEncrypted)
	if err != nil {
		platform.Logger(ctx).Error("decisioninbox: resolve actor github credential: decrypt token failed", "error", err)
		return "", "", false, true
	}
	// Never logged, here or anywhere it might propagate to -- mirrors
	// scmcredentials.go/reviewfindings.go's own identical discipline.
	return identity.ExternalID, string(plaintext), true, false
}

// buildPRItems fetches and classifies every open PR the actor is
// currently assigned to -- see this file's own top doc comment for the
// full ready_to_merge/needs_review/handoff decision and the §17
// structural exclusion.
//
// degraded is true iff this
// read is known to be an incomplete/partial picture despite otherwise
// succeeding -- see Result.SCMFetchFailed's own doc comment for the full
// producer list this feeds into; asOf is still a real, honest fetch
// instant even when degraded is true (a partial read is still a REAL
// read, just not a complete one).
func buildPRItems(ctx context.Context, deps Deps, actorGitHubID, token string, now time.Time) (items []Item, asOf time.Time, degraded bool, err error) {
	prs, asOf, truncated, err := deps.SCMCache.ListOpenPRsForUser(ctx, ports.ListOpenPRsForUserSpec{GitHubExternalID: actorGitHubID, Token: token}, now)
	if err != nil {
		return nil, time.Time{}, false, err
	}
	degraded = truncated

	// One fresh budget per Build call -- see codeOwnersBudget's own doc
	// comment for why this must never be shared
	// across actors/requests the way deps.SCMCache itself is.
	budget := newCodeOwnersBudget(maxCodeOwnerResolutionsPerBuild)
	// appReads is this load's reads of the Apps behind commit statuses
	// (requiredchecks.go): each slug read at most once, whatever the rows,
	// and a failure logged once. Per load, like budget, never shared.
	appReads := newAppIDReads()

	items = make([]Item, 0, len(prs))
	for _, pr := range prs {
		if pr.Draft {
			continue
		}

		repoFullName := pr.Owner + "/" + pr.Repo

		excluded, existsErr := deps.SentinelFixes.ExistsByFixPRNumber(ctx, repoFullName, int32(pr.Number))
		if existsErr != nil {
			// §17's structural exclusion must fail CLOSED: a store error means "cannot prove this is NOT
			// a sentinel-auto-fix follow-up", treated identically to a
			// CONFIRMED one below -- excluded outright, never best-effort
			// passed through as if the check had simply found nothing.
			// platformAuthorship (below) already fails closed on its own
			// store error; this now matches it. This ALSO marks the overall read
			// degraded: a row was
			// just dropped due to an infra failure, not a confirmed
			// exclusion, so the read is no longer a complete picture --
			// see Result.SCMFetchFailed's own doc comment.
			platform.Logger(ctx).Error("decisioninbox: check sentinel-fix exclusion failed -- failing closed (excluding this pr)", "error", existsErr, "repo", repoFullName, "pr_number", pr.Number)
			degraded = true
			continue
		}
		if excluded {
			continue // §17 structural exclusion -- never a row, regardless of any other criterion.
		}

		if pr.ReviewDecisionDegraded {
			// a per-PR degraded review-decision read
			// (githubapi.fetchReviewDecision itself failed for this ONE PR)
			// means HasChangesRequested is not a confirmed fact for this
			// row -- buildPROpenItem (below) already fails this row closed
			// (demoted out of ready_to_merge, see its own doc comment), and
			// the OVERALL read is no longer a complete picture either,
			// mirroring producers (3)/(4) on Result.SCMFetchFailed's own
			// doc comment (a per-row degrade still marks the whole batch).
			degraded = true
		}
		if pr.CIConclusionDegraded {
			// F2/F4: CIConclusionDegraded's own sibling
			// fix above (ReviewDecisionDegraded) already marks the WHOLE
			// batch degraded when a per-PR review-decision read could not
			// be fully confirmed -- CIConclusionDegraded carries the
			// IDENTICAL "this row's own SCM read was incomplete" fact
			// (githubapi.fetchCIConclusionLive's own doc comment: either
			// GET failed, or a decoded check-runs page was a confirmed
			// truncated prefix, F1) and, before this fix, raised NO
			// signal here at all: the row's merge assessment
			// already demote this ONE row out of ready_to_merge
			// (ReasonCIConclusionDegraded), but the inbox as a WHOLE kept
			// reporting Result.SCMFetchFailed=false -- a half-read CI
			// composite rendering as a confident, complete picture, the
			// exact "failure rendering as a confident normal state" shape
			// this repository has already fixed for every OTHER SCM-read
			// degradation. Mirrors pr.ReviewDecisionDegraded immediately
			// above -- a per-row degrade still marks the whole batch.
			degraded = true
		}
		item, itemDegraded := buildPROpenItem(ctx, deps, pr, repoFullName, actorGitHubID, token, now, budget, appReads)
		if itemDegraded {
			// E5, third adversarial-review round: buildPROpenItem's own
			// assessRow call hit a live SCM lookup failure that alone refuses
			// THIS one row -- see Result.SCMFetchFailed's own producer list
			// (6) and buildPROpenItem's own doc comment. Mirrors
			// pr.ReviewDecisionDegraded immediately above: a per-row
			// degrade still marks the whole batch.
			degraded = true
		}
		items = append(items, item)
	}

	return items, asOf, degraded, nil
}

// buildPROpenItem assembles one Item for an already-filtered, non-draft,
// non-§17-excluded OpenPR. degraded (E5, third adversarial-review round)
// is true iff assessRow's own live SCM reads (the live freshness read
// through reviewfreshness.ReadLive, or the base branch's required checks)
// failed for this ONE row and nothing else the engine decides refuses it
// -- see rowAssessment.Degraded and Result.SCMFetchFailed's own
// producer list (6) for the full "why": without
// this, a row demoted out of ready_to_merge purely because a live GitHub
// call failed rendered identically to one demoted on a genuine,
// considered ineligibility judgement, exactly the "failure rendering as
// a confident normal state" shape this codebase has already fixed
// elsewhere for this same Result field (producers 1-5).
// acceptanceContextStillFresh reports whether recordContext (the accepted
// verdict's own persisted base ref and ancestor chain, internal/domain/
// reviewverdict.Context) still matches pr's CURRENT, already-fetched
// (§16.2's own short-TTL-cached, "never presented as live truth") base
// ref and ancestor chain (finding F6, adversarial review). Applicable
// alone (reviewverdict.Acceptance.Applicable's own doc comment) can only
// ever confirm "same verdict, still not revoked" -- by design, it
// defers "a moved base or a changed ancestor chain" to autoapproval.
// ComputeEligibleWithAcceptance's own LIVE, unconditional freshness
// checks (revalidateCore, revalidate.go), which this read-model function
// never runs: doing so here would mean a new, uncached GitHub call on
// every decision-inbox render, exactly the "SCM data is cached... never
// presented as live truth" posture §16.2 forbids trading away. So
// before this fix, a row whose base had moved or whose ancestor chain
// had changed still rendered its stale acceptance as active right up
// until the human clicked Merge and got refused -- contradicting the
// wire contract (DecisionInboxItem.acceptanceJustification's own
// description: "null ... whose acceptance no longer binds to the
// current verdict (a new attempt, a moved base, a changed ancestor
// chain)") and telling a human the acceptance stands when it does not.
//
// This function closes the REF-level half of that gap with NO new I/O,
// using data buildPROpenItem's own caller has already fetched: a base
// REF change (a genuine retarget) or an ancestor-chain REF change (a
// genuine stack restructure) makes ComputeEligibleWithAcceptance refuse
// UNCONDITIONALLY, with no fast-forward tolerance possible (see
// ComputeEligible's own ReasonBaseMoved/ReasonAncestorChainChanged doc
// comments) -- so a ref-level mismatch here is a fact this function can
// assert confidently, before any live SHA resolution: a merge attempt
// against this exact acceptance is GUARANTEED to refuse. A ref-level
// MATCH does NOT by itself prove the acceptance is still eligible (the
// base's own SHA could still have moved in a way only a live
// ResolveBranchSHA/IsAncestor call, revalidateCore's own, can confirm,
// and that live call may yet tolerate a confirmed fast-forward) -- this
// function only ever narrows "still shown" away from "definitely wrong",
// never widens it to "definitely still applies". The residual (a base
// SHA move this function cannot see) is accepted here for the SAME
// reason revalidateCore's own BaseAdvancedWithoutRewrite tolerates it at
// merge time: an ordinary, unrelated merge to trunk must not read as
// "your acceptance is gone" any more than it reads as "your verdict is
// stale" elsewhere in this design.
//
// CORRECTED (round 3, finding R2, adversarial review): this function
// deliberately does NOT compare head SHA -- it structurally CANNOT from
// recordContext alone, since reviewverdict.Context (record.go's own doc
// comment) is defined as the review-context snapshot BEYOND HeadSHA,
// which lives on the separate Record.HeadSHA field instead. The head-SHA
// half of "a new attempt, a moved base, or a changed ancestor chain makes
// it inapplicable" (§21.1b) is therefore the CALLER's job -- see
// buildPROpenItem's own acceptance-display block, which holds both
// record.HeadSHA and pr.HeadSHA already and compares them directly,
// alongside this function's own ref-level check, before ever setting
// AcceptanceID. Before that caller-side fix, a push that landed with no
// new review attempt yet dispatched (the auto-retrigger is debounced and
// budget-capped, ReviewAutoRetriggerBudget -- once that budget is spent,
// NO new attempt ever arrives to invalidate the acceptance) left this
// function's own ref-level check trivially satisfied (base ref/ancestor
// chain unchanged) while the PR's live head SHA had already moved past
// what was accepted -- exactly the ReasonStaleVerdict gap
// autoapproval.ComputeEligible's own unconditional head-SHA-equality
// check (checked BEFORE, and never waived by, the acceptance-waivable
// criteria) would refuse on at merge time, permanently misrepresented
// here as "still active".
func acceptanceContextStillFresh(recordContext reviewverdict.Context, pr ports.OpenPR) bool {
	if recordContext.BaseRef != pr.BaseRef {
		return false
	}
	if len(recordContext.AncestorChain) != len(pr.AncestorChain) {
		return false
	}
	for i, link := range recordContext.AncestorChain {
		if link.Ref != pr.AncestorChain[i].Ref {
			return false
		}
	}
	return true
}

func buildPROpenItem(ctx context.Context, deps Deps, pr ports.OpenPR, repoFullName, actorGitHubID, token string, now time.Time, budget *codeOwnersBudget, appReads *appIDReads) (Item, bool) {
	var degraded bool
	provenance := resolvePRProvenance(ctx, deps, pr, repoFullName, actorGitHubID, token, now, budget)

	hasNeedsHuman, riskLabel, isHandoffPR := classifyPRLabels(pr.Labels)

	findingCounts, findingsErr := countOpenFindings(ctx, deps, repoFullName, pr.Number)
	findingsUnknown := false
	if findingsErr != nil {
		// Fail CLOSED -- see countOpenFindings' own doc comment for why a
		// degraded zero would be actively dangerous, not merely imprecise:
		// the merge assessment lists the count as not read, and
		// findingsUnknown stops a zero from being rendered on the wire as
		// an honest, real findings count (Item.FindingsUnknown).
		platform.Logger(ctx).Error("decisioninbox: count open findings failed -- failing closed (listed as not read)", "error", findingsErr, "repo", repoFullName, "pr_number", pr.Number)
		findingsUnknown = true
	}
	ciGreen := pr.CIConclusion == ports.CIConclusionSuccess

	// sessionID resolves the review session Narvi has actually run
	// against this EXACT (repoFullName, pr.Number), if any -- see
	// resolveReviewSessionID's own doc comment for why this, and never
	// artifacts.GetPRArtifactByURL's authoring session (platformAuthorship
	// below), is the right session id for this purpose.
	sessionID := resolveReviewSessionID(ctx, deps, repoFullName, pr.Number)

	// isReleaseCut/manifestFindingsCount/aggregateReviewTriggered/
	// compositionReviewed/compositionDecision resolve this PR's own
	// release-cut status -- see resolveReleaseCut's own doc comment.
	isReleaseCut, manifestFindingsCount, aggregateReviewTriggered, manifestCoveragePartial, compositionReviewed, compositionDecision := resolveReleaseCut(ctx, deps, repoFullName, pr.Number)

	// verdictID/acceptanceID/acceptanceJustification/acceptedAt (§21.1b:
	// "human acceptance of a verdict the engine refuses") -- display
	// only, best-effort: a lookup failure here degrades to "no
	// verdict/acceptance shown", never a failed row (mirrors
	// resolveReviewSessionID/resolveReleaseCut's own identical "this is
	// display data, not eligibility" posture in this same function --
	// a failure here never marks the read degraded: the merge assessment
	// lists the verdict as not read, which refuses the row by itself). verdictID is resolved unconditionally, ahead of
	// the acceptance check, so a client always has (finding F3,
	// adversarial review) the ONE verdict id it must name back on
	// AcceptReviewVerdictRequest. The same read is the merge assessment's
	// verdict (assessRow): a store error lists the verdict as not read.
	var verdictID string
	var acceptanceID string
	var acceptanceJustification string
	var acceptedAt time.Time
	var acceptedByUserID string
	record, hasVerdict, verdictErr := appreviewverdict.GetLatest(ctx, deps.ReviewVerdict, repoFullName, int32(pr.Number))
	verdict := verdictRead{record: record, ok: hasVerdict, err: verdictErr}
	if verdictErr != nil {
		platform.Logger(ctx).Error("decisioninbox: get latest review verdict failed -- omitting verdict/acceptance display data for this row, and listing its verdict as not read", "error", verdictErr, "repo", repoFullName, "pr_number", pr.Number)
	} else if hasVerdict {
		verdictID = record.ID
		// Short-circuits on GetActiveAcceptance's own ok=false (the
		// common case: most PRs are never accepted).
		if acceptance, acceptanceOK, acceptanceErr := appreviewverdict.GetActiveAcceptance(ctx, deps.ReviewVerdict.Acceptances, repoFullName, int32(pr.Number)); acceptanceErr != nil {
			platform.Logger(ctx).Warn("decisioninbox: get active review verdict acceptance failed -- omitting acceptance display data for this row", "error", acceptanceErr, "repo", repoFullName, "pr_number", pr.Number)
		} else if acceptanceOK {
			// hasNewerAttempt (finding F1, adversarial review): a
			// best-effort, DISPLAY-only read (unlike revalidateCore's own
			// fail-CLOSED-with-a-hard-error twin, revalidate.go) -- a
			// lookup error here degrades to hasNewerAttempt=true
			// (HasNewerReviewAttempt's own doc comment: its error default
			// IS the safe "deny" answer), which simply omits this row's
			// acceptance display data exactly like every other
			// best-effort failure in this function, never a failed Build
			// call.
			hasNewerAttempt, newerErr := appreviewverdict.HasNewerReviewAttempt(ctx, deps.ReviewVerdict.Turns, acceptance)
			if newerErr != nil {
				platform.Logger(ctx).Warn("decisioninbox: check newer review attempt failed -- omitting acceptance display data for this row", "error", newerErr, "repo", repoFullName, "pr_number", pr.Number)
			}
			// record.HeadSHA == pr.HeadSHA (round 3, finding R2, adversarial
			// review) closes the head-SHA half of "a new attempt, a moved
			// base, or a changed ancestor chain makes it inapplicable"
			// (§21.1b) -- see acceptanceContextStillFresh's own doc comment
			// (immediately above) for why that function structurally cannot
			// check this itself (reviewverdict.Context is the snapshot
			// BEYOND HeadSHA; the head lives on Record.HeadSHA, which this
			// call site already holds, alongside pr.HeadSHA -- no new I/O).
			// Without this check, a push landing with no new review attempt
			// yet dispatched (the auto-retrigger is debounced and capped by
			// ReviewAutoRetriggerBudget -- once that budget is spent, no new
			// attempt ever arrives to invalidate the acceptance) left
			// record.ID/hasNewerAttempt/acceptanceContextStillFresh all
			// trivially satisfied while the live head SHA had already moved
			// past what was accepted, permanently misrepresenting a stale
			// acceptance as active.
			if acceptance.Applicable(record.ID, hasNewerAttempt) && record.HeadSHA == pr.HeadSHA && acceptanceContextStillFresh(record.Context, pr) {
				acceptanceID = acceptance.ID
				acceptanceJustification = acceptance.Justification
				acceptedAt = acceptance.AcceptedAt
				acceptedByUserID = acceptance.AcceptedByUserID
			}
		}
	}

	item := Item{
		RepoFullName:             repoFullName,
		PRNumber:                 pr.Number,
		Title:                    pr.Title,
		HTMLURL:                  pr.HTMLURL,
		HeadSHA:                  pr.HeadSHA,
		Provenance:               &provenance,
		RiskLabel:                riskLabel,
		CIGreen:                  ciGreen,
		Findings:                 findingCounts.Displayed(),
		UnverifiedAdditions:      findingCounts.UnverifiedAdditions,
		CouldNotReadFindings:     findingCounts.CouldNotRead,
		FindingsUnknown:          findingsUnknown,
		IsHandoff:                isHandoffPR,
		HasApprovingReview:       pr.HasApprovingReview,
		HasChangesRequested:      pr.HasChangesRequested,
		EnteredQueueAt:           pr.CreatedAt,
		SessionID:                sessionID,
		IsRelease:                isReleaseCut,
		ManifestFindingsCount:    manifestFindingsCount,
		AggregateReviewTriggered: aggregateReviewTriggered,
		ManifestCoveragePartial:  manifestCoveragePartial,
		CompositionReviewed:      compositionReviewed,
		CompositionDecision:      compositionDecision,
		VerdictID:                verdictID,
		AcceptanceID:             acceptanceID,
		AcceptanceJustification:  acceptanceJustification,
		AcceptedAt:               acceptedAt,
		AcceptedByUserID:         acceptedByUserID,
	}
	item.AgeSeconds = int64(decisioninbox.Age(item.EnteredQueueAt, now).Seconds())
	item.Stale = decisioninbox.IsStale(item.EnteredQueueAt, now, deps.Timeouts.DecisionInboxStaleAfter)

	switch {
	case isHandoffPR, isReleaseCut:
		// Not code-review merge decisions (§16.1): a handoff is
		// awaiting_approval, a release cut needs_review under the
		// separate release-manifest check (§15). Each row lists that one
		// fact, and nothing else is read for it.
		assessment := autoapproval.AssessMerge(autoapproval.MergeInput{Path: autoapproval.PathFacts{Handoff: isHandoffPR, ReleaseCut: isReleaseCut}}, autoapproval.EligibilityConfig{})
		item.UnmetCriteria = assessment.Unmet
		item.Kind = decisioninbox.KindNeedsReview
		if isHandoffPR {
			item.Kind = decisioninbox.KindAwaitingApproval
		}
		if acceptanceID != "" {
			item.AcceptanceMergeBlockedReason = firstRefusingReason(assessment)
		}
	default:
		// One merge assessment per row (§21.2), with the acceptance that
		// applies to it: the kind, AcceptanceMergeable and its blocked
		// reason, MergeableIfRequiredChecksPass, the degraded flag and the
		// contested record are all read from it, so none of them can
		// disagree with the list the row carries.
		path := autoapproval.PathFacts{
			ReviewDecisionRead: !pr.ReviewDecisionDegraded,
			ChangesRequested:   pr.HasChangesRequested,
			PlatformAuthored:   platformAuthorship(ctx, deps, pr.HTMLURL),
			// A count that could not be read fails closed, listed unread.
			// The inbox names no dismissed finding: each is listed until a
			// person's click names it, or the row's acceptance waives the
			// rebuttals recorded at or before it.
			OpenFindings: findingCounts.fact(findingsErr == nil, nil, acceptedAt),
		}
		row := assessRow(ctx, deps, repoFullName, pr, path, hasNeedsHuman, verdict, acceptanceID != "", token, now, appReads)
		// T1 (round 4, adversarial review): the ONLY call to
		// recordContestedIfApplicable in this file.
		recordContestedIfApplicable(ctx, deps, repoFullName, pr.Number, hasNeedsHuman, pr.HasChangesRequested, row)
		degraded = row.Degraded
		item.UnmetCriteria = row.Assessment.Unmet
		// ready_to_merge only when nothing at all is listed: an accepted
		// pull request lists what the acceptance waived, so it stays
		// needs_review, its Merge offered through AcceptanceMergeable.
		item.Kind = decisioninbox.KindNeedsReview
		if row.Assessment.Empty() {
			item.Kind = decisioninbox.KindReadyToMerge
		}
		// With GitHub outbound off the inbox reads no requirements; a row
		// whose only refusing entry is that one would merge if its base's
		// requirements are met, which a Merge click reads with the
		// person's own token.
		item.MergeableIfRequiredChecksPass = row.RequiredChecksNotRead && onlyRequirementsUnread(row.Assessment)
		// §26.1: the dismissed findings, for the confirmation a Merge click
		// opens, and whether naming them is all the click needs.
		if len(findingCounts.Dismissed) > 0 {
			item.DismissedFindings = dismissedFindingDetails(ctx, deps, repoFullName, pr.Number, findingCounts.Dismissed)
			item.DismissedMergeable = onlyDismissedRefuses(row.Assessment)
		}
		if acceptanceID != "" {
			if row.Assessment.Eligible() {
				item.AcceptanceMergeable = true
			} else {
				item.AcceptanceMergeBlockedReason = firstRefusingReason(row.Assessment)
			}
		}
	}

	return item, degraded
}

// verdictRead is the row's one read of its latest review verdict: the
// record, whether there is one, and the store error, if any.
type verdictRead struct {
	record reviewverdict.Record
	ok     bool
	err    error
}

// The texts for a verdict or its settings the store could not give the
// read model (the Merge click answers either with a 500 instead).
const (
	reasonVerdictUnread             = "this pull request's review verdict could not be read"
	reasonEligibilitySettingsUnread = "this repository's auto-approval settings could not be read"
)

// rowAssessment is assessRow's answer for one pull-request row.
type rowAssessment struct {
	// Assessment lists every unmet merge criterion of the row.
	Assessment autoapproval.MergeAssessment
	// Degraded is true when a failed GitHub read is listed -- the live
	// freshness read, or the base branch's required checks -- and every
	// other unmet engine criterion, the label and the path conditions
	// aside, is such a read too: a retry could then make the row
	// eligible, so the read model says it is incomplete (§21.2, "only
	// when it is what refuses the row").
	Degraded bool
	// RequiredChecksNotRead is true with GitHub outbound off: the inbox
	// reads no base branch's requirements, a configuration rather than a
	// failure (reasonRequiredChecksNotRead).
	RequiredChecksNotRead bool
	// HeadSHA is the verdict's own head, for the contested record.
	HeadSHA string
}

// assessRow is the read model's merge assessment of one pull-request
// row (§16.1, §21.2): the SAME autoapproval.AssessMerge the Merge click
// asks (revalidateCore), over the SAME facts, so a row the inbox shows
// as ready_to_merge is one the click would merge, and a refused row
// names what remains. The differences are the read model's own:
//
//   - every GitHub read goes through deps.SCMCache (§16.2: cached SCM
//     data, never presented as live truth; the click reads live);
//   - the base branch's required checks are read with the bot's token,
//     and not at all with GitHub outbound off (RequiredChecksNotRead);
//   - a store error never fails the whole inbox: a verdict or settings
//     read that failed is listed as the verdict not read
//     (PathFacts.VerdictUnread), with the built-in settings standing in
//     for the display of the size and path entries only;
//   - any failed live freshness read is worded reasonBaseCommitUnconfirmed.
//
// path carries the facts buildPROpenItem already read; accepted is
// whether an acceptance applies to the row (buildPROpenItem's own
// check: applicable, at the current head, its recorded context still
// fresh). Every fact is read without stopping at the first unmet one;
// the live freshness read runs only for a verdict current but for its
// live base, as on the click.
func assessRow(ctx context.Context, deps Deps, repoFullName string, pr ports.OpenPR, path autoapproval.PathFacts, hasNeedsHuman bool, verdict verdictRead, accepted bool, token string, now time.Time, appReads *appIDReads) rowAssessment {
	cfg, cfgErr := appreviewverdict.LoadEligibilityConfig(ctx, deps.ReviewVerdict, repoFullName)
	if cfgErr != nil {
		platform.Logger(ctx).Error("decisioninbox: load eligibility config failed -- the row lists its verdict as not read", "error", cfgErr, "repo", repoFullName, "pr_number", pr.Number)
		cfg = autoapproval.DefaultEligibilityConfig()
		path.VerdictUnread = reasonEligibilitySettingsUnread
	}
	if verdict.err != nil {
		path.VerdictUnread = reasonVerdictUnread
	}

	var requiredChecks autoapproval.RequiredChecks
	requiredChecksFailed := false
	outboundOff := deps.GitHubOutbound == nil
	if !outboundOff {
		botToken := deps.GitHubOutbound.BotToken()
		required, requiredErr := deps.SCMCache.ListRequiredChecks(ctx, requiredChecksSpec(pr, botToken), now)
		if requiredErr != nil {
			platform.Logger(ctx).Warn("decisioninbox: read base branch's required checks failed -- listed as not read", "error", requiredErr, "repo", repoFullName, "pr_number", pr.Number, "base_ref", pr.BaseRef)
		}
		var factErr error
		requiredChecks, factErr = requiredChecksFact(ctx, required, requiredErr, pr, appReads.through(func(ctx context.Context, slug string) (int64, error) {
			return deps.SCMCache.ResolveAppID(ctx, ports.ResolveAppIDSpec{Slug: slug, Token: botToken})
		}))
		requiredChecksFailed = factErr != nil
	}

	in := headFacts(pr, requiredChecks, hasNeedsHuman)
	liveFailed := false
	var verdictHead string
	if verdict.ok && path.VerdictUnread == autoapproval.ReasonNone {
		verdictHead = verdict.record.HeadSHA
		in = withRecordedVerdict(in, verdict.record)
		if autoapproval.CheckFreshness(in.Freshness()) == autoapproval.ReasonNone {
			live, failure := reviewfreshness.ReadLive(ctx, deps.Timeouts, deps.SCMCache.FreshnessReads(now), token, pr, verdict.record.Context)
			if failure != nil {
				platform.Logger(ctx).Warn("decisioninbox: live freshness read failed -- listed as not read", "step", failure.Step, "error", failure.Err, "repo", repoFullName, "pr_number", pr.Number)
				path.FreshnessUnread = reasonBaseCommitUnconfirmed
				liveFailed = true
			} else {
				in = withLiveFreshness(in, live)
			}
		}
	}

	assessment := autoapproval.AssessMerge(autoapproval.MergeInput{Eligibility: in, Path: path, Accepted: accepted}, cfg)
	if outboundOff {
		for i := range assessment.Unmet {
			if assessment.Unmet[i].Criterion == autoapproval.CriterionRequiredChecksRead {
				assessment.Unmet[i].Reason = reasonRequiredChecksNotRead
			}
		}
	}
	return rowAssessment{
		Assessment:            assessment,
		Degraded:              degradedByFailedReads(assessment, liveFailed, requiredChecksFailed),
		RequiredChecksNotRead: outboundOff,
		HeadSHA:               verdictHead,
	}
}

// degradedByFailedReads is rowAssessment.Degraded's rule: some failed
// GitHub read is listed, and every other entry that refuses is either
// such a read or not the engine's to decide (a path condition, the
// label). A row that a retry could not make eligible -- a failed read
// beside a still-running required check, say -- is refused for a
// reason of its own, and the read model is not called incomplete for it.
func degradedByFailedReads(assessment autoapproval.MergeAssessment, liveFailed, requiredChecksFailed bool) bool {
	sawFailedRead := false
	for _, u := range assessment.Unmet {
		if u.Waived {
			continue
		}
		switch u.Criterion {
		case autoapproval.CriterionReviewDecision, autoapproval.CriterionChangesRequested, autoapproval.CriterionPlatformAuthored,
			autoapproval.CriterionOpenFindings, autoapproval.CriterionNeedsHumanLabel:
			continue
		case autoapproval.CriterionVerdictCurrent:
			if !liveFailed {
				return false
			}
			sawFailedRead = true
		case autoapproval.CriterionRequiredChecksRead:
			if !requiredChecksFailed {
				return false
			}
			sawFailedRead = true
		default:
			return false
		}
	}
	return sawFailedRead
}

// firstRefusingReason is the reason of the first entry an acceptance
// does not waive: what still stands between an accepted pull request
// and its Merge (Item.AcceptanceMergeBlockedReason).
func firstRefusingReason(assessment autoapproval.MergeAssessment) string {
	for _, u := range assessment.Unmet {
		if !u.Waived {
			return string(u.Reason)
		}
	}
	return ""
}

// onlyDismissedRefuses reports whether every entry that refuses is
// dismissed_findings, and one does: a click naming each dismissed finding
// would merge the row.
func onlyDismissedRefuses(assessment autoapproval.MergeAssessment) bool {
	refusing := 0
	for _, u := range assessment.Unmet {
		if u.Waived {
			continue
		}
		if u.Criterion != autoapproval.CriterionDismissedFindings {
			return false
		}
		refusing++
	}
	return refusing > 0
}

// dismissedFindingDetails reads what the Merge confirmation lists of each
// dismissed finding in hashes, in hashes' order: display data, read only
// for a row that has one. A failed read is logged and gives none: the
// criterion still lists them from the count, and a click that names none
// is refused.
func dismissedFindingDetails(ctx context.Context, deps Deps, repoFullName string, prNumber int, hashes []string) []DismissedFinding {
	rows, err := deps.ReviewFindings.ListRebuttedWithRebutter(ctx, repoFullName, int32(prNumber))
	if err != nil {
		platform.Logger(ctx).Warn("decisioninbox: read the dismissed findings' details failed -- the row lists them without details", "error", err, "repo", repoFullName, "pr_number", prNumber)
		return nil
	}
	byHash := make(map[string]DismissedFinding, len(rows))
	for _, r := range rows {
		d := DismissedFinding{IdentityHash: r.IdentityHash, FilePath: r.FilePath, Description: r.Description}
		if r.RebuttalText != nil {
			d.RebuttalText = *r.RebuttalText
		}
		if r.RebuttedBy.Valid {
			d.RebuttedBy = r.RebuttedBy.String()
		}
		if r.RebuttedByName != nil {
			d.RebuttedByName = *r.RebuttedByName
		}
		byHash[r.IdentityHash] = d
	}
	out := make([]DismissedFinding, 0, len(hashes))
	for _, h := range hashes {
		if d, ok := byHash[h]; ok {
			out = append(out, d)
		}
	}
	return out
}

// onlyRequirementsUnread reports whether the one entry that refuses is
// the base branch's requirements not read, the dismissed findings aside:
// the click names those through the confirmation the row's Merge opens.
func onlyRequirementsUnread(assessment autoapproval.MergeAssessment) bool {
	refusing := 0
	for _, u := range assessment.Unmet {
		if u.Waived || u.Criterion == autoapproval.CriterionDismissedFindings {
			continue
		}
		refusing++
		if u.Criterion != autoapproval.CriterionRequiredChecksRead {
			return false
		}
	}
	return refusing == 1
}

// recordContestedIfApplicable performs reviewverdict.RecordOverridden's
// own idempotent, best-effort §21.2 stage 2 "contested" write -- IF AND
// ONLY IF the engine alone would have let this pull request merge, its
// needs-human label set aside and no acceptance counted
// (MergeAssessment.EngineClearIgnoringLabel), AND a human-disagreement
// signal (hasNeedsHuman or hasChangesRequested) is present. "Contested":
// the engine would have approved this PR on every criterion it checks,
// but a human signal means it was NOT auto-approved. Recorded the first
// time this is observed for this (repo, PR, head_sha), never re-recorded
// (RecordOverridden's own ON CONFLICT DO NOTHING write).
//
// T1 (round 4, adversarial review): this is the ONLY function in this
// file entitled to call reviewverdict.RecordOverridden, and it has
// EXACTLY ONE caller, buildPROpenItem. An acceptance never counts here
// -- EngineClearIgnoringLabel reads a waived entry as unmet -- so a PR
// carrying both the review:needs-human label and an accepted high-risk
// verdict never records 'overridden' (migrations/000070's own
// definition: the engine "would otherwise have judged auto-approved" a
// PR it never would have). Before that fix a display-only read with the
// acceptance applied wrote that row, permanently for its head sha.
func recordContestedIfApplicable(ctx context.Context, deps Deps, repoFullName string, prNumber int, hasNeedsHuman, hasChangesRequested bool, row rowAssessment) {
	if row.HeadSHA != "" && row.Assessment.EngineClearIgnoringLabel() && (hasNeedsHuman || hasChangesRequested) {
		appreviewverdict.RecordOverridden(ctx, deps.ReviewVerdict, repoFullName, int32(prNumber), row.HeadSHA)
	}
}

// resolvePRProvenance determines WHY pr is assigned to actorGitHubID --
// §16.1's own "a first-class field" assignment provenance.
func resolvePRProvenance(ctx context.Context, deps Deps, pr ports.OpenPR, repoFullName, actorGitHubID, token string, now time.Time, budget *codeOwnersBudget) decisioninbox.Provenance {
	in := decisioninbox.ProvenanceInput{RepoFullName: repoFullName}

	for _, a := range pr.Assignees {
		if a.ExternalID == actorGitHubID {
			in.DirectlyAssigned = true
			break
		}
	}
	for _, r := range pr.RequestedReviewers {
		if r.ExternalID == actorGitHubID {
			in.RequestedReviewer = true
			break
		}
	}

	// budget.take gates this call at zero I/O once the per-build
	// CODEOWNERS-resolution cap is exhausted --
	// see codeOwnersBudget's own doc comment. Skipping it here only ever
	// degrades a display nicety (this ONE PR's provenance falls back to
	// the "un-pinned requested reviewer" default below, or plain
	// ProvenanceRequestedReviewer/ProvenanceDirect if either of those
	// already matched) -- CODEOWNERS resolution is never how a PR is
	// DISCOVERED (searchOpenPRs' own doc comment), so skipping it can
	// never hide a row or grant unintended access.
	//
	// Ref is pr.BaseRef, deliberately never pr.HeadSHA (related hardening): the PR's HEAD is attacker-
	// chosen (whoever opened/pushed the PR controls it), so resolving
	// CODEOWNERS there would let a PR's own author dictate which
	// CODEOWNERS file this call reads for classifying THEIR OWN PR --
	// GitHub's own real CODEOWNERS enforcement is evaluated against the
	// repo's base branch, never a PR's head, and this now matches that.
	if budget.take(ctx) {
		if owners, _, err := deps.SCMCache.ResolveCodeOwners(ctx, ports.ResolveCodeOwnersSpec{
			Owner: pr.Owner, Repo: pr.Repo, Ref: pr.BaseRef, Paths: pr.ChangedFiles, Token: token,
		}, now); err == nil {
			for _, o := range owners {
				if o.ExternalID == actorGitHubID {
					in.CodeOwnerMatch = true
					in.CodeOwnerPattern = o.Pattern
					break
				}
			}
		}
	}

	if !in.DirectlyAssigned && !in.RequestedReviewer && !in.CodeOwnerMatch {
		// This PR was only discoverable at all via the review-requested:
		// search qualifier matching through TEAM membership GitHub itself
		// resolved server-side (listopenprs.go's own top doc comment: "If
		// the requested person is on a team that is requested for review,
		// then review requests for that team will also appear in the
		// search results") -- this codebase has no further API surface
		// wired to re-derive WHICH team without a second, separate
		// team-membership listing call this Step's own scope does not add.
		// Reported as an un-pinned "requested reviewer" rather than
		// silently falling through to ResolveProvenance's own not-ok
		// zero value, which would incorrectly suggest this row should
		// never have appeared in the inbox at all.
		in.RequestedReviewer = true
	}

	provenance, _ := decisioninbox.ResolveProvenance(in)
	return provenance
}

// classifyPRLabels scans pr's own current labels for the three signals
// this Step's own interim eligibility/handoff classification needs.
//
// riskLabel picks the MOST RESTRICTIVE of the review:*-risk labels
// present -- any high-risk label wins over medium, which wins over low.
// GitHub's own labels array carries NO ordering
// guarantee a caller may rely on (verified directly: this codebase's own
// verdictnotifier.go issues AddLabels then a SEPARATE per-label
// RemoveLabel call, two independent GitHub calls -- a failed Remove
// durably leaves BOTH an old and a new risk label on the same PR at
// once, a genuinely reachable state, not a hypothetical), so picking
// "whichever label happens to appear last in the slice" would authorize
// a merge decision on an unspecified, externally-controlled ordering.
// This mirrors reviewpost.RiskLabel/review.baselineFromRisk's own
// already-established "unrecognized/ambiguous fails conservative toward
// the more alarming tier" convention, applied here to "more than one
// tier present at once" instead of "no tier recognized at all".
func classifyPRLabels(labels []string) (hasNeedsHuman bool, riskLabel string, isHandoff bool) {
	for _, l := range labels {
		switch l {
		case reviewpost.LabelNeedsHuman:
			hasNeedsHuman = true
		case reviewpost.LabelHighRisk:
			riskLabel = reviewpost.LabelHighRisk
		case reviewpost.LabelMediumRisk:
			if riskLabel != reviewpost.LabelHighRisk {
				riskLabel = reviewpost.LabelMediumRisk
			}
		case reviewpost.LabelLowRisk:
			if riskLabel == "" {
				riskLabel = reviewpost.LabelLowRisk
			}
		case handoff.Label:
			isHandoff = true
		}
	}
	return hasNeedsHuman, riskLabel, isHandoff
}

// maxCodeOwnerResolutionsPerBuild bounds the TOTAL number of
// ResolveCodeOwners calls ONE Build invocation will make across every
// candidate PR -- the per-inbox-build half of B3's own two-layer cap
// (the adapter's own maxCodeOwnerRefsPerCall, githubapi/
// resolvecodeowners.go, bounds a SINGLE PR's own CODEOWNERS fan-out;
// this bounds the SUM across up to maxOpenPRsForUser PRs in one page
// load) -- a victim whose review is requested on
// many PRs, each carrying a moderately large CODEOWNERS file, still
// cannot drive an unbounded number of outbound calls on the victim's own
// token in one inbox load.
const maxCodeOwnerResolutionsPerBuild = 200

// codeOwnersBudget bounds how many MORE ResolveCodeOwners calls the
// CURRENT Build invocation is still willing to make. A fresh budget is
// created once per Build call (buildPRItems) and threaded down through
// buildPROpenItem/resolvePRProvenance -- it must NEVER be shared across
// actors/requests the way deps.SCMCache itself is (SCMCache is
// constructed once, process-wide, at wiring time): a budget living
// there would leak across unrelated users' own inbox loads instead of
// bounding each one independently, exactly the per-victim isolation
// this cap exists to provide.
type codeOwnersBudget struct {
	remaining       int
	truncatedLogged bool
}

// newCodeOwnersBudget builds a fresh, per-Build-call budget.
func newCodeOwnersBudget(limit int) *codeOwnersBudget {
	return &codeOwnersBudget{remaining: limit}
}

// take reports whether the caller may still make one more
// ResolveCodeOwners call this Build invocation -- false once the
// per-build cap is exhausted, in which case the FIRST such call logs a
// warning (never silently); every later call this same Build invocation
// makes after that stays silent, so one truncated inbox load produces
// exactly one log line, not one per remaining PR.
func (b *codeOwnersBudget) take(ctx context.Context) bool {
	if b.remaining <= 0 {
		if !b.truncatedLogged {
			platform.Logger(ctx).Warn("decisioninbox: codeowners resolution budget exhausted for this inbox build -- remaining prs' codeowners provenance will be skipped", "max_per_build", maxCodeOwnerResolutionsPerBuild)
			b.truncatedLogged = true
		}
		return false
	}
	b.remaining--
	return true
}

// countOpenFindings counts repoFullName/prNumber's own review_findings
// rows that still represent an unresolved defect on the real head,
// through appreviewverdict.CountOpenFindings: the one tally
// (reviewpost.TallyOpenFindings, where reviewpost.FindingStatus.BlocksMerge
// decides) a verdict's class also read when it was posted (§26.1), so
// the class and this criterion cannot disagree about what is open. A
// rebutted or fix-pending/open/merged/applied finding does not count (each
// has an explicit resolution); a fix_recorded one DOES, because recording
// a fix in shadow changed nothing on the head.
//
// A fetch failure is propagated to the caller --
// it must NEVER degrade to zero. This function's own doc comment used to
// justify a degraded zero here by claiming "this Step's own eligibility
// check already requires the risk label to be exactly LabelLowRisk
// before this count matters at all" -- that reasoning was backwards:
// ComputeAutoApprovalEligible's OpenBlockingFindings > 0 check and its
// RiskLabel == LabelLowRisk check are two INDEPENDENT AND-conditions,
// not one gated behind the other -- a low-risk PR WITH a genuinely open,
// unresolved finding is EXACTLY the population this count exists to
// keep out of ready_to_merge, so a degraded zero on a store error would
// silently flip that PR from ineligible to eligible, the opposite of
// this codebase's own fail-conservative discipline (platformAuthorship,
// this same file, already fails closed on ITS OWN store error -- this
// now matches it). Each of this function's own two callers fails closed
// in the way appropriate to its own context: aggregate.go's
// buildPROpenItem degrades the affected row to non-ready_to_merge rather
// than failing the whole read model; revalidate.go's RevalidateForMerge
// propagates the error outright, refusing the merge.
//
// The result's Blocking is the merge gate's count, every caller's
// eligibility input; UnverifiedAdditions is the display split of it
// (openFindingCounts).
func countOpenFindings(ctx context.Context, deps Deps, repoFullName string, prNumber int) (openFindingCounts, error) {
	// appreviewverdict.CountOpenFindings' own read and tally, keeping the
	// rows' rebuttal times for the dismissed findings an acceptance may
	// waive (openFindingCounts.fact).
	stored, err := appreviewverdict.ReadStoredFindings(ctx, deps.ReviewFindings, repoFullName, int32(prNumber))
	if err != nil {
		return openFindingCounts{}, err
	}
	counts := openFindingCountsFrom(reviewpost.TallyOpenFindings(stored))
	if len(counts.Dismissed) > 0 {
		counts.DismissedAt = make(map[string]time.Time, len(counts.Dismissed))
		for _, s := range stored {
			if !s.RebuttedAt.IsZero() {
				counts.DismissedAt[s.IdentityHash] = s.RebuttedAt
			}
		}
	}
	return counts, nil
}

// openFindingCounts is countOpenFindings' result.
type openFindingCounts struct {
	// Blocking counts every finding whose status still blocks merge
	// (reviewpost.FindingStatus.BlocksMerge) -- the merge gate's own
	// count, unchanged by §26.6's amendment: an unverified counter-review
	// addition blocks merge exactly like any other open finding (§26.5).
	Blocking int
	// UnverifiedAdditions counts the part of Blocking that is
	// counter-review additions the server could not count as checked
	// (reviewpost.Finding.UnverifiedAddition) -- the inbox shows them
	// apart from its findings count, as the posted comment, the readout
	// and the Code review view do. Display only: no eligibility input
	// reads it.
	UnverifiedAdditions int
	// CouldNotRead counts the open findings resting on what the reviewer
	// could not read (§26.1, reviewpost.StandingCouldNotRead): not in
	// Blocking, since the author cannot settle them; each holds the pull
	// request for a person through the verdict's could_not_read blocker.
	// Display only: no eligibility input reads it.
	CouldNotRead int
	// Dismissed lists, by identity hash in the store's order, the
	// dismissed findings (§26.1, reviewpost.StandingDismissed): in no
	// count above, and the dismissed_findings criterion's input, which a
	// person's click lifts by naming each one (fact).
	Dismissed []string
	// DismissedAt is when each dismissed finding was rebutted, by identity
	// hash: an acceptance waives only the rebuttals recorded at or before
	// it. A hash missing reads as rebutted after any acceptance.
	DismissedAt map[string]time.Time
}

// fact is the counts as AssessMerge reads them (autoapproval.FindingsFact),
// the one conversion the decision inbox, a person's Merge click and the
// auto-merge worker share: the author's blocking count for open_findings,
// the could-not-read count for could_not_read_findings (§26.1), which
// holds the pull request live, whatever class the latest verdict was
// given, and the dismissed findings named does not name for
// dismissed_findings, with those rebutted after acceptedAt, the applicable
// acceptance's time (zero when none applies), which it cannot waive.
// named is the click's list; the inbox and the worker name none. known is
// false when the count could not be read; it fails closed.
func (c openFindingCounts) fact(known bool, named []string, acceptedAt time.Time) autoapproval.FindingsFact {
	f := autoapproval.FindingsFact{Known: known, Blocking: c.Blocking, CouldNotRead: c.CouldNotRead, DismissedUnnamed: autoapproval.UnnamedDismissed(c.Dismissed, named)}
	if !acceptedAt.IsZero() {
		f.DismissedAfterAcceptance = autoapproval.UnnamedDismissedAfter(c.Dismissed, named, c.DismissedAt, acceptedAt)
	}
	return f
}

// Displayed is the findings count the inbox shows: Blocking without the
// unverified additions, which it shows apart (Item.UnverifiedAdditions).
func (c openFindingCounts) Displayed() int {
	return c.Blocking - c.UnverifiedAdditions
}

// openFindingCountsFrom is the inbox's reading of the shared tally: every
// finding it counts blocks merge, whatever its severity, and the unverified
// additions among them are the display split.
func openFindingCountsFrom(t reviewpost.OpenFindingTally) openFindingCounts {
	cnr := t.Open.CouldNotRead
	return openFindingCounts{Blocking: t.Blocking(), UnverifiedAdditions: t.UnverifiedAdditions, CouldNotRead: cnr.High + cnr.Medium + cnr.Low, Dismissed: t.Dismissed}
}

// platformAuthorship answers whether SOME Narvi session pushed and
// opened the PR at htmlURL (§16.1's own "authored by a platform session"
// ready_to_merge criterion) -- see ArtifactStore.GetPRArtifactByURL's own
// doc comment. A missing artifact is a no; a store error is not read,
// never a no (both refuse; only the second is retried).
func platformAuthorship(ctx context.Context, deps Deps, htmlURL string) autoapproval.Fact {
	_, err := deps.Artifacts.GetPRArtifactByURL(ctx, htmlURL)
	switch {
	case err == nil:
		return autoapproval.FactYes
	case errors.Is(err, pgx.ErrNoRows):
		return autoapproval.FactNo
	default:
		platform.Logger(ctx).Error("decisioninbox: read the pull request's authoring artifact failed -- platform authorship listed as not read", "error", err, "html_url", htmlURL)
		return autoapproval.FactUnread
	}
}

// releaseCutForMerge is resolveReleaseCut's answer for the merge path:
// whether a release manifest check exists for this pull request (§15),
// which makes it a release cut, never merged by the Merge click or the
// auto-merge worker (owner decision, 2026-12-16). Unlike the read
// model's display read, a store error is returned, refusing the merge
// with a 500 like every other store error there.
func releaseCutForMerge(ctx context.Context, deps Deps, repoFullName string, prNumber int) (bool, error) {
	if deps.ReleaseManifestChecks == nil {
		return false, nil
	}
	_, err := deps.ReleaseManifestChecks.GetLatest(ctx, repoFullName, int32(prNumber))
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	default:
		return false, err
	}
}

// resolveReviewSessionID answers "a PR-shaped row carries no session id":
// given repoFullName/prNumber, does a Narvi review session already exist
// for THIS EXACT PR, and if so what is its id?
//
// Deliberately github_pr_sessions (deps.GitHubPRSessions), NEVER
// artifacts.GetPRArtifactByURL's own authoring session (platformAuthorship
// above): those answer two DIFFERENT questions that happen to often be
// about the same PR. platformAuthorship's own artifact row records which
// session PUSHED and OPENED a PR (recordPRArtifact, pushpr.go) -- that
// session was never itself created via a GitHub @mention (it is the
// ordinary create-session flow), so it carries no github_pr_sessions row
// and GetReviewReadout/GetReleaseManifestReadout (both keyed on exactly
// that row existing, "400 if it exists but was never created via a
// GitHub PR mention") would 400 on it. github_pr_sessions' own forward
// (repoFullName, prNumber) claim, by contrast, is EXACTLY the session
// those two read endpoints require -- the one a human's own "@narvi
// review" mention (or the release-manifest trigger, which fires on that
// SAME winning mention, releasemanifest.go) created for this PR. Using
// the wrong one here would silently offer an "Open review" action that
// 400s at click time -- worse than the external-GitHub-link gap this
// resolution replaces (this Step's own "an action offered must be one
// the backend can actually perform" rule).
//
// repoFullName/prNumber both come from the SAME already-fetched OpenPR
// this function's one caller (buildPROpenItem) is currently classifying
// -- this can never return a session id belonging to a DIFFERENT PR,
// since github_pr_sessions' own primary key is exactly (repo_full_name,
// pr_number).
//
// deps.GitHubPRSessions == nil (a caller that never wires this optional
// dependency) and pgx.ErrNoRows (Narvi has never been mentioned on this
// PR) both resolve to "" identically -- neither is an error, and a
// caller degrades gracefully to no "Open review" affordance either way.
// Any OTHER store error is logged and also resolves to "" -- best-effort,
// a lookup failure simply means the enhanced affordance is unavailable;
// this is a
// display nicety, never something worth failing the whole inbox read
// over.
func resolveReviewSessionID(ctx context.Context, deps Deps, repoFullName string, prNumber int) string {
	if deps.GitHubPRSessions == nil {
		return ""
	}
	row, err := deps.GitHubPRSessions.GetByRepoAndPRNumber(ctx, repoFullName, int32(prNumber))
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			platform.Logger(ctx).Error("decisioninbox: resolve review session id failed", "error", err, "repo", repoFullName, "pr_number", prNumber)
		}
		return ""
	}
	if !row.SessionID.Valid {
		// Cannot actually happen against a real Postgres instance --
		// ReadRepoEntitlement's own generated doc comment: "a row only
		// ever COMMITS with a non-NULL session_id" (coalesce.go's single-
		// transaction EnsureRow+LockForUpdate+SetSessionID sequencing
		// rolls back a denied/failed claim wholesale). Handled anyway,
		// never a raw pgtype.UUID{}.String() call on an invalid value.
		return ""
	}
	return row.SessionID.String()
}

// resolveReleaseCut answers "release-cut rows never appear": does
// repoFullName/prNumber already have a persisted §15.2
// manifest check (internal/app/releasereview.Run, written by
// persistReleaseManifestCheck)? If so, this PR is a release cut --
// §16.1: "needs_review... includes release cuts with manifest flags
// (§15)" -- and manifestFindingsCount/aggregateReviewTriggered are its
// own already-computed, honestly-scoped facts.
//
// A PR intent.DetectRelease would classify as a release PR but that has
// never been mentioned (or was mentioned but whose background worker
// hasn't finished yet, releasereview.Worker) has no persisted row and is
// deliberately NOT tagged here -- this function never re-runs detection
// itself (it has neither the fresh head/base branch fetch nor the
// deployment's own configured branch-pattern/label that detection needs,
// and re-deriving them here would be a second, drifting copy of logic
// that already runs exactly once, at review-session-creation time). A
// release cut that has not yet been discovered/checked simply renders as
// an ordinary needs_review PR row for the short window until the
// background worker catches up -- an honest "not yet available" gap,
// never a fabricated one, matching GetReleaseManifestReadout's own
// identical "computed=false... never a 404" posture for the SAME
// underlying data.
//
// manifestFindingsCount is §15.2's own MECHANICAL findings only (admin
// overrides, red-at-merge, unreviewed reverts) -- NEVER the aggregate
// diff review's own composition findings (§15.3/§15.4), which nothing in
// this codebase computes yet (GetReleaseManifestReadout's own top doc
// comment: "this handler therefore never fabricates 'composition
// findings'"). aggregateReviewTriggered is §15.3's own real, already-
// computed TRIGGER decision -- distinct from, and never a stand-in for,
// a composition finding count.
//
// manifestCoveragePartial carries the persisted coverage_partial flag
// through unchanged. §15.2's finding computation runs over whatever
// ListMergedBetween returned, and that port call is allowed to truncate
// (its own second return value); when it did, len(findings) is a lower
// bound over an incomplete set. Both other consumers of this same row
// already refuse to hide that -- reviewpost.RenderManifestComment says so
// in the posted comment, GetReleaseManifestReadout exposes it as
// `coveragePartial` -- so the inbox row carries it too rather than being
// the one place a truncated scan reads as a clean audit.
//
// compositionReviewed/compositionDecision (confirmed-major fix) carry
// §15.3's own composition-review completion/decision state through --
// the SAME composition_reviewed_at/composition_decision columns
// GetReleaseManifestReadout already renders as compositionReviewedAt/
// compositionDecision -- so this row's own chip (decisionInboxFormat.ts's
// releaseChipData) can stop rendering "aggregate review needed" forever
// once the pass has actually run and been decided. compositionDecision
// defaults to "" (never review.CompositionDecisionPending's own "pending"
// string) when compositionReviewed is false -- meaningless in that state,
// mirroring manifestFindingsCount's own identical "meaningless unless
// isReleaseCut" gate, and doc.go's own "an unset field is never confused
// with a real value" discipline.
func resolveReleaseCut(ctx context.Context, deps Deps, repoFullName string, prNumber int) (isReleaseCut bool, manifestFindingsCount int, aggregateReviewTriggered bool, manifestCoveragePartial bool, compositionReviewed bool, compositionDecision string) {
	if deps.ReleaseManifestChecks == nil {
		return false, 0, false, false, false, ""
	}
	check, err := deps.ReleaseManifestChecks.GetLatest(ctx, repoFullName, int32(prNumber))
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			platform.Logger(ctx).Error("decisioninbox: resolve release cut failed", "error", err, "repo", repoFullName, "pr_number", prNumber)
		}
		return false, 0, false, false, false, ""
	}
	compositionReviewed = check.CompositionReviewedAt.Valid
	compositionDecision = check.CompositionDecision

	var findings []json.RawMessage
	if err := json.Unmarshal(check.Findings, &findings); err != nil {
		// findings is NOT NULL DEFAULT '[]'::jsonb (migrations/
		// 000097_release_manifest_checks.up.sql) -- a genuinely malformed
		// value here means the persisted row itself is corrupt, not that
		// this PR isn't a release cut. Render the row anyway (this PR
		// unambiguously IS a release cut -- the check row exists), just
		// with an honest zero findings count rather than propagating a
		// decode error into the whole inbox read.
		platform.Logger(ctx).Error("decisioninbox: unmarshal release manifest findings failed, rendering as zero", "error", err, "repo", repoFullName, "pr_number", prNumber)
		// ...and partial, unconditionally: a count that could not be
		// decoded is not a count of zero. Reusing coverage_partial's own
		// field for this says exactly the one thing both cases have in
		// common and the one thing the reader needs -- "the number beside
		// this row is not a complete audit" -- rather than inventing a
		// second sentinel for a corrupt row nobody can act on
		// differently.
		return true, 0, check.AggregateReviewTriggered, true, compositionReviewed, compositionDecision
	}
	return true, len(findings), check.AggregateReviewTriggered, check.CoveragePartial, compositionReviewed, compositionDecision
}

// buildPlanItems returns every plan-mode plan actorUserID/actorRole is
// entitled to approve (authz.ActionApprovePlan, the SAME verdict
// httpapi.canActOnPlan already renders for the real approve/reject
// endpoints).
//
// Each row carries its plan's cut report (Item.PlanCut, technical plan
// §6.1), read from the plan's own turn window by the read the approval
// makes (sessionactor.ReadPlanFinal: one turns read and one range of the
// session's index per awaiting plan, never the tail of its whole log), so
// the inbox never offers Approve for a plan the approval would refuse. A
// read that fails is logged and reports no cut: the row still renders, and
// the server still refuses a cut plan.
func buildPlanItems(ctx context.Context, deps Deps, actorUserID pgtype.UUID, actorRole authz.Role, now time.Time, logger *slog.Logger) ([]Item, error) {
	rows, err := deps.Plans.ListAwaitingApproval(ctx)
	if err != nil {
		return nil, err
	}

	items := make([]Item, 0, len(rows))
	for _, row := range rows {
		ownedOrJoined := row.SessionCreatedBy.Valid && row.SessionCreatedBy == actorUserID
		if !ownedOrJoined {
			if exists, err := deps.Participants.Exists(ctx, row.SessionID, actorUserID); err == nil && exists {
				ownedOrJoined = true
			}
		}

		actor := authz.Actor{UserID: actorUserID.String(), Role: actorRole}
		if err := authz.Authorize(actor, authz.ActionApprovePlan, authz.Resource{OwnedOrJoined: ownedOrJoined}); err != nil {
			continue
		}

		title := "plan-mode plan"
		if row.SessionTitle != nil && *row.SessionTitle != "" {
			title = *row.SessionTitle
		}

		item := Item{
			Kind:             decisioninbox.KindAwaitingApproval,
			Title:            title,
			PlanID:           row.ID.String(),
			SessionID:        row.SessionID.String(),
			PlanSessionTitle: title,
			PlanCut:          readPlanCut(ctx, deps, row.SessionID, row.TurnID, row.ID, logger),
		}
		if row.CreatedAt.Valid {
			item.EnteredQueueAt = row.CreatedAt.Time
		}
		item.AgeSeconds = int64(decisioninbox.Age(item.EnteredQueueAt, now).Seconds())
		item.Stale = decisioninbox.IsStale(item.EnteredQueueAt, now, deps.Timeouts.DecisionInboxStaleAfter)

		items = append(items, item)
	}

	return items, nil
}

// buildHeldAutomationItems returns the needs_attention rows of the
// automations whose launches are held because their model is not active
// (technical plan §45.3; app/automation's modelhold.go): one per open
// automation_model_holds row, which is the spell, so the row shows once
// for as long as the spell lasts and a later spell is a new row. An
// administrator sees every held automation; anyone else sees the ones
// they created, the automation's owner told why its schedule stopped.
// Best-effort like buildAttentionItems: a failed read is logged and adds
// no rows. Its age runs from the spell's opening.
func buildHeldAutomationItems(ctx context.Context, deps Deps, actorUserID pgtype.UUID, actorRole authz.Role, now time.Time, logger *slog.Logger) []Item {
	if deps.Automations == nil {
		return nil
	}
	createdBy := actorUserID
	if actorRole == authz.RoleAdmin {
		createdBy = pgtype.UUID{}
	} else if !createdBy.Valid {
		return nil
	}
	holds, err := deps.Automations.ListOpenModelHoldsForInbox(ctx, createdBy, maxAttentionRowsPerSource)
	if err != nil {
		logger.Error("decisioninbox: list held automations failed", "error", err)
		return nil
	}
	items := make([]Item, 0, len(holds))
	for _, h := range holds {
		item := Item{
			Kind:         decisioninbox.KindNeedsAttention,
			Title:        h.AutomationName,
			AutomationID: h.AutomationID.String(),
			HeldModelID:  h.ModelID,
			HeldReason:   h.Reason,
		}
		if h.OpenedAt.Valid {
			item.EnteredQueueAt = h.OpenedAt.Time
		}
		item.AgeSeconds = int64(decisioninbox.Age(item.EnteredQueueAt, now).Seconds())
		item.Stale = decisioninbox.IsStale(item.EnteredQueueAt, now, deps.Timeouts.DecisionInboxStaleAfter)
		items = append(items, item)
	}
	return items
}

// readPlanCut reads the cut report of the plan planID, produced by turnID
// in sessionID (sessionactor.ReadPlanFinal). nil -- no cut reported --
// when the plan's text is whole, when deps carries no Turns or Events
// store, and when the read fails (logged).
func readPlanCut(ctx context.Context, deps Deps, sessionID, turnID, planID pgtype.UUID, logger *slog.Logger) *framecut.Cut {
	if deps.Turns == nil || deps.Events == nil {
		return nil
	}
	final, _, err := sessionactor.ReadPlanFinal(ctx, deps.Turns, deps.Events, sessionID, turnID)
	if err != nil {
		logger.Warn("decisioninbox: read plan final text for its cut report failed; reporting no cut", "plan_id", planID.String(), "session_id", sessionID.String(), "error", err)
		return nil
	}
	return final.Cut
}

// buildAttentionItems returns every needs_attention row -- ADMIN ONLY;
// Build's own caller never invokes this for a non-admin actor. Each of
// the three sub-scans is independently best-effort: one failing is logged
// and simply contributes no rows, never failing the other two.
func buildAttentionItems(ctx context.Context, deps Deps, now time.Time, logger *slog.Logger) []Item {
	var items []Item

	sessions, err := deps.Sessions.ListFailed(ctx, maxAttentionRowsPerSource)
	if err != nil {
		logger.Error("decisioninbox: list failed sessions failed", "error", err)
	}
	for _, s := range sessions {
		title := "session"
		if s.Title != nil && *s.Title != "" {
			title = *s.Title
		}
		failureReason := ""
		if s.FailureReason != nil {
			failureReason = string(*s.FailureReason)
		}
		item := Item{
			Kind:          decisioninbox.KindNeedsAttention,
			Title:         title,
			SessionID:     s.ID.String(),
			FailureReason: failureReason,
		}
		if s.UpdatedAt.Valid {
			item.EnteredQueueAt = s.UpdatedAt.Time
		}
		item.AgeSeconds = int64(decisioninbox.Age(item.EnteredQueueAt, now).Seconds())
		item.Stale = decisioninbox.IsStale(item.EnteredQueueAt, now, deps.Timeouts.DecisionInboxStaleAfter)
		items = append(items, item)
	}

	pausedStatus := sqlcgen.AutomationStatusPaused
	automations, err := deps.Automations.List(ctx, pgtype.UUID{}, &pausedStatus)
	if err != nil {
		logger.Error("decisioninbox: list paused automations failed", "error", err)
	}
	for _, a := range automations {
		// A manually-paused automation (httpapi.PauseAutomation) writes
		// the IDENTICAL status='paused' transition an auto-pause does --
		// this table carries no separate pause-REASON column (migrations/
		// 000051_automations.up.sql). ConsecutiveFailures reaching
		// automation.AutoPauseThreshold is the one durable, positive
		// signal that distinguishes "the strike mechanism paused this"
		// from "an admin chose to pause it" -- a manual pause well before
		// any strikes accumulated leaves ConsecutiveFailures below the
		// threshold, correctly excluded here.
		if a.ConsecutiveFailures < int32(automation.AutoPauseThreshold) {
			continue
		}
		summary := ""
		if a.ArtifactSummary != nil {
			summary = *a.ArtifactSummary
		}
		item := Item{
			Kind:            decisioninbox.KindNeedsAttention,
			Title:           a.Name,
			AutomationID:    a.ID.String(),
			ArtifactSummary: summary,
		}
		if a.UpdatedAt.Valid {
			item.EnteredQueueAt = a.UpdatedAt.Time
		}
		item.AgeSeconds = int64(decisioninbox.Age(item.EnteredQueueAt, now).Seconds())
		item.Stale = decisioninbox.IsStale(item.EnteredQueueAt, now, deps.Timeouts.DecisionInboxStaleAfter)
		items = append(items, item)
	}

	entries, err := deps.Outbox.ListDeadLetter(ctx, maxAttentionRowsPerSource)
	if err != nil {
		logger.Error("decisioninbox: list dead-letter outbox entries failed", "error", err)
	}
	for _, e := range entries {
		lastErr := ""
		if e.LastError != nil {
			lastErr = *e.LastError
		}
		item := Item{
			Kind:       decisioninbox.KindNeedsAttention,
			Title:      fmt.Sprintf("outbox delivery: %s", e.Kind),
			OutboxID:   e.ID.String(),
			OutboxKind: e.Kind,
			LastError:  lastErr,
		}
		if e.CreatedAt.Valid {
			item.EnteredQueueAt = e.CreatedAt.Time
		}
		item.AgeSeconds = int64(decisioninbox.Age(item.EnteredQueueAt, now).Seconds())
		item.Stale = decisioninbox.IsStale(item.EnteredQueueAt, now, deps.Timeouts.DecisionInboxStaleAfter)
		items = append(items, item)
	}

	return items
}
