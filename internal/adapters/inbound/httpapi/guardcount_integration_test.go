//go:build integration

package httpapi_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/httpapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/guardcount"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	"github.com/narvidev/narvi/internal/domain/guard"
)

// guardCounter is the sum of the named case counter's points whose labels
// include every one of match, as the process's metric reader reports it
// (httpapi.GuardCountReader). The counters are the
// process's, so a test reads them before and after what it does.
func guardCounter(ctx context.Context, t *testing.T, name string, match map[string]string) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := httpapi.GuardCountReader().Collect(ctx, &rm); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}
	var total int64
	for _, sm := range rm.ScopeMetrics {
		if sm.Scope.Name != "narvi/guardcount" {
			continue
		}
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("%s is a %T, want an int64 sum", name, m.Data)
			}
			for _, point := range sum.DataPoints {
				matches := true
				for k, want := range match {
					if got, ok := point.Attributes.Value(attribute.Key(k)); !ok || got.AsString() != want {
						matches = false
					}
				}
				if matches {
					total += point.Value
				}
			}
		}
	}
	return total
}

// guardCounts is the three case counters at the verdict host: every
// evaluation, every refusal and every host case, and one floor's own.
type guardCounts struct {
	evaluated, refused, hostCases int64
	floorEvaluated, floorRefused  int64
}

func readGuardCounts(ctx context.Context, t *testing.T, floor guard.Key, reason guard.Reason) guardCounts {
	t.Helper()
	host := map[string]string{"host": string(guard.HostVerdictPosted)}
	return guardCounts{
		evaluated:      guardCounter(ctx, t, "guard_cases_evaluated_total", host),
		refused:        guardCounter(ctx, t, "guard_cases_refused_total", host),
		hostCases:      guardCounter(ctx, t, "guard_host_cases_total", host),
		floorEvaluated: guardCounter(ctx, t, "guard_cases_evaluated_total", map[string]string{"host": string(guard.HostVerdictPosted), "guard": string(floor)}),
		floorRefused:   guardCounter(ctx, t, "guard_cases_refused_total", map[string]string{"host": string(guard.HostVerdictPosted), "guard": string(floor), "reason": string(reason)}),
	}
}

func (c guardCounts) minus(before guardCounts) guardCounts {
	return guardCounts{
		evaluated: c.evaluated - before.evaluated, refused: c.refused - before.refused, hostCases: c.hostCases - before.hostCases,
		floorEvaluated: c.floorEvaluated - before.floorEvaluated, floorRefused: c.floorRefused - before.floorRefused,
	}
}

// guardCaseRows is every guard_cases row of the pull request's case at
// head, by guard: its refusal's reason, empty when it did not refuse.
func guardCaseRows(ctx context.Context, t *testing.T, rig testRig, repoFullName string, prNumber int, head string) map[string]string {
	t.Helper()
	ref := guard.PullRequestSubject(repoFullName, prNumber, head).Ref
	rows, err := rig.pool.Query(ctx, `SELECT guard, COALESCE(refused_reason, '') FROM guard_cases WHERE host = $1 AND subject_kind = 'pull_request' AND subject_ref = $2 AND subject_rev = $3`,
		string(guard.HostVerdictPosted), ref, head)
	if err != nil {
		t.Fatalf("query guard_cases: %v", err)
	}
	out := map[string]string{}
	var scanErr error
	for rows.Next() {
		var g, reason string
		if scanErr = rows.Scan(&g, &reason); scanErr != nil {
			break
		}
		out[g] = reason
	}
	rows.Close()
	if scanErr != nil || rows.Err() != nil {
		t.Fatalf("read guard_cases: %v %v", scanErr, rows.Err())
	}
	return out
}

// floorRows is the guard_cases rows a verdict at the verdict host writes:
// the host's own, and every floor it evaluated, refused or not.
func floorRows(counterReview bool, refused map[guard.Key]guard.Reason) map[string]string {
	out := map[string]string{guard.HostCaseGuard: ""}
	for _, g := range guard.Registry() {
		if g.Family != guard.FamilyFloor || (g.Key == guard.FloorCounterReview && !counterReview) {
			continue
		}
		out[string(g.Key)] = string(refused[g.Key])
	}
	return out
}

