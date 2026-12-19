package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/piruntime"
)

// SessionStore is a thin, pass-through wrapper around the sqlc-generated
// session queries (§4.3 SessionStore). No caching, no retries, no business
// rules — that lives in app/sessionactor (§2).
type SessionStore struct {
	q *sqlcgen.Queries
	// runtimeOffer is the agent runtimes this deployment offers and its
	// default (technical plan §45.3): Create resolves every session's
	// runtime through it, and the creation routes read it to refuse a
	// runtime or a model up front (RuntimeOffer). Set once by
	// WithRuntimeOffer.
	runtimeOffer agentruntime.Offer
	// modelResolver reads a model against the runtime that runs it, a
	// model added in Settings included (technical plan §45.3): what the
	// creation routes and the automation launch check read through
	// ModelFacts. Set by WithModelResolver; builtInModelResolver until.
	modelResolver modelcatalog.Resolver
}

// builtInModelResolver is the resolver a store built by NewSessionStore
// holds until WithModelResolver says otherwise: this binary's generated
// catalogue at its pi pin, with the default bound on inconclusive probes.
// A pin that does not parse, which platform.Load refuses at boot, leaves
// it at no pin, at which no model added in Settings is active.
func builtInModelResolver() modelcatalog.Resolver {
	pin := ""
	if p, err := piruntime.Pin(); err == nil {
		pin = p.PiVersion
	}
	return modelcatalog.NewResolver(pin, platform.DefaultTimeouts().AddedModelProbeMaxInconclusive)
}

// builtInRuntimeOffer is the offer a store built by NewSessionStore holds
// until WithRuntimeOffer says otherwise: OpenCode alone, the built-in
// default, as platform.Config.RuntimeOffer builds it for a deployment that
// configures no runtime.
func builtInRuntimeOffer() agentruntime.Offer {
	openCode, _ := agentruntime.Declared(agentruntime.OpenCode)
	offer, err := agentruntime.NewOffer(agentruntime.OpenCode, map[agentruntime.Name]agentruntime.Offered{agentruntime.OpenCode: {Capabilities: openCode}})
	if err != nil {
		panic(fmt.Sprintf("postgres: the built-in runtime offer: %v", err))
	}
	return offer
}

// NewSessionStore builds a SessionStore backed by pool, whose Create
// records OpenCode, the built-in default runtime, until WithRuntimeOffer
// says otherwise.
func NewSessionStore(pool *pgxpool.Pool) *SessionStore {
	return &SessionStore{q: sqlcgen.New(pool), runtimeOffer: builtInRuntimeOffer(), modelResolver: builtInModelResolver()}
}

// WithRuntimeOffer returns a SessionStore whose Create resolves every
// session's runtime through offer (platform.Config.RuntimeOffer): the
// control plane's one store, built with the deployment's offer, is the one
// every creation path inserts through. An offer with no default -- the
// zero Offer, which offers nothing -- is a programming error, refused here
// rather than left to fail every create.
func (s *SessionStore) WithRuntimeOffer(offer agentruntime.Offer) *SessionStore {
	if _, err := offer.Resolve(""); err != nil {
		panic(fmt.Sprintf("postgres: SessionStore.WithRuntimeOffer: an offer with no default runtime: %v", err))
	}
	return &SessionStore{q: s.q, runtimeOffer: offer, modelResolver: s.modelResolver}
}

// WithModelResolver returns a SessionStore whose ModelFacts reads through
// r: the control plane's one store gets the resolver at this binary's pin
// and the configured bound on inconclusive probes.
func (s *SessionStore) WithModelResolver(r modelcatalog.Resolver) *SessionStore {
	return &SessionStore{q: s.q, runtimeOffer: s.runtimeOffer, modelResolver: r}
}

// ModelResolver is the resolver ModelFacts reads through.
func (s *SessionStore) ModelResolver() modelcatalog.Resolver {
	return s.modelResolver
}

