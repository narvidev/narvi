package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// SandboxStore is a thin, pass-through wrapper around the sqlc-generated
// sandbox queries (§4.3 SandboxStore). No caching, no retries, no business
// rules — that lives in domain/sandbox (§3.2) and app/sessionactor
// (§2).
type SandboxStore struct {
	q *sqlcgen.Queries
}

// NewSandboxStore builds a SandboxStore backed by pool.
func NewSandboxStore(pool *pgxpool.Pool) *SandboxStore {
	return &SandboxStore{q: sqlcgen.New(pool)}
}

// WithTx returns a SandboxStore whose queries run on tx instead of the
// pool this store was built with — used by app/sessionactor's
// transactional-write helper (§2).
func (s *SandboxStore) WithTx(tx pgx.Tx) *SandboxStore {
	return &SandboxStore{q: s.q.WithTx(tx)}
}

// Create inserts a new sandbox row for sessionID and returns it. The
// database enforces one sandbox row per session via UNIQUE(session_id)
// (§3.2).
func (s *SandboxStore) Create(ctx context.Context, sessionID pgtype.UUID) (sqlcgen.Sandbox, error) {
	return s.q.CreateSandbox(ctx, sessionID)
}

// Get fetches the sandbox row for sessionID.
func (s *SandboxStore) Get(ctx context.Context, sessionID pgtype.UUID) (sqlcgen.Sandbox, error) {
	return s.q.GetSandbox(ctx, sessionID)
}

// UpdateStatus sets a sandbox's status, plus last_seen_at when the caller
// supplies a real timestamp (see UpdateSandboxStatusParams' generated doc
// for the COALESCE semantics).
func (s *SandboxStore) UpdateStatus(ctx context.Context, arg sqlcgen.UpdateSandboxStatusParams) (sqlcgen.Sandbox, error) {
	return s.q.UpdateSandboxStatus(ctx, arg)
}

// UpdateStatusToSuspect moves a sandbox into Suspect and persists the live
// status being left as pre_suspect_status, in the same statement --
// §3.2 ("two-phase terminalization"), see UpdateSandboxStatusToSuspect's own
// generated doc comment.
func (s *SandboxStore) UpdateStatusToSuspect(ctx context.Context, arg sqlcgen.UpdateSandboxStatusToSuspectParams) (sqlcgen.Sandbox, error) {
	return s.q.UpdateSandboxStatusToSuspect(ctx, arg)
}

// RecoverFromSuspect returns a Suspect sandbox to a previously-live state,
// clearing pre_suspect_status back to NULL and bumping last_seen_at in the
// same statement -- §3.2 ("two-phase terminalization"), see
// RecoverSandboxFromSuspect's own generated doc comment.
func (s *SandboxStore) RecoverFromSuspect(ctx context.Context, arg sqlcgen.RecoverSandboxFromSuspectParams) (sqlcgen.Sandbox, error) {
	return s.q.RecoverSandboxFromSuspect(ctx, arg)
}

// MarkBootEvidence records that gen's boot has actually run, when gen is
// still the sandbox's live gen, and does nothing otherwise -- §3.2, see
// MarkSandboxBootEvidence's own generated doc comment.
func (s *SandboxStore) MarkBootEvidence(ctx context.Context, sessionID pgtype.UUID, gen int32) error {
	return s.q.MarkSandboxBootEvidence(ctx, sqlcgen.MarkSandboxBootEvidenceParams{SessionID: sessionID, Gen: gen})
}

// MarkFreshLineage marks gen, when it is still the sandbox's live gen, as a
// fresh lineage whose recap is still owed (technical plan §35.5), as the
// claim that creates it does, with no cause -- see MarkSandboxFreshLineage's
// own generated doc comment.
func (s *SandboxStore) MarkFreshLineage(ctx context.Context, sessionID pgtype.UUID, gen int32) error {
	return s.q.MarkSandboxFreshLineage(ctx, sqlcgen.MarkSandboxFreshLineageParams{SessionID: sessionID, Gen: gen})
}

