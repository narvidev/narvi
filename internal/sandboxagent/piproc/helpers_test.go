package piproc

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/piruntime"
)

// leaderExitEnv makes this test binary, started with it, play a process
// whose main thread exits while another thread keeps running (Linux): its
// /proc stat then reads 'Z' although it is alive, and it cannot be reaped
// until its last thread exits.
const leaderExitEnv = "NARVI_PI_TEST_LEADER_EXIT"

// TestMain lets this package's test binary run pi's reaper, which Spawn
// re-executes this binary as: without it, that child would run the whole
// test suite instead.
func TestMain(m *testing.M) {
	runLeaderExitIfRequested()
	RunReaperIfRequested(os.Args)
	os.Exit(m.Run())
}

// testOwnership gives every file to the user running the test: root's and
// the runtime's ids cannot be taken unprivileged.
func testOwnership() Ownership {
	return Ownership{RootUID: os.Getuid(), RuntimeUID: os.Getuid(), RuntimeGID: os.Getgid()}
}

// fixture is one spawn's directories, laid out as the image lays them out:
// a run directory holding the instructions, the command environment file
// and the slots, a tools directory, a working directory and the runtime's
// home. agentDir is a seed directory, not an agent directory pi is given:
// whatever a test writes there is copied into every slot's agent
// directory once the slot is laid out and checked, with its modes, so a
// test can play a writable or a read-only agent directory holding
// something. authDir, piHome and piTmp are slot 0's, the slot a lone
// process runs in.
type fixture struct {
	root, runDir, procDir, toolsDir, agentDir, workDir, home, sessionDir string
	authDir, piHome, piTmp                                               string
	instructions, commandEnv                                             string
	slots                                                                *Slots
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	root := t.TempDir()
	// The canonical path, since macOS's temporary directory is behind a
	// symlink and pi resolves what it is given.
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	f := fixture{
		root:     root,
		runDir:   filepath.Join(root, "run"),
		toolsDir: filepath.Join(root, "tools"),
		agentDir: filepath.Join(root, "agent-seed"),
		workDir:  filepath.Join(root, "workspace"),
		home:     filepath.Join(root, "home"),
	}
	f.procDir = filepath.Join(f.runDir, "proc")
	slot0 := piruntime.SlotIn(f.procDir, 0)
	f.authDir, f.piHome, f.piTmp = slot0.AuthDir(), slot0.Home(), slot0.Tmp()
	f.sessionDir = filepath.Join(f.home, "pi-sessions")
	f.instructions = filepath.Join(f.runDir, "instructions.md")
	f.commandEnv = filepath.Join(f.runDir, "command-env.sh")
	f.slots = NewSlots(f.procDir)
	for _, d := range []string{f.runDir, f.toolsDir, f.agentDir, f.workDir, f.home} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := WriteInstructions(f.instructions, []byte("Narvi instructions marker NARVI-INSTR-7f3.\n"), testOwnership()); err != nil {
		t.Fatal(err)
	}
	if err := WriteCommandEnv(f.commandEnv, f.home, nil, testOwnership()); err != nil {
		t.Fatal(err)
	}
	seed := f.agentDir
	afterSlotPrepared = func(slot piruntime.Slot) { copySeed(t, seed, slot.AgentDir()) }
	t.Cleanup(func() { afterSlotPrepared = func(piruntime.Slot) {} })
	// A slot's directories end read-only; the test's directories must be
	// removable.
	t.Cleanup(func() { makeWritable(root) })
	return f
}

// copySeed copies the seed directory's entries into an agent directory,
// with their modes, and gives the agent directory the seed's own mode. An
// empty seed leaves the agent directory as PrepareSlot laid it out.
func copySeed(t *testing.T, seed, agent string) {
	t.Helper()
	entries, err := os.ReadDir(seed)
	if err != nil || len(entries) == 0 {
		return
	}
	info, err := os.Stat(seed)
	if err != nil {
		t.Error(err)
		return
	}
	if err := os.Chmod(agent, 0o700); err != nil {
		t.Error(err)
		return
	}
	if err := copyTree(seed, agent); err != nil {
		t.Error(err)
	}
	if err := os.Chmod(agent, info.Mode().Perm()); err != nil {
		t.Error(err)
	}
}

// copyTree copies src's entries into dst, which exists.
func copyTree(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		from, to := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		info, err := os.Lstat(from)
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(from)
			if err != nil {
				return err
			}
			if err := os.Symlink(target, to); err != nil {
				return err
			}
		case info.IsDir():
			if err := os.Mkdir(to, 0o700); err != nil {
				return err
			}
			if err := copyTree(from, to); err != nil {
				return err
			}
			if err := os.Chmod(to, info.Mode().Perm()); err != nil {
				return err
			}
		default:
			data, err := os.ReadFile(from)
			if err != nil {
				return err
			}
			if err := os.WriteFile(to, data, 0o600); err != nil {
				return err
			}
			if err := os.Chmod(to, info.Mode().Perm()); err != nil {
				return err
			}
		}
	}
	return nil
}

// makeWritable makes every directory under root writable by its owner.
func makeWritable(root string) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o755)
		}
		return nil
	})
}

// config is a spawn of layout from f, with key as its Anthropic key, in
// build mode with read and bash.
func (f fixture) config(layout piruntime.Layout, pin piruntime.Pinned, sessionID, key string) Config {
	var keys []piruntime.APIKey
	if key != "" {
		keys = []piruntime.APIKey{{Provider: piruntime.ProviderAnthropic, Key: key}}
	}
	return Config{
		Profile: piruntime.Profile{
			Layout:           layout,
			WorkDir:          f.workDir,
			SessionDir:       f.sessionDir,
			SessionID:        sessionID,
			Mode:             piruntime.ModeBuild,
			InstructionsPath: f.instructions,
			Tools:            []string{"read", "bash"},
		},
		Environment: piruntime.Environment{CommandEnvPath: f.commandEnv, APIKeys: keys},
		Pin:         pin,
		Slots:       f.slots,
		ToolsDir:    f.toolsDir,
		Ownership:   testOwnership(),
		Timeouts:    TimeoutsFrom(platform.DefaultTimeouts()),
	}
}

func writeExecutable(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}
