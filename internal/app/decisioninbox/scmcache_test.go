// Unit tests for SCMCache (scmcache.go) -- deliberately NOT gated behind
// the "integration" build tag: SCMCache wraps a ports.SourceControl (a
// plain interface, faked below) and holds no Postgres dependency of its
// own, so these run under a plain `go test`, no container required.
// Mirrors this package's own aggregate_integration_test.go
// fakeDecisionInboxSourceControl precedent, but as a SEPARATE fake (that
// one lives behind the "integration" build tag and would not be visible
// to this file).
package decisioninbox_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/app/decisioninbox"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/reviewfreshness"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
	"github.com/narvidev/narvi/internal/platform"
)

// fakeSCMCacheSourceControl is a minimal, call-counting, concurrency-safe
// test-only ports.SourceControl -- narrowed to exactly the three methods
// SCMCache itself calls (ListOpenPRsForUser, ResolveCodeOwners,
// ResolveBranchSHA -- D2's own addition, second adversarial-review
// round); every other method returns a plain "not implemented" error.
type fakeSCMCacheSourceControl struct {
	mu sync.Mutex

	openPRsByExternalID map[string][]ports.OpenPR
	openPRsCallCount    map[string]int
	// openPRsDelay simulates a slow live fetch -- the "born-expired
	// entries" test below needs a REAL fetch duration that outlasts a
	// (deliberately tiny, test-only) TTL to actually exercise the bug.
	openPRsDelay time.Duration
	// openPRsTruncated/openPRsErr (
	// this fake previously hardcoded truncated=false and never errored,
	// so neither the truncated->never-cached path nor the plain-error
	// path below this struct had any test coverage at all) let a test
	// drive ListOpenPRsForUser's own two degraded outcomes.
	openPRsTruncated bool
	openPRsErr       error

	// codeOwnersDelay/codeOwnersCallCount mirror openPRsDelay/
	// openPRsCallCount immediately above, for ResolveCodeOwners instead
	// (the born-expired fix was
	// previously applied only to the openPRs cache -- ResolveCodeOwners'
	// own identical bug had no test at all, mirroring
	// TestSCMCache_ListOpenPRsForUser_SlowFetchDoesNotBornExpire below).
	codeOwnersDelay     time.Duration
	codeOwnersCallCount int

	// resolveBranchSHA/resolveBranchSHAErr/resolveBranchSHADelay/
	// resolveBranchSHACallCount (D2, second adversarial-review round)
	// mirror the openPRs fields' own identical shape, one method further,
	// backing SCMCache.ResolveBranchSHA's own tests below.
	resolveBranchSHA          string
	resolveBranchSHAErr       error
	resolveBranchSHADelay     time.Duration
	resolveBranchSHACallCount int

	// isAncestorResult/isAncestorErr/isAncestorDelay/isAncestorCallCount
	// (D3, second adversarial-review round; isAncestorDelay added G2,
	// fourth round, mirroring resolveBranchSHADelay's own identical
	// purpose) back SCMCache.IsAncestor's own tests below, mirroring
	// resolveBranchSHA's own identical shape.
	isAncestorResult    bool
	isAncestorErr       error
	isAncestorDelay     time.Duration
	isAncestorCallCount int

	// requiredChecksByBase/requiredChecksErr/requiredChecksCallCount back
	// SCMCache.ListRequiredChecks' own tests below (§21.2), keyed
	// "owner/repo@branch" so two repositories sharing a branch name answer
	// differently.
	requiredChecksByBase    map[string][]ports.RequiredCheck
	requiredChecksErr       error
	requiredChecksCallCount int

	// appIDsBySlug/appIDErr/appIDCallCount back SCMCache.ResolveAppID's
	// own test below: a slug absent from the map names no App
	// (ErrAppNotFound), and appIDErr, when set, fails every read.
	appIDsBySlug   map[string]int64
	appIDErr       error
	appIDCallCount int
}

var _ ports.SourceControl = (*fakeSCMCacheSourceControl)(nil)

func (f *fakeSCMCacheSourceControl) ListOpenPRsForUser(ctx context.Context, spec ports.ListOpenPRsForUserSpec) ([]ports.OpenPR, bool, error) {
	f.mu.Lock()
	if f.openPRsCallCount == nil {
		f.openPRsCallCount = map[string]int{}
	}
	f.openPRsCallCount[spec.GitHubExternalID]++
	delay := f.openPRsDelay
	prs := f.openPRsByExternalID[spec.GitHubExternalID]
	truncated := f.openPRsTruncated
	err := f.openPRsErr
	f.mu.Unlock()

	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
	if err != nil {
		return nil, false, err
	}

	return prs, truncated, nil
}

func (f *fakeSCMCacheSourceControl) callCount(externalID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.openPRsCallCount[externalID]
}

func (f *fakeSCMCacheSourceControl) ResolveCodeOwners(ctx context.Context, _ ports.ResolveCodeOwnersSpec) ([]ports.Owner, error) {
	f.mu.Lock()
	f.codeOwnersCallCount++
	delay := f.codeOwnersDelay
	f.mu.Unlock()

	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return nil, nil
}

func (f *fakeSCMCacheSourceControl) codeOwnersCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.codeOwnersCallCount
}
func (f *fakeSCMCacheSourceControl) CreatePR(context.Context, ports.CreatePRSpec) (ports.PRRef, error) {
	return ports.PRRef{}, errors.New("fakeSCMCacheSourceControl: CreatePR not implemented")
}
func (f *fakeSCMCacheSourceControl) ResolveBranchSHA(ctx context.Context, spec ports.ResolveBranchSHASpec) (string, string, error) {
	f.mu.Lock()
	f.resolveBranchSHACallCount++
	delay := f.resolveBranchSHADelay
	sha := f.resolveBranchSHA
	err := f.resolveBranchSHAErr
	f.mu.Unlock()

	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return "", "", ctx.Err()
		}
	}
	if err != nil {
		return "", "", err
	}
	return sha, spec.Branch, nil
}

func (f *fakeSCMCacheSourceControl) resolveBranchSHACalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.resolveBranchSHACallCount
}

