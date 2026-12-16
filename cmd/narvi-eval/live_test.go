package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/evallive"
	"github.com/narvidev/narvi/internal/evalbench"
	"github.com/narvidev/narvi/internal/evalbench/opencodelive"
	"github.com/narvidev/narvi/internal/platform"
)

// namedBench copies the committed bench's schema, prompt hashes and one
// case under a temporary root, with a target naming every model and
// effort, so a request passes every check the command makes before it
// looks for an executor.
func namedBench(t *testing.T) (root, caseID string) {
	t.Helper()
	repo := evalbench.Layout{Root: filepath.Join("..", "..")}
	root = t.TempDir()
	l := evalbench.Layout{Root: root}
	cases, err := filepath.Glob(filepath.Join(repo.Cases(), "*.json"))
	if err != nil || len(cases) == 0 {
		t.Fatalf("no committed case (%v)", err)
	}
	copyFile := func(from, to string) {
		raw, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	copyFile(repo.CaseSchema(), l.CaseSchema())
	copyFile(repo.PromptHashes(), l.PromptHashes())
	copyFile(cases[0], filepath.Join(l.Cases(), filepath.Base(cases[0])))
	target := `{"light":{"model":"small","effort":"default"},"deep":{"model":"large","effort":"high","counterReviewerModel":"none"},` +
		`"runtime":{"name":"opencode","version":"1"},"extensionLockfile":null,"policyVersion":""}`
	if err := os.WriteFile(l.Target(), []byte(target), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, strings.TrimSuffix(filepath.Base(cases[0]), ".json")
}

// onRuntime rewrites root's target to run on runtime at version.
func onRuntime(t *testing.T, root, runtime, version string) {
	t.Helper()
	target := `{"light":{"model":"small","effort":"default"},"deep":{"model":"large","effort":"high","counterReviewerModel":"none"},` +
		`"runtime":{"name":"` + runtime + `","version":"` + version + `"},"extensionLockfile":null,"policyVersion":""}`
	if err := os.WriteFile(evalbench.Layout{Root: root}.Target(), []byte(target), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fixed is an executor registry holding executors, whatever the root.
func fixed(executors ...evalbench.Executor) func(string) []evalbench.Executor {
	return func(string) []evalbench.Executor { return executors }
}

// TestNarviEvalLive_RefusesAMissingCeiling: `narvi-eval live` has no
// default ceiling and refuses an absent, empty, zero or over-maximum one,
// and every other malformed request, before anything is written; it
// refuses a runtime it holds no executor for, and a run its OpenCode
// executor's preflight refuses.
func TestNarviEvalLive_RefusesAMissingCeiling(t *testing.T) {
	// The committed target names both providers; with no key in the
	// environment, the OpenCode executor refuses the run before any call.
	t.Setenv("LIVE_ANTHROPIC_API_KEY", "")
	t.Setenv("LIVE_OPENAI_API_KEY", "")
	root, caseID := namedBench(t)
	piRoot, _ := namedBench(t)
	onRuntime(t, piRoot, "pi", "1.8.0")
	repoRoot := filepath.Join("..", "..")
	head := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "no ceiling", args: []string{"-root", root}, wantErr: "-ceiling-usd is required"},
		{name: "no ceiling and nothing else", args: nil, wantErr: "-ceiling-usd is required"},
		{name: "an empty ceiling", args: []string{"-root", root, "-ceiling-usd", ""}, wantErr: evallive.ErrCeilingMissing.Error()},
		{name: "a zero ceiling", args: []string{"-root", root, "-ceiling-usd", "0"}, wantErr: evallive.ErrCeilingZero.Error()},
		{name: "a ceiling over the maximum", args: []string{"-root", root, "-ceiling-usd", "26"}, wantErr: "above the maximum of 25 USD"},
		{name: "a ceiling with an exponent", args: []string{"-root", root, "-ceiling-usd", "1e1"}, wantErr: "plain amount"},
		{name: "a run id alone", args: []string{"-root", root, "-ceiling-usd", "1", "-run-id", "7"}, wantErr: "all three or none"},
		{name: "a run without its head", args: []string{"-root", root, "-ceiling-usd", "1", "-run-id", "7", "-run-attempt", "1"}, wantErr: "all three or none"},
		{name: "a negative run id", args: []string{"-root", root, "-ceiling-usd", "1", "-run-id", "-7", "-run-attempt", "1", "-head", head}, wantErr: "positive run id"},
		{name: "a stray argument", args: []string{"-root", root, "-ceiling-usd", "1", "extra"}, wantErr: "usage"},
		{name: "an unknown case", args: []string{"-root", root, "-ceiling-usd", "1", "-cases", caseID + ",nope"}, wantErr: `"nope", which is no case`},
		{name: "the committed target, with no key", args: []string{"-root", repoRoot, "-ceiling-usd", "1"}, wantErr: "the opencode executor refuses the run: opencodelive: the target names anthropic/claude-sonnet-5, and LIVE_ANTHROPIC_API_KEY is not set"},
		{name: "a target the executor refuses", args: []string{"-root", root, "-ceiling-usd", "10"}, wantErr: "the opencode executor refuses the run"},
		{name: "a target the executor refuses, with a run named", args: []string{"-root", root, "-ceiling-usd", "25", "-run-id", "7", "-run-attempt", "1", "-head", head}, wantErr: "the opencode executor refuses the run"},
		{name: "no executor for pi in this build", args: []string{"-root", piRoot, "-ceiling-usd", "10"}, wantErr: "no live executor for runtime pi in this build"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "out")
			var stdout bytes.Buffer
			err := run(append([]string{"live", "-out", out}, tc.args...), &stdout, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("run error = %v, want one containing %q", err, tc.wantErr)
			}
			if stdout.Len() != 0 {
				t.Errorf("a refused run printed %q", stdout.String())
			}
			if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a refused run created %s (%v)", out, err)
			}
		})
	}
}

