package evalbench

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// A live set's way from its run to the repository (evals/README.md,
// "Running a live run"): the eval-live workflow uploads the directory
// RunLive wrote as one artifact; ImportLiveSet replaces evals/recorded/
// with the set it holds, after checking which run it came from and that
// it measures the code it is imported into; VerifyLiveSet, in CI's
// eval-recorded job, checks that a committed live set is, byte for byte,
// the set its run uploaded. Neither downloads anything: `make
// eval-live-import` and the CI step fetch the artifact and GitHub's record
// of the run with gh, and hand both over as files.

// LiveWorkflowPath is the eval-live workflow's file, as GitHub names the
// workflow of a run.
const LiveWorkflowPath = ".github/workflows/eval-live.yml"

// liveSetDir is the directory a live run writes its set into, under its
// output directory, and so where the run's artifact holds it.
const liveSetDir = "recorded"

// The events a run of the eval-live workflow starts on: a dispatch, or the
// eval-live label on a pull request.
const (
	eventDispatch    = "workflow_dispatch"
	eventPullRequest = "pull_request"
)

// WorkflowRun is the part of GitHub's record of a workflow run (the REST
// API's GET /repos/{owner}/{repo}/actions/runs/{run_id}) a live set's
// provenance is checked against.
type WorkflowRun struct {
	ID int64
	// Path is the run's workflow file.
	Path string
	// Event is what started the run.
	Event string
	// Status is "completed" once the run ended.
	Status string
	// HeadSHA is the commit the run was started on: the pull request's
	// head for a label, the branch's head for a dispatch.
	HeadSHA string
	// Repository is the repository the run ran in; HeadRepository the one
	// its head commit came from, "" when GitHub reports none.
	Repository     string
	HeadRepository string
}

type workflowRunJSON struct {
	ID             int64        `json:"id"`
	Path           string       `json:"path"`
	Event          string       `json:"event"`
	Status         string       `json:"status"`
	HeadSHA        string       `json:"head_sha"`
	Repository     *repoNameRef `json:"repository"`
	HeadRepository *repoNameRef `json:"head_repository"`
}

type repoNameRef struct {
	FullName string `json:"full_name"`
}

// ParseWorkflowRun reads GitHub's record of a workflow run, one JSON
// object; fields it does not name are ignored, as the API returns many.
func ParseWorkflowRun(raw []byte) (WorkflowRun, error) {
	var j workflowRunJSON
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&j); err != nil {
		return WorkflowRun{}, fmt.Errorf("evalbench: decode the workflow run's record: %w", err)
	}
	if dec.More() {
		return WorkflowRun{}, errors.New("evalbench: the workflow run's record holds more than one JSON value")
	}
	run := WorkflowRun{ID: j.ID, Path: j.Path, Event: j.Event, Status: j.Status, HeadSHA: j.HeadSHA}
	if j.Repository != nil {
		run.Repository = j.Repository.FullName
	}
	if j.HeadRepository != nil {
		run.HeadRepository = j.HeadRepository.FullName
	}
	return run, nil
}

// repoPattern is a repository's owner/name, as GitHub writes full_name.
var repoPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// CheckLiveProvenance refuses a live block that run, GitHub's record of the
// run it names, does not vouch for as a run of repo, this repository
// (owner/name), which the caller names rather than reads from the record:
// another run; a run of another workflow; a run in another repository; a
// run whose head came from another repository (a fork's pull request runs
// that repository's copy of the workflow, which could upload any set); a
// run started by another event; a run on another commit than the one the
// set says it measured; a run not yet completed.
func CheckLiveProvenance(l *LiveRun, run WorkflowRun, repo string) error {
	switch {
	case !repoPattern.MatchString(repo):
		return fmt.Errorf("evalbench: %q names no repository; want owner/name", repo)
	case l == nil:
		return errors.New("evalbench: the set carries no live block, so no run vouches for it")
	case run.ID != l.RunID:
		return fmt.Errorf("evalbench: the workflow run's record is of run %d; the set names run %d", run.ID, l.RunID)
	case run.Path != LiveWorkflowPath:
		return fmt.Errorf("evalbench: run %d is a run of %q, not of %s", run.ID, run.Path, LiveWorkflowPath)
	case run.Repository != repo:
		return fmt.Errorf("evalbench: run %d ran in %q, not in %s", run.ID, run.Repository, repo)
	case run.HeadRepository != repo:
		return fmt.Errorf("evalbench: run %d ran a head from %q; a live set comes only from a run on %s's own branches", run.ID, run.HeadRepository, repo)
	case run.Event != eventDispatch && run.Event != eventPullRequest:
		return fmt.Errorf("evalbench: run %d was started by %q; the eval-live workflow runs on a dispatch or on its label", run.ID, run.Event)
	case run.HeadSHA != l.HeadSHA:
		return fmt.Errorf("evalbench: run %d was started on %s; the set says it measured %s", run.ID, run.HeadSHA, l.HeadSHA)
	case run.Status != "completed":
		return fmt.Errorf("evalbench: run %d is %q, not completed", run.ID, run.Status)
	}
	return nil
}