// IsAncestor (D3, second adversarial-review round) backs
// SCMCache.IsAncestor's own tests below -- mirrors ResolveBranchSHA's own
// identical shape immediately above, one comparison further.
func (f *fakeSCMCacheSourceControl) IsAncestor(ctx context.Context, _ ports.IsAncestorSpec) (bool, error) {
	f.mu.Lock()
	f.isAncestorCallCount++
	delay := f.isAncestorDelay
	err := f.isAncestorErr
	result := f.isAncestorResult
	f.mu.Unlock()

	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	if err != nil {
		return false, err
	}
	return result, nil
}

func (f *fakeSCMCacheSourceControl) isAncestorCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.isAncestorCallCount
}

// ListRequiredChecks backs SCMCache.ListRequiredChecks' own tests below.
// It honors ctx first, so a call made with no time left is observable.
func (f *fakeSCMCacheSourceControl) ListRequiredChecks(ctx context.Context, spec ports.ListRequiredChecksSpec) ([]ports.RequiredCheck, error) {
	f.mu.Lock()
	f.requiredChecksCallCount++
	required := f.requiredChecksByBase[spec.Owner+"/"+spec.Repo+"@"+spec.Branch]
	err := f.requiredChecksErr
	f.mu.Unlock()

	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		return nil, err
	}
	return required, nil
}

// ResolveAppID backs SCMCache.ResolveAppID's own test below. It honors
// ctx first, so a call made with no time left is observable.
func (f *fakeSCMCacheSourceControl) ResolveAppID(ctx context.Context, spec ports.ResolveAppIDSpec) (int64, error) {
	f.mu.Lock()
	f.appIDCallCount++
	id, ok := f.appIDsBySlug[spec.Slug]
	readErr := f.appIDErr
	f.mu.Unlock()

	if ctxErr := ctx.Err(); ctxErr != nil {
		return 0, ctxErr
	}
	if readErr != nil {
		return 0, readErr
	}
	if !ok {
		return 0, fmt.Errorf("fakeSCMCacheSourceControl: slug %s: %w", spec.Slug, ports.ErrAppNotFound)
	}
	return id, nil
}

func (f *fakeSCMCacheSourceControl) requiredChecksCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requiredChecksCallCount
}
func (f *fakeSCMCacheSourceControl) ResolveContractsFingerprint(context.Context, ports.ResolveContractsFingerprintSpec) (string, bool, error) {
	return "", false, errors.New("fakeSCMCacheSourceControl: ResolveContractsFingerprint not implemented")
}
func (f *fakeSCMCacheSourceControl) CheckRepoAccess(context.Context, ports.CheckRepoAccessSpec) (bool, error) {
	return false, errors.New("fakeSCMCacheSourceControl: CheckRepoAccess not implemented")
}

// RepoPermissions answers as this fake's CheckRepoAccess does, Pull only.
func (f *fakeSCMCacheSourceControl) RepoPermissions(ctx context.Context, spec ports.CheckRepoAccessSpec) (ports.RepoPermissions, error) {
	pull, err := f.CheckRepoAccess(ctx, spec)
	return ports.RepoPermissions{Pull: pull}, err
}
func (f *fakeSCMCacheSourceControl) GetFileContent(context.Context, ports.GetFileContentSpec) (string, string, bool, error) {
	return "", "", false, errors.New("fakeSCMCacheSourceControl: GetFileContent not implemented")
}
func (f *fakeSCMCacheSourceControl) UpdateFileContent(context.Context, ports.UpdateFileContentSpec) (string, error) {
	return "", errors.New("fakeSCMCacheSourceControl: UpdateFileContent not implemented")
}
func (f *fakeSCMCacheSourceControl) RegisterPRStack(context.Context, ports.RegisterPRStackSpec) error {
	return errors.New("fakeSCMCacheSourceControl: RegisterPRStack not implemented")
}
func (f *fakeSCMCacheSourceControl) ListMergedBetween(context.Context, ports.ListMergedBetweenSpec) ([]ports.MergedPR, bool, error) {
	return nil, false, errors.New("fakeSCMCacheSourceControl: ListMergedBetween not implemented")
}
func (f *fakeSCMCacheSourceControl) CreateBranch(context.Context, ports.CreateBranchSpec) error {
	return errors.New("fakeSCMCacheSourceControl: CreateBranch not implemented")
}
func (f *fakeSCMCacheSourceControl) MergePR(context.Context, ports.MergePRSpec) (string, error) {
	return "", errors.New("fakeSCMCacheSourceControl: MergePR not implemented")
}
func (f *fakeSCMCacheSourceControl) GetOpenPR(context.Context, string, string, int, string) (ports.OpenPR, bool, error) {
	return ports.OpenPR{}, false, errors.New("fakeSCMCacheSourceControl: GetOpenPR not implemented")
}
func (f *fakeSCMCacheSourceControl) GetPRBody(context.Context, string, string, int, string) (string, bool, error) {
	return "", false, errors.New("fakeSCMCacheSourceControl: GetPRBody not implemented")
}
func (f *fakeSCMCacheSourceControl) UpdatePRBody(context.Context, ports.UpdatePRBodySpec) error {
	return errors.New("fakeSCMCacheSourceControl: UpdatePRBody not implemented")
}

