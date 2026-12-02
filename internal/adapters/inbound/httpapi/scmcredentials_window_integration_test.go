//go:build integration

package httpapi_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/githubapp"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// This file pins when a build session's sandbox is served its creator's
// own credential (technical plan §30.4): while it boots, to clone and
// sync, and while the control plane is pushing the session's branch.
// Outside both windows it is served the read-only installation token,
// unrecorded. Every session here is a build session (no github_pr_sessions
// row) on a live repository, so neither the review-session rule nor the
// shadow substitution is what decides.

// windowCreatorToken is the creator's own stored GitHub token in every
// case below: the credential the windows gate.
const windowCreatorToken = "gho_creatorTokenServedOnlyInsideAWindow"

// pushWrite is one write the control plane makes to a sandbox row's push
// facts, through the store method its production writer calls.
type pushWrite struct {
	name  string
	apply func(ctx context.Context, t *testing.T, r testRig, sessionID pgtype.UUID)
}

// pushDecided is completeProcessingTurn's SetPendingPush: the turn's push
// resolved its egress mode, live (suppressedInShadow false) or shadow.
func pushDecided(suppressedInShadow bool) pushWrite {
	return pushWrite{name: fmt.Sprintf("push decided, suppressed in shadow %v", suppressedInShadow), apply: func(ctx context.Context, t *testing.T, r testRig, sessionID pgtype.UUID) {
		t.Helper()
		if _, err := r.sandboxes.SetPendingPush(ctx, sqlcgen.SetSandboxPendingPushParams{
			SessionID:                     sessionID,
			PendingPushSuppressedInShadow: &suppressedInShadow,
		}); err != nil {
			t.Fatalf("set pending push: %v", err)
		}
	}}
}

// The other writes, each named for the production step that makes it.
var (
	// deliveryStarted is completeProcessingTurn's StartPRDelivery, made
	// only when a push will really be sent.
	deliveryStarted = pushWrite{name: "delivery started", apply: func(ctx context.Context, t *testing.T, r testRig, sessionID pgtype.UUID) {
		t.Helper()
		if err := r.sandboxes.StartPRDelivery(ctx, sessionID); err != nil {
			t.Fatalf("start PR delivery: %v", err)
		}
	}}
	// deliveryEnded is EndPRDelivery: push_error, a failed send, or the
	// end of createPRBestEffort.
	deliveryEnded = pushWrite{name: "delivery ended", apply: func(ctx context.Context, t *testing.T, r testRig, sessionID pgtype.UUID) {
		t.Helper()
		if err := r.sandboxes.EndPRDelivery(ctx, sessionID); err != nil {
			t.Fatalf("end PR delivery: %v", err)
		}
	}}
	// pushConsumed is createPRBestEffort's ClearPendingPush, its first
	// write once push_complete arrives.
	pushConsumed = pushWrite{name: "push decision consumed", apply: func(ctx context.Context, t *testing.T, r testRig, sessionID pgtype.UUID) {
		t.Helper()
		if _, err := r.sandboxes.ClearPendingPush(ctx, sessionID); err != nil {
			t.Fatalf("clear pending push: %v", err)
		}
	}}
	// pushCancelled is the repository-demotion sweep's CancelPendingPush.
	pushCancelled = pushWrite{name: "push cancelled", apply: func(ctx context.Context, t *testing.T, r testRig, sessionID pgtype.UUID) {
		t.Helper()
		if _, err := r.sandboxes.CancelPendingPush(ctx, sessionID); err != nil {
			t.Fatalf("cancel pending push: %v", err)
		}
	}}
)

// windowCase is one sandbox a build session's credential request comes
// from: the push writes made to its row, in order, whether a new gen then
// replaced it, and the status it ends at.
type windowCase struct {
	name    string
	push    []pushWrite
	respawn bool
	status  sqlcgen.SandboxStatus
	// ledgerFails makes every shadow ledger write fail.
	ledgerFails bool
}