// ModelFacts is what agentruntime.CheckModel reads of model on runtime
// (modelcatalog.Resolver.Facts), a model added in Settings read through
// the store's pool or transaction: the creation routes' early refusals and
// the automation launch check. The dispatch gate, the check's authority,
// reads in its own transaction.
func (s *SessionStore) ModelFacts(ctx context.Context, runtime agentruntime.Name, model string) (agentruntime.ModelFacts, error) {
	return s.modelResolver.Facts(ctx, &AddedModelStore{q: s.q}, runtime, model)
}

// RuntimeOffer is the offer this store resolves runtimes through: what
// the creation routes check a requested runtime, plan mode and models
// against before anything is written (technical plan §45.3).
func (s *SessionStore) RuntimeOffer() agentruntime.Offer {
	return s.runtimeOffer
}

// WithTx returns a SessionStore whose queries run on tx instead of the
// pool this store was built with — used by app/sessionactor's
// epoch-fenced transactional-write helper, which needs
// GetActorEpochForUpdate and UpdateStatus to run inside the SAME
// transaction (§2: "state transition + appended event + outbox entries
// commit in ONE Postgres transaction"). It keeps the store's offer and
// model resolver.
func (s *SessionStore) WithTx(tx pgx.Tx) *SessionStore {
	return &SessionStore{q: s.q.WithTx(tx), runtimeOffer: s.runtimeOffer, modelResolver: s.modelResolver}
}

// Create inserts a new session row and returns it. It is the only insert
// of a session (queries/sessions.sql's CreateSession, which nothing else
// calls), and records on every row the runtime arg.AgentRuntime names,
// resolved through the store's offer (technical plan §45.3): the
// deployment's default when it names none, the named runtime when the
// deployment offers it -- never the default over an explicit name. A name
// this release does not know is refused with agentruntime.ErrUnknownRuntime
// and one the deployment does not offer with ErrRuntimeNotOffered, before
// anything is inserted. A session's runtime is resolved once, here, and
// nothing changes it afterwards (TestNoQueryChangesASessionsRuntime), so no
// creation path -- the API, an automation, a review, a sentinel fix, a
// child -- can create one without it.
func (s *SessionStore) Create(ctx context.Context, arg sqlcgen.CreateSessionParams) (sqlcgen.Session, error) {
	runtime, err := s.runtimeOffer.Resolve(agentruntime.Name(arg.AgentRuntime))
	if err != nil {
		return sqlcgen.Session{}, fmt.Errorf("postgres: create session: %w", err)
	}
	arg.AgentRuntime = string(runtime)
	return s.q.CreateSession(ctx, arg)
}

// Get fetches a session by id.
func (s *SessionStore) Get(ctx context.Context, id pgtype.UUID) (sqlcgen.Session, error) {
	return s.q.GetSession(ctx, id)
}

// GetWithCreator fetches a session and its creator's display name in one
// statement (technical plan §13.3, §6.3) -- pgx.ErrNoRows when id names no
// session, as Get. CreatorDisplayName is nil exactly when created_by is
// NULL: no person started the session, or its creator was deleted (ON
// DELETE SET NULL).
func (s *SessionStore) GetWithCreator(ctx context.Context, id pgtype.UUID) (sqlcgen.GetSessionWithCreatorRow, error) {
	return s.q.GetSessionWithCreator(ctx, id)
}

// GetByCreateIdempotencyKey fetches the session createdBy created with key
// (technical plan §43.8, migrations/000150) -- pgx.ErrNoRows when that user
// has created none with it.
func (s *SessionStore) GetByCreateIdempotencyKey(ctx context.Context, createdBy, key pgtype.UUID) (sqlcgen.Session, error) {
	return s.q.GetSessionByCreateIdempotencyKey(ctx, sqlcgen.GetSessionByCreateIdempotencyKeyParams{CreatedBy: createdBy, CreateIdempotencyKey: key})
}

