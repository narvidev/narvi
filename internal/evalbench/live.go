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
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/evallive"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
)

// The live run (evals/README.md, "Two modes"): RunLive runs the bench's
// cases one at a time, in case-id order, through the Executor for the
// target's runtime, under a spend ceiling, and stores what each reviewer
// posted as the next recorded set, which recorded mode then replays. This
// file is the frame around an executor: the request and its refusals, the
// meter and the stop, the credential scan, the set's live block and the
// report. cmd/narvi-eval's liveExecutors names the executors a build
// holds; liveimport.go takes the set a workflow run wrote into the
// repository.

// LiveItem is one unit of a live run's work: one case, run once at the
// depth the current triage gives it, with the model, effort and
// counter-reviewer model the stamp names for that depth, so the run it
// records always agrees with the set's stamp. Arm and Index are "" and 0
// today: arms and repetitions add items, not loops.
type LiveItem struct {
	Case  Case
	Arm   string
	Index int
	Depth reviewtriage.ReviewDepth
	// Model, Effort and CounterReviewer are the stamp's for Depth;
	// CounterReviewer is "" on a light item.
	Model, Effort, CounterReviewer string
}

// Execution is what an executor returns for one item.
type Execution struct {
	// Verdict is the last payload the reviewer posted that the endpoint
	// would accept, else the last one it would refuse; nil when it posted
	// none.
	Verdict []byte
	// Passes are the review passes' outputs.
	Passes []PassOutput
	// Started is true once a model step happened. The frame also reads a
	// case as started once it charged a step for it, whatever Started
	// says. A case that did not start is not measured (executor_failed),
	// with or without an error.
	Started bool
}

// StepMeter is what an executor charges each model step to: every
// step_finish of the case's turn and of its sub-tasks, with its tokens and
// cost as the runtime reported them. A decision other than
// evallive.Continue means the run stopped; the frame has then already
// cancelled the item's context.
type StepMeter interface {
	Charge(input, output int, usd *float64) evallive.Decision
}

// Executor runs one item of a live run on one runtime and returns what
// its reviewer posted.
type Executor interface {
	// Runtime is the target runtime name it runs ("opencode", "pi").
	Runtime() string
	// Preflight refuses a run it cannot carry out, before any model
	// call: a model the target names that its runtime's catalogue does
	// not price (RequirePricedTarget), the pinned runtime absent.
	Preflight(cur CurrentValues) error
	// Secrets are the credentials' values the run's outputs are scanned
	// for before anything is written.
	Secrets() [][]byte
	// Execute runs item, charging every step to meter, and returns when
	// the item's turn has ended and nothing it started still runs. On
	// ctx's end (a stop, the item's deadline, the run's), it stops the
	// runtime and returns what was posted so far, with ctx's error or
	// none. An error wrapping ErrRuntimeConfig means the case was not run
	// because its head holds the runtime's own configuration. Any other
	// error is a failure of the bench, not of the reviewer: the case is
	// not measured (executor_failed), unless it started and either reached
	// its own deadline or posted a verdict, which keeps it measured with
	// what it posted.
	Execute(ctx context.Context, item LiveItem, meter StepMeter) (Execution, error)
}

// ErrRuntimeConfig is what an executor's error wraps when a case's head
// holds the runtime's own configuration, which would merge over the
// bench's: the case is not measured (runtime_config).
var ErrRuntimeConfig = errors.New("evalbench: the case's head holds the runtime's own configuration")

// ErrCredentialInOutput is what RunLive returns, after writing the set and
// the report, when an output held a credential's bytes: that case's
// outputs were dropped, and the run must fail.
var ErrCredentialInOutput = errors.New("evalbench: an output of the live run held a credential; that case's outputs were dropped")

// ErrExecutorFailedEveryCase is what RunLive returns, after writing the set
// and the report, when every case it executed is not measured for
// executor_failed: the bench failed, not the reviewer, so the run must
// fail where a person sees it, while a run that measured some case, or
// stopped, does not.
var ErrExecutorFailedEveryCase = errors.New("evalbench: the executor failed on every case the live run executed, a failure of the bench, not of the reviewer")