// MarkFreshLineageRetired marks gen, when it is still the sandbox's live
// gen, as a retirement that announced the loss of its context does,
// recording the retirement's cause with the mark
// (sandboxes.fresh_lineage_cause), so the claim that replaces it is marked
// under that cause (technical plan §35.5).
func (s *SandboxStore) MarkFreshLineageRetired(ctx context.Context, sessionID pgtype.UUID, gen int32, cause string) error {
	return s.q.MarkSandboxFreshLineage(ctx, sqlcgen.MarkSandboxFreshLineageParams{SessionID: sessionID, Gen: gen, Cause: &cause})
}

// ClearFreshLineageOnReach clears gen's fresh-lineage mark once the prompt
// that carries its recap has reached it (technical plan §35.5), and reports
// the rows it wrote: 1 when it cleared the mark. promptMessageID is a
// prompt_received's promptMessageId, nil for an event of the turn the
// prompt opened. See ClearSandboxFreshLineageOnReach's own generated doc
// comment.
func (s *SandboxStore) ClearFreshLineageOnReach(ctx context.Context, sessionID pgtype.UUID, gen int32, promptMessageID *string) (int64, error) {
	return s.q.ClearSandboxFreshLineageOnReach(ctx, sqlcgen.ClearSandboxFreshLineageOnReachParams{
		SessionID: sessionID, Gen: gen, PromptMessageID: promptMessageID,
	})
}

// RecordReady counts a ready of gen and records whether it advertised the
// prompt-receipt capability (technical plan §3.3, prompt receipts), whether
// it advertised the review-checkout capability (§21.1, §30.4), whether it
// advertised it honours SESSION_CONFIG's skipRepoHooks (§6.4, §27.1),
// whether it advertised it pushes through the control plane (§30.4; kept
// for the gen once recorded), and the read limit it stated, maxFrameBytes, nil when it stated none, when gen
// is still the sandbox's live gen, and does nothing otherwise -- see
// RecordSandboxReady's own generated doc comment.
func (s *SandboxStore) RecordReady(ctx context.Context, sessionID pgtype.UUID, gen int32, promptReceipt, reviewCheckout, skipRepoHooks, controlPlanePush bool, maxFrameBytes *int32) error {
	return s.q.RecordSandboxReady(ctx, sqlcgen.RecordSandboxReadyParams{
		PromptReceipt: promptReceipt, ReviewCheckout: reviewCheckout, SkipRepoHooks: skipRepoHooks, ControlPlanePush: controlPlanePush, MaxFrameBytes: maxFrameBytes, SessionID: sessionID, Gen: gen,
	})
}

// RecordReadyRuntimeName records the runtime gen's agent stated in its
// ready, runtimeName nil when it stated none (technical plan §45.3), when
// gen is still the sandbox's live gen and its first ready has not
// recorded one already, and reports whether it did -- see
// RecordReadyRuntimeName's own generated doc comment.
func (s *SandboxStore) RecordReadyRuntimeName(ctx context.Context, sessionID pgtype.UUID, gen int32, runtimeName *string) (bool, error) {
	n, err := s.q.RecordReadyRuntimeName(ctx, sqlcgen.RecordReadyRuntimeNameParams{RuntimeName: runtimeName, SessionID: sessionID, Gen: gen})
	return n == 1, err
}

// RecordRepoHooksTold records whether the SESSION_CONFIG assembled for gen
// told it to boot without the repository's hooks (technical plan §6.4,
// §27.1), when gen is still the sandbox's live gen -- see
// RecordSandboxRepoHooksTold's own generated doc comment.
func (s *SandboxStore) RecordRepoHooksTold(ctx context.Context, sessionID pgtype.UUID, gen int32, skipRepoHooks bool) error {
	return s.q.RecordSandboxRepoHooksTold(ctx, sqlcgen.RecordSandboxRepoHooksToldParams{
		SkipRepoHooks: skipRepoHooks, SessionID: sessionID, Gen: gen,
	})
}

