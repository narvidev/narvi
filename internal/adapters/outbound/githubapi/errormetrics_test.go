package githubapi

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/platform/metrictest"
)

func TestOperationName(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ method, path, want string }{
		{"GET", "/repos/acme/widgets", "get_repository"},
		{"GET", "/repos/acme/widgets/pulls/12", "get_pull_request"},
		{"PATCH", "/repos/acme/widgets/pulls/12", "update_pull_request"},
		{"GET", "/repos/acme/widgets/contents/docs/a/b.md", "get_contents"},
		{"PUT", "/repos/acme/widgets/contents/docs/a/b.md", "put_contents"},
		{"GET", "/repos/acme/widgets/compare/main...feat%2Fx", "compare_commits"},
		{"GET", "/repos/acme/widgets/branches/feat%2Fx/protection", "get_branch_protection"},
		{"DELETE", "/repos/acme/widgets/issues/3/labels/a%2Fb", "remove_label"},
		{"GET", "/api/v3/repos/acme/widgets/pulls/12/files", "list_pull_request_files"},
		{"POST", "/app/installations/77/access_tokens", "mint_installation_token"},
		{"GET", "/acme/widgets.git/info/refs", "git_push_refs"},
		{"POST", "/acme/widgets.git/git-receive-pack", "git_push"},
		{"DELETE", "/repos/acme/widgets", "other"},
		{"GET", "/repos/acme/widgets/contents/", "other"},
		{"GET", "/repos/acme//pulls", "other"},
		{"GET", "/repos/acme/widgets/pulls/12/anything", "other"},
		{"GET", "/repos/acme", "other"},
		{"GET", "/", "other"},
	} {
		if got := operationName(tt.method, tt.path); got != tt.want {
			t.Errorf("operationName(%s %s) = %q, want %q", tt.method, tt.path, got, tt.want)
		}
	}
}

// adapterOperations is what each function of this adapter and of the GitHub
// App client that builds a request path asks the code host for, in the order
// it builds them.
var adapterOperations = map[string][]string{
	"AddLabels":                          {"add_labels"},
	"CreateBranch":                       {"create_branch"},
	"CreateCheckRun":                     {"create_check_run"},
	"CreateCommitStatus":                 {"create_status"},
	"CreatePR":                           {"create_pull_request"},
	"CreateReview":                       {"create_review"},
	"GetCompareDiff":                     {"compare_commits"},
	"GetPRBody":                          {"get_pull_request"},
	"GetPullRequest":                     {"get_pull_request"},
	"GetPullRequestDiff":                 {"get_pull_request"},
	"GetTextFile":                        {"get_contents"},
	"IsAncestor":                         {"compare_commits"},
	"ListCheckRunsForRef":                {"list_check_runs"},
	"ListLabels":                         {"list_labels"},
	"ListMergedBetween":                  {"compare_commits"},
	"MergePR":                            {"merge_pull_request"},
	"MintInstallationToken":              {"get_app_installation", "mint_installation_token"},
	"PostIssueComment":                   {"create_comment"},
	"RegisterPRStack":                    {"register_stack"},
	"RemoveLabel":                        {"remove_label"},
	"RepoPermissions":                    {"get_repository"},
	"ResolveAppID":                       {"get_app"},
	"ResolveBranchSHA":                   {"get_repository", "get_commit"},
	"ResolveContractsFingerprint":        {"get_contents"},
	"UpdateCheckRun":                     {"update_check_run"},
	"UpdateFileContent":                  {"put_contents"},
	"UpdatePRBody":                       {"update_pull_request"},
	"branchRequiresApprovingReview":      {"get_branch_protection"},
	"fetchCIConclusion":                  {"get_combined_status", "list_check_runs"},
	"fetchCIConclusionLive":              {"get_combined_status", "list_check_runs"},
	"fetchChangedFilePaths":              {"list_pull_request_files"},
	"fetchChangedPathPrefixes":           {"list_pull_request_files"},
	"fetchFileContent":                   {"get_contents"},
	"fetchHadManualConflictResolution":   {"list_pull_request_commits"},
	"fetchHasApprovingReview":            {"list_reviews"},
	"fetchMergedPRDetail":                {"get_pull_request"},
	"fetchOpenPRDetail":                  {"get_pull_request"},
	"fetchReverts":                       {"search_issues"},
	"fetchReviewDecision":                {"list_reviews"},
	"fetchStatusPosters":                 {"list_statuses"},
	"findExistingOpenPR":                 {"list_pull_requests"},
	"requiredChecksFromBranchProtection": {"get_branch"},
	"requiredChecksFromRulesets":         {"get_branch_rules"},
	"resolveCodeOwnerTeam":               {"list_team_members"},
	"resolveCodeOwnerUser":               {"get_user"},
	"resolveLoginByID":                   {"get_user"},
	"searchOpenPRs":                      {"search_issues"},
}

