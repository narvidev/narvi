package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/sandboxagent/boot"
)

// TestFetchResolvedProviderCredentials_Retries runs the provider
// credentials' fetch against a delivery that fails first: a 5xx (the
// delivery's answer when it cannot record the credential it would serve)
// is retried until the credential comes, a terminal fence is not.
func TestFetchResolvedProviderCredentials_Retries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		first        int
		wantAttempts int32
		wantKey      bool
	}{
		{"a 500 is retried", http.StatusInternalServerError, 2, true},
		{"a 502 is retried", http.StatusBadGateway, 2, true},
		{"a 403 is not", http.StatusForbidden, 1, false},
		{"a 410 is not", http.StatusGone, 1, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if attempts.Add(1) == 1 {
					w.WriteHeader(tt.first)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"credentials": map[string]any{"anthropic": map[string]any{"type": "api", "key": "k"}}})
			}))
			defer server.Close()
			cfg := boot.Config{SessionConfig: &sessionconfig.SessionConfig{
				ControlPlaneWsUrl: wsEquivalentForTest(server.URL), SessionId: "sess-1", SandboxToken: "tok", Gen: 1,
			}}
			timeouts := testTimeouts()
			timeouts.ProviderCredentialFetchMaxAttempts = 3

			got, err := fetchResolvedProviderCredentials(context.Background(), cfg, timeouts)
			if n := attempts.Load(); n != tt.wantAttempts {
				t.Fatalf("the delivery saw %d attempts, want %d", n, tt.wantAttempts)
			}
			if tt.wantKey {
				if err != nil || got["anthropic"].Key == nil || *got["anthropic"].Key != "k" {
					t.Fatalf("fetchResolvedProviderCredentials = %v, %v; want the key", got, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("fetchResolvedProviderCredentials = %v, nil; want the terminal error", got)
			}
		})
	}
}

// TestFetchPiCredentials_Retries pins pi's turn on the same retried fetch:
// a first 500 still gives pi its key.
func TestFetchPiCredentials_Retries(t *testing.T) {
	t.Parallel()

	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"credentials": map[string]any{"anthropic": map[string]any{"type": "api", "key": "k"}}})
	}))
	defer server.Close()
	cfg := boot.Config{SessionConfig: &sessionconfig.SessionConfig{
		ControlPlaneWsUrl: wsEquivalentForTest(server.URL), SessionId: "sess-1", SandboxToken: "tok", Gen: 1,
	}}
	timeouts := testTimeouts()
	timeouts.ProviderCredentialFetchMaxAttempts = 3

	creds, err := fetchPiCredentials(context.Background(), cfg, timeouts)
	if err != nil || len(creds.APIKeys) != 1 || creds.APIKeys[0].Key != "k" {
		t.Fatalf("fetchPiCredentials = %+v, %v; want the anthropic key after one retry", creds, err)
	}
}
