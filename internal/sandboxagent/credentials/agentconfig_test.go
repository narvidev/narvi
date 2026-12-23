package credentials_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/sandboxagent/credentials"
)

func TestCPClient_FetchAgentConfig(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name            string
		status          int
		body            string
		wantGlobal      string
		wantEnvironment string
		wantStatusErr   int // 0 = no *DeliveryStatusError
		wantErr         bool
	}{
		{name: "both documents", status: http.StatusOK, body: `{"global":{"instructions":["g"]},"environment":{"instructions":["e"]}}`, wantGlobal: `{"instructions":["g"]}`, wantEnvironment: `{"instructions":["e"]}`},
		{name: "neither", status: http.StatusOK, body: `{}`},
		{name: "a handshake refusal", status: http.StatusForbidden, body: `{"error":"no usable agent config for this session"}`, wantStatusErr: http.StatusForbidden, wantErr: true},
		{name: "a server error", status: http.StatusInternalServerError, body: `secret-looking body`, wantStatusErr: http.StatusInternalServerError, wantErr: true},
		{name: "not JSON", status: http.StatusOK, body: `{`, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var gotMethod, gotPath, gotAuth, gotGen string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod, gotPath = r.Method, r.URL.Path
				gotAuth, gotGen = r.Header.Get("Authorization"), r.Header.Get("X-Sandbox-Gen")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			client, err := credentials.NewCPClient(wsEquivalent(server.URL), testFetchTimeout)
			if err != nil {
				t.Fatalf("NewCPClient() error = %v", err)
			}
			got, err := client.FetchAgentConfig(context.Background(), "sess-1", "sandbox-tok", 42)
			if gotMethod != http.MethodPost || gotPath != "/sessions/sess-1/agent-config" || gotAuth != "Bearer sandbox-tok" || gotGen != "42" {
				t.Errorf("request = %s %s, Authorization %q, X-Sandbox-Gen %q", gotMethod, gotPath, gotAuth, gotGen)
			}
			if (err != nil) != tc.wantErr {
				t.Fatalf("FetchAgentConfig() error = %v, want an error: %v", err, tc.wantErr)
			}
			var statusErr *credentials.DeliveryStatusError
			switch {
			case tc.wantStatusErr != 0 && (!errors.As(err, &statusErr) || statusErr.StatusCode != tc.wantStatusErr):
				t.Errorf("error = %v, want a *DeliveryStatusError with status %d", err, tc.wantStatusErr)
			case err != nil && strings.Contains(err.Error(), "secret-looking"):
				t.Errorf("error = %v holds the response body", err)
			}
			if string(got.Global) != tc.wantGlobal || string(got.Environment) != tc.wantEnvironment {
				t.Errorf("FetchAgentConfig() = {Global: %s, Environment: %s}, want {%s, %s}", got.Global, got.Environment, tc.wantGlobal, tc.wantEnvironment)
			}
		})
	}
}
