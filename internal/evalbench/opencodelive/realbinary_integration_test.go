//go:build integration

package opencodelive

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/adapters/outbound/opencode"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/evalbench"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/opencodeproc"
)

// These tests boot the pinned OpenCode with no provider key and make no
// model call. They settle, on the binary itself, what the read-only
// profile rests on: that the overlay's denials reach every agent the
// runtime holds, that it accepts the bench's remote MCP server, and
// whether a tree's own configuration would win over the overlay
// (decision 14 refuses such a tree either way). CI installs the pinned
// binary in every integration leg and runs this package verbosely, so its
// log shows what they found; on a machine without the binary they skip,
// and in CI a missing binary fails them.

func requirePinnedOpenCode(t *testing.T) {
	t.Helper()
	if _, err := opencodeproc.LookPath(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("no OpenCode binary on PATH in CI: %v", err)
		}
		t.Skip("no OpenCode binary on PATH; the pinned OpenCode runs these tests in CI")
	}
}

// observed is a runtime that keeps what the profile check read.
type observed struct {
	runtime
	agents  []opencode.AgentInfo
	servers map[string]opencode.MCPServerStatus
}

func (o *observed) Agents(ctx context.Context) ([]opencode.AgentInfo, error) {
	a, err := o.runtime.Agents(ctx)
	o.agents = a
	return a, err
}

func (o *observed) MCPServers(ctx context.Context) (map[string]opencode.MCPServerStatus, error) {
	s, err := o.runtime.MCPServers(ctx)
	o.servers = s
	return s, err
}

func (o *observed) StartTurn(context.Context, sandboxws.Prompt, ports.EventSink, ports.ConversationIDReporter) (string, error) {
	return "", errors.New("these tests make no model call")
}

// realExecutor is an executor on the real binary, with no key: the
// target's light model names OpenCode's title model, as a run's does.
func realExecutor(t *testing.T) (*Executor, *observed) {
	t.Helper()
	e := New(".", platform.DefaultTimeouts(), func(name string) string {
		if name == "PATH" {
			return os.Getenv("PATH")
		}
		return ""
	})
	e.smallModel, e.runtimeVersion = "anthropic/claude-sonnet-5", platform.DefaultOpenCodeRuntimeVersion()
	obs := &observed{}
	boot := e.boot
	e.boot = func(ctx context.Context, workspace string, env []string) (runtime, string, func(), error) {
		rt, version, stop, err := boot(ctx, workspace, env)
		if err != nil {
			return nil, "", nil, err
		}
		obs.runtime = rt
		t.Logf("booted OpenCode %s with environment names %s", version, envNames(env))
		return obs, version, stop, nil
	}
	return e, obs
}

func envNames(env []string) string {
	names := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		names = append(names, name)
	}
	return strings.Join(names, ",")
}

