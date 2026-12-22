// Package gitdirtest holds what the sandbox agent's git tests that need
// two uids share (technical plan §30.5): sandbox-agent is root, the runtime another
// uid, and a test proves that a symlink the runtime plants under its own
// .git makes no git process sandbox-agent starts write anywhere the
// runtime could not. One uid cannot tell those writers apart, so such a
// test runs only on Linux as root, and CI's two-uid step (make
// test-two-uids) sets RequireEnv so that a test which cannot get two uids
// fails there instead of skipping. It is imported by tests only.
package gitdirtest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// RequireEnv is the variable that, set to "1", turns Require's skip
// into a failure.
const RequireEnv = "NARVI_TEST_REQUIRE_TWO_UIDS"

// The runtime's identity in a two-uid test: 65534 (nobody, nogroup on
// the CI runner) unless these name another.
const (
	runtimeUIDEnv     = "NARVI_TEST_RUNTIME_UID"
	runtimeGIDEnv     = "NARVI_TEST_RUNTIME_GID"
	defaultRuntimeID  = 65534
	requireEnvEnabled = "1"
)

// Decision is what Require does on a given machine.
type Decision struct {
	// Run is true when the test can run as two uids.
	Run bool
	// Fail is true when it cannot and RequireEnv says it must.
	Fail bool
	// Reason says why it cannot run.
	Reason string
}

// Decide is Require's rule: two uids need Linux and root; without them a
// test skips, unless required, when it fails.
func Decide(goos string, euid int, required bool) Decision {
	var reason string
	switch {
	case goos != "linux":
		reason = "needs Linux, running on " + goos
	case euid != 0:
		reason = "needs root (euid 0) to run a process as a second uid, running as euid " + strconv.Itoa(euid)
	default:
		return Decision{Run: true}
	}
	return Decision{Fail: required, Reason: reason}
}

// Identity is the runtime's uid and gid in a two-uid test.
type Identity struct {
	UID, GID uint32
}

// Self is this process's own identity: the runtime of a one-uid test,
// which exercises behaviour, never the boundary.
func Self() Identity {
	return Identity{UID: uint32(os.Getuid()), GID: uint32(os.Getgid())}
}

// Credential is the credential a process runs as to be the runtime.
// NoSetGroups is set only for this process's own identity, as
// cmd/sandbox-agent's runtimeCredentialFor does: clearing supplementary
// groups needs privileges a one-uid test does not have.
func (id Identity) Credential() *syscall.Credential {
	self := Self()
	return &syscall.Credential{Uid: id.UID, Gid: id.GID, NoSetGroups: id == self}
}

// Require returns the runtime's identity when the test can run as two
// uids, and otherwise skips the test, or fails it under RequireEnv.
func Require(t testing.TB) Identity {
	t.Helper()
	return require(t, Decide(runtime.GOOS, os.Geteuid(), os.Getenv(RequireEnv) == requireEnvEnabled))
}

// require acts on d: it fails t, skips it, or returns the runtime's
// identity.
func require(t testing.TB, d Decision) Identity {
	t.Helper()
	switch {
	case d.Fail:
		t.Fatalf("this test needs two uids and %s=1 requires it: %s", RequireEnv, d.Reason)
	case !d.Run:
		t.Skip(d.Reason)
	}
	return Identity{UID: idFromEnv(t, runtimeUIDEnv), GID: idFromEnv(t, runtimeGIDEnv)}
}

func idFromEnv(t testing.TB, name string) uint32 {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		return defaultRuntimeID
	}
	id, err := strconv.ParseUint(value, 10, 32)
	if err != nil || id == 0 {
		t.Fatalf("%s=%q is not a non-zero uid or gid", name, value)
	}
	return uint32(id)
}

// Layout is one two-uid test's directories.
type Layout struct {
	// Root holds the rest: root's, 0755, so the runtime can reach its
	// own directories below it. Removed when the test ends.
	Root string
	// Workspace is the runtime's: its work trees go here.
	Workspace string
	// Home is the runtime's home, 0700.
	Home string
	// GitDirRoot is root's, 0700: the stores go here.
	GitDirRoot string
	// Outside is root's, 0700: every attack target goes here, somewhere
	// the runtime can neither read nor write.
	Outside string
	// gitConfig is the global config of the test's own git commands.
	gitConfig string
}

// NewLayout builds a Layout under a fresh directory of the system's
// temporary directory (testing's TempDir is 0700, which the runtime could
// not traverse).
func NewLayout(t testing.TB, id Identity) Layout {
	t.Helper()
	root, err := os.MkdirTemp("", "twouid")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	l := Layout{
		Root:       root,
		Workspace:  filepath.Join(root, "workspace"),
		Home:       filepath.Join(root, "home"),
		GitDirRoot: filepath.Join(root, "gitdirs"),
		Outside:    filepath.Join(root, "outside"),
		gitConfig:  filepath.Join(root, "gitconfig"),
	}
	mustChmod(t, root, 0o755)
	for _, dir := range []struct {
		path    string
		mode    os.FileMode
		runtime bool
	}{
		{l.Workspace, 0o755, true},
		{l.Home, 0o700, true},
		{l.GitDirRoot, 0o700, false},
		{l.Outside, 0o700, false},
	} {
		if err := os.Mkdir(dir.path, dir.mode); err != nil {
			t.Fatalf("Mkdir %s: %v", dir.path, err)
		}
		mustChmod(t, dir.path, dir.mode)
		if dir.runtime {
			Chown(t, dir.path, id)
		}
	}
	// maintenance.auto=false: a fetch or a commit of the test's own would
	// otherwise leave a detached `git maintenance run --auto` behind it,
	// whose objects/maintenance.lock comes and goes under a tree a
	// snapshot is walking, or a planted target.
	config := "[safe]\n\tdirectory = *\n[user]\n\tname = Two Uid Test\n\temail = twouid@example.invalid\n[init]\n\tdefaultBranch = main\n[maintenance]\n\tauto = false\n"
	if err := os.WriteFile(l.gitConfig, []byte(config), 0o644); err != nil {
		t.Fatalf("write %s: %v", l.gitConfig, err)
	}
	return l
}

