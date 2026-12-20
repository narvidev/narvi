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

// ModelRouter returns the model router's trigger and the active version's
// id (technical plan §50.1), with the display name of the administrator
// who last changed the trigger. pgx.ErrNoRows when the row is missing,
// which reads as shadow, never changed, no active version.
func (s *PlatformSettingsStore) ModelRouter(ctx context.Context) (sqlcgen.GetModelRouterRow, error) {
	return s.q.GetModelRouter(ctx)
}

// LockModelRouter locks the one row for a change of the trigger or of the
// active version, inserting it at its defaults when it is missing, and
// returns what is in force. Run it in the change's transaction (WithTx).
func (s *PlatformSettingsStore) LockModelRouter(ctx context.Context) (sqlcgen.LockModelRouterRow, error) {
	return s.q.LockModelRouter(ctx)
}

// SetModelRouterMode sets the trigger to mode, recording changedBy
// (invalid for no user) and reason. Run under LockModelRouter's lock;
// which modes may be set is the caller's question, the column's CHECK
// refuses an unknown one.
func (s *PlatformSettingsStore) SetModelRouterMode(ctx context.Context, mode string, changedBy pgtype.UUID, reason string) error {
	return s.q.SetModelRouterMode(ctx, sqlcgen.SetModelRouterModeParams{Mode: mode, ChangedBy: changedBy, Reason: &reason})
}

// SetModelRouterParameters makes the version id the active one. Run under
// LockModelRouter's lock.
func (s *PlatformSettingsStore) SetModelRouterParameters(ctx context.Context, id pgtype.UUID) error {
	return s.q.SetModelRouterParameters(ctx, id)
}

// InsertModelRouterParameters saves a version (technical plan §50.2).
// pgx.ErrNoRows when a version with the same content digest exists: it
// writes nothing, and ModelRouterParametersBySHA names that version.
func (s *PlatformSettingsStore) InsertModelRouterParameters(ctx context.Context, arg sqlcgen.InsertModelRouterParametersParams) (sqlcgen.ModelRouterParameter, error) {
	return s.q.InsertModelRouterParameters(ctx, arg)
}

// ModelRouterParametersBySHA returns the version whose content has the
// digest sha. pgx.ErrNoRows when none does.
func (s *PlatformSettingsStore) ModelRouterParametersBySHA(ctx context.Context, sha string) (sqlcgen.ModelRouterParameter, error) {
	return s.q.GetModelRouterParametersBySHA(ctx, sha)
}

// ModelRouterParameters returns the version id, with its creator's display
// name. pgx.ErrNoRows when none.
func (s *PlatformSettingsStore) ModelRouterParameters(ctx context.Context, id pgtype.UUID) (sqlcgen.GetModelRouterParametersRow, error) {
	return s.q.GetModelRouterParameters(ctx, id)
}

// ListModelRouterParameters returns every version, the newest first, with
// its creator's display name.
func (s *PlatformSettingsStore) ListModelRouterParameters(ctx context.Context) ([]sqlcgen.ListModelRouterParametersRow, error) {
	return s.q.ListModelRouterParameters(ctx)
}

// ModelRouterActive returns what the session actor reads each time the
// model router decides (technical plan §50.1): the trigger, and the active
// version's id, name and content (invalid and nil while none is active).
// pgx.ErrNoRows when the row is missing, which reads as shadow with no
// version.
func (s *PlatformSettingsStore) ModelRouterActive(ctx context.Context) (sqlcgen.GetModelRouterActiveRow, error) {
	return s.q.GetModelRouterActive(ctx)
}
