//go:build integration

package httpapi_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/httpapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/app/modelrelay"
	"github.com/narvidev/narvi/internal/app/ports"
	domain "github.com/narvidev/narvi/internal/domain/modelrelay"
	"github.com/narvidev/narvi/internal/domain/reviewengine"
	"github.com/narvidev/narvi/internal/platform"
)

const (
	relayRequest = `{"model":"claude-sonnet-5","messages":[{"role":"user","content":"Review this."}],"max_tokens":1000,"stream":true}`
	relayStart   = "event: message_start\ndata: " + `{"type":"message_start","message":{"model":"claude-sonnet-5","usage":{"input_tokens":1000,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"output_tokens":1,"inference_geo":"global"}}}` + "\n\n"
	relayEnd     = "event: message_delta\ndata: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":100}}` + "\n\nevent: message_stop\ndata: " + `{"type":"message_stop"}` + "\n\n"
	relayKey     = "sk-ant-the-deployments-own-key"
)

type relayProvider func(ctx context.Context, r ports.ModelRequest) (ports.ModelResponse, error)

func (p relayProvider) Send(ctx context.Context, r ports.ModelRequest) (ports.ModelResponse, error) {
	return p(ctx, r)
}

func answering(status int, body string) relayProvider {
	return func(context.Context, ports.ModelRequest) (ports.ModelResponse, error) {
		return ports.ModelResponse{Status: status, Stream: status == http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
}

// relayRig is the relay's two routes on a real server, with one attempt.
type relayRig struct {
	t      *testing.T
	pool   *pgxpool.Pool
	srv    *httptest.Server
	ledger *modelrelay.Service
	turn   pgtype.UUID
	tokens map[reviewengine.Pass]string
}

func newRelayRig(t *testing.T, provider ports.ModelProvider, edit func(*platform.Timeouts)) *relayRig {
	t.Helper()
	ctx := context.Background()
	r := &relayRig{t: t, pool: newTestPool(t)}
	key := []byte(strings.Repeat("k", 32))
	sealed, err := platform.EncryptToken(key, []byte(relayKey))
	if err != nil {
		t.Fatal(err)
	}
	credentials := narvipg.NewProviderCredentialStore(r.pool)
	if _, err := credentials.Create(ctx, sqlcgen.ProviderCredentialScopeGlobal, nil, sqlcgen.ProviderCredentialProviderAnthropic, sealed); err != nil {
		t.Fatalf("store the key: %v", err)
	}
	if err := r.pool.QueryRow(ctx, `
		WITH s AS (INSERT INTO sessions (spawn_source) VALUES ('github') RETURNING id)
		INSERT INTO turns (session_id, status, prompt) SELECT id, 'processing', 'review' FROM s RETURNING id`).Scan(&r.turn); err != nil {
		t.Fatalf("insert a turn: %v", err)
	}
	timeouts := platform.DefaultTimeouts()
	if edit != nil {
		edit(&timeouts)
	}
	r.ledger = modelrelay.New(r.pool, narvipg.NewModelRelayStore(r.pool), timeouts, time.Now)
	relay := modelrelay.NewRelay(r.ledger, modelrelay.Keys{
		Sessions: narvipg.NewSessionStore(r.pool), PRSessions: narvipg.NewGitHubPRSessionStore(r.pool), Credentials: credentials, EncryptionKey: key,
	}, modelcatalog.NewResolver("", 1), narvipg.NewAddedModelStore(r.pool), provider, timeouts)
	if r.tokens, err = r.ledger.IssueAttempt(ctx, modelrelay.Attempt{TurnID: r.turn, Models: []string{"anthropic/claude-sonnet-5"}, Ceiling: 1e7, Deadline: time.Now().Add(time.Hour)}); err != nil {
		t.Fatalf("IssueAttempt: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle("POST /model-relay/anthropic/v1/messages", httpapi.ModelRelayMessages(relay, timeouts))
	mux.Handle("GET /model-relay/usage", httpapi.ModelRelayUsage(r.ledger))
	// Behind the middleware production serves it behind, which wraps the
	// response writer.
	r.srv = httptest.NewServer(platform.HTTPTelemetry(func(*http.Request) string { return "" })(mux))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *relayRig) request(ctx context.Context, body io.Reader) *http.Request {
	r.t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.srv.URL+"/model-relay/anthropic/v1/messages?beta=true", body)
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+r.tokens[reviewengine.PassPrimary])
	req.Header.Set("X-Api-Key", "a-placeholder")
	return req
}

func (r *relayRig) charged() domain.MicroUSD {
	r.t.Helper()
	rec, err := r.ledger.ReadAttempt(context.Background(), r.turn)
	if err != nil {
		r.t.Fatalf("ReadAttempt: %v", err)
	}
	return rec.Charged
}

func do(t *testing.T, req *http.Request) (*http.Response, string) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body)
}

// TestModelRelay_StreamsPastTheBodysDeadline: an answer goes out event by
// event as it comes, for longer than the body had to arrive in: the body's
// deadline, left on the connection, would read as the host leaving.
func TestModelRelay_StreamsPastTheBodysDeadline(t *testing.T) {
	const bodyTimeout = 150 * time.Millisecond
	next := make(chan struct{})
	r := newRelayRig(t, relayProvider(func(ctx context.Context, _ ports.ModelRequest) (ports.ModelResponse, error) {
		pr, pw := io.Pipe()
		context.AfterFunc(ctx, func() { _ = pw.CloseWithError(ctx.Err()) })
		go func() {
			_, _ = io.WriteString(pw, relayStart)
			<-next
			_, _ = io.WriteString(pw, relayEnd)
			_ = pw.Close()
		}()
		return ports.ModelResponse{Status: http.StatusOK, Stream: true, Body: pr}, nil
	}), func(to *platform.Timeouts) { to.ModelRelayBodyTimeout = bodyTimeout })
	resp, err := http.DefaultClient.Do(r.request(context.Background(), strings.NewReader(relayRequest)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" || resp.Header.Get("X-Accel-Buffering") != "no" || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("answered %d %v, want a stream no proxy gathers", resp.StatusCode, resp.Header)
	}
	events := bufio.NewReader(resp.Body)
	first := make([]byte, len(relayStart))
	if _, err := io.ReadFull(events, first); err != nil || string(first) != relayStart {
		t.Fatalf("the first event is %q (%v), want it before the next is written", first, err)
	}
	time.Sleep(2 * bodyTimeout)
	close(next)
	if rest, err := io.ReadAll(events); err != nil || string(rest) != relayEnd {
		t.Errorf("then %q (%v), want the answer's end", rest, err)
	}
	if got := r.charged(); got != 3_000 {
		t.Errorf("charged %d, want the answer's cost", got)
	}
}

// TestModelRelay_TheHostLeaves: closing the connection ends the provider's
// answer, and the call is recorded.
func TestModelRelay_TheHostLeaves(t *testing.T) {
	cancelled := make(chan struct{})
	r := newRelayRig(t, relayProvider(func(ctx context.Context, _ ports.ModelRequest) (ports.ModelResponse, error) {
		pr, pw := io.Pipe()
		context.AfterFunc(ctx, func() {
			_ = pw.CloseWithError(ctx.Err())
			close(cancelled)
		})
		go func() { _, _ = io.WriteString(pw, relayStart) }()
		return ports.ModelResponse{Status: http.StatusOK, Stream: true, Body: pr}, nil
	}), nil)
	ctx, leave := context.WithCancel(context.Background())
	resp, err := http.DefaultClient.Do(r.request(ctx, strings.NewReader(relayRequest)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, len(relayStart))); err != nil {
		t.Fatal(err)
	}
	leave()
	_ = resp.Body.Close()
	select {
	case <-cancelled:
	case <-time.After(10 * time.Second):
		t.Fatal("the provider still answers a host that left")
	}
	r.srv.Close() // waits for the handler, which records the call
	var state string
	if err := r.pool.QueryRow(context.Background(), `SELECT state FROM model_relay_calls`).Scan(&state); err != nil || state != "failed" {
		t.Errorf("the call is %q (%v), want it ended", state, err)
	}
}

// TestModelRelay_AHostThatStopsReading: a host whose connection stays open
// and is never read does not hold its call past one write's time.
func TestModelRelay_AHostThatStopsReading(t *testing.T) {
	ended := make(chan struct{})
	filler := "event: content_block_delta\ndata: " + `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + strings.Repeat("a", 64<<10) + `"}}` + "\n\n"
	r := newRelayRig(t, relayProvider(func(ctx context.Context, _ ports.ModelRequest) (ports.ModelResponse, error) {
		pr, pw := io.Pipe()
		context.AfterFunc(ctx, func() {
			_ = pw.CloseWithError(ctx.Err())
			close(ended)
		})
		go func() {
			_, _ = io.WriteString(pw, relayStart)
			for {
				if _, err := io.WriteString(pw, filler); err != nil {
					return
				}
			}
		}()
		return ports.ModelResponse{Status: http.StatusOK, Stream: true, Body: pr}, nil
	}), func(to *platform.Timeouts) { to.ModelRelayWriteTimeout = 200 * time.Millisecond })
	conn, err := net.Dial("tcp", r.srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := r.request(context.Background(), strings.NewReader(relayRequest)).Write(conn); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-time.After(20 * time.Second):
		t.Fatal("a host that reads nothing still holds its call")
	}
}

