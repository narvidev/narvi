//go:build integration

// Integration tests for the confirmed fix and its lapse at the
// verdict endpoint (reviewverdict.go), against real Postgres (technical
// plan §22.1.2): a whole review given a finding states it fixed after the
// file under it changed since the head where it was raised, and the
// finding stops blocking; every guard failing alone leaves it as it was;
// a head back where it was stated, a restatement and a rebuttal end the
// confirmation. The code host is a fake that serves a blob per file and
// head.
package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/ports"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// fakeFileReader serves a finding's file at a head: blobs[path@ref] is its
// blob sha, a path@ref it does not hold does not exist there, and fail
// fails every read.
type fakeFileReader struct {
	mu    sync.Mutex
	blobs map[string]string
	fail  bool
	reads int
}

func (f *fakeFileReader) GetFileContent(_ context.Context, spec ports.GetFileContentSpec) (string, string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.fail {
		return "", "", false, errors.New("the code host is down")
	}
	sha, ok := f.blobs[spec.Path+"@"+spec.Ref]
	return "content", sha, ok, nil
}

// fixedRow is one review_findings row's status and confirming head.
type fixedRow struct {
	Status, FixedHead string
}

// readFixedRow reads one finding's status and fixed_head_sha ("<nil>" for
// NULL).
func readFixedRow(ctx context.Context, t *testing.T, rig testRig, repo string, pr int32, hash string) fixedRow {
	t.Helper()
	var r fixedRow
	if err := rig.pool.QueryRow(ctx, `SELECT status, COALESCE(fixed_head_sha, '<nil>') FROM review_findings WHERE repo_full_name = $1 AND pr_number = $2 AND identity_hash = $3`, repo, pr, hash).Scan(&r.Status, &r.FixedHead); err != nil {
		t.Fatalf("read finding %s: %v", hash[:12], err)
	}
	return r
}

// liveTally is the one tally the decision inbox, a person's Merge click
// and the auto-merge worker read.
func liveTally(ctx context.Context, t *testing.T, rig testRig, repo string, pr int32) reviewpost.OpenFindingTally {
	t.Helper()
	tally, err := appreviewverdict.CountOpenFindings(ctx, narvipg.NewReviewFindingStore(rig.pool), repo, pr)
	if err != nil {
		t.Fatalf("count the open findings: %v", err)
	}
	return tally
}

// fixScene is one pull request with finding F reported at sha-1 by a whole
// review, the file serving blob-1 there.
type fixScene struct {
	rig     testRig
	session pgtype.UUID
	repo    string
	pr      int32
	f, hash string
	reader  *fakeFileReader
}

const fixedFilePath = "internal/webhooks/routes.go"

// newFixScene posts V1 at sha-1, a whole review reporting F high, whose
// upsert is F's first publication, on a rig whose code host serves the
// file at sha-1 as blob-1.
func newFixScene(ctx context.Context, t *testing.T, repo string, pr int32) fixScene {
	t.Helper()
	return newFixSceneReading(ctx, t, repo, pr, true)
}

// newFixSceneReading is newFixScene with a code-host reader on the rig when
// withReader, none otherwise.
func newFixSceneReading(ctx context.Context, t *testing.T, repo string, pr int32, withReader bool) fixScene {
	t.Helper()
	reader := &fakeFileReader{blobs: map[string]string{fixedFilePath + "@sha-1": "blob-1"}}
	rig := newTestRig(t, func(r *testRig) {
		if withReader {
			r.fileReader = reader
		}
	})
	session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
	f, hash := historyFinding("high", fixedFilePath, "A delivery with no signature header is treated as unsigned.")
	s := fixScene{rig: rig, session: session.ID, repo: repo, pr: pr, f: f, hash: hash, reader: reader}
	s.post(ctx, t, "sha-1", "v1", true, nil, openFindingsVerdictJSON("low", "["+f+"]", ""))
	return s
}

// post seeds a turn at head, dispatched under messageID (a review attempt
// when attempt), given the identities in given, and posts body as its
// verdict.
func (s fixScene) post(ctx context.Context, t *testing.T, head, messageID string, attempt bool, given []string, body string) restdtos.PostReviewVerdictResponse {
	t.Helper()
	seedRefoundTurn(ctx, t, s.rig, s.session, head, messageID, attempt)
	if given != nil {
		setGiven(ctx, t, s.rig, s.session, messageID, given)
	}
	status, resp := postReviewVerdict(t, s.rig, s.session.String(), "sandbox-bearer-token", "1", messageID, body)
	if status != http.StatusCreated {
		t.Fatalf("post at %s: status %d", head, status)
	}
	return resp
}

// statesFixed is a verdict reporting nothing that states F fixed.
func (s fixScene) statesFixed() string {
	return withOutcomes(validVerdictRequestJSON(), s.hash[:12])
}

