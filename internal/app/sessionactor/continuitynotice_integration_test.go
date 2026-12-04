//go:build integration

package sessionactor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/sandbox"
	"github.com/narvidev/narvi/internal/platform"
)

// This file proves technical plan §35.5's notice on the real actor and
// real Postgres (continuity.go): a person is told once that the session's
// context was lost, by one persisted warning whose scope is continuity --
// the claim's lineage notice, or a refused restore's or a retirement's own
// warning standing for it -- stored for every reader, posted to no
// channel, never repeated by a claim that carries a mark or a restore
// marked for an unrecapped snapshot.

// historyWarning is one warning a reader of the session's history sees.
type historyWarning struct {
	messageID string
	gen       int
	message   string
	scope     string // "" when the warning carries none
}

// historyWarnings lists sessionID's warnings as a reader that reloads the
// session sees them: the page fetch_history and GET
// /api/sessions/:id/events serve, from cursor 0
// (EventStore.ListPageForSession).
func historyWarnings(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) []historyWarning {
	t.Helper()
	page, err := narvipg.NewEventStore(pool).ListPageForSession(ctx, sessionID, 0, 1000, platform.FetchHistoryMaxReplyBytes)
	if err != nil {
		t.Fatalf("page the session's events: %v", err)
	}
	var out []historyWarning
	for _, e := range page.Events {
		if e.Type != "warning" {
			continue
		}
		var w struct {
			MessageID string  `json:"messageId"`
			Gen       int     `json:"gen"`
			Message   string  `json:"message"`
			Scope     *string `json:"scope"`
		}
		if err := json.Unmarshal(e.Payload, &w); err != nil {
			t.Fatalf("decode a stored warning: %v", err)
		}
		out = append(out, historyWarning{messageID: w.MessageID, gen: w.Gen, message: w.Message, scope: stringOrEmpty(w.Scope)})
	}
	return out
}

// assertOneContinuityNotice fails unless sessionID's history holds exactly
// one warning, the continuity notice messageID at gen, and no outbox row;
// it returns that notice.
func assertOneContinuityNotice(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, messageID string, gen int) historyWarning {
	t.Helper()
	warnings := historyWarnings(ctx, t, pool, sessionID)
	if len(warnings) != 1 || warnings[0].messageID != messageID || warnings[0].gen != gen || warnings[0].scope != continuityWarningScope {
		t.Fatalf("warnings %+v, want exactly one: %s at gen %d, scope %s", warnings, messageID, gen, continuityWarningScope)
	}
	if n := countRows(ctx, t, pool, `SELECT count(*) FROM outbox WHERE session_id = $1`, sessionID); n != 0 {
		t.Fatalf("%d outbox rows, want none: the notice is the session's own record, posted to no channel", n)
	}
	return warnings[0]
}

// seedDispatchedTurn records a completed turn of sessionID dispatched to
// gen, before the sandbox was lost.
func seedDispatchedTurn(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, gen int32) {
	t.Helper()
	turns := narvipg.NewTurnStore(pool)
	request := "an earlier request"
	created, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusCompleted, Prompt: &request})
	if err != nil {
		t.Fatal(err)
	}
	var eventID int64
	if err := pool.QueryRow(ctx, `SELECT coalesce(max(id), 0) FROM events WHERE session_id = $1`, sessionID).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	if _, err := turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{
		ID: created.ID, Status: sqlcgen.TurnStatusCompleted, DispatchedAt: now, CompletedAt: now, DispatchedSandboxGen: &gen, DispatchedEventID: &eventID,
	}); err != nil {
		t.Fatal(err)
	}
}

// TestContinuityNotice_PersistedOncePerLineage: the claim that starts a
// fresh lineage writes one warning, sandbox_fresh_lineage:{gen} at the new
// gen, scope continuity, saying why and that the next turn carries a
// recap; it is in the page every reader reloads from cursor 0, has no
// outbox row, and nothing after it -- the recap's dispatch, its arrival,
// the turn's end, more evaluations -- writes another. The claim's line
// names it.
func TestContinuityNotice_PersistedOncePerLineage(t *testing.T) {
	ctx := context.Background()
	logs := captureDefaultLoggerLocked(t)
	rig := newLineageRig(ctx, t, lineageRigOptions{})
	rig.twoTurnsThenLost(ctx, t)

	rig.respawn(ctx, t, "and add a jitter")
	rig.assertMarked(ctx, t, 2)
	notice := assertOneContinuityNotice(ctx, t, rig.pool, rig.sessionID, "sandbox_fresh_lineage:2", 2)
	if want := lineageNoSnapshotOpening + lineageLost + continuityRecapNotice; notice.message != want {
		t.Fatalf("notice %q, want %q", notice.message, want)
	}
	if line := logs.entry(t, freshLineageLogMessage); line["notice"] != "sandbox_fresh_lineage:2" {
		t.Fatalf("fresh lineage line = %v, want it to name the notice", line)
	}

	rig.bootGen(ctx, t, 2, false)
	recapOf(t, rig.commander.lastPrompt(t), "and add a jitter")
	rig.stream(ctx, t, 2, "Added the jitter.")
	deliver(ctx, t, rig.actor, completedEvent(2))
	rig.assertUnmarked(ctx, t, 2)
	settle(ctx, t, rig.actor)
	assertOneContinuityNotice(ctx, t, rig.pool, rig.sessionID, "sandbox_fresh_lineage:2", 2)
}

