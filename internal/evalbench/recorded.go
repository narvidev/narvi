package evalbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/narvidev/narvi/internal/domain/evalscore"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// RecordedSet is what one run of the bench produced: per case, the
// verdict payload the reviewer posted and its passes' outputs, under one
// stamp. Recorded mode replays it; it never calls a model.
type RecordedSet struct {
	Stamp evalscore.Stamp
	Runs  []RecordedRun
}

// RecordedRun is one case's recorded run.
type RecordedRun struct {
	CaseID string
	// ReviewDepth and SourceInstructed are the facts the server would
	// have read from the dispatched turn (verdictwire.ServerFacts).
	ReviewDepth      reviewtriage.ReviewDepth
	SourceInstructed bool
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

// On disk, a recorded set is a directory holding set.json and, per case
// run, a directory named after the case holding verdict.json (the exact
// bytes posted; absent when no verdict was posted) and passes.json.
const (
	setFile     = "set.json"
	verdictFile = "verdict.json"
	passesFile  = "passes.json"
)

type setJSON struct {
	Stamp evalscore.Stamp `json:"stamp"`
	Runs  []runJSON       `json:"runs"`
}

type runJSON struct {
	CaseID           string `json:"caseId"`
	ReviewDepth      string `json:"reviewDepth"`
	SourceInstructed bool   `json:"sourceInstructed"`
}

type passesJSON struct {
	Passes []PassOutput `json:"passes"`
}

// LoadRecordedSet reads the recorded set in dir. It refuses a stamp
// missing a field, a run without a case id or with an unknown depth, two
// runs of one case, and a directory under dir no run names.
func LoadRecordedSet(dir string) (RecordedSet, error) {
	raw, err := os.ReadFile(filepath.Join(dir, setFile))
	if err != nil {
		return RecordedSet{}, fmt.Errorf("evalbench: read recorded set: %w", err)
	}
	var sj setJSON
	if err := decodeStrict(raw, &sj); err != nil {
		return RecordedSet{}, fmt.Errorf("evalbench: decode %s: %w", filepath.Join(dir, setFile), err)
	}
	if missing := sj.Stamp.Missing(); len(missing) > 0 {
		return RecordedSet{}, fmt.Errorf("evalbench: recorded set's stamp lacks %v", missing)
	}
	set := RecordedSet{Stamp: sj.Stamp}
	named := make(map[string]bool, len(sj.Runs))
	for _, r := range sj.Runs {
		switch {
		case r.CaseID == "":
			return RecordedSet{}, errors.New("evalbench: recorded run without a case id")
		case named[r.CaseID]:
			return RecordedSet{}, fmt.Errorf("evalbench: two recorded runs of case %q", r.CaseID)
		}
		depth := reviewtriage.ReviewDepth(r.ReviewDepth)
		if depth != reviewtriage.DepthLight && depth != reviewtriage.DepthDeep {
			return RecordedSet{}, fmt.Errorf("evalbench: recorded run of case %q has review depth %q, want light or deep", r.CaseID, r.ReviewDepth)
		}
		named[r.CaseID] = true
		run := RecordedRun{CaseID: r.CaseID, ReviewDepth: depth, SourceInstructed: r.SourceInstructed}
		caseDir := filepath.Join(dir, r.CaseID)
		run.Verdict, err = readOptional(filepath.Join(caseDir, verdictFile))
		if err != nil {
			return RecordedSet{}, err
		}
		passesRaw, err := readOptional(filepath.Join(caseDir, passesFile))
		if err != nil {
			return RecordedSet{}, err
		}
		if passesRaw != nil {
			var pj passesJSON
			if err := decodeStrict(passesRaw, &pj); err != nil {
				return RecordedSet{}, fmt.Errorf("evalbench: decode %s: %w", filepath.Join(caseDir, passesFile), err)
			}
			run.Passes = pj.Passes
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
	if missing := set.Stamp.Missing(); len(missing) > 0 {
		return fmt.Errorf("evalbench: stamp lacks %v", missing)
	}
	runs := append([]RecordedRun(nil), set.Runs...)
	sort.Slice(runs, func(i, j int) bool { return runs[i].CaseID < runs[j].CaseID })
	sj := setJSON{Stamp: set.Stamp, Runs: []runJSON{}}
	for _, r := range runs {
		sj.Runs = append(sj.Runs, runJSON{CaseID: r.CaseID, ReviewDepth: string(r.ReviewDepth), SourceInstructed: r.SourceInstructed})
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
		if len(r.Passes) > 0 {
			if err := writeJSON(filepath.Join(caseDir, passesFile), passesJSON{Passes: r.Passes}); err != nil {
				return err
			}
		}
	}
	return nil
}

func readOptional(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("evalbench: read %s: %w", path, err)
	}
	return raw, nil
}

func decodeStrict(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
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
