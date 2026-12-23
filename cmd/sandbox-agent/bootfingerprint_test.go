// This file pins §5.3's "boot fingerprint is the very first logged line"
// invariant directly against bootFingerprint, at unit-test granularity,
// without booting run() itself (which blocks on OS signals / a live WS
// bridge / a real opencode spawn -- see main_test.go's own doc comment for
// the identical reasoning), and that the fingerprint's repo SHAs are read
// as the runtime, on the runtime's own .git (technical plan §30.5), with
// nothing under the git-dir root read or written to get them.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/boot"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// installDefaultTestLogger builds a JSON logger writing to a buffer and
// installs it as slog.Default() for the duration of the test (restored via
// t.Cleanup) -- exactly mirroring production's own run() (main.go), which
// calls slog.SetDefault(logger) right after building the identical logger,
// so any global slog.* call anywhere in the path -- not just the explicit
// *slog.Logger bootFingerprint itself is handed -- lands in the SAME
// stream the fingerprint line does, in the same relative order. Callers
// must NOT use t.Parallel(): slog.SetDefault mutates process-global state.
func installDefaultTestLogger(t *testing.T, level slog.Level) (*bytes.Buffer, *slog.Logger) {
	t.Helper()
	var buf bytes.Buffer
	logger := platform.NewLogger(&buf, level)
	orig := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(orig) })
	return &buf, logger
}

// loggedRepoSHAs returns the "repo_shas" field of the FIRST logged line in
// buf (the §5.3 fingerprint).
func loggedRepoSHAs(t *testing.T, buf *bytes.Buffer) map[string]string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) == 0 || lines[0] == "" {
		t.Fatal("loggedRepoSHAs: buf has no logged lines")
	}
	var entry struct {
		Msg      string            `json:"msg"`
		RepoSHAs map[string]string `json:"repo_shas"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &entry); err != nil {
		t.Fatalf("unmarshal first log line %q: %v", lines[0], err)
	}
	if entry.Msg != bootFingerprintMsg {
		t.Fatalf("first logged line msg = %q, want %q", entry.Msg, bootFingerprintMsg)
	}
	return entry.RepoSHAs
}

// loggedMessages parses buf as a stream of JSON log lines (platform.
// NewLogger's own slog.NewJSONHandler shape) and returns each line's "msg"
// field, in emission order.
func loggedMessages(t *testing.T, buf *bytes.Buffer) []string {
	t.Helper()
	var msgs []string
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var entry struct {
			Msg string `json:"msg"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("unmarshal log line %q: %v", line, err)
		}
		msgs = append(msgs, entry.Msg)
	}
	return msgs
}

const bootFingerprintMsg = "sandbox-agent: boot fingerprint"

// fingerprintTestHead is the HEAD sha of the repository in dir, read by
// this test's own git.
func fingerprintTestHead(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("git -C %s rev-parse HEAD: %v", dir, err)
	}
	return strings.TrimSpace(string(out))
}

// fingerprintTestConfig is a warm boot's config whose session names repos,
// with this process's own uid as the runtime's.
func fingerprintTestConfig(gitDirRoot, workspaceDir string, repos ...string) boot.Config {
	cfg := boot.Config{
		GitDirRoot:    gitDirRoot,
		WorkspaceDir:  workspaceDir,
		RuntimeUID:    uint32(os.Getuid()),
		RuntimeGID:    uint32(os.Getgid()),
		SessionConfig: &sessionconfig.SessionConfig{},
	}
	for _, name := range repos {
		cfg.SessionConfig.Repos = append(cfg.SessionConfig.Repos, sessionconfig.SessionConfigReposElem{Name: name, Url: "https://example.invalid/" + name + ".git"})
	}
	return cfg
}

// TestBootFingerprint_EnsureRootFailure_FingerprintLoggedFirst proves the
// §5.3 fingerprint line is logged, first, even when gitdir.EnsureRoot
// fails (a GitDirRoot whose parent path component is not a directory),
// whose error bootFingerprint returns only after it.
func TestBootFingerprint_EnsureRootFailure_FingerprintLoggedFirst(t *testing.T) {
	// Deliberately NOT t.Parallel() -- installDefaultTestLogger installs a
	// process-global slog.Default(), see its own doc comment.

	tmp := t.TempDir()
	blocker := filepath.Join(tmp, "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o644); err != nil {
		t.Fatalf("write blocker file: %v", err)
	}
	cfg := fingerprintTestConfig(filepath.Join(blocker, "root"), t.TempDir(), "primary")

	buf, logger := installDefaultTestLogger(t, cfg.LogLevel)

	err := bootFingerprint(context.Background(), supervisor.New(), cfg, gitRuntimeFor(cfg, runtimeCredentialFor(cfg)), platform.DefaultTimeouts(), logger)
	if err == nil {
		t.Fatal("bootFingerprint() error = nil, want a fatal error for the failed gitdir.EnsureRoot call")
	}

	msgs := loggedMessages(t, buf)
	if len(msgs) == 0 {
		t.Fatal("bootFingerprint() logged nothing, want the boot fingerprint line even on an EnsureRoot failure")
	}
	if msgs[0] != bootFingerprintMsg {
		t.Errorf("first logged line = %q, want %q (§5.3: fingerprint must be first, even on a fatal EnsureRoot failure)", msgs[0], bootFingerprintMsg)
	}
}

