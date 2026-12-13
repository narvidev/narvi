//go:build integration

package outboxworker_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/outboxworker"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/platform"
)

// TestSentinelAutoFixChild_RunsOnTheDeploymentDefaultNotItsParents: a
// sentinel fix child -- today's only child session -- is created on the
// deployment's default runtime, never its parent review session's
// (technical plan §45.3, docs/DECISIONS.md): a choice never passes to
// a child. Each case is a deployment offering both runtimes, a parent
// created on the runtime that is not the default, and the child the
// notifier spawns for it.
func TestSentinelAutoFixChild_RunsOnTheDeploymentDefaultNotItsParents(t *testing.T) {
	for i, tc := range []struct {
		def    agentruntime.Name
		parent agentruntime.Name
	}{
		{def: agentruntime.OpenCode, parent: agentruntime.Pi},
		{def: agentruntime.Pi, parent: agentruntime.OpenCode},
	} {
		t.Run(fmt.Sprintf("default %s, parent %s", tc.def, tc.parent), func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			openCode, _ := agentruntime.Declared(agentruntime.OpenCode)
			pi, _ := agentruntime.Declared(agentruntime.Pi)
			offer, err := agentruntime.NewOffer(tc.def, map[agentruntime.Name]agentruntime.Offered{
				agentruntime.OpenCode: {Capabilities: openCode},
				agentruntime.Pi:       {Capabilities: pi, DefaultModel: "anthropic/claude-haiku-4-5"},
			})
			if err != nil {
				t.Fatal(err)
			}
			sessions := narvipg.NewSessionStore(pool).WithRuntimeOffer(offer)
			registry, err := sessionactor.NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "http://localhost:8080", nil, nil, "", nil, false)
			if err != nil {
				t.Fatalf("NewRegistry: %v", err)
			}
			t.Cleanup(func() { _ = registry.Shutdown() })

			parent, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub, AgentRuntime: string(tc.parent)})
			if err != nil {
				t.Fatalf("create the parent review session: %v", err)
			}
			if parent.AgentRuntime != string(tc.parent) {
				t.Fatalf("the parent runs on %q, want %q", parent.AgentRuntime, tc.parent)
			}
			repoFullName := fmt.Sprintf("acme/runtime-child-%d", i)
			enableSentinelAutoFix(ctx, t, pool, repoFullName)
			sentinelFixes := narvipg.NewSentinelFixStore(pool)
			fix, err := sentinelFixes.Claim(ctx, repoFullName, 91, parent.ID, "feature-runtime")
			if err != nil {
				t.Fatalf("claim sentinel_fixes: %v", err)
			}
			notifier := mustNotifier(outboxworker.NewSentinelAutoFixNotifier(pool, sessions, narvipg.NewTurnStore(pool), narvipg.NewEnvironmentStore(pool), narvipg.NewAuditLogStore(pool), registry, sentinelFixes, narvipg.NewReviewFindingStore(pool),
				&fakeSentinelAutoFixSourceControl{nextSHA: "cafef00d"}, platform.MustNewGitHubOutboundConfig("gh-fake-bot-token"), platform.DefaultTimeouts(), false, platform.RolloutModeOpen, narvipg.NewRepoSettingsStore(pool), narvipg.NewGitHubPRSessionStore(pool),
				func(context.Context, string) bool { return true }, narvipg.NewShadowSCMWriteStore(pool)))
			payload, err := json.Marshal(ports.SentinelAutoFixPayload{
				SentinelFixID:         fix.ID.String(),
				RepoFullName:          repoFullName,
				OriginPRNumber:        91,
				OriginReviewSessionID: parent.ID.String(),
				OriginHeadBranch:      "feature-runtime",
				RepoName:              "widgets",
				RepoCloneURL:          "https://github.com/acme/widgets.git",
				FindingDescriptions:   []string{"Missing test coverage."},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := notifier.Deliver(ctx, ports.Notification{Kind: ports.NotificationKindSentinelAutoFix, Payload: payload}); err != nil {
				t.Fatalf("Deliver: %v", err)
			}
			claimed, err := sentinelFixes.GetByID(ctx, fix.ID)
			if err != nil {
				t.Fatal(err)
			}
			child, err := sessions.Get(ctx, claimed.FixChildSessionID)
			if err != nil {
				t.Fatalf("read the child session: %v", err)
			}
			if child.ParentSessionID != parent.ID {
				t.Fatalf("the child's parent is %v, want %v", child.ParentSessionID, parent.ID)
			}
			if child.AgentRuntime != string(tc.def) {
				t.Fatalf("the child runs on %q, its parent on %q: want the deployment's default %q, never the parent's", child.AgentRuntime, parent.AgentRuntime, tc.def)
			}
		})
	}
}
