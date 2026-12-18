package turnguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/guardcount"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/sessionnotice"
	"github.com/narvidev/narvi/internal/domain/guard"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
	"github.com/narvidev/narvi/internal/platform"
)

// NoticeKinds are the outbox kinds the guard's one notice per crossing
// travels under, one a channel (sessionnotice.Enqueue).
var NoticeKinds = sessionnotice.Kinds{
	Slack:  ports.NotificationKindSlackSessionGuard,
	Linear: ports.NotificationKindLinearSessionGuard,
	GitHub: ports.NotificationKindGitHubSessionGuard,
}

// WarningMessageID is the message id of the warning a refusal records:
// derived from the crossing (sessionguard.WarningKey) -- the session, the
// reason, and the cap and where it was set -- so the events table's own
// (session_id, message_id) dedupe stores one warning per crossing however
// many turns it refuses, and a raised cap, a new crossing, records anew.
func WarningMessageID(r sessionguard.Refusal) string {
	return WarningMessageIDForKey(sessionguard.WarningKey(r))
}

// WarningMessageIDForKey is the message id of the warning stored under key:
// a name-based UUID of it, so one key is one row of the events table's
// (session_id, message_id) dedupe.
func WarningMessageIDForKey(key string) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(key)).String()
}

// UnpricedWarningMessageID is the message id of the one warning that tells a
// capped session its unpriced spend is outside its cap
// (sessionguard.UnpricedWarningKey): one per session, ever.
func UnpricedWarningMessageID(sessionID [16]byte) string {
	return WarningMessageIDForKey(sessionguard.UnpricedWarningKey(sessionID))
}

// WarningAppender writes one session "warning" event, raw under messageID,
// in the caller's transaction and reports whether its row was new: the
// session actor passes its own appendRawEvent, which broadcasts the row
// once the transaction commits.
type WarningAppender func(ctx context.Context, messageID string, raw json.RawMessage) (bool, error)

// Bound is the guard bound to one transaction: what a caller that already
// holds the session's row lock in tx admits and records through
// (internal/app/workflowengine's Deps.Guard, the session actor).
type Bound struct {
	g      *Guard
	tx     pgx.Tx
	append WarningAppender
}

// WithTx binds g to tx. appendWarning is how a warning is written; nil
// writes it through the event store in tx, broadcast by nobody. A nil
// Guard binds to nil, whose every method answers ErrNoGuard.
func (g *Guard) WithTx(tx pgx.Tx, appendWarning WarningAppender) *Bound {
	if g == nil {
		return nil
	}
	return &Bound{g: g, tx: tx, append: appendWarning}
}

// Admit is Guard.Admit in the bound transaction, which also tells a capped
// session with unpriced spend so, once (technical plan §40.1's fourth
// item): when the facts it decided on show an effective cap and an unpriced
// step (sessionguard.UnpricedSpendUnseen), admitted or refused, it writes
// the session's unpriced warning (NoteUnpricedSpend's). Every turn passes
// here at its dispatch, so a session whose cap was set after its unpriced
// spend is told at its next dispatch. The warning refuses nothing and
// enqueues no notice (the owner, 2026-12-08). A write that failed is an
// error, as a read that failed is.
func (b *Bound) Admit(ctx context.Context, sessionID pgtype.UUID, origin sessionguard.Origin, stage Stage) (sessionguard.Admission, *sessionguard.Refusal, error) {
	if b == nil {
		return sessionguard.Admission{}, nil, ErrNoGuard
	}
	sessionRow, facts, admission, refusal, err := b.g.admit(ctx, b.tx, sessionID, origin, stage)
	if err != nil {
		return sessionguard.Admission{}, nil, err
	}
	if sessionguard.UnpricedSpendUnseen(facts) {
		if err := b.noteUnpriced(ctx, sessionRow); err != nil {
			return sessionguard.Admission{}, nil, err
		}
	}
	return admission, refusal, nil
}

// NoteUnpricedSpend is the unpriced warning's other writer: the step that
// records a turn's first unpriced step (the session actor's
// recordStepFinishCost) calls it in the same transaction, under the
// session's row lock, so a session capped when the spend appears is told at
// that moment rather than at its next dispatch. It reads the session row
// and the guard's facts, and writes the session's unpriced warning when
// they show an effective cap and an unpriced step; otherwise nothing. A
// read or write that failed is an error.
func (b *Bound) NoteUnpricedSpend(ctx context.Context, sessionID pgtype.UUID) error {
	if b == nil {
		return ErrNoGuard
	}
	sessionRow, facts, err := b.g.readFacts(ctx, b.tx, sessionID)
	if err != nil {
		return err
	}
	if !sessionguard.UnpricedSpendUnseen(facts) {
		return nil
	}
	return b.noteUnpriced(ctx, sessionRow)
}

