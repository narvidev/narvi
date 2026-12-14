//go:build integration

package controlplane

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

// TestSeedCommand_AutomationRecordsTheDeploymentsDefaultRuntime: the seed
// command builds its automation store with the deployment's runtime offer
// (technical plan §45.3, decision 13), as serve does: on a deployment
// whose default runtime is pi, an automation the manifest seeds records
// pi -- the default as it is when it is seeded, exactly as one created
// through POST /api/automations naming none -- never the built-in
// default, OpenCode.
func TestSeedCommand_AutomationRecordsTheDeploymentsDefaultRuntime(t *testing.T) {
	setRequiredEnv(t)
	pool, connStr := newTestPool(t)
	t.Setenv("NARVI_DATABASE_URL", connStr)
	t.Setenv("NARVI_AGENT_RUNTIME_DEFAULT", "pi")
	t.Setenv("NARVI_PI_DEFAULT_MODEL", "anthropic/claude-haiku-4-5")
	// runSeedCommand installs its own default logger, as main does.
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })

	manifest := filepath.Join(t.TempDir(), "seed.yaml")
	if err := os.WriteFile(manifest, []byte(`automations:
  - name: seeded-on-the-default
    prompt: Sweep the dependencies.
    repos:
      - name: widget-app
        url: https://github.com/example-org/widget-app
    triggerType: manual
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runSeedCommand([]string{"-manifest", manifest}); err != nil {
		t.Fatalf("control-plane seed: %v", err)
	}
	var runtime string
	if err := pool.QueryRow(context.Background(), `SELECT agent_runtime FROM automations WHERE name = 'seeded-on-the-default'`).Scan(&runtime); err != nil {
		t.Fatalf("read the seeded automation: %v", err)
	}
	if runtime != "pi" {
		t.Fatalf("the seeded automation records %q, want the deployment's default, pi", runtime)
	}
}
