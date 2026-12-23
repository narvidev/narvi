//go:build integration

package sessionactor

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/reviewattempt"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/platform"
)

const (
	bundleHead  = "cafef00dcafef00dcafef00dcafef00dcafef00d"
	bundleBase  = "beefbeefbeefbeefbeefbeefbeefbeefbeefbeef"
	bundleModel = "anthropic/claude-opus-4-5"
	// bundlePiModel is the deployment's default for pi.
	bundlePiModel = "openai/gpt-5.6"
)

// offerWithPi is a deployment that offers pi too, on defaultModel.
func offerWithPi(t *testing.T, defaultModel string) agentruntime.Offer {
	t.Helper()
	offered := map[agentruntime.Name]agentruntime.Offered{}
	for name, model := range map[agentruntime.Name]string{agentruntime.OpenCode: "", agentruntime.Pi: defaultModel} {
		have, ok := agentruntime.Declared(name)
		if !ok {
			t.Fatalf("no capabilities declared for %s", name)
		}
		offered[name] = agentruntime.Offered{Capabilities: have, DefaultModel: model}
	}
	offer, err := agentruntime.NewOffer(agentruntime.OpenCode, offered)
	if err != nil {
		t.Fatal(err)
	}
	return offer
}

// bundleRow reads a turn's stored bundle, nil for no row.
func bundleRow(ctx context.Context, t *testing.T, pool *pgxpool.Pool, turnID pgtype.UUID) *sqlcgen.ReviewAttemptBundle {
	t.Helper()
	var row sqlcgen.ReviewAttemptBundle
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
		row, err = narvipg.NewReviewAttemptBundleStore(tx).Get(ctx, turnID)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the turn's bundle: %v", err)
	}
	return &row
}

// assertStoredBundle fails unless attempt, a lane's turn, records a whole
// review and has a bundle that renders the very text the turn stores, and
// returns it.
func assertStoredBundle(ctx context.Context, t *testing.T, pool *pgxpool.Pool, attempt sqlcgen.Turn) restdtos.ReviewEngineBundle {
	t.Helper()
	if stringOrEmpty(attempt.ReviewMode) != string(turn.ReviewModeWhole) {
		t.Errorf("the attempt records the mode %q, want whole", stringOrEmpty(attempt.ReviewMode))
	}
	row := bundleRow(ctx, t, pool, attempt.ID)
	if row == nil || row.Refused != nil {
		t.Fatalf("the attempt's bundle row is %+v, want a bundle", row)
	}
	text, err := reviewattempt.StoredText(*row)
	if err != nil || attempt.Prompt == nil || text != *attempt.Prompt {
		t.Fatalf("the stored bundle does not render the turn's text (%v)", err)
	}
	var b restdtos.ReviewEngineBundle
	if err := json.Unmarshal(row.Bundle, &b); err != nil {
		t.Fatal(err)
	}
	return b
}

// TestReviewBundle_StoredByTheActorsLanes pins that the automatic re-review
// and the re-run of a request owed to a person store their attempt's bundle
// with its turn, each naming what asked for it: a deep review on the model
// its depth names, and a light one, which names none, on the deployment's
// default for pi.
func TestReviewBundle_StoredByTheActorsLanes(t *testing.T) {
	for _, depth := range []string{"deep", "light"} {
		t.Run(depth, func(t *testing.T) { storedByTheActorsLanes(t, depth) })
	}
}

