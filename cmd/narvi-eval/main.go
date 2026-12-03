// Command narvi-eval runs the review bench (§21.5, evals/README.md).
//
//	narvi-eval recorded [-root DIR] [-baseline FILE] [-write-baseline FILE]
//	narvi-eval triage -diffs DIR [-root DIR] [-update]
//
// recorded replays the recorded set under evals/recorded/ through the
// verdict endpoint's own parsing path, scores it against evals/cases/,
// compares it with a stored baseline, and prints one Markdown report on
// stdout. It needs no key and no network. It exits non-zero only when the
// bench's own files cannot be read; a refused payload or a stamp that
// differs is reported, not an error.
//
// triage recomputes every case's triage signals from its full diff, read
// from DIR/<case id>.diff (make eval-triage writes them with git, which
// this command never runs), with production's own parsers, and exits
// non-zero when a case's stored signals differ or its diff is missing.
// -update rewrites the stored signals instead.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/narvidev/narvi/internal/evalbench"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "narvi-eval:", err)
		os.Exit(1)
	}
}

const usage = "usage: narvi-eval recorded [-root DIR] [-baseline FILE] [-write-baseline FILE] | narvi-eval triage -diffs DIR [-root DIR] [-update]"

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) > 0 && args[0] == "triage" {
		return runTriage(args[1:], stdout, stderr)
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
