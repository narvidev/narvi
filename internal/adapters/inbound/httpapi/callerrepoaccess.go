// This file (callerrepoaccess.go) holds authorizeCallerRepos: the check
// POST /api/sessions makes, for every repository the request names, that
// the caller's own GitHub account can read it (technical plan §31.4). The
// session's branch is pushed and its pull request opened with that same
// account (gitpush.go, sessionactor's pushpr.go), so a session that
// account cannot read could not deliver. Reading suffices: push is not
// required, since a plan, a question or an investigation pushes nothing,
// and GitHub itself refuses a push the account may not make.
//
// # Where it runs, and what it covers
//
// In CreateSession, the handler of POST /api/sessions, which the web and
// the MCP tool narvi_create_session both reach. It covers the repositories
// a create on that route names, at that create, and nothing else: it is
// not repeated when a turn is added to the session nor when its sandbox
// later starts, and sessions created elsewhere do not pass here -- from
// Slack or Linear (an operator's default repository), a GitHub mention
// (the pull request's repository), an automation (the repositories its
// definition names), a child session (its parent's), a model probe (the
// probe repository an administrator names in Settings), or a sentinel
// autofix (the base repository of the pull request whose review it
// fixes). In none of them does a person name the repository at that
// creation.
//
// It runs after the runtime choice and the idempotency replay, and after
// the request's shape is validated (validateCreateSessionRequest: names,
// URLs, branches), so a malformed request is refused before GitHub is
// asked anything; then before CreateSessionCore, with no transaction
// open, all within SessionCreateRepoAccessDeadline:
//
//  1. Two repositories with one checkout name refuse 400, before any
//     question.
//  2. A repository on the trusted host whose owner or name is not one
//     GitHub could hold (callerRepoNameProblem: length, characters, "."
//     or "..", a percent-encoded byte) refuses 400, before any question,
//     with the same body whether this deployment knows it or not.
//  3. The repositories to ask about are those in request order up to the
//     first URL that names no trusted repository, which is left to the
//     entitlement gate (ResolveRepoEntitlement), which refuses it as it
//     always has; nothing is asked of GitHub for it or for any later
//     repository. A repository named twice (the same full name, without
//     regard to case) is asked about once.
//  4. The caller's GitHub token is read once for the whole create: none
//     (no GitHub identity, no stored token, one that does not decrypt, or
//     an empty one) refuses 403, naming the remedy; a store failure
//     refuses 503.
//  5. Then for each repository, in request order, stopping at the first
//     refusal, the caller's access, through the shared repoaccess.Reader's
//     PermissionsBreakerReadOnly: GitHub refusing the token (401) refuses
//     403; a repository the account cannot read refuses 403 with one body
//     whether this deployment knows the repository or not; no answer (a
//     failure of the code host, a rate limit, any other answer about the
//     request alone, the breaker open, the deadline passed) refuses 503
//     and nothing is written.
//
// The question reads the reader's circuit breaker and records nothing on
// it: an open breaker refuses the create with 503 without asking GitHub,
// and whatever GitHub does with a question about a repository a caller
// names, the breaker the image gate and every other caller see does not
// move. The reader caches a definitive answer under the caller's own key
// only.
//
// The known and revoked checks (ResolveRepoEntitlement) run afterwards,
// unchanged, inside CreateSessionCore. Running this one first is what
// keeps a refusal from telling a caller anything about a repository their
// account cannot read: they get the same status and body, and the same
// audit row is written, whether the deployment knows that repository or
// not.
//
// Each 403 is counted on session_repo_entitlement_denied_total with its
// own reason (not_readable, no_github_identity, token_refused) and
// written as one session.repo_entitlement_denied audit row, as
// denyRepoEntitlement does for the entitlement gate's own refusals. A 503
// is neither: it is no fact about the caller or the repository.

package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/auditlog"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/repoaccess"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/platform"
)

