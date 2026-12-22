package github

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/platform/metrictest"
)

// TestHandler_RejectionsAreCounted: a delivery refused before it is
// handled, one with a forged signature among them, moves
// webhook_rejected_total once under github and its reason.
func TestHandler_RejectionsAreCounted(t *testing.T) {
	const secret = "the-webhook-secret"
	const body = `{"action":"created"}`
	h := newTestHandler(secret, "narvi-bot")
	for _, tc := range []struct {
		name, body, signature, delivery string
		wantStatus                      int
		wantReason                      string
	}{
		{"a forged signature", body, "sha256=" + githubSign([]byte("another-secret"), []byte(body)), "d-1", http.StatusUnauthorized, "signature"},
		{"no signature", body, "", "d-1", http.StatusUnauthorized, "signature"},
		{"no delivery id", body, "sha256=" + githubSign([]byte(secret), []byte(body)), "", http.StatusBadRequest, "malformed"},
		{"a body over the limit", strings.Repeat("x", maxWebhookBodyBytes+1), "", "d-1", http.StatusRequestEntityTooLarge, "too_large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(tc.body))
			r.Header.Set("X-Hub-Signature-256", tc.signature)
			r.Header.Set("X-GitHub-Delivery", tc.delivery)
			rec := httptest.NewRecorder()
			metrictest.Moved(t, "webhook_rejected_total", metrictest.Attrs{"provider": "github", "reason": tc.wantReason}, func() { h(rec, r) })
			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
		})
	}
}
