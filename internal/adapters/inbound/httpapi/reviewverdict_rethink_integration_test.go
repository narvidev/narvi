//go:build integration

// Integration tests for a defect class that comes back after a fix
// (technical plan §26.1) at the verdict endpoint (reviewverdict.go),
// against real Postgres: a whole verdict reporting a finding of the class of
// a finding whose fix already reached the head asks for a rethink, names
// that finding and the head in its comment, records it, and changes
// nothing else it answers.
package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// The findings of these tests: A, raised first and then fixed; B, of A's
// class unless a test says otherwise; C, of a class nothing fixed names.
const (
	rethinkPathA = "internal/foo/bar.go"
	rethinkPathB = "internal/queue/queue.go"
	rethinkPathC = "internal/cache/cache.go"
	rethinkTextA = "Acknowledges the delivery when the write failed."
	rethinkTextB = "Reports success when the flush failed."
	rethinkTextC = "Keeps every entry it ever read."
)

var (
	rethinkHashA = reviewpost.ComputeFindingIdentity(nil, rethinkPathA, rethinkTextA)
	rethinkHashB = reviewpost.ComputeFindingIdentity(nil, rethinkPathB, rethinkTextB)
	rethinkHashC = reviewpost.ComputeFindingIdentity(nil, rethinkPathC, rethinkTextC)
)

// rethinkFinding is a medium finding of class with repair scope local; A
// carries the suggestion apply-suggestion commits.
func rethinkFinding(path, text, class string) string {
	suggested := ""
	if path == rethinkPathA {
		suggested = `, "suggestedFix": "--- a/internal/foo/bar.go\n+++ b/internal/foo/bar.go\n@@ -1,2 +1,2 @@\n package foo\n-// old comment\n+// new comment\n"`
	}
	return `{"severity": "medium", "filePath": "` + path + `", "description": "` + text + `", "source": "primary", "defectClass": "` + class + `", "repairScope": "local"` + suggested + `}`
}

// newRethinkScene posts V1 at sha-1, a whole review reporting findings, on
// a pull request apply-suggestion can commit to and whose file under A the
// code host serves changed at sha-2.
func newRethinkScene(ctx context.Context, t *testing.T, repo string, findings ...string) fixScene {
	t.Helper()
	reader := &fakeFileReader{blobs: map[string]string{rethinkPathA + "@sha-1": "blob-1", rethinkPathA + "@sha-2": "blob-2"}}
	rig := newTestRig(t, func(r *testRig) {
		r.fileReader = reader
		r.sourceControl = &applySuggestionFakeSourceControl{content: "package foo\n// old comment\n", sha: "blob-1", exists: true}
	})
	const pr = 2700
	owner, _ := rig.createAuthenticatedUser(ctx, t)
	session := createOwnedGitHubReviewSessionWithBranch(ctx, t, rig, owner.ID, repo, pr, "widgets", "https://github.com/"+repo+".git", "pr-head-branch")
	createSandboxWithToken(ctx, t, rig, session.ID, "sandbox-bearer-token")
	s := fixScene{rig: rig, session: session.ID, repo: repo, pr: pr, hash: rethinkHashA, reader: reader}
	s.post(ctx, t, "sha-1", "v1", true, nil, reporting(findings...))
	return s
}

// reporting is a low verdict reporting findings.
func reporting(findings ...string) string {
	return openFindingsVerdictJSON("low", "["+strings.Join(findings, ", ")+"]", "")
}

// applyA commits A's suggestion through the endpoint.
func (s fixScene) applyA(ctx context.Context, t *testing.T) {
	t.Helper()
	_, token := createMaintainerWithGitHubToken(ctx, t, s.rig, "acting-maintainer-token")
	var applied restdtos.ApplySuggestionResponse
	if status := s.rig.doJSON(t, http.MethodPost, "/api/sessions/"+s.session.String()+"/review/findings/"+rethinkHashA+"/apply-suggestion", nil, &applied, token); status != http.StatusOK || !applied.Applied {
		t.Fatalf("apply A's suggestion: status %d, applied %v", status, applied.Applied)
	}
}

// rethinkOf is the earlier finding and the head stored on hash's row, each
// "<nil>" for NULL.
func (s fixScene) rethinkOf(ctx context.Context, t *testing.T, hash string) [2]string {
	t.Helper()
	var got [2]string
	if err := s.rig.pool.QueryRow(ctx, `SELECT COALESCE(rethink_after_identity, '<nil>'), COALESCE(rethink_after_head_sha, '<nil>')
		FROM review_findings WHERE repo_full_name = $1 AND pr_number = $2 AND identity_hash = $3`, s.repo, s.pr, hash).Scan(&got[0], &got[1]); err != nil {
		t.Fatalf("read %s's rethink columns: %v", hash[:12], err)
	}
	return got
}

