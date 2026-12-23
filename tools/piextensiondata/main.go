// Command piextensiondata writes the data files Narvi's pi extension reads
// (piruntime/extension/), rendered from the Go values they come from, so
// the extension never holds a second copy of them. Today that is one file,
// piruntime.SentinelFixPathsFile, §17.2's sentinel-fix path patterns
// (piruntime.SentinelFixPathsJSON). Run it as `make pi-extension-data`;
// CI's fast-checks job runs it and fails on any difference, and piruntime's
// TestSentinelPatternsGenerated compares the committed file too.
//
// Usage: piextensiondata <extension directory>
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/narvidev/narvi/piruntime"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "piextensiondata:", err)
		os.Exit(1)
	}
}

// run writes every data file into the extension directory args names.
func run(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: piextensiondata <extension directory>")
	}
	data, err := piruntime.SentinelFixPathsJSON()
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(args[0], piruntime.SentinelFixPathsFile), data, 0o644)
}
