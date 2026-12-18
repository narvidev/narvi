//go:build integration

// Integration tests for ListDecisionInbox/MergePullRequest (
// "decision inbox: read model + API", §16) against a REAL Postgres
// instance -- gated behind the "integration" build tag. Deliberately a
// SELF-CONTAINED router (auth.Middleware + these two routes only) rather
// than extending this package's own shared testRig (httpapi_integration_
// test.go): testRig is a large, heavily-shared fixture many other tests
// already depend on, and these two handlers need nothing from it beyond
// the SAME shared Postgres pool (newTestPool, already in scope in this
// package) and the SAME auth.Middleware every other route already uses.
package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/auth"
	"github.com/narvidev/narvi/internal/adapters/inbound/httpapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/decisioninbox"
	"github.com/narvidev/narvi/internal/app/ports"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
	"github.com/narvidev/narvi/internal/platform"
)

// decisionInboxTokenKey is a fixed, valid 32-byte AES key -- mirrors
// httpapi_integration_test.go's own tokenEncryptionKey literal exactly
// ("01234567890123456789012345678901", 32 bytes).
var decisionInboxTokenKey = []byte("01234567890123456789012345678901")

// decisionInboxBotToken is the deployment's bot token in this file's
// rigs: the credential a base branch's required checks are read with
// (§21.2), never the acting person's own.
const decisionInboxBotToken = "decision-inbox-bot-token"

// decisionInboxTestRig is this file's own small, self-contained fixture --
// see this file's own top doc comment for why it does not reuse testRig.
type decisionInboxTestRig struct {
	pool                  *pgxpool.Pool
	users                 *narvipg.UserStore
	userSessions          *narvipg.UserSessionStore
	identities            *narvipg.IdentityStore
	sessions              *narvipg.SessionStore
	artifacts             *narvipg.ArtifactStore
	auditLog              *narvipg.AuditLogStore
	reviewVerdicts        *narvipg.ReviewVerdictStore
	githubPRSessions      *narvipg.GitHubPRSessionStore
	releaseManifestChecks *narvipg.ReleaseManifestCheckStore
	server                *httptest.Server
}

// seedAutoApprovedVerdict inserts a Shippable=auto review_verdicts row at
// headSHA -- (§21.1/§21.2): the REAL auto-approval eligibility
// engine now requires one before any PR classifies ready_to_merge or
// re-validates eligible at merge/click time, mirroring internal/app/
// decisioninbox's own identical seedAutoApprovedVerdict helper
// (aggregate_integration_test.go) -- see that helper's own doc comment
// for why this must be genuinely present, never assumed, in a fixture
// this file claims is "otherwise fully eligible".
func (rig *decisionInboxTestRig) seedAutoApprovedVerdict(ctx context.Context, t *testing.T, repoFullName string, prNumber int32, headSHA string) {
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
	// verdictContext (§21.1's amendment) mirrors internal/app/
	// decisioninbox's own identical seedAutoApprovedVerdict fixture
	// (aggregate_integration_test.go): testEligibleBaseRef/
	// testEligibleBaseSHA, matching every "otherwise fully eligible"
	// ports.OpenPR fixture in this file.
	verdictContext := reviewverdict.Context{BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, PolicyVersion: autoapproval.CurrentPolicyVersion}
	if _, err := appreviewverdict.Insert(ctx, rig.reviewVerdicts, narvipg.NewRepoSettingsStore(rig.pool), false, repoFullName, prNumber, headSHA, pgtype.UUID{}, verdict, reviewpost.Digest{Summary: "Test-seeded verdict."}, "", review.CounterReviewDone, reviewpost.FactCheckDone, 0, reviewpost.SecondFactCheck{}, nil, nil, "", false, verdictContext, pgtype.UUID{}, reviewverdict.CounterReviewRecord{}, appreviewverdict.Header{}, ""); err != nil {
		t.Fatalf("seed auto-approved review_verdicts row for %s#%d: %v", repoFullName, prNumber, err)
	}
}

// seedReviewAttemptTurn (round 3, finding R10, adversarial review) seeds
// a real, minimal is_review_attempt=true turn (on a throwaway session)
// and returns its id -- HasNewerReviewAttempt now fails CLOSED
// (hasNewer=true, "deny the waiver") whenever an acceptance's own
// AttemptID is empty, so any fixture that seeds a verdict meaning to be
// ACCEPTED, and later read back as currently APPLICABLE, must record a
// real attempt id here rather than the zero pgtype.UUID{} this file used
// before this fix -- otherwise the resulting acceptance can never
// actually apply, exactly the residual R10's own fix accepts for a
// verdict that genuinely carries no attempt id (a pre-migration-000130
// row, never backfilled).
func seedReviewAttemptTurn(ctx context.Context, t *testing.T, pool *pgxpool.Pool) pgtype.UUID {
	t.Helper()
	session, err := narvipg.NewSessionStore(pool).Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub})
	if err != nil {
		t.Fatalf("seedReviewAttemptTurn: create session: %v", err)
	}
	turn, err := narvipg.NewTurnStore(pool).Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusCompleted, IsReviewAttempt: true})
	if err != nil {
		t.Fatalf("seedReviewAttemptTurn: create turn: %v", err)
	}
	return turn.ID
}

// seedNotShippableAutoVerdict is seedAutoApprovedVerdict's own sibling --
// the SAME "otherwise fully eligible" shape (adequate coverage, ok
// premise, matching base/policy context) except RiskLevel is HIGH, which
// baselineFromRisk (review/shippable.go) maps to ShippableNeedsHuman
// regardless of every floor -- the ONE criterion this fixture means to
// fail, mirroring internal/app/decisioninbox's own identical fixture
// (acceptance_integration_test.go). Used by F1's own reproduction test
// below to seed a verdict an acceptance is needed to merge past.
//
// Records a REAL attempt id (seedReviewAttemptTurn, round 3, finding R10)
// on the seeded review_verdicts row -- httpapi.AcceptReviewVerdict
// forwards record.AttemptID straight onto the resulting acceptance, so
// this is what lets that acceptance actually read as applicable
// afterward (HasNewerReviewAttempt's own fail-closed default on an EMPTY
// attempt id would otherwise make every acceptance created against this
// fixture permanently inapplicable).
func (rig *decisionInboxTestRig) seedNotShippableAutoVerdict(ctx context.Context, t *testing.T, repoFullName string, prNumber int32, headSHA string) {
	t.Helper()
	verdict := review.Verdict{
		RiskLevel:         review.RiskLevelHigh,
		Premise:           review.PremiseStateOK,
		TestsCoverage:     review.TestsCoverageStateAdequate,
		DocsDrift:         review.DocsDriftStateNone,
		ProposedShippable: review.ProposedShippableNeedsHuman,
		FilesChanged:      3,
	}
	verdict.Shippable = review.ComputeShippable(verdict.RiskLevel, verdict.TestsCoverage, verdict.Premise, review.DescriptionAdequacyOK, review.CounterReviewDone, review.OpenFindings{Known: true}, review.ContestedPointsNone).Class()
	if verdict.Shippable == review.ShippableAuto {
		t.Fatalf("seedNotShippableAutoVerdict: fixture bug -- RiskLevelHigh computed Shippable=auto, want anything else")
	}
	verdictContext := reviewverdict.Context{BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, PolicyVersion: autoapproval.CurrentPolicyVersion}
	attemptID := seedReviewAttemptTurn(ctx, t, rig.pool)
	if _, err := appreviewverdict.Insert(ctx, rig.reviewVerdicts, narvipg.NewRepoSettingsStore(rig.pool), false, repoFullName, prNumber, headSHA, pgtype.UUID{}, verdict, reviewpost.Digest{Summary: "Test-seeded high-risk verdict."}, "", review.CounterReviewDone, reviewpost.FactCheckDone, 0, reviewpost.SecondFactCheck{}, nil, nil, "", false, verdictContext, attemptID, reviewverdict.CounterReviewRecord{}, appreviewverdict.Header{}, ""); err != nil {
		t.Fatalf("seed not-shippable-auto review_verdicts row for %s#%d: %v", repoFullName, prNumber, err)
	}
}

// testEligibleBaseRef/testEligibleBaseSHA (§21.1's amendment) mirror
// internal/app/decisioninbox's own identical shared fixture pair
// (aggregate_integration_test.go) -- every "eligible" ports.OpenPR
// fixture in this file sets both on the live PR, matching
// seedAutoApprovedVerdict's own recorded context above.
const (
	testEligibleBaseRef = "main"
	testEligibleBaseSHA = "sha-eligible-base"
)

// fakeMergeSourceControl is a minimal test-only ports.SourceControl,
// configurable per test -- mirrors reviewfindings_integration_test.go's
// own applySuggestionFakeSourceControl precedent, narrowed to exactly the
// two methods decisioninbox.RevalidateForMerge/Build actually call
// (ListOpenPRsForUser, MergePR); every other method returns a plain "not
// implemented" error.
type fakeMergeSourceControl struct {
	openPRs    []ports.OpenPR
	mergeSHA   string
	mergeErr   error
	mergeCalls []ports.MergePRSpec

	// listOpenPRsCalls counts every ListOpenPRsForUser call this fake
	// receives -- a viewer, unconditionally denied ActionMergePR, must be
	// rejected at the cheap
	// role-only pre-check BEFORE the expensive live SCM re-validation ever
	// calls this method at all.
	listOpenPRsCalls int

	// truncated is threaded straight through to ListOpenPRsForUser's own
	// return -- ports.SourceControl.ListOpenPRsForUser's own "one of
	// GitHub's two underlying search queries itself failed while the
	// other still returned a real, if incomplete, result" signal
	// (scmcache.go's own doc comment on its identically-named return).
	// Every existing test in this file leaves this at its bool
	// zero-value (false, an ordinary complete fetch) -- only
	// TestListDecisionInbox_ScmFetchFailedWithRealScmAsOf sets it, to
	// drive a genuine partial-fetch read through the real SCMCache/Build
	// pipeline, never a hand-built response.
	truncated bool

	// resolveBranchSHA/resolveBranchSHAErr (finding F1, §21.1's amendment)
	// back ResolveBranchSHA below -- revalidateCore now resolves the base
	// branch's LIVE tip independently, rather than trusting
	// ports.OpenPR.BaseSHA (GitHub's own possibly-stale
	// `pull_request.base.sha` snapshot). Both zero (every EXISTING test
	// in this file) falls back to scanning f.openPRs for one reporting
	// spec.Branch as its own BaseRef, returning THAT PR's own BaseSHA --
	// so every existing fixture here, which already sets BaseRef/BaseSHA
	// consistently, gets a live resolution "for free" with no per-test
	// literal changes needed.
	resolveBranchSHA    string
	resolveBranchSHAErr error

	// requiredChecksByBranch/requiredChecksCalls back ListRequiredChecks
	// below (§21.2's "CI green means the required checks"): a branch absent
	// from the map -- the nil map included, as in every test that never
	// sets it -- requires nothing.
	requiredChecksByBranch map[string][]ports.RequiredCheck
	requiredChecksCalls    []ports.ListRequiredChecksSpec
}

var _ ports.SourceControl = (*fakeMergeSourceControl)(nil)

func (f *fakeMergeSourceControl) ListRequiredChecks(_ context.Context, spec ports.ListRequiredChecksSpec) ([]ports.RequiredCheck, error) {
	f.requiredChecksCalls = append(f.requiredChecksCalls, spec)
	return f.requiredChecksByBranch[spec.Branch], nil
}

// ResolveAppID names no App: no test here gives a commit status an App
// posted without its id.
func (f *fakeMergeSourceControl) ResolveAppID(_ context.Context, spec ports.ResolveAppIDSpec) (int64, error) {
	return 0, fmt.Errorf("fakeMergeSourceControl: slug %s: %w", spec.Slug, ports.ErrAppNotFound)
}

