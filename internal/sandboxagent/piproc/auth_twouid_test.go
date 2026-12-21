package piproc

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
)

// The test in this file needs two users -- this process as root, as
// sandbox-agent runs in production, and pi's user as another uid -- and
// runs in CI's two-uid step (`make test-two-uids`). Elsewhere it skips.

// TestTwoUID_TheAuthFileIsTheRuntimes: resetAuth gives pi's auth file and
// its directory to the runtime's user and group, never to root: pi, which
// runs as that user, reads the file (0600) and takes its lock beside it.
// One uid cannot tell the two owners apart, which is why every other test
// of this package gives both roles the test's own uid.
func TestTwoUID_TheAuthFileIsTheRuntimes(t *testing.T) {
	runtime := gitdirtest.Require(t)
	layout := gitdirtest.NewLayout(t, runtime)
	own := Ownership{RootUID: os.Getuid(), RuntimeUID: int(runtime.UID), RuntimeGID: int(runtime.GID)}
	dir := filepath.Join(layout.Dir(t, "pi-slot"), "auth")
	content := []byte(`{"openai-codex":{"type":"oauth","access":"two-uid-access","refresh":"","expires":1767225600000}}`)
	if err := resetAuth(dir, own, content); err != nil {
		t.Fatalf("resetAuth: %v", err)
	}
	file := filepath.Join(dir, authFileName)
	for _, path := range []string{dir, file} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if uid, gid := owner(info); uid != own.RuntimeUID || gid != own.RuntimeGID {
			t.Errorf("%s is owned by %d:%d, want the runtime's %d:%d", path, uid, gid, own.RuntimeUID, own.RuntimeGID)
		}
	}
	asRuntime := func(name string, args ...string) ([]byte, error) {
		cmd := exec.Command(name, args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: runtime.Credential()}
		return cmd.Output()
	}
	if got, err := asRuntime("cat", file); err != nil || !bytes.Equal(got, content) {
		t.Errorf("the runtime reads %q (%v), want the file's content", got, err)
	}
	if _, err := asRuntime("touch", filepath.Join(dir, authFileName+".lock")); err != nil {
		t.Errorf("the runtime cannot take pi's lock beside the file: %v", err)
	}
}
