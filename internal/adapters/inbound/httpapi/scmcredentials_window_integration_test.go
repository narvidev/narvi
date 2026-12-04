//go:build integration

package httpapi_test

import (
	"context"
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

// This file pins that no sandbox is served its creator's own credential
// (technical plan §30.4), in particular inside the two windows in which a
// build session's sandbox once was: while it boots, to clone and sync,
// and while the control plane is pushing the session's branch. Every
// sandbox is served the read-only installation token; the boot window
// decides only whether a repository the GitHub App is not installed on is
// named in a session warning.

// windowCreatorToken is the creator's own stored GitHub token in every
// case below: the credential no sandbox is ever served.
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
	// preSuspect, with status suspect, is the state the gen was
	// suspected from (sandboxes.pre_suspect_status).
	preSuspect sqlcgen.SandboxStatus
	// turnOnGen, when not zero, is the gen a turn was dispatched to
	// (turns.dispatched_sandbox_gen), written before any respawn.
	turnOnGen int32
	// stampAge, when set, backdates the delivery stamp by that Postgres
	// interval, on the database's clock.
	stampAge string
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
	if tc.turnOnGen != 0 {
		dispatchTurnToGen(ctx, t, rig, session.ID, tc.turnOnGen)
	}
	for _, w := range tc.push {
		w.apply(ctx, t, rig, session.ID)
	}
	if tc.stampAge != "" {
		if _, err := rig.pool.Exec(ctx, `UPDATE sandboxes SET pr_delivery_started_at = now() - $2::interval WHERE session_id = $1`, session.ID, tc.stampAge); err != nil {
			t.Fatalf("backdate the delivery stamp: %v", err)
		}
	}
	bearer, gen := "sandbox-bearer-token", "1"
	if tc.respawn {
		row := bumpSandboxGen(ctx, t, rig, session.ID, "respawned-bearer-token")
		bearer, gen = "respawned-bearer-token", fmt.Sprintf("%d", row.Gen)
	}
	moveSandboxTo(ctx, t, rig, session.ID, tc.status, tc.preSuspect)

	status, got := postScmCredentialsFull(t, rig, session.ID.String(), bearer, gen, "github.com")
	rows, err := narvipg.NewShadowSCMWriteStore(rig.pool).ListForRepo(ctx, repoFullName, 10)
	if err != nil {
		t.Fatalf("ListForRepo: %v", err)
	}
	return windowOutcome{status: status, password: got.Password, minter: minter, ledgerRows: len(rows)}
}

// dispatchTurnToGen records a turn dispatched to gen, as tryPlanDispatch
// stamps one (turns.dispatched_at and dispatched_sandbox_gen, in the
// transaction that commits before the prompt is sent).
func dispatchTurnToGen(ctx context.Context, t *testing.T, r testRig, sessionID pgtype.UUID, gen int32) {
	t.Helper()
	turn, err := r.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusProcessing})
	if err != nil {
		t.Fatalf("create turn: %v", err)
	}
	if _, err := r.pool.Exec(ctx, `UPDATE turns SET dispatched_at = now(), dispatched_sandbox_gen = $2 WHERE id = $1`, turn.ID, gen); err != nil {
		t.Fatalf("stamp the turn's dispatch to gen %d: %v", gen, err)
	}
}

// moveSandboxTo moves sessionID's sandbox to status; a suspect status
// records preSuspect as the state it was suspected from, as the watchdog's
// suspect write does.
func moveSandboxTo(ctx context.Context, t *testing.T, r testRig, sessionID pgtype.UUID, status, preSuspect sqlcgen.SandboxStatus) {
	t.Helper()
	switch {
	case status == sqlcgen.SandboxStatusSuspect && preSuspect != "":
		if _, err := r.pool.Exec(ctx, `UPDATE sandboxes SET status = 'suspect', pre_suspect_status = $2 WHERE session_id = $1`, sessionID, preSuspect); err != nil {
			t.Fatalf("suspect the sandbox from %s: %v", preSuspect, err)
		}
	case status != sqlcgen.SandboxStatusPending:
		moveSandboxStatus(ctx, t, r, sessionID, status)
	}
}