// helperMethods is the method each of the adapter's request helpers sends.
var helperMethods = map[string]string{
	"doGet": http.MethodGet, "doGetAs": http.MethodGet, "doPost": http.MethodPost, "doPut": http.MethodPut, "doPatch": http.MethodPatch,
}

var (
	// pathVerb is a formatting verb in a path's format string.
	pathVerb = regexp.MustCompile(`%[sd]`)
	// apiPath is a format string that is a path of the API.
	apiPath = regexp.MustCompile(`^(%s)?/(repos|app|apps|search|user|users|orgs)/`)
)

// TestEveryRequestNamesItsOperation reads the sources of this adapter and
// of the GitHub App client, and names each request they build, by the method
// it is sent with and its path, as the transport does: it must be the
// operation adapterOperations says the function asks for. So a new endpoint
// is named before it is counted as "other", and none is counted as another.
func TestEveryRequestNamesItsOperation(t *testing.T) {
	t.Parallel()

	// The git push client's two and the App's own read build no format
	// string: TestOperationName and controlplane's
	// TestGitHubAppClientCountsErrors name them.
	named := map[string]bool{"git_push_refs": true, "git_push": true, "get_app": true}
	seen := map[string]bool{}
	for _, dir := range []string{".", "../githubapp"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no sources in %s (err %v)", dir, err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range parsed.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				paths, methods := requestsBuiltIn(fn)
				if len(paths) == 0 {
					continue
				}
				if len(methods) != len(paths) {
					t.Errorf("%s: %s builds %d request paths and names %d methods: this test cannot pair them", file, fn.Name.Name, len(paths), len(methods))
					continue
				}
				seen[fn.Name.Name] = true
				var got []string
				for i, path := range paths {
					got = append(got, operationName(methods[i], path))
					named[got[i]] = true
				}
				if want := adapterOperations[fn.Name.Name]; !slices.Equal(got, want) {
					t.Errorf("%s: %s asks for %v, counted as %v: name it in operations and in adapterOperations", file, fn.Name.Name, want, got)
				}
			}
		}
	}
	for fn := range adapterOperations {
		if !seen[fn] {
			t.Errorf("no function %s builds a request path: drop it from adapterOperations, or the scan no longer sees it", fn)
		}
	}
	for _, op := range operations {
		if !named[op.name] {
			t.Errorf("operation %s names no request the adapter makes", op.name)
		}
	}
}

// requestsBuiltIn is the API paths fn formats, each verb a segment, and the
// methods fn sends requests with, both in source order.
func requestsBuiltIn(fn *ast.FuncDecl) (paths, methods []string) {
	ast.Inspect(fn, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if pkg, ok := n.X.(*ast.Ident); ok && pkg.Name == "http" && strings.HasPrefix(n.Sel.Name, "Method") {
				methods = append(methods, strings.ToUpper(strings.TrimPrefix(n.Sel.Name, "Method")))
			}
		case *ast.CallExpr:
			sel, ok := n.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if method := helperMethods[sel.Sel.Name]; method != "" {
				methods = append(methods, method)
			}
			if sel.Sel.Name != "Sprintf" || len(n.Args) == 0 {
				return true
			}
			lit, ok := n.Args[0].(*ast.BasicLit)
			if !ok {
				return true
			}
			format, err := strconv.Unquote(lit.Value)
			if err != nil || !apiPath.MatchString(format) {
				return true
			}
			path, _, _ := strings.Cut(strings.TrimPrefix(format, "%s"), "?")
			paths = append(paths, pathVerb.ReplaceAllString(path, "x"))
		}
		return true
	})
	return paths, methods
}

