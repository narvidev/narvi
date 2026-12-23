// This file (modelrelay.go) is the model relay's way in over HTTP (technical
// plan §45.5):
//
//	POST /model-relay/anthropic/v1/messages
//	GET  /model-relay/usage
//
// Mounted outside /api: the caller is the host of a review engine, a sandbox
// or a CI run, and authenticates with one of its attempt's relay tokens
// (Authorization: Bearer), never a session, a person or a provider key. The
// first route speaks Anthropic's Messages API, so the engine's own client
// calls it as it would the provider; internal/app/modelrelay holds the
// request to its rules and makes the call. This file only moves bytes, and
// bounds how long each may take: the server sets no deadline of its own.

package httpapi

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/app/modelrelay"
	domainmodelrelay "github.com/narvidev/narvi/internal/domain/modelrelay"
	"github.com/narvidev/narvi/internal/platform"
)

// ModelRelayMessages relays one Messages call to Anthropic.
func ModelRelayMessages(relay *modelrelay.Relay, timeouts platform.Timeouts) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		// The body has this long to come, whether the call is relayed or
		// refused before it is read: the server reads what is left of a body
		// before it sends an answer, and would wait for it without end.
		if err := rc.SetReadDeadline(time.Now().Add(timeouts.ModelRelayBodyTimeout)); err != nil {
			platform.Logger(r.Context()).Error("httpapi: model relay: refusing: the request's read cannot be bounded", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		relay.Do(r.Context(), modelrelay.Incoming{
			Token:    relayToken(r),
			Length:   r.ContentLength,
			Features: r.Header.Values("Anthropic-Beta"),
			Body:     func() ([]byte, error) { return readRelayBody(w, r, rc) },
		}, &relayHost{w: w, rc: rc, writeTimeout: timeouts.ModelRelayWriteTimeout})
	}
}

// relayToken is the request's bearer token, "" for none. The key the
// engine's client sends beside it (X-Api-Key) is a placeholder, never read.
func relayToken(r *http.Request) string {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "bearer") {
		return ""
	}
	return token
}

// readRelayBody reads r's body whole, within the relay's bound, and then
// lifts the deadline it had to come in: the server learns that the host has
// left by reading its connection, so a deadline left in place would end the
// call as if it had.
func readRelayBody(w http.ResponseWriter, r *http.Request, rc *http.ResponseController) ([]byte, error) {
	var body bytes.Buffer
	if r.ContentLength > 0 && r.ContentLength <= modelrelay.MaxBodyBytes {
		body.Grow(int(r.ContentLength) + bytes.MinRead) // read in place, never grown by copies
	}
	_, err := body.ReadFrom(platform.MaxBytesReader(w, r.Body, modelrelay.MaxBodyBytes))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return nil, modelrelay.ErrBodyTooLarge
	case errors.Is(err, os.ErrDeadlineExceeded):
		return nil, modelrelay.ErrBodySlow
	case err != nil:
		return nil, err
	}
	return body.Bytes(), rc.SetReadDeadline(time.Time{})
}

// relayHost is modelrelay.Host over a response.
type relayHost struct {
	w            http.ResponseWriter
	rc           *http.ResponseController
	writeTimeout time.Duration
}

func (h *relayHost) Answer(a modelrelay.Answer) {
	_ = h.rc.SetWriteDeadline(time.Now().Add(h.writeTimeout))
	header := h.w.Header()
	header.Set("Content-Type", "application/json")
	if a.RetryAfter != "" {
		header.Set("Retry-After", a.RetryAfter)
	}
	if a.ShouldRetry != "" {
		header.Set("X-Should-Retry", a.ShouldRetry)
	}
	h.w.WriteHeader(a.Status)
	_, _ = h.w.Write(a.Body)
}

func (h *relayHost) Stream() error {
	header := h.w.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	// Asks a proxy in front not to gather the events before it passes them.
	header.Set("X-Accel-Buffering", "no")
	h.w.WriteHeader(http.StatusOK)
	return h.Write(nil)
}

func (h *relayHost) Write(events []byte) error {
	if err := h.rc.SetWriteDeadline(time.Now().Add(h.writeTimeout)); err != nil {
		return err
	}
	if _, err := h.w.Write(events); err != nil {
		return err
	}
	return h.rc.Flush()
}

// ModelRelayUsage answers what the presented token's attempt has spent.
func ModelRelayUsage(ledger *modelrelay.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		usage, err := ledger.Usage(r.Context(), relayToken(r))
		var denied *modelrelay.Denial
		switch {
		case errors.As(err, &denied):
			writeError(w, http.StatusUnauthorized, "the token is refused")
			return
		case err != nil:
			platform.Logger(r.Context()).Error("httpapi: model relay: read the usage failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		out := restdtos.ModelRelayUsage{
			CeilingUsd: relayUSD(usage.Ceiling), ChargedUsd: relayUSD(usage.Charged), Calls: make([]restdtos.ModelRelayCall, 0, len(usage.Calls)),
		}
		if usage.Refusal != "" {
			refusal := string(usage.Refusal)
			out.Refusal = &refusal
		}
		for _, c := range usage.Calls {
			out.Calls = append(out.Calls, restdtos.ModelRelayCall{
				Id: c.ID.String(), Pass: string(c.Pass), Current: c.Current, Model: c.Model, AnsweredModel: c.AnsweredModel,
				State: string(c.State), CostUsd: relayUSD(c.Charged),
				InputTokens: relayCount(c.Input), CacheReadTokens: relayCount(c.CacheRead), CacheWriteTokens: relayCount(c.CacheWrite), OutputTokens: relayCount(c.Output),
				StartedAt: c.Started, EndedAt: c.Ended,
			})
		}
		writeJSON(w, http.StatusOK, out)
	}
}

func relayUSD(m domainmodelrelay.MicroUSD) float64 { return float64(m) / 1e6 }

func relayCount(n *int64) *int {
	if n == nil {
		return nil
	}
	v := int(*n)
	return &v
}
