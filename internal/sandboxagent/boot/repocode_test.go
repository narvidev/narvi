package boot_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/domain/sandboxboot"
	"github.com/narvidev/narvi/internal/sandboxagent/boot"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// hookCell is one (boot mode, hook) combination a boot runs: the scripts
// the repository holds, what the boot is told about the repository, and
// which scripts run when every hook may run.
type hookCell struct {
	name    string
	mode    sandboxboot.BootMode
	scripts []string
	moved   bool
	ladder  *boot.SetupRerunLadder
	// ran is the scripts that leave their record when the hooks run.
	ran []string
	// fatal: a failure of the hook fails the boot.
	fatal bool
}

// hookCells is every combination in which a boot runs a repository's
// hook: an image build's setup.sh, a fresh boot's setup.sh and start.sh,
// a repo image's setup.sh rerun (its first attempt fails, so its single
// retry is the attempt that records), its sync.sh, its start.sh, and a
// restored snapshot's start.sh.
var hookCells = []hookCell{
	{name: "an image build's setup.sh", mode: sandboxboot.BootModeBuild, scripts: []string{"setup.sh"}, ran: []string{"setup.sh"}, fatal: true},
	{name: "a fresh boot's setup.sh", mode: sandboxboot.BootModeFresh, scripts: []string{"setup.sh"}, ran: []string{"setup.sh"}},
	{name: "a fresh boot's start.sh", mode: sandboxboot.BootModeFresh, scripts: []string{"start.sh"}, ran: []string{"start.sh"}, fatal: true},
	{name: "a repo image's setup.sh rerun and its retry", mode: sandboxboot.BootModeRepoImage, scripts: []string{"setup.sh"}, moved: true, ran: []string{"setup.sh"}},
	{
		name: "a repo image's sync.sh", mode: sandboxboot.BootModeRepoImage, scripts: []string{"setup.sh", "sync.sh"}, moved: true,
		ladder: &boot.SetupRerunLadder{DependencySkip: boot.DependencySkipIneligible, DeltaEligible: true}, ran: []string{"sync.sh"},
	},
	{name: "a repo image's start.sh", mode: sandboxboot.BootModeRepoImage, scripts: []string{"start.sh"}, ran: []string{"start.sh"}, fatal: true},
	{name: "a restored snapshot's start.sh", mode: sandboxboot.BootModeSnapshotRestore, scripts: []string{"start.sh"}, ran: []string{"start.sh"}, fatal: true},
}

// recordName is the file a hook script writes its record into, in its
// own repository.
func recordName(script string) string { return script + ".record" }

// writeRecordingHooks writes cell's scripts into repoDir. Each records
// "<uid> <gid> <groups> <HOME>" into recordName(script); the repo image's
// setup.sh fails its first attempt, so the record is its retry's.
func writeRecordingHooks(t *testing.T, repoDir string, cell hookCell) {
	t.Helper()
	for _, script := range cell.scripts {
		record := `printf '%s %s %s %s' "$(id -u)" "$(id -g)" "$(id -G)" "$HOME" > ` + recordName(script)
		body := record
		if cell.mode == sandboxboot.BootModeRepoImage && script == "setup.sh" {
			body = "if [ -f setup.first ]; then " + record + "; else touch setup.first; exit 1; fi"
		}
		writeScript(t, filepath.Join(repoDir, script), body)
	}
}

// bootCell runs one RunBoot of a single primary repository "repo" under
// workspaceDir, holding cell's scripts, as identity.
func bootCell(t *testing.T, workspaceDir string, cell hookCell, identity boot.RepoCodeIdentity, chown func(string) error) error {
	t.Helper()
	sup := supervisor.New()
	t.Cleanup(func() { _ = sup.StopAll(context.Background(), time.Second) })
	var ladder map[string]boot.SetupRerunLadder
	if cell.ladder != nil {
		ladder = map[string]boot.SetupRerunLadder{"repo": *cell.ladder}
	}
	return boot.RunBoot(context.Background(), sup, workspaceDir, []boot.RepoInfo{{Name: "repo", Primary: true}}, cell.mode,
		map[string]bool{"repo": cell.moved}, ladder, nil, noopReporter, noopHookRerunTiming,
		5*time.Second, time.Second, testReadinessTimeout, testReadinessPollInterval, time.Millisecond, identity, chown)
}

// otherUID is a uid this unprivileged process cannot take: a spawn that
// carries a credential naming it fails with EPERM.
func otherUID() uint32 {
	if os.Getuid() == 65534 {
		return 65533
	}
	return 65534
}

