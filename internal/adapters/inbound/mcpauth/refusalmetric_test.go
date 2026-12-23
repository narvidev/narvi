package mcpauth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/platform/metrictest"
)

// TestLimitBy_RefusalsAreCounted: a request past its bucket moves
// mcp_refused_total once under rate_limited, one within it nothing.
func TestLimitBy_RefusalsAreCounted(t *testing.T) {
	l, _ := newTestLimiter(time.Minute, 1)
	h := l.LimitBy(ByClientAddress, TokenRateLimited)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	send := func() { h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/oauth/token", nil)) }
	metrictest.Moved(t, "mcp_refused_total", nil, send)
	metrictest.Moved(t, "mcp_refused_total", metrictest.Attrs{"reason": "rate_limited"}, send)
}
