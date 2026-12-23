//go:build integration

package sessionactor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/knowledge"
	domainreviewtriage "github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/platform"
)

// This file pins technical plan §24.9's owed human review requests on real
// Postgres, through the real actor: a person's review attempt (the label,
// the button, a mention) that waited behind another turn and met a moved
// pull request when it was dispatched ends context_moved, and its request
// is owed to its requester -- a row and a timer, in the dispatching
// transaction -- whose consumer re-runs it for the head the pull request
// has now, or drops it and tells its requester once.

// owedButtonText is the button lane's own sentence, as it records it.
const owedButtonText = "Manual re-review requested via the web review button."

// fakeReviewRequestAuthorizer is a scripted ports.ReviewRequestAuthorizer
// that records every request it is asked about.
type fakeReviewRequestAuthorizer struct {
	mu      sync.Mutex
	allowed bool
	err     error
	asked   []ports.ReviewRequest
	// onAsk, when set, runs as the consumer asks, with no transaction of
	// the actor's open: what a person may do meanwhile.
	onAsk func()
}

func (f *fakeReviewRequestAuthorizer) AuthorizeReviewRequest(_ context.Context, req ports.ReviewRequest) (bool, error) {
	f.mu.Lock()
	f.asked = append(f.asked, req)
	allowed, err, onAsk := f.allowed, f.err, f.onAsk
	f.mu.Unlock()
	if onAsk != nil {
		onAsk()
	}
	return allowed, err
}

func (f *fakeReviewRequestAuthorizer) requests() []ports.ReviewRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ports.ReviewRequest(nil), f.asked...)
}

// newOwedRig is newContextRig with authorizer wired as the registry's
// ReviewRequestAuthorizer.
func newOwedRig(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, reader *fakeReviewLiveReader, authorizer ports.ReviewRequestAuthorizer, options ...func(*RegistryOptions)) *holdRig {
	t.Helper()
	rig := &holdRig{
		commander: &fakeSendCommander{},
		provider:  &fakeSpawnProvider{nextRef: ports.SandboxRef{ProviderID: "provider-owed"}},
		fetcher:   &fakeReviewDiffFetcher{nextHeadSHA: ctxMovedHead, nextBaseRef: "main", nextDiff: oneLineReadableDiff},
	}
	opts := RegistryOptions{
		ReviewDiffFetcher: rig.fetcher, GitHubBotHandle: "narvi-bot",
		GitHubOutbound:          platform.MustNewGitHubOutboundConfig("test-token"),
		ReviewSizeExclusions:    domainreviewtriage.DefaultSizeExclusions(),
		ReviewRequestAuthorizer: authorizer,
	}
	if reader != nil {
		opts.ReviewLiveReader = reader
	}
	for _, option := range options {
		option(&opts)
	}
	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, rig.commander, rig.provider, "http://localhost:8080", nil, nil, "", nil, false, opts)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	rig.registry = r
	if rig.actor, err = r.GetOrSpawn(ctx, sessionID); err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	return rig
}

// createRequester creates the person a request is owed to.
func createRequester(ctx context.Context, t *testing.T, pool *pgxpool.Pool, label string) pgtype.UUID {
	t.Helper()
	user, err := narvipg.NewUserStore(pool).Create(ctx, sqlcgen.CreateUserParams{
		PrimaryEmail: fmt.Sprintf("owed-%s-%d@example.com", label, time.Now().UnixNano()),
		DisplayName:  "Requester " + label,
		Role:         sqlcgen.UserRoleMaintainer,
	})
	if err != nil {
		t.Fatalf("create the requester: %v", err)
	}
	return user.ID
}

// seedPersonsAttempt creates a pending review attempt of ctxRecordedHead a
// person asked for through trigger, as that lane records it -- the
// requester, the lane's own text, and moves, the moves in a row the request
// met before this turn -- created ten seconds ago, queued behind whatever
// turn is open.
func seedPersonsAttempt(ctx context.Context, t *testing.T, f *holdFixture, trigger string, requester pgtype.UUID, moves int32) sqlcgen.Turn {
	t.Helper()
	head := ctxRecordedHead
	prompt := owedButtonText + " Head: " + head
	text := owedButtonText
	// A turn no re-run carried records no moves.
	var carried *int32
	if moves > 0 {
		carried = &moves
	}
	created, err := f.turns.Create(ctx, sqlcgen.CreateTurnParams{
		SessionID: f.sessionID, Status: sqlcgen.TurnStatusPending, Prompt: &prompt,
		ReviewHeadSha: &head, ReviewVerdictContext: recordedContext(t, defaultRecordedContext()),
		IsReviewAttempt: true, RequestTrigger: &trigger, RequestedBy: requester, RequestText: &text, ContextMoves: carried,
	})
	if err != nil {
		t.Fatalf("create the person's review attempt: %v", err)
	}
	backdate(ctx, t, f, created.ID, 10)
	return created
}

// movedReader answers the pull request moved past ctxRecordedHead, to
// ctxMovedHead.
func movedReader(f *holdFixture) *fakeReviewLiveReader {
	reader := unmovedLiveReader(f.repoFullName, f.prNumber)
	reader.pr.HeadSHA = ctxMovedHead
	return reader
}

// owedRows reads the session's owed requests, oldest first.
func owedRows(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) []sqlcgen.OwedReviewRequest {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT id, session_id, requested_by, trigger, request_text, is_review_attempt, context_moves, moved_turn_id, created_at
		FROM owed_review_requests WHERE session_id = $1 ORDER BY created_at, id`, sessionID)
	if err != nil {
		t.Fatalf("read the owed requests: %v", err)
	}
	var out []sqlcgen.OwedReviewRequest
	var scanErr error
	for rows.Next() {
		var o sqlcgen.OwedReviewRequest
		if scanErr = rows.Scan(&o.ID, &o.SessionID, &o.RequestedBy, &o.Trigger, &o.RequestText, &o.IsReviewAttempt, &o.ContextMoves, &o.MovedTurnID, &o.CreatedAt); scanErr != nil {
			break
		}
		out = append(out, o)
	}
	rows.Close()
	if scanErr != nil {
		t.Fatalf("scan an owed request: %v", scanErr)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the owed requests: %v", err)
	}
	return out
}

// owedTimer reads the session's owed_review_request timer: whether it is
// armed and due on the database's clock.
func owedTimer(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) (armed, due bool) {
	t.Helper()
	err := pool.QueryRow(ctx, `SELECT fires_at <= now() FROM session_timers WHERE session_id = $1 AND name = $2`, sessionID, TimerOwedReviewRequest).Scan(&due)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false
	}
	if err != nil {
		t.Fatalf("read the owed timer: %v", err)
	}
	return true, due
}

// assertOwed checks that attempt's end owed its request: one row naming
// it, with its requester, lane, text and moves, the timer due -- and the
// attempt's end, the row and the timer written by one transaction (equal
// xmin).
func assertOwed(ctx context.Context, t *testing.T, f *holdFixture, attempt sqlcgen.Turn, wantMoves int32) sqlcgen.OwedReviewRequest {
	t.Helper()
	rows := owedRows(ctx, t, f.pool, f.sessionID)
	if len(rows) != 1 {
		t.Fatalf("owed requests = %d, want 1", len(rows))
	}
	o := rows[0]
	if o.MovedTurnID != attempt.ID || o.RequestedBy != attempt.RequestedBy || o.Trigger != *attempt.RequestTrigger ||
		o.RequestText == nil || attempt.RequestText == nil || *o.RequestText != *attempt.RequestText || !o.IsReviewAttempt || o.ContextMoves != wantMoves {
		t.Fatalf("owed request = %+v, want the attempt %v's request (%s by %v) with %d moves", o, attempt.ID, *attempt.RequestTrigger, attempt.RequestedBy, wantMoves)
	}
	var sameTx, due bool
	if err := f.pool.QueryRow(ctx, `
		SELECT t.xmin::text = o.xmin::text AND o.xmin::text = st.xmin::text, st.fires_at <= now()
		FROM turns t
		JOIN owed_review_requests o ON o.moved_turn_id = t.id
		JOIN session_timers st ON st.session_id = t.session_id AND st.name = $2
		WHERE t.id = $1`, attempt.ID, TimerOwedReviewRequest).Scan(&sameTx, &due); err != nil {
		t.Fatalf("read the ended attempt, its owed request and the timer: %v", err)
	}
	if !sameTx || !due {
		t.Fatalf("owed: written with the attempt's end %v, timer due %v; want both", sameTx, due)
	}
	return o
}

// pumpUntilOwedServed runs real timer-pump ticks until the session owes
// nothing and its owed_review_request timer is gone.
func pumpUntilOwedServed(ctx context.Context, t *testing.T, rig *holdRig, f *holdFixture) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if err := rig.registry.PumpOnce(ctx); err != nil {
			t.Fatalf("PumpOnce: %v", err)
		}
		armed, _ := owedTimer(ctx, t, f.pool, f.sessionID)
		if !armed && len(owedRows(ctx, t, f.pool, f.sessionID)) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the owed request was never served")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// reRuns returns the session's review attempts of ctxMovedHead: the re-runs
// of a request owed.
func reRuns(ctx context.Context, t *testing.T, f *holdFixture) []sqlcgen.Turn {
	t.Helper()
	all, err := f.turns.ListForSession(ctx, f.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var out []sqlcgen.Turn
	for _, tr := range all {
		if tr.IsReviewAttempt && tr.ReviewHeadSha != nil && *tr.ReviewHeadSha == ctxMovedHead {
			out = append(out, tr)
		}
	}
	return out
}

// dropNotices returns the bodies of the session's verdict-outbox notices.
func dropNotices(ctx context.Context, t *testing.T, f *holdFixture) []string {
	t.Helper()
	rows, err := f.pool.Query(ctx, `SELECT payload FROM outbox WHERE session_id = $1 AND kind = $2 ORDER BY created_at`, f.sessionID, string(ports.NotificationKindGitHubVerdict))
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	var raws [][]byte
	var scanErr error
	for rows.Next() {
		var raw []byte
		if scanErr = rows.Scan(&raw); scanErr != nil {
			break
		}
		raws = append(raws, raw)
	}
	rows.Close()
	if scanErr != nil {
		t.Fatalf("scan a notice: %v", scanErr)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var bodies []string
	for _, raw := range raws {
		var p struct {
			Body      string `json:"body"`
			RiskLevel string `json:"riskLevel"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatalf("decode a notice: %v", err)
		}
		if p.RiskLevel != "" {
			t.Fatalf("a drop notice carries risk level %q: it would move the pull request's label", p.RiskLevel)
		}
		bodies = append(bodies, p.Body)
	}
	return bodies
}