func (f *fakeMergeSourceControl) ListOpenPRsForUser(context.Context, ports.ListOpenPRsForUserSpec) ([]ports.OpenPR, bool, error) {
	f.listOpenPRsCalls++
	return f.openPRs, f.truncated, nil
}
func (f *fakeMergeSourceControl) ResolveCodeOwners(context.Context, ports.ResolveCodeOwnersSpec) ([]ports.Owner, error) {
	return nil, nil
}
func (f *fakeMergeSourceControl) MergePR(_ context.Context, spec ports.MergePRSpec) (string, error) {
	f.mergeCalls = append(f.mergeCalls, spec)
	if f.mergeErr != nil {
		return "", f.mergeErr
	}
	return f.mergeSHA, nil
}
func (f *fakeMergeSourceControl) CreatePR(context.Context, ports.CreatePRSpec) (ports.PRRef, error) {
	return ports.PRRef{}, errors.New("not implemented")
}
func (f *fakeMergeSourceControl) ResolveBranchSHA(_ context.Context, spec ports.ResolveBranchSHASpec) (string, string, error) {
	if f.resolveBranchSHAErr != nil {
		return "", "", f.resolveBranchSHAErr
	}
	if f.resolveBranchSHA != "" {
		return f.resolveBranchSHA, spec.Branch, nil
	}
	for _, pr := range f.openPRs {
		if pr.BaseRef == spec.Branch {
			return pr.BaseSHA, spec.Branch, nil
		}
	}
	return "", "", fmt.Errorf("fakeMergeSourceControl: ResolveBranchSHA: no seeded PR reports base ref %q", spec.Branch)
}

// IsAncestor (D3, second adversarial-review round) is never exercised by
// this file's own tests (no test here perturbs resolveBranchSHA away
// from a seeded PR's own matching BaseSHA) -- stubbed only for
// ports.SourceControl interface satisfaction.
func (f *fakeMergeSourceControl) IsAncestor(context.Context, ports.IsAncestorSpec) (bool, error) {
	return false, nil
}
func (f *fakeMergeSourceControl) ResolveContractsFingerprint(context.Context, ports.ResolveContractsFingerprintSpec) (string, bool, error) {
	return "", false, errors.New("not implemented")
}
func (f *fakeMergeSourceControl) CheckRepoAccess(context.Context, ports.CheckRepoAccessSpec) (bool, error) {
	return false, errors.New("not implemented")
}

// RepoPermissions answers as this fake's CheckRepoAccess does, Pull only.
func (f *fakeMergeSourceControl) RepoPermissions(ctx context.Context, spec ports.CheckRepoAccessSpec) (ports.RepoPermissions, error) {
	pull, err := f.CheckRepoAccess(ctx, spec)
	return ports.RepoPermissions{Pull: pull}, err
}
func (f *fakeMergeSourceControl) GetFileContent(context.Context, ports.GetFileContentSpec) (string, string, bool, error) {
	return "", "", false, errors.New("not implemented")
}
func (f *fakeMergeSourceControl) UpdateFileContent(context.Context, ports.UpdateFileContentSpec) (string, error) {
	return "", errors.New("not implemented")
}
func (f *fakeMergeSourceControl) RegisterPRStack(context.Context, ports.RegisterPRStackSpec) error {
	return errors.New("not implemented")
}
func (f *fakeMergeSourceControl) ListMergedBetween(context.Context, ports.ListMergedBetweenSpec) ([]ports.MergedPR, bool, error) {
	return nil, false, errors.New("not implemented")
}
func (f *fakeMergeSourceControl) CreateBranch(context.Context, ports.CreateBranchSpec) error {
	return errors.New("not implemented")
}
func (f *fakeMergeSourceControl) GetPRBody(context.Context, string, string, int, string) (string, bool, error) {
	return "", false, errors.New("not implemented")
}
func (f *fakeMergeSourceControl) UpdatePRBody(context.Context, ports.UpdatePRBodySpec) error {
	return errors.New("not implemented")
}
func (f *fakeMergeSourceControl) GetOpenPR(context.Context, string, string, int, string) (ports.OpenPR, bool, error) {
	// §21.2 stage 2: this fake backs the HUMAN-clicked Merge
	// endpoint's own tests (MergePullRequest -> RevalidateForMerge),
	// which never calls GetOpenPR at all (that is RevalidateForAutoMerge's
	// own machine-caller primitive) -- not implemented is the correct,
	// never-exercised default here.
	return ports.OpenPR{}, false, errors.New("not implemented")
}

func newDecisionInboxTestRig(t *testing.T, sourceControl ports.SourceControl) *decisionInboxTestRig {
	t.Helper()
	return newDecisionInboxTestRigWithOutbound(t, sourceControl, platform.MustNewGitHubOutboundConfig(decisionInboxBotToken))
}

// newDecisionInboxTestRigWithOutbound is newDecisionInboxTestRig with the
// deployment's GitHub outbound axis given explicitly -- nil for a
// deployment with GitHub outbound off.
func newDecisionInboxTestRigWithOutbound(t *testing.T, sourceControl ports.SourceControl, outbound *platform.GitHubOutboundConfig) *decisionInboxTestRig {
	t.Helper()
	pool := newTestPool(t)

	users := narvipg.NewUserStore(pool)
	userSessions := narvipg.NewUserSessionStore(pool)
	identities := narvipg.NewIdentityStore(pool)
	sessions := narvipg.NewSessionStore(pool)
	artifacts := narvipg.NewArtifactStore(pool)
	reviewFindings := narvipg.NewReviewFindingStore(pool)
	reviewVerdicts := narvipg.NewReviewVerdictStore(pool)
	githubPRSessions := narvipg.NewGitHubPRSessionStore(pool)
	releaseManifestChecks := narvipg.NewReleaseManifestCheckStore(pool)

	deps := decisioninbox.Deps{
		Plans:                 narvipg.NewPlanStore(pool),
		Sessions:              sessions,
		Participants:          narvipg.NewParticipantStore(pool),
		Automations:           narvipg.NewAutomationStore(pool),
		Outbox:                narvipg.NewOutboxStore(pool, false),
		ReviewFindings:        reviewFindings,
		SentinelFixes:         narvipg.NewSentinelFixStore(pool),
		Artifacts:             artifacts,
		Identities:            identities,
		GitHubPRSessions:      githubPRSessions,
		ReleaseManifestChecks: releaseManifestChecks,
		// The freeze's banner and held marks (§40.2), as serve.go wires them.
		PlatformSettings: narvipg.NewPlatformSettingsStore(pool),
		Workflows:        narvipg.NewWorkflowStore(pool),
		SCMCache:         decisioninbox.NewSCMCache(sourceControl, platform.DefaultTimeouts()),
		// The bot credential the read model reads a base branch's required
		// checks with (§21.2), as controlplane/serve.go wires it.
		GitHubOutbound:     outbound,
		TokenEncryptionKey: decisionInboxTokenKey,
		Timeouts:           platform.DefaultTimeouts(),
		// (§21.1/§21.2): the REAL auto-approval eligibility
		// engine's own store dependencies.
		ReviewVerdict: appreviewverdict.Deps{
			ReviewVerdicts:       reviewVerdicts,
			RepoSettings:         narvipg.NewRepoSettingsStore(pool),
			ReviewFindings:       reviewFindings,
			AutoApprovalOutcomes: narvipg.NewAutoApprovalOutcomeStore(pool),
			// Acceptances ("human acceptance of a verdict the engine
			// refuses", §21.1b) backs AcceptReviewVerdict/
			// RevokeReviewVerdictAcceptance below, and revalidateCore's
			// own GetActiveAcceptance/Applicable check.
			Acceptances: narvipg.NewReviewVerdictAcceptanceStore(pool),
			// Turns (finding F1, adversarial review, §21.1b) backs
			// HasNewerReviewAttempt -- mirrors production wiring
			// (controlplane/serve.go's own reviewVerdictDeps).
			Turns:    narvipg.NewTurnStore(pool),
			Timeouts: platform.DefaultTimeouts(),
		},
	}
	auditLog := narvipg.NewAuditLogStore(pool)

	router := chi.NewRouter()
	router.Route("/api/decision-inbox", func(r chi.Router) {
		r.Use(auth.Middleware(userSessions, users))
		r.Get("/", httpapi.ListDecisionInbox(deps))
		r.Post("/merge", httpapi.MergePullRequest(deps, sourceControl, auditLog))
		r.Post("/accept-verdict", httpapi.AcceptReviewVerdict(pool, deps, auditLog))
		r.Post("/revoke-verdict-acceptance", httpapi.RevokeReviewVerdictAcceptance(pool, deps, auditLog))
	})

	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	return &decisionInboxTestRig{
		pool: pool, users: users, userSessions: userSessions, identities: identities,
		sessions: sessions, artifacts: artifacts, auditLog: auditLog, reviewVerdicts: reviewVerdicts,
		githubPRSessions: githubPRSessions, releaseManifestChecks: releaseManifestChecks, server: server,
	}
}

// createAuthenticatedUser mirrors testRig.createAuthenticatedUser
// (httpapi_integration_test.go) exactly, duplicated here since this file
// deliberately does not construct a full testRig (this file's own top doc
// comment).
func (rig *decisionInboxTestRig) createAuthenticatedUser(ctx context.Context, t *testing.T, role sqlcgen.UserRole) (sqlcgen.User, string) {
	t.Helper()
	unique := fmt.Sprintf("decisioninbox-test-%d", time.Now().UnixNano())
	user, err := rig.users.Create(ctx, sqlcgen.CreateUserParams{PrimaryEmail: unique + "@example.com", DisplayName: "Test User", Role: role})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	token, err := platform.GenerateToken()
	if err != nil {
		t.Fatalf("generate token: %v", err)
	}
	if _, err := rig.userSessions.Create(ctx, sqlcgen.CreateUserSessionParams{
		UserID:    user.ID,
		TokenHash: platform.HashToken(token),
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(platform.DefaultTimeouts().UserSessionTTL), Valid: true},
	}); err != nil {
		t.Fatalf("create user session: %v", err)
	}
	return user, token
}

func (rig *decisionInboxTestRig) linkGitHub(ctx context.Context, t *testing.T, userID pgtype.UUID, externalID string) {
	t.Helper()
	encrypted, err := platform.EncryptToken(decisionInboxTokenKey, []byte("fake-gh-token"))
	if err != nil {
		t.Fatalf("encrypt token: %v", err)
	}
	if _, err := rig.identities.Create(ctx, sqlcgen.CreateIdentityParams{
		UserID: userID, Provider: sqlcgen.IdentityProviderGithub, ExternalID: externalID,
		EmailVerified: true, LinkedVia: sqlcgen.IdentityLinkedViaAutoEmail, AccessTokenEncrypted: encrypted,
	}); err != nil {
		t.Fatalf("create identity: %v", err)
	}
}

// markPlatformAuthored records a 'pr'-typed artifact for htmlURL, backed
// by a freshly created session -- the durable signal isPlatformAuthored
// (internal/app/decisioninbox) checks before ever classifying a PR
// ready_to_merge.
func (rig *decisionInboxTestRig) markPlatformAuthored(ctx context.Context, t *testing.T, createdBy pgtype.UUID, htmlURL string) {
	t.Helper()
	session, err := rig.sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub, CreatedBy: createdBy})
	if err != nil {
		t.Fatalf("create platform session: %v", err)
	}
	if _, err := rig.artifacts.Create(ctx, sqlcgen.CreateArtifactParams{
		SessionID: session.ID, Type: sqlcgen.ArtifactTypePr, Url: htmlURL, Metadata: []byte("{}"),
	}); err != nil {
		t.Fatalf("create pr artifact: %v", err)
	}
}

func (rig *decisionInboxTestRig) doJSON(t *testing.T, method, path string, body []byte, v any, token string) int {
	t.Helper()
	req, err := http.NewRequest(method, rig.server.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.AddCookie(&http.Cookie{Name: platform.AuthSessionCookieName, Value: token})
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if v != nil {
		if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
			t.Fatalf("decode response: %v", err)
		}
	}
	return resp.StatusCode
}

// mergeRefusal is the 409 body of POST /api/decision-inbox/merge: the
// error text and, when the merge criteria refused, the unmet criteria
// (nil when the key is absent).
type mergeRefusal struct {
	Error         string                     `json:"error"`
	UnmetCriteria *[]restdtos.MergeCriterion `json:"unmetCriteria"`
}

// listedOnTheWire is a wire list as criterion/kind, with [subject] when
// an entry names one and /waived when an acceptance lifts it; nil for an
// absent list.
func listedOnTheWire(entries *[]restdtos.MergeCriterion) []string {
	if entries == nil {
		return nil
	}
	out := make([]string, 0, len(*entries))
	for _, e := range *entries {
		listed := string(e.Criterion) + "/" + string(e.Kind)
		if e.Subject != nil {
			listed += "[" + *e.Subject + "]"
		}
		if e.Waived {
			listed += "/waived"
		}
		out = append(out, listed)
	}
	return out
}

