//go:build integration

// Integration tests for internal/app/automerge.Worker (§21.2
// stage 2) against a real Postgres instance.
package automerge_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/automerge"
	"github.com/narvidev/narvi/internal/app/autonomy"
	"github.com/narvidev/narvi/internal/app/decisioninbox"
	"github.com/narvidev/narvi/internal/app/guardcount"
	appplatformswitch "github.com/narvidev/narvi/internal/app/platformswitch"
	"github.com/narvidev/narvi/internal/app/ports"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
	"github.com/narvidev/narvi/internal/platform"
)

// testEligibleBaseRef/testEligibleBaseSHA (§21.1's amendment) mirror
// internal/app/decisioninbox's own identical shared fixture pair
// (aggregate_integration_test.go) -- every "eligible" ports.OpenPR
// fixture in this file sets BOTH on the live PR AND seedEligiblePR below
// stamps them onto the seeded verdict's own recorded context, so
// internal/domain/autoapproval.ComputeEligible's new context-freshness
// check passes for the same reason head_sha already has to match.
const (
	testEligibleBaseRef = "main"
	testEligibleBaseSHA = "sha-eligible-base"
)

// fakeAutoMergeSourceControl is a minimal, test-only ports.SourceControl
// -- only GetOpenPR/MergePR are ever exercised by internal/app/automerge,
// mirroring internal/app/decisioninbox's own fakeDecisionInboxSourceControl
// precedent (unimplemented methods return a clear error, never called by
// this package's own code paths).
type fakeAutoMergeSourceControl struct {
	mu sync.Mutex

	prsByKey      map[string]ports.OpenPR // "owner/repo#number"
	getErr        error
	getOpenPRHits int

	// getOpenPRBlockUntilCtxDone (H3, fifth adversarial-review round),
	// when true, makes GetOpenPR wait for ITS OWN ctx to report Done
	// before returning a perfectly ordinary (pr, ok, nil) -- modeling one
	// specific way githubapi.Adapter.GetOpenPR's own real composite can
	// return a deadline-cut-short-but-nil-error result (see
	// internal/app/decisioninbox/revalidate.go's own doc comment on this,
	// not a restatement of it here). This is deliberately a SEPARATE
	// field from getErr above and from ctx.Err() being already expired at
	// entry (below): those two model "the call itself failed", this one
	// models "the call technically succeeded, but too late".
	getOpenPRBlockUntilCtxDone bool

	// getOpenPRBranch (I2, sixth adversarial-review round), guarded by
	// f.mu like every other field above, records which of GetOpenPR's own
	// return paths actually executed on its one real call -- see that
	// method's own doc comment for why a test cannot safely infer this
	// from mergeCallCount/getOpenPRCallCount alone.
	getOpenPRBranch string

	// resolveBranchSHA/resolveBranchSHAErr (finding F1 (§21.1's amendment)) back
	// ResolveBranchSHA below -- revalidateCore (shared by
	// RevalidateForAutoMerge, this package's own real caller) now
	// resolves the base branch's LIVE tip independently, rather than
	// trusting ports.OpenPR.BaseSHA (GitHub's own possibly-stale
	// `pull_request.base.sha` snapshot). Both zero (every EXISTING test
	// in this file, none of which sets them) falls back to scanning
	// prsByKey for one seeded PR reporting spec.Branch as its own
	// BaseRef, returning THAT PR's own BaseSHA -- so every fixture here,
	// which already seeds BaseRef/BaseSHA consistently (testEligibleBaseRef/
	// testEligibleBaseSHA), gets a live resolution "for free" with no
	// per-test literal changes needed.
	resolveBranchSHA    string
	resolveBranchSHAErr error

	// requiredChecksByBranch/requiredChecksErr/requiredChecksCalls back
	// ListRequiredChecks below (§21.2's "CI green means the required
	// checks"): a branch absent from the map -- the nil map included, as in
	// every test that never sets it -- requires nothing, so those tests
	// read exactly as before required checks existed.
	requiredChecksByBranch map[string][]ports.RequiredCheck
	requiredChecksErr      error
	requiredChecksCalls    []ports.ListRequiredChecksSpec

	// appIDsBySlug/resolveAppIDCalls back ResolveAppID below: a slug absent
	// from the map names no App (ErrAppNotFound); resolveAppIDErr, when
	// set, fails every read.
	appIDsBySlug      map[string]int64
	resolveAppIDErr   error
	resolveAppIDCalls []ports.ResolveAppIDSpec

	mergeCalls     []ports.MergePRSpec
	mergeSHA       string
	mergeErr       error
	mergeErrByRepo map[string]error // "owner/repo" -> error, takes priority over mergeErr (see MergePR's own doc comment)

	// mergeRendezvous, when non-nil, is waited on INSIDE MergePR, AFTER
	// releasing f.mu -- models "blocks on a real GitHub round trip"
	// (docs/TECHNICAL_PLAN.md §17's own adversarial review, blocker #1)
	// so a test driving several armed repos through ONE PumpOnce tick can
	// force their own concurrent goroutines (worker.go's own errgroup
	// fan-out) to all clear their own authGuard.allow() check BEFORE any
	// one of them reports its own outcome -- exactly the interleaving the
	// review's own diagnosis names, and the ONE thing a zero-latency fake
	// can never reproduce (the review's own counterfactual: "with latency
	// removed from the fake... only one failure is recorded").
	//
	// A DETERMINISTIC rendezvous (below), not a sleep long enough to
	// "usually" win the race: this Step's own first version used a plain
	// time.Sleep, which was long enough locally but not on a loaded CI
	// runner, where one goroutine legitimately started late enough to
	// miss the window -- correct behavior (the guard blocking a late
	// arrival), misread by the test's own then-assertion as a bug. A
	// barrier that blocks every caller until ALL of them have arrived
	// removes that scheduling dependency entirely: either every
	// concurrent call is genuinely in flight together by construction, or
	// the barrier's own timeout fails the test loudly instead of hanging.
	mergeRendezvous *rendezvousBarrier

	// onGetOpenPR, when set, runs inside every GetOpenPR call, outside
	// f.mu, before it answers -- a write committed while the worker's live
	// re-validation is in flight (freeze_integration_test.go commits the
	// autonomy freeze there).
	onGetOpenPR func()
}

var _ ports.SourceControl = (*fakeAutoMergeSourceControl)(nil)

// rendezvousBarrier blocks every Wait call until n callers have all
// arrived, then releases them all together -- so a test can force N
// goroutines to be genuinely concurrent at one specific point, rather
// than hoping a sleep duration happens to outlast whatever scheduling
// noise a real CI runner introduces. timeout is a safety valve: if fewer
// than n callers ever arrive (e.g. a regression elsewhere makes one of
// them return early, before ever reaching Wait), every already-arrived
// caller is released once timeout elapses rather than hanging forever --
// the caller of Wait is expected to fail the test if that happens
// (mergeRendezvousTimedOut below).
type rendezvousBarrier struct {
	mu         sync.Mutex
	n          int
	arrived    int
	timeout    time.Duration
	release    chan struct{}
	hitTimeout bool
}

func newRendezvousBarrier(n int, timeout time.Duration) *rendezvousBarrier {
	return &rendezvousBarrier{n: n, timeout: timeout, release: make(chan struct{})}
}

// Wait blocks the calling goroutine until every one of b.n expected
// callers has itself called Wait, then returns for all of them at once.
func (b *rendezvousBarrier) Wait() {
	b.mu.Lock()
	b.arrived++
	release := b.release
	last := b.arrived >= b.n
	b.mu.Unlock()

	if last {
		close(release)
		return
	}

	select {
	case <-release:
	case <-time.After(b.timeout):
		b.mu.Lock()
		b.hitTimeout = true
		b.mu.Unlock()
	}
}

// timedOut reports whether ANY Wait call on this barrier ever hit its
// own timeout instead of a genuine rendezvous -- a test calling this
// after driving a tick to completion can fail loudly on it, rather than
// silently accepting a degraded (non-concurrent) run as if it had
// exercised the same thing a real rendezvous would have.
func (b *rendezvousBarrier) timedOut() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.hitTimeout
}

// GetOpenPR honors ctx (H5, fifth adversarial-review round -- a verifier
// deleted revalidate.go's own context.WithTimeout wrap around this call
// and ran the whole automerge integration suite green, since nothing here
// could observe the missing wrap; this previously ignored ctx entirely,
// the blank identifier in its own prior signature). ctx.Err() is checked
// FIRST, before either configured return -- mirrors internal/app/
// decisioninbox's own fakeDecisionInboxSourceControl.IsAncestor/
// ResolveBranchSHA precedent (aggregate_integration_test.go): a caller
// context.WithTimeout'd with a non-positive duration is already expired
// the instant it is constructed, so THIS MECHANISM makes a zero/missing
// timeout on the real call site detectable, no sleep/wall-clock
// dependency needed.
// GetOpenPR's own return paths are recorded onto f.getOpenPRBranch as it
// takes them (I2, sixth adversarial-review round) -- see
// getOpenPRBranchTaken's own doc comment for why a test needs this rather
// than inferring which path ran from the outcome alone.
func (f *fakeAutoMergeSourceControl) GetOpenPR(ctx context.Context, owner, repo string, number int, _ string) (ports.OpenPR, bool, error) {
	f.mu.Lock()
	f.getOpenPRHits++
	getErr := f.getErr
	blockUntilCtxDone := f.getOpenPRBlockUntilCtxDone
	key := owner + "/" + repo + "#" + itoa(number)
	pr, ok := f.prsByKey[key]
	onGetOpenPR := f.onGetOpenPR
	f.mu.Unlock()

	if onGetOpenPR != nil {
		onGetOpenPR()
	}

	if err := ctx.Err(); err != nil {
		f.setGetOpenPRBranch("ctx_err_at_entry")
		return ports.OpenPR{}, false, err
	}
	branch := "immediate"
	if blockUntilCtxDone {
		// H3: waits for ctx's own deadline to fire and THEN returns a
		// perfectly ordinary result -- reproducing "the call technically
		// succeeded, but too late", the exact shape a deadline firing
		// partway through GetOpenPR's real five-call composite produces
		// (see this field's own doc comment above) -- distinct from the
		// ctx.Err() branch immediately above, which models a caller-side
		// ctx already expired before GetOpenPR was ever entered.
		//
		// The time.After safety valve is deliberately NOT ctx-derived: if
		// a future regression ever deletes the real call site's own
		// context.WithTimeout wrap entirely (rather than merely mishandling
		// it), ctx here degrades to the test's own never-expiring
		// context.Background(), and <-ctx.Done() alone would hang this
		// goroutine forever -- turning a real regression into a wedged
		// test run instead of a clean, fast failure. Mirrors
		// rendezvousBarrier's own identical "a safety valve so a broken
		// wait fails loudly instead of hanging forever" reasoning (this
		// file's own doc comment, above). Which of the two fired is itself
		// part of the recorded branch below -- a test pinning the H3
		// scenario must see ctx_done, never safety_valve (that would mean
		// ctx never actually expired here at all).
		select {
		case <-ctx.Done():
			branch = "blocked_ctx_done"
		case <-time.After(5 * time.Second):
			branch = "blocked_safety_valve"
		}
	}
	if getErr != nil {
		f.setGetOpenPRBranch(branch + "_then_err")
		return ports.OpenPR{}, false, getErr
	}
	f.setGetOpenPRBranch(branch + "_then_ok")
	return pr, ok, nil
}

func (f *fakeAutoMergeSourceControl) getOpenPRCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.getOpenPRHits
}