// TestBootFingerprint_WarmBootReadsEachRepoAsTheRuntime: on a warm boot,
// the fingerprint reports the SHA of every repo the workspace holds, read
// by a git command that runs as the runtime in that repo's own work tree
// -- `git -C <work tree>` with the runtime's credential, never a git-dir
// of sandbox-agent's -- and nothing is created under the git-dir root to
// get it: no private repository is built first, and no repo is left out
// for lack of one.
func TestBootFingerprint_WarmBootReadsEachRepoAsTheRuntime(t *testing.T) {
	// Deliberately NOT t.Parallel() -- installDefaultTestLogger installs a
	// process-global slog.Default(), see its own doc comment.

	workspaceDir := t.TempDir()
	initRealGitRepoForPushTest(t, filepath.Join(workspaceDir, "primary"))
	initRealGitRepoForPushTest(t, filepath.Join(workspaceDir, "secondary"))
	gitDirRoot := t.TempDir()
	cfg := fingerprintTestConfig(gitDirRoot, workspaceDir, "primary", "secondary")
	rt := gitRuntimeFor(cfg, runtimeCredentialFor(cfg))

	sup := supervisor.New()
	var specs []supervisor.Spec
	sup.Observe(func(spec supervisor.Spec) { specs = append(specs, spec) })
	buf, logger := installDefaultTestLogger(t, cfg.LogLevel)

	if err := bootFingerprint(context.Background(), sup, cfg, rt, platform.DefaultTimeouts(), logger); err != nil {
		t.Fatalf("bootFingerprint() error = %v, want nil", err)
	}

	shas := loggedRepoSHAs(t, buf)
	for _, name := range []string{"primary", "secondary"} {
		if want := fingerprintTestHead(t, filepath.Join(workspaceDir, name)); shas[name] != want {
			t.Errorf("fingerprint repo_shas[%s] = %q, want its HEAD %q", name, shas[name], want)
		}
	}
	if len(specs) != 2 {
		t.Fatalf("bootFingerprint spawned %d processes, want one rev-parse per repo: %+v", len(specs), specs)
	}
	for _, spec := range specs {
		if spec.Credential == nil || spec.Credential != rt.Credential {
			t.Errorf("rev-parse ran with credential %+v, want the runtime's %+v", spec.Credential, rt.Credential)
		}
		if len(spec.Args) < 2 || spec.Args[0] != "-C" || filepath.Dir(spec.Args[1]) != workspaceDir {
			t.Errorf("rev-parse args %v, want `git -C <work tree>` in the workspace", spec.Args)
		}
		for _, arg := range spec.Args {
			if strings.HasPrefix(arg, "--git-dir") {
				t.Errorf("rev-parse args %v name a git-dir of sandbox-agent's", spec.Args)
			}
		}
	}
	if entries, err := os.ReadDir(gitDirRoot); err != nil || len(entries) != 0 {
		t.Errorf("git-dir root holds %v (err %v) after the fingerprint, want nothing: no private repository is built for it", entries, err)
	}
}

// TestBootFingerprint_EnsureRootRejected_NothingUnderTheRootIsRead: a
// git-dir root EnsureRoot refuses (here 0777, group- and other-writable),
// with <root>/primary planted as a symlink to a directory outside both the
// root and the workspace, fails the boot -- and nothing reaches that
// directory: the fingerprint reads the repo as the runtime, in its work
// tree, and still reports its SHA.
func TestBootFingerprint_EnsureRootRejected_NothingUnderTheRootIsRead(t *testing.T) {
	// Deliberately NOT t.Parallel() -- installDefaultTestLogger installs a
	// process-global slog.Default(), see its own doc comment.

	workspaceDir := t.TempDir()
	initRealGitRepoForPushTest(t, filepath.Join(workspaceDir, "primary"))
	gitDirRoot := t.TempDir()
	if err := os.Chmod(gitDirRoot, 0o777); err != nil {
		t.Fatalf("chmod gitDirRoot 0777: %v", err)
	}
	victim := t.TempDir()
	if err := os.Symlink(victim, filepath.Join(gitDirRoot, "primary")); err != nil {
		t.Fatalf("symlink %s/primary -> victim: %v", gitDirRoot, err)
	}
	before := gitdirtest.Snapshot(t, victim)
	cfg := fingerprintTestConfig(gitDirRoot, workspaceDir, "primary")

	buf, logger := installDefaultTestLogger(t, cfg.LogLevel)

	if err := bootFingerprint(context.Background(), supervisor.New(), cfg, gitRuntimeFor(cfg, runtimeCredentialFor(cfg)), platform.DefaultTimeouts(), logger); err == nil {
		t.Fatal("bootFingerprint() error = nil, want a fatal error for the rejected (0777) git-dir root")
	}

	if after := gitdirtest.Snapshot(t, victim); !maps.Equal(before, after) {
		t.Errorf("the directory the rejected root's symlink names changed: %v -> %v", before, after)
	}
	if want := fingerprintTestHead(t, filepath.Join(workspaceDir, "primary")); loggedRepoSHAs(t, buf)["primary"] != want {
		t.Errorf("fingerprint repo_shas = %v, want primary at %s: the repo is read in its own work tree", loggedRepoSHAs(t, buf), want)
	}
}
