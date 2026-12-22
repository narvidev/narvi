package outboxworker

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
)

// TestOutboxChannels_EveryDeclaredKind: every kind ports/notifier.go
// declares names one of the recorded channels, and none reads unknown.
func TestOutboxChannels_EveryDeclaredKind(t *testing.T) {
	t.Parallel()

	declared := notificationKindsDeclaredInSource(t)
	for _, d := range declared {
		if got := channelOf(d.value); got == channelUnknown || !slices.Contains(outboxChannels, got) {
			t.Errorf("kind %q has channel %q: name its channel in notificationKindChannel", d.value, got)
		}
	}
	if len(notificationKindChannel) != len(declared) {
		t.Errorf("the table names %d kinds, ports declares %d", len(notificationKindChannel), len(declared))
	}
	if got := channelOf("a_later_kind"); got != channelUnknown {
		t.Errorf("a kind this release does not declare has channel %q, want %q", got, channelUnknown)
	}
}

// TestOutboxByChannel: each gauge reads every channel at every tick, its
// own rows alone, zero for one with none.
func TestOutboxByChannel(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	row := func(kind ports.NotificationKind, age time.Duration) sqlcgen.Outbox {
		return sqlcgen.Outbox{Kind: string(kind), CreatedAt: pgtype.Timestamptz{Time: now.Add(-age), Valid: true}}
	}
	lag := lagByChannel([]sqlcgen.Outbox{
		row(ports.NotificationKindSlack, time.Minute), row(ports.NotificationKindSlackDigest, time.Hour),
		row(ports.NotificationKindGitHubVerdict, 2*time.Minute), row(ports.NotificationKindLinear, 3*time.Hour),
	}, map[string]bool{string(ports.NotificationKindLinear): true}, now)
	backlog := backlogByChannel(map[string]int64{
		string(ports.NotificationKindSlack): 2, string(ports.NotificationKindSlackDigest): 3, string(ports.NotificationKindBlobDelete): 1, "a_later_kind": 4,
	})
	wantLag := map[string]int64{"slack": 3600, "github": 120, "linear": 0, "rwx": 0, "storage": 0, "unknown": 0}
	wantBacklog := map[string]int64{"slack": 5, "github": 0, "linear": 0, "rwx": 0, "storage": 1, "unknown": 4}
	for name, tc := range map[string]struct{ got, want map[string]int64 }{"lag": {lag, wantLag}, "backlog": {backlog, wantBacklog}} {
		if len(tc.got) != len(tc.want) {
			t.Errorf("%s reads %d channels, want all %d at every tick", name, len(tc.got), len(tc.want))
		}
		for channel, want := range tc.want {
			if got, ok := tc.got[channel]; !ok || got != want {
				t.Errorf("%s of %s = %d (recorded %v), want %d", name, channel, got, ok, want)
			}
		}
	}
}
