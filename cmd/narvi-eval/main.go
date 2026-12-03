// Command narvi-eval runs the review bench (§21.5, evals/README.md).
//
//	narvi-eval recorded [-root DIR] [-baseline FILE] [-write-baseline FILE]
//
// recorded replays the recorded set under evals/recorded/ through the
// verdict endpoint's own parsing path, scores it against evals/cases/,
// compares it with a stored baseline, and prints one Markdown report on
// stdout. It needs no key and no network. It exits non-zero only when the
// bench's own files cannot be read; a refused payload or a stamp that
// differs is reported, not an error.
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

const usage = "usage: narvi-eval recorded [-root DIR] [-baseline FILE] [-write-baseline FILE]"

func run(args []string, stdout, stderr io.Writer) error {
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
