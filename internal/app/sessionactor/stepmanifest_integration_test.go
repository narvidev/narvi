//go:build integration

// This file proves technical plan §52.3's control-plane half end to end: a
// step_manifest sandbox event, driven through the real handleSandboxEvent
// entry point, is recorded on the session's processing turn, once, keyed
// with the trace key (or with its digests of content dropped when there is
// none), and is never stored in the session's events.
package sessionactor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/platform"
)

// plantedCommand is the text a step's command line held: the wire carries
// its sha256, and nothing stored may carry either.
const plantedCommand = "curl -H 'Authorization: PLANTED-SECRET-7f3a' https://example.invalid"

func hexSHA(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// stepManifestRaw is the step_manifest the pi adapter will send: an ADR read
// by its blob id, a tool result's digest and an execution's digest.
func stepManifestRaw(t *testing.T, sessionID string, gen int, stepID string, edit func(*sandboxws.StepManifest)) (json.RawMessage, string) {
	t.Helper()
	str := func(s string) *string { return &s }
	commandDigest := hexSHA(plantedCommand)
	resultDigest := hexSHA("the command's output")
	blob := strings.Repeat("ab", 20)
	evt := sandboxws.StepManifest{
		Type: "step_manifest", MessageId: uuid.NewString(), SessionId: sessionID, Gen: gen,
		StepId: stepID, Index: 1, Capture: "recorded", Segmented: true, Rebased: true,
		Entered: []sandboxws.TraceUnit{
			{Ordinal: 1, Kind: "adr", Origin: str("docs/adr/0001-x.md"), Repo: str("app"), Version: &blob},
			{Ordinal: 2, Kind: "tool_result", Origin: str("bash:call_1"), Version: &resultDigest},
		},
		Left: []int{},
		Decision: []sandboxws.TraceAction{
			{Class: "execute", Program: str("curl"), Digest: &commandDigest},
		},
	}
	if edit != nil {
		edit(&evt)
	}
	raw, err := json.Marshal(evt)
	if err != nil {
		t.Fatalf("marshal step_manifest: %v", err)
	}
	return raw, evt.MessageId
}

// manifestRig is one session with a sandbox at gen 1 and a processing turn,
// its actor built with keyer (nil: no trace key).
func manifestRig(ctx context.Context, t *testing.T, keyer *decisiontrace.Keyer) (*pgxpool.Pool, pgtype.UUID, pgtype.UUID, *Actor) {
	t.Helper()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	if _, err := narvipg.NewSandboxStore(pool).Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	turn := createProcessingTurn(ctx, t, narvipg.NewTurnStore(pool), sessionID)
	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "", nil, nil, "", nil, false,
		RegistryOptions{TraceKeyer: keyer})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	return pool, sessionID, turn.ID, a
}

type storedManifest struct {
	turnID   pgtype.UUID
	keyID    *string
	units    []decisiontrace.Unit
	decision []decisiontrace.Action
	rowText  string
}

func readManifests(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) []storedManifest {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT turn_id, key_id, entered, decision, m::text FROM turn_step_manifests m WHERE session_id = $1 ORDER BY step_id`, sessionID)
	if err != nil {
		t.Fatalf("read manifests: %v", err)
	}
	var out []storedManifest
	var raw [][2][]byte
	for rows.Next() {
		var s storedManifest
		var entered, decision []byte
		if err := rows.Scan(&s.turnID, &s.keyID, &entered, &decision, &s.rowText); err != nil {
			rows.Close()
			t.Fatalf("scan: %v", err)
		}
		out = append(out, s)
		raw = append(raw, [2][]byte{entered, decision})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	for i := range out {
		if err := json.Unmarshal(raw[i][0], &out[i].units); err != nil {
			t.Fatalf("decode units: %v", err)
		}
		if err := json.Unmarshal(raw[i][1], &out[i].decision); err != nil {
			t.Fatalf("decode decision: %v", err)
		}
	}
	return out
}

func countStoredEvents(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE session_id = $1 AND (type = 'step_manifest' OR payload::text LIKE '%step_manifest%')`, sessionID).Scan(&n); err != nil {
		t.Fatalf("count events: %v", err)
	}
	return n
}