// assertReadOnlyUnrecorded: 200 with the read-only installation token from
// one mint, never the creator's, and nothing in the shadow ledger.
func assertReadOnlyUnrecorded(t *testing.T, got windowOutcome) {
	t.Helper()
	if got.password == windowCreatorToken {
		t.Fatal("served the creator's own token")
	}
	if got.status != http.StatusOK || got.password != got.minter.Token.Value || got.minter.CallCount != 1 {
		t.Fatalf("status = %d, password = %q after %d mints; want 200 and the read-only installation token from one mint",
			got.status, got.password, got.minter.CallCount)
	}
	if got.minter.SawOwner != "window-owner" || len(got.minter.SawRepoNames) != 1 {
		t.Errorf("minted for owner %q repos %v, want the session's one repository", got.minter.SawOwner, got.minter.SawRepoNames)
	}
	if got.ledgerRows != 0 {
		t.Errorf("shadow ledger rows = %d, want none: a live build sandbox's read-only token is no shadow-mode substitution", got.ledgerRows)
	}
}

// livePushInDelivery is the row completeProcessingTurn leaves when it
// sends a live push.
var livePushInDelivery = []pushWrite{pushDecided(false), deliveryStarted}

// creatorVariant is what a live build session's creator has, applied to
// the session after the fixture creates it with a usable GitHub token.
type creatorVariant struct {
	name  string
	apply func(ctx context.Context, t *testing.T, r testRig, session sqlcgen.Session)
}

var (
	// creatorWithToken leaves the creator's usable token in place.
	creatorWithToken = creatorVariant{name: "a creator with a usable GitHub token", apply: func(context.Context, *testing.T, testRig, sqlcgen.Session) {}}
	// creatorVariants are the creators whose token the creator path once
	// refused to serve.
	creatorVariants = []creatorVariant{
		{name: "no creator", apply: func(ctx context.Context, t *testing.T, r testRig, session sqlcgen.Session) {
			t.Helper()
			if _, err := r.pool.Exec(ctx, `UPDATE sessions SET created_by = NULL WHERE id = $1`, session.ID); err != nil {
				t.Fatalf("clear the session's creator: %v", err)
			}
		}},
		{name: "a creator with no GitHub identity", apply: func(ctx context.Context, t *testing.T, r testRig, session sqlcgen.Session) {
			t.Helper()
			if _, err := r.pool.Exec(ctx, `DELETE FROM identities WHERE user_id = $1`, session.CreatedBy); err != nil {
				t.Fatalf("delete the creator's identity: %v", err)
			}
		}},
		{name: "a creator whose stored token does not decrypt", apply: func(ctx context.Context, t *testing.T, r testRig, session sqlcgen.Session) {
			t.Helper()
			if _, err := r.pool.Exec(ctx, `UPDATE identities SET access_token_encrypted = access_token_encrypted || '\xff'::bytea WHERE user_id = $1`, session.CreatedBy); err != nil {
				t.Fatalf("corrupt the creator's stored token: %v", err)
			}
		}},
	}
)

