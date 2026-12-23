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

// TestPostReviewVerdict_RethinkAcrossVerdicts proves what becomes of an
// escalation after the verdict that made it (§26.1): a verdict that does not
// report B carries its note over, and one that is not whole and restates B
// judges nothing, so neither changes it; a whole verdict that restates B
// keeps it while A's fix holds. Once a verdict restates A, whose fix
// therefore did not hold, the comment no longer says B came back after it,
// and the next whole verdict that restates B ends the escalation.
func TestPostReviewVerdict_RethinkAcrossVerdicts(t *testing.T) {
	ctx := context.Background()
	a, b := rethinkFinding(rethinkPathA, rethinkTextA, "error_path"), rethinkFinding(rethinkPathB, rethinkTextB, "error_path")
	s := newRethinkScene(ctx, t, "acme/rethink-rounds", a)
	s.applyA(ctx, t)
	escalated := [2]string{rethinkHashA, "new-commit-sha"}
	for _, round := range []struct {
		head, id   string
		whole      bool
		body       string
		want       [2]string
		wantRecord string
		wantNote   bool
	}{
		{"sha-2", "v2", true, reporting(b), escalated, "true", true},
		{"sha-3", "v3", true, validVerdictRequestJSON(), escalated, "<nil>", true},
		{"sha-4", "v4", false, reporting(b), escalated, "<nil>", true},
		{"sha-5", "v5", true, reporting(b), escalated, "true", true},
		{"sha-6", "v6", true, reporting(a), escalated, "<nil>", false},
		{"sha-7", "v7", true, reporting(b), notEscalated, "false", false},
	} {
		s.post(ctx, t, round.head, round.id, round.whole, nil, round.body)
		s.expectRethink(ctx, t, round.id, round.want, round.wantRecord, round.wantNote)
	}
	if row := readFixedRow(ctx, t, s.rig, s.repo, s.pr, rethinkHashA); row != (fixedRow{"open", "<nil>"}) {
		t.Errorf("A, restated, = %+v, want open with no head", row)
	}
}

// TestPostReviewVerdict_SecondFixRevivesNoRethink proves an escalation made
// after a fix that did not hold stays ended when the earlier finding is fixed
// again (§26.1): B came back after nothing, since it was raised before the
// fix that held. The comment does not say it again, and the next whole
// verdict that restates B ends the escalation.
func TestPostReviewVerdict_SecondFixRevivesNoRethink(t *testing.T) {
	ctx := context.Background()
	a, b := rethinkFinding(rethinkPathA, rethinkTextA, "error_path"), rethinkFinding(rethinkPathB, rethinkTextB, "error_path")
	s := newRethinkScene(ctx, t, "acme/rethink-refixed", a)
	s.reader.blobs[rethinkPathA+"@sha-3"], s.reader.blobs[rethinkPathA+"@sha-4"] = "blob-3", "blob-4"
	s.applyA(ctx, t)
	escalated := [2]string{rethinkHashA, "new-commit-sha"}
	s.post(ctx, t, "sha-2", "v2", true, nil, reporting(b))
	s.expectRethink(ctx, t, "B raised after the first fix", escalated, "true", true)
	s.post(ctx, t, "sha-3", "v3", true, nil, reporting(a))
	s.expectRethink(ctx, t, "A restated", escalated, "<nil>", false)

	s.post(ctx, t, "sha-4", "v4", true, []string{rethinkHashA}, withOutcomes(validVerdictRequestJSON(), rethinkHashA[:12]))
	if row := readFixedRow(ctx, t, s.rig, s.repo, s.pr, rethinkHashA); row != (fixedRow{"fixed", "sha-4"}) {
		t.Fatalf("A = %+v, want confirmed fixed at sha-4", row)
	}
	s.expectRethink(ctx, t, "A fixed again", escalated, "<nil>", false)
	s.post(ctx, t, "sha-5", "v5", true, nil, reporting(b))
	s.expectRethink(ctx, t, "B restated after the second fix", notEscalated, "false", false)
}