// CarryRepoHooksTold gives gen, a resume of fromGen, what fromGen was told
// of the repository's hooks (technical plan §6.4, §27.1) -- see
// CarrySandboxRepoHooksTold's own generated doc comment.
func (s *SandboxStore) CarryRepoHooksTold(ctx context.Context, sessionID pgtype.UUID, fromGen, gen int32) error {
	return s.q.CarrySandboxRepoHooksTold(ctx, sqlcgen.CarrySandboxRepoHooksToldParams{
		FromGen: fromGen, SessionID: sessionID, Gen: gen,
	})
}

// RecordCounterReviewPin records what the SESSION_CONFIG assembled for gen
// told it of its counter-reviewer (technical plan §45.2, §26.4): the
// outcome pin ("" for nothing recorded) and the model pinned ("" for
// none), when gen is still the sandbox's live gen -- see
// RecordSandboxCounterReviewPin's own generated doc comment.
func (s *SandboxStore) RecordCounterReviewPin(ctx context.Context, sessionID pgtype.UUID, gen int32, pin, model string) error {
	return s.q.RecordSandboxCounterReviewPin(ctx, sqlcgen.RecordSandboxCounterReviewPinParams{
		Pin: nullIfEmpty(pin), Model: nullIfEmpty(model), SessionID: sessionID, Gen: gen,
	})
}

// CarryCounterReviewPin gives gen, a resume of fromGen, what fromGen was
// told of its counter-reviewer (technical plan §45.2, §26.4) -- see
// CarrySandboxCounterReviewPin's own generated doc comment.
func (s *SandboxStore) CarryCounterReviewPin(ctx context.Context, sessionID pgtype.UUID, fromGen, gen int32) error {
	return s.q.CarrySandboxCounterReviewPin(ctx, sqlcgen.CarrySandboxCounterReviewPinParams{
		FromGen: fromGen, SessionID: sessionID, Gen: gen,
	})
}

// ClearSnapshot forgets the session's sandbox snapshot snapshotID, with
// the provenance recorded for it, so the next gen boots fresh rather than
// restoring it, and reports the rows it wrote: 0 when the sandbox holds no
// snapshot, or another one. The session actor's retirement of a gen it
// will not send a review turn's checkout to (technical plan §21.1, §30.4),
// and its refusal of a snapshot whose provenance it does not restore
// (§35.5b); see ClearSandboxSnapshot's own generated doc comment.
func (s *SandboxStore) ClearSnapshot(ctx context.Context, sessionID pgtype.UUID, snapshotID string) (int64, error) {
	return s.q.ClearSandboxSnapshot(ctx, sqlcgen.ClearSandboxSnapshotParams{SessionID: sessionID, SnapshotID: snapshotID})
}

// TightenLifetimeDeadline records what a sandbox-agent of gen reported its
// provider will still give the sandbox, remainingSeconds from now
// (technical plan §35.2), when gen is still the sandbox's live gen: the
// deadline becomes the earlier of itself and now plus remainingSeconds,
// never later. It reports whether the row changed -- false when the
// report would not bring the deadline earlier, or gen is not the live
// gen. See TightenSandboxLifetimeDeadline's own generated doc comment.
func (s *SandboxStore) TightenLifetimeDeadline(ctx context.Context, sessionID pgtype.UUID, gen, remainingSeconds int32) (bool, error) {
	rows, err := s.q.TightenSandboxLifetimeDeadline(ctx, sqlcgen.TightenSandboxLifetimeDeadlineParams{
		RemainingSeconds: remainingSeconds, SessionID: sessionID, Gen: gen,
	})
	if err != nil {
		return false, err
	}
	return rows > 0, nil
}