func TestListDecisionInbox_RequiresAuth(t *testing.T) {
	rig := newDecisionInboxTestRig(t, &fakeMergeSourceControl{})

	status := rig.doJSON(t, http.MethodGet, "/api/decision-inbox", nil, nil, "")
	if status != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", status, http.StatusUnauthorized)
	}
}

func TestListDecisionInbox_EmptyForFreshUser(t *testing.T) {
	rig := newDecisionInboxTestRig(t, &fakeMergeSourceControl{})
	ctx := context.Background()
	_, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleMember)

	var got restdtos.ListDecisionInboxResponse
	status := rig.doJSON(t, http.MethodGet, "/api/decision-inbox", nil, &got, token)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want %d", status, http.StatusOK)
	}
	if len(got.Items) != 0 {
		t.Errorf("Items = %+v, want empty for a fresh user with no linked GitHub identity and no plans", got.Items)
	}
	if got.ScmAsOf != nil {
		t.Errorf("ScmAsOf = %v, want nil (no linked GitHub identity)", *got.ScmAsOf)
	}
	if got.DecisionLatencyComputed {
		t.Error("DecisionLatencyComputed = true, want false (no decisions in the window yet)")
	}
}

// TestListDecisionInbox_ScmFetchFailedWithRealScmAsOf_GenuinePartialFetch
// is §16's own decision-inbox partial-fetch state, driven end to end
// through this package's real HTTP route, decisioninbox.Build, and the
// real *decisioninbox.SCMCache -- never a hand-built
// restdtos.ListDecisionInboxResponse. Result.SCMFetchFailed's own doc
// comment on aggregate.go documents this exact combination (scmAsOf
// non-nil AND scmFetchFailed true) as a genuine, real state -- "a
// partial-but-real fetch can legitimately carry both a real as-of
// instant and a flag telling the caller not to present the rows present
// as complete" -- but before this test, nothing exercised it beyond
// internal/app/decisioninbox's own TestBuild_SCMFetchFailedSignal, which
// calls decisioninbox.Build directly (the app layer only); this is the
// same real condition, one layer further out, proving the wire response
// this endpoint actually returns carries both fields together, not just
// the Result the app layer builds internally.
//
// The ONLY fake in this test is fakeMergeSourceControl itself, at the
// outermost ports.SourceControl seam -- truncated:true is exactly what a
// real githubapi.Adapter would return had one of its own two paginated
// GitHub search queries failed while the other still returned a real,
// if incomplete, page (scmcache.go's own doc comment); everything
// between that seam and the JSON this test decodes (SCMCache's TTL
// cache, buildPRItems' degraded-folding, decisionInboxResultToDTO's own
// wire mapping) is the real, unmodified production code path.
func TestListDecisionInbox_ScmFetchFailedWithRealScmAsOf_GenuinePartialFetch(t *testing.T) {
	const htmlURL = "https://github.com/acme/widgets/pull/1500"
	fakeSCM := &fakeMergeSourceControl{
		openPRs: []ports.OpenPR{
			{
				Owner: "acme", Repo: "widgets", Number: 1500, Title: "partial fetch", HTMLURL: htmlURL,
				HeadSHA: "headsha1500", Assignees: []ports.PRPerson{{ExternalID: "9007", Login: "octocat"}},
				CIConclusion: ports.CIConclusionSuccess, Labels: []string{"review:low-risk"},
			},
		},
		truncated: true,
	}
	rig := newDecisionInboxTestRig(t, fakeSCM)
	ctx := context.Background()

	user, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleMember)
	rig.linkGitHub(ctx, t, user.ID, "9007")

	var got restdtos.ListDecisionInboxResponse
	status := rig.doJSON(t, http.MethodGet, "/api/decision-inbox", nil, &got, token)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want %d", status, http.StatusOK)
	}

	if got.ScmAsOf == nil {
		t.Error("ScmAsOf = nil, want a real timestamp -- the fetch itself succeeded (truncated is a PARTIAL result, not a failed one)")
	} else if got.ScmAsOf.IsZero() {
		t.Error("ScmAsOf is the zero time, want a real fetch-completion instant")
	}
	if !got.ScmFetchFailed {
		t.Error("ScmFetchFailed = false, want true -- a truncated GitHub read must not be presented as a complete one")
	}
	// The partial batch still surfaces what it DID get -- a degraded
	// fetch must never suppress the rows it successfully read, only flag
	// them as possibly incomplete via ScmFetchFailed above.
	found := false
	for _, it := range got.Items {
		if it.PrNumber != nil && *it.PrNumber == 1500 {
			found = true
		}
	}
	if !found {
		t.Errorf("PR #1500 missing from a partial-but-real fetch's own Items: %+v", got.Items)
	}
}

func TestMergePullRequest_HappyPath(t *testing.T) {
	const htmlURL = "https://github.com/acme/widgets/pull/1204"
	fakeSCM := &fakeMergeSourceControl{
		openPRs: []ports.OpenPR{
			{
				Owner: "acme", Repo: "widgets", Number: 1204, Title: "low risk", HTMLURL: htmlURL,
				HeadSHA: "headsha1204", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, Assignees: []ports.PRPerson{{ExternalID: "9001", Login: "octocat"}},
				CIConclusion: ports.CIConclusionSuccess, Labels: []string{"review:low-risk"},
			},
		},
		mergeSHA: "merged-sha-abc",
	}
	rig := newDecisionInboxTestRig(t, fakeSCM)
	ctx := context.Background()

	user, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleMember)
	rig.linkGitHub(ctx, t, user.ID, "9001")
	rig.markPlatformAuthored(ctx, t, user.ID, htmlURL)
	rig.seedAutoApprovedVerdict(ctx, t, "acme/widgets", 1204, "headsha1204")

	// §30.7 stamps each recorded auto-approval outcome with the egress
	// mode that held when it was observed, and the calibration query
	// excludes shadow ones. A repo with no repo_settings row resolves
	// shadow, so arm it BEFORE the merge -- a stamp already written
	// cannot be changed afterwards. This test is about whether a
	// 'confirmed' outcome is recorded, not about egress mode.
	if _, err := narvipg.NewRepoSettingsStore(rig.pool).UpsertLiveEgressEnabled(ctx, "acme/widgets", true); err != nil {
		t.Fatalf("arm live egress: %v", err)
	}

	body, err := json.Marshal(restdtos.MergePullRequestRequest{RepoFullName: "acme/widgets", PrNumber: 1204})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}

	var got restdtos.MergePullRequestResponse
	status := rig.doJSON(t, http.MethodPost, "/api/decision-inbox/merge", body, &got, token)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want %d", status, http.StatusOK)
	}
	if !got.Merged || got.MergeCommitSha != "merged-sha-abc" {
		t.Errorf("response = %+v, want a successful merge with the fake's own sha", got)
	}
	if len(fakeSCM.mergeCalls) != 1 || fakeSCM.mergeCalls[0].HeadSHA != "headsha1204" {
		t.Errorf("MergePR calls = %+v, want exactly one call with HeadSHA=headsha1204 (the freshly revalidated head, never a stale/client-supplied one)", fakeSCM.mergeCalls)
	}

	// This human 1-click merge path must now record a 'confirmed'
	// auto-approval outcome -- previously, RecordConfirmed's only real caller was the armed auto-merge
	// worker, so this endpoint (the ONE merge path every unarmed repo
	// actually uses, for the entire calibration window §21.2 names this
	// metric as existing to inform) never contributed a single
	// 'confirmed' row.
	total, contested, err := narvipg.NewAutoApprovalOutcomeStore(rig.pool).CountInWindow(ctx, "acme/widgets", pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true})
	if err != nil {
		t.Fatalf("count auto-approval outcomes: %v", err)
	}
	if total != 1 || contested != 0 {
		t.Errorf("outcome counts = (total=%d, contested=%d), want (1, 0) -- the human 1-click merge must record a 'confirmed' outcome", total, contested)
	}
}

// TestMergePullRequest_AcceptedVerdict_RecordsAcceptedOverride reproduces
// finding F1 (adversarial review) end to end, exactly as it was found:
// a high-risk/needs-human verdict refuses the merge (409), a maintainer+
// accepts it (201), the merge then succeeds (200), and -- the decisive
// assertion this test exists to pin -- auto_approval_outcomes records
// 'accepted_override', NEVER 'confirmed' and NEVER plain 'overridden'
// (asserted against the outcome COLUMN itself, round-5 finding V2, so
// this test can actually tell those three values apart), and
// CountInWindow EXCLUDES it from both total and contested (round-5
// finding V1: it was never an auto-approved PR at all, so it does not
// belong in either half of that population -- see
// autoapprovaloutcomes.sql's own comment for the full "why"). Before the
// F1 fix, MergePullRequest called RecordConfirmed unconditionally after
// any successful merge, so this exact sequence wrote outcome='confirmed',
// mechanically driving the contradiction rate DOWN with every acceptance
// -- the harm §21.1b names by hand. Also pins the merge_pr audit row's
// own new via_acceptance/acceptance_id fields.
func TestMergePullRequest_AcceptedVerdict_RecordsAcceptedOverride(t *testing.T) {
	const htmlURL = "https://github.com/acme/widgets/pull/1205"
	const repoFullName = "acme/widgets"
	fakeSCM := &fakeMergeSourceControl{
		openPRs: []ports.OpenPR{
			{
				Owner: "acme", Repo: "widgets", Number: 1205, Title: "risky but accepted", HTMLURL: htmlURL,
				HeadSHA: "headsha1205", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, Assignees: []ports.PRPerson{{ExternalID: "9002", Login: "octocat"}},
				CIConclusion: ports.CIConclusionSuccess,
			},
		},
		mergeSHA: "merged-sha-accepted",
	}
	rig := newDecisionInboxTestRig(t, fakeSCM)
	ctx := context.Background()

	user, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleMaintainer)
	rig.linkGitHub(ctx, t, user.ID, "9002")
	rig.markPlatformAuthored(ctx, t, user.ID, htmlURL)
	rig.seedNotShippableAutoVerdict(ctx, t, repoFullName, 1205, "headsha1205")

	if _, err := narvipg.NewRepoSettingsStore(rig.pool).UpsertLiveEgressEnabled(ctx, repoFullName, true); err != nil {
		t.Fatalf("arm live egress: %v", err)
	}

	mergeBody, err := json.Marshal(restdtos.MergePullRequestRequest{RepoFullName: repoFullName, PrNumber: 1205})
	if err != nil {
		t.Fatalf("marshal merge request: %v", err)
	}

	// Phase 1: the engine refuses -- 409, high-risk verdict, no
	// acceptance yet.
	status := rig.doJSON(t, http.MethodPost, "/api/decision-inbox/merge", mergeBody, nil, token)
	if status != http.StatusConflict {
		t.Fatalf("merge status (before acceptance) = %d, want %d", status, http.StatusConflict)
	}

	record, hasVerdict, err := appreviewverdict.GetLatest(ctx, appreviewverdict.Deps{ReviewVerdicts: rig.reviewVerdicts}, repoFullName, 1205)
	if err != nil || !hasVerdict {
		t.Fatalf("GetLatest: hasVerdict=%v err=%v", hasVerdict, err)
	}

	// Phase 2: a maintainer+ accepts it -- 201.
	acceptBody, err := json.Marshal(restdtos.AcceptReviewVerdictRequest{
		RepoFullName: repoFullName, PrNumber: 1205, VerdictId: record.ID,
		Justification: "Reviewed offline with the team; the risk is understood and accepted for this one PR.",
	})
	if err != nil {
		t.Fatalf("marshal accept request: %v", err)
	}
	var accepted restdtos.ReviewVerdictAcceptance
	if status := rig.doJSON(t, http.MethodPost, "/api/decision-inbox/accept-verdict", acceptBody, &accepted, token); status != http.StatusCreated {
		t.Fatalf("accept status = %d, want %d", status, http.StatusCreated)
	}

	// Phase 3: the merge now succeeds -- 200.
	var got restdtos.MergePullRequestResponse
	status = rig.doJSON(t, http.MethodPost, "/api/decision-inbox/merge", mergeBody, &got, token)
	if status != http.StatusOK {
		t.Fatalf("merge status (after acceptance) = %d, want %d", status, http.StatusOK)
	}
	if !got.Merged || got.MergeCommitSha != "merged-sha-accepted" {
		t.Errorf("response = %+v, want a successful merge with the fake's own sha", got)
	}

	// THE DECISIVE ASSERTION, part 1 (round-5 finding V2): assert the
	// `outcome` COLUMN itself, not just the aggregate (total, contested)
	// pair below -- the aggregate alone cannot distinguish
	// 'accepted_override' from 'overridden' (both are, or were, counted
	// identically by CountInWindow), so it cannot detect a regression of
	// round 4's own defect: the wrong contested row winning the
	// ON CONFLICT DO NOTHING race. Query the row directly.
	var gotOutcome string
	if err := rig.pool.QueryRow(ctx,
		`SELECT outcome FROM auto_approval_outcomes WHERE repo_full_name = $1 AND pr_number = $2 AND head_sha = $3`,
		repoFullName, 1205, "headsha1205",
	).Scan(&gotOutcome); err != nil {
		t.Fatalf("query auto_approval_outcomes.outcome: %v", err)
	}
	if want := string(reviewverdict.OutcomeAcceptedOverride); gotOutcome != want {
		t.Fatalf("auto_approval_outcomes.outcome = %q, want %q -- an acceptance-driven merge must record 'accepted_override', never a clean 'confirmed' auto-approval or a plain pre-merge 'overridden' (finding F1)", gotOutcome, want)
	}

	// THE DECISIVE ASSERTION, part 2 (round-5 finding V1): 'accepted_override'
	// is EXCLUDED from both total and contested by CountInWindow -- this
	// PR was never auto-approved at all (the engine refused it), so it is
	// not part of the "auto-approved PRs" population §21.2's own
	// contradiction rate measures. See autoapprovaloutcomes.sql's own
	// CountAutoApprovalOutcomesInWindow comment for the full "why" and
	// the worked arithmetic. (Before that fix this asserted (1, 1) --
	// counting the row as both auto-approved AND contested, which is
	// exactly the mis-scoped population finding V1 corrects.)
	total, contested, err := narvipg.NewAutoApprovalOutcomeStore(rig.pool).CountInWindow(ctx, repoFullName, pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true})
	if err != nil {
		t.Fatalf("count auto-approval outcomes: %v", err)
	}
	if total != 0 || contested != 0 {
		t.Fatalf("outcome counts = (total=%d, contested=%d), want (0, 0) -- an 'accepted_override' row is excluded from both counts: it was never an auto-approved PR (finding V1)", total, contested)
	}

	// The merge_pr audit row carries the acceptance fact too.
	entries, err := narvipg.NewAuditLogStore(rig.pool).List(ctx, 20, 0)
	if err != nil {
		t.Fatalf("list audit log: %v", err)
	}
	found := false
	for _, e := range entries {
		if e.Action != "merge_pr" || e.ResourceID != fmt.Sprintf("%s#%d", repoFullName, 1205) {
			continue
		}
		found = true
		var detail map[string]any
		if err := json.Unmarshal(e.DetailJson, &detail); err != nil {
			t.Fatalf("unmarshal merge_pr audit detail: %v", err)
		}
		if viaAcceptance, _ := detail["via_acceptance"].(bool); !viaAcceptance {
			t.Errorf("merge_pr audit detail via_acceptance = %v, want true", detail["via_acceptance"])
		}
		if acceptanceID, _ := detail["acceptance_id"].(string); acceptanceID != accepted.Id {
			t.Errorf("merge_pr audit detail acceptance_id = %q, want %q", acceptanceID, accepted.Id)
		}
	}
	if !found {
		t.Error("no merge_pr audit_log entry found for this pull request")
	}
}

