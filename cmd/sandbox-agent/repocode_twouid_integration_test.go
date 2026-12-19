//go:build integration

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/domain/sandboxboot"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/boot"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
	"github.com/narvidev/narvi/internal/sandboxagent/services"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// TestTwoUID_ABootRunsTheRepositorysHooksAsTheRuntime: a fresh boot, through
// runBootSequence and the credential runtimeCredentialFor builds from
// RuntimeUID and RuntimeGID -- the path production takes -- runs the
// repository's setup.sh and start.sh with the runtime's uid, the runtime's
// gid as their only group, and the runtime's home as HOME. Runs in CI's
// two-uid step (`make test-two-uids`), as root, with the runtime played by
// another uid.
func TestTwoUID_ABootRunsTheRepositorysHooksAsTheRuntime(t *testing.T) {
	runtimeID := gitdirtest.Require(t)
	t.Setenv("GIT_SSL_NO_VERIFY", "true")

	base := gitdirtest.NewLayout(t, runtimeID).Dir(t, "boot")
	workspaceDir := filepath.Join(base, "workspace")
	if err := os.Mkdir(workspaceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// The runtime's home, as run() creates it before the boot sequence
	// (boot.EnsureRuntimeHome).
	home, err := boot.EnsureRuntimeHome(workspaceDir, runtimeID.UID, runtimeID.GID)
	if err != nil {
		t.Fatal(err)
	}

	reposParent := t.TempDir()
	bare := filepath.Join(reposParent, "app.git")
	mustRunGit(t, reposParent, "init", "--bare", "-b", "main", bare)
	seed := t.TempDir()
	mustRunGit(t, reposParent, "clone", bare, seed)
	for _, hook := range []string{"setup.sh", "start.sh"} {
		record := `printf '%s|%s|%s' "$(id -u)" "$(id -G)" "$HOME" > ` + hook + ".record\n"
		if err := os.WriteFile(filepath.Join(seed, hook), []byte("#!/bin/sh\n"+record), 0o755); err != nil {
			t.Fatal(err)
		}
		mustRunGit(t, seed, "add", hook)
	}
	mustRunGit(t, seed, "commit", "-m", "hooks")
	mustRunGit(t, seed, "push", "origin", "main")
	serverURL := startGitHTTPServer(t, reposParent).URL

	cfg := boot.Config{
		BootMode:           sandboxboot.BootModeFresh,
		WorkspaceDir:       workspaceDir,
		CredentialCacheDir: t.TempDir(),
		RuntimeUID:         runtimeID.UID,
		RuntimeGID:         runtimeID.GID,
		SessionConfig: &sessionconfig.SessionConfig{
			BootMode:          sessionconfig.SessionConfigBootMode(sandboxboot.BootModeFresh),
			ControlPlaneWsUrl: "wss://unused.invalid/ws",
			Gen:               1,
			Repos:             []sessionconfig.SessionConfigReposElem{{Name: "app", Url: serverURL + "/app.git"}},
			SandboxId:         "5b1c1e2e-6b1a-4b1a-9b1a-6b1a4b1a9b1a",
			SandboxToken:      "test-sandbox-token",
			SessionId:         "two-uid-hooks-session",
		},
	}
	sup := supervisor.New()
	t.Cleanup(func() { _ = sup.StopAll(context.Background(), platform.DefaultTimeouts().ProcessStopGracePeriod) })
	ctx, cancel := context.WithTimeout(context.Background(), bootSequenceTestTimeout)
	defer cancel()
	err = runBootSequence(ctx, sup, cfg, gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, runtimeCredentialFor(cfg), platform.DefaultTimeouts(), nil, nil,
		func(services.BootProgressEvent) {}, func(string, string, string) {}, func(string, float64, bool) {},
		func(string, float64, bool) {}, func(string, string, string, bool, bool, float64) {}, nil)
	if err != nil {
		t.Fatalf("runBootSequence = %v, want nil", err)
	}

	want := fmt.Sprintf("%d|%d|%s", runtimeID.UID, runtimeID.GID, home)
	for _, hook := range []string{"setup.sh", "start.sh"} {
		got, err := os.ReadFile(filepath.Join(workspaceDir, "app", hook+".record"))
		if err != nil {
			t.Fatalf("%s left no record: %v", hook, err)
		}
		if string(got) != want {
			t.Errorf("%s ran as %q (uid|groups|HOME), want %q", hook, got, want)
		}
	}
}
