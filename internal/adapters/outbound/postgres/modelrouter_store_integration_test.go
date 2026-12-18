//go:build integration

// Integration tests for the model router's queries on PlatformSettingsStore
// (technical plan §50.1, §50.2): the trigger, locked and set with who,
// when and why; versions saved once per content digest, read by id and by
// digest, listed newest first, and made active.
package postgres_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// routerVersionOf is an insert of a version whose content is content,
// named and digested as the domain names it.
func routerVersionOf(content string, by pgtype.UUID) sqlcgen.InsertModelRouterParametersParams {
	sum := sha256.Sum256([]byte(content))
	sha := hex.EncodeToString(sum[:])
	return sqlcgen.InsertModelRouterParametersParams{Version: "rp-" + sha[:12], ContentSha256: sha, Content: []byte(content), CreatedBy: by}
}

func TestPlatformSettingsStore_ModelRouter(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	store := narvipg.NewPlatformSettingsStore(pool)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `UPDATE platform_settings SET model_router_mode = 'shadow', model_router_mode_changed_at = NULL, model_router_mode_changed_by = NULL, model_router_mode_reason = NULL, model_router_parameters_id = NULL WHERE id = 1`)
		_, _ = pool.Exec(context.Background(), `DELETE FROM model_router_parameters WHERE content->>'test' = 'TestPlatformSettingsStore_ModelRouter'`)
	})
	admin, err := narvipg.NewUserStore(pool).Create(ctx, sqlcgen.CreateUserParams{PrimaryEmail: "router-store@example.com", DisplayName: "The Router", Role: sqlcgen.UserRoleAdmin})
	if err != nil {
		t.Fatalf("create the admin: %v", err)
	}

	locked, err := store.LockModelRouter(ctx)
	if err != nil || locked.ModelRouterMode != "shadow" || locked.ModelRouterParametersID.Valid {
		t.Fatalf("LockModelRouter as migrated = %+v (err %v), want shadow and no active version", locked, err)
	}
	if err := store.SetModelRouterMode(ctx, "off", admin.ID, "quiet"); err != nil {
		t.Fatalf("SetModelRouterMode: %v", err)
	}
	got, err := store.ModelRouter(ctx)
	if err != nil || got.ModelRouterMode != "off" || got.ModelRouterModeChangedBy != admin.ID || !got.ModelRouterModeChangedAt.Valid ||
		got.ModelRouterModeReason == nil || *got.ModelRouterModeReason != "quiet" || got.ModelRouterModeChangedByDisplayName == nil || *got.ModelRouterModeChangedByDisplayName != "The Router" {
		t.Fatalf("ModelRouter after the change = %+v (err %v), want off by the admin, with the reason and the name", got, err)
	}
	if err := store.SetModelRouterMode(ctx, "auto", admin.ID, "x"); err == nil {
		t.Fatal("SetModelRouterMode(auto) succeeded, want the column's CHECK to refuse it")
	}

	first := routerVersionOf(`{"test":"TestPlatformSettingsStore_ModelRouter","n":1}`, admin.ID)
	saved, err := store.InsertModelRouterParameters(ctx, first)
	if err != nil || saved.Version != first.Version || saved.ContentSha256 != first.ContentSha256 || saved.CreatedBy != admin.ID {
		t.Fatalf("InsertModelRouterParameters = %+v (err %v), want the version saved", saved, err)
	}
	if _, err := store.InsertModelRouterParameters(ctx, first); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("the same digest again = %v, want pgx.ErrNoRows", err)
	}
	if bySHA, err := store.ModelRouterParametersBySHA(ctx, first.ContentSha256); err != nil || bySHA.ID != saved.ID {
		t.Fatalf("ModelRouterParametersBySHA = %+v (err %v), want the first version", bySHA, err)
	}
	if byID, err := store.ModelRouterParameters(ctx, saved.ID); err != nil || byID.Version != first.Version || byID.CreatedByDisplayName == nil || *byID.CreatedByDisplayName != "The Router" {
		t.Fatalf("ModelRouterParameters = %+v (err %v), want the first version with its creator's name", byID, err)
	}
	if _, err := store.ModelRouterParameters(ctx, pgtype.UUID{Bytes: [16]byte{1}, Valid: true}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("ModelRouterParameters of an unknown id = %v, want pgx.ErrNoRows", err)
	}

	second, err := store.InsertModelRouterParameters(ctx, routerVersionOf(`{"test":"TestPlatformSettingsStore_ModelRouter","n":2}`, pgtype.UUID{}))
	if err != nil {
		t.Fatalf("insert a second version: %v", err)
	}
	list, err := store.ListModelRouterParameters(ctx)
	if err != nil {
		t.Fatalf("ListModelRouterParameters: %v", err)
	}
	firstAt, secondAt := -1, -1
	for i, v := range list {
		switch v.ID {
		case saved.ID:
			firstAt = i
		case second.ID:
			secondAt = i
			if v.CreatedByDisplayName != nil {
				t.Errorf("a version saved by no user lists creator %q, want none", *v.CreatedByDisplayName)
			}
		}
	}
	if firstAt < 0 || secondAt < 0 || secondAt > firstAt {
		t.Fatalf("ListModelRouterParameters places the first at %d and the second at %d, want both, the newest first", firstAt, secondAt)
	}

	if err := store.SetModelRouterParameters(ctx, second.ID); err != nil {
		t.Fatalf("SetModelRouterParameters: %v", err)
	}
	if got, err := store.ModelRouter(ctx); err != nil || got.ModelRouterParametersID != second.ID {
		t.Fatalf("ModelRouter after the activation = %+v (err %v), want the second version active", got, err)
	}
}