// lastComment is the body of the newest verdict comment of the session.
func (s fixScene) lastComment(ctx context.Context, t *testing.T) string {
	t.Helper()
	var body string
	if err := s.rig.pool.QueryRow(ctx, `SELECT payload->>'body' FROM outbox WHERE session_id = $1 AND kind = 'github_verdict' ORDER BY created_at DESC, id DESC LIMIT 1`, s.session).Scan(&body); err != nil {
		t.Fatalf("read the last comment: %v", err)
	}
	return body
}

// TestPostReviewVerdict_ConfirmedFixClearsTheFinding is the row's first
// exit (§22.1.2's amendment): a manual fix push and a confirming whole
// re-review clear the finding, with no rebuttal. V1 at sha-1 reports F; the
// file changes at sha-2; V2, whole, at sha-2, its turn given F, states F
// fixed: F is fixed at sha-2, the class counts nothing, the live tally the
// inbox, the click and the worker read counts nothing, the history records
// V2's outcome on an answered row, the comment lists F, and the readout
// serves F fixed at sha-2.
func TestPostReviewVerdict_ConfirmedFixClearsTheFinding(t *testing.T) {
	ctx := context.Background()
	s := newFixScene(ctx, t, "acme/confirmed-fix", 2381)
	if tally := liveTally(ctx, t, s.rig, s.repo, s.pr); tally.Open.High != 1 {
		t.Fatalf("after V1, the tally counts %+v, want F's one high", tally.Open)
	}
	s.reader.blobs[fixedFilePath+"@sha-2"] = "blob-2"

	resp := s.post(ctx, t, "sha-2", "v2", true, []string{s.hash}, s.statesFixed())

	if got := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash); got != (fixedRow{"fixed", "sha-2"}) {
		t.Errorf("F = %+v, want fixed at sha-2", got)
	}
	if resp.Shippable != restdtos.PostReviewVerdictResponseShippableAuto {
		t.Errorf("V2's class = %q, want auto: F no longer counts", resp.Shippable)
	}
	if tally := liveTally(ctx, t, s.rig, s.repo, s.pr); tally.Open.High+tally.Open.Medium+tally.Open.Low != 0 || len(tally.Dismissed) != 0 {
		t.Errorf("the live tally = %+v, want nothing counted", tally)
	}
	verdicts := readVerdictRows(ctx, t, s.rig, s.repo, s.pr)
	if got := readOutcomeHistory(ctx, t, s.rig, verdicts[1].ID)[s.hash]; got != (outcomeRow{"answered", "high", "fixed", "resolved", "fixed"}) {
		t.Errorf("V2's history row for F = %+v, want answered, fixed, resolved, outcome fixed", got)
	}
	if comment := s.lastComment(ctx, t); !strings.Contains(comment, "**Confirmed fixed by this review (1):**") || !strings.Contains(comment, "A delivery with no signature header is treated as unsigned.") {
		t.Errorf("V2's comment does not list F confirmed fixed:\n%s", comment)
	}
	_, reader := s.rig.createAuthenticatedUser(ctx, t)
	var readout restdtos.ReviewReadout
	if status := s.rig.doJSON(t, http.MethodGet, "/api/sessions/"+s.session.String()+"/review", nil, &readout, reader); status != http.StatusOK {
		t.Fatalf("readout status = %d, want %d", status, http.StatusOK)
	}
	for _, f := range readout.Findings {
		if f.IdentityHash == s.hash && (f.Status != restdtos.ReviewReadoutFindingStatusFixed || f.FixedHeadSha == nil || *f.FixedHeadSha != "sha-2" || f.Standing != restdtos.ReviewReadoutFindingStandingResolved) {
			t.Errorf("the readout serves F as %+v, want fixed at sha-2, resolved", f)
		}
	}
}