// dropWarnings returns the session warnings that tell a dropped request's
// requester why, leaving aside every other warning the session records.
func dropWarnings(ctx context.Context, t *testing.T, f *holdFixture) []string {
	t.Helper()
	var out []string
	for _, w := range sessionWarnings(ctx, t, f.pool, f.sessionID) {
		if strings.Contains(w, "was not run") {
			out = append(out, w)
		}
	}
	return out
}

// mailboxBarrier returns once the actor has handled every command sent to
// it before: a frame with no type, which the actor drops and answers at
// once, writing nothing.
func mailboxBarrier(ctx context.Context, t *testing.T, a *Actor) {
	t.Helper()
	sendSandboxEventForTest(ctx, t, a, SandboxEvent{})
}

// TestReviewContext_APersonsMovedRequestIsOwedInTheDispatchingTransaction
// is the dispatch half of the exit's third sentence (technical plan
// §24.9), for each of a person's two lanes whose attempt can wait: a
// review attempt the label or the button asked for, queued behind a
// running turn, whose
// pull request moved while it waited, does not start when that turn ends.
// It ends context_moved, notifying nobody, and its request is owed: a row
// naming its requester, lane, text and one move, and the
// owed_review_request timer due at once -- all three written by the
// transaction that ends the attempt. The automatic lane is left as it is:
// no pending head, no debounce, no move counted on the pull request. The
// session's status reads scheduled, never settled.
func TestReviewContext_APersonsMovedRequestIsOwedInTheDispatchingTransaction(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)

	for i, trigger := range []string{turn.RequestTriggerLabel, turn.RequestTriggerButton} {
		t.Run(trigger, func(t *testing.T) {
			f := newContextFixture(ctx, t, pool, fmt.Sprintf("acme/owed-dispatch-%d", i), int32(700+i))
			requester := createRequester(ctx, t, pool, trigger)
			seedRunningTurn(ctx, t, f)
			attempt := seedPersonsAttempt(ctx, t, f, trigger, requester, 0)
			auth := &fakeReviewRequestAuthorizer{allowed: true}
			rig := newOwedRig(ctx, t, pool, f.sessionID, movedReader(f), auth)

			endRunningTurn(ctx, t, f, rig)
			assertContextMoved(ctx, t, f, rig, attempt)
			assertOwed(ctx, t, f, attempt, 1)

			row := f.prSession(ctx, t)
			if row.PendingRetriggerHeadSha != nil || row.AutoRetriggerContextMoves != 0 || row.AutoRetriggerDroppedAt.Valid {
				t.Fatalf("pull request: pending %v moves %d dropped %v; want the automatic lane untouched", row.PendingRetriggerHeadSha, row.AutoRetriggerContextMoves, row.AutoRetriggerDroppedAt.Valid)
			}
			if _, _, _, ok := f.debounce(ctx, t); ok {
				t.Fatal("a person's moved request armed the automatic lane's debounce")
			}
			facts, err := narvipg.NewSessionStore(pool).ActivityFacts(ctx, f.sessionID, ReviewAutoRetriggerBudget)
			if err != nil {
				t.Fatal(err)
			}
			scheduled := false
			for _, name := range facts.ArmedTimerNames {
				if name == TimerOwedReviewRequest && TimerCountsAsScheduledWork(name, facts.ReviewRetriggerCanFire) {
					scheduled = true
				}
			}
			if !scheduled {
				t.Fatalf("armed timers %v: the owed request does not count as scheduled work", facts.ArmedTimerNames)
			}
			if n := len(auth.requests()); n != 0 {
				t.Fatalf("the authorizer was asked %d times before the consumer ran", n)
			}
		})
	}
}

