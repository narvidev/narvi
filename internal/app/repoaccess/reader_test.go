package repoaccess

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/platform"
)

// fakeCodeHost answers RepoPermissions per (token, "owner/repo"): an
// error from errs first, then answers, and otherwise "cannot read". It
// embeds the port so any other method panics if called.
type fakeCodeHost struct {
	ports.SourceControl

	mu        sync.Mutex
	answers   map[string]ports.RepoPermissions
	errs      map[string]error
	calls     []ports.CheckRepoAccessSpec
	deadlines []time.Duration
	block     bool // wait for ctx to end, then return its error
}

func (f *fakeCodeHost) RepoPermissions(ctx context.Context, spec ports.CheckRepoAccessSpec) (ports.RepoPermissions, error) {
	f.mu.Lock()
	f.calls = append(f.calls, spec)
	if d, ok := ctx.Deadline(); ok {
		f.deadlines = append(f.deadlines, time.Until(d))
	}
	block := f.block
	key := spec.Token + " " + spec.Owner + "/" + spec.Repo
	err, hasErr := f.errs[key]
	answer := f.answers[key]
	f.mu.Unlock()
	if block {
		// As the adapter reports a request that never completed.
		<-ctx.Done()
		return ports.RepoPermissions{}, fmt.Errorf("%w: %w", ports.ErrCodeHostUnavailable, ctx.Err())
	}
	if hasErr {
		return ports.RepoPermissions{}, err
	}
	return answer, nil
}

func (f *fakeCodeHost) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// clock is a settable time source.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func newTestReader(host ports.SourceControl) (*Reader, *clock) {
	c := &clock{now: time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)}
	return New(host, platform.DefaultTimeouts(), c.Now), c
}

func tokenFn(tok string) func() (string, error) {
	return func() (string, error) { return tok, nil }
}