// escalatedIn is what the newest verdict's history records for hash:
// "true", "false", "<nil>" for NULL, or "" with no row.
func (s fixScene) escalatedIn(ctx context.Context, t *testing.T, hash string) string {
	t.Helper()
	verdicts := readVerdictRows(ctx, t, s.rig, s.repo, s.pr)
	var got string
	if err := s.rig.pool.QueryRow(ctx, `SELECT COALESCE((SELECT COALESCE(rethink_escalated::text, '<nil>') FROM review_verdict_findings WHERE verdict_id = $1::uuid AND identity_hash = $2), '')`,
		verdicts[len(verdicts)-1].ID, hash).Scan(&got); err != nil {
		t.Fatalf("read the history of %s: %v", hash[:12], err)
	}
	return got
}

var notEscalated = [2]string{"<nil>", "<nil>"}

// rethinkAnswer is everything a verdict answers or decides that a repair
// scope must not change (§26.1), with the comment apart.
type rethinkAnswer struct {
	Class, Event, Risk, Tally             string
	SeverityB, StatusB, ScopeB, StandingB string
	RecordedScopeB                        string
	comment                               string
}

// answer reads the newest verdict's answer.
func (s fixScene) answer(ctx context.Context, t *testing.T, resp restdtos.PostReviewVerdictResponse) rethinkAnswer {
	t.Helper()
	var raw []byte
	if err := s.rig.pool.QueryRow(ctx, `SELECT payload FROM outbox WHERE session_id = $1 AND kind = 'github_verdict' ORDER BY created_at DESC, id DESC LIMIT 1`, s.session).Scan(&raw); err != nil {
		t.Fatalf("read the verdict's payload: %v", err)
	}
	var payload githubapi.VerdictPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal the verdict's payload: %v", err)
	}
	tally, err := json.Marshal(liveTally(ctx, t, s.rig, s.repo, s.pr))
	if err != nil {
		t.Fatalf("marshal the tally: %v", err)
	}
	a := rethinkAnswer{Class: string(resp.Shippable), Event: payload.Event, Risk: payload.RiskLevel, Tally: string(tally), comment: payload.Body}
	verdicts := readVerdictRows(ctx, t, s.rig, s.repo, s.pr)
	if err := s.rig.pool.QueryRow(ctx, `SELECT f.severity, f.status, f.repair_scope, h.standing, h.repair_scope
		FROM review_findings f JOIN review_verdict_findings h ON h.identity_hash = f.identity_hash AND h.verdict_id = $4::uuid
		WHERE f.repo_full_name = $1 AND f.pr_number = $2 AND f.identity_hash = $3`, s.repo, s.pr, rethinkHashB, verdicts[len(verdicts)-1].ID).
		Scan(&a.SeverityB, &a.StatusB, &a.ScopeB, &a.StandingB, &a.RecordedScopeB); err != nil {
		t.Fatalf("read B: %v", err)
	}
	return a
}

