// This file (opsmetrics.go) is §5.3's ("ops: dashboards, alerts,
// runbooks", §5.3) own instrumentation fix: before this Step, §5.3's own
// metric list -- "spawn latency, boot phase durations, liveness gaps,
// watchdog activations (and how many were false alarms -- target: ~0),
// outbox lag, orphan GC count" -- was only PARTIALLY real. outbox lag
// (outboxworker's outbox_lag_seconds) and orphan GC count (reconciler's
// orphans_reaped) existed; boot phase durations existed sandbox-agent-side
// (internal/sandboxagent/boot/telemetry.go, internal/sandboxagent/gitclone/
// telemetry.go). Spawn latency, liveness gaps, and watchdog activations
// did not exist anywhere in this codebase -- internal/platform/otel.go's
// own top comment names PR-11/12, PR-13/14, PR-24, PR-35 as where they
// were EXPECTED to land, and none of those landings actually happened; a
// repo-wide grep for "watchdog" + a metric instrument, or "spawn" +
// "latency"/"duration" + a metric instrument, returns nothing production
// code ever registers.
//
// A fourth gap is specific to this Step's own plan row ("false failures"):
// nothing anywhere counts a turn the control plane terminalized Failed
// that the sandbox later, genuinely, reports as having succeeded. See
// recordFalseFailureIfApplicable's own doc comment (pushpr.go) for the
// full semantics this instrument captures and why.
//
// This file constructs the five new instruments those four gaps need,
// exactly once, mirroring registry.go's own contractDriftDetected
// precedent: built by newOpsMetrics from the SAME otel.Meter(meterName)
// NewRegistry already resolves for contractDriftDetected, then threaded
// through to every Actor this Registry hydrates via hydrate.go, exactly
// like every other Actor-shared field.

package sessionactor

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// watchdogKind names which of the three watchdog-style named timers (§2:
// inactivity, connecting_deadline, liveness_check) drove a
// transitionSandboxToSuspect call (timerfired.go) -- or "" for
// recordSpawnFailure's own DISTINCT permanent-provider-error path
// (dispatch.go), which enters Suspect too but is not a watchdog silence:
// the provider already returned a definite, classified error, there is no
// "how long has it been quiet" gap to measure, and grouping it into the
// SAME activation/false-alarm instruments as a genuine liveness watchdog
// would blur exactly the "how many were false alarms" ratio §5.3 asks
// for. transitionSandboxToSuspect only records watchdog_activation_total/
// sandbox_liveness_gap_seconds when watchdog is non-empty.
type watchdogKind string

const (
	watchdogInactivity         watchdogKind = "inactivity"
	watchdogConnectingDeadline watchdogKind = "connecting_deadline"
	watchdogLivenessCheck      watchdogKind = "liveness_check"
	// watchdogRunwayGate is the runway gate's silence check (technical
	// plan §35.3, runway.go) on a snapshotting sandbox, the one watchdog
	// that covers that state, and on a sandbox past its deadline.
	watchdogRunwayGate watchdogKind = "runway_gate"
)

