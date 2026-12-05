//go:build integration

// Integration tests for PlatformSettingsStore's platform switch queries
// (technical plan §40.2's amendment, migrations/000183): the runtime offs
// every gate reads, and the administrator's off and clear.
package postgres_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// TestPlatformSettingsStore_SwitchOffAndClear pins the switch queries:
// nothing off as migrated; an off records who, when and why; a second off
// matches nothing and keeps the first; the read sees each committed
// change; a clear returns what it cleared, with its duration on the
// database's clock, and a second clear matches nothing; the table refuses
// an unknown switch and a reason out of bounds; a deleted administrator
// leaves the off in place with no one on record.
func TestPlatformSettingsStore_SwitchOffAndClear(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	store := narvipg.NewPlatformSettingsStore(pool)
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM platform_switch_off`) })

	if names, err := store.PlatformSwitchOffs(ctx); err != nil || len(names) != 0 {
		t.Fatalf("PlatformSwitchOffs as migrated = (%v, %v), want none", names, err)
	}
	admin, err := narvipg.NewUserStore(pool).Create(ctx, sqlcgen.CreateUserParams{PrimaryEmail: "switcher@example.com", DisplayName: "The Switcher", Role: sqlcgen.UserRoleAdmin})
	if err != nil {
		t.Fatalf("create the admin: %v", err)
	}

	first, err := store.TurnSwitchOff(ctx, "ingress_slack", admin.ID, "a webhook storm")
	if err != nil {
		t.Fatalf("TurnSwitchOff: %v", err)
	}
	if first.Switch != "ingress_slack" || !first.TurnedOffAt.Valid || first.TurnedOffBy != admin.ID || first.Reason != "a webhook storm" {
		t.Fatalf("TurnSwitchOff returned %+v, want the off by the admin, now, with the reason", first)
	}
	if _, err := store.TurnSwitchOff(ctx, "ingress_slack", pgtype.UUID{}, "a second off"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("a second TurnSwitchOff = %v, want pgx.ErrNoRows", err)
	}
	if _, err := store.TurnSwitchOff(ctx, "mcp", pgtype.UUID{}, "by hand"); err != nil {
		t.Fatalf("TurnSwitchOff with no user: %v", err)
	}
	if names, err := store.PlatformSwitchOffs(ctx); err != nil || !slices.Equal(names, []string{"ingress_slack", "mcp"}) {
		t.Fatalf("PlatformSwitchOffs = (%v, %v), want ingress_slack and mcp", names, err)
	}
	rows, err := store.GetPlatformSwitchOffs(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatalf("GetPlatformSwitchOffs = (%v, %v), want two rows", rows, err)
	}
	if rows[0].Switch != "ingress_slack" || rows[0].Reason != "a webhook storm" || !rows[0].TurnedOffAt.Time.Equal(first.TurnedOffAt.Time) ||
		rows[0].TurnedOffByDisplayName == nil || *rows[0].TurnedOffByDisplayName != "The Switcher" {
		t.Fatalf("the Slack off after a second off = %+v, want the first kept, with its administrator's name", rows[0])
	}
	if rows[1].Switch != "mcp" || rows[1].TurnedOffBy.Valid || rows[1].TurnedOffByDisplayName != nil {
		t.Fatalf("the MCP off = %+v, want no one on record", rows[1])
	}

	// The table's own checks.
	for _, tc := range []struct {
		name, sw, reason, constraint string
	}{
		{"an unknown switch", "ingress_teams", "why", "platform_switch_off_known"},
		{"a mistyped case", "MCP", "why", "platform_switch_off_known"},
		{"an empty reason", "mcp_dcr", "", "platform_switch_off_reason"},
		{"a blank reason", "mcp_dcr", "   ", "platform_switch_off_reason"},
		{"a 501-character reason", "mcp_dcr", strings.Repeat("x", 501), "platform_switch_off_reason"},
	} {
		if _, err := store.TurnSwitchOff(ctx, tc.sw, pgtype.UUID{}, tc.reason); err == nil || !strings.Contains(err.Error(), tc.constraint) {
			t.Errorf("%s: TurnSwitchOff = %v, want %s to refuse it", tc.name, err, tc.constraint)
		}
	}
	if _, err := store.TurnSwitchOff(ctx, "mcp_dcr", pgtype.UUID{}, strings.Repeat("y", 500)); err != nil {
		t.Errorf("a 500-character reason: %v", err)
	}

	// The administrator deleted: the off stays, with no one on record.
	if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, admin.ID); err != nil {
		t.Fatalf("delete the admin: %v", err)
	}
	cleared, err := store.ClearSwitch(ctx, "ingress_slack")
	if err != nil {
		t.Fatalf("ClearSwitch: %v", err)
	}
	if cleared.TurnedOffBy.Valid || cleared.Reason != "a webhook storm" || !cleared.TurnedOffAt.Time.Equal(first.TurnedOffAt.Time) || cleared.OffSeconds < 0 {
		t.Fatalf("ClearSwitch returned %+v, want the off with no one on record and a non-negative duration", cleared)
	}
	if _, err := store.ClearSwitch(ctx, "ingress_slack"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("a second ClearSwitch = %v, want pgx.ErrNoRows", err)
	}
	if names, err := store.PlatformSwitchOffs(ctx); err != nil || slices.Contains(names, "ingress_slack") {
		t.Fatalf("PlatformSwitchOffs after the clear = (%v, %v), want no Slack ingress", names, err)
	}
}