// TestOwedReviewRequest_ReRunsForTheNewHeadOnThePersonsPath: the
// consumer serves a person's owed request (technical plan §24.9): it reads
// the pull request again, asks whether the requester may still have it
// run, and inserts the re-run -- a review attempt of the head the pull
// request has now, its prompt composed from the lane's own text and that
// head's diff, carrying the request's trigger, requester, text and moves --
// deleting the row and the timer in the same transaction, attributed to
// the requester in the audit log. The repository has not opted into the
// automatic re-review, and the budget is spent: neither decides a person's
// request, and no slot is spent. The re-run records the identities its
// already-answered block lists (turns.review_given_findings).
func TestOwedReviewRequest_ReRunsForTheNewHeadOnThePersonsPath(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	f := newContextFixture(ctx, t, pool, "acme/owed-rerun", 710)
	if _, err := narvipg.NewRepoSettingsStore(pool).UpsertAutoRetriggerReviewToggle(ctx, f.repoFullName, false); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE github_pr_sessions SET auto_retrigger_count = $2 WHERE session_id = $1`, f.sessionID, ReviewAutoRetriggerBudget); err != nil {
		t.Fatal(err)
	}
	requester := createRequester(ctx, t, pool, "rerun")
	seedRunningTurn(ctx, t, f)
	attempt := seedPersonsAttempt(ctx, t, f, turn.RequestTriggerButton, requester, 0)
	auth := &fakeReviewRequestAuthorizer{allowed: true}
	rig := newOwedRig(ctx, t, pool, f.sessionID, movedReader(f), auth)

	// A finding of the pull request, listed in the re-run's
	// already-answered block (§22.1.2's amendment).
	const answered = "abababababababababababababababababababababababababababababababab"
	if _, err := narvipg.NewReviewFindingStore(pool).Upsert(ctx, sqlcgen.UpsertReviewFindingParams{RepoFullName: f.repoFullName, PrNumber: f.prNumber, IdentityHash: answered, Severity: "high", FilePath: "internal/foo/bar.go", Description: "Logs the token."}); err != nil {
		t.Fatalf("seed a finding: %v", err)
	}

	endRunningTurn(ctx, t, f, rig)
	assertContextMoved(ctx, t, f, rig, attempt)
	owed := assertOwed(ctx, t, f, attempt, 1)

	pumpUntilOwedServed(ctx, t, rig, f)
	runs := reRuns(ctx, t, f)
	if len(runs) != 1 {
		t.Fatalf("re-runs = %d, want 1", len(runs))
	}
	rerun := runs[0]
	if len(rerun.ReviewGivenFindings) != 1 || rerun.ReviewGivenFindings[0] != answered {
		t.Fatalf("re-run's given set = %v, want [%s], the finding its already-answered block lists", rerun.ReviewGivenFindings, answered)
	}
	if rerun.RequestTrigger == nil || *rerun.RequestTrigger != turn.RequestTriggerButton || rerun.RequestedBy != requester ||
		rerun.RequestText == nil || *rerun.RequestText != owedButtonText || rerun.ContextMoves == nil || *rerun.ContextMoves != 1 || !rerun.IsReviewAttempt {
		t.Fatalf("re-run = %+v, want the button's request by %v, its text, one move", rerun, requester)
	}
	if rerun.Prompt == nil || !strings.Contains(*rerun.Prompt, owedButtonText) || !strings.Contains(*rerun.Prompt, oneLineReadableDiff) {
		t.Fatalf("re-run prompt = %v, want the button's text and the new head's diff", rerun.Prompt)
	}
	if len(rerun.ReviewVerdictContext) == 0 {
		t.Fatal("the re-run recorded no context: its own move could not be checked")
	}
	var shown knowledge.InjectedRecord
	if err := json.Unmarshal(rerun.ReviewKnowledgeDecision, &shown); err != nil || shown.Selector == "" {
		t.Fatalf("the re-run records the prior decisions it shows as %s (%v), want how they were chosen", rerun.ReviewKnowledgeDecision, err)
	}
	var decided domainreviewtriage.DecisionRecord
	if err := json.Unmarshal(rerun.ReviewDepthDecision, &decided); err != nil || rerun.ReviewDepth == nil || *rerun.ReviewDepth != string(decided.Depth) || decided.Depth == "" {
		t.Fatalf("the re-run records depth %v beside the decision %s (%v), want the decision's", rerun.ReviewDepth, rerun.ReviewDepthDecision, err)
	}
	asked := auth.requests()
	if len(asked) != 1 || asked[0].RequestedBy != requester.String() || asked[0].Trigger != turn.RequestTriggerButton ||
		asked[0].RepoFullName != f.repoFullName || asked[0].SessionID != f.sessionID.String() {
		t.Fatalf("authorizer asked %+v, want once, about the requester's button request on %s", asked, f.repoFullName)
	}
	var auditActor pgtype.UUID
	if err := pool.QueryRow(ctx, `SELECT actor_user_id FROM audit_log WHERE resource_type = 'turn' AND resource_id = $1 AND action = 'turn.create'`, rerun.ID.String()).Scan(&auditActor); err != nil || auditActor != requester {
		t.Fatalf("the re-run's audit row names %v (err %v), want the requester %v", auditActor, err, requester)
	}
	if row := f.prSession(ctx, t); row.AutoRetriggerCount != ReviewAutoRetriggerBudget || row.PendingRetriggerHeadSha != nil {
		t.Fatalf("pull request: count %d pending %v; want no slot spent and nothing pending", row.AutoRetriggerCount, row.PendingRetriggerHeadSha)
	}
	if n := countRows(ctx, t, pool, `SELECT count(*) FROM outbox WHERE session_id = $1 AND kind = $2`, f.sessionID, string(ports.NotificationKindGitHubVerdict)); n != 0 {
		t.Fatalf("%d verdict notices for a request that was re-run", n)
	}
	_ = owed
}

// TestOwedReviewRequest_RequesterNoLongerAuthorizedIsDroppedAndToldOnce:
// the requester may no longer have the request run (technical plan §24.9).
// The consumer drops it, without reading the pull request: no re-run, the
// row and the timer gone, one notice
// on the pull request through the verdict outbox and one session warning,
// both saying why, written with the row's delete. A second delivery of the
// timer changes nothing: the requester is told once.
func TestOwedReviewRequest_RequesterNoLongerAuthorizedIsDroppedAndToldOnce(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	f := newContextFixture(ctx, t, pool, "acme/owed-unauthorized", 720)
	requester := createRequester(ctx, t, pool, "unauthorized")
	seedRunningTurn(ctx, t, f)
	attempt := seedPersonsAttempt(ctx, t, f, turn.RequestTriggerLabel, requester, 0)
	auth := &fakeReviewRequestAuthorizer{allowed: false}
	rig := newOwedRig(ctx, t, pool, f.sessionID, movedReader(f), auth)

	endRunningTurn(ctx, t, f, rig)
	assertContextMoved(ctx, t, f, rig, attempt)
	owed := assertOwed(ctx, t, f, attempt, 1)
	fetchesBefore := rig.fetcher.prCalls()

	pumpUntilOwedServed(ctx, t, rig, f)
	if runs := reRuns(ctx, t, f); len(runs) != 0 {
		t.Fatalf("re-runs = %d, want none for a requester no longer authorized", len(runs))
	}
	if got := rig.fetcher.prCalls(); got != fetchesBefore {
		t.Fatalf("the pull request was read %d more times for a request that is dropped, want none", got-fetchesBefore)
	}
	notices := dropNotices(ctx, t, f)
	if len(notices) != 1 || !strings.Contains(notices[0], "the re-review label") || !strings.Contains(notices[0], "can no longer request reviews") {
		t.Fatalf("notices = %q, want one saying the label's request was dropped for its requester's access", notices)
	}
	warnings := dropWarnings(ctx, t, f)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "can no longer request reviews") {
		t.Fatalf("warnings = %q, want one saying why", warnings)
	}
	if n := len(auth.requests()); n != 1 {
		t.Fatalf("authorizer asked %d times, want 1", n)
	}

	// Told once: the timer delivered again finds nothing owed.
	if err := rig.actor.Send(ctx, TimerFired{Name: TimerOwedReviewRequest}); err != nil {
		t.Fatal(err)
	}
	mailboxBarrier(ctx, t, rig.actor)
	if n := len(dropNotices(ctx, t, f)); n != 1 {
		t.Fatalf("notices after a second delivery = %d, want still 1", n)
	}
	if n := len(dropWarnings(ctx, t, f)); n != 1 {
		t.Fatalf("warnings after a second delivery = %d, want still 1", n)
	}
	_ = owed
}

// TestOwedReviewRequest_AHumanRequestStopsAtTheBoundAndSaysSoOnce is the
// human half of the exit's fifth sentence (technical plan §24.9): a
// person's request that keeps meeting a moved context is re-run while its
// count of moves in a row is within ReviewContextMoveMaxConsecutive -- the
// re-run carrying the count on -- and the move that takes it past the
// bound drops it, telling its requester once, without asking the
// authorizer or reading the pull request.
func TestOwedReviewRequest_AHumanRequestStopsAtTheBoundAndSaysSoOnce(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	maxMoves := int32(platform.DefaultTimeouts().ReviewContextMoveMaxConsecutive)

	for i, tc := range []struct {
		name        string
		movesBefore int32
		rerun       bool
	}{
		{name: "the move that reaches the bound is re-run", movesBefore: maxMoves - 1, rerun: true},
		{name: "the move past the bound is dropped and told once", movesBefore: maxMoves},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContextFixture(ctx, t, pool, fmt.Sprintf("acme/owed-bound-%d", i), int32(730+i))
			requester := createRequester(ctx, t, pool, fmt.Sprintf("bound-%d", i))
			seedRunningTurn(ctx, t, f)
			attempt := seedPersonsAttempt(ctx, t, f, turn.RequestTriggerButton, requester, tc.movesBefore)
			auth := &fakeReviewRequestAuthorizer{allowed: true}
			rig := newOwedRig(ctx, t, pool, f.sessionID, movedReader(f), auth)

			endRunningTurn(ctx, t, f, rig)
			assertContextMoved(ctx, t, f, rig, attempt)
			assertOwed(ctx, t, f, attempt, tc.movesBefore+1)
			fetchesBefore := rig.fetcher.prCalls()

			pumpUntilOwedServed(ctx, t, rig, f)
			runs := reRuns(ctx, t, f)
			notices := dropNotices(ctx, t, f)
			if tc.rerun {
				if len(runs) != 1 || runs[0].ContextMoves == nil || *runs[0].ContextMoves != tc.movesBefore+1 || len(notices) != 0 {
					t.Fatalf("re-runs %d (moves %v), notices %q; want one re-run carrying %d moves and no notice", len(runs), runs, notices, tc.movesBefore+1)
				}
				return
			}
			if len(runs) != 0 {
				t.Fatalf("re-runs = %d, want none past the bound", len(runs))
			}
			want := fmt.Sprintf("%d times in a row", tc.movesBefore+1)
			if len(notices) != 1 || !strings.Contains(notices[0], want) || !strings.Contains(notices[0], "Re-run review button") {
				t.Fatalf("notices = %q, want one naming the button and %q", notices, want)
			}
			if warnings := dropWarnings(ctx, t, f); len(warnings) != 1 || !strings.Contains(warnings[0], want) {
				t.Fatalf("warnings = %q, want one naming %q", warnings, want)
			}
			if n := len(auth.requests()); n != 0 {
				t.Fatalf("authorizer asked %d times for a request past the bound, want none", n)
			}
			if got := rig.fetcher.prCalls(); got != fetchesBefore {
				t.Fatalf("the pull request was read %d more times for a request past the bound, want none", got-fetchesBefore)
			}
			if err := rig.actor.Send(ctx, TimerFired{Name: TimerOwedReviewRequest}); err != nil {
				t.Fatal(err)
			}
			mailboxBarrier(ctx, t, rig.actor)
			if n := len(dropNotices(ctx, t, f)); n != 1 {
				t.Fatalf("notices after a second delivery = %d, want still 1", n)
			}
		})
	}
}

// seedOwedRequest owes a request on f's session directly, as the dispatch
// would: a person's button request whose attempt, a completed review turn
// created for it, moved -- with the owed_review_request timer due.
func seedOwedRequest(ctx context.Context, t *testing.T, f *holdFixture, requester pgtype.UUID) sqlcgen.OwedReviewRequest {
	t.Helper()
	return seedOwedRequestMoves(ctx, t, f, requester, 1)
}

// seedOwedRequestMoves is seedOwedRequest for a request that met moves
// moved contexts in a row.
func seedOwedRequestMoves(ctx context.Context, t *testing.T, f *holdFixture, requester pgtype.UUID, moves int32) sqlcgen.OwedReviewRequest {
	t.Helper()
	moved, err := f.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: f.sessionID, Status: sqlcgen.TurnStatusFailed, IsReviewAttempt: true})
	if err != nil {
		t.Fatalf("create the moved attempt: %v", err)
	}
	backdate(ctx, t, f, moved.ID, 30)
	text := owedButtonText
	owed, err := narvipg.NewOwedReviewRequestStore(f.pool).Insert(ctx, sqlcgen.InsertOwedReviewRequestParams{
		SessionID: f.sessionID, RequestedBy: requester, Trigger: turn.RequestTriggerButton, RequestText: &text,
		IsReviewAttempt: true, ContextMoves: moves, MovedTurnID: moved.ID,
	})
	if err != nil {
		t.Fatalf("owe the request: %v", err)
	}
	if err := f.timers.ArmOwedReviewRequest(ctx, f.sessionID); err != nil {
		t.Fatalf("arm the owed timer: %v", err)
	}
	return owed
}

// TestReviewRetriggerHold_AnOwedHumanRequestHoldsTheAutomaticLane: while a
// person's request is owed, the automatic lane holds (technical plan
// §24.9's hold, its owed term) even with no turn of the session open: the
// debounce's firing inserts nothing, spends nothing, keeps the pushed head
// and re-arms the backstop out. A drop of the request releases the lane in
// its own transaction -- the held debounce due at once, written with the
// drop's notice -- and the next firing inserts the automatic review.
func TestReviewRetriggerHold_AnOwedHumanRequestHoldsTheAutomaticLane(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	f := newHoldFixture(ctx, t, pool, "acme/owed-hold", 740, pgtype.UUID{})
	seedReadySandbox(ctx, t, pool, f.sessionID)
	requester := createRequester(ctx, t, pool, "hold")
	owed := seedOwedRequest(ctx, t, f, requester)
	if held, err := f.turns.ReviewRetriggerHeld(ctx, f.sessionID); err != nil || !held {
		t.Fatalf("ReviewRetriggerHeld with an owed request and no open turn = %v (err %v), want held", held, err)
	}
	// The consumer's first delivery waits: the timer moved out of reach.
	if _, err := pool.Exec(ctx, `UPDATE session_timers SET fires_at = now() + interval '1 hour' WHERE session_id = $1 AND name = $2`, f.sessionID, TimerOwedReviewRequest); err != nil {
		t.Fatal(err)
	}
	f.armDebounce(ctx, t, time.Now())
	auth := &fakeReviewRequestAuthorizer{allowed: false}
	rig := newOwedRig(ctx, t, pool, f.sessionID, nil, auth)
	rig.fetcher.nextHeadSHA = holdLiveHead

	fireHeldDebounce(ctx, t, rig, f)
	if n := f.automaticReviews(ctx, t); n != 0 {
		t.Fatalf("automatic reviews = %d while a person's request is owed, want 0", n)
	}
	if row := f.prSession(ctx, t); row.PendingRetriggerHeadSha == nil || *row.PendingRetriggerHeadSha != holdPushedHead || row.AutoRetriggerCount != 0 {
		t.Fatalf("held: pending %v count %d; want the pushed head kept and nothing spent", row.PendingRetriggerHeadSha, row.AutoRetriggerCount)
	}

	// The requester may no longer have it run: the drop releases the lane.
	if err := rig.actor.Send(ctx, TimerFired{Name: TimerOwedReviewRequest}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool { return len(owedRows(ctx, t, pool, f.sessionID)) == 0 })
	var sameTx, due bool
	if err := pool.QueryRow(ctx, `
		SELECT o.xmin::text = st.xmin::text, st.fires_at <= now()
		FROM outbox o JOIN session_timers st ON st.session_id = o.session_id AND st.name = $2
		WHERE o.session_id = $1 AND o.kind = $3`, f.sessionID, TimerReviewRetriggerDebounce, string(ports.NotificationKindGitHubVerdict)).Scan(&sameTx, &due); err != nil {
		t.Fatalf("read the drop's notice and the debounce: %v", err)
	}
	if !sameTx || !due {
		t.Fatalf("after the drop: debounce written with the drop %v, due %v; want both", sameTx, due)
	}
	pumpUntilDebounceHandled(ctx, t, rig, f)
	if n := f.automaticReviews(ctx, t); n != 1 {
		t.Fatalf("automatic reviews after the drop = %d, want 1", n)
	}
	_ = owed
}

// TestOwedReviewRequest_AFailedReadKeepsTheRequestAndBacksOff: the
// consumer cannot read the pull request, or cannot evaluate the
// requester's authorization (technical plan §24.9). Neither is a verdict:
// the request is kept, nothing is re-run or told, and the timer backs off
// on the dispatch timer's schedule -- at least DispatchRetryBackoff out,
// armed_at not moved -- rather than coming back at the claim cadence.
func TestOwedReviewRequest_AFailedReadKeepsTheRequestAndBacksOff(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	backoff := platform.DefaultTimeouts().DispatchRetryBackoff

	for i, tc := range []struct {
		name  string
		setup func(rig *holdRig, auth *fakeReviewRequestAuthorizer)
	}{
		{name: "the pull request cannot be read", setup: func(rig *holdRig, _ *fakeReviewRequestAuthorizer) {
			rig.fetcher.nextPRErr = errors.New("code host unavailable")
		}},
		{name: "the authorization cannot be evaluated", setup: func(_ *holdRig, auth *fakeReviewRequestAuthorizer) {
			auth.err = errors.New("account lookup failed")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContextFixture(ctx, t, pool, fmt.Sprintf("acme/owed-backoff-%d", i), int32(750+i))
			requester := createRequester(ctx, t, pool, fmt.Sprintf("backoff-%d", i))
			owed := seedOwedRequest(ctx, t, f, requester)
			var armedBefore pgtype.Timestamptz
			if err := pool.QueryRow(ctx, `SELECT armed_at FROM session_timers WHERE session_id = $1 AND name = $2`, f.sessionID, TimerOwedReviewRequest).Scan(&armedBefore); err != nil {
				t.Fatal(err)
			}
			auth := &fakeReviewRequestAuthorizer{allowed: true}
			rig := newOwedRig(ctx, t, pool, f.sessionID, nil, auth)
			tc.setup(rig, auth)

			if err := rig.registry.PumpOnce(ctx); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool {
				var backedOff bool
				err := pool.QueryRow(ctx, `SELECT fires_at >= now() + make_interval(secs => $3) FROM session_timers WHERE session_id = $1 AND name = $2`,
					f.sessionID, TimerOwedReviewRequest, (backoff - 5*time.Second).Seconds()).Scan(&backedOff)
				return err == nil && backedOff
			})
			var armedAfter pgtype.Timestamptz
			if err := pool.QueryRow(ctx, `SELECT armed_at FROM session_timers WHERE session_id = $1 AND name = $2`, f.sessionID, TimerOwedReviewRequest).Scan(&armedAfter); err != nil {
				t.Fatal(err)
			}
			if !armedAfter.Time.Equal(armedBefore.Time) {
				t.Fatalf("the backoff moved armed_at from %v to %v: a backoff is not an arm", armedBefore.Time, armedAfter.Time)
			}
			if rows := owedRows(ctx, t, pool, f.sessionID); len(rows) != 1 || rows[0].ID != owed.ID {
				t.Fatalf("owed requests = %+v, want the request kept", rows)
			}
			if runs := reRuns(ctx, t, f); len(runs) != 0 {
				t.Fatalf("re-runs = %d, want none", len(runs))
			}
			if n := len(dropNotices(ctx, t, f)); n != 0 {
				t.Fatalf("notices = %d, want none: a failure is not a verdict", n)
			}
		})
	}
}

// TestOwedReviewRequest_AStopDropsTheRequestsItPredates: a person's stop
// drops every request the session owed when it was made (technical plan
// §24.9, §3.3), silently -- the stop is the answer. The stop timer drops
// them itself, in the transaction that disarms the owed timer with them, so
// nothing is left that no timer would ever serve: the moved attempt's
// workflow run ends cancelled, and a debounce the owed term held is woken
// (one armed after the stop, which the stop's own disarm keeps). The owed
// timer's consumer applies the same rule first when it runs before the stop
// timer, so such a request is neither authorized nor read again, and one
// past the bound is not announced. A request owed at the very instant of
// the stop is dropped too; one owed after it stays, and the stop timer arms
// the owed timer again for it, which then re-runs it.
func TestOwedReviewRequest_AStopDropsTheRequestsItPredates(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	maxMoves := int32(platform.DefaultTimeouts().ReviewContextMoveMaxConsecutive)

	for i, tc := range []struct {
		name        string
		stopFirst   bool
		owedAfterIt bool
		atTheStop   bool
		moves       int32
	}{
		{name: "the stop timer runs first", stopFirst: true, moves: 1},
		{name: "the owed timer runs first", moves: 1},
		{name: "the owed timer runs first, the request past the bound", moves: maxMoves + 1},
		{name: "a request owed at the instant of the stop", stopFirst: true, atTheStop: true, moves: 1},
		{name: "a request owed after the stop stays", stopFirst: true, owedAfterIt: true, moves: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContextFixture(ctx, t, pool, fmt.Sprintf("acme/owed-stop-%d", i), int32(760+i))
			requester := createRequester(ctx, t, pool, fmt.Sprintf("stop-%d", i))
			before := seedOwedRequestMoves(ctx, t, f, requester, tc.moves)
			stepRun := builtInReviewStepRun(ctx, t, pool, f.sessionID, before.MovedTurnID)
			requestStop(ctx, t, pool, f.sessionID)
			if tc.atTheStop {
				if _, err := pool.Exec(ctx, `UPDATE owed_review_requests o SET created_at = s.stop_requested_at FROM sessions s WHERE s.id = o.session_id AND o.id = $1`, before.ID); err != nil {
					t.Fatal(err)
				}
			}
			// A push after the stop, held by the owed request: the stop's
			// disarm keeps it, and the drop releases it.
			f.armHeldDebounce(ctx, t)
			var after sqlcgen.OwedReviewRequest
			if tc.owedAfterIt {
				after = seedOwedRequest(ctx, t, f, requester)
			}
			auth := &fakeReviewRequestAuthorizer{allowed: true}
			rig := newOwedRig(ctx, t, pool, f.sessionID, nil, auth)
			fetchesBefore := rig.fetcher.prCalls()

			first := TimerStop
			if !tc.stopFirst {
				first = TimerOwedReviewRequest
			}
			if err := rig.actor.Send(ctx, TimerFired{Name: first}); err != nil {
				t.Fatal(err)
			}
			mailboxBarrier(ctx, t, rig.actor)

			rows := owedRows(ctx, t, pool, f.sessionID)
			armed, due := owedTimer(ctx, t, pool, f.sessionID)
			if n := len(dropNotices(ctx, t, f)); n != 0 {
				t.Fatalf("notices = %d, want none: a stop drops silently", n)
			}
			if runs := reRuns(ctx, t, f); len(runs) != 0 {
				t.Fatalf("re-runs = %d after the first delivery, want none of a request the stop predates", len(runs))
			}
			if n := len(auth.requests()); n != 0 {
				t.Fatalf("the authorizer was asked %d times about a request a stop predates, want none", n)
			}
			if got := rig.fetcher.prCalls(); got != fetchesBefore {
				t.Fatalf("the pull request was read %d times for a request a stop predates, want none", got-fetchesBefore)
			}
			var runStatus string
			if err := pool.QueryRow(ctx, `SELECT r.status::text FROM workflow_runs r JOIN workflow_step_runs s ON s.workflow_run_id = r.id WHERE s.id = $1`, stepRun).Scan(&runStatus); err != nil {
				t.Fatal(err)
			}
			if runStatus != "cancelled" {
				t.Fatalf("the dropped request's workflow run is %s, want cancelled", runStatus)
			}
			if _, debounceDue, _, ok := f.debounce(ctx, t); !ok || !debounceDue {
				t.Fatalf("the debounce the owed term held: armed %v due %v, want it woken by the drop", ok, debounceDue)
			}
			if !tc.owedAfterIt {
				if len(rows) != 0 || armed {
					t.Fatalf("after the %s timer alone: owed %d, timer armed %v; want nothing owed and no timer", first, len(rows), armed)
				}
				return
			}
			if len(rows) != 1 || rows[0].ID != after.ID || !armed || !due {
				t.Fatalf("after the stop timer: owed %+v, timer armed %v due %v; want the request owed after it kept, its timer due", rows, armed, due)
			}
			waitUntil(t, 5*time.Second, func() bool {
				if err := rig.registry.PumpOnce(ctx); err != nil {
					t.Fatal(err)
				}
				return len(reRuns(ctx, t, f)) == 1
			})
			if rows := owedRows(ctx, t, pool, f.sessionID); len(rows) != 0 {
				t.Fatalf("owed requests = %+v, want the one owed after the stop served", rows)
			}
		})
	}
}

// TestOwedReviewRequest_TheTimerStoreArmsThisKind pins the owed timer's
// two statements to its classified kind (technical plan §24.9, §43.20):
// ArmOwedReviewRequest inserts the row due at once and, armed again, moves
// it back to now and stamps armed_at, keeping created_at;
// BackOffOwedReviewRequest moves fires_at alone; neither touches another
// kind; the kind creates a turn and has its own handler.
func TestOwedReviewRequest_TheTimerStoreArmsThisKind(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	f := newContextFixture(ctx, t, pool, "acme/owed-kind", 770)
	timeouts := platform.DefaultTimeouts()

	if n, err := f.timers.BackOffOwedReviewRequest(ctx, f.sessionID, pgtype.Timestamptz{Time: time.Now(), Valid: true}, timeouts.DispatchRetryBackoff, timeouts.DispatchRetryBackoffMax); err != nil || n != 0 {
		t.Fatalf("backing off a session with no owed timer: %d rows (err %v), want 0", n, err)
	}
	later := time.Now().Add(time.Hour)
	if _, err := f.timers.Upsert(ctx, sqlcgen.UpsertSessionTimerParams{SessionID: f.sessionID, Name: TimerTurnDeadline, FiresAt: pgtype.Timestamptz{Time: later, Valid: true}}); err != nil {
		t.Fatal(err)
	}
	if err := f.timers.ArmOwedReviewRequest(ctx, f.sessionID); err != nil {
		t.Fatalf("ArmOwedReviewRequest: %v", err)
	}
	first, err := f.timers.Get(ctx, sqlcgen.GetSessionTimerParams{SessionID: f.sessionID, Name: TimerOwedReviewRequest})
	if err != nil {
		t.Fatalf("the %q row: %v", TimerOwedReviewRequest, err)
	}
	if armed, due := owedTimer(ctx, t, pool, f.sessionID); !armed || !due {
		t.Fatalf("after the arm: armed %v due %v, want due at once", armed, due)
	}
	if n, err := f.timers.BackOffOwedReviewRequest(ctx, f.sessionID, first.CreatedAt, timeouts.DispatchRetryBackoff, timeouts.DispatchRetryBackoffMax); err != nil || n != 1 {
		t.Fatalf("BackOffOwedReviewRequest = %d rows (err %v), want 1", n, err)
	}
	backed, err := f.timers.Get(ctx, sqlcgen.GetSessionTimerParams{SessionID: f.sessionID, Name: TimerOwedReviewRequest})
	if err != nil {
		t.Fatal(err)
	}
	if !backed.ArmedAt.Time.Equal(first.ArmedAt.Time) || backed.FiresAt.Time.Before(first.ArmedAt.Time.Add(timeouts.DispatchRetryBackoff-time.Second)) {
		t.Fatalf("after the backoff: armed %v (was %v), fires %v; want armed_at kept and fires_at the backoff out", backed.ArmedAt.Time, first.ArmedAt.Time, backed.FiresAt.Time)
	}
	time.Sleep(10 * time.Millisecond)
	if err := f.timers.ArmOwedReviewRequest(ctx, f.sessionID); err != nil {
		t.Fatal(err)
	}
	again, err := f.timers.Get(ctx, sqlcgen.GetSessionTimerParams{SessionID: f.sessionID, Name: TimerOwedReviewRequest})
	if err != nil {
		t.Fatal(err)
	}
	if !again.CreatedAt.Time.Equal(first.CreatedAt.Time) || !again.ArmedAt.Time.After(first.ArmedAt.Time) {
		t.Fatalf("armed again: created %v (was %v), armed %v (was %v); want created_at kept and armed_at stamped", again.CreatedAt.Time, first.CreatedAt.Time, again.ArmedAt.Time, first.ArmedAt.Time)
	}
	if armed, due := owedTimer(ctx, t, pool, f.sessionID); !armed || !due {
		t.Fatalf("armed again: armed %v due %v, want due at once", armed, due)
	}
	other, err := f.timers.Get(ctx, sqlcgen.GetSessionTimerParams{SessionID: f.sessionID, Name: TimerTurnDeadline})
	if err != nil || !other.FiresAt.Time.Equal(later.Truncate(time.Microsecond)) {
		t.Fatalf("another kind: fires %v (err %v), want untouched at %v", other.FiresAt.Time, err, later)
	}
	if work, ok := ClassifyTimer(TimerOwedReviewRequest); !ok || work != TimerWorkCreatesTurn {
		t.Fatalf("ClassifyTimer(%q) = %v, %v; want the kind that creates a turn", TimerOwedReviewRequest, work, ok)
	}
	if !HasOwnTimerHandlerForTest(TimerOwedReviewRequest) {
		t.Fatal("the owed kind has no handler of its own: its arm would deliver it to the unknown-kind path")
	}
}

// builtInReviewStepRun attaches a live step attempt of the built-in review
// workflow to turnID, in a run of its own on the session.
func builtInReviewStepRun(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID, turnID pgtype.UUID) pgtype.UUID {
	t.Helper()
	var stepRun pgtype.UUID
	if err := pool.QueryRow(ctx, `
		WITH d AS (SELECT id, version FROM workflow_definitions WHERE is_built_in AND lane = 'review'),
		     s AS (SELECT sd.id FROM workflow_step_definitions sd JOIN d ON sd.workflow_definition_id = d.id ORDER BY sd.step_order LIMIT 1),
		     r AS (INSERT INTO workflow_runs (session_id, lane, workflow_definition_id, definition_version)
		           SELECT $1, 'review', d.id, d.version FROM d RETURNING id)
		INSERT INTO workflow_step_runs (workflow_run_id, step_definition_id, turn_id)
		SELECT r.id, s.id, $2 FROM r, s RETURNING id`, sessionID, turnID).Scan(&stepRun); err != nil {
		t.Fatalf("attach a workflow attempt: %v", err)
	}
	return stepRun
}

// TestOwedReviewRequest_TheReRunTakesOverTheMovedAttemptsWorkflowStep: a
// moved attempt the workflow engine tracked keeps its step attempt live
// while its request is owed (technical plan §24.9: the context_moved end
// runs no workflow hook), and the re-run takes it over. A moved attempt no
// run tracked leaves none running, so the re-run starts a run of its own,
// as a person's fresh request does, and its first step tracks the re-run.
func TestOwedReviewRequest_TheReRunTakesOverTheMovedAttemptsWorkflowStep(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)

	for i, tracked := range []bool{true, false} {
		name := "a tracked attempt hands its step over"
		if !tracked {
			name = "an untracked attempt's re-run starts a run of its own"
		}
		t.Run(name, func(t *testing.T) {
			f := newContextFixture(ctx, t, pool, fmt.Sprintf("acme/owed-workflow-rerun-%d", i), int32(780+i))
			requester := createRequester(ctx, t, pool, fmt.Sprintf("workflow-rerun-%d", i))
			seedRunningTurn(ctx, t, f)
			attempt := seedPersonsAttempt(ctx, t, f, turn.RequestTriggerButton, requester, 0)
			var stepRun pgtype.UUID
			if tracked {
				stepRun = builtInReviewStepRun(ctx, t, pool, f.sessionID, attempt.ID)
			}
			auth := &fakeReviewRequestAuthorizer{allowed: true}
			rig := newOwedRig(ctx, t, pool, f.sessionID, movedReader(f), auth)

			endRunningTurn(ctx, t, f, rig)
			assertContextMoved(ctx, t, f, rig, attempt)
			if tracked {
				if status, attached := readStepRun(ctx, t, pool, stepRun); status != "running" || attached != attempt.ID {
					t.Fatalf("while owed: step %s on %v, want running on the moved attempt", status, attached)
				}
			}
			pumpUntilOwedServed(ctx, t, rig, f)
			runs := reRuns(ctx, t, f)
			if len(runs) != 1 {
				t.Fatalf("re-runs = %d, want 1", len(runs))
			}
			if tracked {
				if status, attached := readStepRun(ctx, t, pool, stepRun); status != "running" || attached != runs[0].ID {
					t.Fatalf("after the re-run: step %s on %v, want running on the re-run", status, attached)
				}
				return
			}
			if n := countRows(ctx, t, pool, `SELECT count(*) FROM workflow_step_runs s JOIN workflow_runs r ON r.id = s.workflow_run_id WHERE s.turn_id = $1 AND s.status = 'running' AND r.status = 'running'`, runs[0].ID); n != 1 {
				t.Fatalf("running step attempts on the re-run = %d, want the first step of a run of its own", n)
			}
			if n := countRows(ctx, t, pool, `SELECT count(*) FROM workflow_step_runs s JOIN workflow_runs r ON r.id = s.workflow_run_id WHERE r.session_id = $1 AND s.turn_id IS NULL`, f.sessionID); n != 0 {
				t.Fatalf("step attempts tracking no turn = %d, want none", n)
			}
		})
	}
}

// readStepRun reads a workflow step attempt's status and turn.
func readStepRun(ctx context.Context, t *testing.T, pool *pgxpool.Pool, stepRun pgtype.UUID) (status string, attached pgtype.UUID) {
	t.Helper()
	if err := pool.QueryRow(ctx, `SELECT status::text, turn_id FROM workflow_step_runs WHERE id = $1`, stepRun).Scan(&status, &attached); err != nil {
		t.Fatalf("read the step run: %v", err)
	}
	return status, attached
}

// customReviewStep is a custom review-lane workflow step: its prompt
// template, model and effort, and whether it carries a self edge on
// blocked -- a retry loop wired explicitly, the shape an implicit
// "blocked" outcome would re-fire.
type customReviewStep struct {
	template        string
	model, effort   *string
	blockedSelfEdge bool
}

// customReviewStepRun attaches a live attempt of step, in a definition of
// its own and a run of its own on sessionID, to turnID, and returns the
// attempt and its run.
func customReviewStepRun(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID, turnID pgtype.UUID, step customReviewStep) (stepRun, run pgtype.UUID) {
	t.Helper()
	var definition, stepDef pgtype.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO workflow_definitions (lane, name, is_built_in, version) VALUES ('review', $1, false, 1) RETURNING id`,
		fmt.Sprintf("owed-custom-review-%d", time.Now().UnixNano())).Scan(&definition); err != nil {
		t.Fatalf("insert the custom definition: %v", err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO workflow_step_definitions (workflow_definition_id, step_order, kind, prompt_template, model_id, effort) VALUES ($1, 1, 'agent', $2, $3, $4) RETURNING id`,
		definition, step.template, step.model, step.effort).Scan(&stepDef); err != nil {
		t.Fatalf("insert the custom step: %v", err)
	}
	if step.blockedSelfEdge {
		if _, err := pool.Exec(ctx, `INSERT INTO workflow_edges (workflow_definition_id, from_step_id, to_step_id, on_status) VALUES ($1, $2, $2, 'blocked')`, definition, stepDef); err != nil {
			t.Fatalf("insert the blocked self edge: %v", err)
		}
	}
	if err := pool.QueryRow(ctx, `INSERT INTO workflow_runs (session_id, lane, workflow_definition_id, definition_version) VALUES ($1, 'review', $2, 1) RETURNING id`,
		sessionID, definition).Scan(&run); err != nil {
		t.Fatalf("start the run: %v", err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO workflow_step_runs (workflow_run_id, step_definition_id, turn_id) VALUES ($1, $2, $3) RETURNING id`,
		run, stepDef, turnID).Scan(&stepRun); err != nil {
		t.Fatalf("attach the step attempt: %v", err)
	}
	return stepRun, run
}

