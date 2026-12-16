//go:build integration

// Integration test for §8.2's ("sentinels + suggestions", §17.2) own
// sentinel-auto-fix notifier (sentinelautofix.go), against a real Postgres
// instance -- gated behind the "integration" build tag, reusing this
// package's own newTestPool helper (builder_integration_test.go).
package outboxworker_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/outboxworker"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/platform"
)

// fakeSentinelAutoFixSourceControl is a minimal test-only ports.
// SourceControl -- narrowed to exactly the two methods Deliver's own
// createFixBranch calls (ResolveBranchSHA, CreateBranch, confirmed-finding
// fix) -- every other method returns a clear "not implemented" error,
// mirroring internal/app/sessionactor's own fakeSourceControl precedent.
type fakeSentinelAutoFixSourceControl struct {
	mu sync.Mutex

	shaCalls   []ports.ResolveBranchSHASpec
	nextSHA    string
	nextSHAErr error

	createBranchCalls []ports.CreateBranchSpec
	createBranchErr   error
}

var _ ports.SourceControl = (*fakeSentinelAutoFixSourceControl)(nil)

func (f *fakeSentinelAutoFixSourceControl) CreatePR(context.Context, ports.CreatePRSpec) (ports.PRRef, error) {
	return ports.PRRef{}, errors.New("fakeSentinelAutoFixSourceControl: CreatePR not implemented")
}

func (f *fakeSentinelAutoFixSourceControl) ResolveBranchSHA(_ context.Context, spec ports.ResolveBranchSHASpec) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shaCalls = append(f.shaCalls, spec)
	if f.nextSHAErr != nil {
		return "", "", f.nextSHAErr
	}
	return f.nextSHA, spec.Branch, nil
}

// IsAncestor (D3, second adversarial-review round) is never exercised by
// this file's own tests -- stubbed only for ports.SourceControl interface
// satisfaction.
func (f *fakeSentinelAutoFixSourceControl) IsAncestor(context.Context, ports.IsAncestorSpec) (bool, error) {
	return false, nil
}

func (f *fakeSentinelAutoFixSourceControl) shaCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.shaCalls)
}

func (f *fakeSentinelAutoFixSourceControl) lastSHASpec() ports.ResolveBranchSHASpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.shaCalls[len(f.shaCalls)-1]
}

func (f *fakeSentinelAutoFixSourceControl) ResolveContractsFingerprint(context.Context, ports.ResolveContractsFingerprintSpec) (string, bool, error) {
	return "", false, errors.New("fakeSentinelAutoFixSourceControl: ResolveContractsFingerprint not implemented")
}

func (f *fakeSentinelAutoFixSourceControl) CheckRepoAccess(context.Context, ports.CheckRepoAccessSpec) (bool, error) {
	return false, errors.New("fakeSentinelAutoFixSourceControl: CheckRepoAccess not implemented")
}

// RepoPermissions answers as this fake's CheckRepoAccess does, Pull only.
func (f *fakeSentinelAutoFixSourceControl) RepoPermissions(ctx context.Context, spec ports.CheckRepoAccessSpec) (ports.RepoPermissions, error) {
	pull, err := f.CheckRepoAccess(ctx, spec)
	return ports.RepoPermissions{Pull: pull}, err
}

func (f *fakeSentinelAutoFixSourceControl) GetFileContent(context.Context, ports.GetFileContentSpec) (string, string, bool, error) {
	return "", "", false, errors.New("fakeSentinelAutoFixSourceControl: GetFileContent not implemented")
}

func (f *fakeSentinelAutoFixSourceControl) UpdateFileContent(context.Context, ports.UpdateFileContentSpec) (string, error) {
	return "", errors.New("fakeSentinelAutoFixSourceControl: UpdateFileContent not implemented")
}

func (f *fakeSentinelAutoFixSourceControl) RegisterPRStack(context.Context, ports.RegisterPRStackSpec) error {
	return errors.New("fakeSentinelAutoFixSourceControl: RegisterPRStack not implemented")
}

// ListMergedBetween ("release PR review", §15.2) is never
// reached from this package -- same "not implemented" precedent as
// RegisterPRStack above.
func (f *fakeSentinelAutoFixSourceControl) ListMergedBetween(context.Context, ports.ListMergedBetweenSpec) ([]ports.MergedPR, bool, error) {
	return nil, false, errors.New("fakeSentinelAutoFixSourceControl: ListMergedBetween not implemented")
}

func (f *fakeSentinelAutoFixSourceControl) CreateBranch(_ context.Context, spec ports.CreateBranchSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createBranchCalls = append(f.createBranchCalls, spec)
	return f.createBranchErr
}
func (f *fakeSentinelAutoFixSourceControl) GetOpenPR(context.Context, string, string, int, string) (ports.OpenPR, bool, error) {
	return ports.OpenPR{}, false, errors.New("fakeSentinelAutoFixSourceControl: GetOpenPR not implemented")
}
func (f *fakeSentinelAutoFixSourceControl) GetPRBody(context.Context, string, string, int, string) (string, bool, error) {
	return "", false, errors.New("fakeSentinelAutoFixSourceControl: GetPRBody not implemented")
}
func (f *fakeSentinelAutoFixSourceControl) UpdatePRBody(context.Context, ports.UpdatePRBodySpec) error {
	return errors.New("fakeSentinelAutoFixSourceControl: UpdatePRBody not implemented")
}

func (f *fakeSentinelAutoFixSourceControl) createBranchCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.createBranchCalls)
}

func (f *fakeSentinelAutoFixSourceControl) lastCreateBranchSpec() ports.CreateBranchSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.createBranchCalls[len(f.createBranchCalls)-1]
}

// ListOpenPRsForUser/ResolveCodeOwners/MergePR ("decision inbox:
// read model + API", §16.2) are never reached from this package -- same
// "not implemented" precedent as RegisterPRStack/ListMergedBetween above.
func (f *fakeSentinelAutoFixSourceControl) ListOpenPRsForUser(context.Context, ports.ListOpenPRsForUserSpec) ([]ports.OpenPR, bool, error) {
	return nil, false, errors.New("fakeSentinelAutoFixSourceControl: ListOpenPRsForUser not implemented")
}

// ListRequiredChecks is unused by this test's scenarios; the base requires nothing.
func (f *fakeSentinelAutoFixSourceControl) ListRequiredChecks(context.Context, ports.ListRequiredChecksSpec) ([]ports.RequiredCheck, error) {
	return nil, nil
}

func (f *fakeSentinelAutoFixSourceControl) ResolveAppID(context.Context, ports.ResolveAppIDSpec) (int64, error) {
	return 0, errors.New("fakeSentinelAutoFixSourceControl: ResolveAppID not implemented")
}

func (f *fakeSentinelAutoFixSourceControl) ResolveCodeOwners(context.Context, ports.ResolveCodeOwnersSpec) ([]ports.Owner, error) {
	return nil, errors.New("fakeSentinelAutoFixSourceControl: ResolveCodeOwners not implemented")
}

func (f *fakeSentinelAutoFixSourceControl) MergePR(context.Context, ports.MergePRSpec) (string, error) {
	return "", errors.New("fakeSentinelAutoFixSourceControl: MergePR not implemented")
}

// enableSentinelAutoFix turns repoFullName's sentinel auto-fix toggle on,
// as the trigger found it when it enqueued the fix: Deliver reads the
// toggle again before it creates the branch, and skips a repository whose
// toggle is off or was never set (§17.2).
func enableSentinelAutoFix(ctx context.Context, t *testing.T, pool *pgxpool.Pool, repoFullName string) {
	t.Helper()
	if _, err := narvipg.NewRepoSettingsStore(pool).Upsert(ctx, repoFullName, false, true); err != nil {
		t.Fatalf("turn the sentinel auto-fix on for %s: %v", repoFullName, err)
	}
}

