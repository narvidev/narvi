//go:build integration

package sessionactor

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/platform"
)

// markControlPlanePushCapable records that sessionID's live gen advertised
// capabilities.controlPlanePush, as every current agent's ready does
// (technical plan §30.4): a test that creates a sandbox row without a
// ready event and expects a live push models that gen.
func markControlPlanePushCapable(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) {
	t.Helper()
	if _, err := pool.Exec(ctx, `UPDATE sandboxes SET control_plane_push_gen = gen WHERE session_id = $1`, sessionID); err != nil {
		t.Fatalf("record the gen's controlPlanePush capability: %v", err)
	}
}

// completedTurn is what completeTurnOnGen observed: the commander the
// actor sent through, and the session.
type completedTurn struct {
	commander *fakeSendCommander
	sessionID pgtype.UUID
}

// pushes returns every push command the commander was sent.
func (c completedTurn) pushes() []json.RawMessage {
	c.commander.mu.Lock()
	defer c.commander.mu.Unlock()
	var out []json.RawMessage
	for _, p := range c.commander.payloads {
		var env struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(p, &env) == nil && env.Type == "push" {
			out = append(out, p)
		}
	}
	return out
}

// completeTurnOnGen completes a processing turn of a session naming one
// repository, with branch ("" for none), live or not, whose sandbox's
// control_plane_push_gen is capableGen (0 leaves it NULL), and returns
// once the turn is completed.
func completeTurnOnGen(ctx context.Context, t *testing.T, pool *pgxpool.Pool, i int, capableGen int32, live bool, branch string) completedTurn {
	t.Helper()
	repoFullName := fmt.Sprintf("acme/control-plane-push-%d-%d", i, time.Now().UnixNano())
	sessionID := createTestSessionWithRepos(ctx, t, pool, pgtype.UUID{}, "repo", "https://github.com/"+repoFullName+".git", branch)
	if _, err := narvipg.NewRepoSettingsStore(pool).UpsertLiveEgressEnabled(ctx, repoFullName, live); err != nil {
		t.Fatalf("set the repo's egress mode: %v", err)
	}
	if _, err := narvipg.NewSandboxStore(pool).Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	if capableGen != 0 {
		if _, err := pool.Exec(ctx, `UPDATE sandboxes SET control_plane_push_gen = $2 WHERE session_id = $1`, sessionID, capableGen); err != nil {
			t.Fatalf("record the capability: %v", err)
		}
	}
	turnStore := narvipg.NewTurnStore(pool)
	processing := createProcessingTurn(ctx, t, turnStore, sessionID)

	commander := &fakeSendCommander{}
	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, commander, nil, "", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}

	sendSandboxEventForTest(ctx, t, a, SandboxEvent{
		Type: "execution_complete", Gen: 1,
		Raw: executionCompleteRaw(t, sessionID.String(), 1, sandboxws.ExecutionCompleteOutcomeCompleted),
	})
	waitUntil(t, 5*time.Second, func() bool {
		row, err := turnStore.Get(ctx, processing.ID)
		return err == nil && row.Status == sqlcgen.TurnStatusCompleted
	})
	// The actor handles one event at a time: once a later one is handled,
	// whatever the completion sent after its commit has been sent.
	barrier(ctx, t, a)
	return completedTurn{commander: commander, sessionID: sessionID}
}

// TestSendPushBestEffort_ViaControlPlaneOnlyForCapableGen pins technical
// plan §30.4's push routing: a completed turn's live push command is sent
// only to a gen whose ready advertised capabilities.controlPlanePush
// (sandboxes.control_plane_push_gen equal to the live gen), read in the
// transaction that completed the turn, and it sets viaControlPlane. Any
// other gen is sent none (TestCompleteProcessingTurn_GenWithoutControlPlanePush_NoPushWarningNamed).
func TestSendPushBestEffort_ViaControlPlaneOnlyForCapableGen(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)

	for i, tc := range []struct {
		name string
		// capableGen is control_plane_push_gen; 0 leaves it NULL.
		capableGen int32
		want       bool
	}{
		{name: "the live gen advertised it", capableGen: 1, want: true},
		{name: "no ready advertised it", capableGen: 0},
		{name: "an earlier gen advertised it", capableGen: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := completeTurnOnGen(ctx, t, pool, i, tc.capableGen, true, "feature-x")
			if !tc.want {
				if got := done.pushes(); len(got) != 0 {
					t.Fatalf("push commands %s sent to a gen that cannot push through the control plane, want none", got)
				}
				return
			}
			if got := done.pushes(); len(got) != 1 {
				t.Fatalf("push commands %s, want one", got)
			}
			push := done.pushes()[0]
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(push, &keys); err != nil {
				t.Fatalf("decode the push command: %v", err)
			}
			if raw, present := keys["viaControlPlane"]; !present || string(raw) != "true" {
				t.Fatalf("push command %s: viaControlPlane present %v (%s), want present and true", push, present, raw)
			}
		})
	}
}

// TestCompleteProcessingTurn_GenWithoutControlPlanePush_NoPushWarningNamed:
// no sandbox is served a write-capable repository credential (technical
// plan §30.4), so a live push to a gen whose agent cannot push through the
// control plane -- no ready advertised it, or only an earlier gen's did --
// is never sent: no push command, no delivery stamp, and one session
// warning naming the remedy, rebuild the sandbox image. A shadow session's
// push is suppressed as before and a session with no repo naming a branch
// pushes nothing: neither is told about the agent.
func TestCompleteProcessingTurn_GenWithoutControlPlanePush_NoPushWarningNamed(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)

	for i, tc := range []struct {
		name        string
		capableGen  int32
		live        bool
		branch      string
		wantWarning bool
	}{
		{name: "live, no ready advertised it", live: true, branch: "feature-x", wantWarning: true},
		{name: "live, an earlier gen advertised it", capableGen: 7, live: true, branch: "feature-x", wantWarning: true},
		{name: "shadow, no ready advertised it", branch: "feature-x"},
		{name: "live, no repo names a branch", live: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := completeTurnOnGen(ctx, t, pool, 10+i, tc.capableGen, tc.live, tc.branch)
			if got := done.pushes(); len(got) != 0 {
				t.Fatalf("push commands %s sent, want none", got)
			}
			var delivering bool
			if err := pool.QueryRow(ctx, `SELECT pr_delivery_started_at IS NOT NULL FROM sandboxes WHERE session_id = $1`, done.sessionID).Scan(&delivering); err != nil {
				t.Fatalf("read the delivery stamp: %v", err)
			}
			if delivering {
				t.Fatal("a delivery was stamped for a push that is never sent")
			}
			want := 0
			if tc.wantWarning {
				want = 1
			}
			if n := countRows(ctx, t, pool, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning'
				AND payload::text LIKE '%push was not sent%' AND payload::text LIKE '%through the control plane%' AND payload::text LIKE '%Rebuild the sandbox image%'`, done.sessionID); n != want {
				t.Fatalf("%d warnings naming the agent and the remedy, want %d", n, want)
			}
		})
	}
}
