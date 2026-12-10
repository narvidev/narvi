//go:build integration && pilive

package piproc

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
	"github.com/narvidev/narvi/piruntime"
)

// liveMarker is the word the fixture file holds and the model must read.
const liveMarker = "NARVI-LIVE-READ-6b1d"

// TestPiLive_ReadsAFixture is row 271's live exit, run only by
// .github/workflows/pi-live.yml: one short turn on a current Claude model
// and a current GPT model, both in pi's generated catalogue, with real
// keys, the closed profile and the tools read plus the mcp__ entry, no
// bash, asked for one read of a fixture file.
func TestPiLive_ReadsAFixture(t *testing.T) {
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
			if !inPiCatalogue(c.provider, model) {
				t.Fatalf("%s/%s is not a priced model in pi's generated catalogue", c.provider, model)
			}
			layout := pitest.RealLayout(t)
			f := newFixture(t)
			writeMode(t, filepath.Join(f.workDir, "fixture.txt"), liveMarker+"\n", 0o644)
			cfg := f.config(layout, pitest.RealPin(t, layout), "narvi-live", "")
			cfg.Environment.APIKeys = []piruntime.APIKey{{Provider: c.provider, Key: key}}
			cfg.Profile.Tools = []string{"read"}
			log := newEventLog()
			p := spawnReal(t, cfg, log)
			if err := p.SetModel(context.Background(), c.provider, model, ""); err != nil {
				t.Fatalf("SetModel(%s/%s): %v", c.provider, model, err)
			}
			prompt(t, p, log, "Use the read tool exactly once to read the file fixture.txt in the working directory, then answer with the single word it contains and nothing else.")

			reads := 0
			for _, raw := range log.all() {
				var ev struct {
					Type     string `json:"type"`
					ToolName string `json:"toolName"`
					IsError  bool   `json:"isError"`
				}
				_ = json.Unmarshal(raw, &ev)
				if ev.Type == "tool_execution_end" {
					if ev.ToolName != "read" || ev.IsError {
						t.Errorf("tool call %s ended with isError %v", ev.ToolName, ev.IsError)
					}
					reads++
				}
			}
			if reads == 0 {
				t.Error("the model made no read")
			}
			data, err := p.Call(context.Background(), map[string]any{"type": "get_last_assistant_text"})
			if err != nil {
				t.Fatal(err)
			}
			var last struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(data, &last)
			if !strings.Contains(last.Text, liveMarker) {
				t.Errorf("the answer %q does not carry the fixture's word", last.Text)
			}
		})
	}
}

func inPiCatalogue(provider, model string) bool {
	for _, p := range modelcatalog.PiCatalog().Providers {
		if p.ID != provider {
			continue
		}
		for _, m := range p.Models {
			if m.ID == model {
				return m.Cost != nil
			}
		}
	}
	return false
}
