-- platform_switch_off: the platform switches an administrator has turned
-- off at runtime (technical plan §40.2's amendment), one row per
-- switch. A row means that switch is off on every replica's next read; no
-- row means the environment's value (NARVI_INGRESS_ENABLED,
-- NARVI_OUTBOUND_ENABLED, NARVI_MCP_ENABLED, NARVI_MCP_CIMD_ENABLED,
-- NARVI_MCP_DCR_ENABLED, read at boot). There is no "on" column, so
-- nothing stored here can turn a switch on beyond its configuration:
-- clearing a switch deletes its row and returns it to the environment's
-- value, never past it.
--
-- Every gate reads it with no cache (§5.1: a cached "on" would let a
-- delivery out after the off committed), as one scan of a table of at most
-- seven rows:
--   SELECT switch FROM platform_switch_off;
-- and a read that fails reads every switch as off
-- (internal/domain/platformswitch.Effective).
--
-- Turning GitHub outbound off turns GitHub ingress off with it, derived
-- by the reader and never written as a second row. turned_off_by becomes
-- NULL if the administrator's user row is deleted; the reason stays. The
-- history of offs and clears lives in audit_log (platform_switch.turned_off,
-- platform_switch.cleared), not here.
--
-- To read the runtime offs in force:
--   SELECT switch, turned_off_at, turned_off_by, reason
--   FROM platform_switch_off ORDER BY switch;
--
-- IF NOT EXISTS: see "Rolling back" -- a rollback that keeps the table
-- leaves it in place, with its rows, when this file runs again.
--
-- # Locks
--
-- The create rewrites nothing, but its foreign key (turned_off_by
-- REFERENCES users) adds referential triggers to users, so the statement
-- takes SHARE ROW EXCLUSIVE on users for the file's one implicit
-- transaction -- an instant once granted. It conflicts with any row write:
-- the migration waits behind an open transaction that has written to users
-- (a sign-in creating a user, a role change), and while it waits, new
-- writes to users queue behind it. Reads of users are not blocked.
-- controlplane/migrate.go sets no lock_timeout, so a long transaction on
-- users holds the boot's migration until it ends.
--
-- # Rolling deploy
--
-- The previous binary never names this table, and nothing writes it until
-- an administrator turns a switch off: every replica of either binary
-- behaves as before. During a deploy, a replica of the previous binary
-- ignores a runtime off.
--
-- # Rolling back
--
-- Every control-plane boot runs the embedded migrations up
-- (controlplane/migrate.go), and golang-migrate refuses a database whose
-- version it has no file for. So once this migration is applied, the
-- previous binary cannot boot ("no migration found for version N", N being
-- this file's own number). A rollback therefore takes one of two steps
-- first, with the control plane scaled to zero, V being the version before
-- this file's:
--   - Keep the rows: with the golang-migrate CLI, `migrate force V`. The
--     previous binary then boots and never reads them; when this release
--     is deployed again, this file runs again and leaves the table and its
--     rows as they are.
--   - Drop them: run this migration's down (`migrate goto V`) with this
--     release's migrations.
-- Either way, EVERY RUNTIME OFF IS LIFTED under the previous binary: it
-- reads no switch, so each surface is back to the environment's value. To
-- keep a surface off across a rollback, set its environment variable and
-- restart.
CREATE TABLE IF NOT EXISTS platform_switch_off (
    switch        TEXT PRIMARY KEY
        CONSTRAINT platform_switch_off_known CHECK (switch IN (
            'ingress_slack', 'ingress_linear', 'ingress_github',
            'outbound_github', 'mcp', 'mcp_cimd', 'mcp_dcr')),
    turned_off_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    turned_off_by UUID REFERENCES users(id) ON DELETE SET NULL,
    reason        TEXT NOT NULL
        CONSTRAINT platform_switch_off_reason CHECK (char_length(btrim(reason)) BETWEEN 1 AND 500)
);
