//go:build integration

// The first bump of the eligibility policy version (technical plan §21.1):
// a verdict recorded at version 1 was classed before its class counted the
// pull request's open findings and its contested points (§26.1), so the
// decision inbox and a person's Merge click refuse it, through the one
// freshness comparison, until a review is re-run. The refused version is
// the literal 1, never relative to autoapproval.CurrentPolicyVersion, so
// undoing the bump fails here; each test keeps a verdict recorded under the
// current policy beside it, so a refusal for another reason cannot pass for
// this one.
package decisioninbox_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/decisioninbox"
	"github.com/narvidev/narvi/internal/app/ports"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	decisioninboxdomain "github.com/narvidev/narvi/internal/domain/decisioninbox"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
	"github.com/narvidev/narvi/internal/platform"
)

// policyVersionBeforeFindingAwareClass is the policy version every verdict
// recorded before its class counted open findings carries.
const policyVersionBeforeFindingAwareClass = 1

// TestRevalidateForMerge_RefusesAVerdictRecordedBeforeTheFindingAwareClass:
// a person's Merge click on an otherwise fully eligible pull request whose
// auto verdict was recorded at version 1 refuses, naming the earlier
// policy; the same pull request with its verdict recorded under the current
// policy merges.
func TestRevalidateForMerge_RefusesAVerdictRecordedBeforeTheFindingAwareClass(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	rs := newRevalidateStores(pool)
	const actor = "policy-bump-actor"

	for i, tc := range []struct {
		name   string
		policy int
		wantOK bool
	}{
		{"recorded before the finding-aware class", policyVersionBeforeFindingAwareClass, false},
		{"recorded under the current policy", autoapproval.CurrentPolicyVersion, true},
	} {
		n := 301 + i
		t.Run(tc.name, func(t *testing.T) {
			repoFullName := fmt.Sprintf("acme/policy-bump-merge-%d", n)
			seedPRWithVerdictContext(ctx, t, pool, rs, actor, repoFullName, n,
				reviewverdict.Context{BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, PolicyVersion: tc.policy})

			ok, _, reason, viaAcceptance, _, err := decisioninbox.RevalidateForMerge(ctx, rs.deps, rs.sourceControl, actor, repoFullName, n, "tok")
			if err != nil {
				t.Fatalf("RevalidateForMerge() error = %v, want nil", err)
			}
			if viaAcceptance {
				t.Fatal("RevalidateForMerge() viaAcceptance = true, want false: no acceptance was recorded")
			}
			if tc.wantOK {
				if !ok {
					t.Fatalf("RevalidateForMerge() ok = false (%q), want true: the verdict was recorded under the current policy", reason)
				}
				return
			}
			if ok {
				t.Fatal("RevalidateForMerge() ok = true, want a refusal: the verdict was recorded before its class counted open findings")
			}
			if want := ": " + string(autoapproval.ReasonPolicyVersionMismatch); !strings.HasSuffix(reason, want) {
				t.Fatalf("RevalidateForMerge() reason = %q, want it to end with %q", reason, want)
			}
		})
	}
}

