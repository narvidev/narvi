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
	"os"
	"path/filepath"
	"regexp"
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

// pathVerb is a formatting verb in a path's format string.
var pathVerb = regexp.MustCompile(`%[sd]`)

// TestEveryPathNamesAnOperation reads the sources of this adapter and of
// the GitHub App client and fails on a request path no operation covers, so
// a new endpoint is named before it is counted as "other".
func TestEveryPathNamesAnOperation(t *testing.T) {
	t.Parallel()

	seen := 0
	for _, dir := range []string{".", "../githubapp"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no sources in %s (err %v)", dir, err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			src, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			fset := token.NewFileSet()
			parsed, err := parser.ParseFile(fset, file, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(parsed, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Sprintf" {
					return true
				}
				lit, ok := call.Args[0].(*ast.BasicLit)
				if !ok {
					return true
				}
				format, err := strconv.Unquote(lit.Value)
				if err != nil {
					return true
				}
				format = strings.TrimPrefix(format, "%s/")
				if format = "/" + strings.TrimPrefix(format, "/"); !regexp.MustCompile(`^/(repos|app|apps|search|user|users|orgs)/`).MatchString(format) {
					return true
				}
				seen++
				path, _, _ := strings.Cut(pathVerb.ReplaceAllString(format, "x"), "?")
				for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
					if operationName(method, path) != opOther {
						return true
					}
				}
				t.Errorf("%s: no operation names %s: add it to operations", fset.Position(lit.Pos()), path)
				return true
			})
		}
	}
	// The adapter alone builds more than thirty.
	if seen < 30 {
		t.Fatalf("read %d request paths, want at least 30: the scan no longer sees them", seen)
	}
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