// opsMetrics bundles §5.3's five new OTel instruments, constructed
// exactly once per Registry (newOpsMetrics, called from NewRegistry) --
// mirroring internal/app/imagebuild's own buildTelemetry bundling
// precedent (telemetry.go) for a package that, like this one, already has
// a natural per-process constructor object (Registry/NewRegistry) to
// anchor eager construction to.
type opsMetrics struct {
	// spawnDuration is §5.3's "spawn latency": the wall-clock duration of
	// one real SandboxProvider.CreateSandbox/RestoreFromSnapshot/
	// ResumeSandbox call (dispatch.go's executeSpawn/executeRestore/
	// executeResume) -- the control-plane/adapter-side half of "boot"
	// internal/platform/otel.go's own top comment names ("Spawn latency in
	// particular belongs to the app/adapter layer (sessionactor or the
	// Modal provider), never to domain/sandbox"). Tagged by action
	// (spawn/restore/resume) and outcome (success/failure) -- both a
	// fixed, small enum, never session- or provider-id-scoped.
	spawnDuration metric.Float64Histogram

	// livenessGap is §5.3's "liveness gaps": how long a sandbox had shown
	// no sign of life by the moment a watchdog timer actually fired and
	// suspected it (EvaluateConnectingTimeout's own Elapsed /
	// EvaluateHeartbeatHealth's own Age, or the equivalent computed inline
	// for EvaluateInactivityTimeout, which returns neither) -- the
	// DURATION half of watchdog activity, complementing
	// watchdogActivation's own COUNT. Tagged by watchdog (the same three
	// values watchdogActivation uses).
	livenessGap metric.Float64Histogram

	// watchdogActivation is §5.3's "watchdog activations": incremented
	// every time transitionSandboxToSuspect (timerfired.go) runs for a
	// genuine watchdog-kind trigger (not recordSpawnFailure's permanent-
	// provider-error path -- see watchdogKind's own doc comment). Tagged
	// by watchdog.
	watchdogActivation metric.Int64Counter

	// watchdogFalseAlarm is §5.3's "(and how many were false alarms --
	// target: ~0)": incremented every time a Suspect sandbox recovers
	// DURING its own terminal_grace window (sandboxevent.go's own
	// Suspect-recovery-during-grace branch, §3.2's "any liveness signal
	// during grace returns to previous state") -- proof, after the fact,
	// that the watchdog that suspected it was WRONG: the sandbox was
	// alive the whole time. Tagged by recovered_from (the sandbox's own
	// pre_suspect_status -- ready/connecting/booting/spawning/
	// snapshotting, a fixed 5-value enum), NOT by watchdog: pre_suspect_
	// status alone cannot always distinguish inactivity from
	// liveness_check (both only ever fire from Ready, sandboxevent.go/
	// timerfired.go), and adding a persisted per-Suspect-episode watchdog
	// column just to disambiguate a false-alarm RATE this Step only needs
	// in aggregate (watchdogFalseAlarm / watchdogActivation, both summed
	// across every watchdog value) is more schema than this gap needs --
	// see this Step's own PR description for the full reasoning.
	watchdogFalseAlarm metric.Int64Counter

	// falseFailure is this Step's own plan-row-specific instrument ("false
	// failures"): incremented when a late, real, wire-level
	// execution_complete{outcome:completed} arrives for a session whose
	// own currently-derived state is already Failed with failure_reason =
	// timeout -- see recordFalseFailureIfApplicable's own doc comment
	// (pushpr.go) for the full semantics. Deliberately carries NO
	// attribute: the gate itself is already narrowed to exactly one
	// failure_reason value (timeout), so a label here would be constant,
	// not informative.
	falseFailure metric.Int64Counter

	// bootDuration/hookRerunDuration/gitFetchDuration/gitCheckoutDuration
	// (§33.3) are the four sandbox_agent_*_duration_seconds
	// histograms that used to be recorded INSIDE the ephemeral sandbox
	// process (internal/sandboxagent/boot/telemetry.go, internal/
	// sandboxagent/gitclone/telemetry.go, both deleted by this Step) and
	// are now recorded HERE instead, from the relayed best-effort
	// boot_timing sandbox-ws event (recordBootTiming, boottiming.go) --
	// see that file's own top comment for the full "ship the fact, record
	// centrally" reasoning (§33.3). Same instrument names and same
	// hand-tuned bucket slices as the deleted sandbox-side histograms.
	// Two DIFFERENT guards, because one check does not cover both: a
	// RENAME is caught by internal/ops's TestNoMetricDrift, which compares
	// these names against deploy/observability/{dashboards,alerts}; a
	// BUCKET-SHAPE change is not, since that check reads only the
	// registration call's name argument and has no notion of boundaries.
	// The slices are pinned by opsmetrics_buckets_test.go instead -- the
	// replacement for the bucket-shape test that was deleted along with
	// the sandbox-side files.
	bootDuration        metric.Float64Histogram
	hookRerunDuration   metric.Float64Histogram
	gitFetchDuration    metric.Float64Histogram
	gitCheckoutDuration metric.Float64Histogram

	// rolloutRefused is the Phase 6 audit's own fix for Finding 4:
	// session_rollout_refused_total (§32) was, before this fix,
	// incremented ONLY by httpapi.checkRolloutGate -- the session-creation-
	// time half of §32's own "fail-closed, twice" pair. The dispatch-time
	// half (this package's own refuseIfRolloutUnenrolled/
	// rolloutRefusalForDispatch, dispatch.go) refused spawns/restores/
	// resumes and turn dispatches identically, but never touched the
	// metric at all -- leaving one of the mechanism's two real enforcement
	// points invisible to the exact instrument §32.7/§32.9 point an
	// operator at. Registered under the SAME string name httpapi already
	// uses (rolloutgate.go) -- a metrics backend aggregates by instrument
	// name across meters, so this is genuinely the SAME counter from an
	// operator's own point of view, not a second, differently-named one --
	// tagged by the identical spawn_source attribute, and incremented
	// under the identical "genuine policy fact only, never a transient
	// read error" discipline checkRolloutGate already established (see
	// recordRolloutRefusal's own doc comment, below).
	rolloutRefused metric.Int64Counter

	// repoEntitlementDenied is session_repo_entitlement_denied_total
	// (§31.4), registered under the SAME name httpapi's repo entitlement
	// gate uses (repoentitlementgate.go), the way rolloutRefused shares
	// session_rollout_refused_total: this package increments it, with
	// reason "revoked", for every refusal it makes because an
	// administrator revoked the session's repository, tagged by the stage
	// it was made at -- spawn, dispatch, resend (a receipt re-send) or
	// auto_retrigger (an automatic re-review debounce firing dropped) --
	// where httpapi's session-creation denials carry stage "create"
	// (recordRepoEntitlementRevoked).
	repoEntitlementDenied metric.Int64Counter

	// bootEvidenceFallback counts every sandbox moved Booting -> Ready by
	// §3.2's boot-evidence fallback (bootevidence.go): a generation that
	// showed no boot evidence, Booting past
	// platform.Timeouts.BootEvidenceFallback with its heartbeats still
	// arriving, whose null boot phase was then accepted as boot
	// completion. Only a sandbox-agent built before the fix (2026-09-28),
	// booting with no service and no Docker, reaches it: one built before
	// boot_timing existed (2026-08-20) at every such boot, and one built
	// since whenever its boot is still running at the bound -- its only
	// evidence is the boot_duration that ends its boot -- which is then
	// read as complete mid-boot (bootevidence.go). A non-zero rate says
	// such agents are still booting, most likely from an old snapshot or
	// repo image lineage: each of those boots held its first turn for the
	// whole bound, and some may have had a turn dispatched before their
	// boot ended. Carries no attribute: which sandbox is in the WARN line
	// logged with it.
	bootEvidenceFallback metric.Int64Counter

	// The session actors themselves (§2, §5.3): how many this replica
	// hosts, how each hydration ended, and how often the one lock
	// connection holding all their advisory locks was lost
	// (lockholder.go). Recorded by the Registry, never by an Actor.
	//
	// actorsLive is session_actors_live: +1 when an actor enters the
	// Registry's map, -1 when it leaves (its own shutdown, or
	// onLockLost). Each live actor is one advisory lock on the lock
	// connection and none on the query pool.
	actorsLive metric.Int64UpDownCounter

	// hydrations is session_actor_hydrations, one per hydration attempt,
	// tagged outcome=ok|elsewhere|unavailable|error. A non-zero
	// unavailable rate means hydrations failed for one of the causes
	// ErrActorUnavailable's doc comment lists; its log line
	// (recordHydration) tells which.
	hydrations metric.Int64Counter

	// lockConnLost is session_actor_lock_conn_lost, one per lost lock
	// connection; each loss stopped every actor this replica hosted.
	lockConnLost metric.Int64Counter

	// unknownTimerKind is session_timer_unknown_kind_total: one per timer
	// of a kind this binary does not know that handleUnknownTimer
	// (timerfired.go) backed off or deleted once its row outlived
	// platform.Timeouts.UnknownTimerGrace, tagged action=backed_off|deleted.
	// A kind still inside the grace is not counted: a rolling deploy
	// explains it. Which kind is in the WARN line logged with it -- the
	// name is not an attribute, since a row can carry any text.
	unknownTimerKind metric.Int64Counter

	// promptResend is turn_prompt_resend_total: one per same-gen reconnect
	// the prompt-receipt check answered without finding the receipt
	// (promptreceipt.go), tagged outcome=sent|send_failed|refused|
	// frame_too_large|window_expired|cap_reached; refused is the rollout
	// re-check's refusal. A reconnect that finds the receipt stored is not
	// counted: nothing was lost. Nor is one an administrator's revocation
	// leaves unanswered (§31.4), until it is answered: sent after a
	// restore, or window_expired.
	promptResend metric.Int64Counter

	// reviewCheckout is review_checkout_total: one per step of a review
	// turn's checkout (technical plan §21.1, reviewcheckout.go) -- a
	// command written or not, a confirmation, and each way the wait ends
	// otherwise -- tagged outcome=sent|send_failed|checked_out|
	// context_moved|unsupported|no_report|head_absent|error|
	// retired_old_agent|retired_failing. A wait is not counted: it is the
	// absence of an outcome, looked at again on each evaluation.
	reviewCheckout metric.Int64Counter

	// snapshotRestore is sandbox_snapshot_restore_total: one per restore
	// decided on a snapshot's recorded provenance (technical plan §35.5b,
	// snapshotrestore.go), once its claim has committed, tagged
	// provenance=compatible|incompatible|unknown and outcome=restored|
	// refused. A restore downgraded to a fresh spawn before the decision
	// (§27.8, §30.4(3)) is not counted.
	snapshotRestore metric.Int64Counter

	// restoreConversation is sandbox_restore_conversation_total: one per
	// restore, once its claim has committed, tagged outcome=held|differs|
	// none|unknown -- how the conversation its snapshot was minted under
	// compares with the one its prompts named when the claim began
	// (technical plan §35.5, snapshotrestore.go). The claim then makes
	// them name the snapshot's when one was recorded for it; no outcome is
	// otherwise acted on.
	restoreConversation metric.Int64Counter

	// runwayGate is sandbox_runway_gate_total: one per decision of the
	// pre-dispatch runway gate (technical plan §35.3, runway.go) other than
	// a pass with runway to spare, once the evaluation that made it has
	// committed, tagged action=pass|hold|rotate|retire|revert and reason,
	// sandbox.RunwayReason.
	runwayGate metric.Int64Counter

	// rotationRestore is sandbox_rotation_restore_total: one per claim that
	// replaced a gen the runway gate rotated, once it has committed, tagged
	// outcome=rotated|fell_back|fresh.
	rotationRestore metric.Int64Counter

	// freshLineage is sandbox_fresh_lineage_total: one per claim that marked
	// its gen a fresh lineage (technical plan §35.5, continuity.go) -- a
	// fresh spawn, a fresh spawn after a retirement that announced the
	// loss, or a restore of a snapshot minted before its recap arrived --
	// once it has committed, tagged cause=sandbox.LineageCause and
	// carried=true|false, carried only for a mark taken over from a fresh
	// lineage whose recap never arrived.
	freshLineage metric.Int64Counter

	// continuityRecap is turn_continuity_recap_total: one per dispatch to a
	// fresh lineage whose recap was still owed, once it has committed,
	// tagged outcome=attached|trimmed|no_room, and one per recap that
	// reached its sandbox, outcome=delivered (technical plan §35.5,
	// continuity.go).
	continuityRecap metric.Int64Counter

	// turnInterruption is turn_interruption_total: one per interruption
	// recorded on a turn in flight (technical plan §35.4, interruption.go),
	// once it has committed, tagged source=typed|legacy_text|silent and
	// reason=sandbox_lifetime|sandbox_stopped.
	turnInterruption metric.Int64Counter

	// turnSandboxLost is turn_sandbox_lost_total: one per gen declared dead
	// at its terminal grace while a processing turn ran on it, once that
	// has committed, tagged deadline=passed|ahead|unknown (technical plan
	// §35.4, interruption.go).
	turnSandboxLost metric.Int64Counter

	// artifactEnd is turn_artifact_end_total: one per turn end decided
	// against its mandated artifact (technical plan §36.2, artifactend.go),
	// once it has committed, tagged contract=verdict|step_outcome|answer
	// (unknown when the evidence was unreadable) and
	// outcome=reminded|backstopped|reminder_dropped|answered|no_answer|unreadable.
	artifactEnd metric.Int64Counter

	// turnEnd is turn_end_total: one per turn that reached a terminal
	// state, once its transaction has committed (technical plan §51.3,
	// turnend.go), tagged outcome, reason and runtime.
	turnEnd metric.Int64Counter

	// turnSpend is turn_spend_usd_total: each priced step's cost, once
	// the step's first record has committed (technical plan §51.3,
	// stepcost.go), tagged runtime and model.
	turnSpend metric.Float64Counter

	// turnUnpricedSteps is turn_unpriced_steps_total: one per unpriced
	// step, once its first record has committed, tagged runtime.
	turnUnpricedSteps metric.Int64Counter

	// routerRatings is model_router_ratings_total: one per session the
	// model router rated, once its decision has committed (technical plan
	// §51.6, routerratings.go), tagged outcome and mode.
	routerRatings metric.Int64Counter
}

