//go:build integration

package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// TestMergePullRequest_DismissedFindings drives the real inbox and Merge
// endpoint (§26.1): an otherwise eligible pull request with a dismissed
// finding is served needs_review with dismissed_findings listed, the
// finding and its rebuttal offered for the confirmation, and its Merge
// offered through it. A click that names nothing -- an older client's -- is
// refused with a 409 naming the criterion, and nothing merges; a click
// naming more than the bound, or a name not shaped as an identity hash, is
// a 400; a click naming the finding merges, and its audit row names what
// the person merged past: the names that matched a dismissed finding, once
// each.
func TestMergePullRequest_DismissedFindings(t *testing.T) {
	const htmlURL = "https://github.com/acme/widgets/pull/1238"
	pr := ports.OpenPR{
		Owner: "acme", Repo: "widgets", Number: 1238, Title: "a rebutted finding", HTMLURL: htmlURL,
		HeadSHA: "headsha1238", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA,
		Assignees:    []ports.PRPerson{{ExternalID: "9038", Login: "octocat"}},
		CIConclusion: ports.CIConclusionSuccess, Labels: []string{"review:low-risk"},
	}
	fakeSCM := &fakeMergeSourceControl{openPRs: []ports.OpenPR{pr}, mergeSHA: "merged-sha-1238"}
	rig := newDecisionInboxTestRig(t, fakeSCM)
	ctx := context.Background()

	user, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleMember)
	rig.linkGitHub(ctx, t, user.ID, "9038")
	rig.markPlatformAuthored(ctx, t, user.ID, htmlURL)
	rig.seedAutoApprovedVerdict(ctx, t, "acme/widgets", 1238, "headsha1238")
	if _, err := narvipg.NewRepoSettingsStore(rig.pool).UpsertLiveEgressEnabled(ctx, "acme/widgets", true); err != nil {
		t.Fatalf("arm live egress: %v", err)
	}
	findings := narvipg.NewReviewFindingStore(rig.pool)
	hash := reviewpost.ComputeFindingIdentity(nil, "internal/auth/token.go", "Logs the refresh token.")
	if _, err := findings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
		RepoFullName: "acme/widgets", PrNumber: 1238, IdentityHash: hash,
		Severity: "high", FilePath: "internal/auth/token.go", Description: "Logs the refresh token.",
	}); err != nil {
		t.Fatalf("seed the finding: %v", err)
	}
	head := pr.HeadSHA
	if _, err := findings.MarkRebuttedAt(ctx, "acme/widgets", 1238, hash, "The value is redacted before this call.", user.ID, &head); err != nil {
		t.Fatalf("rebut the finding: %v", err)
	}

	var inbox restdtos.ListDecisionInboxResponse
	if status := rig.doJSON(t, http.MethodGet, "/api/decision-inbox", nil, &inbox, token); status != http.StatusOK {
		t.Fatalf("inbox status = %d, want %d", status, http.StatusOK)
	}
	var row *restdtos.DecisionInboxItem
	for i := range inbox.Items {
		if inbox.Items[i].PrNumber != nil && *inbox.Items[i].PrNumber == 1238 {
			row = &inbox.Items[i]
		}
	}
	if row == nil {
		t.Fatal("the pull request is not in the inbox")
	}
	var rowCriteria *[]restdtos.MergeCriterion
	if row.UnmetCriteria != nil {
		entries := []restdtos.MergeCriterion(*row.UnmetCriteria)
		rowCriteria = &entries
	}
	if got := listedOnTheWire(rowCriteria); string(row.Kind) != "needs_review" || !slices.Equal(got, []string{"dismissed_findings/needs_person"}) || row.DismissedMergeable == nil || !*row.DismissedMergeable {
		t.Errorf("row: kind %s, listed %v, dismissedMergeable %v; want needs_review, dismissed_findings, true", row.Kind, got, row.DismissedMergeable)
	}
	if row.DismissedFindings == nil || len(*row.DismissedFindings) != 1 {
		t.Fatalf("row dismissedFindings = %v, want the one finding", row.DismissedFindings)
	}
	d := (*row.DismissedFindings)[0]
	if d.IdentityHash != hash || d.FilePath != "internal/auth/token.go" || d.Description != "Logs the refresh token." ||
		d.RebuttalText == nil || *d.RebuttalText != "The value is redacted before this call." ||
		d.RebuttedBy == nil || *d.RebuttedBy != user.ID.String() || d.RebuttedByName == nil || *d.RebuttedByName == "" {
		t.Errorf("the confirmation's finding = %+v, want the finding, its rebuttal and its author", d)
	}

	post := func(named *restdtos.MergePullRequestRequestDismissedFindings, v any) int {
		t.Helper()
		body, err := json.Marshal(restdtos.MergePullRequestRequest{RepoFullName: "acme/widgets", PrNumber: 1238, DismissedFindings: named})
		if err != nil {
			t.Fatalf("marshal request: %v", err)
		}
		return rig.doJSON(t, http.MethodPost, "/api/decision-inbox/merge", body, v, token)
	}
	var refusal mergeRefusal
	if status := post(nil, &refusal); status != http.StatusConflict {
		t.Fatalf("a click naming nothing: status %d, want %d", status, http.StatusConflict)
	}
	if got := listedOnTheWire(refusal.UnmetCriteria); !slices.Equal(got, []string{"dismissed_findings/needs_person"}) || !strings.Contains(refusal.Error, "dismissed review finding") {
		t.Errorf("409: %q, listed %v; want dismissed_findings named", refusal.Error, got)
	}
	tooMany := make(restdtos.MergePullRequestRequestDismissedFindings, 1001)
	for i := range tooMany {
		tooMany[i] = hash
	}
	if status := post(&tooMany, nil); status != http.StatusBadRequest {
		t.Errorf("a click naming 1001 findings: status %d, want %d", status, http.StatusBadRequest)
	}
	malformed := restdtos.MergePullRequestRequestDismissedFindings{hash, "not-an-identity-hash"}
	if status := post(&malformed, nil); status != http.StatusBadRequest {
		t.Errorf("a click naming a malformed hash: status %d, want %d", status, http.StatusBadRequest)
	}
	if len(fakeSCM.mergeCalls) != 0 {
		t.Fatalf("MergePR called %d times before the finding was named, want 0", len(fakeSCM.mergeCalls))
	}

	// A name repeated, and a well-formed name that matches no dismissed
	// finding: the merge goes through, and the audit records only the
	// finding the person named.
	stranger := strings.Repeat("ab", 32)
	named := restdtos.MergePullRequestRequestDismissedFindings{hash, stranger, hash}
	var merged restdtos.MergePullRequestResponse
	if status := post(&named, &merged); status != http.StatusOK || !merged.Merged || len(fakeSCM.mergeCalls) != 1 {
		t.Fatalf("a click naming the finding: status %d, response %+v, MergePR calls %d; want one merge", status, merged, len(fakeSCM.mergeCalls))
	}
	var detail []byte
	if err := rig.pool.QueryRow(ctx, `SELECT detail_json FROM audit_log WHERE action = 'merge_pr' AND resource_id = 'acme/widgets#1238'`).Scan(&detail); err != nil {
		t.Fatalf("read the merge's audit row: %v", err)
	}
	var audit struct {
		DismissedFindings []string `json:"dismissed_findings"`
	}
	if err := json.Unmarshal(detail, &audit); err != nil || !slices.Equal(audit.DismissedFindings, []string{hash}) {
		t.Errorf("audit detail %s (%v), want dismissed_findings [%s]", detail, err, hash)
	}
}