// seedTurnAtHead creates a processing turn at headSHA, dispatched with
// messageID: the turn a verdict posted with that message id is attributed
// to.
func seedTurnAtHead(ctx context.Context, t *testing.T, rig testRig, sessionID pgtype.UUID, headSHA, messageID string) sqlcgen.Turn {
	t.Helper()
	created, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusProcessing, ReviewHeadSha: &headSHA, IsReviewAttempt: true})
	if err != nil {
		t.Fatalf("seed processing turn: %v", err)
	}
	updated, err := rig.turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{ID: created.ID, Status: sqlcgen.TurnStatusProcessing, DispatchedMessageID: &messageID})
	if err != nil {
		t.Fatalf("stamp dispatched_message_id: %v", err)
	}
	return updated
}

const misleadingDigest = `"descriptionAdequacy": "misleading",
			"adequacyExplanation": "The PR body claims a docs-only change; the diff rewrites the retry path."`

// TestPostReviewVerdict_EachFloorRefusesOnce drives every floor to refuse
// through the verdict endpoint, the production caller, with the default
// configuration, above a reported low risk's auto baseline (§33.6): the
// floor is counted refused once with its reason, every floor the verdict
// evaluated once, the host's case once -- and a second verdict at the same
// head counts nothing again. The coverage floor, the backstop, cannot be
// driven: the payload refuses the only value that would raise it, and
// nothing is recorded.
func TestPostReviewVerdict_EachFloorRefusesOnce(t *testing.T) {
	ctx := context.Background()
	httpapi.GuardCountReader()
	notRead := `{"severity": "high", "filePath": "internal/client/client.go", "description": "The client retries a call the dependency does not make idempotent.", "source": "primary", "couldNotRead": {"kind": "dependency_source", "reference": "example.com/client@v1.4.0"}}`
	for _, tc := range []struct {
		name   string
		floor  guard.Key
		reason guard.Reason
		deep   bool
		body   string
	}{
		{"premise questionable", guard.FloorPremise, "questionable", false,
			strings.Replace(validVerdictRequestJSON(), `"premise": "ok"`, `"premise": "questionable"`, 1)},
		{"premise not a pull request", guard.FloorPremise, "not_a_pr", false,
			strings.Replace(validVerdictRequestJSON(), `"premise": "ok"`, `"premise": "not_a_pr"`, 1)},
		{"a misleading description", guard.FloorDescriptionAdequacy, "misleading", false,
			strings.Replace(validVerdictRequestJSON(), `"descriptionAdequacy": "ok",
			"adequacyExplanation": "The PR body accurately describes the retry helper this diff adds."`, misleadingDigest, 1)},
		{"a counter-review skipped on the deep path", guard.FloorCounterReview, "skipped", true, deepPathVerdictRequestJSON("skipped")},
		{"an open finding", guard.FloorOpenFindings, guard.ReasonPresent, false,
			openFindingsVerdictJSON("low", "["+findingJSON("medium", "internal/retry/retry.go", "The retry loop never stops on a cancelled context.")+"]", "")},
		{"a finding resting on what the reviewer could not read", guard.FloorCouldNotRead, guard.ReasonPresent, false,
			openFindingsVerdictJSON("low", "["+notRead+"]", "")},
		{"contested points", guard.FloorContestedPoints, guard.ReasonPresent, false,
			openFindingsVerdictJSON("low", "", "The counter-reviewer holds that the retry masks a data race.")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			const repo, pr, head = "acme/guard-floors", 270, "sha-guard-floor"
			session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
			if tc.deep {
				seedProcessingDeepPathTurn(ctx, t, rig, session.ID, head, 1)
			} else {
				seedHeadTurn(ctx, t, rig, session.ID, head, autoapproval.CurrentPolicyVersion)
			}
			if !strings.Contains(tc.body, `"riskLevel": "low"`) {
				t.Fatal("fixture: the verdict must report a low risk, so the baseline is auto")
			}

			before := readGuardCounts(ctx, t, tc.floor, tc.reason)
			for post := 1; post <= 2; post++ {
				status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, tc.body)
				if status != http.StatusCreated || resp.Shippable == restdtos.PostReviewVerdictResponseShippableAuto {
					t.Fatalf("post %d: status %d, class %q; want 201 and a class above auto", post, status, resp.Shippable)
				}
				got := readGuardCounts(ctx, t, tc.floor, tc.reason).minus(before)
				evaluated := int64(6)
				if tc.deep {
					evaluated = 7
				}
				if want := (guardCounts{evaluated: evaluated, refused: 1, hostCases: 1, floorEvaluated: 1, floorRefused: 1}); got != want {
					t.Errorf("post %d: counted %+v, want %+v (one case, whichever post)", post, got, want)
				}
			}
			if got, want := guardCaseRows(ctx, t, rig, repo, pr, head), floorRows(tc.deep, map[guard.Key]guard.Reason{tc.floor: tc.reason}); !reflect.DeepEqual(got, want) {
				t.Errorf("guard_cases rows %v, want %v", got, want)
			}
		})
	}

	t.Run("the coverage backstop cannot be driven", func(t *testing.T) {
		rig := newTestRig(t)
		const repo, pr, head = "acme/guard-coverage", 271, "sha-guard-coverage"
		session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
		seedHeadTurn(ctx, t, rig, session.ID, head, autoapproval.CurrentPolicyVersion)
		before := readGuardCounts(ctx, t, guard.FloorTestsCoverage, guard.ReasonUnrecognized)
		body := strings.Replace(validVerdictRequestJSON(), `"testsCoverage": "adequate"`, `"testsCoverage": "unknown"`, 1)
		if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, body); status != http.StatusBadRequest {
			t.Fatalf("an unrecognized coverage value: status %d, want 400 (the payload's enum refuses it before the floor runs)", status)
		}
		if got := readGuardCounts(ctx, t, guard.FloorTestsCoverage, guard.ReasonUnrecognized).minus(before); got != (guardCounts{}) {
			t.Errorf("a refused payload counted %+v, want nothing", got)
		}
		if got := guardCaseRows(ctx, t, rig, repo, pr, head); len(got) != 0 {
			t.Errorf("a refused payload recorded %v, want nothing", got)
		}
	})
}

