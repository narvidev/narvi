// Package automerge implements §21.2 stage 2's own auto-merge worker --
// the ONLY thing an armed repo_settings.auto_merge_enabled toggle
// actually changes (§21.2: "Auto-approval alone does not merge
// anything"). Runs as a background pump, mirroring internal/app/
// automation.Engine's own identical periodic-tick shape, discovering
// candidate PRs from review_verdicts' own bounded history (a cheap,
// local Postgres read -- never a GitHub call for DISCOVERY) and then
// re-confirming each one LIVE via internal/app/decisioninbox.
// RevalidateForAutoMerge -- the SAME server-side re-validation-at-click
// contract the human-clicked Merge endpoint already uses (§21.2: "a
// deliberate reuse, not a parallel merge path"), just machine-initiated
// with the deployment's own bot token instead of any human's.
package automerge

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/auditlog"
	"github.com/narvidev/narvi/internal/app/autonomy"
	"github.com/narvidev/narvi/internal/app/decisioninbox"
	"github.com/narvidev/narvi/internal/app/platformswitch"
	"github.com/narvidev/narvi/internal/app/ports"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	domainautomerge "github.com/narvidev/narvi/internal/domain/automerge"
	domainautonomy "github.com/narvidev/narvi/internal/domain/autonomy"
	domainplatformswitch "github.com/narvidev/narvi/internal/domain/platformswitch"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/platform"
)

// meterName is this package's own OTel meter name -- mirrors app/
// imagebuild's/app/outboxworker's own "narvi/<package>" convention
// exactly.
const meterName = "narvi/automerge"

// maxCandidatesPerRepoPerTick bounds how many auto-approved candidate PRs
// ONE repo contributes to ONE tick -- §21.1's own "bounded from day one"
// discipline, applied here to a per-repo, per-tick cap so one repo with
// an unusually large recent-verdict history can never starve every other
// armed repo's own tick out of the SAME pass.
const maxCandidatesPerRepoPerTick = 20

// Deps bundles every dependency Worker needs -- constructed once at
// process wiring time (cmd/control-plane/main.go), mirroring every other
// app-layer Deps struct in this codebase.
type Deps struct {
	DecisionInbox decisioninbox.Deps
	SourceControl ports.SourceControl
	AuditLog      *postgres.AuditLogStore

	// Outbound is §12.5's GitHub outbound axis: the worker reads pull
	// requests and merges as the bot, so New refuses a nil one -- a
	// deployment with GitHub outbound off has no auto-merge worker at all
	// (controlplane/githuboutbound.go), rather than one that loops on 401s
	// until its auth guard dead-letters it.
	Outbound *platform.GitHubOutboundConfig
	Timeouts platform.Timeouts

	// Autonomy is the autonomy freeze (technical plan §40.2): every
	// candidate reads it before anything is spent on it, and again right
	// before its merge. Required: New refuses a nil one, so no worker can
	// merge without consulting the freeze.
	Autonomy *autonomy.Gate

	// Switches reads GitHub outbound's runtime off (§40.2's amendment):
	// each tick reads it first, and while it is off the tick does nothing
	// -- the environment's off, which builds no worker at all -- so every
	// candidate is still one on the first tick after the clear.
	// Required, like Autonomy.
	Switches platformswitch.SwitchOn
}

// Worker runs the auto-merge pump.
type Worker struct {
	deps      Deps
	authGuard *authGuard

	// authDeadLetterCount counts every NEW transition into a dead-lettered
	// scope (worker-wide or per-repository) -- constructed exactly once,
	// here, at construction time, mirroring internal/app/outboxworker.
	// Builder's own outbox_dead_letter_total precedent and internal/app/
	// imagebuild.Builder's own image_build_permanently_failed precedent
	// (both cited by authguard.go's own recordFailure doc comment) --
	// audit fix: this Step originally shipped the audit_log row and Error
	// log recordAuthOutcome (below) already fires on a transition, but
	// registered NO metric instrument alongside them, so unlike both of
	// those precedents, no dashboard/alert could ever fire on this
	// condition at all.
	authDeadLetterCount metric.Int64Counter
}

