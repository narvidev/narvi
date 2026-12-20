package controlplane

import (
	"testing"

	"github.com/narvidev/narvi/internal/adapters/outbound/llm"
	"github.com/narvidev/narvi/internal/platform"
)

// TestModelRouterRaterConfig: the model router's rater client (technical
// plan §50.4) runs on the deployment's key, makes one attempt per call and
// is bounded by ModelRouterRatingTimeout, so the timeout bounds the whole
// call and the decision's deadline holds.
func TestModelRouterRaterConfig(t *testing.T) {
	cfg := &platform.Config{AnthropicAPIKey: "deployment-key", Timeouts: platform.DefaultTimeouts()}
	got := modelRouterRaterConfig(cfg)
	if got.Provider != llm.ProviderAnthropic || got.APIKey != "deployment-key" || got.Timeout != cfg.Timeouts.ModelRouterRatingTimeout || !got.SingleAttempt {
		t.Fatalf("rater config = %+v, want the deployment's key, ModelRouterRatingTimeout and one attempt per call", got)
	}
}
