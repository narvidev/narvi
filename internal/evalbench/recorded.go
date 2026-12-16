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
	"reflect"
	"regexp"
	"slices"
	"sort"
	"unicode/utf8"

	"github.com/narvidev/narvi/internal/domain/evallive"
	"github.com/narvidev/narvi/internal/domain/evalscore"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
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
	// Live is the live run that produced the set: required when Source is
	// SourceLive, nil on a seed.
	Live *LiveRun
}

// LiveWorkflow is the workflow a live set's run id belongs to.
const LiveWorkflow = "eval-live"

// LiveRun is the live run that produced a recorded set, published in
// /contracts as BenchLiveRun: which workflow run it was, on which commit,
// the ceiling it was given, what it spent, why it stopped, and every case
// of the bench it did not measure, with the reason. Every case of the
// bench is in the set's runs or in NotMeasured, never both
// (CheckLiveCoverage); a case not measured leaves no run, so scoring reads
// it "not run".
type LiveRun struct {
	// RunID and RunAttempt are the workflow run's id and attempt, both
	// positive.
	RunID      int64
	RunAttempt int64
	// Workflow is LiveWorkflow.
	Workflow string
	// HeadSHA is the commit the run checked out.
	HeadSHA string
	// Ceiling is the spend ceiling the run was given; Spent is what its
	// steps cost up to the stop, the step that stopped it included;
	// SpentAfterStop is what the steps already in flight at the stop
	// cost.
	Ceiling        sessionguard.MicroUSD
	Spent          sessionguard.MicroUSD
	SpentAfterStop sessionguard.MicroUSD
	// Stopped is why the run stopped before its last case, "" when it
	// did not: evallive.ReasonCeiling, ReasonUnpriced or
	// ReasonRunDeadline. A run that stopped lists a case not measured for
	// that reason, and only a run that stopped for one of them lists a
	// case not measured for it.
	Stopped evallive.Reason
	// NotMeasured lists every case of the bench the run did not measure,
	// sorted by case id.
	NotMeasured []NotMeasuredCase
}

// NotMeasuredCase is one case a live run did not measure, and why.
type NotMeasuredCase struct {
	CaseID string
	Reason evallive.Reason
	// Note is what the run knows beyond the reason, "" when nothing: the
	// executor's error, at most MaxLiveNote characters.
	Note string
}

// MaxLiveNote is the most characters a not-measured case's note holds.
const MaxLiveNote = 500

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
	Live   *liveJSON       `json:"live,omitempty"`
}

// liveJSON is BenchLiveRun. Stopped and NotMeasured are told apart from
// absent: "" and [] are values a live run writes.
type liveJSON struct {
	RunID             int64             `json:"runId"`
	RunAttempt        int64             `json:"runAttempt"`
	Workflow          string            `json:"workflow"`
	HeadSHA           string            `json:"headSha"`
	CeilingUSD        string            `json:"ceilingUSD"`
	SpentUSD          string            `json:"spentUSD"`
	SpentAfterStopUSD string            `json:"spentAfterStopUSD"`
	Stopped           *string           `json:"stopped"`
	NotMeasured       []notMeasuredJSON `json:"notMeasured"`
}

type notMeasuredJSON struct {
	CaseID string  `json:"caseId"`
	Reason string  `json:"reason"`
	Note   *string `json:"note,omitempty"`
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
	caseIDPattern   = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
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
	live, err := decodeLive(sj.Source, sj.Live, named)
	if err != nil {
		return RecordedSet{}, err
	}
	set.Live = live
	sort.Slice(set.Runs, func(i, j int) bool { return set.Runs[i].CaseID < set.Runs[j].CaseID })
	return set, nil
}