// TestPostReviewVerdict_SecondHeadIsASecondCase: the same verdict at a new
// head of the pull request is a new case, counted again; the first head's
// case is unchanged.
func TestPostReviewVerdict_SecondHeadIsASecondCase(t *testing.T) {
	ctx := context.Background()
	httpapi.GuardCountReader()
	rig := newTestRig(t)
	const repo, pr = "acme/guard-heads", 272
	session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
	body := strings.Replace(validVerdictRequestJSON(), `"premise": "ok"`, `"premise": "questionable"`, 1)
	reason := guard.Reason("questionable")

	before := readGuardCounts(ctx, t, guard.FloorPremise, reason)
	first := seedTurnAtHead(ctx, t, rig, session.ID, "sha-first", "guard-first-head")
	for range 2 {
		if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", "guard-first-head", body); status != http.StatusCreated {
			t.Fatalf("first head: status %d", status)
		}
	}
	// One processing turn per session: the first review ends before the
	// pull request's next head is reviewed.
	firstMessageID := "guard-first-head"
	if _, err := rig.turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{ID: first.ID, Status: sqlcgen.TurnStatusCompleted, DispatchedMessageID: &firstMessageID}); err != nil {
		t.Fatalf("complete the first review's turn: %v", err)
	}
	seedTurnAtHead(ctx, t, rig, session.ID, "sha-second", "guard-second-head")
	if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", "guard-second-head", body); status != http.StatusCreated {
		t.Fatalf("second head: status %d", status)
	}

	got := readGuardCounts(ctx, t, guard.FloorPremise, reason).minus(before)
	if want := (guardCounts{evaluated: 12, refused: 2, hostCases: 2, floorEvaluated: 2, floorRefused: 2}); got != want {
		t.Errorf("counted %+v, want %+v (two heads, two cases)", got, want)
	}
	want := floorRows(false, map[guard.Key]guard.Reason{guard.FloorPremise: reason})
	for _, head := range []string{"sha-first", "sha-second"} {
		if got := guardCaseRows(ctx, t, rig, repo, pr, head); !reflect.DeepEqual(got, want) {
			t.Errorf("head %s: rows %v, want %v", head, got, want)
		}
	}
}

