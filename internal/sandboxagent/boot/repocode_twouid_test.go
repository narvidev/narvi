package boot_test

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/domain/sandboxboot"
	"github.com/narvidev/narvi/internal/sandboxagent/boot"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// The tests in this file need two users -- this process as root, as
// sandbox-agent runs in production, and the agent runtime as another
// uid -- and run in CI's two-uid step (`make test-two-uids`). Elsewhere
// they skip.

// twoUIDBoot is the layout a two-user boot runs in: a workspace both
// users can enter, holding root-owned repositories as a clone leaves
// them, and a home the runtime owns.
type twoUIDBoot struct {
	runtime      gitdirtest.Identity
	layout       gitdirtest.Layout
	workspaceDir string
	identity     boot.RepoCodeIdentity
}

func newTwoUIDBoot(t *testing.T) twoUIDBoot {
	t.Helper()
	runtime := gitdirtest.Require(t)
	layout := gitdirtest.NewLayout(t, runtime)
	return twoUIDBoot{
		runtime:      runtime,
		layout:       layout,
		workspaceDir: layout.Dir(t, "boot-workspace"),
		identity:     boot.RepoCodeIdentity{Credential: runtime.Credential(), Home: layout.Home},
	}
}

// chown is RunBoot's re-own, as production passes it.
func (b twoUIDBoot) chown(dir string) error {
	return boot.ChownWorkspaceForRuntime(dir, b.runtime.UID, b.runtime.GID)
}

// TestTwoUID_EveryHookRunsAsTheRuntime: in every combination in which a
// boot runs a repository's hook -- an image build's setup.sh included --
// the hook runs with the runtime's uid and gid, no other group (root's
// supplementary groups dropped), and the runtime's home as HOME.
func TestTwoUID_EveryHookRunsAsTheRuntime(t *testing.T) {
	for _, cell := range hookCells {
		t.Run(cell.name, func(t *testing.T) {
			b := newTwoUIDBoot(t)
			repoDir := filepath.Join(b.workspaceDir, "repo")
			writeRecordingHooks(t, repoDir, cell)
			if err := bootCell(t, b.workspaceDir, cell, b.identity, b.chown); err != nil {
				t.Fatalf("RunBoot = %v, want nil", err)
			}
			want := fmt.Sprintf("%d %d %d %s", b.runtime.UID, b.runtime.GID, b.runtime.GID, b.identity.Home)
			for _, script := range cell.ran {
				got, err := os.ReadFile(filepath.Join(repoDir, recordName(script)))
				if err != nil {
					t.Fatalf("%s left no record: %v", script, err)
				}
				if string(got) != want {
					t.Errorf("%s ran as %q, want %q", script, got, want)
				}
			}
		})
	}
}

// probeScript tries three things only root, or a member of root's
// group, may do -- read a root:root 0640 file, create a file in a
// root:root 0770 directory, read the environment of the process that
// spawned it -- and appends, to results, "yes" or "no" for each. The
// group bits mean a hook that kept root's supplementary group would
// succeed at the first two.
func probeScript(secretFile, privateDir, results string) string {
	try := func(label, cmd string) string {
		return fmt.Sprintf("if %s >/dev/null 2>&1; then echo '%s yes'; else echo '%s no'; fi >> '%s'", cmd, label, label, results)
	}
	return strings.Join([]string{
		try("read-root-file", "cat '"+secretFile+"'"),
		try("write-root-dir", "touch '"+filepath.Join(privateDir, "planted")+"'"),
		try("read-parent-environ", `cat "/proc/$PPID/environ"`),
	}, "\n")
}

// readProbe parses probeScript's results.
func readProbe(t *testing.T, results string) map[string]string {
	t.Helper()
	f, err := os.Open(results)
	if err != nil {
		t.Fatalf("the probe left no results: %v", err)
	}
	defer func() { _ = f.Close() }()
	got := map[string]string{}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		label, answer, _ := strings.Cut(scanner.Text(), " ")
		got[label] = answer
	}
	return got
}

