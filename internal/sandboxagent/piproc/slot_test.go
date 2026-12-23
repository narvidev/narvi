package piproc

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
		if err := PrepareSlot(s, f.toolsDir, own, nil, nil, nil); err != nil {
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

	if err := PrepareSlot(a, f.toolsDir, own, nil, nil, nil); err != nil {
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
	if raw, err := os.ReadFile(a.AuthPath()); err != nil || string(raw) != "{}" {
		t.Errorf("auth file holds %q, %v; want {}", raw, err)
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
			if err := PrepareSlot(s, f.toolsDir, testOwnership(), nil, nil, nil); err != nil {
				t.Fatal(err)
			}
			if tt.edit == nil {
				if err := checkAgentDir(s, f.toolsDir, testOwnership(), nil); err != nil {
					t.Fatalf("checkAgentDir(as laid out) = %v", err)
				}
				return
			}
			tt.edit(t, s, f.toolsDir)
			if err := checkAgentDir(s, f.toolsDir, testOwnership(), nil); !errors.Is(err, ErrFileCheck) {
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

// testModels is one model added in Settings, as a spawn declares it.
func testModels() []piruntime.ModelEntry {
	return []piruntime.ModelEntry{{
		Provider: piruntime.ProviderAnthropic, ID: "claude-next-2", ContextWindow: 200_000,
		Levels: []string{"low", "medium", "high"}, DefaultLevel: "medium",
		Prices: piruntime.ModelPrices{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75},
	}}
}

// TestPrepareSlot_WritesTheModelsFile: a spawn that declares models gets
// models.json in its agent directory beside auth.json and bin/, holding
// exactly piruntime.ModelsFile's bytes, root's and read-only, which
// checkAgentDir then requires; a set ModelsFile refuses refuses the slot.
func TestPrepareSlot_WritesTheModelsFile(t *testing.T) {
	f := newFixture(t)
	afterSlotPrepared = func(piruntime.Slot) {}
	own := testOwnership()
	s := piruntime.SlotIn(f.procDir, 0)
	if err := PrepareSlot(s, f.toolsDir, own, testModels(), nil, nil); err != nil {
		t.Fatalf("PrepareSlot = %v", err)
	}
	want, err := piruntime.ModelsFile(testModels())
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(s.AgentDir())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{authFileName, "bin", piruntime.ModelsFileName}) {
		t.Errorf("the agent directory holds %v", names)
	}
	path := filepath.Join(s.AgentDir(), piruntime.ModelsFileName)
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if uid, _ := owner(info); !info.Mode().IsRegular() || info.Mode().Perm() != 0o444 || uid != own.RootUID {
		t.Errorf("models.json: mode %v, owner %d; want a regular 0444 file of uid %d", info.Mode(), uid, own.RootUID)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(want) {
		t.Errorf("models.json holds %q, %v; want %q", got, err, want)
	}
	if err := checkAgentDir(s, f.toolsDir, own, agentFilesFor(want, nil)); err != nil {
		t.Errorf("checkAgentDir(as laid out) = %v", err)
	}

	bad := testModels()
	bad[0].ID = "claude-haiku-4-5"
	if err := PrepareSlot(s, f.toolsDir, own, bad, nil, nil); !errors.Is(err, piruntime.ErrModelsFile) {
		t.Errorf("PrepareSlot(a model the generated catalogue lists) = %v, want ErrModelsFile", err)
	}
}

// TestPrepareSlot_RefusesATokenBeforeLayingOut: a ChatGPT token the auth
// file cannot hold refuses the slot before anything in it changes: what
// the previous holder left is still there, and nothing is written.
func TestPrepareSlot_RefusesATokenBeforeLayingOut(t *testing.T) {
	f := newFixture(t)
	afterSlotPrepared = func(piruntime.Slot) {}
	own := testOwnership()
	s := piruntime.SlotIn(f.procDir, 0)
	if err := PrepareSlot(s, f.toolsDir, own, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	left := filepath.Join(s.Tmp(), "left-by-a-command")
	writeMode(t, left, "x", 0o600)
	if err := PrepareSlot(s, f.toolsDir, own, nil, &piruntime.ChatGPTToken{Expires: 1767225600000}, nil); !errors.Is(err, piruntime.ErrAuthFile) {
		t.Errorf("PrepareSlot(a token without its access token) = %v, want ErrAuthFile", err)
	}
	if _, err := os.Lstat(left); err != nil {
		t.Errorf("the refused slot was laid out anyway: %v", err)
	}
	assertAuth(t, s.AuthDir(), "{}")
}

// TestPrepareSlot_NoEntriesNoFile: a spawn that declares no model gets no
// models.json, even in a slot whose previous holder had one.
func TestPrepareSlot_NoEntriesNoFile(t *testing.T) {
	f := newFixture(t)
	afterSlotPrepared = func(piruntime.Slot) {}
	own := testOwnership()
	s := piruntime.SlotIn(f.procDir, 0)
	for _, models := range [][]piruntime.ModelEntry{nil, testModels(), {}} {
		if err := PrepareSlot(s, f.toolsDir, own, models, nil, nil); err != nil {
			t.Fatalf("PrepareSlot(%d models) = %v", len(models), err)
		}
	}
	if _, err := os.Lstat(filepath.Join(s.AgentDir(), piruntime.ModelsFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("after a spawn with no model, models.json: %v; want none", err)
	}
	if err := checkAgentDir(s, f.toolsDir, own, nil); err != nil {
		t.Errorf("checkAgentDir(no models) = %v", err)
	}
}

// TestCheckAgentDir_RefusesAModelsFileItDidNotWrite: only the models file
// written for this spawn passes: other bytes, another mode, a link, a
// missing file, another owner, or a file when none was written, refuse.
func TestCheckAgentDir_RefusesAModelsFileItDidNotWrite(t *testing.T) {
	want, err := piruntime.ModelsFile(testModels())
	if err != nil {
		t.Fatal(err)
	}
	replace := func(t *testing.T, s piruntime.Slot, edit func(path string)) {
		t.Helper()
		withWritable(t, s.AgentDir(), func() {
			path := filepath.Join(s.AgentDir(), piruntime.ModelsFileName)
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			edit(path)
		})
	}
	tests := []struct {
		name  string
		edit  func(t *testing.T, s piruntime.Slot)
		check func(s piruntime.Slot, toolsDir string) error
	}{
		{"other bytes", func(t *testing.T, s piruntime.Slot) {
			replace(t, s, func(path string) {
				writeMode(t, path, strings.Replace(string(want), `"input": 3`, `"input": 0.000003`, 1), 0o444)
			})
		}, nil},
		{"the same bytes and one more", func(t *testing.T, s piruntime.Slot) {
			replace(t, s, func(path string) { writeMode(t, path, string(want)+" ", 0o444) })
		}, nil},
		{"a writable file", func(t *testing.T, s piruntime.Slot) {
			replace(t, s, func(path string) { writeMode(t, path, string(want), 0o644) })
		}, nil},
		{"a link to the same bytes", func(t *testing.T, s piruntime.Slot) {
			elsewhere := filepath.Join(filepath.Dir(s.Dir), "models-elsewhere.json")
			writeMode(t, elsewhere, string(want), 0o444)
			replace(t, s, func(path string) {
				if err := os.Symlink(elsewhere, path); err != nil {
					t.Fatal(err)
				}
			})
		}, nil},
		{"no file", func(t *testing.T, s piruntime.Slot) { replace(t, s, func(string) {}) }, nil},
		{"another owner", nil, func(s piruntime.Slot, _ string) error {
			other := testOwnership()
			other.RootUID++
			return checkAgentFile(filepath.Join(s.AgentDir(), piruntime.ModelsFileName), agentFile{piruntime.ModelsFileName, want, modelsFileMode}, other)
		}},
		{"a file when none was written", nil, func(s piruntime.Slot, toolsDir string) error {
			return checkAgentDir(s, toolsDir, testOwnership(), nil)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			afterSlotPrepared = func(piruntime.Slot) {}
			s := piruntime.SlotIn(f.procDir, 0)
			if err := PrepareSlot(s, f.toolsDir, testOwnership(), testModels(), nil, nil); err != nil {
				t.Fatal(err)
			}
			if tt.edit != nil {
				tt.edit(t, s)
			}
			check := tt.check
			if check == nil {
				check = func(s piruntime.Slot, toolsDir string) error {
					return checkAgentDir(s, toolsDir, testOwnership(), agentFilesFor(want, nil))
				}
			}
			if err := check(s, f.toolsDir); !errors.Is(err, ErrFileCheck) {
				t.Errorf("check = %v, want ErrFileCheck", err)
			}
		})
	}
}

// TestPrepareSlot_WritesTheMCPFile: a spawn given an MCP configuration
// gets mcp.json in its agent directory, beside models.json when it
// declares models too, holding exactly the configuration, root's, readable
// by the runtime's group alone and read-only, which checkAgentDir then
// requires; a world-readable one, other bytes, or one where none was
// written, refuse; a later spawn given none leaves none.
func TestPrepareSlot_WritesTheMCPFile(t *testing.T) {
	f := newFixture(t)
	afterSlotPrepared = func(piruntime.Slot) {}
	own := testOwnership()
	s := piruntime.SlotIn(f.procDir, 0)
	mcp := []byte(`{"autoEnableCodemode":false,"mcpServers":{"docs":{"url":"https://h.test","exposure":"direct"}}}` + "\n")
	if err := PrepareSlot(s, f.toolsDir, own, testModels(), nil, mcp); err != nil {
		t.Fatalf("PrepareSlot = %v", err)
	}
	entries, err := os.ReadDir(s.AgentDir())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{authFileName, "bin", piruntime.MCPFileName, piruntime.ModelsFileName}) {
		t.Errorf("the agent directory holds %v", names)
	}
	path := filepath.Join(s.AgentDir(), piruntime.MCPFileName)
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if uid, gid := owner(info); !info.Mode().IsRegular() || info.Mode().Perm() != 0o440 || uid != own.RootUID || gid != own.RuntimeGID {
		t.Errorf("mcp.json: mode %v, owner %d:%d; want a regular 0440 file of %d:%d", info.Mode(), uid, gid, own.RootUID, own.RuntimeGID)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(mcp) {
		t.Errorf("mcp.json holds %q, %v; want %q", got, err, mcp)
	}
	models, err := piruntime.ModelsFile(testModels())
	if err != nil {
		t.Fatal(err)
	}
	files := agentFilesFor(models, mcp)
	if err := checkAgentDir(s, f.toolsDir, own, files); err != nil {
		t.Errorf("checkAgentDir(as laid out) = %v", err)
	}
	if err := checkAgentDir(s, f.toolsDir, own, agentFilesFor(models, nil)); !errors.Is(err, ErrFileCheck) {
		t.Errorf("checkAgentDir(an mcp.json where none was written) = %v, want ErrFileCheck", err)
	}
	if err := checkAgentDir(s, f.toolsDir, own, agentFilesFor(models, append(slices.Clone(mcp), ' '))); !errors.Is(err, ErrFileCheck) {
		t.Errorf("checkAgentDir(other bytes) = %v, want ErrFileCheck", err)
	}
	withWritable(t, s.AgentDir(), func() {
		if err := os.Chmod(path, 0o444); err != nil {
			t.Fatal(err)
		}
	})
	if err := checkAgentDir(s, f.toolsDir, own, files); !errors.Is(err, ErrFileCheck) {
		t.Errorf("checkAgentDir(a world-readable mcp.json) = %v, want ErrFileCheck", err)
	}

	if err := PrepareSlot(s, f.toolsDir, own, nil, nil, nil); err != nil {
		t.Fatalf("PrepareSlot(no MCP) = %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("after a spawn with no MCP server, mcp.json: %v; want none", err)
	}
}