// TestPostReviewVerdict_LightVerdictLeavesCounterReviewUnevaluated: a light
// review never reads the counter-review floor, so it is not evaluated --
// no row, no count -- while every other floor is.
func TestPostReviewVerdict_LightVerdictLeavesCounterReviewUnevaluated(t *testing.T) {
	ctx := context.Background()
	httpapi.GuardCountReader()
	rig := newTestRig(t)
	const repo, pr, head = "acme/guard-light", 273, "sha-guard-light"
	session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
	seedHeadTurn(ctx, t, rig, session.ID, head, autoapproval.CurrentPolicyVersion)

	before := readGuardCounts(ctx, t, guard.FloorCounterReview, "skipped")
	status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, validVerdictRequestJSON())
	if status != http.StatusCreated || resp.Shippable != restdtos.PostReviewVerdictResponseShippableAuto {
		t.Fatalf("status %d, class %q; want 201 and auto", status, resp.Shippable)
	}
	got := readGuardCounts(ctx, t, guard.FloorCounterReview, "skipped").minus(before)
	if want := (guardCounts{evaluated: 6, hostCases: 1}); got != want {
		t.Errorf("counted %+v, want %+v (six floors evaluated, the counter-review floor not among them)", got, want)
	}
	if got, want := guardCaseRows(ctx, t, rig, repo, pr, head), floorRows(false, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("rows %v, want %v", got, want)
	}
}

// failingGuardStore is a case store whose every record fails.
type failingGuardStore struct{}

func (failingGuardStore) Record(context.Context, narvipg.GuardCase) ([]narvipg.GuardCaseChange, error) {
	return nil, errors.New("guard_cases unavailable")
}

// verdictOutcome is everything a verdict post answers and stores: the
// response, the stored verdict's class, risks and blockers, and the
// comment the outbox delivers.
type verdictOutcome struct {
	status    int
	response  restdtos.PostReviewVerdictResponse
	shippable string
	risk      string
	blockers  string
	comment   string
}