// TestPostReviewVerdict_ReturningClassAsksForARethink is the row's exit
// (§26.1): on a pull request whose finding A was fixed, by apply-suggestion
// or as the very verdict confirms it, a whole verdict reports B, new, of A's
// class. B asks for a rethink: its row names A and the head A's fix reached,
// the history records it, and the comment says why, while the scope the
// reviewer wrote stays stored. C, of a class nothing fixed names, keeps the
// reviewer's scope. Against the same verdict on the same pull request with A
// of another class, the class, the formal review event, the label's risk,
// the tally eligibility reads, B's severity, status and standing, and every
// other byte of the comment are the same.
func TestPostReviewVerdict_ReturningClassAsksForARethink(t *testing.T) {
	for i, tc := range []struct {
		name     string
		fix      func(ctx context.Context, t *testing.T, s fixScene)
		second   func(body string) string
		wantHead string
	}{
		{"A's suggestion was applied", func(ctx context.Context, t *testing.T, s fixScene) { s.applyA(ctx, t) }, func(body string) string { return body }, "new-commit-sha"},
		{"this verdict confirms A fixed", func(context.Context, *testing.T, fixScene) {}, func(body string) string { return withOutcomes(body, rethinkHashA[:12]) }, "sha-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			run := func(repo, classA string) (fixScene, rethinkAnswer) {
				s := newRethinkScene(ctx, t, repo, rethinkFinding(rethinkPathA, rethinkTextA, classA))
				tc.fix(ctx, t, s)
				resp := s.post(ctx, t, "sha-2", "v2", true, []string{rethinkHashA}, tc.second(reporting(
					rethinkFinding(rethinkPathB, rethinkTextB, "error_path"), rethinkFinding(rethinkPathC, rethinkTextC, "resource_bounds"))))
				return s, s.answer(ctx, t, resp)
			}
			suffix := string(rune('a' + i))
			s, got := run("acme/rethink-"+suffix, "error_path")
			control, want := run("acme/rethink-control-"+suffix, "data_integrity")

			if at := readFixedRow(ctx, t, s.rig, s.repo, s.pr, rethinkHashA).FixedHead; at != tc.wantHead {
				t.Errorf("A's fix is recorded at %s, want %s", at, tc.wantHead)
			}
			if after := s.rethinkOf(ctx, t, rethinkHashB); after != [2]string{rethinkHashA, tc.wantHead} {
				t.Errorf("B's rethink names %v, want A at %s", after, tc.wantHead)
			}
			if after := s.rethinkOf(ctx, t, rethinkHashC); after != notEscalated {
				t.Errorf("C's rethink names %v, want none", after)
			}
			if after := control.rethinkOf(ctx, t, rethinkHashB); after != notEscalated {
				t.Errorf("with A of another class, B's rethink names %v, want none", after)
			}
			for hash, want := range map[string]string{rethinkHashB: "true", rethinkHashC: "false"} {
				if in := s.escalatedIn(ctx, t, hash); in != want {
					t.Errorf("the history records %s for %s, want %s", in, hash[:12], want)
				}
			}

			note := "\n  - _(repair: rethink the approach, not this place; its class, error path, came back after finding `" + rethinkHashA[:12] + "` (`" + rethinkPathA + "`) was fixed at `" + tc.wantHead[:min(12, len(tc.wantHead))] + "`; the review said local)_"
			if !strings.Contains(got.comment, "`"+rethinkPathB+"`: "+rethinkTextB+note+"\n") {
				t.Errorf("B's line lacks %q:\n%s", note, got.comment)
			}
			if !strings.Contains(got.comment, "`"+rethinkPathC+"`: "+rethinkTextC+"\n") {
				t.Errorf("C's line carries a note:\n%s", got.comment)
			}
			got.comment = strings.Replace(got.comment, note, "", 1)
			if got != want {
				t.Errorf("the escalated verdict answered\n%+v\nwant, but for B's note, what the control answered\n%+v", got, want)
			}
			if got.ScopeB != "local" || got.RecordedScopeB != "local" {
				t.Errorf("B's scope is stored %q and recorded %q, want the reviewer's local", got.ScopeB, got.RecordedScopeB)
			}
		})
	}
}

// TestPostReviewVerdict_NoRethinkWhenNothingCameBack proves the verdicts
// that leave a finding of A's class with the reviewer's scope: A still
// open; B raised beside A, before A's fix, and restated after it; a head
// where A was stated, which ends A's fix in the same verdict; and a turn
// that is not a whole review.
func TestPostReviewVerdict_NoRethinkWhenNothingCameBack(t *testing.T) {
	a, b := rethinkFinding(rethinkPathA, rethinkTextA, "error_path"), rethinkFinding(rethinkPathB, rethinkTextB, "error_path")
	for i, tc := range []struct {
		name    string
		first   []string
		apply   bool
		head    string
		attempt bool
		want    string
	}{
		{"A is still open", []string{a}, false, "sha-2", true, "false"},
		{"B was raised beside A", []string{a, b}, true, "sha-2", true, "false"},
		{"the head is one where A was stated", []string{a}, true, "sha-1", true, "false"},
		{"the turn is not a whole review", []string{a}, true, "sha-2", false, "<nil>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := newRethinkScene(ctx, t, "acme/no-rethink-"+string(rune('a'+i)), tc.first...)
			if tc.apply {
				s.applyA(ctx, t)
			}
			s.post(ctx, t, tc.head, "v2", tc.attempt, nil, reporting(b))
			if after := s.rethinkOf(ctx, t, rethinkHashB); after != notEscalated {
				t.Errorf("B's rethink names %v, want none", after)
			}
			if in := s.escalatedIn(ctx, t, rethinkHashB); in != tc.want {
				t.Errorf("the history records %s for B, want %s", in, tc.want)
			}
			if comment := s.lastComment(ctx, t); strings.Contains(comment, "rethink") {
				t.Errorf("the comment asks for a rethink:\n%s", comment)
			}
		})
	}
}