// TestSentinelAutoFixNotifier_SpawnsChildSessionAndUpdatesStores proves
// the notifier's own real Deliver: a real child session is spawned
// (httpapi.SpawnChildSession), sentinel_fixes.fix_child_session_id is
// recorded, and every named finding moves to 'fix_pending'.
func TestSentinelAutoFixNotifier_SpawnsChildSessionAndUpdatesStores(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)

	sessions := narvipg.NewSessionStore(pool)
	turns := narvipg.NewTurnStore(pool)
	environments := narvipg.NewEnvironmentStore(pool)
	auditLog := narvipg.NewAuditLogStore(pool)
	sentinelFixes := narvipg.NewSentinelFixStore(pool)
	reviewFindings := narvipg.NewReviewFindingStore(pool)

	registry, err := sessionactor.NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "http://localhost:8080", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = registry.Shutdown() })

	originSession, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub})
	if err != nil {
		t.Fatalf("create origin session: %v", err)
	}

	repoFullName := "acme/notifier-test-repo"
	enableSentinelAutoFix(ctx, t, pool, repoFullName)
	fix, err := sentinelFixes.Claim(ctx, repoFullName, 77, originSession.ID, "feature-fix-me")
	if err != nil {
		t.Fatalf("claim sentinel_fixes: %v", err)
	}

	const identityHash = "abc123abc123abc123abc123abc123abc123abc123abc123abc123abc123ab"
	if _, err := reviewFindings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
		RepoFullName: repoFullName,
		PrNumber:     77,
		IdentityHash: identityHash,
		Severity:     "medium",
		FilePath:     "internal/foo/bar.go",
		Description:  "Missing test coverage.",
	}); err != nil {
		t.Fatalf("upsert review finding: %v", err)
	}

	sourceControl := &fakeSentinelAutoFixSourceControl{nextSHA: "deadbeef"}
	repoSettings := narvipg.NewRepoSettingsStore(pool)
	prSessions := narvipg.NewGitHubPRSessionStore(pool)
	notifier := mustNotifier(outboxworker.NewSentinelAutoFixNotifier(pool, sessions, turns, environments, auditLog, registry, sentinelFixes, reviewFindings,
		sourceControl, platform.MustNewGitHubOutboundConfig("gh-fake-bot-token"), platform.DefaultTimeouts(), false, platform.RolloutModeOpen, repoSettings, prSessions,
		func(context.Context, string) bool { return true }, narvipg.NewShadowSCMWriteStore(pool)))

	payload, err := json.Marshal(ports.SentinelAutoFixPayload{
		SentinelFixID:         fix.ID.String(),
		RepoFullName:          repoFullName,
		OriginPRNumber:        77,
		OriginReviewSessionID: originSession.ID.String(),
		OriginHeadBranch:      "feature-fix-me",
		RepoName:              "widgets",
		RepoCloneURL:          "https://github.com/acme/widgets.git",
		FindingIdentityHashes: []string{identityHash},
		FindingDescriptions:   []string{"Missing test coverage."},
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	if err := notifier.Deliver(ctx, ports.Notification{Kind: ports.NotificationKindSentinelAutoFix, Payload: payload}); err != nil {
		t.Fatalf("Deliver() error = %v", err)
	}

	updatedFix, err := sentinelFixes.GetByID(ctx, fix.ID)
	if err != nil {
		t.Fatalf("get sentinel_fixes: %v", err)
	}
	if !updatedFix.FixChildSessionID.Valid {
		t.Fatal("FixChildSessionID is still invalid after Deliver, want a real child session id")
	}
	if updatedFix.Status != "spawned" {
		t.Errorf("Status = %q, want %q", updatedFix.Status, "spawned")
	}

	childSession, err := sessions.Get(ctx, updatedFix.FixChildSessionID)
	if err != nil {
		t.Fatalf("get child session: %v", err)
	}
	if childSession.ProvenanceTag == nil || *childSession.ProvenanceTag != "sentinel_auto_fix" {
		t.Errorf("child session ProvenanceTag = %v, want %q", childSession.ProvenanceTag, "sentinel_auto_fix")
	}
	if childSession.SpawnDepth != 1 {
		t.Errorf("child session SpawnDepth = %d, want 1", childSession.SpawnDepth)
	}
	if !childSession.ParentSessionID.Valid || childSession.ParentSessionID != originSession.ID {
		t.Errorf("child session ParentSessionID = %v, want %v", childSession.ParentSessionID, originSession.ID)
	}

	// Confirmed-finding fix: the child session's own repos[0].branch must
	// be a BRAND-NEW, distinct branch -- NEVER the origin PR's own literal
	// head branch ("feature-fix-me") -- since a session's repos[].branch
	// is what both the boot-time clone/checkout AND the eventual push
	// target. Before this fix, this was "feature-fix-me" verbatim, which
	// would have checked out and pushed back to the SAME branch as the
	// still-open origin PR.
	var childRepos []struct {
		Name   string  `json:"name"`
		Url    string  `json:"url"`
		Branch *string `json:"branch"`
	}
	if err := json.Unmarshal(childSession.Repos, &childRepos); err != nil {
		t.Fatalf("unmarshal child session repos: %v", err)
	}
	if len(childRepos) != 1 {
		t.Fatalf("child session repos = %d, want 1", len(childRepos))
	}
	if childRepos[0].Branch == nil {
		t.Fatal("child session repos[0].branch is nil, want a real, distinct branch name")
	}
	gotChildBranch := *childRepos[0].Branch
	if gotChildBranch == "feature-fix-me" {
		t.Errorf("child session repos[0].branch = %q, want it DISTINCT from the origin PR's own head branch %q -- checking out/pushing the SAME branch as the origin silently fast-forwards the still-open origin PR with an unreviewed commit, and dooms the eventual fix-PR CreatePR call to Head == Base",
			gotChildBranch, "feature-fix-me")
	}
	if !strings.Contains(gotChildBranch, fix.ID.String()) {
		t.Errorf("child session repos[0].branch = %q, want it to reference the sentinel_fixes claim id %q so it is stable/deterministic across redeliveries", gotChildBranch, fix.ID.String())
	}

	// The new branch must be created FROM the origin head branch's own
	// current tip -- ResolveBranchSHA called with Branch: "feature-fix-me"
	// (never a guess), and CreateBranch called with that exact resolved
	// SHA and the SAME branch name just asserted above.
	if sourceControl.shaCallCount() != 1 {
		t.Fatalf("ResolveBranchSHA called %d times, want 1", sourceControl.shaCallCount())
	}
	shaSpec := sourceControl.lastSHASpec()
	if shaSpec.Owner != "acme" || shaSpec.Repo != "widgets" || shaSpec.Branch != "feature-fix-me" {
		t.Errorf("ResolveBranchSHASpec = %+v, want Owner=acme Repo=widgets Branch=feature-fix-me", shaSpec)
	}
	if sourceControl.createBranchCallCount() != 1 {
		t.Fatalf("CreateBranch called %d times, want 1", sourceControl.createBranchCallCount())
	}
	createSpec := sourceControl.lastCreateBranchSpec()
	if createSpec.Branch != gotChildBranch {
		t.Errorf("CreateBranchSpec.Branch = %q, want it to match the child session's own repos[0].branch %q", createSpec.Branch, gotChildBranch)
	}
	if createSpec.SHA != "deadbeef" {
		t.Errorf("CreateBranchSpec.SHA = %q, want %q (the origin branch's own resolved current tip)", createSpec.SHA, "deadbeef")
	}

	finding, err := reviewFindings.Get(ctx, repoFullName, 77, identityHash)
	if err != nil {
		t.Fatalf("get review finding: %v", err)
	}
	if finding.Status != "fix_pending" {
		t.Errorf("finding Status = %q, want %q", finding.Status, "fix_pending")
	}
	if !finding.FixChildSessionID.Valid || finding.FixChildSessionID != updatedFix.FixChildSessionID {
		t.Errorf("finding FixChildSessionID = %v, want %v", finding.FixChildSessionID, updatedFix.FixChildSessionID)
	}

	// Idempotency: a redelivered/retried outbox entry must never spawn a
	// SECOND child session for the SAME claim.
	if err := notifier.Deliver(ctx, ports.Notification{Kind: ports.NotificationKindSentinelAutoFix, Payload: payload}); err != nil {
		t.Fatalf("second Deliver() error = %v", err)
	}
	refetched, err := sentinelFixes.GetByID(ctx, fix.ID)
	if err != nil {
		t.Fatalf("get sentinel_fixes after second deliver: %v", err)
	}
	if refetched.FixChildSessionID != updatedFix.FixChildSessionID {
		t.Errorf("FixChildSessionID changed after a redelivered outbox entry: %v -> %v, want it unchanged (idempotent, never a second spawn)",
			updatedFix.FixChildSessionID, refetched.FixChildSessionID)
	}
	// The idempotency short-circuit (fix.FixChildSessionID.Valid) fires
	// BEFORE createFixBranch is ever called again -- a redelivery must
	// never re-resolve/re-create the branch either.
	if got := sourceControl.shaCallCount(); got != 1 {
		t.Errorf("ResolveBranchSHA called %d times after a redelivered outbox entry, want still 1 (idempotency short-circuit fires before it)", got)
	}
	if got := sourceControl.createBranchCallCount(); got != 1 {
		t.Errorf("CreateBranch called %d times after a redelivered outbox entry, want still 1 (idempotency short-circuit fires before it)", got)
	}
}

// TestSentinelAutoFixNotifier_ResolveBranchSHAFails_NeverSpawnsChildSession
// proves the confirmed-finding fix's own error path: when the origin head
// branch's own current SHA cannot be resolved, Deliver returns a real
// error (so the outbox worker's own backoff/retry machinery retries
// later) and never spawns a child session with a wrong/fallback branch.
func TestSentinelAutoFixNotifier_ResolveBranchSHAFails_NeverSpawnsChildSession(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)

	sessions := narvipg.NewSessionStore(pool)
	turns := narvipg.NewTurnStore(pool)
	environments := narvipg.NewEnvironmentStore(pool)
	auditLog := narvipg.NewAuditLogStore(pool)
	sentinelFixes := narvipg.NewSentinelFixStore(pool)
	reviewFindings := narvipg.NewReviewFindingStore(pool)

	registry, err := sessionactor.NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "http://localhost:8080", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = registry.Shutdown() })

	originSession, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub})
	if err != nil {
		t.Fatalf("create origin session: %v", err)
	}

	repoFullName := "acme/notifier-resolve-sha-fails-repo"
	enableSentinelAutoFix(ctx, t, pool, repoFullName)
	fix, err := sentinelFixes.Claim(ctx, repoFullName, 88, originSession.ID, "feature-fix-me-2")
	if err != nil {
		t.Fatalf("claim sentinel_fixes: %v", err)
	}

	sourceControl := &fakeSentinelAutoFixSourceControl{nextSHAErr: errors.New("simulated GitHub API failure resolving origin head branch")}
	repoSettings := narvipg.NewRepoSettingsStore(pool)
	prSessions := narvipg.NewGitHubPRSessionStore(pool)
	notifier := mustNotifier(outboxworker.NewSentinelAutoFixNotifier(pool, sessions, turns, environments, auditLog, registry, sentinelFixes, reviewFindings,
		sourceControl, platform.MustNewGitHubOutboundConfig("gh-fake-bot-token"), platform.DefaultTimeouts(), false, platform.RolloutModeOpen, repoSettings, prSessions,
		func(context.Context, string) bool { return true }, narvipg.NewShadowSCMWriteStore(pool)))

	payload, err := json.Marshal(ports.SentinelAutoFixPayload{
		SentinelFixID:         fix.ID.String(),
		RepoFullName:          repoFullName,
		OriginPRNumber:        88,
		OriginReviewSessionID: originSession.ID.String(),
		OriginHeadBranch:      "feature-fix-me-2",
		RepoName:              "widgets",
		RepoCloneURL:          "https://github.com/acme/widgets.git",
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	if err := notifier.Deliver(ctx, ports.Notification{Kind: ports.NotificationKindSentinelAutoFix, Payload: payload}); err == nil {
		t.Fatal("Deliver() error = nil, want a real error when the origin head branch's own SHA cannot be resolved")
	}

	if sourceControl.createBranchCallCount() != 0 {
		t.Errorf("CreateBranch called %d times, want 0 (never called when ResolveBranchSHA already failed)", sourceControl.createBranchCallCount())
	}

	refetched, err := sentinelFixes.GetByID(ctx, fix.ID)
	if err != nil {
		t.Fatalf("get sentinel_fixes: %v", err)
	}
	if refetched.FixChildSessionID.Valid {
		t.Error("FixChildSessionID is valid, want it to stay unset -- no child session should ever be spawned when the fix branch could not be created")
	}
}

// TestSentinelAutoFixNotifier_CreateBranchFails_NeverSpawnsChildSession is
// the sibling of the test above for CreateBranch's own failure: the SHA
// resolves fine, but creating the new branch ref itself fails.
func TestSentinelAutoFixNotifier_CreateBranchFails_NeverSpawnsChildSession(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)

	sessions := narvipg.NewSessionStore(pool)
	turns := narvipg.NewTurnStore(pool)
	environments := narvipg.NewEnvironmentStore(pool)
	auditLog := narvipg.NewAuditLogStore(pool)
	sentinelFixes := narvipg.NewSentinelFixStore(pool)
	reviewFindings := narvipg.NewReviewFindingStore(pool)

	registry, err := sessionactor.NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "http://localhost:8080", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = registry.Shutdown() })

	originSession, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub})
	if err != nil {
		t.Fatalf("create origin session: %v", err)
	}

	repoFullName := "acme/notifier-create-branch-fails-repo"
	enableSentinelAutoFix(ctx, t, pool, repoFullName)
	fix, err := sentinelFixes.Claim(ctx, repoFullName, 89, originSession.ID, "feature-fix-me-3")
	if err != nil {
		t.Fatalf("claim sentinel_fixes: %v", err)
	}

	sourceControl := &fakeSentinelAutoFixSourceControl{nextSHA: "deadbeef", createBranchErr: errors.New("simulated GitHub API failure creating branch")}
	repoSettings := narvipg.NewRepoSettingsStore(pool)
	prSessions := narvipg.NewGitHubPRSessionStore(pool)
	notifier := mustNotifier(outboxworker.NewSentinelAutoFixNotifier(pool, sessions, turns, environments, auditLog, registry, sentinelFixes, reviewFindings,
		sourceControl, platform.MustNewGitHubOutboundConfig("gh-fake-bot-token"), platform.DefaultTimeouts(), false, platform.RolloutModeOpen, repoSettings, prSessions,
		func(context.Context, string) bool { return true }, narvipg.NewShadowSCMWriteStore(pool)))

	payload, err := json.Marshal(ports.SentinelAutoFixPayload{
		SentinelFixID:         fix.ID.String(),
		RepoFullName:          repoFullName,
		OriginPRNumber:        89,
		OriginReviewSessionID: originSession.ID.String(),
		OriginHeadBranch:      "feature-fix-me-3",
		RepoName:              "widgets",
		RepoCloneURL:          "https://github.com/acme/widgets.git",
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	if err := notifier.Deliver(ctx, ports.Notification{Kind: ports.NotificationKindSentinelAutoFix, Payload: payload}); err == nil {
		t.Fatal("Deliver() error = nil, want a real error when CreateBranch itself fails")
	}

	refetched, err := sentinelFixes.GetByID(ctx, fix.ID)
	if err != nil {
		t.Fatalf("get sentinel_fixes: %v", err)
	}
	if refetched.FixChildSessionID.Valid {
		t.Error("FixChildSessionID is valid, want it to stay unset -- no child session should ever be spawned when the fix branch could not be created")
	}
}

// TestSentinelAutoFixNotifier_ConcurrentDeliver_NeverDoubleSpawnsChildSession
// is the audit fix's own proof for Finding 1 (HIGH, "sentinel-auto-fix
// child session can be spawned twice"). Before this fix, the ONLY dedupe
// guard was a plain FixChildSessionID.Valid check, with the child
// session's own insert (httpapi.SpawnChildSession's own commit) and the
// guard write (a LATER, separate SentinelFixStore.UpdateChildSession call)
// on TWO SEPARATE, non-atomic transactions -- a redelivered/retried
// Deliver call landing in the window between those two writes would spawn
// a SECOND child session for the SAME claim. Deliver's own doc comment
// notes this window is reachable not just via a retried redelivery of the
// SAME outbox row, but also via a genuinely SECOND, independent outbox row
// for the SAME sentinel_fixes claim: reviewverdict.go's own
// SentinelFixStore.Claim only sets fix_child_session_id HERE, in this
// notifier, never at claim time, so two qualifying findings posted
// concurrently on the SAME PR can each legitimately enqueue their own
// NotificationKindSentinelAutoFix row against the SAME claim id. This test
// models exactly that second shape (the more realistic one to reproduce
// deterministically): two DIFFERENT outbox notifications for the SAME
// claim, fired at a real Postgres instance truly concurrently (a
// synchronized start barrier, not a fixed sleep), so the invariant is
// proven against the REAL SentinelFixStore.LockForUpdate row lock, not a
// mock.
//
// Asserts, regardless of which goroutine's own transaction happens to win
// the race: EXACTLY ONE child session is ever created for the claim, AND
// the LOSER's own finding still gets marked fix_pending against the
// winner's session (proving the fix does not just prevent a double-spawn,
// but also does not silently drop the loser's own tail work).
func TestSentinelAutoFixNotifier_ConcurrentDeliver_NeverDoubleSpawnsChildSession(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)

	sessions := narvipg.NewSessionStore(pool)
	turns := narvipg.NewTurnStore(pool)
	environments := narvipg.NewEnvironmentStore(pool)
	auditLog := narvipg.NewAuditLogStore(pool)
	sentinelFixes := narvipg.NewSentinelFixStore(pool)
	reviewFindings := narvipg.NewReviewFindingStore(pool)

	registry, err := sessionactor.NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "http://localhost:8080", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = registry.Shutdown() })

	originSession, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub})
	if err != nil {
		t.Fatalf("create origin session: %v", err)
	}

	repoFullName := "acme/notifier-concurrent-repo"
	enableSentinelAutoFix(ctx, t, pool, repoFullName)
	fix, err := sentinelFixes.Claim(ctx, repoFullName, 111, originSession.ID, "feature-concurrent-fix")
	if err != nil {
		t.Fatalf("claim sentinel_fixes: %v", err)
	}

	const hashA = "aaa111aaa111aaa111aaa111aaa111aaa111aaa111aaa111aaa111aaa111aa"
	const hashB = "bbb222bbb222bbb222bbb222bbb222bbb222bbb222bbb222bbb222bbb222bb"
	for _, h := range []string{hashA, hashB} {
		if _, err := reviewFindings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
			RepoFullName: repoFullName,
			PrNumber:     111,
			IdentityHash: h,
			Severity:     "medium",
			FilePath:     "internal/foo/bar.go",
			Description:  "Missing test coverage.",
		}); err != nil {
			t.Fatalf("upsert review finding %q: %v", h, err)
		}
	}

	sourceControl := &fakeSentinelAutoFixSourceControl{nextSHA: "deadbeef"}
	repoSettings := narvipg.NewRepoSettingsStore(pool)
	prSessions := narvipg.NewGitHubPRSessionStore(pool)
	notifier := mustNotifier(outboxworker.NewSentinelAutoFixNotifier(pool, sessions, turns, environments, auditLog, registry, sentinelFixes, reviewFindings,
		sourceControl, platform.MustNewGitHubOutboundConfig("gh-fake-bot-token"), platform.DefaultTimeouts(), false, platform.RolloutModeOpen, repoSettings, prSessions,
		func(context.Context, string) bool { return true }, narvipg.NewShadowSCMWriteStore(pool)))

	buildPayload := func(hash string) []byte {
		payload, err := json.Marshal(ports.SentinelAutoFixPayload{
			SentinelFixID:         fix.ID.String(),
			RepoFullName:          repoFullName,
			OriginPRNumber:        111,
			OriginReviewSessionID: originSession.ID.String(),
			OriginHeadBranch:      "feature-concurrent-fix",
			RepoName:              "widgets",
			RepoCloneURL:          "https://github.com/acme/widgets.git",
			FindingIdentityHashes: []string{hash},
			FindingDescriptions:   []string{"Missing test coverage."},
		})
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		return payload
	}
	payloadA := buildPayload(hashA)
	payloadB := buildPayload(hashB)

	start := make(chan struct{})
	var wg sync.WaitGroup
	errsCh := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		errsCh <- notifier.Deliver(ctx, ports.Notification{Kind: ports.NotificationKindSentinelAutoFix, Payload: payloadA})
	}()
	go func() {
		defer wg.Done()
		<-start
		errsCh <- notifier.Deliver(ctx, ports.Notification{Kind: ports.NotificationKindSentinelAutoFix, Payload: payloadB})
	}()
	close(start)
	wg.Wait()
	close(errsCh)
	for err := range errsCh {
		if err != nil {
			t.Fatalf("concurrent Deliver() error = %v", err)
		}
	}

	// The invariant this whole fix exists for: AT MOST ONE child session
	// ever spawned per sentinel_fixes row, even under this exact
	// concurrent race.
	var childSessionCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM sessions WHERE parent_session_id = $1`, originSession.ID).Scan(&childSessionCount); err != nil {
		t.Fatalf("count child sessions: %v", err)
	}
	if childSessionCount != 1 {
		t.Fatalf("child sessions created for one sentinel_fixes claim = %d, want exactly 1 (a double-spawn -- the Finding 1 bug this test exists to catch)", childSessionCount)
	}

	updatedFix, err := sentinelFixes.GetByID(ctx, fix.ID)
	if err != nil {
		t.Fatalf("get sentinel_fixes: %v", err)
	}
	if !updatedFix.FixChildSessionID.Valid {
		t.Fatal("FixChildSessionID is still invalid after concurrent Deliver, want a real child session id")
	}

	// BOTH findings -- one from each racing outbox row -- must still be
	// marked fix_pending against the SAME winning child session: the
	// LOSER of the claim race must not skip its own markFindingsFixPending
	// tail just because it did not spawn anything itself.
	for _, h := range []string{hashA, hashB} {
		finding, err := reviewFindings.Get(ctx, repoFullName, 111, h)
		if err != nil {
			t.Fatalf("get review finding %q: %v", h, err)
		}
		if finding.Status != "fix_pending" {
			t.Errorf("finding %q Status = %q, want %q", h, finding.Status, "fix_pending")
		}
		if !finding.FixChildSessionID.Valid || finding.FixChildSessionID != updatedFix.FixChildSessionID {
			t.Errorf("finding %q FixChildSessionID = %v, want %v (the SAME winning child session both racing outbox rows should record)", h, finding.FixChildSessionID, updatedFix.FixChildSessionID)
		}
	}
}

// TestSentinelAutoFixNotifier_SecondOutboxRowForSameClaim_ReusesWinningSession
// is the SEQUENTIAL, deterministic sibling of the concurrency test above.
// Where that test exercises Deliver's atomic LockForUpdate race (both
// calls start before either has spawned), this one exercises Deliver's
// OTHER "already spawned" path -- the cheap, non-atomic
// FixChildSessionID.Valid fast path -- reached here because the first
// Deliver call is allowed to run to completion before the second one (a
// genuinely different outbox row for the SAME claim, carrying a DIFFERENT
// finding hash) starts. Proves the same two properties under ordinary,
// non-racy sequential execution: no second spawn, and the second outbox
// row's own finding still gets marked fix_pending -- plus that the fast
// path genuinely skips re-resolving/re-creating the fix branch (only ONE
// ResolveBranchSHA/CreateBranch call total).
func TestSentinelAutoFixNotifier_SecondOutboxRowForSameClaim_ReusesWinningSession(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)

	sessions := narvipg.NewSessionStore(pool)
	turns := narvipg.NewTurnStore(pool)
	environments := narvipg.NewEnvironmentStore(pool)
	auditLog := narvipg.NewAuditLogStore(pool)
	sentinelFixes := narvipg.NewSentinelFixStore(pool)
	reviewFindings := narvipg.NewReviewFindingStore(pool)

	registry, err := sessionactor.NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "http://localhost:8080", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = registry.Shutdown() })

	originSession, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub})
	if err != nil {
		t.Fatalf("create origin session: %v", err)
	}

	repoFullName := "acme/notifier-sequential-second-row-repo"
	enableSentinelAutoFix(ctx, t, pool, repoFullName)
	fix, err := sentinelFixes.Claim(ctx, repoFullName, 112, originSession.ID, "feature-sequential-fix")
	if err != nil {
		t.Fatalf("claim sentinel_fixes: %v", err)
	}

	const hashA = "ccc333ccc333ccc333ccc333ccc333ccc333ccc333ccc333ccc333ccc333cc"
	const hashB = "ddd444ddd444ddd444ddd444ddd444ddd444ddd444ddd444ddd444ddd444dd"
	for _, h := range []string{hashA, hashB} {
		if _, err := reviewFindings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
			RepoFullName: repoFullName,
			PrNumber:     112,
			IdentityHash: h,
			Severity:     "medium",
			FilePath:     "internal/foo/bar.go",
			Description:  "Missing test coverage.",
		}); err != nil {
			t.Fatalf("upsert review finding %q: %v", h, err)
		}
	}

	sourceControl := &fakeSentinelAutoFixSourceControl{nextSHA: "deadbeef"}
	repoSettings := narvipg.NewRepoSettingsStore(pool)
	prSessions := narvipg.NewGitHubPRSessionStore(pool)
	notifier := mustNotifier(outboxworker.NewSentinelAutoFixNotifier(pool, sessions, turns, environments, auditLog, registry, sentinelFixes, reviewFindings,
		sourceControl, platform.MustNewGitHubOutboundConfig("gh-fake-bot-token"), platform.DefaultTimeouts(), false, platform.RolloutModeOpen, repoSettings, prSessions,
		func(context.Context, string) bool { return true }, narvipg.NewShadowSCMWriteStore(pool)))

	buildPayload := func(hash string) []byte {
		payload, err := json.Marshal(ports.SentinelAutoFixPayload{
			SentinelFixID:         fix.ID.String(),
			RepoFullName:          repoFullName,
			OriginPRNumber:        112,
			OriginReviewSessionID: originSession.ID.String(),
			OriginHeadBranch:      "feature-sequential-fix",
			RepoName:              "widgets",
			RepoCloneURL:          "https://github.com/acme/widgets.git",
			FindingIdentityHashes: []string{hash},
			FindingDescriptions:   []string{"Missing test coverage."},
		})
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		return payload
	}

	if err := notifier.Deliver(ctx, ports.Notification{Kind: ports.NotificationKindSentinelAutoFix, Payload: buildPayload(hashA)}); err != nil {
		t.Fatalf("first Deliver() error = %v", err)
	}
	if err := notifier.Deliver(ctx, ports.Notification{Kind: ports.NotificationKindSentinelAutoFix, Payload: buildPayload(hashB)}); err != nil {
		t.Fatalf("second Deliver() error = %v", err)
	}

	var childSessionCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM sessions WHERE parent_session_id = $1`, originSession.ID).Scan(&childSessionCount); err != nil {
		t.Fatalf("count child sessions: %v", err)
	}
	if childSessionCount != 1 {
		t.Fatalf("child sessions created for one sentinel_fixes claim = %d, want exactly 1", childSessionCount)
	}

	updatedFix, err := sentinelFixes.GetByID(ctx, fix.ID)
	if err != nil {
		t.Fatalf("get sentinel_fixes: %v", err)
	}

	for _, h := range []string{hashA, hashB} {
		finding, err := reviewFindings.Get(ctx, repoFullName, 112, h)
		if err != nil {
			t.Fatalf("get review finding %q: %v", h, err)
		}
		if finding.Status != "fix_pending" {
			t.Errorf("finding %q Status = %q, want %q", h, finding.Status, "fix_pending")
		}
		if !finding.FixChildSessionID.Valid || finding.FixChildSessionID != updatedFix.FixChildSessionID {
			t.Errorf("finding %q FixChildSessionID = %v, want %v", h, finding.FixChildSessionID, updatedFix.FixChildSessionID)
		}
	}

	// The fast path (fix.FixChildSessionID.Valid, read before ever
	// attempting to claim+spawn) must skip createFixBranch entirely on the
	// second Deliver call -- a genuinely different outbox row for an
	// already-fulfilled claim must never re-resolve/re-create the branch.
	if got := sourceControl.shaCallCount(); got != 1 {
		t.Errorf("ResolveBranchSHA called %d times across both Deliver calls, want 1 (the second call's own fast path must skip it)", got)
	}
	if got := sourceControl.createBranchCallCount(); got != 1 {
		t.Errorf("CreateBranch called %d times across both Deliver calls, want 1 (the second call's own fast path must skip it)", got)
	}
}