// BumpActorEpoch increments a session's actor_epoch and returns the new
// value. Called once, at acquisition time, when an actor takes ownership
// of the session (§2: "bumped on each acquisition").
func (s *SessionStore) BumpActorEpoch(ctx context.Context, id pgtype.UUID) (int64, error) {
	return s.q.BumpActorEpoch(ctx, id)
}

// GetActorEpochForUpdate locks and reads a session's current actor_epoch.
// Meaningful only when called on a store built via WithTx: it must run
// inside the same transaction as the write it is fencing (§2).
func (s *SessionStore) GetActorEpochForUpdate(ctx context.Context, id pgtype.UUID) (int64, error) {
	return s.q.GetSessionActorEpochForUpdate(ctx, id)
}

// UpdateStatus persists a session's derived status + failure_reason.
func (s *SessionStore) UpdateStatus(ctx context.Context, arg sqlcgen.UpdateSessionStatusParams) (sqlcgen.Session, error) {
	return s.q.UpdateSessionStatus(ctx, arg)
}

// UpdateConversationID persists the session-level OpenCode conversation id
// (§3.3; see migrations/000018_session_repos.up.sql's own doc comment for
// why this is session-scoped).
func (s *SessionStore) UpdateConversationID(ctx context.Context, arg sqlcgen.UpdateSessionConversationIDParams) (sqlcgen.Session, error) {
	return s.q.UpdateSessionConversationID(ctx, arg)
}

// ClearConversationID forgets the session's agent-runtime conversation id
// when a sandbox is spawned fresh (technical plan §35.5), leaving
// updated_at as it is, and reports whether it had one. See
// ClearSessionConversationID's own generated doc comment.
func (s *SessionStore) ClearConversationID(ctx context.Context, id pgtype.UUID) (bool, error) {
	n, err := s.q.ClearSessionConversationID(ctx, id)
	return n > 0, err
}

// ReseatConversationID names conversationID -- nil for none -- as the
// session's agent-runtime conversation when a claim restores a snapshot
// recorded under it (technical plan §35.5), leaving updated_at as it is,
// and reports whether it changed. See ReseatSessionConversationID's own
// generated doc comment.
func (s *SessionStore) ReseatConversationID(ctx context.Context, id pgtype.UUID, conversationID *string) (bool, error) {
	n, err := s.q.ReseatSessionConversationID(ctx, sqlcgen.ReseatSessionConversationIDParams{ConversationID: conversationID, ID: id})
	return n > 0, err
}

// UpdateIntentDecisionIfNull persists decisionJSON (a marshaled
// intent.IntentDecisionRecord) via the §18.4 write-once guarded update --
// "UPDATE sessions SET intent_decision = ... WHERE intent_decision IS
// NULL", never read-then-write. won reports whether THIS call actually
// set the column (true) or a concurrent/earlier caller already had (false,
// "first decision wins") -- both are success outcomes; only a genuine
// database error is returned as err.
func (s *SessionStore) UpdateIntentDecisionIfNull(ctx context.Context, id pgtype.UUID, decisionJSON []byte) (won bool, err error) {
	rows, err := s.q.UpdateSessionIntentDecisionIfNull(ctx, sqlcgen.UpdateSessionIntentDecisionIfNullParams{
		ID:             id,
		IntentDecision: decisionJSON,
	})
	if err != nil {
		return false, err
	}
	return rows == 1, nil
}

