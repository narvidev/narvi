package boot

import (
	"os"
	"syscall"
	"testing"

	"github.com/narvidev/narvi/internal/domain/imagebuild"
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
