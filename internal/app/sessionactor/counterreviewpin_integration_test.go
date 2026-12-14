//go:build integration

package sessionactor

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/credentialscope"
	"github.com/narvidev/narvi/internal/app/ports"
)

// This file pins technical plan §45.2's record (docs/DECISIONS.md decision
// 19) through the production dispatch path: the gen a review session's
// spawn or restore configures records, in the transaction that creates
// it, what its SESSION_CONFIG told it of its counter-reviewer -- the pin's
// outcome, the model, and the gen -- and a resume, which delivers no
// SESSION_CONFIG, carries the record of the gen it resumes.

// counterReviewPinRow is a sandbox's counter-review record, "NULL" for a
// NULL column.
type counterReviewPinRow struct {
	gen    int32
	pin    string
	model  string
	pinGen string
}

func readCounterReviewPinRow(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) counterReviewPinRow {
	t.Helper()
	var row counterReviewPinRow
	if err := pool.QueryRow(ctx, `SELECT gen, coalesce(counter_review_pin, 'NULL'), coalesce(counter_reviewer_model, 'NULL'),
		coalesce(counter_review_pin_gen::text, 'NULL') FROM sandboxes WHERE session_id = $1`, sessionID).Scan(&row.gen, &row.pin, &row.model, &row.pinGen); err != nil {
		t.Fatalf("read the sandbox's counter-review record: %v", err)
	}
	return row
}

func globalProviderCredential(ctx context.Context, t *testing.T, pool *pgxpool.Pool, provider sqlcgen.ProviderCredentialProvider) {
	t.Helper()
	if _, err := narvipg.NewProviderCredentialStore(pool).Create(ctx, sqlcgen.ProviderCredentialScopeGlobal, nil, provider, []byte("test-ciphertext-not-real")); err != nil {
		t.Fatalf("create a global %s credential: %v", provider, err)
	}
}