func (f *fakeAutoMergeSourceControl) setGetOpenPRBranch(branch string) {
	f.mu.Lock()
	f.getOpenPRBranch = branch
	f.mu.Unlock()
}

// getOpenPRBranchTaken reports which of GetOpenPR's own return paths ran on
// its most recent call: "ctx_err_at_entry" (ctx already Done before
// GetOpenPR was ever entered -- H5/the zero-timeout test's own scenario),
// "immediate_then_ok"/"immediate_then_err" (blockUntilCtxDone unset,
// returned without waiting), or "blocked_ctx_done_then_ok"/
// "blocked_ctx_done_then_err"/"blocked_safety_valve_then_ok"/
// "blocked_safety_valve_then_err" (blockUntilCtxDone set -- see that
// field's own doc comment). A test asserting only mergeCallCount/
// getOpenPRCallCount cannot tell "ctx_err_at_entry" apart from
// "blocked_ctx_done_then_ok" -- both make a fully-eligible candidate fail
// to merge, but the FIRST exercises RevalidateForAutoMerge's own
// ordinary, already-covered `err != nil` propagation -- that check sits
// in RevalidateForAutoMerge, before revalidateCore is reached at all,
// since revalidateCore is handed an already-fetched target -- while the
// SECOND is the one
// path H3's own dedicated DeadlineExceeded check
// (internal/app/decisioninbox/revalidate.go) exists to catch: GetOpenPR
// returning err == nil after its deadline already fired. A test meant to
// pin the second must assert on this recording, not just the outcome,
// or a timing budget change (e.g. the 20ms this package's own mid-composite
// test configures) can silently swap it for the first while the test keeps
// passing.
func (f *fakeAutoMergeSourceControl) getOpenPRBranchTaken() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.getOpenPRBranch
}
func (f *fakeAutoMergeSourceControl) GetPRBody(context.Context, string, string, int, string) (string, bool, error) {
	return "", false, errors.New("fakeAutoMergeSourceControl: GetPRBody not implemented")
}
func (f *fakeAutoMergeSourceControl) UpdatePRBody(context.Context, ports.UpdatePRBodySpec) error {
	return errors.New("fakeAutoMergeSourceControl: UpdatePRBody not implemented")
}

func (f *fakeAutoMergeSourceControl) MergePR(_ context.Context, spec ports.MergePRSpec) (string, error) {
	f.mu.Lock()
	f.mergeCalls = append(f.mergeCalls, spec)
	// mergeErrByRepo (keyed "owner/repo") takes priority over the plain,
	// every-call mergeErr below -- needed by the two per-repository-scope
	// auth-dead-letter tests, which must fail ONE repo's own calls while
	// a genuinely unrelated, healthy repo's calls keep succeeding through
	// the SAME shared fake instance.
	var err error
	if f.mergeErrByRepo != nil {
		if e, ok := f.mergeErrByRepo[spec.Owner+"/"+spec.Repo]; ok {
			err = e
		}
	}
	if err == nil {
		err = f.mergeErr
	}
	sha := f.mergeSHA
	rendezvous := f.mergeRendezvous
	f.mu.Unlock()

	if rendezvous != nil {
		// Deliberately OUTSIDE f.mu -- every concurrent goroutine waits
		// here together, mirroring N real, independent outbound GitHub
		// calls in flight at once, never serialized by this fake's own
		// bookkeeping lock.
		rendezvous.Wait()
	}
	if err != nil {
		return "", err
	}
	return sha, nil
}

func (f *fakeAutoMergeSourceControl) mergeCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.mergeCalls)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	if neg {
		return "-" + string(digits)
	}
	return string(digits)
}

func (f *fakeAutoMergeSourceControl) CreatePR(context.Context, ports.CreatePRSpec) (ports.PRRef, error) {
	return ports.PRRef{}, errors.New("not implemented")
}
func (f *fakeAutoMergeSourceControl) ResolveBranchSHA(_ context.Context, spec ports.ResolveBranchSHASpec) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.resolveBranchSHAErr != nil {
		return "", "", f.resolveBranchSHAErr
	}
	if f.resolveBranchSHA != "" {
		return f.resolveBranchSHA, spec.Branch, nil
	}
	for _, pr := range f.prsByKey {
		if pr.BaseRef == spec.Branch {
			return pr.BaseSHA, spec.Branch, nil
		}
	}
	return "", "", fmt.Errorf("fakeAutoMergeSourceControl: ResolveBranchSHA: no seeded PR reports base ref %q", spec.Branch)
}

// IsAncestor (D3, second adversarial-review round) is never exercised by
// this file's own tests (no test here perturbs resolveBranchSHA away
// from a seeded PR's own matching BaseSHA) -- stubbed only for
// ports.SourceControl interface satisfaction.
func (f *fakeAutoMergeSourceControl) IsAncestor(context.Context, ports.IsAncestorSpec) (bool, error) {
	return false, nil
}
func (f *fakeAutoMergeSourceControl) ResolveContractsFingerprint(context.Context, ports.ResolveContractsFingerprintSpec) (string, bool, error) {
	return "", false, errors.New("not implemented")
}
func (f *fakeAutoMergeSourceControl) CheckRepoAccess(context.Context, ports.CheckRepoAccessSpec) (bool, error) {
	return false, errors.New("not implemented")
}

// RepoPermissions answers as this fake's CheckRepoAccess does, Pull only.
func (f *fakeAutoMergeSourceControl) RepoPermissions(ctx context.Context, spec ports.CheckRepoAccessSpec) (ports.RepoPermissions, error) {
	pull, err := f.CheckRepoAccess(ctx, spec)
	return ports.RepoPermissions{Pull: pull}, err
}
func (f *fakeAutoMergeSourceControl) GetFileContent(context.Context, ports.GetFileContentSpec) (string, string, bool, error) {
	return "", "", false, errors.New("not implemented")
}
func (f *fakeAutoMergeSourceControl) UpdateFileContent(context.Context, ports.UpdateFileContentSpec) (string, error) {
	return "", errors.New("not implemented")
}
func (f *fakeAutoMergeSourceControl) RegisterPRStack(context.Context, ports.RegisterPRStackSpec) error {
	return errors.New("not implemented")
}
func (f *fakeAutoMergeSourceControl) ListMergedBetween(context.Context, ports.ListMergedBetweenSpec) ([]ports.MergedPR, bool, error) {
	return nil, false, errors.New("not implemented")
}
func (f *fakeAutoMergeSourceControl) CreateBranch(context.Context, ports.CreateBranchSpec) error {
	return errors.New("not implemented")
}
func (f *fakeAutoMergeSourceControl) ListOpenPRsForUser(context.Context, ports.ListOpenPRsForUserSpec) ([]ports.OpenPR, bool, error) {
	return nil, false, errors.New("not implemented -- internal/app/automerge never calls this (see ports.SourceControl.GetOpenPR's own doc comment)")
}
func (f *fakeAutoMergeSourceControl) ResolveCodeOwners(context.Context, ports.ResolveCodeOwnersSpec) ([]ports.Owner, error) {
	return nil, errors.New("not implemented")
}

// ListRequiredChecks reports requiredChecksByBranch[spec.Branch], or
// requiredChecksErr, recording the call. Honors ctx first, like GetOpenPR.
func (f *fakeAutoMergeSourceControl) ListRequiredChecks(ctx context.Context, spec ports.ListRequiredChecksSpec) ([]ports.RequiredCheck, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requiredChecksCalls = append(f.requiredChecksCalls, spec)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.requiredChecksErr != nil {
		return nil, f.requiredChecksErr
	}
	return f.requiredChecksByBranch[spec.Branch], nil
}

// ResolveAppID reports appIDsBySlug[spec.Slug], ErrAppNotFound for a slug
// absent from it, recording the call. Honors ctx first, like
// ListRequiredChecks.
func (f *fakeAutoMergeSourceControl) ResolveAppID(ctx context.Context, spec ports.ResolveAppIDSpec) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolveAppIDCalls = append(f.resolveAppIDCalls, spec)
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if f.resolveAppIDErr != nil {
		return 0, f.resolveAppIDErr
	}
	id, ok := f.appIDsBySlug[spec.Slug]
	if !ok {
		return 0, fmt.Errorf("fakeAutoMergeSourceControl: slug %s: %w", spec.Slug, ports.ErrAppNotFound)
	}
	return id, nil
}

// automergeTestRig bundles every store internal/app/automerge.Worker
// needs, backed by ONE shared Postgres pool (sharedpool_integration_test.go).
type automergeTestRig struct {
	pool          *pgxpool.Pool
	repoSettings  *narvipg.RepoSettingsStore
	reviewVerdict appreviewverdict.Deps
	auditLog      *narvipg.AuditLogStore
	autonomy      *autonomy.Gate
	switches      *appplatformswitch.Reader
	// guardCount (§33.6) records the criteria each tick's re-validation
	// evaluated; nil, as by default, records nothing.
	guardCount *guardcount.Recorder
}

func newAutomergeTestRig(t *testing.T) *automergeTestRig {
	t.Helper()
	pool := newTestPool(t)
	gate, err := autonomy.NewGate(pool)
	if err != nil {
		t.Fatalf("autonomy.NewGate: %v", err)
	}
	switches, err := appplatformswitch.NewReader(pool)
	if err != nil {
		t.Fatalf("platformswitch.NewReader: %v", err)
	}
	return &automergeTestRig{
		pool:         pool,
		autonomy:     gate,
		switches:     switches,
		repoSettings: narvipg.NewRepoSettingsStore(pool),
		reviewVerdict: appreviewverdict.Deps{
			ReviewVerdicts:       narvipg.NewReviewVerdictStore(pool),
			RepoSettings:         narvipg.NewRepoSettingsStore(pool),
			ReviewFindings:       narvipg.NewReviewFindingStore(pool),
			AutoApprovalOutcomes: narvipg.NewAutoApprovalOutcomeStore(pool),
			// Acceptances (finding F4's own test, adversarial review)
			// backs the acceptance this rig's own worker-never-honors-it
			// test seeds -- wired here rather than left nil so
			// appreviewverdict.Accept has a real store to write to;
			// every OTHER existing test in this file never touches it.
			Acceptances: narvipg.NewReviewVerdictAcceptanceStore(pool),
			Timeouts:    platform.DefaultTimeouts(),
		},
		auditLog: narvipg.NewAuditLogStore(pool),
	}
}

func (rs *automergeTestRig) deps(sourceControl ports.SourceControl) automerge.Deps {
	outbound := platform.MustNewGitHubOutboundConfig("bot-token")
	return automerge.Deps{
		DecisionInbox: decisioninbox.Deps{
			// The same bot credential as Outbound below, as
			// controlplane/serve.go wires it (the inbox's read model reads
			// base branches' required checks with it; the worker reads them
			// with the bot token it merges with).
			GitHubOutbound: outbound,
			Plans:          narvipg.NewPlanStore(rs.pool),
			Sessions:       narvipg.NewSessionStore(rs.pool),
			Participants:   narvipg.NewParticipantStore(rs.pool),
			Automations:    narvipg.NewAutomationStore(rs.pool),
			Outbox:         narvipg.NewOutboxStore(rs.pool, false),
			ReviewFindings: narvipg.NewReviewFindingStore(rs.pool),
			SentinelFixes:  narvipg.NewSentinelFixStore(rs.pool),
			Artifacts:      narvipg.NewArtifactStore(rs.pool),
			Identities:     narvipg.NewIdentityStore(rs.pool),
			Timeouts:       platform.DefaultTimeouts(),
			ReviewVerdict:  rs.reviewVerdict,
			GuardCount:     rs.guardCount,
		},
		SourceControl: sourceControl,
		AuditLog:      rs.auditLog,
		Outbound:      outbound,
		Timeouts:      platform.DefaultTimeouts(),
		Autonomy:      rs.autonomy,
		Switches:      rs.switches,
	}
}

