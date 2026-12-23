// This file (continuity.go) is the session actor's half of technical plan
// §35.5's fresh lineage: a sandbox spawned fresh in place of an earlier gen
// of a session that had a turn dispatched to one. The repository is cloned
// again and the agent runtime opens an empty conversation, so the agent has
// neither its context nor any work that was not pushed. The decision is the
// pure sandbox.DecideFreshLineage; the recap is the pure continuity.Build;
// this file reads what they decide on and writes what they decide.
//
// # The claim
//
// Every sandbox the control plane creates is claimed by tryPlanSpawn, so a
// fresh lineage is decided there, once, in the claim's transaction, by
// decideFreshLineage on the row the claim replaces as it was before the
// claim's upsert. Every fresh spawn also forgets the session's
// agent-runtime conversation id: the new box holds no runtime
// conversation, so its first prompt names none, and the agent's heartbeat
// records the one it opens. A restore makes the session name the
// conversation recorded for the snapshot it restores, when one was
// (reseatRestoredConversation, snapshotrestore.go), and a resume leaves the
// id as it is. A claim that starts a fresh lineage marks its gen
// (sandboxes.fresh_lineage_gen); every claim's upsert clears the mark, so it
// counts only for the gen it names, and a later fresh claim that replaces a
// gen whose mark is still pending carries it over. A restore of a snapshot a
// fresh lineage minted before its recap arrived is always marked
// (decideRestoreLineage): that runtime never holds the recap, whatever later
// gens received. Any other restore, and a resume, is never marked.
//
// # The recap
//
// The first prompt sent to a marked gen -- a pending turn's dispatch
// (tryPlanDispatch) or an in-flight turn's re-send (tryPlanReenqueue) --
// opens with a recap of the session's earlier turns (attachContinuityRecap):
// each turn's request and its final text, as ReadWindowFinal reads it over
// the turn's window of the log (TurnContentBounds) -- the one reader the plan
// notices and the session result use -- and, for a re-send, what the turn's
// own attempt on the lost gen had reported. continuity.Build frames it as a
// third party's report for the agent to check against the repository. It is
// held to the room the gen's prompt bound leaves, at most
// platform.ContinuityRecapMaxBytes, and never refuses a turn: when not even
// its frame fits, the turn goes without it and the mark stays for the next
// turn. It is stored on the turn with the gen it was built for, so a receipt
// re-send to that gen sends the same bytes (BuildPromptPayload), and a
// prompt to any other gen carries none of it.
//
// # The mark is cleared on reach
//
// Only evidence the control plane stores that the recap's prompt reached
// the gen clears the mark (clearFreshLineageOnReach, in handleSandboxEvent's
// transaction): the gen's prompt_received for the recap turn's prompt, or
// an event of the turn the prompt opened while that turn is processing on
// the gen -- never the dispatch's commit, nor a send that returned. A send
// that fails, a stop, a refusal or a deadline with no such evidence leave
// it, and the next turn sent to the gen carries a recap of its own.
//
// # One notice for each lost context
//
// A person is told once that the session's context was lost, by one
// persisted warning whose scope is continuity (recordContinuityWarning):
// stored like every event, so fetch_history, the session's event history
// and every reload show it, sent to open pages after its commit, never
// broadcast alone and never posted to a channel. A claim that announces a
// fresh lineage writes the lineage notice, sandbox_fresh_lineage:{gen}
// (noticeFreshSpawn), unless a refusal or downgrade of a restore in the
// same claim was written for the first time: that notice, with the
// recap's sentence appended, says the loss instead. A retirement that
// discards a gen's context writes its own notice, with the sentence when a
// turn was dispatched at or before that gen, and then marks the retired
// gen with its own cause (noticeRetiredLoss), so the next fresh claim is
// marked under that cause and says nothing more -- unless the retired gen
// still owes its own lineage's recap: then the retirement writes nothing
// and the next claim carries that mark. A carried mark, and a
// restore marked because its snapshot never received the recap, announce
// nothing: the loss was announced when the lineage began.
//
// Nothing here waits: no state, edge, timer or timeout is added.

package sessionactor

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/continuity"
	"github.com/narvidev/narvi/internal/domain/sandbox"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/platform"
)