// Dir makes a new directory named name directly under Root, root's and
// 0755, so both users can enter it but only root can write in it, and
// returns its path: what a test that needs more than Layout's own
// directories lays out for itself.
func (l Layout) Dir(t testing.TB, name string) string {
	t.Helper()
	dir := filepath.Join(l.Root, name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("Mkdir %s: %v", dir, err)
	}
	mustChmod(t, dir, 0o755)
	return dir
}

// Git runs git as the test process (root) in dir and returns its trimmed
// stdout, failing the test on any error. Its environment names this
// layout's global config (every directory is safe, a fixed identity, no
// automatic maintenance), no system config, and allows the file
// transport, which only a test's own setup and controls use. It is never
// the environment of the code under test.
func (l Layout) Git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	out, err := l.TryGit(dir, args...)
	if err != nil {
		t.Fatalf("git %v (dir %s): %v", args, dir, err)
	}
	return out
}

// TryGit is Git returning its error rather than failing the test.
func (l Layout) TryGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL="+l.gitConfig,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_ALLOW_PROTOCOL=file",
		"GIT_TERMINAL_PROMPT=0",
	)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// SharedShape builds, at agentDir, the shared git-dir root ran every
// local git command through before those moved to the runtime: config
// and hooks its own, objects, refs, logs, info, packed-refs and index
// symlinked to workTree's .git, so a root git command run through it
// (`git -C workTree --git-dir=agentDir --work-tree=workTree ...`) writes
// wherever the runtime's entries point. Tests use it as the control: the
// plant it follows is a live attack on this machine's git.
func (l Layout) SharedShape(t testing.TB, workTree, agentDir string) {
	t.Helper()
	l.Git(t, l.Root, "init", "-q", "--bare", "--template=", agentDir)
	runtimeGitDir := filepath.Join(workTree, ".git")
	if _, err := os.Lstat(filepath.Join(runtimeGitDir, "packed-refs")); err != nil {
		if err := os.WriteFile(filepath.Join(runtimeGitDir, "packed-refs"), nil, 0o644); err != nil {
			t.Fatalf("create packed-refs: %v", err)
		}
	}
	for _, name := range []string{"objects", "refs", "logs", "info", "packed-refs", "index"} {
		if err := os.RemoveAll(filepath.Join(agentDir, name)); err != nil {
			t.Fatalf("remove agent %s: %v", name, err)
		}
		if err := os.Symlink(filepath.Join(runtimeGitDir, name), filepath.Join(agentDir, name)); err != nil {
			t.Fatalf("symlink agent %s: %v", name, err)
		}
	}
	for _, kv := range [][2]string{{"core.bare", "false"}, {"core.logAllRefUpdates", "true"}} {
		l.Git(t, l.Root, "--git-dir", agentDir, "config", kv[0], kv[1])
	}
	head, err := os.ReadFile(filepath.Join(runtimeGitDir, "HEAD"))
	if err != nil {
		t.Fatalf("read HEAD: %v", err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "HEAD"), head, 0o600); err != nil {
		t.Fatalf("write agent HEAD: %v", err)
	}
}

// SharedGit runs git as root through a SharedShape git-dir, the way the
// shared agent git-dir ran every command before local git moved to the
// runtime, returning its error (a control may write its target and still
// fail).
func (l Layout) SharedGit(workTree, agentDir string, args ...string) (string, error) {
	return l.TryGit(workTree, append([]string{"-C", workTree, "--git-dir=" + agentDir, "--work-tree=" + workTree}, args...)...)
}

// Chown hands path, and everything below it, to id, never following a
// symlink (a planted link is itself the runtime's, as it would be).
func Chown(t testing.TB, path string, id Identity) {
	t.Helper()
	err := filepath.WalkDir(path, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(p, int(id.UID), int(id.GID))
	})
	if err != nil {
		t.Fatalf("chown %s: %v", path, err)
	}
}

// Snapshot describes everything at and below path without following a
// symlink: each entry's mode, and a regular file's size and SHA-256, or a
// link's target. Two equal snapshots mean nothing there was written,
// created or removed. A path that does not exist snapshots as empty.
func Snapshot(t testing.TB, path string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	err := filepath.WalkDir(path, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) && p == path {
				return filepath.SkipDir
			}
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(path, p)
		desc := info.Mode().String()
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			desc += " -> " + target
		case info.Mode().IsRegular():
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			desc += fmt.Sprintf(" %d %s", len(data), hex.EncodeToString(sum[:]))
		}
		snap[rel] = desc
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", path, err)
	}
	return snap
}

// RootOwned lists, sorted and relative to path, every entry at or below
// path owned by uid 0, without following a symlink.
func RootOwned(t testing.TB, path string) []string {
	t.Helper()
	var owned []string
	err := filepath.WalkDir(path, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Uid == 0 {
			rel, _ := filepath.Rel(path, p)
			owned = append(owned, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("list root-owned entries of %s: %v", path, err)
	}
	sort.Strings(owned)
	return owned
}

func mustChmod(t testing.TB, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod %s: %v", path, err)
	}
}