// TestContinuityNotice_LineageNoticeNamesItsCause: the lineage notice says
// why the sandbox was started fresh -- no snapshot, a session whose
// environment runs a container daemon, a gen that did not come up in time
// with or without a snapshot recorded -- and is the only warning.
func TestContinuityNotice_LineageNoticeNamesItsCause(t *testing.T) {
	dockerSession := func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) pgtype.UUID {
		return createTestSessionWithEnvironment(ctx, t, pool, createTestEnvironmentWithDocker(ctx, t, pool))
	}
	tests := []struct {
		name    string
		session func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) pgtype.UUID
		docker  bool
		seed    string
		opening string
	}{
		{name: "NoSnapshot", seed: `UPDATE sandboxes SET status = 'failed' WHERE session_id = $1`, opening: lineageNoSnapshotOpening},
		{name: "ContainerDaemonSession", session: dockerSession, docker: true,
			seed: `UPDATE sandboxes SET status = 'stopped' WHERE session_id = $1`, opening: lineageDaemonOpening},
		{name: "StuckRespawn", seed: `UPDATE sandboxes SET status = 'booting',
			created_at = now() - interval '10 minutes', last_seen_at = now() - interval '10 minutes' WHERE session_id = $1`, opening: lineageStuckOpening},
		{name: "StuckRestoreWithSnapshot", seed: `UPDATE sandboxes SET status = 'spawning', snapshot_id = 'snap-slow-restore',
			created_at = now() - interval '10 minutes', last_seen_at = now() - interval '10 minutes' WHERE session_id = $1`,
			opening: fmt.Sprintf(lineageStuckSnapshotOpening, "snap-slow-restore")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newLineageRig(ctx, t, lineageRigOptions{
				session:  tc.session,
				provider: &fakeSpawnProvider{dockerSupported: tc.docker},
				seed: func(ctx context.Context, t *testing.T, rig *lineageRig) {
					rig.seedEarlierTurn(ctx, t, 1, sqlcgen.TurnStatusCompleted)
					rig.exec(ctx, t, tc.seed)
				},
			})
			rig.respawn(ctx, t, "carry on")
			rig.assertMarked(ctx, t, 2)
			notice := assertOneContinuityNotice(ctx, t, rig.pool, rig.sessionID, "sandbox_fresh_lineage:2", 2)
			if want := tc.opening + lineageLost + continuityRecapNotice; notice.message != want {
				t.Fatalf("notice %q, want %q", notice.message, want)
			}
		})
	}
}

// TestContinuityNotice_ASecondFreshSpawnBeforeTheRecap_NoSecondNotice: a
// fresh lineage lost before its recap reached it -- here it never
// connects -- is replaced by a fresh claim that carries the mark: the loss
// was announced once, and the second claim writes nothing.
func TestContinuityNotice_ASecondFreshSpawnBeforeTheRecap_NoSecondNotice(t *testing.T) {
	ctx := context.Background()
	logs := captureDefaultLoggerLocked(t)
	rig := newLineageRig(ctx, t, lineageRigOptions{})
	rig.twoTurnsThenLost(ctx, t)
	rig.respawn(ctx, t, "and add a jitter")
	rig.assertMarked(ctx, t, 2)

	rig.setStatus(ctx, t, sqlcgen.SandboxStatusFailed)
	settle(ctx, t, rig.actor)
	waitUntil(t, 5*time.Second, func() bool {
		row := rig.sandbox(ctx, t)
		return row.Gen == 3 && row.Status == sqlcgen.SandboxStatusConnecting
	})
	rig.assertMarked(ctx, t, 3)
	assertOneContinuityNotice(ctx, t, rig.pool, rig.sessionID, "sandbox_fresh_lineage:2", 2)
	if line := logs.entry(t, freshLineageCarriedLogMessage); line["gen"] != float64(3) || line["notice"] != "" {
		t.Fatalf("carried line = %v, want gen 3 naming no notice", line)
	}
}

