//go:build integration

package decisioninbox_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/decisioninbox"
	decisioninboxdomain "github.com/narvidev/narvi/internal/domain/decisioninbox"
)

// mergeAnswers is what the decision inbox, a person's Merge click and the
// auto-merge worker answer for one pull request.
type mergeAnswers struct {
	Kind                 decisioninboxdomain.Kind
	Listed               []string
	Findings             int
	CouldNotReadFindings int
	UnverifiedAdditions  int
	ClickOK              bool
	ClickReason          string
	ClickListed          []string
	WorkerOK             bool
	WorkerReason         string
	WorkerListed         []string
}

// TestDismissedFinding_SameMergeAnswersAsAResolvedOne proves a rebutted
// finding, now read as dismissed (§26.1), decides nothing it did not
// decide before: before the dismissed standing a rebutted finding stood
// resolved, as a finding whose suggested fix was applied still does. An
// eligible pull request with one high finding rebutted (through the rebut
// endpoint's own write, its head recorded), the same pull request with that
// finding's fix applied instead, and the same pull request with no finding
// at all get the same inbox row, the same Merge click and the same worker
// answer; so do the three beside a second, open finding, which holds each
// of them alike.
func TestDismissedFinding_SameMergeAnswersAsAResolvedOne(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()

	answers := func(t *testing.T, name string, number int, resolution string, withOpen bool) mergeAnswers {
		t.Helper()
		r := newUnmetRig(ctx, t, pool, name)
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, number)
		findings := narvipg.NewReviewFindingStore(pool)
		if resolution != "" {
			if _, err := findings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
				RepoFullName: r.repoFullName, PrNumber: int32(number), IdentityHash: "answered",
				Severity: "high", FilePath: "internal/auth/token.go", Description: "Logs the refresh token.",
			}); err != nil {
				t.Fatalf("seed the finding: %v", err)
			}
			var err error
			switch resolution {
			case "rebutted":
				head := pr.HeadSHA
				_, err = findings.MarkRebuttedAt(ctx, r.repoFullName, int32(number), "answered", "The value is redacted before this call.", r.actor.ID, &head)
			case "fix_applied":
				_, err = findings.MarkFixApplied(ctx, r.repoFullName, int32(number), "answered")
			default:
				t.Fatalf("unknown resolution %q", resolution)
			}
			if err != nil {
				t.Fatalf("%s the finding: %v", resolution, err)
			}
		}
		if withOpen {
			seedOpenFinding(ctx, t, pool, r.repoFullName, number)
		}

		item := r.row(t, r.build(ctx, t, r.sourceControl), number)
		click, err := decisioninbox.RevalidateForMerge(ctx, r.deps, r.sourceControl, r.actorGitHubID, r.repoFullName, number, "tok")
		if err != nil {
			t.Fatalf("RevalidateForMerge() error = %v", err)
		}
		worker, err := decisioninbox.RevalidateForAutoMerge(ctx, r.deps, getOpenPRHost{r.sourceControl}, nil, r.repoFullName, number, testBotToken)
		if err != nil {
			t.Fatalf("RevalidateForAutoMerge() error = %v", err)
		}
		return mergeAnswers{
			Kind: item.Kind, Listed: listedCriteria(item.UnmetCriteria),
			Findings: item.Findings, CouldNotReadFindings: item.CouldNotReadFindings, UnverifiedAdditions: item.UnverifiedAdditions,
			ClickOK: click.OK, ClickReason: click.Reason, ClickListed: listedCriteria(click.Assessment.Unmet),
			WorkerOK: worker.OK, WorkerReason: worker.Reason, WorkerListed: listedCriteria(worker.Assessment.Unmet),
		}
	}

	for i, tc := range []struct {
		name     string
		withOpen bool
		want     mergeAnswers
	}{
		{
			name: "alone",
			want: mergeAnswers{Kind: decisioninboxdomain.KindReadyToMerge, Listed: []string{}, ClickOK: true, ClickListed: []string{}, WorkerOK: true, WorkerListed: []string{}},
		},
		{
			name:     "beside an open finding",
			withOpen: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := 40 + 3*i
			none := answers(t, fmt.Sprintf("dismissed-none-%d", i), base, "", tc.withOpen)
			rebutted := answers(t, fmt.Sprintf("dismissed-rebutted-%d", i), base+1, "rebutted", tc.withOpen)
			applied := answers(t, fmt.Sprintf("dismissed-applied-%d", i), base+2, "fix_applied", tc.withOpen)
			if !reflect.DeepEqual(rebutted, applied) || !reflect.DeepEqual(rebutted, none) {
				t.Errorf("answers differ:\nrebutted    %+v\nfix applied %+v\nno finding  %+v", rebutted, applied, none)
			}
			if tc.withOpen {
				if rebutted.Kind == decisioninboxdomain.KindReadyToMerge || rebutted.ClickOK || rebutted.WorkerOK || rebutted.Findings != 1 {
					t.Errorf("beside an open finding: %+v; want the row held by its one open finding, click and worker refused", rebutted)
				}
			} else if !reflect.DeepEqual(rebutted, tc.want) {
				t.Errorf("rebutted alone = %+v, want %+v", rebutted, tc.want)
			}
		})
	}
}
