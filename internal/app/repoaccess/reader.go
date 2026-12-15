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
//     that account cannot read could not deliver.
//   - the warm-boot image gate (internal/app/sessionactor's
//     repoAccessAllowedForSpawn): a sandbox boots from a prebuilt image of
//     its repositories only when the session's creator can read every one
//     of them now.
//
// # What is cached, and for how long
//
// One entry per (user id, repository full name), the full name compared
// without regard to case, as the code host compares it. One user's answer
// never serves another user. Only a definitive answer about the repository
// is cached, for platform.Timeouts.RepoAccessCacheTTL: the code host
// answered it (Pull true, with its Push), or said this token cannot read
// it (a 404, or a 403 that is not a rate limit). A GitHub access removed
// therefore reaches both callers at most one TTL later.
//
// Nothing else is cached: not a token the code host refused (a 401 --
// the remedy is signing in again, and a remembered refusal would keep
// refusing the new token for a whole TTL), not a missing token, not a rate
// limit, not a timeout, a 5xx or a transport failure, and not an open
// breaker. The next question asks again.
//
// # The circuit breaker
//
// A process-wide count of consecutive failures of the code host itself
// (timeouts, 5xx, transport errors) while the asking caller still waited
// for the answer. At BreakerThreshold such failures within
// platform.Timeouts.RepoAccessCheckBreakerWindow it opens: a question
// that misses the cache is then refused with ErrBreakerOpen without
// calling the code host, until the window passes. Every caller treats
// that as "no answer" (the warm boot falls back to the base image,
// session creation answers 503): it never admits. A rate limit and a
// refused token are facts about one person's token, and a caller that
// gave up (its own context done) is not the code host failing: none of
// them counts, so no person can open the breaker for everyone. Any
// answer from the code host closes it.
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
	// ErrNoAnswer wraps every failure of the code host to answer (network,
	// timeout, 5xx, a rate limit, the caller's own context done). Not an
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
// owner/repo. A cached answer is returned without calling token or the
// code host. Otherwise, in order: an open breaker returns ErrBreakerOpen;
// token is called once (its error is returned wrapped, as is, and nothing
// is cached); an empty token returns ErrEmptyToken; the code host is asked
// within RepoAccessCheckTimeout.
//
// An error is never an answer, and a caller must never admit on one. Its
// chain holds ports.ErrAuthenticationFailed when the code host refused the
// token (not cached), ErrNoAnswer (with ports.ErrRateLimited for a rate
// limit) when it did not answer (not cached), or one of this package's
// other errors.
func (r *Reader) Permissions(ctx context.Context, userID, owner, repo string, token func() (string, error)) (Answer, error) {
	if userID == "" {
		return Answer{}, ErrNoUser
	}
	key := cacheKey{userID: userID, fullName: FullName(owner, repo)}
	now := r.now()

	if permissions, ok := r.cached(key, now); ok {
		return Answer{Permissions: permissions, Cached: true}, nil
	}
	if r.breakerOpen(now) {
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
			// The code host answered: about the token, not the repository.
			r.recordAnswer()
			return Answer{}, fmt.Errorf("repoaccess: %w", err)
		case errors.Is(err, ports.ErrRateLimited):
			// One token's budget, not the code host failing: not counted.
			return Answer{}, fmt.Errorf("%w: %w", ErrNoAnswer, err)
		case ctx.Err() != nil:
			// The caller stopped waiting: not the code host failing.
			return Answer{}, fmt.Errorf("%w: %w", ErrNoAnswer, err)
		default:
			r.recordFailure(r.now())
			return Answer{}, fmt.Errorf("%w: %w", ErrNoAnswer, err)
		}
	}
	if !permissions.Pull {
		// RepoPermissions' own contract: no push without a read.
		permissions = ports.RepoPermissions{}
	}

	r.recordAnswer()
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
// domain/sandbox.EvaluateCircuitBreaker's pure decision.
func (r *Reader) breakerOpen(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	decision := sandbox.EvaluateCircuitBreaker(
		sandbox.CircuitBreakerState{FailureCount: r.breakerFailures, LastFailureTime: r.breakerLastFailure},
		sandbox.CircuitBreakerConfig{Threshold: BreakerThreshold, Window: r.breakerWindow},
		now,
	)
	if decision.ShouldReset {
		r.breakerFailures = 0
	}
	return !decision.ShouldProceed
}