// TestContinuityNotice_RefusedRestore_OneNotice: a fresh lineage whose
// claim refused a restore -- on the snapshot's provenance, or across the
// repository-hooks boundary -- writes the refusal's warning alone, scope
// continuity, with the recap's sentence appended: it is the loss's notice,
// and no lineage notice is written beside it. A refusal before any turn
// was dispatched starts no fresh lineage: its warning promises no recap,
// and nothing is marked.
func TestContinuityNotice_RefusedRestore_OneNotice(t *testing.T) {
	withSnapshot := func(id string) string {
		return `UPDATE sandboxes SET status = 'stopped', snapshot_id = '` + id + `' WHERE session_id = $1`
	}
	tests := []struct {
		name     string
		snapshot string
		seed     []string
		// noTurnBefore: no turn was dispatched before the refusal.
		noTurnBefore bool
	}{
		{name: "Provenance", snapshot: "snap-other-major", seed: []string{withSnapshot("snap-other-major"),
			`UPDATE sandboxes SET snapshot_provenance_id = snapshot_id, snapshot_agent_protocol = '0.9.0', snapshot_minted_at = now() WHERE session_id = $1`}},
		{name: "HooksBoundary", snapshot: "snap-without-hooks", seed: []string{withSnapshot("snap-without-hooks"),
			`UPDATE sandboxes SET snapshot_provenance_id = snapshot_id, snapshot_agent_protocol = '1.31.0', snapshot_minted_at = now(),
				snapshot_skipped_repo_hooks_id = snapshot_id WHERE session_id = $1`}},
		{name: "BeforeAnyTurn", snapshot: "snap-other-major", noTurnBefore: true, seed: []string{withSnapshot("snap-other-major"),
			`UPDATE sandboxes SET snapshot_provenance_id = snapshot_id, snapshot_agent_protocol = '0.9.0', snapshot_minted_at = now() WHERE session_id = $1`}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			logs := captureDefaultLoggerLocked(t)
			rig := newLineageRig(ctx, t, lineageRigOptions{seed: func(ctx context.Context, t *testing.T, rig *lineageRig) {
				if !tc.noTurnBefore {
					rig.seedEarlierTurn(ctx, t, 1, sqlcgen.TurnStatusCompleted)
				}
				for _, sql := range tc.seed {
					rig.exec(ctx, t, sql)
				}
			}})

			rig.respawn(ctx, t, "carry on")
			notice := assertOneContinuityNotice(ctx, t, rig.pool, rig.sessionID, snapshotRefusalMessageIDPrefix+tc.snapshot, 2)
			if !strings.HasPrefix(notice.message, "This session's sandbox was started fresh instead of from its last snapshot, "+tc.snapshot) {
				t.Fatalf("refusal %q, want the refusal's own text", notice.message)
			}
			if tc.noTurnBefore {
				rig.assertUnmarked(ctx, t, 2)
				if strings.Contains(notice.message, continuityRecapNotice) {
					t.Fatalf("refusal %q promises a recap, want none: no turn was dispatched before it", notice.message)
				}
				return
			}
			rig.assertMarked(ctx, t, 2)
			closed := strings.HasSuffix(notice.message, snapshotRefusalLost+continuityRecapNotice) ||
				strings.HasSuffix(notice.message, snapshotRefusalHint+continuityRecapNotice)
			if !closed {
				t.Fatalf("refusal %q, want it closed by the recap's sentence", notice.message)
			}
			if line := logs.entry(t, freshLineageLogMessage); line["notice"] != snapshotRefusalMessageIDPrefix+tc.snapshot {
				t.Fatalf("fresh lineage line = %v, want it to name the refusal as the notice", line)
			}
		})
	}
}

// TestContinuityNotice_DowngradeRepeated_LineageNoticeWhenTheRefusalIsDeduped:
// a snapshot a downgrade keeps -- a shadow session's, taken live -- is
// downgraded again at the next loss, and its warning, keyed to the
// snapshot, is deduped. That claim's loss is a new one, the first
// lineage's recap having reached its gen, so it writes the lineage notice
// at the new gen: the downgrade's text with the recap's sentence.
func TestContinuityNotice_DowngradeRepeated_LineageNoticeWhenTheRefusalIsDeduped(t *testing.T) {
	ctx := context.Background()
	rig := newLineageRig(ctx, t, lineageRigOptions{
		// A repository with no settings resolves shadow (§30.4).
		session: func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) pgtype.UUID {
			return createTestSessionWithRepos(ctx, t, pool, pgtype.UUID{}, "repo", "https://github.com/acme/repeated-downgrade.git", "main")
		},
		seed: func(ctx context.Context, t *testing.T, rig *lineageRig) {
			rig.seedEarlierTurn(ctx, t, 1, sqlcgen.TurnStatusCompleted)
			rig.exec(ctx, t, `UPDATE sandboxes SET status = 'stopped', snapshot_id = 'snap-taken-live' WHERE session_id = $1`)
		},
	})

	rig.respawn(ctx, t, "carry on")
	first := assertOneContinuityNotice(ctx, t, rig.pool, rig.sessionID, snapshotRefusalMessageIDPrefix+"snap-taken-live", 2)
	if !strings.Contains(first.message, "shadow mode") || !strings.HasSuffix(first.message, continuityRecapNotice) {
		t.Fatalf("downgrade %q, want the shadow downgrade closed by the recap's sentence", first.message)
	}

	// The recap reaches gen 2, and its turn completes.
	rig.bootGen(ctx, t, 2, false)
	recapOf(t, rig.commander.lastPrompt(t), "carry on")
	rig.stream(ctx, t, 2, "Carried on.")
	deliver(ctx, t, rig.actor, completedEvent(2))
	rig.assertUnmarked(ctx, t, 2)

	// Gen 2 is lost; the kept snapshot is downgraded again.
	rig.setStatus(ctx, t, sqlcgen.SandboxStatusFailed)
	rig.respawn(ctx, t, "and then the rest")
	rig.assertMarked(ctx, t, 3)
	if row := rig.sandbox(ctx, t); stringOrEmpty(row.SnapshotID) != "snap-taken-live" {
		t.Fatalf("snapshot %v after the second downgrade, want it kept", row.SnapshotID)
	}
	warnings := historyWarnings(ctx, t, rig.pool, rig.sessionID)
	if len(warnings) != 2 || warnings[1].messageID != "sandbox_fresh_lineage:3" || warnings[1].gen != 3 || warnings[1].scope != continuityWarningScope {
		t.Fatalf("warnings %+v, want the downgrade at gen 2, then sandbox_fresh_lineage:3 at gen 3", warnings)
	}
	if warnings[1].message != first.message {
		t.Fatalf("lineage notice %q, want the downgrade's text with the sentence, %q", warnings[1].message, first.message)
	}
}