// TestPostReviewVerdict_ConfirmationNeedsEveryGuard: each guard failing
// alone leaves F open and counted -- silence, a turn not given F, a verdict
// that is not whole (a follow-up mention's), the file unchanged, the file
// unread (a failed read, no reader), F reported by the same verdict, a
// history that does not hold F's first publication, a head where F was
// stated. The outcome is recorded all the same.
func TestPostReviewVerdict_ConfirmationNeedsEveryGuard(t *testing.T) {
	for i, tc := range []struct {
		name  string
		setup func(t *testing.T, s *fixScene)
		head  string
		turn  func(s fixScene) (attempt bool, given []string, body string)
	}{
		{"silence", nil, "sha-2", func(s fixScene) (bool, []string, string) { return true, []string{s.hash}, validVerdictRequestJSON() }},
		{"a turn not given F", nil, "sha-2", func(s fixScene) (bool, []string, string) { return true, []string{}, s.statesFixed() }},
		{"not whole", nil, "sha-2", func(s fixScene) (bool, []string, string) { return false, []string{s.hash}, s.statesFixed() }},
		{"the file unchanged", func(_ *testing.T, s *fixScene) { s.reader.blobs[fixedFilePath+"@sha-2"] = "blob-1" }, "sha-2", func(s fixScene) (bool, []string, string) { return true, []string{s.hash}, s.statesFixed() }},
		{"a failed read", func(_ *testing.T, s *fixScene) { s.reader.fail = true }, "sha-2", func(s fixScene) (bool, []string, string) { return true, []string{s.hash}, s.statesFixed() }},
		{"reported by the same verdict", nil, "sha-2", func(s fixScene) (bool, []string, string) {
			return true, []string{s.hash}, withOutcomes(openFindingsVerdictJSON("low", "["+s.f+"]", ""), s.hash[:12])
		}},
		{"history incomplete", func(t *testing.T, s *fixScene) {
			if _, err := s.rig.pool.Exec(context.Background(), `UPDATE review_verdict_findings SET first_publication = false WHERE identity_hash = $1`, s.hash); err != nil {
				t.Fatalf("drop F's first publication: %v", err)
			}
		}, "sha-2", func(s fixScene) (bool, []string, string) { return true, []string{s.hash}, s.statesFixed() }},
		// F restated at sha-3 (its baseline, blob-3), then a verdict back
		// at sha-1, where V1 stated it: the file differs from the
		// baseline, but the head is one where F was stated.
		{"a head where F was stated", func(t *testing.T, s *fixScene) {
			s.reader.blobs[fixedFilePath+"@sha-3"] = "blob-3"
			s.post(context.Background(), t, "sha-3", "v1b", true, nil, openFindingsVerdictJSON("low", "["+s.f+"]", ""))
		}, "sha-1", func(s fixScene) (bool, []string, string) { return true, []string{s.hash}, s.statesFixed() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := newFixScene(ctx, t, fmt.Sprintf("acme/fix-guard-%d", i), int32(2390+i))
			s.reader.blobs[fixedFilePath+"@sha-2"] = "blob-2"
			if tc.setup != nil {
				tc.setup(t, &s)
			}
			attempt, given, body := tc.turn(s)
			s.post(ctx, t, tc.head, "v2", attempt, given, body)
			if got := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash); got != (fixedRow{"open", "<nil>"}) {
				t.Errorf("F = %+v, want open, no confirming head", got)
			}
			if tally := liveTally(ctx, t, s.rig, s.repo, s.pr); tally.Open.High != 1 {
				t.Errorf("the live tally = %+v, want F's one high", tally.Open)
			}
			if comment := s.lastComment(ctx, t); strings.Contains(comment, "Confirmed fixed by this review") {
				t.Errorf("the comment says a fix was confirmed:\n%s", comment)
			}
		})
	}

	t.Run("no reader", func(t *testing.T) {
		ctx := context.Background()
		s := newFixSceneReading(ctx, t, "acme/fix-guard-no-reader", 2399, false)
		s.reader.blobs[fixedFilePath+"@sha-2"] = "blob-2"
		s.post(ctx, t, "sha-2", "v2", true, []string{s.hash}, s.statesFixed())
		if got := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash); got.Status != "open" {
			t.Errorf("F = %+v with no code-host reader, want open", got)
		}
	})
}

// TestPostReviewVerdict_RebuttedThenFixedThenConfirmed is the row's third
// exit: F rebutted at sha-1 (the rebuttal records its head), the file
// changes at sha-2, and a whole verdict at sha-2 states F fixed: F is
// fixed, and no longer dismissed, so dismissed_findings lists nothing.
// The file unchanged since the rebuttal, or a rebuttal with no recorded
// head, leaves F rebutted.
func TestPostReviewVerdict_RebuttedThenFixedThenConfirmed(t *testing.T) {
	for i, tc := range []struct {
		name       string
		headAtSHA2 string
		recorded   bool
		want       string
	}{
		{"the file changed after the rebuttal", "blob-2", true, "fixed"},
		{"the file unchanged at sha-2", "blob-1", true, "rebutted"},
		{"a rebuttal with no recorded head", "blob-2", false, "rebutted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := newFixScene(ctx, t, fmt.Sprintf("acme/rebutted-fixed-%d", i), int32(2400+i))
			findings := narvipg.NewReviewFindingStore(s.rig.pool)
			var err error
			if tc.recorded {
				head := "sha-1"
				_, err = findings.MarkRebuttedAt(ctx, s.repo, s.pr, s.hash, "Handled before this route.", pgtype.UUID{}, &head)
			} else {
				_, err = findings.MarkRebutted(ctx, s.repo, s.pr, s.hash, "Handled before this route.", pgtype.UUID{})
			}
			if err != nil {
				t.Fatalf("rebut F: %v", err)
			}
			if tally := liveTally(ctx, t, s.rig, s.repo, s.pr); len(tally.Dismissed) != 1 {
				t.Fatalf("after the rebuttal, dismissed = %v, want F", tally.Dismissed)
			}
			s.reader.blobs[fixedFilePath+"@sha-2"] = tc.headAtSHA2
			s.post(ctx, t, "sha-2", "v2", true, []string{s.hash}, s.statesFixed())
			if got := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash); got.Status != tc.want {
				t.Errorf("F = %+v, want %s", got, tc.want)
			}
			dismissed := len(liveTally(ctx, t, s.rig, s.repo, s.pr).Dismissed)
			if (tc.want == "fixed") != (dismissed == 0) {
				t.Errorf("dismissed findings = %d with F %s", dismissed, tc.want)
			}
		})
	}
}