// newWorker builds a Worker from rig.deps(sourceControl), failing the
// test immediately on error -- automerge.New now constructs a real OTel
// counter (automerge_auth_dead_lettered_total, worker.go) at
// construction time and can fail, mirroring outboxworker.NewBuilder/
// imagebuild.NewBuilder's own identical "construction can fail" shape.
// Small helper so each of the tests below (which all previously called
// automerge.New directly, back when it could not fail) stays a one-line
// call.
func (rs *automergeTestRig) newWorker(t *testing.T, sourceControl ports.SourceControl) *automerge.Worker {
	t.Helper()
	worker, err := automerge.New(rs.deps(sourceControl))
	if err != nil {
		t.Fatalf("automerge.New: %v", err)
	}
	return worker
}

// seedEligiblePR seeds a fully platform-authored, eligible (Shippable=auto)
// PR at repoFullName#prNumber -- the fixture every test below starts
// from, mirroring internal/app/decisioninbox's own seedAutoApprovedVerdict
// precedent.
func (rs *automergeTestRig) seedEligiblePR(ctx context.Context, t *testing.T, repoFullName string, prNumber int32, headSHA string) (htmlURL string) {
	t.Helper()
	return rs.seedEligiblePRAtPolicy(ctx, t, repoFullName, prNumber, headSHA, autoapproval.CurrentPolicyVersion)
}

// seedEligiblePRAtPolicy is seedEligiblePR with the verdict's recorded
// policy version chosen by the caller.
func (rs *automergeTestRig) seedEligiblePRAtPolicy(ctx context.Context, t *testing.T, repoFullName string, prNumber int32, headSHA string, policyVersion int) (htmlURL string) {
	t.Helper()

	session, err := narvipg.NewSessionStore(rs.pool).Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub})
	if err != nil {
		t.Fatalf("create platform session: %v", err)
	}
	htmlURL = "https://github.com/" + repoFullName + "/pull/" + itoa(int(prNumber))
	if _, err := narvipg.NewArtifactStore(rs.pool).Create(ctx, sqlcgen.CreateArtifactParams{
		SessionID: session.ID, Type: sqlcgen.ArtifactTypePr, Url: htmlURL, Metadata: []byte("{}"),
	}); err != nil {
		t.Fatalf("create pr artifact: %v", err)
	}

	verdict := review.Verdict{
		RiskLevel:         review.RiskLevelLow,
		Premise:           review.PremiseStateOK,
		TestsCoverage:     review.TestsCoverageStateAdequate,
		DocsDrift:         review.DocsDriftStateNone,
		ProposedShippable: review.ProposedShippableAuto,
		FilesChanged:      3,
	}
	verdict.Shippable = review.ComputeShippable(verdict.RiskLevel, verdict.TestsCoverage, verdict.Premise, review.DescriptionAdequacyOK, review.CounterReviewDone, review.OpenFindings{Known: true}, review.ContestedPointsNone).Class()

	// §30.8: ListLatestAutoApprovedInRepo now excludes any verdict whose
	// own repo has not been promoted past the live_egress_promoted_at
	// fence -- this fixture means "a real, would-really-have-happened
	// candidate", so it promotes the repo first, exactly like a real
	// operator's own promotion gesture would before this repo could ever
	// have a real merge candidate.
	repoSettings := narvipg.NewRepoSettingsStore(rs.pool)
	if _, err := repoSettings.UpsertLiveEgressEnabled(ctx, repoFullName, true); err != nil {
		t.Fatalf("promote repo to live egress: %v", err)
	}
	verdictContext := reviewverdict.Context{BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, PolicyVersion: policyVersion}
	if _, err := appreviewverdict.Insert(ctx, rs.reviewVerdict.ReviewVerdicts, repoSettings, false, repoFullName, prNumber, headSHA, pgtype.UUID{}, verdict, reviewpost.Digest{Summary: "Test-seeded verdict."}, "", review.CounterReviewDone, reviewpost.FactCheckDone, 0, reviewpost.SecondFactCheck{}, nil, nil, "", false, verdictContext, pgtype.UUID{}, reviewverdict.CounterReviewRecord{}, appreviewverdict.Header{}, ""); err != nil {
		t.Fatalf("seed review_verdicts row: %v", err)
	}
	return htmlURL
}

// TestPumpOnce_OffByDefault_NoMerge is §21's own explicitly-pinned
// mutation test: "auto-merge-off-by-default". A repo with a genuinely
// eligible, auto-approved candidate PR on record, but NO repo_settings
// row at all (the table's own established "absence means every flag
// defaults to its own safe value" precedent, migrations/000044) must
// never be scanned for merge candidates, let alone merged -- arming
// requires an EXPLICIT admin UpsertAutoApprovalSettings(autoMergeEnabled=true)
// call, never an implicit default.
func TestPumpOnce_OffByDefault_NoMerge(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()
	const repoFullName = "acme/automerge-off-by-default"

	htmlURL := rig.seedEligiblePR(ctx, t, repoFullName, 1, "sha-1")

	sc := &fakeAutoMergeSourceControl{
		prsByKey: map[string]ports.OpenPR{
			"acme/automerge-off-by-default#1": {
				Owner: "acme", Repo: "automerge-off-by-default", Number: 1, HTMLURL: htmlURL,
				HeadSHA: "sha-1", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
			},
		},
		mergeSHA: "should-never-be-used",
	}
	worker := rig.newWorker(t, sc)

	if err := worker.PumpOnce(ctx, time.Now()); err != nil {
		t.Fatalf("PumpOnce() error = %v, want nil", err)
	}

	if got := sc.mergeCallCount(); got != 0 {
		t.Fatalf("MergePR call count = %d, want 0 (repo_settings.auto_merge_enabled defaults to false -- an unarmed repo must never be scanned for merge candidates at all)", got)
	}
}

// TestPumpOnce_ExplicitlyDisabled_NoMerge is OffByDefault's own sibling:
// an EXPLICIT auto_merge_enabled=false row (not merely a missing one)
// must ALSO never merge -- proving the gate reads the toggle's actual
// value, not just "row present or absent".
func TestPumpOnce_ExplicitlyDisabled_NoMerge(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()
	const repoFullName = "acme/automerge-explicitly-off"

	htmlURL := rig.seedEligiblePR(ctx, t, repoFullName, 2, "sha-2")
	if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, false); err != nil {
		t.Fatalf("upsert auto-approval settings: %v", err)
	}

	sc := &fakeAutoMergeSourceControl{
		prsByKey: map[string]ports.OpenPR{
			"acme/automerge-explicitly-off#2": {
				Owner: "acme", Repo: "automerge-explicitly-off", Number: 2, HTMLURL: htmlURL,
				HeadSHA: "sha-2", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
			},
		},
	}
	worker := rig.newWorker(t, sc)

	if err := worker.PumpOnce(ctx, time.Now()); err != nil {
		t.Fatalf("PumpOnce() error = %v, want nil", err)
	}
	if got := sc.mergeCallCount(); got != 0 {
		t.Fatalf("MergePR call count = %d, want 0 (auto_merge_enabled explicitly false)", got)
	}
}

// TestPumpOnce_Armed_MergesEligibleCandidate proves the POSITIVE case:
// once a repo is explicitly armed, a genuinely eligible candidate DOES
// merge, using the bot token (never a human's), and records a
// 'confirmed' contradiction-rate outcome.
func TestPumpOnce_Armed_MergesEligibleCandidate(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()
	const repoFullName = "acme/automerge-armed"

	htmlURL := rig.seedEligiblePR(ctx, t, repoFullName, 3, "sha-3")
	if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
		t.Fatalf("upsert auto-approval settings: %v", err)
	}

	sc := &fakeAutoMergeSourceControl{
		prsByKey: map[string]ports.OpenPR{
			"acme/automerge-armed#3": {
				Owner: "acme", Repo: "automerge-armed", Number: 3, HTMLURL: htmlURL,
				HeadSHA: "sha-3", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
			},
		},
		mergeSHA: "merged-commit-sha",
	}
	worker := rig.newWorker(t, sc)

	if err := worker.PumpOnce(ctx, time.Now()); err != nil {
		t.Fatalf("PumpOnce() error = %v, want nil", err)
	}

	if got := sc.mergeCallCount(); got != 1 {
		t.Fatalf("MergePR call count = %d, want 1", got)
	}
	if sc.mergeCalls[0].Token != "bot-token" {
		t.Errorf("MergePR token = %q, want the bot token (never a human actor's, since this is a machine-initiated merge)", sc.mergeCalls[0].Token)
	}
	if sc.mergeCalls[0].HeadSHA != "sha-3" {
		t.Errorf("MergePR HeadSHA = %q, want %q", sc.mergeCalls[0].HeadSHA, "sha-3")
	}

	total, contested, err := narvipg.NewAutoApprovalOutcomeStore(rig.pool).CountInWindow(ctx, repoFullName, pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true})
	if err != nil {
		t.Fatalf("count auto-approval outcomes: %v", err)
	}
	if total != 1 || contested != 0 {
		t.Errorf("outcome counts = (total=%d, contested=%d), want (1, 0) -- the merge must record a 'confirmed' outcome", total, contested)
	}
}

// TestPumpOnce_Armed_CoverageOnlyFindingsMerge proves the unattended path
// reads the same count as the inbox and the Merge click (§26.1): an armed
// repository's otherwise eligible candidate whose only open findings are
// coverage findings rated low -- one of them an unverified counter-review
// addition -- merges, since a test gap alone never holds a pull request;
// the same candidate with one coverage finding rated high, a defect
// labelled coverage, never merges.
func TestPumpOnce_Armed_CoverageOnlyFindingsMerge(t *testing.T) {
	for i, tc := range []struct {
		name       string
		severity   string
		wantMerges int
	}{
		{"rated low: merges", "low", 1},
		{"rated high: never merges", "high", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newAutomergeTestRig(t)
			ctx := context.Background()
			n := 5 + i
			repo := fmt.Sprintf("automerge-coverage-%d", n)
			repoFullName := "acme/" + repo
			head := fmt.Sprintf("sha-%d", n)

			htmlURL := rig.seedEligiblePR(ctx, t, repoFullName, int32(n), head)
			if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
				t.Fatalf("upsert auto-approval settings: %v", err)
			}
			coverage, source, check := "coverage", "counter_review", "not_found"
			for _, hash := range []string{"coverage-primary", "coverage-unverified"} {
				params := sqlcgen.UpsertReviewFindingParams{
					RepoFullName: repoFullName, PrNumber: int32(n), IdentityHash: hash, SentinelKind: &coverage,
					Severity: tc.severity, FilePath: "internal/foo_test.go", Description: "a coverage finding " + hash,
				}
				if hash == "coverage-unverified" {
					params.ReportedSource, params.AdditionCheck = &source, &check
				}
				if _, err := narvipg.NewReviewFindingStore(rig.pool).Upsert(ctx, params); err != nil {
					t.Fatalf("seed %s: %v", hash, err)
				}
			}

			sc := &fakeAutoMergeSourceControl{
				prsByKey: map[string]ports.OpenPR{
					fmt.Sprintf("%s#%d", repoFullName, n): {
						Owner: "acme", Repo: repo, Number: n, HTMLURL: htmlURL,
						HeadSHA: head, BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
					},
				},
				mergeSHA: "merged-commit-sha",
			}
			worker := rig.newWorker(t, sc)

			if err := worker.PumpOnce(ctx, time.Now()); err != nil {
				t.Fatalf("PumpOnce() error = %v, want nil", err)
			}
			if got := sc.mergeCallCount(); got != tc.wantMerges {
				t.Fatalf("MergePR call count = %d, want %d", got, tc.wantMerges)
			}
		})
	}
}