// TestCountErrors: each failure moves github_api_errors_total once under
// its operation and class, a success nothing, and the response is handed on
// whole either way.
func TestCountErrors(t *testing.T) {
	const credential = "Bearer secret-credential"
	limited := `{"message":"You have exceeded a secondary rate limit"}`
	denied := `{"message":"Resource not accessible by personal access token"}` + strings.Repeat(" ", 2*peekBodyBytes) + "end"
	for _, tc := range []struct {
		name      string
		status    int
		header    [2]string
		body      string
		wantClass string
	}{
		{name: "a success", status: 200, body: "{}"},
		{name: "a redirect", status: 304},
		{name: "a 401", status: 401, body: "{}", wantClass: "authentication"},
		{name: "a 403 that denies, its long body whole", status: 403, body: denied, wantClass: "authentication"},
		{name: "a 403 that says a limit was reached", status: 403, body: limited, wantClass: "rate_limited"},
		{name: "a 403 with no requests left", status: 403, header: [2]string{"X-RateLimit-Remaining", "0"}, body: "{}", wantClass: "rate_limited"},
		{name: "a 403 that says when to retry", status: 403, header: [2]string{"Retry-After", "60"}, body: "{}", wantClass: "rate_limited"},
		{name: "a 429", status: 429, wantClass: "rate_limited"},
		{name: "a 404", status: 404, body: "{}", wantClass: "other"},
		{name: "a 422", status: 422, body: "{}", wantClass: "other"},
		{name: "a 500", status: 500, wantClass: "server_error"},
		{name: "a 503", status: 503, wantClass: "server_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotCredential string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotCredential = r.Header.Get("Authorization")
				if tc.header[0] != "" {
					w.Header().Set(tc.header[0], tc.header[1])
				}
				w.WriteHeader(tc.status)
				if tc.status != http.StatusNotModified {
					_, _ = io.WriteString(w, tc.body)
				}
			}))
			defer srv.Close()
			req, _ := http.NewRequest(http.MethodGet, srv.URL+"/repos/acme/widgets/pulls/12", nil)
			req.Header.Set("Authorization", credential)
			client := &http.Client{Transport: CountErrors(http.DefaultTransport)}
			var want metrictest.Attrs
			if tc.wantClass != "" {
				want = metrictest.Attrs{"op": "get_pull_request", "class": tc.wantClass}
			}
			metrictest.Moved(t, "github_api_errors_total", want, func() {
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				got, err := io.ReadAll(resp.Body)
				if err != nil || string(got) != tc.body || resp.StatusCode != tc.status {
					t.Errorf("handed on status %d and %d bytes (err %v), want %d and %d", resp.StatusCode, len(got), err, tc.status, len(tc.body))
				}
			})
			if gotCredential != credential {
				t.Errorf("the code host got the credential %q, want it untouched", gotCredential)
			}
		})
	}
}

type failingTransport struct{ err error }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

// TestCountErrors_NoAnswer: no answer is the code host's failure, unless
// the caller had left.
func TestCountErrors_NoAnswer(t *testing.T) {
	left, leave := context.WithCancel(context.Background())
	leave()
	late, stop := context.WithTimeout(context.Background(), time.Nanosecond)
	defer stop()
	<-late.Done()
	failed := metrictest.Attrs{"op": "git_push", "class": "server_error"}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want metrictest.Attrs
	}{
		{"unreachable", context.Background(), failed},
		{"no answer in time", late, failed},
		{"the caller left", left, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cause := errors.New("no answer")
			req, _ := http.NewRequestWithContext(tc.ctx, http.MethodPost, "https://code.example.test/acme/widgets.git/git-receive-pack", nil)
			metrictest.Moved(t, "github_api_errors_total", tc.want, func() {
				if _, err := CountErrors(failingTransport{cause}).RoundTrip(req); !errors.Is(err, cause) {
					t.Errorf("err = %v, want the transport's own", err)
				}
			})
		})
	}
}

// brokenBody yields some bytes, then fails.
type brokenBody struct {
	io.Reader
	err error
}

func (b *brokenBody) Read(p []byte) (int, error) {
	if n, err := b.Reader.Read(p); err == nil {
		return n, nil
	}
	return 0, b.err
}

// TestCountErrors_TheCallersBody: a request whose own body breaks off, or
// goes over the limit it is read under, while it is sent is no failure of
// the code host; one the code host cuts short is, though its body is then
// left unread, and so is one it got whole and never answered.
func TestCountErrors_TheCallersBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hangUp := r.Header.Get("X-Hang-Up")
		if hangUp != "midway" {
			if _, err := io.Copy(io.Discard, r.Body); err != nil || hangUp == "" {
				return
			}
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	}))
	defer srv.Close()
	client := &http.Client{Transport: CountErrors(http.DefaultTransport)}
	for _, tc := range []struct {
		name   string
		body   io.Reader
		hangUp string
		want   metrictest.Attrs
	}{
		{"sent whole", io.MultiReader(strings.NewReader("a pack")), "", nil},
		{"breaks off", &brokenBody{strings.NewReader("half a pack"), io.ErrUnexpectedEOF}, "", nil},
		{"goes over its limit", http.MaxBytesReader(nil, io.NopCloser(strings.NewReader("a long pack")), 4), "", nil},
		{"the code host hangs up midway", io.LimitReader(zeros{}, 64<<20), "midway", metrictest.Attrs{"op": "git_push", "class": "server_error"}},
		{"sent whole, never answered", io.MultiReader(strings.NewReader("a pack")), "after", metrictest.Attrs{"op": "git_push", "class": "server_error"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, srv.URL+"/acme/widgets.git/git-receive-pack", tc.body)
			if err != nil {
				t.Fatal(err)
			}
			req.ContentLength = -1
			if tc.hangUp != "" {
				req.Header.Set("X-Hang-Up", tc.hangUp)
			}
			sent := req.Body
			metrictest.Moved(t, "github_api_errors_total", tc.want, func() {
				resp, err := client.Do(req)
				if wantErr := tc.name != "sent whole"; (err != nil) != wantErr {
					t.Errorf("err = %v, want a failure: %v", err, wantErr)
				}
				if err == nil {
					_ = resp.Body.Close()
				}
			})
			if req.Body != sent {
				t.Error("the transport changed the request it was given")
			}
		})
	}
}