// TestSCMCache_ListOpenPRsForUser_IsolatesByExternalID proves the cache
// key (spec.GitHubExternalID) is what actually isolates one user's own
// cached PR list from another's -- SCMCache is
// constructed ONCE, process-wide, and shared across every actor's own
// inbox load; the cache key is the ENTIRE tenant-isolation boundary. A
// mutation replacing that key with a constant would make this test's own
// second call (bob) return alice's already-cached result instead of ever
// reaching bob's own fake data.
func TestSCMCache_ListOpenPRsForUser_IsolatesByExternalID(t *testing.T) {
	t.Parallel()

	fake := &fakeSCMCacheSourceControl{
		openPRsByExternalID: map[string][]ports.OpenPR{
			"alice-external-id": {{Number: 111, Title: "alice's private PR"}},
			"bob-external-id":   {{Number: 222, Title: "bob's private PR"}},
		},
	}
	cache := decisioninbox.NewSCMCache(fake, platform.DefaultTimeouts())
	now := time.Now()

	alicePRs, _, _, err := cache.ListOpenPRsForUser(context.Background(), ports.ListOpenPRsForUserSpec{GitHubExternalID: "alice-external-id"}, now)
	if err != nil {
		t.Fatalf("alice's call error = %v", err)
	}
	if len(alicePRs) != 1 || alicePRs[0].Number != 111 {
		t.Fatalf("alice's PRs = %+v, want exactly PR #111", alicePRs)
	}

	bobPRs, _, _, err := cache.ListOpenPRsForUser(context.Background(), ports.ListOpenPRsForUserSpec{GitHubExternalID: "bob-external-id"}, now)
	if err != nil {
		t.Fatalf("bob's call error = %v", err)
	}
	if len(bobPRs) != 1 || bobPRs[0].Number != 222 {
		t.Fatalf("bob's PRs = %+v, want exactly PR #222 -- got alice's own cached result instead (cache key is not isolating by external ID)", bobPRs)
	}
	for _, pr := range bobPRs {
		if pr.Number == 111 {
			t.Fatalf("bob's own result leaked alice's PR #111: %+v", bobPRs)
		}
	}

	// Both distinct external IDs must have actually reached the
	// underlying fetch -- neither a hit against the OTHER's entry.
	if got := fake.callCount("alice-external-id"); got != 1 {
		t.Errorf("alice fetch called %d times, want 1", got)
	}
	if got := fake.callCount("bob-external-id"); got != 1 {
		t.Errorf("bob fetch called %d times, want 1", got)
	}
}

// TestSCMCache_ListOpenPRsForUser_CacheHitReturnsOriginalFetchInstant
// proves a cache HIT returns the ORIGINAL fetch's own instant, never the
// hit's own later `now` ( §16.2's own "never
// presented as live truth" invariant: `return cached, now, nil` on the
// hit path would pass every OTHER existing test, since the one prior
// cache-hit coverage shared `now` between the miss and the hit call,
// making the two instants indistinguishable). A real time.Sleep between
// the two calls here makes firstAsOf and a hit-path `now` bug
// unmistakably distinguishable.
func TestSCMCache_ListOpenPRsForUser_CacheHitReturnsOriginalFetchInstant(t *testing.T) {
	t.Parallel()

	fake := &fakeSCMCacheSourceControl{
		openPRsByExternalID: map[string][]ports.OpenPR{"1": {{Number: 1}}},
	}
	cache := decisioninbox.NewSCMCache(fake, platform.DefaultTimeouts())

	_, firstAsOf, _, err := cache.ListOpenPRsForUser(context.Background(), ports.ListOpenPRsForUserSpec{GitHubExternalID: "1"}, time.Now())
	if err != nil {
		t.Fatalf("first call error = %v", err)
	}

	time.Sleep(20 * time.Millisecond)
	secondNow := time.Now()
	_, secondAsOf, _, err := cache.ListOpenPRsForUser(context.Background(), ports.ListOpenPRsForUserSpec{GitHubExternalID: "1"}, secondNow)
	if err != nil {
		t.Fatalf("second call error = %v", err)
	}

	if got := fake.callCount("1"); got != 1 {
		t.Fatalf("fetch called %d times, want 1 (the second call must be a cache hit, well within DecisionInboxSCMCacheTTL)", got)
	}
	if !secondAsOf.Equal(firstAsOf) {
		t.Errorf("second call's own asOf = %v, want %v (the ORIGINAL fetch instant) -- got the hit's own later `now` (%v) instead", secondAsOf, firstAsOf, secondNow)
	}
}

// TestSCMCache_ListOpenPRsForUser_SlowFetchDoesNotBornExpire proves a
// cache entry's own expiresAt is anchored on fetch COMPLETION, never the
// PRE-fetch `now` the caller supplied: expiresAt used to be computed from the
// pre-fetch `now` while the fetch itself could take up to
// GitHubListOpenPRsForUserTimeout (3 minutes, production) against a much
// shorter DecisionInboxSCMCacheTTL (2 minutes, production) -- a slow
// fetch for a heavy user could write an entry get() would immediately
// reject as already expired, so the cache never amortized for exactly
// the users it exists to help. This test reproduces the same SHAPE of
// bug at test-friendly durations: a fetch (200ms) that deliberately
// outlasts the TTL (50ms).
func TestSCMCache_ListOpenPRsForUser_SlowFetchDoesNotBornExpire(t *testing.T) {
	t.Parallel()

	const ttl = 50 * time.Millisecond
	const fetchDelay = 200 * time.Millisecond

	fake := &fakeSCMCacheSourceControl{
		openPRsByExternalID: map[string][]ports.OpenPR{"1": {{Number: 1}}},
		openPRsDelay:        fetchDelay,
	}
	timeouts := platform.DefaultTimeouts()
	timeouts.DecisionInboxSCMCacheTTL = ttl
	timeouts.GitHubListOpenPRsForUserTimeout = 10 * time.Second // plenty of headroom over fetchDelay
	cache := decisioninbox.NewSCMCache(fake, timeouts)

	preFetchNow := time.Now()
	_, _, _, err := cache.ListOpenPRsForUser(context.Background(), ports.ListOpenPRsForUserSpec{GitHubExternalID: "1"}, preFetchNow)
	if err != nil {
		t.Fatalf("first call error = %v", err)
	}
	if got := fake.callCount("1"); got != 1 {
		t.Fatalf("fetch called %d times after first call, want 1", got)
	}

	// A realistic, immediate follow-up request: `now` captured fresh,
	// right after the first call returns.
	secondNow := time.Now()
	if !secondNow.After(preFetchNow.Add(ttl)) {
		t.Fatalf("test setup invariant violated: the fetch (%s) must outlast the TTL (%s) for this test to actually exercise the bug -- preFetchNow=%v secondNow=%v", fetchDelay, ttl, preFetchNow, secondNow)
	}

	_, _, _, err = cache.ListOpenPRsForUser(context.Background(), ports.ListOpenPRsForUserSpec{GitHubExternalID: "1"}, secondNow)
	if err != nil {
		t.Fatalf("second call error = %v", err)
	}
	if got := fake.callCount("1"); got != 1 {
		t.Errorf("fetch called %d times after second call, want 1 (still a cache hit -- expiresAt must be anchored on fetch COMPLETION, not the pre-fetch `now`)", got)
	}
}