// MarkBootingSince records, on the database's clock, when gen entered
// Booting -- once per gen, and only while gen is the sandbox's live gen.
// §3.2's boot-evidence fallback; see MarkSandboxBootingSince's own
// generated doc comment.
func (s *SandboxStore) MarkBootingSince(ctx context.Context, sessionID pgtype.UUID, gen int32) error {
	return s.q.MarkSandboxBootingSince(ctx, sqlcgen.MarkSandboxBootingSinceParams{SessionID: sessionID, Gen: gen})
}

// BootingElapsed reports how long gen has been Booting, measured on the
// database's clock from the start MarkBootingSince recorded. ok is false
// when gen has none recorded.
func (s *SandboxStore) BootingElapsed(ctx context.Context, sessionID pgtype.UUID, gen int32) (elapsed time.Duration, ok bool, err error) {
	nanos, err := s.q.GetSandboxBootingElapsed(ctx, sqlcgen.GetSandboxBootingElapsedParams{SessionID: sessionID, Gen: gen})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return time.Duration(nanos), true, nil
}

// UpsertForSpawn creates the sandbox row (if none exists) or bumps its gen
// and resets it to spawning (if one already does) -- see
// UpsertSandboxForSpawnParams' generated doc comment (§9.3, design
// decision 3a). The gen it replaces is archived in sandbox_history by the
// same statement, under arg.ReplacedBy (§51.5).
func (s *SandboxStore) UpsertForSpawn(ctx context.Context, arg sqlcgen.UpsertSandboxForSpawnParams) (sqlcgen.Sandbox, error) {
	return s.q.UpsertSandboxForSpawn(ctx, arg)
}

// MarkReplacedByFreshLineage records that the spawn which replaced gen
// started a fresh lineage (§51.5, §35.5). A gen recorded as replaced by
// anything but a plain spawn is left as it is.
func (s *SandboxStore) MarkReplacedByFreshLineage(ctx context.Context, sessionID pgtype.UUID, gen int32) error {
	_, err := s.q.MarkSandboxReplacedByFreshLineage(ctx, sqlcgen.MarkSandboxReplacedByFreshLineageParams{SessionID: sessionID, Gen: gen})
	return err
}

// UpdateProviderID records the provider's own opaque handle once
// CreateSandbox succeeds.
func (s *SandboxStore) UpdateProviderID(ctx context.Context, arg sqlcgen.UpdateSandboxProviderIDParams) (sqlcgen.Sandbox, error) {
	return s.q.UpdateSandboxProviderID(ctx, arg)
}

// UpdateCircuitBreaker persists internal/domain/sandbox.CircuitBreakerState.
func (s *SandboxStore) UpdateCircuitBreaker(ctx context.Context, arg sqlcgen.UpdateSandboxCircuitBreakerParams) (sqlcgen.Sandbox, error) {
	return s.q.UpdateSandboxCircuitBreaker(ctx, arg)
}

// UpdateSnapshotID records a real, sandbox-confirmed snapshot id once a
// "snapshot_ready" wire event arrives (§3.2, "snapshots & restore",
// design decision 3). Also clears pending_snapshot_message_id back to
// NULL in the same statement, and records the snapshot's provenance, what
// the minting sandbox-agent reported about itself (technical plan
// §35.5b), keyed by the snapshot id -- see UpdateSandboxSnapshotID's own
// generated doc comment.
func (s *SandboxStore) UpdateSnapshotID(ctx context.Context, arg sqlcgen.UpdateSandboxSnapshotIDParams) (sqlcgen.Sandbox, error) {
	return s.q.UpdateSandboxSnapshotID(ctx, arg)
}