func TestCounterReviewPin_RecordedWithTheGen(t *testing.T) {
	const opposingModel = "openai/gpt-5.6-fast"

	// A fresh spawn records what the SESSION_CONFIG it delivers says, with
	// the gen the spawn created.
	t.Run("fresh_spawn", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			authoring string
			openAIKey bool
			wantModel string
			wantPin   string
		}{
			{name: "opposed", authoring: "anthropic/claude-opus-4-5", openAIKey: true, wantModel: opposingModel, wantPin: "opposed"},
			{name: "same_family", authoring: "anthropic/claude-opus-4-5", wantModel: "NULL", wantPin: "same_family"},
			{name: "no_authoring_model", authoring: "", openAIKey: true, wantModel: "NULL", wantPin: "NULL"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := context.Background()
				pool := newTestPool(t)
				f := newReviewCounterReviewerFixture(ctx, t, pool, tc.authoring)
				if tc.openAIKey {
					globalProviderCredential(ctx, t, pool, sqlcgen.ProviderCredentialProviderOpenai)
				}
				sent := f.spawnAndGetReviewCounterReviewerModel(ctx, t)
				sentModel := "NULL"
				if sent != nil {
					sentModel = *sent
				}
				row := readCounterReviewPinRow(ctx, t, pool, f.reviewSessionID)
				want := counterReviewPinRow{gen: row.gen, pin: tc.wantPin, model: tc.wantModel, pinGen: fmt.Sprint(row.gen)}
				if row != want || sentModel != tc.wantModel {
					t.Fatalf("recorded %+v with SESSION_CONFIG naming %s; want %+v, the model the gen was sent", row, sentModel, want)
				}
			})
		}
	})

	// A credential read that fails pins nothing and records no outcome --
	// not even same_family, which the read was never made to support --
	// yet the gen is still spawned and recorded as told nothing. An openai
	// key exists, so a read that succeeded would have pinned it.
	t.Run("credential_read_fails", func(t *testing.T) {
		ctx := context.Background()
		pool := newTestPool(t)
		f := newReviewCounterReviewerFixture(ctx, t, pool, "anthropic/claude-opus-4-5")
		globalProviderCredential(ctx, t, pool, sqlcgen.ProviderCredentialProviderOpenai)
		createPendingTurn(ctx, t, narvipg.NewTurnStore(pool), f.reviewSessionID, "review this PR")

		provider := &fakeSpawnProvider{nextRef: ports.SandboxRef{ProviderID: "spawned-counter-review-unread"}}
		r := newDispatchTestRegistry(t, ctx, pool, provider, nil)
		t.Cleanup(func() { _ = r.Shutdown() })
		r.stores.providerCredential = func(pgx.Tx) credentialscope.CandidateLister { return failingCandidateLister{} }
		a, err := r.GetOrSpawn(ctx, f.reviewSessionID)
		if err != nil {
			t.Fatalf("GetOrSpawn: %v", err)
		}
		sendEnsureDispatched(ctx, t, a)
		waitUntil(t, 5*time.Second, func() bool { return provider.callCount() == 1 })
		if sent := provider.lastSpec().SessionConfig.ReviewCounterReviewerModel; sent != nil {
			t.Fatalf("the SESSION_CONFIG names %s, want no counter-reviewer model", *sent)
		}
		row := readCounterReviewPinRow(ctx, t, pool, f.reviewSessionID)
		want := counterReviewPinRow{gen: row.gen, pin: "NULL", model: "NULL", pinGen: fmt.Sprint(row.gen)}
		if row != want {
			t.Fatalf("recorded %+v, want %+v", row, want)
		}
	})

	// A restore assembles a SESSION_CONFIG of its own, and records it with
	// the restored gen, over the record the stopped gen left.
	t.Run("restore", func(t *testing.T) {
		ctx := context.Background()
		pool := newTestPool(t)
		f := newReviewCounterReviewerFixture(ctx, t, pool, "anthropic/claude-opus-4-5")
		globalProviderCredential(ctx, t, pool, sqlcgen.ProviderCredentialProviderOpenai)
		createPendingTurn(ctx, t, narvipg.NewTurnStore(pool), f.reviewSessionID, "review this PR")
		seedStoppedSandboxWithSnapshot(ctx, t, pool, f.reviewSessionID, "snap-counter-review")
		setSnapshotProvenance(ctx, t, pool, f.reviewSessionID, true, "1.31.0", sessionSkipsRepoHooksForTest(ctx, t, pool, f.reviewSessionID))
		if _, err := pool.Exec(ctx, `UPDATE sandboxes SET counter_review_pin = 'same_family', counter_reviewer_model = NULL, counter_review_pin_gen = gen WHERE session_id = $1`, f.reviewSessionID); err != nil {
			t.Fatal(err)
		}
		before := readCounterReviewPinRow(ctx, t, pool, f.reviewSessionID)

		provider := &fakeSpawnProvider{nextRef: ports.SandboxRef{ProviderID: "spawned-counter-review"}, nextRestoreRef: ports.SandboxRef{ProviderID: "restored-counter-review"}}
		r := newDispatchTestRegistry(t, ctx, pool, provider, nil)
		t.Cleanup(func() { _ = r.Shutdown() })
		a, err := r.GetOrSpawn(ctx, f.reviewSessionID)
		if err != nil {
			t.Fatalf("GetOrSpawn: %v", err)
		}
		sendEnsureDispatched(ctx, t, a)
		waitUntil(t, 5*time.Second, func() bool { return provider.restoreCallCount()+provider.callCount() > 0 })
		if provider.restoreCallCount() != 1 {
			t.Fatalf("restores %d, fresh spawns %d; want one restore", provider.restoreCallCount(), provider.callCount())
		}
		sent := provider.lastRestoreCall().spec.SessionConfig.ReviewCounterReviewerModel
		if sent == nil || *sent != opposingModel {
			t.Fatalf("the restore's SESSION_CONFIG names %v, want %s", sent, opposingModel)
		}
		row := readCounterReviewPinRow(ctx, t, pool, f.reviewSessionID)
		want := counterReviewPinRow{gen: before.gen + 1, pin: "opposed", model: opposingModel, pinGen: fmt.Sprint(before.gen + 1)}
		if row != want {
			t.Fatalf("recorded %+v after the restore, want %+v", row, want)
		}
	})

	// A resume delivers no SESSION_CONFIG: the resumed gen keeps the record
	// of the gen it resumes, and a record of another gen counts for none.
	t.Run("resume", func(t *testing.T) {
		for _, own := range []bool{true, false} {
			t.Run(map[bool]string{true: "the resumed gen's own record", false: "an earlier gen's record"}[own], func(t *testing.T) {
				ctx := context.Background()
				pool := newTestPool(t)
				f := newReviewCounterReviewerFixture(ctx, t, pool, "anthropic/claude-opus-4-5")
				createPendingTurn(ctx, t, narvipg.NewTurnStore(pool), f.reviewSessionID, "review this PR")
				sandboxStore := seedStoppedSandboxWithProviderID(ctx, t, pool, f.reviewSessionID, "resume-counter-review")
				if _, err := pool.Exec(ctx, `UPDATE sandboxes SET counter_review_pin = 'opposed', counter_reviewer_model = $2,
					counter_review_pin_gen = CASE WHEN $3::boolean THEN gen ELSE gen - 1 END WHERE session_id = $1`, f.reviewSessionID, opposingModel, own); err != nil {
					t.Fatal(err)
				}
				before := readCounterReviewPinRow(ctx, t, pool, f.reviewSessionID)

				provider := &fakeSpawnProvider{resumeSupported: true}
				r := newDispatchTestRegistry(t, ctx, pool, provider, nil)
				t.Cleanup(func() { _ = r.Shutdown() })
				a, err := r.GetOrSpawn(ctx, f.reviewSessionID)
				if err != nil {
					t.Fatalf("GetOrSpawn: %v", err)
				}
				sendEnsureDispatched(ctx, t, a)
				waitUntil(t, 5*time.Second, func() bool { return provider.resumeCallCount() == 1 })
				if _, err := sandboxStore.Get(ctx, f.reviewSessionID); err != nil {
					t.Fatal(err)
				}
				row := readCounterReviewPinRow(ctx, t, pool, f.reviewSessionID)
				want := counterReviewPinRow{gen: before.gen + 1, pin: "opposed", model: opposingModel, pinGen: "NULL"}
				if own {
					want.pinGen = fmt.Sprint(before.gen + 1)
				}
				if row != want {
					t.Fatalf("recorded %+v after the resume, want %+v", row, want)
				}
			})
		}
	})
}

// failingCandidateLister is a provider_credentials read that fails.
type failingCandidateLister struct{}

func (failingCandidateLister) ListForResolution(context.Context, []string, *string, *string) ([]sqlcgen.ProviderCredential, error) {
	return nil, errors.New("provider_credentials read failed")
}

// sessionSkipsRepoHooksForTest is what the session's spawn decides of the
// repository's hooks, so the snapshot the restore case seeds is one the
// session restores.
func sessionSkipsRepoHooksForTest(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) bool {
	t.Helper()
	session, err := narvipg.NewSessionStore(pool).Get(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := narvipg.NewGitHubPRSessionStore(pool).GetBySessionID(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	return sessionSkipsRepoHooks(&claim, session.Repos)
}