// TestReviewFindingStore_MarkFixPending_GuardedAgainstRegressionPastFixPending
// proves the premise the Finding 2 fix depends on directly at the store
// layer: MarkFixPending's own guarded UPDATE (status IN ('open',
// 'fix_pending'), queries/reviewfindings.sql) makes it safe for
// sentinelAutoFixNotifier.markFindingsFixPending to re-run on a retried
// Deliver call -- re-running for a finding that has SINCE progressed past
// fix_pending (e.g. the fix session finished and its PR already opened
// before the retry ran) must be a benign pgx.ErrNoRows no-op, never a
// silent regression of that finding's own status back to fix_pending.
func TestReviewFindingStore_MarkFixPending_GuardedAgainstRegressionPastFixPending(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)

	sessions := narvipg.NewSessionStore(pool)
	reviewFindings := narvipg.NewReviewFindingStore(pool)

	childSession, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub})
	if err != nil {
		t.Fatalf("create child session: %v", err)
	}

	repoFullName := "acme/mark-fix-pending-guard-repo"
	const prNumber = 113
	const identityHash = "eee555eee555eee555eee555eee555eee555eee555eee555eee555eee555ee"
	if _, err := reviewFindings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
		RepoFullName: repoFullName,
		PrNumber:     prNumber,
		IdentityHash: identityHash,
		Severity:     "medium",
		FilePath:     "internal/foo/bar.go",
		Description:  "Missing test coverage.",
	}); err != nil {
		t.Fatalf("upsert review finding: %v", err)
	}

	// open -> fix_pending: the ordinary, expected first transition.
	if _, err := reviewFindings.MarkFixPending(ctx, repoFullName, prNumber, identityHash, childSession.ID); err != nil {
		t.Fatalf("MarkFixPending (open -> fix_pending): %v", err)
	}

	// fix_pending -> fix_pending, SAME session: a retried Deliver call
	// re-running this write for a finding it already reached successfully
	// must be a harmless no-op, never an error.
	if _, err := reviewFindings.MarkFixPending(ctx, repoFullName, prNumber, identityHash, childSession.ID); err != nil {
		t.Fatalf("MarkFixPending (fix_pending -> fix_pending, idempotent retry): %v", err)
	}

	// fix_pending -> fix_open: the fix session's own PR opened (pushpr.go's
	// createSentinelFixPRBestEffort) before any later retry ran.
	if _, err := reviewFindings.MarkFixOpen(ctx, childSession.ID, 4242); err != nil {
		t.Fatalf("MarkFixOpen: %v", err)
	}

	// A LATE retry's own MarkFixPending call must now be a benign
	// pgx.ErrNoRows no-op -- the guard's whole reason to exist -- never a
	// silent regression back to fix_pending.
	if _, err := reviewFindings.MarkFixPending(ctx, repoFullName, prNumber, identityHash, childSession.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("MarkFixPending after fix_open: err = %v, want pgx.ErrNoRows (the guard blocking a regression past fix_pending)", err)
	}

	finding, err := reviewFindings.Get(ctx, repoFullName, prNumber, identityHash)
	if err != nil {
		t.Fatalf("get review finding: %v", err)
	}
	if finding.Status != "fix_open" {
		t.Errorf("finding Status = %q after a late MarkFixPending retry, want it to STAY %q (a regression back to fix_pending is exactly the bug this guard exists to prevent)", finding.Status, "fix_open")
	}
}

