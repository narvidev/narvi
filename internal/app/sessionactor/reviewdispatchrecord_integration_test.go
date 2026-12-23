//go:build integration

package sessionactor

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/review"
)

// TestReviewDispatchRecord sends a deep review attempt through the
// production dispatch, for the first time or again to a later gen, and pins
// what its turn records (technical plan §26.4): what the gen it goes to was
// told of its counter-reviewer, exactly what the verdict that gen posts
// would record, never what another gen was told; what its prompt asked of a
// verdict, over whatever an earlier dispatch recorded; and nothing outside a
// pull request's review session, a GitHub session with no claim included.
func TestReviewDispatchRecord(t *testing.T) {
	const opposing = "openai/gpt-5.6-fast"
	prompt := review.RenderTurnPrompt("Review this pull request.", review.PreFetchedContext{Diff: "+x\n", DeepPath: true})
	for i, tc := range []struct {
		name string
		// resend sends a turn already dispatched to gen 1, where the
		// counter-reviewer was opposed and other facts were recorded, to
		// the live gen 2.
		resend   bool
		source   sqlcgen.SessionSpawnSource
		noClaim  bool
		followUp bool   // a mention's turn, no review attempt
		pin      string // SQL for the live gen's record: pin, model, gen
		noPrompt bool
		want     string // pin|model|gen
	}{
		{name: "first/opposed", source: sqlcgen.SessionSpawnSourceGithub, pin: "'opposed', '" + opposing + "', gen", want: "opposed|" + opposing + "|1"},
		{name: "first/same_family", source: sqlcgen.SessionSpawnSourceGithub, pin: "'same_family', NULL, gen", want: "same_family|NULL|1"},
		{name: "first/told of none", source: sqlcgen.SessionSpawnSourceGithub, pin: "NULL, NULL, gen", want: "NULL|NULL|1"},
		{name: "first/another gen's record", source: sqlcgen.SessionSpawnSourceGithub, pin: "'opposed', '" + opposing + "', gen - 1", want: "NULL|NULL|NULL"},
		{name: "first/nothing recorded", source: sqlcgen.SessionSpawnSourceGithub, pin: "NULL, NULL, NULL", want: "NULL|NULL|NULL"},
		{name: "first/no prompt", source: sqlcgen.SessionSpawnSourceGithub, pin: "'same_family', NULL, gen", noPrompt: true, want: "same_family|NULL|1"},
		{name: "first/a follow-up mention", source: sqlcgen.SessionSpawnSourceGithub, followUp: true, pin: "'same_family', NULL, gen", want: "same_family|NULL|1"},
		{name: "first/a GitHub session no pull request claims", source: sqlcgen.SessionSpawnSourceGithub, noClaim: true, pin: "'opposed', '" + opposing + "', gen", want: "NULL|NULL|NULL"},
		{name: "first/not a review session", source: sqlcgen.SessionSpawnSourceWeb, pin: "'opposed', '" + opposing + "', gen", want: "NULL|NULL|NULL"},
		{name: "again/same_family", resend: true, source: sqlcgen.SessionSpawnSourceGithub, pin: "'same_family', NULL, gen", want: "same_family|NULL|2"},
		{name: "again/the first gen's record", resend: true, source: sqlcgen.SessionSpawnSourceGithub, pin: "'opposed', '" + opposing + "', gen - 1", want: "NULL|NULL|NULL"},
		{name: "again/no prompt", resend: true, source: sqlcgen.SessionSpawnSourceGithub, pin: "NULL, NULL, gen", noPrompt: true, want: "NULL|NULL|2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			sessionID := createTestSessionWithSpawnSource(ctx, t, pool, tc.source)
			isReview := tc.source == sqlcgen.SessionSpawnSourceGithub && !tc.noClaim
			if isReview {
				claims, repo := narvipg.NewGitHubPRSessionStore(pool), fmt.Sprintf("acme/dispatch-record-%d", i)
				if err := claims.EnsureRow(ctx, repo, 7); err != nil {
					t.Fatal(err)
				}
				if err := claims.SetSessionID(ctx, repo, 7, sessionID); err != nil {
					t.Fatal(err)
				}
			}
			turns := narvipg.NewTurnStore(pool)
			params := sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusPending, Prompt: &prompt}
			if tc.noPrompt {
				params.Prompt = nil
			}
			if isReview && !tc.followUp {
				head, depth := "cafef00dcafef00dcafef00dcafef00dcafef00d", "deep"
				params.IsReviewAttempt, params.ReviewHeadSha, params.ReviewDepth = true, &head, &depth
			}
			created, err := turns.Create(ctx, params)
			if err != nil {
				t.Fatal(err)
			}
			seedReadySandbox(ctx, t, pool, sessionID)
			gen := int32(1)
			if tc.resend {
				gen = 2
				if _, err := pool.Exec(ctx, `UPDATE turns SET status = 'processing', dispatched_sandbox_gen = 1, counter_review_pin = 'opposed',
					counter_reviewer_model = $2, counter_review_gen = 1, review_prompt_facts = '{"severityRubric": 1}' WHERE id = $1`, created.ID, opposing); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `UPDATE sandboxes SET gen = 2 WHERE session_id = $1`, sessionID); err != nil {
					t.Fatal(err)
				}
				markRepoHooksCapable(ctx, t, pool, sessionID)
			}
			if _, err := pool.Exec(ctx, `UPDATE sandboxes SET (counter_review_pin, counter_reviewer_model, counter_review_pin_gen) = (`+tc.pin+`) WHERE session_id = $1`, sessionID); err != nil {
				t.Fatal(err)
			}

			commander := &fakeSendCommander{}
			r := newDispatchTestRegistry(t, ctx, pool, nil, commander)
			t.Cleanup(func() { _ = r.Shutdown() })
			a, err := r.GetOrSpawn(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			sendEnsureDispatched(ctx, t, a)
			waitUntil(t, 5*time.Second, func() bool { return commander.callCount() == 1 })

			got, err := turns.Get(ctx, created.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.DispatchedSandboxGen == nil || *got.DispatchedSandboxGen != gen {
				t.Fatalf("sent to gen %v, want %d", got.DispatchedSandboxGen, gen)
			}
			recordGen := "NULL"
			if got.CounterReviewGen != nil {
				recordGen = fmt.Sprint(*got.CounterReviewGen)
			}
			if record := orNULL(got.CounterReviewPin) + "|" + orNULL(got.CounterReviewerModel) + "|" + recordGen; record != tc.want {
				t.Errorf("the turn records %s, want %s", record, tc.want)
			}
			if !isReview || tc.noPrompt {
				if got.ReviewPromptFacts != nil {
					t.Errorf("the turn records facts %s, want none", got.ReviewPromptFacts)
				}
			} else {
				var facts review.PromptFacts
				if err := json.Unmarshal(got.ReviewPromptFacts, &facts); err != nil || facts != review.ReadPromptFacts(prompt) || facts.SeverityRubric == 0 {
					t.Errorf("the turn records facts %s (%v), want its prompt's, %+v", got.ReviewPromptFacts, err, review.ReadPromptFacts(prompt))
				}
			}
			if isReview {
				sandbox, err := narvipg.NewSandboxStore(pool).Get(ctx, sessionID)
				if err != nil {
					t.Fatal(err)
				}
				verdict := appreviewverdict.CounterReviewRecordForGen(sandbox, gen)
				if string(verdict.Pin) != stringOrEmpty(got.CounterReviewPin) || verdict.Model != stringOrEmpty(got.CounterReviewerModel) {
					t.Errorf("the turn records (%s, %s), the verdict of its gen would record (%s, %s)", orNULL(got.CounterReviewPin), orNULL(got.CounterReviewerModel), verdict.Pin, verdict.Model)
				}
			}
		})
	}
}

// orNULL is a nullable column's text, "NULL" for NULL.
func orNULL(s *string) string {
	if s == nil {
		return "NULL"
	}
	return *s
}
