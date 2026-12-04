//go:build integration

package sessionactor

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/platform"
)

// TestSendPushBestEffort_ViaControlPlaneOnlyForCapableGen pins technical
// plan §30.4's push routing: a completed turn's push command sets
// viaControlPlane exactly when the gen's ready advertised
// capabilities.controlPlanePush (sandboxes.control_plane_push_gen equal to
// the live gen), read in the transaction that completed the turn, and
// carries no key at all otherwise, so an agent that predates it pushes to
// the repo's own remote as before. A value an earlier gen recorded is not
// this gen's.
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
		{name: "no ready advertised it", capableGen: 0, want: false},
		{name: "an earlier gen advertised it", capableGen: 7, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repoFullName := fmt.Sprintf("acme/control-plane-push-%d-%d", i, time.Now().UnixNano())
			sessionID := createTestSessionWithRepos(ctx, t, pool, pgtype.UUID{}, "repo", "https://github.com/"+repoFullName+".git", "feature-x")
			if _, err := narvipg.NewRepoSettingsStore(pool).UpsertLiveEgressEnabled(ctx, repoFullName, true); err != nil {
				t.Fatalf("promote repo to live egress: %v", err)
			}
			if _, err := narvipg.NewSandboxStore(pool).Create(ctx, sessionID); err != nil {
				t.Fatalf("create sandbox: %v", err)
			}
			if tc.capableGen != 0 {
				if _, err := pool.Exec(ctx, `UPDATE sandboxes SET control_plane_push_gen = $2 WHERE session_id = $1`, sessionID, tc.capableGen); err != nil {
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
			var push json.RawMessage
			waitUntil(t, 5*time.Second, func() bool {
				commander.mu.Lock()
				defer commander.mu.Unlock()
				for _, p := range commander.payloads {
					var env struct {
						Type string `json:"type"`
					}
					if json.Unmarshal(p, &env) == nil && env.Type == "push" {
						push = p
						return true
					}
				}
				return false
			})
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(push, &keys); err != nil {
				t.Fatalf("decode the push command: %v", err)
			}
			raw, present := keys["viaControlPlane"]
			if present != tc.want || (present && string(raw) != "true") {
				t.Fatalf("push command %s: viaControlPlane present %v (%s), want present and true: %v", push, present, raw, tc.want)
			}
		})
	}
}