// ActivityFacts reads every fact a session's live activity is derived from
// -- its turn histogram, in-flight turn, last terminal turn, newest turn,
// open human gates, sandbox status, and the work armed to create a turn --
// in ONE statement, so one MVCC snapshot (technical plan §43.20;
// GetSessionActivityFacts' own doc comment says why two statements would
// not do). reviewAutoRetriggerBudget is the §24 automatic re-review budget
// the debounce's fire compares with (sessionactor.ReviewAutoRetriggerBudget,
// passed in because this package cannot import that one): the statement
// reads the debounce as able to insert a turn only below it. Backs GET
// /api/sessions/{sessionID}/status and the result route. pgx.ErrNoRows
// when the session does not exist. It is ActivityFactsFor naming one
// session: the same statement, byte for byte, the list sends for its page.
func (s *SessionStore) ActivityFacts(ctx context.Context, id pgtype.UUID, reviewAutoRetriggerBudget int32) (sqlcgen.GetSessionActivityFactsRow, error) {
	rows, err := s.ActivityFactsFor(ctx, []pgtype.UUID{id}, reviewAutoRetriggerBudget)
	if err != nil {
		return sqlcgen.GetSessionActivityFactsRow{}, err
	}
	for _, row := range rows {
		if row.SessionID == id {
			return row, nil
		}
	}
	return sqlcgen.GetSessionActivityFactsRow{}, pgx.ErrNoRows
}

// ActivityFactsFor reads the activity facts of every session in ids in
// ONE statement (GetSessionActivityFacts), one row per session that
// exists, in no set order, an id no session has reading no row. Backs GET
// /api/sessions, which names its page's ids inside the transaction that
// read the page (ListSessions' handler), and ActivityFacts.
func (s *SessionStore) ActivityFactsFor(ctx context.Context, ids []pgtype.UUID, reviewAutoRetriggerBudget int32) ([]sqlcgen.GetSessionActivityFactsRow, error) {
	return s.q.GetSessionActivityFacts(ctx, sqlcgen.GetSessionActivityFactsParams{
		SessionIds:                ids,
		ReviewAutoRetriggerBudget: reviewAutoRetriggerBudget,
	})
}

// ListFailed returns up to limit currently-'failed', unarchived sessions,
// most-recently-failed first -- §16's own needs_attention row source
// (see ListFailedSessions' own generated doc comment for the full design:
// system-wide, no per-user filter, ADMIN-ONLY at the RBAC/httpapi layer).
func (s *SessionStore) ListFailed(ctx context.Context, limit int32) ([]sqlcgen.Session, error) {
	return s.q.ListFailedSessions(ctx, limit)
}

// List returns up to limit unarchived sessions (most-recently-updated
// first), each paired with its current sandbox status (nil when the
// session has no sandbox row yet) -- backs GET /api/sessions (§12.2 item
// 1). See ListSessions' own generated doc comment for the full
// mine_only/join design.
func (s *SessionStore) List(ctx context.Context, arg sqlcgen.ListSessionsParams) ([]sqlcgen.ListSessionsRow, error) {
	return s.q.ListSessions(ctx, arg)
}

// ListOutcomeCountsInWindow returns sinceTime's own (day, status,
// failure_reason) -> count breakdown -- the ONE Postgres read behind
// every session-derived rollup §12.2 item 6's platform-wide analytics view
// needs (internal/domain/platformanalytics). See
// ListSessionOutcomeCountsInWindow's own generated doc comment
// (sqlcgen/sessions.sql.go, sourced from queries/sessions.sql) for the
// full "why aggregate in SQL, not a bounded row fetch" reasoning.
func (s *SessionStore) ListOutcomeCountsInWindow(ctx context.Context, sinceTime pgtype.Timestamptz) ([]sqlcgen.ListSessionOutcomeCountsInWindowRow, error) {
	return s.q.ListSessionOutcomeCountsInWindow(ctx, sinceTime)
}

// RequestStop records a person's stop request on the session (technical
// plan §3.3, migrations/000151) and returns the instant the request now in
// force was first made -- a repeated request keeps the first. Meaningful
// only on a store built via WithTx, under GetActorEpochForUpdate's lock.
func (s *SessionStore) RequestStop(ctx context.Context, id pgtype.UUID) (pgtype.Timestamptz, error) {
	return s.q.RequestSessionStop(ctx, id)
}

// ClearStopRequest clears the session's stop request (technical plan §3.3):
// called, in its own transaction, by each person's act that sets the
// session going again -- httpapi's createTurnLocked, DecidePlanOnTx
// (approve) and DecideWorkflowStep (approve, revise). Reports whether a
// request was set.
func (s *SessionStore) ClearStopRequest(ctx context.Context, id pgtype.UUID) (bool, error) {
	n, err := s.q.ClearSessionStopRequest(ctx, id)
	return n > 0, err
}

