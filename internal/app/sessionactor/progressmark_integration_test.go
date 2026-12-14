//go:build integration

package sessionactor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/turnguard"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
	"github.com/narvidev/narvi/internal/platform"
)

// This file is the session actor's one writer of a session's last
// observable progress (technical plan §40.3's amendment): a pull request
// the code host confirmed was created marks it, in the transaction that
// records its 'pr' artifact; a shadow-suppressed synthetic one and one
// CreatePR recovered on a later turn do not; and nothing the agent sends
// about its own work -- a completed execution, a step's cost, a push that
// opened no pull request -- moves it.

// progressMarkEpoch is the instant a test rewinds a session's mark to, so
// any writer's instant after it is a visible move.
var progressMarkEpoch = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

// rewindProgressMark sets sessionID's mark to progressMarkEpoch, kind
// session_started.
func rewindProgressMark(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) {
	t.Helper()
	if _, err := pool.Exec(ctx, `UPDATE sessions SET progress_observed_at = $2, progress_observed_kind = 'session_started' WHERE id = $1`, sessionID, progressMarkEpoch); err != nil {
		t.Fatalf("rewind the session's mark: %v", err)
	}
}

// progressMark reads sessionID's mark: its instant and kind ("" for NULL).
func progressMark(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) (time.Time, string) {
	t.Helper()
	var at time.Time
	var kind *string
	if err := pool.QueryRow(ctx, `SELECT progress_observed_at, progress_observed_kind FROM sessions WHERE id = $1`, sessionID).Scan(&at, &kind); err != nil {
		t.Fatalf("read the session's mark: %v", err)
	}
	if kind == nil {
		return at, ""
	}
	return at, *kind
}

// assertProgressUnmoved fails unless sessionID's mark is still the rewound
// one.
func assertProgressUnmoved(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, what string) {
	t.Helper()
	if at, kind := progressMark(ctx, t, pool, sessionID); !at.Equal(progressMarkEpoch) || kind != "session_started" {
		t.Fatalf("after %s: mark %v %q, want it unmoved (%v session_started): only observable progress moves it", what, at, kind, progressMarkEpoch)
	}
}

// progressPRRig is a build session of a GitHub-linked creator naming
// acme/<repo> on branch feature-x, with a sandbox, and its actor on a
// registry whose code host is sourceControl.
type progressPRRig struct {
	pool      *pgxpool.Pool
	sessionID pgtype.UUID
	actor     *Actor
}

func newProgressPRRig(ctx context.Context, t *testing.T, repo string, sourceControl *fakeSourceControl) progressPRRig {
	t.Helper()
	pool := newTestPool(t)
	user, _ := createUserWithGitHubIdentity(ctx, t, pool)
	sessionID := createTestSessionWithRepos(ctx, t, pool, user.ID, "repo1", "https://github.com/acme/"+repo+".git", "feature-x")
	if _, err := narvipg.NewSandboxStore(pool).Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "", sourceControl, testTokenEncryptionKey, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	barrier(ctx, t, a)
	rewindProgressMark(ctx, t, pool, sessionID)
	return progressPRRig{pool: pool, sessionID: sessionID, actor: a}
}

// push delivers a push_complete for the rig's branch, a distinct event each
// time (its own message id), and returns once the actor has handled it,
// its pull-request creation included.
func (r progressPRRig) push(ctx context.Context, t *testing.T, sha string) {
	t.Helper()
	messageID := uuid.NewString()
	sendSandboxEventForTest(ctx, t, r.actor, SandboxEvent{
		Type: "push_complete", Gen: 1, MessageID: messageID,
		Raw: pushCompleteRawWithMessageID(t, messageID, r.sessionID.String(), 1, "repo1", "feature-x", sha),
	})
	barrier(ctx, t, r.actor)
}

// prArtifacts lists the rig's session's 'pr' artifacts' URLs and the
// instant the newest was created.
func (r progressPRRig) prArtifacts(ctx context.Context, t *testing.T) ([]string, time.Time) {
	t.Helper()
	rows, err := narvipg.NewArtifactStore(r.pool).ListForSession(ctx, r.sessionID)
	if err != nil {
		t.Fatalf("list artifacts: %v", err)
	}
	var urls []string
	var newest time.Time
	for _, row := range rows {
		if row.Type != sqlcgen.ArtifactTypePr {
			continue
		}
		urls = append(urls, row.Url)
		if row.CreatedAt.Time.After(newest) {
			newest = row.CreatedAt.Time
		}
	}
	return urls, newest
}

