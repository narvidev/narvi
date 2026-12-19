package gitclone_test

import (
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
)

// selfRuntime is the runtime of a one-uid test whose workspace is
// workspaceDir: this process's own uid, so the tests exercise behaviour,
// never the uid boundary (the TestTwoUID_ and TestPlantedSymlink_ tests
// do). Its home sits beside the workspace, as the production runtime's
// does (boot.RuntimeHomePath), and need not exist: git reads no config
// from a home that is not there.
func selfRuntime(workspaceDir string) gitdir.Runtime {
	return gitdir.Runtime{Credential: gitdirtest.Self().Credential(), Home: workspaceDir + ".home", WorkspaceDir: workspaceDir}
}

// runtimeOf is selfRuntime for layout's workspace.
func runtimeOf(layout gitdir.Layout) gitdir.Runtime {
	return selfRuntime(layout.WorkspaceDir)
}