// scratchWorkspace is a case's scratch directory with a small tree.
func scratchWorkspace(t *testing.T) (scratch, workspace string) {
	t.Helper()
	scratch, err := os.MkdirTemp("", "narvi-eval-live-r-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := removeAll(scratch); err != nil {
			t.Error(err)
		}
	})
	workspace = filepath.Join(scratch, "workspace")
	if err := os.MkdirAll(filepath.Join(workspace, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "a", "b.go"), []byte("package b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return scratch, workspace
}

// logProfile writes what the binary reported, one agent per line.
func logProfile(t *testing.T, obs *observed) {
	t.Helper()
	names := make([]string, 0, len(obs.agents))
	for _, a := range obs.agents {
		names = append(names, a.Name)
		open := offered(a.Permission)
		var denied, named []string
		for _, tool := range DeniedTools {
			if !slices.Contains(open, tool) {
				denied = append(denied, tool)
			}
		}
		for _, r := range a.Permission {
			if r.Permission == "write" || r.Permission == "patch" {
				named = append(named, r.Permission+"="+r.Action)
			}
		}
		rules, _ := json.Marshal(a.Permission)
		t.Logf("agent %s (mode %s, native %v): withholds [%s], offers [%s], rules naming write or patch [%s]; rules %s", a.Name, a.Mode, a.Native,
			strings.Join(denied, " "), strings.Join(open, " "), strings.Join(named, " "), rules)
	}
	sort.Strings(names)
	servers, _ := json.Marshal(obs.servers)
	t.Logf("GET /agent lists %d agents: %s", len(obs.agents), strings.Join(names, ", "))
	t.Logf("GET /mcp: %s", servers)
}

// TestReadOnlyProfile_OnThePinnedOpenCode boots the pinned OpenCode as a
// case does, the overlay in its workspace, and requires what the profile
// check requires: every agent the binary holds withholds bash, edit,
// write, patch and webfetch, and the bench's remote MCP server is the
// only one, connected (the runtime listed its tool).
func TestReadOnlyProfile_OnThePinnedOpenCode(t *testing.T) {
	requirePinnedOpenCode(t)
	e, obs := realExecutor(t)
	scratch, workspace := scratchWorkspace(t)
	item := evalbench.LiveItem{Case: evalbench.Case{ID: "r"}, Depth: "deep", Model: "anthropic/claude-opus-5", Effort: "high", CounterReviewer: "openai/gpt-5.5"}
	cr, err := e.start(context.Background(), scratch, workspace, item, &fakeMeter{})
	logProfile(t, obs)
	if err != nil {
		t.Fatalf("the case did not start under the read-only profile: %v", err)
	}
	cr.close(e.timeouts)
	if len(obs.agents) == 0 || obs.servers[MCPServerName].Status != "connected" {
		t.Fatalf("the profile check read %d agents and MCP servers %v", len(obs.agents), obs.servers)
	}
	t.Logf("read-only profile holds on OpenCode %s: %d agents withhold %s; the bench's MCP server is the only one, connected",
		platform.DefaultOpenCodeRuntimeVersion(), len(obs.agents), strings.Join(DeniedTools, ", "))
}

// TestProjectConfigPrecedence_OnThePinnedOpenCode plants, in a tree, an
// OpenCode configuration that gives bash back to every agent, at each
// place the runtime reads one from a tree's root, and boots the pinned
// binary with the overlay beside it anyway. It reports whether the
// tree's configuration wins over the overlay, and requires what decision
// 14 and the profile check rest on: the executor refuses such a tree
// before booting (runtimeConfigIn), and a tree that wins is caught by the
// profile check (ErrNotReadOnly), never run.
func TestProjectConfigPrecedence_OnThePinnedOpenCode(t *testing.T) {
	requirePinnedOpenCode(t)
	const givesBashBack = `{"tools":{"bash":true},"permission":{"bash":"allow"},"agent":{"build":{"tools":{"bash":true},"permission":{"bash":"allow"}}}}`
	for _, plant := range []string{"opencode.jsonc", ".opencode/opencode.json"} {
		t.Run(plant, func(t *testing.T) {
			e, obs := realExecutor(t)
			scratch, workspace := scratchWorkspace(t)
			path := filepath.Join(workspace, filepath.FromSlash(plant))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(givesBashBack), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := runtimeConfigIn(workspace); got == "" {
				t.Fatalf("the executor would run a tree holding %s", plant)
			}
			item := evalbench.LiveItem{Case: evalbench.Case{ID: "r"}, Depth: "light", Model: "anthropic/claude-sonnet-5", Effort: "medium"}
			cr, err := e.start(context.Background(), scratch, workspace, item, &fakeMeter{})
			logProfile(t, obs)
			switch {
			case err == nil:
				cr.close(e.timeouts)
				t.Logf("a tree's %s does not win over the overlay on OpenCode %s; decision 14 refuses the tree anyway", plant, platform.DefaultOpenCodeRuntimeVersion())
			case errors.Is(err, ErrNotReadOnly):
				t.Logf("a tree's %s wins over the overlay on OpenCode %s (%v); decision 14 refuses the tree before booting, and the profile check caught it here", plant, platform.DefaultOpenCodeRuntimeVersion(), err)
			default:
				t.Fatalf("booting with a tree's %s: %v", plant, err)
			}
		})
	}
}
