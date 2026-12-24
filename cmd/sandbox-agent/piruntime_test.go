package main

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/adapters/outbound/opencode"
	"github.com/narvidev/narvi/internal/adapters/outbound/pi"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/boot"
	"github.com/narvidev/narvi/internal/sandboxagent/credentials"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
	"github.com/narvidev/narvi/piruntime"
)

var (
	_ runtimeAdapter = (*opencode.Adapter)(nil)
	_ runtimeAdapter = (*pi.Adapter)(nil)
)

// TestSessionRuntime: a document naming no runtime runs OpenCode, as every
// document an older control plane writes does; one naming pi runs pi.
func TestSessionRuntime(t *testing.T) {
	model := "anthropic/claude-haiku-4-5"
	for _, tc := range []struct {
		name string
		sc   *sessionconfig.SessionConfig
		want agentruntime.Name
	}{
		{"no session", nil, agentruntime.OpenCode},
		{"no agentRuntime", &sessionconfig.SessionConfig{}, agentruntime.OpenCode},
		{"opencode", &sessionconfig.SessionConfig{AgentRuntime: &sessionconfig.SessionConfigAgentRuntime{Name: sessionconfig.SessionConfigAgentRuntimeNameOpencode}}, agentruntime.OpenCode},
		{"pi", &sessionconfig.SessionConfig{AgentRuntime: &sessionconfig.SessionConfigAgentRuntime{Name: sessionconfig.SessionConfigAgentRuntimeNamePi, DefaultModel: &model}}, agentruntime.Pi},
	} {
		if got := sessionRuntime(tc.sc); got != tc.want {
			t.Errorf("%s: sessionRuntime = %s, want %s", tc.name, got, tc.want)
		}
	}
}

// TestSessionRuntime_UnknownNameRefusesBoot: the name is a closed enum, so
// an agent handed a runtime it does not know refuses to boot rather than
// run OpenCode in its place.
func TestSessionRuntime_UnknownNameRefusesBoot(t *testing.T) {
	doc := func(runtime string) string {
		return `{"sessionId":"6b1a4b1a-9b1a-4b1c-9e2e-6b1a9b1a4b1a","gen":1,"sandboxId":"sbx","sandboxToken":"t","bootMode":"fresh",` +
			`"controlPlaneWsUrl":"wss://cp.example.invalid/ws","repos":[{"name":"widgets","url":"https://github.com/acme/widgets.git","branch":null}],"correlationId":null` + runtime + `}`
	}
	t.Setenv("NARVI_BOOT_MODE", "fresh")
	t.Setenv(boot.SessionConfigEnvVar, doc(`,"agentRuntime":{"name":"pi","defaultModel":"anthropic/claude-haiku-4-5"}`))
	cfg, err := boot.Load()
	if err != nil || sessionRuntime(cfg.SessionConfig) != agentruntime.Pi {
		t.Fatalf("a pi document: %v, %+v", err, cfg.SessionConfig)
	}
	t.Setenv(boot.SessionConfigEnvVar, doc(`,"agentRuntime":{"name":"another-runtime"}`))
	if _, err := boot.Load(); err == nil {
		t.Error("boot.Load accepted a runtime this agent does not know")
	}
}

