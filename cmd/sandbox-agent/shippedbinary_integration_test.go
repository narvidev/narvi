//go:build integration

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
)

// testHookPrefix begins the name of every environment variable that exists
// for tests alone.
const testHookPrefix = "NARVI_TEST_"

// TestShippedBinary_HoldsNoTestHook: the binary the image ships cannot be
// told where pi is, nor anything else a test tells an integration build.
// It is built here by the builder stage's own command, for Linux, and holds
// the name of no test variable. The same command with the integration tag
// holds testPiInstallEnvVar, so the search would find the hook if the image
// were ever built with it. CI searches the binary of the image it builds
// too (ci.yml's sandbox-image job).
func TestShippedBinary_HoldsNoTestHook(t *testing.T) {
	stage := builderStage(t)
	if !strings.Contains(stage, builderBuildCommand) {
		t.Fatalf("%s's builder stage does not run %q", sandboxImageDockerfile, builderBuildCommand)
	}
	// A flag can also reach go build through its environment.
	if strings.Contains(stage, "GOFLAGS") {
		t.Fatalf("%s's builder stage sets GOFLAGS, which this test does not apply:\n%s", sandboxImageDockerfile, stage)
	}
	if !strings.HasPrefix(testPiInstallEnvVar, testHookPrefix) {
		t.Fatalf("%s does not begin with %s, which this test and CI look for", testPiInstallEnvVar, testHookPrefix)
	}

	shipped := buildAsTheImageDoes(t)
	if i := bytes.Index(shipped, []byte(testHookPrefix)); i >= 0 {
		t.Errorf("the binary the image ships names a test variable: %q", shipped[i:min(i+64, len(shipped))])
	}
	if hooked := buildAsTheImageDoes(t, "-tags", "integration"); !bytes.Contains(hooked, []byte(testPiInstallEnvVar)) {
		t.Errorf("an integration build does not name %s, so finding nothing in the shipped one proves nothing", testPiInstallEnvVar)
	}
}

// buildAsTheImageDoes is the binary builderBuildCommand builds, with extra
// flags.
func buildAsTheImageDoes(t *testing.T, extra ...string) []byte {
	t.Helper()
	before, args, found := strings.Cut(builderBuildCommand, "go build ")
	if !found {
		t.Fatalf("%q runs no go build", builderBuildCommand)
	}
	bin := filepath.Join(t.TempDir(), "sandbox-agent")
	command := append([]string{"build"}, extra...)
	for _, arg := range strings.Fields(args) {
		switch arg {
		case `"$ldflags"`:
			arg = "-X " + dockerfileStampSymbol(t) + "=3f9c2a1b7d4e6f80"
		case "/out/sandbox-agent":
			arg = bin
		}
		command = append(command, arg)
	}
	build := exec.Command("go", command...)
	build.Dir = pitest.RepoRoot(t)
	build.Env = append(append(os.Environ(), "GOFLAGS=", "GOOS=linux"), strings.Fields(before)...)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go %s: %v\n%s", strings.Join(command, " "), err, out)
	}
	binary, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	return binary
}
