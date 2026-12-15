package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
)

// AutomationStore is a thin, pass-through wrapper around the sqlc-generated
// automations queries ("automations: engine", §3.5). No caching,
// no business rules -- EvaluateFailureStrike/Transition (internal/domain/
// automation) are pure and live there; the CAS-guarded claim-and-record
// loop lives in app/automation.
type AutomationStore struct {
	q *sqlcgen.Queries
	// runtimeOffer is the agent runtimes this deployment offers and its
	// default (technical plan §45.3): Create and UpdateAgentRuntime
	// resolve an automation's runtime through it, and the automation
	// routes read it to refuse a runtime up front (RuntimeOffer). Set once
	// by WithRuntimeOffer, as SessionStore's is.
	runtimeOffer agentruntime.Offer
}

// NewAutomationStore builds an AutomationStore backed by pool, whose
// Create records OpenCode, the built-in default runtime, for an automation
// naming none, until WithRuntimeOffer says otherwise. Every non-test file
// builds it WithRuntimeOffer, with the deployment's offer -- the control
// plane's store and the seed command's -- and creates automations only
// through Create, never the sqlc query or raw SQL
// (TestEveryAutomationInsertRecordsTheDeploymentsRuntime).
func NewAutomationStore(pool *pgxpool.Pool) *AutomationStore {
	return &AutomationStore{q: sqlcgen.New(pool), runtimeOffer: builtInRuntimeOffer()}
}

// WithRuntimeOffer returns an AutomationStore whose Create and
// UpdateAgentRuntime resolve every automation's runtime through offer
// (platform.Config.RuntimeOffer), the one the control plane's session store
// holds. An offer with no default is a programming error, refused here.
func (s *AutomationStore) WithRuntimeOffer(offer agentruntime.Offer) *AutomationStore {
	if _, err := offer.Resolve(""); err != nil {
		panic(fmt.Sprintf("postgres: AutomationStore.WithRuntimeOffer: an offer with no default runtime: %v", err))
	}
	return &AutomationStore{q: s.q, runtimeOffer: offer}
}

// RuntimeOffer is the offer this store resolves runtimes through: what
// the automation routes check a requested runtime against before anything
// is written (technical plan §45.3).
func (s *AutomationStore) RuntimeOffer() agentruntime.Offer {
	return s.runtimeOffer
}

// WithTx returns an AutomationStore whose queries run on tx instead of the
// pool this store was built with -- LockForUpdate/ApplyFailureStrike MUST
// be called on a WithTx-scoped store, inside the SAME transaction as
// automation_invocations' own MarkFailureCounted (see this package's own
// AutomationInvocationStore), mirroring every other store's identical
// WithTx convention. It keeps the store's offer.
func (s *AutomationStore) WithTx(tx pgx.Tx) *AutomationStore {
	return &AutomationStore{q: s.q.WithTx(tx), runtimeOffer: s.runtimeOffer}
}

// Create inserts a brand-new automations row (httpapi.CreateAutomation,
// and tests), recording the runtime arg.AgentRuntime names resolved
// through the store's offer (technical plan §45.3): the deployment's
// default when it names none, the named runtime when the deployment offers
// it -- never the default over an explicit name. A name this release does
// not know is refused with agentruntime.ErrUnknownRuntime, and one the
// deployment does not offer with ErrRuntimeNotOffered, before anything is
// inserted.
func (s *AutomationStore) Create(ctx context.Context, arg sqlcgen.CreateAutomationParams) (sqlcgen.Automation, error) {
	runtime, err := s.runtimeOffer.Resolve(agentruntime.Name(arg.AgentRuntime))
	if err != nil {
		return sqlcgen.Automation{}, fmt.Errorf("postgres: create automation: %w", err)
	}
	arg.AgentRuntime = string(runtime)
	return s.q.CreateAutomation(ctx, arg)
}

