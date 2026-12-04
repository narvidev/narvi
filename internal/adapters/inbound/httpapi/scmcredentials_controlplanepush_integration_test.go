//go:build integration

package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/githubapp"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// This file pins scm-credentials for an agent that pushes through the
// control plane's push endpoint (technical plan §30.4): such an agent
// asks for the read-only token (readOnly) for one repository (path), and
// a gen that advertised it is served nothing else, even inside the boot
// and push windows in which a build sandbox used to be served its
// creator's credential.

// postScmCredentialsBody posts body as sessionID's sandbox at gen 1.
func postScmCredentialsBody(t *testing.T, r testRig, sessionID pgtype.UUID, body string) (int, scmCredResponse) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, r.server.URL+"/sessions/"+sessionID.String()+"/scm-credentials", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sandbox-bearer-token")
	req.Header.Set("X-Sandbox-Gen", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var got scmCredResponse
	_ = json.NewDecoder(resp.Body).Decode(&got)
	return resp.StatusCode, got
}

// cpPushSession is a live build session with a creator, one repo, and a
// sandbox inside its push window (and, booting, inside its boot window
// too): the two windows in which the creator's credential was once served
// to a sandbox.
func cpPushSession(ctx context.Context, t *testing.T, minter *fakeReadOnlyMinter, reposJSON string) (testRig, sqlcgen.Session) {
	t.Helper()
	rig := newTestRig(t, func(r *testRig) { r.readOnlyMinter = minter })
	session := createSessionWithGitHubIdentityAndRepos(ctx, t, rig, windowCreatorToken, reposJSON)
	createBootingSandboxWithToken(ctx, t, rig, session.ID, "sandbox-bearer-token")
	pushDecided(false).apply(ctx, t, rig, session.ID)
	deliveryStarted.apply(ctx, t, rig, session.ID)
	return rig, session
}

func cpPushRepos(i int) (string, string) {
	repo := fmt.Sprintf("cp-push-%d-%d", i, time.Now().UnixNano())
	return repo, `[{"name":"` + repo + `","url":"https://github.com/cp-owner/` + repo + `.git","branch":"feature-x"}]`
}

// TestScmCredentials_ReadOnlyRequest_ServesInstallationToken: inside both
// windows, a request with readOnly and one without are served the same
// read-only installation token, unrecorded: readOnly changes nothing,
// since no sandbox is served anything else.
func TestScmCredentials_ReadOnlyRequest_ServesInstallationToken(t *testing.T) {
	ctx := context.Background()
	minter := newFakeReadOnlyMinter()
	repo, repos := cpPushRepos(1)
	rig, session := cpPushSession(ctx, t, minter, repos)

	for _, body := range []string{`{"host":"github.com"}`, `{"host":"github.com","readOnly":true}`} {
		status, got := postScmCredentialsBody(t, rig, session.ID, body)
		if status != http.StatusOK || got.Password != minter.Token.Value || got.Password == windowCreatorToken {
			t.Fatalf("%s: status %d, password %q; want the read-only installation token", body, status, got.Password)
		}
	}
	if minter.CallCount != 2 || minter.SawOwner != "cp-owner" || strings.Join(minter.SawRepoNames, ",") != repo {
		t.Fatalf("minter called %d times for %s %v", minter.CallCount, minter.SawOwner, minter.SawRepoNames)
	}
	rows, err := narvipg.NewShadowSCMWriteStore(rig.pool).ListForRepo(ctx, "cp-owner/"+repo, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("%d shadow ledger rows, want none: an agent's read-only request is no shadow substitution", len(rows))
	}
}