// TestSCMCache_ListOpenPRsForUser_TruncatedResultIsNeitherHiddenNorCached
// proves TWO facts that were previously
// untested (this method's own fake used to hardcode truncated=false and
// never error): (1) SCMCache.ListOpenPRsForUser's own truncated return
// actually surfaces the underlying port's truncated=true (rather than
// silently dropping it, which the type signature alone does not prove --
// a mutation returning a hardcoded `false` here would still compile); and
// (2) a truncated result is NEVER cached -- a second call moments later,
// still well within the TTL, must re-fetch live rather than serving a
// cache hit, since caching a known-partial read would silently present it
// as confirmed-complete for the rest of the TTL window.
func TestSCMCache_ListOpenPRsForUser_TruncatedResultIsNeitherHiddenNorCached(t *testing.T) {
	t.Parallel()

	fake := &fakeSCMCacheSourceControl{
		openPRsByExternalID: map[string][]ports.OpenPR{"1": {{Number: 1}}},
		openPRsTruncated:    true,
	}
	cache := decisioninbox.NewSCMCache(fake, platform.DefaultTimeouts())
	now := time.Now()

	prs, _, truncated, err := cache.ListOpenPRsForUser(context.Background(), ports.ListOpenPRsForUserSpec{GitHubExternalID: "1"}, now)
	if err != nil {
		t.Fatalf("first call error = %v", err)
	}
	if !truncated {
		t.Error("truncated = false, want true (the underlying SourceControl call reported truncated=true)")
	}
	if len(prs) != 1 {
		t.Errorf("prs = %+v, want the best-effort partial result still returned, never blanked out", prs)
	}

	// A second call moments later, still well inside the TTL, must NOT be
	// a cache hit.
	_, _, _, err = cache.ListOpenPRsForUser(context.Background(), ports.ListOpenPRsForUserSpec{GitHubExternalID: "1"}, now)
	if err != nil {
		t.Fatalf("second call error = %v", err)
	}
	if got := fake.callCount("1"); got != 2 {
		t.Errorf("fetch called %d times, want 2 (a truncated result must never be cached, so the second call must re-fetch live rather than hit)", got)
	}
}

// TestSCMCache_ListOpenPRsForUser_PropagatesUnderlyingError adds error
// injection alongside the truncated-result coverage above -- the fake
// never errored before this test.
func TestSCMCache_ListOpenPRsForUser_PropagatesUnderlyingError(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("boom: github is down")
	fake := &fakeSCMCacheSourceControl{openPRsErr: wantErr}
	cache := decisioninbox.NewSCMCache(fake, platform.DefaultTimeouts())

	_, _, _, err := cache.ListOpenPRsForUser(context.Background(), ports.ListOpenPRsForUserSpec{GitHubExternalID: "1"}, time.Now())
	if err == nil {
		t.Fatal("ListOpenPRsForUser() error = nil, want the underlying SourceControl error wrapped")
	}
	if !errors.Is(err, wantErr) {
		t.Errorf("ListOpenPRsForUser() error = %v, want it to wrap %v", err, wantErr)
	}
}

// TestSCMCache_ResolveCodeOwners_SlowFetchDoesNotBornExpire is the P2-2
// regression test: the "born-expired entries"
// fix (anchoring expiresAt/asOf on fetch COMPLETION, not the caller's
// pre-fetch `now`) was previously applied ONLY to the openPRs cache --
// ResolveCodeOwners still anchored both on the pre-fetch `now`, stale by
// the whole duration of whichever call races against it inside the SAME
// Build (typically the openPRs fetch that precedes it). Mirrors
// TestSCMCache_ListOpenPRsForUser_SlowFetchDoesNotBornExpire above exactly,
// at the same test-friendly durations, for ResolveCodeOwners instead.
func TestSCMCache_ResolveCodeOwners_SlowFetchDoesNotBornExpire(t *testing.T) {
	t.Parallel()

	const ttl = 50 * time.Millisecond
	const fetchDelay = 200 * time.Millisecond

	fake := &fakeSCMCacheSourceControl{codeOwnersDelay: fetchDelay}
	timeouts := platform.DefaultTimeouts()
	timeouts.DecisionInboxSCMCacheTTL = ttl
	timeouts.GitHubResolveCodeOwnersTimeout = 10 * time.Second // plenty of headroom over fetchDelay
	cache := decisioninbox.NewSCMCache(fake, timeouts)

	spec := ports.ResolveCodeOwnersSpec{Owner: "acme", Repo: "widgets", Ref: "main", Paths: []string{"x.go"}}

	preFetchNow := time.Now()
	_, _, err := cache.ResolveCodeOwners(context.Background(), spec, preFetchNow)
	if err != nil {
		t.Fatalf("first call error = %v", err)
	}
	if got := fake.codeOwnersCalls(); got != 1 {
		t.Fatalf("fetch called %d times after first call, want 1", got)
	}

	// A realistic, immediate follow-up request: `now` captured fresh,
	// right after the first call returns.
	secondNow := time.Now()
	if !secondNow.After(preFetchNow.Add(ttl)) {
		t.Fatalf("test setup invariant violated: the fetch (%s) must outlast the TTL (%s) for this test to actually exercise the bug -- preFetchNow=%v secondNow=%v", fetchDelay, ttl, preFetchNow, secondNow)
	}

	_, _, err = cache.ResolveCodeOwners(context.Background(), spec, secondNow)
	if err != nil {
		t.Fatalf("second call error = %v", err)
	}
	if got := fake.codeOwnersCalls(); got != 1 {
		t.Errorf("fetch called %d times after second call, want 1 (still a cache hit -- expiresAt must be anchored on fetch COMPLETION, not the pre-fetch `now`)", got)
	}
}