// LiveRunID names the workflow run a live run is: given, RunLive writes
// the set; absent, it writes the report only, so a local run produces
// nothing a person could commit as live.
type LiveRunID struct {
	ID      int64
	Attempt int64
	HeadSHA string
}

// LiveOptions is a live run's request.
type LiveOptions struct {
	Layout Layout
	// CeilingUSD is the spend ceiling as given (-ceiling-usd), parsed by
	// evallive.ParseCeiling; "" is refused.
	CeilingUSD string
	// Out is the directory the run writes, which must not exist:
	// Out/recorded (the set) and Out/report.md.
	Out string
	// Cases restricts the run to these case ids; empty runs every case.
	Cases []string
	// Run names the workflow run; nil for a local run.
	Run *LiveRunID
	// Baseline is the baseline to compare with, as in Options.
	Baseline string
	// Executors are the executors this build holds; the one whose
	// Runtime is the target's runs the cases.
	Executors []Executor
	// RunDeadline bounds the whole run (platform's EvalLiveRunDeadline);
	// CaseDeadline bounds each item (production's TurnDeadline).
	RunDeadline  time.Duration
	CaseDeadline time.Duration

	// beforeItem, when set, runs before the run decides whether an item
	// starts, given the run's context: a test's way to let the run's
	// deadline pass between two items.
	beforeItem func(runCtx context.Context, caseID string)
}

// LiveResult is a live run's outcome: the replay of the set it produced,
// and the report, the same bytes RunLive wrote to Out/report.md.
type LiveResult struct {
	Result     Result
	Report     string
	SetWritten bool
}

// liveRequest is a validated LiveOptions.
type liveRequest struct {
	opts     LiveOptions
	ceiling  evallive.Ceiling
	cases    []Case
	selected map[string]bool
	current  CurrentValues
	executor Executor
	// secrets are the executor's credentials, the empty ones dropped.
	secrets [][]byte
}

// prepareLive validates opts, in the order a person fixes them: the
// ceiling, the rest of the request, the cases named, the target, the
// runtime's executor, the executor's preflight, and last the output
// directory. It creates nothing and calls no model.
func prepareLive(opts LiveOptions) (liveRequest, error) {
	ceiling, err := evallive.ParseCeiling(opts.CeilingUSD)
	if err != nil {
		return liveRequest{}, err
	}
	if r := opts.Run; r != nil && (r.ID < 1 || r.Attempt < 1 || !headPattern.MatchString(r.HeadSHA)) {
		return liveRequest{}, fmt.Errorf("evalbench: run %d, attempt %d, head %q; want a positive run id and attempt and a full commit id", r.ID, r.Attempt, r.HeadSHA)
	}
	if opts.Out == "" {
		return liveRequest{}, errors.New("evalbench: a live run needs the directory it writes")
	}
	if opts.RunDeadline <= 0 || opts.CaseDeadline <= 0 {
		return liveRequest{}, fmt.Errorf("evalbench: a live run needs a positive run and case deadline, got %s and %s", opts.RunDeadline, opts.CaseDeadline)
	}
	cases, err := loadBenchCases(opts.Layout)
	if err != nil {
		return liveRequest{}, err
	}
	selected, err := selectCases(cases, opts.Cases)
	if err != nil {
		return liveRequest{}, err
	}
	current, err := CurrentStamp(opts.Layout)
	if err != nil {
		return liveRequest{}, err
	}
	if len(current.Unnamed) > 0 {
		return liveRequest{}, fmt.Errorf("evalbench: the target (evals/target.json) does not name its %s yet; a live run runs named models only", strings.Join(current.Unnamed, ", "))
	}
	var executor Executor
	for _, e := range opts.Executors {
		if e.Runtime() == current.Stamp.RuntimeName {
			executor = e
			break
		}
	}
	if executor == nil {
		return liveRequest{}, fmt.Errorf("evalbench: no live executor for runtime %s in this build", current.Stamp.RuntimeName)
	}
	if err := executor.Preflight(current); err != nil {
		return liveRequest{}, fmt.Errorf("evalbench: the %s executor refuses the run: %w", current.Stamp.RuntimeName, err)
	}
	if _, err := os.Lstat(opts.Out); err == nil {
		return liveRequest{}, fmt.Errorf("evalbench: %s already exists; a live run writes into a new directory", opts.Out)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return liveRequest{}, fmt.Errorf("evalbench: stat %s: %w", opts.Out, err)
	}
	return liveRequest{opts: opts, ceiling: ceiling, cases: cases, selected: selected, current: current, executor: executor,
		secrets: nonEmpty(executor.Secrets())}, nil
}

