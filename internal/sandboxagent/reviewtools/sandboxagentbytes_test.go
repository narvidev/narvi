// This file proves the move of these functions out of cmd/sandbox-agent
// changed no byte they produce: each row is a fixture of the tests that
// moved with them, and each want is what cmd/sandbox-agent's own copy of
// the same function produced for it before the move, compared exactly (a
// moved test that checks only a substring, or only a status, cannot see a
// changed byte elsewhere in the output).
package reviewtools

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"

	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/platform"
)

// budgetExchange serves one request to a fresh cost-budget server whose
// spend is spent/ok, and returns the status, the two headers net/http
// sets, and the body, one per line.
func budgetExchange(t *testing.T, spent float64, ok bool, method, query string) string {
	t.Helper()
	s, err := StartReviewCostBudgetServer(func() (float64, bool) { return spent, ok }, platform.DefaultTimeouts().ReviewCostBudgetServerReadHeaderTimeout)
	if err != nil {
		t.Fatalf("StartReviewCostBudgetServer: %v", err)
	}
	var group errgroup.Group
	group.Go(s.Serve)
	t.Cleanup(func() {
		_ = s.Shutdown(context.Background())
		_ = group.Wait()
	})

	req, err := http.NewRequestWithContext(context.Background(), method, s.URL()+query, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, s.URL()+query, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return fmt.Sprintf("%d\n%s\n%s\n%s", resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("X-Content-Type-Options"), body)
}

// verdictURL formats ReviewVerdictToolURL's result and error as one string.
func verdictURL(controlPlaneWsURL, sessionID string) string {
	got, err := ReviewVerdictToolURL(controlPlaneWsURL, sessionID)
	if err != nil {
		return "error: " + err.Error()
	}
	return got
}

func TestSameBytesAsSandboxAgent(t *testing.T) {
	t.Parallel()

	verdictPrompt := "please review this PR.\n\n" +
		"POST " + review.VerdictToolURLPlaceholder + "\n" +
		"Authorization: Bearer " + review.VerdictToolBearerPlaceholder + "\n" +
		"X-Sandbox-Gen: " + review.VerdictToolGenPlaceholder + "\n" +
		"X-Sandbox-Dispatch-Message-Id: " + review.VerdictToolDispatchMessageIDPlaceholder + "\n"
	budgetPrompt := "please review this PR.\n\n" +
		"GET " + review.ReviewCostBudgetToolURLPlaceholder + "?ceilingUsd=5.00\n"
	const buildPrompt = "an ordinary build turn's own prompt, nothing review-shaped here"
	const malformedCeiling = "400\ntext/plain; charset=utf-8\nnosniff\nsandbox-agent: review-cost-budget: missing or malformed ceilingUsd query parameter\n"

	tests := []struct {
		name string
		got  func(t *testing.T) string
		want string
	}{
		{
			name: "verdict prompt, no placeholder",
			got: func(*testing.T) string {
				return RenderVerdictToolPromptText(buildPrompt, &sessionconfig.SessionConfig{ControlPlaneWsUrl: "wss://cp.example.com/sessions/abc/ws?type=sandbox", SessionId: "abc", SandboxToken: "tok", Gen: 3}, "")
			},
			want: buildPrompt,
		},
		{
			name: "verdict prompt, nil config",
			got:  func(*testing.T) string { return RenderVerdictToolPromptText(verdictPrompt, nil, "msg-abc-123") },
			want: verdictPrompt,
		},
		{
			name: "verdict prompt, wss control plane",
			got: func(*testing.T) string {
				return RenderVerdictToolPromptText(verdictPrompt, &sessionconfig.SessionConfig{ControlPlaneWsUrl: "wss://cp.example.com/sessions/session-123/ws?type=sandbox", SessionId: "session-123", SandboxToken: "s3cr3t-token", Gen: 7}, "msg-abc-123")
			},
			want: "please review this PR.\n\nPOST https://cp.example.com/sessions/session-123/review/verdict\nAuthorization: Bearer s3cr3t-token\nX-Sandbox-Gen: 7\nX-Sandbox-Dispatch-Message-Id: msg-abc-123\n",
		},
		{
			name: "verdict prompt, loopback ws control plane",
			got: func(*testing.T) string {
				return RenderVerdictToolPromptText(verdictPrompt, &sessionconfig.SessionConfig{ControlPlaneWsUrl: "ws://127.0.0.1:8080/sessions/session-9/ws?type=sandbox", SessionId: "session-9", SandboxToken: "dev-token", Gen: 1}, "msg-dev-9")
			},
			want: "please review this PR.\n\nPOST http://127.0.0.1:8080/sessions/session-9/review/verdict\nAuthorization: Bearer dev-token\nX-Sandbox-Gen: 1\nX-Sandbox-Dispatch-Message-Id: msg-dev-9\n",
		},
		{
			name: "verdict prompt, non-loopback ws control plane",
			got: func(*testing.T) string {
				return RenderVerdictToolPromptText(verdictPrompt, &sessionconfig.SessionConfig{ControlPlaneWsUrl: "ws://cp.example.com/sessions/session-5/ws?type=sandbox", SessionId: "session-5", SandboxToken: "should-never-appear", Gen: 2}, "msg-refused-5")
			},
			want: verdictPrompt,
		},
		{
			name: "verdict prompt, malformed control plane url",
			got: func(*testing.T) string {
				return RenderVerdictToolPromptText(verdictPrompt, &sessionconfig.SessionConfig{ControlPlaneWsUrl: "://not a url", SessionId: "session-1", SandboxToken: "should-never-appear", Gen: 1}, "msg-malformed-1")
			},
			want: verdictPrompt,
		},
		{
			name: "verdict url, wss",
			got:  func(*testing.T) string { return verdictURL("wss://cp.example.com/sessions/abc/ws?type=sandbox", "abc") },
			want: "https://cp.example.com/sessions/abc/review/verdict",
		},
		{
			name: "verdict url, loopback ip",
			got:  func(*testing.T) string { return verdictURL("ws://127.0.0.1:9090/sessions/abc/ws?type=sandbox", "abc") },
			want: "http://127.0.0.1:9090/sessions/abc/review/verdict",
		},
		{
			name: "verdict url, localhost",
			got:  func(*testing.T) string { return verdictURL("ws://localhost:9090/sessions/abc/ws?type=sandbox", "abc") },
			want: "http://localhost:9090/sessions/abc/review/verdict",
		},
		{
			name: "verdict url, non-loopback ws",
			got:  func(*testing.T) string { return verdictURL("ws://cp.example.com/sessions/abc/ws?type=sandbox", "abc") },
			want: `error: sandbox-agent: plaintext ws:// control plane url is only allowed for a loopback host, got "cp.example.com"`,
		},
		{
			name: "verdict url, unrecognized scheme",
			got: func(*testing.T) string {
				return verdictURL("https://cp.example.com/sessions/abc/ws?type=sandbox", "abc")
			},
			want: `error: sandbox-agent: control plane ws url "https://cp.example.com/sessions/abc/ws?type=sandbox" has unrecognized scheme "https", want ws or wss`,
		},
		{
			name: "verdict url, malformed",
			got:  func(*testing.T) string { return verdictURL("://not a url", "abc") },
			want: `error: sandbox-agent: parse control plane ws url "://not a url": parse "://not a url": missing protocol scheme`,
		},
		{
			name: "verdict url, session id path-escaped",
			got: func(*testing.T) string {
				return verdictURL("wss://cp.example.com/sessions/abc/ws?type=sandbox", "a/b c")
			},
			want: "https://cp.example.com/sessions/a%2Fb%20c/review/verdict",
		},
		{
			name: "budget prompt, no placeholder",
			got: func(*testing.T) string {
				return RenderReviewCostBudgetToolPromptText(buildPrompt, "http://127.0.0.1:12345/review-cost-budget")
			},
			want: buildPrompt,
		},
		{
			name: "budget prompt, no budget url",
			got:  func(*testing.T) string { return RenderReviewCostBudgetToolPromptText(budgetPrompt, "") },
			want: budgetPrompt,
		},
		{
			name: "budget prompt, budget url",
			got: func(*testing.T) string {
				return RenderReviewCostBudgetToolPromptText(budgetPrompt, "http://127.0.0.1:54321/review-cost-budget")
			},
			want: "please review this PR.\n\nGET http://127.0.0.1:54321/review-cost-budget?ceilingUsd=5.00\n",
		},
		{
			name: "budget GET, well under budget",
			got:  func(t *testing.T) string { return budgetExchange(t, 1, true, http.MethodGet, "?ceilingUsd=5.00") },
			want: "200\napplication/json\n\n{\"spentUSD\":1,\"ceilingUSD\":5,\"shouldSkip\":false}\n",
		},
		{
			name: "budget GET, at the margin",
			got:  func(t *testing.T) string { return budgetExchange(t, 4, true, http.MethodGet, "?ceilingUsd=5.00") },
			want: "200\napplication/json\n\n{\"spentUSD\":4,\"ceilingUSD\":5,\"shouldSkip\":true}\n",
		},
		{
			name: "budget GET, no live turn",
			got:  func(t *testing.T) string { return budgetExchange(t, 999, false, http.MethodGet, "?ceilingUsd=5.00") },
			want: "200\napplication/json\n\n{\"spentUSD\":0,\"ceilingUSD\":5,\"shouldSkip\":false}\n",
		},
		{
			name: "budget GET, zero ceiling",
			got:  func(t *testing.T) string { return budgetExchange(t, 1000, true, http.MethodGet, "?ceilingUsd=0") },
			want: "200\napplication/json\n\n{\"spentUSD\":1000,\"ceilingUSD\":0,\"shouldSkip\":false}\n",
		},
		{
			name: "budget GET, fractional spend",
			got: func(t *testing.T) string {
				return budgetExchange(t, 0.123456789, true, http.MethodGet, "?ceilingUsd=0.5")
			},
			want: "200\napplication/json\n\n{\"spentUSD\":0.123456789,\"ceilingUSD\":0.5,\"shouldSkip\":false}\n",
		},
		{
			name: "budget POST",
			got:  func(t *testing.T) string { return budgetExchange(t, 0, true, http.MethodPost, "?ceilingUsd=5.00") },
			want: "405\ntext/plain; charset=utf-8\nnosniff\nsandbox-agent: review-cost-budget: method not allowed, want GET\n",
		},
		{
			name: "budget GET, no ceiling",
			got:  func(t *testing.T) string { return budgetExchange(t, 0, true, http.MethodGet, "") },
			want: malformedCeiling,
		},
		{
			name: "budget GET, NaN ceiling",
			got:  func(t *testing.T) string { return budgetExchange(t, 0, true, http.MethodGet, "?ceilingUsd=NaN") },
			want: malformedCeiling,
		},
		{
			name: "budget GET, +Inf ceiling",
			got:  func(t *testing.T) string { return budgetExchange(t, 0, true, http.MethodGet, "?ceilingUsd=%2BInf") },
			want: malformedCeiling,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.got(t); got != tc.want {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}