// The bodies authorizeCallerRepos answers.
const (
	// callerNoGitHubIdentityMessage is the 403 for a caller with no usable
	// GitHub token -- the remedy pushpr.go already gives for a push.
	callerNoGitHubIdentityMessage = "starting a session on a repository needs a GitHub account linked to you; sign in with GitHub to link one, then retry"
	// callerTokenRefusedMessage is the 403 for a token GitHub refused.
	callerTokenRefusedMessage = "GitHub refused your authorization; sign in with GitHub again"
	// callerRepoNotAvailablePrefix starts the one 403 for a repository the
	// caller's account cannot read, known to this deployment or not.
	callerRepoNotAvailablePrefix = "repository not available to you: "
	// callerAccessUnchecked is the 503 when no check could be made at all.
	callerAccessUnchecked = "could not check your access to the repositories on GitHub; nothing was created"
)

// callerAccessUncheckedFor is the 503 for one repository GitHub did not
// answer about in time, or could not be asked about.
func callerAccessUncheckedFor(fullName string) string {
	return "could not check your access to " + fullName + " on GitHub; nothing was created"
}

// ErrCallerNoGitHubIdentity is what a CallerRepoAccess returns when the
// caller has no usable GitHub token: no GitHub identity, no stored token,
// one that does not decrypt, or an empty one.
var ErrCallerNoGitHubIdentity = errors.New("httpapi: the caller has no usable GitHub token")

// CallerRepoAccess answers, for the person creating a session, what their
// own GitHub account may do on one repository. authorizeCallerRepos calls
// CallerToken once per create, then CallerRepoPermissions with that token
// for each repository. An implementation returns:
//
//   - from CallerToken, the caller's token, or an error wrapping
//     ErrCallerNoGitHubIdentity when the caller has no usable token, or any
//     other error when it could not be read;
//   - from CallerRepoPermissions, the permissions, and no error, for a
//     definitive answer (RepoPermissions{} when the account cannot read
//     the repository); an error wrapping ports.ErrAuthenticationFailed
//     when GitHub refused the token; any other error when no answer could
//     be had.
//
// authorizeCallerRepos admits a repository only on Pull true with no
// error. NewCallerRepoAccess is the production implementation.
type CallerRepoAccess interface {
	CallerToken(ctx context.Context, caller pgtype.UUID) (string, error)
	CallerRepoPermissions(ctx context.Context, caller pgtype.UUID, token, owner, repo string) (ports.RepoPermissions, error)
	// CheckDeadline bounds the whole check of one create
	// (platform.Timeouts.SessionCreateRepoAccessDeadline in production).
	// A value at or below zero ends the check before its first question:
	// every create naming a trusted repository answers 503.
	CheckDeadline() time.Duration
}

// NewCallerRepoAccess is the CallerRepoAccess production wires: the
// caller's own GitHub token (sessionactor.CreatorGitHubToken, read and
// decrypted once per create, so a token removed is never served from a
// cache), reader, the process-wide repoaccess.Reader the warm-boot image
// gate shares, asked through PermissionsBreakerReadOnly, and deadline, the
// bound on one create's whole check
// (platform.Timeouts.SessionCreateRepoAccessDeadline).
func NewCallerRepoAccess(reader *repoaccess.Reader, identities *postgres.IdentityStore, tokenEncryptionKey []byte, deadline time.Duration) CallerRepoAccess {
	return githubCallerRepoAccess{reader: reader, identities: identities, tokenEncryptionKey: tokenEncryptionKey, deadline: deadline}
}

type githubCallerRepoAccess struct {
	reader             *repoaccess.Reader
	identities         *postgres.IdentityStore
	tokenEncryptionKey []byte
	deadline           time.Duration
}

func (g githubCallerRepoAccess) CheckDeadline() time.Duration { return g.deadline }

func (g githubCallerRepoAccess) CallerToken(ctx context.Context, caller pgtype.UUID) (string, error) {
	if g.identities == nil {
		return "", errors.New("httpapi: caller repo access: no identity store configured")
	}
	token, err := sessionactor.CreatorGitHubToken(ctx, g.identities, g.tokenEncryptionKey, caller)
	switch {
	case errors.Is(err, sessionactor.ErrCreatorNoGitHubIdentity),
		errors.Is(err, sessionactor.ErrCreatorNoStoredToken),
		errors.Is(err, sessionactor.ErrCreatorTokenDecrypt):
		return "", fmt.Errorf("%w: %w", ErrCallerNoGitHubIdentity, err)
	case err != nil:
		return "", fmt.Errorf("httpapi: caller repo access: read the caller's GitHub token: %w", err)
	case token == "":
		return "", ErrCallerNoGitHubIdentity
	}
	return token, nil
}

