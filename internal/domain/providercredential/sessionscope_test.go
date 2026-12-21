package providercredential

import (
	"strings"
	"testing"
)

// TestUserScopeTarget pins the one rule over every kind of session the
// control plane creates. The integration agreement test
// (httpapi's TestProviderCredentialResolution_SitesAgree) runs the same
// kinds through both callers on real Postgres.
func TestUserScopeTarget(t *testing.T) {
	const creator = "0b7e2f64-8d7a-4b8e-9d5f-3a1c2e4f5a6b"
	tests := []struct {
		name     string
		origin   SessionOrigin
		wantUser string
		wantOK   bool
	}{
		{"web session its owner created", SessionOrigin{CreatedBy: creator}, creator, true},
		{"multiplayer session resolves its creator's link", SessionOrigin{CreatedBy: creator}, creator, true},
		{"review session", SessionOrigin{CreatedBy: creator, PullRequestReview: true}, "", false},
		{"review session with no linked requester", SessionOrigin{PullRequestReview: true}, "", false},
		{"automation session", SessionOrigin{}, "", false},
		{"child session with a creator", SessionOrigin{CreatedBy: creator, Child: true}, "", false},
		{"child session with no creator", SessionOrigin{Child: true}, "", false},
		{"child of a review session that is itself a review session", SessionOrigin{CreatedBy: creator, Child: true, PullRequestReview: true}, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotUser, gotOK := UserScopeTarget(tc.origin)
			if gotUser != tc.wantUser || gotOK != tc.wantOK {
				t.Errorf("UserScopeTarget(%+v) = (%q, %v), want (%q, %v)", tc.origin, gotUser, gotOK, tc.wantUser, tc.wantOK)
			}
		})
	}
}

func TestModelProvider(t *testing.T) {
	tests := []struct {
		name   string
		model  string
		want   Provider
		wantOK bool
	}{
		{"openai", "openai/gpt-5.4", ProviderOpenAI, true},
		{"anthropic", "anthropic/claude-opus-4-5", ProviderAnthropic, true},
		{"google", "google/gemini-3-pro", ProviderGoogle, true},
		{"case and space", "  OpenAI/gpt-5.4 ", ProviderOpenAI, true},
		{"no slash", "gpt-5.4", "", false},
		{"empty", "", "", false},
		{"provider with no stored credentials", "opencode/free-model", "", false},
		{"blank provider", "/gpt-5.4", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ModelProvider(tc.model)
			if got != tc.want || ok != tc.wantOK {
				t.Errorf("ModelProvider(%q) = (%q, %v), want (%q, %v)", tc.model, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestPersonalLinkOnly(t *testing.T) {
	openai := map[Provider]bool{ProviderOpenAI: true}
	anthropic := map[Provider]bool{ProviderAnthropic: true}
	tests := []struct {
		name       string
		provider   Provider
		resolvable map[Provider]bool
		personal   map[Provider]bool
		wantRefuse bool
	}{
		{"only the creator's link carries the provider", ProviderOpenAI, anthropic, openai, true},
		{"nothing resolves and the link carries it", ProviderOpenAI, nil, openai, true},
		{"the deployment carries it too", ProviderOpenAI, openai, openai, false},
		{"no link carries it either", ProviderOpenAI, anthropic, nil, false},
		{"the link carries another provider", ProviderAnthropic, anthropic, openai, false},
		{"a model running on no stored provider", "", nil, openai, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := PersonalLinkOnly(tc.provider, tc.resolvable, tc.personal); got != tc.wantRefuse {
				t.Errorf("PersonalLinkOnly(%q) = %v, want %v", tc.provider, got, tc.wantRefuse)
			}
		})
	}
}

// TestPersonalLinkOnlyMessage: the refusal's name first, the model and the
// link named, and a deployment credential offered only when one would let
// the model run.
func TestPersonalLinkOnlyMessage(t *testing.T) {
	tests := []struct {
		name     string
		model    string
		linkOnly bool
		want     []string
		never    string
	}{
		{"a deployment credential would run it", "openai/gpt-5.4", false, []string{"openai/gpt-5.4", "openai link", "deployment credential for openai"}, "choose another model."},
		{"it runs on the link alone", "openai-codex/gpt-5.4", true, []string{"openai-codex/gpt-5.4", "openai link", "choose another model."}, "deployment credential"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			msg := PersonalLinkOnlyMessage(tc.model, ProviderOpenAI, tc.linkOnly)
			if !strings.HasPrefix(msg, string(RefusalPersonalLinkOnly)+": ") {
				t.Errorf("message = %q, want it to start with %q", msg, string(RefusalPersonalLinkOnly)+": ")
			}
			for _, want := range tc.want {
				if !strings.Contains(msg, want) {
					t.Errorf("message = %q, want it to contain %q", msg, want)
				}
			}
			if strings.Contains(msg, tc.never) {
				t.Errorf("message = %q, want it never to contain %q", msg, tc.never)
			}
		})
	}
}