// TestPostReviewVerdict_RethinkFollowsEachPublication proves an escalation
// is decided again at every publication of its finding and kept between
// them (§26.1): a verdict that does not report B carries its note over,
// without judging it; one that restates B after A's fix escalates it again;
// and one that also restates A, whose fix therefore did not hold, clears it.
func TestPostReviewVerdict_RethinkFollowsEachPublication(t *testing.T) {
	ctx := context.Background()
	a, b := rethinkFinding(rethinkPathA, rethinkTextA, "error_path"), rethinkFinding(rethinkPathB, rethinkTextB, "error_path")
	s := newRethinkScene(ctx, t, "acme/rethink-rounds", a)
	s.applyA(ctx, t)
	const note = "came back after finding `"
	for _, round := range []struct {
		head, id   string
		body       string
		want       [2]string
		wantRecord string
		wantNote   bool
	}{
		{"sha-2", "v2", reporting(b), [2]string{rethinkHashA, "new-commit-sha"}, "true", true},
		{"sha-3", "v3", validVerdictRequestJSON(), [2]string{rethinkHashA, "new-commit-sha"}, "<nil>", true},
		{"sha-4", "v4", reporting(b), [2]string{rethinkHashA, "new-commit-sha"}, "true", true},
		{"sha-5", "v5", reporting(a, b), notEscalated, "false", false},
	} {
		s.post(ctx, t, round.head, round.id, true, nil, round.body)
		if after := s.rethinkOf(ctx, t, rethinkHashB); after != round.want {
			t.Errorf("%s: B's rethink names %v, want %v", round.id, after, round.want)
		}
		if in := s.escalatedIn(ctx, t, rethinkHashB); in != round.wantRecord {
			t.Errorf("%s: the history records %s for B, want %s", round.id, in, round.wantRecord)
		}
		if comment := s.lastComment(ctx, t); strings.Contains(comment, note) != round.wantNote {
			t.Errorf("%s: the comment names an earlier finding = %v, want %v:\n%s", round.id, !round.wantNote, round.wantNote, comment)
		}
	}
	if row := readFixedRow(ctx, t, s.rig, s.repo, s.pr, rethinkHashA); row != (fixedRow{"open", "<nil>"}) {
		t.Errorf("A, restated, = %+v, want open with no head", row)
	}
}

// TestPostReviewVerdict_LiveRethinkWithholdsAShadowOnlyPath proves the
// comment the endpoint delivers live names an earlier finding only shadow
// reviews reported by its id, never by its file (§30.8).
func TestPostReviewVerdict_LiveRethinkWithholdsAShadowOnlyPath(t *testing.T) {
	ctx := context.Background()
	s := newRethinkScene(ctx, t, "acme/rethink-live", rethinkFinding(rethinkPathA, rethinkTextA, "error_path"))
	s.applyA(ctx, t)
	if _, err := s.rig.pool.Exec(ctx, `UPDATE review_findings SET live_seen_at = NULL WHERE repo_full_name = $1`, s.repo); err != nil {
		t.Fatalf("make A a finding only shadow reviews reported: %v", err)
	}
	if _, err := s.rig.repoSettings.UpsertLiveEgressEnabled(ctx, s.repo, true); err != nil {
		t.Fatalf("turn the repository's egress live: %v", err)
	}
	s.post(ctx, t, "sha-2", "v2", true, nil, reporting(rethinkFinding(rethinkPathB, rethinkTextB, "error_path")))
	var suppressed bool
	if err := s.rig.pool.QueryRow(ctx, `SELECT suppressed_in_shadow FROM outbox WHERE session_id = $1 AND kind = 'github_verdict' ORDER BY created_at DESC, id DESC LIMIT 1`, s.session).Scan(&suppressed); err != nil {
		t.Fatalf("read the delivery's mode: %v", err)
	}
	if suppressed {
		t.Fatal("the delivery is suppressed; the test needs a live one")
	}
	comment := s.lastComment(ctx, t)
	if !strings.Contains(comment, "came back after finding `"+rethinkHashA[:12]+"` was fixed at `new-commit-s`") {
		t.Errorf("the comment does not name A by its id alone:\n%s", comment)
	}
	if strings.Contains(comment, rethinkPathA) {
		t.Errorf("a live comment shows a file only shadow reviews named:\n%s", comment)
	}
}
