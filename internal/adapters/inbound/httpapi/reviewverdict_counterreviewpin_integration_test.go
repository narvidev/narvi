//go:build integration

package httpapi_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/platform"
)

// This file pins technical plan §45.2's verdict copy (docs/DECISIONS.md
// decision 19): a verdict carries what the gen that ran its review was told
// of its counter-reviewer, and a deep review whose counter-review ran
// same_family says so in its posted comment, naming the session's runtime.

// notCrossFamilyLine is the comment's line for a session on OpenCode.
const notCrossFamilyLine = "_The counter-review was not cross-family: this session's runtime `opencode` runs no model of another family with the credentials it resolves._"

// verdictCounterReviewPin is the session's one verdict's record, "NULL"
// for a NULL column.
func verdictCounterReviewPin(ctx context.Context, t *testing.T, rig testRig, sessionID pgtype.UUID) (pin, model string) {
	t.Helper()
	if err := rig.pool.QueryRow(ctx, `SELECT coalesce(counter_review_pin, 'NULL'), coalesce(counter_reviewer_model, 'NULL') FROM review_verdicts WHERE session_id = $1`,
		sessionID).Scan(&pin, &model); err != nil {
		t.Fatalf("read the verdict's counter-review record: %v", err)
	}
	return pin, model
}

// TestVerdict_CounterReviewPinFromThePostingGen: the verdict copies the
// sandbox's record when its gen is the gen that posts, and otherwise
// records nothing -- a stale gen's record never stands for the posting
// gen's -- and the comment's line follows the copied record.
func TestVerdict_CounterReviewPinFromThePostingGen(t *testing.T) {
	for i, tc := range []struct {
		name          string
		postingGen    int32
		recordGen     string // SQL for counter_review_pin_gen
		pin, model    string // SQL literals
		counterReview string
		wantPin       string
		wantModel     string
		wantLine      bool
	}{
		{name: "same_family/own_gen", postingGen: 1, recordGen: "1", pin: "'same_family'", model: "NULL", counterReview: "done", wantPin: "same_family", wantModel: "NULL", wantLine: true},
		{name: "opposed/own_gen", postingGen: 1, recordGen: "1", pin: "'opposed'", model: "'openai/gpt-5.6-fast'", counterReview: "done", wantPin: "opposed", wantModel: "openai/gpt-5.6-fast"},
		{name: "same_family/stale_gen", postingGen: 2, recordGen: "1", pin: "'same_family'", model: "NULL", counterReview: "done", wantPin: "NULL", wantModel: "NULL"},
		{name: "opposed/stale_gen", postingGen: 2, recordGen: "1", pin: "'opposed'", model: "'openai/gpt-5.6-fast'", counterReview: "done", wantPin: "NULL", wantModel: "NULL"},
		{name: "not_recorded", postingGen: 1, recordGen: "NULL", pin: "NULL", model: "NULL", counterReview: "done", wantPin: "NULL", wantModel: "NULL"},
		{name: "same_family/counter_review_skipped", postingGen: 1, recordGen: "1", pin: "'same_family'", model: "NULL", counterReview: "skipped", wantPin: "same_family", wantModel: "NULL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			session := setupReviewSessionWithSandbox(ctx, t, rig, fmt.Sprintf("acme/counter-review-pin-%d", i), int32(90+i))
			if _, err := rig.pool.Exec(ctx, `UPDATE sandboxes SET gen = $2, counter_review_pin = `+tc.pin+`, counter_reviewer_model = `+tc.model+`,
				counter_review_pin_gen = `+tc.recordGen+` WHERE session_id = $1`, session.ID, tc.postingGen); err != nil {
				t.Fatal(err)
			}
			seedProcessingDeepPathTurn(ctx, t, rig, session.ID, "sha-counter-review-pin", tc.postingGen)

			status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", fmt.Sprint(tc.postingGen), testDispatchMessageID, deepPathVerdictRequestJSON(tc.counterReview))
			if status != http.StatusCreated {
				t.Fatalf("status = %d, want %d", status, http.StatusCreated)
			}
			if pin, model := verdictCounterReviewPin(ctx, t, rig, session.ID); pin != tc.wantPin || model != tc.wantModel {
				t.Errorf("the verdict records (%s, %s), want (%s, %s)", pin, model, tc.wantPin, tc.wantModel)
			}
			if body := verdictOutboxBody(ctx, t, rig, session.ID); strings.Contains(body, notCrossFamilyLine) != tc.wantLine {
				t.Errorf("the comment carries the not-cross-family line %v, want %v; body:\n%s", !tc.wantLine, tc.wantLine, body)
			}
		})
	}
}