// TestPumpOnce_Armed_RubricRatedLowFindingsMerge proves the unattended
// path reads a low finding's standing as the inbox and the Merge click do
// (§26.1): an armed repository's otherwise eligible candidate whose only
// open findings are low ones rated under the severity rubric -- one of them
// an unverified counter-review addition -- merges; the same candidate when
// a rubric-rated publication once rated one of them higher (sticky), or
// when they were rated before the rubric, never merges.
func TestPumpOnce_Armed_RubricRatedLowFindingsMerge(t *testing.T) {
	for i, tc := range []struct {
		name           string
		rubric         int32
		rubricBlocking bool
		wantMerges     int
	}{
		{"rated low under the rubric: merges", 1, false, 1},
		{"once rated higher under the rubric: never merges", 1, true, 0},
		{"rated before the rubric: never merges", 0, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newAutomergeTestRig(t)
			ctx := context.Background()
			n := 8 + i
			repo := fmt.Sprintf("automerge-rubric-low-%d", n)
			repoFullName := "acme/" + repo
			head := fmt.Sprintf("sha-%d", n)

			htmlURL := rig.seedEligiblePR(ctx, t, repoFullName, int32(n), head)
			if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
				t.Fatalf("upsert auto-approval settings: %v", err)
			}
			source, check := "counter_review", "not_found"
			for _, hash := range []string{"low-primary", "low-unverified"} {
				params := sqlcgen.UpsertReviewFindingParams{
					RepoFullName: repoFullName, PrNumber: int32(n), IdentityHash: hash, Severity: "low",
					FilePath: "internal/foo.go", Description: "a low finding " + hash,
					SeverityRubric: tc.rubric, RubricBlocking: tc.rubricBlocking && hash == "low-primary",
				}
				if hash == "low-unverified" {
					params.ReportedSource, params.AdditionCheck = &source, &check
				}
				if _, err := narvipg.NewReviewFindingStore(rig.pool).Upsert(ctx, params); err != nil {
					t.Fatalf("seed %s: %v", hash, err)
				}
			}

			sc := &fakeAutoMergeSourceControl{
				prsByKey: map[string]ports.OpenPR{
					fmt.Sprintf("%s#%d", repoFullName, n): {
						Owner: "acme", Repo: repo, Number: n, HTMLURL: htmlURL,
						HeadSHA: head, BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
					},
				},
				mergeSHA: "merged-commit-sha",
			}
			worker := rig.newWorker(t, sc)

			if err := worker.PumpOnce(ctx, time.Now()); err != nil {
				t.Fatalf("PumpOnce() error = %v, want nil", err)
			}
			if got := sc.mergeCallCount(); got != tc.wantMerges {
				t.Fatalf("MergePR call count = %d, want %d", got, tc.wantMerges)
			}
		})
	}
}

// TestPumpOnce_Armed_CouldNotReadFindingNeverMerges is the worker half of
// the could-not-read exit criterion (§26.1): an armed repository's
// candidate never merges while a finding resting on a dependency's source
// the reviewer could not read is open -- a person decides it, and the
// worker never honours an acceptance. Whether a later verdict counted it
// (its class needs_human), or it was recorded after the auto verdict whose
// class the merge reads -- a late post of an older attempt, with or
// without that attempt's own needs_human verdict, which loses the latest
// read to the newer attempt's -- the live could_not_read_findings
// criterion holds it. The same candidate with no such finding merges.
func TestPumpOnce_Armed_CouldNotReadFindingNeverMerges(t *testing.T) {
	const (
		none = iota
		laterVerdictCountsIt
		lateNoVerdict
		lateOlderAttemptVerdict
	)
	for i, tc := range []struct {
		name       string
		shape      int
		wantMerges int
	}{
		{"its auto verdict alone: merges", none, 1},
		{"a later verdict counts the finding (needs_human): never merges", laterVerdictCountsIt, 0},
		{"recorded after the auto verdict, no verdict counting it: never merges", lateNoVerdict, 0},
		{"recorded after it with an older attempt's needs_human verdict, which loses the latest read: never merges", lateOlderAttemptVerdict, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newAutomergeTestRig(t)
			ctx := context.Background()
			n := 11 + i
			repo := fmt.Sprintf("automerge-could-not-read-%d", n)
			repoFullName := "acme/" + repo
			head := fmt.Sprintf("sha-%d", n)
			findings := narvipg.NewReviewFindingStore(rig.pool)
			seedFinding := func() {
				t.Helper()
				kind, reference := "dependency_source", "example.com/client@v1.4.0"
				if _, err := findings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
					RepoFullName: repoFullName, PrNumber: int32(n), IdentityHash: "could-not-read", Severity: "high",
					FilePath: "internal/client/client.go", Description: "The client retries a non-idempotent call.",
					CouldNotReadKind: &kind, CouldNotReadReference: &reference,
				}); err != nil {
					t.Fatalf("seed the finding: %v", err)
				}
			}
			// seedCountingVerdict records a verdict whose class counts the
			// finding, as the endpoint computes it from the tally.
			seedCountingVerdict := func() {
				t.Helper()
				rows, err := findings.ListAllForPR(ctx, repoFullName, int32(n))
				if err != nil {
					t.Fatalf("read the findings: %v", err)
				}
				tally := reviewpost.TallyOpenFindings(appreviewverdict.StoredFindingsFromRows(rows))
				assessment := review.ComputeShippable(review.RiskLevelLow, review.TestsCoverageStateAdequate, review.PremiseStateOK, review.DescriptionAdequacyOK, review.CounterReviewDone, tally.Open, review.ContestedPointsNone)
				if assessment.Class() != review.ShippableNeedsHuman || tally.Blocking() != 0 {
					t.Fatalf("class %q with %d blocking; want needs_human with none", assessment.Class(), tally.Blocking())
				}
				verdict := review.Verdict{
					RiskLevel: assessment.Risk(), ReportedRiskLevel: review.RiskLevelLow, Premise: review.PremiseStateOK,
					TestsCoverage: review.TestsCoverageStateAdequate, DocsDrift: review.DocsDriftStateNone,
					ProposedShippable: review.ProposedShippableAuto, FilesChanged: 3, Shippable: assessment.Class(),
				}
				verdictContext := reviewverdict.Context{BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, PolicyVersion: autoapproval.CurrentPolicyVersion}
				if _, err := appreviewverdict.Insert(ctx, rig.reviewVerdict.ReviewVerdicts, rig.repoSettings, false, repoFullName, int32(n), head, pgtype.UUID{}, verdict, reviewpost.Digest{Summary: "Test-seeded verdict."}, "", review.CounterReviewDone, reviewpost.FactCheckDone, 0, reviewpost.SecondFactCheck{}, nil, nil, "", false, verdictContext, pgtype.UUID{}, reviewverdict.CounterReviewRecord{}, appreviewverdict.Header{WhyLine: "Rests on a dependency's source.", Assessment: assessment}, ""); err != nil {
					t.Fatalf("seed the counting verdict: %v", err)
				}
			}

			// The older attempt's verdict is recorded before the auto one,
			// so the auto verdict wins the latest read, as a newer
			// attempt's does in the late-post race.
			if tc.shape == lateOlderAttemptVerdict {
				seedFinding()
				seedCountingVerdict()
			}
			htmlURL := rig.seedEligiblePR(ctx, t, repoFullName, int32(n), head)
			if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
				t.Fatalf("upsert auto-approval settings: %v", err)
			}
			switch tc.shape {
			case laterVerdictCountsIt:
				seedFinding()
				seedCountingVerdict()
			case lateNoVerdict:
				seedFinding()
			}
			if tc.shape == lateNoVerdict || tc.shape == lateOlderAttemptVerdict {
				latest, ok, err := appreviewverdict.GetLatest(ctx, rig.reviewVerdict, repoFullName, int32(n))
				if err != nil || !ok || latest.Verdict.Shippable != review.ShippableAuto {
					t.Fatalf("latest verdict = %+v (%v, %v), want the auto one", latest.Verdict, ok, err)
				}
			}

			sc := &fakeAutoMergeSourceControl{
				prsByKey: map[string]ports.OpenPR{
					fmt.Sprintf("%s#%d", repoFullName, n): {
						Owner: "acme", Repo: repo, Number: n, HTMLURL: htmlURL,
						HeadSHA: head, BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
					},
				},
				mergeSHA: "merged-commit-sha",
			}
			worker := rig.newWorker(t, sc)

			if err := worker.PumpOnce(ctx, time.Now()); err != nil {
				t.Fatalf("PumpOnce() error = %v, want nil", err)
			}
			if got := sc.mergeCallCount(); got != tc.wantMerges {
				t.Fatalf("MergePR call count = %d, want %d", got, tc.wantMerges)
			}
		})
	}
}

