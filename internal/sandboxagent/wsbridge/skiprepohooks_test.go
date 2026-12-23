package wsbridge_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/coder/websocket"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/domain/addedmodel"
	"github.com/narvidev/narvi/internal/sandboxagent/wsbridge"
)

// readySkipRepoHooks decodes capabilities.skipRepoHooks from a ready
// frame: nil when the key is absent.
func readySkipRepoHooks(t *testing.T, ready []byte) *bool {
	t.Helper()
	var r struct {
		Type         string `json:"type"`
		Capabilities *struct {
			SkipRepoHooks *bool `json:"skipRepoHooks"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(ready, &r); err != nil || r.Type != "ready" {
		t.Fatalf("first frame %s is not a ready: %v", ready, err)
	}
	if r.Capabilities == nil {
		return nil
	}
	return r.Capabilities.SkipRepoHooks
}

// TestReady_AdvertisesSkipRepoHooksOnlyWhenTold: a Bridge told its agent
// honours SESSION_CONFIG's skipRepoHooks advertises it on its ready
// (technical plan §6.4, §27.1); one never told does not, as an agent that
// predates the key does not.
func TestReady_AdvertisesSkipRepoHooksOnlyWhenTold(t *testing.T) {
	t.Parallel()
	for _, advertise := range []bool{true, false} {
		t.Run(map[bool]string{true: "told", false: "never told"}[advertise], func(t *testing.T) {
			t.Parallel()
			ready := make(chan []byte, 1)
			script := func(conn *websocket.Conn) {
				frame, err := serverRead(conn, testWait)
				if err != nil {
					t.Errorf("read ready: %v", err)
					return
				}
				ready <- frame
				absorbForever(conn)
			}
			server := httptest.NewServer(&stepServer{steps: []func(*websocket.Conn){script}})
			t.Cleanup(server.Close)

			bridge := wsbridge.New(testSessionConfig(server.URL), "sbx-1", "test-agent-version", "test-image-digest", &spyHandler{},
				testDialTimeout, testLongHeartbeat, testMinBackoff, testMaxBackoff)
			if advertise {
				bridge.AdvertiseSkipRepoHooks()
			}
			ctx, cancel := context.WithCancel(context.Background())
			wait := runInBackground(ctx, bridge)

			got := readySkipRepoHooks(t, waitChan(t, ready, testWait))
			switch {
			case advertise && (got == nil || !*got):
				t.Errorf("ready capabilities.skipRepoHooks = %v, want true", got)
			case !advertise && got != nil:
				t.Errorf("ready capabilities.skipRepoHooks = %v, want it absent", *got)
			}
			cancel()
			if err := wait(); err != nil {
				t.Errorf("Run() error = %v, want nil after ctx cancellation", err)
			}
		})
	}
}

// TestReady_AdvertisesControlPlanePushOnlyWhenTold: a Bridge told its
// agent pushes through the control plane advertises it on its ready
// (technical plan §30.4); one never told does not.
func TestReady_AdvertisesControlPlanePushOnlyWhenTold(t *testing.T) {
	t.Parallel()
	for _, advertise := range []bool{true, false} {
		t.Run(map[bool]string{true: "told", false: "never told"}[advertise], func(t *testing.T) {
			t.Parallel()
			ready := make(chan []byte, 1)
			script := func(conn *websocket.Conn) {
				frame, err := serverRead(conn, testWait)
				if err != nil {
					t.Errorf("read ready: %v", err)
					return
				}
				ready <- frame
				absorbForever(conn)
			}
			server := httptest.NewServer(&stepServer{steps: []func(*websocket.Conn){script}})
			t.Cleanup(server.Close)

			bridge := wsbridge.New(testSessionConfig(server.URL), "sbx-1", "test-agent-version", "test-image-digest", &spyHandler{},
				testDialTimeout, testLongHeartbeat, testMinBackoff, testMaxBackoff)
			if advertise {
				bridge.AdvertiseControlPlanePush()
			}
			ctx, cancel := context.WithCancel(context.Background())
			wait := runInBackground(ctx, bridge)

			var r struct {
				Capabilities struct {
					ControlPlanePush *bool `json:"controlPlanePush"`
				} `json:"capabilities"`
			}
			if err := json.Unmarshal(waitChan(t, ready, testWait), &r); err != nil {
				t.Fatalf("decode ready: %v", err)
			}
			got := r.Capabilities.ControlPlanePush
			switch {
			case advertise && (got == nil || !*got):
				t.Errorf("ready capabilities.controlPlanePush = %v, want true", got)
			case !advertise && got != nil:
				t.Errorf("ready capabilities.controlPlanePush = %v, want it absent", *got)
			}
			cancel()
			if err := wait(); err != nil {
				t.Errorf("Run() error = %v, want nil after ctx cancellation", err)
			}
		})
	}
}

// TestModelsFileOpened_ReadsEveryProvider: what capabilities.
// modelsFileOpened advertises is true of this build: it decodes a prompt
// declaring a model of every provider a row may name, under an id with a
// slash and a capital.
func TestModelsFileOpened_ReadsEveryProvider(t *testing.T) {
	t.Parallel()
	for _, provider := range addedmodel.Providers() {
		raw := fmt.Sprintf(`{"type":"prompt","messageId":"m","sessionId":"7b6d0a53-0000-4000-8000-000000000001","gen":1,"text":"t","model":null,"effort":null,"scmName":"n","scmEmail":"n@example.com",
			"models":[{"provider":%q,"id":"some-maker/Large-1","name":"Large","efforts":["low"],"defaultLevel":"low","contextWindow":200000,"cost":{"input":1,"output":1,"cacheRead":0,"cacheWrite":0}}]}`, provider)
		var p sandboxws.Prompt
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Errorf("a prompt declaring a model of %s does not decode: %v", provider, err)
			continue
		}
		if len(p.Models) != 1 || string(p.Models[0].Provider) != provider || p.Models[0].Id != "some-maker/Large-1" {
			t.Errorf("prompt declares %+v, want %s's model", p.Models, provider)
		}
	}
}

// TestReady_AdvertisesModelsFile: a Bridge told its agent declares a
// prompt's models to pi advertises capabilities.modelsFile and
// modelsFileOpened on its ready (technical plan §45.3); one never told
// omits both keys, as an agent that predates them, or runs OpenCode, does.
func TestReady_AdvertisesModelsFile(t *testing.T) {
	t.Parallel()
	for _, advertise := range []bool{true, false} {
		t.Run(map[bool]string{true: "told", false: "never told"}[advertise], func(t *testing.T) {
			t.Parallel()
			ready := make(chan []byte, 1)
			script := func(conn *websocket.Conn) {
				frame, err := serverRead(conn, testWait)
				if err != nil {
					t.Errorf("read ready: %v", err)
					return
				}
				ready <- frame
				absorbForever(conn)
			}
			server := httptest.NewServer(&stepServer{steps: []func(*websocket.Conn){script}})
			t.Cleanup(server.Close)

			bridge := wsbridge.New(testSessionConfig(server.URL), "sbx-1", "test-agent-version", "test-image-digest", &spyHandler{},
				testDialTimeout, testLongHeartbeat, testMinBackoff, testMaxBackoff)
			if advertise {
				bridge.AdvertiseModelsFile()
			}
			ctx, cancel := context.WithCancel(context.Background())
			wait := runInBackground(ctx, bridge)

			var r struct {
				Capabilities struct {
					ModelsFile       *bool `json:"modelsFile"`
					ModelsFileOpened *bool `json:"modelsFileOpened"`
				} `json:"capabilities"`
			}
			if err := json.Unmarshal(waitChan(t, ready, testWait), &r); err != nil {
				t.Fatalf("decode ready: %v", err)
			}
			for key, got := range map[string]*bool{"modelsFile": r.Capabilities.ModelsFile, "modelsFileOpened": r.Capabilities.ModelsFileOpened} {
				switch {
				case advertise && (got == nil || !*got):
					t.Errorf("ready capabilities.%s = %v, want true", key, got)
				case !advertise && got != nil:
					t.Errorf("ready capabilities.%s = %v, want it absent", key, *got)
				}
			}
			cancel()
			if err := wait(); err != nil {
				t.Errorf("Run() error = %v, want nil after ctx cancellation", err)
			}
		})
	}
}

// TestReady_StatesTheRuntimeName: a Bridge told the runtime its agent
// built an adapter for states it on every ready (technical plan §45.3);
// one never told omits the key, as an agent that predates it does.
func TestReady_StatesTheRuntimeName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"pi", "opencode", ""} {
		t.Run("name "+name, func(t *testing.T) {
			t.Parallel()
			ready := make(chan []byte, 1)
			script := func(conn *websocket.Conn) {
				frame, err := serverRead(conn, testWait)
				if err != nil {
					t.Errorf("read ready: %v", err)
					return
				}
				ready <- frame
				absorbForever(conn)
			}
			server := httptest.NewServer(&stepServer{steps: []func(*websocket.Conn){script}})
			t.Cleanup(server.Close)

			bridge := wsbridge.New(testSessionConfig(server.URL), "sbx-1", "test-agent-version", "test-image-digest", &spyHandler{},
				testDialTimeout, testLongHeartbeat, testMinBackoff, testMaxBackoff)
			if name != "" {
				bridge.AdvertiseRuntimeName(name)
			}
			ctx, cancel := context.WithCancel(context.Background())
			wait := runInBackground(ctx, bridge)

			var r struct {
				RuntimeName *string `json:"runtimeName"`
			}
			if err := json.Unmarshal(waitChan(t, ready, testWait), &r); err != nil {
				t.Fatalf("decode ready: %v", err)
			}
			switch {
			case name != "" && (r.RuntimeName == nil || *r.RuntimeName != name):
				t.Errorf("ready runtimeName = %v, want %q", r.RuntimeName, name)
			case name == "" && r.RuntimeName != nil:
				t.Errorf("ready runtimeName = %q, want it absent", *r.RuntimeName)
			}
			cancel()
			if err := wait(); err != nil {
				t.Errorf("Run() error = %v, want nil after ctx cancellation", err)
			}
		})
	}
}