// TestReader_Permissions_ZeroValuesAndAnswers is the table of every
// outcome of one question: the answer or the error, whether the code
// host was asked, and whether the next identical question is served from
// the cache.
func TestReader_Permissions_ZeroValuesAndAnswers(t *testing.T) {
	authErr := fmt.Errorf("githubapi: http 401: Bad credentials: %w", ports.ErrAuthenticationFailed)
	rateErr := fmt.Errorf("githubapi: rate limited: %w", ports.ErrRateLimited)
	tests := []struct {
		name       string
		user       string
		token      func() (string, error)
		host       *fakeCodeHost
		nilHost    bool
		want       ports.RepoPermissions
		wantErr    error // nil: an answer
		wantAsked  int
		wantCached bool // the second identical question is a cache hit
	}{
		{name: "readable with push", user: "u1", token: tokenFn("t1"),
			host: &fakeCodeHost{answers: map[string]ports.RepoPermissions{"t1 acme/widgets": {Pull: true, Push: true}}},
			want: ports.RepoPermissions{Pull: true, Push: true}, wantAsked: 1, wantCached: true},
		{name: "readable without push", user: "u1", token: tokenFn("t1"),
			host: &fakeCodeHost{answers: map[string]ports.RepoPermissions{"t1 acme/widgets": {Pull: true}}},
			want: ports.RepoPermissions{Pull: true}, wantAsked: 1, wantCached: true},
		{name: "not readable is an answer, cached", user: "u1", token: tokenFn("t1"),
			host: &fakeCodeHost{}, want: ports.RepoPermissions{}, wantAsked: 1, wantCached: true},
		{name: "push without pull reads as nothing", user: "u1", token: tokenFn("t1"),
			host: &fakeCodeHost{answers: map[string]ports.RepoPermissions{"t1 acme/widgets": {Push: true}}},
			want: ports.RepoPermissions{}, wantAsked: 1, wantCached: true},
		{name: "a refused token is not cached", user: "u1", token: tokenFn("t1"),
			host:    &fakeCodeHost{errs: map[string]error{"t1 acme/widgets": authErr}},
			wantErr: ports.ErrAuthenticationFailed, wantAsked: 1},
		{name: "a rate limit is no answer, not cached", user: "u1", token: tokenFn("t1"),
			host:    &fakeCodeHost{errs: map[string]error{"t1 acme/widgets": rateErr}},
			wantErr: ErrNoAnswer, wantAsked: 1},
		{name: "a 5xx is no answer, not cached", user: "u1", token: tokenFn("t1"),
			host:    &fakeCodeHost{errs: map[string]error{"t1 acme/widgets": fmt.Errorf("githubapi: http 502: %w", ports.ErrCodeHostUnavailable)}},
			wantErr: ErrNoAnswer, wantAsked: 1},
		{name: "an answer about the request alone is no answer, not cached", user: "u1", token: tokenFn("t1"),
			host:    &fakeCodeHost{errs: map[string]error{"t1 acme/widgets": errors.New("githubapi: http 422: Unprocessable")}},
			wantErr: ErrNoAnswer, wantAsked: 1},
		{name: "no token: the code host is never asked", user: "u1",
			token:   func() (string, error) { return "", errors.New("no github identity") },
			host:    &fakeCodeHost{},
			wantErr: errors.New("no github identity"), wantAsked: 0},
		{name: "an empty token is never sent", user: "u1", token: tokenFn(""),
			host: &fakeCodeHost{}, wantErr: ErrEmptyToken, wantAsked: 0},
		{name: "no user", user: "", token: tokenFn("t1"),
			host: &fakeCodeHost{}, wantErr: ErrNoUser, wantAsked: 0},
		{name: "no code host", user: "u1", token: tokenFn("t1"),
			nilHost: true, wantErr: ErrNoCodeHost},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var host ports.SourceControl
			if !tc.nilHost {
				host = tc.host
			}
			r, _ := newTestReader(host)
			for round := 0; round < 2; round++ {
				answer, err := r.Permissions(context.Background(), tc.user, "acme", "widgets", tc.token)
				if tc.wantErr != nil {
					if err == nil {
						t.Fatalf("round %d: Permissions = %+v, want error %v", round, answer, tc.wantErr)
					}
					if !errors.Is(err, tc.wantErr) && err.Error() != "repoaccess: token: "+tc.wantErr.Error() {
						t.Fatalf("round %d: Permissions error = %v, want %v", round, err, tc.wantErr)
					}
					if answer != (Answer{}) {
						t.Fatalf("round %d: Permissions answer = %+v alongside an error, want the zero Answer", round, answer)
					}
					continue
				}
				if err != nil {
					t.Fatalf("round %d: Permissions error = %v, want an answer", round, err)
				}
				if answer.Permissions != tc.want {
					t.Fatalf("round %d: Permissions = %+v, want %+v", round, answer.Permissions, tc.want)
				}
				if wantCached := round == 1 && tc.wantCached; answer.Cached != wantCached {
					t.Fatalf("round %d: Cached = %v, want %v", round, answer.Cached, wantCached)
				}
			}
			if tc.host == nil {
				return
			}
			wantCalls := tc.wantAsked
			if !tc.wantCached {
				wantCalls = 2 * tc.wantAsked
			}
			if got := tc.host.callCount(); got != wantCalls {
				t.Fatalf("code host asked %d times over two identical questions, want %d", got, wantCalls)
			}
		})
	}
}

// TestReader_CacheKey_IsPerUserAndCaseInsensitive pins the cache key:
// (user id, full name without regard to case). One user's answer never
// serves another; two spellings of one repository share one entry.
func TestReader_CacheKey_IsPerUserAndCaseInsensitive(t *testing.T) {
	host := &fakeCodeHost{answers: map[string]ports.RepoPermissions{
		"reader-token acme/widgets": {Pull: true},
		"reader-token ACME/Widgets": {Pull: true},
	}}
	r, _ := newTestReader(host)
	ctx := context.Background()

	if a, err := r.Permissions(ctx, "reader", "acme", "widgets", tokenFn("reader-token")); err != nil || !a.Permissions.Pull {
		t.Fatalf("reader: %+v, %v; want readable", a, err)
	}
	// Another user, same repository: asked again, with their own token,
	// and their own answer (cannot read) -- never the reader's.
	a, err := r.Permissions(ctx, "outsider", "acme", "widgets", tokenFn("outsider-token"))
	if err != nil || a.Permissions.Pull || a.Cached {
		t.Fatalf("outsider: %+v, %v; want a fresh cannot-read", a, err)
	}
	if got := host.callCount(); got != 2 {
		t.Fatalf("code host asked %d times, want 2 (one per user)", got)
	}
	// The reader again, spelled differently: one entry.
	a, err = r.Permissions(ctx, "reader", "ACME", "Widgets", tokenFn("reader-token"))
	if err != nil || !a.Permissions.Pull || !a.Cached {
		t.Fatalf("reader, other case: %+v, %v; want the cached readable answer", a, err)
	}
	if got := host.callCount(); got != 2 {
		t.Fatalf("code host asked %d times, want still 2", got)
	}
}

