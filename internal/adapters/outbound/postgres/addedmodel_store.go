package postgres

import (
	"context"
	"fmt"
	"math/big"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/addedmodel"
)

// AddedModelStore is a thin, pass-through wrapper around added_models
// (migrations/000200): the models an administrator adds in Settings
// beside pi's generated catalogue (technical plan §45.3). Its callers are
// the routes under /api/models/added (httpapi/addedmodels.go), each write
// in the transaction that records its audit_log row. Whether a model
// serves is never stored: internal/domain/addedmodel.Status derives it.
type AddedModelStore struct {
	q *sqlcgen.Queries
}

// NewAddedModelStore builds an AddedModelStore backed by pool.
func NewAddedModelStore(pool *pgxpool.Pool) *AddedModelStore {
	return &AddedModelStore{q: sqlcgen.New(pool)}
}

// WithTx returns an AddedModelStore whose queries run on tx.
func (s *AddedModelStore) WithTx(tx pgx.Tx) *AddedModelStore {
	return &AddedModelStore{q: s.q.WithTx(tx)}
}

// Insert adds a model at revision 1. pgx.ErrNoRows when the runtime
// already has this provider's model id.
func (s *AddedModelStore) Insert(ctx context.Context, arg sqlcgen.InsertAddedModelParams) (sqlcgen.AddedModel, error) {
	return s.q.InsertAddedModel(ctx, arg)
}

// List returns every added model, retired ones included, by provider then
// model id.
func (s *AddedModelStore) List(ctx context.Context) ([]sqlcgen.AddedModel, error) {
	return s.q.ListAddedModels(ctx)
}

// GetForUpdate returns one row locked until the transaction ends.
// pgx.ErrNoRows when there is none.
func (s *AddedModelStore) GetForUpdate(ctx context.Context, id pgtype.UUID) (sqlcgen.AddedModel, error) {
	return s.q.GetAddedModelForUpdate(ctx, id)
}

// Update writes every mutable column of a row read under GetForUpdate.
func (s *AddedModelStore) Update(ctx context.Context, arg sqlcgen.UpdateAddedModelParams) (sqlcgen.AddedModel, error) {
	return s.q.UpdateAddedModel(ctx, arg)
}

// MicrosNumeric is m as the NUMERIC(12,6) added_models stores: exact.
func MicrosNumeric(m addedmodel.Micros) pgtype.Numeric {
	return pgtype.Numeric{Int: big.NewInt(int64(m)), Exp: -6, Valid: true}
}

// NumericMicros reads a NUMERIC(12,6) price back as micro-dollars,
// exactly. It refuses a NULL, NaN or infinite value, one with more than six
// decimals and one beyond an int64: none fits added_models' columns.
func NumericMicros(n pgtype.Numeric) (addedmodel.Micros, error) {
	if !n.Valid || n.NaN || n.InfinityModifier != pgtype.Finite || n.Int == nil {
		return 0, fmt.Errorf("postgres: price %+v is not a finite number", n)
	}
	v := new(big.Int).Set(n.Int)
	shift := int64(n.Exp) + 6
	ten := big.NewInt(10)
	if shift >= 0 {
		v.Mul(v, new(big.Int).Exp(ten, big.NewInt(shift), nil))
	} else {
		var rem big.Int
		v.QuoRem(v, new(big.Int).Exp(ten, big.NewInt(-shift), nil), &rem)
		if rem.Sign() != 0 {
			return 0, fmt.Errorf("postgres: price %s×10^%d has more than six decimals", n.Int, n.Exp)
		}
	}
	if !v.IsInt64() {
		return 0, fmt.Errorf("postgres: price %s×10^%d is out of range", n.Int, n.Exp)
	}
	return addedmodel.Micros(v.Int64()), nil
}

// Get returns one row, unlocked. pgx.ErrNoRows when there is none.
func (s *AddedModelStore) Get(ctx context.Context, id pgtype.UUID) (sqlcgen.AddedModel, error) {
	return s.q.GetAddedModel(ctx, id)
}

// AddedModelRow is what internal/domain/addedmodel reads of m: its
// provider, id, prices (exact), revision, default effort, who set and who
// confirmed its prices, and whether it is retired.
func AddedModelRow(m sqlcgen.AddedModel) (addedmodel.Row, error) {
	row := addedmodel.Row{
		Provider: m.Provider, ModelID: m.ModelID, Revision: m.Revision,
		PricesSetBy: m.PricesSetBy.String(), Retired: m.RetiredAt.Valid,
		DefaultEffort: m.DefaultEffort,
	}
	if m.PriceConfirmedBy.Valid && m.PriceConfirmedRevision != nil {
		row.PriceConfirmedBy, row.PriceConfirmedRevision = m.PriceConfirmedBy.String(), *m.PriceConfirmedRevision
	}
	for _, p := range []struct {
		n   pgtype.Numeric
		out *addedmodel.Micros
	}{
		{m.PriceInput, &row.Prices.Input},
		{m.PriceOutput, &row.Prices.Output},
		{m.PriceCacheRead, &row.Prices.CacheRead},
		{m.PriceCacheWrite, &row.Prices.CacheWrite},
	} {
		v, err := NumericMicros(p.n)
		if err != nil {
			return addedmodel.Row{}, err
		}
		*p.out = v
	}
	return row, nil
}
