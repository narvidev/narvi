package piproc

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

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
	s := &spool{dir: filepath.Join(slot, "spool"), removal: 10 * time.Second, own: Ownership{RootUID: os.Getuid(), RuntimeUID: int(runtime.UID), RuntimeGID: int(runtime.GID)}}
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

// TestTwoUID_ACommandCannotHoldTheSpool: a command left running, writing
// without end in the spool, does not keep the sandbox agent from closing it.
// One that opened the directory to everyone first writes in it no more, and it
// is removed; one that writes in a directory of its own under it holds the
// removal to its bound, writes nothing beside that directory, and once it is
// killed the rest is removed.
func TestTwoUID_ACommandCannotHoldTheSpool(t *testing.T) {
	runtime := gitdirtest.Require(t)
	layout := gitdirtest.NewLayout(t, runtime)
	s := &spool{dir: filepath.Join(layout.Dir(t, "pi-held-slot"), "spool"), removal: 500 * time.Millisecond,
		own: Ownership{RootUID: os.Getuid(), RuntimeUID: int(runtime.UID), RuntimeGID: int(runtime.GID)}}
	command := func(script string) *exec.Cmd {
		cmd := exec.Command("sh", "-c", script)
		cmd.Dir = "/"
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: runtime.Credential(), Setpgid: true}
		return cmd
	}
	// leave starts script and returns once it has written in the spool.
	leave := func(script, wrote string) (kill func()) {
		t.Helper()
		cmd := command(script)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if _, err := os.Lstat(filepath.Join(s.dir, wrote)); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the command wrote nothing")
			}
		}
		return func() {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_ = cmd.Wait()
		}
	}

	if err := s.start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	kill := leave("cd "+s.dir+"; chmod 0777 .; i=0; while :; do i=$((i+1)); : > f$i; done 2>/dev/null", "f1")
	defer kill()
	if err := s.close(false); err != nil {
		t.Fatalf("close against a command that opened the spool to everyone: %v", err)
	}
	if _, err := os.Lstat(s.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the spool is still there: %v", err)
	}

	if err := s.start(); err != nil {
		t.Fatalf("start again: %v", err)
	}
	killOwn := leave("mkdir "+s.dir+"/own; cd "+s.dir+"/own; for w in a b c d; do (i=0; while :; do i=$((i+1)); : > $w$i; done) & done 2>/dev/null; wait", "own/a1")
	defer killOwn()
	at := time.Now()
	err := s.close(false)
	if took := time.Since(at); took > 5*time.Second {
		t.Fatalf("close took %s, with a bound of %s", took, s.removal)
	}
	if err == nil {
		t.Log("the removal won the race against four writers")
	}
	if err := command("touch " + s.dir + "/beside").Run(); err == nil {
		t.Fatal("the runtime still writes in a spool that was closed")
	}
	killOwn()
	if err := s.close(true); err != nil {
		t.Fatalf("close once the command is killed: %v", err)
	}
	if _, err := os.Lstat(s.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the spool is still there: %v", err)
	}
}