// prNotices counts the session's outbox rows that post a comment on its
// pull request about a request or a workflow: the verdict-tool notice and
// the workflow's decision notice.
func prNotices(ctx context.Context, t *testing.T, f *holdFixture) int {
	t.Helper()
	return countRows(ctx, t, f.pool, `SELECT count(*) FROM outbox WHERE session_id = $1 AND kind IN ($2, $3)`, f.sessionID,
		string(ports.NotificationKindGitHubVerdict), string(ports.NotificationKindGitHubWorkflowDecision))
}

// TestOwedReviewRequest_ADropCancelsTheWorkflowRunAndPostsOneNotice: a
// dropped request -- its requester no longer authorized, or its moves past
// the bound -- whose moved attempt a workflow run tracks ends that run
// cancelled, the way a person's stop ends it (technical plan §24.9). A
// drop is a policy decision, never the step's outcome: no edge is
// followed, so a custom definition's blocked self edge queues no fresh
// attempt of the step, and no escalation notice joins the drop's own, so
// the built-in run posts nothing beside it. The pull request gets exactly
// one notice, the drop's, and no turn is created.
func TestOwedReviewRequest_ADropCancelsTheWorkflowRunAndPostsOneNotice(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	maxMoves := int32(platform.DefaultTimeouts().ReviewContextMoveMaxConsecutive)

	i := 0
	for _, definition := range []string{"built-in", "custom with a blocked self edge"} {
		for _, drop := range []string{"unauthorized", "past the bound"} {
			name := definition + ", " + drop
			n := i
			i++
			t.Run(name, func(t *testing.T) {
				f := newContextFixture(ctx, t, pool, fmt.Sprintf("acme/owed-drop-workflow-%d", n), int32(800+n))
				requester := createRequester(ctx, t, pool, fmt.Sprintf("drop-workflow-%d", n))
				seedRunningTurn(ctx, t, f)
				moves := int32(0)
				if drop == "past the bound" {
					moves = maxMoves
				}
				attempt := seedPersonsAttempt(ctx, t, f, turn.RequestTriggerButton, requester, moves)
				var stepRun, run pgtype.UUID
				if definition == "built-in" {
					stepRun = builtInReviewStepRun(ctx, t, pool, f.sessionID, attempt.ID)
					if err := pool.QueryRow(ctx, `SELECT workflow_run_id FROM workflow_step_runs WHERE id = $1`, stepRun).Scan(&run); err != nil {
						t.Fatal(err)
					}
				} else {
					stepRun, run = customReviewStepRun(ctx, t, pool, f.sessionID, attempt.ID, customReviewStep{template: "{{prompt}}", blockedSelfEdge: true})
				}
				auth := &fakeReviewRequestAuthorizer{allowed: drop != "unauthorized"}
				rig := newOwedRig(ctx, t, pool, f.sessionID, movedReader(f), auth)

				endRunningTurn(ctx, t, f, rig)
				assertContextMoved(ctx, t, f, rig, attempt)
				turnsBefore := countRows(ctx, t, pool, `SELECT count(*) FROM turns WHERE session_id = $1`, f.sessionID)
				noticesBefore := prNotices(ctx, t, f)

				pumpUntilOwedServed(ctx, t, rig, f)
				mailboxBarrier(ctx, t, rig.actor)
				var runStatus string
				if err := pool.QueryRow(ctx, `SELECT status::text FROM workflow_runs WHERE id = $1`, run).Scan(&runStatus); err != nil {
					t.Fatal(err)
				}
				stepStatus, _ := readStepRun(ctx, t, pool, stepRun)
				if runStatus != "cancelled" || stepStatus != "cancelled" {
					t.Fatalf("after the drop: run %s, step %s; want both cancelled", runStatus, stepStatus)
				}
				if n := countRows(ctx, t, pool, `SELECT count(*) FROM workflow_step_runs WHERE workflow_run_id = $1`, run); n != 1 {
					t.Fatalf("step attempts = %d, want the moved one alone: an edge queued the step again", n)
				}
				if got := countRows(ctx, t, pool, `SELECT count(*) FROM turns WHERE session_id = $1`, f.sessionID); got != turnsBefore {
					t.Fatalf("turns after the drop = %d, want %d: the drop created a turn", got, turnsBefore)
				}
				notices := dropNotices(ctx, t, f)
				if got := prNotices(ctx, t, f) - noticesBefore; got != 1 || len(notices) != 1 || !strings.Contains(notices[0], "was not run") {
					t.Fatalf("pull request notices after the drop = %d (drop notices %q), want exactly the drop's", got, notices)
				}
			})
		}
	}
}

