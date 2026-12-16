// Package evalbench is the review bench's harness (§21.5): it loads the
// cases under evals/cases/, replays a recorded set through the same
// parsing path the verdict endpoint uses (internal/adapters/inbound/
// verdictwire), scores it with internal/domain/evalscore, compares it with
// a stored baseline, and renders one Markdown report. Recorded mode needs
// no key and no network: it reads files and calls no model. Live mode
// (RunLive) runs the cases through an Executor under a spend ceiling and
// writes the next recorded set, which recorded mode replays.
//
// A recorded result measures the review only under the stamp it was
// recorded with (evalscore.Stamp), from a live run, on the cases as they
// were when it ran. When the set's stamp differs from the current values
// (CurrentStamp), when the target names no model or effort yet, or when
// the set is a seed, every case reads "not measured", never "no
// regression"; a run whose case changed since reads "not measured" too.
package evalbench

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/narvidev/narvi/internal/domain/evalscore"
)

// Layout locates the bench's files under a repository root.
type Layout struct {
	Root string
}

// Cases is the directory of case files.
func (l Layout) Cases() string { return filepath.Join(l.Root, "evals", "cases") }

// CaseSchema is the case files' JSON Schema.
func (l Layout) CaseSchema() string { return filepath.Join(l.Root, "evals", "case.schema.json") }

// Recorded is the recorded set recorded mode replays.
func (l Layout) Recorded() string { return filepath.Join(l.Root, "evals", "recorded") }

// Baselines is the directory of stored baselines.
func (l Layout) Baselines() string { return filepath.Join(l.Root, "evals", "baselines") }

// DefaultBaseline is the baseline a run is compared with by default.
func (l Layout) DefaultBaseline() string { return filepath.Join(l.Baselines(), "baseline.json") }

// PromptHashes is the committed hash of every rendered review prompt.
func (l Layout) PromptHashes() string { return filepath.Join(l.Root, "evals", "prompt-hashes.json") }

// Target names the model, effort and runtime the bench measures.
func (l Layout) Target() string { return filepath.Join(l.Root, "evals", "target.json") }

// Options configures a recorded run.
type Options struct {
	Layout Layout
	// Baseline is the baseline file to compare with. Empty means
	// Layout.DefaultBaseline when that file exists, and no comparison when
	// it does not.
	Baseline string
}

// Result is a recorded run's outcome.
type Result struct {
	// SetDir and BaselinePath are reported relative to the root. SetDir
	// is "" when a live run wrote no set (a local run, with no run id).
	SetDir       string
	SetSource    string
	SetStamp     evalscore.Stamp
	CurrentStamp evalscore.Stamp
	// StampDiffers lists the stamp fields that differ.
	StampDiffers []string
	// NotMeasured says why the set as a whole measures nothing; empty
	// means it measures the current code, case by case.
	NotMeasured []string
	Cases       []Case
	Replays     []CaseReplay
	Summary     evalscore.Summary
	// BaselinePath is "" when no baseline was compared.
	BaselinePath  string
	BaselineStamp evalscore.Stamp
	Comparisons   []evalscore.Comparison
	// Live is the set's live block, nil for a seed.
	Live *LiveRun
	// Executed is set when this process ran the cases (RunLive) rather
	// than replaying a set it found; LiveNotes then says, by case id,
	// what the report must add about a measured case's execution: a turn
	// that reached the case deadline, an executor's error after a verdict
	// was posted. A case not measured carries its note in Live.
	Executed  bool
	LiveNotes map[string]string
}

// RunRecorded replays the recorded set at opts.Layout and scores it.
func RunRecorded(opts Options) (Result, error) {
	l := opts.Layout
	cases, err := loadBenchCases(l)
	if err != nil {
		return Result{}, err
	}
	set, err := LoadRecordedSet(l.Recorded())
	if err != nil {
		return Result{}, err
	}
	current, err := CurrentStamp(l)
	if err != nil {
		return Result{}, err
	}
	return scoreSet(l, rel(l.Root, l.Recorded()), set, current, cases, opts.Baseline)
}

// loadBenchCases loads the bench's cases and refuses an empty bench.
func loadBenchCases(l Layout) ([]Case, error) {
	schema, err := LoadCaseSchema(l.CaseSchema())
	if err != nil {
		return nil, err
	}
	cases, err := LoadCases(l.Cases(), schema)
	if err != nil {
		return nil, err
	}
	if len(cases) == 0 {
		return nil, fmt.Errorf("evalbench: %s holds no case", l.Cases())
	}
	return cases, nil
}

// scoreSet replays set, scores it against cases and compares it with
// the baseline at baseline (default: Layout.DefaultBaseline when it
// exists). setDir is how the report names the set.
func scoreSet(l Layout, setDir string, set RecordedSet, current CurrentValues, cases []Case, baseline string) (Result, error) {
	replays := Replay(set, current, cases)

	scoreCases := make([]evalscore.Case, 0, len(cases))
	for _, c := range cases {
		scoreCases = append(scoreCases, c.Score())
	}
	runs := make([]evalscore.Run, 0, len(replays))
	for _, r := range replays {
		runs = append(runs, r.Run)
	}
	summary, err := evalscore.Score(scoreCases, runs)
	if err != nil {
		return Result{}, fmt.Errorf("evalbench: score the recorded set against evals/cases: %w", err)
	}

	res := Result{
		SetDir:       setDir,
		SetSource:    set.Source,
		SetStamp:     set.Stamp,
		CurrentStamp: current.Stamp,
		StampDiffers: set.Stamp.Differences(current.Stamp),
		NotMeasured:  NotMeasuredReasons(set, current),
		Cases:        cases,
		Replays:      replays,
		Summary:      summary,
		Live:         set.Live,
	}

	baselinePath := baseline
	if baselinePath == "" {
		if _, err := os.Stat(l.DefaultBaseline()); err == nil {
			baselinePath = l.DefaultBaseline()
		} else if !errors.Is(err, fs.ErrNotExist) {
			return Result{}, fmt.Errorf("evalbench: stat default baseline: %w", err)
		}
	}
	if baselinePath != "" {
		b, err := LoadBaseline(baselinePath)
		if err != nil {
			return Result{}, err
		}
		res.BaselinePath = rel(l.Root, baselinePath)
		res.BaselineStamp = b.Stamp
		res.Comparisons = evalscore.Compare(b.Cases, summary.PerCase)
	}
	return res, nil
}

// rel renders p relative to root with forward slashes, or p unchanged
// when it is not under root.
func rel(root, p string) string {
	r, err := filepath.Rel(root, p)
	if err != nil || r == ".." || filepath.IsAbs(r) || len(r) >= 3 && r[:3] == ".."+string(filepath.Separator) {
		return filepath.ToSlash(p)
	}
	return filepath.ToSlash(r)
}
