// Package repoaccess answers one question for the rest of the control
// plane: what may one person's own code-host account do on one repository
// (ports.RepoPermissions: read it, push to it), asked of the code host with
// that person's own token and remembered for a while.
//
// It has two callers, and they share one Reader, so they share one cache
// and one circuit breaker:
//
//   - POST /api/sessions (internal/adapters/inbound/httpapi's
//     authorizeCallerRepos, reached by the web and by the MCP tool
//     narvi_create_session): a repository named at session creation must be
//     readable with the caller's own GitHub account -- the session's branch
//     is pushed and its pull request opened with that account, so a session
//     that account cannot read could not deliver. It asks through
//     PermissionsBreakerReadOnly.
//   - the warm-boot image gate (internal/app/sessionactor's
//     repoAccessAllowedForSpawn): a sandbox boots from a prebuilt image of
//     its repositories only when the session's creator can read every one
//     of them now. It asks through Permissions.
//
// # What is cached, and for how long
//
// One entry per (user id, repository full name), the full name compared
// without regard to case, as the code host compares it. One user's answer
// never serves another user. Only a definitive answer about the repository
// is cached, for platform.Timeouts.RepoAccessCacheTTL: the code host
// answered it (Pull true, with its Push), or said this token cannot read
// it (a 404, a 410, a 451, or a 403 that is not a rate limit). A GitHub
// access removed therefore reaches both callers at most one TTL later.
// Both callers write the cache, each only under its own user's key.
//
// Nothing else is cached: not a token the code host refused (a 401 --
// the remedy is signing in again, and a remembered refusal would keep
// refusing the new token for a whole TTL), not a missing token, not a rate
// limit, not a failure of the code host, not an answer about the request
// alone, and not an open breaker. The next question asks again.
//
// # The circuit breaker
//
// A process-wide count of consecutive failures of the code host itself --
// ports.ErrCodeHostUnavailable: unreachable, a transport failure, the
// call's own RepoAccessCheckTimeout passing while the asking caller still
// waits, a 5xx. At BreakerThreshold such failures within
// platform.Timeouts.RepoAccessCheckBreakerWindow it opens: a question
// that misses the cache is then refused with ErrBreakerOpen without
// calling the code host, until the window passes. Every caller treats
// that as "no answer" (the warm boot falls back to the base image,
// session creation answers 503): it never admits.
//
// Only Permissions -- the image gate, which asks about the repositories of
// sessions that already exist -- moves the breaker: a code-host failure
// counts, a definitive answer resets the count. Nothing else counts, and
// nothing else resets the count: a rate limit and a refused token are
// facts about one person's token, a caller that stopped waiting is no
// failure of the code host, and any other answer (another 4xx) is about
// the request that drew it.
//
// PermissionsBreakerReadOnly -- session creation, which asks about
// repositories its caller names -- reads the breaker and records nothing
// on it: whatever the code host does with that question (an answer, a
// failure, a dropped connection, a timeout), the breaker every other
// caller sees is the one it saw before. An open breaker still refuses it.
//
// This is plain application state, not a port: it holds no I/O of its own
// beyond the one ports.SourceControl call, and the clock is injected.
package repoaccess

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/sandbox"
	"github.com/narvidev/narvi/internal/platform"
)

// BreakerThreshold is the number of consecutive code-host
// failures that opens the breaker -- domain/sandbox.CircuitBreakerThreshold's
// own "3 failures" precedent. A count, not a duration, so it lives beside
// its breaker rather than in platform/timeouts.go.
const BreakerThreshold = 3

// Errors Permissions returns besides the token function's own and the
// code host's (see Permissions).
var (
	// ErrBreakerOpen: the code host failed repeatedly within the breaker
	// window, so it was not asked. Not an answer.
	ErrBreakerOpen = errors.New("repoaccess: the code host failed repeatedly; not asked until the breaker window passes")
	// ErrNoAnswer wraps every question that drew no answer about the
	// repository: a failure of the code host, a rate limit, an answer
	// about the request alone, the caller's own context done. Not an
	// answer.
	ErrNoAnswer = errors.New("repoaccess: the code host did not answer")
	// ErrNoCodeHost: the Reader was built with no ports.SourceControl.
	ErrNoCodeHost = errors.New("repoaccess: no code host configured")
	// ErrNoUser: an empty user id. Nothing is asked or cached for nobody.
	ErrNoUser = errors.New("repoaccess: no user")
	// ErrEmptyToken: the token function returned an empty token with no
	// error. An empty credential is never sent to the code host.
	ErrEmptyToken = errors.New("repoaccess: empty token")
)

