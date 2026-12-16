//go:build integration

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestVersion_ReportsTheImageBuildsStamp builds this binary as the image
// build does, with the -X flag read from the Dockerfile's builder stage,
// and without it, then asks each for its version with NARVI_AGENT_VERSION
// set (technical plan §5.3): a build with the stamp reports the commit it
// was given, an unstamped build reports "dev", and the environment
// changes neither. The linker ignores an -X naming a symbol that does not
// exist, so only a built binary proves the flag reaches the variable
// boot.AgentVersion reads.
func TestVersion_ReportsTheImageBuildsStamp(t *testing.T) {
	const commit = "3f9c2a1b7d4e6f8091a2b3c4d5e6f708192a3b4c"
	symbol := dockerfileStampSymbol(t)
	tests := []struct {
		name    string
		ldflags string
		want    string
	}{
		{name: "a build with the image build's stamp reports that commit", ldflags: "-X " + symbol + "=" + commit, want: commit},
		{name: "an unstamped build reports dev", ldflags: "", want: "dev"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "sandbox-agent")
			build := exec.Command("go", "build", "-trimpath", "-ldflags", tc.ldflags, "-o", bin, ".")
			var stderr bytes.Buffer
			build.Stderr = &stderr
			if err := build.Run(); err != nil {
				t.Fatalf("go build sandbox-agent: %v\n%s", err, stderr.String())
			}

			run := exec.Command(bin, "version")
			run.Env = append(os.Environ(), "NARVI_AGENT_VERSION=9.9.9")
			out, err := run.Output()
			if err != nil {
				t.Fatalf("sandbox-agent version: %v", err)
			}
			if got := strings.TrimSpace(string(out)); got != tc.want {
				t.Errorf("sandbox-agent version = %q, want %q (NARVI_AGENT_VERSION=9.9.9 must change nothing)", got, tc.want)
			}
		})
	}
}