// selectCases returns the ids a run executes: every case when ids is
// empty, else exactly ids, each a case of the bench, named once.
func selectCases(cases []Case, ids []string) (map[string]bool, error) {
	known := make(map[string]bool, len(cases))
	for _, c := range cases {
		known[c.ID] = true
	}
	if len(ids) == 0 {
		return known, nil
	}
	selected := make(map[string]bool, len(ids))
	for _, id := range ids {
		switch {
		case !known[id]:
			return nil, fmt.Errorf("evalbench: -cases names %q, which is no case of the bench", id)
		case selected[id]:
			return nil, fmt.Errorf("evalbench: -cases names %q twice", id)
		}
		selected[id] = true
	}
	return selected, nil
}

// liveItems is the run's work: one item per selected case, in case-id
// order, at the depth the current triage gives it.
func liveItems(cases []Case, selected map[string]bool, current CurrentValues) []LiveItem {
	var items []LiveItem
	for _, c := range cases {
		if !selected[c.ID] {
			continue
		}
		depth := c.ExpectedDepth()
		model, effort, counter, _ := current.Stamp.ForDepth(string(depth))
		items = append(items, LiveItem{Case: c, Depth: depth, Model: model, Effort: effort, CounterReviewer: counter})
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Case.ID < items[j].Case.ID })
	return items
}

// liveMeter is the run's meter as executors see it: one meter under a
// mutex, holding the cancel function of the item in flight, so a charge
// from a runtime's event goroutine that stops the run cancels the item at
// once, and counting the steps charged for that item.
type liveMeter struct {
	mu      sync.Mutex
	meter   *evallive.Meter
	cancel  context.CancelFunc
	charged int
}

func (lm *liveMeter) Charge(input, output int, usd *float64) evallive.Decision {
	lm.mu.Lock()
	defer lm.mu.Unlock()
	if lm.cancel != nil {
		lm.charged++
	}
	d := lm.meter.Charge(input, output, usd)
	if d != evallive.Continue && lm.cancel != nil {
		lm.cancel()
	}
	return d
}

// arm makes cancel the item in flight's and starts counting its steps.
func (lm *liveMeter) arm(cancel context.CancelFunc) {
	lm.mu.Lock()
	defer lm.mu.Unlock()
	lm.cancel, lm.charged = cancel, 0
}

// disarm clears the item in flight and returns how many steps were
// charged for it.
func (lm *liveMeter) disarm() int {
	lm.mu.Lock()
	defer lm.mu.Unlock()
	charged := lm.charged
	lm.cancel, lm.charged = nil, 0
	return charged
}

func (lm *liveMeter) stop() evallive.Decision {
	lm.mu.Lock()
	defer lm.mu.Unlock()
	return lm.meter.Stop()
}

// totals is what the run spent before and after its stop.
func (lm *liveMeter) totals() (spent, afterStop sessionguard.MicroUSD) {
	lm.mu.Lock()
	defer lm.mu.Unlock()
	return lm.meter.Spent(), lm.meter.SpentAfterStop()
}

// exhausted reports whether no item may start: the run has stopped, at
// its ceiling or on an unpriced step.
func (lm *liveMeter) exhausted() bool {
	return lm.stop() != evallive.Continue
}

// liveOutcome is what executing the items produced. notes says, by case
// id, what the run knows of a case beyond its outcome: the executor's
// error, a turn that reached the case deadline. A case not measured
// carries its note in the set's live block, a measured one in the report.
type liveOutcome struct {
	runs        []RecordedRun
	notMeasured map[string]evallive.Reason
	notes       map[string]string
	deadline    bool
	credential  bool
	// executed counts the items the executor ran, failed those of them
	// not measured for executor_failed.
	executed, failed int
}

