//go:build integration

package modelrelay_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/app/modelrelay"
	"github.com/narvidev/narvi/internal/app/ports"
	domain "github.com/narvidev/narvi/internal/domain/modelrelay"
	"github.com/narvidev/narvi/internal/domain/reviewengine"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/platform/metrictest"
)

// The relay's counters: every call by its outcome, every refusal by its
// reason.
const (
	callsTotal   = "model_relay_calls_total"
	refusedTotal = "model_relay_refused_total"
)

func outcome(o string) metrictest.Attrs { return metrictest.Attrs{"model": sonnet, "outcome": o} }

// reason is nil, for a counter that must not move, when why is "".
func reason(why string) metrictest.Attrs {
	if why == "" {
		return nil
	}
	return metrictest.Attrs{"reason": why}
}

const (
	providerKey = "sk-ant-the-deployments-own-key"
	request     = `{"model":"claude-sonnet-5","messages":[{"role":"user","content":"Review this."}],"max_tokens":128000,"stream":true}`

	start = "event: message_start\ndata: " + `{"type":"message_start","message":{"model":"claude-sonnet-5","usage":{"input_tokens":1000,"output_tokens":1,"inference_geo":"global"}}}` + "\n\n"
	text  = "event: content_block_delta\ndata: " + `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Fine."}}` + "\n\n"
	delta = "event: message_delta\ndata: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":100}}` + "\n\n"
	stop  = "event: message_stop\ndata: " + `{"type":"message_stop"}` + "\n\n"

	// answerCost is that answer's: 1,000 tokens in at 2 USD a million, 100
	// out at 10.
	answerCost = domain.MicroUSD(3_000)
)

// provider is a fake one: send answers each call.
type provider struct {
	send  func(ctx context.Context, r ports.ModelRequest) (ports.ModelResponse, error)
	mu    sync.Mutex
	calls []ports.ModelRequest
}

func (p *provider) Send(ctx context.Context, r ports.ModelRequest) (ports.ModelResponse, error) {
	p.mu.Lock()
	p.calls = append(p.calls, r)
	p.mu.Unlock()
	return p.send(ctx, r)
}

// answers is a provider that answers status with body.
func answers(status int, body string, edit func(*ports.ModelResponse)) *provider {
	return &provider{send: func(context.Context, ports.ModelRequest) (ports.ModelResponse, error) {
		resp := ports.ModelResponse{Status: status, Stream: status == http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
		if edit != nil {
			edit(&resp)
		}
		return resp, nil
	}}
}

// streams is a provider whose answer write feeds; it stays open until write
// returns, or the call is cancelled.
func streams(write func(ctx context.Context, w io.Writer)) *provider {
	return &provider{send: func(ctx context.Context, _ ports.ModelRequest) (ports.ModelResponse, error) {
		r, w := io.Pipe()
		context.AfterFunc(ctx, func() { _ = w.CloseWithError(ctx.Err()) })
		go func() {
			write(ctx, w)
			_ = w.Close()
		}()
		return ports.ModelResponse{Status: http.StatusOK, Stream: true, Body: r}, nil
	}}
}

// host records what it is given.
type host struct {
	mu       sync.Mutex
	answer   *modelrelay.Answer
	streamed bool
	got      strings.Builder
	// onWrite, when set, sees each write before it is recorded, and can fail
	// it.
	onWrite func(events string) error
}

func (h *host) Answer(a modelrelay.Answer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.answer = &a
}

func (h *host) Stream() error {
	h.streamed = true
	return nil
}

func (h *host) Write(events []byte) error {
	if h.onWrite != nil {
		if err := h.onWrite(string(events)); err != nil {
			return err
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.got.Write(events)
	return nil
}

func (h *host) events() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.got.String()
}

// began waits until the host was given an event.
func (h *host) began() {
	for h.events() == "" {
		time.Sleep(time.Millisecond)
	}
}

type credentials []sqlcgen.ProviderCredential

func (c credentials) ListForResolution(context.Context, []string, *string, *string) ([]sqlcgen.ProviderCredential, error) {
	return c, nil
}

var encryptionKey = []byte(strings.Repeat("k", 32))

func credential(t *testing.T, scope sqlcgen.ProviderCredentialScope, kind sqlcgen.ProviderCredentialKind, value string) sqlcgen.ProviderCredential {
	t.Helper()
	sealed, err := platform.EncryptToken(encryptionKey, []byte(value))
	if err != nil {
		t.Fatal(err)
	}
	return sqlcgen.ProviderCredential{Scope: scope, Provider: sqlcgen.ProviderCredentialProviderAnthropic, Kind: kind, ValueEncrypted: sealed}
}

// relayRig is a relay over the rig's ledger.
type relayRig struct {
	*rig
	*modelrelay.Relay
	provider *provider
	token    string
}

func newRelayRig(t *testing.T, ceiling domain.MicroUSD, p *provider, edit func(*platform.Timeouts, *modelrelay.Keys)) *relayRig {
	t.Helper()
	r := &relayRig{rig: newRig(t), provider: p}
	timeouts := platform.DefaultTimeouts()
	keys := modelrelay.Keys{
		Sessions: narvipg.NewSessionStore(pool), PRSessions: narvipg.NewGitHubPRSessionStore(pool), EncryptionKey: encryptionKey,
		Credentials: credentials{credential(t, sqlcgen.ProviderCredentialScopeGlobal, sqlcgen.ProviderCredentialKindApiKey, providerKey)},
	}
	if edit != nil {
		edit(&timeouts, &keys)
	}
	r.Relay = modelrelay.NewRelay(r.Service, keys, modelcatalog.NewResolver("", 1), narvipg.NewAddedModelStore(pool), p, timeouts)
	r.token = r.issue(ceiling)[reviewengine.PassPrimary]
	return r
}

func incoming(token string) modelrelay.Incoming {
	return modelrelay.Incoming{Token: token, Length: int64(len(request)), Body: func() ([]byte, error) { return []byte(request), nil }}
}

// reservation is what the ledger holds back for request.
func reservation(t *testing.T) domain.MicroUSD {
	t.Helper()
	m, err := modelcatalog.NewResolver("", 1).RelayModel(context.Background(), nil, sonnet)
	if err != nil {
		t.Fatal(err)
	}
	a, err := domain.AdmitAnthropic([]byte(request), nil, []domain.Model{m})
	if err != nil {
		t.Fatal(err)
	}
	return a.Reservation
}

// callStates are the states of the attempt's calls, oldest first.
func (r *relayRig) callStates() []string {
	r.t.Helper()
	rows, err := pool.Query(context.Background(), `
		SELECT c.state FROM model_relay_calls c JOIN model_relay_scopes s ON s.id = c.scope_id WHERE s.turn_id = $1 ORDER BY c.started_at`, r.turn)
	if err != nil {
		r.t.Fatalf("read the calls: %v", err)
	}
	defer rows.Close()
	var states []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			r.t.Errorf("scan a call: %v", err)
		}
		states = append(states, s)
	}
	return states
}

func errorOf(t *testing.T, body []byte) (kind, message string) {
	t.Helper()
	var b struct {
		Type  string
		Error struct{ Type, Message string }
	}
	if err := json.Unmarshal(body, &b); err != nil || b.Type != "error" {
		t.Fatalf("%s is no error of the provider's protocol (%v)", body, err)
	}
	return b.Error.Type, b.Error.Message
}

// TestDo_AWholeCall: the provider gets the request as admitted, under the
// deployment's key; the host gets every event as the provider wrote it, and
// the last one only once the call is in the ledger at its cost.
func TestDo_AWholeCall(t *testing.T) {
	r := newRelayRig(t, 1e7, answers(http.StatusOK, start+text+delta+stop, nil), nil)
	h := &host{}
	h.onWrite = func(events string) error {
		rec := r.read()
		if strings.Contains(events, "message_stop") {
			if rec.Charged != answerCost || rec.Ledger.Calls[reviewengine.PassPrimary] != 1 {
				t.Errorf("at the last event the ledger reads %+v, want the call answered at %d", rec, answerCost)
			}
		} else if rec.Charged != reservation(t) {
			t.Errorf("during the call %d is charged, want its reservation, %d", rec.Charged, reservation(t))
		}
		return nil
	}
	in := incoming(r.token)
	in.Features = []string{"interleaved-thinking-2025-05-14"}
	metrictest.Moved(t, callsTotal, outcome("answered"), func() { r.Do(context.Background(), in, h) })

	if h.answer != nil || !h.streamed || h.events() != start+text+delta+stop {
		t.Errorf("the host got %+v and %q, want the provider's events", h.answer, h.events())
	}
	if len(r.provider.calls) != 1 {
		t.Fatalf("%d calls, want 1", len(r.provider.calls))
	}
	sent := r.provider.calls[0]
	if want := strings.Replace(request, "128000", "64000", 1); sent.Key != providerKey || string(sent.Body) != want || !slices.Equal(sent.Features, in.Features) {
		t.Errorf("sent %+v, want the admitted body under the deployment's key", sent)
	}
	r.wantCharged(answerCost)
}

// TestDo_NotSent is every call refused before the provider is asked: nothing
// is charged, and the host is told why in the provider's shape, and whether
// trying again can help.
func TestDo_NotSent(t *testing.T) {
	noKey := func(rows credentials) func(*platform.Timeouts, *modelrelay.Keys) {
		return func(_ *platform.Timeouts, k *modelrelay.Keys) { k.Credentials = rows }
	}
	body := func(b string, err error) func(*modelrelay.Incoming) {
		return func(in *modelrelay.Incoming) {
			in.Length, in.Body = -1, func() ([]byte, error) { return []byte(b), err }
		}
	}
	for _, tc := range []struct {
		name    string
		ceiling domain.MicroUSD
		edit    func(*platform.Timeouts, *modelrelay.Keys)
		in      func(*modelrelay.Incoming)
		status  int
		kind    string
		says    string
		retry   string
		reason  string
	}{
		{name: "an unknown token", reason: "token_unknown", in: func(in *modelrelay.Incoming) { in.Token = "x" }, status: 401, kind: "authentication_error", says: "the token is refused", retry: "false"},
		{name: "a body announced too long", in: func(in *modelrelay.Incoming) { in.Length = modelrelay.MaxBodyBytes + 1 }, status: 413, kind: "request_too_large", says: "too large", retry: "false"},
		{name: "a body too long", in: body("", modelrelay.ErrBodyTooLarge), status: 413, kind: "request_too_large", says: "too large", retry: "false"},
		{name: "a body too slow", in: body("", modelrelay.ErrBodySlow), status: 408, kind: "timeout_error", says: "in time", retry: "true"},
		{name: "a body cut short", in: body(request[:20], modelrelay.ErrBodyBroken), status: 400, kind: "invalid_request_error", says: "did not come whole", retry: "false"},
		{name: "a field the relay does not know", reason: "unknown_field", in: body(strings.Replace(request, `"stream"`, `"container":"SECRET","stream"`, 1), nil), status: 400, kind: "invalid_request_error", says: "unknown_field: container", retry: "false"},
		{name: "another model", reason: "model_not_allowed", in: body(strings.Replace(request, "sonnet-5", "opus-5", 1), nil), status: 400, kind: "invalid_request_error", says: "model_not_allowed: model", retry: "false"},
		{name: "no key", edit: noKey(nil), status: 403, kind: "permission_error", says: "no API key", retry: "false"},
		{name: "past the ceiling", reason: "ceiling", ceiling: 10_000, status: 402, kind: "billing_error", says: "out of budget: this review is charged $0.00 of its $0.01, and this call could cost $0.71", retry: "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.ceiling == 0 {
				tc.ceiling = 1e7
			}
			r := newRelayRig(t, tc.ceiling, answers(http.StatusOK, start+delta+stop, nil), tc.edit)
			in, h := incoming(r.token), &host{}
			if tc.in != nil {
				tc.in(&in)
			}
			metrictest.Moved(t, callsTotal, nil, func() {
				metrictest.Moved(t, refusedTotal, reason(tc.reason), func() { r.Do(context.Background(), in, h) })
			})
			if h.answer == nil || h.streamed {
				t.Fatalf("the host got no answer, or a stream: %q", h.events())
			}
			kind, message := errorOf(t, h.answer.Body)
			if h.answer.Status != tc.status || kind != tc.kind || !strings.Contains(message, tc.says) || h.answer.ShouldRetry != tc.retry {
				t.Errorf("answered %d %s %q, retry %q; want %d %s saying %q, retry %q", h.answer.Status, kind, message, h.answer.ShouldRetry, tc.status, tc.kind, tc.says, tc.retry)
			}
			if strings.Contains(message, "SECRET") {
				t.Errorf("%q repeats the request", message)
			}
			if len(r.provider.calls) != 0 || r.callStates() != nil {
				t.Errorf("%d calls sent, %v recorded; want none", len(r.provider.calls), r.callStates())
			}
			r.wantCharged(0)
		})
	}
}

// TestDo_ProviderErrors: what the provider answers in place of a stream, what
// it costs and what the host is told: never the deployment's account or key,
// and never a server error of this control plane's own.
func TestDo_ProviderErrors(t *testing.T) {
	failure := func(kind, message string) string {
		return `{"type":"error","error":{"type":"` + kind + `","message":"` + message + `"}}`
	}
	full := reservation(t)
	logs := captureLogs(t)
	for _, tc := range []struct {
		name     string
		provider *provider
		charged  domain.MicroUSD
		status   int
		kind     string
		says     string
		retry    [2]string
	}{
		{"never reached", &provider{send: func(context.Context, ports.ModelRequest) (ports.ModelResponse, error) {
			return ports.ModelResponse{}, errors.Join(ports.ErrModelNotSent, errors.New("no such host"))
		}}, 0, 503, "api_error", "could not be reached", [2]string{"true"}},
		{"lost on the way", &provider{send: func(context.Context, ports.ModelRequest) (ports.ModelResponse, error) {
			return ports.ModelResponse{}, errors.New("connection reset")
		}}, full, 503, "api_error", "could not be reached", [2]string{"true"}},
		{"a request too long, which pi acts on", answers(400, failure("invalid_request_error", "prompt is too long: SECRET tokens"), nil), 0, 400, "invalid_request_error", "refused the request: prompt is too long", [2]string{"false"}},
		{"a request it refuses, for anything else", answers(400, failure("invalid_request_error", "SECRET toolu_timeout"), nil), 0, 400, "invalid_request_error", "refused the request", [2]string{"false"}},
		{"a body too long for it", answers(413, failure("request_too_large", "SECRET"), nil), 0, 413, "request_too_large", "refused the request", [2]string{"false"}},
		{"a refusal in no known shape", answers(400, "SECRET", nil), 0, 400, "invalid_request_error", "refused the request", [2]string{"false"}},
		{"a key it refuses, and quotes", answers(401, failure("authentication_error", "invalid x-api-key "+providerKey), nil), 0, 403, "permission_error", "refused the deployment's API key", [2]string{"false"}},
		{"a key with no right", answers(403, failure("permission_error", "SECRET"), nil), 0, 403, "permission_error", "refused the deployment's API key", [2]string{"false"}},
		{"an account with no credit", answers(402, failure("billing_error", "SECRET"), nil), 0, 402, "billing_error", "account", [2]string{"false"}},
		{"a model it does not know", answers(404, failure("not_found_error", "SECRET"), nil), 0, 404, "not_found_error", "model", [2]string{"false"}},
		{"its rate limit", answers(429, failure("rate_limit_error", "SECRET"), func(r *ports.ModelResponse) { r.RetryAfter, r.ShouldRetry = "7", "true" }), 0, 429, "rate_limit_error", "limits", [2]string{"true", "7"}},
		{"an overload", answers(529, failure("overloaded_error", "SECRET"), nil), 0, 503, "overloaded_error", "the provider failed", [2]string{}},
		{"an overload told by something else", answers(529, "<html>SECRET", nil), full, 503, "api_error", "the provider failed", [2]string{}},
		{"a time-out on its side", answers(504, failure("timeout_error", "SECRET"), nil), full, 503, "timeout_error", "the provider failed", [2]string{}},
		{"a redirect", answers(302, "SECRET", nil), full, 400, "invalid_request_error", "status 302", [2]string{"false"}},
		{"a 200 that is no stream", answers(200, "SECRET", func(r *ports.ModelResponse) { r.Stream = false }), full, 503, "api_error", "the provider failed", [2]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRelayRig(t, 1e7, tc.provider, nil)
			h, ended := &host{}, "reserved"
			if tc.charged == 0 {
				ended = "unbilled"
			}
			metrictest.Moved(t, callsTotal, outcome(ended), func() { r.Do(context.Background(), incoming(r.token), h) })
			if h.answer == nil || h.streamed {
				t.Fatalf("the host got no answer, or a stream: %q", h.events())
			}
			kind, message := errorOf(t, h.answer.Body)
			if h.answer.Status != tc.status || kind != tc.kind || !strings.Contains(message, tc.says) || [2]string{h.answer.ShouldRetry, h.answer.RetryAfter} != tc.retry {
				t.Errorf("answered %+v, %s %q; want %d %s saying %q, retry %q", *h.answer, kind, message, tc.status, tc.kind, tc.says, tc.retry)
			}
			if strings.Contains(message, "SECRET") || strings.Contains(message, providerKey) {
				t.Errorf("%q passes on what the provider said of the account", message)
			}
			if got := r.callStates(); !slices.Equal(got, []string{"failed"}) {
				t.Errorf("the calls are %v, want one failed", got)
			}
			r.wantCharged(tc.charged)
			if said := logs.take(); said == "" || strings.Contains(said, "SECRET") || strings.Contains(said, providerKey) || strings.Contains(said, r.token) {
				t.Errorf("the log says %q, want the call's end with nothing the provider said", said)
			}
		})
	}
}

// logCapture is what the process logs.
type logCapture struct {
	mu sync.Mutex
	b  strings.Builder
}

func (c *logCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.b.Write(p)
}

func (c *logCapture) take() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer c.b.Reset()
	return c.b.String()
}

func captureLogs(t *testing.T) *logCapture {
	t.Helper()
	c, before := &logCapture{}, slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(c, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(before) })
	return c
}

// TestDo_Cuts ends a stream before its message is finished, in each way it
// can: the host gets the whole events before the cut, then an error in place
// of the end, unless it is the one that left; the reservation is charged,
// once; and the provider's answer is cancelled.
func TestDo_Cuts(t *testing.T) {
	short := func(edit func(*platform.Timeouts)) func(*platform.Timeouts, *modelrelay.Keys) {
		return func(to *platform.Timeouts, _ *modelrelay.Keys) { edit(to) }
	}
	hold := func(events string) func(context.Context, io.Writer) {
		return func(ctx context.Context, w io.Writer) {
			_, _ = io.WriteString(w, events)
			<-ctx.Done()
		}
	}
	const failed = `event: error
