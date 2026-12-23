//go:build integration

// Integration tests for AddedModelStore and the added_models table
// (migrations/000200, technical plan §45.3): the CHECKs that back the
// API's refusals -- above all the second defence of "a model without an
// input or output price, or with a negative one, cannot be activated" --
// and the store's exact round trip of a NUMERIC(12,6) price.
package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/addedmodel"
)

// addedModelAdmins creates two administrators with emails unique to name.
func addedModelAdmins(ctx context.Context, t *testing.T, users *narvipg.UserStore, name string) (sqlcgen.User, sqlcgen.User) {
	t.Helper()
	var out [2]sqlcgen.User
	for i := range out {
		u, err := users.Create(ctx, sqlcgen.CreateUserParams{PrimaryEmail: fmt.Sprintf("%s-%d@example.com", name, i), DisplayName: "Admin", Role: sqlcgen.UserRoleAdmin})
		if err != nil {
			t.Fatalf("create admin %d: %v", i, err)
		}
		out[i] = u
	}
	return out[0], out[1]
}

// addedModelInsert builds the INSERT of a valid row for modelID by setter,
// with each column in overrides replaced by its SQL expression.
func addedModelInsert(setter pgtype.UUID, modelID string, overrides map[string]string) (string, []any) {
	cols := []string{"runtime", "provider", "model_id", "declared_efforts", "default_effort", "context_window",
		"price_input", "price_output", "price_cache_read", "price_cache_write", "probe_repo_url", "prices_set_by", "created_by",
		"price_confirmed_by", "price_confirmed_revision", "revision"}
	vals := map[string]string{
		"runtime": "'pi'", "provider": "'anthropic'", "model_id": "$1", "declared_efforts": "ARRAY['low','medium']",
		"default_effort": "'medium'", "context_window": "200000", "price_input": "2", "price_output": "10",
		"price_cache_read": "0.2", "price_cache_write": "2.5", "probe_repo_url": "'https://github.com/acme/widgets'",
		"prices_set_by": "$2", "created_by": "$2", "price_confirmed_by": "NULL", "price_confirmed_revision": "NULL", "revision": "1",
	}
	for k, v := range overrides {
		vals[k] = v
	}
	exprs := make([]string, len(cols))
	for i, c := range cols {
		exprs[i] = vals[c]
	}
	return fmt.Sprintf("INSERT INTO added_models (%s) VALUES (%s)", strings.Join(cols, ", "), strings.Join(exprs, ", ")), []any{modelID, setter}
}

// TestAddedModels_CheckRefusesNonPositivePrices: the table refuses an
// input or output price of 0 or below and a negative cache price, each by
// its named CHECK, whatever wrote it; a cache price of 0 is accepted.
func TestAddedModels_CheckRefusesNonPositivePrices(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	setter, _ := addedModelAdmins(ctx, t, narvipg.NewUserStore(pool), "added-model-prices")

	for i, tc := range []struct {
		name       string
		column     string
		value      string
		constraint string
	}{
		{"input 0", "price_input", "0", "added_models_price_input_positive"},
		{"input negative", "price_input", "-2", "added_models_price_input_positive"},
		{"input a millionth below 0", "price_input", "-0.000001", "added_models_price_input_positive"},
		{"output 0", "price_output", "0", "added_models_price_output_positive"},
		{"output negative", "price_output", "-10", "added_models_price_output_positive"},
		{"cache read negative", "price_cache_read", "-0.000001", "added_models_price_cache_read_nonnegative"},
		{"cache write negative", "price_cache_write", "-1", "added_models_price_cache_write_nonnegative"},
		{"input NULL", "price_input", "NULL", "price_input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmt, args := addedModelInsert(setter.ID, fmt.Sprintf("check-price-%d", i), map[string]string{tc.column: tc.value})
			if _, err := pool.Exec(ctx, stmt, args...); err == nil || !strings.Contains(err.Error(), tc.constraint) {
				t.Fatalf("insert with %s = %s: %v, want %s to refuse it", tc.column, tc.value, err, tc.constraint)
			}
		})
	}
	t.Run("zero cache prices are accepted", func(t *testing.T) {
		stmt, args := addedModelInsert(setter.ID, "check-price-zero-cache", map[string]string{"price_cache_read": "0", "price_cache_write": "0"})
		if _, err := pool.Exec(ctx, stmt, args...); err != nil {
			t.Fatalf("insert with zero cache prices: %v", err)
		}
	})
	t.Run("the smallest positive input is accepted", func(t *testing.T) {
		stmt, args := addedModelInsert(setter.ID, "check-price-smallest", map[string]string{"price_input": "0.000001", "price_output": "0.000001"})
		if _, err := pool.Exec(ctx, stmt, args...); err != nil {
			t.Fatalf("insert at a millionth: %v", err)
		}
	})
}