// windowOutcome is what runWindowCase observed.
type windowOutcome struct {
	status   int
	password string
	minter   *fakeReadOnlyMinter
	// ledgerRows is the number of shadow ledger rows for the repository.
	ledgerRows int
}

// runWindowCase builds tc's sandbox for a fresh build session on a live
// repository, asks for a github.com credential as that sandbox, and
// reports what came back.
func runWindowCase(t *testing.T, i int, tc windowCase) windowOutcome {
	t.Helper()
	minter := newFakeReadOnlyMinter()
	rig := newTestRig(t, func(r *testRig) {
		r.readOnlyMinter = minter
		if tc.ledgerFails {
			r.shadowLedger = failingLedgerStore{}
		}
	})
	ctx := context.Background()

	repoName := fmt.Sprintf("window-%d-%d", i, time.Now().UnixNano())
	repoFullName := "window-owner/" + repoName
	session := createSessionWithGitHubIdentityAndRepos(ctx, t, rig, windowCreatorToken,
		`[{"name":"`+repoName+`","url":"https://github.com/`+repoFullName+`.git","branch":"feature-x"}]`)
	createSandboxWithToken(ctx, t, rig, session.ID, "sandbox-bearer-token")
	for _, w := range tc.push {
		w.apply(ctx, t, rig, session.ID)
	}
	bearer, gen := "sandbox-bearer-token", "1"
	if tc.respawn {
		row := bumpSandboxGen(ctx, t, rig, session.ID, "respawned-bearer-token")
		bearer, gen = "respawned-bearer-token", fmt.Sprintf("%d", row.Gen)
	}
	if tc.status != sqlcgen.SandboxStatusPending {
		moveSandboxStatus(ctx, t, rig, session.ID, tc.status)
	}

	status, got := postScmCredentialsFull(t, rig, session.ID.String(), bearer, gen, "github.com")
	rows, err := narvipg.NewShadowSCMWriteStore(rig.pool).ListForRepo(ctx, repoFullName, 10)
	if err != nil {
		t.Fatalf("ListForRepo: %v", err)
	}
	return windowOutcome{status: status, password: got.Password, minter: minter, ledgerRows: len(rows)}
}

// assertCreatorToken: 200 with the creator's own token, and no read-only
// mint was even asked for.
func assertCreatorToken(t *testing.T, got windowOutcome) {
	t.Helper()
	if got.status != http.StatusOK || got.password != windowCreatorToken {
		t.Fatalf("status = %d, password = %q; want 200 and the creator's own token", got.status, got.password)
	}
	if got.minter.CallCount != 0 {
		t.Errorf("read-only minter called %d times, want 0 inside a window", got.minter.CallCount)
	}
}

// assertReadOnlyUnrecorded: 200 with the read-only installation token from
// one mint, never the creator's, and nothing in the shadow ledger.
func assertReadOnlyUnrecorded(t *testing.T, got windowOutcome) {
	t.Helper()
	if got.password == windowCreatorToken {
		t.Fatal("served the creator's own token outside both windows")
	}
	if got.status != http.StatusOK || got.password != got.minter.Token.Value || got.minter.CallCount != 1 {
		t.Fatalf("status = %d, password = %q after %d mints; want 200 and the read-only installation token from one mint",
			got.status, got.password, got.minter.CallCount)
	}
	if got.minter.SawOwner != "window-owner" || len(got.minter.SawRepoNames) != 1 {
		t.Errorf("minted for owner %q repos %v, want the session's one repository", got.minter.SawOwner, got.minter.SawRepoNames)
	}
	if got.ledgerRows != 0 {
		t.Errorf("shadow ledger rows = %d, want none: a read-only token outside the windows is no shadow-mode substitution", got.ledgerRows)
	}
}

// livePushInDelivery is the row completeProcessingTurn leaves when it
// sends a live push.
var livePushInDelivery = []pushWrite{pushDecided(false), deliveryStarted}

