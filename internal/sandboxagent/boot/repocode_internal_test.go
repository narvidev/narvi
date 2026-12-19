package boot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/domain/imagebuild"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// selfHookRunAs is what an internal test runs a hook as: this process's
// own identity, which an unprivileged test can assume, and the
// environment RepoCodeEnv builds with a temporary home.
func selfHookRunAs(t *testing.T) hookRunAs {
	t.Helper()
	return hookRunAs{
		cred: &syscall.Credential{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid()), NoSetGroups: true},
		env:  RepoCodeEnv(nil, t.TempDir()),
	}
}

// TestRuntimeHomePath_IsWhereImageBuildsMountTheirCaches: the image
// build's cache paths (internal/domain/imagebuild.WellKnownCachePaths)
// lie under imagebuild.RuntimeHome, which must be the runtime's home of a
// sandbox whose workspace is the default one, or no build's setup.sh
// would ever use them.
func TestRuntimeHomePath_IsWhereImageBuildsMountTheirCaches(t *testing.T) {
	if got := RuntimeHomePath(defaultWorkspaceDir); got != imagebuild.RuntimeHome {
		t.Fatalf("RuntimeHomePath(%q) = %q, want imagebuild.RuntimeHome %q", defaultWorkspaceDir, got, imagebuild.RuntimeHome)
	}
}

// TestRunHook_RefusesASpawnWithNoCredential: a hook spawn handed no
// credential is refused, never run as this process, whatever its caller.
func TestRunHook_RefusesASpawnWithNoCredential(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	script := filepath.Join(dir, "start.sh")
	WriteExecutableForTest(t, script, []byte("#!/bin/sh\ntouch "+marker+"\n"))
	sup := supervisor.New()
	t.Cleanup(func() { _ = sup.StopAll(context.Background(), time.Second) })

	_, err := runHook(context.Background(), sup, script, dir, hookRunAs{env: RepoCodeEnv(nil, dir)}, 5*time.Second, time.Second)
	if !errors.Is(err, ErrNoRepoCodeIdentity) {
		t.Fatalf("runHook = %v, want ErrNoRepoCodeIdentity", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the hook ran with no credential")
	}
}