// noteUnpriced writes sessionRow's unpriced warning
// (sessionguard.UnpricedText) at its one message id
// (UnpricedWarningMessageID), unless the session already has it: a probe of
// the (session_id, message_id) key first, so the many admissions and steps
// that find it there write nothing at all -- no upsert, no id drawn -- and
// only the first one stores and broadcasts it.
func (b *Bound) noteUnpriced(ctx context.Context, sessionRow sqlcgen.Session) error {
	messageID := UnpricedWarningMessageID(sessionRow.ID.Bytes)
	if _, found, err := b.g.events.WithTx(b.tx).IDForMessageID(ctx, sessionRow.ID, messageID); err != nil {
		return fmt.Errorf("turnguard: read the session's unpriced warning: %w", err)
	} else if found {
		return nil
	}
	inserted, _, err := b.appendWarning(ctx, sessionRow, messageID, sessionguard.UnpricedText())
	if err != nil {
		return fmt.Errorf("turnguard: record the unpriced warning: %w", err)
	}
	if inserted {
		platform.Logger(ctx).Info("turnguard: told a capped session that its unpriced spend is outside its cap",
			"session_id", sessionRow.ID.String(), "message_id", messageID)
	}
	return nil
}

// appendWarning writes one session "warning" event for sessionRow, under
// messageID, carrying text and the session's sandbox gen (0 with no
// sandbox), through the bound appender -- or, when it is nil, the event
// store in the bound transaction -- and reports whether its row was new.
func (b *Bound) appendWarning(ctx context.Context, sessionRow sqlcgen.Session, messageID, text string) (bool, json.RawMessage, error) {
	gen := 0
	if sandboxRow, err := b.g.sandboxes.WithTx(b.tx).Get(ctx, sessionRow.ID); err == nil {
		gen = int(sandboxRow.Gen)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return false, nil, fmt.Errorf("turnguard: read the session's sandbox gen: %w", err)
	}
	msg := sandboxws.Warning{
		Type:      "warning",
		MessageId: messageID,
		SessionId: sessionRow.ID.String(),
		Gen:       gen,
		Message:   text,
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return false, nil, fmt.Errorf("turnguard: marshal the warning: %w", err)
	}
	if b.append != nil {
		inserted, err := b.append(ctx, msg.MessageId, raw)
		return inserted, raw, err
	}
	row, err := b.g.events.WithTx(b.tx).Create(ctx, sqlcgen.CreateEventParams{
		SessionID: sessionRow.ID,
		Type:      "warning",
		MessageID: msg.MessageId,
		Payload:   raw,
	})
	return row.Inserted, raw, err
}

// Recorded is what Record wrote: whether the crossing's warning was new,
// its payload, and whether a notice was enqueued with it, and which.
type Recorded struct {
	WarningInserted bool
	Warning         json.RawMessage
	NoticeEnqueued  bool
	Notice          pgtype.UUID
}

// Record records r for sessionRow in the bound transaction: the session's
// persisted warning, at the crossing's message id (WarningMessageID), and,
// only when that warning is new and notify is true, one outbox notice to
// the session's own channel (sessionnotice.Enqueue, NoticeKinds) -- so a
// crossing is told once, whoever observes it first: a refused creation, a
// queued turn ended at dispatch, an automatic producer. A caller passes
// notify false when it already tells the crossing another way in the same
// transaction: a workflow run escalated with the guard's text. The warning
// carries the session's sandbox gen, 0 with no sandbox.
//
// It also records the refusal's case (technical plan §33.6), counted right
// after the record: the bound transaction's commit is the caller's, and a
// caller that rolls it back leaves the counters ahead of the record by
// this case.
func (b *Bound) Record(ctx context.Context, sessionRow sqlcgen.Session, r *sessionguard.Refusal, notify bool) (Recorded, error) {
	recorded, cases, err := b.record(ctx, sessionRow, r, notify, 0)
	if err != nil {
		return Recorded{}, err
	}
	cases.Count(ctx)
	return recorded, nil
}