// ListLiveProviderIDs returns the provider_id of every sandboxes row
// currently in a LIVE status, across ALL sessions -- §5.3 ("reconciler
// + GC", §5.3), app/reconciler's own "expected still alive" set. Unlike
// every other SandboxStore method (each scoped to one session_id), this is
// the one deliberately cross-session query the reconciler needs -- see
// ListLiveSandboxProviderIDs's own generated doc comment for exactly which
// statuses are included/excluded and why.
//
// sqlc types provider_id as *string (it's a nullable column in general),
// but this query's own WHERE clause already guarantees every row it
// returns has one -- sqlc's postgresql engine does not narrow a column's
// generated Go type from a query's own IS NOT NULL predicate, so this
// method dereferences here rather than exposing that always-non-nil
// pointer to callers.
func (s *SandboxStore) ListLiveProviderIDs(ctx context.Context) ([]string, error) {
	rows, err := s.q.ListLiveSandboxProviderIDs(ctx)
	if err != nil {
		return nil, err
	}

	ids := make([]string, 0, len(rows))
	for _, id := range rows {
		if id == nil {
			// Unreachable given the query's own "AND provider_id IS NOT
			// NULL" -- guarded rather than silently skipped so a future
			// change to the query that drops that guard fails loudly
			// here instead of quietly starving the reconciler's own
			// expected-alive set of a real row.
			return nil, fmt.Errorf("postgres: ListLiveSandboxProviderIDs returned a nil provider_id despite its own IS NOT NULL filter")
		}
		ids = append(ids, *id)
	}
	return ids, nil
}

// UpdatePendingSnapshotMessageID sets (or clears, via nil) the MessageId
// of whichever Snapshot command this sandbox is currently waiting on a
// snapshot_ready for -- §3.2 fix (message-id correlation), closing a
// real ambiguous-write race an independent review confirmed against a
// real Postgres instance.
func (s *SandboxStore) UpdatePendingSnapshotMessageID(ctx context.Context, arg sqlcgen.UpdateSandboxPendingSnapshotMessageIDParams) (sqlcgen.Sandbox, error) {
	return s.q.UpdateSandboxPendingSnapshotMessageID(ctx, arg)
}

// SetPendingPush stamps this sandbox's own persisted push/PR egress-mode
// decision (§30.8's "resolved at push send, persisted with the signal") --
// called by completeProcessingTurn (app/sessionactor/pushpr.go) in the
// same transact that completes the turn and builds its pushSignal. Also
// resets pending_push_cancelled to false (a fresh cycle), per
// SetSandboxPendingPush's own generated doc comment.
func (s *SandboxStore) SetPendingPush(ctx context.Context, arg sqlcgen.SetSandboxPendingPushParams) (sqlcgen.Sandbox, error) {
	return s.q.SetSandboxPendingPush(ctx, arg)
}

// ClearPendingPush consumes this sandbox's own persisted push/PR
// decision, once createPRBestEffort has read and acted on it -- see
// ClearSandboxPendingPush's own generated doc comment.
func (s *SandboxStore) ClearPendingPush(ctx context.Context, sessionID pgtype.UUID) (sqlcgen.Sandbox, error) {
	return s.q.ClearSandboxPendingPush(ctx, sessionID)
}

// CancelPendingPush marks a sandbox's own currently-outstanding push
// decision cancelled -- §30.4's own "demotion ... must cancel in-flight
// push signals", called by the repo-demotion sweep (internal/app/seed).
// Returns pgx.ErrNoRows (unwrapped) when this sandbox has no push
// currently outstanding -- see CancelSandboxPendingPush's own generated
// doc comment; callers treat that as "nothing to cancel", not an error.
func (s *SandboxStore) CancelPendingPush(ctx context.Context, sessionID pgtype.UUID) (sqlcgen.Sandbox, error) {
	return s.q.CancelSandboxPendingPush(ctx, sessionID)
}

// StartPRDelivery stamps the instant a completed turn's push and pull
// request began (technical plan §43.20) -- see StartSandboxPRDelivery's
// own generated doc comment. The session's status reads it as delivering,
// never settled, within platform.Timeouts.MCPStatusDeliveryWindow.
func (s *SandboxStore) StartPRDelivery(ctx context.Context, sessionID pgtype.UUID) error {
	return s.q.StartSandboxPRDelivery(ctx, sessionID)
}

