// Command narvi-eval runs the review bench (§21.5, evals/README.md) and
// lints Agent Skills (§46.3).
//
//	narvi-eval recorded [-root DIR] [-baseline FILE] [-write-baseline FILE]
//	narvi-eval live -ceiling-usd N -out DIR [-cases ID,ID] [-run-id N -run-attempt N -head SHA] [-root DIR] [-baseline FILE]
//	narvi-eval live import -from DIR -run N -run-json FILE -repo OWNER/NAME [-root DIR]
//	narvi-eval live verify -artifact DIR -set DIR -run-json FILE -repo OWNER/NAME
//	narvi-eval live run-id -set DIR
//	narvi-eval triage -diffs DIR [-root DIR] [-update]
//	narvi-eval skills lint [-config FILE] [-format text|json|sarif] PATH [PATH ...]
//
// recorded replays the recorded set under evals/recorded/ through the
// verdict endpoint's own parsing path, scores it against evals/cases/,
// compares it with a stored baseline, and prints one Markdown report on
// stdout. It needs no key and no network. It exits non-zero only when the
// bench's own files cannot be read; a refused payload or a stamp that
// differs is reported, not an error.
//
// live runs every case (or those -cases names) live on the runtime
// evals/target.json names, one at a time in case-id order, under the
// spend ceiling -ceiling-usd gives in US dollars, which has no default
// and is refused when absent, zero, above evallive.MaxCeilingUSD or not
// plain digits with at most six decimals. Every refusal comes before any
// model call and before DIR exists: the ceiling, the rest of the request,
// a case -cases names that the bench does not hold, a target naming a
// null model or effort, a runtime this build has no executor for, the
// executor's preflight. -run-id, -run-attempt and -head name the workflow
// run, all three or none: with them it writes the set into DIR/recorded,
// without them the report only. The report goes to DIR/report.md and
// stdout. It exits non-zero when it refuses the run, when the run fails,
// and when an output held a credential, after writing what it wrote. This
// build holds one executor, for runtime opencode: it runs each review
// case read-only on the pinned OpenCode, its verdict caught on loopback
// (internal/evalbench/opencodelive), with the provider keys read from
// LIVE_ANTHROPIC_API_KEY and LIVE_OPENAI_API_KEY and the cases' commits
// read from the repository at -root. A target on any other runtime is
// refused. It exits non-zero too, after writing the set and the report,
// when the executor failed on every case it ran.
//
// live import replaces evals/recorded/ under -root with the set the
// eval-live workflow's run -run uploaded, downloaded into -from (the
// artifact's root, which holds recorded/), once it holds: a live set of
// that run, which -run-json (GitHub's record of the run, as `gh api
// repos/OWNER/NAME/actions/runs/<id>` prints it) vouches for: a run of
// .github/workflows/eval-live.yml in -repo, from -repo's own branches,
// started by a dispatch or a label, completed, on the commit the set
// names; a stamp equal to the current values; and exactly the files of a
// recorded set, copied byte for byte. `make eval-live-import RUN=<id>`
// downloads both and runs it.
//
// live verify checks a committed live set, -set, against its run: the run
// -run-json records vouches for it as live import checks, and -artifact,
// that run's downloaded artifact, holds the same files, byte for byte,
// with no file more or less. CI's eval-recorded job runs it when a pull
// request changes a live set.
//
// live run-id prints the id of the run that produced the live set -set,
// read as recorded mode reads it, and prints nothing for a seed; it exits
// non-zero when the set does not load. The eval-recorded job asks it which
// run to check a set against, so that what decides "live" there is what
// the replay measures by.
//
// triage recomputes every case's triage signals from its full diff, read
// from DIR/<case id>.diff (make eval-triage writes them with git, which
// this command never runs), with production's own parsers, and exits
// non-zero when a case's stored signals differ or its diff is missing.
// -update rewrites the stored signals instead.
//
// skills lint finds every directory holding a SKILL.md under each PATH,
// recursively, lints them together with internal/domain/skilllint and
// prints the report: for a person (text, the default), as /contracts'
// SkillLintReport (json) or as SARIF 2.1.0 (sarif), the same bytes for the
// same files, every path relative to the working directory. It exits
// non-zero when an error-severity finding is not suppressed. Its
// configuration is .narvi/skill-lint.json in the working directory, when
// that file exists, or the file -config names:
//
//	{
//	  "setBudgetEstimatedTokens": 1500,
//	  "disabledRules": {"budget/body-lines": "the written reason"},
//	  "strictSkills": ["release-notes"]
//	}
//
// Every key is optional and any other is refused. The set budget bounds
// the names and descriptions of every skill linted together, 1500
// estimated tokens by default; a rule is disabled only with a written
// reason, its findings then reported as suppressed; budget/set is never
// disabled, only raised. A skill strictSkills names is linted under the
// strict profile, which makes its procedure findings errors and requires
// its contract, SKILL.contract.json beside its SKILL.md. A repository runs
// it from its root, after
// `go install github.com/narvidev/narvi/cmd/narvi-eval@<version>`.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/narvidev/narvi/internal/domain/evallive"
	"github.com/narvidev/narvi/internal/evalbench"
	"github.com/narvidev/narvi/internal/evalbench/opencodelive"
	"github.com/narvidev/narvi/internal/platform"
)