// TestVerdict_CounterReviewPinOfARemindedReview posts, from gen 2, the
// verdict of a deep review that ran on gen 1: it names the counter-reviewer
// gen 1 was told of, as the reminded turn records it, and the comment's line
// follows it. A reminded turn whose record is not that of the gen it was
// sent to, or that has none, leaves gen 2's.
func TestVerdict_CounterReviewPinOfARemindedReview(t *testing.T) {
	const opposed, sameFamily = "'opposed', 'openai/gpt-5.6-fast'", "'same_family', NULL"
	for i, tc := range []struct {
		name             string
		reviewed, posted string // SQL for pin, model: the reminded turn's, gen 2's
		reviewedGen      string // SQL for the turn's counter_review_gen
		wantPin          string
		wantModel        string
		wantLine         bool
	}{
		{"opposed, then same_family", opposed, sameFamily, "1", "opposed", "openai/gpt-5.6-fast", false},
		{"same_family, then opposed", sameFamily, opposed, "1", "same_family", "NULL", true},
		{"told of none, then same_family", "NULL, NULL", sameFamily, "1", "NULL", "NULL", false},
		{"another gen's record", opposed, sameFamily, "2", "same_family", "NULL", true},
		{"nothing recorded", "NULL, NULL", opposed, "NULL", "opposed", "openai/gpt-5.6-fast", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			session := setupReviewSessionWithSandbox(ctx, t, rig, fmt.Sprintf("acme/reminded-pin-%d", i), int32(2780+i))
			reminded, followUp := seedRemindedReview(ctx, t, rig, session.ID, "sha-reminded-pin", true, true)
			for what, q := range map[string]string{
				"the reminded turn's record": `UPDATE turns SET (counter_review_pin, counter_reviewer_model, counter_review_gen) = (` + tc.reviewed + `, ` + tc.reviewedGen + `) WHERE id = '` + reminded.ID.String() + `'`,
				"the follow-up's gen":        `UPDATE turns SET dispatched_sandbox_gen = 2 WHERE id = '` + followUp.ID.String() + `'`,
				"gen 2's record":             `UPDATE sandboxes SET (gen, counter_review_pin, counter_reviewer_model, counter_review_pin_gen) = (2, ` + tc.posted + `, 2) WHERE session_id = '` + session.ID.String() + `'`,
			} {
				if _, err := rig.pool.Exec(ctx, q); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
			}

			status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "2", followUpMessageID, deepPathVerdictRequestJSON("done"))
			if status != http.StatusCreated {
				t.Fatalf("status = %d, want %d", status, http.StatusCreated)
			}
			if pin, model := verdictCounterReviewPin(ctx, t, rig, session.ID); pin != tc.wantPin || model != tc.wantModel {
				t.Errorf("the verdict records (%s, %s), want (%s, %s)", pin, model, tc.wantPin, tc.wantModel)
			}
			if body := verdictOutboxBody(ctx, t, rig, session.ID); strings.Contains(body, notCrossFamilyLine) != tc.wantLine {
				t.Errorf("the comment carries the not-cross-family line %v, want %v", !tc.wantLine, tc.wantLine)
			}
		})
	}
}

// specCapturingProvider is a sandbox provider whose CreateSandbox records
// the spec it is given and succeeds; created is closed on the first call.
type specCapturingProvider struct {
	*fakeSnapshotProvider
	once    sync.Once
	created chan struct{}
	mu      sync.Mutex
	spec    ports.CreateSpec
}

func (p *specCapturingProvider) CreateSandbox(_ context.Context, spec ports.CreateSpec) (ports.SandboxRef, error) {
	p.mu.Lock()
	p.spec = spec
	p.mu.Unlock()
	p.once.Do(func() { close(p.created) })
	return ports.SandboxRef{ProviderID: "counter-review-pin-" + spec.SessionConfig.SessionId}, nil
}

func (p *specCapturingProvider) lastSpec() ports.CreateSpec {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.spec
}