// TestAddedModels_TableConstraints pins every other CHECK and the key the
// API's refusals rest on: the runtime, the provider, the id's shape, pi's
// levels, a declared default, the context window's bounds, a confirmation
// by another administrator and never half of one, one row per provider's
// id.
func TestAddedModels_TableConstraints(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	setter, other := addedModelAdmins(ctx, t, narvipg.NewUserStore(pool), "added-model-shape")
	otherID := "'" + other.ID.String() + "'::uuid"

	for i, tc := range []struct {
		name       string
		modelID    string // "" for one unique to the case
		overrides  map[string]string
		constraint string
	}{
		{"opencode", "", map[string]string{"runtime": "'opencode'"}, "added_models_runtime_pi"},
		{"a provider outside the credential table", "", map[string]string{"provider": "'nvidia'"}, "added_models_provider_known"},
		{"an id with an empty segment", "some-maker//large-1", nil, "added_models_model_id_shape"},
		{"an id starting with a slash", "/large-1", nil, "added_models_model_id_shape"},
		{"an id ending with a slash", "some-maker/", nil, "added_models_model_id_shape"},
		{"an id whose segment starts with a dot", "some-maker/../large-1", nil, "added_models_model_id_shape"},
		{"an id with a space", "large 1", nil, "added_models_model_id_shape"},
		{"an id of 129 characters", strings.Repeat("a", 129), nil, "added_models_model_id_shape"},
		{"an id of 129 characters in segments", strings.Repeat("a", 64) + "/" + strings.Repeat("a", 64), nil, "added_models_model_id_shape"},
		// Postgres checks a row's CHECKs in name order, so an empty list
		// fails the default's CHECK first: no default is declared in it.
		{"no effort", "", map[string]string{"declared_efforts": "ARRAY[]::TEXT[]"}, "added_models_default_declared"},
		{"eight efforts", "", map[string]string{"declared_efforts": "ARRAY['low','low','low','low','low','low','low','low']", "default_effort": "'low'"}, "added_models_efforts_known"},
		{"an effort outside pi's levels", "", map[string]string{"declared_efforts": "ARRAY['medium','extreme']"}, "added_models_efforts_known"},
		{"a NULL effort", "", map[string]string{"declared_efforts": "ARRAY['medium',NULL]"}, "added_models_efforts_known"},
		{"a default not declared", "", map[string]string{"default_effort": "'max'"}, "added_models_default_declared"},
		{"a context window below 1024", "", map[string]string{"context_window": "1023"}, "added_models_context_window_bounds"},
		{"a context window above 10,000,000", "", map[string]string{"context_window": "10000001"}, "added_models_context_window_bounds"},
		{"a revision of 0", "", map[string]string{"revision": "0"}, "added_models_revision_positive"},
		{"a confirmation by the price setter", "", map[string]string{"price_confirmed_by": "$2", "price_confirmed_revision": "1"}, "added_models_confirmation_by_another"},
		{"a confirmation with no revision", "", map[string]string{"price_confirmed_by": otherID}, "added_models_confirmation_whole"},
		{"a confirmed revision with no one", "", map[string]string{"price_confirmed_revision": "1"}, "added_models_confirmation_whole"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			modelID := tc.modelID
			if modelID == "" {
				modelID = fmt.Sprintf("shape-%d", i)
			}
			stmt, args := addedModelInsert(setter.ID, modelID, tc.overrides)
			if _, err := pool.Exec(ctx, stmt, args...); err == nil || !strings.Contains(err.Error(), tc.constraint) {
				t.Fatalf("insert %s: %v, want %s to refuse it", tc.name, err, tc.constraint)
			}
		})
	}

	for _, id := range []string{"some-maker/Large-3.1", "Large-1", strings.Repeat("a", 63) + "/" + strings.Repeat("A", 64)} {
		stmt, args := addedModelInsert(setter.ID, id, map[string]string{"provider": "'groq'"})
		if _, err := pool.Exec(ctx, stmt, args...); err != nil {
			t.Fatalf("groq's model %q: %v, want it admitted", id, err)
		}
	}

	stmt, args := addedModelInsert(setter.ID, "shape-confirmed", map[string]string{"price_confirmed_by": otherID, "price_confirmed_revision": "1"})
	if _, err := pool.Exec(ctx, stmt, args...); err != nil {
		t.Fatalf("a confirmation by another administrator: %v", err)
	}
	if _, err := pool.Exec(ctx, stmt, args...); err == nil || !strings.Contains(err.Error(), "added_models_runtime_provider_model_key") {
		t.Fatalf("the same provider's id twice: %v, want the key to refuse it", err)
	}
	google, gargs := addedModelInsert(setter.ID, "shape-confirmed", map[string]string{"provider": "'google'"})
	if _, err := pool.Exec(ctx, google, gargs...); err != nil {
		t.Fatalf("the same id under another provider: %v", err)
	}
}

