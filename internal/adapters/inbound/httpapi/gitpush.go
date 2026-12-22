// This file (gitpush.go) implements the control plane's push endpoint
// (technical plan §30.4): git's smart-HTTP receive-pack service for one
// session repo, through which a sandbox pushes its session's branch
// without ever holding a write-capable repository credential.
//
//	GET  /sessions/{sessionID}/git/{repoName}/info/refs?service=git-receive-pack
//	POST /sessions/{sessionID}/git/{repoName}/git-receive-pack
//
// Mounted outside /api, next to scm-credentials, and authenticated the
// same way: the sandbox's bearer, for its gen, with the same fences. Git
// sends credentials as HTTP Basic, so the username is the gen in decimal
// and the password the bearer; a request with none gets 401 and a Basic
// challenge, which makes git ask its credential helper (sandbox-agent's
// answers for the control plane's host locally).
//
// The endpoint holds the session creator's credential on the server and
// authenticates to the code host with it; the sandbox's own Authorization
// header is never forwarded. It forwards exactly one thing: an update of
// refs/heads/<branch> of that session repo, not a deletion, during the
// delivery the control plane started (sandbox.PushDeliveryOpen) of a live
// session (gitpush.DecideReceivePack decides the update). The code host's
// ref advertisement is forwarded unchanged but for its capabilities,
// narrowed to the ones the endpoint can vouch for (gitpush.
// FilterAdvertisementHead), so git on the sandbox computes its pack, and
// refuses a push behind its remote, exactly as it would against the code
// host. Whether an update is a fast-forward is not decided here: it would
// need the pack parsed. The pushing agent never forces, so the residual is
// a forced update of the session's own branch, inside that delivery, by
// another client holding the gen's bearer.

package httpapi

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/domain/gitpush"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/domain/sandbox"
	"github.com/narvidev/narvi/internal/platform"
)

// GitPushMaxRequestBytes caps a push's request body, decoded: the code
// host's own push size limit (2 GiB).
const GitPushMaxRequestBytes int64 = 2 << 30

// gitPushRefusal is the body of every refusal: generic, so a caller cannot
// tell the sub-cases apart. The log line names the specific one.
const gitPushRefusal = "this session cannot push to this repository now"

// GitPushCodeHost reaches the code host's receive-pack service with the
// creator's credential: githubapi.GitPushCodeHost in production, whose
// transport is the egress gate's second layer. The caller closes each
// response's body.
type GitPushCodeHost interface {
	Advertisement(ctx context.Context, owner, repo, token string) (*http.Response, error)
	ReceivePack(ctx context.Context, owner, repo, token string, body io.Reader) (*http.Response, error)
}

// GitPushDeps is what the push endpoint's two handlers read.
type GitPushDeps struct {
	Sessions   *postgres.SessionStore
	Sandboxes  *postgres.SandboxStore
	Users      *postgres.UserStore
	Identities *postgres.IdentityStore
	// PRSessions answers whether the session is a pull request's review
	// session, which never pushes.
	PRSessions interface {
		GetBySessionID(ctx context.Context, sessionID pgtype.UUID) (sqlcgen.GithubPrSession, error)
	}
	// Outbox resolves the session's current egress mode, monotone toward
	// suppression (postgres.OutboxStore.ResolveEffectiveMode): true is
	// shadow.
	Outbox interface {
		ResolveEffectiveMode(ctx context.Context, sessionID pgtype.UUID) bool
	}
	TokenEncryptionKey []byte
	// CodeHost reaches the code host.
	CodeHost GitPushCodeHost
	Timeouts platform.Timeouts
	// MaxRequestBytes caps a push's decoded body; zero means
	// GitPushMaxRequestBytes.
	MaxRequestBytes int64
}

// gitPushTarget is what an authorized request pushes: the session repo's
// owner and name on the code host, its branch, and the creator's token.
type gitPushTarget struct {
	owner  string
	repo   string
	branch string
	token  string
}