// decodeLive reads a set's live block: required on a live set, refused on
// a seed; its run positive, its workflow LiveWorkflow, its head a full
// commit id, its ceiling one ParseCeiling accepts, its amounts six-decimal
// dollars, its stop one that ends a run and consistent with what was
// spent, and each case it lists once, with a known reason, a note of at
// most MaxLiveNote characters when it has one, and not among the set's
// runs (ran); a case not measured for a reason that ends a run only under
// that stop, and a stop with a case not measured for its reason.
func decodeLive(source string, lj *liveJSON, ran map[string]bool) (*LiveRun, error) {
	switch {
	case source == SourceSeed && lj != nil:
		return nil, errors.New("evalbench: a seed set carries a live block; only a live run's set has one")
	case source == SourceLive && lj == nil:
		return nil, errors.New("evalbench: a live set carries no live block: which run produced it, its ceiling, its spend and the cases it did not measure")
	case lj == nil:
		return nil, nil
	}
	switch {
	case lj.RunID < 1 || lj.RunAttempt < 1:
		return nil, fmt.Errorf("evalbench: live block's run %d, attempt %d; want both positive", lj.RunID, lj.RunAttempt)
	case lj.Workflow != LiveWorkflow:
		return nil, fmt.Errorf("evalbench: live block's workflow is %q, want %q", lj.Workflow, LiveWorkflow)
	case !headPattern.MatchString(lj.HeadSHA):
		return nil, fmt.Errorf("evalbench: live block's head %q is not a full commit id", lj.HeadSHA)
	case lj.Stopped == nil:
		return nil, errors.New("evalbench: live block lacks stopped")
	case lj.NotMeasured == nil:
		return nil, errors.New("evalbench: live block lacks notMeasured")
	}
	ceiling, err := evallive.ParseCeiling(lj.CeilingUSD)
	if err != nil {
		return nil, fmt.Errorf("evalbench: live block's ceiling: %w", err)
	}
	if _, err := evallive.ParseUSD(lj.CeilingUSD); err != nil {
		return nil, fmt.Errorf("evalbench: live block's ceiling: %w", err)
	}
	spent, err := evallive.ParseUSD(lj.SpentUSD)
	if err != nil {
		return nil, fmt.Errorf("evalbench: live block's spent: %w", err)
	}
	after, err := evallive.ParseUSD(lj.SpentAfterStopUSD)
	if err != nil {
		return nil, fmt.Errorf("evalbench: live block's spent after the stop: %w", err)
	}
	live := &LiveRun{RunID: lj.RunID, RunAttempt: lj.RunAttempt, Workflow: lj.Workflow, HeadSHA: lj.HeadSHA,
		Ceiling: ceiling.Amount(), Spent: spent, SpentAfterStop: after, Stopped: evallive.Reason(*lj.Stopped), NotMeasured: []NotMeasuredCase{}}
	if err := checkLiveStop(*live); err != nil {
		return nil, err
	}
	listed := make(map[string]bool, len(lj.NotMeasured))
	for _, nm := range lj.NotMeasured {
		reason := evallive.Reason(nm.Reason)
		switch {
		case !caseIDPattern.MatchString(nm.CaseID):
			return nil, fmt.Errorf("evalbench: live block lists case %q, which is no case id", nm.CaseID)
		case !reason.Known():
			return nil, fmt.Errorf("evalbench: live block says case %q was not measured for %q, which is no reason", nm.CaseID, nm.Reason)
		case listed[nm.CaseID]:
			return nil, fmt.Errorf("evalbench: live block lists case %q twice", nm.CaseID)
		case ran[nm.CaseID]:
			return nil, fmt.Errorf("evalbench: case %q is both in the set's runs and among the cases its live run did not measure", nm.CaseID)
		case nm.Note != nil && (*nm.Note == "" || utf8.RuneCountInString(*nm.Note) > MaxLiveNote):
			return nil, fmt.Errorf("evalbench: live block's note on case %q is empty or longer than %d characters", nm.CaseID, MaxLiveNote)
		case reason.Stops() && reason != live.Stopped:
			return nil, fmt.Errorf("evalbench: live block says case %q was not measured for %q, but the run's stop is %q", nm.CaseID, reason, live.Stopped)
		}
		listed[nm.CaseID] = true
		c := NotMeasuredCase{CaseID: nm.CaseID, Reason: reason}
		if nm.Note != nil {
			c.Note = *nm.Note
		}
		live.NotMeasured = append(live.NotMeasured, c)
	}
	if live.Stopped != "" && !slices.ContainsFunc(live.NotMeasured, func(c NotMeasuredCase) bool { return c.Reason == live.Stopped }) {
		return nil, fmt.Errorf("evalbench: live block says the run stopped for %q but lists no case not measured for it", live.Stopped)
	}
	return live, nil
}