func (g githubCallerRepoAccess) CallerRepoPermissions(ctx context.Context, caller pgtype.UUID, token, owner, repo string) (ports.RepoPermissions, error) {
	if g.reader == nil {
		return ports.RepoPermissions{}, errors.New("httpapi: caller repo access: no reader configured")
	}
	answer, err := g.reader.PermissionsBreakerReadOnly(ctx, caller.String(), owner, repo, func() (string, error) { return token, nil })
	if err != nil {
		return ports.RepoPermissions{}, err
	}
	return answer.Permissions, nil
}

// The bounds callerRepoNameProblem holds an owner and a repository name
// to: a superset of what GitHub accepts, so that no name GitHub could hold
// is refused, and nothing longer or stranger is ever sent to it.
//
//   - An owner is a GitHub user or organization login: at most 39
//     characters of letters, digits and hyphens (a managed user's login
//     adds an underscore and a short code within the same 39). Admitted:
//     1 to 39 letters, digits, hyphens or underscores, in any order.
//   - A repository name is at most 100 characters of letters, digits,
//     dots, hyphens and underscores, and never "." nor "..". Admitted:
//     exactly that.
//   - Neither may arrive percent-encoded: the path the request names must
//     hold no encoded byte, so the name checked is the name written.
const (
	callerRepoOwnerMaxLen = 39
	callerRepoNameMaxLen  = 100
)

// callerRepoNameProblem says why rawURL's owner and repo (as
// resolveTrustedOwnerRepo read them) are not a repository GitHub could
// hold, or "" when they could. It reads nothing but its arguments.
func callerRepoNameProblem(rawURL, owner, repo string) string {
	if !callerRepoCharsOK(owner, callerRepoOwnerMaxLen, false) {
		return fmt.Sprintf("the owner must be 1 to %d letters, digits, hyphens or underscores", callerRepoOwnerMaxLen)
	}
	if !callerRepoCharsOK(repo, callerRepoNameMaxLen, true) || repo == "." || repo == ".." {
		return fmt.Sprintf("the repository name must be 1 to %d letters, digits, dots, hyphens or underscores, and neither \".\" nor \"..\"", callerRepoNameMaxLen)
	}
	if parsed, err := url.Parse(rawURL); err != nil || strings.Contains(parsed.EscapedPath(), "%") {
		return "the repository path must hold no percent-encoded byte"
	}
	return ""
}

func callerRepoCharsOK(s string, maxLen int, dots bool) bool {
	if s == "" || len(s) > maxLen {
		return false
	}
	for _, c := range []byte(s) {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '-', c == '_':
		case c == '.' && dots:
		default:
			return false
		}
	}
	return true
}

// The reasons authorizeCallerRepos counts and audits a refusal under,
// beside the entitlement gate's own unknown and revoked.
const (
	callerRepoDenialNotReadable      = "not_readable"
	callerRepoDenialNoGitHubIdentity = "no_github_identity"
	callerRepoDenialTokenRefused     = "token_refused"
)

