package evalbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"

	"github.com/narvidev/narvi/internal/domain/evalscore"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// Where a recorded set comes from.
const (
	// SourceLive marks a set a live run produced.
	SourceLive = "live"
	// SourceSeed marks hand-written payloads no reviewer produced: such a
	// set proves the harness and is never measured, whatever its stamp.
	SourceSeed = "seed"
)

// RecordedSet is what one run of the bench produced: per case, the
// verdict payload the reviewer posted and its passes' outputs, under one
// stamp. Recorded mode replays it; it never calls a model.
type RecordedSet struct {
	// Source is SourceLive or SourceSeed.
	Source string
	Stamp  evalscore.Stamp
	Runs   []RecordedRun
}

// RecordedRun is one case's recorded run.
type RecordedRun struct {
	CaseID string
	// CaseHash and Head are the case as it ran (CaseHash, Case.Head): a run
	// of a case that changed since measures nothing.
	CaseHash string
	Head     string
	// ReviewDepth is the depth the server resolved for the run's turn
	// (verdictwire.ServerFacts). Whether the prompt asked for finding
	// sources is not recorded: replay reads it off the current prompt.
	ReviewDepth reviewtriage.ReviewDepth
	// Model, Effort and CounterReviewerModel are what the run ran at its
	// depth; they must equal the set's stamp for that depth
	// (evalscore.Stamp.ForDepth), CounterReviewerModel "" on a light run.
	Model                string
	Effort               string
	CounterReviewerModel string
	// Verdict is the payload the reviewer posted, byte for byte; nil when
	// it posted none.
	Verdict []byte
	// Passes are the review passes' outputs (the fact-check, the
	// counter-review, the architecture recap), as the run captured them.
	Passes []PassOutput
}

// PassOutput is one review pass's output.
type PassOutput struct {
	Name   string `json:"name"`
	Output string `json:"output"`
}

// Runner produces a recorded set by running the review on each case. The
// live mode implements it against a real runtime and model; recorded mode
// never calls one, it replays the set a Runner stored.
type Runner interface {
	Run(ctx context.Context, cases []Case) (RecordedSet, error)
}

// On disk, a recorded set is a directory holding set.json and, per run, a
// directory named after the case holding passes.json and, when the run's
// verdictPosted is true, verdict.json: the exact bytes posted. A run
// directory that is missing, or whose verdict.json disagrees with
// verdictPosted, is refused rather than read as "no verdict".
const (
	setFile     = "set.json"
	verdictFile = "verdict.json"
	passesFile  = "passes.json"
)

type setJSON struct {
	Source string          `json:"source"`
	Stamp  evalscore.Stamp `json:"stamp"`
	Runs   []runJSON       `json:"runs"`
}

type runJSON struct {
	CaseID               string `json:"caseId"`
	CaseHash             string `json:"caseHash"`
	Head                 string `json:"head"`
	ReviewDepth          string `json:"reviewDepth"`
	Model                string `json:"model"`
	Effort               string `json:"effort"`
	CounterReviewerModel string `json:"counterReviewerModel"`
	VerdictPosted        bool   `json:"verdictPosted"`
}

type passesJSON struct {
	Passes []PassOutput `json:"passes"`
}

