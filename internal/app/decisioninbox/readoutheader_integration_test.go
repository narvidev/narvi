//go:build integration

package decisioninbox_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/decisioninbox"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/platform"
)

// readoutHeaderStates are what a verdict's why_line and shippable_blockers
// columns (§26.1 item 1, migrations/000203) may hold, as SQL: both NULL,
// what a verdict stored before the columns holds; what the verdict's insert
// writes for an auto verdict; and a contrary story -- no why-line and a
// block-level blocker -- that a gate reading either column would act on.
var readoutHeaderStates = []struct {
	name, whyLine, blockers string
}{
	{"both columns empty", "NULL", "NULL"},
	{"a why-line and no blocker", "'Bumps a patch version.'", "'[]'::jsonb"},
	{"no why-line and a block-level blocker", "''", `'[{"input":"risk_level","value":"high","level":"block"}]'::jsonb`},
}

// TestReadoutHeader_InboxAndMergeRevalidationIgnoreIt is the exit
// criterion for the decision inbox and eligibility: for a verdict whose
// class makes the pull request ready to merge, and for the same verdict
// held at needs_human, the inbox row and the merge-click revalidation
// (RevalidateForMerge, the eligibility engine's live gate) answer exactly
// the same whatever the readout header columns hold, both empty included.
func TestReadoutHeader_InboxAndMergeRevalidationIgnoreIt(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	tokenKey := []byte("01234567890123456789012345678901")
	const actorGitHubExternalID = "2970"
	const repoFullName = "acme/readout-header-gates"
	const prNumber = 297

	actor, fakeSCM := buildEligibleReadyToMergeFixture(ctx, t, pool, tokenKey, "readout-header@example.com", actorGitHubExternalID, repoFullName, prNumber)
	deps := decisioninbox.Deps{
		GitHubOutbound: testBotOutbound,
		Plans:          narvipg.NewPlanStore(pool), Sessions: narvipg.NewSessionStore(pool), Participants: narvipg.NewParticipantStore(pool),
		Automations: narvipg.NewAutomationStore(pool), Outbox: narvipg.NewOutboxStore(pool, false),
		ReviewFindings: narvipg.NewReviewFindingStore(pool), SentinelFixes: narvipg.NewSentinelFixStore(pool),
		Artifacts: narvipg.NewArtifactStore(pool), Identities: narvipg.NewIdentityStore(pool),
		SCMCache:           decisioninbox.NewSCMCache(fakeSCM, platform.DefaultTimeouts()),
		TokenEncryptionKey: tokenKey,
		Timeouts:           platform.DefaultTimeouts(),
		ReviewVerdict: appreviewverdict.Deps{
			ReviewVerdicts: narvipg.NewReviewVerdictStore(pool), RepoSettings: narvipg.NewRepoSettingsStore(pool),
			ReviewFindings: narvipg.NewReviewFindingStore(pool), AutoApprovalOutcomes: narvipg.NewAutoApprovalOutcomeStore(pool),
			Timeouts: platform.DefaultTimeouts(),
		},
	}
	now := time.Now()

	type answer struct {
		item        decisioninbox.Item
		mergeOK     bool
		mergeHead   string
		mergeReason string
	}
	read := func(t *testing.T, class, whyLine, blockers string) answer {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE review_verdicts SET shippable = $3, why_line = `+whyLine+`, shippable_blockers = `+blockers+`
			WHERE repo_full_name = $1 AND pr_number = $2`, repoFullName, prNumber, class); err != nil {
			t.Fatalf("set the verdict's class and header: %v", err)
		}
		inbox, err := decisioninbox.Build(ctx, deps, actor.ID, authz.RoleMember, now)
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		item := findItemByPR(inbox.Items, prNumber)
		if item == nil {
			t.Fatalf("PR #%d is missing from the inbox", prNumber)
		}
		ok, head, reason, _, _, err := decisioninbox.RevalidateForMerge(ctx, deps, fakeSCM, actorGitHubExternalID, repoFullName, prNumber, "tok")
		if err != nil {
			t.Fatalf("RevalidateForMerge() error = %v", err)
		}
		return answer{item: *item, mergeOK: ok, mergeHead: head, mergeReason: reason}
	}

	for _, class := range []struct {
		shippable string
		wantKind  string
		wantMerge bool
	}{
		{"auto", "ready_to_merge", true},
		{"needs_human", "needs_review", false},
	} {
		t.Run(class.shippable, func(t *testing.T) {
			empty := read(t, class.shippable, "NULL", "NULL")
			if string(empty.item.Kind) != class.wantKind || empty.mergeOK != class.wantMerge {
				t.Fatalf("precondition: with both columns empty, kind %q and merge %v (%s), want %q and %v", empty.item.Kind, empty.mergeOK, empty.mergeReason, class.wantKind, class.wantMerge)
			}
			for _, state := range readoutHeaderStates {
				if got := read(t, class.shippable, state.whyLine, state.blockers); !reflect.DeepEqual(got, empty) {
					t.Errorf("%s: the inbox and the merge revalidation answer %+v, want %+v, as with both columns empty", state.name, got, empty)
				}
			}
		})
	}
}
