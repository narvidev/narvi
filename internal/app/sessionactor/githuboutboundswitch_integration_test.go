//go:build integration

package sessionactor

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/platformswitch"
	domainplatformswitch "github.com/narvidev/narvi/internal/domain/platformswitch"
	domainreviewtriage "github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/platform"
)

// TestReviewRetriggerDebounceTimer_GitHubOutboundOffAtRuntime_NoRead
// proves a Registry hands RegistryOptions.Switches to the actors it
// hydrates: with GitHub outbound off at runtime (technical plan §40.2's
// amendment), a real actor's automatic re-review makes no pull request
// read as the bot and creates no turn, as with GitHub outbound off in the
// environment.
func TestReviewRetriggerDebounceTimer_GitHubOutboundOffAtRuntime_NoRead(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	f := newAutoRetriggerFixture(ctx, t, pool)
	if _, err := f.repoSettings.UpsertAutoRetriggerReviewToggle(ctx, f.repoFullName, true); err != nil {
		t.Fatalf("enable auto-retrigger-review: %v", err)
	}
	f.setPendingHeadSHA(ctx, t, "sha-pending-outbound-off")
	f.armDebounceTimer(ctx, t)

	settings := narvipg.NewPlatformSettingsStore(pool)
	if _, err := settings.TurnSwitchOff(ctx, string(domainplatformswitch.OutboundGitHub), pgtype.UUID{}, "an incident: quiet GitHub"); err != nil {
		t.Fatalf("turn GitHub outbound off: %v", err)
	}
	t.Cleanup(func() { _, _ = settings.ClearSwitch(context.Background(), string(domainplatformswitch.OutboundGitHub)) })
	switches, err := platformswitch.NewReader(pool)
	if err != nil {
		t.Fatalf("platformswitch.NewReader: %v", err)
	}

	diffFetcher := &fakeReviewDiffFetcher{nextHeadSHA: "sha-live-head"}
	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "", nil, nil, "", nil, false,
		RegistryOptions{
			ReviewDiffFetcher: diffFetcher, GitHubBotHandle: "narvi-bot", GitHubOutbound: platform.MustNewGitHubOutboundConfig("test-token"),
			Switches: switches, ReviewSizeExclusions: domainreviewtriage.DefaultSizeExclusions(),
		})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	fireDebounceTimer(ctx, t, r, f)

	diffFetcher.mu.Lock()
	reads := diffFetcher.getPRCalls
	diffFetcher.mu.Unlock()
	if reads != 0 {
		t.Errorf("pull request reads as the bot = %d, want 0 with GitHub outbound off at runtime", reads)
	}
	turns, err := f.turns.ListForSession(ctx, f.sessionID)
	if err != nil {
		t.Fatalf("list turns: %v", err)
	}
	if len(turns) != 0 {
		t.Errorf("turns created = %d, want 0: with no live head the automatic re-review declines", len(turns))
	}
}
