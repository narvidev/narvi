package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	root := filepath.Join("..", "..")
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "no subcommand", args: nil, wantErr: "usage"},
		{name: "unknown subcommand", args: []string{"replay"}, wantErr: "usage"},
		{name: "stray argument", args: []string{"recorded", "-root", root, "extra"}, wantErr: "usage"},
		{name: "unknown flag", args: []string{"recorded", "-nope"}, wantErr: "flag provided but not defined"},
		{name: "missing baseline", args: []string{"recorded", "-root", root, "-baseline", "nope.json"}, wantErr: "read baseline"},
		{name: "root without a bench", args: []string{"recorded", "-root", t.TempDir()}, wantErr: "case schema"},
		{name: "recorded", args: []string{"recorded", "-root", root}},
		{name: "triage without a diff directory", args: []string{"triage", "-root", root}, wantErr: "usage"},
		{name: "triage with a case's diff missing", args: []string{"triage", "-root", root, "-diffs", t.TempDir()}, wantErr: "read its diff"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := run(tc.args, &stdout, &stderr)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("run error = %v, want one containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if tc.args[0] == "recorded" && !strings.HasPrefix(stdout.String(), "# Review bench: recorded run") {
				t.Errorf("stdout does not start with the report:\n%s", stdout.String())
			}
		})
	}
}

// TestRun_ReproducesItsReport: the same files print the same report, and
// a baseline written from a run compares with that run.
func TestRun_ReproducesItsReport(t *testing.T) {
	root := filepath.Join("..", "..")
	baseline := filepath.Join(t.TempDir(), "baseline.json")
	var first, second bytes.Buffer
	if err := run([]string{"recorded", "-root", root, "-write-baseline", baseline}, &first, os.Stderr); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"recorded", "-root", root}, &second, os.Stderr); err != nil {
		t.Fatal(err)
	}
	if first.String() != second.String() {
		t.Error("two runs printed different reports")
	}
	var third bytes.Buffer
	if err := run([]string{"recorded", "-root", root, "-baseline", baseline}, &third, os.Stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(third.String(), "baseline.json") {
		t.Errorf("report does not name the baseline it compared with:\n%s", third.String())
	}
}