// TestReader_Cache_ExpiresAfterTTLAndSweeps pins RepoAccessCacheTTL: an
// answer is served until it expires, then asked again, and a write sweeps
// every expired entry.
func TestReader_Cache_ExpiresAfterTTLAndSweeps(t *testing.T) {
	host := &fakeCodeHost{answers: map[string]ports.RepoPermissions{"t acme/widgets": {Pull: true}}}
	r, c := newTestReader(host)
	ttl := platform.DefaultTimeouts().RepoAccessCacheTTL
	ctx := context.Background()

	for i := 0; i < 4; i++ {
		if _, err := r.Permissions(ctx, fmt.Sprintf("user-%d", i), "acme", "widgets", tokenFn("t")); err != nil {
			t.Fatal(err)
		}
	}
	c.now = c.now.Add(ttl - time.Nanosecond)
	if a, _ := r.Permissions(ctx, "user-0", "acme", "widgets", tokenFn("t")); !a.Cached {
		t.Fatal("an answer one instant before its TTL ends must be served from the cache")
	}
	c.now = c.now.Add(time.Nanosecond)
	a, err := r.Permissions(ctx, "user-0", "acme", "widgets", tokenFn("t"))
	if err != nil || a.Cached {
		t.Fatalf("after the TTL: %+v, %v; want a fresh answer", a, err)
	}
	r.mu.Lock()
	entries := len(r.entries)
	r.mu.Unlock()
	if entries != 1 {
		t.Fatalf("cache holds %d entries after a write past every TTL, want 1 (the expired ones swept)", entries)
	}
}