// New builds a Worker. authGuard (authguard.go, docs/TECHNICAL_PLAN.md
// §17's own automerge dead-letter fix) is constructed here, once per
// Worker, from deps.Timeouts.AutoMergeAuthBackoffBase/
// AutoMergeAuthBackoffMax -- mirroring every other backoff-config-holding
// construction in this codebase (e.g. internal/app/outboxworker.Builder,
// which reads OutboxBackoffBase/OutboxBackoffMax the same way). Returns
// an error only if constructing authDeadLetterCount fails -- mirroring
// outboxworker.NewBuilder/imagebuild.NewBuilder's own identical
// "a metric instrument that failed to construct is a construction-time
// error, not a per-call one" precedent.
func New(deps Deps) (*Worker, error) {
	if err := platform.RequireGitHubOutbound(deps.Outbound, "automerge: new worker"); err != nil {
		return nil, err
	}
	if deps.Autonomy == nil {
		return nil, errors.New("automerge: new worker: no autonomy gate -- every merge consults the freeze (§40.2)")
	}
	if deps.Switches == nil {
		return nil, errors.New("automerge: new worker: no platform switch reader -- every tick reads GitHub outbound's runtime off (§40.2)")
	}
	meter := otel.Meter(meterName)
	authDeadLetterCount, err := meter.Int64Counter(
		"automerge_auth_dead_lettered_total",
		metric.WithDescription("Number of times internal/app/automerge.Worker's own authGuard dead-lettered a scope (worker-wide bot credential, or one repository) after exhausting domain/automerge.MaxAuthFailures consecutive authentication/permission-classified failures (docs/TECHNICAL_PLAN.md §17)."),
		metric.WithUnit("{scope}"),
	)
	if err != nil {
		return nil, fmt.Errorf("automerge: construct automerge_auth_dead_lettered_total counter: %w", err)
	}

	return &Worker{
		deps: deps,
		authGuard: newAuthGuard(domainautomerge.BackoffConfig{
			BaseDelay: deps.Timeouts.AutoMergeAuthBackoffBase,
			MaxDelay:  deps.Timeouts.AutoMergeAuthBackoffMax,
		}),
		authDeadLetterCount: authDeadLetterCount,
	}, nil
}

// Run ticks every deps.Timeouts.AutoMergePumpInterval until ctx is
// cancelled -- mirrors internal/app/automation.Engine.Run's own identical
// ticker-loop shape (errgroup + context, no naked goroutine, CLAUDE.md/
// §11).
func (w *Worker) Run(ctx context.Context) error {
	ticker := time.NewTicker(w.deps.Timeouts.AutoMergePumpInterval)
	defer ticker.Stop()
	ticks := platform.StartWorkerTicks(ctx, platform.WorkerAutoMerge)

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			err := w.PumpOnce(ctx, time.Now())
			if err != nil {
				platform.Logger(ctx).Error("automerge: pump tick failed", "error", err)
			}
			ticks.Count(ctx, err)
		}
	}
}