// TestSCMCache_ResolveBranchSHA_CacheHitWithinTTL is D2's own regression
// test (second adversarial-review round): a second call for the SAME
// (owner, repo, branch) within DecisionInboxSCMCacheTTL must be served
// from cache -- exactly one live fetch, mirroring TestSCMCache_
// ListOpenPRsForUser_CacheHitReturnsOriginalFetchInstant's own identical
// shape one method further.
func TestSCMCache_ResolveBranchSHA_CacheHitWithinTTL(t *testing.T) {
	t.Parallel()

	fake := &fakeSCMCacheSourceControl{resolveBranchSHA: "sha-abc123"}
	cache := decisioninbox.NewSCMCache(fake, platform.DefaultTimeouts())
	spec := ports.ResolveBranchSHASpec{Owner: "acme", Repo: "widgets", Branch: "main", Token: "tok"}

	now := time.Now()
	sha1, _, err := cache.ResolveBranchSHA(context.Background(), spec, now)
	if err != nil {
		t.Fatalf("first call error = %v", err)
	}
	if sha1 != "sha-abc123" {
		t.Errorf("first call sha = %q, want %q", sha1, "sha-abc123")
	}
	if got := fake.resolveBranchSHACalls(); got != 1 {
		t.Fatalf("fetch called %d times after first call, want 1", got)
	}

	sha2, _, err := cache.ResolveBranchSHA(context.Background(), spec, now.Add(time.Second))
	if err != nil {
		t.Fatalf("second call error = %v", err)
	}
	if sha2 != "sha-abc123" {
		t.Errorf("second call sha = %q, want %q (cached)", sha2, "sha-abc123")
	}
	if got := fake.resolveBranchSHACalls(); got != 1 {
		t.Errorf("fetch called %d times after second call, want 1 (still a cache hit)", got)
	}
}

// TestSCMCache_ResolveBranchSHA_ExpiredEntryRefetches proves the OTHER
// half: a call past DecisionInboxSCMCacheTTL genuinely re-fetches, rather
// than serving a stale, expired entry forever.
//
// Uses a REAL clock throughout (G2, fourth adversarial-review round --
// the previous version of this test used a fully injected, arbitrary
// 2026 date instead, on the theory that ResolveBranchSHA's own
// fetchedAt was anchored on that SAME injected `now` parameter; E9's
// clock change did anchor it there, which is exactly the "born-expired
// entries" bug this same file documents as fixed for ResolveBranchSHA's
// two sibling cache methods -- fetchedAt is now, correctly, a real
// fetch-completion instant, mirroring TestSCMCache_
// ListOpenPRsForUser_CacheHitReturnsOriginalFetchInstant's own identical
// "a real time.Sleep between the two calls" precedent immediately above
// in this file, rather than a second, decoupled logical clock this
// method no longer has).
func TestSCMCache_ResolveBranchSHA_ExpiredEntryRefetches(t *testing.T) {
	t.Parallel()

	fake := &fakeSCMCacheSourceControl{resolveBranchSHA: "sha-abc123"}
	timeouts := platform.DefaultTimeouts()
	timeouts.DecisionInboxSCMCacheTTL = 20 * time.Millisecond
	cache := decisioninbox.NewSCMCache(fake, timeouts)
	spec := ports.ResolveBranchSHASpec{Owner: "acme", Repo: "widgets", Branch: "main", Token: "tok"}

	if _, _, err := cache.ResolveBranchSHA(context.Background(), spec, time.Now()); err != nil {
		t.Fatalf("first call error = %v", err)
	}

	fake.mu.Lock()
	fake.resolveBranchSHA = "sha-def456"
	fake.mu.Unlock()

	time.Sleep(40 * time.Millisecond) // safely past DecisionInboxSCMCacheTTL above
	sha2, asOf2, err := cache.ResolveBranchSHA(context.Background(), spec, time.Now())
	if err != nil {
		t.Fatalf("second call error = %v", err)
	}
	if sha2 != "sha-def456" {
		t.Errorf("second call (past TTL) sha = %q, want %q (a fresh live fetch, not the expired cached value)", sha2, "sha-def456")
	}
	if asOf2.IsZero() {
		t.Error("second call asOf is zero, want a real fetch-completion instant")
	}
	if got := fake.resolveBranchSHACalls(); got != 2 {
		t.Errorf("fetch called %d times, want 2 (the second call must genuinely re-fetch)", got)
	}
}

// TestSCMCache_ResolveBranchSHA_SlowFetchDoesNotBornExpire is G2's own
// regression test (fourth adversarial-review round): the IDENTICAL
// "born-expired entries" fix already proven for ListOpenPRsForUser/
// ResolveCodeOwners above, for ResolveBranchSHA instead -- a round-3
// (E9) clock change anchored this method's own fetchedAt on the
// caller's PRE-fetch `now` parameter rather than fetch completion,
// reintroducing the bug this file otherwise documents as fixed. Mirrors
// TestSCMCache_ListOpenPRsForUser_SlowFetchDoesNotBornExpire exactly, at
// the same test-friendly durations, for ResolveBranchSHA.
func TestSCMCache_ResolveBranchSHA_SlowFetchDoesNotBornExpire(t *testing.T) {
	t.Parallel()

	const ttl = 50 * time.Millisecond
	const fetchDelay = 200 * time.Millisecond

	fake := &fakeSCMCacheSourceControl{resolveBranchSHA: "sha-abc123", resolveBranchSHADelay: fetchDelay}
	timeouts := platform.DefaultTimeouts()
	timeouts.DecisionInboxSCMCacheTTL = ttl
	timeouts.DecisionInboxResolveBranchSHATimeout = 10 * time.Second // plenty of headroom over fetchDelay
	cache := decisioninbox.NewSCMCache(fake, timeouts)
	spec := ports.ResolveBranchSHASpec{Owner: "acme", Repo: "widgets", Branch: "main", Token: "tok"}

	preFetchNow := time.Now()
	_, _, err := cache.ResolveBranchSHA(context.Background(), spec, preFetchNow)
	if err != nil {
		t.Fatalf("first call error = %v", err)
	}
	if got := fake.resolveBranchSHACalls(); got != 1 {
		t.Fatalf("fetch called %d times after first call, want 1", got)
	}

	// A realistic, immediate follow-up request: `now` captured fresh,
	// right after the first call returns.
	secondNow := time.Now()
	if !secondNow.After(preFetchNow.Add(ttl)) {
		t.Fatalf("test setup invariant violated: the fetch (%s) must outlast the TTL (%s) for this test to actually exercise the bug -- preFetchNow=%v secondNow=%v", fetchDelay, ttl, preFetchNow, secondNow)
	}

	_, _, err = cache.ResolveBranchSHA(context.Background(), spec, secondNow)
	if err != nil {
		t.Fatalf("second call error = %v", err)
	}
	if got := fake.resolveBranchSHACalls(); got != 1 {
		t.Errorf("fetch called %d times after second call, want 1 (still a cache hit -- expiresAt must be anchored on fetch COMPLETION, not the pre-fetch `now`)", got)
	}
}