// TestReader_Breaker pins the circuit breaker: only the code host's own
// failures, while the caller still waits, count; it opens at
// BreakerThreshold, refuses without asking, closes on any answer from the
// code host and after the window.
func TestReader_Breaker(t *testing.T) {
	failing := fmt.Errorf("githubapi: http 503: %w", ports.ErrCodeHostUnavailable)
	window := platform.DefaultTimeouts().RepoAccessCheckBreakerWindow
	ctx := context.Background()

	t.Run("opens at the threshold and refuses without asking", func(t *testing.T) {
		host := &fakeCodeHost{errs: map[string]error{"t acme/down": failing}}
		r, _ := newTestReader(host)
		for i := 0; i < BreakerThreshold; i++ {
			if _, err := r.Permissions(ctx, "u", "acme", "down", tokenFn("t")); !errors.Is(err, ErrNoAnswer) {
				t.Fatalf("failure %d: %v, want ErrNoAnswer", i, err)
			}
		}
		calls := host.callCount()
		_, err := r.Permissions(ctx, "another-user", "acme", "elsewhere", tokenFn("t2"))
		if !errors.Is(err, ErrBreakerOpen) {
			t.Fatalf("after %d failures: %v, want ErrBreakerOpen", BreakerThreshold, err)
		}
		if host.callCount() != calls {
			t.Fatal("an open breaker must not ask the code host")
		}
	})

	t.Run("a cached answer is served while the breaker is open", func(t *testing.T) {
		host := &fakeCodeHost{
			answers: map[string]ports.RepoPermissions{"t acme/widgets": {Pull: true}},
			errs:    map[string]error{"t acme/down": failing},
		}
		r, _ := newTestReader(host)
		if _, err := r.Permissions(ctx, "u", "acme", "widgets", tokenFn("t")); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < BreakerThreshold; i++ {
			_, _ = r.Permissions(ctx, "u", "acme", "down", tokenFn("t"))
		}
		if a, err := r.Permissions(ctx, "u", "acme", "widgets", tokenFn("t")); err != nil || !a.Cached || !a.Permissions.Pull {
			t.Fatalf("cached answer under an open breaker: %+v, %v", a, err)
		}
	})

	t.Run("closes after the window", func(t *testing.T) {
		host := &fakeCodeHost{errs: map[string]error{"t acme/down": failing}}
		r, c := newTestReader(host)
		for i := 0; i < BreakerThreshold; i++ {
			_, _ = r.Permissions(ctx, "u", "acme", "down", tokenFn("t"))
		}
		c.now = c.now.Add(window)
		if _, err := r.Permissions(ctx, "u", "acme", "down", tokenFn("t")); errors.Is(err, ErrBreakerOpen) {
			t.Fatal("the breaker must close once its window has passed")
		}
	})

	notCounted := []struct {
		name string
		err  error
	}{
		{"a refused token", fmt.Errorf("401: %w", ports.ErrAuthenticationFailed)},
		{"a rate limit", fmt.Errorf("429: %w", ports.ErrRateLimited)},
		{"an answer about the request alone (another 4xx)", errors.New("githubapi: http 414: URI Too Long")},
		{"an unclassified error", errors.New("something else")},
	}
	for _, nc := range notCounted {
		t.Run(nc.name+" never opens it", func(t *testing.T) {
			host := &fakeCodeHost{errs: map[string]error{"t acme/widgets": nc.err}}
			r, _ := newTestReader(host)
			for i := 0; i < BreakerThreshold+2; i++ {
				_, _ = r.Permissions(ctx, "u", "acme", "widgets", tokenFn("t"))
			}
			if _, err := r.Permissions(ctx, "someone-else", "acme", "widgets", tokenFn("other")); errors.Is(err, ErrBreakerOpen) {
				t.Fatalf("%s opened the process-wide breaker", nc.name)
			}
		})
	}

	t.Run("a refused token neither counts nor resets the count", func(t *testing.T) {
		host := &fakeCodeHost{errs: map[string]error{
			"t acme/down":       failing,
			"dead acme/widgets": fmt.Errorf("401: %w", ports.ErrAuthenticationFailed),
		}}
		r, _ := newTestReader(host)
		for i := 0; i < BreakerThreshold-1; i++ {
			_, _ = r.Permissions(ctx, "u", "acme", "down", tokenFn("t"))
		}
		_, _ = r.Permissions(ctx, "v", "acme", "widgets", tokenFn("dead"))
		_, _ = r.Permissions(ctx, "u", "acme", "down", tokenFn("t"))
		if _, err := r.Permissions(ctx, "w", "acme", "elsewhere", tokenFn("t3")); !errors.Is(err, ErrBreakerOpen) {
			t.Fatalf("after %d host failures around a refused token: %v, want ErrBreakerOpen", BreakerThreshold, err)
		}
	})

	t.Run("a definitive answer resets the count", func(t *testing.T) {
		host := &fakeCodeHost{
			answers: map[string]ports.RepoPermissions{"t acme/widgets": {Pull: true}},
			errs:    map[string]error{"t acme/down": failing},
		}
		r, _ := newTestReader(host)
		for i := 0; i < BreakerThreshold-1; i++ {
			_, _ = r.Permissions(ctx, "u", "acme", "down", tokenFn("t"))
		}
		_, _ = r.Permissions(ctx, "u", "acme", "widgets", tokenFn("t"))
		_, _ = r.Permissions(ctx, "u", "acme", "down", tokenFn("t"))
		if _, err := r.Permissions(ctx, "u", "acme", "down", tokenFn("t")); errors.Is(err, ErrBreakerOpen) {
			t.Fatal("a definitive answer must reset the failure count")
		}
	})

	t.Run("the call's own deadline, while the caller waits, counts", func(t *testing.T) {
		host := &fakeCodeHost{block: true}
		timeouts := platform.DefaultTimeouts()
		timeouts.RepoAccessCheckTimeout = 20 * time.Millisecond
		r := New(host, timeouts, (&clock{now: time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)}).Now)
		for i := 0; i < BreakerThreshold; i++ {
			if _, err := r.Permissions(ctx, "u", "acme", "slow", tokenFn("t")); !errors.Is(err, ErrNoAnswer) {
				t.Fatalf("timeout %d: %v, want ErrNoAnswer", i, err)
			}
		}
		if _, err := r.Permissions(ctx, "w", "acme", "elsewhere", tokenFn("t2")); !errors.Is(err, ErrBreakerOpen) {
			t.Fatalf("after %d timeouts: %v, want ErrBreakerOpen", BreakerThreshold, err)
		}
	})

	t.Run("a caller that gave up never opens it", func(t *testing.T) {
		host := &fakeCodeHost{block: true}
		r, _ := newTestReader(host)
		for i := 0; i < BreakerThreshold+2; i++ {
			gone, cancel := context.WithCancel(ctx)
			cancel()
			if _, err := r.Permissions(gone, "u", "acme", "widgets", tokenFn("t")); !errors.Is(err, ErrNoAnswer) {
				t.Fatalf("a cancelled question: %v, want ErrNoAnswer", err)
			}
		}
		host.mu.Lock()
		host.block = false
		host.mu.Unlock()
		if _, err := r.Permissions(ctx, "u", "acme", "widgets", tokenFn("t")); errors.Is(err, ErrBreakerOpen) {
			t.Fatal("cancelled callers opened the process-wide breaker")
		}
	})
}

