package main

import (
	"os"
	"syscall"

	"github.com/narvidev/narvi/internal/sandboxagent/boot"
)

// testRepoCodeIdentity is the identity a test boot runs repository code
// as: this process's own, which an unprivileged test can assume, with the
// system temporary directory as the runtime's home.
func testRepoCodeIdentity() boot.RepoCodeIdentity {
	return boot.RepoCodeIdentity{
		Credential: &syscall.Credential{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid()), NoSetGroups: true},
		Home:       os.TempDir(),
	}
}
