//go:build integration

package pi

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/narvidev/narvi/contracts"
	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
	"github.com/narvidev/narvi/piruntime"
)

// The real-binary tests run the pinned pi (pitest.RealLayout) through this
// adapter, every model call going to pitest's loopback fake, named by a
// test-only models.json each slot's agent directory holds. No test
// reaches a real provider.

// TestMain lets this package's test binary run pi's reaper, and serve as
// an MCP server over stdio (mcp_integration_test.go).
func TestMain(m *testing.M) {
	piproc.RunReaperIfRequested(os.Args)
	runStdioMCPIfRequested(os.Args)
	os.Exit(m.Run())
}

// testSessionID is Narvi's session id every test turn carries.
const testSessionID = "6b1a4b1a-9b1a-4b1c-9e2e-6b1a9b1a4b1a"

// rig is one adapter over the installed pi and a fake provider.
type rig struct {
	t       *testing.T
	fake    *pitest.Anthropic
	root    string
	work    string
	home    string
	cfg     Config
	adapter *Adapter

	credsMu sync.Mutex
	creds   piruntime.Credentials
}

// rigOption edits a rig's config before its adapter is built.
type rigOption func(*Config)

func newRig(t *testing.T, respond func(n int, req pitest.Request) []map[string]any, opts ...rigOption) *rig {
	t.Helper()
	return newRigWithModels(t, respond, nil, opts...)
}

// newRigWithModels is newRig with extra merged into the fake's anthropic
// provider in models.json.
func newRigWithModels(t *testing.T, respond func(n int, req pitest.Request) []map[string]any, extra map[string]any, opts ...rigOption) *rig {
	t.Helper()
	layout := pitest.RealLayout(t)
	pin := pitest.RealPin(t, layout)
	fake := pitest.NewAnthropic(t, respond)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, fake: fake, root: root, work: filepath.Join(root, "workspace"), home: filepath.Join(root, "home")}
	run := filepath.Join(root, "run")
	for _, d := range []string{run, r.work, r.home, filepath.Join(root, "tools")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	own := piproc.Ownership{RootUID: os.Getuid(), RuntimeUID: os.Getuid(), RuntimeGID: os.Getgid()}
	instructions, commandEnv := filepath.Join(run, "instructions.md"), filepath.Join(run, "command-env.sh")
	if err := piproc.WriteInstructions(instructions, []byte("Narvi's instructions for the adapter tests.\n"), own); err != nil {
		t.Fatal(err)
	}
	if err := piproc.WriteCommandEnv(commandEnv, r.home, nil, own); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(piproc.SetTestAgentFiles(map[string]string{"models.json": fake.ModelsJSON(extra)}))
	t.Cleanup(func() {
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o755)
			}
			return nil
		})
	})
	r.creds = piruntime.Credentials{APIKeys: []piruntime.APIKey{{Provider: piruntime.ProviderAnthropic, Key: "sk-ant-rig"}}}
	r.cfg = Config{
		Supervisor:       supervisor.New(),
		Layout:           layout,
		Pin:              pin,
		Slots:            piproc.NewSlots(filepath.Join(run, "proc")),
		ToolsDir:         filepath.Join(root, "tools"),
		WorkDir:          r.work,
		SessionDir:       filepath.Join(r.home, "pi-sessions"),
		InstructionsPath: instructions,
		CommandEnvPath:   commandEnv,
		Ownership:        own,
		Timeouts:         piproc.TimeoutsFrom(platform.DefaultTimeouts()),
		DefaultModel:     "anthropic/" + pitest.RealModel,
		SandboxID:        "sbx-rig",
		Credentials: func(context.Context) (piruntime.Credentials, error) {
			r.credsMu.Lock()
			defer r.credsMu.Unlock()
			return r.creds, nil
		},
	}
	for _, opt := range opts {
		opt(&r.cfg)
	}
	r.adapter = New(r.cfg)
	t.Cleanup(r.adapter.Close)
	return r
}

// setKeys changes the keys the next turn fetches.
func (r *rig) setKeys(keys ...piruntime.APIKey) {
	r.credsMu.Lock()
	defer r.credsMu.Unlock()
	r.creds.APIKeys = keys
}

// setChatGPT changes the ChatGPT link's token the next turn fetches.
func (r *rig) setChatGPT(token *piruntime.ChatGPTToken) {
	r.credsMu.Lock()
	defer r.credsMu.Unlock()
	r.creds.ChatGPT = token
}

// turnResult is one turn's events, in order, and its conversation id.
type turnResult struct {
	events         []any
	conversationID string
	err            error
}

// prompt is a turn's command: text on conversation (nil for a fresh one).
func prompt(text string, conversation *string) sandboxws.Prompt {
	return sandboxws.Prompt{
		Type: "prompt", MessageId: "m-" + uuid.NewString(), SessionId: testSessionID, Gen: 1,
		Text: text, ConversationId: sandboxws.PromptConversationId(conversation),
		ScmName: "Narvi Test", ScmEmail: "test@example.invalid",
	}
}

// turn runs cmd to its end, bounded.
func (r *rig) turn(ctx context.Context, cmd sandboxws.Prompt) turnResult {
	r.t.Helper()
	var mu sync.Mutex
	var res turnResult
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	id, err := r.adapter.StartTurn(ctx, cmd, func(ev ports.AgentEvent) {
		mu.Lock()
		res.events = append(res.events, ev.Payload)
		mu.Unlock()
	}, func(id string) {
		mu.Lock()
		res.conversationID = id
		mu.Unlock()
	})
	mu.Lock()
	defer mu.Unlock()
	if res.conversationID != id {
		r.t.Errorf("StartTurn returned conversation %q, reported %q", id, res.conversationID)
	}
	res.err = err
	return res
}

// complete is the turn's execution_complete, failing the test unless it
// is the last event and the only one.
func (res turnResult) complete(t *testing.T) sandboxws.ExecutionComplete {
	t.Helper()
	var found []sandboxws.ExecutionComplete
	for _, ev := range res.events {
		if ec, ok := ev.(sandboxws.ExecutionComplete); ok {
			found = append(found, ec)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the turn emitted %d execution_complete, want 1: %#v", len(found), res.events)
	}
	if _, ok := res.events[len(res.events)-1].(sandboxws.ExecutionComplete); !ok {
		t.Fatalf("the turn's last event is %T, not its execution_complete", res.events[len(res.events)-1])
	}
	return found[0]
}

// stepFinishes are the turn's step_finish events.
func (res turnResult) stepFinishes() []sandboxws.StepFinish {
	var out []sandboxws.StepFinish
	for _, ev := range res.events {
		if sf, ok := ev.(sandboxws.StepFinish); ok {
			out = append(out, sf)
		}
	}
	return out
}

// eventsSchema compiles sandbox-ws/v1/events.schema.json.
func eventsSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	data, err := contracts.FS.ReadFile("sandbox-ws/v1/events.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var probe struct {
		ID string `json:"$id"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	if err := c.AddResource(probe.ID, doc); err != nil {
		t.Fatal(err)
	}
	sch, err := c.Compile(probe.ID)
	if err != nil {
		t.Fatal(err)
	}
	return sch
}

// validate checks every event of res against the events schema.
func validate(t *testing.T, sch *jsonschema.Schema, res turnResult) {
	t.Helper()
	for _, ev := range res.events {
		data, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if err := sch.Validate(inst); err != nil {
			t.Errorf("%T does not validate against events.schema.json: %v\n%s", ev, err, data)
		}
	}
}