// GitPushInfoRefs serves the receive-pack ref advertisement.
func GitPushInfoRefs(d GitPushDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("service") != "git-receive-pack" {
			// Fetches never come through here: they use the read-only
			// installation token, scoped to one repository.
			http.Error(w, gitPushRefusal, http.StatusForbidden)
			countGitPush(r.Context(), "refused")
			return
		}
		target, _, logger, ok := authorizeGitPush(w, r, d)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), d.Timeouts.GitPushProxyTimeout)
		defer cancel()

		resp, err := d.CodeHost.Advertisement(ctx, target.owner, target.repo, target.token)
		if err != nil {
			logger.Warn("httpapi: git push: the code host's advertisement failed", "error", err)
			http.Error(w, "the code host could not be reached", http.StatusBadGateway)
			countGitPush(r.Context(), "code_host_failed")
			return
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			writeGitPushCodeHostFailure(r.Context(), w, logger, "advertisement", resp.StatusCode)
			return
		}

		head, err := readGitPushPkts(resp.Body, 3)
		if err != nil {
			logger.Warn("httpapi: git push: the code host's advertisement could not be read", "error", err)
			http.Error(w, "the code host's answer could not be read", http.StatusBadGateway)
			countGitPush(r.Context(), "code_host_failed")
			return
		}
		filtered, _, err := gitpush.FilterAdvertisementHead(head)
		if err != nil {
			logger.Warn("httpapi: git push: the code host's advertisement is not a receive-pack advertisement", "error", err)
			http.Error(w, "the code host's answer could not be read", http.StatusBadGateway)
			countGitPush(r.Context(), "code_host_failed")
			return
		}
		w.Header().Set("Content-Type", "application/x-git-receive-pack-advertisement")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write(filtered); err == nil {
			_, _ = io.Copy(w, resp.Body)
		}
		logger.Info("httpapi: git push: served the receive-pack advertisement", "repo", target.owner+"/"+target.repo, "branch", target.branch)
		countGitPush(r.Context(), "advertised")
	}
}

