package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// PlatformSettingsStore is a thin, pass-through wrapper around the
// platform_settings queries (technical plan §40.2): the deployment's one
// row of platform-wide settings, whose one setting is the autonomy
// freeze, and the platform switches turned off at runtime
// (platform_switch_off, §40.2's amendment). Every automatic-action site
// reads the freeze through AutonomyFrozen, by way of
// internal/app/autonomy.Gate, and every switch gate reads the runtime offs
// through PlatformSwitchOffs, by way of internal/app/platformswitch.Reader,
// each per action and with no cache.
type PlatformSettingsStore struct {
	q *sqlcgen.Queries
}

// NewPlatformSettingsStore builds a PlatformSettingsStore backed by pool.
func NewPlatformSettingsStore(pool *pgxpool.Pool) *PlatformSettingsStore {
	return &PlatformSettingsStore{q: sqlcgen.New(pool)}
}

// WithTx returns a PlatformSettingsStore whose queries run on tx: a site
// that has a transaction of its own reads the freeze inside it.
func (s *PlatformSettingsStore) WithTx(tx pgx.Tx) *PlatformSettingsStore {
	return &PlatformSettingsStore{q: s.q.WithTx(tx)}
}

// AutonomyFrozen reports whether autonomy is frozen. A missing row reads as
// not frozen. An error is the read's own: the caller treats it as a skip,
// never as a pass.
func (s *PlatformSettingsStore) AutonomyFrozen(ctx context.Context) (bool, error) {
	return s.q.GetAutonomyFrozen(ctx)
}

// GetAutonomyFreeze returns the freeze in force with the freezing
// administrator's display name. pgx.ErrNoRows when the row is missing,
// which reads as not frozen.
func (s *PlatformSettingsStore) GetAutonomyFreeze(ctx context.Context) (sqlcgen.GetAutonomyFreezeRow, error) {
	return s.q.GetAutonomyFreeze(ctx)
}

// Freeze freezes autonomy, recording frozenBy (invalid for no user) and
// reason. pgx.ErrNoRows when autonomy is already frozen: the first
// freeze's who, when and why are kept as they are.
func (s *PlatformSettingsStore) Freeze(ctx context.Context, frozenBy pgtype.UUID, reason string) (sqlcgen.PlatformSetting, error) {
	return s.q.FreezeAutonomy(ctx, sqlcgen.FreezeAutonomyParams{FrozenBy: frozenBy, Reason: &reason})
}

// Unfreeze lifts the freeze in force and returns what was lifted.
// pgx.ErrNoRows when autonomy is not frozen.
func (s *PlatformSettingsStore) Unfreeze(ctx context.Context) (sqlcgen.UnfreezeAutonomyRow, error) {
	return s.q.UnfreezeAutonomy(ctx)
}

// PlatformSwitchOffs returns the name of every platform switch turned off
// at runtime. A switch with no row reads as the environment's value. An
// error is the read's own: the caller reads every switch as off, never as
// on.
func (s *PlatformSettingsStore) PlatformSwitchOffs(ctx context.Context) ([]string, error) {
	return s.q.ListPlatformSwitchOffs(ctx)
}

// GetPlatformSwitchOffs returns every runtime off in force, with the
// administrator's display name.
func (s *PlatformSettingsStore) GetPlatformSwitchOffs(ctx context.Context) ([]sqlcgen.GetPlatformSwitchOffsRow, error) {
	return s.q.GetPlatformSwitchOffs(ctx)
}

// TurnSwitchOff turns sw off at runtime, recording turnedOffBy (invalid for
// no user) and reason. pgx.ErrNoRows when sw is already off: the first
// off's who, when and why are kept as they are. Which switches an
// administrator may write is the caller's question
// (platformswitch.Writable); the table's CHECK refuses an unknown name.
func (s *PlatformSettingsStore) TurnSwitchOff(ctx context.Context, sw string, turnedOffBy pgtype.UUID, reason string) (sqlcgen.PlatformSwitchOff, error) {
	return s.q.TurnPlatformSwitchOff(ctx, sqlcgen.TurnPlatformSwitchOffParams{Switch: sw, TurnedOffBy: turnedOffBy, Reason: reason})
}

// ClearSwitch clears sw's runtime off, returning it to the environment's
// value, and returns what was cleared. pgx.ErrNoRows when sw is not off.
func (s *PlatformSettingsStore) ClearSwitch(ctx context.Context, sw string) (sqlcgen.ClearPlatformSwitchRow, error) {
	return s.q.ClearPlatformSwitch(ctx, sw)
}
