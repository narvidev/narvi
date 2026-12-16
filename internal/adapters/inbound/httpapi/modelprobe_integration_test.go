//go:build integration

// Integration tests for the probe of a model added in Settings (technical
// plan §45.3): internal/app/modelprobe's runner, driven one tick at a time
// (PumpOnce) against real Postgres and this package's testRig, with the
// administrators' writes going through /api/models/added. A probe turn's
// run is what the session actor records of it -- its status, the runtime
// its dispatch stamped, its cost rows, its tool calls and its end -- so
// these tests write those facts as the actor would (finishProbeTurn) and
// read the verdict the runner derives from them; the session actor's own
// half (admitting the turn, its prompt's models-file entry) is
// internal/app/sessionactor's probegate tests.
package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/auth"
	"github.com/narvidev/narvi/internal/adapters/inbound/httpapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/autonomy"
	"github.com/narvidev/narvi/internal/app/credentialscope"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/app/modelprobe"
	"github.com/narvidev/narvi/internal/app/turnguard"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/platform"
)

// probeRepo is the probe repository createBody names.
const probeRepo = "acme/widgets"

// newProbeRunner builds a runner on rig at this binary's pin, as
// controlplane/serve.go does, edited by edit. It dispatches nothing and
// wakes no actor: the rig has no sandbox, and a live actor would pin one
// of the rig's few connections.
func newProbeRunner(t *testing.T, rig testRig, edit ...func(*modelprobe.Deps)) *modelprobe.Runner {
	t.Helper()
	gate, err := autonomy.NewGate(rig.pool)
	if err != nil {
		t.Fatal(err)
	}
	pi, _ := agentruntime.Declared(agentruntime.Pi)
	openCode, _ := agentruntime.Declared(agentruntime.OpenCode)
	// A deployment that offers pi (NARVI_PI_DEFAULT_MODEL set): a probe
	// session runs on it.
	offer, err := agentruntime.NewOffer(agentruntime.OpenCode, map[agentruntime.Name]agentruntime.Offered{
		agentruntime.OpenCode: {Capabilities: openCode},
		agentruntime.Pi:       {Capabilities: pi, DefaultModel: "anthropic/claude-sonnet-4-5"},
	})
	if err != nil {
		t.Fatal(err)
	}
	d := modelprobe.Deps{
		Pool: rig.pool, Models: narvipg.NewAddedModelStore(rig.pool), Probes: narvipg.NewAddedModelProbeStore(rig.pool),
		Sessions: rig.sessions.WithRuntimeOffer(offer), Turns: rig.turns, Events: rig.events, Environments: rig.environments, AuditLog: rig.auditLog,
		RepoSettings: narvipg.NewRepoSettingsStore(rig.pool), PRSessions: narvipg.NewGitHubPRSessionStore(rig.pool),
		ProviderCredentials: narvipg.NewProviderCredentialStore(rig.pool),
		Autonomy:            gate,
		Guard:               turnguard.New(rig.pool, nil, false),
		Stop: httpapi.StopSessionDeps{
			Pool: rig.pool, Sessions: rig.sessions, Turns: rig.turns, Timers: narvipg.NewTimerStore(rig.pool),
			Participants: narvipg.NewParticipantStore(rig.pool), AuditLog: rig.auditLog,
			GitHubPRSessions: narvipg.NewGitHubPRSessionStore(rig.pool), Timeouts: platform.DefaultTimeouts(),
		},
		Generated: modelcatalog.PiFloor(), Pin: thisPin(), PiCapabilities: pi, Timeouts: platform.DefaultTimeouts(),
	}
	for _, e := range edit {
		e(&d)
	}
	r, err := modelprobe.New(d)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// pump runs one tick of r and fails the test on its error.
func pump(ctx context.Context, t *testing.T, r *modelprobe.Runner) {
	t.Helper()
	if err := r.PumpOnce(ctx); err != nil {
		t.Fatalf("PumpOnce: %v", err)
	}
}

// serveProbeRepo makes the probe repository one this deployment serves
// (a pull request's claim names it) and gives it a deployment anthropic
// key unless noKey.
func serveProbeRepo(ctx context.Context, t *testing.T, rig testRig, noKey bool) {
	t.Helper()
	claim, err := rig.sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub, Repos: []byte(`[]`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `INSERT INTO github_pr_sessions (repo_full_name, pr_number, session_id) VALUES ($1, 9001, $2) ON CONFLICT DO NOTHING`, probeRepo, claim.ID); err != nil {
		t.Fatalf("claim the probe repository: %v", err)
	}
	if !noKey {
		if _, err := rig.providerCredentials.Create(ctx, sqlcgen.ProviderCredentialScopeGlobal, nil, sqlcgen.ProviderCredentialProviderAnthropic, encryptForTest(t, rig, "deployment-anthropic-key")); err != nil {
			t.Fatal(err)
		}
	}
}

// probesOf is every probe of model id, oldest first.
func probesOf(ctx context.Context, t *testing.T, rig testRig, id string) []sqlcgen.AddedModelProbe {
	t.Helper()
	rows, err := rig.pool.Query(ctx, `SELECT id FROM added_model_probes WHERE added_model_id = $1 ORDER BY created_at, id`, id)
	if err != nil {
		t.Fatal(err)
	}
	var ids []pgtype.UUID
	for rows.Next() {
		var pid pgtype.UUID
		if err := rows.Scan(&pid); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		ids = append(ids, pid)
	}
	rows.Close()
	store := narvipg.NewAddedModelProbeStore(rig.pool)
	out := make([]sqlcgen.AddedModelProbe, 0, len(ids))
	for _, pid := range ids {
		p, err := store.Get(ctx, pid)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// lastProbe is model id's latest probe.
func lastProbe(ctx context.Context, t *testing.T, rig testRig, id string) sqlcgen.AddedModelProbe {
	t.Helper()
	all := probesOf(ctx, t, rig, id)
	if len(all) == 0 {
		t.Fatalf("model %s has no probe", id)
	}
	return all[len(all)-1]
}

// readModel is model id as GET /api/models/added answers it.
func readModel(t *testing.T, rig testRig, token, id string) restdtos.AddedModel {
	t.Helper()
	var list restdtos.AddedModelList
	if status := rig.doJSON(t, http.MethodGet, "/api/models/added", nil, &list, token); status != http.StatusOK {
		t.Fatalf("list: %d", status)
	}
	for _, m := range list.Models {
		if m.Id == id {
			return m
		}
	}
	t.Fatalf("model %s not listed", id)
	return restdtos.AddedModel{}
}

// turnRun is what a probe turn's run left: what finishProbeTurn writes.
type turnRun struct {
	status     sqlcgen.TurnStatus
	priced     int
	unpriced   int32
	toolCall   bool
	toolError  bool
	diagnostic bool
	refusal    string
	noVersion  bool
}

var (
	runPassed     = turnRun{status: sqlcgen.TurnStatusCompleted, priced: 2, toolCall: true}
	runAnswered   = turnRun{status: sqlcgen.TurnStatusCompleted, priced: 1}
	runUnpriced   = turnRun{status: sqlcgen.TurnStatusCompleted, unpriced: 2}
	runDiagnosed  = turnRun{status: sqlcgen.TurnStatusFailed, diagnostic: true}
	runEffortGone = turnRun{status: sqlcgen.TurnStatusFailed, refusal: "effort_not_applied"}
	runCancelled  = turnRun{status: sqlcgen.TurnStatusCancelled}
)

// probeTurns is the turns of session, by effort.
func probeTurns(ctx context.Context, t *testing.T, rig testRig, session pgtype.UUID) map[string]sqlcgen.Turn {
	t.Helper()
	turns, err := rig.turns.ListForSession(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]sqlcgen.Turn{}
	for _, tr := range turns {
		if tr.Effort != nil {
			out[*tr.Effort] = tr
		}
	}
	return out
}

// finishProbeTurn writes what the session actor records of a turn's run:
// its dispatch (watermark, message id, the runtime this binary pins), its
// events (a tool call and result, its end with a provider diagnostic or a
// typed refusal), its cost rows and its end.
func finishProbeTurn(ctx context.Context, t *testing.T, rig testRig, tr sqlcgen.Turn, run turnRun) {
	t.Helper()
	var watermark int64
	if err := rig.pool.QueryRow(ctx, `SELECT COALESCE(max(id), 0) FROM events WHERE session_id = $1`, tr.SessionID).Scan(&watermark); err != nil {
		t.Fatal(err)
	}
	messageID := uuid.NewString()
	pi, pin := "pi", thisPin()
	name, version := &pi, &pin
	if run.noVersion {
		name, version = nil, nil
	}
	if _, err := rig.pool.Exec(ctx, `UPDATE turns SET status = $2, dispatched_at = now(), completed_at = now(), dispatched_event_id = $3,
		dispatched_message_id = $4, dispatched_sandbox_gen = 1, runtime_name = $5, runtime_version = $6, unpriced_steps = $7 WHERE id = $1`,
		tr.ID, run.status, watermark, messageID, name, version, run.unpriced); err != nil {
		t.Fatalf("finish the turn: %v", err)
	}
	event := func(kind string, payload map[string]any) {
		t.Helper()
		payload["type"], payload["sessionId"], payload["gen"] = kind, tr.SessionID.String(), 1
		id := uuid.NewString()
		payload["messageId"] = id
		raw, _ := json.Marshal(payload)
		if _, err := rig.pool.Exec(ctx, `INSERT INTO events (session_id, type, payload, message_id) VALUES ($1, $2, $3, $4)`, tr.SessionID, kind, raw, id); err != nil {
			t.Fatalf("insert %s: %v", kind, err)
		}
	}
	if run.toolCall {
		event("tool_call", map[string]any{"callId": "c1", "toolName": "ls", "input": map[string]any{}})
		event("tool_result", map[string]any{"callId": "c1", "output": map[string]any{}, "isError": run.toolError})
	}
	end := map[string]any{"outcome": "completed", "reason": "done", "promptMessageId": messageID}
	if run.status != sqlcgen.TurnStatusCompleted {
		end["outcome"] = "failed"
	}
	if run.diagnostic {
		end["diagnostic"] = map[string]any{"name": "provider_error", "message": "the provider refused"}
	}
	if run.refusal != "" {
		end["refusal"] = run.refusal
	}
	event("execution_complete", end)
	for i := range run.priced {
		if _, err := rig.pool.Exec(ctx, `INSERT INTO turn_step_costs (session_id, turn_id, step_id, cost_usd) VALUES ($1, $2, $3, 0.0123)`, tr.SessionID, tr.ID, fmt.Sprintf("%s-s%d", tr.ID.String(), i)); err != nil {
			t.Fatalf("insert a step cost: %v", err)
		}
	}
}

// runProbe starts model id's queued probe with one tick, records runs by
// effort, and writes the verdict with a second tick; it returns the probe.
func runProbe(ctx context.Context, t *testing.T, rig testRig, r *modelprobe.Runner, id string, runs map[string]turnRun) sqlcgen.AddedModelProbe {
	t.Helper()
	pump(ctx, t, r)
	p := lastProbe(ctx, t, rig, id)
	if p.Status != "running" || !p.SessionID.Valid {
		t.Fatalf("probe %s, session %v after a tick, want running in a session", p.Status, p.SessionID.Valid)
	}
	turns := probeTurns(ctx, t, rig, p.SessionID)
	for effort, run := range runs {
		tr, ok := turns[effort]
		if !ok {
			t.Fatalf("no probe turn at %s among %v", effort, turns)
		}
		finishProbeTurn(ctx, t, rig, tr, run)
	}
	pump(ctx, t, r)
	return lastProbe(ctx, t, rig, id)
}

// allPassed is a run of every effort of createBody's model that passes.
func allPassed() map[string]turnRun {
	return map[string]turnRun{"medium": runPassed, "low": runAnswered, "high": runAnswered}
}

// TestModelProbe_OutOfBandIsNotProbedUntilConfirmed is the exit's second
// half: a model priced outside the band is never probed while it awaits a
// second administrator -- no probe, no session, however many ticks --
// and once one confirms, its probe runs and the model reads active.
func TestModelProbe_OutOfBandIsNotProbedUntilConfirmed(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	_, secondToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	serveProbeRepo(ctx, t, rig, false)
	r := newProbeRunner(t, rig)

	m := addModel(t, rig, token, "claude-next-1", outOfBandPrices)
	for range 3 {
		pump(ctx, t, r)
	}
	if n := len(probesOf(ctx, t, rig, m.Id)); n != 0 {
		t.Fatalf("%d probes while awaiting confirmation, want none", n)
	}
	if n := countRows(ctx, t, rig, `SELECT count(*) FROM sessions WHERE title LIKE 'Model probe:%'`); n != 0 {
		t.Fatalf("%d probe sessions while awaiting confirmation, want none", n)
	}
	if got := readModel(t, rig, token, m.Id); addedModelReason(got) != "awaiting_confirmation" || got.LastProbe != nil {
		t.Fatalf("awaiting: %+v, want awaiting_confirmation and no probe", got)
	}

	if status, _, msg := doAddedModel(t, rig, http.MethodPost, "/api/models/added/"+m.Id+"/confirm-prices", `{"revision":1}`, secondToken); status != http.StatusOK {
		t.Fatalf("confirm: %d %s", status, msg)
	}
	p := runProbe(ctx, t, rig, r, m.Id, allPassed())
	if p.Status != "passed" || p.Trigger != "added" {
		t.Fatalf("probe %s (%s), want passed, queued by the confirmation as added", p.Status, p.Trigger)
	}
	got := readModel(t, rig, token, m.Id)
	if got.Status != "active" || got.InactiveReason != nil || got.LastProbe == nil || got.LastProbe.Status != "passed" {
		t.Fatalf("after the probe: %+v, want active", got)
	}
}

// TestModelProbe_FailedProbeLeavesInactiveWithReason is the exit "a
// failed probe leaves it inactive with the probe's reason", for each way a
// probe fails.
func TestModelProbe_FailedProbeLeavesInactiveWithReason(t *testing.T) {
	for _, tc := range []struct {
		name    string
		noKey   bool
		runs    map[string]turnRun
		reason  string
		session bool
	}{
		{name: "a provider error on every turn", runs: map[string]turnRun{"medium": runDiagnosed, "low": runDiagnosed, "high": runDiagnosed}, reason: "refused", session: true},
		{name: "completed with no priced step", runs: map[string]turnRun{"medium": {status: sqlcgen.TurnStatusCompleted, unpriced: 1, toolCall: true}, "low": runUnpriced, "high": runUnpriced}, reason: "unpriced", session: true},
		{name: "no tool call on the first turn", runs: map[string]turnRun{"medium": runAnswered, "low": runAnswered, "high": runAnswered}, reason: "no_tool_call", session: true},
		{name: "a tool call that errored", runs: map[string]turnRun{"medium": {status: sqlcgen.TurnStatusCompleted, priced: 1, toolCall: true, toolError: true}, "low": runAnswered, "high": runAnswered}, reason: "no_tool_call", session: true},
		{name: "a turn with no runtime version", runs: map[string]turnRun{"medium": runPassed, "low": runAnswered, "high": {status: sqlcgen.TurnStatusCompleted, priced: 1, noVersion: true}}, reason: "no_runtime_version", session: true},
		{name: "no deployment credential", noKey: true, reason: "no_deployment_credential"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
			serveProbeRepo(ctx, t, rig, tc.noKey)
			r := newProbeRunner(t, rig)
			m := addModel(t, rig, token, "claude-next-1", inBandPrices)

			var p sqlcgen.AddedModelProbe
			if tc.session {
				p = runProbe(ctx, t, rig, r, m.Id, tc.runs)
			} else {
				pump(ctx, t, r)
				p = lastProbe(ctx, t, rig, m.Id)
				if n := countRows(ctx, t, rig, `SELECT count(*) FROM sessions WHERE title LIKE 'Model probe:%'`); n != 0 || p.SessionID.Valid {
					t.Fatalf("%d probe sessions, probe session %v; want none created", n, p.SessionID.Valid)
				}
			}
			if p.Status != "failed" || p.Reason == nil || *p.Reason != tc.reason {
				t.Fatalf("probe %s (%v), want failed %s", p.Status, p.Reason, tc.reason)
			}
			got := readModel(t, rig, token, m.Id)
			if got.Status != "inactive" || addedModelReason(got) != "probe_failed" || got.LastProbe == nil || strOf(got.LastProbe.Reason) != tc.reason {
				t.Fatalf("model %+v, want inactive probe_failed with the probe's reason %s", got, tc.reason)
			}
			// A failure is final until a person acts: no tick retries it.
			pump(ctx, t, r)
			if n := len(probesOf(ctx, t, rig, m.Id)); n != 1 {
				t.Fatalf("%d probes after another tick, want the failed one alone", n)
			}
		})
	}
}

// TestModelProbe_NeverReadsAPersonalCredential: the requesting
// administrator holds a personal anthropic credential and the deployment
// none; the probe fails no_deployment_credential with no session rather
// than run on the person's key.
func TestModelProbe_NeverReadsAPersonalCredential(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	admin, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	serveProbeRepo(ctx, t, rig, true)
	userID := admin.ID.String()
	if _, err := rig.providerCredentials.Create(ctx, sqlcgen.ProviderCredentialScopeUser, &userID, sqlcgen.ProviderCredentialProviderAnthropic, encryptForTest(t, rig, "personal-anthropic-key")); err != nil {
		t.Fatal(err)
	}
	r := newProbeRunner(t, rig)
	m := addModel(t, rig, token, "claude-next-1", inBandPrices)
	if status, _, _ := doAddedModel(t, rig, http.MethodPost, "/api/models/added/"+m.Id+"/probe", "", token); status != http.StatusAccepted {
		t.Fatalf("probe again: %d", status)
	}
	pump(ctx, t, r)
	p := lastProbe(ctx, t, rig, m.Id)
	if p.Status != "failed" || strOf(p.Reason) != "no_deployment_credential" || p.SessionID.Valid {
		t.Fatalf("probe %s %v session %v, want failed no_deployment_credential with no session", p.Status, p.Reason, p.SessionID.Valid)
	}
}

// TestModelProbe_SessionHasNoCreator: the probe session is created with no
// creator, on pi, in the probe repository, marked as the probe's, with one
// turn per declared effort naming the model and its effort -- the default
// one asking for the tool call.
func TestModelProbe_SessionHasNoCreator(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	serveProbeRepo(ctx, t, rig, false)
	r := newProbeRunner(t, rig)
	m := addModel(t, rig, token, "claude-next-1", inBandPrices)
	pump(ctx, t, r)
	p := lastProbe(ctx, t, rig, m.Id)
	session, err := rig.sessions.Get(ctx, p.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if session.CreatedBy.Valid || session.AgentRuntime != "pi" || session.AddedModelProbeID != p.ID || strOf(session.Title) != "Model probe: anthropic/claude-next-1 (revision 1)" {
		t.Fatalf("session created by %v, runtime %s, probe %v, title %q; want no creator, pi, this probe", session.CreatedBy, session.AgentRuntime, session.AddedModelProbeID, strOf(session.Title))
	}
	var repos []restdtos.CreateSessionRequestReposElem
	if err := json.Unmarshal(session.Repos, &repos); err != nil || len(repos) != 1 || repos[0].Url != "https://github.com/"+probeRepo {
		t.Fatalf("repos %s, want the probe repository alone", session.Repos)
	}
	turns := probeTurns(ctx, t, rig, session.ID)
	if len(turns) != 3 {
		t.Fatalf("%d turns, want one per declared effort", len(turns))
	}
	for effort, tr := range turns {
		want := modelprobe.OtherPrompt
		if effort == "medium" {
			want = modelprobe.FirstPrompt
		}
		if strOf(tr.ModelID) != "anthropic/claude-next-1" || strOf(tr.Prompt) != want || tr.Status != sqlcgen.TurnStatusPending {
			t.Fatalf("turn at %s: model %q prompt %q status %s", effort, strOf(tr.ModelID), strOf(tr.Prompt), tr.Status)
		}
	}
}

// TestModelProbe_RefusedEffortRemoved: an effort pi did not apply is
// removed, the rest kept, each removed one recorded with its verdict on
// the probe and its lastProbe; the declared efforts are not edited.
func TestModelProbe_RefusedEffortRemoved(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	serveProbeRepo(ctx, t, rig, false)
	r := newProbeRunner(t, rig)
	m := addModel(t, rig, token, "claude-next-1", inBandPrices)
	p := runProbe(ctx, t, rig, r, m.Id, map[string]turnRun{"medium": runPassed, "low": runAnswered, "high": runEffortGone})
	var removed map[string]string
	if err := json.Unmarshal(p.RemovedEfforts, &removed); err != nil {
		t.Fatal(err)
	}
	if p.Status != "passed" || !slices.Equal(p.KeptEfforts, []string{"low", "medium"}) || len(removed) != 1 || removed["high"] != "refused" {
		t.Fatalf("probe %s kept %v removed %s, want passed keeping low and medium, high refused", p.Status, p.KeptEfforts, p.RemovedEfforts)
	}
	got := readModel(t, rig, token, m.Id)
	if got.Status != "active" || got.LastProbe.RemovedEfforts["high"] != "refused" || len(got.DeclaredEfforts) != 3 {
		t.Fatalf("model %+v, want active, high removed by its probe, all three still declared", got)
	}
}

// defaultRemoved adds a model whose probe refuses its default effort.
func defaultRemoved(ctx context.Context, t *testing.T, rig testRig, r *modelprobe.Runner, token string) restdtos.AddedModel {
	t.Helper()
	m := addModel(t, rig, token, "claude-next-1", inBandPrices)
	p := runProbe(ctx, t, rig, r, m.Id, map[string]turnRun{"medium": runEffortGone, "low": runPassed, "high": runAnswered})
	if p.Status != "passed" || slices.Contains(p.KeptEfforts, "medium") {
		t.Fatalf("probe %s kept %v, want passed without the default", p.Status, p.KeptEfforts)
	}
	return readModel(t, rig, token, m.Id)
}

// TestModelProbe_DefaultRemovedLeavesInactive: a probe that passes
// without the default effort leaves the model inactive, default_removed.
func TestModelProbe_DefaultRemovedLeavesInactive(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	serveProbeRepo(ctx, t, rig, false)
	got := defaultRemoved(ctx, t, rig, newProbeRunner(t, rig), token)
	if got.Status != "inactive" || addedModelReason(got) != "default_removed" {
		t.Fatalf("model %+v, want inactive default_removed", got)
	}
}

// TestModelProbe_DefaultRemovedLeavesInactive_PickingAKeptDefaultReprobes:
// picking a kept effort as the default is a new revision whose probe
// repeats every declared effort; once it passes the model is active.
func TestModelProbe_DefaultRemovedLeavesInactive_PickingAKeptDefaultReprobes(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	serveProbeRepo(ctx, t, rig, false)
	r := newProbeRunner(t, rig)
	m := defaultRemoved(ctx, t, rig, r, token)
	status, got, msg := doAddedModel(t, rig, http.MethodPost, "/api/models/added/"+m.Id+"/default", `{"revision":1,"defaultEffort":"low"}`, token)
	if status != http.StatusOK || got.Revision != 2 || addedModelReason(got) != "probe_pending" || got.LastProbe == nil || got.LastProbe.Trigger != "edited" {
		t.Fatalf("pick low: %d %+v %s, want revision 2 with an edited probe pending", status, got, msg)
	}
	p := runProbe(ctx, t, rig, r, m.Id, map[string]turnRun{"low": runPassed, "medium": runAnswered, "high": runAnswered})
	if p.Status != "passed" || p.Revision != 2 || len(p.KeptEfforts) != 3 {
		t.Fatalf("reprobe %s at revision %d kept %v, want passed at 2 keeping all three", p.Status, p.Revision, p.KeptEfforts)
	}
	if got := readModel(t, rig, token, m.Id); got.Status != "active" {
		t.Fatalf("after the reprobe: %+v, want active", got)
	}
}

// TestModelProbe_ReprobeTestsEveryDeclaredEffort: an effort a probe
// removed is still declared and tested again by the next probe, and
// returns once its turn passes.
func TestModelProbe_ReprobeTestsEveryDeclaredEffort(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	serveProbeRepo(ctx, t, rig, false)
	r := newProbeRunner(t, rig)
	m := addModel(t, rig, token, "claude-next-1", inBandPrices)
	first := runProbe(ctx, t, rig, r, m.Id, map[string]turnRun{"medium": runPassed, "low": runAnswered, "high": runEffortGone})
	if slices.Contains(first.KeptEfforts, "high") {
		t.Fatalf("first probe kept %v, want high removed", first.KeptEfforts)
	}
	if status, _, _ := doAddedModel(t, rig, http.MethodPost, "/api/models/added/"+m.Id+"/probe", "", token); status != http.StatusAccepted {
		t.Fatal("probe again refused")
	}
	again := runProbe(ctx, t, rig, r, m.Id, allPassed())
	if again.ID == first.ID || again.Trigger != "requested" || !slices.Equal(again.KeptEfforts, []string{"low", "medium", "high"}) {
		t.Fatalf("reprobe %v (%s) kept %v, want a requested probe keeping high again", again.ID, again.Trigger, again.KeptEfforts)
	}
	if n := len(probeTurns(ctx, t, rig, again.SessionID)); n != 3 {
		t.Fatalf("the reprobe ran %d turns, want one per declared effort", n)
	}
}

// TestModelProbe_InconclusiveRetriesWithBackoffThenStops: an inconclusive
// probe keeps and removes nothing; the runner queues its retry not before
// the backoff, runs it once due, and stops after the cap, the model then
// reading probe_inconclusive until an administrator asks again.
func TestModelProbe_InconclusiveRetriesWithBackoffThenStops(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	serveProbeRepo(ctx, t, rig, false)
	r := newProbeRunner(t, rig)
	m := addModel(t, rig, token, "claude-next-1", inBandPrices)
	inconclusive := map[string]turnRun{"medium": runPassed, "low": runCancelled, "high": runEffortGone}

	backoff := platform.DefaultTimeouts().AddedModelProbeInconclusiveBackoff
	for i := 1; i <= 3; i++ {
		p := runProbe(ctx, t, rig, r, m.Id, inconclusive)
		if p.Status != "inconclusive" || p.KeptEfforts != nil || p.RemovedEfforts != nil {
			t.Fatalf("probe %d: %s kept %v removed %s, want inconclusive removing nothing", i, p.Status, p.KeptEfforts, p.RemovedEfforts)
		}
		if i == 1 && p.Trigger != "added" || i > 1 && p.Trigger != "retry" {
			t.Fatalf("probe %d's trigger %s", i, p.Trigger)
		}
		pump(ctx, t, r)
		all := probesOf(ctx, t, rig, m.Id)
		if i == 3 {
			if len(all) != 3 {
				t.Fatalf("%d probes after the third inconclusive one, want no retry past the cap", len(all))
			}
			break
		}
		retry := all[len(all)-1]
		if retry.Status != "queued" || retry.Trigger != "retry" || !retry.NotBefore.Time.Equal(p.FinishedAt.Time.Add(backoff)) {
			t.Fatalf("retry %s %s not before %v, want queued %v after the probe's end", retry.Status, retry.Trigger, retry.NotBefore.Time, backoff)
		}
		if got := readModel(t, rig, token, m.Id); addedModelReason(got) != "probe_pending" {
			t.Fatalf("model reads %q while its retry waits, want probe_pending", addedModelReason(got))
		}
		if _, err := rig.pool.Exec(ctx, `UPDATE added_model_probes SET not_before = now() - interval '1 second' WHERE id = $1`, retry.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got := readModel(t, rig, token, m.Id); addedModelReason(got) != "probe_inconclusive" {
		t.Fatalf("model reads %q after the cap, want probe_inconclusive", addedModelReason(got))
	}
	if status, _, _ := doAddedModel(t, rig, http.MethodPost, "/api/models/added/"+m.Id+"/probe", "", token); status != http.StatusAccepted {
		t.Fatal("probe again refused")
	}
	if p := lastProbe(ctx, t, rig, m.Id); p.Status != "queued" || p.Trigger != "requested" {
		t.Fatalf("after probe again: %s %s, want a requested probe queued", p.Status, p.Trigger)
	}
}

// TestModelProbe_DeadlineIsInconclusive: a probe whose turns have not all
// ended by its deadline is inconclusive (deadline), and its session is
// asked to stop.
func TestModelProbe_DeadlineIsInconclusive(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	serveProbeRepo(ctx, t, rig, false)
	later := time.Now()
	r := newProbeRunner(t, rig, func(d *modelprobe.Deps) { d.Now = func() time.Time { return later } })
	m := addModel(t, rig, token, "claude-next-1", inBandPrices)
	pump(ctx, t, r)
	p := lastProbe(ctx, t, rig, m.Id)
	finishProbeTurn(ctx, t, rig, probeTurns(ctx, t, rig, p.SessionID)["medium"], runPassed)
	pump(ctx, t, r)
	if p = lastProbe(ctx, t, rig, m.Id); p.Status != "running" {
		t.Fatalf("before the deadline: %s, want running", p.Status)
	}
	later = p.StartedAt.Time.Add(platform.DefaultTimeouts().AddedModelProbeDeadline + time.Minute)
	pump(ctx, t, r)
	if p = lastProbe(ctx, t, rig, m.Id); p.Status != "inconclusive" || strOf(p.Reason) != "deadline" {
		t.Fatalf("past the deadline: %s %v, want inconclusive deadline", p.Status, p.Reason)
	}
	session, err := rig.sessions.Get(ctx, p.SessionID)
	if err != nil || !session.StopRequestedAt.Valid {
		t.Fatalf("session stop requested %v (%v), want the probe session stopped", session.StopRequestedAt.Valid, err)
	}
}

// passedAtOldPin rewrites model id's probe as one that passed at the pin
// "0.0.1-old", keeping every effort: what a replica of the previous pin
// left behind.
func passedAtOldPin(ctx context.Context, t *testing.T, rig testRig, id string) {
	t.Helper()
	if _, err := rig.pool.Exec(ctx, `UPDATE added_model_probes SET queued_for_version = '0.0.1-old', status = 'passed', runtime_name = 'pi',
		runtime_version = '0.0.1-old', kept_efforts = ARRAY['low','medium','high'], removed_efforts = '{}', started_at = now(), finished_at = now()
		WHERE added_model_id = $1`, id); err != nil {
		t.Fatal(err)
	}
}

// TestReconcile_NewPinQueuesOneProbePerModel: after a pin bump, two
// replicas of the new pin reconciling at once queue exactly one
// runtime_changed probe per model, held queued by the freeze.
func TestReconcile_NewPinQueuesOneProbePerModel(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	ids := []string{addModel(t, rig, token, "claude-next-1", inBandPrices).Id, addModel(t, rig, token, "claude-next-2", inBandPrices).Id}
	for _, id := range ids {
		passedAtOldPin(ctx, t, rig, id)
	}
	if _, err := narvipg.NewPlatformSettingsStore(rig.pool).Freeze(ctx, pgtype.UUID{}, "hold the starts"); err != nil {
		t.Fatal(err)
	}
	a, b := newProbeRunner(t, rig), newProbeRunner(t, rig)
	var g errgroup.Group
	for _, r := range []*modelprobe.Runner{a, b, a, b} {
		g.Go(func() error { return r.PumpOnce(ctx) })
	}
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	// Two replicas that both read the models before either queued: each
	// queues, and one probe per model stands.
	store := narvipg.NewAddedModelProbeStore(rig.pool)
	for _, id := range ids {
		var modelID pgtype.UUID
		if err := modelID.Scan(id); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, _, err := store.Queue(ctx, sqlcgen.InsertAddedModelProbeParams{AddedModelID: modelID, Revision: 1, QueuedForVersion: thisPin(), Trigger: "runtime_changed"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, id := range ids {
		var queued []string
		for _, p := range probesOf(ctx, t, rig, id) {
			if p.QueuedForVersion == thisPin() {
				queued = append(queued, p.Status+"/"+p.Trigger)
			}
		}
		if !slices.Equal(queued, []string{"queued/runtime_changed"}) {
			t.Fatalf("model %s: probes at this pin %v, want one runtime_changed probe, queued", id, queued)
		}
		if got := readModel(t, rig, token, id); addedModelReason(got) != "probe_pending" {
			t.Fatalf("model %s reads %q, want probe_pending at the new pin", id, addedModelReason(got))
		}
	}
}

// TestReconcile_OldPinStillServesItsProbe: a replica still on the old pin
// reads the model active from its own probe while one on the new pin reads
// runtime_changed, and neither writes anything at boot.
func TestReconcile_OldPinStillServesItsProbe(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	m := addModel(t, rig, token, "claude-next-1", inBandPrices)
	passedAtOldPin(ctx, t, rig, m.Id)

	for _, tc := range []struct {
		pin, status, reason string
	}{
		{"0.0.1-old", "active", ""},
		{thisPin(), "inactive", "runtime_changed"},
	} {
		deps := rig.addedModelsDeps()
		deps.Pin = tc.pin
		router := chi.NewRouter()
		router.Use(auth.Middleware(rig.userSessions, rig.users))
		router.Get("/", httpapi.ListAddedModels(deps))
		srv := httptest.NewServer(router)
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
		req.AddCookie(&http.Cookie{Name: platform.AuthSessionCookieName, Value: token})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			srv.Close()
			t.Fatal(err)
		}
		var list restdtos.AddedModelList
		err = json.NewDecoder(resp.Body).Decode(&list)
		_ = resp.Body.Close()
		srv.Close()
		if err != nil || len(list.Models) != 1 {
			t.Fatalf("pin %s: %v %+v", tc.pin, err, list)
		}
		if got := list.Models[0]; string(got.Status) != tc.status || addedModelReason(got) != tc.reason {
			t.Fatalf("pin %s: %s %q, want %s %q", tc.pin, got.Status, addedModelReason(got), tc.status, tc.reason)
		}
	}
	if n := len(probesOf(ctx, t, rig, m.Id)); n != 1 {
		t.Fatalf("%d probes, want the old pin's alone: a read writes nothing", n)
	}
}

// TestModelProbe_AutomaticReprobeHeldByFreeze: while autonomy is frozen,
// the runtime_changed re-probe stays queued however many ticks run; once
// the freeze lifts it starts.
func TestModelProbe_AutomaticReprobeHeldByFreeze(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	serveProbeRepo(ctx, t, rig, false)
	m := addModel(t, rig, token, "claude-next-1", inBandPrices)
	passedAtOldPin(ctx, t, rig, m.Id)
	settings := narvipg.NewPlatformSettingsStore(rig.pool)
	if _, err := settings.Freeze(ctx, pgtype.UUID{}, "incident"); err != nil {
		t.Fatal(err)
	}
	r := newProbeRunner(t, rig)
	for range 3 {
		pump(ctx, t, r)
	}
	if p := lastProbe(ctx, t, rig, m.Id); p.Status != "queued" || p.Trigger != "runtime_changed" || p.SessionID.Valid {
		t.Fatalf("frozen: %s %s session %v, want the re-probe held queued", p.Status, p.Trigger, p.SessionID.Valid)
	}
	if _, err := settings.Unfreeze(ctx); err != nil {
		t.Fatal(err)
	}
	pump(ctx, t, r)
	if p := lastProbe(ctx, t, rig, m.Id); p.Status != "running" || !p.SessionID.Valid {
		t.Fatalf("after the freeze: %s, want the re-probe started", p.Status)
	}
}

// TestModelProbe_AdministratorsProbeNotHeld: an administrator's add and
// "Probe again" are a person's acts: their probes start while frozen,
// beside an automatic re-probe the same claim holds queued.
func TestModelProbe_AdministratorsProbeNotHeld(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	serveProbeRepo(ctx, t, rig, false)
	bumped := addModel(t, rig, token, "claude-next-2", inBandPrices)
	passedAtOldPin(ctx, t, rig, bumped.Id)
	if _, err := narvipg.NewPlatformSettingsStore(rig.pool).Freeze(ctx, pgtype.UUID{}, "incident"); err != nil {
		t.Fatal(err)
	}
	r := newProbeRunner(t, rig)
	m := addModel(t, rig, token, "claude-next-1", inBandPrices)
	p := runProbe(ctx, t, rig, r, m.Id, map[string]turnRun{"medium": runDiagnosed, "low": runDiagnosed, "high": runDiagnosed})
	if held := lastProbe(ctx, t, rig, bumped.Id); held.Status != "queued" || held.Trigger != "runtime_changed" {
		t.Fatalf("the automatic re-probe claimed beside it: %s %s, want held queued", held.Status, held.Trigger)
	}
	if p.Status != "failed" || p.Trigger != "added" {
		t.Fatalf("the add's probe while frozen: %s (%s), want it run", p.Status, p.Trigger)
	}
	if status, _, _ := doAddedModel(t, rig, http.MethodPost, "/api/models/added/"+m.Id+"/probe", "", token); status != http.StatusAccepted {
		t.Fatal("probe again refused")
	}
	if p := runProbe(ctx, t, rig, r, m.Id, allPassed()); p.Status != "passed" || p.Trigger != "requested" {
		t.Fatalf("probe again while frozen: %s (%s), want it run", p.Status, p.Trigger)
	}
}

// freezeOnFirstList commits the autonomy freeze the first time a probe's
// credentials are read: after the claim read the freeze, before the
// transaction that would start the probe.
type freezeOnFirstList struct {
	credentialscope.CandidateLister
	once   sync.Once
	freeze func()
}

func (f *freezeOnFirstList) ListForResolution(ctx context.Context, repos []string, environmentID, userID *string) ([]sqlcgen.ProviderCredential, error) {
	f.once.Do(f.freeze)
	return f.CandidateLister.ListForResolution(ctx, repos, environmentID, userID)
}

// TestModelProbe_AutomaticReprobeHeldByAFreezeCommittedAfterTheClaim: a
// freeze that commits between the claim and the start of an automatic
// re-probe holds it: the start reads the freeze again in its own
// transaction, so the probe stays queued with no session, and starts once
// the freeze lifts.
func TestModelProbe_AutomaticReprobeHeldByAFreezeCommittedAfterTheClaim(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	serveProbeRepo(ctx, t, rig, false)
	m := addModel(t, rig, token, "claude-next-1", inBandPrices)
	passedAtOldPin(ctx, t, rig, m.Id)
	settings := narvipg.NewPlatformSettingsStore(rig.pool)
	froze := false
	r := newProbeRunner(t, rig, func(d *modelprobe.Deps) {
		d.ProviderCredentials = &freezeOnFirstList{CandidateLister: d.ProviderCredentials, freeze: func() {
			if _, err := settings.Freeze(ctx, pgtype.UUID{}, "incident"); err != nil {
				t.Errorf("freeze: %v", err)
			}
			froze = true
		}}
	})
	pump(ctx, t, r)
	if !froze {
		t.Fatal("the probe's credentials were never read: the freeze landed nowhere")
	}
	if p := lastProbe(ctx, t, rig, m.Id); p.Status != "queued" || p.Trigger != "runtime_changed" || p.SessionID.Valid {
		t.Fatalf("frozen after the claim: %s %s session %v, want the re-probe held queued", p.Status, p.Trigger, p.SessionID.Valid)
	}
	if n := countRows(ctx, t, rig, `SELECT count(*) FROM sessions WHERE added_model_probe_id IS NOT NULL`); n != 0 {
		t.Fatalf("%d probe sessions, want none while frozen", n)
	}
	if _, err := settings.Unfreeze(ctx); err != nil {
		t.Fatal(err)
	}
	pump(ctx, t, r)
	if p := lastProbe(ctx, t, rig, m.Id); p.Status != "running" || !p.SessionID.Valid {
		t.Fatalf("after the freeze: %s, want the re-probe started", p.Status)
	}
}

// cancelOnFreezeRead is a pgx.QueryTracer that ends the context the first
// time the autonomy freeze is read, before the read is sent: the read
// fails, and so does every later call on that context, as when the control
// plane shuts down in the middle of a tick.
type cancelOnFreezeRead struct {
	cancel context.CancelFunc
	once   sync.Once
	fired  bool
}

func (c *cancelOnFreezeRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "-- name: GetAutonomyFrozen ") {
		c.once.Do(func() {
			c.cancel()
			c.fired = true
		})
	}
	return ctx
}

func (c *cancelOnFreezeRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestModelProbe_ClaimReturnsWhenTheFreezeReadAndItsRetryBeginFail: the
// context ends as the claim reads the freeze, so the read fails and the
// fresh transaction the claim retries in cannot begin. The tick returns
// that begin's error; it never rolls back the transaction that never
// began, a nil pointer that panicked in the runner's goroutine and took
// the control plane down.
func TestModelProbe_ClaimReturnsWhenTheFreezeReadAndItsRetryBeginFail(t *testing.T) {
	rig := newTestRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tracer := &cancelOnFreezeRead{cancel: cancel}
	_, connStr := httpapi.IntegrationTestPoolAndConnStr(t)
	cfg, err := pgxpool.ParseConfig(connStr)
	if err != nil {
		t.Fatalf("parse pool config: %v", err)
	}
	cfg.MaxConns = 2
	cfg.ConnConfig.Tracer = tracer
	traced, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("open the traced pool: %v", err)
	}
	t.Cleanup(traced.Close)
	r := newProbeRunner(t, rig, func(d *modelprobe.Deps) { d.Pool = traced })

	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("PumpOnce panicked: %v", p)
		}
	}()
	err = r.PumpOnce(ctx)
	if !tracer.fired {
		t.Fatal("the claim never read the freeze: the context ended nowhere")
	}
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "start: begin: ") {
		t.Fatalf("PumpOnce = %v, want the claim's retry begin failing on the ended context", err)
	}
}

// TestModelProbe_AdministratorsProbeNotStarvedByHeldReprobes: while
// frozen, ten automatic re-probes the freeze holds never fill the claim's
// batch ahead of an administrator's probe queued after them.
func TestModelProbe_AdministratorsProbeNotStarvedByHeldReprobes(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	serveProbeRepo(ctx, t, rig, false)
	for i := range 10 {
		passedAtOldPin(ctx, t, rig, addModel(t, rig, token, fmt.Sprintf("claude-next-%d", i), inBandPrices).Id)
	}
	if _, err := narvipg.NewPlatformSettingsStore(rig.pool).Freeze(ctx, pgtype.UUID{}, "incident"); err != nil {
		t.Fatal(err)
	}
	r := newProbeRunner(t, rig)
	pump(ctx, t, r)
	if n := countRows(ctx, t, rig, `SELECT count(*) FROM added_model_probes WHERE trigger = 'runtime_changed' AND status = 'queued'`); n != 10 {
		t.Fatalf("%d re-probes held queued, want ten", n)
	}
	m := addModel(t, rig, token, "claude-next-admin", inBandPrices)
	pump(ctx, t, r)
	if p := lastProbe(ctx, t, rig, m.Id); p.Status != "running" || p.Trigger != "added" {
		t.Fatalf("the administrator's probe behind ten held re-probes: %s %s, want it started", p.Status, p.Trigger)
	}
	if n := countRows(ctx, t, rig, `SELECT count(*) FROM added_model_probes WHERE trigger = 'runtime_changed' AND status = 'queued'`); n != 10 {
		t.Fatalf("%d re-probes still queued, want the ten held", n)
	}
}

// TestModelProbe_PassAtOneRevisionNeverActivatesTheNext: a revision is
// active only from a probe of that revision. A row whose revision moves
// with no probe queued -- a previous binary's edit during a rolling
// deploy -- reads probe_pending, in the list and to the reconciler, never
// active from the older revision's pass.
func TestModelProbe_PassAtOneRevisionNeverActivatesTheNext(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	serveProbeRepo(ctx, t, rig, false)
	r := newProbeRunner(t, rig)
	m := addModel(t, rig, token, "claude-next-1", inBandPrices)
	if p := runProbe(ctx, t, rig, r, m.Id, allPassed()); p.Status != "passed" {
		t.Fatalf("revision 1's probe %s, want passed", p.Status)
	}
	if got := readModel(t, rig, token, m.Id); got.Status != "active" {
		t.Fatalf("revision 1: %+v, want active", got)
	}
	if _, err := rig.pool.Exec(ctx, `UPDATE added_models SET revision = 2, price_output = 20, updated_at = now() WHERE id = $1`, m.Id); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got := readModel(t, rig, token, m.Id); got.Status != "inactive" || addedModelReason(got) != "probe_pending" || got.LastProbe != nil {
			t.Fatalf("revision 2 with no probe: %s %q, last probe %v; want inactive probe_pending with none", got.Status, addedModelReason(got), got.LastProbe)
		}
		pump(ctx, t, r)
	}
}

// TestModelProbe_VerdictIsOneSystemAuditRow: each verdict is one audit row
// with no actor naming the probe, the revision, the pin, the outcome, the
// reason and the kept and removed efforts.
func TestModelProbe_VerdictIsOneSystemAuditRow(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	serveProbeRepo(ctx, t, rig, false)
	r := newProbeRunner(t, rig)
	m := addModel(t, rig, token, "claude-next-1", inBandPrices)
	p := runProbe(ctx, t, rig, r, m.Id, map[string]turnRun{"medium": runPassed, "low": runAnswered, "high": runEffortGone})
	pump(ctx, t, r)
	details, actors := addedModelAuditRows(ctx, t, rig, "added_model.probe_verdict", m.Id)
	if len(details) != 1 || actors[0].Valid {
		t.Fatalf("verdict rows %v by %v, want one with no actor", details, actors)
	}
	d := details[0]
	if d["probe_id"] != p.ID.String() || d["revision"] != float64(1) || d["runtime_version"] != thisPin() || d["outcome"] != "passed" ||
		d["queued_for_version"] != thisPin() || d["session_id"] != p.SessionID.String() {
		t.Fatalf("verdict detail %v", d)
	}
	if kept, _ := d["kept_efforts"].([]any); len(kept) != 2 {
		t.Fatalf("kept %v, want two", d["kept_efforts"])
	}
	if removed, _ := d["removed_efforts"].(map[string]any); removed["high"] != "refused" {
		t.Fatalf("removed %v, want high refused", d["removed_efforts"])
	}
}

// TestModelProbe_RepositoryRefused: a probe repository this deployment
// does not serve fails the probe with no session.
func TestModelProbe_RepositoryRefused(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	if _, err := rig.providerCredentials.Create(ctx, sqlcgen.ProviderCredentialScopeGlobal, nil, sqlcgen.ProviderCredentialProviderAnthropic, encryptForTest(t, rig, "deployment-anthropic-key")); err != nil {
		t.Fatal(err)
	}
	r := newProbeRunner(t, rig)
	var m restdtos.AddedModel
	body := []byte(`{"provider":"anthropic","modelId":"claude-next-1","declaredEfforts":["medium"],"defaultEffort":"medium","contextWindow":200000,` +
		`"probeRepoUrl":"https://github.com/acme/never-served","prices":` + inBandPrices + `}`)
	if status := rig.doJSON(t, http.MethodPost, "/api/models/added", body, &m, token); status != http.StatusCreated {
		t.Fatalf("add: %d", status)
	}
	pump(ctx, t, r)
	if p := lastProbe(ctx, t, rig, m.Id); p.Status != "failed" || strOf(p.Reason) != "repository_refused" || p.SessionID.Valid {
		t.Fatalf("probe %s %q session %v, want failed repository_refused with no session", p.Status, strOf(p.Reason), p.SessionID.Valid)
	}
}

// TestModelProbe_NewRevisionSupersedesTheOpenProbe: an edit supersedes
// the running probe of the older revision in its own transaction, and a
// retire supersedes the new one; the runner never starts a superseded
// probe.
func TestModelProbe_NewRevisionSupersedesTheOpenProbe(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	serveProbeRepo(ctx, t, rig, false)
	r := newProbeRunner(t, rig)
	m := addModel(t, rig, token, "claude-next-1", inBandPrices)
	pump(ctx, t, r)
	first := lastProbe(ctx, t, rig, m.Id)
	if status, _, _ := doAddedModel(t, rig, http.MethodPut, "/api/models/added/"+m.Id, string(updateBody(1, "Renamed", inBandPrices)), token); status != http.StatusOK {
		t.Fatal("edit refused")
	}
	all := probesOf(ctx, t, rig, m.Id)
	if len(all) != 2 || all[0].Status != "superseded" || all[1].Status != "queued" || all[1].Revision != 2 || all[1].Trigger != "edited" {
		t.Fatalf("after the edit: %v, want the running probe superseded and one queued at revision 2", []string{all[0].Status, all[len(all)-1].Status})
	}
	if status, _, _ := doAddedModel(t, rig, http.MethodPost, "/api/models/added/"+m.Id+"/retire", "", token); status != http.StatusOK {
		t.Fatal("retire refused")
	}
	pump(ctx, t, r)
	for _, p := range probesOf(ctx, t, rig, m.Id) {
		if p.Status != "superseded" {
			t.Fatalf("probe %v %s after the retire, want every probe superseded", p.ID, p.Status)
		}
	}
	if n := countRows(ctx, t, rig, `SELECT count(*) FROM sessions WHERE added_model_probe_id IS NOT NULL`); n != 1 || first.SessionID == (pgtype.UUID{}) {
		t.Fatalf("%d probe sessions, want the first probe's alone", n)
	}
}

// countRows runs a count query.
func countRows(ctx context.Context, t *testing.T, rig testRig, query string, args ...any) int {
	t.Helper()
	var n int
	if err := rig.pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}
