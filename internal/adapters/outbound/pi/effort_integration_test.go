//go:build integration

package pi

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
	"github.com/narvidev/narvi/piruntime"
)

// TestRealPi_NoEffortAfterAnotherLevelRunsTheDefault: on the pinned pi, in
// one process and one conversation, a turn naming no effort after one at
// another level than its model's default runs at that default, as a turn
// naming the default does, never at the level pi kept from the earlier
// turn; and OpenCode's none runs as off does, translated before pi starts.
// The levels are read from the generated catalogue.
func TestRealPi_NoEffortAfterAnotherLevelRunsTheDefault(t *testing.T) {
	model, ok := modelcatalog.PiModelOf("anthropic", pitest.RealModel)
	if !ok {
		t.Fatalf("pi's catalogue does not list anthropic/%s", pitest.RealModel)
	}
	other := ""
	for _, level := range model.Variants {
		if level != model.DefaultLevel && level != "off" {
			other = level
			break
		}
	}
	if other == "" || !slices.Contains(model.Variants, "off") {
		t.Fatalf("anthropic/%s serves %v at %s: the test needs off and a level other than the default", pitest.RealModel, model.Variants, model.DefaultLevel)
	}
	r := newRig(t, nil)
	var conv *string
	var thinking []any
	for _, step := range []struct{ name, effort string }{
		{"another level", other},
		{"no effort", ""},
		{"the default named", model.DefaultLevel},
		{"none", "none"},
		{"off", "off"},
	} {
		cmd := prompt(step.name, conv)
		if step.effort != "" {
			effort := step.effort
			cmd.Effort = sandboxws.PromptEffort(&effort)
		}
		res := r.turn(context.Background(), cmd)
		if res.err != nil {
			t.Fatal(res.err)
		}
		if conv == nil {
			conv = &res.conversationID
		}
		if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
			t.Fatalf("%s: outcome %s (%v), refusal %v", step.name, ec.Outcome, derefString(ec.Reason), deref(ec.Refusal))
		}
		reqs := r.fake.Requests()
		thinking = append(thinking, reqs[len(reqs)-1].Body["thinking"])
	}
	if got := r.adapter.Stats().Spawns; got != 1 {
		t.Errorf("%d processes, want 1: every turn here runs in the same pi", got)
	}
	if reflect.DeepEqual(thinking[0], thinking[1]) || !reflect.DeepEqual(thinking[1], thinking[2]) {
		t.Errorf("thinking sent %v, %v, %v; want the turn naming no effort at the default, as the turn naming it, not at %s", thinking[0], thinking[1], thinking[2], other)
	}
	if !reflect.DeepEqual(thinking[3], thinking[4]) {
		t.Errorf("thinking sent %v for none and %v for off; want none run as off", thinking[3], thinking[4])
	}
}

// TestRealPi_SubAgentRefusedFailsAlone: on the pinned pi, a sub-agent
// whose model pi refuses (its process here declares no models, so pi does
// not know the turn's added model) fails its own request alone: it starts
// no sub_task, the primary is told which model and effort were refused in
// its narvi_task result, and the turn goes on and completes.
func TestRealPi_SubAgentRefusedFailsAlone(t *testing.T) {
	var mu sync.Mutex
	primaryN := 0
	r := newRig(t, func(_ int, req pitest.Request) []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		if isSubAgentRequest(req) {
			t.Errorf("a refused sub-agent reached the provider")
			return pitest.TextReply("SUB-DONE")
		}
		primaryN++
		if primaryN == 1 {
			return subAgentCall("general", "SUB-PROMPT")
		}
		return pitest.TextReply("PRIMARY-DONE")
	})
	// The sub-agent's process is started without the turn's models: pi
	// then refuses the added model at its set_model, as it refuses any
	// model it does not know.
	r.adapter.Close()
	spawn := spawnPiproc(r.cfg.Supervisor)
	r.adapter = newAdapter(r.cfg, func(ctx context.Context, cfg piproc.Config) (process, error) {
		if !slices.Contains(cfg.Profile.Tools, piruntime.SubAgentTool) {
			cfg.Models = nil
		}
		return spawn(ctx, cfg)
	})
	t.Cleanup(r.adapter.Close)

	const effort = "high"
	res := r.turn(context.Background(), onAdded(prompt("delegate", nil), effort, declared([]string{"low", "high"}, "low", 3, 15)))
	if res.err != nil {
		t.Fatal(res.err)
	}
	if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %s (%v); want the turn completed though its sub-agent was refused", ec.Outcome, derefString(ec.Reason))
	}
	for _, ev := range res.events {
		switch ev.(type) {
		case sandboxws.SubTaskStart, sandboxws.SubTaskFinish:
			t.Errorf("a sub-agent whose model was refused sent %T", ev)
		}
	}
	want := "narvi_task: the sub-agent's model anthropic/" + addedTestModel + " at effort " + effort + " was refused"
	reqs := r.fake.Requests()
	if len(reqs) != 2 || !strings.Contains(reqs[1].MessagesText(), want) {
		t.Errorf("%d requests; want the primary's second one to carry %q in its narvi_task result", len(reqs), want)
	}
}