func TestScmCredentials_ControlPlanePushGen_NeverServesCreatorToken(t *testing.T) {
	ctx := context.Background()
	minter := newFakeReadOnlyMinter()
	_, repos := cpPushRepos(2)
	rig, session := cpPushSession(ctx, t, minter, repos)
	if err := rig.sandboxes.RecordReady(ctx, session.ID, 1, false, false, false, true, nil); err != nil {
		t.Fatalf("record the capable ready: %v", err)
	}
	// A later ready of the gen that does not advertise it, as anything
	// holding the bearer could send, changes nothing.
	if err := rig.sandboxes.RecordReady(ctx, session.ID, 1, false, false, false, false, nil); err != nil {
		t.Fatalf("record the later ready: %v", err)
	}
	for _, body := range []string{`{"host":"github.com"}`, `{"host":"github.com","forceReadOnly":false,"readOnly":false}`} {
		status, got := postScmCredentialsBody(t, rig, session.ID, body)
		if got.Password == windowCreatorToken {
			t.Fatalf("%s: the capable gen was served its creator's credential", body)
		}
		if status != http.StatusOK || got.Password != minter.Token.Value {
			t.Fatalf("%s: status %d, password %q; want the read-only installation token", body, status, got.Password)
		}
	}
}

func TestScmCredentials_PathScopesMintToOneRepo(t *testing.T) {
	ctx := context.Background()
	minter := newFakeReadOnlyMinter()
	suffix := time.Now().UnixNano()
	repos := fmt.Sprintf(`[{"name":"a","url":"https://github.com/owner-one/alpha-%d.git","branch":"feature-x"},`+
		`{"name":"b","url":"https://github.com/owner-two/Beta-%d.git","branch":"feature-x"}]`, suffix, suffix)
	rig, session := cpPushSession(ctx, t, minter, repos)

	// Without a path, two owners cannot be served one read-only token.
	if status, _ := postScmCredentialsBody(t, rig, session.ID, `{"host":"github.com","readOnly":true}`); status != http.StatusForbidden {
		t.Fatalf("no path, two owners: status %d, want 403", status)
	}
	for _, tc := range []struct {
		path      string
		wantOwner string
		wantRepo  string
	}{
		{path: fmt.Sprintf("owner-one/alpha-%d.git", suffix), wantOwner: "owner-one", wantRepo: fmt.Sprintf("alpha-%d", suffix)},
		{path: fmt.Sprintf("OWNER-TWO/beta-%d", suffix), wantOwner: "owner-two", wantRepo: fmt.Sprintf("Beta-%d", suffix)},
	} {
		status, got := postScmCredentialsBody(t, rig, session.ID, fmt.Sprintf(`{"host":"github.com","readOnly":true,"path":%q}`, tc.path))
		if status != http.StatusOK || got.Password != minter.Token.Value {
			t.Fatalf("path %s: status %d, password %q; want the read-only token", tc.path, status, got.Password)
		}
		if minter.SawOwner != tc.wantOwner || strings.Join(minter.SawRepoNames, ",") != tc.wantRepo {
			t.Fatalf("path %s: minted for %s %v, want %s [%s]", tc.path, minter.SawOwner, minter.SawRepoNames, tc.wantOwner, tc.wantRepo)
		}
	}
}

func TestScmCredentials_PathNotASessionRepo_Refused(t *testing.T) {
	ctx := context.Background()
	minter := newFakeReadOnlyMinter()
	repo, repos := cpPushRepos(3)
	rig, session := cpPushSession(ctx, t, minter, repos)
	for _, path := range []string{"cp-owner/other.git", "other-owner/" + repo + ".git", "cp-owner", "cp-owner/" + repo + "/extra", "/"} {
		for _, body := range []string{
			fmt.Sprintf(`{"host":"github.com","readOnly":true,"path":%q}`, path),
			fmt.Sprintf(`{"host":"github.com","path":%q}`, path),
		} {
			status, got := postScmCredentialsBody(t, rig, session.ID, body)
			if status != http.StatusForbidden || got.Password != "" {
				t.Fatalf("%s: status %d, password %q; want 403 and nothing", body, status, got.Password)
			}
		}
	}
	if minter.CallCount != 0 {
		t.Fatalf("minter called %d times, want never", minter.CallCount)
	}
}