// authorizeCallerRepos is POST /api/sessions' check that the caller's own
// GitHub account can read every repository the request names (this
// file's own top comment). repos has already passed
// validateCreateSessionRequest. nil means every resolvable repository
// passed, or the first unresolvable one is left to the entitlement gate.
func authorizeCallerRepos(ctx context.Context, access CallerRepoAccess, auditLogStore *postgres.AuditLogStore, createdBy pgtype.UUID, spawnSource string, repos []restdtos.CreateSessionRequestReposElem) *CreateSessionError {
	logger := platform.Logger(ctx)
	if access == nil {
		// A wiring defect, never a fact about the caller: fail closed.
		logger.Error("httpapi: caller repo access: no CallerRepoAccess configured; refusing session creation")
		return &CreateSessionError{Status: http.StatusServiceUnavailable, Message: callerAccessUnchecked}
	}

	// A request's own shape, before any question: two repositories that
	// would be checked out under one name, and a repository on the trusted
	// host whose owner or name GitHub could not hold.
	names := make(map[string]int, len(repos))
	for i, repo := range repos {
		if first, taken := names[repo.Name]; taken {
			return &CreateSessionError{Status: http.StatusBadRequest, Message: fmt.Sprintf("repos[%d].name: duplicates repos[%d].name", i, first)}
		}
		names[repo.Name] = i
	}
	type question struct{ owner, name, fullName string }
	var questions []question
	asked := make(map[string]bool, len(repos))
	stopped := false
	for i, repo := range repos {
		owner, name, resolved := resolveTrustedOwnerRepo(repo.Url)
		if !resolved {
			// ResolveRepoEntitlement refuses this URL, in this same
			// order, with today's refusal: nothing to ask GitHub about,
			// here or after it.
			stopped = true
			continue
		}
		if problem := callerRepoNameProblem(repo.Url, owner, name); problem != "" {
			return &CreateSessionError{Status: http.StatusBadRequest, Message: fmt.Sprintf("repos[%d].url: %s", i, problem)}
		}
		key := repoaccess.FullName(owner, name)
		if stopped || asked[key] {
			continue
		}
		asked[key] = true
		questions = append(questions, question{owner: owner, name: name, fullName: owner + "/" + name})
	}
	if len(questions) == 0 {
		return nil
	}

	checkCtx, cancel := context.WithTimeout(ctx, access.CheckDeadline())
	defer cancel()
	unchecked := func(fullName, why string, err error) *CreateSessionError {
		logger.Warn("httpapi: caller repo access: "+why+"; refusing session creation, nothing written",
			"repo", fullName, "error", err, "spawn_source", spawnSource)
		return &CreateSessionError{Status: http.StatusServiceUnavailable, Message: callerAccessUncheckedFor(fullName)}
	}

	if err := checkCtx.Err(); err != nil {
		return unchecked(questions[0].fullName, "the check's deadline passed", err)
	}
	token, err := access.CallerToken(checkCtx, createdBy)
	switch {
	case errors.Is(err, ErrCallerNoGitHubIdentity):
		return denyCallerRepo(ctx, auditLogStore, createdBy, questions[0].fullName, callerRepoDenialNoGitHubIdentity, spawnSource)
	case err != nil:
		return unchecked(questions[0].fullName, "could not read the caller's GitHub token", err)
	}

	for _, q := range questions {
		if err := checkCtx.Err(); err != nil {
			return unchecked(q.fullName, "the check's deadline passed", err)
		}
		permissions, err := access.CallerRepoPermissions(checkCtx, createdBy, token, q.owner, q.name)
		switch {
		case errors.Is(err, ports.ErrAuthenticationFailed):
			return denyCallerRepo(ctx, auditLogStore, createdBy, q.fullName, callerRepoDenialTokenRefused, spawnSource)
		case err != nil:
			return unchecked(q.fullName, "no answer from GitHub", err)
		case !permissions.Pull:
			return denyCallerRepo(ctx, auditLogStore, createdBy, q.fullName, callerRepoDenialNotReadable, spawnSource)
		}
	}
	return nil
}

// denyCallerRepo logs, counts and audits one refusal of authorizeCallerRepos,
// exactly as denyRepoEntitlement does the entitlement gate's, and returns
// its 403. The audit row names the repository as the request did, with the
// reason: for a repository the caller cannot read it is the same row
// whether this deployment knows the repository or not.
func denyCallerRepo(ctx context.Context, auditLogStore *postgres.AuditLogStore, createdBy pgtype.UUID, fullName, reason, spawnSource string) *CreateSessionError {
	logger := platform.Logger(ctx)
	logger.Warn("httpapi: caller repo access: session creation refused",
		"repo", fullName, "reason", reason, "spawn_source", spawnSource, "actor_user_id", createdBy.String())

	recordRepoEntitlementDenial(ctx, spawnSource, reason)

	if err := auditlog.Record(ctx, auditLogStore, createdBy, "session.repo_entitlement_denied", "repo", fullName, map[string]any{
		"spawn_source": spawnSource,
		"reason":       reason,
	}); err != nil {
		logger.Error("httpapi: caller repo access: record denial audit log failed", "error", err, "repo", fullName)
	}

	message := callerRepoNotAvailablePrefix + fullName
	switch reason {
	case callerRepoDenialNoGitHubIdentity:
		message = callerNoGitHubIdentityMessage
	case callerRepoDenialTokenRefused:
		message = callerTokenRefusedMessage
	}
	return &CreateSessionError{Status: http.StatusForbidden, Message: message}
}
