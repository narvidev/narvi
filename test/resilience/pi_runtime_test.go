//go:build integration

package resilience_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/narvidev/narvi/internal/adapters/outbound/pi"
	"github.com/narvidev/narvi/internal/platform"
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

// newPiRuntime is pi's adapter over the pinned pi installed in piruntime/,
// working in a directory holding files, its provider a loopback fake
// respond answers for. No turn reaches a real provider.
func newPiRuntime(t *testing.T, files map[string]string, respond func(n int, req pitest.Request) []map[string]any) *pi.Adapter {
	t.Helper()
	layout := pitest.RealLayout(t)
	pin := pitest.RealPin(t, layout)
	fake := pitest.NewAnthropic(t, respond)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run, work, home, tools := filepath.Join(root, "run"), filepath.Join(root, "workspace"), filepath.Join(root, "home"), filepath.Join(root, "tools")
	for _, d := range []string{run, work, home, tools} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(work, name), []byte(content), 0o644); err != nil {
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
	own := piproc.Ownership{RootUID: os.Getuid(), RuntimeUID: os.Getuid(), RuntimeGID: os.Getgid()}
	cfg := pi.Config{
		Supervisor:       supervisor.New(),
		Layout:           layout,
		Pin:              pin,
		Slots:            piproc.NewSlots(filepath.Join(run, "proc")),
		ToolsDir:         tools,
		WorkDir:          work,
		SessionDir:       filepath.Join(home, "pi-sessions"),
		InstructionsPath: filepath.Join(run, "instructions.md"),
		CommandEnvPath:   filepath.Join(run, "command-env.sh"),
		Ownership:        own,
		Timeouts:         piproc.TimeoutsFrom(platform.DefaultTimeouts()),
		DefaultModel:     "anthropic/" + pitest.RealModel,
		SandboxID:        "sbx-resilience-pi",
		Credentials: func(context.Context) (piruntime.Credentials, error) {
			return piruntime.Credentials{APIKeys: []piruntime.APIKey{{Provider: piruntime.ProviderAnthropic, Key: "sk-ant-test"}}}, nil
		},
	}
	if err := piproc.WriteInstructions(cfg.InstructionsPath, []byte("Narvi's instructions for the resilience tests.\n"), own); err != nil {
		t.Fatal(err)
	}
	if err := piproc.WriteCommandEnv(cfg.CommandEnvPath, home, nil, own); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(piproc.SetTestAgentFiles(map[string]string{"models.json": fake.ModelsJSON(nil)}))
	adapter := pi.New(cfg)
	t.Cleanup(adapter.Close)
	return adapter
}
