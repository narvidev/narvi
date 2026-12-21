//go:build integration

package automation_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/automation"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	domainautomation "github.com/narvidev/narvi/internal/domain/automation"
	"github.com/narvidev/narvi/piruntime"
)

// This file proves, on real Postgres, an automation's runtime at launch
// (technical plan §3.5 and §45.3, docs/DECISIONS.md decision 13): the
// fan-out creates each run's session on the runtime the automation pinned,
// with no role checked -- whoever created the automation -- and from the
// next launch once it changes, a session already created keeping its own;
// and the launch check refuses, before any session exists, a runtime this
// release does not know, one the deployment does not offer, one lacking
// what the run's turn needs, and one that cannot run the turn's model with
// the credential the target repository resolves -- each a failed run with
// its reason and no session, a failed invocation, and one strike.

const (
	// launchTestPiModel is a pi default model pi's catalogue lists, of a
	// provider pi runs with an API key.
	launchTestPiModel = "anthropic/claude-haiku-4-5"
	// launchTestOpenAIModel is a model pi's catalogue lists, of the
	// provider OpenCode also takes an OAuth credential for and pi does not.
	launchTestOpenAIModel = "openai/gpt-5.4"
)

// launchTestOffer is the offer of a deployment whose default is OpenCode
// and which offers pi beside it, with piModel as pi's default model and
// pi's declaration edited by edit when it is not nil.
// launchTestAddedModel is a model pi's generated catalogue does not list,
// added in Settings by addLaunchTestModel.
const launchTestAddedModel = "anthropic/claude-next-1"