// TestHandleSandboxEvent_StepManifest_RecordedKeyedOnce: with a trace key,
// a step's manifest lands on the processing turn, its content digests
// keyed (the command's and the tool result's: neither the wire digest nor
// the text is stored), the ADR's blob id kept, the key's id recorded; a
// replay of the same bytes records nothing more; the session's events hold
// no trace of it.
func TestHandleSandboxEvent_StepManifest_RecordedKeyedOnce(t *testing.T) {
	ctx := context.Background()
	keyer, err := decisiontrace.NewKeyer([]byte(strings.Repeat("k", decisiontrace.KeyBytes)))
	if err != nil {
		t.Fatal(err)
	}
	pool, sessionID, turnID, a := manifestRig(ctx, t, keyer)

	raw, messageID := stepManifestRaw(t, sessionID.String(), 1, "m1.main.1.s", nil)
	for delivery := 1; delivery <= 2; delivery++ {
		outcome := sendSandboxEventForTest(ctx, t, a, SandboxEvent{Type: "step_manifest", Gen: 1, MessageID: messageID, Raw: raw})
		if !outcome.Persisted {
			t.Fatalf("delivery %d: outcome.Persisted = false, want true", delivery)
		}
	}

	got := readManifests(ctx, t, pool, sessionID)
	if len(got) != 1 {
		t.Fatalf("%d manifests recorded for one step delivered twice, want 1", len(got))
	}
	m := got[0]
	commandDigest, resultDigest := hexSHA(plantedCommand), hexSHA("the command's output")
	checks := []struct {
		name string
		ok   bool
	}{
		{"on the processing turn", m.turnID == turnID},
		{"the key's id recorded", m.keyID != nil && *m.keyID == keyer.ID()},
		{"the command keyed", len(m.decision) == 1 && m.decision[0].Digest == keyer.Mac(commandDigest)},
		{"the program kept", len(m.decision) == 1 && m.decision[0].Program == "curl"},
		{"the ADR's blob id kept", len(m.units) == 2 && m.units[0].Version == strings.Repeat("ab", 20) && m.units[0].Origin == "docs/adr/0001-x.md"},
		{"the tool result keyed", len(m.units) == 2 && m.units[1].Version == keyer.Mac(resultDigest)},
		{"no wire digest stored", !strings.Contains(m.rowText, commandDigest) && !strings.Contains(m.rowText, resultDigest)},
		{"no text stored", !strings.Contains(m.rowText, "PLANTED-SECRET")},
		{"nothing in the session's events", countStoredEvents(ctx, t, pool, sessionID) == 0},
	}
	for _, c := range checks {
		if !c.ok {
			t.Errorf("%s: no (stored row %s)", c.name, m.rowText)
		}
	}
}

// TestHandleSandboxEvent_StepManifest_UnkeyedDropsContentDigests: with no
// trace key, the manifest is still recorded, its classes, paths and blob
// ids kept, and every digest of content dropped, never stored as sent.
func TestHandleSandboxEvent_StepManifest_UnkeyedDropsContentDigests(t *testing.T) {
	ctx := context.Background()
	pool, sessionID, _, a := manifestRig(ctx, t, nil)
	raw, messageID := stepManifestRaw(t, sessionID.String(), 1, "m1.main.1.s", nil)
	sendSandboxEventForTest(ctx, t, a, SandboxEvent{Type: "step_manifest", Gen: 1, MessageID: messageID, Raw: raw})

	got := readManifests(ctx, t, pool, sessionID)
	if len(got) != 1 {
		t.Fatalf("%d manifests recorded, want 1", len(got))
	}
	m := got[0]
	switch {
	case m.keyID != nil:
		t.Errorf("key id %v recorded with no key", *m.keyID)
	case m.decision[0].Digest != "" || m.decision[0].Class != decisiontrace.ClassExecute:
		t.Errorf("decision = %+v, want the class with no digest", m.decision)
	case m.units[1].Version != "" || m.units[0].Version != strings.Repeat("ab", 20):
		t.Errorf("units = %+v, want the tool result's digest dropped and the blob id kept", m.units)
	case strings.Contains(m.rowText, hexSHA(plantedCommand)):
		t.Errorf("the wire digest was stored: %s", m.rowText)
	}
}

// TestHandleSandboxEvent_StepManifest_RefusedRecordsNothing: a manifest the
// domain refuses, or one from a stale gen, records nothing and is stored
// nowhere; the turn goes on.
func TestHandleSandboxEvent_StepManifest_RefusedRecordsNothing(t *testing.T) {
	tests := []struct {
		name string
		gen  int
		edit func(*sandboxws.StepManifest)
	}{
		{"a digest that is a command line", 1, func(m *sandboxws.StepManifest) {
			text := plantedCommand
			m.Decision[0].Digest = &text
		}},
		{"a step id that is not an identifier", 1, func(m *sandboxws.StepManifest) { m.StepId = "step one" }},
		{"a stale gen", 7, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			pool, sessionID, _, a := manifestRig(ctx, t, nil)
			raw, messageID := stepManifestRaw(t, sessionID.String(), tt.gen, "m1.main.1.s", tt.edit)
			sendSandboxEventForTest(ctx, t, a, SandboxEvent{Type: "step_manifest", Gen: tt.gen, MessageID: messageID, Raw: raw})
			if got := readManifests(ctx, t, pool, sessionID); len(got) != 0 {
				t.Errorf("%d manifests recorded, want none", len(got))
			}
			if n := countStoredEvents(ctx, t, pool, sessionID); n != 0 {
				t.Errorf("%d events stored, want none", n)
			}
		})
	}
}