// PumpOnce runs one full tick: every repo with auto_merge_enabled=true,
// every one of that repo's own bounded-recent auto-approved candidates,
// each re-confirmed live and merged if still eligible. Every repo/
// candidate is independently best-effort (errgroup fans them out, but a
// single candidate's own failure never aborts the others) -- mirrors
// buildAttentionItems' own "each sub-scan independently best-effort"
// precedent (internal/app/decisioninbox/aggregate.go).
//
// GitHub outbound off at runtime (§40.2's amendment) is read first: the
// tick then lists, reads and merges nothing, and every candidate is still
// listed on the first tick after the clear, within
// AutoMergeCandidateLookback. mergeCandidate reads it again per candidate
// and right before each merge, for an off committed mid-tick.
func (w *Worker) PumpOnce(ctx context.Context, now time.Time) error {
	if !w.deps.Switches.On(ctx, domainplatformswitch.OutboundGitHub, true, domainplatformswitch.SiteAutoMergeTick) {
		return nil
	}
	repos, err := w.deps.DecisionInbox.ReviewVerdict.RepoSettings.ListAutoMergeEnabled(ctx)
	if err != nil {
		return fmt.Errorf("automerge: list auto-merge-enabled repos: %w", err)
	}

	var held atomic.Int64
	g, gctx := errgroup.WithContext(ctx)
	for _, repo := range repos {
		repo := repo
		g.Go(func() error {
			held.Add(int64(w.pumpRepo(gctx, repo.RepoFullName, now)))
			return nil
		})
	}
	err = g.Wait()
	if n := held.Load(); n > 0 {
		platform.Logger(ctx).Info("automerge: candidates held by the autonomy freeze this tick; each is listed again on the next one",
			"outcome", domainautonomy.OutcomeSkipped, "held", n)
	}
	return err
}

// pumpRepo handles one repo's own candidates -- logged, never propagated,
// since PumpOnce's own errgroup fans repos out independently and a
// single repo's own failure must never abort every other armed repo's
// tick. It returns how many candidates the autonomy freeze held.
func (w *Worker) pumpRepo(ctx context.Context, repoFullName string, now time.Time) int {
	since := now.Add(-w.deps.Timeouts.AutoMergeCandidateLookback)
	candidates, err := w.deps.DecisionInbox.ReviewVerdict.ReviewVerdicts.ListLatestAutoApproved(ctx, repoFullName, pgtype.Timestamptz{Time: since, Valid: true}, maxCandidatesPerRepoPerTick)
	if err != nil {
		platform.Logger(ctx).Error("automerge: list latest auto-approved verdicts failed", "error", err, "repo_full_name", repoFullName)
		return 0
	}

	// One memo per repo per tick (§21.2): candidates into the same base
	// read its required checks once, not once each. The next tick reads
	// them again.
	requiredChecks := decisioninbox.NewRequiredChecksMemo()
	held := 0
	for _, candidate := range candidates {
		if w.mergeCandidate(ctx, requiredChecks, repoFullName, int(candidate.PrNumber), now) {
			held++
		}
	}
	return held
}