// TestListDecisionInbox_AcceptedVerdict_ShowsVerdictAndAcceptanceIds
// closes the reachability gap findings F3 and F11 (adversarial review)
// name: F3 requires a client to NAME the verdict it is accepting
// (AcceptReviewVerdictRequest.VerdictId), and F11 requires a client to be
// able to name the acceptance it wants to revoke
// (RevokeReviewVerdictAcceptanceRequest.Id) -- both ids must actually be
// reachable from a real read surface, not merely accepted as input. This
// test proves GET /api/decision-inbox is that surface: a PR with an
// active, applicable acceptance renders verdictId (the id a client would
// have named to create it) and acceptanceId (the id a client now needs to
// revoke it) alongside the existing acceptanceJustification/acceptedAt.
func TestListDecisionInbox_AcceptedVerdict_ShowsVerdictAndAcceptanceIds(t *testing.T) {
	const htmlURL = "https://github.com/acme/widgets/pull/1206"
	const repoFullName = "acme/widgets"
	fakeSCM := &fakeMergeSourceControl{
		openPRs: []ports.OpenPR{
			{
				Owner: "acme", Repo: "widgets", Number: 1206, Title: "risky but accepted", HTMLURL: htmlURL,
				HeadSHA: "headsha1206", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, Assignees: []ports.PRPerson{{ExternalID: "9003", Login: "octocat"}},
				CIConclusion: ports.CIConclusionSuccess,
			},
		},
	}
	rig := newDecisionInboxTestRig(t, fakeSCM)
	ctx := context.Background()

	user, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleMaintainer)
	rig.linkGitHub(ctx, t, user.ID, "9003")
	rig.markPlatformAuthored(ctx, t, user.ID, htmlURL)
	rig.seedNotShippableAutoVerdict(ctx, t, repoFullName, 1206, "headsha1206")

	record, hasVerdict, err := appreviewverdict.GetLatest(ctx, appreviewverdict.Deps{ReviewVerdicts: rig.reviewVerdicts}, repoFullName, 1206)
	if err != nil || !hasVerdict {
		t.Fatalf("GetLatest: hasVerdict=%v err=%v", hasVerdict, err)
	}

	acceptBody, err := json.Marshal(restdtos.AcceptReviewVerdictRequest{
		RepoFullName: repoFullName, PrNumber: 1206, VerdictId: record.ID,
		Justification: "Accepted for the purposes of this test.",
	})
	if err != nil {
		t.Fatalf("marshal accept request: %v", err)
	}
	var accepted restdtos.ReviewVerdictAcceptance
	if status := rig.doJSON(t, http.MethodPost, "/api/decision-inbox/accept-verdict", acceptBody, &accepted, token); status != http.StatusCreated {
		t.Fatalf("accept status = %d, want %d", status, http.StatusCreated)
	}

	var got restdtos.ListDecisionInboxResponse
	status := rig.doJSON(t, http.MethodGet, "/api/decision-inbox", nil, &got, token)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want %d", status, http.StatusOK)
	}

	var pr1206 *restdtos.DecisionInboxItem
	for i := range got.Items {
		if got.Items[i].PrNumber != nil && *got.Items[i].PrNumber == 1206 {
			pr1206 = &got.Items[i]
		}
	}
	if pr1206 == nil {
		t.Fatal("PR #1206 missing from the inbox entirely")
	}
	if pr1206.VerdictId == nil || *pr1206.VerdictId != record.ID {
		t.Errorf("VerdictId = %v, want %q -- a client must be able to name this verdict back on a future accept-verdict call (finding F3)", pr1206.VerdictId, record.ID)
	}
	if pr1206.AcceptanceId == nil || *pr1206.AcceptanceId != accepted.Id {
		t.Errorf("AcceptanceId = %v, want %q -- a client must be able to name this acceptance back on revoke-verdict-acceptance (finding F11)", pr1206.AcceptanceId, accepted.Id)
	}
	if pr1206.AcceptanceJustification == nil || *pr1206.AcceptanceJustification != "Accepted for the purposes of this test." {
		t.Errorf("AcceptanceJustification = %v, want the accepted justification", pr1206.AcceptanceJustification)
	}
	if pr1206.AcceptedAt == nil {
		t.Error("AcceptedAt = nil, want non-nil")
	}
}

// TestMergePullRequest_ShadowSuppressed_RecordedNotMerged pins §30.7's
// mapping for the human path. An operator who clicks Merge on a repository
// whose egress is suppressed must be told what happened -- not shown an
// error, which would say the platform broke, and not shown a success,
// which would say the pull request is merged when it is open.
//
// The review that found this had the endpoint returning HTTP 500
// "internal error", because the sentinel fell through to the generic
// branch. The sentinel existed and no caller handled it.
func TestMergePullRequest_ShadowSuppressed_RecordedNotMerged(t *testing.T) {
	const htmlURL = "https://github.com/acme/widgets/pull/1204"
	fakeSCM := &fakeMergeSourceControl{
		openPRs: []ports.OpenPR{
			{
				Owner: "acme", Repo: "widgets", Number: 1204, Title: "low risk", HTMLURL: htmlURL,
				HeadSHA: "headsha1204", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, Assignees: []ports.PRPerson{{ExternalID: "9001", Login: "octocat"}},
				CIConclusion: ports.CIConclusionSuccess, Labels: []string{"review:low-risk"},
			},
		},
		mergeErr: ports.ErrShadowSuppressed,
	}
	rig := newDecisionInboxTestRig(t, fakeSCM)
	ctx := context.Background()

	user, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleMember)
	rig.linkGitHub(ctx, t, user.ID, "9001")
	rig.markPlatformAuthored(ctx, t, user.ID, htmlURL)
	rig.seedAutoApprovedVerdict(ctx, t, "acme/widgets", 1204, "headsha1204")

	body, err := json.Marshal(restdtos.MergePullRequestRequest{RepoFullName: "acme/widgets", PrNumber: 1204})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}

	var got restdtos.MergePullRequestResponse
	status := rig.doJSON(t, http.MethodPost, "/api/decision-inbox/merge", body, &got, token)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want %d -- a suppressed merge is neither an error nor a failure of the merge", status, http.StatusOK)
	}
	if got.Merged {
		t.Error("response says Merged=true for a suppressed merge; the pull request is still open")
	}
	if got.MergeCommitSha != "" {
		t.Errorf("response carries a merge SHA %q for a merge that never happened", got.MergeCommitSha)
	}

	// And deliberately NO confirmed outcome: feeding a confirmation the
	// world never saw into the contradiction-rate read model would corrupt
	// the instrument whose evidence justifies arming auto-merge for real.
	total, contested, err := narvipg.NewAutoApprovalOutcomeStore(rig.pool).CountInWindow(ctx, "acme/widgets", pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true})
	if err != nil {
		t.Fatalf("count auto-approval outcomes: %v", err)
	}
	if total != 0 || contested != 0 {
		t.Errorf("outcome counts = (total=%d, contested=%d), want (0, 0) -- a suppressed merge must not record a confirmation", total, contested)
	}
}

func TestMergePullRequest_NotAssignedToCaller(t *testing.T) {
	fakeSCM := &fakeMergeSourceControl{} // no open PRs for anyone
	rig := newDecisionInboxTestRig(t, fakeSCM)
	ctx := context.Background()

	user, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleMember)
	rig.linkGitHub(ctx, t, user.ID, "9001")

	body, err := json.Marshal(restdtos.MergePullRequestRequest{RepoFullName: "acme/widgets", PrNumber: 999})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}

	var errBody mergeRefusal
	status := rig.doJSON(t, http.MethodPost, "/api/decision-inbox/merge", body, &errBody, token)
	if status != http.StatusConflict {
		t.Fatalf("status = %d, want %d (body: %+v)", status, http.StatusConflict, errBody)
	}
	if len(fakeSCM.mergeCalls) != 0 {
		t.Errorf("MergePR called %d times, want 0 -- revalidation must reject before ever calling MergePR", len(fakeSCM.mergeCalls))
	}
	// A pull request no longer open or assigned was never assessed: a
	// plain 409, its text alone, no unmetCriteria key.
	if errBody.Error != "this pull request is no longer open, or no longer assigned to you" || errBody.UnmetCriteria != nil {
		t.Errorf("409 body = %q, unmetCriteria %v; want the plain not-open refusal with no list", errBody.Error, errBody.UnmetCriteria)
	}
}