func storedByTheActorsLanes(t *testing.T, depth string) {
	// Five files changed and one in the diff: an input not read whole, which
	// routes the review deep.
	files, wantModel := 5, bundleModel
	if depth == "light" {
		files, wantModel = 1, bundlePiModel
	}
	host := func(head string) *fakeReviewDiffFetcher {
		return &fakeReviewDiffFetcher{nextHeadSHA: head, nextBaseRef: "main", nextDiff: oneLineReadableDiff, nextChangedFiles: files, branchSHA: bundleBase}
	}
	t.Run("automatic", func(t *testing.T) {
		ctx := context.Background()
		pool := newTestPool(t)
		f := newAutoRetriggerFixture(ctx, t, pool)
		if _, err := f.repoSettings.UpsertAutoRetriggerReviewToggle(ctx, f.repoFullName, true); err != nil {
			t.Fatal(err)
		}
		f.setPendingHeadSHA(ctx, t, bundleHead)
		f.armDebounceTimer(ctx, t)
		r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "", nil, nil, "", nil, false, RegistryOptions{
			ReviewDiffFetcher: host(bundleHead), GitHubOutbound: platform.MustNewGitHubOutboundConfig("test-token"), ReviewModelDeep: bundleModel, RuntimeOffer: offerWithPi(t, bundlePiModel),
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = r.Shutdown() })
		fireDebounceTimer(ctx, t, r, f)
		turns, err := f.turns.ListForSession(ctx, f.sessionID)
		if err != nil || len(turns) != 1 {
			t.Fatalf("%d turns (%v), want the re-review", len(turns), err)
		}
		if b := assertStoredBundle(ctx, t, pool, turns[0]); b.Head != bundleHead || string(b.Request.Trigger) != turn.RequestTriggerAuto || b.Models.Primary.Model != wantModel {
			t.Errorf("the bundle is of %s, asked by %s, on %s", b.Head, b.Request.Trigger, b.Models.Primary.Model)
		}
	})
	t.Run("owed", func(t *testing.T) {
		ctx := context.Background()
		pool := newTestPool(t)
		f := newContextFixture(ctx, t, pool, "acme/owed-bundle", 711)
		// The review lane's step wraps the request, twice, and mandates an
		// outcome, so the re-run's text is more than its attempt's.
		if _, err := pool.Exec(ctx, `WITH d AS (INSERT INTO workflow_definitions (lane, name, is_built_in, version) VALUES ('review', 'owed-bundle', false, 1) RETURNING id),
			s AS (INSERT INTO workflow_step_definitions (workflow_definition_id, step_order, kind, prompt_template, requires_outcome) SELECT id, 1, 'agent', 'First: {{prompt}} Again: {{prompt}}', true FROM d)
			INSERT INTO workflow_bindings (lane, repo_full_name, workflow_definition_id, definition_version) SELECT 'review', $1, id, 1 FROM d`, f.repoFullName); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE sessions SET intent_decision = '{"target":"review"}', repos = jsonb_build_array(jsonb_build_object('name', 'owed-bundle', 'url', 'https://github.com/' || $2 || '.git', 'branch', NULL)) WHERE id = $1`, f.sessionID, f.repoFullName); err != nil {
			t.Fatal(err)
		}
		seedRunningTurn(ctx, t, f)
		moved := seedPersonsAttempt(ctx, t, f, turn.RequestTriggerLabel, createRequester(ctx, t, pool, "bundle"), 0)
		reader := movedReader(f)
		reader.pr.HeadSHA = bundleHead // ctxMovedHead is no commit id, which a bundle names
		rig := newOwedRig(ctx, t, pool, f.sessionID, reader, &fakeReviewRequestAuthorizer{allowed: true}, func(o *RegistryOptions) {
			o.ReviewDiffFetcher, o.ReviewModelDeep, o.RuntimeOffer = host(bundleHead), bundleModel, offerWithPi(t, bundlePiModel)
		})
		endRunningTurn(ctx, t, f, rig)
		waitForAttempt(ctx, t, f, moved.ID)
		pumpUntilOwedServed(ctx, t, rig, f)
		turns, err := f.turns.ListForSession(ctx, f.sessionID)
		if err != nil {
			t.Fatal(err)
		}
		turns = slices.DeleteFunc(turns, func(tr sqlcgen.Turn) bool { return tr.ReviewHeadSha == nil || *tr.ReviewHeadSha != bundleHead })
		if len(turns) != 1 {
			t.Fatalf("%d re-runs, want 1", len(turns))
		}
		if b := assertStoredBundle(ctx, t, pool, turns[0]); b.Head != bundleHead || string(b.Request.Trigger) != turn.RequestTriggerLabel || b.Models.Primary.Model != wantModel {
			t.Errorf("the bundle is of %s, asked by %s, on %s", b.Head, b.Request.Trigger, b.Models.Primary.Model)
		}
		if !strings.HasPrefix(*turns[0].Prompt, "First: ") || strings.Count(*turns[0].Prompt, oneLineReadableDiff) != 2 {
			t.Error("the re-run's text is not its workflow step's")
		}
	})
}

// composed is a review attempt of acme/bundle#7 at bundleHead, routed depth,
// its pull request written by authoring.
func composed(depth, authoring string) reviewattempt.Attempt {
	a := reviewattempt.Composer{Timeouts: platform.DefaultTimeouts()}.Compose(context.Background(), slog.New(slog.DiscardHandler), reviewattempt.Request{
		RepoFullName: "acme/bundle", PRNumber: 7, Trigger: turn.RequestTriggerAuto, Text: "Review this pull request.",
		PullRequest: reviewattempt.PullRequest{Read: true,
			Context:     review.PreFetchedContext{HeadSHA: bundleHead, BaseRef: "main", BaseSHA: bundleBase, Title: "t", Diff: oneLineReadableDiff, InputRead: review.InputReadComplete},
			Conventions: reviewattempt.Conventions{Branch: "main", SHA: bundleBase, Files: []reviewattempt.ConventionsFile{{Path: "AGENTS.md", BlobSHA: bundleHead, Content: "Be brief.\n"}}}},
	})
	a.Depth, a.AuthoringModel, a.Context.DeepPath = depth, authoring, depth == "deep"
	a, _ = a.Bound() // the prompt of that depth
	return a
}

// countedBundles is what review_bundle_total has counted so far of outcome,
// for reason.
func countedBundles(ctx context.Context, t *testing.T, outcome, reason string) (n int64) {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := otelReader.Collect(ctx, &rm); err != nil {
		t.Fatal(err)
	}
	want := attribute.NewSet(attribute.String("outcome", outcome), attribute.String("reason", reason))
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok || m.Name != "review_bundle_total" {
				continue
			}
			for _, point := range sum.DataPoints {
				if point.Attributes.Equals(&want) {
					n += point.Value
				}
			}
		}
	}
	return n
}

// TestReviewBundle_Models pins what the models of a stored bundle are, and
// why an attempt has none: the primary is the turn's own, or the deployment's
// default for pi; the counter-reviewer is chosen for this attempt, on the
// deep path alone, among what the session's credentials run -- never the
// requester's personal link, though the claim does not name the session yet.
// The effort is the turn's own, what was cut is kept beside either outcome,
// and each outcome counts once.
func TestReviewBundle_Models(t *testing.T) {
	none := ""
	cutShort := func(a *reviewattempt.Attempt) {
		a.Request.Text = strings.Repeat("Review this. ", 30_000)
		*a, a.Cuts = a.Bound()
	}
	for _, tc := range []struct {
		name            string
		light, noPi     bool
		authoring       string
		credentials     string // provider:scope, space-separated
		turnModel       string
		unreadable      bool // the credentials' table cannot be read
		change          func(*reviewattempt.Attempt)
		refused         string
		primary         string
		counter         string // pin, "" for none
		counterProvider string
	}{
		{name: "opposed", authoring: "openai/gpt-5.6", credentials: "anthropic:global openai:global", turnModel: bundleModel, primary: bundleModel, counter: "opposed", counterProvider: "anthropic/"},
		{name: "same family", authoring: "openai/gpt-5.6", credentials: "openai:global", turnModel: "openai/gpt-5.6", primary: "openai/gpt-5.6", counter: "same_family", counterProvider: "openai/gpt-5.6"},
		{name: "the requester's link is not the session's", authoring: "anthropic/claude-opus-4-5", credentials: "anthropic:global openai:user", turnModel: bundleModel, primary: bundleModel, counter: "same_family", counterProvider: bundleModel},
		{name: "no known model wrote it", credentials: "anthropic:global", turnModel: bundleModel, primary: bundleModel},
		{name: "light", light: true, authoring: "openai/gpt-5.6", credentials: "anthropic:global", turnModel: bundleModel, primary: bundleModel},
		{name: "credentials unreadable", authoring: "openai/gpt-5.6", credentials: "anthropic:global", turnModel: bundleModel, unreadable: true, primary: bundleModel},
		{name: "the deployment's model", light: true, primary: "openai/gpt-5.6"},
		{name: "an attempt cut short", light: true, turnModel: bundleModel, change: cutShort, primary: bundleModel},
		{name: "an attempt cut short, refused", light: true, noPi: true, change: cutShort, refused: "model_unknown"},
		{name: "no model named", light: true, noPi: true, refused: "model_unknown"},
		{name: "no head", turnModel: bundleModel, change: func(a *reviewattempt.Attempt) { a.Context.HeadSHA = none }, refused: "no_head"},
		{name: "conventions unreadable", turnModel: bundleModel, change: func(a *reviewattempt.Attempt) { a.Request.ConventionsErr = errors.New("502") }, refused: "conventions_unreadable"},
		{name: "invalid", turnModel: bundleModel, change: func(a *reviewattempt.Attempt) { a.Context.HeadSHA = "not-a-commit" }, refused: "invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			requester := createRequester(ctx, t, pool, "models")
			session, err := narvipg.NewSessionStore(pool).Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub, CreatedBy: requester, Repos: []byte(`[{"name":"bundle","url":"https://github.com/acme/bundle.git","branch":null}]`)})
			if err != nil {
				t.Fatal(err)
			}
			for _, credential := range strings.Fields(tc.credentials) {
				provider, scope, _ := strings.Cut(credential, ":")
				var target *string
				if scope == "user" {
					id := requester.String()
					target = &id
				}
				if _, err := narvipg.NewProviderCredentialStore(pool).Create(ctx, sqlcgen.ProviderCredentialScope(scope), target, sqlcgen.ProviderCredentialProvider(provider), []byte("ciphertext")); err != nil {
					t.Fatal(err)
				}
			}
			offer := offerWithPi(t, bundlePiModel)
			if tc.noPi {
				offer = narvipg.NewSessionStore(pool).RuntimeOffer()
			}
			depth := "deep"
			if tc.light {
				depth = "light"
			}
			attempt := composed(depth, tc.authoring)
			if tc.change != nil {
				tc.change(&attempt)
			}
			params := sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusPending, Prompt: &attempt.Prompt, IsReviewAttempt: true, ReviewMode: strPtr(string(turn.ReviewModeWhole))}
			if tc.turnModel != "" {
				params.ModelID = &tc.turnModel
			}
			var effort *string
			if !tc.light {
				high := "high"
				effort = &high
			}
			params.Effort = effort
			outcome, reason := "stored", "none"
			if tc.refused != "" {
				outcome, reason = "refused", tc.refused
			}
			before := countedBundles(ctx, t, outcome, reason)
			slot := reviewattempt.NewSlot()
			var created sqlcgen.Turn
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				// The claim, as the webhook has it here: it names no session.
				if err := narvipg.NewGitHubPRSessionStore(tx).EnsureRow(ctx, "acme/bundle", 7); err != nil {
					return err
				}
				if tc.unreadable {
					if _, err := tx.Exec(ctx, `ALTER TABLE provider_credentials RENAME TO provider_credentials_away`); err != nil {
						return err
					}
				}
				if created, err = narvipg.NewTurnStore(pool).WithTx(tx).Create(ctx, params); err != nil {
					return err
				}
				if err := attempt.Store(ctx, tx, offer, session, created, slot.Envelope(string(slot))); err != nil {
					return err
				}
				if tc.unreadable {
					_, err = tx.Exec(ctx, `ALTER TABLE provider_credentials_away RENAME TO provider_credentials`)
				}
				return err
			}); err != nil {
				t.Fatalf("store the attempt: %v", err)
			}
			if got := countedBundles(ctx, t, outcome, reason) - before; got != 1 {
				t.Errorf("review_bundle_total{%s, %s} counts %d more, want 1", outcome, reason, got)
			}
			row := bundleRow(ctx, t, pool, created.ID)
			var cuts reviewattempt.Cuts
			if row != nil && row.Cuts != nil {
				if err := json.Unmarshal(row.Cuts, &cuts); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(cuts, attempt.Cuts) {
				t.Errorf("the row records %+v as cut, want %+v", cuts, attempt.Cuts)
			}
			if tc.refused != "" {
				if row == nil || row.Refused == nil || *row.Refused != tc.refused || row.Bundle != nil || row.Envelope != nil || row.Sha256 != nil {
					t.Fatalf("the attempt's row is %+v, want it refused as %s", row, tc.refused)
				}
				return
			}
			b := assertStoredBundle(ctx, t, pool, created)
			if b.Models.Primary.Model != tc.primary {
				t.Errorf("the primary model is %s, want %s", b.Models.Primary.Model, tc.primary)
			}
			if got := b.Models.Primary.Effort; (got == nil) != (effort == nil) || (got != nil && *got != *effort) {
				t.Errorf("the primary's effort is %v, want the turn's, %v", got, effort)
			}
			switch c := b.Models.CounterReviewer; {
			case tc.counter == "" && c != nil:
				t.Errorf("the counter-reviewer is %+v, want none", *c)
			case tc.counter != "" && (c == nil || string(c.Pin) != tc.counter || !strings.HasPrefix(c.Model, tc.counterProvider)):
				t.Errorf("the counter-reviewer is %+v, want %s, %s", c, tc.counterProvider, tc.counter)
			}
			if len(b.Conventions.Files) != 1 || b.Conventions.Files[0].Content != "Be brief.\n" {
				t.Errorf("the bundle's conventions are %+v", b.Conventions)
			}
		})
	}
}

// TestReviewBundle_IsWhatIsSent sends a review attempt whose stored text no
// longer says what its bundle does, for the first time, again to a later gen
// and again to the same one after a reconnect: each time the text sent is the
// bundle's, in its envelope, and what the turn records of its prompt is read
// off that text. A turn with no usable bundle is sent the text it stores.
func TestReviewBundle_IsWhatIsSent(t *testing.T) {
	const stored = "the text the turn stores"
	for _, tc := range []struct {
		name   string
		resend bool   // already sent to gen 1, now again to gen 2
		sql    string // on the turn's row, $1
		want   string // "" for the bundle's
	}{
		{name: "first"},
		{name: "again", resend: true},
		{name: "altered", sql: `UPDATE review_attempt_bundles SET bundle = bundle || ' ' WHERE turn_id = $1`, want: stored},
		{name: "undecodable", sql: `UPDATE review_attempt_bundles SET bundle = '{}', sha256 = encode(sha256('{}'), 'hex') WHERE turn_id = $1`, want: stored},
		{name: "refused", sql: `UPDATE review_attempt_bundles SET refused = 'model_unknown', envelope = NULL, bundle = NULL, sha256 = NULL WHERE turn_id = $1`, want: stored},
		{name: "an earlier binary's turn", sql: `DELETE FROM review_attempt_bundles WHERE turn_id = $1`, want: stored},
		{name: "no review attempt", sql: `UPDATE turns SET is_review_attempt = false WHERE id = $1`, want: stored},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newReceiptRig(ctx, t, receiptRigOptions{noTurn: true})
			attempt := composed("light", "")
			slot, model, text := reviewattempt.NewSlot(), bundleModel, stored
			if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
				claims := narvipg.NewGitHubPRSessionStore(tx)
				if err := claims.EnsureRow(ctx, "acme/bundle", 7); err != nil {
					return err
				}
				if err := claims.SetSessionID(ctx, "acme/bundle", 7, rig.sessionID); err != nil {
					return err
				}
				created, err := rig.turns.WithTx(tx).Create(ctx, sqlcgen.CreateTurnParams{SessionID: rig.sessionID, Status: sqlcgen.TurnStatusPending, Prompt: &text, ModelID: &model, IsReviewAttempt: true})
				if err != nil {
					return err
				}
				rig.turnID = created.ID
				return attempt.Store(ctx, tx, offerWithPi(t, ""), sqlcgen.Session{}, created, slot.Envelope("Before. "+string(slot)+" After."))
			}); err != nil {
				t.Fatal(err)
			}
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := rig.pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`UPDATE sessions SET spawn_source = 'github' WHERE id = $1`, rig.sessionID)
			if tc.sql != "" {
				exec(tc.sql, rig.turnID)
			}
			gen := 1
			if tc.resend {
				gen = 2
				exec(`UPDATE turns SET status = 'processing', dispatched_at = now(), dispatched_sandbox_gen = 1 WHERE id = $1`, rig.turnID)
				exec(`UPDATE sandboxes SET gen = 2 WHERE session_id = $1`, rig.sessionID)
			}
			markRepoHooksCapable(ctx, t, rig.pool, rig.sessionID)
			want := tc.want
			if want == "" {
				want = "Before. " + attempt.Prompt + " After."
			}

			sendAndSettle(ctx, t, rig.actor, receiptReady(gen, true), gen)
			waitUntil(t, 5*time.Second, func() bool { return len(rig.commander.prompts(t)) == 1 })
			// No receipt came: a reconnect has the prompt sent again.
			sendAndSettle(ctx, t, rig.actor, receiptReady(gen, true), gen)
			sent := rig.commander.prompts(t)
			if len(sent) != 2 {
				t.Fatalf("%d prompts sent, want the dispatch and its re-send", len(sent))
			}
			for i, p := range sent {
				if p.Text != want {
					t.Errorf("prompt %d sends %d bytes starting %.40q, want %d starting %.40q", i, len(p.Text), p.Text, len(want), want)
				}
			}
			asked := review.ReadPromptFacts(want)
			asked.FromBundle = tc.want == ""
			var facts review.PromptFacts
			if err := json.Unmarshal(rig.turn(ctx, t).ReviewPromptFacts, &facts); err != nil || facts != asked {
				t.Errorf("the turn records %+v (%v), want what the text sent asks, %+v", facts, err, asked)
			}
		})
	}
}
