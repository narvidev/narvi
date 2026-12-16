package evalbench_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// evalRecordedStep is the eval-recorded job's step that names a pull
// request needing a live run, from the paths its stamp array lists.
const evalRecordedStep = "Name a pull request that needs a live run"

// stampArrayLine matches the step's `stamp=(...)` line, the paths a
// recorded review result is bound to besides the prompt hashes.
var stampArrayLine = regexp.MustCompile(`^\s*stamp=\((.*)\)\s*$`)

// literalPath is what a listed path must look like for its existence to be
// checkable: no shell variable, quote or glob.
var literalPath = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// evalRecordedStampPaths returns the paths the eval-recorded job's
// stamp array lists in workflow, a GitHub Actions workflow file. It fails
// unless the job, the step and exactly one stamp array are found, so a
// renamed step or a reshaped line reads as an error, never as an empty
// list that every path check would pass.
func evalRecordedStampPaths(workflow []byte) ([]string, error) {
	var wf struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string `yaml:"name"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(workflow, &wf); err != nil {
		return nil, err
	}
	job, ok := wf.Jobs["eval-recorded"]
	if !ok {
		return nil, errors.New("no eval-recorded job")
	}
	var runs []string
	for _, step := range job.Steps {
		if step.Name == evalRecordedStep {
			runs = append(runs, step.Run)
		}
	}
	if len(runs) != 1 {
		return nil, fmt.Errorf("eval-recorded has %d steps named %q, want 1", len(runs), evalRecordedStep)
	}
	var arrays [][]string
	for _, line := range strings.Split(runs[0], "\n") {
		if m := stampArrayLine.FindStringSubmatch(line); m != nil {
			arrays = append(arrays, strings.Fields(m[1]))
		}
	}
	if len(arrays) != 1 {
		return nil, fmt.Errorf("step %q has %d stamp=(...) lines, want 1", evalRecordedStep, len(arrays))
	}
	if len(arrays[0]) == 0 {
		return nil, fmt.Errorf("step %q lists no stamp path", evalRecordedStep)
	}
	return arrays[0], nil
}

// TestEvalRecordedStampPaths requires every path the eval-recorded job
// binds a recorded review result to to exist. The job names a pull request
// as needing a live run when one of them changes (git diff --name-only):
// a path that no longer exists (a file moved without its entry) changes
// on no pull request, so the job would stop naming the changes that need
// a live run without failing.
func TestEvalRecordedStampPaths(t *testing.T) {
	t.Parallel()

	workflow, err := os.ReadFile(filepath.Join(repoLayout.Root, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	paths, err := evalRecordedStampPaths(workflow)
	if err != nil {
		t.Fatalf("read the eval-recorded stamp paths from ci.yml: %v", err)
	}
	for _, path := range paths {
		if !literalPath.MatchString(path) {
			t.Errorf("stamp path %q is not a literal repository path, so its existence cannot be checked", path)
			continue
		}
		if _, err := os.Stat(filepath.Join(repoLayout.Root, filepath.FromSlash(path))); err != nil {
			t.Errorf("ci.yml's eval-recorded job lists stamp path %q, which does not exist: %v", path, err)
		}
	}
}

// TestEvalRecordedStampPathsParse covers the reader TestEvalRecordedStampPaths
// relies on: each shape it must refuse is an error, never an empty list.
func TestEvalRecordedStampPathsParse(t *testing.T) {
	t.Parallel()

	workflow := func(jobName, stepName, run string) string {
		return "jobs:\n  " + jobName + ":\n    steps:\n      - name: Checkout\n      - name: " + stepName + "\n        run: |\n" + indent(run, "          ")
	}
	tests := []struct {
		name     string
		workflow string
		want     []string
		wantErr  string
	}{
		{
			name:     "the stamp array",
			workflow: workflow("eval-recorded", evalRecordedStep, "set -euo pipefail\nstamp=(evals/target.json a/b.go)\nif [ -n \"$lock\" ]; then\n  stamp+=(\"$lock\")\nfi\n"),
			want:     []string{"evals/target.json", "a/b.go"},
		},
		{
			name:     "no eval-recorded job",
			workflow: workflow("checks", evalRecordedStep, "stamp=(a)\n"),
			wantErr:  "no eval-recorded job",
		},
		{
			name:     "the step renamed",
			workflow: workflow("eval-recorded", "Another step", "stamp=(a)\n"),
			wantErr:  "0 steps named",
		},
		{
			name:     "no stamp array",
			workflow: workflow("eval-recorded", evalRecordedStep, "paths=(a)\n"),
			wantErr:  "0 stamp=(...) lines",
		},
		{
			name:     "two stamp arrays",
			workflow: workflow("eval-recorded", evalRecordedStep, "stamp=(a)\nstamp=(b)\n"),
			wantErr:  "2 stamp=(...) lines",
		},
		{
			name:     "an empty stamp array",
			workflow: workflow("eval-recorded", evalRecordedStep, "stamp=()\n"),
			wantErr:  "lists no stamp path",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := evalRecordedStampPaths([]byte(tc.workflow))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("evalRecordedStampPaths() = %q, %v; want an error containing %q", got, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("evalRecordedStampPaths(): %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("evalRecordedStampPaths() = %q, want %q", got, tc.want)
			}
		})
	}
}

// indent prefixes every non-empty line of s with prefix.
func indent(s, prefix string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = prefix + line
		}
	}
	return strings.Join(lines, "\n")
}