// MarkSessionProgress records that the session made observable progress
// of kind now (technical plan §40.3's amendment, migrations/000199): its
// no-progress window opens again at the transaction's now(), never moved
// back (MarkSessionProgress's own comment). Meaningful on a store built via
// WithTx, in a transaction that holds the session's row lock. Exactly two
// callers, each with its own kind: the session guard's admission of a
// person's act (sessionguard.ProgressPersonResumed) and the session actor's
// record of a confirmed new pull request (sessionguard.ProgressPRCreated);
// TestProgressMarkWritersAreTheAllowedThree allows no other.
func (s *SessionStore) MarkSessionProgress(ctx context.Context, id pgtype.UUID, kind sessionguard.ProgressKind) error {
	_, err := s.q.MarkSessionProgress(ctx, sqlcgen.MarkSessionProgressParams{Kind: string(kind), SessionID: id})
	return err
}

// StopRequestedAtForShare reads the session's stop request under FOR SHARE
// -- the lock that makes a child session's insert wait for, or be seen by,
// a concurrent stop of this parent (see GetSessionStopRequestedAtForShare's
// own comment). Meaningful only on a store built via WithTx.
func (s *SessionStore) StopRequestedAtForShare(ctx context.Context, id pgtype.UUID) (pgtype.Timestamptz, error) {
	return s.q.GetSessionStopRequestedAtForShare(ctx, id)
}

// ListChildIDs returns the direct children of the session, oldest first.
func (s *SessionStore) ListChildIDs(ctx context.Context, parentID pgtype.UUID) ([]pgtype.UUID, error) {
	return s.q.ListChildSessionIDs(ctx, parentID)
}

// SetReviewSessionHeadBranch gives a pull request's review session whose
// spec names its base repository with no branch -- opened by a mention
// that could not read the pull request's head -- the head branch a later
// mention read in the base (technical plan §27.1, §30.4; see the query's
// own comment). It writes only when the (repoFullName, prNumber) claim is
// the session's only one and records the head in the base, and the
// primary repo is still url with no branch; set is false, with a nil
// error, when there is nothing to repair. Run on the pool, never under the
// claim's row lock.
func (s *SessionStore) SetReviewSessionHeadBranch(ctx context.Context, id pgtype.UUID, repoFullName string, prNumber int32, url, branch string) (set bool, err error) {
	n, err := s.q.SetReviewSessionHeadBranch(ctx, sqlcgen.SetReviewSessionHeadBranchParams{
		Branch:       branch,
		SessionID:    id,
		RepoFullName: repoFullName,
		PrNumber:     prNumber,
		Url:          url,
	})
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// MoveReviewSessionToBaseRepository moves a pull request's review session
// whose spec still names its pull request's head repository onto the base
// repository its claim names (technical plan §30.4; see the query's own
// comment) and returns the moved repos. moved is false, with a nil error,
// when there is nothing to move. Meaningful only on a store built via
// WithTx, under GetActorEpochForUpdate's lock, in the transaction that
// spawns or restores the session's next gen.
func (s *SessionStore) MoveReviewSessionToBaseRepository(ctx context.Context, id pgtype.UUID) (repos []byte, moved bool, err error) {
	repos, err = s.q.MoveReviewSessionToBaseRepository(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return repos, true, nil
}

// SetAddedModelProbe marks session id as the one probe runs in
// (sessions.added_model_probe_id, technical plan §45.3), in the
// transaction that creates it; false when no such session exists.
func (s *SessionStore) SetAddedModelProbe(ctx context.Context, id, probe pgtype.UUID) (bool, error) {
	n, err := s.q.SetSessionAddedModelProbe(ctx, sqlcgen.SetSessionAddedModelProbeParams{AddedModelProbeID: probe, ID: id})
	return n == 1, err
}
