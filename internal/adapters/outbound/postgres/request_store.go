package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// RequestStore holds the request store's rows (technical plan §52.4): a
// repository's opt-in, each turn's decision to store, the encrypted
// segments of a turn's requests and each step's sealed layout, and the
// provider credentials each sandbox gen was served. A thin pass-through:
// the rules (who may write, what is sealed, the turn's bound, the order
// locks are taken in) are internal/app/requeststore's.
type RequestStore struct {
	q *sqlcgen.Queries
}

// NewRequestStore builds a RequestStore backed by pool.
func NewRequestStore(pool *pgxpool.Pool) *RequestStore {
	return &RequestStore{q: sqlcgen.New(pool)}
}

// WithTx returns a RequestStore whose queries run on tx.
func (s *RequestStore) WithTx(tx pgx.Tx) *RequestStore {
	return &RequestStore{q: s.q.WithTx(tx)}
}

// SetRepoEnabled writes repoFullName's opt-in and returns the value
// before, read under the row's lock (off when the repository had no row).
// Run it in a transaction: the lock is held to its end.
func (s *RequestStore) SetRepoEnabled(ctx context.Context, repoFullName string, enabled bool) (previous bool, err error) {
	previous, err = s.q.LockRepoRequestStore(ctx, repoFullName)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	return previous, s.q.SetRepoRequestStore(ctx, sqlcgen.SetRepoRequestStoreParams{RepoFullName: repoFullName, Enabled: enabled})
}

// LockRepos returns, under a share lock, the opt-in of each repository
// named (lower-case owner/repo) that has a settings row.
func (s *RequestStore) LockRepos(ctx context.Context, repos []string) (map[string]bool, error) {
	rows, err := s.q.LockRepoRequestStores(ctx, repos)
	if err != nil {
		return nil, err
	}
	enabled := make(map[string]bool, len(rows))
	for _, r := range rows {
		strictest(enabled, r.Repo, r.RequestStoreEnabled)
	}
	return enabled, nil
}

// ReadRepos is LockRepos without the lock: a first look that writes
// nothing.
func (s *RequestStore) ReadRepos(ctx context.Context, repos []string) (map[string]bool, error) {
	rows, err := s.q.ReadRepoRequestStores(ctx, repos)
	if err != nil {
		return nil, err
	}
	enabled := make(map[string]bool, len(rows))
	for _, r := range rows {
		strictest(enabled, r.Repo, r.RequestStoreEnabled)
	}
	return enabled, nil
}

// strictest records repo's opt-in in enabled: of two rows differing only
// in case, the strictest reading holds.
func strictest(enabled map[string]bool, repo string, on bool) {
	if prev, seen := enabled[repo]; seen {
		enabled[repo] = prev && on
		return
	}
	enabled[repo] = on
}

// SetTurnDecision records turnID's decision and repositories, once.
// Returns rows updated: 0 when the turn was already decided or is gone.
func (s *RequestStore) SetTurnDecision(ctx context.Context, turnID pgtype.UUID, store bool, repos []string) (int64, error) {
	if repos == nil {
		repos = []string{}
	}
	return s.q.SetTurnRequestStore(ctx, sqlcgen.SetTurnRequestStoreParams{TurnID: turnID, RequestStore: store, Repos: repos})
}

// StopTurn makes turnID store no longer, its recorded repositories kept.
func (s *RequestStore) StopTurn(ctx context.Context, turnID pgtype.UUID) error {
	return s.q.StopTurnRequestStore(ctx, turnID)
}

// GetTurn returns turnID's decision, repositories and stored bytes,
// without a lock.
func (s *RequestStore) GetTurn(ctx context.Context, turnID pgtype.UUID) (sqlcgen.GetTurnRequestStoreRow, error) {
	return s.q.GetTurnRequestStore(ctx, turnID)
}

// LockSession takes sessionID's FOR KEY SHARE lock to the end of the
// transaction; pgx.ErrNoRows when the session is gone.
func (s *RequestStore) LockSession(ctx context.Context, sessionID pgtype.UUID) error {
	_, err := s.q.LockRequestStoreSession(ctx, sessionID)
	return err
}

// LockTurnBytes returns turnID's stored bytes under its row lock.
func (s *RequestStore) LockTurnBytes(ctx context.Context, turnID pgtype.UUID) (int64, error) {
	return s.q.LockTurnRequestStoreBytes(ctx, turnID)
}

// AddTurnBytes charges turnID's bound.
func (s *RequestStore) AddTurnBytes(ctx context.Context, turnID pgtype.UUID, charge int64) error {
	return s.q.AddTurnRequestStoreBytes(ctx, sqlcgen.AddTurnRequestStoreBytesParams{TurnID: turnID, Charge: charge})
}