// TestPostReviewVerdict_RevertAfterConfirmationReopens is the row's fourth
// exit: after F is confirmed fixed at sha-2, a force push back to sha-1 and
// a verdict there reporting nothing make F open and blocking again, its
// confirming head cleared, whatever the verdict's kind; and a new commit
// that reverts the fix at sha-3, its verdict restating F, reopens it
// through the upsert. A later verdict at an unstated head that says
// nothing of F leaves it fixed (silence never counts), and a rebuttal
// makes a confirmed finding rebutted again.
func TestPostReviewVerdict_RevertAfterConfirmationReopens(t *testing.T) {
	confirmed := func(ctx context.Context, t *testing.T, repo string, pr int32) fixScene {
		t.Helper()
		s := newFixScene(ctx, t, repo, pr)
		s.reader.blobs[fixedFilePath+"@sha-2"] = "blob-2"
		s.post(ctx, t, "sha-2", "v2", true, []string{s.hash}, s.statesFixed())
		if got := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash); got != (fixedRow{"fixed", "sha-2"}) {
			t.Fatalf("setup: F = %+v, want fixed at sha-2", got)
		}
		return s
	}
	t.Run("a force push back to a stated head", func(t *testing.T) {
		ctx := context.Background()
		s := confirmed(ctx, t, "acme/revert-force", 2410)
		resp := s.post(ctx, t, "sha-1", "v3", false, []string{s.hash}, validVerdictRequestJSON())
		if got := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash); got != (fixedRow{"open", "<nil>"}) {
			t.Errorf("F = %+v, want open, no confirming head", got)
		}
		if resp.Shippable == restdtos.PostReviewVerdictResponseShippableAuto || liveTally(ctx, t, s.rig, s.repo, s.pr).Open.High != 1 {
			t.Errorf("V3's class %q and the live tally do not count F again", resp.Shippable)
		}
	})
	t.Run("a new commit that restates it", func(t *testing.T) {
		ctx := context.Background()
		s := confirmed(ctx, t, "acme/revert-commit", 2411)
		s.post(ctx, t, "sha-3", "v3", true, []string{s.hash}, openFindingsVerdictJSON("low", "["+s.f+"]", ""))
		if got := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash); got != (fixedRow{"open", "<nil>"}) {
			t.Errorf("F = %+v, want open, no confirming head", got)
		}
	})
	t.Run("silence at a new head", func(t *testing.T) {
		ctx := context.Background()
		s := confirmed(ctx, t, "acme/revert-silence", 2412)
		s.post(ctx, t, "sha-3", "v3", true, []string{s.hash}, validVerdictRequestJSON())
		if got := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash); got != (fixedRow{"fixed", "sha-2"}) {
			t.Errorf("F = %+v, want still fixed at sha-2", got)
		}
	})
	t.Run("a rebuttal after the confirmation", func(t *testing.T) {
		ctx := context.Background()
		s := confirmed(ctx, t, "acme/revert-rebuttal", 2413)
		head := "sha-2"
		if _, err := narvipg.NewReviewFindingStore(s.rig.pool).MarkRebuttedAt(ctx, s.repo, s.pr, s.hash, "Not a defect.", pgtype.UUID{}, &head); err != nil {
			t.Fatalf("rebut F: %v", err)
		}
		if got := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash); got != (fixedRow{"rebutted", "<nil>"}) {
			t.Errorf("F = %+v, want rebutted, no confirming head", got)
		}
	})
}

// TestPostReviewVerdict_AppliedFixLapsesAtAStatedHead: rule (a) for an
// applied suggestion -- F's fix applied, then a verdict at sha-1, where F
// was stated, reporting nothing: F is open again.
func TestPostReviewVerdict_AppliedFixLapsesAtAStatedHead(t *testing.T) {
	ctx := context.Background()
	s := newFixScene(ctx, t, "acme/applied-lapse", 2420)
	if _, err := narvipg.NewReviewFindingStore(s.rig.pool).MarkFixApplied(ctx, s.repo, s.pr, s.hash, ""); err != nil {
		t.Fatalf("apply F's fix: %v", err)
	}
	s.post(ctx, t, "sha-2", "v2", true, nil, validVerdictRequestJSON())
	if got := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash); got.Status != "fix_applied" {
		t.Fatalf("at an unstated head, F = %+v, want fix_applied", got)
	}
	s.post(ctx, t, "sha-1", "v3", true, nil, validVerdictRequestJSON())
	if got := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash); got.Status != "open" {
		t.Errorf("at sha-1, where F was stated, F = %+v, want open", got)
	}
}