// TestSentinelAutoFixNotifier_MissingFindingRow_IsBenignNoOp proves
// markFindingsFixPending's own pgx.ErrNoRows filter still works after the
// Finding 2 refactor: a finding hash with no corresponding review_findings
// row (already deleted, or never actually qualified) must not fail the
// whole delivery -- the child session itself is still spawned normally.
func TestSentinelAutoFixNotifier_MissingFindingRow_IsBenignNoOp(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)

	sessions := narvipg.NewSessionStore(pool)
	turns := narvipg.NewTurnStore(pool)
	environments := narvipg.NewEnvironmentStore(pool)
	auditLog := narvipg.NewAuditLogStore(pool)
	sentinelFixes := narvipg.NewSentinelFixStore(pool)
	reviewFindings := narvipg.NewReviewFindingStore(pool)

	registry, err := sessionactor.NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "http://localhost:8080", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = registry.Shutdown() })

	originSession, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub})
	if err != nil {
		t.Fatalf("create origin session: %v", err)
	}

	repoFullName := "acme/notifier-missing-finding-repo"
	enableSentinelAutoFix(ctx, t, pool, repoFullName)
	fix, err := sentinelFixes.Claim(ctx, repoFullName, 114, originSession.ID, "feature-missing-finding-fix")
	if err != nil {
		t.Fatalf("claim sentinel_fixes: %v", err)
	}

	sourceControl := &fakeSentinelAutoFixSourceControl{nextSHA: "deadbeef"}
	repoSettings := narvipg.NewRepoSettingsStore(pool)
	prSessions := narvipg.NewGitHubPRSessionStore(pool)
	notifier := mustNotifier(outboxworker.NewSentinelAutoFixNotifier(pool, sessions, turns, environments, auditLog, registry, sentinelFixes, reviewFindings,
		sourceControl, platform.MustNewGitHubOutboundConfig("gh-fake-bot-token"), platform.DefaultTimeouts(), false, platform.RolloutModeOpen, repoSettings, prSessions,
		func(context.Context, string) bool { return true }, narvipg.NewShadowSCMWriteStore(pool)))

	// Deliberately NO reviewFindings.Upsert call for this hash -- it never
	// qualified (or its row has since disappeared).
	const missingHash = "fff666fff666fff666fff666fff666fff666fff666fff666fff666fff666ff"
	payload, err := json.Marshal(ports.SentinelAutoFixPayload{
		SentinelFixID:         fix.ID.String(),
		RepoFullName:          repoFullName,
		OriginPRNumber:        114,
		OriginReviewSessionID: originSession.ID.String(),
		OriginHeadBranch:      "feature-missing-finding-fix",
		RepoName:              "widgets",
		RepoCloneURL:          "https://github.com/acme/widgets.git",
		FindingIdentityHashes: []string{missingHash},
		FindingDescriptions:   []string{"Missing test coverage."},
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	if err := notifier.Deliver(ctx, ports.Notification{Kind: ports.NotificationKindSentinelAutoFix, Payload: payload}); err != nil {
		t.Fatalf("Deliver() error = %v, want nil (a missing finding row must be a benign no-op)", err)
	}

	updatedFix, err := sentinelFixes.GetByID(ctx, fix.ID)
	if err != nil {
		t.Fatalf("get sentinel_fixes: %v", err)
	}
	if !updatedFix.FixChildSessionID.Valid {
		t.Error("FixChildSessionID is still invalid, want the child session to have been spawned normally despite the missing finding row")
	}
}

// brokenRepoSettings returns a RepoSettingsStore whose every read fails: it
// is bound to a transaction already rolled back, the fault injection
// TestDescriptionAutofixNotifier_RepoSettingsReadError_ReturnsErrorForRetry
// uses for the same read.
func brokenRepoSettings(ctx context.Context, t *testing.T, pool *pgxpool.Pool) *narvipg.RepoSettingsStore {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback tx: %v", err)
	}
	return narvipg.NewRepoSettingsStore(pool).WithTx(tx)
}