// Answer is a definitive answer about one (user, repository).
type Answer struct {
	// Permissions is what the user's account may do on the repository.
	// Its zero value (Pull false) means the code host said this account
	// cannot read it.
	Permissions ports.RepoPermissions
	// Cached is true when the answer came from the cache rather than
	// from the code host on this call.
	Cached bool
}

type cacheKey struct {
	userID   string
	fullName string
}

type cacheEntry struct {
	permissions ports.RepoPermissions
	expiresAt   time.Time
}

// Reader asks the code host what a person's own account may do on a
// repository, through a per (user, repository) cache and a process-wide
// circuit breaker (this package's doc comment). Safe for concurrent use.
type Reader struct {
	codeHost      ports.SourceControl
	checkTimeout  time.Duration
	cacheTTL      time.Duration
	breakerWindow time.Duration
	now           func() time.Time

	mu      sync.Mutex
	entries map[cacheKey]cacheEntry

	breakerFailures    int
	breakerLastFailure time.Time
}

// New builds a Reader over codeHost, bounded by timeouts'
// RepoAccessCheckTimeout, RepoAccessCacheTTL and
// RepoAccessCheckBreakerWindow, reading the time from now (time.Now in
// production). A nil codeHost makes every question that misses the cache
// fail with ErrNoCodeHost; a nil now is time.Now.
func New(codeHost ports.SourceControl, timeouts platform.Timeouts, now func() time.Time) *Reader {
	if now == nil {
		now = time.Now
	}
	return &Reader{
		codeHost:      codeHost,
		checkTimeout:  timeouts.RepoAccessCheckTimeout,
		cacheTTL:      timeouts.RepoAccessCacheTTL,
		breakerWindow: timeouts.RepoAccessCheckBreakerWindow,
		now:           now,
		entries:       make(map[cacheKey]cacheEntry),
	}
}

// FullName is the key a repository is cached under: owner/repo, lower
// case, since the code host names a repository without regard to case.
func FullName(owner, repo string) string {
	return strings.ToLower(owner) + "/" + strings.ToLower(repo)
}

// Permissions answers what userID's own code-host account may do on
// owner/repo, for the warm-boot image gate: the code host's own failures
// count toward the breaker and a definitive answer resets the count. A
// cached answer is returned without calling token or the code host.
// Otherwise, in order: an open breaker returns ErrBreakerOpen; token is
// called once (its error is returned wrapped, as is, and nothing is
// cached); an empty token returns ErrEmptyToken; the code host is asked
// within RepoAccessCheckTimeout.
//
// An error is never an answer, and a caller must never admit on one. Its
// chain holds ports.ErrAuthenticationFailed when the code host refused the
// token, ErrNoAnswer when there was no answer about the repository (with
// the code host's own error: ports.ErrRateLimited, ports.ErrCodeHostUnavailable,
// or neither), or one of this package's other errors. None is cached; only
// ports.ErrCodeHostUnavailable, while ctx is still live, counts toward the
// breaker.
func (r *Reader) Permissions(ctx context.Context, userID, owner, repo string, token func() (string, error)) (Answer, error) {
	return r.ask(ctx, userID, owner, repo, token, true)
}

// PermissionsBreakerReadOnly asks exactly what Permissions asks, through
// the same cache, and is refused by the same open breaker, but records
// nothing on the breaker: no failure counted, no count reset, not even the
// reset a window that has passed would make. It is the question about a
// repository a caller names (session creation): nothing that caller
// chooses moves the breaker anyone else sees.
func (r *Reader) PermissionsBreakerReadOnly(ctx context.Context, userID, owner, repo string, token func() (string, error)) (Answer, error) {
	return r.ask(ctx, userID, owner, repo, token, false)
}

