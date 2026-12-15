package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/addedmodel"
)

// AddedModelProbeStore is a thin wrapper around added_model_probes
// (migrations/000201): the probes of the models added in Settings
// (technical plan §45.3). Its writers are the routes under
// /api/models/added, which queue and supersede probes in the transaction
// of their write, and internal/app/modelprobe's runner, which queues the
// automatic ones, starts each and writes each verdict. Every status it
// writes is internal/domain/addedmodel's probe machine's, written as a
// compare-and-swap on the status the caller read.
type AddedModelProbeStore struct {
	q *sqlcgen.Queries
}

// NewAddedModelProbeStore builds an AddedModelProbeStore backed by pool.
func NewAddedModelProbeStore(pool *pgxpool.Pool) *AddedModelProbeStore {
	return &AddedModelProbeStore{q: sqlcgen.New(pool)}
}

// WithTx returns an AddedModelProbeStore whose queries run on tx.
func (s *AddedModelProbeStore) WithTx(tx pgx.Tx) *AddedModelProbeStore {
	return &AddedModelProbeStore{q: s.q.WithTx(tx)}
}

// Queue inserts a queued probe, and reports false, writing nothing, when
// one is already queued or running at the same model, revision and pin.
func (s *AddedModelProbeStore) Queue(ctx context.Context, arg sqlcgen.InsertAddedModelProbeParams) (sqlcgen.AddedModelProbe, bool, error) {
	p, err := s.q.InsertAddedModelProbe(ctx, arg)
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlcgen.AddedModelProbe{}, false, nil
	}
	if err != nil {
		return sqlcgen.AddedModelProbe{}, false, err
	}
	return p, true, nil
}

// ListAtRevision returns one model's probes at revision that were not
// superseded, oldest first.
func (s *AddedModelProbeStore) ListAtRevision(ctx context.Context, addedModelID pgtype.UUID, revision int32) ([]sqlcgen.AddedModelProbe, error) {
	return s.q.ListAddedModelProbesAtRevision(ctx, sqlcgen.ListAddedModelProbesAtRevisionParams{AddedModelID: addedModelID, Revision: revision})
}

// ListCurrent returns every model's current revision's probes that were
// not superseded, oldest first.
func (s *AddedModelProbeStore) ListCurrent(ctx context.Context) ([]sqlcgen.AddedModelProbe, error) {
	return s.q.ListCurrentAddedModelProbes(ctx)
}

// ListOpenForUpdate returns one model's queued and running probes, locked.
func (s *AddedModelProbeStore) ListOpenForUpdate(ctx context.Context, addedModelID pgtype.UUID) ([]sqlcgen.AddedModelProbe, error) {
	return s.q.ListOpenAddedModelProbesForUpdate(ctx, addedModelID)
}

// Claim returns up to maxProbes queued probes of pin past their
// not_before, oldest first -- a person's before any automatic one when
// personsFirst -- locked, every other replica's claim skipping them.
func (s *AddedModelProbeStore) Claim(ctx context.Context, pin string, maxProbes int32, personsFirst bool) ([]sqlcgen.AddedModelProbe, error) {
	return s.q.ClaimQueuedAddedModelProbes(ctx, sqlcgen.ClaimQueuedAddedModelProbesParams{Pin: pin, MaxProbes: maxProbes, PersonsFirst: personsFirst})
}

// ListRunningIDs returns every running probe, oldest first.
func (s *AddedModelProbeStore) ListRunningIDs(ctx context.Context) ([]pgtype.UUID, error) {
	return s.q.ListRunningAddedModelProbeIDs(ctx)
}

// LockSkipLocked returns one probe locked, and false when another
// replica holds its lock or it is gone.
func (s *AddedModelProbeStore) LockSkipLocked(ctx context.Context, id pgtype.UUID) (sqlcgen.AddedModelProbe, bool, error) {
	p, err := s.q.GetAddedModelProbeForUpdateSkipLocked(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlcgen.AddedModelProbe{}, false, nil
	}
	if err != nil {
		return sqlcgen.AddedModelProbe{}, false, err
	}
	return p, true, nil
}

// Get returns one probe. pgx.ErrNoRows when there is none.
func (s *AddedModelProbeStore) Get(ctx context.Context, id pgtype.UUID) (sqlcgen.AddedModelProbe, error) {
	return s.q.GetAddedModelProbe(ctx, id)
}

// Start writes a probe's start, from from to to (the machine's), with
// its session; false when it was no longer at from.
func (s *AddedModelProbeStore) Start(ctx context.Context, id pgtype.UUID, from, to addedmodel.ProbeState, sessionID pgtype.UUID) (bool, error) {
	n, err := s.q.StartAddedModelProbe(ctx, sqlcgen.StartAddedModelProbeParams{Status: string(to), SessionID: sessionID, ID: id, FromStatus: string(from)})
	return n == 1, err
}

// Finish writes a probe's end; false when it was no longer at
// arg.FromStatus.
func (s *AddedModelProbeStore) Finish(ctx context.Context, arg sqlcgen.FinishAddedModelProbeParams) (bool, error) {
	n, err := s.q.FinishAddedModelProbe(ctx, arg)
	return n == 1, err
}

// ProbeOf is what internal/domain/addedmodel.Status reads of p.
func ProbeOf(p sqlcgen.AddedModelProbe) addedmodel.Probe {
	out := addedmodel.Probe{
		State:     addedmodel.ProbeState(p.Status),
		QueuedFor: p.QueuedForVersion,
		Kept:      p.KeptEfforts,
	}
	if p.RuntimeVersion != nil {
		out.RuntimeVersion = *p.RuntimeVersion
	}
	if p.Reason != nil {
		out.Reason = *p.Reason
	}
	if p.FinishedAt.Valid {
		out.FinishedAt = p.FinishedAt.Time
	}
	return out
}