// TestPostReviewVerdict_CountingNeverDecides proves decision 15 of §33.6
// through the endpoint: with the recorder working, with its store failing
// on every record, and with no recorder at all, a verdict's answer, its
// stored class, risk and blockers, and its comment are the same; only the
// working recorder leaves a case.
func TestPostReviewVerdict_CountingNeverDecides(t *testing.T) {
	ctx := context.Background()
	httpapi.GuardCountReader()
	const repo, pr, head = "acme/guard-never-decides", 274, "sha-guard-never-decides"
	body := openFindingsVerdictJSON("low", "["+findingJSON("high", "internal/retry/retry.go", "The retry loop never stops on a cancelled context.")+"]", "")
	body = strings.Replace(body, `"premise": "ok"`, `"premise": "questionable"`, 1)

	outcomes := map[string]verdictOutcome{}
	rowsRecorded := map[string]int{}
	for _, tc := range []struct {
		name     string
		recorder func(rig testRig) *guardcount.Recorder
	}{
		{"working", func(rig testRig) *guardcount.Recorder { return guardcount.NewRecorder(rig.pool) }},
		{"store failing", func(testRig) *guardcount.Recorder { return guardcount.NewRecorderWithStore(failingGuardStore{}) }},
		{"absent", func(testRig) *guardcount.Recorder { return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t, func(r *testRig) { r.guardCount = tc.recorder(*r) })
			session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
			seedHeadTurn(ctx, t, rig, session.ID, head, autoapproval.CurrentPolicyVersion)

			var out verdictOutcome
			out.status, out.response = postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, body)
			if out.status != http.StatusCreated {
				t.Fatalf("status %d, want 201", out.status)
			}
			if err := rig.pool.QueryRow(ctx, `SELECT shippable, risk_level || '/' || COALESCE(reported_risk_level, ''), COALESCE(shippable_blockers::text, '') FROM review_verdicts WHERE repo_full_name = $1 AND pr_number = $2`, repo, pr).
				Scan(&out.shippable, &out.risk, &out.blockers); err != nil {
				t.Fatalf("read the stored verdict: %v", err)
			}
			out.comment = verdictOutboxBody(ctx, t, rig, session.ID)
			outcomes[tc.name] = out
			rowsRecorded[tc.name] = len(guardCaseRows(ctx, t, rig, repo, pr, head))
		})
	}

	working := outcomes["working"]
	if working.shippable == "auto" || working.comment == "" {
		t.Fatalf("fixture: the working post %+v should raise the class and leave a comment", working)
	}
	for _, name := range []string{"store failing", "absent"} {
		if !reflect.DeepEqual(outcomes[name], working) {
			t.Errorf("recorder %s: the post answered and stored\n%+v\nwith the recorder working:\n%+v", name, outcomes[name], working)
		}
	}
	if want := map[string]int{"working": 7, "store failing": 0, "absent": 0}; !reflect.DeepEqual(rowsRecorded, want) {
		t.Errorf("guard_cases rows by recorder %v, want %v", rowsRecorded, want)
	}
}

// TestPostReviewVerdict_RolledBackPostCountsNothing: a verdict whose
// transaction fails after its class was computed -- here its
// review_verdicts insert, refused by a trigger this test installs -- is
// answered 500 and records and counts nothing: the case is recorded only
// after the commit.
func TestPostReviewVerdict_RolledBackPostCountsNothing(t *testing.T) {
	ctx := context.Background()
	httpapi.GuardCountReader()
	rig := newTestRig(t)
	const repo, pr, head = "acme/guard-rolled-back", 275, "sha-guard-rolled-back"
	if _, err := rig.pool.Exec(ctx, `CREATE OR REPLACE FUNCTION guard_test_refuse_verdict() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'refused by the guard counting test'; END $$`); err != nil {
		t.Fatalf("create the refusing function: %v", err)
	}
	if _, err := rig.pool.Exec(ctx, `CREATE TRIGGER guard_test_refuse_verdict BEFORE INSERT ON review_verdicts FOR EACH ROW WHEN (NEW.repo_full_name = 'acme/guard-rolled-back') EXECUTE FUNCTION guard_test_refuse_verdict()`); err != nil {
		t.Fatalf("create the refusing trigger: %v", err)
	}
	t.Cleanup(func() {
		if _, err := rig.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS guard_test_refuse_verdict ON review_verdicts; DROP FUNCTION IF EXISTS guard_test_refuse_verdict()`); err != nil {
			t.Errorf("drop the refusing trigger: %v", err)
		}
	})
	session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
	seedHeadTurn(ctx, t, rig, session.ID, head, autoapproval.CurrentPolicyVersion)
	body := strings.Replace(validVerdictRequestJSON(), `"premise": "ok"`, `"premise": "questionable"`, 1)

	before := readGuardCounts(ctx, t, guard.FloorPremise, "questionable")
	if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, body); status != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500 (the insert is refused)", status)
	}
	if got := readGuardCounts(ctx, t, guard.FloorPremise, "questionable").minus(before); got != (guardCounts{}) {
		t.Errorf("a rolled-back post counted %+v, want nothing", got)
	}
	if got := guardCaseRows(ctx, t, rig, repo, pr, head); len(got) != 0 {
		t.Errorf("a rolled-back post recorded %v, want nothing", got)
	}
}