// assertMarkedAfterARetirement fails unless the claim that replaced a gen
// retirement took out marked gen 2 as its own, was logged as a fresh
// lineage after a retirement under cause, and counted once under cause,
// never carried, with no other bucket of sandbox_fresh_lineage_total moved
// since counts.
func assertMarkedAfterARetirement(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, logs *lockedLog, counts map[string]int64, cause sandbox.LineageCause) {
	t.Helper()
	row, err := narvipg.NewSandboxStore(pool).Get(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Gen != 2 || row.FreshLineageGen == nil || *row.FreshLineageGen != 2 || row.FreshLineageCause != nil {
		t.Fatalf("sandbox at gen %d marked %v (cause %v), want gen 2 marked by its own claim", row.Gen, row.FreshLineageGen, row.FreshLineageCause)
	}
	line := logs.entry(t, freshLineageRetiredLogMessage)
	if line["gen"] != float64(2) || line["cause"] != string(cause) || line["carried"] != false || line["notice"] != "" || line["level"] != "INFO" {
		t.Fatalf("fresh lineage line = %v, want gen 2 after a retirement, cause %s, not carried, naming no notice, at INFO", line, cause)
	}
	if n := lockedLogCount(logs, freshLineageCarriedLogMessage) + lockedLogCount(logs, freshLineageLogMessage); n != 0 {
		t.Fatalf("%d carried or announced fresh-lineage lines, want none: the retirement announced the loss", n)
	}
	if got := countDelta(counts, freshLineageCounts(ctx, t)); len(got) != 1 || got[string(cause)] != 1 {
		t.Fatalf("sandbox_fresh_lineage_total moved by %v, want %s, not carried, by 1 alone", got, cause)
	}
}

// TestContinuityNotice_CheckoutRetirement_OneNoticeThenCarried: the review
// checkout's retirement writes its own warning at the retired gen, scope
// continuity, with the recap's sentence -- a turn was dispatched to that
// gen -- naming why: the snapshot it discards and the agent that cannot
// check out, or, on a gen with no snapshot, the checkouts that kept
// failing. It marks the retired gen with its cause, so the fresh claim
// that replaces it writes nothing, and is logged and counted under
// checkout_retired, never as a carried lineage.
func TestContinuityNotice_CheckoutRetirement_OneNoticeThenCarried(t *testing.T) {
	timeouts := platform.DefaultTimeouts()
	tests := []struct {
		name string
		// snapshot is the retired gen's snapshot, "" for none.
		snapshot string
		// capable: the gen's agent can check out; its checkouts then fail.
		capable   bool
		messageID string
		reason    string
	}{
		{name: "AnOldAgentWithItsSnapshot", snapshot: "snap-old-agent-continuity",
			messageID: snapshotRefusalMessageIDPrefix + "snap-old-agent-continuity", reason: "cannot check out the commit"},
		{name: "FailingCheckoutsWithoutSnapshot", capable: true,
			messageID: reviewCheckoutRetiredMessageIDPrefix + "1", reason: "checkouts of the commit this review is asked about kept failing"},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			logs := captureDefaultLoggerLocked(t)
			counts := freshLineageCounts(ctx, t)
			f := checkoutFixture(ctx, t, pool, fmt.Sprintf("acme/co-continuity-%d", i), int32(7391+i))
			seedDispatchedTurn(ctx, t, pool, f.sessionID, 1)
			reviewTurn := seedReviewTurn(ctx, t, f, coHead, nil, true)
			if tc.snapshot != "" {
				if _, err := narvipg.NewSandboxStore(pool).UpdateSnapshotID(ctx, sqlcgen.UpdateSandboxSnapshotIDParams{
					SessionID: f.sessionID, SnapshotID: strPtr(tc.snapshot), SnapshotSuppressedInShadow: true, AgentProtocol: strPtr("1.25.0"),
				}); err != nil {
					t.Fatal(err)
				}
			}
			rig := newContextRig(ctx, t, pool, f.sessionID, nil)

			deliver(ctx, t, rig.actor, checkoutReady(1, tc.capable))
			if tc.capable {
				n := timeouts.ReviewCheckoutFailuresBeforeRetire
				for k := 1; k <= n; k++ {
					cmd := lastCheckout(t, rig.commander, k)
					deliver(ctx, t, rig.actor, checkoutReply(t, cmd, 1, "failed", nil, strp(coHead), strp("fatal: Unable to create '.git/index.lock': File exists.")))
					if k < n {
						backdateCheckout(ctx, t, pool, reviewTurn.ID, time.Minute, timeouts.ReviewCheckoutRefetchInterval<<(k-1))
						settle(ctx, t, rig.actor)
					}
				}
			}

			if rig.provider.restoreCallCount() != 0 || rig.provider.callCount() != 1 {
				t.Fatalf("restores %d, fresh spawns %d; want the next gen spawned fresh", rig.provider.restoreCallCount(), rig.provider.callCount())
			}
			notice := assertOneContinuityNotice(ctx, t, pool, f.sessionID, tc.messageID, 1)
			if !strings.Contains(notice.message, tc.reason) || !strings.HasSuffix(notice.message, continuityRecapNotice) {
				t.Fatalf("retirement warning %q, want %q closed by the recap's sentence", notice.message, tc.reason)
			}
			assertMarkedAfterARetirement(ctx, t, pool, f.sessionID, logs, counts, sandbox.LineageCauseCheckoutRetired)
		})
	}
}