// TestPumpOnce_Armed_AcceptanceNeverHonored_DiffTooLarge_NeverMerges pins
// finding F4 (adversarial review) directly: the unattended auto-merge
// worker must NEVER consult review_verdict_acceptances at all, even for
// an otherwise-eligible (Shippable==auto) candidate PR whose diff exceeds
// this repo's own file-count threshold and whose OWN verdict has an
// applicable acceptance on file waiving exactly that refusal
// (autoapproval.ReasonDiffTooLarge -- the one waivable reason the
// worker's own Shippable==auto candidate-list filter does NOT already
// rule out, per ListLatestAutoApprovedInRepo's own doc comment: only
// ReasonNotShippableAuto is unreachable there). §21.1b's own acceptance
// is "a human chose to proceed despite it", authorising a human's NEXT
// Merge click -- not arming a background worker to act on that judgment
// indefinitely with nobody present. Deleting revalidateCore's own
// honorAcceptance gate (i.e. making RevalidateForAutoMerge pass
// honorAcceptance=true like RevalidateForMerge does) must make this test
// fail: the PR would then merge unattended and record a outcome, where
// this test asserts neither happens.
func TestPumpOnce_Armed_AcceptanceNeverHonored_DiffTooLarge_NeverMerges(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()
	const repoFullName = "acme/automerge-armed-diff-too-large"

	htmlURL := rig.seedEligiblePR(ctx, t, repoFullName, 4, "sha-4")
	if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
		t.Fatalf("upsert auto-approval settings: %v", err)
	}

	record, hasVerdict, err := appreviewverdict.GetLatest(ctx, rig.reviewVerdict, repoFullName, 4)
	if err != nil || !hasVerdict {
		t.Fatalf("GetLatest: hasVerdict=%v err=%v", hasVerdict, err)
	}
	var verdictID pgtype.UUID
	if err := verdictID.Scan(record.ID); err != nil {
		t.Fatalf("scan verdict id: %v", err)
	}
	admin, err := narvipg.NewUserStore(rig.pool).Create(ctx, sqlcgen.CreateUserParams{PrimaryEmail: "diff-too-large-admin@example.com", DisplayName: "Admin", Role: sqlcgen.UserRoleAdmin})
	if err != nil {
		t.Fatalf("create admin user: %v", err)
	}
	if _, _, err := appreviewverdict.Accept(ctx, rig.reviewVerdict.Acceptances, appreviewverdict.AcceptInput{
		RepoFullName:  repoFullName,
		PRNumber:      4,
		VerdictID:     verdictID,
		HeadSHA:       record.HeadSHA,
		Context:       record.Context,
		Reason:        string(autoapproval.ReasonDiffTooLarge),
		Justification: "Accepted despite the diff size -- a human's own next Merge click, never this worker.",
		AcceptedBy:    admin.ID,
	}); err != nil {
		t.Fatalf("Accept() error = %v, want nil", err)
	}

	// changedFiles: one clean, non-sensitive path repeated past
	// autoapproval's own default MaxFilesChanged (20) -- large enough to
	// refuse on ReasonDiffTooLarge alone, isolated from every other
	// criterion (no sensitive path touched).
	changedFiles := make([]string, 50)
	for i := range changedFiles {
		changedFiles[i] = fmt.Sprintf("pkg/widgets/file_%d.go", i)
	}
	sc := &fakeAutoMergeSourceControl{
		prsByKey: map[string]ports.OpenPR{
			"acme/automerge-armed-diff-too-large#4": {
				Owner: "acme", Repo: "automerge-armed-diff-too-large", Number: 4, HTMLURL: htmlURL,
				HeadSHA: "sha-4", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
				ChangedFiles: changedFiles, ChangedFilesCount: len(changedFiles),
			},
		},
		mergeSHA: "merged-commit-sha-should-never-be-used",
	}
	worker := rig.newWorker(t, sc)

	if err := worker.PumpOnce(ctx, time.Now()); err != nil {
		t.Fatalf("PumpOnce() error = %v, want nil", err)
	}

	if got := sc.mergeCallCount(); got != 0 {
		t.Fatalf("MergePR call count = %d, want 0 -- an acceptance waiving ReasonDiffTooLarge must never authorise THIS unattended worker to merge", got)
	}

	total, contested, err := narvipg.NewAutoApprovalOutcomeStore(rig.pool).CountInWindow(ctx, repoFullName, pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true})
	if err != nil {
		t.Fatalf("count auto-approval outcomes: %v", err)
	}
	if total != 0 || contested != 0 {
		t.Errorf("outcome counts = (total=%d, contested=%d), want (0, 0) -- no merge was attempted, so nothing should be recorded", total, contested)
	}
}

// TestPumpOnce_Armed_CIConclusionDegraded_NeverMerges is the fail-closed
// CI read's own end-to-end proof, at the ONE place this whole gap
// matters most: the UNATTENDED auto-merge worker, with no human in the
// loop and no second CI read. CIConclusion itself is left at its own
// confirmed CIConclusionSuccess (mirroring
// TestPumpOnce_Armed_MergesEligibleCandidate's identical fixture in every
// other respect) -- only CIConclusionDegraded is set, isolating that this
// PR refuses on the degraded read ALONE, never on a coincidentally
// non-success CIConclusion. Before ports.OpenPR.CIConclusionDegraded
// existed, githubapi.Adapter.GetOpenPR's real composite could produce
// exactly this shape (CIConclusion==Success, half the underlying GitHub
// read having actually failed) with nothing on ports.OpenPR to say so --
// this test proves the worker now refuses it instead of merging
// unattended on a half-read green.
func TestPumpOnce_Armed_CIConclusionDegraded_NeverMerges(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()
	const repoFullName = "acme/automerge-ci-conclusion-degraded"

	htmlURL := rig.seedEligiblePR(ctx, t, repoFullName, 12, "sha-12")
	if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
		t.Fatalf("upsert auto-approval settings: %v", err)
	}

	sc := &fakeAutoMergeSourceControl{
		prsByKey: map[string]ports.OpenPR{
			"acme/automerge-ci-conclusion-degraded#12": {
				Owner: "acme", Repo: "automerge-ci-conclusion-degraded", Number: 12, HTMLURL: htmlURL,
				HeadSHA: "sha-12", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA,
				CIConclusion:         ports.CIConclusionSuccess,
				CIConclusionDegraded: true,
			},
		},
		mergeSHA: "merged-commit-sha",
	}
	worker := rig.newWorker(t, sc)

	if err := worker.PumpOnce(ctx, time.Now()); err != nil {
		t.Fatalf("PumpOnce() error = %v, want nil", err)
	}

	if got := sc.mergeCallCount(); got != 0 {
		t.Fatalf("MergePR call count = %d, want 0 -- a degraded/half-read CI status must never merge unattended, even though CIConclusion itself still reads Success", got)
	}

	total, contested, err := narvipg.NewAutoApprovalOutcomeStore(rig.pool).CountInWindow(ctx, repoFullName, pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true})
	if err != nil {
		t.Fatalf("count auto-approval outcomes: %v", err)
	}
	if total != 0 {
		t.Errorf("outcome counts = (total=%d, contested=%d), want (0, %d) -- a refused, never-attempted merge must not record a 'confirmed' outcome", total, contested, contested)
	}
}

// TestPumpOnce_Armed_StaleVerdictNeverMerges proves the auto-merge
// worker reuses RevalidateForAutoMerge's own stale-head-SHA guard
// unchanged -- a new commit landed after the verdict was posted, so
// the live PR's own head sha no longer matches review_verdicts.head_sha.
func TestPumpOnce_Armed_StaleVerdictNeverMerges(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()
	const repoFullName = "acme/automerge-stale"

	htmlURL := rig.seedEligiblePR(ctx, t, repoFullName, 4, "sha-4-old")
	if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
		t.Fatalf("upsert auto-approval settings: %v", err)
	}

	sc := &fakeAutoMergeSourceControl{
		prsByKey: map[string]ports.OpenPR{
			"acme/automerge-stale#4": {
				Owner: "acme", Repo: "automerge-stale", Number: 4, HTMLURL: htmlURL,
				HeadSHA: "sha-4-new-commit-landed", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
			},
		},
	}
	worker := rig.newWorker(t, sc)

	if err := worker.PumpOnce(ctx, time.Now()); err != nil {
		t.Fatalf("PumpOnce() error = %v, want nil", err)
	}
	if got := sc.mergeCallCount(); got != 0 {
		t.Fatalf("MergePR call count = %d, want 0 (the verdict on record names an earlier commit)", got)
	}
}

// TestPumpOnce_CandidateNoLongerOpen_NeverErrors proves a PR that closed/
// merged through some other path between discovery and this tick is an
// ordinary, expected race (GetOpenPR's own found=false), never an error
// that could abort other repos' own candidates in the same tick.
func TestPumpOnce_CandidateNoLongerOpen_NeverErrors(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()
	const repoFullName = "acme/automerge-closed-race"

	rig.seedEligiblePR(ctx, t, repoFullName, 5, "sha-5")
	if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
		t.Fatalf("upsert auto-approval settings: %v", err)
	}

	sc := &fakeAutoMergeSourceControl{prsByKey: map[string]ports.OpenPR{}} // no PR found at all
	worker := rig.newWorker(t, sc)

	if err := worker.PumpOnce(ctx, time.Now()); err != nil {
		t.Fatalf("PumpOnce() error = %v, want nil (a closed/merged-elsewhere race is not a pump-level error)", err)
	}
	if got := sc.mergeCallCount(); got != 0 {
		t.Fatalf("MergePR call count = %d, want 0", got)
	}
}

// TestPumpOnce_Armed_GetOpenPRErrors_NeverMergesNeverPanics is the T2
// regression test for fakeAutoMergeSourceControl.
// getErr: before this fix, that field was wired into the fake but set by
// NO test in this file, leaving RevalidateForAutoMerge's own genuine-
// error branch (mergeCandidate's `if err != nil { logger.Error(...);
// return }`) completely uncovered -- a worker tested only on the happy
// path is unacceptable for the one component that merges without a
// human. A transient GitHub error resolving the candidate's own live
// state (rate limit, timeout, 5xx) must be logged and skipped, never
// panic, never merge, and never abort the tick.
func TestPumpOnce_Armed_GetOpenPRErrors_NeverMergesNeverPanics(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()
	const repoFullName = "acme/automerge-getopenpr-errors"

	rig.seedEligiblePR(ctx, t, repoFullName, 6, "sha-6")
	if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
		t.Fatalf("upsert auto-approval settings: %v", err)
	}

	sc := &fakeAutoMergeSourceControl{getErr: errors.New("github: rate limited")}
	worker := rig.newWorker(t, sc)

	if err := worker.PumpOnce(ctx, time.Now()); err != nil {
		t.Fatalf("PumpOnce() error = %v, want nil (a per-candidate GetOpenPR error must degrade, never fail, the whole tick)", err)
	}
	if got := sc.mergeCallCount(); got != 0 {
		t.Fatalf("MergePR call count = %d, want 0 (a candidate whose live state could not be confirmed must never merge)", got)
	}

	total, contested, err := narvipg.NewAutoApprovalOutcomeStore(rig.pool).CountInWindow(ctx, repoFullName, pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true})
	if err != nil {
		t.Fatalf("count auto-approval outcomes: %v", err)
	}
	if total != 0 || contested != 0 {
		t.Errorf("outcome counts = (total=%d, contested=%d), want (0, 0) -- RecordConfirmed must never fire for a candidate that was never actually merged", total, contested)
	}
}

// TestPumpOnce_Armed_ZeroGetOpenPRTimeout_RefusesRatherThanMerging is H5's
// own regression test (fifth adversarial-review round): a verifier
// deleted revalidate.go's own context.WithTimeout wrap around
// RevalidateForAutoMerge's GetOpenPR call and ran this entire package's
// integration suite green, because fakeAutoMergeSourceControl.GetOpenPR
// ignored ctx entirely -- the bind was pinned by nothing. A ZERO
// GitHubGetOpenPRTimeout makes context.WithTimeout construct an
// ALREADY-EXPIRED context deterministically (no sleep/wall-clock
// dependency needed); the fake's own ctx.Err()-checked-first mechanism
// (this fix) then fails the call before ever reaching its seeded
// prsByKey lookup, which would otherwise happily return this fully
// eligible candidate and merge it -- so only the context.WithTimeout
// wrap genuinely being applied, AND the fake genuinely honoring it,
// stand between this test's expected refusal and a false merge.
func TestPumpOnce_Armed_ZeroGetOpenPRTimeout_RefusesRatherThanMerging(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()
	const repoFullName = "acme/automerge-zero-getopenpr-timeout"

	htmlURL := rig.seedEligiblePR(ctx, t, repoFullName, 7, "sha-7")
	if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
		t.Fatalf("upsert auto-approval settings: %v", err)
	}

	sc := &fakeAutoMergeSourceControl{
		prsByKey: map[string]ports.OpenPR{
			"acme/automerge-zero-getopenpr-timeout#7": {
				Owner: "acme", Repo: "automerge-zero-getopenpr-timeout", Number: 7, HTMLURL: htmlURL,
				HeadSHA: "sha-7", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
			},
		},
	}
	deps := rig.deps(sc)
	deps.DecisionInbox.Timeouts.GitHubGetOpenPRTimeout = 0
	worker, err := automerge.New(deps)
	if err != nil {
		t.Fatalf("automerge.New: %v", err)
	}

	if err := worker.PumpOnce(ctx, time.Now()); err != nil {
		t.Fatalf("PumpOnce() error = %v, want nil (a per-candidate revalidate failure must degrade, never fail, the whole tick)", err)
	}
	if got := sc.mergeCallCount(); got != 0 {
		t.Fatalf("MergePR call count = %d, want 0 -- a zero timeout must make GetOpenPR fail closed, never silently succeed as though the context.WithTimeout wrap (or the fake's own ctx-honoring) were never applied", got)
	}
}