// TestScmCredentials_NoSandboxEverReceivesTheCreatorToken: no sandbox, of
// any session kind (a build session, a pull request's review session),
// whatever its agent can do (its gen advertised controlPlanePush or not),
// in either egress mode, at any point of its life (booting, while the
// control plane pushes its branch, ready with no push), is served its
// creator's credential (technical plan §30.4). Every case is served the
// read-only installation token from one mint for the session's one
// repository, recorded in the shadow ledger only in shadow. The creators
// whose token the creator path once refused -- none, one with no GitHub
// identity, one whose stored token does not decrypt -- are served the
// same, inside the windows in which that path was taken.
func TestScmCredentials_NoSandboxEverReceivesTheCreatorToken(t *testing.T) {
	windows := []windowCase{
		{name: "booting", status: sqlcgen.SandboxStatusBooting},
		{name: "pushing", push: livePushInDelivery, status: sqlcgen.SandboxStatusReady},
		{name: "ready, no push", status: sqlcgen.SandboxStatusReady},
	}
	type sandboxCase struct {
		name                    string
		review, capable, shadow bool
		creator                 creatorVariant
		window                  windowCase
	}
	var cases []sandboxCase
	for _, review := range []bool{false, true} {
		for _, capable := range []bool{false, true} {
			for _, shadow := range []bool{false, true} {
				for _, w := range windows {
					cases = append(cases, sandboxCase{review: review, capable: capable, shadow: shadow, creator: creatorWithToken, window: w,
						name: fmt.Sprintf("review %v, controlPlanePush %v, shadow %v, %s", review, capable, shadow, w.name)})
				}
			}
		}
	}
	for _, c := range creatorVariants {
		for _, w := range windows[:2] {
			cases = append(cases, sandboxCase{creator: c, window: w, name: fmt.Sprintf("a live build session, %s, %s", c.name, w.name)})
		}
	}
	if len(cases) != 30 {
		t.Fatalf("%d cases, want 30: the matrix is broken", len(cases))
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			minter := newFakeReadOnlyMinter()
			rig := newTestRig(t, func(r *testRig) { r.readOnlyMinter = minter })
			ctx := context.Background()

			repoName := fmt.Sprintf("never-%d-%d", i, time.Now().UnixNano())
			repoFullName := "window-owner/" + repoName
			session := createSessionWithGitHubIdentityAndRepos(ctx, t, rig, windowCreatorToken,
				`[{"name":"`+repoName+`","url":"https://github.com/`+repoFullName+`.git","branch":"feature-x"}]`)
			if tc.shadow {
				if _, err := rig.repoSettings.UpsertLiveEgressEnabled(ctx, repoFullName, false); err != nil {
					t.Fatalf("demote %s to shadow: %v", repoFullName, err)
				}
			}
			if tc.review {
				if err := rig.prSessions.EnsureRow(ctx, repoFullName, int32(100+i)); err != nil {
					t.Fatalf("ensure github_pr_sessions row: %v", err)
				}
				if err := rig.prSessions.SetSessionID(ctx, repoFullName, int32(100+i), session.ID); err != nil {
					t.Fatalf("set github_pr_sessions session id: %v", err)
				}
			}
			tc.creator.apply(ctx, t, rig, session)
			createSandboxWithToken(ctx, t, rig, session.ID, "sandbox-bearer-token")
			if tc.capable {
				if err := rig.sandboxes.RecordReady(ctx, session.ID, 1, false, false, false, true, nil); err != nil {
					t.Fatalf("record the capable ready: %v", err)
				}
			}
			for _, w := range tc.window.push {
				w.apply(ctx, t, rig, session.ID)
			}
			moveSandboxTo(ctx, t, rig, session.ID, tc.window.status, "")

			status, got := postScmCredentials(t, rig, session.ID.String(), "sandbox-bearer-token")
			if got.Password == windowCreatorToken {
				t.Fatal("a sandbox was served its creator's own credential")
			}
			if status != http.StatusOK || got.Username != "x-access-token" || got.Password != minter.Token.Value || minter.CallCount != 1 {
				t.Fatalf("status = %d, credential %q/%q after %d mints; want 200 and the read-only installation token from one mint",
					status, got.Username, got.Password, minter.CallCount)
			}
			if minter.SawOwner != "window-owner" || len(minter.SawRepoNames) != 1 || minter.SawRepoNames[0] != repoName {
				t.Errorf("minted for owner %q repos %v, want the session's one repository", minter.SawOwner, minter.SawRepoNames)
			}
			rows, err := narvipg.NewShadowSCMWriteStore(rig.pool).ListForRepo(ctx, repoFullName, 10)
			if err != nil {
				t.Fatalf("ListForRepo: %v", err)
			}
			if wantRows := map[bool]int{false: 0, true: 1}[tc.shadow]; len(rows) != wantRows {
				t.Errorf("shadow ledger rows = %d, want %d: only a shadow mint is recorded", len(rows), wantRows)
			}
		})
	}
}

