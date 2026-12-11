package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/narvidev/narvi/piruntime"
)

// TestRun: the command writes SentinelFixPathsJSON's bytes into the
// directory it is given, and refuses any other number of arguments.
func TestRun(t *testing.T) {
	dir := t.TempDir()
	if err := run([]string{dir}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, piruntime.SentinelFixPathsFile))
	if err != nil {
		t.Fatal(err)
	}
	want, err := piruntime.SentinelFixPathsJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("the command wrote\n%s\nwant\n%s", got, want)
	}
	for _, args := range [][]string{nil, {dir, dir}} {
		if err := run(args); err == nil {
			t.Errorf("run(%q) succeeded", args)
		}
	}
}