// TestProgressMark_ConfirmedPullRequestMarks: a pull request the code host
// confirmed was created is the session's observable progress: its new 'pr'
// artifact and the mark (pr_created) are written by one transaction, so
// the mark's instant is the artifact's own creation.
func TestProgressMark_ConfirmedPullRequestMarks(t *testing.T) {
	ctx := context.Background()
	const url = "https://github.com/acme/progress-confirmed/pull/42"
	sourceControl := &fakeSourceControl{nextRef: ports.PRRef{Number: 42, URL: url}}
	rig := newProgressPRRig(ctx, t, "progress-confirmed", sourceControl)

	rig.push(ctx, t, "abc123")
	if got := sourceControl.callCount(); got != 1 {
		t.Fatalf("CreatePR called %d times, want 1", got)
	}
	urls, created := rig.prArtifacts(ctx, t)
	if len(urls) != 1 || urls[0] != url {
		t.Fatalf("pr artifacts = %q, want the confirmed pull request's", urls)
	}
	at, kind := progressMark(ctx, t, rig.pool, rig.sessionID)
	if kind != "pr_created" || !at.Equal(created) {
		t.Fatalf("mark %v %q, want pr_created at the artifact's creation %v: written in its transaction", at, kind, created)
	}
}

// TestProgressMark_SyntheticShadowPullRequestDoesNot: a cycle the shadow
// mode suppressed records its synthetic pull request's 'pr' artifact, the
// trace of a pull request that was never opened, and marks nothing: no
// code host confirmed anything.
func TestProgressMark_SyntheticShadowPullRequestDoesNot(t *testing.T) {
	ctx := context.Background()
	sourceControl := &fakeSourceControl{nextRef: ports.PRRef{Number: 5, URL: "https://github.com/acme/progress-shadow/pull/5"}}
	rig := newProgressPRRig(ctx, t, "progress-shadow", sourceControl)
	suppressed := true
	if _, err := narvipg.NewSandboxStore(rig.pool).SetPendingPush(ctx, sqlcgen.SetSandboxPendingPushParams{
		SessionID: rig.sessionID, PendingPushSuppressedInShadow: &suppressed,
	}); err != nil {
		t.Fatalf("persist a shadow push decision: %v", err)
	}

	rig.push(ctx, t, "def456")
	if got, real := sourceControl.suppressCallCount(), sourceControl.callCount(); got != 1 || real != 0 {
		t.Fatalf("SuppressCreatePR %d, CreatePR %d; want the cycle suppressed once and nothing opened", got, real)
	}
	if urls, _ := rig.prArtifacts(ctx, t); len(urls) != 1 {
		t.Fatalf("pr artifacts = %q, want the synthetic pull request's trace", urls)
	}
	assertProgressUnmoved(ctx, t, rig.pool, rig.sessionID, "a shadow-suppressed pull request")
}

// TestProgressMark_RecoveredExistingPullRequestDoesNot: on a later turn
// CreatePR recovers the session's existing pull request; its 'pr' artifact
// already exists, nothing is inserted, and the mark does not move: the
// code host opened nothing new.
func TestProgressMark_RecoveredExistingPullRequestDoesNot(t *testing.T) {
	ctx := context.Background()
	const url = "https://github.com/acme/progress-recovered/pull/9"
	sourceControl := &fakeSourceControl{nextRef: ports.PRRef{Number: 9, URL: url}}
	rig := newProgressPRRig(ctx, t, "progress-recovered", sourceControl)

	rig.push(ctx, t, "aaa111")
	if _, kind := progressMark(ctx, t, rig.pool, rig.sessionID); kind != "pr_created" {
		t.Fatalf("after the first push: kind %q, want pr_created", kind)
	}
	rewindProgressMark(ctx, t, rig.pool, rig.sessionID)

	rig.push(ctx, t, "bbb222")
	if got := sourceControl.callCount(); got != 2 {
		t.Fatalf("CreatePR called %d times, want 2: the second push recovers the same pull request", got)
	}
	if urls, _ := rig.prArtifacts(ctx, t); len(urls) != 1 {
		t.Fatalf("pr artifacts = %q, want the one row", urls)
	}
	assertProgressUnmoved(ctx, t, rig.pool, rig.sessionID, "a recovered pull request")
}