// TestScmCredentials_AppNotInstalled_RefusedAndWarnedOnlyWhileTheGenBoots:
// a repository the GitHub App is not installed on is refused, 403, never
// served another credential -- the creator's least of all, whatever the
// gen can do -- for any sandbox at any point of its life. While the gen
// boots (booting, or suspected mid-boot, with no turn dispatched to it)
// it clones, so the session warning naming the repository and the remedy
// is recorded and broadcast, once. Past its boot -- a turn dispatched to
// it, ready, or pushing -- nothing clones, so the refusal is logged only.
func TestScmCredentials_AppNotInstalled_RefusedAndWarnedOnlyWhileTheGenBoots(t *testing.T) {
	for i, tc := range []struct {
		name string
		windowCase
		shadow, capable, wantWarning bool
	}{
		{name: "booting", windowCase: windowCase{status: sqlcgen.SandboxStatusBooting}, wantWarning: true},
		{name: "booting, a gen that pushes through the control plane", windowCase: windowCase{status: sqlcgen.SandboxStatusBooting}, capable: true, wantWarning: true},
		{name: "suspected while booting", windowCase: windowCase{status: sqlcgen.SandboxStatusSuspect, preSuspect: sqlcgen.SandboxStatusBooting}, wantWarning: true},
		{name: "suspected while booting, a shadow session", windowCase: windowCase{status: sqlcgen.SandboxStatusSuspect, preSuspect: sqlcgen.SandboxStatusBooting}, shadow: true, wantWarning: true},
		{name: "booting, a turn dispatched to the gen", windowCase: windowCase{status: sqlcgen.SandboxStatusBooting, turnOnGen: 1}},
		{name: "ready", windowCase: windowCase{status: sqlcgen.SandboxStatusReady}},
		{name: "ready, a live push in delivery", windowCase: windowCase{status: sqlcgen.SandboxStatusReady, push: livePushInDelivery}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			minter := newFakeReadOnlyMinter()
			broadcaster := &recordingBroadcaster{}
			rig := newTestRig(t, func(r *testRig) {
				r.readOnlyMinter = minter
				r.broadcaster = broadcaster
			})
			ctx := context.Background()

			repoName := fmt.Sprintf("not-installed-%d-%d", i, time.Now().UnixNano())
			repoFullName := "window-owner/" + repoName
			minter.Err = &githubapp.InstallationNotFoundError{Owner: "window-owner", Repo: repoName}
			session := createSessionWithGitHubIdentityAndRepos(ctx, t, rig, windowCreatorToken,
				`[{"name":"`+repoName+`","url":"https://github.com/`+repoFullName+`.git","branch":"feature-x"}]`)
			if tc.shadow {
				if _, err := rig.repoSettings.UpsertLiveEgressEnabled(ctx, repoFullName, false); err != nil {
					t.Fatalf("demote %s to shadow: %v", repoFullName, err)
				}
			}
			createSandboxWithToken(ctx, t, rig, session.ID, "sandbox-bearer-token")
			if tc.capable {
				if err := rig.sandboxes.RecordReady(ctx, session.ID, 1, false, false, false, true, nil); err != nil {
					t.Fatalf("record the capable ready: %v", err)
				}
			}
			if tc.turnOnGen != 0 {
				dispatchTurnToGen(ctx, t, rig, session.ID, tc.turnOnGen)
			}
			for _, w := range tc.push {
				w.apply(ctx, t, rig, session.ID)
			}
			moveSandboxTo(ctx, t, rig, session.ID, tc.status, tc.preSuspect)

			status, got := postScmCredentials(t, rig, session.ID.String(), "sandbox-bearer-token")
			if got.Password == windowCreatorToken {
				t.Fatal("served the creator's own token for a repository the GitHub App is not installed on")
			}
			if status != http.StatusForbidden || got.Username != "" || got.Password != "" || minter.CallCount != 1 {
				t.Fatalf("status = %d, credential %q/%q after %d mints; want 403 and no credential after one mint", status, got.Username, got.Password, minter.CallCount)
			}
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
			if !tc.wantWarning {
				if len(warnings) != 0 || len(broadcaster.all()) != 0 {
					t.Errorf("warnings %q, %d broadcasts; want none past the boot", warnings, len(broadcaster.all()))
				}
				return
			}
			if len(warnings) != 1 || !strings.Contains(warnings[0], "is not installed on "+repoFullName) || !strings.Contains(warnings[0], "with read access") || len(broadcaster.all()) != 1 {
				t.Errorf("warnings %q, %d broadcasts; want one naming the repository and the remedy, broadcast once", warnings, len(broadcaster.all()))
			}
		})
	}
}

