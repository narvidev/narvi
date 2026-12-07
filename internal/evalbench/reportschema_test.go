package evalbench_test

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/narvidev/narvi/contracts"
	"github.com/narvidev/narvi/internal/domain/evalscore"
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

	t.Run("written with every outcome at both depths", func(t *testing.T) {
		outcomes := outcomeConstants(t)
		stamp := evalscore.Stamp{
			Prompts: "sha256:" + strings.Repeat("ab", 32), LightModel: "small", LightEffort: "default",
			DeepModel: "large", DeepEffort: "high", CounterReviewerModel: "large", RuntimeName: "pi",
			RuntimeVersion: "0.52.1", ExtensionLockfile: "none",
		}
		var scores []evalscore.CaseScore
		for _, o := range outcomes {
			for _, depth := range []string{evalscore.DepthLight, evalscore.DepthDeep} {
				s := evalscore.CaseScore{
					CaseID:   strings.ReplaceAll(string(o), "_", "-") + "-" + depth,
					CaseHash: "sha256:" + strings.Repeat("cd", 32),
					Depth:    depth,
					Outcome:  o,
					Defects:  2,
				}
				if o.Measured() {
					s.Found, s.Missed, s.Findings, s.MatchingFindings = []string{"first-frame"}, []string{"replay-order"}, 3, 1
				}
				scores = append(scores, s)
			}
		}
		out := filepath.Join(t.TempDir(), "baseline.json")
		if err := evalbench.WriteBaseline(out, stamp, scores); err != nil {
			t.Fatal(err)
		}
		validateFile(t, sch, out)
	})

	t.Run("the outcome enum is the bench's outcomes", func(t *testing.T) {
		var want []string
		for _, o := range outcomeConstants(t) {
			want = append(want, string(o))
		}
		got := publishedOutcomes(t)
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("BenchCaseResult.outcome's enum is %v, the bench's outcomes are %v", got, want)
		}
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

// outcomeConstants reads every constant of type Outcome that
// internal/domain/evalscore declares, from its source, so an outcome added
// there is one this file's tests hold the schema to without being listed
// here.
func outcomeConstants(t *testing.T) []evalscore.Outcome {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(repoLayout.Root, "internal", "domain", "evalscore", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var out []evalscore.Outcome
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				if id, ok := vs.Type.(*ast.Ident); !ok || id.Name != "Outcome" {
					continue
				}
				for _, v := range vs.Values {
					lit, ok := v.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						t.Fatalf("%s: an Outcome constant that is not a string literal", fset.Position(v.Pos()))
					}
					s, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					if o := evalscore.Outcome(s); !o.Known() {
						t.Fatalf("outcome %q is declared but not Known", s)
					} else {
						out = append(out, o)
					}
				}
			}
		}
	}
	if len(out) != 7 {
		t.Fatalf("found %d outcome constants, want the 7 of not_run, stamp_differs, case_changed, depth_changed, no_verdict, refused and accepted: %v", len(out), out)
	}
	return out
}

// publishedOutcomes is BenchCaseResult.outcome's enum, as /contracts
// publishes it.
func publishedOutcomes(t *testing.T) []string {
	t.Helper()
	raw, err := contracts.FS.ReadFile("rest/v1/dtos.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Defs struct {
			BenchCaseResult struct {
				Properties struct {
					Outcome struct {
						Enum []string `json:"enum"`
					} `json:"outcome"`
				} `json:"properties"`
			} `json:"BenchCaseResult"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Defs.BenchCaseResult.Properties.Outcome.Enum
}