// TestAddedModelStore_RoundTripsExactPrices: a price written through the
// store reads back to the micro-dollar, at both ends of NUMERIC(12,6); a
// second insert of one provider's id is pgx.ErrNoRows; GetForUpdate and
// Update write what the domain computed, and retired_at keeps its first
// instant while retired.
func TestAddedModelStore_RoundTripsExactPrices(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	setter, other := addedModelAdmins(ctx, t, narvipg.NewUserStore(pool), "added-model-store")
	store := narvipg.NewAddedModelStore(pool)

	prices := addedmodel.Prices{Input: 1, Output: addedmodel.MaxPrice, CacheRead: 0, CacheWrite: 2_500_000}
	params := sqlcgen.InsertAddedModelParams{
		Runtime: addedmodel.Runtime, Provider: "openai", ModelID: "store-round-trip", DeclaredEfforts: []string{"off", "high"},
		DefaultEffort: "high", ContextWindow: 400_000,
		PriceInput: narvipg.MicrosNumeric(prices.Input), PriceOutput: narvipg.MicrosNumeric(prices.Output),
		PriceCacheRead: narvipg.MicrosNumeric(prices.CacheRead), PriceCacheWrite: narvipg.MicrosNumeric(prices.CacheWrite),
		ProbeRepoUrl: "https://github.com/acme/widgets", CreatedBy: setter.ID,
	}
	row, err := store.Insert(ctx, params)
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
	if row.Revision != 1 || row.PricesSetBy != setter.ID || row.CreatedBy != setter.ID || row.PriceConfirmedBy.Valid || row.RetiredAt.Valid || row.Name != nil {
		t.Fatalf("Insert returned %+v, want revision 1 set and created by the setter, unconfirmed, not retired, no name", row)
	}
	readPrices := func(m sqlcgen.AddedModel) addedmodel.Prices {
		t.Helper()
		var out addedmodel.Prices
		for _, p := range []struct {
			n   pgtype.Numeric
			out *addedmodel.Micros
		}{{m.PriceInput, &out.Input}, {m.PriceOutput, &out.Output}, {m.PriceCacheRead, &out.CacheRead}, {m.PriceCacheWrite, &out.CacheWrite}} {
			v, err := narvipg.NumericMicros(p.n)
			if err != nil {
				t.Fatalf("NumericMicros(%+v): %v", p.n, err)
			}
			*p.out = v
		}
		return out
	}
	if got := readPrices(row); got != prices {
		t.Fatalf("prices read back %+v, want %+v exactly", got, prices)
	}
	if _, err := store.Insert(ctx, params); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("a second Insert of the same id = %v, want pgx.ErrNoRows", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	locked, err := store.WithTx(tx).GetForUpdate(ctx, row.ID)
	if err != nil || locked.ID != row.ID {
		t.Fatalf("GetForUpdate = (%+v, %v), want the row", locked, err)
	}
	confirmed := int32(2)
	updated, err := store.WithTx(tx).Update(ctx, sqlcgen.UpdateAddedModelParams{
		ID: row.ID, DeclaredEfforts: []string{"high"}, DefaultEffort: "high", ContextWindow: 1024,
		PriceInput: narvipg.MicrosNumeric(3_000_000), PriceOutput: row.PriceOutput, PriceCacheRead: row.PriceCacheRead, PriceCacheWrite: row.PriceCacheWrite,
		ProbeRepoUrl: row.ProbeRepoUrl, Revision: 2, PricesSetBy: setter.ID, PriceConfirmedBy: other.ID, PriceConfirmedRevision: &confirmed, Retired: true,
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if updated.Revision != 2 || updated.PriceConfirmedBy != other.ID || updated.PriceConfirmedRevision == nil || *updated.PriceConfirmedRevision != 2 ||
		!updated.RetiredAt.Valid || readPrices(updated).Input != 3_000_000 {
		t.Fatalf("Update returned %+v, want revision 2, confirmed by the other administrator, retired, input 3", updated)
	}
	again, err := store.Update(ctx, sqlcgen.UpdateAddedModelParams{
		ID: row.ID, DeclaredEfforts: updated.DeclaredEfforts, DefaultEffort: updated.DefaultEffort, ContextWindow: updated.ContextWindow,
		PriceInput: updated.PriceInput, PriceOutput: updated.PriceOutput, PriceCacheRead: updated.PriceCacheRead, PriceCacheWrite: updated.PriceCacheWrite,
		ProbeRepoUrl: updated.ProbeRepoUrl, Revision: 2, PricesSetBy: setter.ID, PriceConfirmedBy: other.ID, PriceConfirmedRevision: &confirmed, Retired: true,
	})
	if err != nil || !again.RetiredAt.Time.Equal(updated.RetiredAt.Time) {
		t.Fatalf("a second retired write = (%+v, %v), want retired_at kept at %v", again.RetiredAt, err, updated.RetiredAt.Time)
	}
	list, err := store.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	found := false
	for _, m := range list {
		found = found || m.ID == row.ID
	}
	if !found {
		t.Fatal("List does not hold the row")
	}
}