func TestMergePullRequest_NotPlatformAuthored(t *testing.T) {
	const htmlURL = "https://github.com/acme/widgets/pull/1205"
	fakeSCM := &fakeMergeSourceControl{
		openPRs: []ports.OpenPR{
			{
				Owner: "acme", Repo: "widgets", Number: 1205, Title: "human PR", HTMLURL: htmlURL,
				HeadSHA: "headsha1205", Assignees: []ports.PRPerson{{ExternalID: "9001", Login: "octocat"}},
				CIConclusion: ports.CIConclusionSuccess, Labels: []string{"review:low-risk"},
			},
		},
	}
	rig := newDecisionInboxTestRig(t, fakeSCM)
	ctx := context.Background()

	user, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleMember)
	rig.linkGitHub(ctx, t, user.ID, "9001")
	// Deliberately NO markPlatformAuthored call -- this PR was not opened
	// by any Narvi session.

	body, err := json.Marshal(restdtos.MergePullRequestRequest{RepoFullName: "acme/widgets", PrNumber: 1205})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}

	status := rig.doJSON(t, http.MethodPost, "/api/decision-inbox/merge", body, nil, token)
	if status != http.StatusConflict {
		t.Fatalf("status = %d, want %d", status, http.StatusConflict)
	}
	if len(fakeSCM.mergeCalls) != 0 {
		t.Errorf("MergePR called %d times, want 0", len(fakeSCM.mergeCalls))
	}
}

// TestMergePullRequest_RequiredCheckNotReported_409NamesIt drives §21.2's
// "CI green means the required checks" through the Merge endpoint: a pull
// request whose own checks are all green, but whose base branch requires
// a check that has not reported, is refused with a 409 whose message names
// that check, nothing is merged, and the base's requirements are read with
// the clicking person's own token -- the credential the merge is made
// with. Once the check has reported and passed, the same click merges.
func TestMergePullRequest_RequiredCheckNotReported_409NamesIt(t *testing.T) {
	const htmlURL = "https://github.com/acme/widgets/pull/1230"
	pr := ports.OpenPR{
		Owner: "acme", Repo: "widgets", Number: 1230, Title: "green but not done", HTMLURL: htmlURL,
		HeadSHA: "headsha1230", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA,
		Assignees:    []ports.PRPerson{{ExternalID: "9030", Login: "octocat"}},
		CIConclusion: ports.CIConclusionSuccess, Labels: []string{"review:low-risk"},
		HeadChecks: []ports.HeadCheck{{Name: "build", Source: ports.HeadCheckSourceCheckRun, AppID: 1, State: ports.HeadCheckStatePassed}},
	}
	fakeSCM := &fakeMergeSourceControl{
		openPRs:                []ports.OpenPR{pr},
		mergeSHA:               "merged-sha-1230",
		requiredChecksByBranch: map[string][]ports.RequiredCheck{testEligibleBaseRef: {{Name: "ci/slow-external"}}},
	}
	rig := newDecisionInboxTestRig(t, fakeSCM)
	ctx := context.Background()

	user, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleMember)
	rig.linkGitHub(ctx, t, user.ID, "9030")
	rig.markPlatformAuthored(ctx, t, user.ID, htmlURL)
	rig.seedAutoApprovedVerdict(ctx, t, "acme/widgets", 1230, "headsha1230")
	if _, err := narvipg.NewRepoSettingsStore(rig.pool).UpsertLiveEgressEnabled(ctx, "acme/widgets", true); err != nil {
		t.Fatalf("arm live egress: %v", err)
	}

	body, err := json.Marshal(restdtos.MergePullRequestRequest{RepoFullName: "acme/widgets", PrNumber: 1230})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}

	var errBody mergeRefusal
	if status := rig.doJSON(t, http.MethodPost, "/api/decision-inbox/merge", body, &errBody, token); status != http.StatusConflict {
		t.Fatalf("status = %d, want %d (body: %+v)", status, http.StatusConflict, errBody)
	}
	if want := `required check "ci/slow-external" has not reported at the current head`; !strings.Contains(errBody.Error, want) {
		t.Errorf("409 error = %q, want it to name the check: %q", errBody.Error, want)
	}
	if got, want := listedOnTheWire(errBody.UnmetCriteria), []string{"required_check/waiting[ci/slow-external]"}; !slices.Equal(got, want) {
		t.Errorf("409 unmetCriteria = %v, want %v", got, want)
	}
	if len(fakeSCM.mergeCalls) != 0 {
		t.Errorf("MergePR called %d times, want 0", len(fakeSCM.mergeCalls))
	}
	if len(fakeSCM.requiredChecksCalls) == 0 {
		t.Fatal("the base's required checks were never read")
	}
	for _, c := range fakeSCM.requiredChecksCalls {
		if c.Token != "fake-gh-token" {
			t.Errorf("required checks read with token %q, want the clicking person's own (the credential the merge is made with)", c.Token)
		}
	}

	// The check reports and passes: the same click now merges.
	pr.HeadChecks = append(pr.HeadChecks, ports.HeadCheck{Name: "ci/slow-external", Source: ports.HeadCheckSourceStatus, State: ports.HeadCheckStatePassed})
	fakeSCM.openPRs = []ports.OpenPR{pr}
	var got restdtos.MergePullRequestResponse
	if status := rig.doJSON(t, http.MethodPost, "/api/decision-inbox/merge", body, &got, token); status != http.StatusOK {
		t.Fatalf("status once the check passed = %d, want %d", status, http.StatusOK)
	}
	if !got.Merged || len(fakeSCM.mergeCalls) != 1 {
		t.Errorf("response = %+v, MergePR calls = %d, want one merge", got, len(fakeSCM.mergeCalls))
	}
}

// TestMergePullRequest_RefusalNamesEveryCriterion pins §21.2's merge
// refusal: a pull request with changes requested, an open finding and CI
// still running is refused with a 409 that names all three, in the
// list's order, never only the first, and lists them under
// unmetCriteria, each with its kind and reason.
func TestMergePullRequest_RefusalNamesEveryCriterion(t *testing.T) {
	const htmlURL = "https://github.com/acme/widgets/pull/1232"
	fakeSCM := &fakeMergeSourceControl{
		openPRs: []ports.OpenPR{{
			Owner: "acme", Repo: "widgets", Number: 1232, Title: "three things remain", HTMLURL: htmlURL,
			HeadSHA: "headsha1232", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA,
			Assignees:    []ports.PRPerson{{ExternalID: "9032", Login: "octocat"}},
			CIConclusion: ports.CIConclusionPending, HasChangesRequested: true, Labels: []string{"review:low-risk"},
		}},
	}
	rig := newDecisionInboxTestRig(t, fakeSCM)
	ctx := context.Background()

	user, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleMember)
	rig.linkGitHub(ctx, t, user.ID, "9032")
	rig.markPlatformAuthored(ctx, t, user.ID, htmlURL)
	rig.seedAutoApprovedVerdict(ctx, t, "acme/widgets", 1232, "headsha1232")
	if _, err := narvipg.NewReviewFindingStore(rig.pool).Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
		RepoFullName: "acme/widgets", PrNumber: 1232, IdentityHash: "open-1232",
		Severity: "high", FilePath: "internal/foo.go", Description: "an open finding",
	}); err != nil {
		t.Fatalf("seed open finding: %v", err)
	}

	body, err := json.Marshal(restdtos.MergePullRequestRequest{RepoFullName: "acme/widgets", PrNumber: 1232})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	var errBody mergeRefusal
	if status := rig.doJSON(t, http.MethodPost, "/api/decision-inbox/merge", body, &errBody, token); status != http.StatusConflict {
		t.Fatalf("status = %d, want %d (body: %+v)", status, http.StatusConflict, errBody)
	}
	want := "this pull request does not meet the merge criteria: " + strings.Join([]string{
		string(autoapproval.ReasonChangesRequested), string(autoapproval.ReasonOpenFinding), string(autoapproval.ReasonCIPending),
	}, "; ")
	if errBody.Error != want {
		t.Errorf("409 error = %q, want %q", errBody.Error, want)
	}
	if got, want := listedOnTheWire(errBody.UnmetCriteria), []string{"changes_requested/needs_person", "open_findings/review", "ci/waiting"}; !slices.Equal(got, want) {
		t.Errorf("409 unmetCriteria = %v, want %v", got, want)
	}
	if errBody.UnmetCriteria != nil {
		for i, wantReason := range []autoapproval.Reason{autoapproval.ReasonChangesRequested, autoapproval.ReasonOpenFinding, autoapproval.ReasonCIPending} {
			if i < len(*errBody.UnmetCriteria) && (*errBody.UnmetCriteria)[i].Reason != string(wantReason) {
				t.Errorf("409 unmetCriteria[%d].reason = %q, want %q", i, (*errBody.UnmetCriteria)[i].Reason, wantReason)
			}
		}
	}
	if len(fakeSCM.mergeCalls) != 0 {
		t.Errorf("MergePR called %d times, want 0", len(fakeSCM.mergeCalls))
	}
}

// TestMergePullRequest_ExclusionRefusalListsItAlone pins the 409's other
// assessed path: a pull request an exclusion holds for (here a handoff)
// is refused naming that one criterion, listed alone under
// unmetCriteria, even beside CI that failed.
func TestMergePullRequest_ExclusionRefusalListsItAlone(t *testing.T) {
	const htmlURL = "https://github.com/acme/widgets/pull/1233"
	fakeSCM := &fakeMergeSourceControl{
		openPRs: []ports.OpenPR{{
			Owner: "acme", Repo: "widgets", Number: 1233, Title: "a handoff", HTMLURL: htmlURL,
			HeadSHA: "headsha1233", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA,
			Assignees:    []ports.PRPerson{{ExternalID: "9033", Login: "octocat"}},
			CIConclusion: ports.CIConclusionFailure, Labels: []string{"review:low-risk", "handoff"},
		}},
	}
	rig := newDecisionInboxTestRig(t, fakeSCM)
	ctx := context.Background()

	user, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleMember)
	rig.linkGitHub(ctx, t, user.ID, "9033")
	rig.markPlatformAuthored(ctx, t, user.ID, htmlURL)
	rig.seedAutoApprovedVerdict(ctx, t, "acme/widgets", 1233, "headsha1233")

	body, err := json.Marshal(restdtos.MergePullRequestRequest{RepoFullName: "acme/widgets", PrNumber: 1233})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	var errBody mergeRefusal
	if status := rig.doJSON(t, http.MethodPost, "/api/decision-inbox/merge", body, &errBody, token); status != http.StatusConflict {
		t.Fatalf("status = %d, want %d (body: %+v)", status, http.StatusConflict, errBody)
	}
	if want := "this pull request does not meet the merge criteria: " + string(autoapproval.ReasonHandoff); errBody.Error != want {
		t.Errorf("409 error = %q, want %q", errBody.Error, want)
	}
	if got, want := listedOnTheWire(errBody.UnmetCriteria), []string{"handoff/needs_person"}; !slices.Equal(got, want) {
		t.Errorf("409 unmetCriteria = %v, want %v", got, want)
	}
	if len(fakeSCM.mergeCalls) != 0 {
		t.Errorf("MergePR called %d times, want 0", len(fakeSCM.mergeCalls))
	}
}

