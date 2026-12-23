//go:build integration

package main

import (
	"context"
	"os"
	"path/filepath"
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
	os.Exit(m.Run())
}

// newPiTestAdapter is the pi adapter run() builds (piRuntimeConfig) over
// the pinned pi installed in piruntime/: only the image's fixed paths are
// moved under the test's own directory, and its provider is fake, which
// respond answers for. No turn reaches a real provider.
func newPiTestAdapter(t *testing.T, respond func(n int, req pitest.Request) []map[string]any) (*pi.Adapter, *pitest.Anthropic) {
	t.Helper()
	layout := pitest.RealLayout(t)
	pin := pitest.RealPin(t, layout)
	fake := pitest.NewAnthropic(t, respond)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := boot.Config{
		WorkspaceDir: filepath.Join(root, "workspace"),
		RuntimeUID:   uint32(os.Getuid()), RuntimeGID: uint32(os.Getgid()),
		SessionConfig: &sessionconfig.SessionConfig{SandboxId: "sbx-pi-test"},
	}
	run := filepath.Join(root, "run")
	home := boot.RuntimeHomePath(cfg.WorkspaceDir)
	for _, d := range []string{run, cfg.WorkspaceDir, home, filepath.Join(root, "tools")} {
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
	rc := piRuntimeConfig(supervisor.New(), cfg, platform.DefaultTimeouts(), nil, pin, "anthropic/"+pitest.RealModel)
	rc.Layout, rc.Slots, rc.ToolsDir = layout, piproc.NewSlots(filepath.Join(run, "proc")), filepath.Join(root, "tools")
	rc.InstructionsPath, rc.CommandEnvPath = filepath.Join(run, "instructions.md"), filepath.Join(run, "command-env.sh")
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