// TestTwoUID_AHookReachesNothingOnlyRootMay: a hook a boot runs reads no
// root-owned file, writes in no root-owned directory -- not even through
// root's group -- and does not read sandbox-agent's own environment. The same script spawned with no
// credential, as this process, does all three, so each probe is live on
// this machine.
func TestTwoUID_AHookReachesNothingOnlyRootMay(t *testing.T) {
	b := newTwoUIDBoot(t)
	private := b.layout.Dir(t, "private")
	secretFile := filepath.Join(b.layout.Dir(t, "secret"), "credential")
	if err := os.WriteFile(secretFile, []byte("root only"), 0o640); err != nil {
		t.Fatal(err)
	}
	for path, mode := range map[string]os.FileMode{private: 0o770, secretFile: 0o640} {
		if err := os.Lchown(path, 0, 0); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	results := filepath.Join(b.layout.Dir(t, "results"), "results")
	repoDir := filepath.Join(b.workspaceDir, "repo")
	writeScript(t, filepath.Join(repoDir, "start.sh"), probeScript(secretFile, private, results))

	t.Run("without a credential, as this process", func(t *testing.T) {
		if err := os.WriteFile(results, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		sup := supervisor.New()
		t.Cleanup(func() { _ = sup.StopAll(context.Background(), time.Second) })
		proc, err := sup.Spawn(supervisor.Spec{Path: filepath.Join(repoDir, "start.sh"), Dir: repoDir})
		if err != nil {
			t.Fatal(err)
		}
		if res, err := proc.Wait(context.Background()); err != nil || res.ExitCode != 0 {
			t.Fatalf("probe: %+v, %v", res, err)
		}
		for label, answer := range readProbe(t, results) {
			if answer != "yes" {
				t.Errorf("as this process, %s: %s, want yes (the probe is not live)", label, answer)
			}
		}
		_ = os.Remove(filepath.Join(private, "planted"))
	})

	t.Run("as a boot runs it", func(t *testing.T) {
		if err := os.WriteFile(results, nil, 0o666); err != nil {
			t.Fatal(err)
		}
		gitdirtest.Chown(t, results, b.runtime)
		cell := hookCell{mode: sandboxboot.BootModeSnapshotRestore}
		if err := bootCell(t, b.workspaceDir, cell, b.identity, b.chown); err != nil {
			t.Fatalf("RunBoot = %v, want nil", err)
		}
		got := readProbe(t, results)
		if len(got) != 3 {
			t.Fatalf("probe results %v, want three", got)
		}
		for label, answer := range got {
			if answer != "no" {
				t.Errorf("as the boot ran it, %s: %s, want no", label, answer)
			}
		}
		if _, err := os.Lstat(filepath.Join(private, "planted")); err == nil {
			t.Error("the hook created a file in a root-owned directory")
		}
	})
}

// TestTwoUID_AProcessAStartScriptLeavesRunsAsTheRuntime: a service a
// start.sh starts in the background, and leaves running after it exits,
// runs as the runtime for the rest of the session.
func TestTwoUID_AProcessAStartScriptLeavesRunsAsTheRuntime(t *testing.T) {
	b := newTwoUIDBoot(t)
	repoDir := filepath.Join(b.workspaceDir, "repo")
	writeScript(t, filepath.Join(repoDir, "start.sh"),
		"( i=0; while [ $i -lt 300 ]; do i=$((i+1)); sleep 0.1; done ) >/dev/null 2>&1 &\necho $! > service.pid")
	cell := hookCell{mode: sandboxboot.BootModeFresh}
	if err := bootCell(t, b.workspaceDir, cell, b.identity, b.chown); err != nil {
		t.Fatalf("RunBoot = %v, want nil", err)
	}
	raw, err := os.ReadFile(filepath.Join(repoDir, "service.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		t.Fatalf("the service is not running: %v", err)
	}
	for _, line := range strings.Split(string(status), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "Uid:" {
			if fields[1] != strconv.Itoa(int(b.runtime.UID)) {
				t.Errorf("the service runs as uid %s, want %d", fields[1], b.runtime.UID)
			}
			return
		}
	}
	t.Fatalf("no Uid line in /proc/%d/status", pid)
}

// TestTwoUID_AnImageBuildsCacheDirsBecomeTheRuntimes: an image build
// mounts its caches root-owned under the runtime's home; before setup.sh
// runs, each directory down to each cache path is the runtime's, so
// setup.sh can write its caches, while nothing inside a mounted cache is
// re-owned and a link along a path is not followed.
func TestTwoUID_AnImageBuildsCacheDirsBecomeTheRuntimes(t *testing.T) {
	b := newTwoUIDBoot(t)
	home := b.identity.Home
	npmCache := filepath.Join(home, ".npm", "_cacache")
	if err := os.MkdirAll(npmCache, 0o755); err != nil {
		t.Fatal(err)
	}
	mounted := filepath.Join(npmCache, "index-v5")
	if err := os.WriteFile(mounted, []byte("published"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := b.layout.Outside
	if err := os.Symlink(outside, filepath.Join(home, ".cache")); err != nil {
		t.Fatal(err)
	}
	identity := b.identity
	identity.CacheDirs = []string{npmCache, filepath.Join(home, ".cache", "pip")}
	repoDir := filepath.Join(b.workspaceDir, "repo")
	writeScript(t, filepath.Join(repoDir, "setup.sh"), `touch "$HOME/.npm/_cacache/written-by-setup"`)

	if err := bootCell(t, b.workspaceDir, hookCell{mode: sandboxboot.BootModeBuild}, identity, b.chown); err != nil {
		t.Fatalf("RunBoot = %v, want nil", err)
	}
	owner := func(path string) uint32 {
		t.Helper()
		var st syscall.Stat_t
		if err := syscall.Lstat(path, &st); err != nil {
			t.Fatalf("lstat %s: %v", path, err)
		}
		return st.Uid
	}
	for _, dir := range []string{filepath.Join(home, ".npm"), npmCache} {
		if got := owner(dir); got != b.runtime.UID {
			t.Errorf("%s is owned by %d, want the runtime's %d", dir, got, b.runtime.UID)
		}
	}
	if got := owner(mounted); got != 0 {
		t.Errorf("%s, inside the mounted cache, is owned by %d, want it left to root", mounted, got)
	}
	if got := owner(outside); got != 0 {
		t.Errorf("%s, behind a link along a cache path, is owned by %d, want it left to root", outside, got)
	}
	if _, err := os.Stat(filepath.Join(outside, "pip")); err == nil {
		t.Error("a directory was made behind a link along a cache path")
	}
	assertFileExists(t, filepath.Join(npmCache, "written-by-setup"))
}
