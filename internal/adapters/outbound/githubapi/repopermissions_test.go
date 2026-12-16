package githubapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	"github.com/narvidev/narvi/internal/app/ports"
)

// TestRepoPermissions pins every answer of GET /repos/{owner}/{repo}
// RepoPermissions reads, and that CheckRepoAccess is its Pull: (false,
// err) on every error, a 401 included.
func TestRepoPermissions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		status     int
		headers    map[string]string
		body       string
		want       ports.RepoPermissions
		wantErrIs  error // nil with wantErr false: an answer
		wantErr    bool
		wantAccess bool
	}{
		{name: "200 with push", status: http.StatusOK,
			body: `{"full_name":"acme/widgets","permissions":{"admin":false,"maintain":false,"push":true,"triage":true,"pull":true}}`,
			want: ports.RepoPermissions{Pull: true, Push: true}, wantAccess: true},
		{name: "200 without push", status: http.StatusOK,
			body: `{"full_name":"acme/widgets","permissions":{"admin":false,"maintain":false,"push":false,"triage":false,"pull":true}}`,
			want: ports.RepoPermissions{Pull: true}, wantAccess: true},
		{name: "200 with no permissions object", status: http.StatusOK,
			body: `{"full_name":"acme/widgets"}`,
			want: ports.RepoPermissions{Pull: true}, wantAccess: true},
		{name: "200 with a body that does not decode", status: http.StatusOK,
			body: `not json`,
			want: ports.RepoPermissions{Pull: true}, wantAccess: true},
		{name: "404", status: http.StatusNotFound,
			body: `{"message":"Not Found"}`},
		{name: "410", status: http.StatusGone,
			body: `{"message":"Repository access blocked"}`},
		{name: "451", status: http.StatusUnavailableForLegalReasons,
			body: `{"message":"Repository access blocked"}`},
		{name: "403 that is not a rate limit", status: http.StatusForbidden,
			body: `{"message":"Resource protected by organization SAML enforcement."}`},
		{name: "403 rate limited", status: http.StatusForbidden,
			headers: map[string]string{"X-RateLimit-Remaining": "0"},
			body:    `{"message":"API rate limit exceeded"}`,
			wantErr: true, wantErrIs: ports.ErrRateLimited},
		{name: "403 secondary rate limit", status: http.StatusForbidden,
			headers: map[string]string{"Retry-After": "60"},
			body:    `{"message":"You have exceeded a secondary rate limit."}`,
			wantErr: true, wantErrIs: ports.ErrRateLimited},
		{name: "429", status: http.StatusTooManyRequests,
			headers: map[string]string{"Retry-After": "30"},
			body:    `{"message":"Too many requests"}`,
			wantErr: true, wantErrIs: ports.ErrRateLimited},
		{name: "401", status: http.StatusUnauthorized,
			body:    `{"message":"Bad credentials"}`,
			wantErr: true, wantErrIs: ports.ErrAuthenticationFailed},
		{name: "500", status: http.StatusInternalServerError,
			body:    `{"message":"Server Error"}`,
			wantErr: true, wantErrIs: ports.ErrCodeHostUnavailable},
		{name: "502", status: http.StatusBadGateway,
			body:    ``,
			wantErr: true, wantErrIs: ports.ErrCodeHostUnavailable},
		{name: "414: an answer about the request alone", status: http.StatusRequestURITooLong,
			body:    ``,
			wantErr: true},
		{name: "422: an answer about the request alone", status: http.StatusUnprocessableEntity,
			body:    `{"message":"Validation Failed"}`,
			wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/acme/widgets" || r.Header.Get("Authorization") != "Bearer gho_person" {
					w.WriteHeader(http.StatusTeapot)
					return
				}
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			adapter := githubapi.New(server.Client(), server.URL)
			spec := ports.CheckRepoAccessSpec{Owner: "acme", Repo: "widgets", Token: "gho_person"}

			got, err := adapter.RepoPermissions(context.Background(), spec)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("RepoPermissions = %+v, want an error", got)
				}
				if got != (ports.RepoPermissions{}) {
					t.Fatalf("RepoPermissions = %+v alongside an error, want the zero value", got)
				}
				if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
					t.Fatalf("RepoPermissions error = %v, want one wrapping %v", err, tc.wantErrIs)
				}
				for _, never := range []error{ports.ErrRateLimited, ports.ErrAuthenticationFailed, ports.ErrPermissionDenied, ports.ErrCodeHostUnavailable} {
					if never != tc.wantErrIs && errors.Is(err, never) {
						t.Fatalf("RepoPermissions error = %v also wraps %v", err, never)
					}
				}
			} else {
				if err != nil {
					t.Fatalf("RepoPermissions error = %v, want an answer", err)
				}
				if got != tc.want {
					t.Fatalf("RepoPermissions = %+v, want %+v", got, tc.want)
				}
			}

			access, err := adapter.CheckRepoAccess(context.Background(), spec)
			if (err != nil) != tc.wantErr || access != tc.wantAccess {
				t.Fatalf("CheckRepoAccess = (%v, %v), want (%v, error %v)", access, err, tc.wantAccess, tc.wantErr)
			}
		})
	}
}