// UpdateAgentRuntime sets id's runtime to runtime, resolved through the
// store's offer, from the automation's next launch (technical plan §45.3,
// decision 14), and returns the whole row. runtime must name a runtime:
// "" is refused, as are a name this release does not know
// (agentruntime.ErrUnknownRuntime) and one the deployment does not offer
// (ErrRuntimeNotOffered), before anything is written. Callers hold
// LockForUpdate's row lock in the same transaction. pgx.ErrNoRows when the
// automation does not exist.
func (s *AutomationStore) UpdateAgentRuntime(ctx context.Context, id pgtype.UUID, runtime agentruntime.Name) (sqlcgen.Automation, error) {
	if runtime == "" {
		return sqlcgen.Automation{}, fmt.Errorf("postgres: update automation runtime: %w: no runtime named", agentruntime.ErrUnknownRuntime)
	}
	resolved, err := s.runtimeOffer.Resolve(runtime)
	if err != nil {
		return sqlcgen.Automation{}, fmt.Errorf("postgres: update automation runtime: %w", err)
	}
	return s.q.UpdateAutomationAgentRuntime(ctx, sqlcgen.UpdateAutomationAgentRuntimeParams{ID: id, AgentRuntime: string(resolved)})
}

// Get fetches the automations row for id, or pgx.ErrNoRows if none exists.
func (s *AutomationStore) Get(ctx context.Context, id pgtype.UUID) (sqlcgen.Automation, error) {
	return s.q.GetAutomation(ctx, id)
}

// LockForUpdate reads and row-locks the automations row for id -- callers
// MUST be inside an open transaction (WithTx) and MUST subsequently call
// ApplyFailureStrike, UpdateSessionSpendCap, UpdateAgentRuntime, UpdateModel, or nothing
// before committing/rolling back; see LockAutomationForUpdate's own
// generated doc comment for the races this lock closes.
func (s *AutomationStore) LockForUpdate(ctx context.Context, id pgtype.UUID) (sqlcgen.Automation, error) {
	return s.q.LockAutomationForUpdate(ctx, id)
}

// UpdateSessionSpendCap writes id's session spend cap (technical plan
// §40.1) and returns the whole row; nil clears it. Callers hold
// LockForUpdate's row lock in the same transaction, and have validated the
// cap (sessionguard.ValidateSessionSpendCap); a value that cannot convert
// is an error here, never a NULL that would lift the cap. pgx.ErrNoRows
// when the automation does not exist.
func (s *AutomationStore) UpdateSessionSpendCap(ctx context.Context, id pgtype.UUID, capUSD *float64) (sqlcgen.Automation, error) {
	limit, err := sessionSpendCapNumeric(capUSD)
	if err != nil {
		return sqlcgen.Automation{}, err
	}
	return s.q.UpdateAutomationSessionSpendCap(ctx, sqlcgen.UpdateAutomationSessionSpendCapParams{
		ID:                 id,
		SessionSpendCapUsd: limit,
	})
}

// UpdateModel sets id's model to modelID, from the automation's next
// launch (technical plan §45.3); nil clears it, so every run names the
// runtime's default model again. Callers hold LockForUpdate's row lock in
// the same transaction and have checked the model through the model
// resolver on the automation's runtime. pgx.ErrNoRows when the automation
// does not exist.
func (s *AutomationStore) UpdateModel(ctx context.Context, id pgtype.UUID, modelID *string) (sqlcgen.Automation, error) {
	return s.q.UpdateAutomationModel(ctx, sqlcgen.UpdateAutomationModelParams{ID: id, ModelID: modelID})
}

// OpenModelHold opens automationID's model hold (technical plan §45.3,
// migrations/000202): modelID, not active for reason at pin. It reports
// whether this call opened the spell; false when one was already open,
// which it leaves as it is (OpenAutomationModelHold's ON CONFLICT DO
// NOTHING).
func (s *AutomationStore) OpenModelHold(ctx context.Context, automationID pgtype.UUID, modelID, reason, pin string) (bool, error) {
	n, err := s.q.OpenAutomationModelHold(ctx, sqlcgen.OpenAutomationModelHoldParams{AutomationID: automationID, ModelID: modelID, Reason: reason, Pin: pin})
	return n == 1, err
}

