package evalbench_test

import (
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/evalbench"
)

// TestParseWorkflowRun reads GitHub's record of a workflow run as the REST
// API returns it, ignoring the fields it does not name, and refuses what
// is not one JSON object.
func TestParseWorkflowRun(t *testing.T) {
	head := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name    string
		raw     string
		want    evalbench.WorkflowRun
		wantErr string
	}{
		{
			name: "a run of this repository",
			raw: `{"id": 49848690700, "name": "eval-live", "path": ".github/workflows/eval-live.yml", "event": "pull_request", "status": "completed",
				"conclusion": "success", "head_sha": "` + head + `", "run_attempt": 1, "head_branch": "ci/x",
				"repository": {"id": 1, "full_name": "owner/repo"}, "head_repository": {"id": 1, "full_name": "owner/repo"}}`,
			want: evalbench.WorkflowRun{ID: 49848690700, Path: evalbench.LiveWorkflowPath, Event: "pull_request", Status: "completed",
				HeadSHA: head, Repository: "owner/repo", HeadRepository: "owner/repo"},
		},
		{
			name: "a head repository GitHub no longer reports",
			raw:  `{"id": 7, "path": ".github/workflows/eval-live.yml", "repository": {"full_name": "owner/repo"}, "head_repository": null}`,
			want: evalbench.WorkflowRun{ID: 7, Path: evalbench.LiveWorkflowPath, Repository: "owner/repo"},
		},
		{name: "two values", raw: `{"id": 7} {"id": 8}`, wantErr: "more than one JSON value"},
		{name: "not JSON", raw: `<html>`, wantErr: "decode the workflow run's record"},
		{name: "a list", raw: `[{"id": 7}]`, wantErr: "decode the workflow run's record"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := evalbench.ParseWorkflowRun([]byte(tc.raw))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("ParseWorkflowRun = %+v, %v; want an error containing %q", got, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("ParseWorkflowRun = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestCheckLiveProvenance: a run vouches for a live block only when it is
// the run the block names, of the eval-live workflow, in the repository
// the caller names and on its own branches, started by a dispatch or a
// label, on the commit the block names, and completed.
func TestCheckLiveProvenance(t *testing.T) {
	head := strings.Repeat("a", 40)
	live := &evalbench.LiveRun{RunID: 7, RunAttempt: 1, Workflow: evalbench.LiveWorkflow, HeadSHA: head}
	good := evalbench.WorkflowRun{ID: 7, Path: evalbench.LiveWorkflowPath, Event: "workflow_dispatch", Status: "completed",
		HeadSHA: head, Repository: "owner/repo", HeadRepository: "owner/repo"}
	for _, tc := range []struct {
		name    string
		live    *evalbench.LiveRun
		edit    func(*evalbench.WorkflowRun)
		repo    string
		wantErr string
	}{
		{name: "a dispatch", live: live},
		{name: "a label", live: live, edit: func(r *evalbench.WorkflowRun) { r.Event = "pull_request" }},
		{name: "no live block", wantErr: "carries no live block"},
		{name: "another run", live: live, edit: func(r *evalbench.WorkflowRun) { r.ID = 8 }, wantErr: "is of run 8; the set names run 7"},
		{name: "another workflow", live: live, edit: func(r *evalbench.WorkflowRun) { r.Path = ".github/workflows/ci.yml" }, wantErr: "is a run of"},
		{name: "a fork's head", live: live, edit: func(r *evalbench.WorkflowRun) { r.HeadRepository = "fork/repo" }, wantErr: "own branches"},
		{name: "no head repository", live: live, edit: func(r *evalbench.WorkflowRun) { r.HeadRepository = "" }, wantErr: "own branches"},
		{name: "no repository", live: live, edit: func(r *evalbench.WorkflowRun) { r.Repository, r.HeadRepository = "", "" }, wantErr: `ran in "", not in owner/repo`},
		{name: "pull_request_target", live: live, edit: func(r *evalbench.WorkflowRun) { r.Event = "pull_request_target" }, wantErr: `started by "pull_request_target"`},
		{name: "another commit", live: live, edit: func(r *evalbench.WorkflowRun) { r.HeadSHA = strings.Repeat("b", 40) }, wantErr: "the set says it measured"},
		{name: "not completed", live: live, edit: func(r *evalbench.WorkflowRun) { r.Status = "queued" }, wantErr: "not completed"},
		{name: "a run of another repository, from its own branches", live: live,
			edit: func(r *evalbench.WorkflowRun) { r.Repository, r.HeadRepository = "someone/fork", "someone/fork" }, wantErr: `ran in "someone/fork", not in owner/repo`},
		{name: "no repository named", live: live, repo: "-", wantErr: "names no repository"},
		{name: "a repository named without its owner", live: live, repo: "repo", wantErr: "names no repository"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := good
			if tc.edit != nil {
				tc.edit(&run)
			}
			repo := "owner/repo"
			switch tc.repo {
			case "":
			case "-":
				repo = ""
			default:
				repo = tc.repo
			}
			err := evalbench.CheckLiveProvenance(tc.live, run, repo)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("CheckLiveProvenance = %v, want an error containing %q", err, tc.wantErr)
			}
		})
	}
}