// TestSCMCache_ResolveBranchSHA_PropagatesUnderlyingError mirrors
// TestSCMCache_ListOpenPRsForUser_PropagatesUnderlyingError one method
// further.
func TestSCMCache_ResolveBranchSHA_PropagatesUnderlyingError(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("boom: github is down")
	fake := &fakeSCMCacheSourceControl{resolveBranchSHAErr: wantErr}
	cache := decisioninbox.NewSCMCache(fake, platform.DefaultTimeouts())

	_, _, err := cache.ResolveBranchSHA(context.Background(), ports.ResolveBranchSHASpec{Owner: "acme", Repo: "widgets", Branch: "main"}, time.Now())
	if err == nil {
		t.Fatal("ResolveBranchSHA() error = nil, want the underlying SourceControl error wrapped")
	}
	if !errors.Is(err, wantErr) {
		t.Errorf("ResolveBranchSHA() error = %v, want it to wrap %v", err, wantErr)
	}
}

// TestSCMCache_IsAncestor_CacheHitWithinTTL is D3's own regression test
// (second adversarial-review round): a second call for the SAME (owner,
// repo, ancestor, descendant) tuple within DecisionInboxSCMCacheTTL must
// be served from cache -- exactly one live call.
func TestSCMCache_IsAncestor_CacheHitWithinTTL(t *testing.T) {
	t.Parallel()

	fake := &fakeSCMCacheSourceControl{isAncestorResult: true}
	cache := decisioninbox.NewSCMCache(fake, platform.DefaultTimeouts())
	spec := ports.IsAncestorSpec{Owner: "acme", Repo: "widgets", Ancestor: "sha-old", Descendant: "sha-new", Token: "tok"}

	now := time.Now()
	got1, err := cache.IsAncestor(context.Background(), spec, now)
	if err != nil {
		t.Fatalf("first call error = %v", err)
	}
	if !got1 {
		t.Error("first call = false, want true")
	}
	if got := fake.isAncestorCalls(); got != 1 {
		t.Fatalf("fetch called %d times after first call, want 1", got)
	}

	got2, err := cache.IsAncestor(context.Background(), spec, now.Add(time.Second))
	if err != nil {
		t.Fatalf("second call error = %v", err)
	}
	if !got2 {
		t.Error("second call = false, want true (cached)")
	}
	if got := fake.isAncestorCalls(); got != 1 {
		t.Errorf("fetch called %d times after second call, want 1 (still a cache hit)", got)
	}
}

// TestSCMCache_IsAncestor_SlowFetchDoesNotBornExpire is G2's own
// regression test (fourth adversarial-review round), mirroring
// TestSCMCache_ResolveBranchSHA_SlowFetchDoesNotBornExpire one cached
// method further -- IsAncestor's own fetchedAt had the identical E9
// clock-anchoring bug (its own doc comment explicitly claimed to mirror
// ResolveBranchSHA's fix, which made the claim false the moment E9
// changed ResolveBranchSHA's own anchor without this method following).
// IsAncestor returns no asOf to its own caller, so this test can only
// observe the bug through the cache's own call count, exactly like
// ListOpenPRsForUser/ResolveCodeOwners' own identical tests above.
func TestSCMCache_IsAncestor_SlowFetchDoesNotBornExpire(t *testing.T) {
	t.Parallel()

	const ttl = 50 * time.Millisecond
	const fetchDelay = 200 * time.Millisecond

	fake := &fakeSCMCacheSourceControl{isAncestorResult: true, isAncestorDelay: fetchDelay}
	timeouts := platform.DefaultTimeouts()
	timeouts.DecisionInboxSCMCacheTTL = ttl
	timeouts.DecisionInboxIsAncestorTimeout = 10 * time.Second // plenty of headroom over fetchDelay
	cache := decisioninbox.NewSCMCache(fake, timeouts)
	spec := ports.IsAncestorSpec{Owner: "acme", Repo: "widgets", Ancestor: "sha-old", Descendant: "sha-new", Token: "tok"}

	preFetchNow := time.Now()
	if _, err := cache.IsAncestor(context.Background(), spec, preFetchNow); err != nil {
		t.Fatalf("first call error = %v", err)
	}
	if got := fake.isAncestorCalls(); got != 1 {
		t.Fatalf("fetch called %d times after first call, want 1", got)
	}

	// A realistic, immediate follow-up request: `now` captured fresh,
	// right after the first call returns.
	secondNow := time.Now()
	if !secondNow.After(preFetchNow.Add(ttl)) {
		t.Fatalf("test setup invariant violated: the fetch (%s) must outlast the TTL (%s) for this test to actually exercise the bug -- preFetchNow=%v secondNow=%v", fetchDelay, ttl, preFetchNow, secondNow)
	}

	if _, err := cache.IsAncestor(context.Background(), spec, secondNow); err != nil {
		t.Fatalf("second call error = %v", err)
	}
	if got := fake.isAncestorCalls(); got != 1 {
		t.Errorf("fetch called %d times after second call, want 1 (still a cache hit -- expiresAt must be anchored on fetch COMPLETION, not the pre-fetch `now`)", got)
	}
}

// TestSCMCache_IsAncestor_PropagatesUnderlyingError mirrors
// TestSCMCache_ResolveBranchSHA_PropagatesUnderlyingError one method
// further.
func TestSCMCache_IsAncestor_PropagatesUnderlyingError(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("boom: github is down")
	fake := &fakeSCMCacheSourceControl{isAncestorErr: wantErr}
	cache := decisioninbox.NewSCMCache(fake, platform.DefaultTimeouts())

	_, err := cache.IsAncestor(context.Background(), ports.IsAncestorSpec{Owner: "acme", Repo: "widgets", Ancestor: "a", Descendant: "b"}, time.Now())
	if err == nil {
		t.Fatal("IsAncestor() error = nil, want the underlying SourceControl error wrapped")
	}
	if !errors.Is(err, wantErr) {
		t.Errorf("IsAncestor() error = %v, want it to wrap %v", err, wantErr)
	}
}