// TestContinuityNotice_HooksGateRetirement_OneNoticeThenCarried: the
// repository-hooks gate's retirement of a gen that was not told to skip
// the hooks writes its own warning at the retired gen, scope continuity,
// with the recap's sentence -- the discarded snapshot's, or, with none,
// the not-told warning -- and marks the retired gen, so the fresh claim
// that replaces it carries the mark and writes nothing. When the
// snapshot's warning was already written, so the retirement's is deduped,
// nothing is marked, and the fresh claim announces the loss itself. A
// retirement before any turn was dispatched loses nothing: its warning
// promises no recap, and nothing is marked. A claim after a retirement that
// marked is logged and counted under hooks_retired, never as carried.
func TestContinuityNotice_HooksGateRetirement_OneNoticeThenCarried(t *testing.T) {
	tests := []struct {
		name string
		// snapshot is the gen's snapshot, "" for none.
		snapshot string
		// announced: the snapshot's warning is already in the history.
		announced bool
		// noTurnBefore: no turn was dispatched to the retired gen or before.
		noTurnBefore bool
	}{
		{name: "WithSnapshot", snapshot: "snap-hooks-ran"},
		{name: "WithoutSnapshot"},
		{name: "SnapshotAlreadyAnnounced", snapshot: "snap-hooks-ran", announced: true},
		{name: "BeforeAnyTurn", snapshot: "snap-hooks-ran", noTurnBefore: true},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			logs := captureDefaultLoggerLocked(t)
			counts := freshLineageCounts(ctx, t)
			fork := repoHooksSessionCases()[2]
			sessionID, pending, rig := seedRepoHooksReadySession(ctx, t, pool, fork, fmt.Sprintf("hooks-continuity-%d", i), int32(931+i), false)
			if !tc.noTurnBefore {
				seedDispatchedTurn(ctx, t, pool, sessionID, 1)
			}
			if tc.snapshot != "" {
				if _, err := pool.Exec(ctx, `UPDATE sandboxes SET snapshot_id = $2, snapshot_provenance_id = $2, snapshot_agent_protocol = '1.31.0', snapshot_skipped_repo_hooks_id = NULL WHERE session_id = $1`,
					sessionID, tc.snapshot); err != nil {
					t.Fatal(err)
				}
			}
			if tc.announced {
				if _, err := narvipg.NewEventStore(pool).Create(ctx, sqlcgen.CreateEventParams{SessionID: sessionID, Type: "warning",
					MessageID: snapshotRefusalMessageIDPrefix + tc.snapshot,
					Payload:   []byte(`{"type":"warning","messageId":"` + snapshotRefusalMessageIDPrefix + tc.snapshot + `","sessionId":"` + sessionID.String() + `","gen":1,"message":"announced before","scope":"continuity"}`),
				}); err != nil {
					t.Fatal(err)
				}
			}

			deliver(ctx, t, rig.actor, hooksReady(1, true))

			if rig.provider.restoreCallCount() != 0 || rig.provider.callCount() != 1 {
				t.Fatalf("restores %d, fresh spawns %d; want the next gen spawned fresh", rig.provider.restoreCallCount(), rig.provider.callCount())
			}
			if got, err := narvipg.NewTurnStore(pool).Get(ctx, pending.ID); err != nil || got.Status != sqlcgen.TurnStatusPending {
				t.Fatalf("turn %v (%v), want pending for the fresh gen", got.Status, err)
			}
			row, err := narvipg.NewSandboxStore(pool).Get(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.noTurnBefore {
				// Nothing was lost: the retirement promises no recap and
				// marks nothing, and the fresh claim marks nothing either.
				notice := assertOneContinuityNotice(ctx, t, pool, sessionID, snapshotRefusalMessageIDPrefix+tc.snapshot, 1)
				if row.Gen != 2 || row.FreshLineageGen != nil || strings.Contains(notice.message, continuityRecapNotice) {
					t.Fatalf("sandbox at gen %d marked %v, warning %q; want gen 2 unmarked and no recap promised", row.Gen, row.FreshLineageGen, notice.message)
				}
				return
			}
			if row.Gen != 2 || row.FreshLineageGen == nil || *row.FreshLineageGen != 2 {
				t.Fatalf("sandbox at gen %d marked %v, want gen 2 marked", row.Gen, row.FreshLineageGen)
			}
			if tc.announced {
				if got := countDelta(counts, freshLineageCounts(ctx, t)); len(got) != 1 || got[string(sandbox.LineageCauseNoSnapshot)] != 1 {
					t.Fatalf("sandbox_fresh_lineage_total moved by %v, want no_snapshot, announced, by 1 alone", got)
				}
				warnings := historyWarnings(ctx, t, pool, sessionID)
				if len(warnings) != 2 || warnings[0].message != "announced before" || warnings[1].messageID != "sandbox_fresh_lineage:2" ||
					warnings[1].gen != 2 || warnings[1].scope != continuityWarningScope ||
					warnings[1].message != lineageNoSnapshotOpening+lineageLost+continuityRecapNotice {
					t.Fatalf("warnings %+v, want the earlier one untouched, then the fresh claim's lineage notice", warnings)
				}
				return
			}
			messageID := repoHooksNotToldMessageIDPrefix + "1"
			if tc.snapshot != "" {
				messageID = snapshotRefusalMessageIDPrefix + tc.snapshot
			}
			notice := assertOneContinuityNotice(ctx, t, pool, sessionID, messageID, 1)
			if !strings.Contains(notice.message, "booted with the") || !strings.HasSuffix(notice.message, continuityRecapNotice) {
				t.Fatalf("retirement warning %q, want the not-told reason closed by the recap's sentence", notice.message)
			}
			assertMarkedAfterARetirement(ctx, t, pool, sessionID, logs, counts, sandbox.LineageCauseHooksRetired)
		})
	}
}

