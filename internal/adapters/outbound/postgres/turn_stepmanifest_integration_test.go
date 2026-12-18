//go:build integration

package postgres_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
)

func stepManifest(stepID, lane string, index int) decisiontrace.Manifest {
	return decisiontrace.Manifest{
		StepID: stepID, Lane: lane, Index: index, Capture: decisiontrace.CaptureRecorded, Segmented: true, Rebased: index == 1,
		Entered:  []decisiontrace.Unit{{Ordinal: index, Kind: decisiontrace.KindFile, Origin: "docs/adr/0001.md", Repo: "app", Version: strings.Repeat("a", 40)}},
		Decision: decisiontrace.Decision{Actions: []decisiontrace.Action{{Class: decisiontrace.ClassRead, Path: "docs/adr/0001.md"}}},
		Response: decisiontrace.Response{Model: "provider/model-1", Effort: "high"},
	}
}

// TestTurnStore_RecordStepManifest_OnTheProcessingTurnOnce holds §25.15's
// key and attribution for a step's manifest (technical plan §52.3): it lands
// on the turn processing when it is recorded, once per (session, step); a
// replay records nothing, even one landing after the turn boundary under
// another processing turn, and with no turn processing nothing is
// recorded.
func TestTurnStore_RecordStepManifest_OnTheProcessingTurnOnce(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	turns := narvipg.NewTurnStore(pool)

	first, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusProcessing})
	if err != nil {
		t.Fatalf("create first turn: %v", err)
	}
	m := stepManifest("m1.main.1.s", "", 1)
	record := func(m decisiontrace.Manifest) int64 {
		t.Helper()
		n, err := turns.RecordStepManifest(ctx, sessionID, m, "0123456789abcdef")
		if err != nil {
			t.Fatalf("record %s: %v", m.StepID, err)
		}
		return n
	}
	tests := []struct {
		name string
		do   func() int64
		want int64
	}{
		{"the first delivery", func() int64 { return record(m) }, 1},
		{"a replay", func() int64 { return record(m) }, 0},
		{"a replay after the turn boundary", func() int64 {
			if _, err := pool.Exec(ctx, `UPDATE turns SET status = 'completed' WHERE id = $1`, first.ID); err != nil {
				t.Fatalf("terminalize: %v", err)
			}
			if _, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusProcessing}); err != nil {
				t.Fatalf("create second turn: %v", err)
			}
			return record(m)
		}, 0},
		{"no turn processing", func() int64 {
			if _, err := pool.Exec(ctx, `UPDATE turns SET status = 'completed' WHERE session_id = $1`, sessionID); err != nil {
				t.Fatalf("terminalize: %v", err)
			}
			return record(stepManifest("m2.main.1.s", "", 1))
		}, 0},
	}
	for _, tt := range tests {
		if got := tt.do(); got != tt.want {
			t.Errorf("%s recorded %d rows, want %d", tt.name, got, tt.want)
		}
	}

	rows, err := turns.ListStepManifests(ctx, sessionID, first.ID, 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("the first turn holds %d manifests, want 1", len(rows))
	}
	row := rows[0]
	var units []decisiontrace.Unit
	var actions []decisiontrace.Action
	if err := json.Unmarshal(row.Entered, &units); err != nil {
		t.Fatalf("decode units: %v", err)
	}
	if err := json.Unmarshal(row.Decision, &actions); err != nil {
		t.Fatalf("decode decision: %v", err)
	}
	switch {
	case row.StepID != m.StepID || row.Lane != "" || row.StepIndex != 1 || row.Capture != "recorded" || !row.Rebased || !row.Segmented:
		t.Errorf("row = %+v", row)
	case len(units) != 1 || units[0].Origin != "docs/adr/0001.md" || units[0].Version != m.Entered[0].Version:
		t.Errorf("units = %+v", units)
	case len(actions) != 1 || actions[0].Class != decisiontrace.ClassRead:
		t.Errorf("decision = %+v", actions)
	case row.KeyID == nil || *row.KeyID != "0123456789abcdef" || row.ResponseModel == nil || *row.ResponseModel != "provider/model-1":
		t.Errorf("key id %v, model %v", row.KeyID, row.ResponseModel)
	case row.PayloadSha256 != nil || row.PayloadBytes != nil || row.StopReason != nil:
		t.Errorf("absent facts stored as values: %v %v %v", row.PayloadSha256, row.PayloadBytes, row.StopReason)
	}
}

// TestTurnStore_ListStepManifests_OrderAndScope reads a turn's steps main
// lane first, then each sub-task lane by id, each in step order, bounded,
// and a turn id read under another session reads nothing.
func TestTurnStore_ListStepManifests_OrderAndScope(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	other := createTestSession(ctx, t, pool)
	turns := narvipg.NewTurnStore(pool)
	turn, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusProcessing})
	if err != nil {
		t.Fatalf("create turn: %v", err)
	}
	for _, m := range []decisiontrace.Manifest{
		stepManifest("b.2", "sub_b", 2), stepManifest("main.2", "", 2), stepManifest("a.1", "sub_a", 1),
		stepManifest("main.1", "", 1), stepManifest("b.1", "sub_b", 1),
	} {
		if _, err := turns.RecordStepManifest(ctx, sessionID, m, ""); err != nil {
			t.Fatalf("record %s: %v", m.StepID, err)
		}
	}
	order := func(rows []sqlcgen.ListTurnStepManifestsRow) string {
		ids := make([]string, len(rows))
		for i, r := range rows {
			ids[i] = r.StepID
		}
		return strings.Join(ids, ",")
	}
	tests := []struct {
		name    string
		session [16]byte
		max     int32
		want    string
	}{
		{"main lane first, then lanes by id, in step order", sessionID.Bytes, 10, "main.1,main.2,a.1,b.1,b.2"},
		{"bounded", sessionID.Bytes, 3, "main.1,main.2,a.1"},
		{"another session reads nothing", other.Bytes, 10, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := sessionID
			s.Bytes = tt.session
			rows, err := turns.ListStepManifests(ctx, s, turn.ID, tt.max)
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			if got := order(rows); got != tt.want {
				t.Errorf("order = %q, want %q", got, tt.want)
			}
			for _, r := range rows {
				if r.KeyID != nil {
					t.Errorf("an unkeyed manifest stored key id %v", *r.KeyID)
				}
			}
		})
	}
}