// noConfirmedFixGolden is what main answered, before this part, for the
// scenario TestPostReviewVerdict_NoConfirmedFixAnswersAsBefore posts:
// captured on main at 9b0c5d8e by the same three verdicts with no
// code-host reader (main has none), once with the outcomes stated and
// once without, which answered byte for byte the same. fixed_head_sha,
// which main has no column for, reads "-" there. A change to what a verdict
// answers for this scenario updates the file on purpose.
const noConfirmedFixGolden = "testdata/no_confirmed_fix_answers.golden.json"

// noConfirmedFixSummary is the digest summary every verdict of that
// scenario carries, in place of the shared fixture's.
const noConfirmedFixSummary = "Adds a retry helper around the flaky payment client and moves every call site onto it."

// withDigestSummary is body with its digest's summary replaced by summary,
// re-encoded.
func withDigestSummary(t *testing.T, body, summary string) string {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("decode the verdict body: %v", err)
	}
	digest, ok := m["digest"].(map[string]any)
	if !ok {
		t.Fatalf("the verdict body has no digest: %s", body)
	}
	digest["summary"] = summary
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("encode the verdict body: %v", err)
	}
	return string(out)
}

// TestPostReviewVerdict_NoConfirmedFixAnswersAsBefore proves this part
// changes nothing for a pull request with no confirmed fix: the same
// verdicts, their turns given the same sets, posted to two pull requests --
// one with the code-host reader and outcomes stated fixed over code that did
// not change, the other with no reader and no outcome -- with a rebuttal
// and an applied suggestion at heads where nothing was stated, each answer
// the responses, leave the review_findings rows and the verdict rows
// (class, risk, blockers, kind) and post the comments main answered,
// frozen in noConfirmedFixGolden; the first read the code host.
func TestPostReviewVerdict_NoConfirmedFixAnswersAsBefore(t *testing.T) {
	ctx := context.Background()
	f1, h1 := historyFinding("high", "internal/auth/token.go", "Logs the refresh token.")
	f2, h2 := historyFinding("medium", "internal/queue/queue.go", "Drops a message on shutdown.")
	f3, h3 := historyFinding("high", "internal/cache/cache.go", "Serves a stale entry after an eviction.")
	type result struct {
		Responses []restdtos.PostReviewVerdictResponse `json:"responses"`
		Findings  []string                             `json:"findings"`
		Classes   []string                             `json:"classes"`
		Comments  []verdictComment                     `json:"comments"`
	}
	golden, err := os.ReadFile(noConfirmedFixGolden)
	if err != nil {
		t.Fatalf("read the answers main gave: %v", err)
	}
	run := func(repo string, withMachinery bool) (result, *fakeFileReader) {
		t.Helper()
		reader := &fakeFileReader{blobs: map[string]string{}}
		for _, path := range []string{"internal/auth/token.go", "internal/queue/queue.go", "internal/cache/cache.go"} {
			for _, head := range []string{"sha-1", "sha-2", "sha-3"} {
				reader.blobs[path+"@"+head] = "unchanged"
			}
		}
		rig := newTestRig(t, func(r *testRig) {
			if withMachinery {
				r.fileReader = reader
			}
		})
		const pr = int32(2430)
		session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
		var r result
		for i, step := range []struct {
			head, findings string
			given          []string
			ids            []string
		}{
			{"sha-1", "[" + f1 + "," + f2 + "]", []string{}, nil},
			{"sha-2", "[" + f3 + "]", []string{h1, h2}, []string{h1[:12], h2[:12]}},
			{"sha-3", "", []string{h1, h2, h3}, []string{h1[:12], h2[:12], h3[:12]}},
		} {
			findings := narvipg.NewReviewFindingStore(rig.pool)
			switch i {
			case 1:
				if _, err := findings.MarkRebutted(ctx, repo, pr, h1, "Redacted before this call.", pgtype.UUID{}); err != nil {
					t.Fatalf("rebut F1 on %s: %v", repo, err)
				}
			case 2:
				if _, err := findings.MarkFixApplied(ctx, repo, pr, h2, ""); err != nil {
					t.Fatalf("apply F2's fix on %s: %v", repo, err)
				}
			}
			messageID := fmt.Sprintf("%s-%d", repo, i)
			seedRefoundTurn(ctx, t, rig, session.ID, step.head, messageID, true)
			setGiven(ctx, t, rig, session.ID, messageID, step.given)
			body := openFindingsVerdictJSON("low", step.findings, "")
			if withMachinery {
				body = withOutcomes(body, step.ids...)
			}
			body = withDigestSummary(t, body, noConfirmedFixSummary)
			status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", messageID, body)
			if status != http.StatusCreated {
				t.Fatalf("%s post %d: status %d", repo, i+1, status)
			}
			r.Responses = append(r.Responses, resp)
		}
		query := func(q string, args ...any) []string {
			t.Helper()
			rows, err := rig.pool.Query(ctx, q, args...)
			if err != nil {
				t.Fatalf("query %s: %v", repo, err)
			}
			var out []string
			for rows.Next() {
				var s string
				if err := rows.Scan(&s); err != nil {
					rows.Close()
					t.Fatalf("scan %s: %v", repo, err)
				}
				out = append(out, s)
			}
			rows.Close()
			return out
		}
		r.Findings = query(`SELECT concat_ws('|', identity_hash, severity, status, COALESCE(fixed_head_sha, '-'), COALESCE(last_seen_head_sha, '-'), rubric_blocking) FROM review_findings WHERE repo_full_name = $1 AND pr_number = $2 ORDER BY identity_hash`, repo, pr)
		r.Classes = query(`SELECT concat_ws('|', head_sha, shippable, risk_level, COALESCE(reported_risk_level, '-'), COALESCE(shippable_blockers::text, '-'), COALESCE(kind, '-')) FROM review_verdicts WHERE repo_full_name = $1 AND pr_number = $2 ORDER BY created_at, id`, repo, pr)
		for _, payload := range query(`SELECT payload::text FROM outbox WHERE session_id = $1 AND kind = 'github_verdict' ORDER BY created_at, id`, session.ID) {
			var c verdictComment
			if err := json.Unmarshal([]byte(payload), &c); err != nil {
				t.Fatalf("decode a comment of %s: %v", repo, err)
			}
			r.Comments = append(r.Comments, c)
		}
		return r, reader
	}
	on, reader := run("acme/no-confirmation-on", true)
	off, _ := run("acme/no-confirmation-off", false)
	for name, r := range map[string]result{"with the machinery": on, "without it": off} {
		got, err := json.MarshalIndent(r, "", "  ")
		if err != nil {
			t.Fatalf("encode the answers %s: %v", name, err)
		}
		if string(append(got, '\n')) != string(golden) {
			t.Errorf("%s, the answers differ from main's (%s):\n%s", name, noConfirmedFixGolden, got)
		}
	}
	if len(on.Comments) != 3 {
		t.Errorf("%d comments, want one per verdict", len(on.Comments))
	}
	if reader.reads == 0 {
		t.Error("the code host was never read: the comparison proves nothing")
	}
}

