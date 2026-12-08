package piproc

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/piruntime"
)

// testOwnership gives every file to the user running the test: root's and
// the runtime's ids cannot be taken unprivileged.
func testOwnership() Ownership {
	return Ownership{RootUID: os.Getuid(), RuntimeUID: os.Getuid(), RuntimeGID: os.Getgid()}
}

// fixture is one spawn's directories, laid out as the image lays them out:
// a run directory holding the instructions, the command environment file,
// the auth directory and pi's own HOME and TMPDIR, an agent directory whose auth.json
// links into it, a working directory and the runtime's home.
type fixture struct {
	root, runDir, authDir, piHome, piTmp, agentDir, workDir, home, sessionDir string
	instructions, commandEnv                                                  string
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
		agentDir: filepath.Join(root, "agent"),
		workDir:  filepath.Join(root, "workspace"),
		home:     filepath.Join(root, "home"),
	}
	f.authDir = filepath.Join(f.runDir, "auth")
	f.piHome = filepath.Join(f.runDir, "home")
	f.piTmp = filepath.Join(f.runDir, "tmp")
	f.sessionDir = filepath.Join(f.home, "pi-sessions")
	f.instructions = filepath.Join(f.runDir, "instructions.md")
	f.commandEnv = filepath.Join(f.runDir, "command-env.sh")
	for _, d := range []string{f.runDir, filepath.Join(f.agentDir, "bin"), f.workDir, f.home} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(f.authDir, authFileName), filepath.Join(f.agentDir, authFileName)); err != nil {
		t.Fatal(err)
	}
	if err := WriteInstructions(f.instructions, []byte("Narvi instructions marker NARVI-INSTR-7f3.\n"), testOwnership()); err != nil {
		t.Fatal(err)
	}
	if err := WriteCommandEnv(f.commandEnv, f.home, nil, testOwnership()); err != nil {
		t.Fatal(err)
	}
	return f
}

// config is a spawn of layout from f, with key as its Anthropic key.
func (f fixture) config(layout piruntime.Layout, pin piruntime.Pinned, sessionID, key string) Config {
	var keys []piruntime.APIKey
	if key != "" {
		keys = []piruntime.APIKey{{Provider: piruntime.ProviderAnthropic, Key: key}}
	}
	layout.AgentDir = f.agentDir
	return Config{
		Profile: piruntime.Profile{
			Layout:           layout,
			WorkDir:          f.workDir,
			SessionDir:       f.sessionDir,
			SessionID:        sessionID,
			InstructionsPath: f.instructions,
			Tools:            []string{"read", "bash"},
		},
		Environment: piruntime.Environment{Home: f.piHome, TmpDir: f.piTmp, CommandEnvPath: f.commandEnv, APIKeys: keys},
		Pin:         pin,
		AuthDir:     f.authDir,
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