// record is Record, with the notice, when one is enqueued and hold is above
// zero, held undelivered for hold (postgres.OutboxStore.HoldNew). It
// returns the refusal's case, recorded and not counted yet (recordCase).
func (b *Bound) record(ctx context.Context, sessionRow sqlcgen.Session, r *sessionguard.Refusal, notify bool, hold time.Duration) (Recorded, guardcount.Pending, error) {
	if b == nil {
		return Recorded{}, guardcount.Pending{}, ErrNoGuard
	}
	text := sessionguard.Text(*r)
	inserted, raw, err := b.appendWarning(ctx, sessionRow, WarningMessageID(*r), text)
	if err != nil {
		return Recorded{}, guardcount.Pending{}, fmt.Errorf("turnguard: record the warning: %w", err)
	}
	out := Recorded{WarningInserted: inserted, Warning: raw}
	if inserted && notify {
		notice, enqueued, err := sessionnotice.EnqueueEntry(ctx, sessionnotice.Stores{
			SlackThreadSessions: b.g.slack.WithTx(b.tx),
			LinearAgentSessions: b.g.linear.WithTx(b.tx),
			GitHubPRSessions:    b.g.github.WithTx(b.tx),
			Outbox:              b.g.outbox.WithTx(b.tx),
		}, sessionRow, NoticeKinds, text)
		if err != nil {
			return Recorded{}, guardcount.Pending{}, fmt.Errorf("turnguard: enqueue the notice: %w", err)
		}
		if enqueued && hold > 0 {
			if _, err := b.g.outbox.WithTx(b.tx).HoldNew(ctx, notice.ID, hold); err != nil {
				return Recorded{}, guardcount.Pending{}, fmt.Errorf("turnguard: hold the notice: %w", err)
			}
		}
		out.NoticeEnqueued = enqueued
		out.Notice = notice.ID
	}
	return out, b.recordCase(ctx, sessionRow, r), nil
}

// recordCase records, once per session under the host turn_admitted
// (technical plan §33.6), the bounds evaluated by the decision that
// refused r. Every refusal path passes here, in the transaction that
// commits the refusal's warning -- RecordRefusal's own where the refusing
// transaction rolled back -- so a refusal is recorded whichever path made
// it. In a savepoint of the bound transaction it reads the session's facts
// again, for the spend cap evaluated beside a no-progress refusal
// (guard.RefusalOutcomes), then records the case. A read or a record that
// fails rolls back to the savepoint and is logged: nothing is counted, and
// the refusal's warning and notice stand.
func (b *Bound) recordCase(ctx context.Context, sessionRow sqlcgen.Session, r *sessionguard.Refusal) guardcount.Pending {
	if b.g.guardCount == nil {
		return guardcount.Pending{}
	}
	logger := platform.Logger(ctx)
	sp, err := b.tx.Begin(ctx)
	if err != nil {
		logger.Warn("turnguard: begin the refusal's case record failed; the refusal is not counted and stands", "session_id", sessionRow.ID.String(), "error", err)
		return guardcount.Pending{}
	}
	defer func() { _ = sp.Rollback(ctx) }()
	facts, err := b.g.facts.WithTx(sp).Facts(ctx, sessionRow.ID, RepoFullNames(ctx, sessionRow))
	if err != nil {
		logger.Warn("turnguard: read the session's caps for the refusal's case failed; the refusal is not counted and stands", "session_id", sessionRow.ID.String(), "error", err)
		return guardcount.Pending{}
	}
	cases := b.g.guardCount.Record(ctx, sp, guard.HostTurnAdmitted, guard.SessionSubject(sessionRow.ID.String()), guard.RefusalOutcomes(facts, r))
	if err := sp.Commit(ctx); err != nil {
		logger.Warn("turnguard: release the refusal's case record failed; the refusal is not counted and stands", "session_id", sessionRow.ID.String(), "error", err)
		return guardcount.Pending{}
	}
	return cases
}

// answeredOnKey is the context key AnsweredOnChannel sets.
type answeredOnKey struct{}

// channelAnswer is what AnsweredOnChannel puts in a context: the source of
// the channel its caller answers a refusal on and, once RecordRefusal held a
// notice for that refusal, the notice and the guard that wrote it.
type channelAnswer struct {
	source sqlcgen.SessionSpawnSource

	mu     sync.Mutex
	guard  *Guard
	notice pgtype.UUID
}

// AnsweredOnChannel returns ctx marked as a request that came in on, and
// whose refusal the caller will answer on, the channel of a session whose
// spawn source is source: a reply in a chat thread answered in that thread,
// a prompt on an issue tracker's agent session answered there, a mention on
// a pull request answered on it.
//
// The crossing must be told on that channel exactly once, and the caller's
// reply is a single best-effort call that may fail. So RecordRefusal still
// enqueues the crossing's notice for a refusal of a session of that source,
// with its warning, before the caller replies -- but held undelivered for
// the guard's notice hold (platform.Timeouts.SessionGuardNoticeHold),
// which outlasts every reply's own bound. The caller calls Answered once its
// reply has landed, and the notice is withdrawn: the reply told the
// channel. A reply that fails, times out, or never runs because the
// process is gone leaves the notice to be delivered once the hold ends. A
// caller that answers somewhere else -- a REST or MCP response, a private
// reply to the one person who clicked or submitted -- leaves ctx unmarked,
// and the notice goes at once.
func AnsweredOnChannel(ctx context.Context, source sqlcgen.SessionSpawnSource) context.Context {
	return context.WithValue(ctx, answeredOnKey{}, &channelAnswer{source: source})
}