// TestPumpOnce_Armed_GetOpenPRTimesOutPartwayThroughComposite_NeverMerges
// is H3's own regression test (fifth adversarial-review round): unlike
// the zero-timeout test immediately above (ctx already expired before
// GetOpenPR is ever entered) or GetOpenPRErrors above that (GetOpenPR
// itself returns an error), this models the shape H3 actually names --
// GetOpenPR's own ctx has a real, not-yet-elapsed budget when the call
// starts, the deadline fires WHILE it is still "in flight" (fakeAutoMergeSourceControl.
// getOpenPRBlockUntilCtxDone waits for ctx.Done()), and it THEN returns a
// perfectly ordinary, non-erroring result anyway -- one concrete way
// githubapi.Adapter.GetOpenPR's own real composite can do the identical
// thing (internal/app/decisioninbox/revalidate.go's own corrected doc
// comment on GetOpenPR's actual failure model, not restated here). Before
// H3's fix, RevalidateForAutoMerge would have accepted that result at face
// value and evaluated eligibility against a silently-incomplete target,
// with no honest signal that anything had gone wrong -- this test proves
// it instead refuses, via the OWN dedicated getPRCtx-DeadlineExceeded
// check, before ever reaching that evaluation.
//
// I2 (sixth adversarial-review round): mergeCallCount()==0 alone does not
// prove the DeadlineExceeded check ran -- ctx_err_at_entry (the
// zero-timeout test's OWN scenario) produces the identical outcome via
// RevalidateForAutoMerge's own ordinary, already-covered err != nil
// propagation -- that check sits before revalidateCore is ever reached --
// and a
// slow CI runner eating the 20ms budget before GetOpenPR is even entered
// can silently substitute that branch for this one with no test failure
// to show it. sc.getOpenPRBranchTaken() below asserts the fake actually
// took the "blocked, ctx genuinely went Done while in flight, then
// returned ok" path this test exists to pin -- see that method's own doc
// comment for the full branch vocabulary.
func TestPumpOnce_Armed_GetOpenPRTimesOutPartwayThroughComposite_NeverMerges(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()
	const repoFullName = "acme/automerge-getopenpr-mid-composite-timeout"

	htmlURL := rig.seedEligiblePR(ctx, t, repoFullName, 8, "sha-8")
	if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
		t.Fatalf("upsert auto-approval settings: %v", err)
	}

	sc := &fakeAutoMergeSourceControl{
		prsByKey: map[string]ports.OpenPR{
			"acme/automerge-getopenpr-mid-composite-timeout#8": {
				Owner: "acme", Repo: "automerge-getopenpr-mid-composite-timeout", Number: 8, HTMLURL: htmlURL,
				HeadSHA: "sha-8", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
			},
		},
		getOpenPRBlockUntilCtxDone: true,
	}
	deps := rig.deps(sc)
	// A short but genuinely POSITIVE timeout -- unlike the zero-timeout
	// test above, ctx must NOT already be expired when GetOpenPR is
	// entered, or this would exercise that test's own ctx.Err()-at-entry
	// branch instead of the mid-flight DeadlineExceeded this test exists
	// to pin. _test.go files are exempt from the notimeliteral lint rule
	// (platform/timeouts.go's own top comment), so a literal here is fine.
	deps.DecisionInbox.Timeouts.GitHubGetOpenPRTimeout = 20 * time.Millisecond
	worker, err := automerge.New(deps)
	if err != nil {
		t.Fatalf("automerge.New: %v", err)
	}

	if err := worker.PumpOnce(ctx, time.Now()); err != nil {
		t.Fatalf("PumpOnce() error = %v, want nil (a per-candidate revalidate failure must degrade, never fail, the whole tick)", err)
	}
	if got := sc.mergeCallCount(); got != 0 {
		t.Fatalf("MergePR call count = %d, want 0 -- a deadline firing partway through GetOpenPR's own composite must refuse rather than trust a silently-incomplete result", got)
	}
	if got := sc.getOpenPRCallCount(); got != 1 {
		t.Fatalf("GetOpenPR call count = %d, want 1 -- this candidate must actually have been reached for this test to exercise anything", got)
	}
	// I2: the decisive assertion. Without this, the two checks above
	// cannot distinguish this test's own intended scenario from
	// ctx_err_at_entry -- the SAME outcome, reached through
	// RevalidateForAutoMerge's own ordinary err != nil branch, which fires
	// before revalidateCore is reached at all, instead of the
	// getPRCtx-DeadlineExceeded check this test exists to pin. A budget
	// change that let that substitution happen silently would otherwise
	// pass this test while testing nothing new.
	if got := sc.getOpenPRBranchTaken(); got != "blocked_ctx_done_then_ok" {
		t.Fatalf("GetOpenPR branch = %q, want %q -- this test must exercise the deadline firing WHILE GetOpenPR is in flight (H3's own scenario), not ctx already being done at entry (the zero-timeout test's own scenario) or the 5s safety valve (which would mean the 20ms deadline never actually fired at all)", got, "blocked_ctx_done_then_ok")
	}
}

// TestPumpOnce_Armed_MergeFails_NeverPanics_NoConfirmedOutcomeRecorded is
// T2's own sibling for fakeAutoMergeSourceControl.mergeErr -- also wired
// into the fake but set by no test before this fix, leaving
// mergeCandidate's own merge-failed branch (`if err != nil {
// logger.Error(...); return }`, AFTER RevalidateForAutoMerge already
// said ok=true) completely uncovered. A genuinely eligible candidate
// whose real GitHub MergePR call itself fails (branch protection newly
// blocking it, a concurrent conflicting change, a transient 5xx) must be
// logged and skipped -- critically, RecordConfirmed must NEVER fire for
// a merge that did not actually happen (the ONE outcome-recording bug
// this test guards against: a naive refactor that moved the
// RecordConfirmed call BEFORE the MergePR error check would silently
// mis-record failed merges as confirmed).
func TestPumpOnce_Armed_MergeFails_NeverPanics_NoConfirmedOutcomeRecorded(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()
	const repoFullName = "acme/automerge-merge-fails"

	htmlURL := rig.seedEligiblePR(ctx, t, repoFullName, 7, "sha-7")
	if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
		t.Fatalf("upsert auto-approval settings: %v", err)
	}

	sc := &fakeAutoMergeSourceControl{
		prsByKey: map[string]ports.OpenPR{
			"acme/automerge-merge-fails#7": {
				Owner: "acme", Repo: "automerge-merge-fails", Number: 7, HTMLURL: htmlURL,
				HeadSHA: "sha-7", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
			},
		},
		mergeErr: &ports.MergePRError{Status: http.StatusMethodNotAllowed, Message: "not mergeable"},
	}
	worker := rig.newWorker(t, sc)

	if err := worker.PumpOnce(ctx, time.Now()); err != nil {
		t.Fatalf("PumpOnce() error = %v, want nil (a per-candidate MergePR error must degrade, never fail, the whole tick)", err)
	}
	if got := sc.mergeCallCount(); got != 1 {
		t.Fatalf("MergePR call count = %d, want 1 (the merge WAS attempted -- this test proves the FAILURE path, not that it was skipped)", got)
	}

	total, contested, err := narvipg.NewAutoApprovalOutcomeStore(rig.pool).CountInWindow(ctx, repoFullName, pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true})
	if err != nil {
		t.Fatalf("count auto-approval outcomes: %v", err)
	}
	if total != 0 || contested != 0 {
		t.Errorf("outcome counts = (total=%d, contested=%d), want (0, 0) -- RecordConfirmed must never fire when the MergePR call itself failed", total, contested)
	}
}

// findAuditLogEntry returns the most recent audit_log row carrying the
// given action, or nil if none exists yet -- a small local helper for the
// auth-dead-letter tests below, which need to confirm docs/
// TECHNICAL_PLAN.md §17's own "how does an operator learn" answer
// (worker.go's own recordAuthOutcome) actually wrote a durable, queryable
// row, not merely a log line.
func findAuditLogEntry(t *testing.T, pool *pgxpool.Pool, action string) *sqlcgen.AuditLog {
	t.Helper()
	entries, err := narvipg.NewAuditLogStore(pool).List(context.Background(), 100, 0)
	if err != nil {
		t.Fatalf("list audit log entries: %v", err)
	}
	for i := range entries {
		if entries[i].Action == action {
			return &entries[i]
		}
	}
	return nil
}

// countAuditLogEntries is findAuditLogEntry's own counting sibling --
// docs/TECHNICAL_PLAN.md §17's own adversarial review, test-integrity
// finding: "the audit-log assertions cannot detect the operator noise the
// fix exists to remove: writing a bogus dead-letter row on every failed
// call still passes them." A mere findAuditLogEntry != nil check is
// satisfied by ONE row just as much as by a fresh row on every single
// tick -- exactly the "only rate-limit noise" regression §17 exists to
// close. Every test below that asserts on automerge.auth_dead_lettered
// now also asserts the COUNT stays exactly 1 across every tick AFTER the
// dead-lettering one.
func countAuditLogEntries(t *testing.T, pool *pgxpool.Pool, action string) int {
	t.Helper()
	entries, err := narvipg.NewAuditLogStore(pool).List(context.Background(), 100, 0)
	if err != nil {
		t.Fatalf("list audit log entries: %v", err)
	}
	count := 0
	for i := range entries {
		if entries[i].Action == action {
			count++
		}
	}
	return count
}

