// This file (dispatch.go) implements handleEnsureDispatched (§9.3,
// "e2e happy path", design decision 3) -- the spawn/dispatch orchestration
// this whole file is built around. Every actual DECISION is made by an
// already-built, already-tested pure domain function
// (internal/domain/sandbox.EvaluateCircuitBreaker/EvaluateSpawnDecision,
// internal/domain/turn.NextToDispatch/Transition) -- this file's own job
// is reading fresh state, calling the right decision function, and
// writing the result back, exactly like timerfired.go's own top comment
// describes for the 5 named timers.
//
// # Sequencing (do not collapse into one transaction)
//
// The spawn branch is deliberately split into THREE steps, never one big
// transact: (1) a transact that reads fresh state, evaluates the circuit
// breaker and spawn decision, and -- if the decision is Spawn -- mints a
// token, upserts the sandboxes row (gen bump, status='spawning',
// token_hash), arms connecting_deadline, and commits; (2) OUTSIDE any
// transaction, the real (possibly slow, network-bound) SandboxProvider.
// CreateSandbox call; (3) a SECOND transact that records the outcome
// (provider_id + a Spawning->Connecting transition on success; circuit-
// breaker bookkeeping + a Suspect transition on a permanent failure; a
// no-op log on a transient one). A real network call must never hold a
// Postgres transaction open -- see actor.go's own transact doc comment
// for why every write in this package already goes through a fresh
// pool connection, never the replica's lock connection.
//
// The dispatch branch (a Ready/Suspect sandbox with a Pending turn ready
// to go) is, as of this fix, split the SAME three-step way as the spawn
// branch above -- it used to run entirely inside ONE transact, on the
// theory that SandboxCommander.SendCommand is "a single bounded WS frame
// write, not a slow external API call" and therefore safe to make while
// holding the transact's own FOR UPDATE lock on the session row. An
// adversarial review proved that reasoning wrong empirically: a
// deliberately-3s-delayed SendCommand blocked a concurrent
// `actor_epoch = actor_epoch + 1` UPDATE against the same row for
// essentially the whole 3s -- i.e. a slow-but-alive sandbox connection
// (bounded only by platform.Timeouts.SandboxCommandSendTimeout, currently
// 10s) could delay a legitimate second-pod takeover (BumpActorEpoch,
// hydrate.go) by up to that long. So the dispatch branch now follows
// exactly the same shape: (1) a transact that transitions the turn
// Pending->Dispatched->Processing and arms turn_deadline, and commits;
// (2) OUTSIDE any transaction, the real SandboxCommander.SendCommand call;
// (3) on failure (including ports.ErrNoLiveSandboxConnection), a SECOND,
// small transact fails the turn. Unlike the spawn branch, there is no
// reverse edge to fall back to on failure here: domain/turn's transition
// table has no Processing->Pending edge (and internal/domain/turn/state.go
// is off-limits this Step, so none is added) -- the turn is already
// committed Processing by the time SendCommand is attempted, so a send
// failure moves it forward, to Failed, via the exact same
// "fails-with-reason + synthetic execution_complete" machinery
// handleTurnDeadlineTimer (timerfired.go) already uses for a turn_deadline
// expiry (see failDispatchedTurn's own doc comment for exactly why that
// specific existing edge, not a different one, is reused here).
//
// The resume branch (§3.2, "resume") originally needed a genuinely
// different shape from spawn/restore above: sandbox.TriggerResume used to
// go STRAIGHT from Stopped/Stale to Connecting, with no interim
// "Spawning"-like state to write before calling the provider the way
// planFreshSpawn/planRestore write spawning/gen/token first. An
// adversarial review found a real, empirically-reproduced concurrency bug
// in that shape: two DIFFERENT actor instances for the SAME session (a
// legitimate stale-epoch/pod-handover takeover -- the exact same race
// executeSpawn/executeRestore already handle correctly for their OWN
// outcome-recording step) could both read the same Stopped/Stale row,
// both have EvaluateSpawnDecision return SpawnActionResume, and BOTH call
// ResumeSandbox for the identical provider object before either call
// returned -- nothing marked the row as "a resume attempt is already in
// flight" the way Spawning already does for spawn/restore.
//
// The fix (this Step's own follow-up) gives resume the SAME two-step
// shape spawn/restore already have: sandbox.TriggerResume (state.go) now
// lands in Spawning, not Connecting -- an interim "claimed, in flight"
// marker exactly like a fresh spawn's own first step -- reusing
// Spawning's own already-correct EvaluateSpawnDecision no-op guard for
// free to close the race. A new sandbox.TriggerResumeAck is the second
// step, applied once ResumeSandbox actually returns success: Spawning ->
// Connecting. So the resume branch is now genuinely a third instance of
// the SAME shape spawn/restore already use, not a special case: (1)
// tryPlanSpawn's own transact validates the (from, trigger, gen) edge via
// sandbox.Transition and writes the interim claim (planResume, reusing
// the SAME UpsertSandboxForSpawn upsert planFreshSpawn/planRestore
// already share -- its own hardcoded status='spawning' now genuinely
// matches the Transition-validated target for resume too, not merely a
// coincidence self-corrected one write later), mints a fresh token/gen
// (sandbox tokens are hashed at rest, one per gen, per §5.2 -- paraphrased,
// not verbatim -- applying to a resume's own gen bump exactly as it does
// to a spawn/restore's), and arms TimerConnectingDeadline, all before
// this transact commits; (2) OUTSIDE any transaction,
// SandboxProvider.ResumeSandbox is called against the EXISTING provider
// object (never a new one -- ResumeSandbox's own port signature returns
// only an error, so there is no new ref to record); (3) a second, fresh
// transact (recordResumeOutcome) records the outcome: on success,
// Spawning -> Connecting via TriggerResumeAck, deliberately never calling
// UpdateProviderID (the provider object never changed); on failure,
// recordSpawnFailure is reused UNCHANGED -- a permanent resume failure
// now behaves identically to a permanent spawn/restore failure (same
// circuit-breaker increment, same transitionSandboxToSuspect path), since
// it now has the exact same interim Spawning write to transition out of
// that a permanent spawn/restore failure already does. See
// planResume/executeResume/recordResumeOutcome's own doc comments below
// for the full detail, and this Step's own PR description for the
// honest, deliberately-deferred gap this still leaves open (unrelated to,
// and not fixed by, this concurrency fix): ResumeSandbox's own port
// signature (§4.1) has no CreateSpec/SESSION_CONFIG delivery channel, so
// there is still no way for the control plane to actually deliver this
// freshly minted token/gen to the already-running provider instance today
// -- left for a future RWX-based mechanism to resolve for real.

package sessionactor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/workflowengine"
	"github.com/narvidev/narvi/internal/domain/continuity"
	"github.com/narvidev/narvi/internal/domain/environment"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/domain/reviewcheck"
	"github.com/narvidev/narvi/internal/domain/rollout"
	"github.com/narvidev/narvi/internal/domain/sandbox"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/platform"
)

// defaultBaseImage is the base image an Actor boots when its Registry was
// given none (Actor.baseImage): platform.DefaultSandboxBaseImage, the
// placeholder tag NARVI_SANDBOX_BASE_IMAGE defaults to. Production always
// passes the configured reference (RegistryOptions.SandboxBaseImage), so
// this fallback serves the tests and callers that never configure one.
//
// The base image is the CreateSpec.Image every spawn/restore starts from
// and falls back to whenever no real, ready, matching built image exists
// for its own fingerprint (§10 Phase 2: "always fall back to base image
// on any miss -- never block a session"); dispatch.go/imageresolve.go's
// resolveAndSetImage leaves it untouched on any miss. It doubles as
// ports.ImageSpec.Base for every fingerprint this control plane computes
// (domain/imagebuild.Fingerprint's first argument) and for the background
// builder's own BuildImage calls (internal/app/imagebuild, through the
// image_builds row's base). Its build definition is
// deploy/sandbox-image/Dockerfile (§27.7); publishing what it builds is
// the deployment's, which names the result by digest
// (name@sha256:...) so every gen booted from it can report that digest
// (technical plan §5.3, stateImageDigest).
const defaultBaseImage = platform.DefaultSandboxBaseImage

// scmCommitName/scmCommitEmail are the currently-unused-anywhere-in-git
// placeholder git author identity values §7's own gap already
// documented (cmd/sandbox-agent's commandHandler never actually invokes
// git commit itself -- OpenCode's own tooling does, configured with
// whatever scmName/scmEmail this Prompt carries). Real per-user git
// identity (attributing a commit to the actual prompting human) is
// explicitly out of scope for this Step too -- these two constants just
// keep the required wire fields non-empty.
const (
	scmCommitName  = "narvi-agent"
	scmCommitEmail = "agent@narvi.dev"
)

// hashSandboxToken mirrors internal/adapters/inbound/wshub.
// HashSandboxToken's algorithm exactly (SHA-256, unsalted, hex-encoded --
// a sandbox token is a high-entropy, server-generated secret, not a
// low-entropy human password, so the salted-slow-hash rationale for
// passwords does not apply). Duplicated here, rather than calling wshub's
// own exported function, because internal/adapters/inbound/wshub already
// imports internal/app/sessionactor (wshub.NewSandboxHandler takes a
// *sessionactor.Registry) -- importing wshub from here would create an
// import cycle, and app/sessionactor must never import
// internal/adapters/* regardless (internal/app/ports/doc.go's own
// import-direction rule), so this small duplication is correct, not
// merely expedient.
func hashSandboxToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// spawnPlan is what planDispatch's own transact hands back to
// handleEnsureDispatched when (and only when) the spawn branch decided to
// actually spawn, restore, OR resume -- the real provider call itself
// happens OUTSIDE that transact, in executeSpawn/executeRestore/
// executeResume, using exactly this plan.
//
// §3.2's own concurrency fix folds resume into this SAME type (see the
// resume/providerObjectID fields below) rather than keeping the separate
// resumePlan type this Step originally introduced: now that
// sandbox.TriggerResume's own first-step target is Spawning (state.go),
// resume's own write genuinely IS the same "commit an interim claim
// inside tryPlanSpawn's transact, then call the provider outside any
// transaction" shape spawn/restore already have -- planDispatch's own
// two-plan return shape (spawnPlan, dispatchPlan) is restored to exactly
// what it was before resume needed a third, structurally-different plan
// type at all.
type spawnPlan struct {
	gen  int
	spec ports.CreateSpec

	// restore is true when this plan is a Stopped/Failed/Stale ->
	// Spawning RESTORE (§3.2: "stopped|stale + snapshot -> restore (new
	// gen)"), as opposed to a plain fresh spawn (§3.2, "snapshots &
	// restore", design decision 6). handleEnsureDispatched dispatches
	// restore==true to executeRestore instead of executeSpawn. Mutually
	// exclusive with resume (below) -- EvaluateSpawnDecision's own
	// priority ordering (spawndecision.go, untouched by this fix) never
	// returns both kinds for the same call. planDispatch's own two-plan
	// return shape (§9.3) is deliberately unchanged by this addition --
	// a restore decision is still exactly branch (a) ("no live sandbox,
	// needs [re]spawning") planDispatch already recognizes, just
	// restoring from a snapshot instead of creating fresh.
	restore bool
	// snapshotID is set only when restore is true: the snapshot to
	// restore from (ports.SnapshotID(action.SnapshotImageID)).
	snapshotID ports.SnapshotID

	// resume is true when this plan is a Stopped/Stale -> Spawning
	// interim claim for a persistent RESUME of an existing provider
	// sandbox object (§3.2, "resume") -- reusing the SAME two-step
	// shape restore/spawn already have, now that TriggerResume's own
	// target is Spawning rather than a special one-step jump straight to
	// Connecting. handleEnsureDispatched dispatches resume==true to
	// executeResume instead of executeSpawn/executeRestore.
	resume bool
	// providerObjectID is set only when resume is true: the SAME
	// provider sandbox instance being resumed (action.ProviderObjectID
	// from EvaluateSpawnDecision) -- never a new one, unlike spec/
	// snapshotID above, which ask the provider to CREATE one.
	// executeResume calls ResumeSandbox with this id directly; spec is
	// left at its zero value on a resume plan and never read by
	// executeResume, since ResumeSandbox's own port signature (§4.1)
	// takes no CreateSpec at all.
	providerObjectID string

	// createdBy is sessionRow.CreatedBy (§8.5, "image builds") --
	// populated only on a fresh-spawn or restore plan (planFreshSpawn/
	// planRestore both already have sessionRow in scope); left at its zero
	// value on a resume plan, which never needs it (resolveAndSetImage,
	// imageresolve.go, is never called for resume -- see
	// handleEnsureDispatched below). Threaded through here rather than
	// re-fetching sessionRow a second time in resolveAndSetImage, which
	// runs AFTER this plan's own transact has already committed and
	// returned.
	createdBy pgtype.UUID

	// environmentID is sessionRow.EnvironmentID (§14.3, "mocking +
	// contract drift") -- populated in BOTH planFreshSpawn and planRestore,
	// mirroring createdBy's own identical population exactly (same
	// reasoning: both already have sessionRow in scope; a resume plan does
	// not, and does not need it -- checkContractDrift, contractdrift.go, is
	// never called for resume, same as resolveAndSetImage). Invalid
	// (pgtype.UUID{}.Valid == false) for an ordinary, unscoped session --
	// checkContractDrift's own first early-return checks exactly this.
	environmentID pgtype.UUID

	// lifetime is the deadline a spawn or restore claim stamped on its new
	// gen (technical plan §35.2), set by planFreshSpawn and planRestore
	// from the row their upsert returned, and nil on a resume plan, whose
	// upsert carries a deadline rather than stamping one. executePlans logs
	// it, so the line is written only once the claim has committed: a
	// claim that rolls back after the upsert -- a later read, write or the
	// commit itself failing -- never names a gen or a deadline that was not
	// persisted.
	lifetime *lifetimeStamp

	// restoreDecision is the decision tryPlanSpawn made on the snapshot's
	// recorded provenance (technical plan §35.5b, snapshotrestore.go) when
	// the spawn decision was a restore: on a restore plan, the restore it
	// let through; on a fresh-spawn plan, the restore it refused. nil when
	// no such decision was made. executePlans logs and counts it once the
	// claim has committed (logSnapshotRestore).
	restoreDecision *snapshotRestoreDecision

	// restoreConversation is how the conversation the restored snapshot
	// was minted under compares with the one the session's prompts named
	// when the claim began (technical plan §35.5,
	// classifyRestoreConversation), and whether the claim then made them
	// name the snapshot's (reseatRestoredConversation), set on every
	// restore plan and nil on every other. executePlans logs and counts it
	// once the claim has committed (logRestoreConversation).
	restoreConversation *restoreConversationCheck

	// rotation is what this claim did for a gen the runway gate rotated
	// (technical plan §35.3, runway.go): restored the rotation's own
	// snapshot, fell back to the one before it, or spawned fresh. nil when
	// the gen it replaces was not rotating. executePlans logs and counts it
	// once the claim has committed (logRotationRestore).
	rotation *rotationOutcome

	// lineage is what a fresh-spawn or restore claim decided about the
	// fresh lineage (technical plan §35.5, continuity.go): whether it marked
	// its gen, why, and whether the mark was carried over -- a restore marks
	// only when its snapshot was minted before its recap arrived.
	// nil on a resume plan. executePlans logs and counts it once the claim
	// has committed (logFreshLineage).
	lineage *freshLineageNote
}

// dispatchPlan is what planDispatch's own transact hands back to
// handleEnsureDispatched when (and only when) the dispatch branch decided
// to actually dispatch a Pending turn to an already-live sandbox -- the
// real SandboxCommander.SendCommand call itself happens OUTSIDE that
// transact, in executeDispatch, using exactly this plan. By the time this
// is returned, the turn has already been committed Pending->Dispatched->
// Processing (tryPlanDispatch) or was already Processing to begin with
// (tryPlanReenqueue) and turn_deadline is already armed -- see this file's
// own top comment for why.
type dispatchPlan struct {
	turnID  pgtype.UUID
	payload json.RawMessage

	// sessionRow is the SAME sqlcgen.Session row tryPlanDispatch/
	// tryPlanReenqueue's own caller already loaded inside planDispatch's
	// transact -- threaded through here, rather than re-queried a second
	// time, mirroring spawnPlan's own createdBy/environmentID precedent
	// (its own doc comment: "Threaded through here rather than re-fetching
	// sessionRow a second time"). §10's own turn-dispatch-time rollout
	// re-check (executeDispatch, below) is why this field exists: it needs
	// sessionRow.Repos to resolve admission, and it runs OUTSIDE any
	// transaction, after this plan's own transact has already committed
	// and returned.
	sessionRow sqlcgen.Session

	// frameBound is the largest prompt frame the gen this plan writes to
	// reads (promptFrameBound, framebound.go), computed in the same
	// transaction from the same sandbox row the payload was built for:
	// executeDispatch and executeReceiptResend measure payload against it.
	// Zero reads as platform.DefaultFrameReadLimitBytes
	// (dispatchPlan.promptFrameBound).
	frameBound int

	// receiptResend is non-nil only on the plan of technical plan §3.3's
	// prompt-receipt check of a same-gen reconnect (tryPlanReceiptResend,
	// promptreceipt.go): executeDispatch hands it to executeReceiptResend,
	// which sends payload only for turn.PromptResendSend and never fails the
	// turn. payload is nil for the other two outcomes.
	receiptResend *receiptResendPlan

	// checkout, checkoutRetire and checkoutFailure are a review turn's
	// checkout (technical plan §21.1, reviewcheckout.go), at most one set,
	// and payload nil with each: a checkout command the evaluation recorded,
	// which executeDispatch sends (executeCheckout); a gen it retired,
	// whose provider object handleEnsureDispatched stops before it
	// evaluates again; or the failure of a turn re-sent to a new gen whose
	// checkout was refused, which executeDispatch fails forward.
	checkout        *checkoutPlan
	checkoutRetire  *retiredGen
	checkoutFailure *dispatchFailure

	// rotationSnapshot and rotationRetire are the runway gate's (technical
	// plan §35.3, runway.go), at most one set, payload nil with each, and
	// the turn left as it was: the snapshot command of a rotation the
	// evaluation started, which handleEnsureDispatched sends; or a gen the
	// evaluation retired, which it sends `shutdown` and stops before it
	// evaluates again.
	rotationSnapshot *rotationSnapshotPlan
	rotationRetire   *rotationRetirement

	// recap is what the dispatch did about the continuity recap a fresh
	// lineage owes (technical plan §35.5, continuity.go): attached, trimmed
	// to fit, or left out for want of room. nil when the gen owed none.
	// executePlans logs and counts it once the dispatch has committed
	// (logContinuityRecap).
	recap *recapNote
}

// handleEnsureDispatched implements the EnsureDispatched command
// (§9.3): read fresh state, decide whether to spawn,
// resume, or restore a sandbox, or dispatch a pending turn (or do nothing
// this round), and act. Resume (§3.2) added alongside spawn/restore;
// spawn.resume is checked before spawn.restore since both are carried on
// the SAME spawnPlan type (its own doc comment above explains why) and
// are mutually exclusive by construction.
//
// §8.5 ("image builds") adds resolveAndSetImage on the spawn/restore
// branches ONLY (never resume, which has no CreateSpec at all -- see
// planResume's own doc comment) -- called here, AFTER planDispatch's own
// transact has already committed and returned, exactly like executeSpawn/
// executeRestore's own real provider call already runs OUTSIDE any
// transaction (this file's own top "# Sequencing" comment): resolving a
// fingerprint is ANOTHER network-bound step (a GitHub API call per repo,
// plus a Postgres read), inserted into that SAME outside-any-transaction
// zone, immediately before the provider is ever called -- never inside
// planDispatch's own transact. See imageresolve.go's own doc comment for
// the full "never block a spawn" design.
//
// §14.3 ("mocking + contract drift", §14.3) adds checkContractDrift
// immediately alongside resolveAndSetImage, on the SAME spawn/restore
// branches, at the SAME hook point, for the SAME reason: it is ALSO
// network-bound (a GitHub API call per repo, plus a Postgres read/best-
// effort upsert), scoped to mock-configured Environments only (its own
// first real check, contractdrift.go), and must never block a spawn --
// see that file's own doc comment for the full design. Order between the
// two calls does not matter functionally (each only reads plan.spec/
// plan.createdBy/plan.environmentID and mutates its own disjoint state),
// but they are kept adjacent here since they share this exact hook point
// for the exact same structural reason.
//
// Technical plan §24.9 adds a read before each evaluation, outside any
// transaction for the same reason: preReadReviewContext compares the
// recorded context of the turn the evaluation is about to pick -- a review
// attempt the automatic re-review or a person's request asked for, that
// waited behind another turn -- with its pull request's live one, and
// planDispatch applies the answer (reviewcontextcheck.go). When that turn's context moved,
// planDispatch ends it without running it and commits, and the next turn
// is evaluated at once, with a read of its own: each such round ends a
// pending turn, so the loop ends.
//
// A review turn's checkout (technical plan §21.1, reviewcheckout.go) that
// retires its sandbox's gen evaluates again too, once the gen's provider
// object is stopped: the next evaluation finds the sandbox dead and spawns
// a fresh one, so it runs once.
//
// So does the runway gate (technical plan §35.3, runway.go): a gen it
// retired is sent `shutdown` and its provider object stopped, and the next
// evaluation restores or spawns its replacement; a snapshot it gave up
// left the sandbox ready, and the next evaluation dispatches to it. A
// rotation it started is sent its snapshot command, and the turn waits; a
// command that cannot be sent reverts the sandbox to ready, and the next
// evaluation retires the gen. Each of these moves the sandbox out of the
// state that decided it, so the loop ends.
func (a *Actor) handleEnsureDispatched(ctx context.Context) error {
	for {
		check := a.preReadReviewContext(ctx)
		spawn, dispatch, deleted, repick, err := a.planDispatch(ctx, check)
		if err != nil {
			a.discardRouting()
			a.backOffDispatchTimer(ctx, err, deleted)
			return err
		}
		// Technical plan §50.4: the model router's consideration of the
		// session's first turn, made in the evaluation that just committed;
		// its rating starts now, while the sandbox boots (modelrouter.go).
		a.settleRouting(ctx)
		if repick {
			continue
		}
		if dispatch != nil && dispatch.checkoutRetire != nil {
			a.stopSandboxOfRetiredGen(ctx, *dispatch.checkoutRetire)
			continue
		}
		if dispatch != nil && dispatch.rotationRetire != nil {
			a.finishRotationRetirement(ctx, *dispatch.rotationRetire)
			continue
		}
		if dispatch != nil && dispatch.rotationSnapshot != nil {
			if a.sendRotationSnapshot(ctx, *dispatch.rotationSnapshot) {
				return nil
			}
			continue
		}
		return a.executePlans(ctx, spawn, dispatch, deleted)
	}
}