// freshLineagePending reports whether row's live gen is a fresh lineage
// whose recap has not yet reached it: its mark names it.
func freshLineagePending(row sqlcgen.Sandbox) bool {
	return row.FreshLineageGen != nil && *row.FreshLineageGen == row.Gen
}

// freshLineageRetirement is the cause a retirement recorded with row's
// mark while the mark counts for its live gen (sandboxes.fresh_lineage_cause),
// LineageCauseNone when a claim set it or none counts.
// sandbox.DecideFreshLineage reads only a retirement's cause from it.
func freshLineageRetirement(row sqlcgen.Sandbox) sandbox.LineageCause {
	if !freshLineagePending(row) || row.FreshLineageCause == nil {
		return sandbox.LineageCauseNone
	}
	return sandbox.LineageCause(*row.FreshLineageCause)
}

// freshLineageNote is what a fresh-spawn claim decided about the fresh
// lineage it may start, logged and counted once the claim has committed
// (logFreshLineage).
type freshLineageNote struct {
	decision sandbox.LineageDecision
	// gen is the gen the claim created.
	gen int
	// replacedGen and replacedStatus are the row the claim replaced, as it
	// was before the claim's upsert: 0 and "" for a session's first gen.
	replacedGen    int32
	replacedStatus string
	// snapshotID is the snapshot the replaced row recorded, "" for none.
	snapshotID string
	// dockerRequired is whether the session's environment runs a container
	// daemon, which is never snapshotted (§27.8).
	dockerRequired bool
	// conversationCleared is whether the claim forgot a recorded
	// agent-runtime conversation id.
	conversationCleared bool
	// notice is the messageId of the notice that announced the loss in
	// this claim: the lineage notice, or the refusal that stood for it;
	// "" when the claim announced nothing (noticeFreshSpawn).
	notice string
}

// lineageRefusal is the restore a fresh-spawn claim refused, as
// sandbox.DecideFreshLineage reads it: one whose snapshot is cleared (its
// provenance, the repository-hooks boundary), or kept (§27.8, §30.4(3)).
func lineageRefusal(refusal *snapshotRefusal) sandbox.LineageRefusal {
	switch {
	case refusal == nil:
		return sandbox.LineageRefusalNone
	case refusal.clear:
		return sandbox.LineageRefusalCleared
	default:
		return sandbox.LineageRefusalKept
	}
}

// replacedLive reports whether a gen at status was still spawning,
// connecting, booting or ready when a fresh claim replaced it: given up on
// as stuck (EvaluateSpawnDecision's recovery carve-outs).
func replacedLive(status sandbox.State) bool {
	switch status {
	case sandbox.StateSpawning, sandbox.StateConnecting, sandbox.StateBooting, sandbox.StateReady:
		return true
	}
	return false
}

// decideFreshLineage settles, in the fresh-spawn claim's own transaction,
// what technical plan §35.5 asks of it: the session's agent-runtime
// conversation id is forgotten when the claim replaces an existing row, and
// sandbox.DecideFreshLineage decides, on sandboxRow -- the row the claim
// replaced, as it was before the claim's upsert -- whether newGen starts a
// fresh lineage, which is marked when it does. refusal is the restore the
// claim refused, wasRotating whether the replaced gen was rotating, and
// dockerRequired whether the session's environment runs a container daemon.
func (a *Actor) decideFreshLineage(
	ctx context.Context, tx pgx.Tx,
	sandboxRow sqlcgen.Sandbox, hasSandbox bool, newGen int,
	refusal *snapshotRefusal, wasRotating, dockerRequired bool,
) (*freshLineageNote, error) {
	note := &freshLineageNote{gen: newGen, dockerRequired: dockerRequired}
	facts := sandbox.LineageFacts{
		Claim:    sandbox.LineageClaimSpawn,
		FirstGen: !hasSandbox || sandbox.State(sandboxRow.Status) == sandbox.StatePending,
		Refusal:  lineageRefusal(refusal),
		Rotating: wasRotating,
	}
	if hasSandbox {
		note.replacedGen, note.replacedStatus = sandboxRow.Gen, string(sandboxRow.Status)
		note.snapshotID = stringOrEmpty(sandboxRow.SnapshotID)
		facts.ReplacedMarkPending = freshLineagePending(sandboxRow)
		facts.ReplacedMarkRetirement = freshLineageRetirement(sandboxRow)
		facts.ReplacedLive = replacedLive(sandbox.State(sandboxRow.Status))

		cleared, err := a.stores.session.WithTx(tx).ClearConversationID(ctx, a.sessionID)
		if err != nil {
			return nil, fmt.Errorf("sessionactor: forget the conversation id on a fresh spawn: %w", err)
		}
		note.conversationCleared = cleared
	}
	if !facts.FirstGen {
		dispatched, err := a.stores.turn.WithTx(tx).HasTurnDispatchedBeforeGen(ctx, a.sessionID, int32(newGen))
		if err != nil {
			return nil, fmt.Errorf("sessionactor: read whether a turn was dispatched before the fresh spawn: %w", err)
		}
		facts.PriorTurnDispatched = dispatched
	}
	note.decision = sandbox.DecideFreshLineage(facts)
	if note.decision.Mark {
		if err := a.stores.sandbox.WithTx(tx).MarkFreshLineage(ctx, a.sessionID, int32(newGen)); err != nil {
			return nil, fmt.Errorf("sessionactor: mark the fresh lineage: %w", err)
		}
		if hasSandbox {
			if err := a.stores.sandbox.WithTx(tx).MarkReplacedByFreshLineage(ctx, a.sessionID, sandboxRow.Gen); err != nil {
				return nil, fmt.Errorf("sessionactor: record the fresh lineage in the replaced gen's history: %w", err)
			}
		}
	}
	return note, nil
}