// newOpsMetrics constructs all five instruments against meter -- the SAME
// meter NewRegistry already resolves once via otel.Meter(meterName) for
// contractDriftDetected, passed in rather than re-resolved, so this
// package still calls otel.Meter exactly once per Registry construction
// (mirroring imagebuild.NewBuilder's own newBuildTelemetry(meter) call
// shape). Returns a wrapped error (never a partially-nil opsMetrics) on
// the first construction failure -- matching NewBuilder's own established
// error-returning convention for its own counters.
func newOpsMetrics(meter metric.Meter) (opsMetrics, error) {
	spawnDuration, err := meter.Float64Histogram(
		"sandbox_spawn_duration_seconds",
		metric.WithDescription("Wall-clock duration of one real ports.SandboxProvider.CreateSandbox/RestoreFromSnapshot/ResumeSandbox call (§5.3: spawn latency) -- the control-plane/adapter-side provider round trip, distinct from the sandbox-agent-side sandbox_agent_boot_duration_seconds (boot phase durations). Tagged by action (spawn/restore/resume) and outcome (success/failure)."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(spawnDurationBuckets...),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct sandbox_spawn_duration_seconds histogram: %w", err)
	}

	livenessGap, err := meter.Float64Histogram(
		"sandbox_liveness_gap_seconds",
		metric.WithDescription("How long a sandbox had shown no sign of life by the moment a watchdog (the inactivity/connecting_deadline/liveness_check timers, or the runway gate's silence check on a snapshotting sandbox or one past its deadline) suspected it (§5.3: liveness gaps) -- the duration half of watchdog_activation_total's own count. Tagged by watchdog."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(livenessGapBuckets...),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct sandbox_liveness_gap_seconds histogram: %w", err)
	}

	watchdogActivation, err := meter.Int64Counter(
		"watchdog_activation_total",
		metric.WithDescription("Count of every sandbox suspected (transitioned to Suspect) by a liveness/inactivity watchdog (§5.3: watchdog activations). Tagged by watchdog (inactivity/connecting_deadline/liveness_check/runway_gate, the last the pre-dispatch runway gate's silence check on a snapshotting sandbox or one past its deadline); excludes recordSpawnFailure's own distinct permanent-provider-error path, which is not a watchdog silence."),
		metric.WithUnit("{activation}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct watchdog_activation_total counter: %w", err)
	}

	watchdogFalseAlarm, err := meter.Int64Counter(
		"watchdog_false_alarm_total",
		metric.WithDescription("Count of every Suspect sandbox that recovered during its own terminal_grace window (§3.2: 'any liveness signal during grace returns to previous state') -- proof the watchdog that suspected it was wrong (§5.3: watchdog activations '...and how many were false alarms -- target: ~0'). Tagged by recovered_from (the sandbox's own pre_suspect_status)."),
		metric.WithUnit("{alarm}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct watchdog_false_alarm_total counter: %w", err)
	}

	falseFailure, err := meter.Int64Counter(
		"turn_false_failure_total",
		metric.WithDescription("Count of every late, real execution_complete{outcome:completed} that arrived for a session already terminalized Failed with failure_reason=timeout (§9.3 scenario #4's own late-execution_complete class; §5.3's 'false failures' instrument) -- the control plane's own turn_deadline inference, contradicted after the fact by the sandbox genuinely finishing."),
		metric.WithUnit("{turn}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct turn_false_failure_total counter: %w", err)
	}

	bootDuration, err := meter.Float64Histogram(
		"sandbox_agent_boot_duration_seconds",
		metric.WithDescription("Wall-clock duration of one sandbox-agent boot-to-ready sequence (repo clone/sync through RunBoot's own hook/service startup) -- the total warm-boot latency §19.6's gating question needs as its own denominator when judging whether a hook rerun is materially eroding it. Recorded here from a relayed best-effort boot_timing event (§33.3); the wall-clock bracket itself is still measured sandbox-side, on the sandbox's own clock."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(bootDurationBuckets...),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct sandbox_agent_boot_duration_seconds histogram: %w", err)
	}

	hookRerunDuration, err := meter.Float64Histogram(
		"sandbox_agent_hook_rerun_duration_seconds",
		metric.WithDescription("Wall-clock duration of one sandbox-agent boot hook run (setup.sh/start.sh), including a workspaceMoved-triggered non-fatal setup.sh rerun under repo_image (§19.4/§19.5). Recorded here from a relayed best-effort boot_timing event (§33.3); the wall-clock bracket itself is still measured sandbox-side, on the sandbox's own clock."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(hookRerunDurationBuckets...),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct sandbox_agent_hook_rerun_duration_seconds histogram: %w", err)
	}

	gitFetchDuration, err := meter.Float64Histogram(
		"sandbox_agent_git_fetch_duration_seconds",
		metric.WithDescription("Wall-clock duration of SyncAll's own §19.3 boot-time fetch step (the default-branch and target-branch git fetch calls together) for one repo. Recorded here from a relayed best-effort boot_timing event (§33.3); the wall-clock bracket itself is still measured sandbox-side, on the sandbox's own clock."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(gitFetchDurationBuckets...),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct sandbox_agent_git_fetch_duration_seconds histogram: %w", err)
	}

	gitCheckoutDuration, err := meter.Float64Histogram(
		"sandbox_agent_git_checkout_duration_seconds",
		metric.WithDescription("Wall-clock duration of SyncAll's own checkoutBranch call (checkout onto the session branch, creating it from a resolved base if absent) for one repo -- excludes the fetch step and any stash push/pop, each its own separately-timed phase. Recorded here from a relayed best-effort boot_timing event (§33.3); the wall-clock bracket itself is still measured sandbox-side, on the sandbox's own clock."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(gitCheckoutDurationBuckets...),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct sandbox_agent_git_checkout_duration_seconds histogram: %w", err)
	}

	rolloutRefused, err := meter.Int64Counter(
		"session_rollout_refused_total",
		metric.WithDescription("Count of every session-creation attempt, spawn/restore/resume attempt, or turn dispatch refused by §10's cohort-rollout gate (§32) because a named repo was not enrolled (repo_settings.sessions_enabled) -- the SAME instrument httpapi.checkRolloutGate registers (internal/adapters/inbound/httpapi/rolloutgate.go), incremented here too for this package's own two dispatch-time re-checks (refuseIfRolloutUnenrolled, rolloutRefusalForDispatch). Tagged by spawn_source. Only a genuine, DEMONSTRATED policy refusal increments this -- a refusal caused by a transient repo_settings read error never does, mirroring checkRolloutGate's own identical fail-closed-vs-terminal discipline (§32.5)."),
		metric.WithUnit("{refusal}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct session_rollout_refused_total counter: %w", err)
	}

	repoEntitlementDenied, err := meter.Int64Counter(
		"session_repo_entitlement_denied_total",
		metric.WithDescription("Count of every session-creation attempt refused by §31.4's per-repository entitlement predicate (stage \"create\"), and of every refusal the session actor makes because an administrator revoked an existing session's repository -- the SAME instrument httpapi's repo entitlement gate registers (internal/adapters/inbound/httpapi/repoentitlementgate.go), incremented here with reason \"revoked\" and the stage of the refusal: \"spawn\" (a spawn, restore or resume refused, which ends the session's open turns, refuseIfRepoRevoked), \"dispatch\" (a turn's prompt refused before it was sent to a sandbox gen, revocationRefusalForDispatch), \"resend\" (a prompt receipt re-send refused, once per turn and same-gen reconnect, refuseResendIfRepoRevoked) and \"auto_retrigger\" (an automatic re-review debounce firing dropped, one per push to the pull request, autoRetriggerRepoRevoked). Tagged by spawn_source, reason and stage: only stage \"create\" counts session creations. A revocation read that failed never counts: it is not a fact about the repository."),
		metric.WithUnit("{denial}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct session_repo_entitlement_denied_total counter: %w", err)
	}

	bootEvidenceFallback, err := meter.Int64Counter(
		"sandbox_boot_evidence_fallback_total",
		metric.WithDescription("Count of every sandbox moved Booting -> Ready by §3.2's boot-evidence fallback: a generation that showed no boot evidence, Booting past platform.Timeouts.BootEvidenceFallback with its heartbeats still arriving, whose null boot phase was then accepted as boot completion. Only a sandbox-agent built before the 2026-09-28 fix, booting with no service and no Docker, reaches it -- typically from an old snapshot or repo image lineage: one built before boot_timing existed (2026-08-20) at every such boot, holding its first turn for the whole bound; one built since whenever its boot is still running at the bound, which is then read as complete mid-boot."),
		metric.WithUnit("{sandbox}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct sandbox_boot_evidence_fallback_total counter: %w", err)
	}

	actorsLive, err := meter.Int64UpDownCounter(
		"session_actors_live",
		metric.WithDescription("Session actors this replica hosts right now (§2): each holds one advisory lock on the replica's one lock connection and no query-pool connection. +1 when an actor enters the Registry, -1 when it leaves (idle TTL, stale epoch, shutdown, or a lost lock connection)."),
		metric.WithUnit("{actor}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct session_actors_live up-down counter: %w", err)
	}

	hydrations, err := meter.Int64Counter(
		"session_actor_hydrations",
		metric.WithDescription("Session actor hydrations on this replica (§2), by outcome: ok; elsewhere (another replica holds the session's advisory lock); unavailable (retryable: within ActorHydrateTimeout the query pool stayed saturated, or no working lock connection could be had -- busy, not dialled, or lost again on its one retry -- or it was lost before the actor was inserted, or the lock statement failed with a server-side error, or the replica shut down); error (anything else)."),
		metric.WithUnit("{hydration}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct session_actor_hydrations counter: %w", err)
	}

	lockConnLost, err := meter.Int64Counter(
		"session_actor_lock_conn_lost",
		metric.WithDescription("Times this replica lost the one Postgres connection holding every one of its session actors' advisory locks (§2, §5.1). Each loss stops every actor the replica hosted; each rehydrates on its session's next command once the lost connection's backend has released its lock: at once if the server heard the close, otherwise when the replica's next lock connection terminates it or the server's keepalives reap it (ActorLockServerReapTime)."),
		metric.WithUnit("{connection}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct session_actor_lock_conn_lost counter: %w", err)
	}

	unknownTimerKind, err := meter.Int64Counter(
		"session_timer_unknown_kind_total",
		metric.WithDescription("Timers of a kind this binary does not know (§2) whose row outlived UnknownTimerGrace -- longer than any rolling deploy, so no newer replica explains the kind -- by action: backed_off (re-armed UnknownTimerBackoff ahead instead of every claim window) or deleted (older than UnknownTimerDeleteAfter). A kind still inside the grace is not counted. The WARN line logged with each names the kind."),
		metric.WithUnit("{timer}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct session_timer_unknown_kind_total counter: %w", err)
	}

	promptResend, err := meter.Int64Counter(
		"turn_prompt_resend_total",
		metric.WithDescription("Same-gen reconnects of a sandbox whose turn in flight asked for a prompt receipt and found none stored (technical plan §3.3, prompt receipts), by outcome: sent (the prompt was written again, with its original messageId, which the agent runs at most once); send_failed (that write failed; the turn stays Processing and the next reconnect tries again); refused (not sent: the turn-dispatch-time rollout re-check refused it; the turn stays Processing); frame_too_large (the re-sent frame would exceed the gen's bound, the read limit its agent states or the one its capabilities imply (promptFrameBound), which the same dispatch's frame did not; it is not sent); window_expired (the dispatch asked longer ago than PromptResendWindow, so nothing was sent; the turn ends at turn_deadline or by a person's stop, as before receipts existed); cap_reached (the dispatch's prompt was already re-sent PromptResendMaxPerTurn times, so nothing was sent, with the same end as window_expired). The WARN line logged with each outcome but sent names the turn. An administrator's revocation of the session's repository (technical plan §31.4) counts nothing here: it leaves the reconnect unanswered, logged once per turn and reconnect and counted on session_repo_entitlement_denied_total{stage=\"resend\"}, and the reconnect is counted here once it is answered -- sent by the first heartbeat after a restore, or window_expired. A revocation read that fails counts nothing either: the evaluation rolls back and the next heartbeat answers the reconnect."),
		metric.WithUnit("{reconnect}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct turn_prompt_resend_total counter: %w", err)
	}

	reviewCheckout, err := meter.Int64Counter(
		"review_checkout_total",
		metric.WithDescription("Steps of a review turn's checkout (technical plan §21.1): a turn of a pull request's review session that records a head is sent only once its sandbox reports holding that head, checked out from the pull request's ref in the base repository. By outcome: sent (a checkout command was written to the sandbox, a first one or one sent again after a reconnect, a ref that lags or a failed try); send_failed (that write failed; the request stays recorded, and a reconnect or the bound decides what follows); checked_out (the sandbox holds the head, and the turn was dispatched); context_moved (the pull request's head moved past the recorded one, and an attempt a lane asks for again ended without running); unsupported (the sandbox's agent cannot check out a commit and there was no snapshot to clear; the turn was refused, naming the remedy: rebuild the image); no_report (no reply within ReviewCheckoutTimeout; refused); head_absent (the recorded head was still not in the pull request's ref past ReviewCheckoutRefLagWindow, on a turn no lane asks for again; refused); error (the checkout kept failing -- a fetch failure, a busy sandbox or a failed checkout -- until ReviewCheckoutTimeout; refused, naming the agent's error); retired_old_agent (the sandbox's agent cannot check out a commit and the sandbox had a snapshot: the gen was retired and the snapshot cleared, so the next boots fresh); retired_failing (ReviewCheckoutFailuresBeforeRetire checkouts of one turn on one gen failed: the gen was retired the same way, once per turn). The WARN line logged with each refusal and retirement names the turn."),
		metric.WithUnit("{checkout}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct review_checkout_total counter: %w", err)
	}

	snapshotRestore, err := meter.Int64Counter(
		"sandbox_snapshot_restore_total",
		metric.WithDescription("Restores of a sandbox snapshot decided on what the sandbox-agent that minted it reported about itself (technical plan §35.5b): the protocol its binary was compiled with and the agent runtime version it discovered, recorded with the snapshot. By provenance: compatible (an agent of this control plane's MAJOR, at or above the restore floor); incompatible (another MAJOR, or below a floor); unknown (nothing readable recorded -- every snapshot minted by an agent that predates the report, or recorded by a control plane that predates the record -- never counted as compatible). By outcome: restored, or refused (the sandbox was spawned fresh instead, the snapshot cleared, and a session warning written; the WARN line logged with it names the snapshot). A restore downgraded to a fresh spawn before the decision -- a Docker-required session (§27.8), a shadow session and a snapshot not taken in shadow (§30.4(3)) -- is not counted."),
		metric.WithUnit("{restore}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct sandbox_snapshot_restore_total counter: %w", err)
	}

	restoreConversation, err := meter.Int64Counter(
		"sandbox_restore_conversation_total",
		metric.WithDescription("Restores of a sandbox snapshot (technical plan §35.5), by how the agent runtime conversation the session held when the snapshot was recorded compares with the one the restored sandbox's prompts name: held (the same conversation); differs (another one, one while the prompts name none, or none while they name one -- the claim then makes the prompts name the snapshot's conversation, and the WARN line logged with it names the snapshot and both ids); none (neither names one); unknown (nothing recorded for the snapshot: one recorded before the record existed, or by a control plane that predates it; logged at INFO). Every outcome but unknown leaves the prompts naming the conversation recorded for the snapshot. Counted once the claim has committed. No outcome refuses a restore, writes a warning or carries a recap."),
		metric.WithUnit("{restore}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct sandbox_restore_conversation_total counter: %w", err)
	}

	runwayGate, err := meter.Int64Counter(
		"sandbox_runway_gate_total",
		metric.WithDescription("Decisions of the pre-dispatch runway gate (technical plan §35.3): before a turn is sent to a live sandbox, the gate measures the sandbox's runway -- its lifetime deadline less the database's now -- against min(RotationRunwayFloor, lifetime/6). Every decision but a pass with runway to spare is counted, by action and reason: pass (deadline_unknown, turn_in_flight, suspect, no_snapshot: the rotation was declined and the turn dispatched as before, below the threshold); hold (awaiting_rotation_snapshot, snapshot_in_progress, awaiting_sign_of_life -- including a reconnected agent whose replayed frames may still be coming --, suspected_mid_snapshot, delivery_open -- a rotation's start, or a rotating gen's retirement --, deadline_passed -- a suspect sandbox past its deadline, through its grace: the turn waits, looked at again at the hold's bound); rotate (below_threshold: under the threshold, or past the deadline with the agent heard from, the sandbox is snapshotted, then retired and restored, before the turn is sent); retire (rotation_snapshot_taken, rotation_snapshot_not_reported, rotation_snapshot_failed: a rotation's gen, retired with its snapshot taken, unreported within RotationSnapshotWait, or never sent); suspect (deadline_passed: past its deadline with its agent silent past SteadyHeartbeatBudget; snapshot_agent_silent: a snapshot unreported within SnapshotReportWait whose agent then fell silent past SteadyHeartbeatBudget; each suspected through its terminal grace); revert (snapshot_not_reported: a snapshot unreported within SnapshotReportWait from an agent heard from after it and past its connection's replay, given up, the sandbox back to ready). The line logged with each names the gen and the runway."),
		metric.WithUnit("{decision}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct sandbox_runway_gate_total counter: %w", err)
	}

	rotationRestore, err := meter.Int64Counter(
		"sandbox_rotation_restore_total",
		metric.WithDescription("Claims that replaced a sandbox gen the runway gate rotated (technical plan §35.3), by outcome: rotated (restored from the rotation's own snapshot); fell_back (the rotation's snapshot was not taken, and the sandbox was restored from the snapshot before it, with a persisted warning naming it); fresh (no snapshot to restore, or its restore refused or downgraded: spawned fresh). Counted once the claim has committed."),
		metric.WithUnit("{claim}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct sandbox_rotation_restore_total counter: %w", err)
	}

	freshLineage, err := meter.Int64Counter(
		"sandbox_fresh_lineage_total",
		metric.WithDescription("Claims that spawned a sandbox fresh in place of an earlier gen of a session that had a turn dispatched to one, and marked it a fresh lineage (technical plan §35.5): the agent there has neither its conversation nor any work that was not pushed, and the first turn sent to it carries a recap of the session's earlier turns. By cause: no_snapshot (nothing to restore or resume), rotation_no_snapshot (a rotation with no snapshot to restore), restore_refused (a restore refused on its snapshot's provenance or across the repository-hooks boundary, the snapshot cleared), restore_downgraded (a restore downgraded for a session that runs a container daemon, or a shadow session, the snapshot kept), stuck_respawn (a gen still starting, a slow restore among them, given up on), unrecapped_snapshot (a restore of a snapshot a fresh lineage minted before its recap reached it, carried when the gen it replaces still owes the recap, marked again otherwise, never announced), checkout_retired, hooks_retired, push_retired and runtime_retired (a fresh spawn in place of a gen the review checkout, the repository-hooks gate, the control-plane push gate or the runtime gate retired, whose own warning announced the loss, so the claim announces nothing and is never carried); and carried=true when the gen it replaced was itself a fresh lineage its recap never reached, whose mark it carries. So every announced loss is counted once with carried=false, under the cause that says where it was announced (unrecapped_snapshot, carried=false, is no new loss). Any other restore, a resume, a session's first spawn and a spawn before any turn was dispatched are never counted. Counted once the claim has committed; the line logged with each names both gens."),
		metric.WithUnit("{claim}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct sandbox_fresh_lineage_total counter: %w", err)
	}

	continuityRecap, err := meter.Int64Counter(
		"turn_continuity_recap_total",
		metric.WithDescription("The recap a fresh lineage owes (technical plan §35.5): the first turn sent to a sandbox spawned fresh in place of an earlier one opens with a report of the session's earlier turns, framed as an earlier instance's, for the agent to check against the repository. By outcome: attached (the whole recap, in a dispatch that committed); trimmed (attached, with an earlier turn left out or an excerpt cut, to fit the gen's prompt bound or the recap's own budget); no_room (not even the recap's frame fit the room the gen's prompt bound left: the turn was sent without it, and the next turn carries it, logged at WARN); delivered (the sandbox showed the prompt carrying it arrived -- its receipt, or an event of the turn -- and the gen's mark was cleared)."),
		metric.WithUnit("{recap}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct turn_continuity_recap_total counter: %w", err)
	}

	turnInterruption, err := meter.Int64Counter(
		"turn_interruption_total",
		metric.WithDescription("Turns in flight whose sandbox stopped under them (technical plan §35.4): the turn stays processing, nothing downstream is told, and it is sent again, as the same turn, to the sandbox that replaces the stopped one, with a context asking the agent to check what the earlier attempt left. By source: typed (the agent's execution_complete reported the stop), legacy_text (an older agent's cancellation text, compared whole), silent (the sandbox was declared dead at its terminal grace past its recorded lifetime deadline); and by reason, from the stopped gen's persisted deadline: sandbox_lifetime (known and passed) or sandbox_stopped (otherwise). At most one per turn and gen; counted once the interruption has committed."),
		metric.WithUnit("{interruption}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct turn_interruption_total counter: %w", err)
	}

	turnSandboxLost, err := meter.Int64Counter(
		"turn_sandbox_lost_total",
		metric.WithDescription("Sandbox gens declared dead at their terminal grace while a processing turn ran on them (technical plan §35.4), by the gen's recorded lifetime deadline at that moment: passed (recorded as an interruption, source silent, unless a person's stop flagged the turn or the gen's interruption was already recorded), ahead or unknown (ordinary turn recovery: the turn is sent again to the replacement with no warning and no interrupted-turn context). Counted once the grace's transaction has committed."),
		metric.WithUnit("{gen}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct turn_sandbox_lost_total counter: %w", err)
	}

	artifactEnd, err := meter.Int64Counter(
		"turn_artifact_end_total",
		metric.WithDescription("Turn ends decided against the artifact the turn was mandated to emit (technical plan §36.2), counted once the end has committed. By contract: verdict (a whole review attempt's verdict, or a follow-up's asking for it), answer (a narrowed review request's), step_outcome (a workflow step's outcome report, when its definition requires one), or unknown (the evidence could not be read); a decision about both a verdict and a step outcome counts under verdict. By outcome: reminded (a review completed with no verdict, or a mandated step's turn with no report, and one follow-up turn now asks for what is missing alone); backstopped (a follow-up ended without what it asked for, and was failed); reminder_dropped (a reminder was owed, but another open turn, a person's stop, the autonomy freeze, the session guard or a failed insert dropped it, and the turn was failed); answered (the artifact or the answer was posted); no_answer (a narrowed request ended without an answer: it stays completed and its requester is told); unreadable (the evidence could not be read, and the turn ended as its agent reported)."),
		metric.WithUnit("{turn}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct turn_artifact_end_total counter: %w", err)
	}

	turnEnd, err := meter.Int64Counter(
		"turn_end_total",
		metric.WithDescription("Turns that reached a terminal state (technical plan §51.3), counted once the end has committed, whatever ended them. By outcome: completed, failed, cancelled. By reason: none (completed); context_moved, spend_cap or no_progress (a queued turn given up on for a reason of its own, which never ran); otherwise the failure reason its end implies: failed (the agent reported a failure), timeout (the turn's deadline, or a turn the control plane gave up on once processing, such as a prompt that never reached its sandbox), cancelled (a person's stop, or an end the agent reports as cancelled), never_started (given up on before it reached a sandbox). By runtime: the runtime the turn was dispatched to (opencode, pi), none for a turn never dispatched, other for a name this release does not know. Never a provider's message."),
		metric.WithUnit("{turn}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct turn_end_total counter: %w", err)
	}

	turnSpend, err := meter.Float64Counter(
		"turn_spend_usd_total",
		metric.WithDescription("Priced spend of turns, in US dollars (technical plan §51.3): each priced step's cost as §25.15 records it, added once the step's first record has committed, so a step a reconnect replays counts once. By runtime (opencode, pi, none, other) and by model: the model the turn ran on when the runtime's catalogue lists it, unlisted otherwise. An unpriced step adds nothing here; it counts on turn_unpriced_steps_total."),
		metric.WithUnit("USD"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct turn_spend_usd_total counter: %w", err)
	}

	turnUnpricedSteps, err := meter.Int64Counter(
		"turn_unpriced_steps_total",
		metric.WithDescription("Steps recorded as unpriced (technical plan §25.15, §51.3): tokens with a cost of zero or none, what a model with no price here reports, never counted as $0 on turn_spend_usd_total. Counted once the step's first record has committed, by runtime (opencode, pi, none, other)."),
		metric.WithUnit("{step}"),
	)
	if err != nil {
		return opsMetrics{}, fmt.Errorf("sessionactor: construct turn_unpriced_steps_total counter: %w", err)
	}

	routerRatings, err := newRouterRatings(meter)
	if err != nil {
		return opsMetrics{}, err
	}

	return opsMetrics{
		routerRatings:         routerRatings,
		artifactEnd:           artifactEnd,
		turnEnd:               turnEnd,
		turnSpend:             turnSpend,
		turnUnpricedSteps:     turnUnpricedSteps,
		actorsLive:            actorsLive,
		hydrations:            hydrations,
		lockConnLost:          lockConnLost,
		spawnDuration:         spawnDuration,
		livenessGap:           livenessGap,
		watchdogActivation:    watchdogActivation,
		watchdogFalseAlarm:    watchdogFalseAlarm,
		falseFailure:          falseFailure,
		bootDuration:          bootDuration,
		hookRerunDuration:     hookRerunDuration,
		gitFetchDuration:      gitFetchDuration,
		gitCheckoutDuration:   gitCheckoutDuration,
		rolloutRefused:        rolloutRefused,
		repoEntitlementDenied: repoEntitlementDenied,
		bootEvidenceFallback:  bootEvidenceFallback,
		unknownTimerKind:      unknownTimerKind,
		promptResend:          promptResend,
		reviewCheckout:        reviewCheckout,
		snapshotRestore:       snapshotRestore,
		restoreConversation:   restoreConversation,
		runwayGate:            runwayGate,
		rotationRestore:       rotationRestore,
		freshLineage:          freshLineage,
		continuityRecap:       continuityRecap,
		turnInterruption:      turnInterruption,
		turnSandboxLost:       turnSandboxLost,
	}, nil
}

// recordReviewCheckout counts one step of a review turn's checkout, by
// outcome (one of the reviewCheckoutOutcome* values, reviewcheckout.go),
// once the transaction that decided it has committed, or the command's
// write has returned.
func (a *Actor) recordReviewCheckout(ctx context.Context, outcome string) {
	if a.opsMetrics.reviewCheckout == nil {
		return
	}
	a.opsMetrics.reviewCheckout.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome)))
}

// recordPromptResend counts one same-gen reconnect the prompt-receipt
// check answered without finding the receipt, by outcome (one of the
// promptResendOutcome* values, promptreceipt.go).
func (a *Actor) recordPromptResend(ctx context.Context, outcome string) {
	if a.opsMetrics.promptResend == nil {
		return
	}
	a.opsMetrics.promptResend.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome)))
}

// recordUnknownTimer counts one timer of a kind this binary does not know
// that handleUnknownTimer (timerfired.go) backed off or deleted, after the
// transaction that did it has committed.
func (a *Actor) recordUnknownTimer(ctx context.Context, action UnknownTimerAction) {
	if a.opsMetrics.unknownTimerKind == nil {
		return
	}
	a.opsMetrics.unknownTimerKind.Add(ctx, 1, metric.WithAttributes(attribute.String("action", action.String())))
}

// addActorsLive moves session_actors_live by delta.
func (m opsMetrics) addActorsLive(ctx context.Context, delta int64) {
	if m.actorsLive == nil || delta == 0 {
		return
	}
	m.actorsLive.Add(ctx, delta)
}

// recordHydration counts one hydration attempt under outcome.
func (m opsMetrics) recordHydration(ctx context.Context, outcome string) {
	if m.hydrations == nil {
		return
	}
	m.hydrations.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome)))
}

