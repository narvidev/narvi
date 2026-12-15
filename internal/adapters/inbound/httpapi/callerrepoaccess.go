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
// definition names), a child session (its parent's), or a model probe (the
// probe repository an administrator names in Settings).
//
// It runs after the runtime choice and the idempotency replay, and after
// the request's shape is validated (validateCreateSessionRequest: names,
// URLs, branches), so a malformed request is refused before GitHub is
// asked anything; then before CreateSessionCore, with no transaction
// open, all within SessionCreateRepoAccessDeadline:
//
//  1. Two repositories with one checkout name refuse 400, before any
//     question.
//  2. Then for each repository, in request order, stopping at the first
//     refusal:
//     - a URL that names no trusted repository is left to the entitlement
//       gate (ResolveRepoEntitlement), which refuses it as it always has;
//       nothing is asked of GitHub for it, and no later repository is
//       checked here;
//     - a repository already asked about in this request (the same full
//       name, without regard to case) is not asked again;
//     - the caller's GitHub token: none (no GitHub identity, no stored
//       token, one that does not decrypt, or an empty one) refuses 403,
//       naming the remedy;
//     - the caller's access, through the shared repoaccess.Reader: GitHub
//       refusing the token (401) refuses 403; a repository the account
//       cannot read refuses 403 with one body whether this deployment
//       knows the repository or not; no answer (a failure of the code
//       host, a rate limit, any other answer about the request alone, the
//       breaker open, a store failure, the deadline passed) refuses 503
//       and nothing is cached or written.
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
// own GitHub account may do on one repository. An implementation returns:
//
//   - the permissions, and no error, for a definitive answer
//     (RepoPermissions{} when the account cannot read the repository);
//   - an error wrapping ErrCallerNoGitHubIdentity when the caller has no
//     usable token;
//   - an error wrapping ports.ErrAuthenticationFailed when GitHub refused
//     the token;
//   - any other error when no answer could be had.
//
// authorizeCallerRepos admits a repository only on Pull true with no
// error. NewCallerRepoAccess is the production implementation.
type CallerRepoAccess interface {
	CallerRepoPermissions(ctx context.Context, caller pgtype.UUID, owner, repo string) (ports.RepoPermissions, error)
	// CheckDeadline bounds the whole check of one create
	// (platform.Timeouts.SessionCreateRepoAccessDeadline in production).
	// A value at or below zero ends the check before its first question:
	// every create naming a trusted repository answers 503.
	CheckDeadline() time.Duration
}

// NewCallerRepoAccess is the CallerRepoAccess production wires: the
// caller's own GitHub token (sessionactor.CreatorGitHubToken, read and
// decrypted on every call, so a token removed is never served from a
// cache), reader, the process-wide repoaccess.Reader the warm-boot image
// gate shares, and deadline, the bound on one create's whole check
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

func (g githubCallerRepoAccess) CallerRepoPermissions(ctx context.Context, caller pgtype.UUID, owner, repo string) (ports.RepoPermissions, error) {
	if g.reader == nil || g.identities == nil {
		return ports.RepoPermissions{}, errors.New("httpapi: caller repo access: no reader or identity store configured")
	}
	token, err := sessionactor.CreatorGitHubToken(ctx, g.identities, g.tokenEncryptionKey, caller)
	switch {
	case errors.Is(err, sessionactor.ErrCreatorNoGitHubIdentity),
		errors.Is(err, sessionactor.ErrCreatorNoStoredToken),
		errors.Is(err, sessionactor.ErrCreatorTokenDecrypt):
		return ports.RepoPermissions{}, fmt.Errorf("%w: %w", ErrCallerNoGitHubIdentity, err)
	case err != nil:
		return ports.RepoPermissions{}, fmt.Errorf("httpapi: caller repo access: read the caller's GitHub token: %w", err)
	case token == "":
		return ports.RepoPermissions{}, ErrCallerNoGitHubIdentity
	}
	answer, err := g.reader.Permissions(ctx, caller.String(), owner, repo, func() (string, error) { return token, nil })
	if err != nil {
		return ports.RepoPermissions{}, err
	}
	return answer.Permissions, nil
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
	// would be checked out under one name.
	names := make(map[string]int, len(repos))
	for i, repo := range repos {
		if first, taken := names[repo.Name]; taken {
			return &CreateSessionError{Status: http.StatusBadRequest, Message: fmt.Sprintf("repos[%d].name: duplicates repos[%d].name", i, first)}
		}
		names[repo.Name] = i
	}

	checkCtx, cancel := context.WithTimeout(ctx, access.CheckDeadline())
	defer cancel()
	asked := make(map[string]bool, len(repos))
	for _, repo := range repos {
		owner, name, resolved := resolveTrustedOwnerRepo(repo.Url)
		if !resolved {
			// ResolveRepoEntitlement refuses this URL, in this same
			// order, with today's refusal: nothing to ask GitHub about.
			return nil
		}
		fullName := owner + "/" + name
		key := repoaccess.FullName(owner, name)
		if asked[key] {
			continue
		}
		if checkCtx.Err() != nil {
			logger.Warn("httpapi: caller repo access: the check's deadline passed; refusing session creation, nothing written",
				"repo", fullName, "spawn_source", spawnSource)
			return &CreateSessionError{Status: http.StatusServiceUnavailable, Message: callerAccessUncheckedFor(fullName)}
		}

		permissions, err := access.CallerRepoPermissions(checkCtx, createdBy, owner, name)
		switch {
		case errors.Is(err, ErrCallerNoGitHubIdentity):
			return denyCallerRepo(ctx, auditLogStore, createdBy, fullName, callerRepoDenialNoGitHubIdentity, spawnSource)
		case errors.Is(err, ports.ErrAuthenticationFailed):
			return denyCallerRepo(ctx, auditLogStore, createdBy, fullName, callerRepoDenialTokenRefused, spawnSource)
		case err != nil:
			logger.Warn("httpapi: caller repo access: no answer from GitHub; refusing session creation, nothing written",
				"repo", fullName, "error", err, "spawn_source", spawnSource)
			return &CreateSessionError{Status: http.StatusServiceUnavailable, Message: callerAccessUncheckedFor(fullName)}
		case !permissions.Pull:
			return denyCallerRepo(ctx, auditLogStore, createdBy, fullName, callerRepoDenialNotReadable, spawnSource)
		}
		asked[key] = true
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