// executePlans performs what one committed evaluation decided, outside any
// transaction (handleEnsureDispatched): the provider call of a spawn,
// restore or resume, or the send of a dispatch.
func (a *Actor) executePlans(ctx context.Context, spawn *spawnPlan, dispatch *dispatchPlan, deleted sqlcgen.DeleteSessionDispatchTimerRow) error {
	if spawn != nil {
		a.logLifetimeDeadline(spawn)
		a.logSnapshotRestore(ctx, spawn)
		a.logRestoreConversation(ctx, spawn)
		a.logRotationRestore(ctx, spawn)
		a.logFreshLineage(ctx, spawn)
	}
	if dispatch != nil {
		a.logContinuityRecap(ctx, dispatch.recap)
	}
	switch {
	case spawn != nil && spawn.resume:
		return a.executeResume(ctx, spawn)
	case spawn != nil && spawn.restore:
		a.resolveAndSetImage(ctx, spawn)
		a.checkContractDrift(ctx, spawn)
		return a.executeRestore(ctx, spawn)
	case spawn != nil:
		a.resolveAndSetImage(ctx, spawn)
		a.checkContractDrift(ctx, spawn)
		return a.executeSpawn(ctx, spawn)
	case dispatch != nil:
		return a.executeDispatch(ctx, dispatch, deleted.CreatedAt)
	default:
		// Nothing to do this round: no pending turn, branch (c)'s no-op,
		// or a defensive skip (nil provider/commander) inside one of the
		// try* helpers below.
		return nil
	}
}

// backOffDispatchTimer runs after a dispatch evaluation that failed
// (technical plan §2): planDispatch's transaction rolled back, the
// dispatch timer's delete with it, and the pump's claim alone would bring
// the timer back every TimerClaimDuration for as long as the failure
// lasts, each delivery waking the actor so it never idles out. So, in a
// transaction of its own, the timer's fires_at moves to the database's
// now plus its age since its first arm, held between DispatchRetryBackoff
// and DispatchRetryBackoffMax: the delay doubles with each failed
// delivery, the claim cadence is never the retry cadence, and once the
// delay passes ActorIdleTTL the actor can idle out between two tries.
// armed_at is not moved -- a backoff is not an arm -- and a session with
// no dispatch timer gets none. A stale actor (ErrStaleEpoch), or one whose
// context is done, writes nothing: its successor has the timer. A failure
// here is logged; the claim window still bounds the next try.
//
// deleted is the dispatch timer the failed evaluation deleted
// (planDispatch), which its rollback restored; its armed_at is invalid
// when the session had none, and then nothing is backed off. The write
// holds only while the row still carries that armed_at: a turn created
// between the rollback and this transaction -- a writer queued on the
// session-row lock behind the evaluation gets it first -- re-arms the
// timer due at once and moves armed_at, and its re-arm wins.
func (a *Actor) backOffDispatchTimer(ctx context.Context, cause error, deleted sqlcgen.DeleteSessionDispatchTimerRow) {
	if !deleted.ArmedAt.Valid || errors.Is(cause, ErrStaleEpoch) || ctx.Err() != nil {
		return
	}
	var moved int64
	err := a.transact(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		moved, err = a.stores.timer.WithTx(tx).BackOffDispatch(ctx, sqlcgen.BackOffSessionDispatchTimerParams{
			SessionID:   a.sessionID,
			ArmedAt:     deleted.ArmedAt,
			Since:       deleted.CreatedAt,
			BaseSeconds: a.timeouts.DispatchRetryBackoff.Seconds(),
			MaxSeconds:  a.timeouts.DispatchRetryBackoffMax.Seconds(),
		})
		return err
	})
	if err != nil {
		a.logger.Warn("sessionactor: back off the dispatch timer after a failed evaluation failed", "error", err, "cause", cause)
		return
	}
	if moved > 0 {
		a.logger.Warn("sessionactor: dispatch evaluation failed; dispatch timer backed off", "cause", cause)
	}
}

// planDispatch runs the ENTIRE read-fresh-state-and-decide step inside one
// transact (§2's own epoch-fencing discipline: every read that a write
// decision depends on must be fenced the same way the write itself is).
// Returns a non-nil *spawnPlan or *dispatchPlan (never both) only when the
// corresponding branch decided to act and its own "commit state" half has
// already committed (a resume's own interim Spawning claim, exactly like
// a fresh spawn/restore's, per this file's own top comment) -- the caller
// (handleEnsureDispatched) then performs the actual network call
// (CreateSandbox / RestoreFromSnapshot / ResumeSandbox / SendCommand
// respectively) outside any transaction.
//
// deleted is the session's dispatch timer this evaluation deleted -- its
// armed_at and created_at, both invalid when it had none -- returned even
// with an error, when the rollback has restored that timer, so
// handleEnsureDispatched backs off only the row this evaluation read, and
// a prompt that is then never delivered carries that row's first arm on
// (executeDispatch).
//
// check is the context check's pre-read for the turn this evaluation is
// about to pick (technical plan §24.9, preReadReviewContext), nil when it
// read none. A turn the check applies to is dispatched only on an answer
// for that very turn (applyReviewContextCheck); repick is true when that
// answer ended it context_moved, in this transaction, which then commits,
// and the caller evaluates the next turn at once. It is true too when the
// runway gate gave up a snapshot that never reported (runway.go): the
// sandbox is ready again, and the caller evaluates again at once.
func (a *Actor) planDispatch(ctx context.Context, check *reviewContextCheck) (*spawnPlan, *dispatchPlan, sqlcgen.DeleteSessionDispatchTimerRow, bool, error) {
	var spawn *spawnPlan
	var dispatch *dispatchPlan
	var deleted sqlcgen.DeleteSessionDispatchTimerRow
	var repick bool
	// checkoutCounted is the review_checkout_total outcome a review turn's
	// checkout decided in this evaluation (reviewcheckout.go), counted only
	// once the evaluation has committed.
	var checkoutCounted string
	// gate is the runway gate's decision in this evaluation (runway.go),
	// logged and counted only once the evaluation has committed.
	var gate *runwayNote
	// hold is how long the session's first turn waits for the model
	// router's decision in enforcing (modelrouter.go's routerHold), the
	// actor's deadline armed for it only once the evaluation has committed.
	var hold *time.Duration

	err := a.transact(ctx, func(ctx context.Context, tx pgx.Tx) error {
		now := time.Now()
		repick = false
		spawn, dispatch, checkoutCounted, gate, hold = nil, nil, "", nil, nil

		// The durable dispatch trigger (technical plan §2, §3.3): the
		// transaction that created a turn armed the dispatch timer, and
		// this evaluation is what it stands for, whatever asked for it --
		// the post-commit trigger, the timer itself, a sandbox frame, a
		// turn's end. Deleted under the actor-epoch lock transact took,
		// which every transaction that creates a turn on an existing
		// session takes too: a turn committed before that lock is read
		// below, and one committed after it re-arms the timer after this
		// delete, so it survives for the next round. Deleted first, so a
		// turn this same transaction inserted later would re-arm it too
		// (none does today). A rolled-back evaluation keeps it, and
		// handleEnsureDispatched backs it off; a spawn refused on policy
		// ends the turns it was for and commits (endTurnsOnSpawnRefusal).
		deleted = sqlcgen.DeleteSessionDispatchTimerRow{}
		row, err := a.stores.timer.WithTx(tx).DeleteDispatch(ctx, a.sessionID)
		if err != nil {
			return fmt.Errorf("sessionactor: delete the dispatch timer: %w", err)
		}
		deleted = row

		sessionRow, err := a.stores.session.WithTx(tx).Get(ctx, a.sessionID)
		if err != nil {
			return fmt.Errorf("sessionactor: get session: %w", err)
		}

		sandboxRow, sbErr := a.stores.sandbox.WithTx(tx).Get(ctx, a.sessionID)
		hasSandbox := true
		if sbErr != nil {
			if !errors.Is(sbErr, pgx.ErrNoRows) {
				return fmt.Errorf("sessionactor: get sandbox: %w", sbErr)
			}
			hasSandbox = false
		}

		turns, err := a.stores.turn.WithTx(tx).ListForSession(ctx, a.sessionID)
		if err != nil {
			return fmt.Errorf("sessionactor: list turns: %w", err)
		}

		// Technical plan §3.3's stop, the dispatch gate: a pending turn a
		// person's stop flagged is cancelled here instead of dispatched.
		// The stop timer cancels it too, but a dispatch can run first --
		// a turn ending, a sandbox turning ready -- and must not start work
		// the person asked to stop. The gate keys on the flag alone, never
		// on anything else about the session (a newer plan, say). Turns
		// created after the request carry no flag and dispatch normally.
		// Only pending turns reach this gate, so none of them was in
		// flight: the sandbox has nothing to retire here.
		if flagged := stopFlaggedPendingTurnIDs(turns); len(flagged) > 0 {
			if _, err := a.cancelStoppedTurns(ctx, tx, sessionRow, flagged, now); err != nil {
				return err
			}
			if turns, err = a.stores.turn.WithTx(tx).ListForSession(ctx, a.sessionID); err != nil {
				return fmt.Errorf("sessionactor: list turns: %w", err)
			}
		}

		// NextToDispatch already encodes "no in-flight turn AND a Pending
		// turn exists" -- both branches (a) and (b) below need exactly
		// that same predicate, just gated on a different sandbox-status
		// condition.
		entries := toQueueEntries(turns)
		pendingID, hasPending := turn.NextToDispatch(entries)

		// Technical plan §45.2, §45.3 and §29.4: a pending turn needing a
		// capability its session's runtime does not declare, whose model
		// that runtime cannot run, or whose model only a personal provider
		// link could run in a session that never resolves that link (a
		// pull request's review session, a child session), is refused
		// here, named, before anything is spawned or sent for it
		// (dispatchrefusal.go, modelgate.go, credentialgate.go). The turns
		// and the pending pick are re-read when one is; a turn the refusal
		// itself queued waits for the next round.
		gen := 0
		if hasSandbox {
			gen = int(sandboxRow.Gen)
		}
		if turns, pendingID, hasPending, err = a.refuseAtDispatchPending(ctx, tx, sessionRow, turns, pendingID, hasPending, gen, now, a.refuseAtDispatch); err != nil {
			return err
		}
		entries = toQueueEntries(turns)

		// Technical plan §40.1: the session guard's second check, made as a
		// queued turn is about to be dispatched, before anything is spawned
		// or sent for it (sessionguard.go). A session that has spent its cap
		// dispatches nothing more: every pending turn ends, never failing
		// the session, and the round ends here. Only a pending pick reaches
		// it, so no turn is in flight: the guard never reaches one that
		// is, and a re-send of one (the branch below) is never asked about.
		if hasPending {
			closed, err := a.endPendingTurnsIfGuardClosed(ctx, tx, sessionRow, turns, now)
			if err != nil {
				return err
			}
			if closed {
				return nil
			}
			// Technical plan §50.4: the model router considers the session
			// at the first turn it dispatches, here, once that turn passed
			// the stop gate, the dispatch refusals and the guard above and
			// before its sandbox is planned, under a savepoint whose failure
			// changes nothing below (modelrouter.go).
			if target, ok := findTurnByID(turns, pendingID); ok {
				a.considerRouting(ctx, tx, sessionRow, turns, target)
			}
		}
		if !hasPending {
			// §3.3 ("turn recovery", §9.3 scenario #2): no dispatchable
			// Pending turn -- but there may still be an in-flight
			// (Dispatched/Processing) turn whose prompt was sent to a
			// PREVIOUS sandbox incarnation that has since died (a respawn
			// happened since, or is about to). InFlightTurn/NextToDispatch
			// are mutually exclusive by construction (both are gated on
			// the SAME HasInFlightTurn predicate), so this branch and the
			// three below it never both fire for the same planDispatch
			// call.
			sp, d, counted, gateNote, err := a.planReenqueueOrRespawn(ctx, tx, sessionRow, sandboxRow, hasSandbox, entries, turns, now)
			if err != nil {
				return err
			}
			spawn = sp
			dispatch = d
			checkoutCounted = counted
			gate = gateNote
			return nil
		}

		// Branch (a): no sandbox row yet, or the existing one is dead
		// (Stopped/Stale/Failed) -- needs a fresh spawn, restore, or
		// resume before anything can be dispatched.
		if !hasSandbox || sandbox.IsDeadSandboxStatus(sandbox.State(sandboxRow.Status)) {
			sp, err := a.tryPlanSpawn(ctx, tx, sessionRow, sandboxRow, hasSandbox, now)
			if err != nil {
				return err
			}
			spawn = sp
			return nil
		}

		// Branch (b): a live sandbox already exists and is Ready, Suspect or
		// Snapshotting -- the turn can be dispatched to it right now, unless
		// the runway gate below holds it, which it always does for a
		// Snapshotting one (technical plan §35.3). Suspect is
		// deliberately included here, not just Ready: a Suspect sandbox is
		// still within its terminal_grace window and may yet recover (§3.2,
		// "two-phase terminalization", sandboxevent.go's own
		// handleSandboxEvent), so a real dispatch attempt to it is allowed
		// to proceed rather than waiting idle -- if the underlying
		// SandboxCommander.SendCommand genuinely fails because the
		// sandbox is truly gone, that failure path already fails the turn
		// forward (executeDispatch/failDispatchedTurn) independently of
		// whatever the sandbox's own grace timer later decides.
		//
		// Known, honestly-documented gap: this always routes a Ready
		// sandbox straight to tryPlanDispatch, regardless of whether it
		// actually has a live WebSocket connection right now.
		// EvaluateSpawnDecision already supports recovering a Ready sandbox
		// whose WebSocket never reconnected (past SpawnConfig.ReadyWait --
		// see tryPlanSpawn's own ForceRespawn carve-out), but nothing here
		// ever reaches that path for a Ready status: tryPlanSpawn's own
		// SpawnState construction has zero wiring for HasActiveWebSocket
		// today (it is never set to anything but its false zero value; grep
		// the repo -- no production caller sets it anywhere), so it cannot
		// yet safely distinguish "Ready with a dead connection, past
		// ReadyWait" from "Ready with a perfectly live one" here. Wiring
		// this branch to tryPlanSpawn before that detection exists (via the
		// sandbox-side connection registry/SandboxCommander) would risk
		// force-respawning a healthy, actively-connected Ready sandbox out
		// from under a live session -- worse than leaving this narrower gap
		// open and documented, matching this project's own established
		// practice elsewhere (e.g. §9.3/§3.2's own documented, deliberate
		// gaps) of naming a real, known-open limitation rather than
		// silently leaving it unstated or attempting a half-solution.
		status := sandbox.State(sandboxRow.Status)
		if status == sandbox.StateReady || status == sandbox.StateSuspect || status == sandbox.StateSnapshotting {
			// Technical plan §3.3's stop: a gen a person's stop has still
			// to retire (retireOrHold) takes nothing more. The agent may
			// still be running the stopped work there, and its late
			// execution_complete names a gen, never a turn: dispatched to
			// it, the next turn would take that end as its own. The stop
			// timer retires the gen once its delivery is over, and then
			// dispatches this turn to a new one.
			if retirementOwed(sandboxRow) {
				a.logger.Info("sessionactor: pending turn held: its sandbox gen owes a stop its retirement",
					"turn_id", pendingID.String(), "gen", sandboxRow.Gen)
				return nil
			}
			target, ok := findTurnByID(turns, pendingID)
			if !ok {
				return fmt.Errorf("sessionactor: dispatch turn: turn %s not found among loaded turns", pendingID.String())
			}
			// Technical plan §6.4, §27.1: a session that boots without the
			// repository's hooks is sent only to a gen that booted without
			// them (repohooksgate.go). First of all, before the runway gate
			// below: a gen that ran them is retired, never rotated -- a
			// rotation would snapshot what they wrote and carry it into the
			// next gen -- and nothing else may be asked of it. One
			// mid-snapshot is retired at once too, its snapshot forgotten,
			// so the runway gate's wait on that snapshot is never needed.
			hooks, err := a.applyRepoHooksGate(ctx, tx, sessionRow, sandboxRow, turns, target, now)
			if err != nil {
				return err
			}
			switch hooks.decision {
			case reviewCheckoutHold, reviewCheckoutFailForward:
				dispatch = hooks.plan
				return nil
			case reviewCheckoutEnded:
				repick = true
				return nil
			}
			// Technical plan §30.4: no sandbox holds a write-capable
			// repository credential, so a turn that will push is sent only
			// to a gen whose agent pushes through the control plane
			// (controlplanepushgate.go). Beside the hooks gate, before the
			// runway gate, for the same reason: a gen it retires is
			// retired, never rotated into a snapshot of the same agent.
			push, err := a.applyControlPlanePushGate(ctx, tx, sessionRow, sandboxRow, turns, target, now)
			if err != nil {
				return err
			}
			switch push.decision {
			case reviewCheckoutHold, reviewCheckoutFailForward:
				dispatch = push.plan
				return nil
			case reviewCheckoutEnded:
				repick = true
				return nil
			}
			// Technical plan §45.3: a turn is sent only to a gen whose agent
			// runs its session's runtime (runtimegate.go). Beside the push
			// gate, before the runway gate, for the same reason: a gen it
			// retires is retired, never rotated into a snapshot of the same
			// agent.
			runtimeGate, err := a.applyRuntimeGate(ctx, tx, sessionRow, sandboxRow, turns, target, now)
			if err != nil {
				return err
			}
			switch runtimeGate.decision {
			case reviewCheckoutHold, reviewCheckoutFailForward:
				dispatch = runtimeGate.plan
				return nil
			case reviewCheckoutEnded:
				repick = true
				return nil
			}
			// Technical plan §35.3: no turn is sent to a sandbox with less
			// than its rotation threshold of runway left, past its
			// deadline, or mid-snapshot (runway.go). After the spend cap's
			// guard above, so a capped session never rotates; before the
			// review checkout below, so no checkout goes to a gen about to
			// rotate, and the new gen is asked again. The autonomy freeze
			// is not consulted: a rotation is not an automatic action. A
			// pass leaves the sandbox ready or suspect, never snapshotting.
			runway, err := a.applyRunwayGate(ctx, tx, sessionRow, sandboxRow, false)
			if err != nil {
				return err
			}
			gate = runway.note
			switch runway.action {
			case sandbox.RunwayHold, sandbox.RunwaySuspect:
				return nil
			case sandbox.RunwayRevert:
				repick = true
				return nil
			case sandbox.RunwayRotate, sandbox.RunwayRetire:
				dispatch = &dispatchPlan{turnID: pendingID, sessionRow: sessionRow, rotationSnapshot: runway.snapshot, rotationRetire: runway.retire}
				return nil
			}
			// Technical plan §21.1: a review turn that records a head is
			// sent only once its sandbox reports holding that head
			// (reviewcheckout.go). First, so §24.9's check below reads the
			// code host only for a turn whose checkout is confirmed.
			checkout, err := a.applyReviewCheckout(ctx, tx, sessionRow, sandboxRow, turns, target, now)
			if err != nil {
				return err
			}
			checkoutCounted = checkout.counted
			switch checkout.decision {
			case reviewCheckoutHold, reviewCheckoutFailForward:
				dispatch = checkout.plan
				return nil
			case reviewCheckoutEnded:
				repick = true
				return nil
			}
			// Technical plan §24.9: a review attempt the automatic
			// re-review or a person's request asked for, about to start
			// after waiting behind another turn, starts only on a context
			// still its pull request's (reviewcontextcheck.go). Applied here, where the
			// turn is about to be sent: a sandbox still starting takes
			// nothing yet, and the check runs once it is up.
			decision, err := a.applyReviewContextCheck(ctx, tx, turns, target, check, now)
			if err != nil {
				return err
			}
			switch decision {
			case reviewContextHold:
				return nil
			case reviewContextEnded:
				repick = true
				return nil
			}
			// Technical plan §50.4, A6: in enforcing, the session's first
			// turn, about to be sent, waits for the model router's decision
			// until its deadline and no longer; the decision or the deadline
			// evaluates again (modelrouter.go). Last, so the deadline runs
			// from the instant the turn could be sent.
			if hold, err = a.routerHold(ctx, tx, turns, target); err != nil {
				return err
			}
			if hold != nil {
				a.logger.Info("sessionactor: first turn held for the model router's decision",
					"turn_id", pendingID.String(), "wait", hold.String())
				return nil
			}
			d, err := a.tryPlanDispatch(ctx, tx, sessionRow, sandboxRow, pendingID, turns, now)
			if err != nil {
				return err
			}
			if checkoutCounted, err = a.recordCheckedOut(ctx, tx, d, checkout); err != nil {
				return err
			}
			dispatch = d
			return nil
		}

		// Branch (c): sandbox exists, is neither dead nor Ready/Suspect
		// (e.g. still Spawning/Connecting/Booting) -- defer to
		// EvaluateSpawnDecision's own judgment, exactly like branch (a)
		// does: for the vast majority of calls (a sandbox still genuinely
		// booting, well within SpawnStuckTimeout) this is a safe, cheap
		// no-op via EvaluateSpawnDecision's own Skip guard; only once the
		// sandbox is genuinely stuck past that window does it produce a
		// real SpawnActionSpawn -> TriggerForceRespawn -> actual respawn.
		// hasSandbox is always true by the time this branch is reached --
		// branch (a) above already handles the !hasSandbox case.
		sp, err := a.tryPlanSpawn(ctx, tx, sessionRow, sandboxRow, hasSandbox, now)
		if err != nil {
			return err
		}
		spawn = sp
		return nil
	})
	if err == nil && checkoutCounted != "" {
		a.recordReviewCheckout(ctx, checkoutCounted)
	}
	if err == nil {
		a.recordRunwayGate(ctx, gate)
		a.heldBehindDelivery = gate != nil && gate.decision.Reason == sandbox.RunwayReasonDeliveryOpen
	}
	if err == nil && hold != nil {
		a.armRouterDeadline(*hold)
	}

	return spawn, dispatch, deleted, repick, err
}

// recordCheckedOut records, in the commit that dispatches d's turn, the
// commit its sandbox reported holding, when its checkout was confirmed
// (technical plan §21.1, turns.checked_out_sha) -- the audit fact that the
// turn ran on the head it recorded -- and returns the review_checkout_total
// outcome to count once that commit lands: checked_out, or "" when nothing
// was confirmed. A nil d sent nothing, so nothing is recorded.
func (a *Actor) recordCheckedOut(ctx context.Context, tx pgx.Tx, d *dispatchPlan, checkout reviewCheckoutResult) (string, error) {
	if d == nil || checkout.decision != reviewCheckoutConfirmed {
		return "", nil
	}
	if _, err := a.stores.turn.WithTx(tx).SetCheckedOut(ctx, d.turnID, checkout.sha); err != nil {
		return "", fmt.Errorf("sessionactor: record the commit the turn was checked out at: %w", err)
	}
	return reviewCheckoutOutcomeCheckedOut, nil
}