// TestHandleSandboxEvent_StepManifest_AsThePiAdapterSendsIt: the manifests
// pi's adapter sends for a fixed turn (its golden file,
// internal/adapters/outbound/pi/testdata/step_manifests.jsonl, which the
// adapter's own test holds it to), delivered twice each to the real
// consumer: each is recorded once on the processing turn, keyed, the
// missing capture as missing, the lane's listings folding back complete;
// the command the turn ran is stored neither as text nor as the digest the
// wire carried; nothing reaches the session's events.
func TestHandleSandboxEvent_StepManifest_AsThePiAdapterSendsIt(t *testing.T) {
	ctx := context.Background()
	keyer, err := decisiontrace.NewKeyer([]byte(strings.Repeat("k", decisiontrace.KeyBytes)))
	if err != nil {
		t.Fatal(err)
	}
	pool, sessionID, turnID, a := manifestRig(ctx, t, keyer)
	data, err := os.ReadFile(filepath.Join("..", "..", "adapters", "outbound", "pi", "testdata", "step_manifests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var wireDigests []string
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	for _, line := range lines {
		var evt sandboxws.StepManifest
		if err := json.Unmarshal([]byte(line), &evt); err != nil {
			t.Fatalf("the adapter's manifest does not decode: %v\n%s", err, line)
		}
		for _, act := range evt.Decision {
			if act.Digest != nil {
				wireDigests = append(wireDigests, *act.Digest)
			}
		}
		evt.SessionId, evt.Gen = sessionID.String(), 1
		raw, err := json.Marshal(evt)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if out := sendSandboxEventForTest(ctx, t, a, SandboxEvent{Type: "step_manifest", Gen: 1, MessageID: evt.MessageId, Raw: raw}); !out.Persisted {
				t.Fatalf("%s: not persisted", evt.StepId)
			}
		}
	}
	if len(wireDigests) == 0 {
		t.Fatal("the golden turn's decisions carry no digest: the check below would prove nothing")
	}
	rows, err := pool.Query(ctx, `SELECT turn_id, step_index, capture, rebased, entered, left_ordinals, key_id, m::text FROM turn_step_manifests m WHERE session_id = $1 ORDER BY step_index`, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	type stored struct {
		turn    pgtype.UUID
		index   int32
		capture string
		rebased bool
		entered []byte
		left    []int32
		keyID   *string
		text    string
	}
	var got []stored
	for rows.Next() {
		var s stored
		if err := rows.Scan(&s.turn, &s.index, &s.capture, &s.rebased, &s.entered, &s.left, &s.keyID, &s.text); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		got = append(got, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(lines) {
		t.Fatalf("%d manifests recorded for %d sent twice each, want %d", len(got), len(lines), len(lines))
	}
	var deltas []decisiontrace.Delta
	for _, s := range got {
		var units []decisiontrace.Unit
		if err := json.Unmarshal(s.entered, &units); err != nil {
			t.Fatal(err)
		}
		left := make([]int, len(s.left))
		for i, o := range s.left {
			left[i] = int(o)
		}
		deltas = append(deltas, decisiontrace.Delta{Index: int(s.index), Rebased: s.rebased, Entered: units, Left: left})
		switch {
		case s.turn != turnID:
			t.Errorf("step %d is not on the processing turn", s.index)
		case s.keyID == nil || *s.keyID != keyer.ID():
			t.Errorf("step %d is not keyed with the trace key", s.index)
		case strings.Contains(s.text, "PLANTED-SECRET"):
			t.Errorf("step %d stores the command's text: %s", s.index, s.text)
		}
		for _, d := range wireDigests {
			if strings.Contains(s.text, d) {
				t.Errorf("step %d stores a wire digest as sent: %s", s.index, s.text)
			}
		}
	}
	if got[2].capture != "missing" {
		t.Errorf("the third step reads %s, want missing", got[2].capture)
	}
	for _, f := range decisiontrace.Fold(deltas) {
		if f.Index != 3 && !f.Complete {
			t.Errorf("step %d's listing does not fold back complete", f.Index)
		}
	}
	if n := countStoredEvents(ctx, t, pool, sessionID); n != 0 {
		t.Errorf("%d step_manifest events stored, want none", n)
	}
}