// answerFor returns the mark ctx carries for sessionRow's own channel, or
// nil when ctx is unmarked or marked for another source.
func answerFor(ctx context.Context, sessionRow sqlcgen.Session) *channelAnswer {
	a, _ := ctx.Value(answeredOnKey{}).(*channelAnswer)
	if a == nil || a.source != sessionRow.SpawnSource {
		return nil
	}
	return a
}

// Answered records that the caller's reply to a refusal on the session's
// own channel has landed, on ctx marked by AnsweredOnChannel: the notice
// RecordRefusal held for that refusal, if any, is withdrawn -- marked
// delivered in place, never sent (postgres.OutboxStore.MarkDeliveredInPlace).
// A notice a builder already claimed, the hold having passed, is delivered
// as it stands. Best effort, like the reply: a failure is logged, and the
// notice is then delivered once its hold ends, so the channel hears the
// refusal twice rather than never. Call it only after a reply that carried
// the refusal's text has succeeded; an unmarked ctx, or one no refusal held
// a notice for, does nothing.
func Answered(ctx context.Context) {
	a, _ := ctx.Value(answeredOnKey{}).(*channelAnswer)
	if a == nil {
		return
	}
	a.mu.Lock()
	g, notice := a.guard, a.notice
	a.guard, a.notice = nil, pgtype.UUID{}
	a.mu.Unlock()
	if g == nil || !notice.Valid {
		return
	}
	logger := platform.Logger(ctx)
	if _, err := g.outbox.MarkDeliveredInPlace(ctx, notice); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			logger.Info("turnguard: the refusal's held notice was already claimed for delivery; it stands", "outbox_id", notice.String())
			return
		}
		logger.Error("turnguard: withdraw the refusal's held notice failed; it will be delivered once its hold ends", "outbox_id", notice.String(), "error", err)
	}
}

// RecordRefusal records r for sessionID outside the session actor, after
// the refusing transaction rolled back: a person's or bot's turn refused at
// creation, a plan approval or workflow decision refused, the composition
// review declined. In a transaction of its own it takes the session's row
// lock, records the warning and, when it is new, the notice (Bound.Record)
// -- held, when the caller answers the refusal on the session's own channel
// (AnsweredOnChannel), until that reply withdraws it (Answered) or its hold
// ends -- commits, and broadcasts the warning to the session's live
// subscribers.
// Best effort: the refusal has been answered already, so a failure here is
// logged and changes nothing the caller returns. The caller must not hold
// the session's row lock in an open transaction of its own, or this waits
// for it.
func (g *Guard) RecordRefusal(ctx context.Context, sessionID pgtype.UUID, r *sessionguard.Refusal) {
	if g == nil || r == nil {
		return
	}
	logger := platform.Logger(ctx)
	recorded, err := g.recordRefusal(ctx, sessionID, r)
	if err != nil {
		logger.Error("turnguard: record a refusal's warning and notice failed; the refusal stands", "session_id", sessionID.String(), "reason", string(r.Reason), "error", err)
		return
	}
	if recorded.WarningInserted && g.broadcaster != nil {
		g.broadcaster.Broadcast(sessionID.String(), recorded.Warning)
	}
}

func (g *Guard) recordRefusal(ctx context.Context, sessionID pgtype.UUID, r *sessionguard.Refusal) (Recorded, error) {
	tx, err := g.pool.Begin(ctx)
	if err != nil {
		return Recorded{}, fmt.Errorf("turnguard: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := g.sessions.WithTx(tx).GetActorEpochForUpdate(ctx, sessionID); err != nil {
		return Recorded{}, fmt.Errorf("turnguard: lock the session: %w", err)
	}
	sessionRow, err := g.sessions.WithTx(tx).Get(ctx, sessionID)
	if err != nil {
		return Recorded{}, fmt.Errorf("turnguard: read the session: %w", err)
	}
	answer := answerFor(ctx, sessionRow)
	var hold time.Duration
	if answer != nil {
		hold = g.noticeHold
	}
	recorded, cases, err := g.WithTx(tx, nil).record(ctx, sessionRow, r, true, hold)
	if err != nil {
		return Recorded{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Recorded{}, fmt.Errorf("turnguard: commit: %w", err)
	}
	// §33.6: the refusal's case is counted once it is committed.
	cases.Count(ctx)
	if answer != nil && recorded.NoticeEnqueued {
		answer.mu.Lock()
		answer.guard, answer.notice = g, recorded.Notice
		answer.mu.Unlock()
	}
	return recorded, nil
}