// planReenqueueOrRespawn implements §3.3's ("turn recovery", §9.3
// scenario #2) own extension to planDispatch: called ONLY when
// NextToDispatch reported no dispatchable Pending turn, this checks
// whether there is instead an in-flight (Dispatched/Processing) turn that
// needs its prompt re-sent, mirroring planDispatch's own three branches
// (a/b/c) exactly -- just gated on the in-flight turn's own
// dispatched_sandbox_gen instead of a Pending turn's mere existence:
//
//   - (a') no sandbox row at all, or a definitively dead one -- the
//     in-flight turn's own sandbox incarnation is gone; reuses
//     tryPlanSpawn UNCHANGED (spawning is spawning, regardless of whether
//     a Pending or an in-flight turn is what ultimately needs it).
//   - (b') a live sandbox, Ready or Suspect: if the in-flight turn's own
//     dispatched_sandbox_gen already matches this sandbox's CURRENT gen
//     (turn.NeedsReenqueue reports false), the prompt went to this very
//     sandbox incarnation, which may be running it right now, so it is
//     never re-dispatched (see TestHandleEnsureDispatched_
//     ProcessingOnCurrentGenSandbox_NeverReDispatched, dispatch_
//     integration_test.go, for the regression proof this can never
//     regress) -- with one exception, technical plan §3.3's prompt
//     receipts (tryPlanReceiptResend, promptreceipt.go): when the gen
//     advertised the capability, the turn's own dispatch asked for a
//     receipt, the gen has reconnected since and no receipt is stored, the
//     SAME prompt, with the SAME messageId, is sent once more, which the
//     agent runs at most once. Otherwise, tryPlanReenqueue re-sends it to
//     the current sandbox.
//   - (c') sandbox exists, neither dead nor Ready/Suspect (still
//     Spawning/Connecting/Booting/Snapshotting) -- defers to
//     EvaluateSpawnDecision's own judgment exactly like branch (c) does:
//     a genuine respawn already in progress (from a prior (a') round) is
//     left alone (Skip) unless it's genuinely stuck past its own recovery
//     window.
//
// hasSandbox/entries/turns/now are exactly what planDispatch's own
// transact already loaded -- no second read.
//
// A turn re-sent to a new gen passes its review checkout first (technical
// plan §21.1, reviewcheckout.go): the new gen's tree is a fresh boot's,
// and the turn's run had started on the head it recorded, so it is
// re-sent only once the new gen holds that head -- a moved head never
// ends it -- and a checkout refused fails it forward. counted is the
// review_checkout_total outcome that checkout decided, "" for none.
//
// Before that checkout, a turn re-sent to a new gen passes the runway gate
// (technical plan §35.3, runway.go) with its turn in flight: a gen past
// its deadline, or one a rotation is under way on, is retired first, and
// nothing is rotated. gate is its decision, nil when it was not asked.
//
// Before every gate, a turn that would be re-sent to a new gen is checked
// against its turn_deadline (technical plan §3.3, §35.4), which bounds the
// whole turn, rotations and re-sends included: counted from its first
// dispatch (turn.ReenqueueBound), never from a re-send. A turn with no
// more than ReenqueueBudgetFloor of it left is not re-sent -- no gate, no
// checkout, no prompt, on a ready or a suspect gen alike -- and its
// turn_deadline is armed at its bound, so the timer's own handler ends it
// there as any timed-out turn ends: failed with timeout, one synthetic
// end, one notification. The floor keeps a re-sent prompt's receipt
// window (PromptResendWindow, which a re-send starts again) inside the
// deadline; it says nothing of how long the re-sent work runs. Work that
// outlasts the deadline is the deadline's to end: handleTurnDeadlineTimer
// then retires the gen the turn was re-sent to (retireGenOfResentTurn), so
// that work's late end can no longer reach the next turn.
func (a *Actor) planReenqueueOrRespawn(
	ctx context.Context, tx pgx.Tx,
	sessionRow sqlcgen.Session, sandboxRow sqlcgen.Sandbox, hasSandbox bool,
	entries []turn.QueueEntry[pgtype.UUID], turns []sqlcgen.Turn,
	now time.Time,
) (*spawnPlan, *dispatchPlan, string, *runwayNote, error) {
	inFlightID, hasInFlight := turn.InFlightTurn(entries)
	if !hasInFlight {
		// No turn at all, or every turn is already terminal -- nothing
		// for this session to do this round, exactly like planDispatch's
		// own pre-existing early return.
		return nil, nil, "", nil, nil
	}

	// Technical plan §3.3's stop: a turn in flight that a person's stop
	// flagged is neither re-sent nor respawned for -- it would start again
	// the work the person asked to stop. The stop timer ends it within its
	// StopGrace, and dispatch then resumes for any unflagged pending turn,
	// on a new gen when the old one is retired (planDispatch holds it while
	// that retirement is owed).
	if target, ok := findTurnByID(turns, inFlightID); ok && target.StopRequestedAt.Valid {
		a.logger.Info("sessionactor: in-flight turn flagged by a stop; not re-sent", "turn_id", inFlightID.String())
		return nil, nil, "", nil, nil
	}

	if !hasSandbox || sandbox.IsDeadSandboxStatus(sandbox.State(sandboxRow.Status)) {
		sp, err := a.tryPlanSpawn(ctx, tx, sessionRow, sandboxRow, hasSandbox, now)
		return sp, nil, "", nil, err
	}

	target, ok := findTurnByID(turns, inFlightID)
	if !ok {
		return nil, nil, "", nil, fmt.Errorf("sessionactor: in-flight turn %s not found among loaded turns", inFlightID.String())
	}

	status := sandbox.State(sandboxRow.Status)
	if status == sandbox.StateReady || status == sandbox.StateSuspect {
		var dispatchedGen *int
		if target.DispatchedSandboxGen != nil {
			g := int(*target.DispatchedSandboxGen)
			dispatchedGen = &g
		}
		if !turn.NeedsReenqueue(dispatchedGen, int(sandboxRow.Gen)) {
			// CRITICAL: this turn's prompt went to this current-gen, live
			// sandbox, which may be working on it right now -- it is never
			// re-dispatched with a new messageId here: an agent that holds
			// the prompt would run it a second time. The one thing that
			// may follow is technical plan §3.3's prompt-receipt check,
			// which sends nothing unless the gen advertised the capability,
			// the turn's own dispatch asked for a receipt, the gen has
			// reconnected since the last check and no receipt is stored --
			// and then sends the SAME prompt, with the SAME messageId, which
			// such an agent runs at most once. See this function's own doc
			// comment above for the regression test proving an incapable
			// gen's turn is never re-sent.
			d, err := a.tryPlanReceiptResend(ctx, tx, sessionRow, sandboxRow, target)
			return nil, d, "", nil, err
		}
		// Technical plan §3.3, §35.4: turn_deadline bounds the whole turn,
		// re-sends included, counted from its first dispatch. A turn with no
		// more than ReenqueueBudgetFloor of that budget left is not re-sent:
		// nothing below is asked for it, nothing is sent to this gen, and
		// its deadline, armed at its bound -- due now once the bound has
		// passed -- ends it through the timer's own handler. Not armed
		// earlier than the bound: that handler re-arms a deadline that fires
		// before its turn is timed out to the time remaining, so an earlier
		// arm ends the turn no sooner, and each evaluation until then would
		// arm it early again. Armed explicitly even though the first
		// dispatch's timer is normally still there: a previous binary's
		// re-send may have pushed it later, and arming is an upsert.
		deadline, spent := turn.ReenqueueBound(pgTimeOrZero(target.DispatchedAt), now, turn.DeadlineConfig{
			Deadline: a.timeouts.TurnDeadline, ReenqueueFloor: a.timeouts.ReenqueueBudgetFloor,
		})
		if spent {
			if err := a.armTimer(ctx, tx, TimerTurnDeadline, deadline); err != nil {
				return nil, nil, "", nil, err
			}
			a.logger.Info("sessionactor: in-flight turn not re-sent: its turn_deadline, counted from its first dispatch, leaves no more than the re-send floor",
				"turn_id", target.ID.String(), "gen", sandboxRow.Gen, "turn_deadline", deadline, "budget_left", deadline.Sub(now))
			return nil, nil, "", nil, nil
		}
		// Technical plan §6.4, §27.1: as planDispatch's own gate
		// (repohooksgate.go), first, before the runway gate below, for the
		// same reason: a gen that ran the hooks is retired, never rotated.
		hooks, err := a.applyRepoHooksGate(ctx, tx, sessionRow, sandboxRow, turns, target, now)
		if err != nil {
			return nil, nil, "", nil, err
		}
		switch hooks.decision {
		case reviewCheckoutHold, reviewCheckoutFailForward, reviewCheckoutEnded:
			return nil, hooks.plan, "", nil, nil
		}
		// Technical plan §30.4: as planDispatch's own gate
		// (controlplanepushgate.go), beside the hooks gate.
		push, err := a.applyControlPlanePushGate(ctx, tx, sessionRow, sandboxRow, turns, target, now)
		if err != nil {
			return nil, nil, "", nil, err
		}
		switch push.decision {
		case reviewCheckoutHold, reviewCheckoutFailForward, reviewCheckoutEnded:
			return nil, push.plan, "", nil, nil
		}
		// Technical plan §45.3: as planDispatch's own gate
		// (runtimegate.go), beside the push gate.
		runtimeGate, err := a.applyRuntimeGate(ctx, tx, sessionRow, sandboxRow, turns, target, now)
		if err != nil {
			return nil, nil, "", nil, err
		}
		switch runtimeGate.decision {
		case reviewCheckoutHold, reviewCheckoutFailForward, reviewCheckoutEnded:
			return nil, runtimeGate.plan, "", nil, nil
		}
		// Technical plan §35.3: the gate, with a turn in flight
		// (runway.go). Nothing is rotated under it (row 10), so it consumes
		// none of the turn's turn_deadline; a gen past its deadline whose
		// agent is silent is suspected, through its terminal grace, and one
		// a rotation is already under way on is retired, before the prompt
		// is sent to it, and the evaluation after either re-sends it to the
		// replacement. Before the checkout, as for a pending turn. The
		// receipt re-send above is never gated: the turn may be running on
		// that gen.
		runway, err := a.applyRunwayGate(ctx, tx, sessionRow, sandboxRow, true)
		if err != nil {
			return nil, nil, "", nil, err
		}
		switch runway.action {
		case sandbox.RunwayHold, sandbox.RunwaySuspect:
			return nil, nil, "", runway.note, nil
		case sandbox.RunwayRotate, sandbox.RunwayRetire, sandbox.RunwayRevert:
			// A rotation needs no turn in flight (row 10), and a revert a
			// snapshotting sandbox, which (b') never reaches: only a
			// retirement can come here.
			return nil, &dispatchPlan{turnID: target.ID, sessionRow: sessionRow, rotationSnapshot: runway.snapshot, rotationRetire: runway.retire}, "", runway.note, nil
		}
		checkout, err := a.applyReviewCheckout(ctx, tx, sessionRow, sandboxRow, turns, target, now)
		if err != nil {
			return nil, nil, "", runway.note, err
		}
		switch checkout.decision {
		case reviewCheckoutHold, reviewCheckoutFailForward, reviewCheckoutEnded:
			// A processing turn is never ended here (applyReviewCheckout
			// fails it forward instead), so reviewCheckoutEnded is listed
			// only so no decision falls through to a re-send.
			return nil, checkout.plan, checkout.counted, runway.note, nil
		}
		d, err := a.tryPlanReenqueue(ctx, tx, sessionRow, sandboxRow, turns, target, deadline)
		if err != nil {
			return nil, nil, "", nil, err
		}
		counted, err := a.recordCheckedOut(ctx, tx, d, checkout)
		if err != nil {
			return nil, nil, "", nil, err
		}
		return nil, d, counted, runway.note, nil
	}

	sp, err := a.tryPlanSpawn(ctx, tx, sessionRow, sandboxRow, hasSandbox, now)
	return sp, nil, "", nil, err
}

// tryPlanReenqueue implements §3.3's ("turn recovery") own re-enqueue
// write: re-sends target's prompt to sandboxRow (the CURRENT, live
// sandbox incarnation), WITHOUT calling turn.Transition at all -- unlike
// tryPlanDispatch, this must NOT re-transition the turn: it is already,
// validly, Processing, and from the turn's OWN domain perspective its
// execution never stopped -- only its underlying sandbox did (mirroring
// §3.2's own "late-success reconciliation needed no new domain-turn
// edge" precedent, per this Step's own brief -- see internal/domain/
// turn/state.go's own top comment for that precedent's full writeup).
//
// Arms turn_deadline at deadline, the turn's first dispatch's bound
// (turn.ReenqueueBound, which the caller has already found more than
// ReenqueueBudgetFloor away):
// technical plan §3.3 and §35.4 have turn_deadline bound the whole turn,
// rotations and re-sends included, so a re-send never buys a new budget.
// A fresh budget per re-send would let a turn whose sandboxes keep dying
// under it run, and spend, without end. dispatched_at is not moved
// either, and the timer's handler measures from it
// (turn.EvaluateTurnDeadline); arming the bound explicitly, though the
// first dispatch's timer is normally still there, brings back one a
// previous binary's re-send pushed later, or one that was lost, and
// re-arming the same instant is idempotent.
//
// Stamps dispatched_sandbox_gen to sandboxRow's own current gen (the
// SAME UpdateTurnStatus query tryPlanDispatch uses, passing target's own
// CURRENT status back unchanged -- never Transition's output, since none
// was computed).
// Builds the SAME BuildPromptPayload tryPlanDispatch uses, which
// automatically carries sessionRow.OpencodeConversationID (§3.3) -- so
// the re-enqueued turn resumes the SAME OpenCode conversation on a
// restored gen with no special-cased "resume" logic needed here at all. A
// fresh spawn cleared that id in its claim (technical plan §35.5), so a
// re-send to a fresh gen names none.
//
// A turn its sandbox's stop interrupted (technical plan §35.4,
// interruption.go) carries the interrupted-turn context ahead of its
// prompt, built from the turn row (BuildPromptPayload,
// resendPromptPayload), so a receipt re-send to the same gen rebuilds the
// same text.
//
// A re-send to a fresh lineage whose recap is still owed carries it
// (attachContinuityRecap, continuity.go), as tryPlanDispatch's first send
// does: whichever prompt first reaches such a gen opens with it, and this
// one's recap also says what the turn's own attempt on the lost gen had
// reported. turns is what planDispatch loaded, the recap's source.
func (a *Actor) tryPlanReenqueue(
	ctx context.Context, tx pgx.Tx,
	sessionRow sqlcgen.Session, sandboxRow sqlcgen.Sandbox, turns []sqlcgen.Turn, target sqlcgen.Turn,
	deadline time.Time,
) (*dispatchPlan, error) {
	if a.commander == nil {
		// Defensive: mirrors tryPlanDispatch's own identical nil-commander
		// guard exactly -- some tests, and any future caller genuinely
		// without one, must not panic here.
		a.logger.Warn("sessionactor: reenqueue decision would proceed but no SandboxCommander is configured; skipping")
		return nil, nil
	}
	target, rendered, err := a.withSentText(ctx, tx, target)
	if err != nil {
		return nil, err
	}

	if err := a.armTimer(ctx, tx, TimerTurnDeadline, deadline); err != nil {
		return nil, err
	}

	dispatchedGen := sandboxRow.Gen
	// The events-log high-water mark, read inside this SAME transaction so
	// it cannot straddle a concurrent insert: every event this turn's own
	// (re)dispatch goes on to produce lands strictly above it. §26.4's
	// corroboration queries use it as their lower bound, replacing a
	// created_at >= dispatched_at comparison that straddled the Postgres
	// and application clocks -- see
	// migrations/000089_turns_dispatched_event_id.up.sql.
	//
	// Note this DOES advance on re-enqueue, where dispatched_at
	// deliberately does not (this call site has never re-stamped it: a
	// re-enqueued turn keeps its ORIGINAL dispatch time). That difference
	// is intended, and it agrees with the gen filter rather than fighting
	// it: a re-enqueue re-sends this turn's prompt to a DIFFERENT sandbox
	// incarnation, so the only trace that can honestly corroborate it is
	// the one the new incarnation produces. Events from the previous,
	// now-dead incarnation carry the OLD gen and are already excluded by
	// the gen filter; advancing the watermark excludes them by id too.
	dispatchedEventID, err := a.stores.event.WithTx(tx).MaxEventIDForSession(ctx, a.sessionID)
	if err != nil {
		return nil, fmt.Errorf("sessionactor: read events high-water mark for reenqueue: %w", err)
	}
	// messageID (finding F3 (§21.1's amendment)) is generated ONCE, here, then
	// threaded into BOTH the wire payload below AND this SAME
	// UpdateStatus write (turns.dispatched_message_id) -- the one
	// identifier httpapi.PostReviewVerdict later resolves a verdict-
	// posting turn BY, instead of "whichever turn is processing for this
	// session right now" (BuildPromptPayload's own doc comment). A fresh
	// value on EVERY re-enqueue is correct, not merely tolerated: this is
	// a genuinely new dispatch to a different sandbox incarnation, so an
	// old, now-stale MessageId a still-alive PREVIOUS incarnation might
	// still present later finds no matching row here -- httpapi.
	// PostReviewVerdict refuses the call outright (403) rather than
	// resolving the wrong turn or degrading to session-wide resolution
	// (D1/D4/D6, second adversarial-review round: see that handler's own
	// doc comment for the full "why refuse rather than degrade").
	messageID := uuid.NewString()
	if _, err := a.turnWrites(tx).UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{
		ID: target.ID,
		// The turn's own CURRENT status, passed back unchanged -- this is
		// NOT a transition (no turn.Transition call; see this function's
		// own doc comment above for why one must never happen here), just
		// this shared query's own required, non-COALESCE'd Status column.
		Status:               target.Status,
		DispatchedSandboxGen: &dispatchedGen,
		DispatchedEventID:    &dispatchedEventID,
		DispatchedMessageID:  &messageID,
		// The gen this re-send sends the turn to (migrations/000176): if
		// the turn's deadline fails it while it still runs here, this gen
		// is retired with it (handleTurnDeadlineTimer).
		ReenqueuedSandboxGen: &dispatchedGen,
	}); err != nil {
		return nil, fmt.Errorf("sessionactor: stamp dispatched_sandbox_gen for reenqueue: %w", err)
	}
	// Technical plan §26.4: what this gen was told of its counter-reviewer,
	// and what the prompt asks of a verdict (reviewdispatchrecord.go).
	if err := a.recordReviewDispatch(ctx, tx, sessionRow, sandboxRow, target, rendered); err != nil {
		return nil, err
	}
	// Technical plan §3.3's prompt receipts: this new dispatch, to a new
	// gen, asks for a receipt only when that gen advertised the capability,
	// and records which messageId asked in this same commit -- or records
	// that none did, clearing the request the turn's dispatch to the
	// previous gen made. receiptRequested and the recorded request come
	// from this one value (promptreceipt.go).
	receiptRequested, err := a.recordPromptReceiptRequest(ctx, tx, target.ID, sandboxRow, messageID)
	if err != nil {
		return nil, err
	}

	// Technical plan §35.4: a turn its sandbox's stop interrupted carries
	// the interrupted-turn context, dropped only when the frame would not
	// fit the gen's bound with it and would without (resendPromptPayload).
	models, err := a.promptModels(ctx, tx, sessionRow, sandboxRow, target)
	if err != nil {
		return nil, err
	}
	build := func(t sqlcgen.Turn) (json.RawMessage, error) {
		payload, err := a.resendPromptPayload(sessionRow, sandboxRow, t, messageID, receiptRequested, models)
		if err != nil {
			return nil, fmt.Errorf("sessionactor: build prompt payload (reenqueue): %w", err)
		}
		return payload, nil
	}
	payload, err := build(target)
	if err != nil {
		return nil, err
	}
	// Technical plan §35.5: the turn's own attempt on the lost gen is the
	// recap's interrupted block.
	payload, recap, err := a.attachContinuityRecap(ctx, tx, sandboxRow, turns, target, true, payload, build)
	if err != nil {
		return nil, err
	}

	a.logger.Info("sessionactor: re-enqueuing in-flight turn to a respawned sandbox incarnation",
		"turn_id", target.ID.String(), "gen", sandboxRow.Gen)

	return &dispatchPlan{turnID: target.ID, payload: payload, sessionRow: sessionRow, frameBound: promptFrameBound(sandboxRow), recap: recap}, nil
}