// TestOwedReviewRequest_TheReRunTakesTheStepsTemplateModelAndEffort: the
// re-run of a request whose moved attempt a custom workflow step tracks is
// shaped by that step, as createTurnLocked shapes a person's request
// (technical plan §24.9, §25.6): the step's prompt template wraps the
// composed prompt, and its model and effort replace the triage's.
func TestOwedReviewRequest_TheReRunTakesTheStepsTemplateModelAndEffort(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	f := newContextFixture(ctx, t, pool, "acme/owed-workflow-step", 810)
	requester := createRequester(ctx, t, pool, "workflow-step")
	seedRunningTurn(ctx, t, f)
	attempt := seedPersonsAttempt(ctx, t, f, turn.RequestTriggerButton, requester, 0)
	model, effort := "step-model", "high"
	stepRun, _ := customReviewStepRun(ctx, t, pool, f.sessionID, attempt.ID, customReviewStep{template: "STEP-TEMPLATE: {{prompt}}", model: &model, effort: &effort})
	auth := &fakeReviewRequestAuthorizer{allowed: true}
	rig := newOwedRig(ctx, t, pool, f.sessionID, movedReader(f), auth)

	endRunningTurn(ctx, t, f, rig)
	assertContextMoved(ctx, t, f, rig, attempt)
	pumpUntilOwedServed(ctx, t, rig, f)
	runs := reRuns(ctx, t, f)
	if len(runs) != 1 {
		t.Fatalf("re-runs = %d, want 1", len(runs))
	}
	rerun := runs[0]
	if rerun.ModelID == nil || *rerun.ModelID != model || rerun.Effort == nil || *rerun.Effort != effort {
		t.Fatalf("the re-run's model %v, effort %v; want the step's %s, %s", rerun.ModelID, rerun.Effort, model, effort)
	}
	if rerun.Prompt == nil || !strings.HasPrefix(*rerun.Prompt, "STEP-TEMPLATE: ") || !strings.Contains(*rerun.Prompt, owedButtonText) || !strings.Contains(*rerun.Prompt, oneLineReadableDiff) {
		t.Fatalf("the re-run's prompt = %v, want the step's template around the button's text and the new head's diff", rerun.Prompt)
	}
	if _, attached := readStepRun(ctx, t, pool, stepRun); attached != rerun.ID {
		t.Fatalf("the step attempt is on %v, want the re-run %v", attached, rerun.ID)
	}
}