// TestPostReviewVerdict_OlderAttemptPostedLateEndsNothing: only the newest
// attempt's verdict ends a fix. A second review of sha-1 (attempt v1b) is
// dispatched and still running when the review of sha-2 (attempt v2,
// created after it) confirms F fixed, or finds nothing while F's
// suggestion is applied. v1b then posts at sha-1, where F was stated,
// reporting nothing: the latest verdict is still v2's at sha-2, so F stays
// as v2 left it and the live tally does not count it.
func TestPostReviewVerdict_OlderAttemptPostedLateEndsNothing(t *testing.T) {
	for i, tc := range []struct {
		name    string
		confirm bool
		want    string
	}{
		{"a confirmed fix", true, "fixed"},
		{"an applied suggestion", false, "fix_applied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := newFixScene(ctx, t, fmt.Sprintf("acme/late-older-lapse-%d", i), int32(2440+i))
			seedRefoundTurn(ctx, t, s.rig, s.session, "sha-1", "v1b", true)
			s.reader.blobs[fixedFilePath+"@sha-2"] = "blob-2"
			if tc.confirm {
				s.post(ctx, t, "sha-2", "v2", true, []string{s.hash}, s.statesFixed())
			} else {
				if _, err := narvipg.NewReviewFindingStore(s.rig.pool).MarkFixApplied(ctx, s.repo, s.pr, s.hash, ""); err != nil {
					t.Fatalf("apply F's fix: %v", err)
				}
				s.post(ctx, t, "sha-2", "v2", true, nil, validVerdictRequestJSON())
			}
			before := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash)
			if before.Status != tc.want {
				t.Fatalf("setup: F = %+v, want %s", before, tc.want)
			}
			if status, _ := postReviewVerdict(t, s.rig, s.session.String(), "sandbox-bearer-token", "1", "v1b", validVerdictRequestJSON()); status != http.StatusCreated {
				t.Fatalf("v1b's late post: status %d", status)
			}
			latest, err := narvipg.NewReviewVerdictStore(s.rig.pool).GetLatest(ctx, s.repo, s.pr)
			if err != nil {
				t.Fatalf("read the latest verdict: %v", err)
			}
			if latest.HeadSha != "sha-2" {
				t.Fatalf("the latest verdict is at %s, want v2's at sha-2", latest.HeadSha)
			}
			if got := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash); got != before {
				t.Errorf("after v1b's late post, F = %+v, want %+v as v2 left it", got, before)
			}
			if open := liveTally(ctx, t, s.rig, s.repo, s.pr).Open.High; open != 0 {
				t.Errorf("the live tally counts %d high findings, want 0 as at v2", open)
			}
		})
	}
}