// executeLive runs the items one at a time. An item starts only while the
// run has not stopped and its deadline has not passed; it runs under the
// case deadline. It returns an error only when ctx itself ends (the
// process is interrupted): the run then writes nothing.
func executeLive(ctx context.Context, req liveRequest, lm *liveMeter) (liveOutcome, error) {
	out := liveOutcome{notMeasured: map[string]evallive.Reason{}, notes: map[string]string{}}
	for _, c := range req.cases {
		if !req.selected[c.ID] {
			out.notMeasured[c.ID] = evallive.ReasonNotSelected
		}
	}
	runCtx, cancelRun := context.WithTimeout(ctx, req.opts.RunDeadline)
	defer cancelRun()
	for _, item := range liveItems(req.cases, req.selected, req.current) {
		id := item.Case.ID
		if req.opts.beforeItem != nil {
			req.opts.beforeItem(runCtx, id)
		}
		switch {
		case ctx.Err() != nil:
			return liveOutcome{}, fmt.Errorf("evalbench: the live run was interrupted: %w", ctx.Err())
		case lm.exhausted():
			out.notMeasured[id] = evallive.ReasonNotReached
			continue
		case runCtx.Err() != nil:
			out.deadline = true
			out.notMeasured[id] = evallive.ReasonRunDeadline
			continue
		}
		caseCtx, cancelCase := context.WithTimeout(runCtx, req.opts.CaseDeadline)
		lm.arm(cancelCase)
		exec, execErr := req.executor.Execute(caseCtx, item, lm)
		out.executed++
		caseErr := caseCtx.Err()
		charged := lm.disarm()
		cancelCase()
		// The item ended with its context: cut by the run's deadline, or
		// by its own.
		cutByRun := caseErr != nil && runCtx.Err() != nil
		caseDeadline := errors.Is(caseErr, context.DeadlineExceeded) && !cutByRun
		started := exec.Started || charged > 0
		errText := ""
		if execErr != nil {
			errText = execErr.Error()
		}
		// A credential in any output fails the run, whatever else the case
		// reads; a case that leaked keeps no note.
		leaked := leaks(req.secrets, exec, errText)
		if leaked {
			out.credential = true
		}
		switch d := lm.stop(); {
		case ctx.Err() != nil:
			return liveOutcome{}, fmt.Errorf("evalbench: the live run was interrupted: %w", ctx.Err())
		case d != evallive.Continue:
			out.notMeasured[id] = d.Reason()
		case cutByRun:
			out.deadline = true
			out.notMeasured[id] = evallive.ReasonRunDeadline
		case leaked:
			out.notMeasured[id] = evallive.ReasonCredential
		case errors.Is(execErr, ErrRuntimeConfig):
			out.notMeasured[id] = evallive.ReasonRuntimeConfig
			out.notes[id] = liveNote(errText)
		case !started:
			out.notMeasured[id] = evallive.ReasonExecutorFailed
			out.failed++
			switch {
			case caseDeadline && (execErr == nil || errors.Is(execErr, context.DeadlineExceeded)):
				out.notes[id] = "no model step before the case deadline"
			case execErr != nil:
				out.notes[id] = liveNote("before its first model step: " + errText)
			default:
				out.notes[id] = "the executor ended the case with no model step"
			}
		case caseDeadline:
			// The reviewer's own failure, as production's TurnDeadline
			// makes it: measured with what it posted, whatever the
			// executor returned.
			out.notes[id] = "measured with what it posted; its turn reached the case deadline"
			out.runs = append(out.runs, liveRun(item, exec))
		case execErr != nil && exec.Verdict == nil:
			out.notMeasured[id] = evallive.ReasonExecutorFailed
			out.failed++
			out.notes[id] = liveNote("after its first model step, with no verdict posted: " + errText)
		default:
			if execErr != nil {
				out.notes[id] = liveNote("measured with the verdict it posted; the executor failed after it: " + errText)
			}
			out.runs = append(out.runs, liveRun(item, exec))
		}
	}
	return out, nil
}