// ListOpenModelHoldsForRelease returns every open model hold with its
// automation's runtime and model as they are now, oldest first: the
// release pass's input.
func (s *AutomationStore) ListOpenModelHoldsForRelease(ctx context.Context) ([]sqlcgen.ListOpenAutomationModelHoldsForReleaseRow, error) {
	return s.q.ListOpenAutomationModelHoldsForRelease(ctx)
}

// ResolveModelHold ends the spell id, whose model now reads active. It
// reports whether this call resolved it; false when it already was.
func (s *AutomationStore) ResolveModelHold(ctx context.Context, id pgtype.UUID) (bool, error) {
	n, err := s.q.ResolveAutomationModelHold(ctx, id)
	return n == 1, err
}

// RefreshModelHold records modelID and reason on the open hold id, when
// they changed during its spell. It reports whether anything was written.
func (s *AutomationStore) RefreshModelHold(ctx context.Context, id pgtype.UUID, modelID, reason string) (bool, error) {
	n, err := s.q.RefreshAutomationModelHold(ctx, sqlcgen.RefreshAutomationModelHoldParams{ID: id, ModelID: modelID, Reason: reason})
	return n == 1, err
}

// OpenModelHolds returns the open model hold of each automation ids
// names that has one, keyed by the automation's id (pgtype.UUID.String):
// an automation's Health on the REST routes.
func (s *AutomationStore) OpenModelHolds(ctx context.Context, ids []pgtype.UUID) (map[string]sqlcgen.AutomationModelHold, error) {
	rows, err := s.q.ListOpenAutomationModelHolds(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]sqlcgen.AutomationModelHold, len(rows))
	for _, row := range rows {
		out[row.AutomationID.String()] = row
	}
	return out, nil
}

// ListOpenModelHoldsForInbox returns the decision inbox's held
// automations, oldest spell first, at most limit: every one when
// createdBy is invalid (an administrator's inbox), those createdBy
// created otherwise.
func (s *AutomationStore) ListOpenModelHoldsForInbox(ctx context.Context, createdBy pgtype.UUID, limit int32) ([]sqlcgen.ListOpenAutomationModelHoldsForInboxRow, error) {
	return s.q.ListOpenAutomationModelHoldsForInbox(ctx, sqlcgen.ListOpenAutomationModelHoldsForInboxParams{CreatedBy: createdBy, RowLimit: limit})
}

// ApplyFailureStrike records automation.EvaluateFailureStrike's own
// verdict -- callers MUST already hold LockForUpdate's own row lock, in
// the SAME transaction.
func (s *AutomationStore) ApplyFailureStrike(ctx context.Context, arg sqlcgen.ApplyFailureStrikeParams) (sqlcgen.Automation, error) {
	return s.q.ApplyFailureStrike(ctx, arg)
}

// ResetConsecutiveFailures resets id's own consecutive-failure streak to
// zero -- idempotent, no CAS guard needed (see ResetConsecutiveFailures's
// own generated doc comment).
func (s *AutomationStore) ResetConsecutiveFailures(ctx context.Context, id pgtype.UUID) (int64, error) {
	return s.q.ResetConsecutiveFailures(ctx, id)
}

// Resume applies automation.TriggerResume: Paused -> Active, resetting the
// consecutive-failure streak. Backs POST /api/automations/{id}/resume
// (§8.4). pgx.ErrNoRows means id is not currently Paused (a
// no-op, not an error the caller should surface as one).
func (s *AutomationStore) Resume(ctx context.Context, id pgtype.UUID) (sqlcgen.Automation, error) {
	return s.q.ResumeAutomation(ctx, id)
}