// TestRunBoot_EveryHookRunsWithTheRuntimesCredential: every hook a boot
// runs, in every mode, the setup rerun's retry and sync.sh included,
// carries the runtime's credential. Unprivileged, a credential naming
// another uid makes the spawn fail with EPERM, so no hook leaves its
// record and each fatal one fails the boot with EPERM; the same boot with
// this process's own identity runs each of them, so the hooks are live.
func TestRunBoot_EveryHookRunsWithTheRuntimesCredential(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root any credential can be taken; TestTwoUID_EveryHookRunsAsTheRuntime covers this run")
	}
	for _, cell := range hookCells {
		t.Run(cell.name, func(t *testing.T) {
			t.Run("this process's own identity", func(t *testing.T) {
				workspaceDir := t.TempDir()
				repoDir := filepath.Join(workspaceDir, "repo")
				writeRecordingHooks(t, repoDir, cell)
				if err := bootCell(t, workspaceDir, cell, testIdentity(), nil); err != nil {
					t.Fatalf("RunBoot = %v, want nil", err)
				}
				for _, script := range cell.ran {
					assertFileExists(t, filepath.Join(repoDir, recordName(script)))
				}
			})
			t.Run("a credential this process cannot take", func(t *testing.T) {
				workspaceDir := t.TempDir()
				repoDir := filepath.Join(workspaceDir, "repo")
				writeRecordingHooks(t, repoDir, cell)
				identity := boot.RepoCodeIdentity{Credential: &syscall.Credential{Uid: otherUID(), Gid: otherUID()}, Home: t.TempDir()}
				err := bootCell(t, workspaceDir, cell, identity, nil)
				if cell.fatal && !errors.Is(err, syscall.EPERM) {
					t.Errorf("RunBoot = %v, want the hook's spawn refused with EPERM", err)
				}
				if !cell.fatal && err != nil {
					t.Errorf("RunBoot = %v, want nil: this hook's failure is not fatal", err)
				}
				for _, script := range cell.scripts {
					assertFileAbsent(t, filepath.Join(repoDir, recordName(script)))
				}
				assertFileAbsent(t, filepath.Join(repoDir, "setup.first"))
			})
		})
	}
}

// TestRunBoot_RefusesRepositoryCodeWithoutAnIdentity: with no credential,
// a credential naming uid or gid 0, or no home to run it under, no
// repository code runs -- neither a hook
// nor a service -- and the boot says why; with no repository, nothing is
// asked of the identity.
func TestRunBoot_RefusesRepositoryCodeWithoutAnIdentity(t *testing.T) {
	cases := []struct {
		name     string
		identity boot.RepoCodeIdentity
	}{
		{name: "no credential", identity: boot.RepoCodeIdentity{Home: "/home"}},
		{name: "no home", identity: boot.RepoCodeIdentity{Credential: testIdentity().Credential}},
		{name: "uid 0", identity: boot.RepoCodeIdentity{Credential: &syscall.Credential{Uid: 0, Gid: 4242}, Home: "/home"}},
		{name: "gid 0", identity: boot.RepoCodeIdentity{Credential: &syscall.Credential{Uid: 4242, Gid: 0}, Home: "/home"}},
		{name: "neither"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workspaceDir := t.TempDir()
			marker := filepath.Join(workspaceDir, "ran")
			writeScript(t, filepath.Join(workspaceDir, "repo", "start.sh"), "touch "+marker)
			cell := hookCell{mode: sandboxboot.BootModeFresh}
			if err := bootCell(t, workspaceDir, cell, tc.identity, nil); !errors.Is(err, boot.ErrNoRepoCodeIdentity) {
				t.Errorf("RunBoot = %v, want ErrNoRepoCodeIdentity", err)
			}
			err := boot.RunHooks(context.Background(), supervisor.New(), workspaceDir, []boot.RepoInfo{{Name: "repo", Primary: true}},
				sandboxboot.BootModeFresh, nil, nil, nil, noopHookRerunTiming, 5*time.Second, time.Second, time.Millisecond, tc.identity)
			if !errors.Is(err, boot.ErrNoRepoCodeIdentity) {
				t.Errorf("RunHooks = %v, want ErrNoRepoCodeIdentity", err)
			}
			assertFileAbsent(t, marker)

			if err := boot.RunBoot(context.Background(), supervisor.New(), workspaceDir, nil, sandboxboot.BootModeFresh, nil, nil, nil,
				noopReporter, noopHookRerunTiming, time.Second, time.Second, time.Second, time.Second, time.Millisecond, tc.identity, nil); err != nil {
				t.Errorf("RunBoot with no repository = %v, want nil", err)
			}
		})
	}
}