// expectRethink checks what the newest verdict left of B: the earlier
// finding and head on its row, what the history records, and whether the
// comment says its class came back.
func (s fixScene) expectRethink(ctx context.Context, t *testing.T, after string, want [2]string, wantRecord string, wantNote bool) {
	t.Helper()
	if got := s.rethinkOf(ctx, t, rethinkHashB); got != want {
		t.Errorf("%s: B's rethink names %v, want %v", after, got, want)
	}
	if got := s.escalatedIn(ctx, t, rethinkHashB); got != wantRecord {
		t.Errorf("%s: the history records %q for B, want %q", after, got, wantRecord)
	}
	if comment := s.lastComment(ctx, t); strings.Contains(comment, "came back after finding") != wantNote {
		t.Errorf("%s: the comment says B's class came back = %v, want %v:\n%s", after, !wantNote, wantNote, comment)
	}
}

// postSeeded posts body as the verdict of the turn already seeded under
// messageID: a review that was running while something else happened.
func (s fixScene) postSeeded(t *testing.T, messageID, body string) {
	t.Helper()
	if status, _ := postReviewVerdict(t, s.rig, s.session.String(), "sandbox-bearer-token", "1", messageID, body); status != http.StatusCreated {
		t.Fatalf("post %s: status %d", messageID, status)
	}
}

// TestPostReviewVerdict_NoRethinkFromAReviewThatPredatesTheFix proves a
// review already running when a suggestion is applied raises nothing that
// came back (§26.1): it read a head without the fix. Nor does the next
// review turn what it raised into a class that came back by restating it,
// while a finding that next review raises, the fix before it, did.
func TestPostReviewVerdict_NoRethinkFromAReviewThatPredatesTheFix(t *testing.T) {
	ctx := context.Background()
	b := rethinkFinding(rethinkPathB, rethinkTextB, "error_path")
	s := newRethinkScene(ctx, t, "acme/rethink-in-flight", rethinkFinding(rethinkPathA, rethinkTextA, "error_path"))
	seedRefoundTurn(ctx, t, s.rig, s.session, "sha-2", "v2", true)
	s.applyA(ctx, t)
	s.postSeeded(t, "v2", reporting(b))
	s.expectRethink(ctx, t, "the review that predates the fix", notEscalated, "false", false)

	s.post(ctx, t, "new-commit-sha", "v3", true, nil, reporting(b, rethinkFinding(rethinkPathC, rethinkTextC, "error_path")))
	s.expectRethink(ctx, t, "the review of the fix, restating B", notEscalated, "false", true)
	if got := s.rethinkOf(ctx, t, rethinkHashC); got != [2]string{rethinkHashA, "new-commit-sha"} {
		t.Errorf("C, raised by the review of the fix, names %v, want A at new-commit-sha", got)
	}
}

// TestPostReviewVerdict_LateOlderVerdictJudgesNoRethink proves an older
// attempt's verdict, posted after a newer one's, judges no finding (§26.1),
// as it moves no status (§22.1.2): it escalates none it raises, though A's
// fix holds at the newer head, and it ends no escalation it restates.
func TestPostReviewVerdict_LateOlderVerdictJudgesNoRethink(t *testing.T) {
	a, b := rethinkFinding(rethinkPathA, rethinkTextA, "error_path"), rethinkFinding(rethinkPathB, rethinkTextB, "error_path")
	for i, tc := range []struct {
		name     string
		newer    string
		want     [2]string
		wantNote bool
	}{
		{"the older verdict raises B", validVerdictRequestJSON(), notEscalated, false},
		{"the older verdict restates B", reporting(b), [2]string{rethinkHashA, "new-commit-sha"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := newRethinkScene(ctx, t, "acme/rethink-late-"+string(rune('a'+i)), a)
			s.applyA(ctx, t)
			seedRefoundTurn(ctx, t, s.rig, s.session, "sha-1", "v2", true)
			s.post(ctx, t, "sha-2", "v3", true, nil, tc.newer)
			s.postSeeded(t, "v2", reporting(b))
			if got := s.rethinkOf(ctx, t, rethinkHashB); got != tc.want {
				t.Errorf("B's rethink names %v, want %v", got, tc.want)
			}
			if comment := s.lastComment(ctx, t); strings.Contains(comment, "came back after finding") != tc.wantNote {
				t.Errorf("the comment says B's class came back = %v, want %v:\n%s", !tc.wantNote, tc.wantNote, comment)
			}
			var judged int
			if err := s.rig.pool.QueryRow(ctx, `SELECT count(*) FROM review_verdict_findings f JOIN review_verdicts v ON v.id = f.verdict_id
				WHERE v.repo_full_name = $1 AND v.head_sha = 'sha-1' AND f.identity_hash = $2 AND f.rethink_escalated IS NOT NULL`, s.repo, rethinkHashB).Scan(&judged); err != nil {
				t.Fatalf("read the older verdict's history: %v", err)
			}
			if judged != 0 {
				t.Error("the history says the older verdict judged B")
			}
			if row := readFixedRow(ctx, t, s.rig, s.repo, s.pr, rethinkHashA); row != (fixedRow{"fix_applied", "new-commit-sha"}) {
				t.Errorf("A = %+v, want its applied fix kept", row)
			}
		})
	}
}