var (
	caseHashPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	headPattern     = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// checkRunAgainstStamp refuses a run whose model, effort or
// counter-reviewer model is not the stamp's for its depth.
func checkRunAgainstStamp(r runJSON, stamp evalscore.Stamp) error {
	model, effort, counterReviewer, ok := stamp.ForDepth(r.ReviewDepth)
	if !ok || r.Model != model || r.Effort != effort || r.CounterReviewerModel != counterReviewer {
		return fmt.Errorf("evalbench: recorded run of case %q ran %s at %q, effort %q, counter-reviewer %q; the set's stamp for that depth says %q, %q, %q",
			r.CaseID, r.ReviewDepth, r.Model, r.Effort, r.CounterReviewerModel, model, effort, counterReviewer)
	}
	return nil
}

func checkRun(r runJSON) error {
	switch {
	case r.CaseID == "":
		return errors.New("evalbench: recorded run without a case id")
	case !caseHashPattern.MatchString(r.CaseHash):
		return fmt.Errorf("evalbench: recorded run of case %q has case hash %q, want sha256:<64 hex>", r.CaseID, r.CaseHash)
	case !headPattern.MatchString(r.Head):
		return fmt.Errorf("evalbench: recorded run of case %q has head %q, want a full commit id", r.CaseID, r.Head)
	}
	depth := reviewtriage.ReviewDepth(r.ReviewDepth)
	if depth != reviewtriage.DepthLight && depth != reviewtriage.DepthDeep {
		return fmt.Errorf("evalbench: recorded run of case %q has review depth %q, want light or deep", r.CaseID, r.ReviewDepth)
	}
	return nil
}

func checkSource(source string) error {
	if source != SourceLive && source != SourceSeed {
		return fmt.Errorf("evalbench: recorded set's source is %q, want %q or %q", source, SourceLive, SourceSeed)
	}
	return nil
}

// LoadRecordedSet reads the recorded set in dir. It refuses an unknown
// source, a stamp missing a field, a malformed run, two runs of one case,
// a missing run directory or passes.json, a verdict.json that disagrees
// with verdictPosted, and a directory under dir no run names.
func LoadRecordedSet(dir string) (RecordedSet, error) {
	raw, err := os.ReadFile(filepath.Join(dir, setFile))
	if err != nil {
		return RecordedSet{}, fmt.Errorf("evalbench: read recorded set: %w", err)
	}
	var sj setJSON
	if err := decodeStrict(raw, &sj); err != nil {
		return RecordedSet{}, fmt.Errorf("evalbench: decode %s: %w", filepath.Join(dir, setFile), err)
	}
	if err := checkSource(sj.Source); err != nil {
		return RecordedSet{}, err
	}
	if missing := sj.Stamp.Missing(); len(missing) > 0 {
		return RecordedSet{}, fmt.Errorf("evalbench: recorded set's stamp lacks %v", missing)
	}
	set := RecordedSet{Source: sj.Source, Stamp: sj.Stamp}
	named := make(map[string]bool, len(sj.Runs))
	for _, r := range sj.Runs {
		if err := checkRun(r); err != nil {
			return RecordedSet{}, err
		}
		if err := checkRunAgainstStamp(r, sj.Stamp); err != nil {
			return RecordedSet{}, err
		}
		if named[r.CaseID] {
			return RecordedSet{}, fmt.Errorf("evalbench: two recorded runs of case %q", r.CaseID)
		}
		named[r.CaseID] = true
		run := RecordedRun{CaseID: r.CaseID, CaseHash: r.CaseHash, Head: r.Head, ReviewDepth: reviewtriage.ReviewDepth(r.ReviewDepth),
			Model: r.Model, Effort: r.Effort, CounterReviewerModel: r.CounterReviewerModel}
		caseDir := filepath.Join(dir, r.CaseID)
		passesRaw, err := os.ReadFile(filepath.Join(caseDir, passesFile))
		if err != nil {
			return RecordedSet{}, fmt.Errorf("evalbench: recorded run of case %q: %w", r.CaseID, err)
		}
		var pj passesJSON
		if err := decodeStrict(passesRaw, &pj); err != nil {
			return RecordedSet{}, fmt.Errorf("evalbench: decode %s: %w", filepath.Join(caseDir, passesFile), err)
		}
		run.Passes = pj.Passes
		verdict, err := os.ReadFile(filepath.Join(caseDir, verdictFile))
		switch {
		case err == nil && !r.VerdictPosted:
			return RecordedSet{}, fmt.Errorf("evalbench: recorded run of case %q holds %s but says no verdict was posted", r.CaseID, verdictFile)
		case errors.Is(err, fs.ErrNotExist) && r.VerdictPosted:
			return RecordedSet{}, fmt.Errorf("evalbench: recorded run of case %q says a verdict was posted but holds no %s", r.CaseID, verdictFile)
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return RecordedSet{}, fmt.Errorf("evalbench: read the verdict of case %q: %w", r.CaseID, err)
		case err == nil:
			run.Verdict = verdict
		}
		set.Runs = append(set.Runs, run)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return RecordedSet{}, fmt.Errorf("evalbench: list recorded set: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() && !named[e.Name()] {
			return RecordedSet{}, fmt.Errorf("evalbench: recorded set holds %s/, which no run in %s names", e.Name(), setFile)
		}
	}
	sort.Slice(set.Runs, func(i, j int) bool { return set.Runs[i].CaseID < set.Runs[j].CaseID })
	return set, nil
}

// WriteRecordedSet stores set in dir, which must not exist yet: a set is
// written whole, never merged into an older one.
func WriteRecordedSet(dir string, set RecordedSet) error {
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("evalbench: %s already exists; a recorded set is written whole into a new directory", dir)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("evalbench: stat %s: %w", dir, err)
	}
	if err := checkSource(set.Source); err != nil {
		return err
	}
	if missing := set.Stamp.Missing(); len(missing) > 0 {
		return fmt.Errorf("evalbench: stamp lacks %v", missing)
	}
	runs := append([]RecordedRun(nil), set.Runs...)
	sort.Slice(runs, func(i, j int) bool { return runs[i].CaseID < runs[j].CaseID })
	sj := setJSON{Source: set.Source, Stamp: set.Stamp, Runs: []runJSON{}}
	for _, r := range runs {
		rj := runJSON{CaseID: r.CaseID, CaseHash: r.CaseHash, Head: r.Head, ReviewDepth: string(r.ReviewDepth),
			Model: r.Model, Effort: r.Effort, CounterReviewerModel: r.CounterReviewerModel, VerdictPosted: r.Verdict != nil}
		if err := checkRun(rj); err != nil {
			return err
		}
		if err := checkRunAgainstStamp(rj, set.Stamp); err != nil {
			return err
		}
		sj.Runs = append(sj.Runs, rj)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("evalbench: create %s: %w", dir, err)
	}
	if err := writeJSON(filepath.Join(dir, setFile), sj); err != nil {
		return err
	}
	for _, r := range runs {
		caseDir := filepath.Join(dir, r.CaseID)
		if err := os.Mkdir(caseDir, 0o755); err != nil {
			return fmt.Errorf("evalbench: create %s: %w", caseDir, err)
		}
		if r.Verdict != nil {
			if err := os.WriteFile(filepath.Join(caseDir, verdictFile), r.Verdict, 0o644); err != nil {
				return fmt.Errorf("evalbench: write verdict of %s: %w", r.CaseID, err)
			}
		}
		passes := r.Passes
		if passes == nil {
			passes = []PassOutput{}
		}
		if err := writeJSON(filepath.Join(caseDir, passesFile), passesJSON{Passes: passes}); err != nil {
			return err
		}
	}
	return nil
}

// decodeStrict decodes exactly one JSON value into v, refusing unknown
// fields and anything but white space after the value.
func decodeStrict(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after the JSON value")
	}
	return nil
}

func writeJSON(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("evalbench: encode %s: %w", path, err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		return fmt.Errorf("evalbench: write %s: %w", path, err)
	}
	return nil
}