// GitPushReceivePack forwards one push.
func GitPushReceivePack(d GitPushDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		target, presented, logger, ok := authorizeGitPush(w, r, d)
		if !ok {
			return
		}
		// The command section must arrive within GitPushCommandSectionTimeout
		// of the checks above: a request held open is not decided on facts
		// it read long ago. The server sets no read timeout of its own.
		rc := http.NewResponseController(w)
		if err := rc.SetReadDeadline(time.Now().Add(d.Timeouts.GitPushCommandSectionTimeout)); err != nil {
			logger.Error("httpapi: git push: refusing: the request's read cannot be bounded", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			countGitPush(r.Context(), "refused")
			return
		}
		if r.Header.Get("Content-Type") != "application/x-git-receive-pack-request" {
			logger.Warn("httpapi: git push: refusing: not a receive-pack request", "content_type", r.Header.Get("Content-Type"))
			http.Error(w, "not a receive-pack request", http.StatusBadRequest)
			countGitPush(r.Context(), "refused")
			return
		}
		limit := d.MaxRequestBytes
		if limit <= 0 {
			limit = GitPushMaxRequestBytes
		}
		var body io.Reader = platform.MaxBytesReader(w, r.Body, limit)
		switch enc := r.Header.Get("Content-Encoding"); enc {
		case "":
		case "gzip":
			gz, err := gzip.NewReader(body)
			if err != nil {
				http.Error(w, "malformed request body", http.StatusBadRequest)
				countGitPush(r.Context(), "refused")
				return
			}
			defer func() { _ = gz.Close() }()
			body = platform.MaxBytesReader(w, gz, limit)
		default:
			logger.Warn("httpapi: git push: refusing: an unsupported content encoding", "content_encoding", enc)
			http.Error(w, "unsupported content encoding", http.StatusBadRequest)
			countGitPush(r.Context(), "refused")
			return
		}

		prefix, err := readGitPushCommands(body)
		if err != nil {
			var tooLarge *http.MaxBytesError
			switch {
			case errors.As(err, &tooLarge):
				logger.Warn("httpapi: git push: refusing: the request exceeds the push size limit", "limit_bytes", limit)
				http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			case errors.Is(err, os.ErrDeadlineExceeded):
				logger.Warn("httpapi: git push: refusing: the command section did not arrive in time", "bound", d.Timeouts.GitPushCommandSectionTimeout)
				http.Error(w, "request timeout", http.StatusRequestTimeout)
			default:
				logger.Warn("httpapi: git push: refusing: the command section could not be read", "error", err)
				http.Error(w, "malformed request body", http.StatusBadRequest)
			}
			countGitPush(r.Context(), "refused")
			return
		}
		cmds, _, err := gitpush.ParseReceivePackRequest(prefix)
		if err != nil {
			logger.Warn("httpapi: git push: refusing: a malformed command section", "error", err)
			http.Error(w, "malformed request body", http.StatusBadRequest)
			countGitPush(r.Context(), "refused")
			return
		}
		if err := gitpush.DecideReceivePack(cmds, target.branch); err != nil {
			logger.Warn("httpapi: git push: refusing the push", "reason", err.Error(), "repo", target.owner+"/"+target.repo, "branch", target.branch, "commands", gitPushCommandsForLog(cmds))
			http.Error(w, gitPushRefusal, http.StatusForbidden)
			countGitPush(r.Context(), "refused")
			return
		}
		rest := body
		if cmds.FlushOnly {
			// git's probe before a chunked push is exactly a flush:
			// nothing may follow it.
			var one [1]byte
			if n, _ := io.ReadFull(body, one[:]); n != 0 {
				logger.Warn("httpapi: git push: refusing: bytes after a flush-only command section")
				http.Error(w, "malformed request body", http.StatusBadRequest)
				countGitPush(r.Context(), "refused")
				return
			}
			rest = bytes.NewReader(nil)
		}

		// Every check again, on facts read now, right before anything is
		// forwarded: the delivery may have ended, the gen moved, the
		// sandbox stopped or the creator been disabled while the command
		// section arrived. Only the pack stream, bounded by
		// GitPushProxyTimeout, follows this check.
		fresh, why := checkGitPush(r.Context(), d, presented)
		if why == nil && fresh.branch != target.branch {
			why = refuseGitPush(http.StatusForbidden, "the session's branch changed while the command section was read")
		}
		if why != nil {
			writeGitPushRefusal(r.Context(), w, logger, why)
			return
		}
		target = fresh
		if err := rc.SetReadDeadline(time.Now().Add(d.Timeouts.GitPushProxyTimeout)); err != nil {
			logger.Error("httpapi: git push: refusing: the request's read cannot be bounded", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			countGitPush(r.Context(), "refused")
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), d.Timeouts.GitPushProxyTimeout)
		defer cancel()
		// Built fresh: the prefix this handler read and decided on, then
		// the rest of the stream, the pack, which it never reads. Sent
		// chunked; only the code host client's own headers reach the code host.
		resp, err := d.CodeHost.ReceivePack(ctx, target.owner, target.repo, target.token, io.MultiReader(bytes.NewReader(prefix), rest))
		if err != nil {
			logger.Warn("httpapi: git push: the push to the code host failed", "error", err, "repo", target.owner+"/"+target.repo, "branch", target.branch)
			http.Error(w, "the code host could not be reached", http.StatusBadGateway)
			countGitPush(r.Context(), "code_host_failed")
			return
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			writeGitPushCodeHostFailure(r.Context(), w, logger, "push", resp.StatusCode)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = io.Copy(w, resp.Body)

		logArgs := []any{"repo", target.owner + "/" + target.repo, "branch", target.branch, "code_host_status", resp.StatusCode}
		if len(cmds.Commands) == 1 {
			logArgs = append(logArgs, "ref", cmds.Commands[0].Ref, "old_sha", cmds.Commands[0].Old, "new_sha", cmds.Commands[0].New)
		} else {
			logArgs = append(logArgs, "probe", true)
		}
		logger.Info("httpapi: git push: forwarded the push", logArgs...)
		countGitPush(r.Context(), "pushed")
	}
}

// gitPushPresented is what a request presented: the session and repo of
// its path, and its credential, the gen and the bearer.
type gitPushPresented struct {
	sessionID pgtype.UUID
	repoName  string
	gen       string
	bearer    string
}

// gitPushRefusalReason is one failed check: the status answered, and the log
// line naming the check.
type gitPushRefusalReason struct {
	status int
	msg    string
	args   []any
}

func refuseGitPush(status int, msg string, args ...any) *gitPushRefusalReason {
	return &gitPushRefusalReason{status: status, msg: msg, args: args}
}

// writeGitPushRefusal answers a failed check with a generic body and logs
// the specific one.
func writeGitPushRefusal(ctx context.Context, w http.ResponseWriter, logger *slog.Logger, why *gitPushRefusalReason) {
	logger.Warn("httpapi: git push: refusing: "+why.msg, why.args...)
	body := gitPushRefusal
	switch why.status {
	case http.StatusInternalServerError:
		body = "internal error"
	case http.StatusNotFound:
		body = "session not found"
	case http.StatusGone:
		body = "session stopped"
	case http.StatusUnauthorized:
		body = "invalid sandbox credential"
	}
	http.Error(w, body, why.status)
	countGitPush(ctx, "refused")
}

// authorizeGitPush reads what the request presents and runs every check
// the two handlers share (checkGitPush), writing the refusal itself when
// one fails (ok false).
func authorizeGitPush(w http.ResponseWriter, r *http.Request, d GitPushDeps) (gitPushTarget, gitPushPresented, *slog.Logger, bool) {
	ctx := r.Context()
	var p gitPushPresented
	if err := p.sessionID.Scan(chi.URLParam(r, "sessionID")); err != nil {
		writeGitPushRefusal(ctx, w, platform.Logger(ctx), refuseGitPush(http.StatusNotFound, "malformed session id"))
		return gitPushTarget{}, p, nil, false
	}
	p.repoName = chi.URLParam(r, "repoName")
	logger := platform.Logger(platform.WithSessionID(ctx, p.sessionID.String())).With("repo_name", p.repoName)

	var hasAuth bool
	p.gen, p.bearer, hasAuth = r.BasicAuth()
	if !hasAuth || p.bearer == "" {
		w.Header().Set("WWW-Authenticate", `Basic realm="narvi"`)
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return gitPushTarget{}, p, logger, false
	}
	target, why := checkGitPush(ctx, d, p)
	if why != nil {
		writeGitPushRefusal(ctx, w, logger, why)
		return gitPushTarget{}, p, logger, false
	}
	return target, p, logger, true
}

// checkGitPush runs, in order, every check a push must pass, reading each
// fact fresh: the sandbox's fences (those of scm-credentials), the review
// session, the repo, the push window, the egress mode and the creator,
// whose token it decrypts last. The push handler runs it twice: once on
// the request's headers, and again once its command section is decided,
// right before anything is forwarded, so a request held open past any of
// these facts changing is refused.
func checkGitPush(ctx context.Context, d GitPushDeps, p gitPushPresented) (gitPushTarget, *gitPushRefusalReason) {
	sandboxRow, err := d.Sandboxes.Get(ctx, p.sessionID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return gitPushTarget{}, refuseGitPush(http.StatusNotFound, "no sandbox for the session")
		}
		return gitPushTarget{}, refuseGitPush(http.StatusInternalServerError, "get sandbox failed", "error", err)
	}
	if sandbox.IsDeadSandboxStatus(sandbox.State(sandboxRow.Status)) {
		return gitPushTarget{}, refuseGitPush(http.StatusGone, "the sandbox is stopped")
	}
	if gen, err := strconv.Atoi(p.gen); err != nil || gen != int(sandboxRow.Gen) {
		return gitPushTarget{}, refuseGitPush(http.StatusForbidden, "gen mismatch", "presented_gen", p.gen, "sandbox_gen", sandboxRow.Gen)
	}
	if !verifySandboxBearerToken(p.bearer, sandboxRow.TokenHash) {
		return gitPushTarget{}, refuseGitPush(http.StatusUnauthorized, "invalid sandbox bearer")
	}

	sessionRow, err := d.Sessions.Get(ctx, p.sessionID)
	if err != nil {
		return gitPushTarget{}, refuseGitPush(http.StatusInternalServerError, "get session failed", "error", err)
	}

	// A pull request's review session never pushes. A failed lookup is
	// never read as "not a review session".
	if _, err := d.PRSessions.GetBySessionID(ctx, p.sessionID); err == nil {
		return gitPushTarget{}, refuseGitPush(http.StatusForbidden, "a review session never pushes")
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return gitPushTarget{}, refuseGitPush(http.StatusInternalServerError, "get github pr session failed", "error", err)
	}

	target, reason := gitPushRepo(sessionRow.Repos, p.repoName)
	if reason != "" {
		return gitPushTarget{}, refuseGitPush(http.StatusForbidden, reason)
	}

	// The push window: the delivery the control plane started for this
	// gen, live, not cancelled, and not past its bound.
	window, err := sessionactor.ReadCreatorCredentialWindow(ctx, d.Sandboxes, p.sessionID, sandboxRow.Gen, d.Timeouts.MCPStatusDeliveryWindow)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return gitPushTarget{}, refuseGitPush(http.StatusForbidden, "gen mismatch while reading the push window", "presented_gen", sandboxRow.Gen)
		}
		return gitPushTarget{}, refuseGitPush(http.StatusInternalServerError, "read the push window failed", "error", err)
	}
	if !window.Push {
		return gitPushTarget{}, refuseGitPush(http.StatusForbidden, "no push delivery is under way for this gen")
	}

	// The session's egress mode now, monotone toward suppression: a
	// repository demoted since the delivery started is refused here (the
	// demotion sweep also cancels the delivery).
	if d.Outbox.ResolveEffectiveMode(ctx, p.sessionID) {
		return gitPushTarget{}, refuseGitPush(http.StatusForbidden, "the session resolves shadow")
	}

	if !sessionRow.CreatedBy.Valid {
		return gitPushTarget{}, refuseGitPush(http.StatusForbidden, "the session has no creator")
	}
	guard := sessionactor.CheckCreatorGuard(ctx, d.Users, sessionRow.CreatedBy)
	switch {
	case guard.Err != nil && !guard.ErrNotFound:
		return gitPushTarget{}, refuseGitPush(http.StatusInternalServerError, "get the session's creator failed", "error", guard.Err)
	case guard.Err != nil:
		return gitPushTarget{}, refuseGitPush(http.StatusForbidden, "the session's creator does not exist")
	case guard.Disabled:
		return gitPushTarget{}, refuseGitPush(http.StatusForbidden, "the session's creator is disabled")
	case guard.Viewer:
		return gitPushTarget{}, refuseGitPush(http.StatusForbidden, "the session's creator is a viewer")
	}
	token, err := sessionactor.CreatorGitHubToken(ctx, d.Identities, d.TokenEncryptionKey, sessionRow.CreatedBy)
	if err != nil {
		// The error never carries the token (CreatorGitHubToken).
		return gitPushTarget{}, refuseGitPush(http.StatusForbidden, "the session's creator has no usable GitHub credential", "error", err)
	}
	target.token = token
	return target, nil
}