// TestPostReviewVerdict_OlderAttemptPostedLateConfirmsNothing: only the
// newest attempt's verdict confirms a fix. The review of sha-2 (attempt v2)
// is dispatched, given F, and still running when the author pushes sha-3,
// whose review (attempt v3, created after v2) restates F. v2 then posts at
// sha-2 stating F fixed, over code that differs from sha-3's: the latest
// verdict is still v3's at sha-3, which restated F, so F stays open and
// the live tally counts it.
func TestPostReviewVerdict_OlderAttemptPostedLateConfirmsNothing(t *testing.T) {
	ctx := context.Background()
	s := newFixScene(ctx, t, "acme/late-older-confirm", 2445)
	s.reader.blobs[fixedFilePath+"@sha-2"] = "blob-2"
	s.reader.blobs[fixedFilePath+"@sha-3"] = "blob-3"
	seedRefoundTurn(ctx, t, s.rig, s.session, "sha-2", "v2", true)
	setGiven(ctx, t, s.rig, s.session, "v2", []string{s.hash})
	s.post(ctx, t, "sha-3", "v3", true, []string{s.hash}, openFindingsVerdictJSON("low", "["+s.f+"]", ""))
	if got := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash); got.Status != "open" {
		t.Fatalf("setup: after v3 restated F, F = %+v, want open", got)
	}
	status, resp := postReviewVerdict(t, s.rig, s.session.String(), "sandbox-bearer-token", "1", "v2", s.statesFixed())
	if status != http.StatusCreated {
		t.Fatalf("v2's late post: status %d", status)
	}
	latest, err := narvipg.NewReviewVerdictStore(s.rig.pool).GetLatest(ctx, s.repo, s.pr)
	if err != nil {
		t.Fatalf("read the latest verdict: %v", err)
	}
	if latest.HeadSha != "sha-3" {
		t.Fatalf("the latest verdict is at %s, want v3's at sha-3", latest.HeadSha)
	}
	if got := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash); got != (fixedRow{"open", "<nil>"}) {
		t.Errorf("after v2's late post, F = %+v, want open, no confirming head", got)
	}
	if open := liveTally(ctx, t, s.rig, s.repo, s.pr).Open.High; open != 1 {
		t.Errorf("the live tally counts %d high findings, want F", open)
	}
	if resp.Shippable == restdtos.PostReviewVerdictResponseShippableAuto {
		t.Errorf("v2's class is %q with F open", resp.Shippable)
	}
}

// TestPostReviewVerdict_LateReviewNeverUndoesANewerQuestion: a question at
// sha-3 restates F while the review of sha-2 still runs, which then posts F
// fixed. F stays open, since the newer request already judged newer code, and
// a whole review of sha-4 that says nothing of F does not make the pull
// request eligible.
func TestPostReviewVerdict_LateReviewNeverUndoesANewerQuestion(t *testing.T) {
	ctx := context.Background()
	s := newFixScene(ctx, t, "acme/late-after-question", 2446)
	s.reader.blobs[fixedFilePath+"@sha-2"] = "blob-2"
	s.reader.blobs[fixedFilePath+"@sha-3"] = "blob-3"
	seedRefoundTurn(ctx, t, s.rig, s.session, "sha-2", "v2", true)
	setGiven(ctx, t, s.rig, s.session, "v2", []string{s.hash})
	s.post(ctx, t, "sha-3", "question", false, []string{s.hash}, openFindingsVerdictJSON("low", "["+s.f+"]", ""))
	if status, _ := postReviewVerdict(t, s.rig, s.session.String(), "sandbox-bearer-token", "1", "v2", s.statesFixed()); status != http.StatusCreated {
		t.Fatalf("v2's late post: status %d", status)
	}
	if got := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash); got != (fixedRow{"open", "<nil>"}) {
		t.Errorf("after v2's late post, F = %+v, want open, no confirming head", got)
	}
	resp := s.post(ctx, t, "sha-4", "v4", true, []string{s.hash}, validVerdictRequestJSON())
	if open := liveTally(ctx, t, s.rig, s.repo, s.pr).Open.High; open != 1 || resp.Shippable == restdtos.PostReviewVerdictResponseShippableAuto {
		t.Errorf("at sha-4 the class is %q with %d high findings counted, want F counted and no auto", resp.Shippable, open)
	}
}