// checkLiveStop refuses a stop that contradicts the spend: a run that
// did not stop spent less than its ceiling and nothing after a stop; a
// run stopped at its ceiling reached it; a run stopped by its deadline
// spent nothing after a stop, which only the meter makes.
func checkLiveStop(l LiveRun) error {
	switch {
	case l.Stopped != "" && !l.Stopped.Stops():
		return fmt.Errorf("evalbench: live block's stopped is %q, want \"\", %q, %q or %q", l.Stopped, evallive.ReasonCeiling, evallive.ReasonUnpriced, evallive.ReasonRunDeadline)
	case (l.Stopped == "" || l.Stopped == evallive.ReasonRunDeadline) && l.SpentAfterStop != 0:
		return fmt.Errorf("evalbench: live block spent %s after a stop the meter never made", evallive.FormatUSD(l.SpentAfterStop))
	case l.Stopped == "" && l.Spent >= l.Ceiling:
		return fmt.Errorf("evalbench: live block spent %s under a ceiling of %s and says the run did not stop", evallive.FormatUSD(l.Spent), evallive.FormatUSD(l.Ceiling))
	case l.Stopped == evallive.ReasonCeiling && l.Spent < l.Ceiling:
		return fmt.Errorf("evalbench: live block says the run stopped at its ceiling of %s, having spent %s", evallive.FormatUSD(l.Ceiling), evallive.FormatUSD(l.Spent))
	}
	return nil
}

// encodeLive is decodeLive's inverse; it refuses what decodeLive would.
func encodeLive(source string, l *LiveRun, ran map[string]bool) (*liveJSON, error) {
	if l == nil {
		if _, err := decodeLive(source, nil, ran); err != nil {
			return nil, err
		}
		return nil, nil
	}
	nm := append([]NotMeasuredCase(nil), l.NotMeasured...)
	sort.Slice(nm, func(i, j int) bool { return nm[i].CaseID < nm[j].CaseID })
	stopped := string(l.Stopped)
	lj := &liveJSON{RunID: l.RunID, RunAttempt: l.RunAttempt, Workflow: l.Workflow, HeadSHA: l.HeadSHA,
		CeilingUSD: evallive.FormatUSD(l.Ceiling), SpentUSD: evallive.FormatUSD(l.Spent), SpentAfterStopUSD: evallive.FormatUSD(l.SpentAfterStop),
		Stopped: &stopped, NotMeasured: []notMeasuredJSON{}}
	for _, c := range nm {
		j := notMeasuredJSON{CaseID: c.CaseID, Reason: string(c.Reason)}
		if c.Note != "" {
			j.Note = &c.Note
		}
		lj.NotMeasured = append(lj.NotMeasured, j)
	}
	if _, err := decodeLive(source, lj, ran); err != nil {
		return nil, err
	}
	return lj, nil
}

// CheckLiveCoverage refuses a live set in which a case of cases is in
// neither the set's runs nor its live block's NotMeasured: a live run
// accounts for every case of the bench it ran on. It is checked when a
// set is produced, not when one is replayed, since a case added to the
// bench after the run reads "not run" there.
func CheckLiveCoverage(set RecordedSet, cases []Case) error {
	if set.Live == nil {
		return errors.New("evalbench: the set carries no live block")
	}
	accounted := make(map[string]bool, len(set.Runs)+len(set.Live.NotMeasured))
	for _, r := range set.Runs {
		accounted[r.CaseID] = true
	}
	for _, nm := range set.Live.NotMeasured {
		accounted[nm.CaseID] = true
	}
	var missing []string
	for _, c := range cases {
		if !accounted[c.ID] {
			missing = append(missing, c.ID)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("evalbench: the live set neither ran nor lists as not measured the cases %v", missing)
	}
	return nil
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
	ran := make(map[string]bool, len(runs))
	for _, r := range runs {
		ran[r.CaseID] = true
	}
	live, err := encodeLive(set.Source, set.Live, ran)
	if err != nil {
		return err
	}
	sj.Live = live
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
// fields, a key named twice in one object, a key that names a field only
// by case folding (exactKeys), and anything but white space after the
// value.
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
	return exactKeys(raw, reflect.TypeOf(v))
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