// addLaunchTestModel adds launchTestAddedModel in Settings, active at this
// binary's pin when active (a probe passed here, keeping its default), and
// with no probe yet otherwise.
func (f *testFixture) addLaunchTestModel(t *testing.T, active bool) {
	t.Helper()
	ctx := context.Background()
	var userID, modelID pgtype.UUID
	if err := f.pool.QueryRow(ctx, `INSERT INTO users (primary_email, display_name, role) VALUES ($1, 'Admin', 'admin') RETURNING id`,
		fmt.Sprintf("launch-added-%d@example.com", time.Now().UnixNano())).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `INSERT INTO added_models (runtime, provider, model_id, declared_efforts, default_effort, context_window,
		price_input, price_output, price_cache_read, price_cache_write, probe_repo_url, prices_set_by, created_by)
		VALUES ('pi', 'anthropic', 'claude-next-1', ARRAY['medium'], 'medium', 200000, 2.5, 10, 0, 0, 'https://github.com/acme/widgets', $1, $1)
		RETURNING id`, userID).Scan(&modelID); err != nil {
		t.Fatal(err)
	}
	if !active {
		return
	}
	pin, err := piruntime.Pin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO added_model_probes (added_model_id, revision, runtime_name, runtime_version, queued_for_version,
		trigger, status, kept_efforts, started_at, finished_at) VALUES ($1, 1, 'pi', $2, $2, 'added', 'passed', ARRAY['medium'], now(), now())`,
		modelID, pin.PiVersion); err != nil {
		t.Fatal(err)
	}
}

func launchTestOffer(t *testing.T, piModel string, edit func(*agentruntime.Capabilities)) *agentruntime.Offer {
	t.Helper()
	openCode, _ := agentruntime.Declared(agentruntime.OpenCode)
	pi, _ := agentruntime.Declared(agentruntime.Pi)
	if edit != nil {
		edit(&pi)
	}
	offer, err := agentruntime.NewOffer(agentruntime.OpenCode, map[agentruntime.Name]agentruntime.Offered{
		agentruntime.OpenCode: {Capabilities: openCode},
		agentruntime.Pi:       {Capabilities: pi, DefaultModel: piModel},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &offer
}

// pinAutomation writes runtime and createdBy onto id as stored values,
// bypassing the store's resolution, so a test can hold a runtime the
// deployment no longer offers or this release does not know.
func (f *testFixture) pinAutomation(t *testing.T, id pgtype.UUID, runtime string, createdBy pgtype.UUID) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `UPDATE automations SET agent_runtime = $2, created_by = $3 WHERE id = $1`, id, runtime, createdBy); err != nil {
		t.Fatalf("pin automation: %v", err)
	}
}

// fireOnce creates an invocation of auto for targets, fans it out, and
// returns its one run.
func (f *testFixture) fireOnce(t *testing.T, auto sqlcgen.Automation, targets []domainautomation.Target) (sqlcgen.AutomationInvocation, sqlcgen.AutomationRun) {
	t.Helper()
	inv := f.createInvocation(t, auto.ID, targets)
	if err := f.engine.PumpOnce(context.Background()); err != nil {
		t.Fatalf("PumpOnce: %v", err)
	}
	runs := f.listRunsForInvocation(t, inv.ID)
	if len(runs) != 1 {
		t.Fatalf("invocation fanned out %d runs, want 1", len(runs))
	}
	return inv, runs[0]
}

// sessionRuntime is the runtime the session of run recorded.
func (f *testFixture) sessionRuntime(t *testing.T, run sqlcgen.AutomationRun) string {
	t.Helper()
	if !run.SessionID.Valid {
		t.Fatalf("run %s (status %s, reason %v) has no session", run.ID.String(), run.Status, run.FailureReason)
	}
	session, err := f.sessions.Get(context.Background(), run.SessionID)
	if err != nil {
		t.Fatalf("get run's session: %v", err)
	}
	return session.AgentRuntime
}

// TestAutomationFanOut_SessionRunsOnTheAutomationsRuntime: a run's
// session records the automation's runtime -- pi when it pinned pi, the
// deployment's default when it named none -- whoever created it, a viewer
// included, since no role is checked at launch. A change of the
// automation's runtime applies from its next launch: the session already
// created keeps the runtime it recorded.
func TestAutomationFanOut_SessionRunsOnTheAutomationsRuntime(t *testing.T) {
	f := newFixtureOffering(t, launchTestOffer(t, launchTestPiModel, nil))
	ctx := context.Background()
	viewer := f.createAutomationCreator(t, fmt.Sprint("launch-viewer-", time.Now().UnixNano()), sqlcgen.UserRoleViewer)

	for _, tc := range []struct {
		name      string
		pin       string
		createdBy pgtype.UUID
		want      string
	}{
		{name: "pinned to pi, created by no one", pin: "pi", want: "pi"},
		{name: "pinned to pi, created by a viewer", pin: "pi", createdBy: viewer.ID, want: "pi"},
		{name: "the default", want: "opencode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auto, targets := f.createAutomation(t, "runtime fan-out "+tc.name, 1)
			if auto.AgentRuntime != "opencode" {
				t.Fatalf("an automation naming no runtime stores %q, want the default, opencode", auto.AgentRuntime)
			}
			if tc.pin != "" {
				f.pinAutomation(t, auto.ID, tc.pin, tc.createdBy)
			}
			_, run := f.fireOnce(t, auto, targets)
			if run.Status != sqlcgen.AutomationRunStatusStarting || run.FailureReason != nil {
				t.Fatalf("run status %s reason %v, want starting with no reason", run.Status, run.FailureReason)
			}
			if got := f.sessionRuntime(t, run); got != tc.want {
				t.Fatalf("the run's session runs on %q, want %q", got, tc.want)
			}
		})
	}

	t.Run("a change applies from the next launch", func(t *testing.T) {
		auto, targets := f.createAutomation(t, "runtime fan-out change", 1)
		if _, err := f.automations.UpdateAgentRuntime(ctx, auto.ID, agentruntime.Pi); err != nil {
			t.Fatalf("set pi: %v", err)
		}
		_, before := f.fireOnce(t, auto, targets)
		if _, err := f.automations.UpdateAgentRuntime(ctx, auto.ID, agentruntime.OpenCode); err != nil {
			t.Fatalf("set opencode: %v", err)
		}
		_, after := f.fireOnce(t, auto, targets)
		if got := f.sessionRuntime(t, before); got != "pi" {
			t.Fatalf("the session launched before the change runs on %q, want pi, unchanged", got)
		}
		if got := f.sessionRuntime(t, after); got != "opencode" {
			t.Fatalf("the session launched after the change runs on %q, want opencode", got)
		}
	})
}

// TestAutomationLaunch_RefusedBeforeAnySandbox: each refusal of the launch
// check leaves no session for the run, records a failed run carrying its
// reason, fails the invocation, and raises the automation's consecutive
// failures once. The control: the same model on a target whose credential
// pi accepts launches on pi, so the credential is what the model arm read.
func TestAutomationLaunch_RefusedBeforeAnySandbox(t *testing.T) {
	ctx := context.Background()
	noCompaction := func(c *agentruntime.Capabilities) {
		c.Allow = slices.DeleteFunc(c.Allow, func(have agentruntime.Capability) bool { return have == agentruntime.Compaction })
	}
	// A linked ChatGPT account's model (openai-codex), read from the
	// catalogue: pi runs it on the target's openai credential, the ChatGPT
	// link alone (docs/DECISIONS.md).
	codex := launchTestCodexModel(t)
	codexOnKey := "the automation's runtime `pi` cannot run the model `" + codex + "`: `openai-codex` runs on the credential this session resolves for `openai`, " +
		"which is `api_key`, and `pi` accepts only `oauth` for `openai-codex`"
	// A run never resolves a person's link: on no openai credential at all,
	// openai-codex could only fail inside the sandbox.
	codexUnresolved := "the automation's runtime `pi` cannot run the model `" + codex + "`: it runs `openai-codex` only on a linked account's `openai` credential, " +
		"and an automation's run never uses a person's own link"
	for _, tc := range []struct {
		name string
		// offer is the deployment's; nil offers OpenCode alone.
		offer *agentruntime.Offer
		// pin is the automation's stored runtime.
		pin string
		// credentialKind, when set, is the kind of the openai credential
		// the target repository resolves.
		credentialKind string
		// added, when set, adds the offer's pi default model in Settings,
		// "active" with a probe passed at this binary's pin -- a seam,
		// since a configured default model is always a generated one. One
		// that is not active holds the launch rather than refusing it
		// (modelhold_integration_test.go).
		added string
		// want is the refusal; "" launches the run.
		want domainautomation.LaunchRefusal
		// wantRefusal, when set, is the sentence the refusal is logged
		// with.
		wantRefusal string
	}{
		{name: "unknown", offer: launchTestOffer(t, launchTestPiModel, nil), pin: "nope", want: domainautomation.LaunchRuntimeUnknown},
		{name: "unconfigured", pin: "pi", want: domainautomation.LaunchRuntimeUnconfigured},
		{name: "capability", offer: launchTestOffer(t, launchTestPiModel, noCompaction), pin: "pi", want: domainautomation.LaunchRuntimeCapability},
		{name: "model, an oauth credential pi does not take", offer: launchTestOffer(t, launchTestOpenAIModel, nil), pin: "pi", credentialKind: "oauth", want: domainautomation.LaunchRuntimeModel},
		{name: "control, the same model on an api key", offer: launchTestOffer(t, launchTestOpenAIModel, nil), pin: "pi", credentialKind: "api_key"},
		{name: "model, openai-codex on an openai api key", offer: launchTestOffer(t, codex, nil), pin: "pi", credentialKind: "api_key", want: domainautomation.LaunchRuntimeModel, wantRefusal: codexOnKey},
		{name: "model, openai-codex on no openai credential", offer: launchTestOffer(t, codex, nil), pin: "pi", want: domainautomation.LaunchRuntimeModel, wantRefusal: codexUnresolved},
		{name: "control, openai-codex on an openai oauth credential", offer: launchTestOffer(t, codex, nil), pin: "pi", credentialKind: "oauth"},
		{name: "control, added in Settings and active", offer: launchTestOffer(t, launchTestAddedModel, nil), pin: "pi", added: "active"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixtureOffering(t, tc.offer)
			auto, targets := f.createAutomation(t, fmt.Sprintf("launch check %s %d", tc.name, time.Now().UnixNano()), 1)
			f.pinAutomation(t, auto.ID, tc.pin, pgtype.UUID{})
			if tc.added != "" {
				f.addLaunchTestModel(t, tc.added == "active")
			}
			if tc.credentialKind != "" {
				repo := "acme/repo-0"
				if _, err := f.pool.Exec(ctx, `DELETE FROM provider_credentials WHERE scope = 'repo' AND scope_target_id = $1`, repo); err != nil {
					t.Fatal(err)
				}
				expires := "NULL"
				if tc.credentialKind == "oauth" {
					expires = "now() + interval '1 day'"
				}
				if _, err := f.pool.Exec(ctx, fmt.Sprintf(`INSERT INTO provider_credentials (scope, scope_target_id, provider, kind, value_encrypted, oauth_expires_at)
					VALUES ('repo', $1, 'openai', $2, '\x00'::bytea, %s)`, expires), repo, tc.credentialKind); err != nil {
					t.Fatalf("seed the target's credential: %v", err)
				}
				t.Cleanup(func() {
					_, _ = f.pool.Exec(context.Background(), `DELETE FROM provider_credentials WHERE scope = 'repo' AND scope_target_id = $1`, repo)
				})
			}

			var logs *lockedBuffer
			if tc.wantRefusal != "" {
				logs = captureDefaultLog(t)
			}
			inv, run := f.fireOnce(t, auto, targets)
			if logs != nil {
				if got := logs.refusals(t); !slices.Contains(got, tc.wantRefusal) {
					t.Fatalf("refusals logged %q, want %q", got, tc.wantRefusal)
				}
			}
			if tc.want == "" {
				if run.Status != sqlcgen.AutomationRunStatusStarting || run.FailureReason != nil {
					t.Fatalf("run status %s reason %v, want it launched", run.Status, run.FailureReason)
				}
				if got := f.sessionRuntime(t, run); got != tc.pin {
					t.Fatalf("the run's session runs on %q, want %q", got, tc.pin)
				}
				return
			}
			if run.Status != sqlcgen.AutomationRunStatusFailed || run.SessionID.Valid || run.FailureReason == nil || *run.FailureReason != string(tc.want) {
				t.Fatalf("run status %s session %v reason %v; want failed with no session and reason %s", run.Status, run.SessionID.Valid, run.FailureReason, tc.want)
			}
			var sessions int
			if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM sessions WHERE title = $1`, "Automation: "+auto.Name).Scan(&sessions); err != nil || sessions != 0 {
				t.Fatalf("sessions created for the refused run = %d (%v), want none", sessions, err)
			}
			closed, err := f.invocations.Get(ctx, inv.ID)
			if err != nil {
				t.Fatal(err)
			}
			if closed.Status != sqlcgen.AutomationInvocationStatusFailed {
				t.Fatalf("invocation status %s, want failed", closed.Status)
			}
			after, err := f.automations.Get(ctx, auto.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.ConsecutiveFailures != 1 {
				t.Fatalf("consecutive failures %d, want 1: the refusal counts one strike", after.ConsecutiveFailures)
			}
		})
	}
}

