//go:build integration

package postgres_test

import (
	"context"
	"testing"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
)

// RecordSandboxReady records capabilities.controlPlanePush against the
// live gen (technical plan §30.4,
// migrations/000182_sandbox_control_plane_push_gen.up.sql), and unlike
// every other capability a later ready of the same gen that does not
// advertise it keeps it: a newer connection replaces an older one, and a
// ready that cleared it would put the gen back on its creator's
// credential. A new gen starts without it.

func TestRecordSandboxReady_ControlPlanePushStickyWithinGen(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	store := narvipg.NewSandboxStore(pool)
	if _, err := store.Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	for _, step := range []struct {
		name    string
		gen     int32
		capable bool
		want    *int32
	}{
		{name: "a ready without it", gen: 1, want: nil},
		{name: "another gen's ready with it", gen: 2, capable: true, want: nil},
		{name: "the live gen's ready with it", gen: 1, capable: true, want: ptrInt32(1)},
		{name: "a later ready of the gen without it keeps it", gen: 1, want: ptrInt32(1)},
		{name: "another gen's ready without it changes nothing", gen: 3, want: ptrInt32(1)},
		{name: "the gen's ready with it again", gen: 1, capable: true, want: ptrInt32(1)},
	} {
		if err := store.RecordReady(ctx, sessionID, step.gen, false, false, false, step.capable, nil); err != nil {
			t.Fatalf("%s: RecordReady: %v", step.name, err)
		}
		row, err := store.Get(ctx, sessionID)
		if err != nil {
			t.Fatalf("%s: get sandbox: %v", step.name, err)
		}
		if !equalInt32Ptr(row.ControlPlanePushGen, step.want) {
			t.Fatalf("%s: control_plane_push_gen = %v, want %v", step.name, derefInt32(row.ControlPlanePushGen), derefInt32(step.want))
		}
	}
}

func TestRecordSandboxReady_ControlPlanePushClearsOnNextGen(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	store := narvipg.NewSandboxStore(pool)
	if _, err := store.Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	if err := store.RecordReady(ctx, sessionID, 1, false, false, false, true, nil); err != nil {
		t.Fatalf("RecordReady: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE sandboxes SET gen = gen + 1 WHERE session_id = $1`, sessionID); err != nil {
		t.Fatalf("bump the gen: %v", err)
	}
	row, err := store.Get(ctx, sessionID)
	if err != nil {
		t.Fatalf("get sandbox: %v", err)
	}
	if row.ControlPlanePushGen == nil || *row.ControlPlanePushGen != 1 || row.Gen != 2 {
		t.Fatalf("after the gen bump: control_plane_push_gen %v, gen %d; want 1 left behind on gen 2", derefInt32(row.ControlPlanePushGen), row.Gen)
	}
	// The new gen's ready that does not advertise it clears the earlier
	// gen's value: it is not this gen's.
	if err := store.RecordReady(ctx, sessionID, 2, false, false, false, false, nil); err != nil {
		t.Fatalf("RecordReady gen 2: %v", err)
	}
	if row, err = store.Get(ctx, sessionID); err != nil {
		t.Fatalf("get sandbox: %v", err)
	}
	if row.ControlPlanePushGen != nil {
		t.Fatalf("control_plane_push_gen = %d after the new gen's ready without it, want NULL", *row.ControlPlanePushGen)
	}
	if err := store.RecordReady(ctx, sessionID, 2, false, false, false, true, nil); err != nil {
		t.Fatalf("RecordReady gen 2 capable: %v", err)
	}
	if row, err = store.Get(ctx, sessionID); err != nil {
		t.Fatalf("get sandbox: %v", err)
	}
	if !equalInt32Ptr(row.ControlPlanePushGen, ptrInt32(2)) {
		t.Fatalf("control_plane_push_gen = %v after the new gen's ready with it, want 2", derefInt32(row.ControlPlanePushGen))
	}
}