// TestCounterReviewPin_SpawnToVerdictToComment pins the wiring end to end,
// through the production paths: the session actor spawns a review
// session's gen and records what its SESSION_CONFIG says of the
// counter-reviewer; a verdict that gen posts, with the token and gen the
// spawn minted, through PostReviewVerdict, carries the record into
// review_verdicts and, when no model of another family was runnable, into
// the posted comment.
func TestCounterReviewPin_SpawnToVerdictToComment(t *testing.T) {
	for i, tc := range []struct {
		name      string
		openAIKey bool
		wantPin   string
		wantModel string
		wantLine  bool
	}{
		{name: "same_family", wantPin: "same_family", wantModel: "NULL", wantLine: true},
		{name: "opposed", openAIKey: true, wantPin: "opposed", wantModel: "openai/gpt-5.6-fast"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			repoFullName := fmt.Sprintf("acme/counter-review-e2e-%d", i)
			prNumber := int32(120 + i)

			// A Narvi-authored pull request: its build session's model is
			// the authoring model, and the review session reviews it.
			authoringModel := "anthropic/claude-opus-4-5"
			authoring, err := rig.sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb, BuildModelID: &authoringModel})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rig.artifacts.Create(ctx, sqlcgen.CreateArtifactParams{
				SessionID: authoring.ID, Type: sqlcgen.ArtifactTypePr, Url: fmt.Sprintf("https://github.com/%s/pull/%d", repoFullName, prNumber), Metadata: []byte("{}"),
			}); err != nil {
				t.Fatal(err)
			}
			owner, _ := rig.createAuthenticatedUser(ctx, t)
			session := rig.createOwnedGitHubReviewSession(ctx, t, owner.ID, repoFullName, prNumber)
			if tc.openAIKey {
				if _, err := rig.providerCredentials.Create(ctx, sqlcgen.ProviderCredentialScopeGlobal, nil, sqlcgen.ProviderCredentialProviderOpenai, []byte("test-ciphertext-not-real")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusPending}); err != nil {
				t.Fatal(err)
			}

			provider := &specCapturingProvider{fakeSnapshotProvider: &fakeSnapshotProvider{}, created: make(chan struct{})}
			registry, err := sessionactor.NewRegistry(ctx, rig.pool, platform.DefaultTimeouts(), nil, nil, provider, "http://localhost:8080", nil, nil, "", nil, false)
			if err != nil {
				t.Fatalf("NewRegistry: %v", err)
			}
			t.Cleanup(func() { _ = registry.Shutdown() })
			actor, err := registry.GetOrSpawn(ctx, session.ID)
			if err != nil {
				t.Fatalf("GetOrSpawn: %v", err)
			}
			if err := actor.Send(ctx, sessionactor.EnsureDispatched{}); err != nil {
				t.Fatalf("Send(EnsureDispatched{}): %v", err)
			}
			select {
			case <-provider.created:
			case <-time.After(10 * time.Second):
				t.Fatal("the session actor never spawned the review session's sandbox")
			}
			spec := provider.lastSpec()
			sent := "NULL"
			if spec.SessionConfig.ReviewCounterReviewerModel != nil {
				sent = *spec.SessionConfig.ReviewCounterReviewerModel
			}
			if sent != tc.wantModel {
				t.Fatalf("the spawned gen's SESSION_CONFIG names %s, want %s", sent, tc.wantModel)
			}

			gen := int32(spec.Gen)
			seedProcessingDeepPathTurn(ctx, t, rig, session.ID, "sha-counter-review-e2e", gen)
			status, _ := postReviewVerdict(t, rig, session.ID.String(), spec.SessionConfig.SandboxToken, fmt.Sprint(gen), testDispatchMessageID, deepPathVerdictRequestJSON("done"))
			if status != http.StatusCreated {
				t.Fatalf("status = %d, want %d", status, http.StatusCreated)
			}
			if pin, model := verdictCounterReviewPin(ctx, t, rig, session.ID); pin != tc.wantPin || model != tc.wantModel {
				t.Errorf("the verdict records (%s, %s), want (%s, %s)", pin, model, tc.wantPin, tc.wantModel)
			}
			if body := verdictOutboxBody(ctx, t, rig, session.ID); strings.Contains(body, notCrossFamilyLine) != tc.wantLine {
				t.Errorf("the comment carries the not-cross-family line %v, want %v; body:\n%s", !tc.wantLine, tc.wantLine, body)
			}
		})
	}
}
