//go:build integration

// Integration tests for the head a rebuttal records (§26.1,
// review_findings.rebutted_head_sha), through the real rebut endpoint and
// verdict endpoint against Postgres, sharing this package's testRig.
package httpapi_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// rebut rebuts hash on session's pull request through the endpoint, as a
// maintainer holding token, and returns the status and the response.
func rebut(t *testing.T, rig testRig, sessionID, hash, token string) (int, restdtos.ReviewFinding) {
	t.Helper()
	var resp restdtos.ReviewFinding
	status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+sessionID+"/review/findings/"+hash+"/rebut",
		[]byte(`{"rebuttalText":"The value is redacted before this call."}`), &resp, token)
	return status, resp
}

// rebuttedHead reads hash's stored status and rebuttal head, "<nil>" for NULL.
func rebuttedHead(ctx context.Context, t *testing.T, rig testRig, repo string, pr int32, hash string) (string, string) {
	t.Helper()
	row, err := narvipg.NewReviewFindingStore(rig.pool).Get(ctx, repo, pr, hash)
	if err != nil {
		t.Fatalf("read the finding: %v", err)
	}
	if row.RebuttedHeadSha == nil {
		return row.Status, "<nil>"
	}
	return row.Status, *row.RebuttedHeadSha
}

// TestRebutReviewFinding_RecordsTheLatestVerdictsHead pins the head a
// rebuttal records: with no verdict on the pull request, none (NULL); after
// verdicts at sha-1 then sha-2, the latest one's head, sha-2, never an
// older verdict's; and a rebuttal made again after a verdict at sha-3
// rewrites it to sha-3. The finding is rebutted each time, and its
// standing is dismissed.
func TestRebutReviewFinding_RecordsTheLatestVerdictsHead(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	const repo, pr = "acme/rebutted-head", int32(238)
	session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
	_, maintainer := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMaintainer)
	finding, hash := historyFinding("high", "internal/auth/token.go", "Logs the refresh token.")

	if _, err := narvipg.NewReviewFindingStore(rig.pool).Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
		RepoFullName: repo, PrNumber: pr, IdentityHash: hash,
		Severity: "high", FilePath: "internal/auth/token.go", Description: "Logs the refresh token.",
	}); err != nil {
		t.Fatalf("seed the finding: %v", err)
	}
	if status, resp := rebut(t, rig, session.ID.String(), hash, maintainer); status != http.StatusOK || resp.Status != restdtos.ReviewFindingStatusRebutted {
		t.Fatalf("rebut with no verdict: status %d, finding status %q; want 200, rebutted", status, resp.Status)
	}
	if status, head := rebuttedHead(ctx, t, rig, repo, pr, hash); status != "rebutted" || head != "<nil>" {
		t.Errorf("with no verdict: status %s, rebutted_head_sha %s; want rebutted, NULL", status, head)
	}

	post := func(head, messageID, findings string) {
		t.Helper()
		seedRefoundTurn(ctx, t, rig, session.ID, head, messageID, true)
		if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", messageID, openFindingsVerdictJSON("low", findings, "")); status != http.StatusCreated {
			t.Fatalf("post at %s: status %d", head, status)
		}
	}
	post("sha-1", "v1", "["+finding+"]")
	post("sha-2", "v2", "")
	if status, _ := rebut(t, rig, session.ID.String(), hash, maintainer); status != http.StatusOK {
		t.Fatalf("rebut after two verdicts: status %d, want 200", status)
	}
	if status, head := rebuttedHead(ctx, t, rig, repo, pr, hash); status != "rebutted" || head != "sha-2" {
		t.Errorf("after verdicts at sha-1 then sha-2: status %s, rebutted_head_sha %s; want rebutted, sha-2", status, head)
	}

	post("sha-3", "v3", "["+finding+"]")
	if status, head := rebuttedHead(ctx, t, rig, repo, pr, hash); status != "rebutted" || head != "sha-2" {
		t.Errorf("a verdict restating the finding changed its rebuttal: status %s, rebutted_head_sha %s; want rebutted, sha-2", status, head)
	}
	if status, _ := rebut(t, rig, session.ID.String(), hash, maintainer); status != http.StatusOK {
		t.Fatalf("rebut again: status %d, want 200", status)
	}
	if status, head := rebuttedHead(ctx, t, rig, repo, pr, hash); status != "rebutted" || head != "sha-3" {
		t.Errorf("rebutted again after a verdict at sha-3: status %s, rebutted_head_sha %s; want rebutted, sha-3", status, head)
	}

	_, reader := rig.createAuthenticatedUser(ctx, t)
	var readout restdtos.ReviewReadout
	if status := rig.doJSON(t, http.MethodGet, "/api/sessions/"+session.ID.String()+"/review", nil, &readout, reader); status != http.StatusOK {
		t.Fatalf("readout status = %d, want %d", status, http.StatusOK)
	}
	if len(readout.Findings) != 1 || readout.Findings[0].Standing != restdtos.ReviewReadoutFindingStandingDismissed {
		t.Errorf("readout findings = %+v, want the one finding, dismissed", readout.Findings)
	}
}