// tryPlanSpawn implements design decision 3a's own circuit-breaker-then-
// spawn-decision sequence, and -- on SpawnActionSpawn/SpawnActionRestore/
// SpawnActionResume -- performs the token-mint/upsert/arm-timer write, all
// still inside the caller's own transact (§3.2's own concurrency fix:
// resume now writes its own interim Spawning claim here too, exactly like
// spawn/restore already did -- see this file's own top comment for why
// that write is what closes the concurrent-double-ResumeSandbox-call race
// an adversarial review found in the OLD one-step shape).
func (a *Actor) tryPlanSpawn(
	ctx context.Context, tx pgx.Tx,
	sessionRow sqlcgen.Session, sandboxRow sqlcgen.Sandbox, hasSandbox bool,
	now time.Time,
) (*spawnPlan, error) {
	cbState := sandbox.CircuitBreakerState{}
	if hasSandbox {
		cbState.FailureCount = int(sandboxRow.SpawnFailureCount)
		if sandboxRow.LastSpawnFailureAt.Valid {
			cbState.LastFailureTime = sandboxRow.LastSpawnFailureAt.Time
		}
	}

	cbCfg := sandbox.CircuitBreakerConfig{
		Threshold: sandbox.CircuitBreakerThreshold,
		Window:    a.timeouts.CircuitBreakerWindow,
	}
	cbDecision := sandbox.EvaluateCircuitBreaker(cbState, cbCfg, now)

	if cbDecision.ShouldReset && hasSandbox && (sandboxRow.SpawnFailureCount != 0 || sandboxRow.LastSpawnFailureAt.Valid) {
		if _, err := a.stores.sandbox.WithTx(tx).UpdateCircuitBreaker(ctx, sqlcgen.UpdateSandboxCircuitBreakerParams{
			SessionID:          a.sessionID,
			SpawnFailureCount:  0,
			LastSpawnFailureAt: pgtype.Timestamptz{},
		}); err != nil {
			return nil, fmt.Errorf("sessionactor: reset circuit breaker: %w", err)
		}
		sandboxRow.SpawnFailureCount = 0
		sandboxRow.LastSpawnFailureAt = pgtype.Timestamptz{}
	}

	if !cbDecision.ShouldProceed {
		// An honest, documented limitation (per this Step's own brief):
		// nothing re-triggers EnsureDispatched on a plain timeout with no
		// other sandbox activity at all -- a later EnsureDispatched (the
		// next sandbox event, or a future session) tries again. A
		// genuinely timer-driven retry is §9.3's own resilience-suite
		// job (§9.3 #8), not this one's.
		a.logger.Warn("sessionactor: spawn circuit breaker open; skipping spawn this round",
			"wait", cbDecision.WaitTime.String())
		return nil, nil
	}

	if a.provider == nil {
		// Defensive: a Registry constructed without a SandboxProvider
		// (some tests, and any future caller that genuinely has none)
		// must not panic here -- log and no-op, exactly like the
		// nil-commander guard in tryPlanDispatch below.
		a.logger.Warn("sessionactor: spawn decision would proceed but no SandboxProvider is configured; skipping")
		return nil, nil
	}

	spawnState := sandbox.SpawnState{Status: sandbox.StatePending}
	if hasSandbox {
		spawnState = sandbox.SpawnState{
			Status:           sandbox.State(sandboxRow.Status),
			CreatedAt:        pgTimeOrZero(sandboxRow.CreatedAt),
			ProviderObjectID: stringOrEmpty(sandboxRow.ProviderID),
			// SnapshotImageID is read back from the sandbox row's own real
			// snapshot_id column (§3.2, "snapshots & restore", design
			// decision 6) -- "" (no snapshot machinery reached it yet, or
			// this sandbox was never snapshotted) unless a real
			// "snapshot_ready" event has previously persisted one (see
			// sandboxevent.go's own new branch).
			SnapshotImageID: stringOrEmpty(sandboxRow.SnapshotID),
			LastSeenAt:      pgTimeOrZero(sandboxRow.LastSeenAt),
		}
	}

	caps := a.provider.Capabilities()
	// Technical plan §35.3: a gen the runway gate took out for its runway
	// -- rotated, or past its deadline -- is never resumed. A resume claims
	// the same provider object and carries its deadline forward (§35.2),
	// so it would bring back the very sandbox the rotation replaces; the
	// restore or fresh spawn below gets a new object and a fresh deadline.
	// Read only for a provider that resumes.
	resume := caps.Resume
	if resume && hasSandbox {
		ruledOut, err := a.runwayRuledOutResume(ctx, tx, sandboxRow)
		if err != nil {
			return nil, err
		}
		resume = !ruledOut
	}
	action := sandbox.EvaluateSpawnDecision(spawnState, sandbox.SpawnConfig{
		Cooldown:        a.timeouts.SpawnCooldown,
		ReadyWait:       a.timeouts.SpawnReadyWait,
		SpawningTimeout: a.timeouts.SpawnStuckTimeout,
	}, now, false, resume)

	// §27.5's own dispatch-time half of the "fail-closed, twice" rule
	// (§27.5/§27.6, brief point A) -- deliberately gated to ONLY the
	// three action kinds that are actually about to attempt a REAL
	// provider call (Spawn/Restore/Resume): an ordinary Skip/Wait (a
	// cooldown, an in-progress spawn, the circuit breaker) is not itself
	// trying to reach the provider at all, so it must stay the same
	// silent, cheap no-op it always was -- refusing a session that is not
	// currently trying to spawn would be a confusing, spurious error with
	// nothing for it to actually be about. See refuseIfSubstrateUnsupported's
	// own doc comment for why this is a SEPARATE, independent check from
	// httpapi.CreateSessionCore's own up-front one, not a re-use of its
	// result.
	//
	// refusal is a restore turned into a fresh spawn below -- by §27.8's or
	// §30.4(3)'s downgrade, or on the snapshot's provenance (technical plan
	// §35.5b) -- which the Spawn arm makes visible in the claim's own
	// transaction (applySnapshotRefusal); restoreDecision is the decision
	// on the snapshot's provenance, logged and counted once the claim has
	// committed.
	//
	// dockerRequired is whether the session's environment runs a container
	// daemon, read once below: a session that does is never snapshotted
	// (§27.8), which the fresh-lineage note says (technical plan §35.5).
	var refusal *snapshotRefusal
	var restoreDecision *snapshotRestoreDecision
	var dockerRequired bool
	if action.Kind == sandbox.SpawnActionSpawn || action.Kind == sandbox.SpawnActionRestore || action.Kind == sandbox.SpawnActionResume {
		// §30.4: a review session whose spec still names its pull
		// request's head repository moves onto its base repository here,
		// before anything below reads the spec, and before the new gen's
		// SESSION_CONFIG is assembled -- the one moment no gen holds the
		// old spec (reviewbaserepository.go). Never on a resume, which
		// delivers no new SESSION_CONFIG.
		if action.Kind != sandbox.SpawnActionResume {
			movedRow, err := a.moveReviewSessionToBaseRepository(ctx, tx, sessionRow)
			if err != nil {
				return nil, err
			}
			sessionRow = movedRow
		}

		// §31.4's spawn-time re-read of an administrator's revocation --
		// first, and in every rollout mode: see refuseIfRepoRevoked's own
		// doc comment (repoentitlement.go).
		if err := a.refuseIfRepoRevoked(ctx, tx, sessionRow); err != nil {
			return nil, a.endTurnsOnSpawnRefusal(ctx, tx, sessionRow, sandboxGen(sandboxRow, hasSandbox), err, now)
		}

		var err error
		dockerRequired, err = a.refuseIfSubstrateUnsupported(ctx, tx, sessionRow, caps)
		if err != nil {
			return nil, a.endTurnsOnSpawnRefusal(ctx, tx, sessionRow, sandboxGen(sandboxRow, hasSandbox), err, now)
		}

		// Technical plan §45.3 (runtimegate.go): a pi session's sandbox
		// boots only with a default model, which its SESSION_CONFIG carries.
		// A resume delivers no new SESSION_CONFIG, so only a spawn or a
		// restore needs one.
		if action.Kind != sandbox.SpawnActionResume {
			if err := a.refuseIfRuntimeUnconfigured(sessionRow); err != nil {
				return nil, a.endTurnsOnSpawnRefusal(ctx, tx, sessionRow, sandboxGen(sandboxRow, hasSandbox), err, now)
			}
		}

		// §10's own dispatch-time half of the "fail-closed, twice"
		// rule (§10 Phase 6, §32) -- mirrors refuseIfSubstrateUnsupported's
		// own identical gating to ONLY Spawn/Restore/Resume immediately
		// above, for the identical reason (a Skip/Wait is not itself
		// trying to reach the provider at all). See
		// refuseIfRolloutUnenrolled's own doc comment for the full "why
		// this is what makes rollback real".
		if err := a.refuseIfRolloutUnenrolled(ctx, tx, sessionRow); err != nil {
			return nil, a.endTurnsOnSpawnRefusal(ctx, tx, sessionRow, sandboxGen(sandboxRow, hasSandbox), err, now)
		}

		// §27.8's own genuinely-unresolved snapshot-parity point (§27.5
		// brief, point D), the SAME resolution sandboxevent.go's own
		// triggerSnapshotBestEffort already applies on the way IN to a
		// snapshot -- applied here, symmetrically, on the way OUT: even
		// if action.Kind resolved to Restore (SnapshotImageID != ""),
		// never actually restore it for a Docker-required session. In
		// today's design this branch should be unreachable in practice
		// (triggerSnapshotBestEffort's own identical gate means a
		// Docker-required sandbox's snapshot_id column is never
		// populated to begin with, since environments are immutable
		// once created -- no UPDATE path exists), but defense in depth
		// against exactly the failure this codebase cannot verify is
		// safe (a cross-runtime restore: a snapshot taken under one
		// Modal runtime restored into the OTHER) is cheap here and the
		// cost of being wrong is silently running something §27.8 names
		// as unverified. Downgrading to a fresh Spawn, never refusing
		// outright, keeps §10-P2's "never block a spawn" intact -- the
		// session still gets a live sandbox, just without whatever
		// state the (untrusted, in this one case) snapshot would have
		// restored.
		if action.Kind == sandbox.SpawnActionRestore && dockerRequired {
			a.logger.Warn("sessionactor: refusing snapshot restore for a Docker-required session; forcing a fresh spawn instead of an unverified cross-runtime restore (§27.8)",
				"session_id", a.sessionID.String(), "snapshot_id", action.SnapshotImageID)
			refusal = dockerRestoreRefusal(sandboxRow, action.SnapshotImageID)
			action = sandbox.SpawnAction{Kind: sandbox.SpawnActionSpawn}
		}

		// §30.4(3)'s own fail-closed defense-in-depth (the PRIMARY fix is
		// the mint-time credential-cache purge, cmd/sandbox-agent/main.go's
		// own HandleSnapshot): refuse to restore a snapshot into a session
		// whose own effective egress mode is currently shadow unless that
		// snapshot's own row was itself stamped shadow at the moment it was
		// taken (sandboxevent.go's own handleSnapshotReadyEvent). The
		// polarity is explicit and deliberate, per §30.4(3) verbatim: "an
		// absent bit (every pre-existing snapshot) is treated as live and
		// restore into a shadow session is refused" -- so
		// sandboxRow.SnapshotSuppressedInShadow == false (its own column
		// DEFAULT, migrations/000106_sandbox_snapshot_shadow_bit.up.sql)
		// is treated as "this snapshot may have been taken live", never as
		// "safe to assume shadow". Resolved fresh here, at restore time,
		// via the SAME session-repos-aggregated formula the stamp itself
		// was written with (postgres.OutboxStore.ResolveEffectiveMode) --
		// this is a genuinely different question ("is THIS session shadow
		// RIGHT NOW") from the one the stamp itself answered ("was the
		// ORIGINATING session shadow THEN"), so it is not the same kind of
		// re-read §30.8's push/PR fix (pushpr.go) forbids -- there the bug
		// was re-deriving the SAME decision a signal had already frozen;
		// here the two reads are of two different sessions' egress modes,
		// separated by however long the snapshot has sat unused, and
		// neither one may be cached across that gap.
		//
		// Mirrors the Docker-required downgrade immediately above:
		// downgrading to a fresh Spawn, never refusing the session
		// outright, keeps §10-P2's "never block a spawn" intact -- the
		// session still gets a live sandbox, just without whatever
		// (untrusted, in this one case) state the snapshot would have
		// restored.
		if action.Kind == sandbox.SpawnActionRestore && !sandboxRow.SnapshotSuppressedInShadow &&
			a.stores.outbox.WithTx(tx).ResolveEffectiveMode(ctx, a.sessionID) {
			a.logger.Warn("sessionactor: refusing snapshot restore into a shadow session: the snapshot's own shadow bit is absent/false, treated as live (§30.4(3)); forcing a fresh spawn instead",
				"session_id", a.sessionID.String(), "snapshot_id", action.SnapshotImageID)
			refusal = shadowRestoreRefusal(sandboxRow, action.SnapshotImageID)
			action = sandbox.SpawnAction{Kind: sandbox.SpawnActionSpawn}
		}
	}

	// Technical plan §35.5b: a restore that is still a restore is decided
	// on what the snapshot holds, as the agent that minted it reported it,
	// the runtime it was minted under included, which must be the
	// session's. Compatible and unknown restore; incompatible spawns fresh,
	// and the Spawn arm writes the warning and clears the snapshot.
	if action.Kind == sandbox.SpawnActionRestore {
		restoreDecision, refusal = evaluateSnapshotRestore(sandboxRow, action.SnapshotImageID, sessionAgentRuntime(sessionRow))
		if refusal != nil {
			action = sandbox.SpawnAction{Kind: sandbox.SpawnActionSpawn}
		}
	}

	// Technical plan §6.4, §27.1: a restore that is still a restore crosses
	// no boundary of the repository's hooks -- a session that skips them
	// never restores a snapshot whose agent or gen ran them, and one that
	// runs them never restores one whose gen skipped them
	// (repohooksgate.go). Decided here, before the restored gen boots: the
	// dispatch gate only sees a gen after its boot. A rotation's restore is
	// this one too, so a rotation of such a session never restores a
	// snapshot this refuses; it spawns fresh instead.
	if action.Kind == sandbox.SpawnActionRestore {
		if hooksRefusal := a.repoHooksRestoreRefusal(ctx, tx, sessionRow, sandboxRow, action.SnapshotImageID); hooksRefusal != nil {
			refusal, restoreDecision = hooksRefusal, nil
			action = sandbox.SpawnAction{Kind: sandbox.SpawnActionSpawn}
		}
	}

	// Technical plan §35.3: the claim that replaces a gen the runway gate
	// rotated (runway.go) is this ordinary decision's, and says what it did:
	// a restore of the rotation's own snapshot, a restore of the one before
	// it -- the rotation's was never recorded -- which writes the fallback
	// warning in this claim's transaction, or a fresh spawn, a fresh
	// lineage, which writes the lineage notice instead (a refused restore
	// writes its own above, which stands for it; §35.5). Read off the
	// replaced row, before the claim's upsert clears its rotation.
	wasRotating := hasSandbox && rotating(sandboxRow)

	switch action.Kind {
	case sandbox.SpawnActionSpawn:
		plan, err := a.planFreshSpawn(ctx, tx, sessionRow, hasSandbox, sandboxRow, now)
		if err != nil || plan == nil {
			return plan, err
		}
		if wasRotating {
			plan.rotation = &rotationOutcome{outcome: rotationOutcomeFresh, retiredGen: sandboxRow.Gen}
		}
		// Technical plan §35.5: a fresh spawn holds no runtime
		// conversation, so the session's recorded id is forgotten, and the
		// claim decides, on the row it replaces, whether it starts a fresh
		// lineage, marking its gen when it does, and writes the one notice
		// the loss owes: the refused restore's warning, or the lineage
		// notice (continuity.go).
		if plan.lineage, err = a.decideFreshLineage(ctx, tx, sandboxRow, hasSandbox, plan.gen, refusal, wasRotating, dockerRequired); err != nil {
			return nil, err
		}
		if err := a.noticeFreshSpawn(ctx, tx, plan, refusal); err != nil {
			return nil, err
		}
		if refusal != nil {
			plan.restoreDecision = restoreDecision
		}
		return plan, nil
	case sandbox.SpawnActionRestore:
		// Only reachable when hasSandbox is true (EvaluateSpawnDecision's
		// own Restore branch requires SnapshotImageID != "" AND status in
		// {Stopped, Failed, Stale} -- none of which a brand-new,
		// no-sandbox-row session can have), so sandboxRow is a real,
		// already-loaded row here, not the zero value.
		plan, err := a.planRestore(ctx, tx, sessionRow, sandboxRow, action.SnapshotImageID, now)
		if err != nil {
			return nil, err
		}
		plan.restoreDecision = restoreDecision
		// Technical plan §35.5: whether the snapshot was minted under the
		// conversation the session's prompts name. Counted, and the
		// session then names the conversation the snapshot holds when
		// that was recorded for it (reseatRestoredConversation): a fresh
		// spawn since may have forgotten it, or a fresh lineage named its
		// own. The outcome itself never marks, announces or recaps.
		plan.restoreConversation = classifyRestoreConversation(sandboxRow, action.SnapshotImageID, sessionRow)
		if err := a.reseatRestoredConversation(ctx, tx, plan.restoreConversation); err != nil {
			return nil, err
		}
		// A snapshot a fresh lineage minted before its recap reached it
		// brings back a runtime that never received the recap: the
		// restored gen is marked (continuity.go).
		if plan.lineage, err = a.decideRestoreLineage(ctx, tx, sandboxRow, plan.gen, action.SnapshotImageID); err != nil {
			return nil, err
		}
		if wasRotating {
			outcome := rotationOutcomeRotated
			if !rotationSnapshotTaken(sandboxRow) {
				outcome = rotationOutcomeFellBack
				if err := a.recordRotationFallback(ctx, tx, plan.gen, sandboxRow.Gen, action.SnapshotImageID, snapshotMintedAt(sandboxRow)); err != nil {
					return nil, err
				}
			}
			plan.rotation = &rotationOutcome{outcome: outcome, retiredGen: sandboxRow.Gen, snapshotID: action.SnapshotImageID}
		}
		return plan, nil
	case sandbox.SpawnActionResume:
		// Only reachable when hasSandbox is true (EvaluateSpawnDecision's
		// own Resume branch requires ProviderObjectID != "" AND status in
		// {Stopped, Stale} -- none of which a brand-new, no-sandbox-row
		// session can have), mirroring SpawnActionRestore's own identical
		// reasoning above.
		return a.planResume(ctx, tx, sandboxRow, action.ProviderObjectID, now)
	default:
		// Skip/Wait are genuine, expected outcomes (cooldown, already in
		// progress, circuit breaker, ...). Spawn, Restore, and Resume are
		// all handled above --
		// this default case exists so a future SpawnActionKind addition
		// fails safely into a no-op (logged) rather than being silently
		// mishandled by one of the cases above.
		if hasSandbox && action.Kind == sandbox.SpawnActionSkip && sandbox.State(sandboxRow.Status) == sandbox.StateSnapshotting {
			return nil, a.logHeldBehindSnapshot(ctx, tx, sandboxRow)
		}
		a.logger.Info("sessionactor: spawn decision is not Spawn/Restore/Resume this round; no-op",
			"kind", action.Kind.String(), "reason", action.Reason)
		return nil, nil
	}
}

// logHeldBehindSnapshot logs a turn held behind its sandbox's snapshot
// (EvaluateSpawnDecision's snapshotting Skip), with the gen and how long
// the sandbox has been snapshotting, read from the sandbox_status event
// that recorded the change (postgres.EventStore.SandboxStatusAge). Since
// the runway gate (runway.go) decides a pending turn's evaluation of a
// snapshotting sandbox, and bounds it by SnapshotReportWait, only a turn in
// flight re-sent to a snapshotting gen reaches this Skip; such a turn is
// still bounded by its own turn_deadline. A failed read fails the
// evaluation, as any read in it does.
func (a *Actor) logHeldBehindSnapshot(ctx context.Context, tx pgx.Tx, row sqlcgen.Sandbox) error {
	seconds, known, err := a.stores.event.WithTx(tx).SandboxStatusAge(ctx, a.sessionID, row.Gen, row.Status)
	if err != nil {
		return fmt.Errorf("sessionactor: read how long the sandbox has been snapshotting: %w", err)
	}
	attrs := []any{"gen", row.Gen, "pending_snapshot_message_id", stringOrEmpty(row.PendingSnapshotMessageID)}
	if known {
		attrs = append(attrs, "snapshotting_seconds", seconds)
	} else {
		attrs = append(attrs, "snapshotting_seconds_unknown", true)
	}
	a.logger.Info(snapshotHeldLogMessage, attrs...)
	return nil
}

// refuseIfSubstrateUnsupported implements §27.5's own dispatch-time
// half of the "fail-closed, twice" rule (§27.5/§27.6, brief point A):
// re-checked HERE, immediately before tryPlanSpawn is about to attempt a
// REAL spawn/restore/resume against a.provider, using the SAME pure
// decision (environment.CheckSubstrateCapabilities)
// httpapi.CreateSessionCore's own up-front check (checkSubstrateCapabilitiesUpFront,
// create.go) already ran once at session-creation time.
//
// This is a genuinely SEPARATE, independent check, not a re-use of that
// earlier result: the two run against fresh reads at two different
// times, from two different processes/call paths, and either one being
// disabled (or buggy) must not silently disable the other's own
// protection. Concretely, the gap this closes that a single up-front
// check alone cannot: an operator can reconfigure the deployment's
// SandboxProvider (or a provider's own capability set can genuinely
// change) at any point AFTER a docker/enforced-egress session was
// already created -- the FIRST spawn attempt for that session, and
// every respawn/restore/resume after it (this is tryPlanSpawn, the
// entire spawn path §27.5/§27.6's own brief names, not just the very
// first call), re-reads both the Environment's own current requirement
// and the provider's own current Capabilities fresh, every time, rather
// than trusting whatever was true when the session was first created.
//
// caps is the SAME ports.Capabilities value tryPlanSpawn's own caller
// already read from a.provider (its own single call site, immediately
// above) -- passed in rather than re-read a second time here, so this
// check can never observe a DIFFERENT provider snapshot than the one
// EvaluateSpawnDecision itself just reasoned over.
//
// On failure, this refuses the ENTIRE spawn attempt with a spawnRefusal
// -- deliberately NOT sandbox.SpawnActionSkip's own silent (nil, nil)
// shape: a Skip looks identical to an ordinary, expected
// cooldown/in-progress no-op, but a docker/enforced-egress session whose
// requirement the provider cannot honor is a genuine, persistent
// misconfiguration that must be loud (logged at Error). tryPlanSpawn hands
// the refusal to endTurnsOnSpawnRefusal, which ends the session's open
// turns with its reason in the same transaction: retrying the same
// evaluation would only repeat it (technical plan §2's dispatch timer
// would bring it back every claim window), and a turn left pending
// forever would look, from the outside, exactly like a session that is
// merely waiting its turn. A read of the Environment that fails is not a
// refusal: it is returned as it is, and the evaluation backs off.
//
// Returns the resolved dockerRequired alongside the error (even on a nil
// error) so its one caller (tryPlanSpawn) can also apply §27.8's own
// restore-downgrade decision without a second Environment lookup.
func (a *Actor) refuseIfSubstrateUnsupported(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, caps ports.Capabilities) (dockerRequired bool, err error) {
	_, dockerRequired, egressPolicy, err := a.environmentSubstrate(ctx, tx, sessionRow.EnvironmentID)
	if err != nil {
		return false, fmt.Errorf("sessionactor: resolve substrate requirements for dispatch-time capability re-check: %w", err)
	}

	if err := environment.CheckSubstrateCapabilities(dockerRequired, egressPolicy.RequiresEnforcement(), caps.DockerInSandbox, caps.EgressPolicy); err != nil {
		a.logger.Error("sessionactor: refusing to spawn: configured provider cannot honor this Environment's substrate requirements (§27.5/§27.6 dispatch-time fail-closed re-check)",
			"session_id", a.sessionID.String(), "error", err)
		if capability, ok := environment.RefusedCapability(err); ok {
			a.owedOnCommit(func(ctx context.Context) { platform.CountSandboxCapabilityRefused(ctx, capability) })
		}
		return dockerRequired, &spawnRefusal{
			reason: fmt.Sprintf("the configured sandbox provider cannot honor this session's environment: %v", err),
			warning: fmt.Sprintf("This session's open turns were ended: the configured sandbox provider cannot honor its environment (%v). "+
				"An admin can change the provider or the environment; then send the turn again.", err),
			notAssessed: reviewcheck.NotAssessedSubstrateUnsupported,
		}
	}
	return dockerRequired, nil
}

