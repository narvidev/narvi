package piproc

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"syscall"
	"time"

	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
	"github.com/narvidev/narvi/piruntime"
)

// RuntimeVersionMismatchError is a spawn refused because Node or pi is not
// the pinned version: an image built from another commit than the sandbox
// agent, or a binary changed under it.
type RuntimeVersionMismatchError struct {
	// Component is "node" or "pi".
	Component string
	// Want is the pinned version, as the binary prints it.
	Want string
	// Got is what the binary printed.
	Got string
}

func (e *RuntimeVersionMismatchError) Error() string {
	return fmt.Sprintf("piproc: %s reports version %q, the pin says %q", e.Component, e.Got, e.Want)
}

// maxVersionOutput bounds what a version run's output is read to.
const maxVersionOutput = 4 << 10

// checkVersions runs `node --version` and `node <cli> --version`, each
// under pi's own closed environment and credential and bounded by timeout,
// and refuses unless each prints exactly the pinned version: Node with its
// "v", pi without.
func checkVersions(ctx context.Context, sup *supervisor.Supervisor, layout piruntime.Layout, env []string, cred *syscall.Credential, pin piruntime.Pinned, timeout time.Duration) error {
	runs := []struct {
		component string
		args      []string
		want      string
	}{
		{"node", []string{"--version"}, "v" + pin.NodeVersion},
		{"pi", []string{layout.CLIPath, "--version"}, pin.PiVersion},
	}
	for _, r := range runs {
		got, err := runVersion(ctx, sup, layout.NodePath, r.args, env, cred, timeout)
		if err != nil {
			return fmt.Errorf("piproc: %s version: %w", r.component, err)
		}
		if got != r.want {
			return &RuntimeVersionMismatchError{Component: r.component, Want: r.want, Got: got}
		}
	}
	return nil
}

// runVersion runs one version command and returns its output's first line,
// trimmed. A run still going at timeout is stopped and reported.
func runVersion(ctx context.Context, sup *supervisor.Supervisor, path string, args, env []string, cred *syscall.Credential, timeout time.Duration) (string, error) {
	out := &limitedBuffer{max: maxVersionOutput}
	proc, err := sup.Spawn(supervisor.Spec{Path: path, Args: args, Env: env, Stdout: out, Credential: cred})
	if err != nil {
		return "", err
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := proc.Wait(runCtx)
	if err != nil {
		_ = proc.Stop(context.WithoutCancel(ctx), 0)
		return "", fmt.Errorf("no exit within %s: %w", timeout, err)
	}
	if result.Err != nil {
		return "", result.Err
	}
	if result.ExitCode != 0 {
		return "", fmt.Errorf("exit code %d", result.ExitCode)
	}
	first, _, _ := strings.Cut(out.String(), "\n")
	return strings.TrimSpace(first), nil
}

// limitedBuffer keeps the first max bytes written to it and discards the
// rest, reporting every write as complete so the writer is never blocked.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string { return b.buf.String() }

// Preflight runs at boot, once, the checks every spawn repeats before pi
// starts (Step 210 decision 15): the instructions and command environment
// files cfg names, and Node's and pi's versions against cfg.Pin, under
// pi's closed environment and cfg.Credential. pi itself starts lazily, at
// the first prompt, which names its session; an image built from another
// commit fails the boot visibly instead, and a snapshot's provenance has
// the confirmed version before any turn. Only cfg's Profile.Layout,
// Profile.InstructionsPath, Environment.CommandEnvPath, Pin, Ownership,
// Credential and Timeouts.VersionCheck are read.
func Preflight(ctx context.Context, sup *supervisor.Supervisor, cfg Config) error {
	if err := checkRootReadable("instructions", cfg.Profile.InstructionsPath, cfg.Ownership); err != nil {
		return err
	}
	if err := checkRootReadable("command environment file", cfg.Environment.CommandEnvPath, cfg.Ownership); err != nil {
		return err
	}
	// The version runs read no HOME or TMPDIR; slot 0's paths make the
	// environment the one a spawn builds.
	slot := piruntime.SlotIn(piruntime.ProcDir, 0)
	env, err := piruntime.Env(piruntime.Environment{Home: slot.Home(), TmpDir: slot.Tmp(), CommandEnvPath: cfg.Environment.CommandEnvPath})
	if err != nil {
		return err
	}
	return checkVersions(ctx, sup, cfg.Profile.Layout, env, cfg.Credential, cfg.Pin, cfg.Timeouts.VersionCheck)
}