// TestContinuityNotice_RotationNoSnapshot_NoFallbackWarning: a rotation
// with no snapshot to restore spawns fresh, a fresh lineage: its claim
// writes the lineage notice, naming the end of the sandbox's lifetime, and
// no rotation fallback warning, which only a restore writes.
func TestContinuityNotice_RotationNoSnapshot_NoFallbackWarning(t *testing.T) {
	ctx := context.Background()
	rig := newLineageRig(ctx, t, lineageRigOptions{seed: func(ctx context.Context, t *testing.T, rig *lineageRig) {
		rig.seedEarlierTurn(ctx, t, 1, sqlcgen.TurnStatusCompleted)
		rig.exec(ctx, t, `UPDATE sandboxes SET status = 'stopped', rotation_gen = gen, rotation_started_at = now() WHERE session_id = $1`)
	}})

	rig.respawn(ctx, t, "carry on")
	if rig.provider.callCount() != 1 || rig.provider.restoreCallCount() != 0 {
		t.Fatalf("fresh spawns %d, restores %d; want one fresh spawn", rig.provider.callCount(), rig.provider.restoreCallCount())
	}
	notice := assertOneContinuityNotice(ctx, t, rig.pool, rig.sessionID, "sandbox_fresh_lineage:2", 2)
	if want := lineageRotationOpening + lineageLost + continuityRecapNotice; notice.message != want {
		t.Fatalf("notice %q, want %q", notice.message, want)
	}
}

// TestContinuityNotice_RotationRefusedRestore_RefusalOnly: a rotation whose
// restore is refused spawns fresh: its claim writes the refusal alone,
// carrying the recap's sentence -- no lineage notice, and no fallback
// warning, since nothing was restored.
func TestContinuityNotice_RotationRefusedRestore_RefusalOnly(t *testing.T) {
	ctx := context.Background()
	rig := newLineageRig(ctx, t, lineageRigOptions{seed: func(ctx context.Context, t *testing.T, rig *lineageRig) {
		rig.seedEarlierTurn(ctx, t, 1, sqlcgen.TurnStatusCompleted)
		rig.exec(ctx, t, `UPDATE sandboxes SET status = 'stopped', rotation_gen = gen, rotation_started_at = now(),
			snapshot_id = 'snap-before-rotation', snapshot_provenance_id = 'snap-before-rotation', snapshot_agent_protocol = '0.9.0',
			snapshot_minted_at = now() - interval '30 minutes' WHERE session_id = $1`)
	}})

	rig.respawn(ctx, t, "carry on")
	if rig.provider.callCount() != 1 || rig.provider.restoreCallCount() != 0 {
		t.Fatalf("fresh spawns %d, restores %d; want one fresh spawn", rig.provider.callCount(), rig.provider.restoreCallCount())
	}
	rig.assertMarked(ctx, t, 2)
	notice := assertOneContinuityNotice(ctx, t, rig.pool, rig.sessionID, snapshotRefusalMessageIDPrefix+"snap-before-rotation", 2)
	if !strings.HasSuffix(notice.message, continuityRecapNotice) {
		t.Fatalf("refusal %q, want it closed by the recap's sentence", notice.message)
	}
}

// TestContinuityNotice_UnrecappedSnapshotRestores_NeverAnnouncedAgain: a
// restore of a snapshot a fresh lineage minted before its recap reached it
// is marked -- carried, then marked again -- and announces nothing: the
// lineage's loss was announced once, when it began, and the rotation
// restored its own snapshot, so no fallback warning is written either.
func TestContinuityNotice_UnrecappedSnapshotRestores_NeverAnnouncedAgain(t *testing.T) {
	ctx := context.Background()
	rig := restoreAnUnrecappedRotation(ctx, t)
	rig.assertMarked(ctx, t, 3)
	assertOneContinuityNotice(ctx, t, rig.pool, rig.sessionID, "sandbox_fresh_lineage:2", 2)

	rig.bootGen(ctx, t, 3, false)
	recapOf(t, rig.commander.lastPrompt(t), "and next")
	rig.stream(ctx, t, 3, "Started the next part.")
	rig.assertUnmarked(ctx, t, 3)
	rig.setStatus(ctx, t, sqlcgen.SandboxStatusFailed)
	settle(ctx, t, rig.actor)
	waitUntil(t, 5*time.Second, func() bool { return rig.provider.restoreCallCount() == 2 })
	waitForConnecting(ctx, t, rig.pool, rig.sessionID)
	rig.assertMarked(ctx, t, 4)
	assertOneContinuityNotice(ctx, t, rig.pool, rig.sessionID, "sandbox_fresh_lineage:2", 2)
}

