//go:build integration

package outboxworker_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/outboxworker"
	"github.com/narvidev/narvi/internal/app/ports"
	domainoutbox "github.com/narvidev/narvi/internal/domain/outbox"
	"github.com/narvidev/narvi/internal/domain/platformswitch"
	"github.com/narvidev/narvi/internal/platform"
)

// This file pins technical plan §40.2's amendment at the outbox: a row
// whose surface's platform switch is off at runtime is held as the freeze
// holds its kinds -- pending, its attempt given back, due again after the
// recheck interval, never dead-lettered however many ticks pass -- in a
// lane of its own and out of the lag gauge, and delivers once the switch
// is cleared; a row born in shadow is never held.

// turnSwitchOff turns s off at runtime on pool, as the administrator's
// route does, and clears it when the test ends if it is still off.
func turnSwitchOff(t *testing.T, pool *pgxpool.Pool, s platformswitch.Switch) {
	t.Helper()
	settings := narvipg.NewPlatformSettingsStore(pool)
	if _, err := settings.TurnSwitchOff(context.Background(), string(s), pgtype.UUID{}, "an incident: quiet this surface"); err != nil {
		t.Fatalf("turn %s off: %v", s, err)
	}
	t.Cleanup(func() { _, _ = settings.ClearSwitch(context.Background(), string(s)) })
}

func clearSwitch(t *testing.T, pool *pgxpool.Pool, s platformswitch.Switch) {
	t.Helper()
	if _, err := narvipg.NewPlatformSettingsStore(pool).ClearSwitch(context.Background(), string(s)); err != nil {
		t.Fatalf("clear %s: %v", s, err)
	}
}

// assertHeldBySwitch checks a row a switch held: still pending, attempts
// back at wantAttempts, last_error naming the switch, due again the
// recheck interval from the tick, never delivered or dead-lettered.
func assertHeldBySwitch(ctx context.Context, t *testing.T, pool *pgxpool.Pool, id pgtype.UUID, tickAt time.Time, wantAttempts int32, s platformswitch.Switch) {
	t.Helper()
	row, err := narvipg.NewOutboxStore(pool, false).Get(ctx, id)
	if err != nil {
		t.Fatalf("get outbox row: %v", err)
	}
	if row.Status != sqlcgen.OutboxStatusPending || row.DeliveredToLedger || row.DeliveredAt.Valid {
		t.Fatalf("row status %s, delivered to ledger %v, delivered at %v; want pending and undelivered", row.Status, row.DeliveredToLedger, row.DeliveredAt)
	}
	if row.Attempts != wantAttempts {
		t.Errorf("attempts = %d, want %d: a held delivery is not a counted attempt", row.Attempts, wantAttempts)
	}
	if wantPrefix := "skipped (platform switch " + string(s) + " off): "; row.LastError == nil || !strings.HasPrefix(*row.LastError, wantPrefix) || !strings.HasSuffix(*row.LastError, "attempt not counted") {
		t.Errorf("last_error = %v, want it to start with %q", row.LastError, wantPrefix)
	}
	recheck := platform.DefaultTimeouts().AutonomyFreezeRecheckInterval
	if due := row.NextAttemptAt.Time; due.Before(tickAt.Add(recheck)) || due.After(time.Now().Add(recheck)) {
		t.Errorf("next_attempt_at = %v, want the recheck interval (%v) after the tick at %v", due, recheck, tickAt)
	}
}