// TestSentinelAutoFix_ToggleReadAgainAtDelivery: the trigger enqueued the
// fix with the repository's sentinel auto-fix on, and the delivery reads
// the toggle again before it calls the code host (§17.2).
//   - Still on, it delivers as before: one branch, one fix session.
//   - Turned off since, or its settings row gone, the row ends for good on
//     its first attempt: no code-host call, no branch, no session, the
//     finding open, the claim released, one skip record naming the fix
//     branch. Turning the toggle back on afterwards revives nothing.
//   - A read that fails is neither answer: nothing starts, the claim stays,
//     the attempt counts as failed and the row stays pending, so the
//     outbox retries it; the retry, once the read succeeds, delivers.
//   - A skip record that cannot be written is no skip: the claim stays, the
//     row stays pending with a failed attempt, and the retry, once the
//     write succeeds, skips it.
func TestSentinelAutoFix_ToggleReadAgainAtDelivery(t *testing.T) {
	turnOff := func(ctx context.Context, t *testing.T, f *sentinelAutoFixFreezeFixture) {
		f.setAutoFix(ctx, t, false)
	}
	tests := []struct {
		name string
		// arrange changes the repository's settings after the enqueue, and
		// returns what undoes a fault it injects (nil when none).
		arrange func(ctx context.Context, t *testing.T, f *sentinelAutoFixFreezeFixture) (lift func())
		// readFails delivers through a notifier whose settings read fails.
		readFails bool
		// wantFirst is what the first tick leaves: "spawned", "skipped" or
		// "retry" (pending after one failed attempt); wantLastError, for
		// "retry", a part of its last_error.
		wantFirst     string
		wantLastError string
	}{
		{
			name:      "toggle still on",
			arrange:   func(context.Context, *testing.T, *sentinelAutoFixFreezeFixture) func() { return nil },
			wantFirst: "spawned",
		},
		{
			name: "toggle turned off after the enqueue",
			arrange: func(ctx context.Context, t *testing.T, f *sentinelAutoFixFreezeFixture) func() {
				turnOff(ctx, t, f)
				return nil
			},
			wantFirst: "skipped",
		},
		{
			name: "settings row gone",
			arrange: func(ctx context.Context, t *testing.T, f *sentinelAutoFixFreezeFixture) func() {
				if _, err := f.pool.Exec(ctx, `DELETE FROM repo_settings WHERE repo_full_name = $1`, f.repoFullName); err != nil {
					t.Fatalf("delete the settings row: %v", err)
				}
				return nil
			},
			wantFirst: "skipped",
		},
		{
			name:          "settings read fails",
			arrange:       func(context.Context, *testing.T, *sentinelAutoFixFreezeFixture) func() { return nil },
			readFails:     true,
			wantFirst:     "retry",
			wantLastError: "read repo settings",
		},
		{
			name: "skip record cannot be written",
			arrange: func(ctx context.Context, t *testing.T, f *sentinelAutoFixFreezeFixture) func() {
				turnOff(ctx, t, f)
				return failSkipAudits(ctx, t, f.pool)
			},
			wantFirst:     "retry",
			wantLastError: "record the skipped fix in the audit log",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newSentinelAutoFixFreezeFixture(ctx, t)
			lift := tc.arrange(ctx, t, f)

			builder := f.builder
			if tc.readFails {
				builder = f.builderReading(brokenRepoSettings(ctx, t, f.pool))
			}
			if err := builder.PumpOnce(ctx); err != nil {
				t.Fatalf("PumpOnce: %v", err)
			}

			switch tc.wantFirst {
			case "retry":
				row := f.outboxRow(ctx, t)
				if row.Status != sqlcgen.OutboxStatusPending || row.Attempts != 1 {
					t.Fatalf("row status %s, attempts %d; want pending after one failed attempt, due for a retry", row.Status, row.Attempts)
				}
				if row.LastError == nil || !strings.Contains(*row.LastError, tc.wantLastError) {
					t.Errorf("last_error = %v, want it to name %q", row.LastError, tc.wantLastError)
				}
				f.assertNothingStarted(ctx, t, false)
				if got := f.anySkipRecords(ctx, t); got != 0 {
					t.Errorf("skip audit rows = %d, want 0: nothing was skipped yet", got)
				}

				if lift != nil {
					lift()
				}
				makeDue(t, f.pool, f.row.ID)
				if err := f.builder.PumpOnce(ctx); err != nil {
					t.Fatalf("retry PumpOnce: %v", err)
				}
				if tc.readFails {
					f.assertSpawnedOnce(ctx, t, 2)
				} else {
					f.assertSkipped(ctx, t, 2)
				}
			case "skipped":
				f.assertSkipped(ctx, t, 1)

				f.setAutoFix(ctx, t, true)
				makeDue(t, f.pool, f.row.ID)
				if err := f.builder.PumpOnce(ctx); err != nil {
					t.Fatalf("PumpOnce after the toggle is back on: %v", err)
				}
				f.assertSkipped(ctx, t, 1)
			default:
				f.assertSpawnedOnce(ctx, t, 1)
			}
		})
	}
}