// recordLockConnLost counts one lost lock connection.
func (m opsMetrics) recordLockConnLost(ctx context.Context) {
	if m.lockConnLost == nil {
		return
	}
	m.lockConnLost.Add(ctx, 1)
}

// recordBootEvidenceFallback increments sandbox_boot_evidence_fallback_total
// -- handleSandboxEvent's (sandboxevent.go) one call site, once the
// transaction that accepted a null boot phase through §3.2's fallback has
// committed.
func (a *Actor) recordBootEvidenceFallback(ctx context.Context) {
	if a.opsMetrics.bootEvidenceFallback == nil {
		return
	}
	a.opsMetrics.bootEvidenceFallback.Add(ctx, 1)
}

// spawnDurationBuckets mirrors internal/app/imagebuild's own
// buildDurationBuckets Finding-4 reasoning (concentrate resolution where
// duration is actually expected to live, not the OTel SDK's own
// millisecond-oriented default boundaries), scaled to a real provider
// spawn/restore/resume call's own expected range: sub-second to a few
// seconds typically, up to platform.Timeouts.ProviderHTTPClientTimeout's
// own ceiling (5 minutes) for a genuinely slow cold start.
var spawnDurationBuckets = []float64{
	0.1, 0.25, 0.5, 1, 2, 3, 5, 7.5, 10, 15, 20, 30, 45, 60, 90, 120, 180, 300,
}

