package evalbench_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/narvidev/narvi/contracts"
	"github.com/narvidev/narvi/internal/evalbench"
)

// benchReportSchema compiles the bench's report as /contracts publishes it
// (technical plan §46.9), from the copy the binary embeds.
func benchReportSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	const path = "rest/v1/dtos.schema.json"
	raw, err := contracts.FS.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var probe struct {
		ID string `json:"$id"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	if err := c.AddResource(probe.ID, doc); err != nil {
		t.Fatal(err)
	}
	sch, err := c.Compile(probe.ID + "#/$defs/BenchReport")
	if err != nil {
		t.Fatal(err)
	}
	return sch
}

func validateFile(t *testing.T, sch *jsonschema.Schema, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if err := sch.Validate(inst); err != nil {
		t.Errorf("%s does not match the published BenchReport: %v", path, err)
	}
}

// TestBenchReportMatchesPublishedSchema holds the bench's report to the
// format /contracts publishes for it (§46.6, §46.9): the baseline the
// bench's own code path writes from the committed seed set, as
// `narvi-eval recorded -write-baseline` does, and every committed
// baseline, validate against BenchReport. A field the bench adds, drops
// or renames fails here until the schema says so too.
func TestBenchReportMatchesPublishedSchema(t *testing.T) {
	sch := benchReportSchema(t)

	t.Run("written from the committed seed set", func(t *testing.T) {
		res, err := evalbench.RunRecorded(evalbench.Options{Layout: repoLayout})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Summary.PerCase) == 0 {
			t.Fatal("the seed run scored no case")
		}
		out := filepath.Join(t.TempDir(), "baseline.json")
		if err := evalbench.WriteBaseline(out, res.SetStamp, res.Summary.PerCase); err != nil {
			t.Fatal(err)
		}
		validateFile(t, sch, out)
	})

	committed, err := filepath.Glob(filepath.Join(repoLayout.Root, "evals", "baselines", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(committed) == 0 {
		t.Fatal("no committed baseline under evals/baselines/")
	}
	for _, path := range committed {
		t.Run(filepath.Base(path), func(t *testing.T) {
			validateFile(t, sch, path)
		})
	}
}