data: {"type":"error","error":{"type":"api_error","message":"model relay: the answer was cut short"}}

`
	for _, tc := range []struct {
		name  string
		write func(context.Context, io.Writer)
		edit  func(*platform.Timeouts, *modelrelay.Keys)
		// during runs beside the call, given what ends the host's request.
		during func(r *relayRig, h *host, leave func())
		want   string
	}{
		{name: "the provider stops after a delta", write: func(_ context.Context, w io.Writer) { _, _ = io.WriteString(w, start+text+delta) }, want: start + text + delta + failed},
		{name: "the provider stops within an event", write: func(_ context.Context, w io.Writer) { _, _ = io.WriteString(w, start+text[:20]) }, want: start + failed},
		{name: "the provider's answer is out of order", write: hold(text + stop), want: text + failed},
		{name: "the provider goes silent", write: hold(start), edit: short(func(to *platform.Timeouts) { to.ModelRelayIdleTimeout = 50 * time.Millisecond }), want: start + failed},
		{name: "the call lasts too long", write: hold(start), edit: short(func(to *platform.Timeouts) { to.ModelRelayCallTimeout = 200 * time.Millisecond }), want: start + failed},
		{name: "the process shuts down", write: hold(start), edit: short(func(to *platform.Timeouts) { to.ModelRelayDrainGrace = 50 * time.Millisecond }),
			during: func(r *relayRig, h *host, _ func()) { h.began(); r.Drain() }, want: start + failed},
		{name: "the host leaves", write: hold(start), during: func(_ *relayRig, h *host, leave func()) {
			h.began()
			leave()
		}, want: start},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cancelled atomic.Bool
			p := streams(func(ctx context.Context, w io.Writer) {
				context.AfterFunc(ctx, func() { cancelled.Store(true) })
				tc.write(ctx, w)
			})
			r := newRelayRig(t, 1e7, p, tc.edit)
			ctx, leave := context.WithCancel(context.Background())
			defer leave()
			h := &host{}
			var beside errgroup.Group
			if tc.during != nil {
				beside.Go(func() error {
					tc.during(r, h, leave)
					return nil
				})
			}
			metrictest.Moved(t, callsTotal, outcome("reserved"), func() { r.Do(ctx, incoming(r.token), h) })
			_ = beside.Wait()
			if h.answer != nil || h.events() != tc.want {
				t.Errorf("the host got %+v and\n%q, want\n%q", h.answer, h.events(), tc.want)
			}
			if !cancelled.Load() {
				t.Error("the provider's answer was not cancelled")
			}
			if got := r.callStates(); !slices.Equal(got, []string{"failed"}) {
				t.Errorf("the calls are %v, want one failed", got)
			}
			r.wantCharged(reservation(t))
		})
	}
}

// TestDo_NoCallOnceDraining: a call that comes once this process shuts down
// is sent back before anything is reserved for it.
func TestDo_NoCallOnceDraining(t *testing.T) {
	r := newRelayRig(t, 1e7, answers(http.StatusOK, start+delta+stop, nil), func(to *platform.Timeouts, _ *modelrelay.Keys) {
		to.ModelRelayDrainGrace = 300 * time.Millisecond
	})
	var draining errgroup.Group
	draining.Go(func() error {
		r.Drain()
		return nil
	})
	time.Sleep(100 * time.Millisecond)
	for _, when := range []string{"while the last calls finish", "once they were ended"} {
		h := &host{}
		metrictest.Moved(t, refusedTotal, reason("shutting_down"), func() { r.Do(context.Background(), incoming(r.token), h) })
		if h.answer == nil || h.answer.Status != http.StatusServiceUnavailable || h.answer.ShouldRetry != "true" {
			t.Errorf("%s: answered %+v, want to be told to come back", when, h.answer)
		}
		_ = draining.Wait()
	}
	if len(r.provider.calls) != 0 || r.callStates() != nil {
		t.Errorf("%d calls sent, %v recorded; want none", len(r.provider.calls), r.callStates())
	}
}

// TestDo_TheHostLeavesDuringTheReservation: the reservation goes to its end
// without the host, so the ledger never holds a call no one knows to end. The
// call is not sent, and costs nothing.
func TestDo_TheHostLeavesDuringTheReservation(t *testing.T) {
	r := newRelayRig(t, 1e7, &provider{send: func(ctx context.Context, _ ports.ModelRequest) (ports.ModelResponse, error) {
		if ctx.Err() == nil {
			t.Error("the call is made for a host that left")
		}
		return ports.ModelResponse{}, ports.ErrModelNotSent
	}}, nil)
	ctx, leave := context.WithCancel(context.Background())
	h := &host{}
	var call errgroup.Group
	r.holdAttempt(1, "", func() {
		call.Go(func() error {
			r.Do(ctx, incoming(r.token), h)
			return nil
		})
	}, leave)
	_ = call.Wait()
	if got := r.callStates(); !slices.Equal(got, []string{"failed"}) {
		t.Errorf("the calls are %v, want the reserved one ended", got)
	}
	if h.answer != nil || h.streamed {
		t.Errorf("a host that left got %+v", h.answer)
	}
	r.wantCharged(0)
}

// TestDo_WhatRunningCallsHold: a call the ceiling has room for once another
// ends is told to come back, not that the budget is gone.
func TestDo_WhatRunningCallsHold(t *testing.T) {
	r := newRelayRig(t, 1e6, answers(http.StatusOK, start+delta+stop, nil), nil)
	running := r.mustReserve(r.token, 900_000)
	h := &host{}
	r.Do(context.Background(), incoming(r.token), h)
	if h.answer == nil || h.answer.Status != http.StatusTooManyRequests || h.answer.ShouldRetry != "true" || h.answer.RetryAfter == "" || strings.Contains(string(h.answer.Body), "budget") {
		t.Errorf("answered %+v, want to be told to come back", h.answer)
	}
	r.settle(running, domain.Ending{Unbilled: true})
	h = &host{}
	if r.Do(context.Background(), incoming(r.token), h); h.answer != nil {
		t.Errorf("once it has ended, answered %+v, want the call made", h.answer)
	}
}

// TestDo_AStreamLongerThanTheIdleWait: the wait is for the next byte, not for
// the answer's end.
func TestDo_AStreamLongerThanTheIdleWait(t *testing.T) {
	const idle = 250 * time.Millisecond
	r := newRelayRig(t, 1e7, streams(func(_ context.Context, w io.Writer) {
		_, _ = io.WriteString(w, start)
		for range 6 {
			time.Sleep(idle / 3)
			_, _ = io.WriteString(w, text)
		}
		_, _ = io.WriteString(w, delta+stop)
	}), func(to *platform.Timeouts, _ *modelrelay.Keys) { to.ModelRelayIdleTimeout = idle })
	h := &host{}
	r.Do(context.Background(), incoming(r.token), h)
	if got := h.events(); !strings.HasSuffix(got, stop) {
		t.Errorf("the host got %q, want the whole answer", got)
	}
	r.wantCharged(answerCost)
}

// TestDo_AnErrorThatNeverEnds: the body of a provider's error is read for no
// longer than the relay waits for the provider, and no further than its
// bound; it is closed either way.
func TestDo_AnErrorThatNeverEnds(t *testing.T) {
	for name, endless := range map[string]bool{"silent": false, "endless": true} {
		t.Run(name, func(t *testing.T) {
			body := &errorBody{endless: endless, closed: make(chan struct{})}
			r := newRelayRig(t, 1e7, &provider{send: func(ctx context.Context, _ ports.ModelRequest) (ports.ModelResponse, error) {
				body.ctx = ctx
				return ports.ModelResponse{Status: http.StatusTooManyRequests, Body: body}, nil
			}}, func(to *platform.Timeouts, _ *modelrelay.Keys) { to.ModelRelayIdleTimeout = 100 * time.Millisecond })
			h := &host{}
			began := time.Now()
			r.Do(context.Background(), incoming(r.token), h)
			if took := time.Since(began); took > 5*time.Second {
				t.Errorf("the host waited %v", took)
			}
			if h.answer == nil || h.answer.Status != http.StatusTooManyRequests {
				t.Errorf("answered %+v, want the provider's limit", h.answer)
			}
			if body.read > 128<<10 {
				t.Errorf("%d bytes of the error were read", body.read)
			}
			select {
			case <-body.closed:
			default:
				t.Error("the provider's answer was not closed")
			}
			r.wantCharged(0)
		})
	}
}

// errorBody is an error's body that never ends: silent until its call does,
// or endless.
type errorBody struct {
	ctx     context.Context
	endless bool
	read    int
	closed  chan struct{}
}

func (b *errorBody) Read(p []byte) (int, error) {
	if !b.endless {
		<-b.ctx.Done()
		return 0, b.ctx.Err()
	}
	b.read += len(p)
	return len(p), b.ctx.Err()
}

func (b *errorBody) Close() error {
	close(b.closed)
	return nil
}

// TestDo_TheProvidersOwnError: an error the provider ends its answer with is
// told once, in the relay's words and under the provider's type, once the
// call is recorded.
func TestDo_TheProvidersOwnError(t *testing.T) {
	r := newRelayRig(t, 1e7, answers(http.StatusOK, start+text+"event: error\ndata: "+
		`{"type":"error","error":{"type":"overloaded_error","message":"SECRET organization, key `+providerKey+`"}}`+"\n\n"+delta+stop, nil), nil)
	h := &host{}
	h.onWrite = func(events string) error {
		if strings.Contains(events, "event: error") {
			if got := r.callStates(); !slices.Equal(got, []string{"failed"}) {
				t.Errorf("the calls are %v when the host is told, want the failure recorded", got)
			}
		}
		return nil
	}
	r.Do(context.Background(), incoming(r.token), h)
	want := start + text + "event: error\ndata: " + `{"type":"error","error":{"type":"overloaded_error","message":"model relay: the provider failed"}}` + "\n\n"
	if got := h.events(); got != want {
		t.Errorf("the host got %q, want %q", got, want)
	}
	r.wantCharged(reservation(t))
}

// TestDo_ARecordThatWaits: a call whose attempt is locked by another does not
// hold its host, or a replica that shuts down, past the record's own time.
func TestDo_ARecordThatWaits(t *testing.T) {
	r := newRelayRig(t, 1e7, answers(http.StatusOK, start+text+delta+stop, nil), func(to *platform.Timeouts, _ *modelrelay.Keys) {
		to.ModelRelaySettleTimeout = 200 * time.Millisecond
	})
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	h := &host{onWrite: func(events string) error {
		if strings.Contains(events, "message_start") {
			if _, err := tx.Exec(ctx, `SELECT 1 FROM model_relay_scopes WHERE turn_id = $1 FOR UPDATE`, r.turn); err != nil {
				t.Errorf("lock the attempt: %v", err)
			}
		}
		return nil
	}}
	began := time.Now()
	r.Do(ctx, incoming(r.token), h)
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("the host waited %v for the record", took)
	}
	if got := h.events(); strings.Contains(got, "message_stop") || !strings.Contains(got, "could not be recorded") {
		t.Errorf("the host got %q, want an error in place of the end", got)
	}
}

// TestDo_AHostThatStopsReading: a write the host does not take ends the call
// as its leaving does; when the message was finished in that very piece, its
// cost is known and is the one charged.
func TestDo_AHostThatStopsReading(t *testing.T) {
	for name, tc := range map[string]struct {
		events  string
		charged domain.MicroUSD
	}{
		"midway":     {start + text, reservation(t)},
		"at the end": {start + text + delta + stop, answerCost},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRelayRig(t, 1e7, streams(func(ctx context.Context, w io.Writer) {
				_, _ = io.WriteString(w, tc.events)
				<-ctx.Done()
			}), func(to *platform.Timeouts, _ *modelrelay.Keys) {
				// The refused write itself ends the call, not the next one.
				to.ModelRelayKeepAliveInterval = time.Hour
			})
			h := &host{onWrite: func(string) error { return errors.New("i/o timeout") }}
			r.Do(context.Background(), incoming(r.token), h)
			if h.events() != "" {
				t.Errorf("the host took %q", h.events())
			}
			r.wantCharged(tc.charged)
		})
	}
}

// TestDo_ACallThatCannotBeRecorded: the host is not told that a call finished
// when the ledger does not hold it.
func TestDo_ACallThatCannotBeRecorded(t *testing.T) {
	r := newRelayRig(t, 1e7, answers(http.StatusOK, start+text+delta+stop, nil), nil)
	h := &host{onWrite: func(events string) error {
		if strings.Contains(events, "message_start") {
			if _, err := pool.Exec(context.Background(), `DELETE FROM sessions WHERE id = $1`, r.session); err != nil {
				t.Errorf("delete the session: %v", err)
			}
		}
		return nil
	}}
	metrictest.Moved(t, callsTotal, outcome("unrecorded"), func() { r.Do(context.Background(), incoming(r.token), h) })
	if got := h.events(); strings.Contains(got, "message_stop") || !strings.HasSuffix(got, `"message":"model relay: the call could not be recorded"}}`+"\n\n") {
		t.Errorf("the host got %q, want an error in place of the end", got)
	}
}

// TestDo_APanicIsRecorded: a call that ends in a panic is not left open.
func TestDo_APanicIsRecorded(t *testing.T) {
	r := newRelayRig(t, 1e7, answers(http.StatusOK, start+text+delta+stop, nil), nil)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic was swallowed")
			}
		}()
		r.Do(context.Background(), incoming(r.token), &host{onWrite: func(string) error { panic("a fault") }})
	}()
	if got := r.callStates(); !slices.Equal(got, []string{"failed"}) {
		t.Errorf("the calls are %v, want one failed", got)
	}
	r.wantCharged(reservation(t))
}

// TestDo_KeepsTheHostAlive: while the provider says nothing, the host is
// written a comment, never within an event.
func TestDo_KeepsTheHostAlive(t *testing.T) {
	alive := make(chan struct{})
	r := newRelayRig(t, 1e7, streams(func(ctx context.Context, w io.Writer) {
		_, _ = io.WriteString(w, start+text[:20])
		select {
		case <-alive:
		case <-ctx.Done():
		}
		_, _ = io.WriteString(w, text[20:]+delta+stop)
	}), func(to *platform.Timeouts, _ *modelrelay.Keys) {
		to.ModelRelayKeepAliveInterval = 20 * time.Millisecond
	})
	var once sync.Once
	h := &host{onWrite: func(events string) error {
		if strings.HasPrefix(events, ":") {
			once.Do(func() { close(alive) })
		}
		return nil
	}}
	r.Do(context.Background(), incoming(r.token), h)
	got := h.events()
	if !strings.Contains(got, start+": keep-alive\n\n") || strings.ReplaceAll(got, ": keep-alive\n\n", "") != start+text+delta+stop {
		t.Errorf("the host got %q, want the events whole and comments between them", got)
	}
	r.wantCharged(answerCost)
}

// TestDo_ARefusedCallGivesItsRoomBack: calls refused once they have room, for
// their body, their key or their ceiling, leave it to the ones after them.
func TestDo_ARefusedCallGivesItsRoomBack(t *testing.T) {
	r := newRelayRig(t, 1e7, answers(http.StatusOK, start+delta+stop, nil), nil)
	for range 20 {
		in := incoming(r.token)
		in.Length, in.Body = -1, func() ([]byte, error) { return []byte(`{}`), nil }
		h := &host{}
		if r.Do(context.Background(), in, h); h.answer == nil || h.answer.Status != http.StatusBadRequest {
			t.Fatalf("answered %+v, want the body refused", h.answer)
		}
	}
	h := &host{}
	if r.Do(context.Background(), incoming(r.token), h); h.answer != nil {
		t.Errorf("a call after them got %+v, want its answer", h.answer)
	}
}

// TestDo_BoundsAReplica: past the calls a replica relays at once, or the
// bytes of the bodies it holds, a call is sent back to try again, at no cost;
// a body stops counting once the provider has it.
func TestDo_BoundsAReplica(t *testing.T) {
	// Bodies of the longest kind, 16 MiB, in the 64 MiB a replica holds: each
	// twice while it is admitted, and once until the provider has it.
	const calls, admitting, sending = 16, 2, 3
	noLength := func(in *modelrelay.Incoming) { in.Length = -1 }
	longest := strings.Replace(request, "Review this.", strings.Repeat("a", modelrelay.MaxBodyBytes-len(request)), 1)
	for _, tc := range []struct {
		name string
		room int
		in   func(*modelrelay.Incoming)
		// Where each call waits: reading its body, being sent, or in its
		// answer.
		inBody, inSend bool
	}{
		{name: "calls", room: calls},
		{name: "bodies being read", room: admitting, inBody: true, in: noLength},
		// The third is admitted beside two being sent; a fourth has no room
		// for its two copies.
		{name: "bodies being sent", room: sending, inSend: true, in: func(in *modelrelay.Incoming) {
			in.Length, in.Body = int64(len(longest)), func() ([]byte, error) { return []byte(longest), nil }
		}},
		// Once read, a body with no length counts as what it is.
		{name: "short bodies with no length, being sent", room: calls, inSend: true, in: noLength},
		{name: "bodies the provider has", room: calls, in: noLength},
	} {
		t.Run(tc.name, func(t *testing.T) {
			waiting, release := make(chan struct{}, calls+1), make(chan struct{})
			answer := streams(func(_ context.Context, w io.Writer) {
				_, _ = io.WriteString(w, start)
				if !tc.inSend {
					waiting <- struct{}{}
					<-release
				}
				_, _ = io.WriteString(w, delta+stop)
			})
			r := newRelayRig(t, 1e9, &provider{send: func(ctx context.Context, req ports.ModelRequest) (ports.ModelResponse, error) {
				if tc.inSend {
					waiting <- struct{}{}
					<-release
				}
				return answer.send(ctx, req)
			}}, nil)
			// An attempt has four calls in flight at most: one each here.
			tokens := make([]string, calls+1)
			for i := range tokens {
				tokens[i] = newRig(t).issue(1e9)[reviewengine.PassPrimary]
			}
			hosts := make([]*host, calls+1)
			var group errgroup.Group
			do := func(i int) {
				in := incoming(tokens[i])
				if tc.in != nil {
					tc.in(&in)
				}
				if tc.inBody {
					in.Body = func() ([]byte, error) {
						waiting <- struct{}{}
						<-release
						return []byte(request), nil
					}
				}
				hosts[i] = &host{}
				r.Do(context.Background(), in, hosts[i])
			}
			for i := range tc.room {
				group.Go(func() error {
					do(i)
					return nil
				})
				<-waiting
			}
			logs := captureLogs(t)
			metrictest.Moved(t, refusedTotal, reason("replica_full"), func() { do(tc.room) })
			if said := logs.take(); !strings.Contains(said, "reason=replica_full") {
				t.Errorf("the log says %q, want why the call was sent back", said)
			}
			refused := hosts[tc.room].answer
			if refused == nil || refused.Status != http.StatusServiceUnavailable || refused.ShouldRetry != "true" || refused.RetryAfter == "" {
				t.Errorf("one call too many got %+v, want to be told to come back", refused)
			}
			close(release)
			_ = group.Wait()
			for i := range tc.room {
				if hosts[i].answer != nil || !strings.HasSuffix(hosts[i].events(), stop) {
					t.Errorf("call %d got %+v and %q, want its whole answer", i, hosts[i].answer, hosts[i].events())
				}
			}
			if do(tc.room); hosts[tc.room].answer != nil {
				t.Errorf("once there is room, the call got %+v", hosts[tc.room].answer)
			}
		})
	}
}

// TestDo_OneRunLeavesTheOthersRoom: a host whose bodies never finish coming,
// under every token of its attempt, is stopped at its part of the replica,
// whatever calls it made before, and another review's call goes through.
func TestDo_OneRunLeavesTheOthersRoom(t *testing.T) {
	for name, tc := range map[string]struct {
		length int64
		room   int
	}{
		"calls":                    {length: 1, room: 8},
		"bodies with no length":    {length: -1, room: 1},
		"bodies of the most bytes": {length: modelrelay.MaxBodyBytes, room: 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRelayRig(t, 1e9, answers(http.StatusOK, start+delta+stop, nil), nil)
			var tokens []string
			attempt := newRig(t)
			for _, token := range attempt.issue(1e9) {
				tokens = append(tokens, token)
			}
			waiting, release := make(chan struct{}), make(chan struct{})
			var group errgroup.Group
			call := func(i int, h *host, body func() ([]byte, error)) {
				in := incoming(tokens[i%len(tokens)])
				in.Length, in.Body = tc.length, body
				r.Do(context.Background(), in, h)
			}
			for i := range 3 {
				h := &host{}
				if call(i, h, func() ([]byte, error) { return []byte(request), nil }); h.answer != nil {
					t.Fatalf("a call on its own got %+v, want its answer", h.answer)
				}
			}
			for i := range tc.room {
				group.Go(func() error {
					call(i, &host{}, func() ([]byte, error) {
						waiting <- struct{}{}
						<-release
						return nil, modelrelay.ErrBodySlow
					})
					return nil
				})
				<-waiting
			}
			h := &host{}
			call(tc.room, h, func() ([]byte, error) { return nil, modelrelay.ErrBodySlow })
			if h.answer == nil || h.answer.Status != http.StatusTooManyRequests || h.answer.ShouldRetry != "true" || h.answer.RetryAfter == "" {
				t.Errorf("one more of that run got %+v, want to be told to come back", h.answer)
			}
			other := &host{}
			if r.Do(context.Background(), incoming(r.token), other); other.answer != nil || !strings.HasSuffix(other.events(), stop) {
				t.Errorf("another review's call got %+v and %q, want its whole answer", other.answer, other.events())
			}
			// The same attempt's next run has a part of its own.
			next, again := attempt.issue(1e9)[reviewengine.PassPrimary], &host{}
			if r.Do(context.Background(), incoming(next), again); again.answer != nil {
				t.Errorf("the attempt's next run got %+v", again.answer)
			}
			close(release)
			_ = group.Wait()
		})
	}
}
