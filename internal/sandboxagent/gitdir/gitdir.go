// Package gitdir holds where sandbox-agent's git runs, and as whom
// (technical plan §30.5).
//
// Local git -- status, stash, checkout, sparse-checkout, clean, the index
// plumbing of a pull request checkout, rev-parse, diff -- runs as the
// runtime, on the runtime's own .git (Runtime.Run): `git -C <work tree>`
// with the runtime's uid and gid, its home, and an allowlisted
// environment. Whatever the runtime planted in its repository (a symlink
// at any depth under .git, a filter, a merge driver, core.fsmonitor) acts
// only with the runtime's own rights, so a redirected write lands where
// the runtime could already write.
//
// Network git -- the boot and checkout fetches, ls-remote, the pushes --
// runs as sandbox-agent, root in production, on the repository's private
// store (EnsureStore, Layout.Store), never on the runtime's tree. What
// crosses between the two goes through git's own protocol, each end run as
// the owner of the repository it opens (Transfer): what a fetch brought is
// published into the runtime's tree, a cold boot's whole history included,
// and the branch a push sends is read from it.
package gitdir

import (
	"path/filepath"

	"github.com/narvidev/narvi/internal/sandboxagent/githarden"
)

// Layout is one sandbox's git-dir root, where the private stores live, and
// its workspace directory, where the runtime's work trees do. Root is
// boot.Config.GitDirRoot; WorkspaceDir is boot.Config.WorkspaceDir. Plain
// strings, not a *boot.Config: internal/sandboxagent/boot imports this
// package, for the fingerprint and setup-rerun git calls it runs as the
// runtime, so an import the other way would cycle.
type Layout struct {
	Root         string
	WorkspaceDir string
}

// Store is the private store (EnsureStore) of the repository named name:
// <Root>/<name>, under the work tree's own name, so two repositories never
// share a store.
func (l Layout) Store(name string) githarden.Store {
	return githarden.Store{GitDir: filepath.Join(l.Root, name)}
}
