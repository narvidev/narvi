package piproc

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
)

// TestTwoUID_TheSpoolIsTheRuntimesToWrite: as root, the sandbox agent reads
// what pi's user wrote in the spool, and nothing that user could not have
// read itself: a file of root's, hard-linked or symlinked into it, is
// refused. Once the spool is closed, that user can put nothing there.
func TestTwoUID_TheSpoolIsTheRuntimesToWrite(t *testing.T) {
	runtime := gitdirtest.Require(t)
	layout := gitdirtest.NewLayout(t, runtime)
	slot := layout.Dir(t, "pi-spool-slot")
	s := &spool{dir: filepath.Join(slot, "spool"), own: Ownership{RootUID: os.Getuid(), RuntimeUID: int(runtime.UID), RuntimeGID: int(runtime.GID)}}
	asRuntime := func(script string) error {
		cmd := exec.Command("sh", "-c", script)
		cmd.Dir = "/"
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: runtime.Credential()}
		return cmd.Run()
	}
	if err := s.start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := asRuntime("umask 077; printf request > " + s.dir + "/1.json"); err != nil {
		t.Fatalf("the runtime cannot write in its spool: %v", err)
	}
	if data, err := s.read(1, 7); err != nil || string(data) != "request" {
		t.Fatalf("read = %q, %v; want what the runtime wrote", data, err)
	}
	secret := filepath.Join(slot, "secret")
	write(t, secret, "secrets")
	if err := asRuntime("cat " + secret); err == nil {
		t.Fatal("the runtime reads root's file: this test proves nothing")
	}
	// Linked by root, since a kernel may refuse the runtime the hard link.
	if err := errors.Join(os.Link(secret, filepath.Join(s.dir, "2.json")), os.Symlink(secret, filepath.Join(s.dir, "3.json"))); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int64{2, 3} {
		if data, err := s.read(n, 7); !errors.Is(err, ErrSpool) {
			t.Fatalf("read(%d) = %q, %v; want root's file refused", n, data, err)
		}
	}
	if data, err := os.ReadFile(secret); err != nil || string(data) != "secrets" {
		t.Fatalf("root's file is %q, %v", data, err)
	}
	if err := s.close(false); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := asRuntime("mkdir " + s.dir + " || touch " + s.dir + "/4.json"); err == nil {
		t.Fatal("the runtime makes the spool again once it is closed")
	}
}