// rolloutDecisionForSession resolves sessionRow's own repos (its JSON
// `repos` column) into []rollout.RepoAdmission facts via repoSettings,
// then returns rollout.Decide's own verdict for a.rolloutMode -- the ONE
// resolution shared, byte-for-byte, by BOTH of this Step's own dispatch-
// side rollout re-checks: refuseIfRolloutUnenrolled (tryPlanSpawn's own
// spawn/restore/resume re-check, below) and rolloutRefusalForDispatch
// (executeDispatch's own turn-dispatch re-check, this file's own "single
// placement" fix for the gap an adversarial review found -- see that
// function's own doc comment). Sharing this one resolution is what keeps
// the two gates from ever drifting to a different definition of
// "enrolled" from one another; only what surrounds it (which tx/pool the
// repo_settings read runs on, and what happens on refusal) differs
// between the two callers.
//
// repoSettings is a parameter, not always a.stores.repoSettings directly,
// because the two callers need different connection scoping:
// refuseIfRolloutUnenrolled runs INSIDE tryPlanSpawn's own transact (a
// real spawn/restore/resume write follows, on the SAME tx, if this
// admits), so it passes a.stores.repoSettings.WithTx(tx); executeDispatch
// runs OUTSIDE any transaction entirely (this file's own top "#
// Sequencing" comment: no real I/O call may run while a transact's own
// FOR UPDATE lock is held, and by the time executeDispatch runs the
// turn's own Pending->Dispatched->Processing transact has already
// committed and returned -- there is no transaction left to join), so it
// passes the actor's own pool-backed a.stores.repoSettings instead,
// mirroring resolveAndSetImage's own identical no-tx store-read shape
// (imageresolve.go).
//
// transient (Phase 6 audit fix, Finding 4) mirrors
// httpapi.checkRolloutGate's own readErrored-tracking precedent
// (rolloutgate.go): true only when decision.RepoFullName -- the SPECIFIC
// repo rollout.Decide's own "first not-enrolled repo" rule stopped at --
// was forced to Enrolled == false by a genuine repo_settings READ error,
// never by a demonstrated policy fact (an absent row, an explicit
// sessions_enabled=false row, or a URL that could never resolve at all --
// none of which can ever produce a different answer on retry, mirroring
// checkRolloutGate's own identical reasoning). Meaningless when
// decision.Admitted is true; both callers below only consult it after
// confirming a refusal. Failing closed and marking a refusal as a
// permanent policy decision are two different properties -- see
// §32.5's own "Fail-closed and terminal are different properties" -- and
// before this fix, this function's dispatch-side callers conflated them
// exactly the way checkRolloutGate itself used to before its own
// adversarial-review fix (rolloutgate.go's own top comment).
func (a *Actor) rolloutDecisionForSession(ctx context.Context, repoSettings *postgres.RepoSettingsStore, sessionRow sqlcgen.Session) (decision rollout.Decision, transient bool, err error) {
	var repos []struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(sessionRow.Repos, &repos); err != nil {
		return rollout.Decision{}, false, fmt.Errorf("sessionactor: rollout re-check: unmarshal session repos: %w", err)
	}

	admissions := make([]rollout.RepoAdmission, 0, len(repos))
	readErrored := make([]bool, 0, len(repos))
	for _, repo := range repos {
		// Audit-hardening precedent (imageresolve.go's own
		// repoAccessAllowedForSpawn, pushpr.go, contractdrift.go):
		// CheckRepoHost FIRST, then ParseOwnerRepo -- reposource.
		// ParseOwnerRepo is deliberately host-agnostic (its own doc
		// comment), so without this pairing a spoofed cross-host URL
		// sharing an enrolled repo's own owner/repo path would silently
		// derive that SAME enrolled identity here too.
		if err := reposource.CheckRepoHost(repo.URL, ports.SupportedSourceControlHosts()...); err != nil {
			a.logger.Warn("sessionactor: rollout re-check: repo url does not name a supported source-control host; treating as not enrolled",
				"session_id", a.sessionID.String(), "url", repo.URL, "error", err)
			admissions = append(admissions, rollout.RepoAdmission{FullName: repo.URL, Enrolled: false})
			readErrored = append(readErrored, false)
			continue
		}

		owner, name, err := reposource.ParseOwnerRepo(repo.URL)
		if err != nil {
			a.logger.Warn("sessionactor: rollout re-check: parse owner/repo from clone url failed; treating as not enrolled",
				"session_id", a.sessionID.String(), "error", err)
			admissions = append(admissions, rollout.RepoAdmission{FullName: repo.URL, Enrolled: false})
			readErrored = append(readErrored, false)
			continue
		}
		fullName := owner + "/" + name

		row, err := repoSettings.Get(ctx, fullName)
		switch {
		case err == nil:
			admissions = append(admissions, rollout.RepoAdmission{FullName: fullName, Enrolled: row.SessionsEnabled})
			readErrored = append(readErrored, false)
		case errors.Is(err, pgx.ErrNoRows):
			admissions = append(admissions, rollout.RepoAdmission{FullName: fullName, Enrolled: false})
			readErrored = append(readErrored, false)
		default:
			// A genuine read error -- fail-closed (§32, mirroring
			// checkRolloutGate's own identical C3 precedent), never
			// treated as "no row, so unenrolled" without comment.
			// readErrored records this SPECIFICALLY so the transient
			// return value below can tell a degraded read apart from a
			// demonstrated policy fact -- mirrors checkRolloutGate's own
			// identical readErrored tracking (rolloutgate.go).
			a.logger.Warn("sessionactor: rollout re-check: read repo_settings failed; failing closed (treating as not enrolled)",
				"session_id", a.sessionID.String(), "repo", fullName, "error", err)
			admissions = append(admissions, rollout.RepoAdmission{FullName: fullName, Enrolled: false})
			readErrored = append(readErrored, true)
		}
	}

	decision = rollout.Decide(a.rolloutMode, admissions)
	if !decision.Admitted {
		// rollout.Decide's own doc comment: "refuses on the FIRST [repo]
		// that is not [enrolled]" -- mirrored here, over the SAME
		// admissions slice in the SAME order, so transient always
		// describes exactly the repo Decide's own decision.RepoFullName
		// names, never a different one a later, unrelated read error
		// happened to touch (mirrors checkRolloutGate's own identical
		// refusalIsTransient derivation, rolloutgate.go).
		for i, adm := range admissions {
			if !adm.Enrolled {
				transient = readErrored[i]
				break
			}
		}
	}
	return decision, transient, nil
}

// refuseIfRolloutUnenrolled implements §10's own dispatch-time half
// of the "fail-closed, twice" rule (§10 Phase 6, §32): re-checked HERE,
// immediately before tryPlanSpawn is about to attempt a REAL
// spawn/restore/resume against a.provider, using the SAME pure decision
// (internal/domain/rollout.Decide) httpapi.CreateSessionOnTx's own
// creation-time gate (checkRolloutGate, internal/adapters/inbound/httpapi/
// rolloutgate.go) already ran once at session-creation time -- mirroring
// refuseIfSubstrateUnsupported's own identical "one pure function, two
// independent call sites" shape immediately above, one Step later.
//
// This is HALF of what makes §32's own documented rollback bound real --
// see rolloutRefusalForDispatch's own doc comment (executeDispatch,
// below) for the other half, closing the gap an adversarial review found
// in this function's own original scope: this only ever runs on the
// branch of planDispatch that is about to attempt a fresh
// spawn/restore/resume (tryPlanSpawn), never on the branch that dispatches
// a Pending turn to an ALREADY-live Ready/Suspect sandbox -- exactly the
// path a re-review turn on an existing PR session takes (the REUSE
// branch, internal/adapters/inbound/github's own coalesce.go), which
// never touches tryPlanSpawn, or httpapi.CreateSessionOnTx, again.
//
// a.rolloutMode is re-read from this SAME in-memory Actor field every
// call (not re-queried from Postgres -- platform.Config is process-wide,
// boot-time config, not a runtime-mutable row) -- fresh relative to
// sessionRow's own repo_settings lookup (rolloutDecisionForSession,
// above), which IS re-read from Postgres on tx every single call, so a
// repo de-enrolled between two consecutive dispatch attempts for the SAME
// session is caught on the very next one.
//
// On refusal, this returns a spawnRefusal -- deliberately NOT
// sandbox.SpawnActionSkip's own silent (nil, nil) shape, mirroring
// refuseIfSubstrateUnsupported's own identical reasoning: a Skip looks
// identical to an ordinary, expected cooldown/in-progress no-op, but a
// session whose own repo has been de-enrolled is a genuine policy state
// that must be loud (logged at Error, counted). tryPlanSpawn hands it to
// endTurnsOnSpawnRefusal, which ends the session's open turns forward
// with the same reason text the turn-dispatch-time refusal writes
// (executeDispatch), so the refusal is made, and counted, once per turn
// set rather than once per retry: re-enrolling the repo lets the next
// turn a person creates run. A repo_settings read that failed is not a
// fact about the repo: it is returned as a plain error, and the
// evaluation backs off (handleEnsureDispatched's backOffDispatchTimer).
//
// Phase 6 audit fix (Finding 4): this refusal now ALSO increments
// session_rollout_refused_total (recordRolloutRefusal, opsmetrics.go) --
// the SAME instrument httpapi.checkRolloutGate already increments for
// its own session-creation-time refusals, previously never touched by
// this, the dispatch-time half of the identical mechanism. The log line
// grows a "transient" attribute, and the counter increments ONLY when
// transient is false -- a refusal rolloutDecisionForSession's own
// readErrored tracking attributes to a genuine repo_settings read error,
// not a demonstrated "not enrolled" fact, must never count here, for the
// exact reason checkRolloutGate's own doc comment gives for its
// identical rule (§32.5/§32.7).
func (a *Actor) refuseIfRolloutUnenrolled(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session) error {
	if a.rolloutMode != rollout.ModeCohort {
		return nil
	}

	decision, transient, err := a.rolloutDecisionForSession(ctx, a.stores.repoSettings.WithTx(tx), sessionRow)
	if err != nil {
		// A structurally malformed repos column: no retry reads it any
		// differently, so it is refused as a fact, exactly as
		// rolloutRefusalForDispatch refuses it at turn-dispatch time.
		a.logger.Error("sessionactor: spawn-time rollout re-check: resolve admission decision failed; failing closed (refusing spawn)",
			"session_id", a.sessionID.String(), "error", err)
		a.recordRolloutRefusal(ctx, string(sessionRow.SpawnSource))
		return rolloutSpawnRefusal("<unresolvable repos>")
	}
	if decision.Admitted {
		return nil
	}

	a.logger.Error("sessionactor: refusing to spawn: configured repo is not enrolled in the cohort rollout (§10 Phase 6, §32 dispatch-time fail-closed re-check)",
		"session_id", a.sessionID.String(), "repo", decision.RepoFullName, "transient", transient)
	if transient {
		// A repo_settings read that failed: not a fact about the repo. The
		// evaluation fails, its transaction rolls back, and
		// handleEnsureDispatched backs the dispatch timer off.
		return fmt.Errorf("sessionactor: dispatch-time rollout re-check failed: repo %q could not be read (transient)", decision.RepoFullName)
	}
	a.recordRolloutRefusal(ctx, string(sessionRow.SpawnSource))
	return rolloutSpawnRefusal(decision.RepoFullName)
}

// rolloutSpawnRefusal is the spawnRefusal for repo, one the cohort
// rollout does not admit.
func rolloutSpawnRefusal(repo string) *spawnRefusal {
	return &spawnRefusal{
		reason: fmt.Sprintf("repo %q not enrolled in cohort rollout", repo),
		warning: fmt.Sprintf("This session's open turns were ended: its repository %q is not enrolled in this deployment's rollout, so no sandbox could be started. "+
			"An admin can enroll the repository; then send the turn again.", repo),
		notAssessed: reviewcheck.NotAssessedRolloutNotEnrolled,
	}
}

// sandboxGen is the session's sandbox gen as a warning carries it: 0 with
// no sandbox row yet.
func sandboxGen(sandboxRow sqlcgen.Sandbox, hasSandbox bool) int {
	if !hasSandbox {
		return 0
	}
	return int(sandboxRow.Gen)
}

// spawnRefusal is a spawn-time policy refusal: a fact about the session
// that no retry of the same evaluation changes -- a repo an administrator
// revoked, a repo the cohort rollout does not admit, an environment the
// configured provider cannot honor (technical plan §31.4, §27.5, §32).
// refuseIfRepoRevoked, refuseIfSubstrateUnsupported and
// refuseIfRolloutUnenrolled return it; tryPlanSpawn hands it to
// endTurnsOnSpawnRefusal. Anything else those gates return is transient.
type spawnRefusal struct {
	// reason is the human-readable cause, carried into each ended turn's
	// synthetic execution_complete -- the same text the turn-dispatch-time
	// refusal writes (executeDispatch).
	reason string
	// warning is the session warning (the banner) recorded once for the
	// refusal: what ended the turns, and what an admin can do about it.
	warning string
	// notAssessed names the refusal on an ended review attempt's check,
	// so it closes as not assessed with that reason.
	notAssessed reviewcheck.NotAssessedReason
}

func (r *spawnRefusal) Error() string { return "sessionactor: spawn refused: " + r.reason }

// endTurnsOnSpawnRefusal settles a refused spawn inside the evaluation's
// own transaction (technical plan §2, §3.3). For a spawnRefusal it ends
// every open turn of the session forward and returns nil, so the
// transaction commits -- with the dispatch timer planDispatch deleted
// first -- and nothing re-evaluates the same refusal: no pump delivery
// comes back for it, and the actor can idle out. Every open turn needed
// the sandbox the refusal is about: a pending turn could not be sent
// anywhere else, and a spawn is only attempted for a turn in flight when
// its sandbox is dead or stuck. Each turn goes through the turn machine's
// own edge to Failed: turn.TriggerAbandon from pending or dispatched (the
// session's failure reason reads never_started, as for any turn given up
// on before it reached a sandbox), turn.TriggerTimeout from processing,
// the edge failDispatchedTurn uses when the turn-dispatch-time refusal
// ends a turn already processing (executeDispatch). Each gets the
// synthetic execution_complete that refusal writes, with the same reason
// text, and the channel notice (enqueueOutboxNotification, as
// refuseAtDispatch calls it) that each path ending a turn enqueues
// -- completeProcessingTurn, handleTurnDeadlineTimer, cancelStoppedTurns,
// refuseAtDispatch, failDispatchedTurn: the Slack or Linear "Turn
// failed" message, and for a review attempt the check closed as not
// assessed with the refusal named -- the notice turn_deadline used to
// send for a turn in flight before this deleted that timer. One session warning (the banner) names the refusal and what
// an admin can do, and the session's status is re-derived. The workflow
// hook is OnTurnRefused, never OnTurnCompleted: a refusal read as a
// blocked outcome could follow a blocked edge and queue the same refused
// step again, re-arming the dispatch timer in this very transaction.
//
// Any other error -- a read that failed, including a transient rollout
// read -- is returned as it is: the evaluation fails, its transaction
// rolls back with the timer's delete, and handleEnsureDispatched backs the
// timer off instead (backOffDispatchTimer).
func (a *Actor) endTurnsOnSpawnRefusal(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, gen int, err error, now time.Time) error {
	var refusal *spawnRefusal
	if !errors.As(err, &refusal) {
		return err
	}
	turns, err := a.stores.turn.WithTx(tx).ListForSession(ctx, a.sessionID)
	if err != nil {
		return fmt.Errorf("sessionactor: list turns: %w", err)
	}
	overrides := map[pgtype.UUID]turn.Summary{}
	endedProcessing := false
	for _, t := range turns {
		from := turn.State(t.Status)
		if turn.IsTerminal(from) {
			continue
		}
		trig := turn.TriggerAbandon
		if from == turn.StateProcessing {
			trig = turn.TriggerTimeout
			endedProcessing = true
		}
		to, err := turn.Transition(from, trig)
		if err != nil {
			return fmt.Errorf("sessionactor: end turn %s on a refused spawn: %w", t.ID.String(), err)
		}
		if _, err := a.turnWrites(tx).End(ctx, sqlcgen.UpdateTurnStatusParams{
			ID:          t.ID,
			Status:      sqlcgen.TurnStatus(to),
			CompletedAt: pgtype.Timestamptz{Time: now, Valid: true},
		}, from, trig); err != nil {
			return fmt.Errorf("sessionactor: update turn status: %w", err)
		}
		workflowengine.OnTurnRefused(ctx, a.workflowDeps(tx), sessionRow, t.ID, refusal.reason)
		if turn.RequiresSyntheticExecutionComplete(trig) {
			if err := a.appendEvent(ctx, tx, "execution_complete", syntheticExecutionComplete(t.ID, from, refusal.reason)); err != nil {
				return err
			}
		}
		failureReason, _ := turn.DeriveFailureReason(from, trig)
		if err := a.enqueueOutboxNotification(ctx, tx, sessionRow, trig, failureReason, t, nil, refusal.notAssessed); err != nil {
			return err
		}
		overrides[t.ID] = turn.Summary{Status: to, FailureReason: failureReason}
		a.logger.Warn("sessionactor: turn ended: the spawn it needed was refused",
			"turn_id", t.ID.String(), "from", string(from), "reason", refusal.reason)
	}
	if len(overrides) > 0 {
		if err := a.recordSessionWarning(ctx, tx, gen, refusal.warning); err != nil {
			return err
		}
		if err := a.persistDerivedSessionStatus(ctx, tx, summariesWithOverrides(turns, overrides)); err != nil {
			return err
		}
	}
	if endedProcessing {
		return a.deleteTimer(ctx, tx, TimerTurnDeadline)
	}
	return nil
}

// replacedBy is what a claim that applies trigger records for the gen it
// supersedes (sandbox_history.replaced_by, technical plan §51.5),
// wasRotating being whether that gen was rotating.
func replacedBy(trigger sandbox.Trigger, wasRotating bool) *string {
	replacement := string(sandbox.ReplacementFor(trigger.Kind, wasRotating))
	return &replacement
}

// planFreshSpawn implements design decision 3a's own write (token mint,
// upsert, arm connecting_deadline, assemble a Fresh-boot-mode
// SessionConfig) for the plain SpawnActionSpawn case -- pulled out of
// tryPlanSpawn's own body so planRestore (below) can share its structure
// without a blind copy-paste. Also validates the (from, trigger, gen) edge
// via sandbox.Transition before writing (§11's own hard rule, "every state
// transition goes through the machine's transition table") -- see
// planRestore's own doc comment below for why this validation is now
// shared by both paths.
func (a *Actor) planFreshSpawn(
	ctx context.Context, tx pgx.Tx,
	sessionRow sqlcgen.Session, hasSandbox bool, sandboxRow sqlcgen.Sandbox,
	now time.Time,
) (*spawnPlan, error) {
	// §11's own hard rule applies here just as much as anywhere else:
	// EvaluateSpawnDecision (tryPlanSpawn, above) is a pure decision
	// function, not the state machine's own authority on whether this
	// particular (from, trigger) edge is actually legal -- that authority
	// is sandbox.Transition alone. fromState/currentGen mirror exactly
	// what tryPlanSpawn's own spawnState was built from (never recomputed
	// a second, possibly-inconsistent way); newGen is computed Go-side
	// but must -- and, by construction, does -- match what
	// UpsertForSpawn's own SQL (gen = sandboxes.gen + 1, or 1 on a fresh
	// insert) independently computes for the exact same row, since both
	// run inside this same already-open transact, which already holds
	// the FOR UPDATE lock on the session row (transact's own
	// GetActorEpochForUpdate) that serializes every writer of this
	// session's sandbox row -- no concurrent writer can interleave
	// between this read and UpsertForSpawn's write below.
	fromState := sandbox.StatePending
	currentGen := 0
	if hasSandbox {
		fromState = sandbox.State(sandboxRow.Status)
		currentGen = int(sandboxRow.Gen)
	}
	newGen := currentGen + 1

	var chosenTrigger sandbox.Trigger
	switch fromState {
	case sandbox.StatePending, sandbox.StateStopped, sandbox.StateFailed, sandbox.StateStale:
		// A genuinely fresh/terminal-state respawn -- no snapshot/resume
		// available (see TriggerSpawn's own doc comment).
		chosenTrigger = sandbox.SpawnTrigger(newGen)
	case sandbox.StateSpawning, sandbox.StateConnecting, sandbox.StateBooting, sandbox.StateReady:
		// EvaluateSpawnDecision's own two recovery carve-outs: a spawn/
		// connect interrupted before the sandbox ever connected, or a
		// Ready sandbox whose WebSocket never reconnected. Abandoning a
		// stuck-but-live sandbox is worth a distinct, observable log line
		// -- unlike an ordinary spawn, this is giving up on something
		// that was (or claimed to be) alive.
		chosenTrigger = sandbox.ForceRespawnTrigger(newGen)
		a.logger.Warn("sessionactor: sandbox stuck in a live state past its recovery window; force-respawning",
			"session_id", a.sessionID.String(), "from_status", string(fromState),
			"gen", currentGen, "new_gen", newGen)
	default:
		// StateSuspect and StateSnapshotting can never reach here:
		// EvaluateSpawnDecision's own Suspect and Snapshotting branches
		// always return Skip (no staleness carve-out), so action.Kind
		// would already be SpawnActionSkip, not SpawnActionSpawn, and this
		// function would have returned above. (Snapshotting used to reach
		// here, failing every evaluation of a turn queued behind a
		// post-turn snapshot: TestHandleEnsureDispatched_
		// PendingTurnWhileSnapshotting_HeldNoErrorNoBackoff.)
		// Any OTHER unrecognized status reaching here means
		// EvaluateSpawnDecision's own logic and this trigger-selection
		// switch have drifted out of sync -- fail loudly rather than fall
		// through to an unvalidated write.
		return nil, fmt.Errorf("sessionactor: spawn decision returned Spawn from unexpected status %q; no legal trigger for it", fromState)
	}

	if _, err := sandbox.Transition(fromState, currentGen, chosenTrigger); err != nil {
		return nil, fmt.Errorf("sessionactor: sandbox transition validation for spawn (from=%s trigger=%s gen=%d->%d): %w",
			fromState, chosenTrigger.Kind, currentGen, newGen, err)
	}

	token, err := platform.GenerateToken()
	if err != nil {
		return nil, fmt.Errorf("sessionactor: generate sandbox token: %w", err)
	}
	tokenHash := hashSandboxToken(token)

	// §35.2: a spawn, a force-respawn included, is a new provider object,
	// so it gets a fresh deadline, stamped in the upsert that creates its
	// gen.
	lifetimeSeconds, lifetimeKind, err := a.sandboxLifetimeSeconds(ctx, tx)
	if err != nil {
		return nil, err
	}
	row, err := a.sandboxWrites(tx).UpsertForSpawn(ctx, sqlcgen.UpsertSandboxForSpawnParams{
		SessionID:       a.sessionID,
		TokenHash:       &tokenHash,
		LifetimeSeconds: lifetimeSeconds,
		ReplacedBy:      replacedBy(chosenTrigger, hasSandbox && rotating(sandboxRow)),
	})
	if err != nil {
		return nil, fmt.Errorf("sessionactor: upsert sandbox for spawn: %w", err)
	}

	// Arm connecting_deadline now, at spawn-write time -- closing an
	// honest pre-existing gap (nothing armed this timer in production
	// before this Step, since nothing called CreateSandbox in production
	// before this Step either): without it, a spawn that never connects
	// would never be noticed by any watchdog.
	if err := a.armTimer(ctx, tx, TimerConnectingDeadline, now.Add(a.timeouts.FirstConnectBudget)); err != nil {
		return nil, err
	}

	cfg, counterReview, err := a.assembleSessionConfig(ctx, tx, sessionRow, int(row.Gen), token, row.ID.String(), sessionconfig.SessionConfigBootModeFresh)
	if err != nil {
		return nil, fmt.Errorf("sessionactor: assemble session config: %w", err)
	}
	// Technical plan §6.4, §27.1: what this gen is told of the
	// repository's hooks, recorded with the gen (repohooksgate.go).
	if err := a.stores.sandbox.WithTx(tx).RecordRepoHooksTold(ctx, a.sessionID, row.Gen, cfg.SkipRepoHooks); err != nil {
		return nil, fmt.Errorf("sessionactor: record what the gen is told of the repository's hooks: %w", err)
	}
	// Technical plan §45.2, §26.4: what this gen is told of its
	// counter-reviewer, recorded with the gen, for the verdicts it posts.
	if err := a.recordCounterReviewPin(ctx, tx, row.Gen, counterReview); err != nil {
		return nil, err
	}

	// Docker/EgressPolicy are threaded from cfg's own just-assembled
	// fields (§27.5/§27.6) -- the SAME deliberate top-level
	// duplication Gen already has, above: a provider must be able to act
	// on either without ever parsing the opaque SessionConfig document.
	// spec.Validate() below is what catches the two copies ever
	// diverging (it already did, once, during this Step's own
	// development -- see ports.DockerMismatchError/EgressPolicyMismatchError).
	spec := ports.CreateSpec{Gen: int(row.Gen), SessionConfig: cfg, Image: a.baseImage(), Docker: cfg.Docker, EgressPolicy: cfg.EgressPolicy}
	if err := spec.Validate(); err != nil {
		return nil, fmt.Errorf("sessionactor: invalid create spec: %w", err)
	}

	return &spawnPlan{
		gen: int(row.Gen), spec: spec, createdBy: sessionRow.CreatedBy, environmentID: sessionRow.EnvironmentID,
		lifetime: newLifetimeStamp("spawn", lifetimeKind, row),
	}, nil
}