// TestDecisionInbox_UnmetCriteriaOnTheWire pins DecisionInboxItem.
// unmetCriteria on GET /api/decision-inbox: a row with CI still running
// and an open finding lists both, the finding from the review and CI as
// waiting; an eligible row carries [], never an absent key; a plan row
// carries no key at all.
func TestDecisionInbox_UnmetCriteriaOnTheWire(t *testing.T) {
	const (
		waitingURL  = "https://github.com/acme/widgets/pull/1234"
		eligibleURL = "https://github.com/acme/widgets/pull/1235"
	)
	fakeSCM := &fakeMergeSourceControl{
		openPRs: []ports.OpenPR{
			{
				Owner: "acme", Repo: "widgets", Number: 1234, Title: "CI still running", HTMLURL: waitingURL,
				HeadSHA: "headsha1234", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA,
				Assignees:    []ports.PRPerson{{ExternalID: "9034", Login: "octocat"}},
				CIConclusion: ports.CIConclusionPending, Labels: []string{"review:low-risk"},
			},
			{
				Owner: "acme", Repo: "widgets", Number: 1235, Title: "eligible", HTMLURL: eligibleURL,
				HeadSHA: "headsha1235", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA,
				Assignees:    []ports.PRPerson{{ExternalID: "9034", Login: "octocat"}},
				CIConclusion: ports.CIConclusionSuccess, Labels: []string{"review:low-risk"},
			},
		},
	}
	rig := newDecisionInboxTestRig(t, fakeSCM)
	ctx := context.Background()

	user, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleMember)
	rig.linkGitHub(ctx, t, user.ID, "9034")
	for _, pr := range []struct {
		url    string
		number int32
		head   string
	}{{waitingURL, 1234, "headsha1234"}, {eligibleURL, 1235, "headsha1235"}} {
		rig.markPlatformAuthored(ctx, t, user.ID, pr.url)
		rig.seedAutoApprovedVerdict(ctx, t, "acme/widgets", pr.number, pr.head)
	}
	if _, err := narvipg.NewReviewFindingStore(rig.pool).Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
		RepoFullName: "acme/widgets", PrNumber: 1234, IdentityHash: "open-1234",
		Severity: "high", FilePath: "internal/foo.go", Description: "an open finding",
	}); err != nil {
		t.Fatalf("seed open finding: %v", err)
	}
	// A plan awaiting the user's approval: a row that is not a pull
	// request.
	session, err := rig.sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb, CreatedBy: user.ID})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	turn, err := narvipg.NewTurnStore(rig.pool).Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusCompleted, PlanMode: true})
	if err != nil {
		t.Fatalf("create turn: %v", err)
	}
	if _, err := narvipg.NewPlanStore(rig.pool).Create(ctx, sqlcgen.CreatePlanParams{SessionID: session.ID, TurnID: turn.ID, Version: 1, Status: sqlcgen.PlanStatusAwaitingApproval}); err != nil {
		t.Fatalf("create plan: %v", err)
	}

	var got restdtos.ListDecisionInboxResponse
	if status := rig.doJSON(t, http.MethodGet, "/api/decision-inbox", nil, &got, token); status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	var waiting, eligible, plan *restdtos.DecisionInboxItem
	for i := range got.Items {
		item := &got.Items[i]
		switch {
		case item.PrNumber != nil && *item.PrNumber == 1234:
			waiting = item
		case item.PrNumber != nil && *item.PrNumber == 1235:
			eligible = item
		case item.PlanId != nil:
			plan = item
		}
	}
	if waiting == nil || eligible == nil || plan == nil {
		t.Fatalf("rows missing: waiting %v, eligible %v, plan %v (items: %+v)", waiting != nil, eligible != nil, plan != nil, got.Items)
	}
	if waiting.Kind != restdtos.DecisionInboxItemKindNeedsReview {
		t.Errorf("PR #1234 kind = %q, want needs_review", waiting.Kind)
	}
	var waitingList *[]restdtos.MergeCriterion
	if waiting.UnmetCriteria != nil {
		list := []restdtos.MergeCriterion(*waiting.UnmetCriteria)
		waitingList = &list
	}
	if got, want := listedOnTheWire(waitingList), []string{"open_findings/review", "ci/waiting"}; !slices.Equal(got, want) {
		t.Errorf("PR #1234 unmetCriteria = %v, want %v", got, want)
	}
	if eligible.Kind != restdtos.DecisionInboxItemKindReadyToMerge || eligible.UnmetCriteria == nil || len(*eligible.UnmetCriteria) != 0 {
		t.Errorf("PR #1235 kind = %q, unmetCriteria = %v; want ready_to_merge and an empty list", eligible.Kind, eligible.UnmetCriteria)
	}
	if plan.UnmetCriteria != nil {
		t.Errorf("plan row unmetCriteria = %v, want none", *plan.UnmetCriteria)
	}

	// On the wire itself: [] on the eligible row, the key absent on the
	// plan row, never null.
	var raw struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if status := rig.doJSON(t, http.MethodGet, "/api/decision-inbox", nil, &raw, token); status != http.StatusOK {
		t.Fatalf("raw read: status = %d, want 200", status)
	}
	for _, item := range raw.Items {
		list, present := item["unmetCriteria"]
		switch {
		case string(item["prNumber"]) == "1235":
			if string(list) != "[]" {
				t.Errorf("PR #1235 unmetCriteria on the wire = %q, want []", list)
			}
		case string(item["planId"]) != "" && string(item["planId"]) != "null":
			if present {
				t.Errorf("plan row carries unmetCriteria %s, want the key absent", list)
			}
		}
	}
}

// TestDecisionInbox_GitHubOutboundOff_StableStateAndMergeStillWorks pins
// §21.2 with GitHub outbound off (a deployment declaring
// NARVI_OUTBOUND_ENABLED empty). The inbox reads no base branch's required
// checks without the bot: it says so (requiredChecksNotRead), is not
// degraded (scmFetchFailed stays false, load after load), and shows the
// otherwise eligible row as needs_review, not ready_to_merge. The Merge
// click is not affected: it reads the requirements with the person's own
// token, the one it merges with, and merges.
func TestDecisionInbox_GitHubOutboundOff_StableStateAndMergeStillWorks(t *testing.T) {
	const htmlURL = "https://github.com/acme/widgets/pull/1231"
	fakeSCM := &fakeMergeSourceControl{
		openPRs: []ports.OpenPR{{
			Owner: "acme", Repo: "widgets", Number: 1231, Title: "eligible", HTMLURL: htmlURL,
			HeadSHA: "headsha1231", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA,
			Assignees:    []ports.PRPerson{{ExternalID: "9031", Login: "octocat"}},
			CIConclusion: ports.CIConclusionSuccess, Labels: []string{"review:low-risk"},
			HeadChecks: []ports.HeadCheck{{Name: "ci/build", Source: ports.HeadCheckSourceCheckRun, AppID: 1, Poster: ports.HeadCheckPosterApp, State: ports.HeadCheckStatePassed}},
		}},
		mergeSHA:               "merged-sha-1231",
		requiredChecksByBranch: map[string][]ports.RequiredCheck{testEligibleBaseRef: {{Name: "ci/build"}}},
	}
	rig := newDecisionInboxTestRigWithOutbound(t, fakeSCM, nil)
	ctx := context.Background()

	user, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleMember)
	rig.linkGitHub(ctx, t, user.ID, "9031")
	rig.markPlatformAuthored(ctx, t, user.ID, htmlURL)
	rig.seedAutoApprovedVerdict(ctx, t, "acme/widgets", 1231, "headsha1231")
	if _, err := narvipg.NewRepoSettingsStore(rig.pool).UpsertLiveEgressEnabled(ctx, "acme/widgets", true); err != nil {
		t.Fatalf("arm live egress: %v", err)
	}

	for load := 0; load < 2; load++ {
		var got restdtos.ListDecisionInboxResponse
		if status := rig.doJSON(t, http.MethodGet, "/api/decision-inbox", nil, &got, token); status != http.StatusOK {
			t.Fatalf("load %d: status = %d, want 200", load, status)
		}
		if !got.RequiredChecksNotRead || got.ScmFetchFailed {
			t.Errorf("load %d: requiredChecksNotRead=%v scmFetchFailed=%v, want true and false -- a configuration, not a failure", load, got.RequiredChecksNotRead, got.ScmFetchFailed)
		}
		found := false
		for _, it := range got.Items {
			if it.PrNumber == nil || *it.PrNumber != 1231 {
				continue
			}
			found = true
			if it.Kind == restdtos.DecisionInboxItemKindReadyToMerge {
				t.Errorf("load %d: the row is ready_to_merge, want needs_review while its base's requirements are not read", load)
			}
			// The row meets everything else, so the inbox still offers
			// Merge: the click reads the requirements itself.
			if it.MergeableIfRequiredChecksPass == nil || !*it.MergeableIfRequiredChecksPass {
				t.Errorf("load %d: mergeableIfRequiredChecksPass = %v, want true", load, it.MergeableIfRequiredChecksPass)
			}
		}
		if !found {
			t.Errorf("load %d: PR #1231 missing from the inbox", load)
		}
	}
	if len(fakeSCM.requiredChecksCalls) != 0 {
		t.Errorf("the inbox read the requirements %d times with outbound off, want 0", len(fakeSCM.requiredChecksCalls))
	}

	body, err := json.Marshal(restdtos.MergePullRequestRequest{RepoFullName: "acme/widgets", PrNumber: 1231})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	var merged restdtos.MergePullRequestResponse
	if status := rig.doJSON(t, http.MethodPost, "/api/decision-inbox/merge", body, &merged, token); status != http.StatusOK {
		t.Fatalf("merge status = %d, want 200: the Merge click does not depend on GitHub outbound", status)
	}
	if !merged.Merged || len(fakeSCM.mergeCalls) != 1 {
		t.Errorf("response = %+v, MergePR calls = %d, want one merge", merged, len(fakeSCM.mergeCalls))
	}
	if len(fakeSCM.requiredChecksCalls) != 1 || fakeSCM.requiredChecksCalls[0].Token != "fake-gh-token" {
		t.Errorf("required-checks reads on the Merge click = %+v, want one, with the person's own token", fakeSCM.requiredChecksCalls)
	}
}

// TestMergePullRequest_Viewer_Returns403 proves authz.Authorize
// (ActionMergePR) actually gates this endpoint end to end -- every OTHER merge test in this file
// authenticates as Member, so a deleted/bypassed RBAC gate would pass the
// whole suite; §16.2's own "Viewer role sees the queue read-only" would
// have no executable guard at all. Mirrors this repo's own established
// TestApprovePlan_Viewer_NotOwnerOrParticipant_Returns403 convention
// (planapprove_integration_test.go), which the merge endpoint uniquely
// lacked.
//
// Also proves the same regression guard in the same request applies here:
// a viewer must be rejected by the cheap, role-only authz
// pre-check BEFORE the expensive live SCM re-validation ever runs --
// ListOpenPRsForUser must never be called at all for a role
// unconditionally denied ActionMergePR.
func TestMergePullRequest_Viewer_Returns403(t *testing.T) {
	const htmlURL = "https://github.com/acme/widgets/pull/1206"
	fakeSCM := &fakeMergeSourceControl{
		openPRs: []ports.OpenPR{
			{
				Owner: "acme", Repo: "widgets", Number: 1206, Title: "viewer attempt", HTMLURL: htmlURL,
				HeadSHA: "headsha1206", Assignees: []ports.PRPerson{{ExternalID: "9003", Login: "octocat"}},
				CIConclusion: ports.CIConclusionSuccess, Labels: []string{"review:low-risk"},
			},
		},
	}
	rig := newDecisionInboxTestRig(t, fakeSCM)
	ctx := context.Background()

	viewer, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleViewer)
	rig.linkGitHub(ctx, t, viewer.ID, "9003")
	rig.markPlatformAuthored(ctx, t, viewer.ID, htmlURL)

	body, err := json.Marshal(restdtos.MergePullRequestRequest{RepoFullName: "acme/widgets", PrNumber: 1206})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}

	status := rig.doJSON(t, http.MethodPost, "/api/decision-inbox/merge", body, nil, token)
	if status != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", status, http.StatusForbidden)
	}
	if len(fakeSCM.mergeCalls) != 0 {
		t.Errorf("MergePR called %d times, want 0 -- a viewer must never reach the actual merge call", len(fakeSCM.mergeCalls))
	}
	if fakeSCM.listOpenPRsCalls != 0 {
		t.Errorf("ListOpenPRsForUser called %d times, want 0 (a viewer must be rejected by the cheap role-only pre-check BEFORE the expensive live SCM re-validation ever runs)", fakeSCM.listOpenPRsCalls)
	}
}