// gitPushRepo finds repoName among the session's repos and returns what a
// push to it targets, or the reason it cannot be pushed: no such repo, no
// explicit branch, a branch the push rule refuses (the same rule
// completeProcessingTurn applies before it sends a push), or a URL that
// is not an owner/repo on a supported code host.
func gitPushRepo(rawRepos []byte, repoName string) (gitPushTarget, string) {
	var repos []sessionconfig.SessionConfigReposElem
	if err := json.Unmarshal(rawRepos, &repos); err != nil {
		return gitPushTarget{}, "the session's repos could not be read"
	}
	for _, repo := range repos {
		if repo.Name != repoName {
			continue
		}
		if repo.Branch == nil || *repo.Branch == "" {
			return gitPushTarget{}, "the repo has no explicit branch"
		}
		if err := reposource.ValidateBranch(*repo.Branch); err != nil {
			return gitPushTarget{}, "the repo's branch is one a push refuses"
		}
		if err := reposource.CheckRepoHost(repo.Url, ports.SupportedSourceControlHosts()...); err != nil {
			return gitPushTarget{}, "the repo is not on a supported source-control host"
		}
		owner, name, err := reposource.ParseOwnerRepo(repo.Url)
		if err != nil {
			return gitPushTarget{}, "the repo's url is not an owner/repo"
		}
		return gitPushTarget{owner: owner, repo: name, branch: *repo.Branch}, ""
	}
	return gitPushTarget{}, "no session repo of that name"
}

