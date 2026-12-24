package controlplane

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/addedmodel"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/platform"
)

// addedRow is an AddedReader holding one model added in Settings, never
// probed, so not active; reads counts how often it was asked.
type addedRow struct {
	model string
	err   error
	reads *int
}

func (r addedRow) AddedModel(_ context.Context, provider, id string) (addedmodel.Stored, bool, error) {
	*r.reads++
	return addedmodel.Stored{Row: addedmodel.Row{Provider: provider, ModelID: id}}, provider+"/"+id == r.model, r.err
}

// generatedModels are two models pi's generated catalogue lists: one that
// serves the effort of a deep review, and one that does not.
func generatedModels(t *testing.T) (serves, lacks string) {
	t.Helper()
	for _, p := range modelcatalog.PiCatalog().Providers {
		if p.ID != "openai" && p.ID != "anthropic" {
			continue
		}
		for _, m := range p.Models {
			if slices.Contains(m.Variants, reviewtriage.EffortHigh) {
				serves = p.ID + "/" + m.ID
			} else {
				lacks = p.ID + "/" + m.ID
			}
		}
	}
	if serves == "" || lacks == "" {
		t.Fatalf("the catalogue has no model of each kind: %q, %q", serves, lacks)
	}
	return serves, lacks
}

// TestCheckDeepReviewModel: on a deployment whose default runtime is pi, a
// deep review model pi can never run stops the boot, naming the variable,
// the model and why; what the deployment can still put right while it runs
// is logged; and a deployment on OpenCode, whose catalogue is open, is not
// checked. The models added in Settings are read only for a model the
// generated catalogue does not list.
func TestCheckDeepReviewModel(t *testing.T) {
	serves, lacks := generatedModels(t)
	const added = "anthropic/claude-added-in-settings"
	broken := errors.New("the database is gone")
	tests := []struct {
		name          string
		runtime       agentruntime.Name
		def, deep     string
		readErr       error
		refuses, logs []string
		reads         int
	}{
		{name: "a model pi runs", runtime: agentruntime.Pi, def: serves, deep: serves},
		{name: "unset", runtime: agentruntime.Pi, def: serves},
		{name: "a model pi does not list", runtime: agentruntime.Pi, def: serves, deep: "anthropic/claude-nope-9", refuses: []string{"NARVI_REVIEW_MODEL_DEEP", "anthropic/claude-nope-9", "catalogue"}, reads: 1},
		{name: "not a provider/model", runtime: agentruntime.Pi, def: serves, deep: "claude", refuses: []string{"NARVI_REVIEW_MODEL_DEEP", `"claude"`}},
		{name: "a model that does not serve the effort", runtime: agentruntime.Pi, def: serves, deep: lacks, refuses: []string{"NARVI_REVIEW_MODEL_DEEP", lacks, reviewtriage.EffortHigh}},
		{name: "a model added in Settings, not active", runtime: agentruntime.Pi, def: serves, deep: added, logs: []string{"NARVI_REVIEW_MODEL_DEEP", added}, reads: 1},
		{name: "unset, the default lacks the effort", runtime: agentruntime.Pi, def: lacks, logs: []string{"NARVI_REVIEW_MODEL_DEEP", lacks, reviewtriage.EffortHigh}},
		{name: "a read that fails", runtime: agentruntime.Pi, def: serves, deep: added, readErr: broken, refuses: []string{"the database is gone"}, reads: 1},
		{name: "OpenCode the default, pi offered", runtime: agentruntime.OpenCode, def: serves, deep: "anthropic/claude-nope-9"},
		{name: "OpenCode alone", deep: "anthropic/claude-nope-9"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var log bytes.Buffer
			reads := 0
			cfg := &platform.Config{AgentRuntimeDefault: tt.runtime, PiDefaultModel: tt.def, ReviewModelDeep: tt.deep, Timeouts: platform.DefaultTimeouts()}
			err := checkDeepReviewModel(context.Background(), slog.New(slog.NewTextHandler(&log, nil)), cfg, addedRow{model: added, err: tt.readErr, reads: &reads})
			if (err != nil) != (tt.refuses != nil) {
				t.Fatalf("checkDeepReviewModel = %v, want a refusal: %v", err, tt.refuses != nil)
			}
			for _, want := range tt.refuses {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal %q does not name %q", err, want)
				}
			}
			if (log.Len() != 0) != (tt.logs != nil) {
				t.Errorf("logged %q, want something: %v", log.String(), tt.logs != nil)
			}
			for _, want := range tt.logs {
				if !strings.Contains(log.String(), want) {
					t.Errorf("the log %q does not name %q", log.String(), want)
				}
			}
			if reads != tt.reads {
				t.Errorf("the models added in Settings were read %d times, want %d", reads, tt.reads)
			}
		})
	}
}

// TestServeChecksTheDeepReviewModel: serve makes the check once the
// migrations have run, since it may read a table a first boot has not made
// yet, and before it builds what serves.
func TestServeChecksTheDeepReviewModel(t *testing.T) {
	t.Parallel()

	file, err := parser.ParseFile(token.NewFileSet(), "serve.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	ast.Inspect(file, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			switch name := types.ExprString(call.Fun); name {
			case "applyMigrations", "checkDeepReviewModel", "Build":
				calls = append(calls, name)
			}
		}
		return true
	})
	if want := []string{"applyMigrations", "checkDeepReviewModel", "Build"}; !slices.Equal(calls, want) {
		t.Errorf("serve.go calls %v, want %v, in that order", calls, want)
	}
}
