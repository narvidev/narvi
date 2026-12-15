package httpapi

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/repoaccess"
	"github.com/narvidev/narvi/internal/platform"
)

// EveryRepoReadable is a CallerRepoAccess that answers every repository
// readable and pushable by every caller. The shared httpapi test rigs
// default to it, so a test about something other than §31.4's access
// check keeps its own subject; callerrepoaccess_integration_test.go
// exercises the production NewCallerRepoAccess instead.
type EveryRepoReadable struct{}

func (EveryRepoReadable) CallerRepoPermissions(context.Context, pgtype.UUID, string, string) (ports.RepoPermissions, error) {
	return ports.RepoPermissions{Pull: true, Push: true}, nil
}

// CheckDeadline is the shipped SessionCreateRepoAccessDeadline.
func (EveryRepoReadable) CheckDeadline() time.Duration {
	return platform.DefaultTimeouts().SessionCreateRepoAccessDeadline
}

// scriptedRepoAccess answers per "owner/repo" and records every question.
// deadline, when not zero, replaces the shipped check deadline.
type scriptedRepoAccess struct {
	answers  map[string]ports.RepoPermissions
	errs     map[string]error
	asked    []string
	deadline time.Duration
	blockOn  map[string]bool // wait for the question's context to end, then answer its error
}

func (s *scriptedRepoAccess) CheckDeadline() time.Duration {
	if s.deadline != 0 {
		return s.deadline
	}
	return platform.DefaultTimeouts().SessionCreateRepoAccessDeadline
}

func (s *scriptedRepoAccess) CallerRepoPermissions(ctx context.Context, _ pgtype.UUID, owner, repo string) (ports.RepoPermissions, error) {
	key := owner + "/" + repo
	s.asked = append(s.asked, key)
	if s.blockOn[key] {
		<-ctx.Done()
		return ports.RepoPermissions{}, ctx.Err()
	}
	if err, ok := s.errs[key]; ok {
		return ports.RepoPermissions{}, err
	}
	return s.answers[key], nil
}

func repoElem(name, url string) restdtos.CreateSessionRequestReposElem {
	return restdtos.CreateSessionRequestReposElem{Name: name, Url: url}
}

// TestAuthorizeCallerRepos_WithoutADenial pins every outcome of
// authorizeCallerRepos that writes nothing (a denial writes an audit row
// and is proven against Postgres in callerrepoaccess_integration_test.go):
// what the route answers, and which repositories were asked about.
func TestAuthorizeCallerRepos_WithoutADenial(t *testing.T) {
	readable := ports.RepoPermissions{Pull: true}
	caller := pgtype.UUID{Bytes: [16]byte{1}, Valid: true}
	tests := []struct {
		name       string
		access     *scriptedRepoAccess
		nilAccess  bool
		repos      []restdtos.CreateSessionRequestReposElem
		wantStatus int // 0: admitted to the next stage
		wantBody   string
		wantAsked  []string
	}{
		{
			name:      "one readable repository",
			access:    &scriptedRepoAccess{answers: map[string]ports.RepoPermissions{"acme/widgets": readable}},
			repos:     []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets")},
			wantAsked: []string{"acme/widgets"},
		},
		{
			name:      "read without push suffices",
			access:    &scriptedRepoAccess{answers: map[string]ports.RepoPermissions{"acme/widgets": {Pull: true, Push: false}}},
			repos:     []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets")},
			wantAsked: []string{"acme/widgets"},
		},
		{
			name:      "an empty repository list is left to request validation",
			access:    &scriptedRepoAccess{},
			repos:     nil,
			wantAsked: nil,
		},
		{
			name:      "a host other than the trusted one is left to the entitlement gate, unasked",
			access:    &scriptedRepoAccess{},
			repos:     []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://gitlab.example/acme/widgets")},
			wantAsked: nil,
		},
		{
			name:      "an untrusted repository stops the check before a later one is asked about",
			access:    &scriptedRepoAccess{answers: map[string]ports.RepoPermissions{"acme/widgets": readable}},
			repos:     []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets"), repoElem("other", "https://gitlab.example/acme/other"), repoElem("private", "https://github.com/acme/private")},
			wantAsked: []string{"acme/widgets"},
		},
		{
			name:       "two repositories with one checkout name: refused before any question",
			access:     &scriptedRepoAccess{answers: map[string]ports.RepoPermissions{"acme/widgets": readable, "acme/gadgets": readable, "acme/tools": readable}},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets"), repoElem("tools", "https://github.com/acme/tools"), repoElem("widgets", "https://github.com/acme/gadgets")},
			wantStatus: http.StatusBadRequest,
			wantBody:   "repos[2].name: duplicates repos[0].name",
			wantAsked:  nil,
		},
		{
			name:      "one repository named twice, in two spellings, under two names: asked about once",
			access:    &scriptedRepoAccess{answers: map[string]ports.RepoPermissions{"acme/widgets": readable}},
			repos:     []restdtos.CreateSessionRequestReposElem{repoElem("a", "https://github.com/acme/widgets"), repoElem("b", "https://github.com/ACME/Widgets.git")},
			wantAsked: []string{"acme/widgets"},
		},
		{
			name:       "the check's deadline passed before the first question",
			access:     &scriptedRepoAccess{deadline: -time.Second},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets")},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "could not check your access to acme/widgets on GitHub; nothing was created",
			wantAsked:  nil,
		},
		{
			name:       "the check's deadline passed during a question",
			access:     &scriptedRepoAccess{deadline: 50 * time.Millisecond, blockOn: map[string]bool{"acme/widgets": true}},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets"), repoElem("gadgets", "https://github.com/acme/gadgets")},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "could not check your access to acme/widgets on GitHub; nothing was created",
			wantAsked:  []string{"acme/widgets"},
		},
		{
			name:       "the code host did not answer",
			access:     &scriptedRepoAccess{errs: map[string]error{"acme/widgets": repoaccess.ErrNoAnswer}},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets")},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "could not check your access to acme/widgets on GitHub; nothing was created",
			wantAsked:  []string{"acme/widgets"},
		},
		{
			name:       "the breaker is open",
			access:     &scriptedRepoAccess{errs: map[string]error{"acme/widgets": repoaccess.ErrBreakerOpen}},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets")},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "could not check your access to acme/widgets on GitHub; nothing was created",
			wantAsked:  []string{"acme/widgets"},
		},
		{
			name:       "a rate limit is no answer",
			access:     &scriptedRepoAccess{errs: map[string]error{"acme/widgets": errors.Join(repoaccess.ErrNoAnswer, ports.ErrRateLimited)}},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets")},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "could not check your access to acme/widgets on GitHub; nothing was created",
			wantAsked:  []string{"acme/widgets"},
		},
		{
			name:       "a store failure reading the caller's token is no answer",
			access:     &scriptedRepoAccess{errs: map[string]error{"acme/widgets": errors.New("identity store unavailable")}},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets")},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "could not check your access to acme/widgets on GitHub; nothing was created",
			wantAsked:  []string{"acme/widgets"},
		},
		{
			name:       "no CallerRepoAccess at all refuses every create",
			nilAccess:  true,
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets")},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   callerAccessUnchecked,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var access CallerRepoAccess
			if !tc.nilAccess {
				access = tc.access
			}
			cerr := authorizeCallerRepos(context.Background(), access, nil, caller, "web", tc.repos)
			switch {
			case tc.wantStatus == 0 && cerr != nil:
				t.Fatalf("authorizeCallerRepos = %d %q, want admitted", cerr.Status, cerr.Message)
			case tc.wantStatus != 0 && cerr == nil:
				t.Fatalf("authorizeCallerRepos admitted, want %d %q", tc.wantStatus, tc.wantBody)
			case tc.wantStatus != 0 && (cerr.Status != tc.wantStatus || cerr.Message != tc.wantBody):
				t.Fatalf("authorizeCallerRepos = %d %q, want %d %q", cerr.Status, cerr.Message, tc.wantStatus, tc.wantBody)
			}
			if tc.access != nil && strings.Join(tc.access.asked, ",") != strings.Join(tc.wantAsked, ",") {
				t.Fatalf("asked about %v, want %v", tc.access.asked, tc.wantAsked)
			}
		})
	}
}

