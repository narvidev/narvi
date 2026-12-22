package githubapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// GitPushCodeHost reaches the code host's git smart-HTTP receive-pack
// service on behalf of the control plane's push endpoint
// (internal/adapters/inbound/httpapi's gitpush.go, technical plan §30.4),
// authenticated with the credential the endpoint hands it -- the session
// creator's, which never leaves the control plane -- through
// NewGitPushClient's gated transport. It sets only its own headers: no
// header of the sandbox's request ever reaches the code host.
type GitPushCodeHost struct {
	client  *http.Client
	baseURL func(owner, repo string) string
}

// NewGitPushCodeHost builds the endpoint's GitPushCodeHost: isLive is the
// egress gate's resolver (NewGitPushClient), and baseURL the code host's
// smart-HTTP base for owner/repo, GitHubGitPushBaseURL in production.
func NewGitPushCodeHost(isLive func(ctx context.Context, repoFullName string) bool, baseURL func(owner, repo string) string) *GitPushCodeHost {
	return &GitPushCodeHost{client: NewGitPushClient(isLive), baseURL: baseURL}
}

// GitHubGitPushBaseURL is GitHub's git smart-HTTP base for owner/repo.
func GitHubGitPushBaseURL(owner, repo string) string {
	return "https://github.com/" + owner + "/" + repo + ".git"
}

// gitPushUserAgent is the User-Agent of every request GitPushCodeHost
// makes; the sandbox's own is never forwarded.
const gitPushUserAgent = "narvi-control-plane/git-push"

// Advertisement asks for owner/repo's receive-pack ref advertisement,
// which the code host serves only to a credential that can push. The
// caller closes the response's body.
func (u *GitPushCodeHost) Advertisement(ctx context.Context, owner, repo, token string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.baseURL(owner, repo)+"/info/refs?service=git-receive-pack", nil)
	if err != nil {
		return nil, fmt.Errorf("githubapi: build the receive-pack advertisement request: %w", err)
	}
	setGitPushHeaders(req, token, "application/x-git-receive-pack-advertisement")
	return u.client.Do(req)
}

// ReceivePack sends body, a receive-pack request the endpoint has
// already decided on, to owner/repo, chunked, and returns the code host's
// answer. The caller closes the response's body.
func (u *GitPushCodeHost) ReceivePack(ctx context.Context, owner, repo, token string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.baseURL(owner, repo)+"/git-receive-pack", body)
	if err != nil {
		return nil, fmt.Errorf("githubapi: build the receive-pack request: %w", err)
	}
	req.ContentLength = -1
	req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
	setGitPushHeaders(req, token, "application/x-git-receive-pack-result")
	return u.client.Do(req)
}

// setGitPushHeaders sets the credential, the accepted type and the fixed
// user agent.
func setGitPushHeaders(req *http.Request, token, accept string) {
	req.SetBasicAuth("x-access-token", token)
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", gitPushUserAgent)
}

// NewGitPushClient builds the http.Client the control plane's push
// endpoint (internal/adapters/inbound/httpapi's gitpush.go, technical plan
// §30.4) reaches the code host's git smart-HTTP service with. Like
// NewGatedClient, it is the only way to build one, and its transport is
// the endpoint's layer-0 egress gate (§30.2): a GET (the ref
// advertisement, a read) passes; any other request must name its
// repository in a /{owner}/{repo}[.git]/git-receive-pack path, and isLive
// must resolve that repository live, or the request fails with an error.
//
// Unlike NewGatedClient's gate, this one never records and never
// synthesizes success: a push is not an API write the ledger can describe
// or a caller can be told happened, and the endpoint itself refuses a
// shadow session before it gets here (its own egress check), so this
// gate firing means two layers disagreed. It never reads the request's
// body either, which is the pack being pushed.
//
// Redirects are never followed: the endpoint answers the sandbox with
// what the code host said, never with what some other URL said.
func NewGitPushClient(isLive func(ctx context.Context, repoFullName string) bool) *http.Client {
	return &http.Client{
		Transport: &gitPushRoundTripper{next: CountErrors(http.DefaultTransport), resolve: isLive},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type gitPushRoundTripper struct {
	next    http.RoundTripper
	resolve func(ctx context.Context, repoFullName string) bool
}

func (rt *gitPushRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet {
		return rt.next.RoundTrip(req)
	}
	repoFullName := receivePackRepo(req.URL.Path)
	if repoFullName == "" {
		closeBody(req)
		return nil, fmt.Errorf("githubapi: refusing a %s to %q: not a git-receive-pack path naming one repository, so its egress mode cannot be resolved", req.Method, req.URL.Path)
	}
	if rt.resolve == nil || !rt.resolve(req.Context(), repoFullName) {
		closeBody(req)
		return nil, fmt.Errorf("githubapi: refusing a %s to %q: %s is not live", req.Method, req.URL.Path, repoFullName)
	}
	return rt.next.RoundTrip(req)
}

// closeBody closes a refused request's body unread, as a RoundTripper
// must close it on every path.
func closeBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

// receivePackRepo pulls "owner/repo" out of a /{owner}/{repo}[.git]/
// git-receive-pack path, or returns "" for any other path.
func receivePackRepo(p string) string {
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	if len(parts) != 3 || parts[2] != "git-receive-pack" {
		return ""
	}
	owner, repo := parts[0], strings.TrimSuffix(parts[1], ".git")
	if owner == "" || repo == "" {
		return ""
	}
	return owner + "/" + repo
}