// TestContinuityNotice_ReachesAnOpenPageAfterItsCommit: a continuity
// warning is sent to open pages once the claim that wrote it has
// committed, like every stored event -- the lineage notice and a refused
// restore's warning standing for it alike -- once each, as stored.
func TestContinuityNotice_ReachesAnOpenPageAfterItsCommit(t *testing.T) {
	tests := []struct {
		name      string
		seed      []string
		messageID string
	}{
		{name: "TheLineageNotice", seed: []string{`UPDATE sandboxes SET status = 'failed' WHERE session_id = $1`},
			messageID: "sandbox_fresh_lineage:2"},
		{name: "ARefusalStandingForIt", seed: []string{`UPDATE sandboxes SET status = 'stopped', snapshot_id = 'snap-refused-live' WHERE session_id = $1`,
			`UPDATE sandboxes SET snapshot_provenance_id = snapshot_id, snapshot_agent_protocol = '0.9.0', snapshot_minted_at = now() WHERE session_id = $1`},
			messageID: snapshotRefusalMessageIDPrefix + "snap-refused-live"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			page := &lockedBroadcaster{}
			rig := newLineageRig(ctx, t, lineageRigOptions{broadcaster: page, seed: func(ctx context.Context, t *testing.T, rig *lineageRig) {
				rig.seedEarlierTurn(ctx, t, 1, sqlcgen.TurnStatusCompleted)
				for _, sql := range tc.seed {
					rig.exec(ctx, t, sql)
				}
			}})

			rig.respawn(ctx, t, "carry on")
			stored := assertOneContinuityNotice(ctx, t, rig.pool, rig.sessionID, tc.messageID, 2)
			sentWarnings := func() []historyWarning {
				page.mu.Lock()
				defer page.mu.Unlock()
				var out []historyWarning
				for _, payload := range page.payloads {
					var w struct {
						Type      string  `json:"type"`
						MessageID string  `json:"messageId"`
						Gen       int     `json:"gen"`
						Message   string  `json:"message"`
						Scope     *string `json:"scope"`
					}
					if json.Unmarshal([]byte(payload), &w) == nil && w.Type == "warning" {
						out = append(out, historyWarning{messageID: w.MessageID, gen: w.Gen, message: w.Message, scope: stringOrEmpty(w.Scope)})
					}
				}
				return out
			}
			waitUntil(t, 5*time.Second, func() bool { return len(sentWarnings()) > 0 })
			settle(ctx, t, rig.actor)
			if sent := sentWarnings(); len(sent) != 1 || sent[0] != stored {
				t.Fatalf("warnings sent to the open page %+v, want the stored notice %+v, once", sent, stored)
			}
		})
	}
}

