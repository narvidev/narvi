package evalbench_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/narvidev/narvi/internal/domain/evallive"
	"github.com/narvidev/narvi/internal/platform"
)

// wfStep, wfJob and wfFile read the parts of a GitHub Actions workflow
// these tests hold to.
type wfStep struct {
	Name string            `yaml:"name"`
	ID   string            `yaml:"id"`
	If   string            `yaml:"if"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	Env  map[string]string `yaml:"env"`
	With map[string]string `yaml:"with"`
}

type wfConcurrency struct {
	Group            string `yaml:"group"`
	CancelInProgress *bool  `yaml:"cancel-in-progress"`
}

type wfJob struct {
	If             string            `yaml:"if"`
	TimeoutMinutes int               `yaml:"timeout-minutes"`
	Permissions    map[string]string `yaml:"permissions"`
	Concurrency    *wfConcurrency    `yaml:"concurrency"`
	Env            map[string]string `yaml:"env"`
	Steps          []wfStep          `yaml:"steps"`
}

type wfFile struct {
	On          map[string]yaml.Node `yaml:"on"`
	Permissions map[string]string    `yaml:"permissions"`
	Concurrency *wfConcurrency       `yaml:"concurrency"`
	Env         map[string]string    `yaml:"env"`
	Jobs        map[string]wfJob     `yaml:"jobs"`
}

// readWorkflow reads a workflow of this repository, parsed and as a YAML
// tree.
func readWorkflow(t *testing.T, name string) (wfFile, yaml.Node) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoLayout.Root, ".github", "workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	var wf wfFile
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	var tree yaml.Node
	if err := yaml.Unmarshal(raw, &tree); err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return wf, tree
}

// squash collapses every run of white space to one space, so a folded
// expression reads the same however its lines break.
func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

// liveJobCondition is the one condition the eval-live job runs on: a
// dispatch, or the eval-live label on a pull request whose head is a
// branch of this repository.
const liveJobCondition = "github.event_name == 'workflow_dispatch' || (github.event.label.name == 'eval-live' && github.event.pull_request.head.repo.full_name == github.repository)"

// keyCheckStep and liveRunStep are the two steps the provider keys reach.
const (
	keyCheckStep = "Check for the provider keys"
	liveRunStep  = "Live run"
)

// liveArtifactName is the artifact the eval-live workflow uploads, which
// make eval-live-import and the eval-recorded job download.
const liveArtifactName = "eval-live-set"

// secretRefs returns, for every scalar of the YAML tree that names a
// secret, where it sits (the mapping keys above it, joined by "/", with a
// step's name standing for its index) and its value.
func secretRefs(n *yaml.Node, at string, out map[string]string) {
	switch n.Kind {
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, c := range n.Content {
			where := at
			if n.Kind == yaml.SequenceNode && c.Kind == yaml.MappingNode {
				for i := 0; i+1 < len(c.Content); i += 2 {
					if c.Content[i].Value == "name" {
						where = at + "/" + c.Content[i+1].Value
					}
				}
			}
			secretRefs(c, where, out)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			secretRefs(n.Content[i+1], at+"/"+n.Content[i].Value, out)
		}
	case yaml.ScalarNode:
		if strings.Contains(n.Value, "secrets.") || strings.Contains(n.Value, "github.token") {
			out[at] = n.Value
		}
	}
}

// TestEvalLiveWorkflow holds .github/workflows/eval-live.yml to what a
// live run promises: it starts only on its label or by hand, never for a
// fork; one run at a time, never cancelled; a job timeout above the run's
// own deadline; the provider keys in the key check and the live run step
// alone; a checkout that keeps no credential; a run with no key passing
// with a notice; the runtime's host as CI's integration leg gives it;
// production's ceiling by default; the set uploaded where the import and
// the provenance check look for it; and nothing posted.
func TestEvalLiveWorkflow(t *testing.T) {
	wf, tree := readWorkflow(t, "eval-live.yml")
	if len(wf.Jobs) != 1 {
		t.Fatalf("eval-live.yml has %d jobs, want one", len(wf.Jobs))
	}
	job, ok := wf.Jobs["eval-live"]
	if !ok {
		t.Fatal("eval-live.yml has no eval-live job")
	}
	stepNamed := func(name string) wfStep {
		t.Helper()
		for _, s := range job.Steps {
			if s.Name == name {
				return s
			}
		}
		t.Fatalf("eval-live.yml has no step %q", name)
		return wfStep{}
	}

	t.Run("it starts on its label or by hand, never on pull_request_target", func(t *testing.T) {
		var triggers []string
		for name := range wf.On {
			triggers = append(triggers, name)
		}
		sort.Strings(triggers)
		if !slices.Equal(triggers, []string{"pull_request", "workflow_dispatch"}) {
			t.Fatalf("triggers %v, want pull_request and workflow_dispatch alone", triggers)
		}
		var pr struct {
			Types []string `yaml:"types"`
		}
		prNode := wf.On["pull_request"]
		if err := prNode.Decode(&pr); err != nil || !slices.Equal(pr.Types, []string{"labeled"}) {
			t.Errorf("pull_request types %v (%v), want [labeled]", pr.Types, err)
		}
		var dispatch struct {
			Inputs map[string]struct {
				Default  string `yaml:"default"`
				Required bool   `yaml:"required"`
			} `yaml:"inputs"`
		}
		dispatchNode := wf.On["workflow_dispatch"]
		if err := dispatchNode.Decode(&dispatch); err != nil {
			t.Fatal(err)
		}
		var inputs []string
		for name := range dispatch.Inputs {
			inputs = append(inputs, name)
		}
		sort.Strings(inputs)
		if !slices.Equal(inputs, []string{"cases", "ceiling-usd"}) {
			t.Fatalf("dispatch inputs %v, want ceiling-usd and cases", inputs)
		}
		if in := dispatch.Inputs["ceiling-usd"]; in.Default != fmt.Sprint(evallive.DefaultCeilingUSD) || in.Required {
			t.Errorf("ceiling-usd defaults to %q (required %v), want %d, optional", in.Default, in.Required, evallive.DefaultCeilingUSD)
		}
		if in := dispatch.Inputs["cases"]; in.Default != "" || in.Required {
			t.Errorf("cases defaults to %q (required %v), want every case, optional", in.Default, in.Required)
		}
	})

	t.Run("the job runs on a dispatch or its label, from this repository alone", func(t *testing.T) {
		if got := squash(job.If); got != liveJobCondition {
			t.Errorf("the job runs if %q, want %q", got, liveJobCondition)
		}
	})

	t.Run("it reads the repository and nothing more", func(t *testing.T) {
		if len(wf.Permissions) != 1 || wf.Permissions["contents"] != "read" {
			t.Errorf("permissions %v, want contents: read alone", wf.Permissions)
		}
		if job.Permissions != nil {
			t.Errorf("the job widens its permissions: %v", job.Permissions)
		}
	})

	t.Run("one live run at a time, never cancelled", func(t *testing.T) {
		c := wf.Concurrency
		if c == nil || c.CancelInProgress == nil || *c.CancelInProgress {
			t.Fatalf("concurrency %+v, want cancel-in-progress: false", c)
		}
		// Every run the job runs on shares the one group; any other
		// labeled event gets a group of its own.
		want := "${{ (" + liveJobCondition + ") && 'eval-live' || format('eval-live-not-run-{0}', github.run_id) }}"
		if got := squash(c.Group); got != want {
			t.Errorf("concurrency group %q, want %q", got, want)
		}
		if job.Concurrency != nil {
			t.Errorf("the job has a concurrency group of its own: %+v", job.Concurrency)
		}
	})

	t.Run("its timeout leaves the run its deadline and time to upload", func(t *testing.T) {
		limit := platform.DefaultTimeouts().EvalLiveRunDeadline + 20*time.Minute
		if got := time.Duration(job.TimeoutMinutes) * time.Minute; got <= limit {
			t.Errorf("timeout-minutes %d, want above EvalLiveRunDeadline plus 20 minutes (%s)", job.TimeoutMinutes, limit)
		}
	})

	t.Run("the keys reach the key check and the live run alone", func(t *testing.T) {
		refs := map[string]string{}
		secretRefs(&tree, "", refs)
		want := map[string]string{
			"/jobs/eval-live/steps/" + keyCheckStep + "/env/ANTHROPIC_API_KEY":     "${{ secrets.LIVE_ANTHROPIC_API_KEY }}",
			"/jobs/eval-live/steps/" + keyCheckStep + "/env/OPENAI_API_KEY":        "${{ secrets.LIVE_OPENAI_API_KEY }}",
			"/jobs/eval-live/steps/" + liveRunStep + "/env/LIVE_ANTHROPIC_API_KEY": "${{ secrets.LIVE_ANTHROPIC_API_KEY }}",
			"/jobs/eval-live/steps/" + liveRunStep + "/env/LIVE_OPENAI_API_KEY":    "${{ secrets.LIVE_OPENAI_API_KEY }}",
		}
		for at, v := range refs {
			if want[at] != v {
				t.Errorf("%s names %q; the keys belong to the key check and the live run step alone, and no GitHub token to any step", at, v)
			}
		}
		for at := range want {
			if _, ok := refs[at]; !ok {
				t.Errorf("%s does not name its key", at)
			}
		}
		if len(wf.Env) > 0 || len(job.Env) > 0 {
			t.Errorf("the workflow or the job sets an environment for every step: %v, %v", wf.Env, job.Env)
		}
	})

	t.Run("a checkout keeps no credential", func(t *testing.T) {
		checkouts := 0
		for _, s := range job.Steps {
			if !strings.HasPrefix(s.Uses, "actions/checkout@") {
				continue
			}
			checkouts++
			if s.With["persist-credentials"] != "false" {
				t.Errorf("step %q persists the checkout's credentials", s.Name)
			}
			if got := s.With["ref"]; got != "${{ github.event.pull_request.head.sha || github.sha }}" {
				t.Errorf("step %q checks out %q, want the pull request's head or the dispatched commit", s.Name, got)
			}
			if s.With["fetch-depth"] != "0" {
				t.Errorf("step %q fetches depth %q, want the full history the cases' commits are read from", s.Name, s.With["fetch-depth"])
			}
		}
		if checkouts != 1 {
			t.Errorf("%d checkouts, want one", checkouts)
		}
	})

	t.Run("a run with no key passes with a notice", func(t *testing.T) {
		first := job.Steps[0]
		if first.Name != keyCheckStep || first.ID != "keys" || first.If != "" {
			t.Fatalf("the first step is %q (id %q, if %q), want the key check, unconditional", first.Name, first.ID, first.If)
		}
		if !strings.Contains(first.Run, "::notice::") || strings.Contains(first.Run, "exit 1") {
			t.Errorf("the key check does not pass with a notice when a key is missing:\n%s", first.Run)
		}
		for _, s := range job.Steps[1:] {
			if !strings.Contains(s.If, "steps.keys.outputs.present == 'true'") {
				t.Errorf("step %q runs without the keys (if %q)", s.Name, s.If)
			}
		}
	})

	t.Run("no expression is pasted into a script", func(t *testing.T) {
		for _, s := range job.Steps {
			if strings.Contains(s.Run, "${{") {
				t.Errorf("step %q expands an expression inside its script; pass it through env", s.Name)
			}
		}
	})

	t.Run("the runtime's host is the one CI's integration leg gives the pinned binary", func(t *testing.T) {
		install := "npm install -g --allow-scripts=opencode-ai opencode-ai@" + platform.DefaultOpenCodeRuntimeVersion()
		if s := stepNamed("Install OpenCode"); strings.TrimSpace(s.Run) != install {
			t.Errorf("OpenCode is installed with %q, want %q", s.Run, install)
		}
		if s := stepNamed("Install ripgrep"); !strings.Contains(s.Run, "apt-get install") || !strings.Contains(s.Run, "ripgrep") {
			t.Errorf("ripgrep is not installed from the system's packages: %q", s.Run)
		}
		for _, s := range job.Steps {
			if strings.Contains(s.Run, "opencode.json") || strings.Contains(s.Run, ".config/opencode") {
				t.Errorf("step %q writes the runner's own OpenCode configuration", s.Name)
			}
		}
	})

	t.Run("the stamp's files are checked before the run", func(t *testing.T) {
		check := stepNamed("Check the prompts' hashes and the target")
		m := regexp.MustCompile(`-run '\^\(([A-Za-z_|]+)\)\$' \./internal/evalbench$`).FindStringSubmatch(strings.TrimSpace(check.Run))
		if m == nil {
			t.Fatalf("the check runs %q, want go test -run '^(...)$' ./internal/evalbench", check.Run)
		}
		names := strings.Split(m[1], "|")
		sort.Strings(names)
		if !slices.Equal(names, []string{"TestPromptHashes", "TestTarget_PinsTheRuntimeVersion"}) {
			t.Errorf("the check runs %v", names)
		}
		src, err := os.ReadFile(filepath.Join(repoLayout.Root, "internal", "evalbench", "prompthashes_test.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			if !strings.Contains(string(src), "\nfunc "+name+"(t *testing.T) {") {
				t.Errorf("the check names %s, which prompthashes_test.go does not hold", name)
			}
		}
		if indexOf(job.Steps, check.Name) > indexOf(job.Steps, liveRunStep) {
			t.Error("the stamp's files are checked after the live run")
		}
	})

	t.Run("the live run names its workflow run and takes production's default ceiling", func(t *testing.T) {
		s := stepNamed(liveRunStep)
		if got, want := s.Env["CEILING_USD"], fmt.Sprintf("${{ inputs.ceiling-usd || '%d' }}", evallive.DefaultCeilingUSD); got != want {
			t.Errorf("CEILING_USD is %q, want %q", got, want)
		}
		for _, arg := range []string{
			`-ceiling-usd "$CEILING_USD"`, `-run-id "$GITHUB_RUN_ID"`, `-run-attempt "$GITHUB_RUN_ATTEMPT"`,
			`-head "$(git rev-parse HEAD)"`, `-out "$RUNNER_TEMP/eval-live"`, `-cases "$CASES"`, "env -i ", `"$RUNNER_TEMP/narvi-eval" "${args[@]}"`,
		} {
			if !strings.Contains(s.Run, arg) {
				t.Errorf("the live run step lacks %s:\n%s", arg, s.Run)
			}
		}
		if s.Env["CASES"] != "${{ inputs.cases }}" {
			t.Errorf("CASES is %q", s.Env["CASES"])
		}
	})

	t.Run("the set is uploaded where the import and the provenance check look", func(t *testing.T) {
		var up wfStep
		for _, s := range job.Steps {
			if strings.HasPrefix(s.Uses, "actions/upload-artifact@") {
				up = s
			}
		}
		if up.Name == "" {
			t.Fatal("no step uploads the set")
		}
		if up.With["name"] != liveArtifactName || up.With["retention-days"] != "90" || up.With["path"] != "${{ runner.temp }}/eval-live" {
			t.Errorf("the upload is %v, want %s, 90 days, the run's directory", up.With, liveArtifactName)
		}
		if !strings.Contains(up.If, "always()") {
			t.Errorf("the set is not uploaded when the run fails after writing it (if %q)", up.If)
		}
		report := stepNamed("Report")
		if !strings.Contains(report.If, "always()") || !strings.Contains(report.Run, `"$GITHUB_STEP_SUMMARY"`) {
			t.Errorf("the report does not reach the step summary whatever the run's end: if %q", report.If)
		}
		makefile, err := os.ReadFile(filepath.Join(repoLayout.Root, "Makefile"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(makefile), "gh run download \"$$RUN\" -n "+liveArtifactName+" ") {
			t.Errorf("make eval-live-import does not download %s", liveArtifactName)
		}
	})

	t.Run("it posts nothing and pushes nothing", func(t *testing.T) {
		allowed := []string{"actions/checkout@", "actions/setup-go@", "actions/setup-node@", "actions/upload-artifact@"}
		for _, s := range job.Steps {
			if s.Uses != "" && !slices.ContainsFunc(allowed, func(p string) bool { return strings.HasPrefix(s.Uses, p) }) {
				t.Errorf("step %q uses %s", s.Name, s.Uses)
			}
			for _, word := range []string{"gh ", "git push", "curl ", "wget "} {
				if strings.Contains(s.Run, word) {
					t.Errorf("step %q runs %q", s.Name, word)
				}
			}
		}
	})
}

// TestEvalRecordedProvenanceStep holds ci.yml's eval-recorded job to its
// provenance check: actions: read added to contents: read and nothing
// else, a GitHub token in the provenance step alone, the run id read from
// the set, and the set checked by narvi-eval live verify against the
// artifact the eval-live workflow uploads.
func TestEvalRecordedProvenanceStep(t *testing.T) {
	wf, _ := readWorkflow(t, "ci.yml")
	job, ok := wf.Jobs["eval-recorded"]
	if !ok {
		t.Fatal("ci.yml has no eval-recorded job")
	}
	if len(job.Permissions) != 2 || job.Permissions["contents"] != "read" || job.Permissions["actions"] != "read" {
		t.Errorf("eval-recorded's permissions %v, want contents: read and actions: read", job.Permissions)
	}
	var step wfStep
	for _, s := range job.Steps {
		if s.Name == "Check a live set against its run" {
			step = s
		} else if _, ok := s.Env["GH_TOKEN"]; ok {
			t.Errorf("step %q holds a GitHub token", s.Name)
		}
	}
	if step.Name == "" {
		t.Fatal("eval-recorded has no provenance step")
	}
	if step.Env["GH_TOKEN"] != "${{ github.token }}" || step.If != "${{ !cancelled() }}" {
		t.Errorf("the provenance step's env %v, if %q", step.Env, step.If)
	}
	for _, part := range []string{
		"git diff --name-only HEAD^1 HEAD -- evals/recorded",
		`jq -er '.live.runId`,
		`gh api "repos/$GITHUB_REPOSITORY/actions/runs/$run"`,
		`gh run download "$run" -R "$GITHUB_REPOSITORY" -n ` + liveArtifactName + " ",
		`live verify -artifact "$RUNNER_TEMP/eval-live-artifact" -set evals/recorded -run-json "$RUNNER_TEMP/eval-live-run.json"`,
	} {
		if !strings.Contains(step.Run, part) {
			t.Errorf("the provenance step lacks %s:\n%s", part, step.Run)
		}
	}
	if strings.Contains(step.Run, "${{") {
		t.Error("the provenance step expands an expression inside its script")
	}
}

func indexOf(steps []wfStep, name string) int {
	return slices.IndexFunc(steps, func(s wfStep) bool { return s.Name == name })
}