// continuityWarningScope is the scope of every warning that tells a reader
// the agent's working context was lost or rewound (technical plan §35.5,
// the sandbox-ws warning's scope).
const continuityWarningScope = "continuity"

// lineageNoticeMessageIDPrefix keys the lineage notice:
// sandbox_fresh_lineage:{gen}, the gen that starts the fresh lineage.
const lineageNoticeMessageIDPrefix = "sandbox_fresh_lineage:"

// lineageNoticeMessageID is the lineage notice's messageId for gen.
func lineageNoticeMessageID(gen int) string {
	return lineageNoticeMessageIDPrefix + strconv.Itoa(gen)
}

// recordContinuityWarning writes, in tx, a persisted session warning at
// gen whose scope is continuity -- one that tells a reader the agent's
// working context was lost or rewound (technical plan §35.5) -- under
// messageID, which the event store dedupes on, and reports whether it was
// stored for the first time. It is stored through appendRawEvent, so
// fetch_history, the session's event history and every reload show it,
// and sent to open pages after the commit like every stored event; it is
// never broadcast alone, and never enqueued to the outbox or posted to a
// channel.
func (a *Actor) recordContinuityWarning(ctx context.Context, tx pgx.Tx, gen int, messageID, text string) (bool, error) {
	scope := continuityWarningScope
	raw, err := json.Marshal(sandboxws.Warning{
		Type:      "warning",
		MessageId: messageID,
		SessionId: a.sessionID.String(),
		Gen:       gen,
		Message:   text,
		Scope:     &scope,
	})
	if err != nil {
		return false, fmt.Errorf("sessionactor: marshal the continuity warning: %w", err)
	}
	inserted, err := a.appendRawEvent(ctx, tx, "warning", messageID, raw)
	if err != nil {
		return false, fmt.Errorf("sessionactor: append the continuity warning: %w", err)
	}
	return inserted, nil
}

// lineageNoticeText is the lineage notice of a claim that announced a fresh
// lineage for cause: why the sandbox was started fresh, what the new one
// lacks, and the recap its next turn carries. refusal is the restore the
// claim refused, whose own text it repeats when that refusal's warning was
// deduped; snapshotID is the snapshot the replaced row recorded, "" for
// none; dockerRequired is whether the session's environment runs a
// container daemon, which is never snapshotted (§27.8).
func lineageNoticeText(cause sandbox.LineageCause, refusal *snapshotRefusal, snapshotID string, dockerRequired bool) string {
	if refusal != nil {
		return refusal.warning + continuityRecapNotice
	}
	var opening string
	switch {
	case cause == sandbox.LineageCauseRotationNoSnapshot:
		opening = lineageRotationOpening
	case cause == sandbox.LineageCauseStuckRespawn && snapshotID != "":
		opening = fmt.Sprintf(lineageStuckSnapshotOpening, snapshotID)
	case cause == sandbox.LineageCauseStuckRespawn:
		opening = lineageStuckOpening
	case dockerRequired:
		opening = lineageDaemonOpening
	default:
		opening = lineageNoSnapshotOpening
	}
	return opening + lineageLost + continuityRecapNotice
}