// TestContinuityNotice_RetiringAGenStillOwedItsRecap_NoSecondNotice: a gen
// that is itself a fresh lineage whose recap never reached it -- here gen
// 2, claimed after gen 1 was lost with no snapshot, retired before any
// prompt reached it -- is retired with no notice of its own and its mark
// left as it is: the review checkout's retirement of checkouts that kept
// failing, and the repository-hooks gate's of a gen not told to skip the
// hooks or whose agent cannot, with or without a snapshot. The context it
// discards is gen 1's, which gen 2's lineage notice announced, so the
// history holds that one notice alone, claim 3 carries the mark, and the
// loss is counted once as announced and once as carried.
func TestContinuityNotice_RetiringAGenStillOwedItsRecap_NoSecondNotice(t *testing.T) {
	timeouts := platform.DefaultTimeouts()
	type retirement struct {
		rig       *holdRig
		sessionID pgtype.UUID
		// retire drives gen 2, its claim's notice written, into the
		// retirement.
		retire func(ctx context.Context, t *testing.T)
	}
	tests := []struct {
		name  string
		setup func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) retirement
	}{
		{name: "ReviewCheckoutsFailingWithoutSnapshot", setup: func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) retirement {
			f := checkoutFixture(ctx, t, pool, "acme/co-owed-recap", 7491)
			seedDispatchedTurn(ctx, t, pool, f.sessionID, 1)
			reviewTurn := seedReviewTurn(ctx, t, f, coHead, nil, true)
			if _, err := pool.Exec(ctx, `UPDATE sandboxes SET status = 'failed', snapshot_id = NULL WHERE session_id = $1`, f.sessionID); err != nil {
				t.Fatal(err)
			}
			r := retirement{rig: newContextRig(ctx, t, pool, f.sessionID, nil), sessionID: f.sessionID}
			r.retire = func(ctx context.Context, t *testing.T) {
				t.Helper()
				if _, err := pool.Exec(ctx, `UPDATE sandboxes SET status = 'ready' WHERE session_id = $1`, f.sessionID); err != nil {
					t.Fatal(err)
				}
				deliver(ctx, t, r.rig.actor, checkoutReady(2, true))
				n := timeouts.ReviewCheckoutFailuresBeforeRetire
				for k := 1; k <= n; k++ {
					cmd := lastCheckout(t, r.rig.commander, k)
					if cmd.Gen != 2 {
						t.Fatalf("checkout %d to gen %d, want gen 2", k, cmd.Gen)
					}
					deliver(ctx, t, r.rig.actor, checkoutReply(t, cmd, 2, "failed", nil, strp(coHead), strp("fatal: Unable to create '.git/index.lock': File exists.")))
					if k < n {
						backdateCheckout(ctx, t, pool, reviewTurn.ID, time.Minute, timeouts.ReviewCheckoutRefetchInterval<<(k-1))
						settle(ctx, t, r.rig.actor)
					}
				}
			}
			return r
		}},
		{name: "HooksGateNotToldWithoutSnapshot", setup: func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) retirement {
			sessionID, _, rig := seedRepoHooksReadySession(ctx, t, pool, repoHooksSessionCases()[2], "hooks-owed-recap-0", 7591, false)
			seedDispatchedTurn(ctx, t, pool, sessionID, 1)
			if _, err := pool.Exec(ctx, `UPDATE sandboxes SET status = 'failed', snapshot_id = NULL WHERE session_id = $1`, sessionID); err != nil {
				t.Fatal(err)
			}
			r := retirement{rig: rig, sessionID: sessionID}
			r.retire = func(ctx context.Context, t *testing.T) {
				t.Helper()
				// Gen 2 booted with the hooks: not told to skip them.
				if _, err := pool.Exec(ctx, `UPDATE sandboxes SET status = 'ready', skip_repo_hooks_told_gen = NULL WHERE session_id = $1`, sessionID); err != nil {
					t.Fatal(err)
				}
				deliver(ctx, t, rig.actor, hooksReady(2, true))
			}
			return r
		}},
		{name: "HooksGateOldAgentWithSnapshot", setup: func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) retirement {
			sessionID, _, rig := seedRepoHooksReadySession(ctx, t, pool, repoHooksSessionCases()[2], "hooks-owed-recap-1", 7592, false)
			seedDispatchedTurn(ctx, t, pool, sessionID, 1)
			if _, err := pool.Exec(ctx, `UPDATE sandboxes SET status = 'failed', snapshot_id = NULL WHERE session_id = $1`, sessionID); err != nil {
				t.Fatal(err)
			}
			r := retirement{rig: rig, sessionID: sessionID}
			r.retire = func(ctx context.Context, t *testing.T) {
				t.Helper()
				// Gen 2, told, records a snapshot; its agent cannot boot
				// without the hooks.
				if _, err := pool.Exec(ctx, `UPDATE sandboxes SET status = 'ready', snapshot_id = 'snap-of-gen-2', snapshot_provenance_id = 'snap-of-gen-2',
					snapshot_agent_protocol = '1.31.0', snapshot_skipped_repo_hooks_id = 'snap-of-gen-2' WHERE session_id = $1`, sessionID); err != nil {
					t.Fatal(err)
				}
				deliver(ctx, t, rig.actor, hooksReady(2, false))
			}
			return r
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			logs := captureDefaultLoggerLocked(t)
			counts := freshLineageCounts(ctx, t)
			r := tc.setup(ctx, t, pool)

			// Gen 1 is lost with no snapshot: gen 2 is a fresh lineage.
			settle(ctx, t, r.rig.actor)
			waitUntil(t, 5*time.Second, func() bool { return r.rig.provider.callCount() == 1 })
			waitForConnecting(ctx, t, pool, r.sessionID)
			assertOneContinuityNotice(ctx, t, pool, r.sessionID, "sandbox_fresh_lineage:2", 2)

			r.retire(ctx, t)

			if r.rig.provider.restoreCallCount() != 0 || r.rig.provider.callCount() != 2 {
				t.Fatalf("restores %d, fresh spawns %d; want gen 2 retired and gen 3 spawned fresh", r.rig.provider.restoreCallCount(), r.rig.provider.callCount())
			}
			assertOneContinuityNotice(ctx, t, pool, r.sessionID, "sandbox_fresh_lineage:2", 2)
			row, err := narvipg.NewSandboxStore(pool).Get(ctx, r.sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if row.Gen != 3 || row.FreshLineageGen == nil || *row.FreshLineageGen != 3 || row.FreshLineageCause != nil || row.SnapshotID != nil {
				t.Fatalf("sandbox at gen %d marked %v (cause %v), snapshot %v; want gen 3 carrying the mark, no snapshot",
					row.Gen, row.FreshLineageGen, row.FreshLineageCause, row.SnapshotID)
			}
			if line := logs.entry(t, retiredLossAlreadyAnnouncedLogMessage); line["gen"] != float64(2) {
				t.Fatalf("retirement line = %v, want gen 2", line)
			}
			if line := logs.entry(t, freshLineageCarriedLogMessage); line["gen"] != float64(3) || line["carried"] != true {
				t.Fatalf("carried line = %v, want gen 3, carried", line)
			}
			if n := lockedLogCount(logs, freshLineageRetiredLogMessage); n != 0 {
				t.Fatalf("%d fresh-lineage-after-a-retirement lines, want none: the retirement announced nothing", n)
			}
			want := map[string]int64{string(sandbox.LineageCauseNoSnapshot): 1, string(sandbox.LineageCauseNoSnapshot) + "/carried": 1}
			if got := countDelta(counts, freshLineageCounts(ctx, t)); len(got) != len(want) || got[string(sandbox.LineageCauseNoSnapshot)] != 1 ||
				got[string(sandbox.LineageCauseNoSnapshot)+"/carried"] != 1 {
				t.Fatalf("sandbox_fresh_lineage_total moved by %v, want %v: one loss announced, then carried", got, want)
			}
		})
	}
}
