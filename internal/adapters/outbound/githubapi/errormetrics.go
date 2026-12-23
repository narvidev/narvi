package githubapi

// This file counts the code host's errors (technical plan §51.4). It sits
// in the transport, under the shadow gate, so it sees the requests that
// really leave and every one of them: a new method of the adapter cannot
// forget to count, and a write shadow mode suppressed is no request.
//
// It reads a request's method and path, to name the operation from a closed
// table, and a response's status, its rate-limit headers and, on a 403, the
// start of its body. It never reads a request's headers, which carry the
// credential, and exports nothing it read: the attributes are the
// operation's name and the error's class (§51.7).

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const githubMeterName = "narvi/githubapi"

// The class attribute's values.
const (
	// errorClassRateLimited: a 429, or a 403 the adapter itself reads as a
	// rate limit (isRateLimitedResponse).
	errorClassRateLimited = "rate_limited"
	// errorClassServer: a 5xx, or no answer at all.
	errorClassServer = "server_error"
	// errorClassAuthentication: a 401, or any other 403.
	errorClassAuthentication = "authentication"
	// errorClassOther: any other 4xx. Ordinary answers are among them: a
	// 404 for a file or a protection rule that does not exist, a 422 for a
	// branch that already does.
	errorClassOther = "other"
)

// opOther is the operation of a request the table does not name.
const opOther = "other"

// operation names the requests of one method to one path shape: "*" is one
// segment, a final "**" one or more.
type operation struct {
	method, path, name string
}

// operations is every request this adapter, its git push client and the
// GitHub App client make. TestEveryRequestNamesItsOperation reads their
// sources and fails on a request no entry names after its function.
var operations = []operation{
	{http.MethodGet, "/repos/*/*", "get_repository"},
	{http.MethodGet, "/repos/*/*/commits/*", "get_commit"},
	{http.MethodGet, "/repos/*/*/commits/*/check-runs", "list_check_runs"},
	{http.MethodGet, "/repos/*/*/commits/*/status", "get_combined_status"},
	{http.MethodGet, "/repos/*/*/commits/*/statuses", "list_statuses"},
	{http.MethodGet, "/repos/*/*/compare/*", "compare_commits"},
	{http.MethodGet, "/repos/*/*/contents/**", "get_contents"},
	{http.MethodPut, "/repos/*/*/contents/**", "put_contents"},
	{http.MethodPost, "/repos/*/*/git/refs", "create_branch"},
	{http.MethodGet, "/repos/*/*/branches/*", "get_branch"},
	{http.MethodGet, "/repos/*/*/branches/*/protection", "get_branch_protection"},
	{http.MethodGet, "/repos/*/*/rules/branches/*", "get_branch_rules"},
	{http.MethodGet, "/repos/*/*/pulls", "list_pull_requests"},
	{http.MethodPost, "/repos/*/*/pulls", "create_pull_request"},
	{http.MethodGet, "/repos/*/*/pulls/*", "get_pull_request"},
	{http.MethodPatch, "/repos/*/*/pulls/*", "update_pull_request"},
	{http.MethodPut, "/repos/*/*/pulls/*/merge", "merge_pull_request"},
	{http.MethodGet, "/repos/*/*/pulls/*/files", "list_pull_request_files"},
	{http.MethodGet, "/repos/*/*/pulls/*/commits", "list_pull_request_commits"},
	{http.MethodGet, "/repos/*/*/pulls/*/reviews", "list_reviews"},
	{http.MethodPost, "/repos/*/*/pulls/*/reviews", "create_review"},
	{http.MethodPost, "/repos/*/*/stacks", "register_stack"},
	{http.MethodPost, "/repos/*/*/issues/*/comments", "create_comment"},
	{http.MethodGet, "/repos/*/*/issues/*/labels", "list_labels"},
	{http.MethodPost, "/repos/*/*/issues/*/labels", "add_labels"},
	{http.MethodDelete, "/repos/*/*/issues/*/labels/*", "remove_label"},
	{http.MethodPost, "/repos/*/*/statuses/*", "create_status"},
	{http.MethodPost, "/repos/*/*/check-runs", "create_check_run"},
	{http.MethodPatch, "/repos/*/*/check-runs/*", "update_check_run"},
	{http.MethodGet, "/search/issues", "search_issues"},
	{http.MethodGet, "/user/*", "get_user"},
	{http.MethodGet, "/users/*", "get_user"},
	{http.MethodGet, "/orgs/*/teams/*/members", "list_team_members"},
	{http.MethodGet, "/apps/*", "get_app"},
	{http.MethodGet, "/app", "get_app"},
	{http.MethodGet, "/repos/*/*/installation", "get_app_installation"},
	{http.MethodPost, "/app/installations/*/access_tokens", "mint_installation_token"},
	{http.MethodGet, "/*/*/info/refs", "git_push_refs"},
	{http.MethodPost, "/*/*/git-receive-pack", "git_push"},
}

// enterpriseAPIPrefix opens every path of a self-hosted code host's API.
const enterpriseAPIPrefix = "/api/v3"