// ask is Permissions (feedsBreaker true) and PermissionsBreakerReadOnly
// (false).
func (r *Reader) ask(ctx context.Context, userID, owner, repo string, token func() (string, error), feedsBreaker bool) (Answer, error) {
	if userID == "" {
		return Answer{}, ErrNoUser
	}
	key := cacheKey{userID: userID, fullName: FullName(owner, repo)}
	now := r.now()

	if permissions, ok := r.cached(key, now); ok {
		return Answer{Permissions: permissions, Cached: true}, nil
	}
	if r.breakerOpen(now, feedsBreaker) {
		return Answer{}, ErrBreakerOpen
	}

	tok, err := token()
	if err != nil {
		return Answer{}, fmt.Errorf("repoaccess: token: %w", err)
	}
	if tok == "" {
		return Answer{}, ErrEmptyToken
	}
	if r.codeHost == nil {
		return Answer{}, ErrNoCodeHost
	}

	checkCtx, cancel := context.WithTimeout(ctx, r.checkTimeout)
	permissions, err := r.codeHost.RepoPermissions(checkCtx, ports.CheckRepoAccessSpec{Owner: owner, Repo: repo, Token: tok})
	cancel()
	if err != nil {
		switch {
		case errors.Is(err, ports.ErrAuthenticationFailed):
			// About the token, not the repository nor the code host:
			// neither counted nor resetting the count.
			return Answer{}, fmt.Errorf("repoaccess: %w", err)
		case ctx.Err() != nil:
			// The caller stopped waiting: not the code host failing.
			return Answer{}, fmt.Errorf("%w: %w", ErrNoAnswer, err)
		case errors.Is(err, ports.ErrCodeHostUnavailable):
			// The code host's own failure: the only kind that counts, and
			// only on the image gate's question.
			if feedsBreaker {
				r.recordFailure(r.now())
			}
			return Answer{}, fmt.Errorf("%w: %w", ErrNoAnswer, err)
		default:
			// A rate limit, or an answer about this request alone: one
			// token's or one request's fact, never counted.
			return Answer{}, fmt.Errorf("%w: %w", ErrNoAnswer, err)
		}
	}
	if !permissions.Pull {
		// RepoPermissions' own contract: no push without a read.
		permissions = ports.RepoPermissions{}
	}

	if feedsBreaker {
		r.recordAnswer()
	}
	r.set(key, permissions, now)
	return Answer{Permissions: permissions}, nil
}

func (r *Reader) cached(key cacheKey, now time.Time) (ports.RepoPermissions, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, found := r.entries[key]
	if !found || !now.Before(entry.expiresAt) {
		return ports.RepoPermissions{}, false
	}
	return entry.permissions, true
}

// set records a definitive answer until now+cacheTTL, first sweeping out
// every entry that has already expired, so the map never holds more than
// what is still honoured plus one write's worth of stragglers -- no
// background sweeper.
func (r *Reader) set(key cacheKey, permissions ports.RepoPermissions, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, entry := range r.entries {
		if !now.Before(entry.expiresAt) {
			delete(r.entries, k)
		}
	}
	r.entries[key] = cacheEntry{permissions: permissions, expiresAt: now.Add(r.cacheTTL)}
}

func (r *Reader) recordFailure(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.breakerFailures++
	r.breakerLastFailure = now
}

func (r *Reader) recordAnswer() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.breakerFailures = 0
}

// breakerOpen reports whether the code host failed
// BreakerThreshold times within the window, reusing
// domain/sandbox.EvaluateCircuitBreaker's pure decision. apply clears a
// count whose window has passed, as that decision asks; without it the
// state is only read (PermissionsBreakerReadOnly), and the next
// Permissions applies the same reset, since the decision depends only on
// the count, the last failure and the time.
func (r *Reader) breakerOpen(now time.Time, apply bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	decision := sandbox.EvaluateCircuitBreaker(
		sandbox.CircuitBreakerState{FailureCount: r.breakerFailures, LastFailureTime: r.breakerLastFailure},
		sandbox.CircuitBreakerConfig{Threshold: BreakerThreshold, Window: r.breakerWindow},
		now,
	)
	if decision.ShouldReset && apply {
		r.breakerFailures = 0
	}
	return !decision.ShouldProceed
}
