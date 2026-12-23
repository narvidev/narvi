package linear

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/platform/metrictest"
)

// TestWebhookHandler_RejectionsAreCounted: a delivery refused before it is
// handled moves webhook_rejected_total once under linear and its reason.
func TestWebhookHandler_RejectionsAreCounted(t *testing.T) {
	const secret = "the-webhook-secret"
	h := NewWebhookHandler(Deps{WebhookSecret: []byte(secret), Timeouts: platform.DefaultTimeouts()})
	fresh := fmt.Sprintf(`{"webhookTimestamp":%d}`, time.Now().UnixMilli())
	stale := fmt.Sprintf(`{"webhookTimestamp":%d}`, time.Now().Add(-time.Hour).UnixMilli())
	for _, tc := range []struct {
		name, body, secret string
		wantStatus         int
		wantReason         string
	}{
		{"a forged signature", fresh, "another-secret", http.StatusUnauthorized, "signature"},
		{"a body that does not decode", `not json`, secret, http.StatusBadRequest, "malformed"},
		{"a replay", stale, secret, http.StatusUnauthorized, "timestamp"},
		{"no delivery id", fresh, secret, http.StatusBadRequest, "malformed"},
		{"a body over the limit", strings.Repeat("x", maxRequestBodyBytes+1), secret, http.StatusRequestEntityTooLarge, "too_large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/webhooks/linear", strings.NewReader(tc.body))
			r.Header.Set("Linear-Signature", linearSign([]byte(tc.secret), []byte(tc.body)))
			rec := httptest.NewRecorder()
			metrictest.Moved(t, "webhook_rejected_total", metrictest.Attrs{"provider": "linear", "reason": tc.wantReason}, func() { h(rec, r) })
			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
		})
	}
}