// noticeFreshSpawn writes, in a fresh-spawn claim's transaction, the one
// notice the claim owes (technical plan §35.5), plan.lineage being what it
// decided and refusal the restore it refused, if any. A refused restore's
// warning is written first, as it always is, with continuityRecapNotice
// appended when the claim marks: when it is stored for the first time, it
// is the loss's notice. Otherwise a claim that announces writes the
// lineage notice at the new gen, sandbox_fresh_lineage:{gen} -- for a
// refusal deduped, a kept snapshot downgraded again, its text and the
// sentence. A carried mark announces nothing.
func (a *Actor) noticeFreshSpawn(ctx context.Context, tx pgx.Tx, plan *spawnPlan, refusal *snapshotRefusal) error {
	note := plan.lineage
	if refusal != nil {
		suffix := ""
		if note.decision.Mark {
			suffix = continuityRecapNotice
		}
		inserted, err := a.applySnapshotRefusal(ctx, tx, plan, refusal, suffix)
		if err != nil {
			return err
		}
		if inserted {
			if note.decision.Announce {
				note.notice = snapshotRefusalMessageIDPrefix + refusal.snapshotID
			}
			return nil
		}
	}
	if !note.decision.Announce {
		return nil
	}
	messageID := lineageNoticeMessageID(plan.gen)
	text := lineageNoticeText(note.decision.Cause, refusal, note.snapshotID, note.dockerRequired)
	if _, err := a.recordContinuityWarning(ctx, tx, plan.gen, messageID, text); err != nil {
		return err
	}
	note.notice = messageID
	return nil
}

// noticeRetiredLoss writes, in the transaction of a retirement that
// discards the context of row's live gen -- the review checkout's and the
// repository-hooks gate's, with or without a snapshot -- the retirement's
// own notice through write, which is handed the suffix to append and
// reports whether the notice was stored for the first time. When a turn
// was dispatched at or before the gen, the next fresh claim starts a fresh
// lineage: the notice says the recap the new sandbox will carry, and once
// it is stored the retired gen is marked with cause, the retirement's, so
// that claim is marked under it and writes no notice of its own
// (sandbox.DecideFreshLineage's row 5). A notice deduped marks nothing,
// and the claim announces the loss itself.
//
// A gen whose own mark is still pending (freshLineagePending) is a fresh
// lineage whose recap never reached it: the context its retirement
// discards is the one its lineage's notice already announced lost, and no
// turn has run on it since. Its retirement writes no notice and leaves the
// mark as it is, so the next claim carries it (row 5's carried branch) and
// the loss stays announced and counted once. The retirement is still
// logged, at INFO here and by its caller.
func (a *Actor) noticeRetiredLoss(ctx context.Context, tx pgx.Tx, row sqlcgen.Sandbox, cause sandbox.LineageCause, write func(suffix string) (bool, error)) error {
	gen := row.Gen
	if freshLineagePending(row) {
		a.logger.Info(retiredLossAlreadyAnnouncedLogMessage,
			"session_id", a.sessionID.String(), "gen", gen, "cause", string(cause), "snapshot_id", stringOrEmpty(row.SnapshotID))
		return nil
	}
	owed, err := a.stores.turn.WithTx(tx).HasTurnDispatchedBeforeGen(ctx, a.sessionID, gen+1)
	if err != nil {
		return fmt.Errorf("sessionactor: read whether a turn was dispatched to the retired gen: %w", err)
	}
	suffix := ""
	if owed {
		suffix = continuityRecapNotice
	}
	inserted, err := write(suffix)
	if err != nil {
		return err
	}
	if !owed || !inserted {
		return nil
	}
	if err := a.stores.sandbox.WithTx(tx).MarkFreshLineageRetired(ctx, a.sessionID, gen, string(cause)); err != nil {
		return fmt.Errorf("sessionactor: mark the retired gen's lost context: %w", err)
	}
	return nil
}