// TestCreateSession_CallsAuthorizeCallerReposBetweenReplayAndCore scans
// create.go: the POST /api/sessions handler calls authorizeCallerRepos
// exactly once, after the idempotency replay and the request's shape
// validation and before CreateSessionCore, and returns on its refusal -- so neither a later edit that drops the
// call nor one that moves it after the known check (or after the session
// is written) compiles past this test.
func TestCreateSession_CallsAuthorizeCallerReposBetweenReplayAndCore(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "create.go", nil, 0)
	if err != nil {
		t.Fatalf("parse create.go: %v", err)
	}
	var handler *ast.FuncDecl
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "CreateSession" {
			handler = fn
		}
	}
	if handler == nil {
		t.Fatal("create.go declares no func CreateSession")
	}

	firstCall := map[string]token.Pos{}
	calls := map[string]int{}
	var guardReturns bool
	ast.Inspect(handler.Body, func(n ast.Node) bool {
		if ifStmt, ok := n.(*ast.IfStmt); ok {
			if assign, ok := ifStmt.Init.(*ast.AssignStmt); ok && len(assign.Rhs) == 1 {
				if call, ok := assign.Rhs[0].(*ast.CallExpr); ok {
					if ident, ok := call.Fun.(*ast.Ident); ok && ident.Name == "authorizeCallerRepos" {
						last := ifStmt.Body.List[len(ifStmt.Body.List)-1]
						_, guardReturns = last.(*ast.ReturnStmt)
					}
				}
			}
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		ident, ok := call.Fun.(*ast.Ident)
		if !ok {
			return true
		}
		calls[ident.Name]++
		if _, seen := firstCall[ident.Name]; !seen {
			firstCall[ident.Name] = call.Pos()
		}
		return true
	})

	if calls["authorizeCallerRepos"] != 1 {
		t.Fatalf("CreateSession calls authorizeCallerRepos %d times, want exactly once", calls["authorizeCallerRepos"])
	}
	if !guardReturns {
		t.Fatal("CreateSession does not return from the block that handles authorizeCallerRepos' refusal")
	}
	for _, before := range []string{"authorizeRuntimeChoice", "replayCreate", "validateCreateSessionRequest"} {
		if firstCall[before] == token.NoPos || firstCall[before] > firstCall["authorizeCallerRepos"] {
			t.Errorf("%s must run before authorizeCallerRepos in CreateSession", before)
		}
	}
	if firstCall["CreateSessionCore"] == token.NoPos || firstCall["CreateSessionCore"] < firstCall["authorizeCallerRepos"] {
		t.Error("authorizeCallerRepos must run before CreateSessionCore in CreateSession")
	}
}