// TestRebutReviewFinding_RaisedByAQuestion: a finding raised by a verdict
// that is not whole is rebutted at the head it was raised at, whether the pull
// request has a whole verdict, older, or none; once a whole review has come
// since, at that review's head.
func TestRebutReviewFinding_RaisedByAQuestion(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	const repo, pr = "acme/rebutted-question", int32(240)
	session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
	_, maintainer := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMaintainer)
	finding, hash := historyFinding("high", "internal/auth/token.go", "Logs the refresh token.")
	for _, step := range []struct {
		head, findings string
		whole          bool
		want           string
	}{
		{"sha-1", "[" + finding + "]", false, "sha-1"},
		{"sha-2", "", true, "sha-2"},
		{"sha-3", "[" + finding + "]", false, "sha-3"},
		{"sha-4", "", false, "sha-3"},
	} {
		seedRefoundTurn(ctx, t, rig, session.ID, step.head, step.head, step.whole)
		if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", step.head, openFindingsVerdictJSON("low", step.findings, "")); status != http.StatusCreated {
			t.Fatalf("post at %s: status %d", step.head, status)
		}
		if status, _ := rebut(t, rig, session.ID.String(), hash, maintainer); status != http.StatusOK {
			t.Fatalf("rebut after the verdict at %s: status %d", step.head, status)
		}
		if _, head := rebuttedHead(ctx, t, rig, repo, pr, hash); head != step.want {
			t.Errorf("after the verdict at %s, rebutted at %s, want %s", step.head, head, step.want)
		}
	}
}

// TestRebutReviewFinding_UnreadVerdictFailsClosed proves a rebuttal whose
// latest verdict cannot be read is refused (500) and writes nothing: the
// finding stays open, with no rebuttal and no head.
func TestRebutReviewFinding_UnreadVerdictFailsClosed(t *testing.T) {
	ctx := context.Background()
	rig := newTestRig(t, func(r *testRig) {
		closed, err := pgxpool.New(ctx, r.pool.Config().ConnString())
		if err != nil {
			t.Fatalf("open a second pool: %v", err)
		}
		closed.Close()
		r.reviewVerdicts = narvipg.NewReviewVerdictStore(closed)
	})
	const repo, pr = "acme/rebutted-head-unread", int32(239)
	session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
	_, maintainer := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMaintainer)
	hash := reviewpost.ComputeFindingIdentity(nil, "internal/auth/token.go", "Logs the refresh token.")
	if _, err := narvipg.NewReviewFindingStore(rig.pool).Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
		RepoFullName: repo, PrNumber: pr, IdentityHash: hash,
		Severity: "high", FilePath: "internal/auth/token.go", Description: "Logs the refresh token.",
	}); err != nil {
		t.Fatalf("seed the finding: %v", err)
	}

	if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/review/findings/"+hash+"/rebut",
		[]byte(`{"rebuttalText":"The value is redacted before this call."}`), nil, maintainer); status != http.StatusInternalServerError {
		t.Errorf("rebut with the verdicts unreadable: status %d, want 500", status)
	}
	row, err := narvipg.NewReviewFindingStore(rig.pool).Get(ctx, repo, pr, hash)
	if err != nil {
		t.Fatalf("read the finding: %v", err)
	}
	if row.Status != string(reviewpost.FindingStatusOpen) || row.RebuttalText != nil || row.RebuttedHeadSha != nil {
		t.Errorf("after a refused rebuttal: status %s, rebuttal %v, head %v; want open, none, none", row.Status, row.RebuttalText, row.RebuttedHeadSha)
	}
}