// TestSCMCache_ListRequiredChecks covers the read model's cached copy of a
// base branch's required checks (§21.2): one read per base branch per TTL,
// shared by every caller whatever credential it passes; a failed read
// returned as an error and never cached -- a cached failure, or a cached
// empty "requires nothing", would stand for a whole TTL -- and the read
// bounded by DecisionInboxRequiredChecksTimeout.
func TestSCMCache_ListRequiredChecks(t *testing.T) {
	t.Parallel()

	build := []ports.RequiredCheck{{Name: "build", AppID: 7}}
	lint := []ports.RequiredCheck{{Name: "lint"}}
	spec := func(branch, token string) ports.ListRequiredChecksSpec {
		return ports.ListRequiredChecksSpec{Owner: "acme", Repo: "widgets", Branch: branch, Token: token}
	}
	specIn := func(owner, repo string) ports.ListRequiredChecksSpec {
		return ports.ListRequiredChecksSpec{Owner: owner, Repo: repo, Branch: "main", Token: "bot"}
	}
	widgetsMain := map[string][]ports.RequiredCheck{"acme/widgets@main": build}

	tests := []struct {
		name      string
		fake      *fakeSCMCacheSourceControl
		timeouts  func(*platform.Timeouts)
		calls     []ports.ListRequiredChecksSpec
		offsets   []time.Duration
		wantErrs  []bool
		wantLast  []ports.RequiredCheck
		wantReads int
	}{
		{
			name:      "a second read of the same base within the TTL is a cache hit, whatever the token",
			fake:      &fakeSCMCacheSourceControl{requiredChecksByBase: widgetsMain},
			calls:     []ports.ListRequiredChecksSpec{spec("main", "bot"), spec("main", "someone-else")},
			offsets:   []time.Duration{0, time.Second},
			wantErrs:  []bool{false, false},
			wantLast:  build,
			wantReads: 1,
		},
		{
			name:      "another base branch is its own entry",
			fake:      &fakeSCMCacheSourceControl{requiredChecksByBase: widgetsMain},
			calls:     []ports.ListRequiredChecksSpec{spec("main", "bot"), spec("release", "bot")},
			offsets:   []time.Duration{0, time.Second},
			wantErrs:  []bool{false, false},
			wantLast:  nil,
			wantReads: 2,
		},
		{
			name:      "another repository with the same base branch name is its own entry",
			fake:      &fakeSCMCacheSourceControl{requiredChecksByBase: map[string][]ports.RequiredCheck{"acme/widgets@main": build, "acme/gadgets@main": lint}},
			calls:     []ports.ListRequiredChecksSpec{specIn("acme", "widgets"), specIn("acme", "gadgets")},
			offsets:   []time.Duration{0, time.Second},
			wantErrs:  []bool{false, false},
			wantLast:  lint,
			wantReads: 2,
		},
		{
			name:      "another owner's repository of the same name is its own entry",
			fake:      &fakeSCMCacheSourceControl{requiredChecksByBase: map[string][]ports.RequiredCheck{"acme/widgets@main": build, "other/widgets@main": lint}},
			calls:     []ports.ListRequiredChecksSpec{specIn("acme", "widgets"), specIn("other", "widgets")},
			offsets:   []time.Duration{0, time.Second},
			wantErrs:  []bool{false, false},
			wantLast:  lint,
			wantReads: 2,
		},
		{
			name:      "an expired entry is read again",
			fake:      &fakeSCMCacheSourceControl{requiredChecksByBase: widgetsMain},
			calls:     []ports.ListRequiredChecksSpec{spec("main", "bot"), spec("main", "bot")},
			offsets:   []time.Duration{0, time.Hour},
			wantErrs:  []bool{false, false},
			wantLast:  build,
			wantReads: 2,
		},
		{
			name:      "a failed read is returned and never cached",
			fake:      &fakeSCMCacheSourceControl{requiredChecksErr: errors.New("boom: github is down")},
			calls:     []ports.ListRequiredChecksSpec{spec("main", "bot"), spec("main", "bot")},
			offsets:   []time.Duration{0, time.Second},
			wantErrs:  []bool{true, true},
			wantReads: 2,
		},
		{
			name:      "the read runs under DecisionInboxRequiredChecksTimeout",
			fake:      &fakeSCMCacheSourceControl{requiredChecksByBase: widgetsMain},
			timeouts:  func(to *platform.Timeouts) { to.DecisionInboxRequiredChecksTimeout = 0 },
			calls:     []ports.ListRequiredChecksSpec{spec("main", "bot")},
			offsets:   []time.Duration{0},
			wantErrs:  []bool{true},
			wantReads: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			timeouts := platform.DefaultTimeouts()
			if tc.timeouts != nil {
				tc.timeouts(&timeouts)
			}
			cache := decisioninbox.NewSCMCache(tc.fake, timeouts)
			now := time.Now()
			var last []ports.RequiredCheck
			for i, call := range tc.calls {
				got, err := cache.ListRequiredChecks(context.Background(), call, now.Add(tc.offsets[i]))
				if (err != nil) != tc.wantErrs[i] {
					t.Fatalf("call %d: ListRequiredChecks() error = %v, want error %v", i, err, tc.wantErrs[i])
				}
				last = got
			}
			if !tc.wantErrs[len(tc.wantErrs)-1] && !reflect.DeepEqual(last, tc.wantLast) {
				t.Errorf("last ListRequiredChecks() = %+v, want %+v", last, tc.wantLast)
			}
			if got := tc.fake.requiredChecksCalls(); got != tc.wantReads {
				t.Errorf("underlying reads = %d, want %d", got, tc.wantReads)
			}
		})
	}
}

