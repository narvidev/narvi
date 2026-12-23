package auth

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/platform/metrictest"
)

// TestRequireMCPBearer_RefusalsAreCounted: each refusal moves
// mcp_refused_total once under its own reason; a call let through, and one
// whose token could not be looked up, move nothing.
func TestRequireMCPBearer_RefusalsAreCounted(t *testing.T) {
	past := time.Now().Add(-time.Second)
	bearer := "Bearer " + testBearerToken
	for _, tc := range []struct {
		name, credential string
		mutate           func(*postgres.MCPAccessTokenPrincipal)
		lookupErr        error
		wantStatus       int
		wantReason       string
	}{
		{name: "accepted", credential: bearer, wantStatus: http.StatusOK},
		{name: "no credential", wantStatus: http.StatusUnauthorized, wantReason: "no_credential"},
		{name: "another scheme", credential: "Basic dXNlcjpwYXNz", wantStatus: http.StatusUnauthorized, wantReason: "malformed_credential"},
		{name: "an unknown token", credential: "Bearer narvi_mcp_at_unknown", wantStatus: http.StatusUnauthorized, wantReason: "unknown_token"},
		{name: "an expired token", credential: bearer, mutate: func(p *postgres.MCPAccessTokenPrincipal) { p.TokenExpiresAt = past }, wantStatus: http.StatusUnauthorized, wantReason: "token_expired"},
		{name: "an expired grant", credential: bearer, mutate: func(p *postgres.MCPAccessTokenPrincipal) { p.GrantExpiresAt = past }, wantStatus: http.StatusUnauthorized, wantReason: "grant_expired"},
		{name: "a disabled client", credential: bearer, mutate: func(p *postgres.MCPAccessTokenPrincipal) { p.ClientDisabled = true }, wantStatus: http.StatusUnauthorized, wantReason: "client_disabled"},
		{name: "a mechanism switched off", credential: bearer, mutate: func(p *postgres.MCPAccessTokenPrincipal) { p.ClientKind = "dynamic" }, wantStatus: http.StatusUnauthorized, wantReason: "mechanism_off"},
		{name: "a disabled user", credential: bearer, mutate: func(p *postgres.MCPAccessTokenPrincipal) { p.UserDisabled = true }, wantStatus: http.StatusUnauthorized, wantReason: "user_disabled"},
		{name: "a grant for another resource", credential: bearer, mutate: func(p *postgres.MCPAccessTokenPrincipal) { p.GrantResource = "https://other.example/mcp" }, wantStatus: http.StatusUnauthorized, wantReason: "other_resource"},
		{name: "a lookup that failed", credential: bearer, lookupErr: errors.New("the database is away"), wantStatus: http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeTokenStore{rows: map[string]postgres.MCPAccessTokenPrincipal{}, lookupErr: tc.lookupErr}
			p := livePrincipal(t)
			if tc.mutate != nil {
				tc.mutate(&p)
			}
			store.set(testBearerToken, p)
			var got seen
			h := RequireMCPBearer(store, testBearerConfig())(protectedHandler(&got))
			headers := map[string][]string{}
			if tc.credential != "" {
				headers["Authorization"] = []string{tc.credential}
			}
			var want metrictest.Attrs
			if tc.wantReason != "" {
				want = metrictest.Attrs{"reason": tc.wantReason}
			}
			metrictest.Moved(t, "mcp_refused_total", want, func() {
				if rec := doBearer(h, headers, "/mcp"); rec.Code != tc.wantStatus {
					t.Errorf("status = %d, want %d", rec.Code, tc.wantStatus)
				}
			})
		})
	}
}