// snapshotUnrecapped reports whether row records snapshotID as minted by a
// gen whose fresh-lineage recap had not reached it
// (sandboxes.snapshot_recap_owed_id, keyed by the snapshot's id).
func snapshotUnrecapped(row sqlcgen.Sandbox, snapshotID string) bool {
	return row.SnapshotRecapOwedID != nil && *row.SnapshotRecapOwedID == snapshotID
}

// decideRestoreLineage settles, in a restore claim's own transaction, the
// one case in which a restore is marked (technical plan §35.5,
// sandbox.DecideFreshLineage's row 0): the snapshot the claim restores,
// snapshotID, was minted by a fresh lineage before its recap arrived. That
// runtime holds neither the earlier conversation nor the recap, whatever
// later gens received, so newGen is marked: the replaced gen's pending
// mark carried, or marked again when the recap had since reached a later
// gen, never announced again either way. A restore of any other snapshot
// is not marked.
func (a *Actor) decideRestoreLineage(ctx context.Context, tx pgx.Tx, sandboxRow sqlcgen.Sandbox, newGen int, snapshotID string) (*freshLineageNote, error) {
	note := &freshLineageNote{
		gen: newGen, replacedGen: sandboxRow.Gen, replacedStatus: string(sandboxRow.Status), snapshotID: snapshotID,
	}
	note.decision = sandbox.DecideFreshLineage(sandbox.LineageFacts{
		Claim:                      sandbox.LineageClaimRestore,
		ReplacedMarkPending:        freshLineagePending(sandboxRow),
		Rotating:                   rotating(sandboxRow),
		RestoredSnapshotUnrecapped: snapshotUnrecapped(sandboxRow, snapshotID),
	})
	if note.decision.Mark {
		if err := a.stores.sandbox.WithTx(tx).MarkFreshLineage(ctx, a.sessionID, int32(newGen)); err != nil {
			return nil, fmt.Errorf("sessionactor: carry the fresh-lineage mark into the restored gen: %w", err)
		}
	}
	return note, nil
}

// retiredLossAlreadyAnnouncedLogMessage is noticeRetiredLoss's line for a
// retirement of a gen that still owes its lineage's recap.
const retiredLossAlreadyAnnouncedLogMessage = "sessionactor: a retired gen still owed its fresh lineage's recap: the loss was announced when the lineage began, so the retirement writes no notice and the next claim carries the mark"

// freshLineageLogMessage, freshLineageCarriedLogMessage,
// freshLineageRetiredLogMessage and freshLineageRemarkedLogMessage are
// logFreshLineage's messages.
const (
	freshLineageLogMessage        = "sessionactor: a fresh lineage: the sandbox was spawned fresh in place of an earlier gen, without the agent's conversation or any work that was not pushed; its first turn carries a recap"
	freshLineageCarriedLogMessage = "sessionactor: a fresh lineage carried over: the gen it replaces never received its recap, so this one owes it"
	// freshLineageRetiredLogMessage is a fresh spawn in place of a gen a
	// retirement took out, whose own warning announced the loss.
	freshLineageRetiredLogMessage = "sessionactor: a fresh lineage after a retirement: the retired gen's own warning announced the loss, so this claim announces nothing; its first turn carries a recap"
	// freshLineageRemarkedLogMessage is a restore of a snapshot minted
	// before its fresh lineage's recap arrived, after the recap reached a
	// later gen: the restored runtime owes it again.
	freshLineageRemarkedLogMessage = "sessionactor: a fresh lineage's unrecapped snapshot restored: the restored runtime never received the recap, so this gen owes it again"
)