// bootReadOnlyCase is a live build session whose sandbox is at status,
// asked for a read-only, per-repository credential as an agent that
// pushes through the control plane asks, with the read-only App
// installed or not on the repository.
func bootReadOnlyCase(t *testing.T, status sqlcgen.SandboxStatus, installed bool) (int, scmCredResponse, *fakeReadOnlyMinter, []string) {
	t.Helper()
	ctx := context.Background()
	minter := newFakeReadOnlyMinter()
	repo, repos := cpPushRepos(4)
	if !installed {
		minter.Err = &githubapp.InstallationNotFoundError{Owner: "cp-owner", Repo: repo}
	}
	rig := newTestRig(t, func(r *testRig) { r.readOnlyMinter = minter })
	session := createSessionWithGitHubIdentityAndRepos(ctx, t, rig, windowCreatorToken, repos)
	createSandboxWithToken(ctx, t, rig, session.ID, "sandbox-bearer-token")
	moveSandboxStatus(ctx, t, rig, session.ID, status)
	code, got := postScmCredentialsBody(t, rig, session.ID, fmt.Sprintf(`{"host":"github.com","readOnly":true,"path":"cp-owner/%s.git"}`, repo))
	events, err := rig.events.ListForSession(ctx, session.ID, 0, 100)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	var warnings []string
	for _, e := range events {
		if e.Type == "warning" {
			warnings = append(warnings, string(e.Payload))
		}
	}
	return code, got, minter, warnings
}

// TestScmCredentials_BootingReadOnlyRequest_AppInstalled_ServesInstallationToken:
// while the gen boots, a read-only request for a repository the App is
// installed on gets the per-repository installation token.
func TestScmCredentials_BootingReadOnlyRequest_AppInstalled_ServesInstallationToken(t *testing.T) {
	code, got, minter, warnings := bootReadOnlyCase(t, sqlcgen.SandboxStatusBooting, true)
	if code != http.StatusOK || got.Password != minter.Token.Value || minter.CallCount != 1 {
		t.Fatalf("status %d, password %q, %d mints; want 200 and the installation token", code, got.Password, minter.CallCount)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings %q, want none", warnings)
	}
}

// TestScmCredentials_BootingReadOnlyRequest_AppNotInstalled_RefusedWithWarning:
// while the gen boots, a repository the App is not installed on is
// refused, never served the creator's credential in its place, and the
// session is told the repository needs the App, with read access: the
// remedy.
func TestScmCredentials_BootingReadOnlyRequest_AppNotInstalled_RefusedWithWarning(t *testing.T) {
	code, got, minter, warnings := bootReadOnlyCase(t, sqlcgen.SandboxStatusBooting, false)
	if got.Password == windowCreatorToken {
		t.Fatal("a booting sandbox was served its creator's credential for a repository without the App")
	}
	if code != http.StatusForbidden || got.Username != "" || got.Password != "" || minter.CallCount != 1 {
		t.Fatalf("status %d, credential %q/%q, %d mints; want 403 and nothing after one mint", code, got.Username, got.Password, minter.CallCount)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "is not installed on cp-owner/") || !strings.Contains(warnings[0], "with read access") {
		t.Fatalf("warnings %q, want one naming the repository and the remedy", warnings)
	}
}

// TestScmCredentials_ReadyReadOnlyRequest_AppNotInstalled_RefusedWithoutWarning:
// past its boot, the same request is refused, with no warning: nothing
// clones then.
func TestScmCredentials_ReadyReadOnlyRequest_AppNotInstalled_RefusedWithoutWarning(t *testing.T) {
	code, got, minter, warnings := bootReadOnlyCase(t, sqlcgen.SandboxStatusReady, false)
	if code != http.StatusForbidden || got.Password != "" || minter.CallCount != 1 {
		t.Fatalf("status %d, password %q, %d mints; want 403 and nothing", code, got.Password, minter.CallCount)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings %q, want none", warnings)
	}
}