// TestOutbox_SwitchOff_HeldNeverDeadLetteredThenDelivered: a Slack row due
// while Slack ingress is off at runtime keeps its attempts, is due again
// after the recheck interval, survives more ticks than MaxAttempts without
// being dead-lettered, and is delivered exactly once after the clear. A
// GitHub row (GitHub outbound, written by hand: it cannot be turned off
// through the API yet) is held likewise.
func TestOutbox_SwitchOff_HeldNeverDeadLetteredThenDelivered(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		kind ports.NotificationKind
		s    platformswitch.Switch
	}{
		{name: "slack row, slack ingress off", kind: ports.NotificationKindSlack, s: platformswitch.IngressSlack},
		{name: "linear row, linear ingress off", kind: ports.NotificationKindLinearProgress, s: platformswitch.IngressLinear},
		{name: "github row, github outbound off", kind: ports.NotificationKindGitHub, s: platformswitch.OutboundGitHub},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := newTestPool(t)
			store := narvipg.NewOutboxStore(pool, false)
			notifier := &fakeNotifier{}
			builder, err := outboxworker.NewBuilder(store, pool, map[ports.NotificationKind]ports.Notifier{tc.kind: notifier}, platform.DefaultTimeouts(), &platform.ShutdownState{})
			if err != nil {
				t.Fatalf("NewBuilder: %v", err)
			}
			row := seedOutboxEntry(ctx, t, store, string(tc.kind), map[string]any{"text": "hi"})
			turnSwitchOff(t, pool, tc.s)

			for tick := 0; tick < domainoutbox.MaxAttempts+2; tick++ {
				makeDue(t, pool, row.ID)
				tickAt := time.Now()
				if err := builder.PumpOnce(ctx); err != nil {
					t.Fatalf("PumpOnce %d: %v", tick, err)
				}
				assertHeldBySwitch(ctx, t, pool, row.ID, tickAt, 0, tc.s)
			}
			if got := notifier.deliverCount(); got != 0 {
				t.Fatalf("deliveries while off = %d, want 0", got)
			}

			clearSwitch(t, pool, tc.s)
			makeDue(t, pool, row.ID)
			if err := builder.PumpOnce(ctx); err != nil {
				t.Fatalf("PumpOnce after the clear: %v", err)
			}
			if err := builder.PumpOnce(ctx); err != nil {
				t.Fatalf("second PumpOnce after the clear: %v", err)
			}
			got, err := store.Get(ctx, row.ID)
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			if notifier.deliverCount() != 1 || got.Status != sqlcgen.OutboxStatusDelivered || got.Attempts != 1 {
				t.Fatalf("after the clear: %d deliveries, status %s, attempts %d; want delivered once on its one counted attempt", notifier.deliverCount(), got.Status, got.Attempts)
			}
		})
	}
}

// TestOutbox_SwitchOff_ImpliedAndUnreadable: GitHub ingress off holds no
// GitHub row (only outbound does), and a store that cannot be read holds
// every switched row while blob deletion, gated by no switch, delivers.
func TestOutbox_SwitchOff_ImpliedAndUnreadable(t *testing.T) {
	ctx := context.Background()
	t.Run("github ingress off holds no github row", func(t *testing.T) {
		pool := newTestPool(t)
		store := narvipg.NewOutboxStore(pool, false)
		notifier := &fakeNotifier{}
		builder, err := outboxworker.NewBuilder(store, pool, map[ports.NotificationKind]ports.Notifier{ports.NotificationKindGitHub: notifier}, platform.DefaultTimeouts(), &platform.ShutdownState{})
		if err != nil {
			t.Fatalf("NewBuilder: %v", err)
		}
		seedOutboxEntry(ctx, t, store, string(ports.NotificationKindGitHub), map[string]any{"text": "hi"})
		turnSwitchOff(t, pool, platformswitch.IngressGitHub)
		if err := builder.PumpOnce(ctx); err != nil {
			t.Fatalf("PumpOnce: %v", err)
		}
		if got := notifier.deliverCount(); got != 1 {
			t.Fatalf("GitHub deliveries with GitHub ingress off = %d, want 1: ingress does not gate outbound", got)
		}
	})
	t.Run("store unreadable", func(t *testing.T) {
		pool := newTestPool(t)
		store := narvipg.NewOutboxStore(pool, false)
		slackNotifier, blobNotifier := &fakeNotifier{}, &fakeNotifier{}
		builder, err := outboxworker.NewBuilder(store, pool, map[ports.NotificationKind]ports.Notifier{
			ports.NotificationKindSlack:      slackNotifier,
			ports.NotificationKindBlobDelete: blobNotifier,
		}, platform.DefaultTimeouts(), &platform.ShutdownState{})
		if err != nil {
			t.Fatalf("NewBuilder: %v", err)
		}
		slack := seedOutboxEntry(ctx, t, store, string(ports.NotificationKindSlack), map[string]any{"text": "hi"})
		seedOutboxEntry(ctx, t, store, string(ports.NotificationKindBlobDelete), map[string]any{"key": "k"})
		if _, err := pool.Exec(ctx, `ALTER TABLE platform_switch_off RENAME TO platform_switch_off_unreadable`); err != nil {
			t.Fatalf("make the switches unreadable: %v", err)
		}
		t.Cleanup(func() {
			if _, err := pool.Exec(context.Background(), `ALTER TABLE platform_switch_off_unreadable RENAME TO platform_switch_off`); err != nil {
				t.Errorf("restore platform_switch_off: %v", err)
			}
		})
		tickAt := time.Now()
		if err := builder.PumpOnce(ctx); err != nil {
			t.Fatalf("PumpOnce: %v", err)
		}
		if slackNotifier.deliverCount() != 0 || blobNotifier.deliverCount() != 1 {
			t.Fatalf("deliveries with the switches unreadable: Slack %d, blob %d; want 0 and 1", slackNotifier.deliverCount(), blobNotifier.deliverCount())
		}
		assertHeldBySwitch(ctx, t, pool, slack.ID, tickAt, 0, platformswitch.IngressSlack)
	})
}

