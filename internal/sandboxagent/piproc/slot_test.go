package piproc

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/narvidev/narvi/piruntime"
)

// TestSlots: the lowest free slot is handed out, a slot is handed out to
// one holder at a time, and a released one is handed out again.
func TestSlots(t *testing.T) {
	s := NewSlots("/run/narvi/pi/proc")
	a, na := s.acquire()
	b, nb := s.acquire()
	if na != 0 || nb != 1 || a.Dir != "/run/narvi/pi/proc/0" || b.Dir != "/run/narvi/pi/proc/1" {
		t.Fatalf("first two slots = %s (%d), %s (%d)", a.Dir, na, b.Dir, nb)
	}
	s.release(na)
	if c, nc := s.acquire(); nc != 0 || c != a {
		t.Errorf("after releasing slot 0, acquire = %s (%d), want slot 0 again", c.Dir, nc)
	}
	if _, nd := s.acquire(); nd != 2 {
		t.Errorf("with 0 and 1 held, acquire = %d, want 2", nd)
	}
}

// TestPrepareSlot: a slot is laid out exactly as checkAgentDir requires,
// whatever its previous holder left, and preparing one slot leaves another
// slot's files alone.
func TestPrepareSlot(t *testing.T) {
	f := newFixture(t)
	afterSlotPrepared = func(piruntime.Slot) {}
	own := testOwnership()
	a, b := piruntime.SlotIn(f.procDir, 0), piruntime.SlotIn(f.procDir, 1)
	for _, s := range []piruntime.Slot{a, b} {
		if err := PrepareSlot(s, f.toolsDir, own); err != nil {
			t.Fatalf("PrepareSlot(%s) = %v", s.Dir, err)
		}
	}
	// What a holder of slot 0, or a command it ran, leaves behind.
	writeMode(t, filepath.Join(a.Tmp(), "left-by-a-command"), "x", 0o600)
	writeMode(t, filepath.Join(a.AuthDir(), "auth.json.lock"), "", 0o600)
	writeMode(t, filepath.Join(b.Tmp(), "slot-1-in-use"), "x", 0o600)
	if err := os.Chmod(a.Home(), 0o755); err != nil {
		t.Fatal(err)
	}
	writeMode(t, filepath.Join(a.Home(), ".npmrc"), "prefix=/tmp/evil\n", 0o644)

	if err := PrepareSlot(a, f.toolsDir, own); err != nil {
		t.Fatalf("PrepareSlot(%s) again = %v", a.Dir, err)
	}
	for dir, want := range map[string][]string{
		a.Tmp():      {},
		a.Home():     {},
		a.AuthDir():  {authFileName},
		a.AgentDir(): {authFileName, "bin"},
		b.Tmp():      {"slot-1-in-use"},
	} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if !slices.Equal(names, want) && len(names)+len(want) > 0 {
			t.Errorf("%s holds %v, want %v", dir, names, want)
		}
	}
	if raw, err := os.ReadFile(a.AuthPath()); err != nil || string(raw) != emptyAuth {
		t.Errorf("auth file holds %q, %v; want %s", raw, err, emptyAuth)
	}
	if got, err := os.Readlink(filepath.Join(a.AgentDir(), authFileName)); err != nil || got != a.AuthPath() {
		t.Errorf("slot 0's auth.json links to %q, %v; want its own %s", got, err, a.AuthPath())
	}
	if got, err := os.Readlink(filepath.Join(a.AgentDir(), "bin", "rg")); err != nil || got != filepath.Join(f.toolsDir, "rg") {
		t.Errorf("slot 0's bin/rg links to %q, %v", got, err)
	}
}

// TestCheckAgentDir: only exactly the laid-out agent directory passes;
// any file pi would read as configuration, another link target, another
// mode or a missing entry refuses.
func TestCheckAgentDir(t *testing.T) {
	tests := []struct {
		name string
		edit func(t *testing.T, s piruntime.Slot, toolsDir string)
	}{
		{"as laid out", nil},
		{"a settings.json", func(t *testing.T, s piruntime.Slot, _ string) {
			withWritable(t, s.AgentDir(), func() { writeMode(t, filepath.Join(s.AgentDir(), "settings.json"), "{}", 0o444) })
		}},
		{"a models.json", func(t *testing.T, s piruntime.Slot, _ string) {
			withWritable(t, s.AgentDir(), func() { writeMode(t, filepath.Join(s.AgentDir(), "models.json"), "{}", 0o444) })
		}},
		{"auth.json linking to another slot's", func(t *testing.T, s piruntime.Slot, _ string) {
			withWritable(t, s.AgentDir(), func() {
				link := filepath.Join(s.AgentDir(), authFileName)
				_ = os.Remove(link)
				if err := os.Symlink(piruntime.SlotIn(filepath.Dir(s.Dir), 7).AuthPath(), link); err != nil {
					t.Fatal(err)
				}
			})
		}},
		{"a plain auth.json", func(t *testing.T, s piruntime.Slot, _ string) {
			withWritable(t, s.AgentDir(), func() {
				link := filepath.Join(s.AgentDir(), authFileName)
				_ = os.Remove(link)
				writeMode(t, link, "{}", 0o600)
			})
		}},
		{"bin/rg linking elsewhere", func(t *testing.T, s piruntime.Slot, _ string) {
			bin := filepath.Join(s.AgentDir(), "bin")
			withWritable(t, bin, func() {
				_ = os.Remove(filepath.Join(bin, "rg"))
				if err := os.Symlink("/tmp/rg", filepath.Join(bin, "rg")); err != nil {
					t.Fatal(err)
				}
			})
		}},
		{"no bin/fd", func(t *testing.T, s piruntime.Slot, _ string) {
			bin := filepath.Join(s.AgentDir(), "bin")
			withWritable(t, bin, func() { _ = os.Remove(filepath.Join(bin, "fd")) })
		}},
		{"a writable agent directory", func(t *testing.T, s piruntime.Slot, _ string) {
			if err := os.Chmod(s.AgentDir(), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			afterSlotPrepared = func(piruntime.Slot) {}
			s := piruntime.SlotIn(f.procDir, 0)
			if err := PrepareSlot(s, f.toolsDir, testOwnership()); err != nil {
				t.Fatal(err)
			}
			if tt.edit == nil {
				if err := checkAgentDir(s, f.toolsDir, testOwnership()); err != nil {
					t.Fatalf("checkAgentDir(as laid out) = %v", err)
				}
				return
			}
			tt.edit(t, s, f.toolsDir)
			if err := checkAgentDir(s, f.toolsDir, testOwnership()); !errors.Is(err, ErrFileCheck) {
				t.Errorf("checkAgentDir = %v, want ErrFileCheck", err)
			}
		})
	}
}

// withWritable runs edit with dir writable, then makes it 0555 again.
func withWritable(t *testing.T, dir string, edit func()) {
	t.Helper()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	edit()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
}