// logFreshLineage logs and counts what plan's claim decided about the fresh
// lineage, after the claim committed (executePlans), never inside it: an
// announced mark at WARN, a carried one at INFO, one after a retirement at
// INFO under the retirement's cause, and a restore of an unrecapped
// snapshot marked again at INFO, each on sandbox_fresh_lineage_total. A claim that marked nothing -- a restore of
// any other snapshot, a resume, a session's first spawn, one before any
// turn was dispatched -- records nothing.
func (a *Actor) logFreshLineage(ctx context.Context, plan *spawnPlan) {
	n := plan.lineage
	if n == nil || !n.decision.Mark {
		return
	}
	fields := []any{
		"session_id", a.sessionID.String(), "gen", n.gen, "cause", string(n.decision.Cause), "carried", n.decision.Carried,
		"replaced_gen", n.replacedGen, "replaced_status", n.replacedStatus, "snapshot_id", n.snapshotID,
		"docker_required", n.dockerRequired, "conversation_cleared", n.conversationCleared, "notice", n.notice,
	}
	switch {
	case n.decision.Announce:
		a.logger.Warn(freshLineageLogMessage, fields...)
	case n.decision.Carried:
		a.logger.Info(freshLineageCarriedLogMessage, fields...)
	case n.decision.Cause.IsRetirement():
		a.logger.Info(freshLineageRetiredLogMessage, fields...)
	default:
		a.logger.Info(freshLineageRemarkedLogMessage, fields...)
	}
	if a.opsMetrics.freshLineage == nil {
		return
	}
	a.opsMetrics.freshLineage.Add(ctx, 1, metric.WithAttributes(
		attribute.String("cause", string(n.decision.Cause)),
		attribute.Bool("carried", n.decision.Carried),
	))
}

// The outcome attribute of turn_continuity_recap_total (opsmetrics.go).
const (
	continuityRecapOutcomeAttached  = "attached"
	continuityRecapOutcomeTrimmed   = "trimmed"
	continuityRecapOutcomeNoRoom    = "no_room"
	continuityRecapOutcomeDelivered = "delivered"
)

// recapNote is what a dispatch to a fresh lineage did about its recap,
// logged and counted once the dispatch has committed (logContinuityRecap).
type recapNote struct {
	outcome string
	turnID  pgtype.UUID
	gen     int32
	// budget is the room the recap had, in JSON-encoded bytes.
	budget int
	// bytes is the recap's own size, JSON-encoded; 0 with no_room.
	bytes int
	// turns and omitted are the earlier turns it reports and leaves out.
	turns, omitted int
	// interrupted is whether it was for a re-send of a turn in flight.
	interrupted bool
}

// promptBuilder builds the prompt of a turn as it stands, for the dispatch
// that sends it.
type promptBuilder func(target sqlcgen.Turn) (json.RawMessage, error)

// attachContinuityRecap opens target's prompt to sandboxRow's gen with the
// recap of the session's earlier turns when that gen is a fresh lineage
// whose recap is still owed (technical plan §35.5), and returns the payload
// to send and what it did; payload, nil otherwise. payload is target's
// prompt built without a recap, and build builds it again for target as it
// stands. interrupted is true for a re-send of a turn in flight on a lost
// gen, whose own attempt there the recap reports too.
//
// The recap is held to the room the gen's bound leaves the payload, at most
// platform.ContinuityRecapMaxBytes (continuity.Build), so it can never push
// the prompt over the bound executeDispatch refuses at. When not even its
// frame fits, nothing is attached, and the mark stays for the next turn.
// Otherwise it is stored on the turn with the gen, in this transaction
// (SetTurnContinuityRecap), and the payload rebuilt from the turn as
// stored, so a receipt re-send rebuilt from the row sends the same bytes.
func (a *Actor) attachContinuityRecap(
	ctx context.Context, tx pgx.Tx,
	sandboxRow sqlcgen.Sandbox, turns []sqlcgen.Turn, target sqlcgen.Turn, interrupted bool,
	payload json.RawMessage, build promptBuilder,
) (json.RawMessage, *recapNote, error) {
	if !freshLineagePending(sandboxRow) {
		return payload, nil, nil
	}
	room := promptFrameBound(sandboxRow) - len(payload) - continuity.EncodedLen(continuity.Separator)
	note := &recapNote{
		turnID: target.ID, gen: sandboxRow.Gen, interrupted: interrupted,
		budget: min(platform.ContinuityRecapMaxBytes, room),
	}
	in, err := a.recapTurns(ctx, tx, turns, target, interrupted, note.budget)
	if err != nil {
		return nil, nil, err
	}
	recap, ok := continuity.Build(in, note.budget)
	if !ok {
		note.outcome = continuityRecapOutcomeNoRoom
		return payload, note, nil
	}
	if err := a.stores.turn.WithTx(tx).SetContinuityRecap(ctx, target.ID, recap.Text, sandboxRow.Gen); err != nil {
		return nil, nil, fmt.Errorf("sessionactor: store the continuity recap: %w", err)
	}
	gen := sandboxRow.Gen
	target.ContinuityRecap, target.ContinuityRecapGen = &recap.Text, &gen
	if payload, err = build(target); err != nil {
		return nil, nil, err
	}
	note.outcome = continuityRecapOutcomeAttached
	if recap.Trimmed {
		note.outcome = continuityRecapOutcomeTrimmed
	}
	note.bytes, note.turns, note.omitted = continuity.EncodedLen(recap.Text), recap.Turns, recap.Omitted
	return payload, note, nil
}