// TestOutbox_SwitchOff_HeldRowsLeftOutOfLagAndNeverStarve: twenty-five
// held Slack rows due ahead of a GitHub row would take a whole batch in the
// one oldest-due-first order; with Slack ingress off they are claimed in a
// lane of their own, the GitHub row is delivered on the same tick, and
// outbox_lag_seconds reads the GitHub row's age, not the held rows'.
func TestOutbox_SwitchOff_HeldRowsLeftOutOfLagAndNeverStarve(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	store := narvipg.NewOutboxStore(pool, false)
	const heldRows = 25
	for i := 0; i < heldRows; i++ {
		seedOutboxEntry(ctx, t, store, string(ports.NotificationKindSlack), map[string]any{"text": "held"})
	}
	if _, err := pool.Exec(ctx, `UPDATE outbox SET next_attempt_at = now() - interval '1 hour', created_at = now() - interval '2 hours' WHERE kind = $1`, string(ports.NotificationKindSlack)); err != nil {
		t.Fatalf("age the held rows: %v", err)
	}
	github := seedOutboxEntry(ctx, t, store, string(ports.NotificationKindGitHub), map[string]any{"text": "hi"})
	if _, err := pool.Exec(ctx, `UPDATE outbox SET next_attempt_at = now() - interval '1 minute', created_at = now() - interval '30 minutes' WHERE id = $1`, github.ID); err != nil {
		t.Fatalf("age the GitHub row: %v", err)
	}
	slackNotifier, githubNotifier := &fakeNotifier{}, &fakeNotifier{}
	builder, err := outboxworker.NewBuilder(store, pool, map[ports.NotificationKind]ports.Notifier{
		ports.NotificationKindSlack:  slackNotifier,
		ports.NotificationKindGitHub: githubNotifier,
	}, platform.DefaultTimeouts(), &platform.ShutdownState{})
	if err != nil {
		t.Fatalf("NewBuilder: %v", err)
	}
	turnSwitchOff(t, pool, platformswitch.IngressSlack)

	if err := builder.PumpOnce(ctx); err != nil {
		t.Fatalf("PumpOnce: %v", err)
	}
	if githubNotifier.deliverCount() != 1 || slackNotifier.deliverCount() != 0 {
		t.Fatalf("deliveries: GitHub %d, Slack %d; want 1 and 0", githubNotifier.deliverCount(), slackNotifier.deliverCount())
	}
	lag, found := readInt64Gauge(ctx, t, otelReader, "outbox_lag_seconds")
	if !found || lag < 29*60 || lag >= 60*60 {
		t.Fatalf("outbox_lag_seconds = %d (found %v), want the GitHub row's age, about 30 minutes: held rows are left out", lag, found)
	}
	var held, pending int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE last_error LIKE 'skipped (platform switch ingress_slack off): %' AND attempts = 0), count(*) FILTER (WHERE status = 'pending')
		FROM outbox WHERE kind = $1`, string(ports.NotificationKindSlack)).Scan(&held, &pending); err != nil {
		t.Fatalf("count held rows: %v", err)
	}
	if held != 20 || pending != heldRows {
		t.Fatalf("held rows = %d of %d pending, want a lane of 20 held, every row still pending", held, pending)
	}
}

// TestOutbox_SwitchOff_ShadowBornRowNotHeld: a row born in shadow reaches
// no surface -- its delivery only marks the suppression ledger -- so a
// switch never holds it, and the switch is read before the shadow check
// only for a born-live row.
func TestOutbox_SwitchOff_ShadowBornRowNotHeld(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	store := narvipg.NewOutboxStore(pool, false)
	notifier := &fakeNotifier{}
	builder, err := outboxworker.NewBuilder(store, pool, map[ports.NotificationKind]ports.Notifier{ports.NotificationKindSlack: notifier}, platform.DefaultTimeouts(), &platform.ShutdownState{})
	if err != nil {
		t.Fatalf("NewBuilder: %v", err)
	}
	shadow := seedOutboxEntry(ctx, t, store, string(ports.NotificationKindSlack), map[string]any{"text": "born in shadow"})
	if _, err := pool.Exec(ctx, `UPDATE outbox SET suppressed_in_shadow = true WHERE id = $1`, shadow.ID); err != nil {
		t.Fatalf("stamp the row born in shadow: %v", err)
	}
	live := seedOutboxEntry(ctx, t, store, string(ports.NotificationKindSlack), map[string]any{"text": "born live"})
	turnSwitchOff(t, pool, platformswitch.IngressSlack)

	tickAt := time.Now()
	if err := builder.PumpOnce(ctx); err != nil {
		t.Fatalf("PumpOnce: %v", err)
	}
	got, err := store.Get(ctx, shadow.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !got.DeliveredToLedger || got.Status != sqlcgen.OutboxStatusDelivered {
		t.Fatalf("row born in shadow: status %s, delivered to ledger %v; want resolved into the ledger, not held", got.Status, got.DeliveredToLedger)
	}
	if notifier.deliverCount() != 0 {
		t.Fatalf("deliveries = %d, want 0: neither row reaches Slack", notifier.deliverCount())
	}
	assertHeldBySwitch(ctx, t, pool, live.ID, tickAt, 0, platformswitch.IngressSlack)
}

// TestOutbox_SwitchAndFreeze_HeldOnceInTheSwitchLane: a sentinel auto-fix
// row, which the freeze holds, is held once, by GitHub outbound's switch,
// when both hold it: the switch is read first.
func TestOutbox_SwitchAndFreeze_HeldOnceInTheSwitchLane(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	store := narvipg.NewOutboxStore(pool, false)
	notifier := &fakeNotifier{}
	builder, err := outboxworker.NewBuilder(store, pool, map[ports.NotificationKind]ports.Notifier{ports.NotificationKindSentinelAutoFix: notifier}, platform.DefaultTimeouts(), &platform.ShutdownState{})
	if err != nil {
		t.Fatalf("NewBuilder: %v", err)
	}
	row := seedOutboxEntry(ctx, t, store, string(ports.NotificationKindSentinelAutoFix), map[string]any{"sentinel_fix_id": "held"})
	freezeAutonomy(t, pool)
	turnSwitchOff(t, pool, platformswitch.OutboundGitHub)

	tickAt := time.Now()
	if err := builder.PumpOnce(ctx); err != nil {
		t.Fatalf("PumpOnce: %v", err)
	}
	assertHeldBySwitch(ctx, t, pool, row.ID, tickAt, 0, platformswitch.OutboundGitHub)

	// The switch cleared, the freeze still holds it, with its own reason.
	clearSwitch(t, pool, platformswitch.OutboundGitHub)
	makeDue(t, pool, row.ID)
	tickAt = time.Now()
	if err := builder.PumpOnce(ctx); err != nil {
		t.Fatalf("PumpOnce after the clear: %v", err)
	}
	assertHeldByTheFreeze(ctx, t, pool, row.ID, tickAt, 0, 0, "frozen")
	if notifier.deliverCount() != 0 {
		t.Fatalf("deliveries = %d, want 0 while either holds", notifier.deliverCount())
	}
}