// writeGitPushCodeHostFailure answers a code host's non-200: an
// authentication or not-found answer is the creator's credential failing,
// 403; anything else is a bad gateway. None of the code host's headers
// (WWW-Authenticate, Set-Cookie) or body is copied.
func writeGitPushCodeHostFailure(ctx context.Context, w http.ResponseWriter, logger *slog.Logger, what string, status int) {
	logger.Warn("httpapi: git push: the code host refused the "+what, "code_host_status", status)
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		http.Error(w, gitPushRefusal, http.StatusForbidden)
		countGitPush(ctx, "code_host_refused")
	default:
		http.Error(w, "the code host could not complete the request", http.StatusBadGateway)
		countGitPush(ctx, "code_host_failed")
	}
}

// readGitPushPkts reads n whole pkt-lines from r and returns their bytes.
func readGitPushPkts(r io.Reader, n int) ([]byte, error) {
	var buf []byte
	for range n {
		raw, _, err := readGitPushPkt(r)
		if err != nil {
			return nil, err
		}
		buf = append(buf, raw...)
	}
	return buf, nil
}

// readGitPushCommands reads a receive-pack request's command section, up
// to and including its flush, or gitpush.MaxRequestPkts pkt-lines,
// whichever comes first; the parser refuses the latter.
func readGitPushCommands(r io.Reader) ([]byte, error) {
	var buf []byte
	for range gitpush.MaxRequestPkts {
		raw, kind, err := readGitPushPkt(r)
		if err != nil {
			return nil, err
		}
		buf = append(buf, raw...)
		if kind != gitpush.PktData {
			return buf, nil
		}
	}
	return buf, nil
}