// liveRun is the recorded run of an item measured with what it posted.
func liveRun(item LiveItem, exec Execution) RecordedRun {
	return RecordedRun{CaseID: item.Case.ID, CaseHash: CaseHash(item.Case), Head: item.Case.Head, ReviewDepth: item.Depth,
		Model: item.Model, Effort: item.Effort, CounterReviewerModel: item.CounterReviewer, Verdict: exec.Verdict, Passes: exec.Passes}
}

// liveNote keeps a note to MaxLiveNote characters, the most a set's live
// block holds.
func liveNote(s string) string {
	if utf8.RuneCountInString(s) <= MaxLiveNote {
		return s
	}
	return string([]rune(s)[:MaxLiveNote-3]) + "..."
}

// nonEmpty drops empty secrets, which every output contains.
func nonEmpty(secrets [][]byte) [][]byte {
	var out [][]byte
	for _, s := range secrets {
		if len(s) > 0 {
			out = append(out, s)
		}
	}
	return out
}

// leaks reports whether any of a case's outputs (its verdict, its passes'
// names and outputs, the executor's error) holds a secret's bytes, as
// written or, for an output that is JSON, in any string it decodes to: a
// key escaped as sk-... is the key once a reader decodes it.
func leaks(secrets [][]byte, exec Execution, errText string) bool {
	outputs := [][]byte{exec.Verdict, []byte(errText)}
	for _, p := range exec.Passes {
		outputs = append(outputs, []byte(p.Name), []byte(p.Output))
	}
	var decoded [][]byte
	for _, o := range outputs {
		decoded = append(decoded, jsonStrings(o)...)
	}
	outputs = append(outputs, decoded...)
	for _, s := range secrets {
		for _, o := range outputs {
			if bytes.Contains(o, s) {
				return true
			}
		}
	}
	return false
}

// jsonStrings returns every string, key or value, of the JSON values raw
// holds, read token by token so a key given twice yields both values; it
// stops at the first byte that is not JSON.
func jsonStrings(raw []byte) [][]byte {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var out [][]byte
	for {
		tok, err := dec.Token()
		if err != nil {
			return out
		}
		if s, ok := tok.(string); ok {
			out = append(out, []byte(s))
		}
	}
}