// cmdFakeExecutor runs every case with one priced step and a payload.
type cmdFakeExecutor struct{ verdict []byte }

func (cmdFakeExecutor) Runtime() string                         { return "opencode" }
func (cmdFakeExecutor) Preflight(evalbench.CurrentValues) error { return nil }
func (cmdFakeExecutor) Secrets() [][]byte                       { return [][]byte{[]byte("sk-cmd-test")} }
func (f cmdFakeExecutor) Execute(_ context.Context, _ evalbench.LiveItem, meter evalbench.StepMeter) (evalbench.Execution, error) {
	cost := 0.25
	meter.Charge(10, 10, &cost)
	return evalbench.Execution{Verdict: f.verdict, Started: true}, nil
}

// TestNarviEvalLive_WritesTheSetAndTheReport: with an executor, the
// command runs the case, writes the set with its run's live block, and
// prints the report it wrote to DIR/report.md, byte for byte.
func TestNarviEvalLive_WritesTheSetAndTheReport(t *testing.T) {
	root, caseID := namedBench(t)
	out := filepath.Join(t.TempDir(), "out")
	head := strings.Repeat("b", 40)
	var stdout bytes.Buffer
	args := []string{"-root", root, "-out", out, "-ceiling-usd", "1.5", "-cases", caseID, "-run-id", "9001", "-run-attempt", "2", "-head", head}
	if err := runLive(context.Background(), args, &stdout, io.Discard, fixed(cmdFakeExecutor{})); err != nil {
		t.Fatal(err)
	}
	report, err := os.ReadFile(filepath.Join(out, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	if stdout.String() != string(report) || !strings.HasPrefix(stdout.String(), "# Review bench: live run") {
		t.Fatalf("stdout differs from report.md:\n%s", stdout.String())
	}
	raw, err := os.ReadFile(filepath.Join(out, "recorded", "set.json"))
	if err != nil {
		t.Fatal(err)
	}
	var set struct {
		Source string `json:"source"`
		Live   struct {
			RunID      int64  `json:"runId"`
			RunAttempt int64  `json:"runAttempt"`
			HeadSHA    string `json:"headSha"`
			CeilingUSD string `json:"ceilingUSD"`
			SpentUSD   string `json:"spentUSD"`
		} `json:"live"`
	}
	if err := json.Unmarshal(raw, &set); err != nil {
		t.Fatal(err)
	}
	if set.Source != "live" || set.Live.RunID != 9001 || set.Live.RunAttempt != 2 || set.Live.HeadSHA != head ||
		set.Live.CeilingUSD != "1.500000" || set.Live.SpentUSD != "0.250000" {
		t.Errorf("set.json %s", raw)
	}
}

// TestNarviEvalLive_ProductionDeadlines: the command reads every flag
// into the run's request and runs it under production's deadlines: each
// case under TurnDeadline, as a review turn, and the run under
// EvalLiveRunDeadline.
func TestNarviEvalLive_ProductionDeadlines(t *testing.T) {
	timeouts := platform.DefaultTimeouts()
	if timeouts.EvalLiveRunDeadline == timeouts.TurnDeadline {
		t.Fatal("the run and case deadlines are equal, so this test could not tell one from the other")
	}
	head := strings.Repeat("d", 40)
	executors := []evalbench.Executor{cmdFakeExecutor{}}
	got, err := parseLive([]string{"-root", "r", "-out", "o", "-ceiling-usd", "2.5", "-cases", "a1-case,a2-case",
		"-run-id", "3", "-run-attempt", "4", "-head", head, "-baseline", "b.json"}, io.Discard, fixed(executors...))
	if err != nil {
		t.Fatal(err)
	}
	want := evalbench.LiveOptions{
		Layout: evalbench.Layout{Root: "r"}, CeilingUSD: "2.5", Out: "o", Cases: []string{"a1-case", "a2-case"},
		Run: &evalbench.LiveRunID{ID: 3, Attempt: 4, HeadSHA: head}, Baseline: "b.json", Executors: executors,
		RunDeadline: timeouts.EvalLiveRunDeadline, CaseDeadline: timeouts.TurnDeadline,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseLive = %+v, want %+v", got, want)
	}
}

// TestLiveExecutors: this build runs a live run on OpenCode, read-only,
// over the repository the command is given.
func TestLiveExecutors(t *testing.T) {
	executors := liveExecutors("repo")
	if len(executors) != 1 || executors[0].Runtime() != "opencode" {
		t.Fatalf("liveExecutors = %v, want OpenCode's alone", executors)
	}
	if _, ok := executors[0].(*opencodelive.Executor); !ok {
		t.Errorf("the opencode executor is %T, want *opencodelive.Executor", executors[0])
	}
}