// TestMergePullRequest_MergePRErrorStatusMapping covers the merge
// handler's own ports.MergePRError status mapping end to end: 405 (not currently mergeable) and 409 (the PR changed
// since it was last checked -- GitHub's own optimistic-concurrency
// signal, exactly the HeadSHA-moved race this endpoint's own re-
// validation exists to catch) both map to 409; any OTHER GitHub status
// maps to 502. fakeMergeSourceControl.mergeErr was declared and read by
// production code but set by NO test before this one -- this whole
// switch was unexercised. Also asserts NO audit_log row is ever written
// on a failed merge (auditlog.Record is only ever reached after a
// SUCCESSFUL SourceControl.MergePR call in the handler's own sequence),
// especially for the 409 case, where a naive implementation might be
// tempted to log "attempted" regardless.
func TestMergePullRequest_MergePRErrorStatusMapping(t *testing.T) {
	const htmlURL = "https://github.com/acme/widgets/pull/5001"
	const repoFullName = "acme/widgets"
	const prNumber = 5001
	fakeSCM := &fakeMergeSourceControl{
		openPRs: []ports.OpenPR{
			{
				Owner: "acme", Repo: "widgets", Number: prNumber, Title: "status mapping", HTMLURL: htmlURL,
				HeadSHA: "headsha5001", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, Assignees: []ports.PRPerson{{ExternalID: "9004", Login: "octocat"}},
				CIConclusion: ports.CIConclusionSuccess, Labels: []string{"review:low-risk"},
			},
		},
	}
	rig := newDecisionInboxTestRig(t, fakeSCM)
	ctx := context.Background()

	user, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleMember)
	rig.linkGitHub(ctx, t, user.ID, "9004")
	rig.markPlatformAuthored(ctx, t, user.ID, htmlURL)
	rig.seedAutoApprovedVerdict(ctx, t, repoFullName, prNumber, "headsha5001")

	body, err := json.Marshal(restdtos.MergePullRequestRequest{RepoFullName: repoFullName, PrNumber: prNumber})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}

	tests := []struct {
		name       string
		mergeErr   error
		wantStatus int
	}{
		{"NotMergeable405MapsTo409", &ports.MergePRError{Status: http.StatusMethodNotAllowed, Message: "not mergeable"}, http.StatusConflict},
		{"HeadSHAMoved409MapsTo409", &ports.MergePRError{Status: http.StatusConflict, Message: "sha mismatch"}, http.StatusConflict},
		{"OtherGitHubStatusMapsTo502", &ports.MergePRError{Status: http.StatusInternalServerError, Message: "github had a bad day"}, http.StatusBadGateway},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fakeSCM.mergeErr = tc.mergeErr
			fakeSCM.mergeCalls = nil

			status := rig.doJSON(t, http.MethodPost, "/api/decision-inbox/merge", body, nil, token)
			if status != tc.wantStatus {
				t.Fatalf("status = %d, want %d", status, tc.wantStatus)
			}
			if len(fakeSCM.mergeCalls) != 1 {
				t.Fatalf("MergePR called %d times, want 1", len(fakeSCM.mergeCalls))
			}

			entries, err := rig.auditLog.List(ctx, 100, 0)
			if err != nil {
				t.Fatalf("list audit log: %v", err)
			}
			wantResourceID := fmt.Sprintf("%s#%d", repoFullName, prNumber)
			for _, e := range entries {
				if e.ResourceID == wantResourceID {
					t.Errorf("audit log row written for a FAILED merge (%+v), want none", e)
				}
			}
		})
	}
}

// TestListDecisionInbox_HandoffPR_FieldsPopulated is the DTO-mapping half
// of the handoff-PR-fields invariant (the domain-Item half is covered
// separately in aggregate_integration_test.go's
// TestBuild_PRLabelVariations): a
// handoff-labeled PR's ciGreen/findings/isHandoff/hasApprovingReview/
// hasChangesRequested must all render non-null over the wire even though
// it rides kind=awaiting_approval instead of an ordinary ready_to_merge/
// needs_review kind -- decisionInboxItemToDTO's own gate used to be keyed
// on Kind, which nulled exactly these fields for exactly this row.
//
// HasApprovingReview/HasChangesRequested are deliberately set to TRUE in
// the fixture below ("HasApprovingReview is
// asserted non-nil only, never for its value" -- a fixture that leaves
// both at their bool zero-value cannot tell "populated with the real
// value" apart from "always renders false regardless of input"). Both
// fields are independent GitHub review facts and can legitimately be
// true at once (different reviewers).
func TestListDecisionInbox_HandoffPR_FieldsPopulated(t *testing.T) {
	const htmlURL = "https://github.com/acme/widgets/pull/1300"
	fakeSCM := &fakeMergeSourceControl{
		openPRs: []ports.OpenPR{
			{
				Owner: "acme", Repo: "widgets", Number: 1300, Title: "prototype: handoff", HTMLURL: htmlURL,
				HeadSHA: "headsha1300", Assignees: []ports.PRPerson{{ExternalID: "9005", Login: "octocat"}},
				CIConclusion: ports.CIConclusionSuccess, Labels: []string{"review:low-risk", "handoff"},
				HasApprovingReview: true, HasChangesRequested: true,
			},
		},
	}
	rig := newDecisionInboxTestRig(t, fakeSCM)
	ctx := context.Background()

	user, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleMember)
	rig.linkGitHub(ctx, t, user.ID, "9005")

	var got restdtos.ListDecisionInboxResponse
	status := rig.doJSON(t, http.MethodGet, "/api/decision-inbox", nil, &got, token)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want %d", status, http.StatusOK)
	}

	var row *restdtos.DecisionInboxItem
	for i := range got.Items {
		if got.Items[i].PrNumber != nil && *got.Items[i].PrNumber == 1300 {
			row = &got.Items[i]
		}
	}
	if row == nil {
		t.Fatalf("PR #1300 missing from the response entirely: %+v", got.Items)
	}
	if row.Kind != restdtos.DecisionInboxItemKindAwaitingApproval {
		t.Errorf("Kind = %q, want awaiting_approval", row.Kind)
	}
	if row.IsHandoff == nil || !*row.IsHandoff {
		t.Errorf("IsHandoff = %v, want a non-nil pointer to true", row.IsHandoff)
	}
	if row.CiGreen == nil || !*row.CiGreen {
		t.Errorf("CiGreen = %v, want a non-nil pointer to true", row.CiGreen)
	}
	if row.Findings == nil {
		t.Error("Findings = nil, want a non-nil pointer (even if the count is 0)")
	}
	if row.HasApprovingReview == nil || !*row.HasApprovingReview {
		t.Errorf("HasApprovingReview = %v, want a non-nil pointer to TRUE (fixture sets HasApprovingReview: true -- previously this was asserted non-nil only, never for its real value)", row.HasApprovingReview)
	}
	if row.HasChangesRequested == nil || !*row.HasChangesRequested {
		t.Errorf("HasChangesRequested = %v, want a non-nil pointer to TRUE (this DTO field previously did not exist on the wire at all)", row.HasChangesRequested)
	}
}

// claimReviewSession mirrors coalesce.go's own atomic
// EnsureRow+LockForUpdate+SetSessionID claim sequence -- the one
// legitimate way a github_pr_sessions row is ever produced, reused here
// so this file's fixtures stay faithful to the real write path rather
// than a raw INSERT.
func (rig *decisionInboxTestRig) claimReviewSession(ctx context.Context, t *testing.T, repoFullName string, prNumber int32) pgtype.UUID {
	t.Helper()
	tx, err := rig.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin claim tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	txStore := rig.githubPRSessions.WithTx(tx)
	if err := txStore.EnsureRow(ctx, repoFullName, prNumber); err != nil {
		t.Fatalf("EnsureRow: %v", err)
	}
	if _, err := txStore.LockForUpdate(ctx, repoFullName, prNumber); err != nil {
		t.Fatalf("LockForUpdate: %v", err)
	}
	created, err := rig.sessions.WithTx(tx).Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub})
	if err != nil {
		t.Fatalf("create review session: %v", err)
	}
	if err := txStore.SetSessionID(ctx, repoFullName, prNumber, created.ID); err != nil {
		t.Fatalf("SetSessionID: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit claim tx: %v", err)
	}
	return created.ID
}