// TestOwedReviewRequest_ServesEveryOwedRequestOldestFirst: a session owing
// two requests serves both, oldest first, one per delivery of its timer
// (technical plan §24.9): the consumer re-arms the timer due at once while
// more is owed, and deletes it with the last.
func TestOwedReviewRequest_ServesEveryOwedRequestOldestFirst(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	f := newContextFixture(ctx, t, pool, "acme/owed-two", 790)
	first := seedOwedRequest(ctx, t, f, createRequester(ctx, t, pool, "two-first"))
	second := seedOwedRequest(ctx, t, f, createRequester(ctx, t, pool, "two-second"))
	auth := &fakeReviewRequestAuthorizer{allowed: true}
	rig := newOwedRig(ctx, t, pool, f.sessionID, nil, auth)

	if err := rig.actor.Send(ctx, TimerFired{Name: TimerOwedReviewRequest}); err != nil {
		t.Fatal(err)
	}
	mailboxBarrier(ctx, t, rig.actor)
	rows := owedRows(ctx, t, pool, f.sessionID)
	if len(rows) != 1 || rows[0].ID != second.ID {
		t.Fatalf("after one delivery: owed %+v, want the second request left", rows)
	}
	if armed, due := owedTimer(ctx, t, pool, f.sessionID); !armed || !due {
		t.Fatalf("after one delivery: timer armed %v due %v, want it due at once for the second", armed, due)
	}
	pumpUntilOwedServed(ctx, t, rig, f)
	asked := auth.requests()
	if len(asked) != 2 || asked[0].RequestedBy != first.RequestedBy.String() || asked[1].RequestedBy != second.RequestedBy.String() {
		t.Fatalf("authorizer asked %+v, want the first request's requester, then the second's", asked)
	}
	if runs := reRuns(ctx, t, f); len(runs) != 2 {
		t.Fatalf("re-runs = %d, want 2", len(runs))
	}
}

