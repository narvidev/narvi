package main

import (
	"bytes"
	"os"
	"os/exec"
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

// builderBuildCommand is how the builder stage's RUN ends: the build of
// this binary with the flags its script assembled.
const builderBuildCommand = `CGO_ENABLED=0 go build -trimpath -ldflags "$ldflags" -o /out/sandbox-agent ./cmd/sandbox-agent`

// builderStampScript is the builder stage's RUN script, its continuation
// lines joined as Docker joins them, with the build replaced by printing
// the linker flags the script assembled, so a test can run what the image
// build runs with any NARVI_COMMIT.
func builderStampScript(t *testing.T) string {
	t.Helper()
	joined := strings.ReplaceAll(builderStage(t), "\\\n", "")
	for line := range strings.Lines(joined) {
		script, ok := strings.CutPrefix(strings.TrimRight(line, "\n"), "RUN ")
		if !ok || !strings.Contains(script, "NARVI_COMMIT") {
			continue
		}
		head, found := strings.CutSuffix(script, builderBuildCommand)
		if !found {
			t.Fatalf("the builder stage's RUN does not end with %q:\n%s", builderBuildCommand, script)
		}
		return head + `printf '%s' "$ldflags"`
	}
	t.Fatalf("%s's builder stage has no RUN reading NARVI_COMMIT", sandboxImageDockerfile)
	return ""
}

// TestDockerfile_BuilderStageStampsTheCommit reads the image build's
// builder stage (technical plan §5.3): it declares the NARVI_COMMIT build
// argument, sets the version's own variable from it with -X, and passes
// those flags to the build of this binary; and its RUN script, run here
// under sh as the image build runs it, stamps a commit's hex name of 7 to
// 64 lowercase digits and refuses anything else, the whole value checked,
// a newline included, so no second -X can ride in after a hex first line.
// Whether the variable it names really is the one AgentVersion reads,
// which the linker never checks, is TestVersion_ReportsTheImageBuildsStamp's
// to prove, by building the binary with that flag.
func TestDockerfile_BuilderStageStampsTheCommit(t *testing.T) {
	stage := builderStage(t)
	t.Run("declares the NARVI_COMMIT build argument", func(t *testing.T) {
		if !regexp.MustCompile(`(?m)^ARG NARVI_COMMIT(=.*)?$`).MatchString(stage) {
			t.Errorf("%s's builder stage declares no NARVI_COMMIT build argument:\n%s", sandboxImageDockerfile, stage)
		}
	})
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

	script := builderStampScript(t)
	symbol := dockerfileStampSymbol(t)
	const commit = "3f9c2a1b7d4e6f8091a2b3c4d5e6f708192a3b4c"
	runs := []struct {
		name   string
		commit string
		want   string // the linker flags; ignored when refused
		refuse bool
	}{
		{name: "no commit, no stamp", commit: "", want: ""},
		{name: "a full commit", commit: commit, want: "-X " + symbol + "=" + commit},
		{name: "an abbreviated commit of 7", commit: commit[:7], want: "-X " + symbol + "=" + commit[:7]},
		{name: "a sha256 commit of 64", commit: strings.Repeat("ab", 32), want: "-X " + symbol + "=" + strings.Repeat("ab", 32)},
		{name: "6 digits", commit: commit[:6], refuse: true},
		{name: "65 digits", commit: strings.Repeat("ab", 32) + "c", refuse: true},
		{name: "uppercase", commit: strings.ToUpper(commit), refuse: true},
		{name: "not a commit", commit: "not-a-commit", refuse: true},
		{name: "a leading space", commit: " " + commit, refuse: true},
		{name: "a hex first line and a second -X", commit: commit[:7] + "\n-X\n" + symbol + "=v9.9.9-not-a-commit", refuse: true},
		{name: "two commits on two lines", commit: commit + "\n" + commit, refuse: true},
	}
	for _, r := range runs {
		t.Run("RUN with "+r.name, func(t *testing.T) {
			cmd := exec.Command("/bin/sh", "-c", script)
			cmd.Env = append(os.Environ(), "NARVI_COMMIT="+r.commit)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if r.refuse {
				if err == nil || !strings.Contains(stderr.String(), "NARVI_COMMIT is not a commit's hex name") {
					t.Fatalf("NARVI_COMMIT=%q: err %v, stderr %q, flags %q; want the build refused", r.commit, err, stderr.String(), stdout.String())
				}
				return
			}
			if err != nil || stdout.String() != r.want {
				t.Fatalf("NARVI_COMMIT=%q: err %v, stderr %q, flags %q; want flags %q", r.commit, err, stderr.String(), stdout.String(), r.want)
			}
		})
	}
}