// planRestore implements design decision 6's own restore-specific write.
// It reuses the EXACT SAME UpsertSandboxForSpawn upsert planFreshSpawn
// uses above -- that query's own doc comment already documents this dual
// purpose ("every spawn/restore increments sandbox.gen"), so no second,
// parallel SQL write is built here. The one difference design decision 6
// calls out: BootMode passed to assembleSessionConfig is SnapshotRestore,
// not Fresh. Both paths validate their own (from, trigger, gen) edge via
// sandbox.Transition before writing -- planFreshSpawn via sandbox.
// SpawnTrigger/ForceRespawnTrigger, this path via sandbox.RestoreTrigger --
// proving each trigger's own FROM-state/gen-fencing legality genuinely
// gates the write, rather than trusting EvaluateSpawnDecision's own coarser
// status check alone.
func (a *Actor) planRestore(
	ctx context.Context, tx pgx.Tx,
	sessionRow sqlcgen.Session, sandboxRow sqlcgen.Sandbox, snapshotImageID string,
	now time.Time,
) (*spawnPlan, error) {
	// newGen mirrors exactly what UpsertSandboxForSpawn's own SQL is about
	// to compute (gen = gen + 1) -- predicted here, in Go, purely so
	// sandbox.Transition can validate the (from, trigger, gen) edge BEFORE
	// any write happens. Safe to predict rather than race: this actor is
	// the session's own single writer (§2), so no concurrent write can
	// have changed sandboxRow.Gen between planDispatch's own read and this
	// call.
	newGen := int(sandboxRow.Gen) + 1
	trigger := sandbox.RestoreTrigger(newGen)
	if _, err := sandbox.Transition(sandbox.State(sandboxRow.Status), int(sandboxRow.Gen), trigger); err != nil {
		return nil, fmt.Errorf("sessionactor: sandbox transition restore (stopped/failed/stale->spawning): %w", err)
	}

	token, err := platform.GenerateToken()
	if err != nil {
		return nil, fmt.Errorf("sessionactor: generate sandbox token: %w", err)
	}
	tokenHash := hashSandboxToken(token)

	// §35.2, §35.3: a restore is a new provider object too, so it gets a
	// fresh deadline from the same upsert -- a fresh start date, which says
	// nothing about how old the snapshot's contents are.
	lifetimeSeconds, lifetimeKind, err := a.sandboxLifetimeSeconds(ctx, tx)
	if err != nil {
		return nil, err
	}
	row, err := a.sandboxWrites(tx).UpsertForSpawn(ctx, sqlcgen.UpsertSandboxForSpawnParams{
		SessionID:       a.sessionID,
		TokenHash:       &tokenHash,
		LifetimeSeconds: lifetimeSeconds,
		ReplacedBy:      replacedBy(trigger, rotating(sandboxRow)),
	})
	if err != nil {
		return nil, fmt.Errorf("sessionactor: upsert sandbox for restore: %w", err)
	}
	if int(row.Gen) != newGen {
		// Should be unreachable (this actor is this session's own single
		// writer, per §2 -- nothing else can have written to this row
		// between the Transition validation above and this same upsert) --
		// defensive, not an expected path.
		return nil, fmt.Errorf("sessionactor: restore gen mismatch: validated %d, upsert produced %d", newGen, row.Gen)
	}

	// Same reasoning as planFreshSpawn's own identical call: a restore
	// lands in the SAME Spawning state a fresh spawn does, so it needs the
	// SAME watchdog coverage while it waits to connect.
	if err := a.armTimer(ctx, tx, TimerConnectingDeadline, now.Add(a.timeouts.FirstConnectBudget)); err != nil {
		return nil, err
	}

	cfg, counterReview, err := a.assembleSessionConfig(ctx, tx, sessionRow, int(row.Gen), token, row.ID.String(), sessionconfig.SessionConfigBootModeSnapshotRestore)
	if err != nil {
		return nil, fmt.Errorf("sessionactor: assemble session config: %w", err)
	}
	// Technical plan §6.4, §27.1, §45.2: as planFreshSpawn's.
	if err := a.stores.sandbox.WithTx(tx).RecordRepoHooksTold(ctx, a.sessionID, row.Gen, cfg.SkipRepoHooks); err != nil {
		return nil, fmt.Errorf("sessionactor: record what the gen is told of the repository's hooks: %w", err)
	}
	if err := a.recordCounterReviewPin(ctx, tx, row.Gen, counterReview); err != nil {
		return nil, err
	}

	// Docker/EgressPolicy are threaded from cfg's own just-assembled
	// fields (§27.5/§27.6) -- the SAME deliberate top-level
	// duplication Gen already has, above: a provider must be able to act
	// on either without ever parsing the opaque SessionConfig document.
	// spec.Validate() below is what catches the two copies ever
	// diverging (it already did, once, during this Step's own
	// development -- see ports.DockerMismatchError/EgressPolicyMismatchError).
	spec := ports.CreateSpec{Gen: int(row.Gen), SessionConfig: cfg, Image: a.baseImage(), Docker: cfg.Docker, EgressPolicy: cfg.EgressPolicy}
	if err := spec.Validate(); err != nil {
		return nil, fmt.Errorf("sessionactor: invalid create spec: %w", err)
	}

	return &spawnPlan{
		gen: int(row.Gen), spec: spec, restore: true,
		snapshotID: ports.SnapshotID(snapshotImageID), createdBy: sessionRow.CreatedBy,
		environmentID: sessionRow.EnvironmentID,
		lifetime:      newLifetimeStamp("restore", lifetimeKind, row),
	}, nil
}

// planResume implements §3.2's own resume-specific write -- the FIRST
// step of the two-step shape sandbox.TriggerResume now has (state.go's
// own doc comment): an interim "claimed, in flight" write into Spawning,
// committed inside the caller's own transact, exactly like planFreshSpawn/
// planRestore's own identical first-step write, before any provider call
// happens. This is precisely the write whose ABSENCE the adversarial
// review this fix responds to exploited: without it, nothing marked a
// Stopped/Stale row as "a resume is already in flight," so a second actor
// instance for the same session could reach EvaluateSpawnDecision's own
// Resume branch a second time and call ResumeSandbox concurrently. Once
// this write commits, that same second actor's own EvaluateSpawnDecision
// call reads status==Spawning instead of Stopped/Stale and no-ops via its
// own existing SpawningTimeout-guarded Skip branch (spawndecision.go,
// untouched by this fix) -- the exact same protection a concurrent second
// spawn/restore attempt already gets. That guard measures from the last
// sign of life (max(created_at, last_seen_at)), so it only genuinely
// fires here because UpsertSandboxForSpawn's own ON CONFLICT branch
// resets last_seen_at to now() on every claim, including this one
// (postgres/queries/sandboxes.sql's own audit finding F3 fix) -- without
// that, a box resumed after sitting Stopped/Stale well past
// SpawningTimeout (the normal case for a resume) would still measure
// sinceLastSignOfLife from however long it already sat idle, and this
// guard would NOT skip.
//
// Reuses the EXACT SAME UpsertSandboxForSpawn upsert planFreshSpawn/
// planRestore already share -- that query's own doc comment ("every
// spawn/restore increments sandbox.gen") is now genuinely true of
// resume's own first step too: the Transition-validated target for
// TriggerResume IS Spawning now, so this upsert's hardcoded
// status='spawning' needs no post-hoc correction the way the OLD
// executeResume's single-transact shape used to need (that self-correcting
// UpdateStatus call is gone -- see this Step's own PR description for the
// now-resolved §11 "no ad-hoc status writes" nit this used to represent).
//
// Deliberately does NOT build a ports.CreateSpec/SessionConfig the way
// planFreshSpawn/planRestore do: ResumeSandbox's own port signature
// (§4.1) takes only (ctx, SandboxRef) -- no CreateSpec parameter -- so
// there is nothing for a spec to be validated or passed to here. The
// returned plan's own spec field is left at its zero value; executeResume
// never reads it. A fresh token/gen is still minted and persisted
// (sandbox tokens are hashed at rest, one per gen, per §5.2 -- paraphrased,
// not verbatim -- applying to a resume's own gen bump exactly as it does
// to a spawn/restore's), even though there is today no channel to deliver
// the plaintext token to the already-running provider instance (the
// honest, deliberately-deferred gap this file's own top comment already
// documents -- unrelated to, and not
// solved by, this concurrency fix).
func (a *Actor) planResume(
	ctx context.Context, tx pgx.Tx,
	sandboxRow sqlcgen.Sandbox, providerObjectID string,
	now time.Time,
) (*spawnPlan, error) {
	// newGen mirrors exactly what UpsertSandboxForSpawn's own SQL is about
	// to compute (gen = gen + 1) -- predicted here, in Go, purely so
	// sandbox.Transition can validate the (from, trigger, gen) edge BEFORE
	// any write happens, mirroring planRestore's own identical reasoning:
	// this actor is the session's own single writer (§2), so no
	// concurrent write can have changed sandboxRow.Gen between
	// planDispatch's own read and this call.
	newGen := int(sandboxRow.Gen) + 1
	trigger := sandbox.ResumeTrigger(newGen)
	if _, err := sandbox.Transition(sandbox.State(sandboxRow.Status), int(sandboxRow.Gen), trigger); err != nil {
		return nil, fmt.Errorf("sessionactor: sandbox transition resume (stopped/stale->spawning): %w", err)
	}

	token, err := platform.GenerateToken()
	if err != nil {
		return nil, fmt.Errorf("sessionactor: generate sandbox token: %w", err)
	}
	tokenHash := hashSandboxToken(token)

	// §35.2: a resume claims the same provider object, which is never
	// younger than it was, so no lifetime is passed: the upsert carries the
	// previous gen's deadline forward, or leaves none when that gen had
	// none of its own. A fresh stamp would be later than the provider's own
	// deadline.
	row, err := a.sandboxWrites(tx).UpsertForSpawn(ctx, sqlcgen.UpsertSandboxForSpawnParams{
		SessionID:       a.sessionID,
		TokenHash:       &tokenHash,
		LifetimeSeconds: nil,
		ReplacedBy:      replacedBy(trigger, rotating(sandboxRow)),
	})
	if err != nil {
		return nil, fmt.Errorf("sessionactor: upsert sandbox for resume: %w", err)
	}
	if int(row.Gen) != newGen {
		// Should be unreachable -- this actor is this session's own single
		// writer, per §2 -- mirroring planRestore's own identical
		// defensive check.
		return nil, fmt.Errorf("sessionactor: resume gen mismatch: validated %d, upsert produced %d", newGen, row.Gen)
	}
	// Technical plan §6.4, §27.1: a resume boots nothing and delivers no
	// SESSION_CONFIG, so the resumed gen was told what the gen it resumes
	// was told of the repository's hooks (repohooksgate.go).
	if err := a.stores.sandbox.WithTx(tx).CarryRepoHooksTold(ctx, a.sessionID, sandboxRow.Gen, row.Gen); err != nil {
		return nil, fmt.Errorf("sessionactor: carry what the gen was told of the repository's hooks: %w", err)
	}
	// Technical plan §45.2, §26.4: and of its counter-reviewer.
	if err := a.stores.sandbox.WithTx(tx).CarryCounterReviewPin(ctx, a.sessionID, sandboxRow.Gen, row.Gen); err != nil {
		return nil, fmt.Errorf("sessionactor: carry what the gen was told of its counter-reviewer: %w", err)
	}

	// Same reasoning as planFreshSpawn/planRestore's own identical call: a
	// resume now lands in the SAME Spawning state a fresh spawn/restore
	// does, so it needs the SAME watchdog coverage while it waits for
	// ResumeSandbox to return and the sandbox to reconnect its WS.
	if err := a.armTimer(ctx, tx, TimerConnectingDeadline, now.Add(a.timeouts.FirstConnectBudget)); err != nil {
		return nil, err
	}

	return &spawnPlan{gen: int(row.Gen), resume: true, providerObjectID: providerObjectID}, nil
}

// executeSpawn performs the actual (possibly slow, network-bound)
// CreateSandbox call OUTSIDE any transaction, then records the outcome in
// a SECOND, fresh transact -- design decision 3a's own required
// sequencing.
//
// This was a known, documented limitation pending §5.3's reconciler
// (§5.3's own "reconciler + GC ... orphan reaping"), which now exists
// (internal/app/reconciler): if CreateSandbox
// above genuinely succeeds (createErr == nil, a real cloud resource now
// exists under ref.ProviderID) but this actor's own epoch has gone stale
// by the time the transact below runs (a legitimate pod-handoff race -- a
// newer actor already took over and bumped actor_epoch), transact's own
// epoch-fencing check correctly rolls back this whole write, INCLUDING the
// UpdateProviderID call that would have been the only durable record of
// ref.ProviderID anywhere. reconciler.Reconciler.ReconcileOnce (§9.3
// scenario 5: "two concurrent spawns ... loser sandbox reaped by GC") now
// catches exactly this: its own provider.List call sees this real,
// orphaned cloud resource with no corresponding live Postgres row and
// reaps it on a later tick -- covering every SUCH ORPHAN CREATED FROM NOW
// ON. It has no way to retroactively find/reap a resource that leaked
// before this reconciler existed; the log below remains as an immediate,
// session/gen-correlatable signal alongside the reconciler's own
// coarser-grained, provider-id-only reaping log.
func (a *Actor) executeSpawn(ctx context.Context, plan *spawnPlan) error {
	start := time.Now()
	ref, createErr := a.provider.CreateSandbox(ctx, plan.spec)
	a.recordSpawnDuration(ctx, "spawn", time.Since(start).Seconds(), createErr != nil)

	err := a.recordProviderOutcome(ctx, plan.gen, ref, createErr)

	if err != nil && createErr == nil && errors.Is(err, ErrStaleEpoch) {
		// See this function's own doc comment above: a real cloud sandbox
		// was just created but the write recording it just got rolled back
		// by a legitimate stale-epoch takeover -- internal/app/reconciler
		// now reaps this automatically on a later tick; this log remains as
		// an immediate, session/gen-correlatable signal alongside that.
		a.logger.Warn("sessionactor: spawned sandbox orphaned by stale-epoch takeover; provider resource was never recorded here and will be reaped by the reconciler's own next tick",
			"session_id", a.sessionID.String(),
			"provider_id", ref.ProviderID,
			"gen", plan.gen,
		)
	}

	return err
}

// executeRestore mirrors executeSpawn exactly (§3.2, "snapshots &
// restore", design decision 6), except it calls RestoreFromSnapshot
// instead of CreateSandbox -- see recordProviderOutcome (below) for the
// second-transact outcome-recording half both now share, including the
// SAME recordSpawnFailure/circuit-breaker reuse a permanent
// RestoreFromSnapshot failure gets (that function's own doc comment
// explains why a restore failure is still fundamentally "we tried to get
// a live sandbox and a permanent provider error came back" -- the SAME
// concern a spawn failure is, not a different one). Shares executeSpawn's
// own stale-epoch-orphan case too: a real restored provider sandbox that
// gets orphaned this way is caught by internal/app/reconciler exactly
// like a spawned one is -- see executeSpawn's own doc comment above for
// the full writeup.
func (a *Actor) executeRestore(ctx context.Context, plan *spawnPlan) error {
	start := time.Now()
	ref, restoreErr := a.provider.RestoreFromSnapshot(ctx, plan.snapshotID, plan.spec)
	a.recordSpawnDuration(ctx, "restore", time.Since(start).Seconds(), restoreErr != nil)

	err := a.recordProviderOutcome(ctx, plan.gen, ref, restoreErr)

	if err != nil && restoreErr == nil && errors.Is(err, ErrStaleEpoch) {
		a.logger.Warn("sessionactor: restored sandbox orphaned by stale-epoch takeover; provider resource was never recorded here and will be reaped by the reconciler's own next tick",
			"session_id", a.sessionID.String(),
			"provider_id", ref.ProviderID,
			"gen", plan.gen,
		)
	}

	return err
}

// recordProviderOutcome is executeSpawn/executeRestore's own shared
// second-transact outcome-recording step (§3.2, design decision 6:
// "sharing whatever helper logic is genuinely common between the two...
// rather than duplicating it blindly") -- the exact same transact body
// §9.3's own executeSpawn used to run inline, unchanged in behavior:
// given the plan's own gen and the just-returned (ref, providerErr) from
// the real provider call, either records success (provider_id + the SAME
// Spawning->Connecting transition both a fresh spawn and a restore land
// in) or classifies+records a failure via recordSpawnFailure. Returns
// ErrStaleEpoch unchanged on a legitimate pod-handoff race, exactly like
// the inline transact this replaces already did.
func (a *Actor) recordProviderOutcome(ctx context.Context, gen int, ref ports.SandboxRef, providerErr error) error {
	return a.transact(ctx, func(ctx context.Context, tx pgx.Tx) error {
		now := time.Now()

		sandboxRow, err := a.stores.sandbox.WithTx(tx).Get(ctx, a.sessionID)
		if err != nil {
			return fmt.Errorf("sessionactor: get sandbox: %w", err)
		}

		if int(sandboxRow.Gen) != gen {
			// A newer spawn/restore attempt has already superseded this
			// one (e.g. a stale-spawn recovery elsewhere raced this call)
			// -- this result no longer applies to anything.
			a.logger.Warn("sessionactor: provider result for a superseded gen; ignoring",
				"result_gen", gen, "current_gen", sandboxRow.Gen)
			return nil
		}

		if providerErr != nil {
			return a.recordSpawnFailure(ctx, tx, sandboxRow, providerErr, now)
		}

		if _, err := a.stores.sandbox.WithTx(tx).UpdateProviderID(ctx, sqlcgen.UpdateSandboxProviderIDParams{
			SessionID:  a.sessionID,
			ProviderID: &ref.ProviderID,
		}); err != nil {
			return fmt.Errorf("sessionactor: record provider id: %w", err)
		}

		to, err := sandbox.Transition(sandbox.State(sandboxRow.Status), int(sandboxRow.Gen), sandbox.ProviderAckTrigger())
		if err != nil {
			return fmt.Errorf("sessionactor: sandbox transition spawning->connecting: %w", err)
		}
		if _, err := a.sandboxWrites(tx).UpdateStatus(ctx, sqlcgen.UpdateSandboxStatusParams{
			SessionID: a.sessionID,
			Status:    sqlcgen.SandboxStatus(to),
		}); err != nil {
			return fmt.Errorf("sessionactor: update sandbox status to connecting: %w", err)
		}
		return nil
	})
}

// recordSpawnFailure classifies createErr (ports.IsTransient, §3.2's own
// "unknown provider errors default to transient" contract) and either
// leaves the sandbox in Spawning for a later retry (transient) or
// increments the persisted circuit breaker and transitions Spawning->
// Suspect (permanent) -- reusing transitionSandboxToSuspect (timerfired.go)
// so a permanent spawn failure resolves to Failed via the SAME terminal_
// grace machinery every watchdog timeout already uses (§3.2: "a watchdog
// never writes failed directly").
func (a *Actor) recordSpawnFailure(ctx context.Context, tx pgx.Tx, sandboxRow sqlcgen.Sandbox, createErr error, now time.Time) error {
	if ports.IsTransient(createErr) {
		a.logger.Warn("sessionactor: transient spawn failure; left in spawning for a later retry", "error", createErr)
		return nil
	}

	var code string
	var perr *ports.ProviderError
	if errors.As(createErr, &perr) {
		code = perr.Code
	}
	a.logger.Error("sessionactor: permanent spawn failure; transitioning to suspect pending grace",
		"error", createErr, "provider_error_code", code)

	newCount := sandboxRow.SpawnFailureCount + 1
	if _, err := a.stores.sandbox.WithTx(tx).UpdateCircuitBreaker(ctx, sqlcgen.UpdateSandboxCircuitBreakerParams{
		SessionID:          a.sessionID,
		SpawnFailureCount:  newCount,
		LastSpawnFailureAt: pgtype.Timestamptz{Time: now, Valid: true},
	}); err != nil {
		return fmt.Errorf("sessionactor: record spawn failure: %w", err)
	}

	// watchdog is deliberately "" here: this is a permanent, already-
	// classified provider error, not a watchdog-style liveness silence --
	// see watchdogKind's own doc comment (opsmetrics.go) for why this path
	// records neither watchdog_activation_total nor
	// sandbox_liveness_gap_seconds.
	if err := a.transitionSandboxToSuspect(ctx, tx, sandboxRow, now, "", 0); err != nil {
		return err
	}
	// connecting_deadline no longer applies -- the sandbox is Suspect now,
	// awaiting terminal_grace's own resolution instead.
	return a.deleteTimer(ctx, tx, TimerConnectingDeadline)
}