// TestOwedReviewRequest_AStopDuringTheReadDropsTheRequest: a person stops
// the session while the consumer, with no transaction open, asks whether
// the requester may still have the request run (technical plan §24.9,
// §3.3). The consumer's own transaction reads the stop and drops the
// request as the stop timer would, silently: nothing is re-run.
func TestOwedReviewRequest_AStopDuringTheReadDropsTheRequest(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	f := newContextFixture(ctx, t, pool, "acme/owed-stop-during", 795)
	seedOwedRequest(ctx, t, f, createRequester(ctx, t, pool, "stop-during"))
	auth := &fakeReviewRequestAuthorizer{allowed: true}
	auth.onAsk = func() { requestStop(ctx, t, pool, f.sessionID) }
	rig := newOwedRig(ctx, t, pool, f.sessionID, nil, auth)

	if err := rig.actor.Send(ctx, TimerFired{Name: TimerOwedReviewRequest}); err != nil {
		t.Fatal(err)
	}
	mailboxBarrier(ctx, t, rig.actor)
	if n := len(auth.requests()); n != 1 {
		t.Fatalf("authorizer asked %d times, want 1", n)
	}
	if runs := reRuns(ctx, t, f); len(runs) != 0 {
		t.Fatalf("re-runs = %d, want none of a request a stop made during the read predates", len(runs))
	}
	if rows := owedRows(ctx, t, pool, f.sessionID); len(rows) != 0 {
		t.Fatalf("owed requests = %d, want the request dropped", len(rows))
	}
	if armed, _ := owedTimer(ctx, t, pool, f.sessionID); armed {
		t.Fatal("the owed timer outlived the request the stop dropped")
	}
	if n := len(dropNotices(ctx, t, f)); n != 0 {
		t.Fatalf("notices = %d, want none: a stop drops silently", n)
	}
}

