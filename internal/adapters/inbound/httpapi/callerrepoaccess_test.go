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

// CallerToken is a token for every caller.
func (EveryRepoReadable) CallerToken(context.Context, pgtype.UUID) (string, error) {
	return "every-caller-token", nil
}

func (EveryRepoReadable) CallerRepoPermissions(context.Context, pgtype.UUID, string, string, string) (ports.RepoPermissions, error) {
	return ports.RepoPermissions{Pull: true, Push: true}, nil
}

// CheckDeadline is the shipped SessionCreateRepoAccessDeadline.
func (EveryRepoReadable) CheckDeadline() time.Duration {
	return platform.DefaultTimeouts().SessionCreateRepoAccessDeadline
}

// scriptedRepoAccess answers per "owner/repo" and records every question
// and every token read. deadline, when not zero, replaces the shipped
// check deadline.
type scriptedRepoAccess struct {
	answers    map[string]ports.RepoPermissions
	errs       map[string]error
	tokenErr   error
	asked      []string
	tokenReads int
	deadline   time.Duration
	// blockOn: wait for the question's context to end, then answer its
	// error; or, should that context never end, answer readable after
	// blockFor -- so a check that ignored its deadline would admit.
	blockOn  map[string]bool
	blockFor time.Duration
}

func (s *scriptedRepoAccess) CheckDeadline() time.Duration {
	if s.deadline != 0 {
		return s.deadline
	}
	return platform.DefaultTimeouts().SessionCreateRepoAccessDeadline
}

func (s *scriptedRepoAccess) CallerToken(context.Context, pgtype.UUID) (string, error) {
	s.tokenReads++
	if s.tokenErr != nil {
		return "", s.tokenErr
	}
	return "scripted-token", nil
}

