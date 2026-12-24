//go:build integration

package modelrelay_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/adapters/inbound/httpapi"
	"github.com/narvidev/narvi/internal/app/modelrelay"
	"github.com/narvidev/narvi/internal/app/ports"
	domain "github.com/narvidev/narvi/internal/domain/modelrelay"
	"github.com/narvidev/narvi/internal/domain/reviewengine"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
)

// fakeAnthropic sends each relayed call to pitest's fake of the provider.
func fakeAnthropic(fake *pitest.Anthropic) *provider {
	return &provider{send: func(ctx context.Context, r ports.ModelRequest) (ports.ModelResponse, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, fake.URL()+"/v1/messages", bytes.NewReader(r.Body))
		if err != nil {
			return ports.ModelResponse{}, err
		}
		req.Header.Set("X-Api-Key", r.Key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return ports.ModelResponse{}, err
		}
		return ports.ModelResponse{Status: resp.StatusCode, Stream: resp.Header.Get("Content-Type") == "text/event-stream", Body: resp.Body}, nil
	}}
}

// runPi runs one prompt on the pinned pi, its provider's address being
// baseURL, in a directory holding a.txt, and returns what it printed.
func runPi(t *testing.T, baseURL string) (stdout, stderr string, err error) {
	t.Helper()
	layout := pitest.RealLayout(t)
	agent, work := t.TempDir(), t.TempDir()
	for path, content := range map[string]string{
		filepath.Join(agent, "models.json"): `{"providers":{"anthropic":{"baseUrl":"` + baseURL + `"}}}`,
		filepath.Join(work, "a.txt"):        "the file's own words",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, layout.NodePath, layout.CLIPath, "--print", "--offline", "--no-approve", "--no-extensions", "--no-skills",
		"--no-mcp", "--no-context-files", "--agent-dir", agent, "--session-dir", t.TempDir(), "--provider", "anthropic", "--model", pitest.RealModel, "--tools", "read", "Read a.txt.")
	cmd.Dir = work
	cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + filepath.Dir(layout.NodePath), "TMPDIR=" + t.TempDir(), "ANTHROPIC_API_KEY=a-placeholder"}
	var out, errs strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errs
	err = cmd.Run()
	return out.String(), errs.String(), err
}

// loopback is a host's own proxy: it lays the pass's token on pi's calls, so
// pi holds none (technical plan §45.1).
func loopback(t *testing.T, relay, token string) string {
	t.Helper()
	target, err := url.Parse(relay)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&httputil.ReverseProxy{FlushInterval: -1, Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		r.Out.Header.Set("Authorization", "Bearer "+token)
	}})
	t.Cleanup(srv.Close)
	return srv.URL + "/model-relay/anthropic"
}

func serveRelay(t *testing.T, r *relayRig) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("POST /model-relay/anthropic/v1/messages", httpapi.ModelRelayMessages(r.Relay, platform.DefaultTimeouts()))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestRealPi_AWholeTurnThroughTheRelay: the pinned pi reads a file and
// answers, its calls made by the relay under the deployment's key, which pi
// never sees, and each in the ledger for the pass it was made under.
func TestRealPi_AWholeTurnThroughTheRelay(t *testing.T) {
	fake := pitest.NewAnthropic(t, func(n int, _ pitest.Request) []map[string]any {
		if n == 0 {
			return pitest.ToolReply("read", map[string]any{"path": "a.txt"})
		}
		return pitest.TextReply("the review is done")
	})
	r := newRelayRig(t, 1e7, fakeAnthropic(fake), nil)
	r.token = r.issueFor(pitest.RealModel)[reviewengine.PassCounterReview]
	out, errs, err := runPi(t, loopback(t, serveRelay(t, r), r.token))
	if err != nil || !strings.Contains(out, "the review is done") {
		t.Fatalf("pi ended with %v, %q (stderr: %s)", err, out, errs)
	}
	calls := fake.Requests()
	if len(calls) != 2 || calls[0].APIKey != providerKey || !strings.Contains(calls[1].MessagesText(), "the file's own words") {
		t.Errorf("the provider got %d calls, want the tool's result in the second, under the deployment's key", len(calls))
	}
	rec := r.read()
	if rec.Ledger.Calls[reviewengine.PassCounterReview] != 2 || len(rec.Ledger.Calls) != 1 || rec.Charged <= 0 || rec.Charged > 1_000 {
		t.Errorf("the ledger reads %+v, want two answered calls of a few tokens for the counter-review", rec)
	}
}

// TestRealPi_TheCeilingIsNotRetried: pi takes a call past the ceiling for
// what it is, one no retry lifts, and ends its turn on it.
func TestRealPi_TheCeilingIsNotRetried(t *testing.T) {
	fake := pitest.NewAnthropic(t, nil)
	r := newRelayRig(t, 1e7, fakeAnthropic(fake), nil)
	if _, err := r.IssueAttempt(context.Background(), modelrelay.Attempt{TurnID: r.turn, Models: []string{"anthropic/" + pitest.RealModel}, Ceiling: 1, Deadline: r.now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	tokens, err := r.IssueAttempt(context.Background(), modelrelay.Attempt{TurnID: r.turn, Models: []string{"anthropic/" + pitest.RealModel}, Ceiling: 1, Deadline: r.now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	relay := serveRelay(t, r)
	counting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		asked++
		out, _ := http.NewRequestWithContext(req.Context(), req.Method, relay+req.URL.RequestURI(), req.Body)
		out.Header = req.Header.Clone()
		resp, err := http.DefaultClient.Do(out)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	defer counting.Close()
	out, errs, _ := runPi(t, loopback(t, counting.URL, tokens[reviewengine.PassPrimary]))
	if asked != 1 || !strings.Contains(out+errs, "out of budget") {
		t.Errorf("pi asked %d times and ended on %q %q, want once, told of the budget", asked, out, errs)
	}
	if len(fake.Requests()) != 0 {
		t.Error("the provider was called past the ceiling")
	}
	if got := r.read().Refusal; got != domain.ReasonCeiling {
		t.Errorf("the attempt keeps the refusal %q, want the ceiling", got)
	}
}

// issueFor issues the attempt again for an Anthropic model.
func (r *relayRig) issueFor(model string) map[reviewengine.Pass]string {
	r.t.Helper()
	tokens, err := r.IssueAttempt(context.Background(), modelrelay.Attempt{TurnID: r.turn, Models: []string{"anthropic/" + model}, Ceiling: 1e7, Deadline: r.now.Add(time.Hour)})
	if err != nil {
		r.t.Fatalf("IssueAttempt: %v", err)
	}
	return tokens
}