// mergeCandidate re-confirms one candidate live and merges it if still
// eligible -- every outcome (ineligible, revalidation error, merge
// error, success) is logged; a merge audit-log row is written with NO
// human actor (pgtype.UUID{}, the zero value), mirroring §17.5's own
// "the same allowance already made in the audit_log schema for actions
// with no human actor" precedent (internal/adapters/inbound/github/
// pullrequestevent.go's own sentinel-fix merge-gate-evaluated row).
//
// now is pumpRepo's own already-injected clock value, threaded through
// unchanged rather than read fresh here (CLAUDE.md: no time.Now() outside
// an injected clock) -- w.authGuard's own backoff/dead-letter decisions
// (docs/TECHNICAL_PLAN.md §17) must be deterministic under it for tests
// to drive multiple ticks without any real wall-clock sleep.
//
// It returns true when the autonomy freeze (§40.2) held the candidate. The
// freeze is read first, before the auth guard and the live re-validation:
// a held candidate takes no auth-guard reservation, spends no GitHub read
// and writes nothing -- the verdict row it was listed from is untouched,
// so the next tick after the freeze lifts lists it again and re-validates
// it live. The freeze is read again after the re-validation, right before
// the merge, since re-validating is seconds of GitHub reads a freeze can
// land during. A held candidate is a skip: none of this function's error
// paths, no RecordConfirmed and no audit row.
//
// GitHub outbound's runtime off (§40.2's amendment) is read beside the
// freeze, both times: before the auth guard, and right before the merge.
// PumpOnce's read at the top of the tick only spares a tick that starts
// off; an off committed while the tick runs stops every candidate still
// to come and every merge not yet sent, as the freeze does. A candidate
// it stops is skipped like a held one, but is not counted as held: the
// freeze did not hold it.
func (w *Worker) mergeCandidate(ctx context.Context, requiredChecks *decisioninbox.RequiredChecksMemo, repoFullName string, prNumber int, now time.Time) (held bool) {
	logger := platform.Logger(ctx)

	if skip, _ := w.deps.Autonomy.Check(ctx, domainautonomy.SiteAutoMerge, "repo_full_name", repoFullName, "pr_number", prNumber); skip {
		return true
	}
	if !w.deps.Switches.On(ctx, domainplatformswitch.OutboundGitHub, true, domainplatformswitch.SiteAutoMergeTick, "repo_full_name", repoFullName, "pr_number", prNumber) {
		return false
	}

	allowed, reservation := w.authGuard.allow(repoFullName, now)
	if !allowed {
		// Already classified, backed off, and (past MaxAuthFailures)
		// dead-lettered by an EARLIER call -- the one-time transition log
		// + audit_log row already fired (recordAuthOutcome below); a
		// repeat log line on every subsequent skipped candidate/tick would
		// reproduce exactly the "rate-limit noise" this fix exists to
		// remove, so this path is silent by design.
		return false
	}
	// reservation is threaded through to BOTH of this call's own
	// recordAuthOutcome sites below -- it is the SAME single allow()
	// check/attempt, so both failure points report against the SAME
	// observed generation (authguard.go's own authReservation doc
	// comment).

	// NOTE: no w.authGuard.recordSuccess call on RevalidateForAutoMerge's
	// own success below -- deliberately. A read-only GetOpenPR call
	// succeeding is real evidence the bot token (w.deps.Outbound) can still READ, but it
	// says nothing about whether it can still WRITE (merge) to this
	// repository, which is the SEPARATE, narrower permission
	// ports.ErrPermissionDenied's own repo-scope tracks -- and a real bot
	// token that has lost ONLY merge/write access (branch protection
	// requiring a role the bot lacks, while read access is untouched) is
	// exactly the scenario where every OTHER candidate's own successful
	// revalidate would otherwise reset this repo's own accumulating
	// MergePR-failure streak back to zero on every tick, so
	// domainautomerge.MaxAuthFailures could never actually be reached.
	// Only a genuinely successful MergePR (below) resets either streak.
	revalidated, err := decisioninbox.RevalidateForAutoMerge(ctx, w.deps.DecisionInbox, w.deps.SourceControl, requiredChecks, repoFullName, prNumber, w.deps.Outbound.BotToken())
	if err != nil {
		w.recordAuthOutcome(ctx, repoFullName, err, now, reservation)
		logger.Error("automerge: revalidate for auto-merge failed", "error", err, "repo_full_name", repoFullName, "pr_number", prNumber)
		return false
	}
	if !revalidated.OK {
		// One line per refused candidate, naming every unmet criterion
		// (§21.2); reason keeps the joined text. Counting refusals is the
		// guard counters' job, not this line's.
		logger.Info("automerge: candidate no longer eligible", "repo_full_name", repoFullName, "pr_number", prNumber, "unmet_criteria", unmetCriteriaLog(revalidated.Assessment), "reason", revalidated.Reason)
		return false
	}
	headSHA, viaAcceptance, acceptanceID := revalidated.HeadSHA, revalidated.ViaAcceptance, revalidated.AcceptanceID

	owner, repo, splitOK := reposource.SplitFullName(repoFullName)
	if !splitOK {
		logger.Error("automerge: repoFullName not shaped owner/repo", "repo_full_name", repoFullName)
		return false
	}

	// §40.2: read again, last thing before the merge.
	if skip, _ := w.deps.Autonomy.Check(ctx, domainautonomy.SiteAutoMerge, "repo_full_name", repoFullName, "pr_number", prNumber, "head_sha", headSHA); skip {
		return true
	}
	if !w.deps.Switches.On(ctx, domainplatformswitch.OutboundGitHub, true, domainplatformswitch.SiteAutoMergeTick, "repo_full_name", repoFullName, "pr_number", prNumber, "head_sha", headSHA) {
		return false
	}

	mergeCtx, cancel := context.WithTimeout(ctx, w.deps.Timeouts.GitHubMergePRTimeout)
	mergeSHA, err := w.deps.SourceControl.MergePR(mergeCtx, ports.MergePRSpec{
		Owner: owner, Repo: repo, Number: prNumber, HeadSHA: headSHA, Token: w.deps.Outbound.BotToken(),
	})
	cancel()
	if errors.Is(err, ports.ErrShadowSuppressed) {
		// §30.7: a suppressed merge is "recorded, not merged" -- neither a
		// success nor a failure of the merge. Its own distinct audit
		// action, and deliberately NOT RecordConfirmed: feeding a
		// confirmation the world never saw into the contradiction-rate
		// read model would corrupt the very instrument whose evidence is
		// supposed to justify arming auto-merge for real.
		//
		// Logged at Info, not Error. In a shadow deployment this is the
		// expected path for every candidate, and an error stream that is
		// entirely expected trains an operator to ignore it.
		logger.Info("automerge: merge recorded, not performed -- this repository's egress is suppressed",
			"repo_full_name", repoFullName, "pr_number", prNumber)
		// Known and bounded: this candidate is still returned by the
		// candidate query, so it re-enters here on the next tick and
		// records again. §30.8 closes that at the query level -- an
		// egress-mode stamp on the verdict row, excluded inside
		// ListLatestAutoApproved -- and says explicitly that it must be a
		// query exclusion and "never call-site checks", so a shadow guard
		// added here instead would be building the thing the spec refuses.
		if err := auditlog.Record(ctx, w.deps.AuditLog, pgtype.UUID{}, "shadow.would_have_merged", "pull_request", fmt.Sprintf("%s#%d", repoFullName, prNumber), map[string]any{
			"repo_full_name": repoFullName,
			"pr_number":      prNumber,
			"head_sha":       headSHA,
		}); err != nil {
			logger.Error("automerge: record audit log for suppressed merge failed", "error", err, "repo_full_name", repoFullName, "pr_number", prNumber)
		}
		return false
	}
	if err != nil {
		w.recordAuthOutcome(ctx, repoFullName, err, now, reservation)
		logger.Error("automerge: merge pr failed", "error", err, "repo_full_name", repoFullName, "pr_number", prNumber)
		return false
	}
	w.authGuard.recordSuccess(repoFullName)

	logger.Info("automerge: merged", "repo_full_name", repoFullName, "pr_number", prNumber, "merge_commit_sha", mergeSHA)

	// viaAcceptance (finding F1, adversarial review) mirrors httpapi.
	// MergePullRequest's own identical gate -- RevalidateForAutoMerge
	// passes honorAcceptance=false to revalidateCore (finding F4,
	// revalidate.go's own doc comment: an unattended worker never
	// consults review_verdict_acceptances at all), so viaAcceptance
	// should always be false here in practice; this branch stays anyway,
	// deliberately never a bare RecordConfirmed call, so a future change
	// to that default cannot silently reintroduce F1's own defect on this
	// path.
	if viaAcceptance {
		appreviewverdict.RecordAcceptedOverride(ctx, w.deps.DecisionInbox.ReviewVerdict, repoFullName, int32(prNumber), headSHA)
	} else {
		appreviewverdict.RecordConfirmed(ctx, w.deps.DecisionInbox.ReviewVerdict, repoFullName, int32(prNumber), headSHA)
	}

	auditDetail := map[string]any{
		"repo_full_name":   repoFullName,
		"pr_number":        prNumber,
		"merge_commit_sha": mergeSHA,
	}
	// via_acceptance/acceptance_id (finding F1, adversarial review):
	// mirrors httpapi.MergePullRequest's own identical audit-row
	// addition -- absent entirely (never a fabricated false/"") when
	// viaAcceptance is false.
	if viaAcceptance {
		auditDetail["via_acceptance"] = true
		auditDetail["acceptance_id"] = acceptanceID
	}
	if err := auditlog.Record(ctx, w.deps.AuditLog, pgtype.UUID{}, "auto_merge.merged", "pull_request", fmt.Sprintf("%s#%d", repoFullName, prNumber), auditDetail); err != nil {
		// The merge already succeeded on GitHub -- a logging failure here
		// must never claim otherwise, mirroring httpapi.MergePullRequest's
		// own identical posture for the human-clicked path.
		logger.Error("automerge: record audit log for merge failed", "error", err, "repo_full_name", repoFullName, "pr_number", prNumber)
	}
	return false
}