// TestProgressMark_AgentPostsNeverMove (the session actor's half; the agent's
// HTTP posts are in internal/adapters/inbound/httpapi): a step's priced
// cost, a completed execution and a push whose pull request the code host
// refused are the agent's own work, never observable progress.
func TestProgressMark_AgentPostsNeverMove(t *testing.T) {
	ctx := context.Background()
	sourceControl := &fakeSourceControl{nextErr: errors.New("the code host refused the pull request")}
	rig := newProgressPRRig(ctx, t, "progress-agent", sourceControl)
	turns := narvipg.NewTurnStore(rig.pool)

	rig.push(ctx, t, "ccc333")
	if got := sourceControl.callCount(); got != 1 {
		t.Fatalf("CreatePR called %d times, want 1", got)
	}
	if urls, _ := rig.prArtifacts(ctx, t); len(urls) != 0 {
		t.Fatalf("pr artifacts = %q, want none", urls)
	}
	assertProgressUnmoved(ctx, t, rig.pool, rig.sessionID, "a push that opened no pull request")

	processing := createProcessingTurn(ctx, t, turns, rig.sessionID)
	raw, stepMessageID := stepFinishRaw(t, rig.sessionID.String(), 1, costUSDf64(0.25))
	sendSandboxEventForTest(ctx, t, rig.actor, SandboxEvent{Type: "step_finish", Gen: 1, MessageID: stepMessageID, Raw: raw})
	barrier(ctx, t, rig.actor)
	if row, err := turns.Get(ctx, processing.ID); err != nil || !row.CostUsd.Valid {
		t.Fatalf("the turn after a priced step: cost %+v (%v), want recorded", row.CostUsd, err)
	}
	assertProgressUnmoved(ctx, t, rig.pool, rig.sessionID, "a step's priced cost")

	sendSandboxEventForTest(ctx, t, rig.actor, SandboxEvent{
		Type: "execution_complete", Gen: 1, MessageID: uuid.NewString(),
		Raw: executionCompleteRaw(t, rig.sessionID.String(), 1, sandboxws.ExecutionCompleteOutcomeCompleted),
	})
	barrier(ctx, t, rig.actor)
	if row, err := turns.Get(ctx, processing.ID); err != nil || row.Status != sqlcgen.TurnStatusCompleted {
		t.Fatalf("the turn after execution_complete: %+v (%v), want completed", row.Status, err)
	}
	assertProgressUnmoved(ctx, t, rig.pool, rig.sessionID, "execution_complete{completed}")
}

// TestProgressMark_TheGuardMarksOnlyAnAdmittedPersonsAct pins the guard's
// own writer, apart from what its callers do afterwards: every caller rolls
// a refused act back today, which would hide a mark written on a refusal,
// so each case here commits the guard's transaction whatever it decided.
// Only an admitted OriginPerson act marks (person_resumed); a refused one,
// an automatic or MCP-driven one (OriginAutomatic) and a queued turn's
// dispatch (OriginDispatch) leave the mark where it was, through
// Guard.Admit and Bound.Admit alike; an admitted act rolled back by its
// caller rolls its mark back.
func TestProgressMark_TheGuardMarksOnlyAnAdmittedPersonsAct(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	guard := turnguard.New(pool, nil, false)
	sessions := narvipg.NewSessionStore(pool)

	for _, tc := range []struct {
		name     string
		origin   sessionguard.Origin
		capped   bool
		bound    bool
		rollback bool
		marks    bool
	}{
		{name: "a person's act admitted", origin: sessionguard.OriginPerson, marks: true},
		{name: "a person's act admitted through the bound guard", origin: sessionguard.OriginPerson, bound: true, marks: true},
		{name: "a person's act refused, its transaction committed", origin: sessionguard.OriginPerson, capped: true},
		{name: "a person's act refused through the bound guard", origin: sessionguard.OriginPerson, capped: true, bound: true},
		{name: "a person's act admitted, its transaction rolled back", origin: sessionguard.OriginPerson, rollback: true},
		{name: "an automatic or MCP-driven act admitted", origin: sessionguard.OriginAutomatic},
		{name: "a queued turn's dispatch admitted", origin: sessionguard.OriginDispatch, bound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := "acme/progress-guard-" + uuid.NewString()[:8]
			created, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{
				SpawnSource: sqlcgen.SessionSpawnSourceWeb,
				Repos:       []byte(`[{"url": "https://github.com/` + repo + `.git"}]`),
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.capped {
				if _, err := pool.Exec(ctx, `INSERT INTO repo_settings (repo_full_name, session_spend_cap_usd) VALUES ($1, 1.00)`, repo); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `INSERT INTO turns (session_id, status, dispatched_at, completed_at, cost_usd) VALUES ($1, 'completed', now(), now(), 1.25)`, created.ID); err != nil {
					t.Fatal(err)
				}
			}
			rewindProgressMark(ctx, t, pool, created.ID)

			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := sessions.WithTx(tx).GetActorEpochForUpdate(ctx, created.ID); err != nil {
				t.Fatal(err)
			}
			var refusal *sessionguard.Refusal
			if tc.bound {
				_, refusal, err = guard.WithTx(tx, nil).Admit(ctx, created.ID, tc.origin, turnguard.StageCreate)
			} else {
				_, refusal, err = guard.Admit(ctx, tx, created.ID, tc.origin, turnguard.StageCreate)
			}
			if err != nil {
				t.Fatalf("Admit: %v", err)
			}
			if (refusal != nil) != tc.capped {
				t.Fatalf("refusal %v, want one only for the capped session", refusal)
			}
			if tc.rollback {
				err = tx.Rollback(ctx)
			} else {
				err = tx.Commit(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}

			at, kind := progressMark(ctx, t, pool, created.ID)
			if tc.marks {
				if kind != "person_resumed" || !at.After(progressMarkEpoch) {
					t.Fatalf("mark %v %q, want person_resumed now", at, kind)
				}
				return
			}
			if !at.Equal(progressMarkEpoch) || kind != "session_started" {
				t.Fatalf("mark %v %q, want it unmoved", at, kind)
			}
		})
	}
}