func (s *scriptedRepoAccess) CallerRepoPermissions(ctx context.Context, _ pgtype.UUID, token, owner, repo string) (ports.RepoPermissions, error) {
	key := owner + "/" + repo
	s.asked = append(s.asked, key)
	if token != "scripted-token" {
		return ports.RepoPermissions{}, errors.New("scriptedRepoAccess: asked with a token CallerToken never returned")
	}
	if s.blockOn[key] {
		select {
		case <-ctx.Done():
			return ports.RepoPermissions{}, ctx.Err()
		case <-time.After(s.blockFor):
			return ports.RepoPermissions{Pull: true}, nil
		}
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
	maxOwner := "a-" + strings.Repeat("_", 3) + strings.Repeat("Z9", 17)             // 39 characters
	maxRepo := "w." + strings.Repeat("-", 3) + "_" + strings.Repeat("aZ0", 31) + "x" // 100 characters
	ownerProblem := "the owner must be 1 to 39 letters, digits, hyphens or underscores"
	repoProblem := `the repository name must be 1 to 100 letters, digits, dots, hyphens or underscores, and neither "." nor ".."`
	if len(maxOwner) != 39 || len(maxRepo) != 100 {
		t.Fatalf("fixture lengths %d and %d, want 39 and 100", len(maxOwner), len(maxRepo))
	}
	tests := []struct {
		name       string
		access     *scriptedRepoAccess
		nilAccess  bool
		repos      []restdtos.CreateSessionRequestReposElem
		wantStatus int // 0: admitted to the next stage
		wantBody   string
		wantAsked  []string
		wantReads  int // CallerToken calls
	}{
		{
			name:      "one readable repository",
			access:    &scriptedRepoAccess{answers: map[string]ports.RepoPermissions{"acme/widgets": readable}},
			repos:     []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets")},
			wantAsked: []string{"acme/widgets"},
			wantReads: 1,
		},
		{
			name:      "read without push suffices",
			access:    &scriptedRepoAccess{answers: map[string]ports.RepoPermissions{"acme/widgets": {Pull: true, Push: false}}},
			repos:     []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets")},
			wantAsked: []string{"acme/widgets"},
			wantReads: 1,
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
			wantReads: 1,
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
			wantReads: 1,
		},
		{
			name:       "the check's deadline passed before the first question",
			access:     &scriptedRepoAccess{deadline: -time.Second, answers: map[string]ports.RepoPermissions{"acme/widgets": readable}},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets")},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "could not check your access to acme/widgets on GitHub; nothing was created",
			wantAsked:  nil,
		},
		{
			name:       "the check's deadline passed during a question",
			access:     &scriptedRepoAccess{deadline: 50 * time.Millisecond, blockOn: map[string]bool{"acme/widgets": true}, blockFor: 3 * time.Second, answers: map[string]ports.RepoPermissions{"acme/gadgets": readable}},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets"), repoElem("gadgets", "https://github.com/acme/gadgets")},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "could not check your access to acme/widgets on GitHub; nothing was created",
			wantAsked:  []string{"acme/widgets"},
			wantReads:  1,
		},
		{
			name:       "the code host did not answer",
			access:     &scriptedRepoAccess{errs: map[string]error{"acme/widgets": repoaccess.ErrNoAnswer}},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets")},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "could not check your access to acme/widgets on GitHub; nothing was created",
			wantAsked:  []string{"acme/widgets"},
			wantReads:  1,
		},
		{
			name:       "the breaker is open",
			access:     &scriptedRepoAccess{errs: map[string]error{"acme/widgets": repoaccess.ErrBreakerOpen}},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets")},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "could not check your access to acme/widgets on GitHub; nothing was created",
			wantAsked:  []string{"acme/widgets"},
			wantReads:  1,
		},
		{
			name:       "a rate limit is no answer",
			access:     &scriptedRepoAccess{errs: map[string]error{"acme/widgets": errors.Join(repoaccess.ErrNoAnswer, ports.ErrRateLimited)}},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets")},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "could not check your access to acme/widgets on GitHub; nothing was created",
			wantAsked:  []string{"acme/widgets"},
			wantReads:  1,
		},
		{
			name:       "a store failure reading the caller's token is no answer",
			access:     &scriptedRepoAccess{tokenErr: errors.New("identity store unavailable")},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets")},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "could not check your access to acme/widgets on GitHub; nothing was created",
			wantAsked:  nil,
			wantReads:  1,
		},
		{
			name:      "three repositories: the caller's token is read once",
			access:    &scriptedRepoAccess{answers: map[string]ports.RepoPermissions{"acme/widgets": readable, "acme/gadgets": readable, "other/tools": readable}},
			repos:     []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets"), repoElem("gadgets", "https://github.com/acme/gadgets"), repoElem("tools", "https://github.com/other/tools")},
			wantAsked: []string{"acme/widgets", "acme/gadgets", "other/tools"},
			wantReads: 1,
		},
		{
			name:       "a readable repository answers for itself alone, not for its owner's others",
			access:     &scriptedRepoAccess{answers: map[string]ports.RepoPermissions{"acme/widgets": readable}, errs: map[string]error{"acme/private": repoaccess.ErrNoAnswer}},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets"), repoElem("private", "https://github.com/acme/private")},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "could not check your access to acme/private on GitHub; nothing was created",
			wantAsked:  []string{"acme/widgets", "acme/private"},
			wantReads:  1,
		},
		{
			name:      "the longest owner and repository name GitHub holds, in every admitted character",
			access:    &scriptedRepoAccess{answers: map[string]ports.RepoPermissions{maxOwner + "/" + maxRepo: readable}},
			repos:     []restdtos.CreateSessionRequestReposElem{repoElem("max", "https://github.com/"+maxOwner+"/"+maxRepo+".git")},
			wantAsked: []string{maxOwner + "/" + maxRepo},
			wantReads: 1,
		},
		{
			name:       "an owner of 200 000 characters: refused before any question",
			access:     &scriptedRepoAccess{},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("r", "https://github.com/"+strings.Repeat("a", 200000)+"/r")},
			wantStatus: http.StatusBadRequest,
			wantBody:   "repos[0].url: " + ownerProblem,
		},
		{
			name:       "an owner one character too long",
			access:     &scriptedRepoAccess{},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("r", "https://github.com/"+maxOwner+"x/r")},
			wantStatus: http.StatusBadRequest,
			wantBody:   "repos[0].url: " + ownerProblem,
		},
		{
			name:       "an owner with a dot",
			access:     &scriptedRepoAccess{},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("r", "https://github.com/ac.me/r")},
			wantStatus: http.StatusBadRequest,
			wantBody:   "repos[0].url: " + ownerProblem,
		},
		{
			name:       "a repository name one character too long",
			access:     &scriptedRepoAccess{},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("r", "https://github.com/acme/"+maxRepo+"x")},
			wantStatus: http.StatusBadRequest,
			wantBody:   "repos[0].url: " + repoProblem,
		},
		{
			name:       "a repository name with a character GitHub never holds",
			access:     &scriptedRepoAccess{},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("r", "https://github.com/acme/wid+gets")},
			wantStatus: http.StatusBadRequest,
			wantBody:   "repos[0].url: " + repoProblem,
		},
		{
			name:       "a repository named \".\"",
			access:     &scriptedRepoAccess{},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("r", "https://github.com/acme/.")},
			wantStatus: http.StatusBadRequest,
			wantBody:   "repos[0].url: " + repoProblem,
		},
		{
			name:       "a repository named \"..\"",
			access:     &scriptedRepoAccess{},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("r", "https://github.com/acme/..")},
			wantStatus: http.StatusBadRequest,
			wantBody:   "repos[0].url: " + repoProblem,
		},
		{
			name:       "a repository name percent-encoded",
			access:     &scriptedRepoAccess{},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("r", "https://github.com/acme/%77idgets")},
			wantStatus: http.StatusBadRequest,
			wantBody:   "repos[0].url: the repository path must hold no percent-encoded byte",
		},
		{
			name:       "an owner percent-encoded",
			access:     &scriptedRepoAccess{},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("r", "https://github.com/%61cme/widgets")},
			wantStatus: http.StatusBadRequest,
			wantBody:   "repos[0].url: the repository path must hold no percent-encoded byte",
		},
		{
			name:       "\"..\" percent-encoded",
			access:     &scriptedRepoAccess{},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("r", "https://github.com/acme/%2e%2e")},
			wantStatus: http.StatusBadRequest,
			wantBody:   "repos[0].url: " + repoProblem,
		},
		{
			name:       "a name GitHub could not hold, after a readable repository: refused before any question",
			access:     &scriptedRepoAccess{answers: map[string]ports.RepoPermissions{"acme/widgets": readable}},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("widgets", "https://github.com/acme/widgets"), repoElem("r", "https://github.com/acme/wid+gets")},
			wantStatus: http.StatusBadRequest,
			wantBody:   "repos[1].url: " + repoProblem,
		},
		{
			name:       "a name GitHub could not hold, after an untrusted URL: still refused",
			access:     &scriptedRepoAccess{},
			repos:      []restdtos.CreateSessionRequestReposElem{repoElem("other", "https://gitlab.example/acme/other"), repoElem("r", "https://github.com/acme/wid+gets")},
			wantStatus: http.StatusBadRequest,
			wantBody:   "repos[1].url: " + repoProblem,
		},
		{
			name:      "a name on another host is the entitlement gate's, not this check's",
			access:    &scriptedRepoAccess{},
			repos:     []restdtos.CreateSessionRequestReposElem{repoElem("r", "https://gitlab.example/acme/wid+gets")},
			wantAsked: nil,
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
			if tc.access != nil && tc.access.tokenReads != tc.wantReads {
				t.Fatalf("read the caller's token %d times, want %d", tc.access.tokenReads, tc.wantReads)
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