func main() {
	os.Exit(mainCode())
}

// mainCode runs the command and returns its exit code, so the signal
// handler's deferred stop runs before the process exits.
func mainCode() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := runContext(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "narvi-eval:", err)
		return 1
	}
	return 0
}

const usage = "usage: narvi-eval recorded [-root DIR] [-baseline FILE] [-write-baseline FILE] | narvi-eval live -ceiling-usd N -out DIR [-cases ID,ID] [-run-id N -run-attempt N -head SHA] [-root DIR] [-baseline FILE] | narvi-eval live import -from DIR -run N -run-json FILE -repo OWNER/NAME [-root DIR] | narvi-eval live verify -artifact DIR -set DIR -run-json FILE -repo OWNER/NAME | narvi-eval live run-id -set DIR | narvi-eval triage -diffs DIR [-root DIR] [-update] | narvi-eval skills lint [-config FILE] [-format text|json|sarif] PATH [PATH ...]"

func run(args []string, stdout, stderr io.Writer) error {
	return runContext(context.Background(), args, stdout, stderr)
}

// runContext runs the command; ctx ends when the process is interrupted,
// which stops a live run without writing a set.
func runContext(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) > 1 && args[0] == "live" && args[1] == "import" {
		return runLiveImport(args[2:], stdout, stderr)
	}
	if len(args) > 1 && args[0] == "live" && args[1] == "verify" {
		return runLiveVerify(args[2:], stdout, stderr)
	}
	if len(args) > 1 && args[0] == "live" && args[1] == "run-id" {
		return runLiveRunID(args[2:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "live" {
		return runLive(ctx, args[1:], stdout, stderr, liveExecutors)
	}
	if len(args) > 0 && args[0] == "triage" {
		return runTriage(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "skills" {
		return runSkills(args[1:], stdout, stderr)
	}
	if len(args) == 0 || args[0] != "recorded" {
		return errors.New(usage)
	}
	fs := flag.NewFlagSet("recorded", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", ".", "repository root holding evals/")
	baseline := fs.String("baseline", "", "baseline to compare with (default: evals/baselines/baseline.json when it exists)")
	writeBaseline := fs.String("write-baseline", "", "also store this run's result as a baseline at this path")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New(usage)
	}

	res, err := evalbench.RunRecorded(evalbench.Options{
		Layout:   evalbench.Layout{Root: *root},
		Baseline: *baseline,
	})
	if err != nil {
		return err
	}
	if _, err := io.WriteString(stdout, res.Markdown()); err != nil {
		return err
	}
	if *writeBaseline != "" {
		if err := evalbench.WriteBaseline(*writeBaseline, res.SetStamp, res.Summary.PerCase); err != nil {
			return err
		}
	}
	return nil
}

func runTriage(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("triage", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", ".", "repository root holding evals/")
	diffs := fs.String("diffs", "", "directory holding <case id>.diff for every case")
	update := fs.Bool("update", false, "rewrite each case's triage signals from its diff instead of checking them")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 || *diffs == "" {
		return errors.New(usage)
	}
	l := evalbench.Layout{Root: *root}
	if *update {
		if err := evalbench.UpdateTriage(l.Cases(), *diffs); err != nil {
			return err
		}
		_, err := fmt.Fprintln(stdout, "triage signals rewritten from the diffs")
		return err
	}
	schema, err := evalbench.LoadCaseSchema(l.CaseSchema())
	if err != nil {
		return err
	}
	cases, err := evalbench.LoadCases(l.Cases(), schema)
	if err != nil {
		return err
	}
	if errs := evalbench.CheckTriage(cases, *diffs); len(errs) > 0 {
		return errors.Join(errs...)
	}
	_, err = fmt.Fprintf(stdout, "triage signals of %d cases match their diffs\n", len(cases))
	return err
}

// liveExecutors are the live executors this build holds, for the
// repository at root: OpenCode's, read-only, under production's timeouts
// and with its keys from this process's environment. A target on another
// runtime is refused after the request is validated.
func liveExecutors(root string) []evalbench.Executor {
	return []evalbench.Executor{opencodelive.New(root, platform.DefaultTimeouts(), os.Getenv)}
}

func runLive(ctx context.Context, args []string, stdout, stderr io.Writer, executors func(root string) []evalbench.Executor) error {
	opts, err := parseLive(args, stderr, executors)
	if err != nil {
		return err
	}
	res, err := evalbench.RunLive(ctx, opts)
	if res.Report != "" {
		if _, werr := io.WriteString(stdout, res.Report); werr != nil {
			return errors.Join(err, werr)
		}
	}
	return err
}

// parseLive reads `narvi-eval live`'s arguments into the run's request,
// under production's deadlines: EvalLiveRunDeadline for the run,
// TurnDeadline for each case, as a review turn has.
func parseLive(args []string, stderr io.Writer, executors func(root string) []evalbench.Executor) (evalbench.LiveOptions, error) {
	fs := flag.NewFlagSet("live", flag.ContinueOnError)
	fs.SetOutput(stderr)
	ceiling := fs.String("ceiling-usd", "", "spend ceiling in US dollars, required, at most 25")
	out := fs.String("out", "", "directory to write, which must not exist: DIR/recorded (the set) and DIR/report.md")
	cases := fs.String("cases", "", "comma-separated case ids to run (default: every case)")
	runID := fs.Int64("run-id", 0, "the workflow run's id")
	runAttempt := fs.Int64("run-attempt", 0, "the workflow run's attempt")
	head := fs.String("head", "", "the commit the workflow run checked out")
	root := fs.String("root", ".", "repository root holding evals/")
	baseline := fs.String("baseline", "", "baseline to compare with (default: evals/baselines/baseline.json when it exists)")
	if err := fs.Parse(args); err != nil {
		return evalbench.LiveOptions{}, err
	}
	if fs.NArg() > 0 {
		return evalbench.LiveOptions{}, errors.New(usage)
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if !given["ceiling-usd"] {
		return evalbench.LiveOptions{}, errors.New("live: -ceiling-usd is required: a live run spends money and has no default ceiling")
	}
	timeouts := platform.DefaultTimeouts()
	opts := evalbench.LiveOptions{
		Layout:       evalbench.Layout{Root: *root},
		CeilingUSD:   *ceiling,
		Out:          *out,
		Baseline:     *baseline,
		Executors:    executors(*root),
		RunDeadline:  timeouts.EvalLiveRunDeadline,
		CaseDeadline: timeouts.TurnDeadline,
	}
	switch n := btoi(given["run-id"]) + btoi(given["run-attempt"]) + btoi(given["head"]); n {
	case 0:
	case 3:
		opts.Run = &evalbench.LiveRunID{ID: *runID, Attempt: *runAttempt, HeadSHA: *head}
	default:
		return evalbench.LiveOptions{}, errors.New("live: -run-id, -run-attempt and -head name the workflow run together: give all three or none")
	}
	if *cases != "" {
		opts.Cases = strings.Split(*cases, ",")
	}
	return opts, nil
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// runLiveImport runs `narvi-eval live import`.
func runLiveImport(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("live import", flag.ContinueOnError)
	fs.SetOutput(stderr)
	from := fs.String("from", "", "the eval-live run's downloaded artifact, which holds recorded/")
	runID := fs.Int64("run", 0, "the eval-live workflow run's id")
	runJSON := fs.String("run-json", "", "GitHub's record of that run (gh api repos/OWNER/NAME/actions/runs/<id>)")
	repo := fs.String("repo", "", "the repository the run must belong to, OWNER/NAME")
	root := fs.String("root", ".", "repository root holding evals/")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 || *from == "" || *runID < 1 || *runJSON == "" || *repo == "" {
		return errors.New("live import: -from, a positive -run, -run-json and -repo are required; " + usage)
	}
	run, err := readWorkflowRun(*runJSON)
	if err != nil {
		return err
	}
	set, err := evalbench.ImportLiveSet(evalbench.Layout{Root: *root}, *from, *runID, run, *repo)
	if err != nil {
		return err
	}
	l := set.Live
	_, err = fmt.Fprintf(stdout, "evals/recorded/ now holds the set of eval-live run %d, attempt %d, at %s: %d cases run, %d not measured, %s USD spent under a ceiling of %s USD\n",
		l.RunID, l.RunAttempt, l.HeadSHA, len(set.Runs), len(l.NotMeasured), evallive.FormatUSD(l.Spent), evallive.FormatUSD(l.Ceiling))
	return err
}

// runLiveVerify runs `narvi-eval live verify`.
func runLiveVerify(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("live verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	artifact := fs.String("artifact", "", "the run's downloaded artifact, which holds recorded/")
	set := fs.String("set", "", "the committed live set (evals/recorded)")
	runJSON := fs.String("run-json", "", "GitHub's record of the run the set names (gh api repos/OWNER/NAME/actions/runs/<id>)")
	repo := fs.String("repo", "", "the repository the run must belong to, OWNER/NAME")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 || *artifact == "" || *set == "" || *runJSON == "" || *repo == "" {
		return errors.New("live verify: -artifact, -set, -run-json and -repo are required; " + usage)
	}
	run, err := readWorkflowRun(*runJSON)
	if err != nil {
		return err
	}
	if err := evalbench.VerifyLiveSet(*artifact, *set, run, *repo); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%s is, byte for byte, the set eval-live run %d uploaded\n", *set, run.ID)
	return err
}

// runLiveRunID runs `narvi-eval live run-id`.
func runLiveRunID(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("live run-id", flag.ContinueOnError)
	fs.SetOutput(stderr)
	set := fs.String("set", "", "the recorded set (evals/recorded)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 || *set == "" {
		return errors.New("live run-id: -set is required, alone; " + usage)
	}
	id, err := evalbench.LiveRunIDOf(*set)
	if err != nil || id == 0 {
		return err
	}
	_, err = fmt.Fprintln(stdout, id)
	return err
}

// readWorkflowRun reads GitHub's record of a workflow run from path.
func readWorkflowRun(path string) (evalbench.WorkflowRun, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return evalbench.WorkflowRun{}, fmt.Errorf("read the workflow run's record: %w", err)
	}
	return evalbench.ParseWorkflowRun(raw)
}
