//go:build integration

// Integration tests for AgentConfigStore (technical plan §27.2,
// migrations/000215_agent_configs.up.sql) against a real Postgres instance.
package postgres_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
)

// TestAgentConfigStore_RoundTrip: per scope, nothing until an upsert;
// an upsert replaces the document in the same row; a delete returns the
// row it removed, and a second finds none.
func TestAgentConfigStore_RoundTrip(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	store := narvipg.NewAgentConfigStore(pool)
	environmentID := "33333333-3333-3333-3333-333333333333"

	tests := []struct {
		name          string
		environmentID *string
		wantScope     string
	}{
		{"global", nil, "global"},
		{"environment", &environmentID, "environment"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.Get(ctx, tc.environmentID); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("Get before any upsert error = %v, want pgx.ErrNoRows", err)
			}
			first, err := store.Upsert(ctx, tc.environmentID, []byte(`{"instructions":["first"]}`))
			if err != nil {
				t.Fatalf("Upsert: %v", err)
			}
			if first.Scope != tc.wantScope || (first.ScopeTargetID == nil) != (tc.environmentID == nil) {
				t.Errorf("Upsert row scope = %q target %v, want %q", first.Scope, first.ScopeTargetID, tc.wantScope)
			}
			second, err := store.Upsert(ctx, tc.environmentID, []byte(`{"mcpServers":{"s":{"command":"srv"}}}`))
			if err != nil {
				t.Fatalf("second Upsert: %v", err)
			}
			if second.ID != first.ID {
				t.Errorf("second Upsert wrote row %s, want the first's %s replaced", second.ID.String(), first.ID.String())
			}
			got, err := store.Get(ctx, tc.environmentID)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if !jsonEqual(t, got.Document, []byte(`{"mcpServers":{"s":{"command":"srv"}}}`)) {
				t.Errorf("Get document = %s, want the second upsert's", got.Document)
			}
			deleted, err := store.Delete(ctx, tc.environmentID)
			if err != nil {
				t.Fatalf("Delete: %v", err)
			}
			if deleted.ID != first.ID {
				t.Errorf("Delete returned row %s, want %s", deleted.ID.String(), first.ID.String())
			}
			if _, err := store.Delete(ctx, tc.environmentID); !errors.Is(err, pgx.ErrNoRows) {
				t.Errorf("second Delete error = %v, want pgx.ErrNoRows", err)
			}
		})
	}
}

// TestAgentConfigStore_ScopesAreSeparate: one environment's document is not
// another's, nor the global one, and deleting one leaves the others.
func TestAgentConfigStore_ScopesAreSeparate(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	store := narvipg.NewAgentConfigStore(pool)
	first, second := "44444444-4444-4444-4444-444444444444", "55555555-5555-5555-5555-555555555555"

	for _, env := range []*string{nil, &first} {
		if _, err := store.Upsert(ctx, env, []byte(`{}`)); err != nil {
			t.Fatalf("Upsert: %v", err)
		}
	}
	if _, err := store.Get(ctx, &second); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("Get on an environment with none error = %v, want pgx.ErrNoRows", err)
	}
	if _, err := store.Delete(ctx, nil); err != nil {
		t.Fatalf("Delete global: %v", err)
	}
	if _, err := store.Get(ctx, &first); err != nil {
		t.Errorf("Get first after the global delete: %v, want its document kept", err)
	}
}

// TestAgentConfigStore_DatabaseHoldsTheShape: whatever writes the table,
// the document is an object holding mcpServers and instructions alone at
// its top level, a scope is one of two, and each scope has one row.
func TestAgentConfigStore_DatabaseHoldsTheShape(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	store := narvipg.NewAgentConfigStore(pool)
	if _, err := store.Upsert(ctx, nil, []byte(`{"mcpServers":{},"instructions":[]}`)); err != nil {
		t.Fatalf("Upsert with both keys: %v", err)
	}

	tests := []struct {
		name           string
		stmt           string
		wantConstraint string
	}{
		{"an unknown top-level key", `INSERT INTO agent_configs (scope, scope_target_id, document) VALUES ('environment', 'e1', '{"agent":{}}')`, "agent_configs_document_closed"},
		{"an OpenCode document", `INSERT INTO agent_configs (scope, scope_target_id, document) VALUES ('environment', 'e1', '{"mcpServers":{},"permission":{"edit":"allow"}}')`, "agent_configs_document_closed"},
		{"an array", `INSERT INTO agent_configs (scope, scope_target_id, document) VALUES ('environment', 'e1', '[]')`, "agent_configs_document_object"},
		{"a string", `INSERT INTO agent_configs (scope, scope_target_id, document) VALUES ('environment', 'e1', '"x"')`, "agent_configs_document_object"},
		{"an unknown scope", `INSERT INTO agent_configs (scope, scope_target_id, document) VALUES ('repo', 'r1', '{}')`, "agent_configs_scope_known"},
		{"a global row with a target", `INSERT INTO agent_configs (scope, scope_target_id, document) VALUES ('global', 'e1', '{}')`, "agent_configs_scope_target_id_shape"},
		{"an environment row without one", `INSERT INTO agent_configs (scope, scope_target_id, document) VALUES ('environment', NULL, '{}')`, "agent_configs_scope_target_id_shape"},
		{"an environment row with an empty one", `INSERT INTO agent_configs (scope, scope_target_id, document) VALUES ('environment', '', '{}')`, "agent_configs_scope_target_id_shape"},
		{"a second global row", `INSERT INTO agent_configs (scope, scope_target_id, document) VALUES ('global', NULL, '{}')`, "agent_configs_global_uniq"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := pool.Exec(ctx, tc.stmt)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.ConstraintName != tc.wantConstraint {
				t.Fatalf("insert error = %v, want a violation of %s", err, tc.wantConstraint)
			}
		})
	}

	if _, err := pool.Exec(ctx, `INSERT INTO agent_configs (scope, scope_target_id, document) VALUES ('environment', 'e2', '{}')`); err != nil {
		t.Fatalf("an environment's first row: %v", err)
	}
	_, err := pool.Exec(ctx, `INSERT INTO agent_configs (scope, scope_target_id, document) VALUES ('environment', 'e2', '{}')`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != "agent_configs_scoped_uniq" {
		t.Errorf("a second row for one environment: error = %v, want agent_configs_scoped_uniq", err)
	}
}
