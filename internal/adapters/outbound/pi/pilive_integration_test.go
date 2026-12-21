//go:build integration && pilive

package pi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
	"github.com/narvidev/narvi/piruntime"
)

// liveMarker is the word the fixture file holds and the model must read.
const liveMarker = "NARVI-LIVE-ADAPTER-41c7"

// TestPiLive_AdapterPlanAndBuildTurns is the adapter's live turn, run only by
// .github/workflows/pi-live.yml: on a current Claude model and a current
// GPT model from pi's generated catalogue, with real keys, one plan-mode
// turn and one build turn through this adapter, on one conversation, each
// asked for one read of a fixture file. Both modes' allowlists carry
// bash, as every turn's does; the prompts ask for a read only.
func TestPiLive_AdapterPlanAndBuildTurns(t *testing.T) {
	cases := []struct {
		provider, keyVar, modelVar, defaultModel string
	}{
		{piruntime.ProviderAnthropic, "ANTHROPIC_API_KEY", "PI_LIVE_ANTHROPIC_MODEL", "claude-haiku-5-5"},
		{piruntime.ProviderOpenAI, "OPENAI_API_KEY", "PI_LIVE_OPENAI_MODEL", "gpt-6-luna"},
	}
	for _, c := range cases {
		t.Run(c.provider, func(t *testing.T) {
			key := os.Getenv(c.keyVar)
			if key == "" {
				t.Fatalf("%s is not set; the workflow runs this test only with both keys", c.keyVar)
			}
			model := os.Getenv(c.modelVar)
			if model == "" {
				model = c.defaultModel
			}
			if !priced(c.provider, model, nil) {
				t.Fatalf("%s/%s is not a priced model in pi's generated catalogue", c.provider, model)
			}
			a, work := liveAdapter(t, c.provider+"/"+model, piruntime.APIKey{Provider: c.provider, Key: key})
			if err := os.WriteFile(filepath.Join(work, "fixture.txt"), []byte(liveMarker+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			var conversation *string
			for _, plan := range []bool{true, false} {
				cmd := prompt("Use the read tool exactly once to read the file fixture.txt in the working directory, then answer with the single word it contains and nothing else.", conversation)
				cmd.PlanMode = plan
				var events []any
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
				id, err := a.StartTurn(ctx, cmd, func(ev ports.AgentEvent) { events = append(events, ev.Payload) }, nil)
				cancel()
				if err != nil {
					t.Fatal(err)
				}
				conversation = &id
				ec, ok := events[len(events)-1].(sandboxws.ExecutionComplete)
				if !ok || ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
					t.Fatalf("plan %v: the turn ended %#v", plan, events[len(events)-1])
				}
				reads, answered, priced := 0, false, false
				for _, ev := range events {
					switch e := ev.(type) {
					case sandboxws.ToolCall:
						if e.ToolName == "read" {
							reads++
						}
					case sandboxws.Token:
						answered = answered || strings.Contains(e.Text, liveMarker)
					case sandboxws.StepFinish:
						priced = priced || (e.Cost.Usd != nil && *e.Cost.Usd > 0)
					}
				}
				if reads == 0 || !answered || !priced {
					t.Errorf("plan %v: reads %d, answered %v, priced %v", plan, reads, answered, priced)
				}
			}
		})
	}
}

// liveAdapter is an adapter over the installed pi and the real provider of
// key, with no models.json: pi's own catalogue and endpoints.
func liveAdapter(t *testing.T, defaultModel string, key piruntime.APIKey) (*Adapter, string) {
	t.Helper()
	layout := pitest.RealLayout(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run, work, home := filepath.Join(root, "run"), filepath.Join(root, "workspace"), filepath.Join(root, "home")
	for _, d := range []string{run, work, home, filepath.Join(root, "tools")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o755)
			}
			return nil
		})
	})
	own := piproc.Ownership{RootUID: os.Getuid(), RuntimeUID: os.Getuid(), RuntimeGID: os.Getgid()}
	instructions, commandEnv := filepath.Join(run, "instructions.md"), filepath.Join(run, "command-env.sh")
	if err := piproc.WriteInstructions(instructions, piInstructionsForLive, own); err != nil {
		t.Fatal(err)
	}
	if err := piproc.WriteCommandEnv(commandEnv, home, nil, own); err != nil {
		t.Fatal(err)
	}
	a := New(Config{
		Supervisor:       supervisor.New(),
		Layout:           layout,
		Pin:              pitest.RealPin(t, layout),
		Slots:            piproc.NewSlots(filepath.Join(run, "proc")),
		ToolsDir:         filepath.Join(root, "tools"),
		WorkDir:          work,
		SessionDir:       filepath.Join(home, "pi-sessions"),
		InstructionsPath: instructions,
		CommandEnvPath:   commandEnv,
		Ownership:        own,
		Timeouts:         piproc.TimeoutsFrom(platform.DefaultTimeouts()),
		DefaultModel:     defaultModel,
		SandboxID:        "sbx-live",
		Credentials: func(context.Context) (piruntime.Credentials, error) {
			return piruntime.Credentials{APIKeys: []piruntime.APIKey{key}}, nil
		},
	})
	t.Cleanup(a.Close)
	return a, work
}

var piInstructionsForLive = []byte("You are tested by Narvi's live check. Do exactly what the prompt asks.\n")