// lockedBuffer is a log destination safe to write from several
// goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// refusals are the "refusal" attributes of every record logged so far.
func (b *lockedBuffer) refusals(t *testing.T) []string {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, line := range bytes.Split(b.buf.Bytes(), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatalf("a log line is not JSON: %q: %v", line, err)
		}
		if refusal, ok := record["refusal"].(string); ok {
			out = append(out, refusal)
		}
	}
	return out
}

// captureDefaultLog sends the default logger, which the fan-out logs a
// refusal through, to a buffer until the test ends. No test of this
// package runs in parallel.
func captureDefaultLog(t *testing.T) *lockedBuffer {
	t.Helper()
	b := &lockedBuffer{}
	orig := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(b, nil)))
	t.Cleanup(func() { slog.SetDefault(orig) })
	return b
}

// launchTestCodexModel is the first model pi's catalogue lists under
// openai-codex, as a turn names it.
func launchTestCodexModel(t *testing.T) string {
	t.Helper()
	for _, p := range modelcatalog.PiCatalog().Providers {
		if p.ID == string(agentruntime.ProviderOpenAICodex) && len(p.Models) > 0 {
			return p.ID + "/" + p.Models[0].ID
		}
	}
	t.Fatal("pi's catalogue lists no openai-codex model")
	return ""
}