// readGitPushPkt reads one whole pkt-line from r.
func readGitPushPkt(r io.Reader) ([]byte, gitpush.PktKind, error) {
	header := make([]byte, 4, gitpush.MaxPktLen)
	if _, err := io.ReadFull(r, header); err != nil {
		return nil, 0, fmt.Errorf("read a pkt-line header: %w", err)
	}
	n, kind, err := gitpush.PktLen(header)
	if err != nil {
		return nil, 0, err
	}
	raw := header[:n]
	if _, err := io.ReadFull(r, raw[4:]); err != nil {
		return nil, 0, fmt.Errorf("read a pkt-line: %w", err)
	}
	return raw, kind, nil
}

// gitPushCommandsForLog renders a refused request's commands for its log
// line: refs and object ids, never anything else.
func gitPushCommandsForLog(req gitpush.ReceivePackRequest) string {
	parts := make([]string, 0, len(req.Commands))
	for _, c := range req.Commands {
		parts = append(parts, c.Old+" "+c.New+" "+c.Ref)
	}
	return strings.Join(parts, "; ")
}

// gitPushMeterName is this endpoint's OTel meter name.
const gitPushMeterName = "narvi/httpapi-gitpush"

// gitPushProxyTotalCounter is resolved lazily, as every counter of this
// package's free-function handlers is.
var gitPushProxyTotalCounter = sync.OnceValue(func() metric.Int64Counter {
	c, err := otel.Meter(gitPushMeterName).Int64Counter(
		"git_push_proxy_total",
		metric.WithDescription("Count of every request the control plane's push endpoint (technical plan §30.4) answered, by outcome: \"advertised\" (a ref advertisement served), \"pushed\" (a push forwarded and answered 200 by the code host), \"refused\" (refused by the endpoint: a fence, a review or shadow session, no delivery under way, a creator who cannot push, or a command other than an update of the session's branch), \"code_host_refused\" (the code host refused the creator's credential) and \"code_host_failed\" (the code host could not be reached or answered with an error). A sustained \"refused\" rate on live sessions is sandboxes pushing outside the delivery the control plane started."),
		metric.WithUnit("{request}"),
	)
	if err != nil {
		platform.Logger(context.Background()).Error("httpapi: construct git_push_proxy_total counter failed", "error", err)
	}
	return c
})

// countGitPush counts one answered request.
func countGitPush(ctx context.Context, outcome string) {
	if c := gitPushProxyTotalCounter(); c != nil {
		c.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome)))
	}
}