// TestScmCredentials_BuildSession_Booting_ServesCreatorToken: every state
// of the boot window -- spawning, connecting, booting -- is served the
// creator's own token, which the clone and the boot sync need.
func TestScmCredentials_BuildSession_Booting_ServesCreatorToken(t *testing.T) {
	for i, tc := range []windowCase{
		{name: "spawning", status: sqlcgen.SandboxStatusSpawning},
		{name: "connecting", status: sqlcgen.SandboxStatusConnecting},
		{name: "booting", status: sqlcgen.SandboxStatusBooting},
		{name: "booting, a new gen", respawn: true, status: sqlcgen.SandboxStatusBooting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertCreatorToken(t, runWindowCase(t, i, tc))
		})
	}
}

// TestScmCredentials_BuildSession_PushInDelivery_ServesCreatorToken: while
// the control plane is pushing the session's branch -- a live push decided
// and its delivery started -- the sandbox is served the creator's own
// token, whatever its status.
func TestScmCredentials_BuildSession_PushInDelivery_ServesCreatorToken(t *testing.T) {
	for i, tc := range []windowCase{
		{name: "ready", push: livePushInDelivery, status: sqlcgen.SandboxStatusReady},
		{name: "snapshotting", push: livePushInDelivery, status: sqlcgen.SandboxStatusSnapshotting},
		{name: "suspect", push: livePushInDelivery, status: sqlcgen.SandboxStatusSuspect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertCreatorToken(t, runWindowCase(t, i, tc))
		})
	}
}

// TestScmCredentials_BuildSession_ReadyOutsidePush_ServesReadOnlyToken: a
// sandbox past its boot with no push in delivery is served the read-only
// installation token -- including once a push has ended, by push_error or
// by push_complete, and once a new gen replaced the one a push was sent
// to.
func TestScmCredentials_BuildSession_ReadyOutsidePush_ServesReadOnlyToken(t *testing.T) {
	for i, tc := range []windowCase{
		{name: "pending", status: sqlcgen.SandboxStatusPending},
		{name: "ready", status: sqlcgen.SandboxStatusReady},
		{name: "snapshotting", status: sqlcgen.SandboxStatusSnapshotting},
		{name: "suspect", status: sqlcgen.SandboxStatusSuspect},
		{name: "ready, live push decided, never sent", push: []pushWrite{pushDecided(false)}, status: sqlcgen.SandboxStatusReady},
		{name: "ready, live push ended by push_error", push: append(append([]pushWrite{}, livePushInDelivery...), deliveryEnded), status: sqlcgen.SandboxStatusReady},
		{name: "ready, live push ended by push_complete", push: append(append([]pushWrite{}, livePushInDelivery...), pushConsumed, deliveryEnded), status: sqlcgen.SandboxStatusReady},
		{name: "ready, a new gen replaced the pushing one", push: livePushInDelivery, respawn: true, status: sqlcgen.SandboxStatusReady},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertReadOnlyUnrecorded(t, runWindowCase(t, i, tc))
		})
	}
}

// TestScmCredentials_BuildSession_ShadowOrCancelledPush_ServesReadOnly: a
// delivery stamp alone does not open the push window. A push decided in
// shadow, one a repository demotion cancelled, and one whose decision
// createPRBestEffort has already consumed are all served the read-only
// installation token.
func TestScmCredentials_BuildSession_ShadowOrCancelledPush_ServesReadOnly(t *testing.T) {
	for i, tc := range []windowCase{
		{name: "push decided in shadow, delivery started", push: []pushWrite{pushDecided(true), deliveryStarted}, status: sqlcgen.SandboxStatusReady},
		{name: "live push in delivery, then cancelled", push: append(append([]pushWrite{}, livePushInDelivery...), pushCancelled), status: sqlcgen.SandboxStatusReady},
		{name: "live push in delivery, decision consumed", push: append(append([]pushWrite{}, livePushInDelivery...), pushConsumed), status: sqlcgen.SandboxStatusReady},
		{name: "delivery started, no decision", push: []pushWrite{deliveryStarted}, status: sqlcgen.SandboxStatusReady},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertReadOnlyUnrecorded(t, runWindowCase(t, i, tc))
		})
	}
}

