package main

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/sandboxagent/boot"
)

// sandboxImageDockerfile is the image build that compiles this binary.
const sandboxImageDockerfile = "../../deploy/sandbox-image/Dockerfile"

// builderStage returns the Dockerfile's builder stage: from its FROM line
// to the next FROM.
func builderStage(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(sandboxImageDockerfile)
	if err != nil {
		t.Fatal(err)
	}
	stage := regexp.MustCompile(`(?ms)^FROM \S+ AS builder\n.*?(^FROM |\z)`).FindString(string(raw))
	if stage == "" {
		t.Fatalf("%s has no builder stage", sandboxImageDockerfile)
	}
	return stage
}

// stampFlagPattern is the -X flag the builder stage passes the linker,
// its symbol captured.
var stampFlagPattern = regexp.MustCompile(`-X (\S+)=\$NARVI_COMMIT\b`)

// dockerfileStampSymbol is the symbol the builder stage's -X flag sets
// from its NARVI_COMMIT build argument.
func dockerfileStampSymbol(t *testing.T) string {
	t.Helper()
	m := stampFlagPattern.FindStringSubmatch(builderStage(t))
	if m == nil {
		t.Fatalf("%s's builder stage passes no -X <symbol>=$NARVI_COMMIT to the linker", sandboxImageDockerfile)
	}
	return m[1]
}

// TestDockerfile_BuilderStageStampsTheCommit reads the image build's
// builder stage (technical plan §5.3): it declares the NARVI_COMMIT build
// argument, refuses one that is not a commit's hex name, sets the
// version's own variable from it with -X, and passes those flags to the
// build of this binary. Whether the variable it names really is the one
// AgentVersion reads, which the linker never checks, is
// TestVersion_ReportsTheImageBuildsStamp's to prove, by building the
// binary with that flag.
func TestDockerfile_BuilderStageStampsTheCommit(t *testing.T) {
	stage := builderStage(t)
	checks := []struct {
		name    string
		pattern string
	}{
		{name: "declares the NARVI_COMMIT build argument", pattern: `(?m)^ARG NARVI_COMMIT(=.*)?$`},
		{name: "refuses a NARVI_COMMIT that is not a commit's hex name", pattern: `grep -Eqx '\[0-9a-f\]\{7,64\}'`},
		{name: "passes the flags to the build of sandbox-agent", pattern: `go build [^\n]*-ldflags "\$ldflags"[^\n]* \./cmd/sandbox-agent\n`},
	}
	for _, c := range checks {
		t.Run(c.name, func(t *testing.T) {
			if !regexp.MustCompile(c.pattern).MatchString(stage) {
				t.Errorf("%s's builder stage does not match %s:\n%s", sandboxImageDockerfile, c.pattern, stage)
			}
		})
	}
	t.Run("sets the version's own variable", func(t *testing.T) {
		if got := dockerfileStampSymbol(t); got != boot.AgentVersionLinkerSymbol {
			t.Errorf("the builder stage's -X sets %q, want boot.AgentVersionLinkerSymbol %q", got, boot.AgentVersionLinkerSymbol)
		}
	})
	t.Run("reads no version from the environment", func(t *testing.T) {
		if strings.Contains(stage, "NARVI_AGENT_VERSION") || strings.Contains(stage, "NARVI_IMAGE_DIGEST") {
			t.Errorf("the builder stage names NARVI_AGENT_VERSION or NARVI_IMAGE_DIGEST, which nothing reads:\n%s", stage)
		}
	})
}