// TestTrackedBody_AReadAfterItsCloseIsNoFailure: the transport closes a body
// when the request is over, and what a read still under way then answers did
// not end it.
func TestTrackedBody_AReadAfterItsCloseIsNoFailure(t *testing.T) {
	t.Parallel()

	for _, closed := range []bool{false, true} {
		req, err := http.NewRequest(http.MethodPost, "https://code.example.test/acme/widgets.git/git-receive-pack", &brokenBody{strings.NewReader(""), errors.New("read on a closed body")})
		if err != nil {
			t.Fatal(err)
		}
		_, body := trackBody(req)
		if closed {
			_ = body.Close()
		}
		if _, err := body.Read(make([]byte, 1)); err == nil {
			t.Fatal("the read succeeded")
		}
		if got := body.failed(); got == closed {
			t.Errorf("closed first %v: failed() = %v", closed, got)
		}
	}
}

// zeros is an endless body.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) { return len(p), nil }

// refusedResponse answers a 403 with body.
type refusedResponse struct {
	header http.Header
	body   io.ReadCloser
}

func (r refusedResponse) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusForbidden, Header: r.header, Body: r.body}, nil
}

// leavingBody is a response body whose reader's caller leaves midway. It
// remembers that it was closed.
type leavingBody struct {
	leave  context.CancelFunc
	closed bool
}

func (b *leavingBody) Read([]byte) (int, error) {
	if b.leave == nil {
		return 0, io.EOF
	}
	b.leave()
	return 0, context.Canceled
}

func (b *leavingBody) Close() error { b.closed = true; return nil }

// TestCountErrors_A403ReadHalfway: a caller that leaves while a 403's body
// is read leaves it unknown which 403 it was, so none is counted, unless its
// headers already said a limit was reached. The body handed on still closes
// the one that came.
func TestCountErrors_A403ReadHalfway(t *testing.T) {
	for _, tc := range []struct {
		name   string
		header http.Header
		leaves bool
		want   metrictest.Attrs
	}{
		{"read whole", http.Header{}, false, metrictest.Attrs{"op": "get_repository", "class": "authentication"}},
		{"the caller left", http.Header{}, true, nil},
		{"the caller left, the headers had said", http.Header{"Retry-After": {"60"}}, true, metrictest.Attrs{"op": "get_repository", "class": "rate_limited"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			body := &leavingBody{}
			if tc.leaves {
				body.leave = cancel
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://code.example.test/repos/acme/widgets", nil)
			if err != nil {
				t.Fatal(err)
			}
			metrictest.Moved(t, "github_api_errors_total", tc.want, func() {
				resp, err := CountErrors(refusedResponse{tc.header, body}).RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				if err := resp.Body.Close(); err != nil || !body.closed {
					t.Errorf("closing the body handed on: err %v, the one that came closed %v", err, body.closed)
				}
			})
		})
	}
}

// TestClientsCountErrors: the adapter's client and the push endpoint's both
// count, under their gates.
func TestClientsCountErrors(t *testing.T) {
	t.Parallel()

	gated, ok := NewGatedClient(nil, nil).Transport.(*shadowRoundTripper)
	if !ok {
		t.Fatal("NewGatedClient's transport is not the shadow gate")
	}
	push, ok := NewGitPushClient(nil).Transport.(*gitPushRoundTripper)
	if !ok {
		t.Fatal("NewGitPushClient's transport is not the push gate")
	}
	for name, next := range map[string]http.RoundTripper{"the adapter's": gated.next, "the push endpoint's": push.next} {
		if counted, ok := next.(errorCountingTransport); !ok || counted.next != http.DefaultTransport {
			t.Errorf("%s gate passes to %T, want the counting transport over the default one", name, next)
		}
	}
}
