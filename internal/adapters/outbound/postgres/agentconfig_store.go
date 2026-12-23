package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// AgentConfigStore holds the agent configuration documents (technical plan
// §27.2, migrations/000215_agent_configs.up.sql): one at the global scope
// and at most one per environment. Every method takes the scope as an
// environment id, nil naming the global document. A document travels as
// the bytes internal/domain/agentconfig.Document.Encode wrote; nothing
// here is encrypted, as nothing in it is secret.
type AgentConfigStore struct {
	q *sqlcgen.Queries
}

// NewAgentConfigStore builds an AgentConfigStore backed by pool.
func NewAgentConfigStore(pool *pgxpool.Pool) *AgentConfigStore {
	return &AgentConfigStore{q: sqlcgen.New(pool)}
}

// WithTx returns an AgentConfigStore whose queries run on tx, so a write
// and its audit row commit together.
func (s *AgentConfigStore) WithTx(tx pgx.Tx) *AgentConfigStore {
	return &AgentConfigStore{q: s.q.WithTx(tx)}
}

// Upsert creates or replaces the document of environmentID's environment,
// or the global one when environmentID is nil.
func (s *AgentConfigStore) Upsert(ctx context.Context, environmentID *string, document []byte) (sqlcgen.AgentConfig, error) {
	if environmentID == nil {
		return s.q.UpsertGlobalAgentConfig(ctx, document)
	}
	return s.q.UpsertEnvironmentAgentConfig(ctx, sqlcgen.UpsertEnvironmentAgentConfigParams{
		ScopeTargetID: environmentID,
		Document:      document,
	})
}

// Get reads the document of environmentID's environment, or the global one
// when environmentID is nil. pgx.ErrNoRows: there is none, an ordinary
// state.
func (s *AgentConfigStore) Get(ctx context.Context, environmentID *string) (sqlcgen.AgentConfig, error) {
	if environmentID == nil {
		return s.q.GetGlobalAgentConfig(ctx)
	}
	return s.q.GetEnvironmentAgentConfig(ctx, environmentID)
}

// Delete removes the document of environmentID's environment, or the
// global one when environmentID is nil, and returns it. pgx.ErrNoRows:
// there was none.
func (s *AgentConfigStore) Delete(ctx context.Context, environmentID *string) (sqlcgen.AgentConfig, error) {
	if environmentID == nil {
		return s.q.DeleteGlobalAgentConfig(ctx)
	}
	return s.q.DeleteEnvironmentAgentConfig(ctx, environmentID)
}

// ListForDelivery reads the global document and, when environmentID is not
// nil, that environment's, in one query: 0, 1 or 2 rows, the sandbox
// delivery route's one read.
func (s *AgentConfigStore) ListForDelivery(ctx context.Context, environmentID *string) ([]sqlcgen.AgentConfig, error) {
	return s.q.ListAgentConfigsForDelivery(ctx, environmentID)
}