// TestRepoPermissions_FollowsARenamedRepositorysRedirect pins what the
// production client does with GitHub's 301 for a renamed repository: it
// follows it on the same host, keeps the person's Authorization header,
// and RepoPermissions answers from the repository GitHub redirected to.
func TestRepoPermissions_FollowsARenamedRepositorysRedirect(t *testing.T) {
	t.Parallel()

	var redirectedAuth string
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/old-name", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/repositories/42")
		w.WriteHeader(http.StatusMovedPermanently)
		_ = json.NewEncoder(w).Encode(map[string]any{"message": "Moved Permanently", "url": "/repositories/42"})
	})
	mux.HandleFunc("/repositories/42", func(w http.ResponseWriter, r *http.Request) {
		redirectedAuth = r.Header.Get("Authorization")
		if redirectedAuth != "Bearer gho_person" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"full_name":"acme/new-name","permissions":{"pull":true,"push":true}}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	// NewGatedClient is the http.Client production builds this adapter
	// with (controlplane/serve.go); a GET passes its gate untouched.
	adapter := githubapi.New(githubapi.NewGatedClient(nil, nil), server.URL)
	got, err := adapter.RepoPermissions(context.Background(), ports.CheckRepoAccessSpec{Owner: "acme", Repo: "old-name", Token: "gho_person"})
	if err != nil {
		t.Fatalf("RepoPermissions error = %v, want the redirected repository's answer", err)
	}
	if got != (ports.RepoPermissions{Pull: true, Push: true}) {
		t.Fatalf("RepoPermissions = %+v, want pull and push from the redirected answer", got)
	}
	if redirectedAuth != "Bearer gho_person" {
		t.Fatalf("redirected request carried Authorization %q, want the person's token", redirectedAuth)
	}
}

// TestRepoPermissions_NoAnswerReadIsTheCodeHostsOwnFailure pins the one
// error RepoPermissions reports without any answer from GitHub: a request
// that never completed (here, a server that is gone) is
// ports.ErrCodeHostUnavailable, and CheckRepoAccess is (false, err).
func TestRepoPermissions_NoAnswerReadIsTheCodeHostsOwnFailure(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := server.URL
	server.Close()
	adapter := githubapi.New(&http.Client{}, url)
	spec := ports.CheckRepoAccessSpec{Owner: "acme", Repo: "widgets", Token: "gho_person"}

	got, err := adapter.RepoPermissions(context.Background(), spec)
	if !errors.Is(err, ports.ErrCodeHostUnavailable) || got != (ports.RepoPermissions{}) {
		t.Fatalf("RepoPermissions = %+v, %v; want the zero value and ErrCodeHostUnavailable", got, err)
	}
	if access, err := adapter.CheckRepoAccess(context.Background(), spec); access || err == nil {
		t.Fatalf("CheckRepoAccess = (%v, %v), want (false, an error)", access, err)
	}
}
