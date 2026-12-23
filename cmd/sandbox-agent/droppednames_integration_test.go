//go:build integration

// The real sandbox-agent binary's boot notes for the stored variables this
// session is not given because of their names (droppednames.go), through a
// real boot. Reuses push_integration_test.go's binary build, git server,
// fake control plane and subprocess runner.
package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRun_DroppedNamesReachTheManifest: a sandbox secret, an automation's
// variable and a generic cloud identity binding, each delivered under a
// provider's key variable, are named in the workspace's AGENTS.md, never
// with a value; what is delivered beside them under a name of its own is
// not.
func TestRun_DroppedNamesReachTheManifest(t *testing.T) {
	checkRunDroppedNamesReachTheManifest(t, openCodeAgent(t))
}

func TestRun_DroppedNamesReachTheManifest_OnPi(t *testing.T) {
	t.Parallel()
	checkRunDroppedNamesReachTheManifest(t, piAgent(t))
}

func checkRunDroppedNamesReachTheManifest(t *testing.T, agent wholeAgent) {
	gitServerURL := setUpBareRepoAndServer(t)
	workspaceDir := t.TempDir()
	const sessionID, value = "dropped-names-session", "stored-value"

	fcp := newFakeControlPlane(t, sessionID, false)
	for route, body := range map[string]string{
		"sandbox-secrets":       `{"secrets":{"HF_TOKEN":"` + value + `","DATABASE_URL":"` + value + `"}}`,
		"automation-env-vars":   `{"envVars":{"MISTRAL_API_KEY":"` + value + `","TARGET_ENV":"` + value + `"}}`,
		"cloud-identity-config": `{"bindings":[{"kind":"generic","audience":"aud","params":{"envVar":"XAI_API_KEY"}}]}`,
	} {
		fcp.mux.HandleFunc("/sessions/"+sessionID+"/"+route, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		})
	}

	out, exited := runSandboxAgent(t, agent, gitServerURL, workspaceDir, fcp)
	waitForBootComplete(t, out, exited)

	manifest, err := os.ReadFile(filepath.Join(workspaceDir, "AGENTS.md"))
	if err != nil {
		t.Fatalf("read the manifest: %v\n%s", err, out.String())
	}
	for _, want := range []string{
		`- sandbox secret "HF_TOKEN": stored, but not given to this session: the name is reserved for the key of provider huggingface`,
		`- automation variable "MISTRAL_API_KEY": stored, but not given to this session: the name is reserved for the key of provider mistral`,
		`- generic cloud identity binding's variable "XAI_API_KEY": stored, but not given to this session: the name is reserved for the key of provider xai`,
	} {
		if !strings.Contains(string(manifest), want) {
			t.Errorf("the manifest does not hold %q:\n%s", want, manifest)
		}
	}
	for _, not := range []string{value, "DATABASE_URL", "TARGET_ENV"} {
		if strings.Contains(string(manifest), not) {
			t.Errorf("the manifest holds %q:\n%s", not, manifest)
		}
	}
	if strings.Contains(out.String(), value) {
		t.Errorf("the sandbox agent logged a stored value:\n%s", out.String())
	}
}