// TestSentinelAutoFix_ClaimedFix_IgnoresToggle: a second delivery for a
// claim whose fix session already runs -- a later verdict's -- is not
// skipped when the repository has turned the auto-fix off since: it
// starts nothing new, and records the running session on its own findings
// (fix_pending), so a person cannot apply the suggestion by hand while
// the fix session works on the same pull request (§17.3).
func TestSentinelAutoFix_ClaimedFix_IgnoresToggle(t *testing.T) {
	ctx := context.Background()
	f := newSentinelAutoFixFreezeFixture(ctx, t)
	if err := f.builder.PumpOnce(ctx); err != nil {
		t.Fatalf("first PumpOnce: %v", err)
	}
	f.assertSpawnedOnce(ctx, t, 1)
	claim, err := f.sentinelFixes.GetByID(ctx, f.fix.ID)
	if err != nil {
		t.Fatalf("get sentinel_fixes: %v", err)
	}

	const secondHash = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
	second := f.enqueueForFinding(ctx, t, secondHash)
	f.setAutoFix(ctx, t, false)
	if err := f.builder.PumpOnce(ctx); err != nil {
		t.Fatalf("second PumpOnce: %v", err)
	}

	row, err := narvipg.NewOutboxStore(f.pool, false).Get(ctx, second.ID)
	if err != nil {
		t.Fatalf("get the second row: %v", err)
	}
	if row.Status != sqlcgen.OutboxStatusDelivered {
		t.Fatalf("second row status %s, want delivered", row.Status)
	}
	finding := f.findingOf(ctx, t, secondHash)
	if finding.Status != "fix_pending" || finding.FixChildSessionID != claim.FixChildSessionID {
		t.Errorf("second finding = (status %q, child %v), want fix_pending under the running fix session %v", finding.Status, finding.FixChildSessionID, claim.FixChildSessionID)
	}
	if got := f.anySkipRecords(ctx, t); got != 0 {
		t.Errorf("skip audit rows = %d, want 0", got)
	}
	if got := f.sourceControl.createBranchCallCount(); got != 1 {
		t.Errorf("CreateBranch calls = %d, want still 1", got)
	}
	if got := f.fixSessions(ctx, t); got != 1 {
		t.Errorf("fix sessions = %d, want still 1", got)
	}
	if after, err := f.sentinelFixes.GetByID(ctx, f.fix.ID); err != nil || after.FixChildSessionID != claim.FixChildSessionID {
		t.Errorf("claim after = (child %v, err %v), want it kept with its child", after.FixChildSessionID, err)
	}
}