// Pause applies automation.TriggerAutoPause via a direct admin action
// (POST /api/automations/{id}/pause, §8.4) -- the manual-pause
// twin of Resume above; see PauseAutomation's own generated doc comment
// for why this reuses TriggerAutoPause rather than a dedicated trigger.
// pgx.ErrNoRows means id is not currently Active (a no-op, not an error
// the caller should surface as one).
func (s *AutomationStore) Pause(ctx context.Context, id pgtype.UUID) (sqlcgen.Automation, error) {
	return s.q.PauseAutomation(ctx, id)
}

// GetByWebhookTokenHash looks up the automation whose webhook_token_hash
// matches hash exactly -- backs the webhook trigger's own inbound-auth
// check (internal/adapters/inbound/automationwebhook's own handler.go).
// pgx.ErrNoRows means no automation currently carries this hash -- an
// unrecognized token, OR one that WAS recognized once but has since been
// rotated (RotateWebhookToken below, which overwrites webhook_token_hash
// with a fresh hash) or revoked (RevokeWebhookToken, which clears it to
// NULL entirely) -- either way this lookup can no longer find it, by
// design (rotate/revoke's own review-fix: httpapi.RotateAutomationWebhookToken/
// RevokeAutomationWebhookToken).
func (s *AutomationStore) GetByWebhookTokenHash(ctx context.Context, hash string) (sqlcgen.Automation, error) {
	return s.q.GetAutomationByWebhookTokenHash(ctx, &hash)
}

// RotateWebhookToken overwrites id's own webhook_token_hash with hash --
// backs POST /api/automations/{automationID}/webhook-token (review fix:
// "webhook token has no rotation/revocation/expiry"). Guarded by "AND
// trigger_type = 'webhook'": rotating a token on a non-webhook automation
// (which never had one to begin with) is a no-op, surfaced to the caller
// as pgx.ErrNoRows exactly like every other guarded single-row UPDATE in
// this store (Pause/Resume above) rather than a silent success. The OLD
// hash stops matching GetByWebhookTokenHash the instant this commits --
// there is no grace period, matching every other bearer-token rotation
// precedent in this codebase (ws_tokens, sandboxes.token_hash).
func (s *AutomationStore) RotateWebhookToken(ctx context.Context, id pgtype.UUID, hash string) (sqlcgen.Automation, error) {
	return s.q.RotateAutomationWebhookToken(ctx, sqlcgen.RotateAutomationWebhookTokenParams{ID: id, WebhookTokenHash: &hash})
}

// RevokeWebhookToken clears id's own webhook_token_hash to NULL -- backs
// DELETE /api/automations/{automationID}/webhook-token (review fix, same
// finding as RotateWebhookToken above). Unconditional (no "AND trigger_type
// = 'webhook'" guard, unlike RotateWebhookToken): clearing an
// already-NULL hash on a non-webhook automation is a harmless no-op, not
// an error worth distinguishing -- the caller (httpapi.
// RevokeAutomationWebhookToken) already does its own existence check
// first, exactly like Pause/Resume. Once this commits,
// GetByWebhookTokenHash can never again match this automation until a
// subsequent RotateWebhookToken call mints a new one (automationwebhook's
// own handler.go already 401s on any hash miss -- no handler-side change
// needed for a revoke to take effect).
func (s *AutomationStore) RevokeWebhookToken(ctx context.Context, id pgtype.UUID) (sqlcgen.Automation, error) {
	return s.q.RevokeAutomationWebhookToken(ctx, id)
}

// List returns every automation matching the given optional creator/status
// filters (§8.4's own "creator/status filters") -- backs GET
// /api/automations. A zero-value createdBy (Valid: false) or nil status
// matches every row for that filter.
func (s *AutomationStore) List(ctx context.Context, createdBy pgtype.UUID, status *sqlcgen.AutomationStatus) ([]sqlcgen.Automation, error) {
	return s.q.ListAutomations(ctx, sqlcgen.ListAutomationsParams{CreatedBy: createdBy, Status: status})
}