// TestScmCredentials_DisabledOrViewerCreator_RefusedInsideAndOutsideTheWindows:
// a build session whose creator has been disabled or demoted to viewer is
// refused, 403, whenever its sandbox asks -- booting, pushing, or neither
// -- where any other build sandbox is served the read-only token. An
// offboarded creator's sandbox is served no credential at all.
func TestScmCredentials_DisabledOrViewerCreator_RefusedInsideAndOutsideTheWindows(t *testing.T) {
	sandboxes := []windowCase{
		{name: "ready, no push", status: sqlcgen.SandboxStatusReady},
		{name: "booting", status: sqlcgen.SandboxStatusBooting},
		{name: "ready, a live push in delivery", push: livePushInDelivery, status: sqlcgen.SandboxStatusReady},
	}
	creators := []struct {
		name  string
		apply func(ctx context.Context, t *testing.T, r testRig, user pgtype.UUID)
	}{
		{name: "disabled", apply: func(ctx context.Context, t *testing.T, r testRig, user pgtype.UUID) {
			t.Helper()
			if _, err := r.pool.Exec(ctx, `UPDATE users SET disabled = true WHERE id = $1`, user); err != nil {
				t.Fatalf("disable the creator: %v", err)
			}
		}},
		{name: "demoted to viewer", apply: func(ctx context.Context, t *testing.T, r testRig, user pgtype.UUID) {
			t.Helper()
			if _, err := r.users.UpdateRole(ctx, user, sqlcgen.UserRoleViewer); err != nil {
				t.Fatalf("demote the creator: %v", err)
			}
		}},
	}
	for i, sb := range sandboxes {
		for j, c := range creators {
			t.Run(c.name+", "+sb.name, func(t *testing.T) {
				minter := newFakeReadOnlyMinter()
				rig := newTestRig(t, func(r *testRig) { r.readOnlyMinter = minter })
				ctx := context.Background()

				repoName := fmt.Sprintf("offboarded-%d-%d-%d", i, j, time.Now().UnixNano())
				session := createSessionWithGitHubIdentityAndRepos(ctx, t, rig, windowCreatorToken,
					`[{"name":"`+repoName+`","url":"https://github.com/window-owner/`+repoName+`.git","branch":"feature-x"}]`)
				createSandboxWithToken(ctx, t, rig, session.ID, "sandbox-bearer-token")
				for _, w := range sb.push {
					w.apply(ctx, t, rig, session.ID)
				}
				moveSandboxTo(ctx, t, rig, session.ID, sb.status, "")
				c.apply(ctx, t, rig, session.CreatedBy)

				status, got := postScmCredentials(t, rig, session.ID.String(), "sandbox-bearer-token")
				if status != http.StatusForbidden {
					t.Errorf("status = %d, want %d", status, http.StatusForbidden)
				}
				if got.Username != "" || got.Password != "" {
					t.Errorf("credential %q/%q served to an offboarded creator's sandbox, want none", got.Username, got.Password)
				}
				if minter.CallCount != 0 {
					t.Errorf("read-only minter called %d times, want 0", minter.CallCount)
				}
			})
		}
	}
}

// TestScmCredentials_BuildSession_MintsUnrecorded: the read-only token a
// live build sandbox is served, booting, pushing or neither, is not a
// shadow-mode substitution, so it writes nothing to the shadow ledger, and
// a ledger that fails cannot fail it.
func TestScmCredentials_BuildSession_MintsUnrecorded(t *testing.T) {
	for i, tc := range []windowCase{
		{name: "booting, the ledger failing", status: sqlcgen.SandboxStatusBooting, ledgerFails: true},
		{name: "pushing, the ledger failing", push: livePushInDelivery, status: sqlcgen.SandboxStatusReady, ledgerFails: true},
		{name: "ready", status: sqlcgen.SandboxStatusReady},
		{name: "ready, the ledger failing", status: sqlcgen.SandboxStatusReady, ledgerFails: true},
		{name: "suspect, the ledger failing", status: sqlcgen.SandboxStatusSuspect, ledgerFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertReadOnlyUnrecorded(t, runWindowCase(t, i, tc))
		})
	}
}

// TestScmCredentials_UnsupportedHost_RefusedBeforeAnyMint: a credential is
// served only for a supported source-control host. A session's repo may
// name any https host, and the session-repo-host check alone accepted a
// request for it; such a request is now refused, 403, before any mint --
// whatever would have served it: a build session's mint, booting or not,
// a shadow mint, or a review session's mint. A supported host matches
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
		{name: "booting: a build session", repoHost: "git.example.com", requestHost: "git.example.com", status: sqlcgen.SandboxStatusBooting, wantStatus: http.StatusForbidden},
		{name: "booting, a mixed-case host", repoHost: "Git.Example.com", requestHost: "git.example.COM", status: sqlcgen.SandboxStatusBooting, wantStatus: http.StatusForbidden},
		{name: "ready: a build session", repoHost: "git.example.com", requestHost: "git.example.com", status: sqlcgen.SandboxStatusReady, wantStatus: http.StatusForbidden},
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
				if got.Password != minter.Token.Value {
					t.Errorf("Password = %q, want the read-only installation token for a supported host", got.Password)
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