// ImportLiveSet replaces the recorded set at l with the set the eval-live
// run runID of repo uploaded, downloaded into from, once it holds: the
// artifact's set loads; it is a live set, of run runID, which run (GitHub's
// record of it) vouches for as a run of repo; it measures the code at l (its stamp equals the
// current values and the target names every field); and it holds exactly
// the files of a recorded set, each a regular file. The files are copied
// byte for byte, so VerifyLiveSet later finds the artifact's bytes. It
// returns the set imported.
func ImportLiveSet(l Layout, from string, runID int64, run WorkflowRun, repo string) (RecordedSet, error) {
	src := filepath.Join(from, liveSetDir)
	set, err := LoadRecordedSet(src)
	if err != nil {
		return RecordedSet{}, fmt.Errorf("evalbench: the artifact's set: %w", err)
	}
	if set.Source != SourceLive || set.Live == nil {
		return RecordedSet{}, fmt.Errorf("evalbench: the artifact holds a %s set; only a live run's set is imported", set.Source)
	}
	if set.Live.RunID != runID {
		return RecordedSet{}, fmt.Errorf("evalbench: the artifact's set comes from run %d, not run %d", set.Live.RunID, runID)
	}
	if err := CheckLiveProvenance(set.Live, run, repo); err != nil {
		return RecordedSet{}, err
	}
	current, err := CurrentStamp(l)
	if err != nil {
		return RecordedSet{}, err
	}
	if reasons := NotMeasuredReasons(set, current); len(reasons) > 0 {
		return RecordedSet{}, fmt.Errorf("evalbench: the set of run %d would measure nothing here: %s; import it into the commit it measured, or run the bench again", runID, strings.Join(reasons, "; "))
	}
	files, err := listTree(src)
	if err != nil {
		return RecordedSet{}, fmt.Errorf("evalbench: the artifact's set: %w", err)
	}
	if err := sameNames(setFiles(set), files, "a recorded set", "the artifact's set"); err != nil {
		return RecordedSet{}, err
	}

	dst := l.Recorded()
	tmp, err := os.MkdirTemp(filepath.Dir(dst), ".recorded-import-")
	if err != nil {
		return RecordedSet{}, fmt.Errorf("evalbench: create the import's directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	staged := filepath.Join(tmp, "recorded")
	for _, name := range files {
		raw, err := os.ReadFile(filepath.Join(src, filepath.FromSlash(name)))
		if err != nil {
			return RecordedSet{}, fmt.Errorf("evalbench: read the artifact's %s: %w", name, err)
		}
		to := filepath.Join(staged, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return RecordedSet{}, fmt.Errorf("evalbench: create %s: %w", filepath.Dir(to), err)
		}
		if err := os.WriteFile(to, raw, 0o644); err != nil {
			return RecordedSet{}, fmt.Errorf("evalbench: write %s: %w", to, err)
		}
	}
	if err := compareTrees(src, staged); err != nil {
		return RecordedSet{}, err
	}
	old := filepath.Join(tmp, "previous")
	if err := os.Rename(dst, old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return RecordedSet{}, fmt.Errorf("evalbench: move the previous set aside: %w", err)
	}
	if err := os.Rename(staged, dst); err != nil {
		if _, statErr := os.Stat(old); statErr == nil {
			if restoreErr := os.Rename(old, dst); restoreErr != nil {
				err = errors.Join(err, restoreErr)
			}
		}
		return RecordedSet{}, fmt.Errorf("evalbench: put the imported set in place: %w", err)
	}
	return set, nil
}

// VerifyLiveSet checks that the committed live set in setDir is the one
// its run uploaded: run (GitHub's record of the run the set names) vouches
// for it as a run of repo (CheckLiveProvenance), and artifact, that run's downloaded
// artifact, holds the same files, byte for byte, with no file more or
// less.
func VerifyLiveSet(artifact, setDir string, run WorkflowRun, repo string) error {
	set, err := LoadRecordedSet(setDir)
	if err != nil {
		return err
	}
	if set.Source != SourceLive {
		return fmt.Errorf("evalbench: %s holds a %s set; only a live set has a run to check it against", setDir, set.Source)
	}
	if err := CheckLiveProvenance(set.Live, run, repo); err != nil {
		return err
	}
	return compareTrees(filepath.Join(artifact, liveSetDir), setDir)
}

// LiveRunIDOf reads the recorded set in setDir as recorded mode does
// (LoadRecordedSet, keys matched exactly) and returns the id of the run
// that produced it when it is a live set, 0 when it is a seed. The
// eval-recorded job asks it which run's artifact to check a set against,
// so it decides "live" by the same reading the replay measures by.
func LiveRunIDOf(setDir string) (int64, error) {
	set, err := LoadRecordedSet(setDir)
	if err != nil {
		return 0, err
	}
	if set.Source != SourceLive {
		return 0, nil
	}
	return set.Live.RunID, nil
}

// setFiles are the files a recorded set consists of, slash-separated and
// sorted: set.json, and per run its passes.json and, when it posted one,
// its verdict.json.
func setFiles(set RecordedSet) []string {
	files := []string{setFile}
	for _, r := range set.Runs {
		files = append(files, path.Join(r.CaseID, passesFile))
		if r.Verdict != nil {
			files = append(files, path.Join(r.CaseID, verdictFile))
		}
	}
	sort.Strings(files)
	return files
}

// listTree returns every file under root, slash-separated and sorted. It
// refuses a root that is not a directory, and any entry that is neither a
// directory nor a regular file (a link, a device), so a copy or a
// comparison never follows one.
func listTree(root string) ([]string, error) {
	info, err := os.Lstat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", root)
	}
	var files []string
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root || d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

// sameNames refuses got unless it names exactly the files want names.
func sameNames(want, got []string, wantName, gotName string) error {
	missing, extra := difference(want, got), difference(got, want)
	var problems []string
	if len(missing) > 0 {
		problems = append(problems, fmt.Sprintf("%s lacks %s", gotName, strings.Join(missing, ", ")))
	}
	if len(extra) > 0 {
		problems = append(problems, fmt.Sprintf("%s holds %s, which %s does not", gotName, strings.Join(extra, ", "), wantName))
	}
	if len(problems) > 0 {
		return fmt.Errorf("evalbench: %s", strings.Join(problems, "; "))
	}
	return nil
}

// compareTrees refuses got unless it holds the files want holds, no file
// more or less, each with the same bytes.
func compareTrees(want, got string) error {
	wantFiles, err := listTree(want)
	if err != nil {
		return fmt.Errorf("evalbench: the run's artifact: %w", err)
	}
	gotFiles, err := listTree(got)
	if err != nil {
		return fmt.Errorf("evalbench: the committed set: %w", err)
	}
	if err := sameNames(wantFiles, gotFiles, "the run's artifact", "the committed set"); err != nil {
		return err
	}
	var differ []string
	for _, name := range wantFiles {
		a, err := os.ReadFile(filepath.Join(want, filepath.FromSlash(name)))
		if err != nil {
			return fmt.Errorf("evalbench: read the run's %s: %w", name, err)
		}
		b, err := os.ReadFile(filepath.Join(got, filepath.FromSlash(name)))
		if err != nil {
			return fmt.Errorf("evalbench: read the committed %s: %w", name, err)
		}
		if !bytes.Equal(a, b) {
			differ = append(differ, name)
		}
	}
	if len(differ) > 0 {
		return fmt.Errorf("evalbench: the committed set differs from the run's artifact in %s", strings.Join(differ, ", "))
	}
	return nil
}

// difference returns the names of a not in b, in a's order.
func difference(a, b []string) []string {
	in := make(map[string]bool, len(b))
	for _, s := range b {
		in[s] = true
	}
	var out []string
	for _, s := range a {
		if !in[s] {
			out = append(out, s)
		}
	}
	return out
}