// livenessGapBuckets covers the full range EITHER budget in
// domain/sandbox.LivenessConfig can produce: SteadyHeartbeatBudget
// (default 90s) up through FirstConnectBudget (default 240s), plus
// headroom for a config override or a genuinely pathological gap.
var livenessGapBuckets = []float64{
	10, 20, 30, 45, 60, 90, 120, 180, 240, 300, 450, 600, 900,
}

// bootDurationBuckets is byte-for-byte the deleted internal/sandboxagent/
// boot/telemetry.go's own bootDurationBuckets (§33.3: "same names, same
// hand-tuned bucket slices"): a total boot sequence -- even a warm one --
// includes network-bound git operations (fetch/checkout) and service
// readiness polling on top of the hook itself, so it is never sub-second
// the way a single warm hook rerun can be; the low end starts at 1s, and
// the upper end reaches 900s (15min) to still usefully bucket a genuinely
// cold BootModeBuild image-build boot.
var bootDurationBuckets = []float64{
	1, 2, 3, 5, 7.5, 10, 15, 20, 30, 45, 60, 90, 120, 180, 300, 600, 900,
}

// hookRerunDurationBuckets is byte-for-byte the deleted internal/
// sandboxagent/boot/telemetry.go's own hookRerunDurationBuckets: this
// instrument's own unit is seconds, not the OTel SDK's usual implicit
// milliseconds, so the SDK's own default boundaries would lump every
// reasonably-healthy (sub-5-second) rerun into a single [0, 5) bucket --
// these concentrate resolution in the sub-5s/sub-30s range a warm rerun is
// expected to live in, while still keeping coarse upper buckets for a
// genuinely cold BootModeBuild/BootModeFresh setup.sh run.
var hookRerunDurationBuckets = []float64{
	0.1, 0.25, 0.5, 0.75, 1, 1.5, 2, 3, 4, 5, 7.5, 10, 15, 20, 30, 60, 120, 300, 600,
}

