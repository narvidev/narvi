// Package twouid lets a test play the two users of a sandbox (technical
// plan §30.5): this process as root, as sandbox-agent runs in production,
// and the agent runtime as another uid. A test that needs both calls
// Require, which hands it the runtime's identity when the test runs as
// root on Linux and skips it otherwise -- except under
// NARVI_TEST_REQUIRE_TWO_UIDS=1, where it fails instead, so a run that was
// meant to prove a boundary between two users cannot pass by skipping.
// CI runs every package's TestTwoUID_ tests that way (`make
// test-two-uid`). It is imported by tests only.
package twouid

import (
	"os"
	"runtime"
	"strconv"
	"syscall"
	"testing"
)

// RequireEnv names the variable that, set to 1, turns Require's skip into
// a failure.
const RequireEnv = "NARVI_TEST_REQUIRE_TWO_UIDS"

// runtimeUIDEnv and runtimeGIDEnv override the uid and gid the runtime is
// played by; both default to 65534, the default runtime identity of a
// sandbox.
const (
	runtimeUIDEnv  = "NARVI_TEST_RUNTIME_UID"
	runtimeGIDEnv  = "NARVI_TEST_RUNTIME_GID"
	defaultRuntime = 65534
)

// Identity is the agent runtime's uid and gid in a two-user test.
type Identity struct {
	UID, GID uint32
}

// Credential is the credential a process the test spawns as the runtime
// carries.
func (id Identity) Credential() *syscall.Credential {
	return &syscall.Credential{Uid: id.UID, Gid: id.GID}
}

// tb is the part of testing.TB Require uses, so its own test can record
// what it would do.
type tb interface {
	Helper()
	Skipf(format string, args ...any)
	Fatalf(format string, args ...any)
}

// Require returns the runtime's identity when this test can play both
// users, and otherwise skips the test, or fails it under
// NARVI_TEST_REQUIRE_TWO_UIDS=1.
func Require(t testing.TB) Identity {
	return require(t, runtime.GOOS, os.Geteuid(), os.Getenv(RequireEnv) == "1")
}

func require(t tb, goos string, euid int, required bool) Identity {
	t.Helper()
	switch decide(goos, euid, required) {
	case outcomeSkip:
		t.Skipf("needs root on Linux to play two users (goos %s, euid %d); %s=1 makes this a failure", goos, euid, RequireEnv)
		return Identity{}
	case outcomeFail:
		t.Fatalf("%s=1, but this run cannot play two users: it needs root on Linux (goos %s, euid %d)", RequireEnv, goos, euid)
		return Identity{}
	}
	id := Identity{UID: defaultRuntime, GID: defaultRuntime}
	if v, ok := parseID(os.Getenv(runtimeUIDEnv)); ok {
		id.UID = v
	}
	if v, ok := parseID(os.Getenv(runtimeGIDEnv)); ok {
		id.GID = v
	}
	if id.UID == 0 {
		t.Fatalf("the runtime cannot be played by uid 0")
		return Identity{}
	}
	return id
}

type outcome int

const (
	outcomeRun outcome = iota
	outcomeSkip
	outcomeFail
)

// decide is Require's rule: run as root on Linux; otherwise skip, or fail
// when the run requires two users.
func decide(goos string, euid int, required bool) outcome {
	switch {
	case goos == "linux" && euid == 0:
		return outcomeRun
	case required:
		return outcomeFail
	default:
		return outcomeSkip
	}
}

func parseID(raw string) (uint32, bool) {
	if raw == "" {
		return 0, false
	}
	v, err := strconv.ParseUint(raw, 10, 32)
	return uint32(v), err == nil
}

// Dir returns a new directory, removed when the test ends, that every
// user may enter (0755): t.TempDir's own directories are 0700, which the
// runtime's uid cannot traverse.
func Dir(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "twouid-")
	if err != nil {
		t.Fatalf("create a directory both users can enter: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatalf("open %s to both users: %v", dir, err)
	}
	return dir
}

// Give makes path, and only path, the runtime's.
func (id Identity) Give(t testing.TB, path string) {
	t.Helper()
	if err := os.Lchown(path, int(id.UID), int(id.GID)); err != nil {
		t.Fatalf("give %s to %d:%d: %v", path, id.UID, id.GID, err)
	}
}
