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

// liveRunRecord is GitHub's record of a workflow run, as `gh api
// repos/{owner}/{repo}/actions/runs/<id>` prints it, with the fields a
// live set's provenance is checked against and a few it ignores.
func liveRunRecord(id int64, edit func(map[string]any)) map[string]any {
	rec := map[string]any{
		"id": id, "name": "eval-live", "path": ".github/workflows/eval-live.yml", "event": "pull_request",
		"status": "completed", "conclusion": "success", "head_sha": strings.Repeat("b", 40), "run_attempt": 2,
		"repository": map[string]any{"full_name": "owner/repo"}, "head_repository": map[string]any{"full_name": "owner/repo"},
	}
	if edit != nil {
		edit(rec)
	}
	return rec
}

// writeRunRecord writes rec where the command reads it.
func writeRunRecord(t *testing.T, rec map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "run.json")
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// liveArtifact runs one case of a bench with a fake executor, as the
// eval-live workflow runs it (run 9001, attempt 2, head bbbb...), and
// returns the bench's root and the run's output directory, the artifact
// the workflow uploads.
func liveArtifact(t *testing.T) (root, artifact, caseID string) {
	t.Helper()
	root, caseID = namedBench(t)
	artifact = filepath.Join(t.TempDir(), "artifact")
	args := []string{"-root", root, "-out", artifact, "-ceiling-usd", "1.5", "-run-id", "9001", "-run-attempt", "2", "-head", strings.Repeat("b", 40)}
	if err := runLive(context.Background(), args, io.Discard, io.Discard, fixed(cmdFakeExecutor{verdict: []byte(`{"summary":"a verdict"}`)})); err != nil {
		t.Fatal(err)
	}
	return root, artifact, caseID
}