// TestPostReviewVerdict_ConfirmationOnlyFromTheNewestAttemptCreated: only
// the newest review attempt created confirms a fix. The review of sha-2
// (attempt v2) is given F and still running when the author pushes sha-3,
// which brings back sha-1's code, and asks for a review: attempt v3 is
// created at sha-3, given F while F is open, and told to state nothing
// while the defect holds. v2 then posts at sha-2 stating F fixed, before
// any verdict of v3 is recorded: F stays open. v3 posts at sha-3 stating
// nothing for F: the latest verdict is v3's at the current head, it is not
// auto, and the live tally counts F. A turn created since that is no
// review attempt (a follow-up mention) does not stop the confirmation.
func TestPostReviewVerdict_ConfirmationOnlyFromTheNewestAttemptCreated(t *testing.T) {
	for i, tc := range []struct {
		name          string
		reviewAttempt bool
		want          fixedRow
	}{
		{"a review attempt created since", true, fixedRow{"open", "<nil>"}},
		{"an ordinary turn created since", false, fixedRow{"fixed", "sha-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := newFixScene(ctx, t, fmt.Sprintf("acme/newest-attempt-created-%d", i), int32(2460+i))
			s.reader.blobs[fixedFilePath+"@sha-2"] = "blob-2"
			s.reader.blobs[fixedFilePath+"@sha-3"] = "blob-1"
			seedRefoundTurn(ctx, t, s.rig, s.session, "sha-2", "v2", true)
			setGiven(ctx, t, s.rig, s.session, "v2", []string{s.hash})
			seedRefoundTurn(ctx, t, s.rig, s.session, "sha-3", "v3", tc.reviewAttempt)
			setGiven(ctx, t, s.rig, s.session, "v3", []string{s.hash})
			if status, _ := postReviewVerdict(t, s.rig, s.session.String(), "sandbox-bearer-token", "1", "v2", s.statesFixed()); status != http.StatusCreated {
				t.Fatalf("v2's post: status %d", status)
			}
			if got := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash); got != tc.want {
				t.Errorf("after v2's post, F = %+v, want %+v", got, tc.want)
			}
			if !tc.reviewAttempt {
				return
			}
			status, resp := postReviewVerdict(t, s.rig, s.session.String(), "sandbox-bearer-token", "1", "v3", validVerdictRequestJSON())
			if status != http.StatusCreated {
				t.Fatalf("v3's post: status %d", status)
			}
			latest, err := narvipg.NewReviewVerdictStore(s.rig.pool).GetLatest(ctx, s.repo, s.pr)
			if err != nil {
				t.Fatalf("read the latest verdict: %v", err)
			}
			if latest.HeadSha != "sha-3" {
				t.Fatalf("the latest verdict is at %s, want v3's at sha-3", latest.HeadSha)
			}
			if got := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash); got != (fixedRow{"open", "<nil>"}) {
				t.Errorf("after v3's post, F = %+v, want open, no confirming head", got)
			}
			if open := liveTally(ctx, t, s.rig, s.repo, s.pr).Open.High; open != 1 {
				t.Errorf("the live tally counts %d high findings, want F", open)
			}
			if resp.Shippable == restdtos.PostReviewVerdictResponseShippableAuto {
				t.Errorf("v3's class is %q with F open", resp.Shippable)
			}
		})
	}
}

// TestPostReviewVerdict_ConfirmationComparesEveryStatedHead: a finding's
// code is compared against every head where a verdict stated it. F is
// stated at sha-1 (blob-1) and again at sha-2 (blob-2); a whole review at
// sha-3, given F, states it fixed. A new commit that brings back sha-1's
// code (a revert) leaves F open, though sha-3 is a head where F was never
// stated and its code differs from sha-2's, where F was last raised; code
// that differs from both confirms F fixed at sha-3.
func TestPostReviewVerdict_ConfirmationComparesEveryStatedHead(t *testing.T) {
	for i, tc := range []struct {
		name, blob string
		want       fixedRow
	}{
		{"a new commit back to the code of an earlier stated head", "blob-1", fixedRow{"open", "<nil>"}},
		{"code that differs from every stated head", "blob-3", fixedRow{"fixed", "sha-3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := newFixScene(ctx, t, fmt.Sprintf("acme/every-stated-head-%d", i), int32(2450+i))
			s.reader.blobs[fixedFilePath+"@sha-2"] = "blob-2"
			s.reader.blobs[fixedFilePath+"@sha-3"] = tc.blob
			s.post(ctx, t, "sha-2", "v2", true, []string{s.hash}, openFindingsVerdictJSON("low", "["+s.f+"]", ""))
			s.post(ctx, t, "sha-3", "v3", true, []string{s.hash}, s.statesFixed())
			if got := readFixedRow(ctx, t, s.rig, s.repo, s.pr, s.hash); got != tc.want {
				t.Errorf("F = %+v, want %+v", got, tc.want)
			}
		})
	}
}