// TestBuild_VerdictRecordedBeforeTheFindingAwareClassIsNotReadyToMerge: in
// the decision inbox, of two otherwise identical, fully eligible,
// platform-authored pull requests, the one whose auto verdict was recorded
// at version 1 drops out of ready_to_merge, and the one recorded under the
// current policy stays in it.
func TestBuild_VerdictRecordedBeforeTheFindingAwareClassIsNotReadyToMerge(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()

	const actorGitHubExternalID = "4233"
	tokenKey := []byte("01234567890123456789012345678901")
	actor := decisionInboxActorFixture(ctx, t, pool, "policy-bump-actor@example.com", actorGitHubExternalID, tokenKey)

	artifacts := narvipg.NewArtifactStore(pool)
	platformSession, err := narvipg.NewSessionStore(pool).Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub, CreatedBy: actor.ID})
	if err != nil {
		t.Fatalf("create platform session: %v", err)
	}

	const (
		preBumpPR = 51
		currentPR = 52
	)
	var prs []ports.OpenPR
	for _, seed := range []struct {
		number int
		policy int
	}{
		{preBumpPR, policyVersionBeforeFindingAwareClass},
		{currentPR, autoapproval.CurrentPolicyVersion},
	} {
		htmlURL := fmt.Sprintf("https://github.com/acme/policy-bump/pull/%d", seed.number)
		head := fmt.Sprintf("sha%d", seed.number)
		if _, err := artifacts.Create(ctx, sqlcgen.CreateArtifactParams{
			SessionID: platformSession.ID, Type: sqlcgen.ArtifactTypePr, Url: htmlURL, Metadata: []byte("{}"),
		}); err != nil {
			t.Fatalf("mark PR #%d platform-authored: %v", seed.number, err)
		}
		seedAutoVerdictAtPolicy(ctx, t, pool, "acme/policy-bump", int32(seed.number), head, seed.policy)
		prs = append(prs, ports.OpenPR{
			Owner: "acme", Repo: "policy-bump", Number: seed.number, Title: "otherwise fully eligible",
			HTMLURL: htmlURL, HeadSHA: head,
			BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA,
			Assignees:    []ports.PRPerson{{ExternalID: actorGitHubExternalID, Login: "actor"}},
			CIConclusion: ports.CIConclusionSuccess,
			Labels:       []string{"review:low-risk"},
			CreatedAt:    time.Now(),
		})
	}
	fakeSCM := &fakeDecisionInboxSourceControl{openPRsByExternalID: map[string][]ports.OpenPR{actorGitHubExternalID: prs}}

	deps := decisioninbox.Deps{
		GitHubOutbound: testBotOutbound,
		Plans:          narvipg.NewPlanStore(pool), Sessions: narvipg.NewSessionStore(pool), Participants: narvipg.NewParticipantStore(pool),
		Automations: narvipg.NewAutomationStore(pool), Outbox: narvipg.NewOutboxStore(pool, false),
		ReviewFindings: narvipg.NewReviewFindingStore(pool), SentinelFixes: narvipg.NewSentinelFixStore(pool),
		Artifacts: artifacts, Identities: narvipg.NewIdentityStore(pool),
		SCMCache:           decisioninbox.NewSCMCache(fakeSCM, platform.DefaultTimeouts()),
		TokenEncryptionKey: tokenKey,
		Timeouts:           platform.DefaultTimeouts(),
		ReviewVerdict:      appreviewverdict.Deps{ReviewVerdicts: narvipg.NewReviewVerdictStore(pool), RepoSettings: narvipg.NewRepoSettingsStore(pool), ReviewFindings: narvipg.NewReviewFindingStore(pool), AutoApprovalOutcomes: narvipg.NewAutoApprovalOutcomeStore(pool), Timeouts: platform.DefaultTimeouts()},
	}

	result, err := decisioninbox.Build(ctx, deps, actor.ID, authz.RoleMember, time.Now())
	if err != nil {
		t.Fatalf("Build() error = %v, want nil", err)
	}
	for _, want := range []struct {
		number int
		kind   decisioninboxdomain.Kind
		why    string
	}{
		{preBumpPR, decisioninboxdomain.KindNeedsReview, "its verdict was recorded at policy version 1, before its class counted open findings"},
		{currentPR, decisioninboxdomain.KindReadyToMerge, "its verdict was recorded under the current policy, and nothing else differs"},
	} {
		item := findItemByPR(result.Items, want.number)
		if item == nil {
			t.Fatalf("PR #%d missing from the inbox entirely", want.number)
		}
		if item.Kind != want.kind {
			t.Errorf("PR #%d Kind = %s, want %s: %s", want.number, item.Kind, want.kind, want.why)
		}
	}
}

// seedAutoVerdictAtPolicy is seedAutoApprovedVerdict with the verdict's
// recorded policy version chosen by the caller: an auto verdict at headSHA,
// on this package's eligible base.
func seedAutoVerdictAtPolicy(ctx context.Context, t *testing.T, pool *pgxpool.Pool, repoFullName string, prNumber int32, headSHA string, policyVersion int) {
	t.Helper()
	verdict := review.Verdict{
		RiskLevel:         review.RiskLevelLow,
		Premise:           review.PremiseStateOK,
		TestsCoverage:     review.TestsCoverageStateAdequate,
		DocsDrift:         review.DocsDriftStateNone,
		ProposedShippable: review.ProposedShippableAuto,
		FilesChanged:      3,
	}
	verdict.Shippable = review.ComputeShippable(verdict.RiskLevel, verdict.TestsCoverage, verdict.Premise, review.DescriptionAdequacyOK, review.CounterReviewDone, review.OpenFindings{Known: true}, review.ContestedPointsNone).Class()
	verdictContext := reviewverdict.Context{BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, PolicyVersion: policyVersion}
	if _, err := appreviewverdict.Insert(ctx, narvipg.NewReviewVerdictStore(pool), narvipg.NewRepoSettingsStore(pool), false, repoFullName, prNumber, headSHA, pgtype.UUID{}, verdict, reviewpost.Digest{Summary: "Test-seeded verdict."}, "", review.CounterReviewDone, reviewpost.FactCheckDone, 0, reviewpost.SecondFactCheck{}, nil, nil, "", false, verdictContext, pgtype.UUID{}, reviewverdict.CounterReviewRecord{}, appreviewverdict.Header{}); err != nil {
		t.Fatalf("seed the verdict for %s#%d at policy version %d: %v", repoFullName, prNumber, policyVersion, err)
	}
}