// recapTurns reads what the recap of target's prompt reports: every turn of
// turns dispatched before it, in dispatch order (TurnContentBounds' order),
// counted; the newest of them, MaxTurns at most, each with its request and
// its final text as ReadWindowFinal reads it over the turn's window
// (TurnContentBounds over turns as loaded); and, when interrupted, what
// target's own attempt on the lost gen reported -- its window from its
// dispatched_event_id as loaded, before the re-send moved it, to the log's
// end. The turns are read newest first, and the reads stop once a recap of
// what was read, within budget, leaves the oldest read turn out: no older
// one would be kept either. So at most the turns that fit and one more are
// read, each held to planContentEventFetchLimit frames.
func (a *Actor) recapTurns(
	ctx context.Context, tx pgx.Tx,
	turns []sqlcgen.Turn, target sqlcgen.Turn, interrupted bool, budget int,
) (continuity.Input, error) {
	events := a.stores.event.WithTx(tx)
	var earlier []sqlcgen.Turn
	for _, t := range turns {
		if t.DispatchedEventID != nil && t.ID != target.ID {
			earlier = append(earlier, t)
		}
	}
	sort.SliceStable(earlier, func(i, j int) bool { return *earlier[i].DispatchedEventID < *earlier[j].DispatchedEventID })

	in := continuity.Input{Earlier: len(earlier)}
	if interrupted {
		final, found, err := ReadWindowFinal(ctx, events, a.sessionID, target.DispatchedEventID, nil)
		if err != nil {
			return continuity.Input{}, err
		}
		attempt := continuity.Attempt{Report: final, Reported: found}.Quotable()
		in.Interrupted = &attempt
	}
	var newestFirst []continuity.Turn
	for i := len(earlier) - 1; i >= 0 && len(newestFirst) < continuity.MaxTurns; i-- {
		t := earlier[i]
		lower, upper, _ := TurnContentBounds(turns, t.ID)
		final, found, err := ReadWindowFinal(ctx, events, a.sessionID, lower, upper)
		if err != nil {
			return continuity.Input{}, err
		}
		// Prepared once, here: the Builds below quote it as it stands.
		newestFirst = append(newestFirst, continuity.Turn{
			Number: i + 1, Status: turn.State(t.Status), EndReason: stringOrEmpty(t.EndReason),
			Request: recapRequest(t), Report: final, Reported: found,
		}.Quotable())
		in.Turns = oldestFirst(newestFirst)
		if recap, ok := continuity.Build(in, budget); !ok || recap.Turns < len(newestFirst) {
			break
		}
	}
	return in, nil
}

// recapRequest is what t was asked with, as a recap quotes it: the lane's
// own text a person's label or button sent (turns.request_text), before the
// review context was folded into the prompt around it, or else the stored
// prompt, which continuity.Build reads as the person's own request
// (continuity.PersonsRequest).
func recapRequest(t sqlcgen.Turn) string {
	if text := stringOrEmpty(t.RequestText); text != "" {
		return text
	}
	return stringOrEmpty(t.Prompt)
}

// oldestFirst is turns, read newest first, in the order a recap takes them.
func oldestFirst(turns []continuity.Turn) []continuity.Turn {
	out := make([]continuity.Turn, len(turns))
	for i, t := range turns {
		out[len(turns)-1-i] = t
	}
	return out
}

// The log messages of the recap's dispatch and of its arrival.
const (
	continuityRecapAttachedLogMessage  = "sessionactor: the first turn sent to a fresh lineage carries a recap of the session's earlier turns"
	continuityRecapNoRoomLogMessage    = "sessionactor: no room for the continuity recap within the gen's prompt bound; the turn is sent without it, and the next turn carries it"
	continuityRecapDeliveredLogMessage = "sessionactor: the continuity recap reached its sandbox; the fresh-lineage mark is cleared"
)

