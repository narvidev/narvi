package boot_test

import (
	"os"
	"syscall"

	"github.com/narvidev/narvi/internal/sandboxagent/boot"
)

// testIdentity is the identity a test boot runs repository code as: this
// process's own, which an unprivileged test can assume (NoSetGroups, as
// runtimeCredentialFor sets it for this process's own identity), with
// the system temporary directory as the runtime's home.
func testIdentity() boot.RepoCodeIdentity {
	return boot.RepoCodeIdentity{
		Credential: &syscall.Credential{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid()), NoSetGroups: true},
		Home:       os.TempDir(),
	}
}