// recordAuthOutcome feeds one failed GitHub call (from either of
// mergeCandidate's own two call sites -- RevalidateForAutoMerge/MergePR)
// into w.authGuard, and -- ONLY on a brand-new transition into a
// dead-lettered state -- fires the one-time, durable operator-visible
// record docs/TECHNICAL_PLAN.md §17 requires: a log line ALONE is what
// the plan's own gap description calls "only rate-limit noise", so this
// pairs an Error log (immediate, for anyone watching logs live) with an
// audit_log row (durable and queryable after the fact, §17.5's own "no
// actor" precedent this package already reuses for auto_merge.merged/
// shadow.would_have_merged above) -- never a brand-new observability
// mechanism of its own.
//
// A no-op for any error that does not classify as either
// ports.ErrAuthenticationFailed/ports.ErrPermissionDenied (rate limits,
// 5xxs, "not mergeable", a stale head SHA, etc.), and equally a no-op on
// every call AFTER the one that actually tripped the transition, OR
// whose reservation is stale (authGuard.recordFailure's own doc comment
// covers all three cases, see authguard.go).
func (w *Worker) recordAuthOutcome(ctx context.Context, repoFullName string, err error, now time.Time, reservation authReservation) {
	scope, target, consecutiveFailures := w.authGuard.recordFailure(repoFullName, err, now, reservation)
	if scope == authScopeNone {
		return
	}

	logger := platform.Logger(ctx)
	logger.Error("automerge: giving up -- authentication/permission failure exhausted retries, dead-lettering",
		"scope", scope.String(), "repo_full_name", target, "consecutive_failures", consecutiveFailures, "last_error", err)

	w.authDeadLetterCount.Add(ctx, 1)

	// resourceType/resourceID vary by scope: authScopeRepo names the one
	// repository this token was denied for (a real "repository" resource,
	// target non-empty); authScopeWorker has no single resource to name
	// -- the bot token (w.deps.Outbound) is not a Postgres row -- so it is recorded
	// against a fixed "automerge_worker" resource type instead, never the
	// empty string mislabeled as a repository.
	resourceType, resourceID := "repository", target
	if scope == authScopeWorker {
		resourceType, resourceID = "automerge_worker", "bot_token"
	}
	if auditErr := auditlog.Record(ctx, w.deps.AuditLog, pgtype.UUID{}, "automerge.auth_dead_lettered", resourceType, resourceID, map[string]any{
		"scope":                scope.String(),
		"repo_full_name":       target,
		"consecutive_failures": consecutiveFailures,
		"last_error":           err.Error(),
	}); auditErr != nil {
		logger.Error("automerge: record audit log for auth dead-letter failed", "error", auditErr, "repo_full_name", target)
	}
}

// unmetCriteriaLog is a refused candidate's list for its log line: each
// entry's criterion and kind, and the check's name for a required check.
// The worker honours no acceptance, so no entry is ever waived here.
func unmetCriteriaLog(assessment autoapproval.MergeAssessment) []map[string]string {
	out := make([]map[string]string, 0, len(assessment.Unmet))
	for _, u := range assessment.Unmet {
		entry := map[string]string{"criterion": string(u.Criterion), "kind": string(u.Kind)}
		if u.Subject != "" {
			entry["subject"] = u.Subject
		}
		out = append(out, entry)
	}
	return out
}
