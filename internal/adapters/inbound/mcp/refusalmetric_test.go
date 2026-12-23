package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/platform/metrictest"
)

// TestRequireTrustedOrigin_RefusalsAreCounted: a page of another origin
// moves mcp_refused_total once, by its Origin or by what the browser says
// of it; a request with neither moves nothing.
func TestRequireTrustedOrigin_RefusalsAreCounted(t *testing.T) {
	gate, err := RequireTrustedOrigin(Config{PublicBaseURL: "https://narvi.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	h := gate(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	refused := metrictest.Attrs{"reason": "untrusted_origin"}
	for _, tc := range []struct {
		name, header, value string
		want                metrictest.Attrs
	}{
		{"another origin", "Origin", "https://evil.example.test", refused},
		{"no origin, cross-site", "Sec-Fetch-Site", "cross-site", refused},
		{"this origin", "Origin", "https://narvi.example.test", nil},
		{"no browser", "X-Nothing", "1", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
			r.Header.Set(tc.header, tc.value)
			metrictest.Moved(t, "mcp_refused_total", tc.want, func() { h.ServeHTTP(httptest.NewRecorder(), r) })
		})
	}
}

// brakeStub is a create brake that lets a call through or not.
type brakeStub bool

func (b brakeStub) Allow(string) (bool, time.Duration) { return bool(b), 3 * time.Second }

// TestCreateBrakeRefusal_IsCounted: a session start the brake refuses moves
// mcp_refused_total once under create_brake.
func TestCreateBrakeRefusal_IsCounted(t *testing.T) {
	ctx := platform.WithMCPGrant(context.Background(), platform.MCPGrant{GrantID: "g", ClientID: "c"})
	metrictest.Moved(t, "mcp_refused_total", metrictest.Attrs{"reason": "create_brake"}, func() {
		if refused, err := createBrakeRefusal(ctx, toolSpec{Name: "narvi_create_session"}, brakeStub(false)); refused == nil || err != nil {
			t.Errorf("createBrakeRefusal = %v, %v, want a refusal", refused, err)
		}
	})
	metrictest.Moved(t, "mcp_refused_total", nil, func() {
		if refused, err := createBrakeRefusal(ctx, toolSpec{Name: "narvi_create_session"}, brakeStub(true)); refused != nil || err != nil {
			t.Errorf("createBrakeRefusal = %v, %v, want the call let through", refused, err)
		}
	})
}