// TestPostReviewVerdict_DismissedFindingAsksForNoRethink proves a finding a
// person dismissed asks the author for nothing (§26.1): its escalation is not
// shown once it is dismissed, by a verdict that does not judge it, and the
// next whole verdict that restates it ends it.
func TestPostReviewVerdict_DismissedFindingAsksForNoRethink(t *testing.T) {
	ctx := context.Background()
	b := reporting(rethinkFinding(rethinkPathB, rethinkTextB, "error_path"))
	s := newRethinkScene(ctx, t, "acme/rethink-dismissed", rethinkFinding(rethinkPathA, rethinkTextA, "error_path"))
	s.applyA(ctx, t)
	escalated := [2]string{rethinkHashA, "new-commit-sha"}
	s.post(ctx, t, "sha-2", "v2", true, nil, b)
	s.expectRethink(ctx, t, "raised", escalated, "true", true)
	if _, err := s.rig.pool.Exec(ctx, `UPDATE review_findings SET status = 'rebutted', rebuttal_text = 'intended', rebutted_at = now(), rebutted_head_sha = 'sha-2'
		WHERE repo_full_name = $1 AND identity_hash = $2`, s.repo, rethinkHashB); err != nil {
		t.Fatalf("dismiss B: %v", err)
	}
	s.post(ctx, t, "sha-3", "v3", false, nil, b)
	s.expectRethink(ctx, t, "restated by a verdict that is not whole", escalated, "<nil>", false)
	s.post(ctx, t, "sha-4", "v4", true, nil, b)
	s.expectRethink(ctx, t, "restated by a whole verdict", notEscalated, "false", false)
	if comment := s.lastComment(ctx, t); !strings.Contains(comment, "rebutted earlier") {
		t.Errorf("the comment does not say B was rebutted:\n%s", comment)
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

// TestGetReviewReadout_ServesRepairAndRethink proves what the readout says
// of a finding's repair (§26.1): its class, the scope the server answers
// beside the one the reviewer wrote, a pattern's locator as it was written,
// and, for an escalated finding, the earlier one and the head its fix
// reached. Once that fix no longer holds, it serves the reviewer's scope
// alone, though the row still names the earlier finding, as the comment
// does. A finding that names no class or scope is served none.
func TestGetReviewReadout_ServesRepairAndRethink(t *testing.T) {
	ctx := context.Background()
	a := rethinkFinding(rethinkPathA, rethinkTextA, "error_path")
	const locator = "rg -n '<-done' internal/queue"
	b := `{"severity": "medium", "filePath": "` + rethinkPathB + `", "description": "` + rethinkTextB + `", "source": "primary", "defectClass": "error_path", "repairScope": "pattern", "repairLocator": "` + locator + `"}`
	const lowPath, lowText = "docs/queue.md", "The guide names a flag that was renamed."
	low := `{"severity": "low", "filePath": "` + lowPath + `", "description": "` + lowText + `", "source": "primary"}`
	s := newRethinkScene(ctx, t, "acme/readout-repair", a)
	s.applyA(ctx, t)
	s.post(ctx, t, "sha-2", "v2", true, nil, reporting(b, rethinkFinding(rethinkPathC, rethinkTextC, "resource_bounds"), low))

	_, token := s.rig.createAuthenticatedUser(ctx, t)
	// repairOf is what the readout serves of each finding's repair:
	// class/scope/reported/locator/earlier@head, "-" for an absent field.
	repairOf := func() map[string]string {
		t.Helper()
		var readout struct {
			Findings []struct {
				IdentityHash        string  `json:"identityHash"`
				DefectClass         *string `json:"defectClass"`
				RepairScope         *string `json:"repairScope"`
				ReportedRepairScope *string `json:"reportedRepairScope"`
				RepairLocator       *string `json:"repairLocator"`
				RethinkAfter        *struct {
					IdentityHash string  `json:"identityHash"`
					HeadSha      *string `json:"headSha"`
				} `json:"rethinkAfter"`
			} `json:"findings"`
		}
		if status := s.rig.doJSON(t, http.MethodGet, "/api/sessions/"+s.session.String()+"/review", nil, &readout, token); status != http.StatusOK {
			t.Fatalf("readout status = %d, want %d", status, http.StatusOK)
		}
		text := func(p *string) string {
			if p == nil {
				return "-"
			}
			return *p
		}
		got := make(map[string]string, len(readout.Findings))
		for _, f := range readout.Findings {
			after := "-"
			if f.RethinkAfter != nil {
				after = f.RethinkAfter.IdentityHash + "@" + text(f.RethinkAfter.HeadSha)
			}
			got[f.IdentityHash] = strings.Join([]string{text(f.DefectClass), text(f.RepairScope), text(f.ReportedRepairScope), text(f.RepairLocator), after}, "/")
		}
		return got
	}
	expect := func(when string, want map[string]string) {
		t.Helper()
		got := repairOf()
		for hash, w := range want {
			if got[hash] != w {
				t.Errorf("%s: finding %s is served %q, want %q", when, hash[:12], got[hash], w)
			}
		}
		if len(got) != len(want) {
			t.Errorf("%s: the readout lists %d findings, want %d", when, len(got), len(want))
		}
	}
	want := map[string]string{
		rethinkHashA: "error_path/local/local/-/-",
		rethinkHashB: "error_path/rethink/pattern/" + locator + "/" + rethinkHashA + "@new-commit-sha",
		rethinkHashC: "resource_bounds/local/local/-/-",
		reviewpost.ComputeFindingIdentity(nil, lowPath, lowText): "-/-/-/-/-",
	}
	expect("B's class came back after A's fix", want)

	if _, err := s.rig.pool.Exec(ctx, `UPDATE review_findings SET fixed_head_sha = NULL WHERE repo_full_name = $1 AND identity_hash = $2`, s.repo, rethinkHashA); err != nil {
		t.Fatalf("forget the head A's fix reached: %v", err)
	}
	if _, err := s.rig.pool.Exec(ctx, `UPDATE review_findings SET rethink_after_head_sha = NULL WHERE repo_full_name = $1 AND identity_hash = $2`, s.repo, rethinkHashB); err != nil {
		t.Fatalf("forget the head B names: %v", err)
	}
	want[rethinkHashB] = "error_path/rethink/pattern/" + locator + "/" + rethinkHashA + "@-"
	expect("no head was recorded", want)

	s.post(ctx, t, "sha-3", "v3", true, nil, reporting(a))
	if after := s.rethinkOf(ctx, t, rethinkHashB); after[0] != rethinkHashA {
		t.Fatalf("B's row names %v; the test needs it to still name A", after)
	}
	want[rethinkHashB] = "error_path/pattern/pattern/" + locator + "/-"
	expect("A's fix did not hold", want)
}
