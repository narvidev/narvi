package wsbridge_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/coder/websocket"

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

// TestReady_AdvertisesModelsFile: a Bridge told its agent declares a
// prompt's models to pi advertises capabilities.modelsFile on its ready
// (technical plan §45.3); one never told omits the key, as an
// agent that predates it, or runs OpenCode, does.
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
					ModelsFile *bool `json:"modelsFile"`
				} `json:"capabilities"`
			}
			if err := json.Unmarshal(waitChan(t, ready, testWait), &r); err != nil {
				t.Fatalf("decode ready: %v", err)
			}
			got := r.Capabilities.ModelsFile
			switch {
			case advertise && (got == nil || !*got):
				t.Errorf("ready capabilities.modelsFile = %v, want true", got)
			case !advertise && got != nil:
				t.Errorf("ready capabilities.modelsFile = %v, want it absent", *got)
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