// gitFetchDurationBuckets is byte-for-byte the deleted internal/
// sandboxagent/gitclone/telemetry.go's own gitFetchDurationBuckets:
// concentrates resolution in the expected sub-single-digit-second range for
// a warm repo_image fetch, while still reaching GitFetchStepTimeout's own
// 90s ceiling.
var gitFetchDurationBuckets = []float64{
	0.1, 0.25, 0.5, 1, 2, 3, 5, 7.5, 10, 15, 20, 30, 45, 60, 90, 120,
}

// gitCheckoutDurationBuckets is byte-for-byte the deleted internal/
// sandboxagent/gitclone/telemetry.go's own gitCheckoutDurationBuckets:
// shifted slightly lower than gitFetchDurationBuckets -- checkoutBranch is
// a local-only git operation (no network round trip), so it is typically
// faster still.
var gitCheckoutDurationBuckets = []float64{
	0.05, 0.1, 0.25, 0.5, 1, 2, 3, 5, 7.5, 10, 15, 20, 30, 60,
}

// recordSpawnDuration records one real provider spawn/restore/resume
// call's own wall-clock duration -- executeSpawn/executeRestore/
// executeResume's (dispatch.go) one shared call site.
func (a *Actor) recordSpawnDuration(ctx context.Context, action string, seconds float64, failed bool) {
	if a.opsMetrics.spawnDuration == nil {
		// Defensive only: every real Actor is hydrated with a non-nil
		// opsMetrics (hydrate.go), but some tests construct an Actor
		// directly via a struct literal (mirroring commander/provider's
		// own documented "may be nil in tests" convention) without one.
		return
	}
	outcome := "success"
	if failed {
		outcome = "failure"
	}
	a.opsMetrics.spawnDuration.Record(ctx, seconds, metric.WithAttributes(
		attribute.String("action", action),
		attribute.String("outcome", outcome),
	))
}