// createAutomationOn inserts an automation named name whose one target is
// repo, which nothing makes known (no github_pr_sessions row): a target
// the repository entitlement refuses.
func (f *testFixture) createAutomationOn(t *testing.T, name, repo string) (sqlcgen.Automation, []domainautomation.Target) {
	t.Helper()
	targets := []domainautomation.Target{{Name: repo, URL: "https://github.com/" + repo}}
	reposJSON, err := automation.MarshalTargets(targets)
	if err != nil {
		t.Fatal(err)
	}
	prompt := "do the thing"
	row, err := f.automations.Create(context.Background(), sqlcgen.CreateAutomationParams{
		Name: name, Prompt: &prompt, Repos: reposJSON,
		TriggerType: sqlcgen.AutomationTriggerTypeManual, TriggerConfig: []byte("{}"), EnvVars: []byte("[]"),
	})
	if err != nil {
		t.Fatalf("create automation: %v", err)
	}
	return row, targets
}

// entitlementDenials counts the repository entitlement's denial audit rows
// for repo: what resolving it writes when it refuses the repository.
func (f *testFixture) entitlementDenials(t *testing.T, repo string) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action = 'session.repo_entitlement_denied' AND resource_id = $1`, repo).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestAutomationLaunch_CheckedBeforeTheRepositoryEntitlement: the launch
// check runs before the run's repository entitlement is resolved. On a
// target the entitlement refuses, an automation pinned to a runtime the
// deployment does not offer fails with runtime_unconfigured, and the
// entitlement is never resolved for it (no denial is audited). The
// control, the same target on the default runtime, fails with no reason
// and a denial audited: the entitlement does refuse that target, so its
// absence above is the check coming first.
func TestAutomationLaunch_CheckedBeforeTheRepositoryEntitlement(t *testing.T) {
	f := newFixture(t)
	nonce := time.Now().UnixNano()

	refusedRepo := fmt.Sprintf("acme/unentitled-refused-%d", nonce)
	auto, targets := f.createAutomationOn(t, fmt.Sprint("unentitled, refused runtime ", nonce), refusedRepo)
	f.pinAutomation(t, auto.ID, "pi", pgtype.UUID{})
	_, run := f.fireOnce(t, auto, targets)
	if run.Status != sqlcgen.AutomationRunStatusFailed || run.SessionID.Valid || run.FailureReason == nil || *run.FailureReason != string(domainautomation.LaunchRuntimeUnconfigured) {
		t.Fatalf("run status %s session %v reason %v; want failed with no session and reason runtime_unconfigured", run.Status, run.SessionID.Valid, run.FailureReason)
	}
	if n := f.entitlementDenials(t, refusedRepo); n != 0 {
		t.Fatalf("entitlement denials audited for %s: %d, want none: the launch check refused the run before the entitlement was resolved", refusedRepo, n)
	}

	controlRepo := fmt.Sprintf("acme/unentitled-control-%d", nonce)
	control, controlTargets := f.createAutomationOn(t, fmt.Sprint("unentitled, default runtime ", nonce), controlRepo)
	_, controlRun := f.fireOnce(t, control, controlTargets)
	if controlRun.Status != sqlcgen.AutomationRunStatusFailed || controlRun.SessionID.Valid || controlRun.FailureReason != nil {
		t.Fatalf("control run status %s session %v reason %v; want failed with no session and no reason", controlRun.Status, controlRun.SessionID.Valid, controlRun.FailureReason)
	}
	if n := f.entitlementDenials(t, controlRepo); n != 1 {
		t.Fatalf("entitlement denials audited for the control %s: %d, want 1", controlRepo, n)
	}
}

// failingCredentials is a provider credential lister whose every read
// fails.
type failingCredentials struct{}

func (failingCredentials) ListForResolution(context.Context, []string, *string, *string) ([]sqlcgen.ProviderCredential, error) {
	return nil, errors.New("provider_credentials unreadable")
}

// TestAutomationLaunch_ACredentialReadThatFailsIsNoVerdict: when the
// launch check cannot read the credentials the target resolves, the run
// neither launches nor records a reason it does not know: it fails with
// no session and failure_reason NULL, its invocation fails, and one strike
// is counted, as for any run that could not create its session.
func TestAutomationLaunch_ACredentialReadThatFailsIsNoVerdict(t *testing.T) {
	ctx := context.Background()
	f := newFixtureWith(t, launchTestOffer(t, launchTestOpenAIModel, nil), failingCredentials{})
	auto, targets := f.createAutomation(t, fmt.Sprint("credentials unreadable ", time.Now().UnixNano()), 1)
	f.pinAutomation(t, auto.ID, "pi", pgtype.UUID{})
	inv, run := f.fireOnce(t, auto, targets)
	if run.Status != sqlcgen.AutomationRunStatusFailed || run.SessionID.Valid || run.FailureReason != nil {
		t.Fatalf("run status %s session %v reason %v; want failed with no session and no reason", run.Status, run.SessionID.Valid, run.FailureReason)
	}
	closed, err := f.invocations.Get(ctx, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if closed.Status != sqlcgen.AutomationInvocationStatusFailed {
		t.Fatalf("invocation status %s, want failed", closed.Status)
	}
	after, err := f.automations.Get(ctx, auto.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ConsecutiveFailures != 1 {
		t.Fatalf("consecutive failures %d, want 1", after.ConsecutiveFailures)
	}
}