// ListActiveCronAutomations returns every active, cron-triggered automation
// -- backs the cron trigger pump's own per-tick scan (app/automation's own
// triggerpump.go).
func (s *AutomationStore) ListActiveCronAutomations(ctx context.Context) ([]sqlcgen.Automation, error) {
	return s.q.ListActiveCronAutomations(ctx)
}

// ListActiveGitHubAutomations returns every active, github-triggered
// automation -- backs the live GitHub webhook dispatch path (§8.4,
// app/automation's own githubdispatch.go).
func (s *AutomationStore) ListActiveGitHubAutomations(ctx context.Context) ([]sqlcgen.Automation, error) {
	return s.q.ListActiveGitHubAutomations(ctx)
}

// ListActiveLinearAutomations returns every active, linear-triggered
// automation SCOPED TO organizationID -- backs the live Linear webhook
// dispatch path (§8.4, app/automation's own lineardispatch.go). W3 audit
// fix: organizationID is now REQUIRED (never "" meaning "every
// organization") -- see the generated query's own doc comment
// (queries/automations.sql) for the tenant-isolation "why".
func (s *AutomationStore) ListActiveLinearAutomations(ctx context.Context, organizationID string) ([]sqlcgen.Automation, error) {
	return s.q.ListActiveLinearAutomations(ctx, organizationID)
}

// ClaimCronFire is the cron trigger pump's per-automation compare-and-swap:
// it records minuteBucket as the automation's last fire only if
// last_cron_fired_at is still expected, the value the tick read (invalid
// for an automation that has never fired) -- see ClaimCronFire's generated
// doc comment. pgx.ErrNoRows means another tick or replica claimed since
// that read: a harmless no-op, not an error, and the tick creates nothing.
func (s *AutomationStore) ClaimCronFire(ctx context.Context, id pgtype.UUID, expected, minuteBucket pgtype.Timestamptz) (sqlcgen.Automation, error) {
	return s.q.ClaimCronFire(ctx, sqlcgen.ClaimCronFireParams{ID: id, Expected: expected, Bucket: minuteBucket})
}

// UpdateLastRun persists §8.4's own "last_run + artifact_summary
// populated" -- called by app/automation's own closeout.go the moment an
// invocation's own outcome is decided.
func (s *AutomationStore) UpdateLastRun(ctx context.Context, arg sqlcgen.UpdateAutomationLastRunParams) (sqlcgen.Automation, error) {
	return s.q.UpdateAutomationLastRun(ctx, arg)
}

// MarkCreatorUnauthorized records that id's own machine-origin (check_run/
// status) GitHub dispatch was just denied because created_by is not a
// linked, non-disabled account holding authz.ActionCreateSession -- U8
// audit fix, see migrations/000138_automations_creator_unauthorized.up.sql's
// own doc comment for the full "why". GitHub only: a Linear machine-origin
// actor is denied OUTRIGHT, upstream of any per-automation creator check,
// by `ClassifyLinearActorOrigin` (internal/domain/automation/dispatch.go)
// at `dispatchAutomationsBestEffort` (internal/adapters/inbound/linear/
// automationdispatch.go) -- see docs/DECISIONS.md's D-07 entry -- so this
// method is never called on that path. Idempotent: a row already marked
// keeps its own FIRST denial timestamp (MarkAutomationCreatorUnauthorized's
// own generated doc comment) -- rows == 0 means "already marked", never an
// error.
func (s *AutomationStore) MarkCreatorUnauthorized(ctx context.Context, id pgtype.UUID) (int64, error) {
	return s.q.MarkAutomationCreatorUnauthorized(ctx, id)
}

// ClearCreatorUnauthorized is MarkCreatorUnauthorized's own self-healing
// twin -- called the moment id's own machine-origin GitHub dispatch is
// authorized again. rows == 0 means "was not marked", never an error.
func (s *AutomationStore) ClearCreatorUnauthorized(ctx context.Context, id pgtype.UUID) (int64, error) {
	return s.q.ClearAutomationCreatorUnauthorized(ctx, id)
}
