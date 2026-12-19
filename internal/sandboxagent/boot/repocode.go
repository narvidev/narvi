package boot

import (
	"errors"
	"slices"
	"syscall"

	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// RepoCodeIdentity is who a repository's own code runs as during the boot:
// its hooks (setup.sh, sync.sh, start.sh) and the commands its
// .narvi/services.yml declares, in every boot mode, an image build
// included (technical plan §6.4, §30.5). It is the agent runtime's
// identity, the one cmd/sandbox-agent's runtimeCredentialFor builds for
// the runtime itself, so the runtime, its shell, the hooks and the
// services are one user with one set of files.
//
// Credential is required: RunBoot and RunHooks refuse to run any
// repository's code without one, rather than fall back to this process's
// own identity. Home is the runtime's home (RuntimeHomePath), set as HOME
// in that code's environment, so whatever a package manager or a service
// writes under ~ lands where the runtime can read and write it.
//
// CacheDirs are directories under Home the runtime must own before any
// repository code runs: an image build's mounted package-manager caches
// (internal/domain/imagebuild.WellKnownCachePaths), which the build
// mounts root-owned. RunBoot hands them to PrepareRuntimeCacheDirs once,
// before the first repository. Empty at every other boot.
type RepoCodeIdentity struct {
	Credential *syscall.Credential
	Home       string
	CacheDirs  []string
}

// ErrNoRepoCodeIdentity is what RunBoot, RunHooks and every hook spawn
// return when asked to run repository code with no credential, a
// credential naming uid or gid 0, or no home to run it under.
var ErrNoRepoCodeIdentity = errors.New("boot: no runtime identity to run repository code under")

// validate reports ErrNoRepoCodeIdentity for an identity with no
// credential, a credential naming uid or gid 0, or no home. boot.Load
// already refuses a runtime uid or gid of 0; this holds the line at the
// spawn's own door too.
func (id RepoCodeIdentity) validate() error {
	if id.Credential == nil || id.Credential.Uid == 0 || id.Credential.Gid == 0 || id.Home == "" {
		return ErrNoRepoCodeIdentity
	}
	return nil
}

// RepoCodeEnv is the environment repository code runs with: this
// process's own, without the sandbox's session configuration (it carries
// the sandbox's bearer token, which no repository script needs) and
// without its HOME, then the session's sandbox secrets (§27.1), then
// HOME=home last, so a sandbox secret that happens to be named HOME
// cannot move it (os/exec keeps the last value of a repeated name).
// Hooks and services.yml commands share it: one identity, one environment.
// Its capacity is clipped, so a caller that appends to it gets a copy and
// never writes into an environment another spawn holds.
func RepoCodeEnv(secretEnv []string, home string) []string {
	env := supervisor.EnvWithout(SessionConfigEnvVar, "HOME")
	env = append(env, secretEnv...)
	return slices.Clip(append(env, "HOME="+home))
}

// hookRunAs is what every hook spawn of one boot shares: the credential
// it runs under and the environment it runs with, both from one
// RepoCodeIdentity.
type hookRunAs struct {
	cred *syscall.Credential
	env  []string
}
