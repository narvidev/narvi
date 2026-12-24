//go:build integration

package postgres_test

import (
	"context"
	"testing"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
)

// TestRelease_OnACancelledRequest: a claim is given back even when the
// request that won it is cancelled, by a provider that hung up.
func TestRelease_OnACancelledRequest(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	deliveries, agentSessions := narvipg.NewWebhookDeliveryStore(pool), narvipg.NewLinearAgentSessionStore(pool)

	for name, store := range map[string]struct {
		claim   func(context.Context) (bool, error)
		release func(context.Context) error
	}{
		"a webhook delivery": {
			func(ctx context.Context) (bool, error) {
				row, err := deliveries.Claim(ctx, "slack", "Ev-cancelled")
				return row.Inserted, err
			},
			func(ctx context.Context) error { return deliveries.Release(ctx, "slack", "Ev-cancelled") },
		},
		"a Linear agent session": {
			func(ctx context.Context) (bool, error) {
				row, err := agentSessions.Claim(ctx, "agent-session-cancelled", "org")
				return row.Inserted, err
			},
			func(ctx context.Context) error { return agentSessions.Release(ctx, "agent-session-cancelled") },
		},
	} {
		t.Run(name, func(t *testing.T) {
			request, cancel := context.WithCancel(ctx)
			if won, err := store.claim(request); err != nil || !won {
				t.Fatalf("first claim: won %v, %v", won, err)
			}
			cancel()
			if err := store.release(request); err != nil {
				t.Fatalf("release: %v", err)
			}
			if won, err := store.claim(ctx); err != nil || !won {
				t.Fatalf("claim after the release: won %v, %v, want it won again", won, err)
			}
		})
	}
}