// TestSCMCache_ResolveAppID pins SCMCache.ResolveAppID (§21.2, the App
// behind a commit status): the id the port answers; a slug naming no App
// still ErrAppNotFound through the wrapping, a failed read an error that
// is not; and each call bounded by DecisionInboxResolveAppIDTimeout. The
// adapter keeps each answer for its TTL, so nothing is cached here.
func TestSCMCache_ResolveAppID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		apps         map[string]int64
		readErr      error
		timeouts     func(*platform.Timeouts)
		slug         string
		wantID       int64
		wantErr      bool
		wantNotFound bool
		wantReads    int
	}{
		{name: "an App the port identifies is answered", apps: map[string]int64{"coverage": 254}, slug: "coverage", wantID: 254, wantReads: 1},
		{name: "a slug naming no App stays ErrAppNotFound through the wrapping", apps: map[string]int64{"coverage": 254}, slug: "other-ci", wantErr: true, wantNotFound: true, wantReads: 1},
		{name: "a failed read is an error, not ErrAppNotFound", apps: map[string]int64{"coverage": 254}, readErr: errors.New("apps: http 502"), slug: "coverage", wantErr: true, wantReads: 1},
		{
			name:      "the read runs under DecisionInboxResolveAppIDTimeout",
			apps:      map[string]int64{"coverage": 254},
			timeouts:  func(to *platform.Timeouts) { to.DecisionInboxResolveAppIDTimeout = 0 },
			slug:      "coverage",
			wantErr:   true,
			wantReads: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			timeouts := platform.DefaultTimeouts()
			if tc.timeouts != nil {
				tc.timeouts(&timeouts)
			}
			fake := &fakeSCMCacheSourceControl{appIDsBySlug: tc.apps, appIDErr: tc.readErr}
			id, err := decisioninbox.NewSCMCache(fake, timeouts).ResolveAppID(context.Background(), ports.ResolveAppIDSpec{Slug: tc.slug, Token: "bot"})
			if (err != nil) != tc.wantErr || id != tc.wantID {
				t.Errorf("ResolveAppID() = (%d, %v), want (%d, error %v)", id, err, tc.wantID, tc.wantErr)
			}
			if got := errors.Is(err, ports.ErrAppNotFound); got != tc.wantNotFound {
				t.Errorf("errors.Is(err, ErrAppNotFound) = %v, want %v (err %v)", got, tc.wantNotFound, err)
			}
			fake.mu.Lock()
			reads := fake.appIDCallCount
			fake.mu.Unlock()
			if reads != tc.wantReads {
				t.Errorf("underlying reads = %d, want %d", reads, tc.wantReads)
			}
		})
	}
}

// TestSCMCache_FreshnessReads drives reviewfreshness.ReadLive through the
// cache's view of its two calls, as the decision inbox's read model does
// (computeRealEligibility, §21.1b): a pull request whose base moved forward,
// stacked on a link that moved forward too, so all four of ReadLive's calls
// run. A second read within the TTL is served whole from the cache, with the
// same facts; a failed read is never cached, so the next read asks again.
func TestSCMCache_FreshnessReads(t *testing.T) {
	t.Parallel()

	recorded := reviewverdict.Context{BaseRef: "main", BaseSHA: "old-main", AncestorChain: []review.AncestorLink{{Ref: "parent", SHA: "old-parent"}}}
	target := ports.OpenPR{Owner: "acme", Repo: "widgets", Number: 7, HeadSHA: "head", BaseRef: "main", AncestorChain: []ports.PRAncestorLink{{Ref: "parent", SHA: "a-cached-sha-never-read"}}}
	wantFacts := reviewfreshness.LiveFacts{
		HeadSHA: "head", BaseRef: "main", BaseSHA: "new",
		AncestorChain:              []review.AncestorLink{{Ref: "parent", SHA: "new"}},
		BaseAdvancedWithoutRewrite: true, AncestorChainAdvancedWithoutRewrite: true,
	}

	tests := []struct {
		name        string
		resolveErr  error
		wantFailure reviewfreshness.Step
		// wantResolves/wantAncestry are the port's calls over both reads.
		wantResolves, wantAncestry int
	}{
		{name: "a second read within the TTL is served from the cache", wantResolves: 2, wantAncestry: 2},
		{name: "a failed read is never cached", resolveErr: errors.New("boom: http 502"), wantFailure: reviewfreshness.StepResolveBase, wantResolves: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeSCMCacheSourceControl{resolveBranchSHA: "new", resolveBranchSHAErr: tc.resolveErr, isAncestorResult: true}
			timeouts := platform.DefaultTimeouts()
			cache := decisioninbox.NewSCMCache(fake, timeouts)
			now := time.Now()
			for _, at := range []time.Time{now, now.Add(timeouts.DecisionInboxSCMCacheTTL / 2)} {
				live, failure := reviewfreshness.ReadLive(context.Background(), timeouts, cache.FreshnessReads(at), "tok", target, recorded)
				if tc.wantFailure != "" {
					if failure == nil || failure.Step != tc.wantFailure {
						t.Fatalf("ReadLive() failure = %+v, want step %s", failure, tc.wantFailure)
					}
					continue
				}
				if failure != nil {
					t.Fatalf("ReadLive() failure = %+v, want none", failure)
				}
				if !reflect.DeepEqual(live, wantFacts) {
					t.Errorf("ReadLive() = %+v, want %+v", live, wantFacts)
				}
			}
			if got := fake.resolveBranchSHACalls(); got != tc.wantResolves {
				t.Errorf("ResolveBranchSHA calls = %d, want %d", got, tc.wantResolves)
			}
			if got := fake.isAncestorCalls(); got != tc.wantAncestry {
				t.Errorf("IsAncestor calls = %d, want %d", got, tc.wantAncestry)
			}
			if tc.resolveErr == nil {
				// The resolved branch is the one named: the view keeps no
				// default-branch resolution of its own.
				if _, branch, err := cache.FreshnessReads(now).ResolveBranchSHA(context.Background(), ports.ResolveBranchSHASpec{Owner: "acme", Repo: "widgets", Branch: "main"}); err != nil || branch != "main" {
					t.Errorf("FreshnessReads().ResolveBranchSHA() = (branch %q, err %v), want (main, nil)", branch, err)
				}
			}
		})
	}
}