// logContinuityRecap logs and counts what a dispatch did about its gen's
// recap, after the dispatch committed (executePlans): attached or trimmed
// at INFO, no_room at WARN, each on turn_continuity_recap_total. nil
// records nothing.
func (a *Actor) logContinuityRecap(ctx context.Context, n *recapNote) {
	if n == nil {
		return
	}
	fields := []any{
		"session_id", a.sessionID.String(), "turn_id", n.turnID.String(), "gen", n.gen, "outcome", n.outcome,
		"budget_bytes", n.budget, "recap_bytes", n.bytes, "turns", n.turns, "omitted", n.omitted, "interrupted", n.interrupted,
	}
	if n.outcome == continuityRecapOutcomeNoRoom {
		a.logger.Warn(continuityRecapNoRoomLogMessage, fields...)
	} else {
		a.logger.Info(continuityRecapAttachedLogMessage, fields...)
	}
	a.recordContinuityRecap(ctx, n.outcome)
}

// recordContinuityRecap counts one turn_continuity_recap_total outcome.
func (a *Actor) recordContinuityRecap(ctx context.Context, outcome string) {
	if a.opsMetrics.continuityRecap == nil {
		return
	}
	a.opsMetrics.continuityRecap.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome)))
}

// promptReachEvidence reports whether cmd, an event of the live gen, is
// evidence that a prompt reached it (technical plan §35.5), and for a
// prompt_received, the prompt it is for. The evidence is a prompt_received
// that names its prompt, or an event of a turn the agent is running -- the
// step, text, tool and sub-task frames, and the agent's own
// execution_complete, which handleSandboxEvent only ever receives from the
// sandbox. A frame of the boot or of the connection -- ready, heartbeat,
// boot_progress, git_sync, boot_timing, a warning -- is not.
func promptReachEvidence(cmd SandboxEvent) (evidence bool, promptMessageID *string) {
	switch cmd.Type {
	case "prompt_received":
		// Only the prompt it names is read, as the receipt's own key is
		// (promptreceipt.go): the rest of the frame decides nothing here.
		var evt struct {
			PromptMessageID string `json:"promptMessageId"`
		}
		if err := json.Unmarshal(cmd.Raw, &evt); err != nil || evt.PromptMessageID == "" {
			return false, nil
		}
		return true, &evt.PromptMessageID
	case "step_start", "token", "tool_call", "tool_result", "step_finish", "sub_task_start", "sub_task_finish", "execution_complete":
		return true, nil
	}
	return false, nil
}

// clearFreshLineageOnReach clears row's mark, in the transaction that
// stores cmd, when cmd is evidence that the prompt carrying the gen's recap
// reached it (promptReachEvidence, ClearSandboxFreshLineageOnReach): only
// while the mark counts for row's live gen, and only for the turn that
// carries a recap built for that gen. Not gated on the event being stored
// for the first time: a replayed frame is evidence too. Reports whether
// it cleared the mark.
func (a *Actor) clearFreshLineageOnReach(ctx context.Context, tx pgx.Tx, row sqlcgen.Sandbox, cmd SandboxEvent) (bool, error) {
	if !freshLineagePending(row) {
		return false, nil
	}
	evidence, promptMessageID := promptReachEvidence(cmd)
	if !evidence {
		return false, nil
	}
	n, err := a.stores.sandbox.WithTx(tx).ClearFreshLineageOnReach(ctx, a.sessionID, row.Gen, promptMessageID)
	if err != nil {
		return false, fmt.Errorf("sessionactor: clear the fresh-lineage mark on the recap's arrival: %w", err)
	}
	return n > 0, nil
}

// logContinuityRecapDelivered logs and counts a recap's arrival at gen,
// after the event that showed it committed.
func (a *Actor) logContinuityRecapDelivered(ctx context.Context, gen int32, eventType string) {
	a.logger.Info(continuityRecapDeliveredLogMessage,
		"session_id", a.sessionID.String(), "gen", gen, "event_type", eventType)
	a.recordContinuityRecap(ctx, continuityRecapOutcomeDelivered)
}
