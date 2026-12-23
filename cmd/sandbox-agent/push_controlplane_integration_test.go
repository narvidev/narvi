//go:build integration

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
)

// The agent's half of technical plan §30.4's push through the control
// plane: the real sandbox-agent binary, told by its push command to push
// through the control plane, pushes to the fake control plane's push
// endpoint -- a thin front of the same real git server, here over
// loopback http, which a ws:// control plane implies -- authenticating
// with its gen and bearer, which its credential helper answers locally.
// It never asks scm-credentials for the code host's credential.

// addControlPlaneGitFront mounts, on fcp, a stand-in for the control
// plane's push endpoint for the repo "widgets": it challenges a request
// with no credential, refuses any credential but the gen and the sandbox
// bearer, and serves the rest from the bare repository in reposParent
// with git http-backend. It returns how many authenticated requests it
// served.
func addControlPlaneGitFront(t *testing.T, fcp *fakeControlPlane, reposParent string) *atomic.Int32 {
	t.Helper()
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatalf("git --exec-path: %v", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skipf("git-http-backend not available at %s: %v", backend, err)
	}
	handler := &cgi.Handler{Path: backend, Root: "/", Env: []string{"GIT_HTTP_EXPORT_ALL=1", "GIT_PROJECT_ROOT=" + reposParent}}
	prefix := "/sessions/" + fcp.sessionID + "/git/widgets"
	var served atomic.Int32
	fcp.mux.HandleFunc(prefix+"/", func(w http.ResponseWriter, r *http.Request) {
		gen, bearer, ok := r.BasicAuth()
		if !ok {
			w.Header().Set("WWW-Authenticate", `Basic realm="narvi"`)
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		if gen != "1" || bearer != "test-sandbox-token" {
			http.Error(w, "invalid sandbox credential", http.StatusUnauthorized)
			return
		}
		served.Add(1)
		body, _ := io.ReadAll(r.Body)
		toBackend := r.Clone(r.Context())
		toBackend.URL.Path = "/repo.git" + strings.TrimPrefix(r.URL.Path, prefix)
		toBackend.Body = io.NopCloser(bytes.NewReader(body))
		toBackend.ContentLength = int64(len(body))
		toBackend.TransferEncoding = nil
		handler.ServeHTTP(w, toBackend)
	})
	return &served
}

// awaitPushResult waits for the agent's push_complete or push_error.
func awaitPushResult(t *testing.T, fcp *fakeControlPlane, out *syncBuffer) (string, json.RawMessage) {
	t.Helper()
	select {
	case result := <-fcp.result:
		var peek struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(result, &peek); err != nil {
			t.Fatalf("unmarshal result: %v", err)
		}
		return peek.Type, result
	case <-time.After(pushTestTimeout):
		t.Fatalf("timed out waiting for push_complete/push_error; sandbox-agent output:\n%s", out.String())
	}
	return "", nil
}

func TestHandlePush_ViaControlPlane_RealGit(t *testing.T) {
	checkHandlePushViaControlPlaneRealGit(t, openCodeAgent(t))
}

func TestHandlePush_ViaControlPlane_RealGit_OnPi(t *testing.T) {
	t.Parallel()
	checkHandlePushViaControlPlaneRealGit(t, piAgent(t))
}

func checkHandlePushViaControlPlaneRealGit(t *testing.T, agent wholeAgent) {
	t.Helper()
	gitServerURL, bareRepoDir := setUpServedBareRepo(t)
	workspaceDir := t.TempDir()

	fcp := newFakeControlPlane(t, "push-via-control-plane-session", false)
	fcp.viaControlPlane = true
	front := addControlPlaneGitFront(t, fcp, filepath.Dir(bareRepoDir))
	out, exited := runSandboxAgent(t, agent, gitServerURL, workspaceDir, fcp)
	waitForBootComplete(t, out, exited)

	repoDir := filepath.Join(workspaceDir, "widgets")
	if err := os.WriteFile(filepath.Join(repoDir, "change.txt"), []byte("pushed through the control plane\n"), 0o644); err != nil {
		t.Fatalf("write change file: %v", err)
	}
	mustRunGit(t, repoDir, "add", "change.txt")
	mustRunGit(t, repoDir, "commit", "-m", "a change the control plane pushes")
	wantSHA := strings.TrimSpace(mustRunGit(t, repoDir, "rev-parse", "HEAD"))

	close(fcp.readyToPush)
	kind, result := awaitPushResult(t, fcp, out)
	if kind != "push_complete" {
		t.Fatalf("result = %s, want push_complete; sandbox-agent output:\n%s", result, out.String())
	}
	var complete sandboxws.PushComplete
	if err := json.Unmarshal(result, &complete); err != nil || len(complete.Repos) != 1 || complete.Repos[0].Sha != wantSHA {
		t.Fatalf("push_complete = %s (%v), want widgets at %s", result, err, wantSHA)
	}
	if got := strings.TrimSpace(mustRunGit(t, bareRepoDir, "rev-parse", "main")); got != wantSHA {
		t.Fatalf("the code host's main = %s, want the pushed %s", got, wantSHA)
	}
	if n := front.Load(); n < 2 {
		t.Fatalf("the push endpoint served %d authenticated requests, want the advertisement and the push", n)
	}
	if n := fcp.credentialRequests.Load(); n != 0 {
		t.Fatalf("scm-credentials was asked %d times, want never: the push through the control plane needs no repository credential", n)
	}
}

// TestHandlePush_ViaControlPlane_BehindItsRemote_RefusedNotForced: the
// remote's branch moved after the clone; through the endpoint, which
// forwards the advertisement unchanged, git refuses the push itself and
// the push_error carries its reason.
func TestHandlePush_ViaControlPlane_BehindItsRemote_RefusedNotForced(t *testing.T) {
	checkHandlePushViaControlPlaneBehindItsRemoteRefusedNotForced(t, openCodeAgent(t))
}

func TestHandlePush_ViaControlPlane_BehindItsRemote_RefusedNotForced_OnPi(t *testing.T) {
	t.Parallel()
	checkHandlePushViaControlPlaneBehindItsRemoteRefusedNotForced(t, piAgent(t))
}

func checkHandlePushViaControlPlaneBehindItsRemoteRefusedNotForced(t *testing.T, agent wholeAgent) {
	t.Helper()
	gitServerURL, bareRepoDir := setUpServedBareRepo(t)
	workspaceDir := t.TempDir()

	fcp := newFakeControlPlane(t, "push-via-control-plane-behind-session", false)
	fcp.viaControlPlane = true
	addControlPlaneGitFront(t, fcp, filepath.Dir(bareRepoDir))
	out, exited := runSandboxAgent(t, agent, gitServerURL, workspaceDir, fcp)
	waitForBootComplete(t, out, exited)

	otherDir := t.TempDir()
	mustRunGit(t, otherDir, "clone", bareRepoDir, ".")
	if err := os.WriteFile(filepath.Join(otherDir, "theirs.txt"), []byte("pushed before the sandbox's push\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRunGit(t, otherDir, "add", "theirs.txt")
	mustRunGit(t, otherDir, "commit", "-m", "C2")
	mustRunGit(t, otherDir, "push", "origin", "main")
	remoteMain := strings.TrimSpace(mustRunGit(t, bareRepoDir, "rev-parse", "main"))

	repoDir := filepath.Join(workspaceDir, "widgets")
	if err := os.WriteFile(filepath.Join(repoDir, "ours.txt"), []byte("the sandbox's own work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRunGit(t, repoDir, "add", "ours.txt")
	mustRunGit(t, repoDir, "commit", "-m", "C3")

	close(fcp.readyToPush)
	kind, result := awaitPushResult(t, fcp, out)
	var pushErr sandboxws.PushError
	if err := json.Unmarshal(result, &pushErr); err != nil || kind != "push_error" {
		t.Fatalf("result = %s (%v), want a push_error; sandbox-agent output:\n%s", result, err, out.String())
	}
	if !strings.Contains(pushErr.Error, "[rejected]") || !strings.Contains(pushErr.Error, "main -> main (fetch first)") {
		t.Errorf("push_error = %q, want git's refusal of main -> main (fetch first)", pushErr.Error)
	}
	if after := strings.TrimSpace(mustRunGit(t, bareRepoDir, "rev-parse", "main")); after != remoteMain {
		t.Errorf("the remote's main moved from %s to %s: the push overwrote a commit it did not contain", remoteMain, after)
	}
}