// TestRunBoot_RepositoryCodeGetsTheRuntimesHomeAndNoSessionConfig: a hook
// and a services.yml command both see the runtime's home as HOME -- even
// when a sandbox secret is named HOME -- the sandbox secrets, and not the
// sandbox's session configuration.
func TestRunBoot_RepositoryCodeGetsTheRuntimesHomeAndNoSessionConfig(t *testing.T) {
	t.Setenv(boot.SessionConfigEnvVar, `{"sandboxToken":"must-not-leak"}`)
	t.Setenv("HOME", "/this/process/home")
	secretEnv := []string{"HOME=/a/secret/named/home", "NARVI_TEST_SECRET=from-a-secret"}
	const report = `printf '%s|%s|%s' "$HOME" "${NARVI_SESSION_CONFIG:-absent}" "${NARVI_TEST_SECRET:-absent}"`

	workspaceDir := t.TempDir()
	identity := testIdentity()
	identity.Home = t.TempDir()
	hookOut := filepath.Join(workspaceDir, "hook.out")
	writeScript(t, filepath.Join(workspaceDir, "hooked", "start.sh"), report+" > "+hookOut)
	serviceOut := filepath.Join(workspaceDir, "service.out")
	// The service writes its report whole, by a rename, so its readiness
	// (fileReadinessURL on the report) ends once there is a report to read.
	writeServicesManifest(t, filepath.Join(workspaceDir, "served"), fmt.Sprintf(`
services:
  - name: reporter
    cmd: |
      %s > %s.tmp && mv %s.tmp %s
      exec sleep 30
    readiness: { health: %q }
    criticality: primary
`, report, serviceOut, serviceOut, serviceOut, fileReadinessURL(t, serviceOut)))

	sup := supervisor.New()
	t.Cleanup(func() { _ = sup.StopAll(context.Background(), time.Second) })
	err := boot.RunBoot(context.Background(), sup, workspaceDir, []boot.RepoInfo{{Name: "hooked", Primary: true}, {Name: "served", Primary: true}},
		sandboxboot.BootModeFresh, nil, nil, secretEnv, noopReporter, noopHookRerunTiming,
		5*time.Second, time.Second, testReadinessTimeout, testReadinessPollInterval, time.Millisecond, identity, nil)
	if err != nil {
		t.Fatalf("RunBoot = %v, want nil", err)
	}
	want := identity.Home + "|absent|from-a-secret"
	for _, out := range []string{hookOut, serviceOut} {
		got, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("read %s: %v", out, err)
		}
		if string(got) != want {
			t.Errorf("%s = %q, want %q", filepath.Base(out), got, want)
		}
	}
}

// TestRunBoot_ReownsTheRepositoryBeforeItsHooks: a repository with a hook
// script is given to the runtime before its first hook runs, as one with
// services.yml commands is before its first service; one with neither is
// left to the post-boot pass.
func TestRunBoot_ReownsTheRepositoryBeforeItsHooks(t *testing.T) {
	cases := []struct {
		name       string
		script     string
		wantReowns int
	}{
		{name: "setup.sh", script: "setup.sh", wantReowns: 1},
		{name: "start.sh", script: "start.sh", wantReowns: 1},
		{name: "sync.sh alone", script: "sync.sh", wantReowns: 1},
		{name: "no hook script", wantReowns: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workspaceDir := t.TempDir()
			repoDir := filepath.Join(workspaceDir, "repo")
			if err := os.MkdirAll(repoDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.script != "" {
				writeScript(t, filepath.Join(repoDir, tc.script), "if [ -f reowned ]; then touch saw-reowned; else touch ran-first; fi")
			}
			var reowned []string
			chown := func(dir string) error {
				reowned = append(reowned, dir)
				return os.WriteFile(filepath.Join(dir, "reowned"), nil, 0o644)
			}
			if err := bootCell(t, workspaceDir, hookCell{mode: sandboxboot.BootModeFresh}, testIdentity(), chown); err != nil {
				t.Fatalf("RunBoot = %v, want nil", err)
			}
			if len(reowned) != tc.wantReowns {
				t.Fatalf("re-owned %v, want %d re-own(s) of %s", reowned, tc.wantReowns, repoDir)
			}
			if tc.wantReowns == 1 && reowned[0] != repoDir {
				t.Errorf("re-owned %q, want %q", reowned[0], repoDir)
			}
			assertFileAbsent(t, filepath.Join(repoDir, "ran-first"))
			if tc.script == "setup.sh" || tc.script == "start.sh" {
				assertFileExists(t, filepath.Join(repoDir, "saw-reowned"))
			}
		})
	}
}

