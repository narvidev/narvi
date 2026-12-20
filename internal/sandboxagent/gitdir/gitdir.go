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
// Network git runs as sandbox-agent, root in production. The boot and
// checkout fetches and ls-remote run on the repository's private store
// (EnsureStore, Layout.Store), and what they bring reaches the runtime's
// tree through a pipe whose receiving end runs as the runtime (Transfer).
// The cold clone writes the runtime's tree itself, and the pushes still
// run against an AGENT-OWNED git-dir (Seed, RunNetwork): config and hooks
// its own, objects, refs, packed-refs and logs symlinked to the runtime
// worktree's .git, so what the runtime commits is pushable. The runtime's
// index and info/ are not shared: no network command reads them. The
// agent git-dir goes when the pushes move to the private store.
package gitdir

import (
	"path/filepath"

	"github.com/narvidev/narvi/internal/sandboxagent/githarden"
)

// Layout is one sandbox's own git-dir root plus its workspace directory --
// the two inputs Repo needs to build one repository's own githarden.Repo
// pair. Root is boot.Config.GitDirRoot; WorkspaceDir is boot.Config.
// WorkspaceDir. Deliberately plain strings, not a *boot.Config: this
// package must not import internal/sandboxagent/boot (boot itself imports
// this package, for the fingerprint and deps-ladder git calls it runs as
// the runtime -- an import the other direction would cycle).
type Layout struct {
	Root         string
	WorkspaceDir string
}

// Repo builds the githarden.Repo pair for one repository name: WorkTree
// under l.WorkspaceDir (matching every other call site's own
// filepath.Join(workspaceDir, name) convention -- gitclone.CloneAll/
// SyncAll, cmd/sandbox-agent's own pushOneRepo), and GitDir under
// l.Root, at the SAME leaf name -- so a git-dir never collides across
// repos and never has to be invented or looked up separately from the
// worktree it belongs to.
func (l Layout) Repo(name string) githarden.Repo {
	return githarden.Repo{
		WorkTree: filepath.Join(l.WorkspaceDir, name),
		GitDir:   filepath.Join(l.Root, name),
	}
}

// storeSuffix ends a store's name under the git-dir root while the agent
// git-dir the pushes still run on keeps the repository's own name there:
// the two are different trees and cannot share a path.
const storeSuffix = ".store"

// Store is the private store (EnsureStore) of the repository named name:
// <Root>/<name>.store, beside the agent git-dir Repo names.
func (l Layout) Store(name string) githarden.Store {
	return githarden.Store{GitDir: filepath.Join(l.Root, name+storeSuffix)}
}