// operationName is the operation of a request with this method and escaped
// path, opOther when the table names none. The path is matched escaped, so
// a slash inside a branch or a label stays inside its segment.
func operationName(method, escapedPath string) string {
	segments := strings.Split(strings.TrimPrefix(escapedPath, enterpriseAPIPrefix), "/")
	for _, op := range operations {
		if op.method == method && matchSegments(strings.Split(op.path, "/"), segments) {
			return op.name
		}
	}
	return opOther
}

func matchSegments(pattern, segments []string) bool {
	for i, p := range pattern {
		if i >= len(segments) {
			return false
		}
		switch p {
		case "**":
			return segments[i] != ""
		case "*":
			if segments[i] == "" {
				return false
			}
		default:
			if segments[i] != p {
				return false
			}
		}
	}
	return len(pattern) == len(segments)
}

// githubAPIErrorsTotal is resolved on first use, against the meter provider
// registered by then: a client is built before anything measures it.
var githubAPIErrorsTotal = sync.OnceValue(func() metric.Int64Counter {
	c, err := otel.Meter(githubMeterName).Int64Counter(
		"github_api_errors_total",
		metric.WithDescription("Requests to the code host that failed (technical plan §51.4), by op (one closed list: the operation asked for, other when it is not named) and class: rate_limited, server_error (a 5xx, or no answer), authentication (a 401, or a 403 that is no rate limit), other (any other 4xx, ordinary ones among them: a file that does not exist, a branch that already does). A request the caller gave up on, or whose own body broke off while it was sent, is not counted, nor a write shadow mode suppressed. Never a repository, a path or a user."),
		metric.WithUnit("{request}"),
	)
	if err != nil {
		slog.Error("githubapi: construct github_api_errors_total counter failed", "error", err)
	}
	return c
})

// CountErrors returns next, counting each request the code host fails. The
// response is handed on as it came.
func CountErrors(next http.RoundTripper) http.RoundTripper {
	return errorCountingTransport{next: next}
}

type errorCountingTransport struct {
	next http.RoundTripper
}

func (t errorCountingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	sent, body := trackBody(req)
	resp, err := t.next.RoundTrip(sent)
	if err != nil && body.failed() {
		// The request's own body broke off, or went over its limit, while it
		// was being sent: nothing the code host did.
		return resp, err
	}
	if class := errorClass(req.Context(), resp, err); class != "" {
		githubAPIErrorsTotal().Add(req.Context(), 1, metric.WithAttributes(
			attribute.String("op", operationName(req.Method, req.URL.EscapedPath())),
			attribute.String("class", class),
		))
	}
	return resp, err
}

// trackBody returns req with a body that remembers whether reading it
// failed, and that body: nil for a request with no body, or with one held
// in memory (GetBody is set), which cannot fail and which net/http sends
// with its headers only when it recognizes its type.
func trackBody(req *http.Request) (*http.Request, *trackedBody) {
	if req.Body == nil || req.Body == http.NoBody || req.GetBody != nil {
		return req, nil
	}
	body := &trackedBody{ReadCloser: req.Body}
	// A RoundTripper does not change the request it is given: a copy.
	sent := req.WithContext(req.Context())
	sent.Body = body
	return sent, body
}

// trackedBody is a request body relayed as its caller sends it. The
// transport reads it on a goroutine of its own.
type trackedBody struct {
	io.ReadCloser
	closed, broke atomic.Bool
}

func (b *trackedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	// A read that fails once the transport has closed the body failed
	// because the request was already over.
	if err != nil && err != io.EOF && !b.closed.Load() {
		b.broke.Store(true)
	}
	return n, err
}

func (b *trackedBody) Close() error {
	b.closed.Store(true)
	return b.ReadCloser.Close()
}

// failed reports whether reading the body is what ended the request.
func (b *trackedBody) failed() bool { return b != nil && b.broke.Load() }

// errorClass is the class of what a request came back with, "" when it did
// not fail, or when its caller left before that was known.
func errorClass(ctx context.Context, resp *http.Response, err error) string {
	callerLeft := func() bool { return errors.Is(ctx.Err(), context.Canceled) }
	if err != nil {
		if callerLeft() {
			return ""
		}
		return errorClassServer
	}
	switch status := resp.StatusCode; {
	case status < http.StatusBadRequest:
		return ""
	case status >= http.StatusInternalServerError:
		return errorClassServer
	case status == http.StatusTooManyRequests:
		return errorClassRateLimited
	case status == http.StatusForbidden:
		message, err := peekBody(resp)
		switch {
		case isRateLimitedResponse(resp, message):
			return errorClassRateLimited
		case err != nil && callerLeft():
			// Half a message does not say which 403 this is.
			return ""
		}
		return errorClassAuthentication
	case status == http.StatusUnauthorized:
		return errorClassAuthentication
	default:
		return errorClassOther
	}
}

// peekBodyBytes bounds what peekBody reads: an error envelope's message.
const peekBodyBytes = 8 << 10

// peekBody returns the start of resp's body, and the error reading it met,
// and leaves the body to be read whole, from its first byte, by whoever is
// next.
func peekBody(resp *http.Response) (string, error) {
	if resp.Body == nil {
		return "", nil
	}
	// A read that fails here fails the same way for the next reader, who
	// is the one to report it.
	start, err := io.ReadAll(io.LimitReader(resp.Body, peekBodyBytes))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(start), resp.Body), resp.Body}
	return string(start), err
}