// TestScmCredentials_OutsideWindow_MintsUnrecorded: the read-only token a
// build sandbox is served outside its windows is not a shadow-mode
// substitution, so it writes nothing to the shadow ledger, and a ledger
// that fails cannot fail it.
func TestScmCredentials_OutsideWindow_MintsUnrecorded(t *testing.T) {
	for i, tc := range []windowCase{
		{name: "ready", status: sqlcgen.SandboxStatusReady},
		{name: "ready, the ledger failing", status: sqlcgen.SandboxStatusReady, ledgerFails: true},
		{name: "suspect, the ledger failing", status: sqlcgen.SandboxStatusSuspect, ledgerFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertReadOnlyUnrecorded(t, runWindowCase(t, i, tc))
		})
	}
}

// TestScmCredentials_OutsideWindow_AppNotInstalled_RefusedWithoutWarning:
// a build sandbox outside its windows whose repository the GitHub App is
// not installed on is refused, 403, never served another credential. It
// has nothing to clone then, so no session warning saying it cannot is
// recorded or broadcast: the refusal is logged only. The same refusal for
// a review session records its warning
// (TestScmCredentials_ReviewSession_GitHubAppNotInstalled).
func TestScmCredentials_OutsideWindow_AppNotInstalled_RefusedWithoutWarning(t *testing.T) {
	minter := newFakeReadOnlyMinter()
	broadcaster := &recordingBroadcaster{}
	rig := newTestRig(t, func(r *testRig) {
		r.readOnlyMinter = minter
		r.broadcaster = broadcaster
	})
	ctx := context.Background()

	repoName := fmt.Sprintf("window-not-installed-%d", time.Now().UnixNano())
	minter.Err = &githubapp.InstallationNotFoundError{Owner: "window-owner", Repo: repoName}
	session := createSessionWithGitHubIdentityAndRepos(ctx, t, rig, windowCreatorToken,
		`[{"name":"`+repoName+`","url":"https://github.com/window-owner/`+repoName+`.git","branch":"feature-x"}]`)
	createSandboxWithToken(ctx, t, rig, session.ID, "sandbox-bearer-token")
	moveSandboxStatus(ctx, t, rig, session.ID, sqlcgen.SandboxStatusReady)

	status, got := postScmCredentials(t, rig, session.ID.String(), "sandbox-bearer-token")
	if status != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", status, http.StatusForbidden)
	}
	if got.Username != "" || got.Password != "" {
		t.Fatalf("credential %q/%q served, want none", got.Username, got.Password)
	}
	if minter.CallCount != 1 {
		t.Errorf("minter called %d times, want 1", minter.CallCount)
	}
	events, err := rig.events.ListForSession(ctx, session.ID, 0, 100)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	for _, e := range events {
		if e.Type == "warning" {
			t.Errorf("warning recorded outside the windows: %s", e.Payload)
		}
	}
	if got := broadcaster.all(); len(got) != 0 {
		t.Errorf("broadcasts = %v, want none", got)
	}
}

