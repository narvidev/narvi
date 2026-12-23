package slack

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/platform/metrictest"
)

// TestRejectionsAreCounted: a delivery refused before it is handled, on
// either Slack route, moves webhook_rejected_total once under slack and its
// reason; one that is accepted moves nothing.
func TestRejectionsAreCounted(t *testing.T) {
	const secret = "the-signing-secret"
	const window = 5 * time.Minute
	events := NewHandler(Deps{SigningSecret: secret, TimestampWindow: window})
	interactive := NewInteractivityHandler(InteractiveDeps{SigningSecret: secret, Timeouts: platform.Timeouts{WebhookTimestampFreshnessWindow: window}})
	now, old := time.Now().Unix(), time.Now().Add(-time.Hour).Unix()
	without := func(r *http.Request, header string) *http.Request { r.Header.Del(header); return r }
	with := func(r *http.Request, header, value string) *http.Request { r.Header.Set(header, value); return r }

	for _, tc := range []struct {
		name       string
		h          http.HandlerFunc
		r          *http.Request
		wantStatus int
		wantReason string
	}{
		{"events: a forged signature", events, newSignedRequest(t, "another-secret", now, `{}`), http.StatusUnauthorized, "signature"},
		{"events: no signature", events, without(newSignedRequest(t, secret, now, `{}`), "X-Slack-Signature"), http.StatusUnauthorized, "signature"},
		{"events: a timestamp that is no number", events, with(newSignedRequest(t, secret, now, `{}`), "X-Slack-Request-Timestamp", "soon"), http.StatusUnauthorized, "signature"},
		{"events: a replay", events, newSignedRequest(t, secret, old, `{}`), http.StatusUnauthorized, "timestamp"},
		{"events: a body that does not decode", events, newSignedRequest(t, secret, now, `not json`), http.StatusBadRequest, "malformed"},
		{"events: no event id", events, newSignedRequest(t, secret, now, `{"type":"event_callback"}`), http.StatusBadRequest, "malformed"},
		{"events: a body over the limit", events, newSignedRequest(t, secret, now, strings.Repeat("x", maxRequestBodyBytes+1)), http.StatusRequestEntityTooLarge, "too_large"},
		{"events: accepted", events, newSignedRequest(t, secret, now, `{"type":"url_verification","challenge":"c"}`), http.StatusOK, ""},
		{"interactive: a forged signature", interactive, newSignedFormRequest(t, "another-secret", now, `{}`), http.StatusUnauthorized, "signature"},
		{"interactive: no payload", interactive, newSignedFormRequest(t, secret, now, ``), http.StatusBadRequest, "malformed"},
		{"interactive: a payload that does not decode", interactive, newSignedFormRequest(t, secret, now, `not json`), http.StatusBadRequest, "malformed"},
		{"interactive: a body that is no form", interactive, newSignedRequest(t, secret, now, `payload=%zz`), http.StatusBadRequest, "malformed"},
		{"interactive: accepted", interactive, newSignedFormRequest(t, secret, now, `{"type":"shortcut"}`), http.StatusOK, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want metrictest.Attrs
			if tc.wantReason != "" {
				want = metrictest.Attrs{"provider": "slack", "reason": tc.wantReason}
			}
			rec := httptest.NewRecorder()
			metrictest.Moved(t, "webhook_rejected_total", want, func() { tc.h(rec, tc.r) })
			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
		})
	}
}