// TestPumpOnce_MergePR401_DeadLettersWorkerWide_StopsHammeringAllRepos is
// this Step's own end-to-end proof of docs/TECHNICAL_PLAN.md §17: a
// bad/empty bot token (modeled here as MergePR always returning a 401
// *ports.MergePRError, exactly what githubapi.MergePR produces for
// GitHub's real "Bad credentials" response) must, after
// domainautomerge.MaxAuthFailures consecutive failures, (1) stop this
// worker from calling GetOpenPR/MergePR again AT ALL, for ANY repo --
// including one that never itself failed, since every repo shares the
// SAME bot token -- and (2) leave a durable, queryable audit_log row
// behind, not merely a log line ("only rate-limit noise" is the plan's
// own name for the gap this closes).
//
// now is advanced by a full hour between ticks -- comfortably past
// platform.DefaultTimeouts().AutoMergeAuthBackoffMax (12min), so every
// tick after the first is guaranteed to be outside its own scope's
// backoff window without this test needing to know the exact schedule
// domain/automerge.EvaluateBackoff computes.
func TestPumpOnce_MergePR401_DeadLettersWorkerWide_StopsHammeringAllRepos(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()
	const repoA = "acme/automerge-401-repo-a"

	htmlURLA := rig.seedEligiblePR(ctx, t, repoA, 10, "sha-10")
	if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoA, true); err != nil {
		t.Fatalf("upsert auto-approval settings (repo-a): %v", err)
	}

	sc := &fakeAutoMergeSourceControl{
		prsByKey: map[string]ports.OpenPR{
			"acme/automerge-401-repo-a#10": {
				Owner: "acme", Repo: "automerge-401-repo-a", Number: 10, HTMLURL: htmlURLA,
				HeadSHA: "sha-10", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
			},
		},
		mergeErr: &ports.MergePRError{Status: http.StatusUnauthorized, Message: "Bad credentials"},
	}
	worker := rig.newWorker(t, sc)

	now := time.Now()
	const maxAuthFailures = 5 // domainautomerge.MaxAuthFailures, kept as a literal to avoid this test depending on an internal/domain import for a single constant
	for i := 0; i < maxAuthFailures; i++ {
		if err := worker.PumpOnce(ctx, now); err != nil {
			t.Fatalf("PumpOnce() tick %d error = %v, want nil", i, err)
		}
		now = now.Add(time.Hour)
	}

	if got := sc.mergeCallCount(); got != maxAuthFailures {
		t.Fatalf("MergePR call count after %d ticks = %d, want %d (one real attempt per tick until dead-lettered)", maxAuthFailures, got, maxAuthFailures)
	}

	entry := findAuditLogEntry(t, rig.pool, "automerge.auth_dead_lettered")
	if entry == nil {
		t.Fatal("no audit_log row with action=automerge.auth_dead_lettered found -- an operator has no durable record of the dead-letter at all")
	}
	if entry.ResourceType != "automerge_worker" {
		t.Errorf("audit_log entry ResourceType = %q, want %q (worker-wide scope)", entry.ResourceType, "automerge_worker")
	}

	// Reset the fake's own call counters, then run several MORE ticks,
	// including a brand-new SECOND repo that has never itself failed --
	// the actual "stops hammering" proof: zero further GetOpenPR/MergePR
	// calls for EITHER repo, forever, for the rest of this process.
	sc.mu.Lock()
	sc.mergeCalls = nil
	sc.getOpenPRHits = 0
	sc.mu.Unlock()

	const repoB = "acme/automerge-401-repo-b-never-failed"
	htmlURLB := rig.seedEligiblePR(ctx, t, repoB, 11, "sha-11")
	if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoB, true); err != nil {
		t.Fatalf("upsert auto-approval settings (repo-b): %v", err)
	}
	sc.mu.Lock()
	sc.prsByKey["acme/automerge-401-repo-b-never-failed#11"] = ports.OpenPR{
		Owner: "acme", Repo: "automerge-401-repo-b-never-failed", Number: 11, HTMLURL: htmlURLB,
		HeadSHA: "sha-11", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
	}
	sc.mu.Unlock()

	for i := 0; i < 3; i++ {
		now = now.Add(24 * time.Hour)
		if err := worker.PumpOnce(ctx, now); err != nil {
			t.Fatalf("PumpOnce() post-dead-letter tick %d error = %v, want nil", i, err)
		}
	}

	if got := sc.mergeCallCount(); got != 0 {
		t.Errorf("MergePR call count after dead-letter = %d, want 0 -- the worker must never call MergePR again, for ANY repo, once worker-wide dead-lettered", got)
	}
	if got := sc.getOpenPRCallCount(); got != 0 {
		t.Errorf("GetOpenPR call count after dead-letter = %d, want 0 (repo-a) -- this is the literal 'keeps polling GitHub, forever, at full rate' bug docs/TECHNICAL_PLAN.md §17 describes", got)
	}

	// The operator-noise regression test: a bogus dead-letter row on
	// every subsequent failed call would still pass a mere
	// findAuditLogEntry != nil check above -- this is the assertion that
	// actually distinguishes "fired exactly once" from "fires on every
	// tick" (docs/TECHNICAL_PLAN.md §17's own adversarial review, test-
	// integrity finding).
	if got := countAuditLogEntries(t, rig.pool, "automerge.auth_dead_lettered"); got != 1 {
		t.Errorf("audit_log rows with action=automerge.auth_dead_lettered = %d after %d further ticks, want exactly 1 -- a fresh row on every subsequent failed call is the operator noise this fix exists to remove", got, 3)
	}
}

// TestPumpOnce_MergePR403NonRateLimited_DeadLettersOnlyThatRepo is
// WorkerWide's own negative counterpart: a 403 GitHub's own rate-limit
// classification has already ruled out (RateLimited: false) is a
// PER-REPOSITORY denial (e.g. this repo revoked the bot account's own
// access) -- it must dead-letter ONLY the repo that actually failed, and
// a genuinely unrelated armed repo's candidates must keep merging
// normally throughout.
func TestPumpOnce_MergePR403NonRateLimited_DeadLettersOnlyThatRepo(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()
	const deniedRepo = "acme/automerge-403-denied"
	const healthyRepo = "acme/automerge-403-healthy"

	htmlURLDenied := rig.seedEligiblePR(ctx, t, deniedRepo, 20, "sha-20")
	if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, deniedRepo, true); err != nil {
		t.Fatalf("upsert auto-approval settings (denied repo): %v", err)
	}
	htmlURLHealthy := rig.seedEligiblePR(ctx, t, healthyRepo, 21, "sha-21")
	if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, healthyRepo, true); err != nil {
		t.Fatalf("upsert auto-approval settings (healthy repo): %v", err)
	}

	sc := &fakeAutoMergeSourceControl{
		prsByKey: map[string]ports.OpenPR{
			"acme/automerge-403-denied#20": {
				Owner: "acme", Repo: "automerge-403-denied", Number: 20, HTMLURL: htmlURLDenied,
				HeadSHA: "sha-20", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
			},
			"acme/automerge-403-healthy#21": {
				Owner: "acme", Repo: "automerge-403-healthy", Number: 21, HTMLURL: htmlURLHealthy,
				HeadSHA: "sha-21", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
			},
		},
		// mergeErrByRepo, not the plain every-call mergeErr: this test's
		// whole point is that the healthy repo's own calls keep
		// succeeding through the SAME shared fake/Worker instance while
		// ONLY the denied repo's calls fail -- a global mergeErr would
		// wrongly deny both.
		mergeErrByRepo: map[string]error{
			deniedRepo: &ports.MergePRError{Status: http.StatusForbidden, Message: "Resource not accessible by integration", RateLimited: false},
		},
		mergeSHA: "healthy-repo-merge-sha",
	}
	worker := rig.newWorker(t, sc)

	now := time.Now()
	const maxAuthFailures = 5 // domainautomerge.MaxAuthFailures, see the sibling test's own identical comment
	for i := 0; i < maxAuthFailures; i++ {
		if err := worker.PumpOnce(ctx, now); err != nil {
			t.Fatalf("PumpOnce() tick %d error = %v, want nil", i, err)
		}
		now = now.Add(time.Hour)
	}

	entry := findAuditLogEntry(t, rig.pool, "automerge.auth_dead_lettered")
	if entry == nil {
		t.Fatal("no audit_log row with action=automerge.auth_dead_lettered found")
	}
	if entry.ResourceType != "repository" {
		t.Errorf("audit_log entry ResourceType = %q, want %q (repo-scoped)", entry.ResourceType, "repository")
	}
	if entry.ResourceID != deniedRepo {
		t.Errorf("audit_log entry ResourceID = %q, want %q -- must name the SPECIFIC denied repository", entry.ResourceID, deniedRepo)
	}

	// Now clear mergeErrByRepo (simulating GitHub access being restored
	// for the denied repo) and confirm it STAYS dead-lettered regardless
	// -- a per-repository dead-letter is permanent for this process's own
	// lifetime (authguard.go's own doc comment), unlike a merely-backing-
	// off scope -- while the healthy repo, whose own calls never failed
	// in the first place, keeps merging normally throughout.
	sc.mu.Lock()
	sc.mergeErrByRepo = nil
	sc.mergeCalls = nil
	sc.mu.Unlock()

	for i := 0; i < 3; i++ {
		now = now.Add(time.Hour)
		if err := worker.PumpOnce(ctx, now); err != nil {
			t.Fatalf("PumpOnce() post-dead-letter tick %d error = %v, want nil", i, err)
		}
	}

	sc.mu.Lock()
	var deniedAttempted, healthyMerged bool
	for _, call := range sc.mergeCalls {
		if call.Owner+"/"+call.Repo == deniedRepo {
			deniedAttempted = true
		}
		if call.Owner+"/"+call.Repo == healthyRepo {
			healthyMerged = true
		}
	}
	sc.mu.Unlock()

	if deniedAttempted {
		t.Error("MergePR was called again for the denied repo after its own dead-letter -- per-repository dead-letter must be permanent")
	}
	if !healthyMerged {
		t.Error("MergePR was never called for the healthy, unrelated repo -- a per-repository dead-letter must never leak and block an unrelated repo's own merges")
	}

	// The operator-noise regression test, mirroring the worker-wide
	// sibling test's own identical assertion: a bogus dead-letter row on
	// every subsequent failed call would still pass a mere
	// findAuditLogEntry != nil check above.
	if got := countAuditLogEntries(t, rig.pool, "automerge.auth_dead_lettered"); got != 1 {
		t.Errorf("audit_log rows with action=automerge.auth_dead_lettered = %d after 3 further ticks, want exactly 1", got)
	}
}

// TestPumpOnce_GetOpenPRAuthFailure_DeadLettersWorkerWide is
// TestPumpOnce_MergePR401_DeadLettersWorkerWide_StopsHammeringAllRepos'
// own sibling for mergeCandidate's OTHER recordAuthOutcome call site --
// docs/TECHNICAL_PLAN.md §17's own adversarial review, test-integrity
// finding: "the revalidate/GetOpenPR guard -- the actual 'polls GitHub
// forever' path this commit exists to fix -- is untested; removing it
// leaves unit and integration tests green." Every OTHER dead-letter test
// in this file drives a failure through MergePR (the SECOND
// recordAuthOutcome call site, worker.go's own mergeCandidate); this one
// drives it through RevalidateForAutoMerge's own GetOpenPR call (the
// FIRST), fed by fakeAutoMergeSourceControl.getErr -- proving worker.go's
// own `if err != nil { w.recordAuthOutcome(...) }` branch immediately
// after RevalidateForAutoMerge is real, wired code, not dead: deleting it
// would leave every OTHER test in this file green, since none of them
// ever cause GetOpenPR itself to return a classified error.
func TestPumpOnce_GetOpenPRAuthFailure_DeadLettersWorkerWide(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()
	const repoFullName = "acme/automerge-getopenpr-401"

	rig.seedEligiblePR(ctx, t, repoFullName, 30, "sha-30")
	if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
		t.Fatalf("upsert auto-approval settings: %v", err)
	}

	sc := &fakeAutoMergeSourceControl{
		// getErr, not mergeErr: GetOpenPR itself fails, so
		// RevalidateForAutoMerge never even reaches revalidateCore, and
		// MergePR must never be attempted at all.
		getErr: &ports.MergePRError{Status: http.StatusUnauthorized, Message: "Bad credentials"},
	}
	worker := rig.newWorker(t, sc)

	now := time.Now()
	const maxAuthFailures = 5 // domainautomerge.MaxAuthFailures, see the sibling tests' own identical comment
	for i := 0; i < maxAuthFailures; i++ {
		if err := worker.PumpOnce(ctx, now); err != nil {
			t.Fatalf("PumpOnce() tick %d error = %v, want nil", i, err)
		}
		now = now.Add(time.Hour)
	}

	if got := sc.mergeCallCount(); got != 0 {
		t.Fatalf("MergePR call count = %d, want 0 -- RevalidateForAutoMerge itself never succeeded, MergePR must never even be attempted", got)
	}

	entry := findAuditLogEntry(t, rig.pool, "automerge.auth_dead_lettered")
	if entry == nil {
		t.Fatal("no audit_log row with action=automerge.auth_dead_lettered found -- the revalidate/GetOpenPR failure path must dead-letter exactly like the MergePR path does")
	}
	if entry.ResourceType != "automerge_worker" {
		t.Errorf("audit_log entry ResourceType = %q, want %q (worker-wide scope)", entry.ResourceType, "automerge_worker")
	}

	// "stops hammering" proof, mirroring the MergePR-path sibling test:
	// zero further GetOpenPR calls once worker-wide dead-lettered.
	sc.mu.Lock()
	sc.getOpenPRHits = 0
	sc.mu.Unlock()

	now = now.Add(24 * time.Hour)
	if err := worker.PumpOnce(ctx, now); err != nil {
		t.Fatalf("PumpOnce() post-dead-letter tick error = %v, want nil", err)
	}
	if got := sc.getOpenPRCallCount(); got != 0 {
		t.Errorf("GetOpenPR call count after dead-letter = %d, want 0 -- the worker must never call GetOpenPR again once worker-wide dead-lettered", got)
	}
}