// TestScmCredentials_UnsupportedHost_RefusedBeforeAnyMint: a credential is
// served only for a supported source-control host. A session's repo may
// name any https host, and the session-repo-host check alone accepted a
// request for it; such a request is now refused, 403, before any mint and
// before the creator path -- whatever would have served it: the creator's
// token while booting, the read-only mint outside the windows or in
// shadow, or a review session's mint. A supported host matches
// case-insensitively.
func TestScmCredentials_UnsupportedHost_RefusedBeforeAnyMint(t *testing.T) {
	for i, tc := range []struct {
		name string
		// repoHost is the host of the session's one repo URL;
		// requestHost the host the credential request names.
		repoHost, requestHost string
		status                sqlcgen.SandboxStatus
		// shadow leaves the repository un-promoted; review gives the
		// session a github_pr_sessions row.
		shadow, review bool
		wantStatus     int
	}{
		{name: "booting: the creator path", repoHost: "git.example.com", requestHost: "git.example.com", status: sqlcgen.SandboxStatusBooting, wantStatus: http.StatusForbidden},
		{name: "booting, a mixed-case host", repoHost: "Git.Example.com", requestHost: "git.example.COM", status: sqlcgen.SandboxStatusBooting, wantStatus: http.StatusForbidden},
		{name: "ready: the read-only mint", repoHost: "git.example.com", requestHost: "git.example.com", status: sqlcgen.SandboxStatusReady, wantStatus: http.StatusForbidden},
		{name: "booting, a shadow repository", repoHost: "git.example.com", requestHost: "git.example.com", status: sqlcgen.SandboxStatusBooting, shadow: true, wantStatus: http.StatusForbidden},
		{name: "booting, a review session", repoHost: "git.example.com", requestHost: "git.example.com", status: sqlcgen.SandboxStatusBooting, review: true, wantStatus: http.StatusForbidden},
		{name: "booting, a supported host in another case", repoHost: "github.com", requestHost: "GitHub.COM", status: sqlcgen.SandboxStatusBooting, wantStatus: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			minter := newFakeReadOnlyMinter()
			broadcaster := &recordingBroadcaster{}
			rig := newTestRig(t, func(r *testRig) {
				r.readOnlyMinter = minter
				r.broadcaster = broadcaster
			})
			ctx := context.Background()

			repoName := fmt.Sprintf("host-%d-%d", i, time.Now().UnixNano())
			repoFullName := "host-owner/" + repoName
			reposJSON := `[{"name":"` + repoName + `","url":"https://` + tc.repoHost + `/` + repoFullName + `.git","branch":"feature-x"}]`
			session := createSessionWithGitHubIdentityAndRepos(ctx, t, rig, windowCreatorToken, reposJSON)
			if tc.shadow {
				if _, err := rig.repoSettings.UpsertLiveEgressEnabled(ctx, repoFullName, false); err != nil {
					t.Fatalf("demote %s to shadow: %v", repoFullName, err)
				}
			}
			if tc.review {
				if err := rig.prSessions.EnsureRow(ctx, repoFullName, int32(80+i)); err != nil {
					t.Fatalf("ensure github_pr_sessions row: %v", err)
				}
				if err := rig.prSessions.SetSessionID(ctx, repoFullName, int32(80+i), session.ID); err != nil {
					t.Fatalf("set github_pr_sessions session id: %v", err)
				}
			}
			createSandboxWithToken(ctx, t, rig, session.ID, "sandbox-bearer-token")
			moveSandboxStatus(ctx, t, rig, session.ID, tc.status)

			status, got := postScmCredentialsFull(t, rig, session.ID.String(), "sandbox-bearer-token", "1", tc.requestHost)
			if status != tc.wantStatus {
				t.Fatalf("status = %d, want %d", status, tc.wantStatus)
			}
			if tc.wantStatus == http.StatusOK {
				if got.Password != windowCreatorToken {
					t.Errorf("Password = %q, want the creator's own token for a supported host while booting", got.Password)
				}
				return
			}
			if got.Username != "" || got.Password != "" {
				t.Errorf("credential %q/%q served for an unsupported host, want none", got.Username, got.Password)
			}
			if minter.CallCount != 0 {
				t.Errorf("read-only minter called %d times, want 0: refused before any mint", minter.CallCount)
			}
			rows, err := narvipg.NewShadowSCMWriteStore(rig.pool).ListForRepo(ctx, repoFullName, 10)
			if err != nil {
				t.Fatalf("ListForRepo: %v", err)
			}
			if len(rows) != 0 {
				t.Errorf("shadow ledger rows = %+v, want none", rows)
			}
			if got := broadcaster.all(); len(got) != 0 {
				t.Errorf("broadcasts = %v, want none", got)
			}
		})
	}
}