// executeResume (§3.2, "resume") performs the actual (possibly slow,
// network-bound) SandboxProvider.ResumeSandbox call OUTSIDE any
// transaction, exactly like executeSpawn/executeRestore's own network
// call -- and, following this fix, the REST of its own shape now
// genuinely matches theirs too, rather than being a special case: by the
// time this function is ever called, plan's own interim Spawning claim
// (planResume, above) has ALREADY committed inside tryPlanSpawn's own
// transact -- exactly like planFreshSpawn/planRestore's own Spawning
// write already commits before executeSpawn/executeRestore ever call out
// to the provider. This is precisely what closes the concurrency bug an
// adversarial review found and empirically reproduced in the OLD shape
// (killing actor A's advisory-lock connection mid-resume-call, hydrating
// actor B for the same session, and getting a SECOND ResumeSandbox call
// while actor A's first call was still blocked): a second actor instance
// for the same session now reads status==Spawning, not Stopped/Stale, and
// EvaluateSpawnDecision's own existing guard (spawndecision.go,
// untouched by this fix) no-ops instead of returning SpawnActionResume a
// second time -- genuinely, because planResume's own UpsertSandboxForSpawn
// claim just reset last_seen_at to now() on the ON CONFLICT branch (audit
// finding F3's fix, postgres/queries/sandboxes.sql), so the guard's own
// sinceLastSignOfLife reads as "just now," not however long this box sat
// Stopped/Stale beforehand -- see planResume's own doc comment above for
// the full reasoning.
//
// ref.ProviderID is the EXISTING provider object recorded on plan (never
// a new one, unlike executeSpawn/executeRestore's own ref, which comes
// back FROM the provider call) -- ResumeSandbox's own port signature
// returns only an error, so there is no ref to overwrite here, and none
// is read from the return value.
func (a *Actor) executeResume(ctx context.Context, plan *spawnPlan) error {
	ref := ports.SandboxRef{ProviderID: plan.providerObjectID}
	start := time.Now()
	resumeErr := a.provider.ResumeSandbox(ctx, ref)
	a.recordSpawnDuration(ctx, "resume", time.Since(start).Seconds(), resumeErr != nil)

	err := a.recordResumeOutcome(ctx, plan.gen, resumeErr)

	if err != nil && resumeErr == nil && errors.Is(err, ErrStaleEpoch) {
		// Mirrors executeSpawn/executeRestore's own identical stale-epoch
		// observability log: a real ResumeSandbox call just succeeded, but
		// the write recording its outcome (Connecting status) was rolled
		// back by a legitimate stale-epoch takeover -- the resumed
		// provider instance is real and live, but the control plane's own
		// bookkeeping for it never got recorded. Same reconciler coverage
		// as executeSpawn/executeRestore's own equivalent case: whichever
		// actor instance eventually WINS this session's own takeover race
		// records ITS OWN provider_id on this row (UpsertSandboxForSpawn's
		// own doc comment: "provider_id is deliberately NOT cleared" on a
		// fresh spawn -- it is simply overwritten by the next successful
		// UpdateProviderID call), so this resumed instance's provider_id
		// stops being referenced by ANY row at all once that happens --
		// internal/app/reconciler's own provider.List-vs-Postgres
		// comparison reaps it exactly like a spawn/restore orphan.
		a.logger.Warn("sessionactor: resumed sandbox's outcome orphaned by stale-epoch takeover; the resume itself succeeded at the provider but was never recorded here and will be reaped by the reconciler's own next tick",
			"session_id", a.sessionID.String(),
			"provider_id", plan.providerObjectID,
			"gen", plan.gen,
		)
	}

	return err
}

// recordResumeOutcome is executeResume's own second-transact outcome-
// recording step -- mirrors recordProviderOutcome (executeSpawn/
// executeRestore's own shared equivalent) almost exactly, with exactly
// ONE deliberate difference: it never calls UpdateProviderID. Resume
// reuses the SAME already-recorded provider object (never a new one), so
// there is nothing for that write to record that isn't already there --
// calling it anyway would be a no-op at best and, at worst, a lie about
// what actually happened (recordProviderOutcome's own UpdateProviderID
// call exists specifically to record a NEW object CreateSandbox/
// RestoreFromSnapshot just returned).
//
// On success: applies sandbox.ResumeAckTrigger() (Spawning -> Connecting)
// instead of recordProviderOutcome's sandbox.ProviderAckTrigger() --
// state.go's own doc comment on TriggerResumeAck explains why this is a
// distinct trigger kind, not a reuse of TriggerProviderAck, even though
// both share the exact same (from, to) edge: the transition LOG (§5.3)
// can tell "a spawn/restore's provider call acked" apart from "a resume's
// provider call acked" the same way TriggerForceRespawn is already kept
// distinct from TriggerSpawn despite sharing a target.
//
// On failure: reuses recordSpawnFailure UNCHANGED. This is now correct,
// not merely convenient: a permanent resume failure has, by this fix, had
// the exact same interim Spawning write a permanent spawn/restore failure
// has by the time its own outcome is recorded, so it now behaves
// IDENTICALLY -- same circuit-breaker increment, same
// transitionSandboxToSuspect path (Spawning -> Suspect, pending
// terminal_grace, §3.2's "a watchdog never writes failed directly" rule),
// same connecting_deadline cleanup. There is no longer a genuinely
// distinct resume-failure code path to maintain, so none is kept: the OLD
// recordResumeFailure (which left the row completely untouched on a
// permanent failure, because there was nothing yet to transition out of)
// is gone.
func (a *Actor) recordResumeOutcome(ctx context.Context, gen int, resumeErr error) error {
	return a.transact(ctx, func(ctx context.Context, tx pgx.Tx) error {
		now := time.Now()

		sandboxRow, err := a.stores.sandbox.WithTx(tx).Get(ctx, a.sessionID)
		if err != nil {
			return fmt.Errorf("sessionactor: get sandbox: %w", err)
		}

		if int(sandboxRow.Gen) != gen {
			// A newer spawn/restore/resume attempt has already superseded
			// this one -- mirrors recordProviderOutcome's own identical
			// guard.
			a.logger.Warn("sessionactor: resume result for a superseded gen; ignoring",
				"result_gen", gen, "current_gen", sandboxRow.Gen)
			return nil
		}

		if resumeErr != nil {
			return a.recordSpawnFailure(ctx, tx, sandboxRow, resumeErr, now)
		}

		to, err := sandbox.Transition(sandbox.State(sandboxRow.Status), int(sandboxRow.Gen), sandbox.ResumeAckTrigger())
		if err != nil {
			return fmt.Errorf("sessionactor: sandbox transition spawning->connecting (resume ack): %w", err)
		}
		if _, err := a.sandboxWrites(tx).UpdateStatus(ctx, sqlcgen.UpdateSandboxStatusParams{
			SessionID: a.sessionID,
			Status:    sqlcgen.SandboxStatus(to),
		}); err != nil {
			return fmt.Errorf("sessionactor: update sandbox status to connecting (resume ack): %w", err)
		}
		return nil
	})
}

// tryPlanDispatch implements design decision 3b's own first half, entirely
// inside the caller's own transact: both turn transitions (Pending->
// Dispatched->Processing) and arming turn_deadline commit together. The
// actual SandboxCommander.SendCommand call is deliberately NOT made here
// -- see this file's own top comment for why a real WS frame write must
// never run while this transact's own FOR UPDATE lock on the session row
// is held -- it happens in executeDispatch, OUTSIDE any transaction, once
// this has committed.
func (a *Actor) tryPlanDispatch(
	ctx context.Context, tx pgx.Tx,
	sessionRow sqlcgen.Session, sandboxRow sqlcgen.Sandbox,
	turnID pgtype.UUID, turns []sqlcgen.Turn,
	now time.Time,
) (*dispatchPlan, error) {
	if a.commander == nil {
		// Defensive: mirrors tryPlanSpawn's own nil-provider guard exactly
		// -- some tests, and any future caller genuinely without one, must
		// not panic or half-write state here. A later EnsureDispatched
		// (once a commander IS configured) retries; the turn is left
		// untouched (still Pending).
		a.logger.Warn("sessionactor: dispatch decision would proceed but no SandboxCommander is configured; skipping")
		return nil, nil
	}

	target, ok := findTurnByID(turns, turnID)
	if !ok {
		return nil, fmt.Errorf("sessionactor: dispatch turn: turn %s not found among loaded turns", turnID.String())
	}
	target, rendered, err := a.withSentText(ctx, tx, target)
	if err != nil {
		return nil, err
	}

	toDispatched, err := turn.Transition(turn.StatePending, turn.TriggerDispatch)
	if err != nil {
		return nil, fmt.Errorf("sessionactor: turn transition pending->dispatched: %w", err)
	}
	// dispatched_sandbox_gen (§3.3, "turn recovery") is stamped here,
	// alongside dispatched_at, with the sandbox's CURRENT gen -- the
	// fencing value planDispatch's own new re-enqueue gate later compares
	// against the sandbox row's live gen to tell "already correctly
	// dispatched to this sandbox incarnation" from "sent to a
	// now-superseded one" (see migrations/000026_turn_dispatch_gen.up.sql's
	// own doc comment for the full reasoning).
	dispatchedGen := sandboxRow.Gen
	// Stamped alongside dispatched_at/dispatched_sandbox_gen, in the SAME
	// write and the SAME transaction: the events-log high-water mark at
	// this instant. §26.4's corroboration queries use it as a clock-free
	// lower bound for "this turn's own dispatch", replacing a created_at >=
	// dispatched_at comparison that straddled the Postgres and application
	// clocks -- see migrations/000089_turns_dispatched_event_id.up.sql.
	// dispatched_at itself stays exactly as it was: it still has a
	// genuine, same-clock consumer in turn.EvaluateTurnDeadline.
	dispatchedEventID, err := a.stores.event.WithTx(tx).MaxEventIDForSession(ctx, a.sessionID)
	if err != nil {
		return nil, fmt.Errorf("sessionactor: read events high-water mark for dispatch: %w", err)
	}
	// messageID (finding F3 (§21.1's amendment)) is generated ONCE, here, then
	// threaded into BOTH the wire payload below AND this SAME
	// UpdateStatus write (turns.dispatched_message_id) -- see
	// BuildPromptPayload's own doc comment for the full "why": this is
	// the ONE identifier httpapi.PostReviewVerdict later resolves a
	// verdict-posting turn BY, instead of "whichever turn is processing
	// for this session right now".
	messageID := uuid.NewString()
	// The runtime the turn is dispatched to, and the version this binary
	// pins for it (technical plan §45.3, §46.4; runtimegate.go's
	// turnRuntime), never one the sandbox reports: written here, with
	// dispatched_at, and set once -- a re-send keeps them.
	runtimeName, runtimeVersion, err := a.turnRuntime(sessionRow)
	if err != nil {
		return nil, err
	}
	if _, err := a.turnWrites(tx).UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{
		ID:                   turnID,
		Status:               sqlcgen.TurnStatus(toDispatched),
		DispatchedAt:         pgtype.Timestamptz{Time: now, Valid: true},
		DispatchedSandboxGen: &dispatchedGen,
		DispatchedEventID:    &dispatchedEventID,
		DispatchedMessageID:  &messageID,
		RuntimeName:          runtimeName,
		RuntimeVersion:       runtimeVersion,
	}); err != nil {
		return nil, fmt.Errorf("sessionactor: update turn status to dispatched: %w", err)
	}
	// Technical plan §26.4: what this gen was told of its counter-reviewer,
	// and what the prompt asks of a verdict (reviewdispatchrecord.go).
	if err := a.recordReviewDispatch(ctx, tx, sessionRow, sandboxRow, target, rendered); err != nil {
		return nil, err
	}
	// Technical plan §50.6: the model router's record of this turn, at its
	// first dispatch, under a savepoint whose failure changes nothing here
	// (modelrouter.go). In shadow it never changes the model sent below.
	a.recordRouterTurn(ctx, tx, sessionRow, target)
	// Technical plan §3.3's prompt receipts: this dispatch asks the sandbox
	// for a receipt only when the gen advertised the capability, and
	// records which messageId asked, and when, in this same commit -- the
	// one place a later re-send can learn that this dispatch, and not an
	// older binary's, asked. receiptRequested and the recorded request come
	// from this one value (promptreceipt.go).
	receiptRequested, err := a.recordPromptReceiptRequest(ctx, tx, turnID, sandboxRow, messageID)
	if err != nil {
		return nil, err
	}

	// §3.3: dispatched -> processing happens immediately here too, in this
	// same commit, receipt or not. The prompt receipt is recorded as data,
	// never as this edge: a turn held in Dispatched until its sandbox's
	// receipt came back would never complete on a control plane that
	// completes only a Processing turn (completeProcessingTurn) -- an older
	// replica during a rolling deploy, or this one for an agent that sends
	// no receipt. A prompt lost after this commit is instead sent again,
	// on the same gen, once that gen has reconnected (promptreceipt.go).
	// Note this commits BEFORE SendCommand is ever attempted (see this
	// file's own top comment) -- if the send subsequently fails, the turn is
	// failed forward from here (executeDispatch/failDispatchedTurn), never
	// rolled back to Pending.
	toProcessing, err := turn.Transition(turn.StateDispatched, turn.TriggerStartProcessing)
	if err != nil {
		return nil, fmt.Errorf("sessionactor: turn transition dispatched->processing: %w", err)
	}
	if _, err := a.turnWrites(tx).UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{
		ID:     turnID,
		Status: sqlcgen.TurnStatus(toProcessing),
	}); err != nil {
		return nil, fmt.Errorf("sessionactor: update turn status to processing: %w", err)
	}

	if err := a.armTimer(ctx, tx, TimerTurnDeadline, now.Add(a.timeouts.TurnDeadline)); err != nil {
		return nil, err
	}

	// Technical plan §45.3: a probe turn declares its probed model to pi,
	// and a turn on a model added in Settings and active at this pin that
	// model, at an explicit effort (probegate.go's promptModels); every
	// other prompt declares none.
	models, err := a.promptModels(ctx, tx, sessionRow, sandboxRow, target)
	if err != nil {
		return nil, err
	}
	build := func(t sqlcgen.Turn) (json.RawMessage, error) {
		payload, err := buildPromptPayload(a.sessionID.String(), sessionRow, sandboxRow, t, messageID, receiptRequested, models)
		if err != nil {
			return nil, fmt.Errorf("sessionactor: build prompt payload: %w", err)
		}
		return payload, nil
	}
	payload, err := build(target)
	if err != nil {
		return nil, err
	}
	// Technical plan §35.5: the first turn sent to a fresh lineage opens
	// with the recap of the session's earlier turns (continuity.go).
	payload, recap, err := a.attachContinuityRecap(ctx, tx, sandboxRow, turns, target, false, payload, build)
	if err != nil {
		return nil, err
	}

	// The review's own GitHub-native result surface (§8.2/§21.1/§21.1b):
	// a github-origin session is, by construction, a
	// review session (internal/adapters/inbound/github's own doc.go --
	// github_pr_sessions is the only mechanism that ever creates one).
	// This turn just transitioned Pending -> Dispatched -> Processing
	// (above, this SAME transaction) -- exactly the moment a review
	// attempt genuinely begins, so this is the ONE call site for
	// reviewcheck.PhaseRunning. Enqueued in the SAME transaction as the
	// turn's own status write (§5.1). Every non-github session (the
	// overwhelming majority of dispatches) pays nothing beyond this one
	// SpawnSource comparison.
	//
	// target.IsReviewAttempt (finding A4, migrations/
	// 000133_turns_is_review_attempt.up.sql) is a SECOND, REQUIRED gate,
	// added alongside SpawnSource -- not every turn on a github-origin
	// session is a genuine review attempt (an ordinary follow-up
	// @mention on an already-reviewed PR is not). Publishing
	// PhaseRunning for one of those would flip an already-terminal
	// check back to "in progress" for a turn that was never going to
	// call the verdict-posting tool at all -- see that migration's own
	// doc comment for the full "why", and outboxenqueue.go's own
	// identical gate on the terminal side.
	if sessionRow.SpawnSource == sqlcgen.SessionSpawnSourceGithub && target.IsReviewAttempt {
		if err := a.enqueueReviewCheckRunning(ctx, tx, target); err != nil {
			return nil, err
		}
	}

	return &dispatchPlan{turnID: turnID, payload: payload, sessionRow: sessionRow, frameBound: promptFrameBound(sandboxRow), recap: recap}, nil
}

// executeDispatch performs the actual SandboxCommander.SendCommand call
// OUTSIDE any transaction -- design decision 3b's own required sequencing,
// mirroring executeSpawn's own "network call, then (only if needed) a
// second small transact records the outcome" shape. The turn is already
// committed Processing by the time this runs (tryPlanDispatch's own
// transact, already committed) -- on success there is nothing further to
// do; on failure, failDispatchedTurn fails it forward.
//
// §10's own SECOND, independent placement of the "fail-closed, twice"
// rollout re-check (§10 Phase 6, §32) -- closing the gap an adversarial
// review found: refuseIfRolloutUnenrolled (tryPlanSpawn, above) already
// re-checks before a fresh spawn/restore/resume, but that check runs ONLY
// on the branch of planDispatch that is about to attempt one -- an
// already-Ready/Suspect sandbox's own Pending-turn dispatch
// (tryPlanDispatch) and in-flight-turn re-enqueue (tryPlanReenqueue) never
// go through tryPlanSpawn at all (see planDispatch's own branch (b) and
// planReenqueueOrRespawn's own branch (b') doc comments). Rather than
// adding a SECOND remembered call site inside each of those two planning
// functions individually (and a third, fourth, ... for any future one),
// the check is placed here instead: executeDispatch is the ONE function
// every *dispatchPlan -- regardless of which planning branch produced it,
// today or in the future -- must pass through before
// a.commander.SendCommand is ever called (handleEnsureDispatched's own
// switch has exactly one consumer of a non-nil dispatch: this function).
// Gating here, immediately before the real SendCommand call, makes the
// bypass this Step's own review found structurally unrepresentable rather
// than merely undocumented -- a bare miss in ONE of several remembered
// call sites can no longer silently let a de-enrolled repo's session keep
// being dispatched. (A receipt re-send -- a prompt sent again to the gen
// it was already sent to, §3.3 -- leaves executeDispatch at its top for
// executeReceiptResend, which runs its own rollout re-check, acts on the
// revocation tryPlanReceiptResend read, and never fails the turn.)
//
// This runs AFTER tryPlanDispatch/tryPlanReenqueue's own transact has
// already committed the turn Processing (this file's own top "#
// Sequencing" comment: a real network call -- and this rollout read is
// exactly that -- must never run while a transact's own FOR UPDATE lock
// is held), so a refusal here cannot roll that commit back. It fails the
// turn FORWARD instead, via the EXACT SAME Processing->Failed machinery a
// genuine SendCommand failure already uses below (failDispatchedTurn) --
// this is deliberately not a new, parallel terminal path: a turn this
// actor has decided it will never actually deliver to a sandbox, for
// WHATEVER reason (a transport failure or a policy refusal), reaches the
// SAME terminal state the SAME way, with only the reason text differing.
//
// chainStart is the created_at of the dispatch timer the evaluation that
// planned this dispatch deleted (invalid when it deleted none): the first
// arm of the chain a failed delivery backs off from (failDispatchedTurn).
//
// No frame larger than the gen's bound (plan.frameBound, framebound.go) is
// ever written: the gen's agent reads no longer message, and its
// connection would close on it (§3.3, §6.1). Such a turn fails here,
// through the same failDispatchedTurn, as a refusal naming both sizes.
//
// A plan carrying receiptResend -- technical plan §3.3's prompt-receipt
// check of a same-gen reconnect -- goes to executeReceiptResend instead,
// which runs the same rollout re-check but never fails the turn: its
// prompt was already sent to this gen, and may be running.
func (a *Actor) executeDispatch(ctx context.Context, plan *dispatchPlan, chainStart pgtype.Timestamptz) error {
	if plan.receiptResend != nil {
		return a.executeReceiptResend(ctx, plan)
	}
	// Technical plan §21.1's review checkout (reviewcheckout.go): a
	// checkout command to send while the turn waits, or a turn re-sent to
	// a new gen whose checkout was refused, failed forward. Neither sends
	// the turn's prompt.
	if plan.checkout != nil {
		return a.executeCheckout(ctx, plan)
	}
	if plan.checkoutFailure != nil {
		return a.failDispatchedTurn(ctx, plan.turnID, *plan.checkoutFailure)
	}

	// §31.4's turn-dispatch-time re-read of an administrator's revocation,
	// in every rollout mode, for every dispatchPlan that sends a prompt to
	// a gen that has not had it: a first dispatch, or tryPlanReenqueue's
	// re-send of a turn that was processing on a gen since lost -- which
	// this therefore ends with the revocation reason, as the spawn-time
	// re-read ends one whose sandbox died. See revocationRefusalForDispatch's
	// own doc comment (repoentitlement.go). A receiptResend plan re-sends a
	// prompt to the gen it was already sent to, which may be running it, so
	// it is never failed here: tryPlanReceiptResend read the revocation
	// before its claim, and the re-send is only refused
	// (refuseResendIfRepoRevoked).
	if failure, fail := a.revocationRefusalForDispatch(ctx, plan.sessionRow, chainStart); fail {
		return a.failDispatchedTurn(ctx, plan.turnID, failure)
	}

	if repo, refused, transient := a.rolloutRefusalForDispatch(ctx, plan.sessionRow); refused {
		a.logger.Error("sessionactor: refusing to dispatch turn: configured repo is not enrolled in the cohort rollout (§10 Phase 6, §32 turn-dispatch-time fail-closed re-check)",
			"session_id", a.sessionID.String(), "turn_id", plan.turnID.String(), "repo", repo, "transient", transient)
		if !transient {
			a.recordRolloutRefusal(ctx, string(plan.sessionRow.SpawnSource))
		}
		return a.failDispatchedTurn(ctx, plan.turnID, dispatchFailure{
			reason: fmt.Sprintf("repo %q not enrolled in cohort rollout", repo),
			warning: fmt.Sprintf("This session's turn was ended: its repository %q is not enrolled in this deployment's rollout, so the turn was not sent to its sandbox. "+
				"An admin can enroll the repository; then send the turn again.", repo),
			notAssessed: reviewcheck.NotAssessedRolloutNotEnrolled,
			refused:     true,
			// SendCommand is never called on this path.
			undelivered: true,
		})
	}

	// Technical plan §52.4 (requeststore.go): whether the turn stores its
	// steps' requests, decided now, outside the plan's transaction, and
	// asked of the agent on the prompt, unless that would pass the bound
	// checked next. A turn that does not store is sent exactly as it was
	// built.
	a.askForRequests(ctx, plan)

	// Technical plan §3.3, §6.1: no prompt frame longer than the gen's agent
	// reads is ever written -- its connection would close on it
	// (StatusMessageTooBig) and the prompt be lost. The bound is the gen's
	// (promptFrameBound, framebound.go), read with the row the payload was
	// built from: 32 KiB for an agent that states nothing and advertises
	// no promptReceipt. The size is the encoded frame's, escaping included,
	// and a prompt that big will not shrink on a retry, so the turn ends
	// here as a refusal: named, with both sizes, in a session warning and
	// on a review attempt's check, and never queued again by the workflow
	// engine (OnTurnRefused) or backed off for a retry. Nothing was
	// written, so no agent of this turn can be running: its synthetic
	// execution_complete carries the "delivered": false mark
	// (dispatchFailure.undelivered).
	if size, bound := len(plan.payload), plan.promptFrameBound(); size > bound {
		a.logger.Error("sessionactor: refusing to dispatch turn: its prompt frame is larger than this sandbox's agent reads",
			"session_id", a.sessionID.String(), "turn_id", plan.turnID.String(),
			"frame_bytes", size, "max_frame_bytes", bound)
		sizeText, boundText := formatFrameSizes(size, bound)
		return a.failDispatchedTurn(ctx, plan.turnID, dispatchFailure{
			reason: fmt.Sprintf("prompt frame of %d bytes is larger than the %d bytes this sandbox's agent reads", size, bound),
			warning: fmt.Sprintf("This session's turn was ended: its prompt is %s once encoded, more than the %s this sandbox's agent reads in one message, so it was not sent. "+
				"Shorten the prompt, or split the work across turns, then send the turn again.", sizeText, boundText),
			notAssessed: reviewcheck.NotAssessedPromptNotDelivered,
			refused:     true,
			// SendCommand is never called on this path either.
			undelivered: true,
		})
	}

	if err := a.commander.SendCommand(a.sessionID.String(), plan.payload); err != nil {
		// Every send failure fails the turn the same way, with one
		// difference. ports.ErrNoLiveSandboxConnection means SendCommand
		// found no connection and wrote nothing, so the prompt certainly
		// never reached the sandbox and no agent of this turn can be
		// running: undelivered marks its synthetic execution_complete
		// "delivered": false, and the review-verdict endpoint does not
		// count it as an earlier turn left running
		// (ExistsEarlierTurnLeftRunning, queries/turns.sql). Any other
		// error may have followed a partial write, so the prompt may have
		// arrived and the turn is left unmarked, counted as possibly still
		// running.
		a.logger.Error("sessionactor: dispatch turn: send prompt command failed; failing turn",
			"turn_id", plan.turnID.String(), "error", err)
		return a.failDispatchedTurn(ctx, plan.turnID, dispatchFailure{
			reason:       fmt.Sprintf("failed to deliver prompt to sandbox: %v", err),
			notAssessed:  reviewcheck.NotAssessedPromptNotDelivered,
			backOffSince: chainStart,
			undelivered:  errors.Is(err, ports.ErrNoLiveSandboxConnection),
		})
	}
	return nil
}