// TestSentinelAutoFix_SkipReleasesClaim: two deliveries wait on one
// unspawned claim when the repository turns the auto-fix off, each naming
// its own finding. The first skips and releases the claim; the second
// finds it gone and ends too. Each leaves its own skip record naming its
// own finding: the first's reason is the toggle, with the claim released;
// the second's, the claim released earlier. Neither starts anything, and
// both findings stay open. A later verdict claims afresh.
func TestSentinelAutoFix_SkipReleasesClaim(t *testing.T) {
	ctx := context.Background()
	f := newSentinelAutoFixFreezeFixture(ctx, t)
	const secondHash = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
	second := f.enqueueForFinding(ctx, t, secondHash)
	f.setAutoFix(ctx, t, false)

	if err := f.builder.PumpOnce(ctx); err != nil {
		t.Fatalf("PumpOnce: %v", err)
	}
	f.assertSkipped(ctx, t, 1)
	row, err := narvipg.NewOutboxStore(f.pool, false).Get(ctx, second.ID)
	if err != nil {
		t.Fatalf("get the second row: %v", err)
	}
	if row.Status != sqlcgen.OutboxStatusDelivered || row.Attempts != 1 {
		t.Errorf("second row = (status %s, attempts %d), want delivered on its first attempt: its claim is gone for good", row.Status, row.Attempts)
	}
	if got := f.findingOf(ctx, t, secondHash).Status; got != "open" {
		t.Errorf("second finding status = %q, want open", got)
	}
	assertSkipRecords(t, f.skipRecordsByFinding(ctx, t), map[string]skipRecord{
		f.identityHash: {reason: "sentinel_autofix_disabled", claim: "released"},
		secondHash:     {reason: "claim_released_earlier", claim: "released_earlier"},
	})

	var origin pgtype.UUID
	if err := origin.Scan(f.payload.OriginReviewSessionID); err != nil {
		t.Fatalf("origin session id: %v", err)
	}
	again, err := f.sentinelFixes.Claim(ctx, f.repoFullName, 91, origin, "feature-fix-me")
	if err != nil {
		t.Fatalf("claim afresh: %v", err)
	}
	if again.ID == f.fix.ID || again.Status != "pending" || again.FixChildSessionID.Valid {
		t.Errorf("fresh claim = (id %v, status %q, child %v), want a new pending claim with no child", again.ID, again.Status, again.FixChildSessionID.Valid)
	}
}

// assertSkipRecords checks the skip records, keyed by the finding each
// names, are exactly want: one per finding, each with its reason and what
// it says became of the claim.
func assertSkipRecords(t *testing.T, got, want map[string]skipRecord) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("skip records = %+v, want one per finding: %+v", got, want)
	}
	for hash, w := range want {
		g, ok := got[hash]
		if !ok {
			t.Errorf("no skip record names finding %s", hash)
			continue
		}
		if g.reason != w.reason || g.claim != w.claim {
			t.Errorf("skip record for finding %s = (reason %q, claim %q), want (reason %q, claim %q)", hash, g.reason, g.claim, w.reason, w.claim)
		}
	}
}