// EndPRDelivery clears the stamp StartPRDelivery set, once that delivery
// is over -- see EndSandboxPRDelivery's own generated doc comment.
func (s *SandboxStore) EndPRDelivery(ctx context.Context, sessionID pgtype.UUID) error {
	return s.q.EndSandboxPRDelivery(ctx, sessionID)
}

// PRDelivery returns the sandbox's status, gen, push/PR delivery stamp and
// the gen a person's stop has still to retire, with the database's now() --
// see GetSandboxPRDelivery's own generated doc comment. Returns pgx.ErrNoRows (unwrapped) when the session has no
// sandbox.
func (s *SandboxStore) PRDelivery(ctx context.Context, sessionID pgtype.UUID) (sqlcgen.GetSandboxPRDeliveryRow, error) {
	return s.q.GetSandboxPRDelivery(ctx, sessionID)
}

// CredentialWindowFacts returns, for gen, what a build sandbox's
// credential windows are decided on (technical plan §30.4), with the
// database's now() -- see GetSandboxCredentialWindowFacts' own generated
// doc comment. Returns pgx.ErrNoRows (unwrapped) when the session has no
// sandbox, or its sandbox is no longer at gen.
func (s *SandboxStore) CredentialWindowFacts(ctx context.Context, sessionID pgtype.UUID, gen int32) (sqlcgen.GetSandboxCredentialWindowFactsRow, error) {
	return s.q.GetSandboxCredentialWindowFacts(ctx, sqlcgen.GetSandboxCredentialWindowFactsParams{SessionID: sessionID, Gen: gen})
}

// SetStopRetireGen records that a person's stop has still to retire gen
// (technical plan §3.3), while the row is at gen -- see
// SetSandboxStopRetireGen's own generated doc comment.
func (s *SandboxStore) SetStopRetireGen(ctx context.Context, sessionID pgtype.UUID, gen int32) error {
	return s.q.SetSandboxStopRetireGen(ctx, sqlcgen.SetSandboxStopRetireGenParams{SessionID: sessionID, Gen: gen})
}

// ClearStopRetireGen clears what SetStopRetireGen recorded -- see
// ClearSandboxStopRetireGen's own generated doc comment.
func (s *SandboxStore) ClearStopRetireGen(ctx context.Context, sessionID pgtype.UUID) error {
	return s.q.ClearSandboxStopRetireGen(ctx, sessionID)
}

// Runway returns every fact the runway gate decides on (technical plan
// §35.3), measured on the database's clock -- see GetSandboxRunway's own
// generated doc comment. Returns pgx.ErrNoRows (unwrapped) when the
// session has no sandbox.
func (s *SandboxStore) Runway(ctx context.Context, sessionID pgtype.UUID) (sqlcgen.GetSandboxRunwayRow, error) {
	return s.q.GetSandboxRunway(ctx, sessionID)
}

// StartRotation records a rotation of gen, its start and its snapshot
// command's messageID as the pending snapshot (technical plan §35.3), and
// reports whether the row was still at gen -- see StartSandboxRotation's
// own generated doc comment.
func (s *SandboxStore) StartRotation(ctx context.Context, sessionID pgtype.UUID, gen int32, messageID string) (bool, error) {
	n, err := s.q.StartSandboxRotation(ctx, sqlcgen.StartSandboxRotationParams{SessionID: sessionID, Gen: gen, MessageID: messageID})
	return n > 0, err
}

// StampSnapshotStart gives a snapshot of gen in progress with no start of
// its own -- none recorded, or one stamped for another command -- the
// database's now() as its start, and reports whether it did -- see
// StampSandboxSnapshotStart's own generated doc comment.
func (s *SandboxStore) StampSnapshotStart(ctx context.Context, sessionID pgtype.UUID, gen int32) (bool, error) {
	n, err := s.q.StampSandboxSnapshotStart(ctx, sqlcgen.StampSandboxSnapshotStartParams{SessionID: sessionID, Gen: gen})
	return n > 0, err
}

