//go:build integration

package postgres_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
)

// TestSessionStore_CreateRecordsItsAgentRuntime: every session the store
// inserts records the store's agent runtime (technical plan §45.3) --
// OpenCode, the built-in default, for a store nothing configured or one
// configured with the empty name; the configured one otherwise, through a
// transaction too -- whatever the caller's params say.
func TestSessionStore_CreateRecordsItsAgentRuntime(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	pi := "pi"
	for _, tc := range []struct {
		name   string
		store  func() *postgres.SessionStore
		params sqlcgen.CreateSessionParams
		inTx   bool
		want   string
	}{
		{name: "a store nothing configured", store: func() *postgres.SessionStore { return postgres.NewSessionStore(pool) }, want: "opencode"},
		{name: "configured with the empty name", store: func() *postgres.SessionStore { return postgres.NewSessionStore(pool).WithAgentRuntime("") }, want: "opencode"},
		{name: "configured with pi", store: func() *postgres.SessionStore { return postgres.NewSessionStore(pool).WithAgentRuntime(agentruntime.Pi) }, want: "pi"},
		{name: "configured with pi, in a transaction", store: func() *postgres.SessionStore { return postgres.NewSessionStore(pool).WithAgentRuntime(agentruntime.Pi) }, inTx: true, want: "pi"},
		{name: "configured with opencode, the caller naming pi", store: func() *postgres.SessionStore {
			return postgres.NewSessionStore(pool).WithAgentRuntime(agentruntime.OpenCode)
		}, params: sqlcgen.CreateSessionParams{AgentRuntime: &pi}, want: "opencode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := tc.params
			params.SpawnSource = sqlcgen.SessionSpawnSourceWeb
			store := tc.store()
			var created sqlcgen.Session
			var err error
			if tc.inTx {
				err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					created, err = store.WithTx(tx).Create(ctx, params)
					return err
				})
			} else {
				created, err = store.Create(ctx, params)
			}
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			read, err := postgres.NewSessionStore(pool).Get(ctx, created.ID)
			if err != nil {
				t.Fatal(err)
			}
			if read.AgentRuntime == nil || *read.AgentRuntime != tc.want {
				t.Fatalf("agent_runtime = %v, want %q", read.AgentRuntime, tc.want)
			}
		})
	}
	t.Run("an unknown runtime is refused, never stored", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Fatal("WithAgentRuntime(\"nonesuch\") did not panic")
			}
		}()
		postgres.NewSessionStore(pool).WithAgentRuntime("nonesuch")
	})
}

// TestUpdateTurnStatus_RuntimeSetOnce: the first write naming a runtime
// records it, name and version together; no later write changes either --
// one naming another runtime (a re-send), or one naming none (a status
// change).
func TestUpdateTurnStatus_RuntimeSetOnce(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	session, err := postgres.NewSessionStore(pool).Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb})
	if err != nil {
		t.Fatal(err)
	}
	turns := postgres.NewTurnStore(pool)
	created, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusPending})
	if err != nil {
		t.Fatal(err)
	}
	str := func(s string) *string { return &s }
	for _, step := range []struct {
		name          string
		status        sqlcgen.TurnStatus
		rname, rvers  *string
		wantN, wantVe string
	}{
		{name: "a status write before dispatch", status: sqlcgen.TurnStatusPending},
		{name: "the dispatch", status: sqlcgen.TurnStatusDispatched, rname: str("pi"), rvers: str("1.8.0"), wantN: "pi", wantVe: "1.8.0"},
		{name: "a status write", status: sqlcgen.TurnStatusProcessing, wantN: "pi", wantVe: "1.8.0"},
		{name: "a write naming another runtime", status: sqlcgen.TurnStatusProcessing, rname: str("opencode"), rvers: str("1.17.15"), wantN: "pi", wantVe: "1.8.0"},
		{name: "a write naming a version alone", status: sqlcgen.TurnStatusProcessing, rvers: str("9.9.9"), wantN: "pi", wantVe: "1.8.0"},
	} {
		got, err := turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{ID: created.ID, Status: step.status, RuntimeName: step.rname, RuntimeVersion: step.rvers})
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		gotN, gotV := "", ""
		if got.RuntimeName != nil {
			gotN = *got.RuntimeName
		}
		if got.RuntimeVersion != nil {
			gotV = *got.RuntimeVersion
		}
		if gotN != step.wantN || gotV != step.wantVe {
			t.Fatalf("after %s: runtime %q %q, want %q %q", step.name, gotN, gotV, step.wantN, step.wantVe)
		}
	}
}

// TestSandboxStore_RecordReadyRuntimeName: a gen's first ready records its
// statement, none included; a later ready of the gen records nothing; a
// ready of any gen but the live one records nothing; the next gen's first
// ready replaces the record.
func TestSandboxStore_RecordReadyRuntimeName(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	session, err := postgres.NewSessionStore(pool).Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb})
	if err != nil {
		t.Fatal(err)
	}
	sandboxes := postgres.NewSandboxStore(pool)
	if _, err := sandboxes.Create(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
	str := func(s string) *string { return &s }
	for _, step := range []struct {
		name         string
		liveGen      int32
		gen          int32
		stated       *string
		wantRecorded bool
		wantName     string
		wantGen      int32
	}{
		{name: "gen 1's first ready states none", liveGen: 1, gen: 1, wantRecorded: true, wantGen: 1},
		{name: "gen 1's second ready states pi", liveGen: 1, gen: 1, stated: str("pi"), wantGen: 1},
		{name: "a stale gen 0 states pi", liveGen: 1, gen: 0, stated: str("pi"), wantGen: 1},
		{name: "gen 2's first ready states pi", liveGen: 2, gen: 2, stated: str("pi"), wantRecorded: true, wantName: "pi", wantGen: 2},
		{name: "gen 2's second ready states opencode", liveGen: 2, gen: 2, stated: str("opencode"), wantName: "pi", wantGen: 2},
	} {
		if _, err := pool.Exec(ctx, `UPDATE sandboxes SET gen = $2 WHERE session_id = $1`, session.ID, step.liveGen); err != nil {
			t.Fatal(err)
		}
		recorded, err := sandboxes.RecordReadyRuntimeName(ctx, session.ID, step.gen, step.stated)
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		row, err := sandboxes.Get(ctx, session.ID)
		if err != nil {
			t.Fatal(err)
		}
		name, gen := "", int32(-1)
		if row.ReadyRuntimeName != nil {
			name = *row.ReadyRuntimeName
		}
		if row.ReadyRuntimeNameGen != nil {
			gen = *row.ReadyRuntimeNameGen
		}
		if recorded != step.wantRecorded || name != step.wantName || gen != step.wantGen {
			t.Fatalf("after %s: recorded %v, %q for gen %d; want %v, %q for gen %d", step.name, recorded, name, gen, step.wantRecorded, step.wantName, step.wantGen)
		}
	}
}