// TestSentinelAutoFix_ConcurrentDeliveries_EachRecordsWhatBecameOfTheClaim:
// two deliveries for one unspawned claim run at once, on two replicas,
// and the second reads the claim before the first's transaction commits.
// The first is held mid-transaction -- by a trigger that waits on an
// advisory lock the test holds -- until the second waits on its lock. The
// second's skip then finds nothing to release, and its record says why,
// truly:
//   - the first skipped too, and released the claim: released_earlier;
//   - the first spawned a fix under the claim (the toggle went off after it
//     read it): kept, and the fix session runs.
func TestSentinelAutoFix_ConcurrentDeliveries_EachRecordsWhatBecameOfTheClaim(t *testing.T) {
	const secondHash = "b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4"
	const gateKey = 40717
	tests := []struct {
		name string
		// firstReadsToggleOn turns the toggle off only once the first
		// delivery is held, after it read the toggle on.
		firstReadsToggleOn bool
		// gate holds the first delivery's transaction: a trigger, on table,
		// for rows matching when, waiting on the test's advisory lock.
		gateTable, gateWhen string
		wantRecords         func(firstHash string) map[string]skipRecord
		wantFixSessions     int
	}{
		{
			name:      "the first released the claim",
			gateTable: "audit_log",
			gateWhen:  "NEW.action = 'sentinel_fix.spawn_skipped' AND NEW.detail_json::text NOT LIKE '%" + secondHash + "%'",
			wantRecords: func(firstHash string) map[string]skipRecord {
				return map[string]skipRecord{
					firstHash:  {reason: "sentinel_autofix_disabled", claim: "released"},
					secondHash: {reason: "sentinel_autofix_disabled", claim: "released_earlier"},
				}
			},
		},
		{
			name:               "the first spawned under the claim",
			firstReadsToggleOn: true,
			gateTable:          "sessions",
			gateWhen:           "NEW.provenance_tag = 'sentinel_auto_fix'",
			wantRecords: func(string) map[string]skipRecord {
				return map[string]skipRecord{
					secondHash: {reason: "sentinel_autofix_disabled", claim: "kept"},
				}
			},
			wantFixSessions: 1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newSentinelAutoFixFreezeFixture(ctx, t)
			second := f.enqueueForFinding(ctx, t, secondHash)
			if !tc.firstReadsToggleOn {
				f.setAutoFix(ctx, t, false)
			}

			// The test's own connection, outside the pool the deliveries
			// share: it holds the gate's lock and watches the waits.
			conn, err := pgx.Connect(ctx, sharedConnStr)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(func() { _ = conn.Close(context.Background()) })
			for _, stmt := range []string{
				`CREATE OR REPLACE FUNCTION sentinel_autofix_test_gate() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_advisory_xact_lock(40717); RETURN NEW; END $$`,
				`CREATE TRIGGER sentinel_autofix_test_gate BEFORE INSERT ON ` + tc.gateTable + ` FOR EACH ROW WHEN (` + tc.gateWhen + `) EXECUTE FUNCTION sentinel_autofix_test_gate()`,
			} {
				if _, err := conn.Exec(ctx, stmt); err != nil {
					t.Fatalf("install the gate: %v", err)
				}
			}
			t.Cleanup(func() {
				_, _ = f.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS sentinel_autofix_test_gate ON `+tc.gateTable)
				_, _ = f.pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS sentinel_autofix_test_gate()`)
			})
			if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, gateKey); err != nil {
				t.Fatalf("hold the gate: %v", err)
			}
			gateOpen := false
			openGate := func() {
				if !gateOpen {
					gateOpen = true
					if _, err := conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, gateKey); err != nil {
						t.Errorf("open the gate: %v", err)
					}
				}
			}
			t.Cleanup(openGate)

			deliverCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			g, gctx := errgroup.WithContext(deliverCtx)
			deliver := func(payload []byte) func() error {
				return func() error {
					return f.notifier.Deliver(gctx, ports.Notification{Kind: ports.NotificationKindSentinelAutoFix, Payload: payload})
				}
			}
			g.Go(deliver(f.row.Payload))
			waitForWaiters(ctx, t, conn, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted`, "the first delivery to wait at the gate")
			if tc.firstReadsToggleOn {
				f.setAutoFix(ctx, t, false)
			}
			g.Go(deliver(second.Payload))
			waitForWaiters(ctx, t, conn, `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE '%DELETE FROM sentinel_fixes%'`, "the second delivery's release to wait on the first's lock")
			openGate()
			if err := g.Wait(); err != nil {
				t.Fatalf("Deliver: %v", err)
			}

			assertSkipRecords(t, f.skipRecordsByFinding(ctx, t), tc.wantRecords(f.identityHash))
			if got := f.fixSessions(ctx, t); got != tc.wantFixSessions {
				t.Errorf("fix sessions = %d, want %d", got, tc.wantFixSessions)
			}
			if got := f.findingOf(ctx, t, secondHash).Status; got != "open" {
				t.Errorf("second finding status = %q, want open: its delivery spawned nothing", got)
			}
		})
	}
}

// waitForWaiters polls query, a count, on conn until it is positive.
func waitForWaiters(ctx context.Context, t *testing.T, conn *pgx.Conn, query, what string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var n int
		if err := conn.QueryRow(ctx, query).Scan(&n); err != nil {
			t.Fatalf("waiting for %s: %v", what, err)
		}
		if n > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestSentinelAutoFix_SkipAfterAFailedAttempt_NamesTheBranchItLeft: an
// attempt creates the fix branch, then fails before its session exists
// (here, the session insert), so the outbox retries it. By the retry the
// repository has turned the auto-fix off, and the retry skips: it creates
// nothing more, and its skip record names the branch the failed attempt
// left in the repository, which nothing deletes.
func TestSentinelAutoFix_SkipAfterAFailedAttempt_NamesTheBranchItLeft(t *testing.T) {
	ctx := context.Background()
	f := newSentinelAutoFixFreezeFixture(ctx, t)
	for _, stmt := range []string{
		`CREATE OR REPLACE FUNCTION sentinel_autofix_test_fail_spawn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected spawn failure'; END $$`,
		`CREATE TRIGGER sentinel_autofix_test_fail_spawn BEFORE INSERT ON sessions FOR EACH ROW WHEN (NEW.provenance_tag = 'sentinel_auto_fix') EXECUTE FUNCTION sentinel_autofix_test_fail_spawn()`,
	} {
		if _, err := f.pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("inject the spawn failure: %v", err)
		}
	}
	lift := func() {
		_, _ = f.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS sentinel_autofix_test_fail_spawn ON sessions`)
		_, _ = f.pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS sentinel_autofix_test_fail_spawn()`)
	}
	t.Cleanup(lift)

	if err := f.builder.PumpOnce(ctx); err != nil {
		t.Fatalf("first PumpOnce: %v", err)
	}
	if row := f.outboxRow(ctx, t); row.Status != sqlcgen.OutboxStatusPending || row.Attempts != 1 {
		t.Fatalf("row after the failed attempt = (status %s, attempts %d), want pending after one failed attempt", row.Status, row.Attempts)
	}
	if got := f.sourceControl.createBranchCallCount(); got != 1 {
		t.Fatalf("CreateBranch calls after the failed attempt = %d, want 1", got)
	}
	left := f.sourceControl.lastCreateBranchSpec().Branch

	lift()
	f.setAutoFix(ctx, t, false)
	makeDue(t, f.pool, f.row.ID)
	if err := f.builder.PumpOnce(ctx); err != nil {
		t.Fatalf("retry PumpOnce: %v", err)
	}
	if row := f.outboxRow(ctx, t); row.Status != sqlcgen.OutboxStatusDelivered || row.Attempts != 2 {
		t.Errorf("row after the retry = (status %s, attempts %d), want delivered on its second attempt", row.Status, row.Attempts)
	}
	if got := f.sourceControl.createBranchCallCount(); got != 1 {
		t.Errorf("CreateBranch calls after the retry = %d, want still 1", got)
	}
	if got := f.fixSessions(ctx, t); got != 0 {
		t.Errorf("fix sessions = %d, want 0", got)
	}
	if left != "narvi/sentinel-fix/"+f.fix.ID.String() {
		t.Errorf("the failed attempt's branch = %q, want the claim's deterministic fix branch", left)
	}
	if got := f.skipRecords(ctx, t); got != 1 {
		t.Errorf("skip audit rows naming %q = %d, want 1", left, got)
	}
	if got := f.findingStatus(ctx, t); got != "open" {
		t.Errorf("finding status = %q, want open", got)
	}
}

// TestSentinelFixStore_ReleaseUnspawned_OnlyAPendingClaimWithNoChild: the
// skip releases a claim only while nothing was spawned under it, so a
// claim a concurrent delivery spawned under, or one further along, is
// never released.
func TestSentinelFixStore_ReleaseUnspawned_OnlyAPendingClaimWithNoChild(t *testing.T) {
	tests := []struct {
		name string
		// advance moves the claim along before the release.
		advance      func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, fixes *narvipg.SentinelFixStore, claim sqlcgen.SentinelFix, child pgtype.UUID)
		wantReleased int64
	}{
		{
			name: "pending, no child",
			advance: func(context.Context, *testing.T, *pgxpool.Pool, *narvipg.SentinelFixStore, sqlcgen.SentinelFix, pgtype.UUID) {
			},
			wantReleased: 1,
		},
		{
			name: "spawned",
			advance: func(ctx context.Context, t *testing.T, _ *pgxpool.Pool, fixes *narvipg.SentinelFixStore, claim sqlcgen.SentinelFix, child pgtype.UUID) {
				if _, err := fixes.UpdateChildSession(ctx, claim.ID, child); err != nil {
					t.Fatalf("record the child: %v", err)
				}
			},
		},
		{
			name: "fix open, its child session since deleted",
			advance: func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, fixes *narvipg.SentinelFixStore, claim sqlcgen.SentinelFix, child pgtype.UUID) {
				if _, err := fixes.UpdateChildSession(ctx, claim.ID, child); err != nil {
					t.Fatalf("record the child: %v", err)
				}
				if _, err := fixes.UpdateOpened(ctx, claim.ID, 501); err != nil {
					t.Fatalf("record the fix pull request: %v", err)
				}
				// ON DELETE SET NULL clears the claim's child: only its
				// status still says the fix went ahead.
				if _, err := pool.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, child); err != nil {
					t.Fatalf("delete the child session: %v", err)
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			sessions := narvipg.NewSessionStore(pool)
			fixes := narvipg.NewSentinelFixStore(pool)
			origin, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub})
			if err != nil {
				t.Fatalf("create origin session: %v", err)
			}
			child, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub})
			if err != nil {
				t.Fatalf("create child session: %v", err)
			}
			claim, err := fixes.Claim(ctx, "acme/release-guard-repo", 33, origin.ID, "feature-x")
			if err != nil {
				t.Fatalf("claim: %v", err)
			}
			tc.advance(ctx, t, pool, fixes, claim, child.ID)

			released, err := fixes.ReleaseUnspawned(ctx, claim.ID)
			if err != nil {
				t.Fatalf("ReleaseUnspawned: %v", err)
			}
			if released != tc.wantReleased {
				t.Errorf("released = %d, want %d", released, tc.wantReleased)
			}
			_, err = fixes.GetByID(ctx, claim.ID)
			if gone := errors.Is(err, pgx.ErrNoRows); gone != (tc.wantReleased == 1) {
				t.Errorf("claim gone = %v (err %v), want %v", gone, err, tc.wantReleased == 1)
			}
		})
	}
}
