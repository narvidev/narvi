//go:build integration

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/adapters/outbound/pi"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/boot"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
	"github.com/narvidev/narvi/piruntime"
)

// TestMain lets this package's test binary run pi's reaper, as the sandbox
// agent's own binary does.
func TestMain(m *testing.M) {
	piproc.RunReaperIfRequested(os.Args)
	code := m.Run()
	if integrationAgentDir != "" {
		_ = os.RemoveAll(integrationAgentDir)
	}
	os.Exit(code)
}

// integrationAgentDir holds integrationAgentBinary's build, "" until a test
// asks for it.
var integrationAgentDir string

// integrationAgentBinary is an integration build of this binary, built once
// for every test that runs it.
var integrationAgentBinary = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "narvi-sandbox-agent-")
	if err != nil {
		return "", err
	}
	integrationAgentDir = dir
	path := filepath.Join(dir, "sandbox-agent-under-test")
	if out, err := exec.Command("go", "build", "-tags", "integration", "-o", path, ".").CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build -tags integration sandbox-agent: %w\n%s", err, out)
	}
	return path, nil
})

// testPiInstall is the pinned pi installed in piruntime/, with the files
// and directories the agent writes for it under root, the test's own
// directory.
func testPiInstall(t *testing.T) (install piInstall, root string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	layout := pitest.RealLayout(t)
	run, tools := filepath.Join(root, "run"), filepath.Join(root, "tools")
	for _, d := range []string{run, tools} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// A slot's directories are read-only once laid out.
	t.Cleanup(func() {
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o755)
			}
			return nil
		})
	})
	return piInstall{
		Pin:              pitest.RealPin(t, layout),
		Layout:           layout,
		ToolsDir:         tools,
		ProcDir:          filepath.Join(run, "proc"),
		InstructionsPath: filepath.Join(run, "instructions.md"),
		CommandEnvPath:   filepath.Join(run, "command-env.sh"),
	}, root
}

// newPiTestAdapter is the pi adapter run() builds (piRuntimeConfig) over
// the pinned pi installed in piruntime/: only the image's fixed paths are
// moved under the test's own directory, and its provider is fake, which
// respond answers for. No turn reaches a real provider.
func newPiTestAdapter(t *testing.T, respond func(n int, req pitest.Request) []map[string]any) (*pi.Adapter, *pitest.Anthropic) {
	t.Helper()
	install, root := testPiInstall(t)
	fake := pitest.NewAnthropic(t, respond)
	cfg := boot.Config{
		WorkspaceDir: filepath.Join(root, "workspace"),
		RuntimeUID:   uint32(os.Getuid()), RuntimeGID: uint32(os.Getgid()),
		SessionConfig: &sessionconfig.SessionConfig{SandboxId: "sbx-pi-test"},
	}
	home := boot.RuntimeHomePath(cfg.WorkspaceDir)
	for _, d := range []string{cfg.WorkspaceDir, home} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rc := piRuntimeConfig(supervisor.New(), cfg, platform.DefaultTimeouts(), nil, install, "anthropic/"+pitest.RealModel)
	rc.Credentials = func(context.Context) (piruntime.Credentials, error) {
		return piruntime.Credentials{APIKeys: []piruntime.APIKey{{Provider: piruntime.ProviderAnthropic, Key: "sk-ant-test"}}}, nil
	}
	if err := piproc.WriteInstructions(rc.InstructionsPath, piInstructions("", nil), rc.Ownership); err != nil {
		t.Fatal(err)
	}
	if err := piproc.WriteCommandEnv(rc.CommandEnvPath, home, nil, rc.Ownership); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(piproc.SetTestAgentFiles(map[string]string{"models.json": fake.ModelsJSON(nil)}))
	adapter := pi.New(rc)
	t.Cleanup(adapter.Close)
	return adapter, fake
}