// treeBytes reads every file under dir, by slash-separated path.
func treeBytes(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		files[filepath.ToSlash(rel)] = string(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// TestLiveImport: `narvi-eval live import` replaces evals/recorded/ with
// the set a run of the eval-live workflow uploaded, byte for byte, and
// refuses, leaving the previous set in place, a set of another run, a run
// its record does not vouch for, a set that would measure nothing here
// (its stamp differs from the current values), a seed, and an artifact
// holding a file a recorded set does not, or a link.
func TestLiveImport(t *testing.T) {
	for _, tc := range []struct {
		name string
		// edit changes the artifact, the bench or the run's record before
		// the import.
		edit    func(t *testing.T, root, artifact string, rec map[string]any)
		run     string
		wantErr string
	}{
		{name: "the run's set", run: "9001"},
		{name: "another run's id", run: "9002", wantErr: "comes from run 9001, not run 9002"},
		{name: "a stamp that differs", run: "9001", wantErr: "would measure nothing here: its stamp differs from the current values on lightEffort",
			edit: func(t *testing.T, root, _ string, _ map[string]any) {
				onTarget(t, root, `{"light":{"model":"small","effort":"high"},"deep":{"model":"large","effort":"high","counterReviewerModel":"none"},`+
					`"runtime":{"name":"opencode","version":"1"},"extensionLockfile":null,"policyVersion":""}`)
			}},
		{name: "a target naming no model", run: "9001", wantErr: "would measure nothing here: the target (evals/target.json) does not name its light.model",
			edit: func(t *testing.T, root, _ string, _ map[string]any) {
				onTarget(t, root, `{"light":{"model":null,"effort":"default"},"deep":{"model":"large","effort":"high","counterReviewerModel":"none"},`+
					`"runtime":{"name":"opencode","version":"1"},"extensionLockfile":null,"policyVersion":""}`)
			}},
		{name: "a seed", run: "9001", wantErr: "holds a seed set; only a live run's set is imported",
			edit: func(t *testing.T, _, artifact string, _ map[string]any) {
				if err := os.RemoveAll(filepath.Join(artifact, "recorded")); err != nil {
					t.Fatal(err)
				}
				copyTree(t, filepath.Join("..", "..", "evals", "recorded"), filepath.Join(artifact, "recorded"))
			}},
		{name: "a file a recorded set does not hold", run: "9001", wantErr: "the artifact's set holds notes.md, which a recorded set does not",
			edit: func(t *testing.T, _, artifact string, _ map[string]any) {
				writeFile(t, filepath.Join(artifact, "recorded", "notes.md"), "planted")
			}},
		{name: "a link", run: "9001", wantErr: "is not a regular file",
			edit: func(t *testing.T, _, artifact string, _ map[string]any) {
				if err := os.Symlink("/etc/hosts", filepath.Join(artifact, "recorded", "link")); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "a run of another workflow", run: "9001", wantErr: `is a run of ".github/workflows/ci.yml"`,
			edit: func(_ *testing.T, _, _ string, rec map[string]any) { rec["path"] = ".github/workflows/ci.yml" }},
		{name: "a fork's run", run: "9001", wantErr: "a live set comes only from a run on owner/repo's own branches",
			edit: func(_ *testing.T, _, _ string, rec map[string]any) {
				rec["head_repository"] = map[string]any{"full_name": "someone/repo"}
			}},
		{name: "a run on another commit", run: "9001", wantErr: "the set says it measured " + strings.Repeat("b", 40),
			edit: func(_ *testing.T, _, _ string, rec map[string]any) { rec["head_sha"] = strings.Repeat("c", 40) }},
		{name: "a run still in progress", run: "9001", wantErr: `is "in_progress", not completed`,
			edit: func(_ *testing.T, _, _ string, rec map[string]any) { rec["status"] = "in_progress" }},
		{name: "the record of another run", run: "9001", wantErr: "the workflow run's record is of run 7; the set names run 9001",
			edit: func(_ *testing.T, _, _ string, rec map[string]any) { rec["id"] = 7 }},
		{name: "a run of another repository, from its own branches", run: "9001", wantErr: `ran in "someone/fork", not in owner/repo`,
			edit: func(_ *testing.T, _, _ string, rec map[string]any) {
				rec["event"] = "workflow_dispatch"
				rec["repository"] = map[string]any{"full_name": "someone/fork"}
				rec["head_repository"] = map[string]any{"full_name": "someone/fork"}
			}},
		{name: "a set.json whose source is named twice", run: "9001", wantErr: `names the key "source" twice`,
			edit: func(t *testing.T, _, artifact string, _ map[string]any) {
				editSetJSON(t, filepath.Join(artifact, "recorded"), `"source": "live",`, `"source": "seed", "source": "live",`)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, artifact, caseID := liveArtifact(t)
			previous := filepath.Join(root, "evals", "recorded")
			writeFile(t, filepath.Join(previous, "set.json"), `{"previous": true}`)
			rec := liveRunRecord(9001, nil)
			if tc.edit != nil {
				tc.edit(t, root, artifact, rec)
			}
			var stdout bytes.Buffer
			err := run([]string{"live", "import", "-root", root, "-from", artifact, "-run", tc.run, "-run-json", writeRunRecord(t, rec), "-repo", "owner/repo"}, &stdout, io.Discard)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("live import = %v, want an error containing %q", err, tc.wantErr)
				}
				if got := treeBytes(t, previous); !reflect.DeepEqual(got, map[string]string{"set.json": `{"previous": true}`}) {
					t.Errorf("a refused import changed evals/recorded/: %v", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := treeBytes(t, filepath.Join(artifact, "recorded"))
			if _, ok := want[caseID+"/verdict.json"]; !ok || len(want) != 3 {
				t.Fatalf("the artifact's set holds %v, want set.json and the case's passes and verdict", want)
			}
			if got := treeBytes(t, previous); !reflect.DeepEqual(got, want) {
				t.Errorf("evals/recorded/ holds %v, want the artifact's set %v", got, want)
			}
			if !strings.Contains(stdout.String(), "the set of eval-live run 9001, attempt 2, at "+strings.Repeat("b", 40)+": 1 cases run, 0 not measured") {
				t.Errorf("stdout %q", stdout.String())
			}
			entries, err := os.ReadDir(filepath.Join(root, "evals"))
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), ".recorded-import-") {
					t.Errorf("the import left %s behind", e.Name())
				}
			}
			// The imported set replays as a measurement of this bench.
			var report bytes.Buffer
			if err := run([]string{"recorded", "-root", root}, &report, io.Discard); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(report.String(), "its stamp matches the current values") {
				t.Errorf("the imported set does not measure the bench:\n%s", report.String())
			}
		})
	}
}

// TestLiveVerify: `narvi-eval live verify` passes a committed live set
// that is, byte for byte, the set its run uploaded, and fails on a changed
// byte, a file missing or extra on either side, a link, a seed, and a run
// its record does not vouch for.
func TestLiveVerify(t *testing.T) {
	for _, tc := range []struct {
		name    string
		edit    func(t *testing.T, set, artifact, caseID string, rec map[string]any)
		wantErr string
	}{
		{name: "the run's set"},
		{name: "a changed byte", wantErr: "differs from the run's artifact in {case}/verdict.json",
			edit: func(t *testing.T, set, _, caseID string, _ map[string]any) {
				p := filepath.Join(set, caseID, "verdict.json")
				raw, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				raw[len(raw)-2] ^= 0x01
				if err := os.WriteFile(p, raw, 0o644); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "a file the committed set lacks", wantErr: "the committed set lacks notes.md",
			edit: func(t *testing.T, _, artifact, _ string, _ map[string]any) {
				writeFile(t, filepath.Join(artifact, "recorded", "notes.md"), "in the artifact")
			}},
		{name: "a file the artifact lacks", wantErr: "the committed set holds notes.md, which the run's artifact does not",
			edit: func(t *testing.T, set, _, _ string, _ map[string]any) {
				writeFile(t, filepath.Join(set, "notes.md"), "committed")
			}},
		{name: "a link in the committed set", wantErr: "is not a regular file",
			edit: func(t *testing.T, set, artifact, caseID string, _ map[string]any) {
				p := filepath.Join(set, caseID, "passes.json")
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
				abs, err := filepath.Abs(filepath.Join(artifact, "recorded", caseID, "passes.json"))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(abs, p); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "a seed", wantErr: "holds a seed set; only a live set has a run",
			edit: func(t *testing.T, set, _, _ string, _ map[string]any) {
				if err := os.RemoveAll(set); err != nil {
					t.Fatal(err)
				}
				copyTree(t, filepath.Join("..", "..", "evals", "recorded"), set)
			}},
		{name: "a fork's run", wantErr: "a live set comes only from a run on owner/repo's own branches",
			edit: func(_ *testing.T, _, _, _ string, rec map[string]any) { rec["head_repository"] = nil }},
		{name: "a run of another workflow", wantErr: `is a run of ".github/workflows/pi-live.yml"`,
			edit: func(_ *testing.T, _, _, _ string, rec map[string]any) { rec["path"] = ".github/workflows/pi-live.yml" }},
		{name: "a run started by a push", wantErr: `was started by "push"`,
			edit: func(_ *testing.T, _, _, _ string, rec map[string]any) { rec["event"] = "push" }},
		{name: "a run of another repository, from its own branches", wantErr: `ran in "someone/fork", not in owner/repo`,
			edit: func(_ *testing.T, _, _, _ string, rec map[string]any) {
				rec["repository"] = map[string]any{"full_name": "someone/fork"}
				rec["head_repository"] = map[string]any{"full_name": "someone/fork"}
			}},
		{name: "a committed set whose source a folded key names", wantErr: `names the key "ſource", which no field carries exactly`,
			edit: func(t *testing.T, set, _, _ string, _ map[string]any) {
				editSetJSON(t, set, `"source": "live",`, `"source": "seed", "ſource": "live",`)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, artifact, caseID := liveArtifact(t)
			set := filepath.Join(root, "evals", "recorded")
			copyTree(t, filepath.Join(artifact, "recorded"), set)
			rec := liveRunRecord(9001, func(rec map[string]any) { rec["event"] = "workflow_dispatch" })
			if tc.edit != nil {
				tc.edit(t, set, artifact, caseID, rec)
			}
			var stdout bytes.Buffer
			err := run([]string{"live", "verify", "-artifact", artifact, "-set", set, "-run-json", writeRunRecord(t, rec), "-repo", "owner/repo"}, &stdout, io.Discard)
			if tc.wantErr != "" {
				want := strings.ReplaceAll(tc.wantErr, "{case}", caseID)
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("live verify = %v, want an error containing %q", err, want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(stdout.String(), "is, byte for byte, the set eval-live run 9001 uploaded") {
				t.Errorf("stdout %q", stdout.String())
			}
		})
	}
}

// TestLiveImportAndVerify_Usage: both commands refuse a request missing
// what they need, before reading anything.
func TestLiveImportAndVerify_Usage(t *testing.T) {
	for _, args := range [][]string{
		{"live", "import"},
		{"live", "import", "-from", "a", "-run-json", "r"},
		{"live", "import", "-from", "a", "-run", "0", "-run-json", "r"},
		{"live", "import", "-from", "a", "-run", "1"},
		{"live", "import", "-from", "a", "-run", "1", "-run-json", "r", "extra"},
		{"live", "verify", "-artifact", "a", "-set", "s"},
		{"live", "verify", "-set", "s", "-run-json", "r"},
		{"live", "verify", "-artifact", "a", "-run-json", "r"},
		{"live", "import", "-from", "a", "-run", "1", "-run-json", "r"},
		{"live", "verify", "-artifact", "a", "-set", "s", "-run-json", "r"},
		{"live", "run-id"},
		{"live", "run-id", "-set", "s", "extra"},
	} {
		if err := run(args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), " required") {
			t.Errorf("run(%q) = %v, want a usage refusal", args, err)
		}
	}
}

// editSetJSON replaces old, once, by with in the set.json of the set in
// dir.
func editSetJSON(t *testing.T, dir, old, with string) {
	t.Helper()
	p := filepath.Join(dir, "set.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), old) != 1 {
		t.Fatalf("%s holds %q %d times, want once:\n%s", p, old, strings.Count(string(raw), old), raw)
	}
	if err := os.WriteFile(p, []byte(strings.Replace(string(raw), old, with, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestLiveRunID: `narvi-eval live run-id` prints the run of a live set and
// nothing for a seed, reading the set as recorded mode does; a set.json
// that one reader would take for a seed and another for a live set (the
// review's forged set: a live run's set whose "source" says seed while a
// key that encoding/json folds onto it, or a second "source", says live)
// is refused, by it and by recorded mode, so the eval-recorded job's
// provenance step fails rather than skipping a set the replay would
// measure.
func TestLiveRunID(t *testing.T) {
	for _, tc := range []struct {
		name string
		// edit changes the live set before the command reads it; nil
		// reads the live set as written.
		edit    func(t *testing.T, set string)
		seed    bool
		want    string
		wantErr string
	}{
		{name: "a live set", want: "9001\n"},
		{name: "the committed seed", seed: true, want: ""},
		{name: "the source named seed, then live by a long s", wantErr: `names the key "ſource", which no field carries exactly`,
			edit: func(t *testing.T, set string) {
				editSetJSON(t, set, `"source": "live",`, `"source": "seed", "ſource": "live",`)
			}},
		{name: "the source named seed, then live by a capital", wantErr: `names the key "Source", which no field carries exactly`,
			edit: func(t *testing.T, set string) {
				editSetJSON(t, set, `"source": "live",`, `"source": "seed", "Source": "live",`)
			}},
		{name: "the source named twice", wantErr: `names the key "source" twice`,
			edit: func(t *testing.T, set string) {
				editSetJSON(t, set, `"source": "live",`, `"source": "seed", "source": "live",`)
			}},
		{name: "the run id named by a folded key", wantErr: `names the key "runID", which no field carries exactly`,
			edit: func(t *testing.T, set string) { editSetJSON(t, set, `"runId": 9001,`, `"runID": 9001,`) }},
		{name: "a key named twice in passes.json", wantErr: `names the key "passes" twice`,
			edit: func(t *testing.T, set string) {
				entries, err := os.ReadDir(set)
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range entries {
					if e.IsDir() {
						writeFile(t, filepath.Join(set, e.Name(), "passes.json"), `{"passes": [], "passes": []}`)
					}
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, artifact, _ := liveArtifact(t)
			set := filepath.Join(root, "evals", "recorded")
			if tc.seed {
				copyTree(t, filepath.Join("..", "..", "evals", "recorded"), set)
			} else {
				copyTree(t, filepath.Join(artifact, "recorded"), set)
			}
			if tc.edit != nil {
				tc.edit(t, set)
			}
			var stdout bytes.Buffer
			err := run([]string{"live", "run-id", "-set", set}, &stdout, io.Discard)
			if tc.wantErr == "" {
				if err != nil || stdout.String() != tc.want {
					t.Fatalf("live run-id = %q, %v; want %q", stdout.String(), err, tc.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || stdout.Len() != 0 {
				t.Fatalf("live run-id = %q, %v; want nothing printed and an error containing %q", stdout.String(), err, tc.wantErr)
			}
			if err := run([]string{"recorded", "-root", root}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("recorded mode replays the set (%v); want it refused as live run-id refuses it", err)
			}
		})
	}
}

// onTarget rewrites root's target.
func onTarget(t *testing.T, root, target string) {
	t.Helper()
	if err := os.WriteFile(evalbench.Layout{Root: root}.Target(), []byte(target), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// copyTree copies the regular files under from to to.
func copyTree(t *testing.T, from, to string) {
	t.Helper()
	for name, content := range treeBytes(t, from) {
		writeFile(t, filepath.Join(to, filepath.FromSlash(name)), content)
	}
}