// rolloutRefusalForDispatch implements executeDispatch's own turn-
// dispatch-time rollout re-check -- see that function's own doc comment
// for the full "why here, why this is the one placement that makes the
// bypass structurally unrepresentable" reasoning. Shares
// rolloutDecisionForSession's own resolution logic with
// refuseIfRolloutUnenrolled (tryPlanSpawn's own spawn-time re-check,
// above) so the two gates can never drift to a different definition of
// "enrolled" from one another; only the connection this runs on differs
// -- the actor's own pool-backed a.stores.repoSettings, never a.WithTx,
// since this runs OUTSIDE any transaction (plan's own transact has
// already committed and returned by the time executeDispatch calls this).
//
// Returns ("", false, false) whenever dispatch is admitted (every
// non-cohort rollout mode, or cohort mode with every one of sessionRow's
// own named repos enrolled); (repoFullName/"<unresolvable repos>", true,
// transient) on a refusal -- transient is true ONLY for a genuine
// repo_settings read error (rolloutDecisionForSession's own readErrored
// tracking), never for the "sessionRow.Repos itself is malformed" branch
// below: a structurally malformed row can never produce a different
// answer on retry, exactly like an unresolvable URL, so it is a
// demonstrated (non-transient) refusal for recordRolloutRefusal's own
// purposes (Phase 6 audit fix, Finding 4) even though it is not itself a
// rollout.Decision.
func (a *Actor) rolloutRefusalForDispatch(ctx context.Context, sessionRow sqlcgen.Session) (repo string, refused bool, transient bool) {
	if a.rolloutMode != rollout.ModeCohort {
		return "", false, false
	}

	decision, transientDecision, err := a.rolloutDecisionForSession(ctx, a.stores.repoSettings, sessionRow)
	if err != nil {
		// sessionRow.Repos failing to unmarshal here can only mean a
		// structurally malformed row -- validateCreateSessionRequest
		// already guarantees this can never happen for a row this control
		// plane itself wrote -- fail-closed (refuse) rather than silently
		// admitting a dispatch this actor cannot even evaluate, mirroring
		// every other read-error branch in this Step's own rollout
		// checks.
		a.logger.Error("sessionactor: turn-dispatch rollout re-check: resolve admission decision failed; failing closed (refusing dispatch)",
			"session_id", a.sessionID.String(), "error", err)
		return "<unresolvable repos>", true, false
	}
	if decision.Admitted {
		return "", false, false
	}
	return decision.RepoFullName, true, transientDecision
}

// failDispatchedTurn transitions turnID -- already committed Processing by
// tryPlanDispatch/tryPlanReenqueue's own transact -- to Failed, in its own
// small, fresh transact (mirroring executeSpawn's own "network call
// already happened outside any transaction; a separate, small transact
// now records its outcome" shape exactly). domain/turn's transition table
// has no reverse edge from Processing back to Pending, and none is added
// here (internal/domain/turn/state.go is explicitly off-limits this
// Step), so the only legal move is forward.
//
// Three callers reach this, all from executeDispatch: a genuine
// SandboxCommander.SendCommand failure (this function's ORIGINAL, §9.3
// reason for existing), a prompt frame larger than the gen's agent reads
// (promptFrameBound, §3.3, §6.1), and §10's own turn-dispatch-time
// rollout refusal (rolloutRefusalForDispatch, above) -- deliberately the SAME
// terminal path for both, not two parallel ones: from the turn's own
// perspective, "the actor decided this prompt will never reach a
// sandbox" is one event, regardless of whether the proximate cause was a
// transport failure or a policy refusal. failure is the caller's own
// honest account of WHICH: its reason text is carried verbatim into the
// synthetic execution_complete event's own "reason" field (never
// re-derived or classified further here), its notAssessed onto a review
// attempt's check, and a refusal alone adds a warning and reaches the
// workflow engine as a refusal (below).
//
// This reuses the EXACT SAME domain/turn call and "append a synthetic
// execution_complete event" logic handleTurnDeadlineTimer (timerfired.go)
// already uses for its own turn_deadline expiry: turn.Transition(
// turn.StateProcessing, turn.TriggerTimeout), gated by
// turn.RequiresSyntheticExecutionComplete, then turn.DeriveFailureReason.
// TriggerTimeout, specifically, is the only one of domain/turn's two
// Processing->Failed forward edges that fits either caller: the OTHER
// one, TriggerFail, is documented (synthetic.go) to mean "a REAL terminal
// event reporting failure already arrived from the agent" and
// RequiresSyntheticExecutionComplete(TriggerFail) is false BECAUSE of that
// -- using it here would silently skip the synthetic execution_complete
// event entirely, since no real terminal event ever arrives for a prompt
// that never reached the sandbox at all, breaking §3.3's "clients always
// see one terminal event per turn" contract. TriggerTimeout is, like
// either failure, a pure control-plane-internal decision with no real
// wire event behind it, so it is the correct existing edge to reuse for
// both -- the resulting session-level FailureReason reads "timeout" even
// though the proximate cause may be a send failure OR a rollout refusal,
// neither a deadline expiry, which is an honest, documented consequence
// of domain/turn's existing trigger vocabulary (state.go off-limits this
// Step), not a new gap invented by either caller: reason's own real text
// is what preserves the true cause, honestly, in the synthetic event's
// own "reason" field -- FailureReason is a coarse, four-value
// classification (§3.3), never meant to distinguish every possible cause
// within "the control plane gave up on this turn before a real terminal
// event could ever arrive".
//
// Like every other path that ends a turn, it tells the turn's channel in
// the same transaction (enqueueOutboxNotification): the Slack or Linear
// "Turn failed (timeout)." notice, and for a review attempt -- whose
// check tryPlanDispatch has already published as running -- the check
// closed as not assessed, naming failure.notAssessed. It deletes
// turn_deadline, the only other thing that would have sent that notice.
// A rollout refusal also records a session warning naming the repository
// and the remedy, as the spawn-time refusal does, and reaches the workflow
// engine through OnTurnRefused rather than OnTurnCompleted: read as a
// blocked outcome, the refusal could follow a blocked self edge and queue
// the same step again, whose dispatch timer would bring it straight back
// to this refusal.
func (a *Actor) failDispatchedTurn(ctx context.Context, turnID pgtype.UUID, failure dispatchFailure) error {
	return a.transact(ctx, func(ctx context.Context, tx pgx.Tx) error {
		turns, err := a.stores.turn.WithTx(tx).ListForSession(ctx, a.sessionID)
		if err != nil {
			return fmt.Errorf("sessionactor: list turns: %w", err)
		}

		target, ok := findTurnByID(turns, turnID)
		if !ok {
			// Gone via some other path entirely (e.g. session teardown)
			// by the time this runs -- nothing further to do.
			a.logger.Warn("sessionactor: fail dispatched turn: turn no longer found; ignoring", "turn_id", turnID.String())
			return nil
		}
		if turn.State(target.Status) != turn.StateProcessing {
			// Already resolved via some other path -- do not re-fail an
			// already-terminal (or otherwise no-longer-Processing) turn.
			a.logger.Warn("sessionactor: fail dispatched turn: turn no longer processing; ignoring",
				"turn_id", turnID.String(), "status", target.Status)
			return nil
		}

		to, err := turn.Transition(turn.StateProcessing, turn.TriggerTimeout)
		if err != nil {
			return fmt.Errorf("sessionactor: turn transition processing->failed (dispatch failure): %w", err)
		}

		now := time.Now()
		if _, err := a.turnWrites(tx).End(ctx, sqlcgen.UpdateTurnStatusParams{
			ID:          turnID,
			Status:      sqlcgen.TurnStatus(to),
			CompletedAt: pgtype.Timestamptz{Time: now, Valid: true},
		}, turn.StateProcessing, turn.TriggerTimeout); err != nil {
			return fmt.Errorf("sessionactor: update turn status: %w", err)
		}

		// §25.6/§25.9 ("workflow execution engine" / "workflow HITL gate +
		// circuit breaker", §25.6/§25.9): this turn just reached a real
		// terminal state because its prompt never even reached the sandbox
		// -- see OnTurnCompleted's own doc comment for why this, pushpr.go's
		// completeProcessingTurn, and timerfired.go's handleTurnDeadlineTimer
		// all three need this same hook.
		sessionRow, err := a.stores.session.WithTx(tx).Get(ctx, a.sessionID)
		if err != nil {
			return fmt.Errorf("sessionactor: get session: %w", err)
		}
		deps := a.workflowDeps(tx)
		if failure.refused {
			workflowengine.OnTurnRefused(ctx, deps, sessionRow, turnID, failure.reason)
		} else {
			workflowengine.OnTurnCompleted(ctx, deps, sessionRow, turnID, turn.TriggerTimeout)
		}

		if turn.RequiresSyntheticExecutionComplete(turn.TriggerTimeout) {
			payload := syntheticExecutionComplete(turnID, turn.StateProcessing, failure.reason)
			if failure.undelivered {
				payload[syntheticUndeliveredKey] = false
			}
			if err := a.appendEvent(ctx, tx, "execution_complete", payload); err != nil {
				return err
			}
		}

		failureReason, _ := turn.DeriveFailureReason(turn.StateProcessing, turn.TriggerTimeout)
		if err := a.enqueueOutboxNotification(ctx, tx, sessionRow, turn.TriggerTimeout, failureReason, target, nil, failure.notAssessed); err != nil {
			return err
		}
		if failure.warning != "" {
			gen := 0
			if target.DispatchedSandboxGen != nil {
				gen = int(*target.DispatchedSandboxGen)
			}
			if err := a.recordSessionWarning(ctx, tx, gen, failure.warning); err != nil {
				return err
			}
		}
		if err := a.persistDerivedSessionStatus(ctx, tx, summariesWithOverride(turns, turnID, to, failureReason)); err != nil {
			return err
		}
		if !failure.refused {
			if err := a.backOffAfterUndeliveredPrompt(ctx, tx, failure.backOffSince); err != nil {
				return err
			}
		}
		return a.deleteTimer(ctx, tx, TimerTurnDeadline)
	})
}

// backOffAfterUndeliveredPrompt backs off the session's dispatch timer, if
// it has one, inside the transaction that ended a turn whose prompt never
// reached the sandbox (technical plan §2). OnTurnCompleted reads that end
// as a blocked outcome, and a workflow step with a blocked self edge
// queues the same step again, arming the dispatch timer due at once in
// this very transaction; the next pump tick would send that turn to the
// same dead connection, whose failure would queue the next -- a new turn,
// step run and channel notice every tick, the backoff after a failed
// evaluation never applying since each evaluation itself succeeds. So an
// undelivered prompt counts as a failed evaluation for the timer: it waits
// DispatchRetryBackoff, doubling to DispatchRetryBackoffMax with the age
// of the chain's first arm, since -- the created_at of the timer the
// evaluation deleted, which the re-queued turn's new row would otherwise
// restart. The sandbox's own watchdogs meanwhile move a sandbox with no
// live connection to suspect and failed, and the dispatch that follows
// respawns it, as before. A turn's own post-commit trigger still
// dispatches at once; only the pump's delivery waits. The row is read and
// written under the actor-epoch lock this transaction holds, so no writer
// re-arms it between the two.
func (a *Actor) backOffAfterUndeliveredPrompt(ctx context.Context, tx pgx.Tx, since pgtype.Timestamptz) error {
	timers := a.stores.timer.WithTx(tx)
	row, err := timers.Get(ctx, sqlcgen.GetSessionTimerParams{SessionID: a.sessionID, Name: TimerDispatch})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("sessionactor: read the dispatch timer: %w", err)
	}
	if _, err := timers.BackOffDispatch(ctx, sqlcgen.BackOffSessionDispatchTimerParams{
		SessionID:   a.sessionID,
		ArmedAt:     row.ArmedAt,
		Since:       since,
		BaseSeconds: a.timeouts.DispatchRetryBackoff.Seconds(),
		MaxSeconds:  a.timeouts.DispatchRetryBackoffMax.Seconds(),
	}); err != nil {
		return fmt.Errorf("sessionactor: back off the dispatch timer after an undelivered prompt: %w", err)
	}
	return nil
}

// dispatchFailure is why executeDispatch ends a turn it committed
// processing (failDispatchedTurn).
type dispatchFailure struct {
	// reason is the synthetic execution_complete's reason text.
	reason string
	// notAssessed names the cause on a review attempt's check.
	notAssessed reviewcheck.NotAssessedReason
	// warning, when set, is recorded as a session warning (the banner).
	warning string
	// refused marks a prompt that was never sent and would be refused
	// again on a retry -- a policy refusal, or a frame larger than the
	// gen's agent reads (promptFrameBound, framebound.go): the workflow engine
	// hears it through OnTurnRefused, which escalates the run and queues
	// nothing. Anything else is an undelivered prompt, and backs the
	// session's dispatch timer off (backOffAfterUndeliveredPrompt).
	refused bool
	// backOffSince is the first arm of the dispatch timer's chain of
	// failures, carried from the evaluation that planned the dispatch.
	backOffSince pgtype.Timestamptz
	// undelivered marks a prompt that certainly never reached the
	// sandbox: refused before SendCommand was called, or refused by it
	// with ports.ErrNoLiveSandboxConnection, which writes nothing. The
	// synthetic execution_complete then says so ("delivered": false), and
	// no agent of this turn can be running: the review-verdict endpoint's
	// trace read does not count it as an earlier turn left running
	// (queries/turns.sql, ExistsEarlierTurnLeftRunning). Any other send
	// failure may have written part of the prompt, so it is not marked.
	undelivered bool
}

// syntheticUndeliveredKey is the field failDispatchedTurn adds, set to
// false, to the synthetic execution_complete of a turn whose prompt
// certainly never reached the sandbox (dispatchFailure.undelivered).
// queries/turns.sql's ExistsEarlierTurnLeftRunning reads the same key.
const syntheticUndeliveredKey = "delivered"

// BuildPromptPayload marshals a real, schema-valid sandboxws.Prompt for
// turnID (§3.3: "the turn records the OpenCode conversation id at turn
// start... so follow-up prompts on a fresh sandbox resume the same
// conversation").
//
// messageID (finding F3 (§21.1's amendment)) is the wire Prompt's own MessageId --
// deliberately a CALLER-SUPPLIED parameter, never generated inside this
// function (as it was before this fix): both real call sites (below)
// generate it ONCE, then thread the SAME value into both this payload and
// the SAME UpdateTurnStatus write that already stamps
// dispatched_sandbox_gen/dispatched_event_id (turns.dispatched_message_id,
// migrations/000131), so the wire value the sandbox actually receives and
// the value httpapi.PostReviewVerdict later resolves a verdict-posting
// turn BY are provably the SAME identifier, never two independently-
// generated ones that could drift. assertIdenticalPrompts (workflowengine_
// characterization_integration_test.go) strips this field before
// comparing, exactly as it already did when this function generated it
// internally -- a caller-supplied value changes nothing about that test's
// own byte-identity claim, which was never about MessageId in the first
// place.
//
// Exported ("workflow execution engine", §25.6) specifically so
// internal/adapters/inbound/httpapi's own characterization test
// (workflowengine_characterization_integration_test.go) can call the EXACT
// same function real dispatch uses to build the wire payload from a turn row,
// for BOTH a turn built via today's engine-mediated createTurnLocked and a
// hand-constructed turn simulating the pre-existing direct-dispatch shape
// -- proving the two produce byte-identical sandboxws.Prompt JSON is the
// whole point of that test, so it must call the real function, never a
// re-derived approximation of it. Mirrors CreateSessionCore/CreateTurnCore's
// own precedent of exporting specifically to let a caller/test across a
// package boundary reach the real, single implementation (see turn.go's
// own doc comments) -- a pure rename, no behavior change: both call sites
// below are unaffected other than the name.
//
// receiptRequested (technical plan §3.3, prompt receipts) sets the wire
// Prompt's receiptRequested to true, and only when it is true: a prompt that
// asks for no receipt omits the key, byte-identical to one a control plane
// without receipts sends. Every caller passes the value it recorded in the
// same transaction (promptreceipt.go's recordPromptReceiptRequest), or true
// for a receipt re-send.
//
// The text is the turn's request, opened by the interrupted-turn context
// when the turn was interrupted (technical plan §35.4), and that by the
// continuity recap stored on the turn when it was built for sandboxRow's
// gen (technical plan §35.5, promptText): a prompt carries a recap only to
// the gen it was built for, and a receipt re-send, rebuilt from the same
// row, carries the same text. A turn never interrupted and owed no recap
// sends its request byte for byte.
func BuildPromptPayload(sessionID string, sessionRow sqlcgen.Session, sandboxRow sqlcgen.Sandbox, target sqlcgen.Turn, messageID string, receiptRequested bool) (json.RawMessage, error) {
	return buildPromptPayload(sessionID, sessionRow, sandboxRow, target, messageID, receiptRequested, declaredModels{})
}

// buildPromptPayload is BuildPromptPayload with the models the prompt
// declares (Prompt.models, technical plan §45.3, promptModels in
// probegate.go): a probe turn's probed model, or a turn's model added in
// Settings and active, with the effort a turn on it naming none runs at;
// empty for every other prompt, which then omits the key and is byte for
// byte what it was before.
func buildPromptPayload(sessionID string, sessionRow sqlcgen.Session, sandboxRow sqlcgen.Sandbox, target sqlcgen.Turn, messageID string, receiptRequested bool, models declaredModels) (json.RawMessage, error) {
	prompt := sandboxws.Prompt{
		Type:      "prompt",
		MessageId: messageID,
		SessionId: sessionID,
		Gen:       int(sandboxRow.Gen),
		// nil (first turn, or the first after a fresh spawn cleared it,
		// technical plan §35.5) or the session's own previously-recorded
		// conversation id (§3.3) -- sessions.opencode_conversation_id is
		// nil until a heartbeat reports one.
		ConversationId: sessionRow.OpencodeConversationID,
		Text:           promptText(target, sandboxRow.Gen),
		Model:          target.ModelID,
		// (§29.8): turns.effort mirrors turns.model_id's own
		// dispatch-time threading exactly -- this was the ONE remaining
		// hardcoded nil the spec's own "verified end-to-end" research
		// named explicitly (BuildPromptPayload hardcodes Effort: nil
		// because no column fed it) -- turns.effort now does.
		Effort:   target.Effort,
		ScmName:  scmCommitName,
		ScmEmail: scmCommitEmail,
		PlanMode: target.PlanMode,
	}
	if receiptRequested {
		prompt.ReceiptRequested = &receiptRequested
	}
	if len(models.entries) > 0 {
		prompt.Models = models.entries
		if prompt.Effort == nil {
			prompt.Effort = models.effort
		}
	}
	return json.Marshal(prompt)
}

// promptText is the text of target's prompt to gen: its request; opened,
// when target was interrupted (technical plan §35.4, turns.interrupted_gen),
// by the interrupted-turn context for its recorded reason
// (turn.PromptWithInterruptionContext); and that opened in turn by the
// continuity recap stored on it (technical plan §35.5) when that recap was
// built for gen, joined by continuity.Separator. So the order is recap,
// context, request, and a turn never interrupted and owed no recap is its
// request byte for byte.
func promptText(target sqlcgen.Turn, gen int32) string {
	text := stringOrEmpty(target.Prompt)
	if target.InterruptedGen != nil {
		text = turn.PromptWithInterruptionContext(text, turn.InterruptionReason(stringOrEmpty(target.InterruptionReason)))
	}
	if target.ContinuityRecap == nil || target.ContinuityRecapGen == nil || *target.ContinuityRecapGen != gen {
		return text
	}
	return *target.ContinuityRecap + continuity.Separator + text
}

// toQueueEntries adapts stored turn rows into the generic
// []turn.QueueEntry[pgtype.UUID] shape HasInFlightTurn/NextToDispatch
// need (domain/turn has zero external dependencies, so it cannot know
// about pgtype.UUID or sqlcgen.Turn itself).
func toQueueEntries(turns []sqlcgen.Turn) []turn.QueueEntry[pgtype.UUID] {
	out := make([]turn.QueueEntry[pgtype.UUID], len(turns))
	for i, t := range turns {
		out[i] = turn.QueueEntry[pgtype.UUID]{ID: t.ID, Status: turn.State(t.Status)}
	}
	return out
}

// findTurnByID returns the turn in turns whose ID matches id, if any.
func findTurnByID(turns []sqlcgen.Turn, id pgtype.UUID) (sqlcgen.Turn, bool) {
	for _, t := range turns {
		if t.ID == id {
			return t, true
		}
	}
	return sqlcgen.Turn{}, false
}

// stringOrEmpty dereferences s, or returns "" if s is nil.
func stringOrEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
