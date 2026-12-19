//go:build integration

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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

// TestTwoUID_AnImageBuildCleansWhatItsSetupLeft: an image build, through
// runBootSequence and the credential runtimeCredentialFor builds -- the
// path production takes -- runs the repository's setup.sh as the runtime
// (after the re-own before the hooks) and then its clean as the runtime
// too (technical plan §30.5, §6.4), with no re-own of the clean's own in
// between. Whatever setup.sh left -- a directory of its own with a file in
// it, a change to a tracked file -- is gone, and root owns nothing in the
// repository the image would snapshot. Runs in CI's two-uid step (`make
// test-two-uids`), as root, with the runtime played by another uid.
func TestTwoUID_AnImageBuildCleansWhatItsSetupLeft(t *testing.T) {
	runtimeID := gitdirtest.Require(t)
	t.Setenv("GIT_SSL_NO_VERIFY", "true")

	base := gitdirtest.NewLayout(t, runtimeID).Dir(t, "build")
	workspaceDir := filepath.Join(base, "workspace")
	if err := os.Mkdir(workspaceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := boot.EnsureRuntimeHome(workspaceDir, runtimeID.UID, runtimeID.GID); err != nil {
		t.Fatal(err)
	}

	reposParent := t.TempDir()
	bare := filepath.Join(reposParent, "app.git")
	mustRunGit(t, reposParent, "init", "--bare", "-b", "main", bare)
	seed := t.TempDir()
	mustRunGit(t, reposParent, "clone", bare, seed)
	setup := "#!/bin/sh\nset -e\nmkdir -p node_modules/pkg\necho built > node_modules/pkg/index.js\necho changed by setup > README.md\n"
	if err := os.WriteFile(filepath.Join(seed, "setup.sh"), []byte(setup), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("committed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRunGit(t, seed, "add", "setup.sh", "README.md")
	mustRunGit(t, seed, "commit", "-m", "setup")
	mustRunGit(t, seed, "push", "origin", "main")
	serverURL := startGitHTTPServer(t, reposParent).URL

	cfg := boot.Config{
		BootMode:           sandboxboot.BootModeBuild,
		WorkspaceDir:       workspaceDir,
		CredentialCacheDir: t.TempDir(),
		RuntimeUID:         runtimeID.UID,
		RuntimeGID:         runtimeID.GID,
		SessionConfig: &sessionconfig.SessionConfig{
			BootMode:          sessionconfig.SessionConfigBootMode(sandboxboot.BootModeBuild),
			ControlPlaneWsUrl: "wss://unused.invalid/ws",
			Gen:               1,
			Repos:             []sessionconfig.SessionConfigReposElem{{Name: "app", Url: serverURL + "/app.git"}},
			SandboxId:         "6c2d2f3f-7c2b-4c2b-8c2b-7c2b5c2b8c2b",
			SandboxToken:      "test-sandbox-token",
			SessionId:         "two-uid-image-build-session",
		},
	}
	sup := supervisor.New()
	t.Cleanup(func() { _ = sup.StopAll(context.Background(), platform.DefaultTimeouts().ProcessStopGracePeriod) })
	ctx, cancel := context.WithTimeout(context.Background(), bootSequenceTestTimeout)
	defer cancel()
	err := runBootSequence(ctx, sup, cfg, gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, runtimeCredentialFor(cfg), platform.DefaultTimeouts(), nil, nil,
		func(services.BootProgressEvent) {}, func(string, string, string) {}, func(string, float64, bool) {},
		func(string, float64, bool) {}, func(string, string, string, bool, bool, float64) {}, nil)
	if err != nil {
		t.Fatalf("runBootSequence(build) = %v, want nil: the runtime's clean removed what the runtime's setup.sh left", err)
	}

	repoDir := filepath.Join(workspaceDir, "app")
	// Ownership first: the test's own git below runs as root, and a status
	// may refresh the index.
	if owned := gitdirtest.RootOwned(t, repoDir); len(owned) != 0 {
		t.Errorf("root owns %v in the repository the image would snapshot", owned)
	}
	if _, err := os.Lstat(filepath.Join(repoDir, "node_modules")); err == nil {
		t.Errorf("node_modules, setup.sh's output, survived the image build's clean")
	}
	if data, err := os.ReadFile(filepath.Join(repoDir, "README.md")); err != nil || string(data) != "committed\n" {
		t.Errorf("README.md = %q (%v) after the clean, want the committed content", data, err)
	}
	if status := strings.TrimSpace(mustRunGit(t, repoDir, "--no-optional-locks", "-c", "safe.directory=*", "status", "--porcelain")); status != "" {
		t.Errorf("git status after the image build = %q, want a clean tree", status)
	}
}