// InsertChunk stores one encrypted chunk once. Returns rows inserted.
func (s *RequestStore) InsertChunk(ctx context.Context, arg sqlcgen.InsertTurnRequestChunkParams) (int64, error) {
	return s.q.InsertTurnRequestChunk(ctx, arg)
}

// InsertStep stores a step's sealed layout, or why it is not stored, once.
// Returns rows inserted.
func (s *RequestStore) InsertStep(ctx context.Context, arg sqlcgen.InsertTurnStepRequestParams) (int64, error) {
	return s.q.InsertTurnStepRequest(ctx, arg)
}

// GetStep returns a step's row and its turn's facts.
func (s *RequestStore) GetStep(ctx context.Context, sessionID pgtype.UUID, stepID string) (sqlcgen.GetTurnStepRequestRow, error) {
	return s.q.GetTurnStepRequest(ctx, sqlcgen.GetTurnStepRequestParams{SessionID: sessionID, StepID: stepID})
}

// ListChunks returns every chunk held of the named segments of turnID.
func (s *RequestStore) ListChunks(ctx context.Context, turnID pgtype.UUID, digests []string) ([]sqlcgen.ListTurnRequestChunksRow, error) {
	return s.q.ListTurnRequestChunks(ctx, sqlcgen.ListTurnRequestChunksParams{TurnID: turnID, Digests: digests})
}

// ListChunkSizes returns which chunks of the named segments turnID holds,
// and their sizes, without their bytes.
func (s *RequestStore) ListChunkSizes(ctx context.Context, turnID pgtype.UUID, digests []string) ([]sqlcgen.ListTurnRequestChunkSizesRow, error) {
	return s.q.ListTurnRequestChunkSizes(ctx, sqlcgen.ListTurnRequestChunkSizesParams{TurnID: turnID, Digests: digests})
}

// GetManifestTurn returns the turn a step's manifest was recorded on.
func (s *RequestStore) GetManifestTurn(ctx context.Context, sessionID pgtype.UUID, stepID string) (sqlcgen.GetStepManifestTurnRow, error) {
	return s.q.GetStepManifestTurn(ctx, sqlcgen.GetStepManifestTurnParams{SessionID: sessionID, StepID: stepID})
}

// DeleteRepo deletes the segments of every turn that stored under repo
// (lower-case owner/repo) and marks its stored steps deleted.
func (s *RequestStore) DeleteRepo(ctx context.Context, repo string) (segments, steps int64, err error) {
	if segments, err = s.q.DeleteRepoRequestSegments(ctx, repo); err != nil {
		return 0, 0, err
	}
	steps, err = s.q.MarkRepoStepRequestsDeleted(ctx, repo)
	return segments, steps, err
}

// ListExpiredTurns returns at most maxTurns turns holding stored rows
// whose end (or creation) is before cutoff.
func (s *RequestStore) ListExpiredTurns(ctx context.Context, cutoff pgtype.Timestamptz, maxTurns int32) ([]pgtype.UUID, error) {
	return s.q.ListExpiredRequestStoreTurns(ctx, sqlcgen.ListExpiredRequestStoreTurnsParams{Cutoff: cutoff, MaxTurns: maxTurns})
}

// DeleteTurns deletes the segments and the steps' rows of turnIDs.
func (s *RequestStore) DeleteTurns(ctx context.Context, turnIDs []pgtype.UUID) (segments, steps int64, err error) {
	if segments, err = s.q.DeleteTurnsRequestSegments(ctx, turnIDs); err != nil {
		return 0, 0, err
	}
	steps, err = s.q.DeleteTurnsStepRequests(ctx, turnIDs)
	return segments, steps, err
}

// RecordGenCredential records that a sandbox gen of sessionID was served
// credentialID, of scope, for provider.
func (s *RequestStore) RecordGenCredential(ctx context.Context, sessionID pgtype.UUID, gen int32, provider string, credentialID pgtype.UUID, scope sqlcgen.ProviderCredentialScope) error {
	return s.q.RecordSandboxGenCredential(ctx, sqlcgen.RecordSandboxGenCredentialParams{
		SessionID: sessionID, Gen: gen, Provider: provider, CredentialID: credentialID, Scope: scope,
	})
}

// ListGenCredentials returns the credentials a sandbox gen was served.
func (s *RequestStore) ListGenCredentials(ctx context.Context, sessionID pgtype.UUID, gen int32) ([]sqlcgen.ListSandboxGenCredentialsRow, error) {
	return s.q.ListSandboxGenCredentials(ctx, sqlcgen.ListSandboxGenCredentialsParams{SessionID: sessionID, Gen: gen})
}