// TestRunBoot_AFailedReownBeforeTheHooksFailsTheBoot: a repository the
// runtime could not be given runs none of its hooks.
func TestRunBoot_AFailedReownBeforeTheHooksFailsTheBoot(t *testing.T) {
	workspaceDir := t.TempDir()
	marker := filepath.Join(workspaceDir, "ran")
	writeScript(t, filepath.Join(workspaceDir, "repo", "setup.sh"), "touch "+marker)
	refused := errors.New("re-own refused")
	err := bootCell(t, workspaceDir, hookCell{mode: sandboxboot.BootModeFresh}, testIdentity(), func(string) error { return refused })
	if !errors.Is(err, refused) {
		t.Fatalf("RunBoot = %v, want the re-own's failure", err)
	}
	assertFileAbsent(t, marker)
}

// TestRunBoot_GivesTheRuntimeAnImageBuildsCacheDirsBeforeItsHooks: the
// cache directories the identity names exist under the runtime's home
// when the first hook runs.
func TestRunBoot_GivesTheRuntimeAnImageBuildsCacheDirsBeforeItsHooks(t *testing.T) {
	workspaceDir := t.TempDir()
	identity := testIdentity()
	identity.Home = t.TempDir()
	identity.CacheDirs = []string{filepath.Join(identity.Home, ".npm", "_cacache"), filepath.Join(identity.Home, ".cache", "pip")}
	repoDir := filepath.Join(workspaceDir, "repo")
	writeScript(t, filepath.Join(repoDir, "setup.sh"), `[ -d "$HOME/.npm/_cacache" ] && [ -d "$HOME/.cache/pip" ] && touch saw-caches`)
	if err := bootCell(t, workspaceDir, hookCell{mode: sandboxboot.BootModeBuild}, identity, nil); err != nil {
		t.Fatalf("RunBoot = %v, want nil", err)
	}
	assertFileExists(t, filepath.Join(repoDir, "saw-caches"))
}

// TestPrepareRuntimeCacheDirs: every directory from the runtime's home
// down to each cache path is made, nothing inside an existing cache
// directory is touched, a path outside the home is skipped, and a link
// along a path is refused rather than followed.
func TestPrepareRuntimeCacheDirs(t *testing.T) {
	cases := []struct {
		name string
		// prepare lays out home and returns the paths to prepare and the
		// directories that must exist afterwards.
		prepare func(t *testing.T, home, outside string) (paths, wantDirs []string)
		wantErr bool
	}{
		{
			name: "missing directories are made",
			prepare: func(_ *testing.T, home, _ string) ([]string, []string) {
				paths := []string{filepath.Join(home, ".npm", "_cacache"), filepath.Join(home, "go", "pkg", "mod")}
				return paths, []string{filepath.Join(home, ".npm"), filepath.Join(home, ".npm", "_cacache"), filepath.Join(home, "go", "pkg"), filepath.Join(home, "go", "pkg", "mod")}
			},
		},
		{
			name: "an existing cache directory keeps what it holds",
			prepare: func(t *testing.T, home, _ string) ([]string, []string) {
				leaf := filepath.Join(home, ".cache", "pip")
				if err := os.MkdirAll(leaf, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(leaf, "entry"), []byte("cached"), 0o600); err != nil {
					t.Fatal(err)
				}
				return []string{leaf}, []string{leaf}
			},
		},
		{
			name: "a path outside the home is skipped",
			prepare: func(_ *testing.T, _, outside string) ([]string, []string) {
				return []string{filepath.Join(outside, ".npm", "_cacache")}, nil
			},
		},
		{
			name: "a link along a path is refused",
			prepare: func(t *testing.T, home, outside string) ([]string, []string) {
				if err := os.Symlink(outside, filepath.Join(home, ".cache")); err != nil {
					t.Fatal(err)
				}
				return []string{filepath.Join(home, ".cache", "yarn")}, nil
			},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home, outside := t.TempDir(), t.TempDir()
			paths, wantDirs := tc.prepare(t, home, outside)
			prepErr := boot.PrepareRuntimeCacheDirs(home, paths, uint32(os.Getuid()), uint32(os.Getgid()))
			if (prepErr != nil) != tc.wantErr {
				t.Fatalf("PrepareRuntimeCacheDirs = %v, want an error: %v", prepErr, tc.wantErr)
			}
			for _, dir := range wantDirs {
				if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
					t.Errorf("%s: %v, want a directory", dir, err)
				}
			}
			entries, err := os.ReadDir(outside)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Errorf("the directory outside the home holds %v, want nothing", entries)
			}
			if got, err := os.ReadFile(filepath.Join(home, ".cache", "pip", "entry")); err == nil && string(got) != "cached" {
				t.Errorf("an entry inside a cache directory changed: %q", got)
			}
			if tc.wantErr && !strings.Contains(prepErr.Error(), filepath.Join(home, ".cache")) {
				t.Errorf("error %q does not name the refused directory", prepErr)
			}
		})
	}
}