// RunLive runs a live run (see LiveOptions). Every refusal comes before
// any executor call and before Out exists. Then it creates Out, executes
// the items, scans every output for the executor's secrets, scores the
// set as recorded mode replays it, renders the report and scans it too,
// and only then writes the set into Out/recorded, when opts.Run names the
// workflow run, and the report to Out/report.md. A credential in the
// report writes neither; one in an output drops that case's outputs and
// returns ErrCredentialInOutput after both are written, as an executor
// that failed on every case it ran returns ErrExecutorFailedEveryCase.
func RunLive(ctx context.Context, opts LiveOptions) (LiveResult, error) {
	req, err := prepareLive(opts)
	if err != nil {
		return LiveResult{}, err
	}
	if err := os.Mkdir(opts.Out, 0o755); err != nil {
		return LiveResult{}, fmt.Errorf("evalbench: create %s: %w", opts.Out, err)
	}
	lm := &liveMeter{meter: evallive.NewMeter(req.ceiling)}
	outcome, err := executeLive(ctx, req, lm)
	if err != nil {
		return LiveResult{}, err
	}

	spent, afterStop := lm.totals()
	live := &LiveRun{
		Workflow:       LiveWorkflow,
		Ceiling:        req.ceiling.Amount(),
		Spent:          spent,
		SpentAfterStop: afterStop,
		Stopped:        lm.stop().Reason(),
		NotMeasured:    []NotMeasuredCase{},
	}
	if live.Stopped == "" && outcome.deadline {
		live.Stopped = evallive.ReasonRunDeadline
	}
	measuredNotes := map[string]string{}
	for id, note := range outcome.notes {
		if _, ok := outcome.notMeasured[id]; !ok {
			measuredNotes[id] = note
		}
	}
	for id, reason := range outcome.notMeasured {
		live.NotMeasured = append(live.NotMeasured, NotMeasuredCase{CaseID: id, Reason: reason, Note: outcome.notes[id]})
	}
	sort.Slice(live.NotMeasured, func(i, j int) bool { return live.NotMeasured[i].CaseID < live.NotMeasured[j].CaseID })
	set := RecordedSet{Source: SourceLive, Stamp: req.current.Stamp, Runs: outcome.runs, Live: live}

	dir, setDir := filepath.Join(opts.Out, liveSetDir), ""
	if r := opts.Run; r != nil {
		live.RunID, live.RunAttempt, live.HeadSHA = r.ID, r.Attempt, r.HeadSHA
		if err := CheckLiveCoverage(set, req.cases); err != nil {
			return LiveResult{}, err
		}
		setDir = rel(opts.Layout.Root, dir)
	}
	// The set is scored as it will be written: WriteRecordedSet stores
	// each verdict byte for byte and the passes as JSON.
	res, err := scoreSet(opts.Layout, setDir, set, req.current, req.cases, opts.Baseline)
	if err != nil {
		return LiveResult{}, err
	}
	res.Executed, res.LiveNotes = true, measuredNotes
	report := res.Markdown()
	if leaks(req.secrets, Execution{}, report) {
		return LiveResult{}, errors.New("evalbench: the live run's report held a credential; neither the set nor the report was written")
	}
	if setDir != "" {
		if err := WriteRecordedSet(dir, set); err != nil {
			return LiveResult{}, err
		}
		if _, err := LoadRecordedSet(dir); err != nil {
			return LiveResult{}, err
		}
	}
	if err := os.WriteFile(filepath.Join(opts.Out, "report.md"), []byte(report), 0o644); err != nil {
		return LiveResult{}, fmt.Errorf("evalbench: write the report: %w", err)
	}
	result := LiveResult{Result: res, Report: report, SetWritten: setDir != ""}
	var errs []error
	if outcome.credential {
		errs = append(errs, ErrCredentialInOutput)
	}
	if outcome.executed > 0 && outcome.failed == outcome.executed {
		errs = append(errs, ErrExecutorFailedEveryCase)
	}
	return result, errors.Join(errs...)
}

// RequirePricedTarget refuses a target naming a model its runtime's
// catalogue does not price, the check an executor's Preflight makes
// before any model call: OpenCode reports a cost of zero for a model it
// does not price, pi none, and either stops a live run at its first step
// (evallive's unpriced stop), after spending. The catalogue is the one
// production reads for that runtime: OpenCode's hand-kept snapshot
// (modelcatalog.Catalog), pi's generated one (modelcatalog.PiCatalog). A
// model is named provider/model; the counter-reviewer NoCounterReviewer
// names none.
func RequirePricedTarget(cur CurrentValues) error {
	priced := map[string]bool{}
	switch agentruntime.Name(cur.Stamp.RuntimeName) {
	case agentruntime.OpenCode:
		for _, p := range modelcatalog.Catalog() {
			for _, m := range p.Models {
				priced[p.ID+"/"+m.ID] = m.Cost.Input > 0 || m.Cost.Output > 0
			}
		}
	case agentruntime.Pi:
		for _, p := range modelcatalog.PiCatalog().Providers {
			for _, m := range p.Models {
				priced[p.ID+"/"+m.ID] = m.Cost != nil
			}
		}
	default:
		return fmt.Errorf("evalbench: no model catalogue for runtime %q", cur.Stamp.RuntimeName)
	}
	var unpriced []string
	for _, model := range []string{cur.Stamp.LightModel, cur.Stamp.DeepModel, cur.Stamp.CounterReviewerModel} {
		if model == NoCounterReviewer || priced[model] || slices.Contains(unpriced, model) {
			continue
		}
		unpriced = append(unpriced, model)
	}
	if len(unpriced) > 0 {
		return fmt.Errorf("evalbench: %s's catalogue does not price %s; a live run would stop at its first step, so it does not start", cur.Stamp.RuntimeName, strings.Join(unpriced, ", "))
	}
	return nil
}