// TestModelRelay_Bodies: a body past the bound, announced or not, one that
// never comes, and one that is cut are each refused in the provider's shape,
// and none is charged.
func TestModelRelay_Bodies(t *testing.T) {
	r := newRelayRig(t, answering(http.StatusOK, relayStart+relayEnd), func(to *platform.Timeouts) { to.ModelRelayBodyTimeout = 300 * time.Millisecond })
	long := bytes.Repeat([]byte(" "), modelrelay.MaxBodyBytes+1)
	for _, tc := range []struct {
		name   string
		body   io.Reader
		status int
	}{
		{"announced too long", bytes.NewReader(long), http.StatusRequestEntityTooLarge},
		{"too long, not announced", io.MultiReader(bytes.NewReader(long)), http.StatusRequestEntityTooLarge},
		{"empty", http.NoBody, http.StatusBadRequest},
	} {
		// The server answers before it has read it all, so the send can fail
		// under the answer.
		req := r.request(context.Background(), tc.body)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != tc.status || !strings.Contains(string(body), `"type":"error"`) {
			t.Errorf("%s: %d %s, want %d in the provider's shape", tc.name, resp.StatusCode, body, tc.status)
		}
	}
	// A body announced and never sent, on a call that would be relayed and
	// on one refused before its body is read.
	for token, status := range map[string]int{r.tokens[reviewengine.PassPrimary]: http.StatusRequestTimeout, "x": http.StatusUnauthorized} {
		conn, err := net.Dial("tcp", r.srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(conn, "POST /model-relay/anthropic/v1/messages HTTP/1.1\r\nHost: relay\r\nAuthorization: Bearer "+token+"\r\nContent-Length: 100\r\n\r\n{")
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil || resp.StatusCode != status {
			t.Errorf("a body that never comes = %v (%v), want %d", resp, err, status)
		}
		_ = conn.Close()
	}
	if got := r.charged(); got != 0 {
		t.Errorf("charged %d, want nothing", got)
	}
}

// TestModelRelay_Usage: any of the attempt's tokens reads what it has spent
// and each call, an earlier issuance's and an open one included, past the
// ceiling too; a token that stopped reads nothing.
func TestModelRelay_Usage(t *testing.T) {
	ctx := context.Background()
	r := newRelayRig(t, answering(http.StatusOK, relayStart+relayEnd), nil)
	usage := func(token string) (int, restdtos.ModelRelayUsage) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, r.srv.URL+"/model-relay/usage", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "bearer "+token)
		resp, body := do(t, req)
		var out restdtos.ModelRelayUsage
		if resp.StatusCode == http.StatusOK {
			if err := json.Unmarshal([]byte(body), &out); err != nil {
				t.Fatalf("%s: %v", body, err)
			}
		}
		return resp.StatusCode, out
	}
	if code, got := usage(r.tokens[reviewengine.PassSynthesis]); code != http.StatusOK || got.ChargedUsd != 0 || got.CeilingUsd != 10 || got.Refusal != nil || got.Calls == nil || len(got.Calls) != 0 {
		t.Errorf("before any call: %d %+v, want an empty list under 10 USD", code, got)
	}
	do(t, r.request(ctx, strings.NewReader(relayRequest)))
	earlier := r.tokens[reviewengine.PassPrimary]
	var err error
	if r.tokens, err = r.ledger.IssueAttempt(ctx, modelrelay.Attempt{TurnID: r.turn, Models: []string{"anthropic/claude-sonnet-5"}, Ceiling: 1e6, Deadline: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	model := domain.Model{ID: "claude-sonnet-5"}
	if _, err := r.ledger.Reserve(ctx, r.tokens[reviewengine.PassFactCheck], "anthropic", domain.Admitted{Model: model, Reservation: 900_000}); err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	if _, err := r.ledger.Reserve(ctx, r.tokens[reviewengine.PassFactCheck], "anthropic", domain.Admitted{Model: model, Reservation: 1_100_000}); err == nil {
		t.Fatal("a call past the ceiling was reserved")
	}
	code, got := usage(r.tokens[reviewengine.PassPrimary])
	if code != http.StatusOK || got.CeilingUsd != 1 || got.ChargedUsd != 0.903 || got.Refusal == nil || *got.Refusal != "ceiling" || len(got.Calls) != 2 {
		t.Fatalf("after two calls: %d %+v", code, got)
	}
	first, open := got.Calls[0], got.Calls[1]
	if first.Current || first.Pass != "primary" || first.Model != "anthropic/claude-sonnet-5" || first.State != "answered" || first.CostUsd != 0.003 ||
		first.AnsweredModel == nil || *first.AnsweredModel != "claude-sonnet-5" || first.InputTokens == nil || *first.InputTokens != 1000 ||
		first.OutputTokens == nil || *first.OutputTokens != 100 || first.EndedAt == nil {
		t.Errorf("the first call reads %+v", first)
	}
	if !open.Current || open.Pass != "fact_check" || open.State != "open" || open.CostUsd != 0.9 || open.AnsweredModel != nil || open.InputTokens != nil || open.EndedAt != nil {
		t.Errorf("the open call reads %+v, want its reservation", open)
	}
	for name, token := range map[string]string{"an earlier token": earlier, "no token": "", "an unknown token": "x"} {
		if code, _ := usage(token); code != http.StatusUnauthorized {
			t.Errorf("%s reads %d, want 401", name, code)
		}
	}
}

// syncBuffer is a log's destination that several requests write.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestModelRelay_TheKeyStaysHere: the deployment's key, the attempt's token
// and what a call said are in no answer, no log and no table, whatever the
// provider answers, an error that quotes the key included.
func TestModelRelay_TheKeyStaysHere(t *testing.T) {
	const said, answered = "WHAT-THE-REVIEW-ASKED", "WHAT-THE-MODEL-ANSWERED"
	logs := &syncBuffer{}
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(before)

	var answer relayProvider
	var sent []ports.ModelRequest
	r := newRelayRig(t, relayProvider(func(ctx context.Context, req ports.ModelRequest) (ports.ModelResponse, error) {
		sent = append(sent, req)
		return answer(ctx, req)
	}), nil)
	quoting := `{"type":"error","error":{"type":"%","message":"` + answered + ` invalid x-api-key ` + relayKey + `"}}`
	content := "event: content_block_delta\ndata: " + `{"type":"content_block_delta","delta":{"text":"` + answered + `"}}` + "\n\n"
	for _, p := range []relayProvider{
		answering(200, relayStart+content+relayEnd),
		answering(200, relayStart+content),
		answering(401, strings.Replace(quoting, "%", "authentication_error", 1)),
		answering(403, strings.Replace(quoting, "%", "permission_error", 1)),
		answering(429, strings.Replace(quoting, "%", "rate_limit_error", 1)),
		answering(529, strings.Replace(quoting, "%", "overloaded_error", 1)),
		func(context.Context, ports.ModelRequest) (ports.ModelResponse, error) {
			return ports.ModelResponse{}, errors.New("connection reset")
		},
	} {
		answer = p
		resp, body := do(t, r.request(context.Background(), strings.NewReader(strings.Replace(relayRequest, "Review this.", said, 1))))
		if resp.StatusCode != http.StatusOK && strings.Contains(body, answered) {
			t.Errorf("a %d passes on the provider's words: %s", resp.StatusCode, body)
		}
		if strings.Contains(body+headerText(resp.Header), relayKey) {
			t.Errorf("a %d answers with the key: %v %s", resp.StatusCode, resp.Header, body)
		}
	}
	if len(sent) != 7 || slices.ContainsFunc(sent, func(s ports.ModelRequest) bool { return s.Key != relayKey }) {
		t.Fatalf("%d calls sent, want 7 under the deployment's key: nothing is proven", len(sent))
	}
	secrets := []string{relayKey, r.tokens[reviewengine.PassPrimary], said, answered}
	if logs.String() == "" {
		t.Error("nothing was logged: nothing is proven")
	}
	for _, s := range secrets {
		if strings.Contains(logs.String(), s) {
			t.Errorf("the log holds %q", s)
		}
		rows, err := r.pool.Query(context.Background(), `SELECT tablename FROM pg_tables WHERE schemaname = 'public'`)
		if err != nil {
			t.Fatal(err)
		}
		var tables []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Error(err)
			}
			tables = append(tables, name)
		}
		rows.Close()
		for _, table := range tables {
			var held int
			if err := r.pool.QueryRow(context.Background(), `SELECT count(*) FROM "`+table+`" AS x WHERE strpos(x::text, $1) > 0`, s).Scan(&held); err != nil || held != 0 {
				t.Errorf("%d rows of %s hold %q (%v)", held, table, s, err)
			}
		}
	}
}

func headerText(h http.Header) string {
	var b strings.Builder
	_ = h.Write(&b)
	return b.String()
}