// TestPumpOnce_ConcurrentArmedRepos_OneTickAuthFailure_CoalescesNotDeadLetters
// is this Step's own worker-level, end-to-end reproduction of blocker #1
// (docs/TECHNICAL_PLAN.md §17's own adversarial review): "PumpOnce fans
// repos out concurrently, one errgroup goroutine per armed repo, each
// calling allow(repo, now) with the SAME now. Every goroutine clears
// allow() in microseconds and then blocks on a real GitHub round trip, so
// with >= MaxAuthFailures armed repos they all record a worker-scope
// failure at the same instant." fakeAutoMergeSourceControl.mergeRendezvous
// (above) models that real round trip -- a DETERMINISTIC barrier, not a
// sleep, so every one of armedRepos' own goroutines is GUARANTEED to be
// inside MergePR together before any of them reports its own outcome,
// rather than merely likely to be.
//
// What this test asserts, and why it does NOT assert mergeCallCount() ==
// armedRepos:
//
// How many of the armedRepos goroutines get their own real MergePR
// attempt in the racing tick is NOT the invariant this fix establishes
// -- it is a scheduling-dependent property of exactly how many
// goroutines clear their own allow() check before the FIRST coalesced
// failure lands and sets nextAttemptAt (EvaluateBackoff(1) =
// AutoMergeAuthBackoffBase, 2min, platform/timeouts.go). A goroutine
// scheduled late enough to call allow() AFTER that first failure already
// landed is CORRECTLY blocked by the very backoff window this fix
// installs -- that is the guard working, not a premature dead-letter. An
// earlier version of this test asserted mergeCallCount() == armedRepos
// (with a plain time.Sleep standing in for mergeRendezvous) and failed
// intermittently on a loaded CI runner (7 of 8, not 8) for exactly this
// reason: it pinned an incidental scheduling outcome, not the invariant
// it was named for -- the "a check that fails for a reason it does not
// describe" failure mode this codebase's own audits keep finding, here
// in the OTHER direction (a check that can also spuriously PASS if
// nothing raced at all, which is why mergeRendezvous replaces the sleep
// rather than merely loosening the assertion to >= 1).
//
// The actual invariant -- EXACTLY one consecutive failure recorded per
// concurrent wave, regardless of how many of the armedRepos goroutines
// overlapped -- is bracketed below via the backoff RUNG it produces
// (assertExactlyOneNewWorkerFailure), fully deterministic and observable
// without touching authGuard's own unexported state:
//
//  1. A probe tick 1 minute after the wave -- before the 2m rung
//     EvaluateBackoff(1) sets elapses -- must produce ZERO merge
//     attempts, proving the worker-wide scope IS backing off, i.e. AT
//     LEAST one failure was just recorded (zero failures would leave
//     nextAttemptAt at its zero value, which never blocks allow() at
//     all).
//  2. A probe tick 3 minutes after the wave -- past the 2m rung, but
//     before a SECOND failure's own 4m rung (EvaluateBackoff(2)) would
//     have elapsed -- must produce NON-ZERO merge attempts, proving the
//     rung actually reached was the FIRST one (2m), i.e. EXACTLY one
//     failure, not two or more (whose own rung, 4m, would still be
//     blocking at +3m).
//
// WITHOUT the authguard.go fix (a plain g.mu-protected increment with no
// generation coalescing), this test's own N=8 armed repos -- all
// GUARANTEED concurrent via mergeRendezvous, each failing with the SAME
// worker-wide 401 -- independently record 8 separate consecutive
// failures inside this ONE tick, which (>= domainautomerge.MaxAuthFailures,
// 5) dead-letters the worker mid-tick: the no-dead-letter assertion below
// fails immediately, well before the backoff-rung probes ever run.
func TestPumpOnce_ConcurrentArmedRepos_OneTickAuthFailure_CoalescesNotDeadLetters(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()

	const armedRepos = 8                       // > domainautomerge.MaxAuthFailures (5)
	const rendezvousTimeout = 10 * time.Second // generous CI-runner safety valve, never expected to fire
	sc := &fakeAutoMergeSourceControl{
		prsByKey:        map[string]ports.OpenPR{},
		mergeErr:        &ports.MergePRError{Status: http.StatusUnauthorized, Message: "Bad credentials"},
		mergeRendezvous: newRendezvousBarrier(armedRepos, rendezvousTimeout),
	}
	for i := 0; i < armedRepos; i++ {
		repo := fmt.Sprintf("automerge-concurrent-%d", i)
		repoFullName := "acme/" + repo
		prNumber := int32(100 + i)
		headSHA := fmt.Sprintf("sha-concurrent-%d", i)

		htmlURL := rig.seedEligiblePR(ctx, t, repoFullName, prNumber, headSHA)
		if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
			t.Fatalf("upsert auto-approval settings (%s): %v", repoFullName, err)
		}
		sc.prsByKey[fmt.Sprintf("%s#%d", repoFullName, prNumber)] = ports.OpenPR{
			Owner: "acme", Repo: repo, Number: int(prNumber), HTMLURL: htmlURL,
			HeadSHA: headSHA, BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
		}
	}
	worker := rig.newWorker(t, sc)

	now0 := time.Now()
	if err := worker.PumpOnce(ctx, now0); err != nil {
		t.Fatalf("PumpOnce() error = %v, want nil", err)
	}
	if sc.mergeRendezvous.timedOut() {
		t.Fatal("mergeRendezvous timed out waiting for all armedRepos callers to arrive -- fewer than armedRepos candidates reached MergePR concurrently, so this run never actually exercised the race this test is named for")
	}

	// The real subject of this test: a single tick's worth of
	// GUARANTEED-concurrent contemporaneous failures must never walk the
	// whole backoff ladder in one shot.
	if entry := findAuditLogEntry(t, rig.pool, "automerge.auth_dead_lettered"); entry != nil {
		t.Fatalf("audit_log row with action=automerge.auth_dead_lettered already exists after ONE tick's worth of %d concurrent contemporaneous failures (detail=%s) -- want none yet: a single tick must never walk the whole backoff ladder in one shot", armedRepos, string(entry.DetailJson))
	}

	// Bracket that tick's own worth of failures at EXACTLY one,
	// deterministically -- see this test's own doc comment for why NOT
	// mergeCallCount() == armedRepos. The probe's own second tick is
	// itself a second real, mergeRendezvous-guaranteed concurrent wave;
	// its return value is unused here (nothing further to chain from),
	// but is available to a future caller wanting to bracket a THIRD
	// wave the same way.
	_ = assertExactlyOneNewWorkerFailure(t, ctx, worker, sc, now0, armedRepos, rendezvousTimeout)

	if entry := findAuditLogEntry(t, rig.pool, "automerge.auth_dead_lettered"); entry != nil {
		t.Fatalf("audit_log row with action=automerge.auth_dead_lettered already exists after a SECOND concurrent wave's own single coalesced failure (detail=%s) -- want none yet (domainautomerge.MaxAuthFailures=5 requires several more waves)", string(entry.DetailJson))
	}
}

// assertExactlyOneNewWorkerFailure asserts that, starting from a
// concurrent wave already driven at waveNow, the worker-wide scope just
// recorded EXACTLY one NEW consecutive classified failure -- bracketed
// via the backoff rung it produces (EvaluateBackoff, internal/domain/
// automerge/backoff.go), rather than by counting how many of armedRepos'
// own goroutines happened to overlap in wall-clock time (a scheduling-
// dependent property CI's own loaded runners do not guarantee, and not
// the invariant this test is named for -- see
// TestPumpOnce_ConcurrentArmedRepos_OneTickAuthFailure_CoalescesNotDeadLetters's
// own doc comment for the full "why").
//
// Issues two further ticks:
//
//  1. waveNow+1m (before the 2m rung elapses): must produce ZERO merge
//     attempts, proving the scope IS backing off (>= 1 failure was
//     recorded by waveNow's own wave).
//  2. waveNow+3m (past the 2m rung, before a second failure's own 4m
//     rung): must produce NON-ZERO merge attempts, proving the rung
//     reached was the FIRST one -- i.e. EXACTLY one failure, not two or
//     more. This second probe is itself a real, mergeRendezvous-
//     guaranteed concurrent wave across every one of armedRepos (the
//     worker-wide backoff clears for all of them at once, since they
//     share the one scope), so it doubles as this test's own proof that
//     coalescing holds on a SECOND wave, not merely the very first.
//
// Resets sc's own recorded merge calls, and its rendezvous barrier,
// before each probe. Returns the second probe's own tick time
// (waveNow+3m) so a caller can chain further assertions from it.
func assertExactlyOneNewWorkerFailure(t *testing.T, ctx context.Context, worker *automerge.Worker, sc *fakeAutoMergeSourceControl, waveNow time.Time, armedRepos int, rendezvousTimeout time.Duration) time.Time {
	t.Helper()

	sc.mu.Lock()
	sc.mergeCalls = nil
	sc.mu.Unlock()
	probeA := waveNow.Add(time.Minute)
	if err := worker.PumpOnce(ctx, probeA); err != nil {
		t.Fatalf("PumpOnce() probe tick (+1m from %v) error = %v, want nil", waveNow, err)
	}
	if got := sc.mergeCallCount(); got != 0 {
		t.Fatalf("MergePR call count at +1m from %v = %d, want 0 -- the worker-wide scope must still be backing off on the 2m rung EvaluateBackoff(1) sets, proving at least one failure was recorded (zero would mean allow() never blocked at all)", waveNow, got)
	}

	sc.mu.Lock()
	sc.mergeCalls = nil
	// A fresh barrier: this probe is itself a real concurrent wave (every
	// one of armedRepos unblocks together once the 2m rung clears), and
	// the ORIGINAL barrier is already spent (every Wait call beyond its
	// own n-th would either double-count an arrival past n or, if replayed
	// after a close, panic on a second close of the same channel).
	sc.mergeRendezvous = newRendezvousBarrier(armedRepos, rendezvousTimeout)
	sc.mu.Unlock()
	probeB := waveNow.Add(3 * time.Minute)
	if err := worker.PumpOnce(ctx, probeB); err != nil {
		t.Fatalf("PumpOnce() probe tick (+3m from %v) error = %v, want nil", waveNow, err)
	}
	if got := sc.mergeCallCount(); got == 0 {
		t.Fatalf("MergePR call count at +3m from %v = 0, want > 0 -- the 2m rung must have already elapsed by +3m; zero attempts here would mean the SECOND rung (4m, i.e. consecutiveFailures==2) was reached instead, proving MORE than one failure was recorded", waveNow)
	}
	sc.mu.Lock()
	timedOut := sc.mergeRendezvous.timedOut()
	sc.mu.Unlock()
	if timedOut {
		t.Fatalf("mergeRendezvous timed out waiting for all armedRepos callers to arrive during the +3m probe wave from %v", waveNow)
	}

	return probeB
}