// CountHeartbeat counts a heartbeat of gen since the latest ready, up to
// two (technical plan §35.3), when gen is still the sandbox's live gen --
// see CountSandboxHeartbeat's own generated doc comment.
func (s *SandboxStore) CountHeartbeat(ctx context.Context, sessionID pgtype.UUID, gen int32) error {
	return s.q.CountSandboxHeartbeat(ctx, sqlcgen.CountSandboxHeartbeatParams{SessionID: sessionID, Gen: gen})
}

// ListLiveWithSessionRepos returns every live sandbox alongside its
// owning session's own raw repos JSONB -- the repo-demotion sweep's
// (internal/app/seed) own input; see ListLiveSandboxesWithSessionRepos's
// own generated doc comment.
func (s *SandboxStore) ListLiveWithSessionRepos(ctx context.Context) ([]sqlcgen.ListLiveSandboxesWithSessionReposRow, error) {
	return s.q.ListLiveSandboxesWithSessionRepos(ctx)
}

// MarkDemotionTerminationRequested flags a sandbox for the process-wide
// reconciler (internal/app/reconciler) to really terminate -- §30.4's own
// "demotion ... must terminate (or respawn) every sandbox of the repo",
// called by the repo-demotion sweep (internal/app/seed) for every live
// sandbox it finds belonging to a just-demoted repo.
func (s *SandboxStore) MarkDemotionTerminationRequested(ctx context.Context, sessionID pgtype.UUID) (sqlcgen.Sandbox, error) {
	return s.q.MarkSandboxDemotionTerminationRequested(ctx, sessionID)
}

// ListPendingDemotionTermination returns every sandbox a repo-demotion
// sweep has flagged for termination -- app/reconciler.Reconciler's own
// new demotion-sweep tick reads this every ReconcilerInterval.
func (s *SandboxStore) ListPendingDemotionTermination(ctx context.Context) ([]sqlcgen.Sandbox, error) {
	return s.q.ListSandboxesPendingDemotionTermination(ctx)
}

// ClearDemotionTerminationRequested consumes a sandbox's own
// demotion-termination request once app/reconciler.Reconciler has
// successfully issued a real StopSandbox call for it.
func (s *SandboxStore) ClearDemotionTerminationRequested(ctx context.Context, sessionID pgtype.UUID) (sqlcgen.Sandbox, error) {
	return s.q.ClearSandboxDemotionTerminationRequested(ctx, sessionID)
}

// UpdateImageDecision records app/sessionactor's own resolveAndSetImage
// (imageresolve.go) per-spawn/-restore image-resolution outcome for this
// gen -- a real warm-image selection or one of internal/domain/
// imagedecision.Reason's closed set of fallback reasons. See
// UpdateSandboxImageDecision's own generated doc comment.
func (s *SandboxStore) UpdateImageDecision(ctx context.Context, arg sqlcgen.UpdateSandboxImageDecisionParams) (sqlcgen.Sandbox, error) {
	return s.q.UpdateSandboxImageDecision(ctx, arg)
}

// nullIfEmpty is s as a nullable column: NULL for "", never the empty
// string.
func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// RecordReadyModelsFile records whether gen's ready advertised
// capabilities.modelsFile and capabilities.modelsFileOpened (technical plan
// §45.3), when gen is still the sandbox's live gen -- see
// RecordSandboxReadyModelsFile's own generated doc comment.
func (s *SandboxStore) RecordReadyModelsFile(ctx context.Context, sessionID pgtype.UUID, gen int32, modelsFile, opened bool) error {
	return s.q.RecordSandboxReadyModelsFile(ctx, sqlcgen.RecordSandboxReadyModelsFileParams{ModelsFile: modelsFile, ModelsFileOpened: opened, SessionID: sessionID, Gen: gen})
}