// TestOwedReviewRequest_ARequesterDeletedBeforeTheMoveIsDroppedAndToldOnce:
// the requester's account is deleted while their button request waits
// behind another turn (technical plan §24.9). turns.requested_by keeps no
// key to users, so the turn still names the account; the dispatch that
// finds the request moved owes it as no one, rather than failing on
// owed_review_requests' key and rolling back on every evaluation: the
// attempt ends context_moved, the turn queued behind it starts, and the
// consumer drops the request -- no one is left to ask for it -- telling
// it once, without asking the authorizer or reading the pull request.
func TestOwedReviewRequest_ARequesterDeletedBeforeTheMoveIsDroppedAndToldOnce(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	f := newContextFixture(ctx, t, pool, "acme/owed-deleted-requester", 820)
	requester := createRequester(ctx, t, pool, "deleted")
	seedRunningTurn(ctx, t, f)
	attempt := seedPersonsAttempt(ctx, t, f, turn.RequestTriggerButton, requester, 0)
	followUpPrompt := "@narvi-bot and one more question"
	followUp, err := f.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: f.sessionID, Status: sqlcgen.TurnStatusPending, Prompt: &followUpPrompt})
	if err != nil {
		t.Fatal(err)
	}
	backdate(ctx, t, f, followUp.ID, 5)
	if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, requester); err != nil {
		t.Fatalf("delete the requester: %v", err)
	}
	auth := &fakeReviewRequestAuthorizer{allowed: true}
	rig := newOwedRig(ctx, t, pool, f.sessionID, movedReader(f), auth)

	endRunningTurn(ctx, t, f, rig)
	assertContextMoved(ctx, t, f, rig, attempt)
	rows := owedRows(ctx, t, pool, f.sessionID)
	if len(rows) != 1 || rows[0].RequestedBy.Valid || rows[0].MovedTurnID != attempt.ID {
		t.Fatalf("owed requests = %+v, want the attempt's request owed to no one", rows)
	}
	if got := waitForAttempt(ctx, t, f, followUp.ID); got.Status == sqlcgen.TurnStatusPending {
		t.Fatal("the turn queued behind the moved request never started: the session's dispatch is wedged")
	}
	fetchesBefore := rig.fetcher.prCalls()

	pumpUntilOwedServed(ctx, t, rig, f)
	if runs := reRuns(ctx, t, f); len(runs) != 0 {
		t.Fatalf("re-runs = %d, want none for a requester no longer known", len(runs))
	}
	if notices := dropNotices(ctx, t, f); len(notices) != 1 || !strings.Contains(notices[0], "can no longer request reviews") {
		t.Fatalf("notices = %q, want one saying the request was dropped for its requester", notices)
	}
	if n := len(auth.requests()); n != 0 {
		t.Fatalf("the authorizer was asked %d times about no one, want none", n)
	}
	if got := rig.fetcher.prCalls(); got != fetchesBefore {
		t.Fatalf("the pull request was read %d more times for a request that is dropped, want none", got-fetchesBefore)
	}
}

// TestOwedReviewRequest_TheBackoffDoublesWithTheRequestsAgeUpToItsBound
// pins the owed timer's backoff schedule (technical plan §24.9): fires_at
// moves to now plus the age of the request it served, held between
// DispatchRetryBackoff and DispatchRetryBackoffMax -- a fresh request comes
// back after the base, one half an hour old after half an hour, one three
// hours old after the bound.
func TestOwedReviewRequest_TheBackoffDoublesWithTheRequestsAgeUpToItsBound(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	timeouts := platform.DefaultTimeouts()

	for i, tc := range []struct {
		name string
		age  time.Duration
		want time.Duration
	}{
		{name: "a fresh request: the base", age: 0, want: timeouts.DispatchRetryBackoff},
		{name: "half an hour old: its age", age: 30 * time.Minute, want: 30 * time.Minute},
		{name: "three hours old: the bound", age: 3 * time.Hour, want: timeouts.DispatchRetryBackoffMax},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContextFixture(ctx, t, pool, fmt.Sprintf("acme/owed-backoff-age-%d", i), int32(830+i))
			if err := f.timers.ArmOwedReviewRequest(ctx, f.sessionID); err != nil {
				t.Fatal(err)
			}
			var since pgtype.Timestamptz
			if err := pool.QueryRow(ctx, `SELECT now() - make_interval(secs => $1)`, tc.age.Seconds()).Scan(&since); err != nil {
				t.Fatal(err)
			}
			if n, err := f.timers.BackOffOwedReviewRequest(ctx, f.sessionID, since, timeouts.DispatchRetryBackoff, timeouts.DispatchRetryBackoffMax); err != nil || n != 1 {
				t.Fatalf("BackOffOwedReviewRequest = %d rows (err %v), want 1", n, err)
			}
			var ahead float64
			if err := pool.QueryRow(ctx, `SELECT extract(epoch FROM fires_at - now()) FROM session_timers WHERE session_id = $1 AND name = $2`, f.sessionID, TimerOwedReviewRequest).Scan(&ahead); err != nil {
				t.Fatal(err)
			}
			if got := time.Duration(ahead * float64(time.Second)); got < tc.want-10*time.Second || got > tc.want+10*time.Second {
				t.Fatalf("the timer fires %v ahead, want about %v", got, tc.want)
			}
		})
	}
}

// TestOwedReviewRequest_TheConsumerDispatchesItsReRunItself: the delivery
// that inserts the re-run dispatches it in the same command, as every turn
// insert asks for its dispatch at once (technical plan §2): on a ready
// sandbox the re-run's prompt is sent with no further timer delivered.
func TestOwedReviewRequest_TheConsumerDispatchesItsReRunItself(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	f := newContextFixture(ctx, t, pool, "acme/owed-dispatch-itself", 840)
	seedOwedRequest(ctx, t, f, createRequester(ctx, t, pool, "dispatch-itself"))
	auth := &fakeReviewRequestAuthorizer{allowed: true}
	rig := newOwedRig(ctx, t, pool, f.sessionID, nil, auth)

	if err := rig.actor.Send(ctx, TimerFired{Name: TimerOwedReviewRequest}); err != nil {
		t.Fatal(err)
	}
	mailboxBarrier(ctx, t, rig.actor)
	runs := reRuns(ctx, t, f)
	if len(runs) != 1 || runs[0].Status == sqlcgen.TurnStatusPending {
		t.Fatalf("re-runs %+v, want one already dispatched by the delivery that inserted it", runs)
	}
	if n := sentPrompts(t, rig.commander); n != 1 {
		t.Fatalf("prompts sent = %d, want the re-run's", n)
	}
}

// TestOwedReviewRequest_ARequestWithNoPullRequestIsDroppedSilently: a
// request owed on a session that claims no pull request has nothing to be
// re-run against (technical plan §24.9): it is dropped without a notice --
// there is no pull request to post one on -- its workflow run cancelled and
// a debounce its owed term held woken, in the transaction that drops it.
func TestOwedReviewRequest_ARequestWithNoPullRequestIsDroppedSilently(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	f := newContextFixture(ctx, t, pool, "acme/owed-no-pull-request", 850)
	owed := seedOwedRequest(ctx, t, f, createRequester(ctx, t, pool, "no-pull-request"))
	stepRun := builtInReviewStepRun(ctx, t, pool, f.sessionID, owed.MovedTurnID)
	f.armHeldDebounce(ctx, t)
	if _, err := pool.Exec(ctx, `DELETE FROM github_pr_sessions WHERE session_id = $1`, f.sessionID); err != nil {
		t.Fatal(err)
	}
	auth := &fakeReviewRequestAuthorizer{allowed: true}
	rig := newOwedRig(ctx, t, pool, f.sessionID, nil, auth)

	if err := rig.actor.Send(ctx, TimerFired{Name: TimerOwedReviewRequest}); err != nil {
		t.Fatal(err)
	}
	mailboxBarrier(ctx, t, rig.actor)
	if rows := owedRows(ctx, t, pool, f.sessionID); len(rows) != 0 {
		t.Fatalf("owed requests = %d, want the request dropped", len(rows))
	}
	if armed, _ := owedTimer(ctx, t, pool, f.sessionID); armed {
		t.Fatal("the owed timer outlived the request it served")
	}
	if n := prNotices(ctx, t, f); n != 0 {
		t.Fatalf("pull request notices = %d, want none", n)
	}
	if runs := reRuns(ctx, t, f); len(runs) != 0 {
		t.Fatalf("re-runs = %d, want none", len(runs))
	}
	if status, _ := readStepRun(ctx, t, pool, stepRun); status != "cancelled" {
		t.Fatalf("the moved attempt's step is %s, want cancelled", status)
	}
	if _, due, _, ok := f.debounce(ctx, t); !ok || !due {
		t.Fatalf("the debounce the owed term held: armed %v due %v, want it woken by the drop", ok, due)
	}
}