// recordWatchdogActivation increments watchdog_activation_total and
// records gap into sandbox_liveness_gap_seconds, both tagged by watchdog
// -- transitionSandboxToSuspect's (timerfired.go) one shared call site,
// skipped entirely when watchdog == "" (recordSpawnFailure's own
// non-watchdog path -- see watchdogKind's own doc comment).
func (a *Actor) recordWatchdogActivation(ctx context.Context, watchdog watchdogKind, gap float64) {
	if watchdog == "" || a.opsMetrics.watchdogActivation == nil {
		return
	}
	attrs := metric.WithAttributes(attribute.String("watchdog", string(watchdog)))
	a.opsMetrics.watchdogActivation.Add(ctx, 1, attrs)
	if a.opsMetrics.livenessGap != nil {
		a.opsMetrics.livenessGap.Record(ctx, gap, attrs)
	}
}

// recordWatchdogFalseAlarm increments watchdog_false_alarm_total, tagged
// by recoveredFrom (the sandbox's own pre_suspect_status) --
// handleSandboxEvent's (sandboxevent.go) own Suspect-recovery-during-grace
// success branch is this method's one call site.
func (a *Actor) recordWatchdogFalseAlarm(ctx context.Context, recoveredFrom string) {
	if a.opsMetrics.watchdogFalseAlarm == nil {
		return
	}
	a.opsMetrics.watchdogFalseAlarm.Add(ctx, 1, metric.WithAttributes(
		attribute.String("recovered_from", recoveredFrom),
	))
}