// TestReader_BoundsTheCodeHostCallByRepoAccessCheckTimeout pins
// RepoAccessCheckTimeout: the code host is asked under a deadline no
// later than it, never the caller's own unbounded context.
func TestReader_BoundsTheCodeHostCallByRepoAccessCheckTimeout(t *testing.T) {
	host := &fakeCodeHost{answers: map[string]ports.RepoPermissions{"t acme/widgets": {Pull: true}}}
	r, _ := newTestReader(host)
	if _, err := r.Permissions(context.Background(), "u", "acme", "widgets", tokenFn("t")); err != nil {
		t.Fatal(err)
	}
	limit := platform.DefaultTimeouts().RepoAccessCheckTimeout
	if len(host.deadlines) != 1 || host.deadlines[0] <= 0 || host.deadlines[0] > limit {
		t.Fatalf("code host deadlines %v, want one in (0, %v]", host.deadlines, limit)
	}
}

// breakerState is the breaker as every caller sees it.
func breakerState(r *Reader) (int, time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.breakerFailures, r.breakerLastFailure
}

// TestReader_BreakerReadOnly pins PermissionsBreakerReadOnly, the question
// session creation asks about a repository its caller names: whatever the
// code host does with it, the breaker every other caller sees is unchanged
// -- no failure counted, no count reset, not even a passed window's reset
// -- while an open breaker still refuses it, and its definitive answers
// are cached under the caller's own key.
func TestReader_BreakerReadOnly(t *testing.T) {
	ctx := context.Background()
	failing := fmt.Errorf("githubapi: http 503: %w", ports.ErrCodeHostUnavailable)
	outcomes := []struct {
		name  string
		host  func() *fakeCodeHost
		check time.Duration // the per-question timeout, when not the shipped one
	}{
		{name: "a code-host failure", host: func() *fakeCodeHost {
			return &fakeCodeHost{errs: map[string]error{"t acme/named": failing}}
		}},
		{name: "the call's own deadline", check: 10 * time.Millisecond, host: func() *fakeCodeHost {
			return &fakeCodeHost{block: true}
		}},
		{name: "a readable answer", host: func() *fakeCodeHost {
			return &fakeCodeHost{answers: map[string]ports.RepoPermissions{"t acme/named": {Pull: true}}}
		}},
		{name: "a cannot-read answer", host: func() *fakeCodeHost { return &fakeCodeHost{} }},
		{name: "a refused token", host: func() *fakeCodeHost {
			return &fakeCodeHost{errs: map[string]error{"t acme/named": fmt.Errorf("401: %w", ports.ErrAuthenticationFailed)}}
		}},
		{name: "a rate limit", host: func() *fakeCodeHost {
			return &fakeCodeHost{errs: map[string]error{"t acme/named": fmt.Errorf("429: %w", ports.ErrRateLimited)}}
		}},
	}
	for _, oc := range outcomes {
		t.Run(oc.name+" leaves a closed breaker untouched", func(t *testing.T) {
			timeouts := platform.DefaultTimeouts()
			if oc.check != 0 {
				timeouts.RepoAccessCheckTimeout = oc.check
			}
			host := oc.host()
			r := New(host, timeouts, (&clock{now: time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)}).Now)
			for i := 0; i < BreakerThreshold+2; i++ {
				// A fresh user each time, so no answer is served from the
				// cache and every question reaches the code host.
				_, _ = r.PermissionsBreakerReadOnly(ctx, fmt.Sprintf("caller-%d", i), "acme", "named", tokenFn("t"))
			}
			if got := host.callCount(); got != BreakerThreshold+2 {
				t.Fatalf("code host asked %d times, want %d", got, BreakerThreshold+2)
			}
			if n, last := breakerState(r); n != 0 || !last.IsZero() {
				t.Fatalf("breaker after the caller's questions: %d failures, last %v; want untouched", n, last)
			}
			if _, err := r.Permissions(ctx, "image-gate-user", "acme", "other", tokenFn("t")); errors.Is(err, ErrBreakerOpen) {
				t.Fatal("the image gate found the breaker open")
			}
		})

		t.Run(oc.name+" neither counts toward nor resets a count", func(t *testing.T) {
			timeouts := platform.DefaultTimeouts()
			if oc.check != 0 {
				timeouts.RepoAccessCheckTimeout = oc.check
			}
			host := oc.host()
			host.errs = mergeErrs(host.errs, map[string]error{"t acme/down": failing})
			host.block = false
			blocking := oc.host().block
			r := New(host, timeouts, (&clock{now: time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)}).Now)
			for i := 0; i < BreakerThreshold-1; i++ {
				_, _ = r.Permissions(ctx, "gate", "acme", "down", tokenFn("t"))
			}
			before, beforeLast := breakerState(r)
			host.mu.Lock()
			host.block = blocking
			host.mu.Unlock()
			for i := 0; i < BreakerThreshold+2; i++ {
				_, _ = r.PermissionsBreakerReadOnly(ctx, fmt.Sprintf("caller-%d", i), "acme", "named", tokenFn("t"))
			}
			host.mu.Lock()
			host.block = false
			host.mu.Unlock()
			if n, last := breakerState(r); n != before || !last.Equal(beforeLast) {
				t.Fatalf("breaker moved from (%d, %v) to (%d, %v) on the caller's questions", before, beforeLast, n, last)
			}
			// One more failure on the image gate's own question opens it:
			// the caller's questions neither added to nor cleared the count.
			_, _ = r.Permissions(ctx, "gate", "acme", "down", tokenFn("t"))
			if _, err := r.Permissions(ctx, "someone", "acme", "elsewhere", tokenFn("t")); !errors.Is(err, ErrBreakerOpen) {
				t.Fatalf("after %d image-gate failures: %v, want ErrBreakerOpen", BreakerThreshold, err)
			}
		})
	}

	t.Run("an open breaker refuses it without asking", func(t *testing.T) {
		host := &fakeCodeHost{errs: map[string]error{"t acme/down": failing}}
		r, _ := newTestReader(host)
		for i := 0; i < BreakerThreshold; i++ {
			_, _ = r.Permissions(ctx, "gate", "acme", "down", tokenFn("t"))
		}
		calls := host.callCount()
		if _, err := r.PermissionsBreakerReadOnly(ctx, "caller", "acme", "named", tokenFn("t")); !errors.Is(err, ErrBreakerOpen) {
			t.Fatalf("under an open breaker: %v, want ErrBreakerOpen", err)
		}
		if host.callCount() != calls {
			t.Fatal("an open breaker must not ask the code host")
		}
	})

	t.Run("a passed window is read, not cleared", func(t *testing.T) {
		host := &fakeCodeHost{errs: map[string]error{"t acme/down": failing}}
		r, c := newTestReader(host)
		for i := 0; i < BreakerThreshold-1; i++ {
			_, _ = r.Permissions(ctx, "gate", "acme", "down", tokenFn("t"))
		}
		before, beforeLast := breakerState(r)
		c.now = c.now.Add(platform.DefaultTimeouts().RepoAccessCheckBreakerWindow)
		if _, err := r.PermissionsBreakerReadOnly(ctx, "caller", "acme", "named", tokenFn("t")); errors.Is(err, ErrBreakerOpen) {
			t.Fatalf("a count below the threshold refused the question: %v", err)
		}
		if n, last := breakerState(r); n != before || !last.Equal(beforeLast) {
			t.Fatalf("breaker moved from (%d, %v) to (%d, %v); a read-only question clears nothing", before, beforeLast, n, last)
		}
	})

	t.Run("its definitive answer is cached for the caller alone", func(t *testing.T) {
		host := &fakeCodeHost{answers: map[string]ports.RepoPermissions{"t acme/named": {Pull: true}}}
		r, _ := newTestReader(host)
		if a, err := r.PermissionsBreakerReadOnly(ctx, "caller", "acme", "named", tokenFn("t")); err != nil || !a.Permissions.Pull || a.Cached {
			t.Fatalf("first question: %+v, %v", a, err)
		}
		if a, err := r.Permissions(ctx, "caller", "acme", "named", tokenFn("t")); err != nil || !a.Cached || !a.Permissions.Pull {
			t.Fatalf("the image gate, same user: %+v, %v; want the cached answer", a, err)
		}
		if a, err := r.Permissions(ctx, "someone-else", "acme", "named", tokenFn("other")); err != nil || a.Cached || a.Permissions.Pull {
			t.Fatalf("the image gate, another user: %+v, %v; want a fresh answer of their own", a, err)
		}
	})
}

func mergeErrs(a, b map[string]error) map[string]error {
	out := make(map[string]error, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}