// openPRCodeHost is the session actor's fake code host, except for
// CreatePR, which the real GitHub adapter answers against a local server
// where a pull request is already open on the branch: GitHub's 422 "already
// exists", then the open pull request listed.
type openPRCodeHost struct {
	*fakeSourceControl
	adapter *githubapi.Adapter
}

func (h *openPRCodeHost) CreatePR(ctx context.Context, spec ports.CreatePRSpec) (ports.PRRef, error) {
	return h.adapter.CreatePR(ctx, spec)
}

// TestProgressMark_AnAlreadyOpenPullRequestDoesNot: a pull request already
// open on the session's branch -- opened by a person, or by another session
// -- is found by CreatePR (the code host's 422, then its listing), recorded
// as the session's 'pr' artifact, and marks nothing: the code host opened
// nothing on this call (ports.PRRef.Created false). The real GitHub adapter
// answers, against a local server.
func TestProgressMark_AnAlreadyOpenPullRequestDoesNot(t *testing.T) {
	ctx := context.Background()
	const url = "https://github.com/acme/progress-existing/pull/7"
	var creates, lists int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/progress-existing/pulls":
			creates++
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"message":"Validation Failed: A pull request already exists for acme:feature-x."}`))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/progress-existing/pulls":
			lists++
			_, _ = w.Write([]byte(`[{"number":7,"html_url":"` + url + `"}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	host := &openPRCodeHost{fakeSourceControl: &fakeSourceControl{}, adapter: githubapi.New(srv.Client(), srv.URL)}

	pool := newTestPool(t)
	user, _ := createUserWithGitHubIdentity(ctx, t, pool)
	sessionID := createTestSessionWithRepos(ctx, t, pool, user.ID, "repo1", "https://github.com/acme/progress-existing.git", "feature-x")
	if _, err := narvipg.NewSandboxStore(pool).Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "", host, testTokenEncryptionKey, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	barrier(ctx, t, a)
	rewindProgressMark(ctx, t, pool, sessionID)
	rig := progressPRRig{pool: pool, sessionID: sessionID, actor: a}

	rig.push(ctx, t, "ddd444")
	mu.Lock()
	gotCreates, gotLists := creates, lists
	mu.Unlock()
	if gotCreates != 1 || gotLists != 1 {
		t.Fatalf("the code host saw %d creates and %d listings, want the 422 and its lookup", gotCreates, gotLists)
	}
	if urls, _ := rig.prArtifacts(ctx, t); len(urls) != 1 || urls[0] != url {
		t.Fatalf("pr artifacts = %q, want the open pull request recorded", urls)
	}
	assertProgressUnmoved(ctx, t, pool, sessionID, "a pull request found already open")
}