// TestPiDefaultModel: a pi session needs a default model pi's catalogue
// lists.
func TestPiDefaultModel(t *testing.T) {
	with := func(model *string) *sessionconfig.SessionConfig {
		return &sessionconfig.SessionConfig{AgentRuntime: &sessionconfig.SessionConfigAgentRuntime{Name: sessionconfig.SessionConfigAgentRuntimeNamePi, DefaultModel: model}}
	}
	s := func(v string) *string { return &v }
	for _, tc := range []struct {
		name string
		sc   *sessionconfig.SessionConfig
		want string
	}{
		{"listed", with(s("anthropic/claude-haiku-4-5")), ""},
		{"absent", with(nil), "required"},
		{"empty", with(s("")), "required"},
		{"not provider/model", with(s("claude-haiku-4-5")), "not provider/model"},
		{"not in the catalogue", with(s("anthropic/claude-from-elsewhere")), "not in pi's generated catalogue"},
	} {
		got, err := piDefaultModel(tc.sc)
		switch {
		case tc.want == "" && (err != nil || got != *tc.sc.AgentRuntime.DefaultModel):
			t.Errorf("%s: %q, %v", tc.name, got, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want an error naming %q", tc.name, err, tc.want)
		}
	}
}

// TestPiCredentials: pi gets one API key per provider it has a variable
// for (piruntime's one key table, an opened provider's among them),
// sorted, and the ChatGPT link, openai's OAuth credential, as its access
// token and expiry; a provider pi takes no key for (one the decision of
// 2026-12-18 leaves out), a key holding a NUL or a line break (pi's whole
// environment would be refused), another provider's OAuth credential, or a link
// without its token or a positive expiry (which would fail every pi turn
// of the sandbox), never.
func TestPiCredentials(t *testing.T) {
	str := func(v string) *string { return &v }
	expires, zero, negative := int64(1767225600000), int64(0), int64(-1)
	keys := map[string]credentials.AuthValue{
		"google":         {Type: "api", Key: str("g-key")},
		"anthropic":      {Type: "api", Key: str("sk-ant")},
		"mistral":        {Type: "api", Key: str("m-key")},
		"amazon-bedrock": {Type: "api", Key: str("b-key")},
		"moonshotai-cn":  {Type: "api", Key: str("mc-key")},
		"empty":          {Type: "api", Key: str("")},
		"groq":           {Type: "api", Key: str("")},
		// Stored before the control plane refused them: each leaves its
		// own provider out, never the others.
		"huggingface": {Type: "api", Key: str("hf_x\n")},
		"xai":         {Type: "api", Key: str("x\ry")},
		"together":    {Type: "api", Key: str("t\x00")},
	}
	wantKeys := []piruntime.APIKey{{Provider: "anthropic", Key: "sk-ant"}, {Provider: "google", Key: "g-key"}, {Provider: "mistral", Key: "m-key"}}
	tests := []struct {
		name  string
		oauth map[string]credentials.AuthValue
		want  *piruntime.ChatGPTToken
	}{
		{name: "the ChatGPT link", oauth: map[string]credentials.AuthValue{"openai": {Type: "oauth", Access: str("access"), Expires: &expires, AccountID: str("acct")}},
			want: &piruntime.ChatGPTToken{Access: "access", Expires: expires}},
		{name: "no link", oauth: nil},
		{name: "another provider's OAuth credential", oauth: map[string]credentials.AuthValue{"xai": {Type: "oauth", Access: str("access"), Expires: &expires}}},
		{name: "a link without its access token", oauth: map[string]credentials.AuthValue{"openai": {Type: "oauth", Expires: &expires}}},
		{name: "a link with an empty access token", oauth: map[string]credentials.AuthValue{"openai": {Type: "oauth", Access: str(""), Expires: &expires}}},
		{name: "a link without its expiry", oauth: map[string]credentials.AuthValue{"openai": {Type: "oauth", Access: str("access")}}},
		{name: "a link with a zero expiry", oauth: map[string]credentials.AuthValue{"openai": {Type: "oauth", Access: str("access"), Expires: &zero}}},
		{name: "a link with a negative expiry", oauth: map[string]credentials.AuthValue{"openai": {Type: "oauth", Access: str("access"), Expires: &negative}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resolved := maps.Clone(keys)
			maps.Copy(resolved, tc.oauth)
			got := piCredentials(resolved)
			if !slices.Equal(got.APIKeys, wantKeys) {
				t.Errorf("APIKeys = %+v, want %+v", got.APIKeys, wantKeys)
			}
			if _, err := piruntime.Env(piruntime.Environment{Home: "/h", TmpDir: "/t", CommandEnvPath: "/e", APIKeys: got.APIKeys}); err != nil {
				t.Errorf("pi cannot start on these keys: %v", err)
			}
			switch {
			case tc.want == nil && got.ChatGPT != nil:
				t.Errorf("ChatGPT = %+v, want none", *got.ChatGPT)
			case tc.want != nil && (got.ChatGPT == nil || *got.ChatGPT != *tc.want):
				t.Errorf("ChatGPT = %v, want %+v", got.ChatGPT, *tc.want)
			}
		})
	}
}

// TestPiInstructions: Narvi's header, then the manifest, which pi reads
// nowhere else; a placeholder until the boot rendered it.
func TestPiInstructions(t *testing.T) {
	got := string(piInstructions("| Repo | Role |\n", nil))
	if !strings.HasPrefix(got, piInstructionsHeader) || !strings.HasSuffix(got, "| Repo | Role |\n") {
		t.Errorf("piInstructions = %q", got)
	}
	if early := string(piInstructions("", nil)); !strings.Contains(early, "still being prepared") {
		t.Errorf("piInstructions before the manifest = %q", early)
	}
	if !strings.Contains(piInstructionsHeader, "stopped") {
		t.Error("the instructions do not say a mode change stops what the previous process left running")
	}
}

// TestPiInstructions_Configured: the agent configuration's instructions
// follow the manifest, under their own heading, in order, one paragraph
// each whatever line breaks an instruction ends with; none leaves the text
// as it was.
func TestPiInstructions_Configured(t *testing.T) {
	got := string(piInstructions("| Repo | Role |\n", []string{"Run make test before a commit.\n\n", "Answer in English."}))
	want := piInstructionsHeader + "| Repo | Role |\n\n" + piConfiguredInstructionsHeader + "Run make test before a commit.\n\nAnswer in English.\n"
	if got != want {
		t.Errorf("piInstructions =\n%q\nwant\n%q", got, want)
	}
	if early := string(piInstructions("", []string{"Be brief."})); !strings.Contains(early, "still being prepared") || !strings.HasSuffix(early, piConfiguredInstructionsHeader+"Be brief.\n") {
		t.Errorf("piInstructions before the manifest = %q", early)
	}
	if none := string(piInstructions("m\n", []string{})); strings.Contains(none, piConfiguredInstructionsHeader) {
		t.Errorf("piInstructions with no configured instruction = %q", none)
	}
}

// TestPiRuntimeConfig_CapabilityRestricted: a pi session's adapter is
// restricted exactly when its session document says so. That field alone
// runs a dispatched sentinel fix in --narvi-mode sentinel_fix (technical
// plan §17.2): the adapter's capability check and its mode both read it,
// so neither backstops a config that drops it.
func TestPiRuntimeConfig_CapabilityRestricted(t *testing.T) {
	for _, tc := range []struct {
		name       string
		restricted bool
	}{
		{"a sentinel fix's session", true},
		{"any other session", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := boot.Config{WorkspaceDir: "/workspace", SessionConfig: &sessionconfig.SessionConfig{CapabilityRestricted: tc.restricted}}
			got := piRuntimeConfig(supervisor.New(), cfg, platform.DefaultTimeouts(), nil, piInstall{}, "anthropic/claude-haiku-4-5")
			if got.CapabilityRestricted != tc.restricted {
				t.Errorf("pi.Config.CapabilityRestricted = %v, want %v", got.CapabilityRestricted, tc.restricted)
			}
		})
	}
}