// recordFalseFailure increments turn_false_failure_total --
// recordFalseFailureIfApplicable's (pushpr.go) one call site, once it has
// already confirmed the session's own currently-derived state is Failed
// with failure_reason=timeout.
func (a *Actor) recordFalseFailure(ctx context.Context) {
	if a.opsMetrics.falseFailure == nil {
		return
	}
	a.opsMetrics.falseFailure.Add(ctx, 1)
}

// recordRolloutRefusal increments session_rollout_refused_total, tagged
// by spawnSource -- refuseIfRolloutUnenrolled's and
// rolloutRefusalForDispatch's own two call sites (dispatch.go), the
// dispatch-time half of §32's "fail-closed, twice" pair (Finding 4, Phase
// 6 audit). Callers must gate this on a GENUINE policy refusal
// themselves -- mirroring httpapi.recordRolloutRefusal's own identical
// contract (rolloutgate.go) exactly, never called at all for a refusal a
// transient repo_settings read error caused, since counting that here
// would make this metric lie to an operator about how many repos are
// actually being kept out by the cohort gate, the SAME reasoning
// checkRolloutGate's own doc comment already states in full.
func (a *Actor) recordRolloutRefusal(ctx context.Context, spawnSource string) {
	if a.opsMetrics.rolloutRefused == nil {
		return
	}
	a.opsMetrics.rolloutRefused.Add(ctx, 1, metric.WithAttributes(
		attribute.String("spawn_source", spawnSource),
	))
}

// recordRepoEntitlementRevoked increments session_repo_entitlement_denied_total
// with reason "revoked", tagged by spawnSource and stage -- the
// repoEntitlementStage constants of its four call sites (repoentitlement.go):
// refuseIfRepoRevoked (spawn), revocationRefusalForDispatch (dispatch),
// refuseResendIfRepoRevoked (resend) and autoRetriggerRepoRevoked
// (auto_retrigger), each only for a revocation actually read, never for a
// read that failed.
func (a *Actor) recordRepoEntitlementRevoked(ctx context.Context, spawnSource, stage string) {
	if a.opsMetrics.repoEntitlementDenied == nil {
		return
	}
	a.opsMetrics.repoEntitlementDenied.Add(ctx, 1, metric.WithAttributes(
		attribute.String("spawn_source", spawnSource),
		attribute.String("reason", "revoked"),
		attribute.String("stage", stage),
	))
}