// TestListDecisionInbox_SessionIdAndReleaseCut_FieldsPopulated is the
// wire-level proof for the two gaps closed on top of
// TestListDecisionInbox_HandoffPR_FieldsPopulated's own baseline: a PR
// Narvi has actually reviewed carries its own real sessionId on the wire
// (never a stale/absent one), a PR Narvi has never been mentioned on
// renders sessionId null, and a release cut renders isRelease/
// manifestFindingsCount/aggregateReviewTriggered -- all three null for an
// ordinary PR row, never a fabricated zero/false standing in for "not a
// release cut at all".
//
// Coverage fix: PR #1402/#1403 now ALSO assert compositionReviewed/
// compositionDecision -- before this fix, this test file (and every
// other test in this codebase, unit or integration) never once asserted
// on those two fields at all. A verifier confirmed the gap three
// independent ways: hardwiring decisioninbox/aggregate.go's own
// resolveReleaseCut to always return compositionReviewed=false,
// compositionDecision="" (reverting the exact server-side fix this
// field pair exists for); severing Item's own CompositionReviewed/
// CompositionDecision wiring in buildPROpenItem; and skipping the
// decisioninbox.go DTO-mapping `if it.CompositionReviewed {
// dto.CompositionDecision = ... }` block entirely -- ALL THREE left
// this package's unit, integration, and this file's own httpapi suites
// green. PR #1402 (triggered but never actually composition-reviewed)
// and the NEW PR #1403 (composition-reviewed AND decided) together pin
// every state resolveReleaseCut's own two new return values can be in.
func TestListDecisionInbox_SessionIdAndReleaseCut_FieldsPopulated(t *testing.T) {
	const repo = "acme/rockets"
	fakeSCM := &fakeMergeSourceControl{
		openPRs: []ports.OpenPR{
			{Owner: "acme", Repo: "rockets", Number: 1400, Title: "mentioned PR", HTMLURL: "https://github.com/acme/rockets/pull/1400",
				HeadSHA: "sha1400", Assignees: []ports.PRPerson{{ExternalID: "9100", Login: "octocat"}}, CIConclusion: ports.CIConclusionSuccess},
			{Owner: "acme", Repo: "rockets", Number: 1401, Title: "never mentioned PR", HTMLURL: "https://github.com/acme/rockets/pull/1401",
				HeadSHA: "sha1401", Assignees: []ports.PRPerson{{ExternalID: "9100", Login: "octocat"}}, CIConclusion: ports.CIConclusionSuccess},
			{Owner: "acme", Repo: "rockets", Number: 1402, Title: "release/2026.09.01 -- 1 PR", HTMLURL: "https://github.com/acme/rockets/pull/1402",
				HeadSHA: "sha1402", Assignees: []ports.PRPerson{{ExternalID: "9100", Login: "octocat"}}, CIConclusion: ports.CIConclusionSuccess},
			{Owner: "acme", Repo: "rockets", Number: 1403, Title: "release/2026.09.02 -- composition reviewed and blocked", HTMLURL: "https://github.com/acme/rockets/pull/1403",
				HeadSHA: "sha1403", Assignees: []ports.PRPerson{{ExternalID: "9100", Login: "octocat"}}, CIConclusion: ports.CIConclusionSuccess},
		},
	}
	rig := newDecisionInboxTestRig(t, fakeSCM)
	ctx := context.Background()

	user, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleMember)
	rig.linkGitHub(ctx, t, user.ID, "9100")

	session1400 := rig.claimReviewSession(ctx, t, repo, 1400)
	// PR #1401 is deliberately left unclaimed.
	session1402 := rig.claimReviewSession(ctx, t, repo, 1402)
	if _, err := rig.releaseManifestChecks.Insert(ctx, sqlcgen.InsertReleaseManifestCheckParams{
		SessionID: session1402, RepoFullName: repo, PrNumber: 1402, BaseRef: "main", HeadRef: "release/2026.09.01",
		ConstituentPrCount: 1, CoveragePartial: false, AggregateReviewTriggered: false,
		AggregateReviewTriggerReasons: []byte(`[]`),
		Findings:                      []byte(`[{"kind":"admin_override","prNumber":50,"prTitle":"hotfix","detail":"merged via admin override"}]`),
		MergedPrs:                     []byte(`[]`),
	}); err != nil {
		t.Fatalf("insert release manifest check: %v", err)
	}

	session1403 := rig.claimReviewSession(ctx, t, repo, 1403)
	check1403, err := rig.releaseManifestChecks.Insert(ctx, sqlcgen.InsertReleaseManifestCheckParams{
		SessionID: session1403, RepoFullName: repo, PrNumber: 1403, BaseRef: "main", HeadRef: "release/2026.09.02",
		ConstituentPrCount: 2, CoveragePartial: false, AggregateReviewTriggered: true,
		AggregateReviewTriggerReasons: []byte(`["a high-risk pull request is included in this release"]`),
		Findings:                      []byte(`[]`),
		MergedPrs:                     []byte(`[]`),
	})
	if err != nil {
		t.Fatalf("insert release manifest check (1403): %v", err)
	}
	if _, err := rig.releaseManifestChecks.UpdateCompositionFindings(ctx, check1403.ID,
		[]byte(`[{"kind":"conflict","detail":"PR #1 and #2 both add migration 42"}]`)); err != nil {
		t.Fatalf("UpdateCompositionFindings (1403): %v", err)
	}
	if _, err := rig.releaseManifestChecks.UpdateCompositionDecision(ctx, check1403.ID, "pending", "blocked", user.ID); err != nil {
		t.Fatalf("UpdateCompositionDecision (1403): %v", err)
	}

	var got restdtos.ListDecisionInboxResponse
	status := rig.doJSON(t, http.MethodGet, "/api/decision-inbox", nil, &got, token)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want %d", status, http.StatusOK)
	}

	byPR := map[int]*restdtos.DecisionInboxItem{}
	for i := range got.Items {
		if got.Items[i].PrNumber != nil {
			byPR[*got.Items[i].PrNumber] = &got.Items[i]
		}
	}

	pr1400 := byPR[1400]
	if pr1400 == nil {
		t.Fatalf("PR #1400 missing from the response entirely: %+v", got.Items)
	}
	if pr1400.SessionId == nil || *pr1400.SessionId != session1400.String() {
		t.Errorf("PR #1400 SessionId = %v, want a non-nil pointer to %q (its own claimed review session)", pr1400.SessionId, session1400.String())
	}
	if pr1400.IsRelease == nil || *pr1400.IsRelease {
		t.Errorf("PR #1400 IsRelease = %v, want a non-nil pointer to false", pr1400.IsRelease)
	}
	if pr1400.ManifestFindingsCount != nil {
		t.Errorf("PR #1400 ManifestFindingsCount = %v, want nil (not a release cut)", pr1400.ManifestFindingsCount)
	}
	if pr1400.AggregateReviewTriggered != nil {
		t.Errorf("PR #1400 AggregateReviewTriggered = %v, want nil (not a release cut)", pr1400.AggregateReviewTriggered)
	}
	if pr1400.ManifestCoveragePartial != nil {
		t.Errorf("PR #1400 ManifestCoveragePartial = %v, want nil (not a release cut -- the flag qualifies a count that is itself absent)", pr1400.ManifestCoveragePartial)
	}

	pr1401 := byPR[1401]
	if pr1401 == nil {
		t.Fatalf("PR #1401 missing from the response entirely: %+v", got.Items)
	}
	if pr1401.SessionId != nil {
		t.Errorf("PR #1401 (never mentioned) SessionId = %v, want nil -- never presenting an 'Open review' action this backend cannot serve", *pr1401.SessionId)
	}

	pr1402 := byPR[1402]
	if pr1402 == nil {
		t.Fatalf("PR #1402 missing from the response entirely: %+v", got.Items)
	}
	if pr1402.Kind != restdtos.DecisionInboxItemKindNeedsReview {
		t.Errorf("PR #1402 Kind = %q, want needs_review", pr1402.Kind)
	}
	if pr1402.IsRelease == nil || !*pr1402.IsRelease {
		t.Errorf("PR #1402 IsRelease = %v, want a non-nil pointer to true", pr1402.IsRelease)
	}
	if pr1402.ManifestFindingsCount == nil || *pr1402.ManifestFindingsCount != 1 {
		t.Errorf("PR #1402 ManifestFindingsCount = %v, want a non-nil pointer to 1", pr1402.ManifestFindingsCount)
	}
	if pr1402.AggregateReviewTriggered == nil || *pr1402.AggregateReviewTriggered {
		t.Errorf("PR #1402 AggregateReviewTriggered = %v, want a non-nil pointer to false", pr1402.AggregateReviewTriggered)
	}
	if pr1402.SessionId == nil || *pr1402.SessionId != session1402.String() {
		t.Errorf("PR #1402 SessionId = %v, want a non-nil pointer to %q (the review session that produced its own manifest check)", pr1402.SessionId, session1402.String())
	}
	// Its persisted check recorded coverage_partial=false, so the wire
	// must say false -- present and false, never absent. A client cannot
	// tell "complete scan" from "this server does not report coverage" if
	// the field is simply missing, which is the whole reason it rides
	// isRelease's own gate rather than being omitted when convenient.
	if pr1402.ManifestCoveragePartial == nil || *pr1402.ManifestCoveragePartial {
		t.Errorf("PR #1402 ManifestCoveragePartial = %v, want a non-nil pointer to false", pr1402.ManifestCoveragePartial)
	}
	// PR #1402's own composition pass was never actually reviewed (its
	// check row was inserted with AggregateReviewTriggered=false and no
	// UpdateCompositionFindings call) -- compositionReviewed must be a
	// non-nil pointer to FALSE (present and false, mirroring
	// ManifestCoveragePartial's own "present, never omitted" discipline
	// immediately above), and compositionDecision must be entirely absent
	// (nil), never a fabricated "pending".
	if pr1402.CompositionReviewed == nil || *pr1402.CompositionReviewed {
		t.Errorf("PR #1402 CompositionReviewed = %v, want a non-nil pointer to false", pr1402.CompositionReviewed)
	}
	if pr1402.CompositionDecision != nil {
		t.Errorf("PR #1402 CompositionDecision = %v, want nil (composition pass never reviewed)", pr1402.CompositionDecision)
	}

	pr1403 := byPR[1403]
	if pr1403 == nil {
		t.Fatalf("PR #1403 missing from the response entirely: %+v", got.Items)
	}
	if pr1403.IsRelease == nil || !*pr1403.IsRelease {
		t.Errorf("PR #1403 IsRelease = %v, want a non-nil pointer to true", pr1403.IsRelease)
	}
	if pr1403.AggregateReviewTriggered == nil || !*pr1403.AggregateReviewTriggered {
		t.Errorf("PR #1403 AggregateReviewTriggered = %v, want a non-nil pointer to true", pr1403.AggregateReviewTriggered)
	}
	// The whole point of this row: composition_reviewed_at IS set (a real
	// finding was posted) AND a human decision (Block) has been rendered
	// -- both must actually reach the wire.
	if pr1403.CompositionReviewed == nil || !*pr1403.CompositionReviewed {
		t.Errorf("PR #1403 CompositionReviewed = %v, want a non-nil pointer to true", pr1403.CompositionReviewed)
	}
	if pr1403.CompositionDecision == nil {
		t.Fatalf("PR #1403 CompositionDecision is nil, want %q", "blocked")
	}
	if pr1403.CompositionDecision.Value != "blocked" {
		t.Errorf("PR #1403 CompositionDecision = %v, want %q", pr1403.CompositionDecision.Value, "blocked")
	}
}

// TestListDecisionInbox_FindingsUnknownRendersNullNotTheFailClosedSentinel
// is the wire-level regression test proving that the fail-closed sentinel
// (openFindingsUnknownFailClosed, the
// synthetic value 1) exists ONLY to fail buildPROpenItem's own eligibility
// computation closed on a genuine ReviewFindings store error -- it must
// never be presented on the wire as an honest, real findings count. This
// deliberately builds its OWN router (rather than reusing
// newDecisionInboxTestRig) so ReviewFindings alone can be wired to a
// store backed by an ALREADY-ROLLED-BACK transaction (every query through
// it fails immediately with a real Postgres/pgx error, mirroring this
// package's own aggregate_integration_test.go precedent in the
// decisioninbox app package) while every other dependency stays healthy.
func TestListDecisionInbox_FindingsUnknownRendersNullNotTheFailClosedSentinel(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()

	users := narvipg.NewUserStore(pool)
	userSessions := narvipg.NewUserSessionStore(pool)
	identities := narvipg.NewIdentityStore(pool)
	sessions := narvipg.NewSessionStore(pool)
	artifacts := narvipg.NewArtifactStore(pool)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback tx: %v", err)
	}
	brokenReviewFindings := narvipg.NewReviewFindingStore(pool).WithTx(tx)

	const htmlURL = "https://github.com/acme/widgets/pull/1400"
	fakeSCM := &fakeMergeSourceControl{
		openPRs: []ports.OpenPR{
			{
				Owner: "acme", Repo: "widgets", Number: 1400, Title: "findings count unknown", HTMLURL: htmlURL,
				HeadSHA: "headsha1400", Assignees: []ports.PRPerson{{ExternalID: "9006", Login: "octocat"}},
				CIConclusion: ports.CIConclusionSuccess, Labels: []string{"review:low-risk"},
			},
		},
	}

	reviewVerdicts := narvipg.NewReviewVerdictStore(pool)
	deps := decisioninbox.Deps{
		Plans:              narvipg.NewPlanStore(pool),
		Sessions:           sessions,
		Participants:       narvipg.NewParticipantStore(pool),
		Automations:        narvipg.NewAutomationStore(pool),
		Outbox:             narvipg.NewOutboxStore(pool, false),
		ReviewFindings:     brokenReviewFindings,
		SentinelFixes:      narvipg.NewSentinelFixStore(pool),
		Artifacts:          artifacts,
		Identities:         identities,
		SCMCache:           decisioninbox.NewSCMCache(fakeSCM, platform.DefaultTimeouts()),
		GitHubOutbound:     platform.MustNewGitHubOutboundConfig(decisionInboxBotToken),
		TokenEncryptionKey: decisionInboxTokenKey,
		Timeouts:           platform.DefaultTimeouts(),
		// (§21.1/§21.2): computeRealEligibility runs regardless of
		// the findings-count failure above (never short-circuited by it),
		// so this must be a real, non-nil store too -- no verdict exists
		// for PR #1400 either way, so GetLatest reports ok=false
		// (gracefully), never a nil-pointer panic.
		ReviewVerdict: appreviewverdict.Deps{
			ReviewVerdicts:       reviewVerdicts,
			RepoSettings:         narvipg.NewRepoSettingsStore(pool),
			ReviewFindings:       brokenReviewFindings,
			AutoApprovalOutcomes: narvipg.NewAutoApprovalOutcomeStore(pool),
			Timeouts:             platform.DefaultTimeouts(),
		},
	}

	router := chi.NewRouter()
	router.Route("/api/decision-inbox", func(r chi.Router) {
		r.Use(auth.Middleware(userSessions, users))
		r.Get("/", httpapi.ListDecisionInbox(deps))
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	rig := &decisionInboxTestRig{
		pool: pool, users: users, userSessions: userSessions, identities: identities,
		sessions: sessions, artifacts: artifacts, reviewVerdicts: reviewVerdicts, server: server,
	}

	user, token := rig.createAuthenticatedUser(ctx, t, sqlcgen.UserRoleMember)
	rig.linkGitHub(ctx, t, user.ID, "9006")
	rig.markPlatformAuthored(ctx, t, user.ID, htmlURL)

	var got restdtos.ListDecisionInboxResponse
	status := rig.doJSON(t, http.MethodGet, "/api/decision-inbox", nil, &got, token)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want %d", status, http.StatusOK)
	}

	var row *restdtos.DecisionInboxItem
	for i := range got.Items {
		if got.Items[i].PrNumber != nil && *got.Items[i].PrNumber == 1400 {
			row = &got.Items[i]
		}
	}
	if row == nil {
		t.Fatalf("PR #1400 missing from the response entirely: %+v", got.Items)
	}
	// The store error must fail the READ-MODEL classification closed
	// (never ready_to_merge for a PR whose open-findings count could not
	// be confirmed zero) -- otherwise this test would prove the wire
	// nulling half of P3-3 while silently missing a regression on the
	// eligibility half A1 already fixed.
	if row.Kind != restdtos.DecisionInboxItemKindNeedsReview {
		t.Errorf("Kind = %q, want needs_review (a findings-count store error must still fail the eligibility computation closed)", row.Kind)
	}
	if row.Findings != nil {
		t.Errorf("Findings = %d, want nil -- the internal fail-closed sentinel (openFindingsUnknownFailClosed) must never be rendered on the wire as an honest, real count", *row.Findings)
	}
	if row.UnverifiedAdditions != nil {
		t.Errorf("UnverifiedAdditions = %d, want nil -- an unknown findings count leaves its unverified split unknown too", *row.UnverifiedAdditions)
	}
}