// TestDeclaresModelsFile: pi's adapter declares a prompt's models through
// its models file, so a sandbox agent running it advertises
// capabilities.modelsFile on every ready (technical plan §45.3);
// OpenCode's does not, and no adapter is none.
func TestDeclaresModelsFile(t *testing.T) {
	timeouts := platform.DefaultTimeouts()
	piAdapter := pi.New(piRuntimeConfig(supervisor.New(), boot.Config{WorkspaceDir: "/workspace", SessionConfig: &sessionconfig.SessionConfig{}},
		timeouts, nil, piInstall{}, "anthropic/claude-haiku-4-5"))
	t.Cleanup(piAdapter.Close)
	ocAdapter := opencode.New("http://127.0.0.1:1", timeouts.SSEInactivityTimeout, timeouts.OpenCodeSSEReconnectInterval,
		timeouts.OpenCodeRequestTimeout, timeouts.OpenCodeSummarizeTimeout, timeouts.OpenCodeTransientRetryBackoff, "1.0.0", "sbx", false)
	t.Cleanup(ocAdapter.Close)
	for _, tc := range []struct {
		name    string
		adapter runtimeAdapter
		want    bool
	}{
		{"pi", piAdapter, true},
		{"opencode", ocAdapter, false},
		{"none", nil, false},
	} {
		if got := declaresModelsFile(tc.adapter); got != tc.want {
			t.Errorf("declaresModelsFile(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
}
