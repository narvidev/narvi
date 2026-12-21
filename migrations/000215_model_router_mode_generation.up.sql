-- Technical plan §50.5 (Step 274): the model router's trigger counts its
-- changes, and a session keeps the count its consideration read with the
-- mode, so a pick applies exactly while the trigger is still the one the
-- session was considered under.
--
--   - platform_settings.model_router_mode_generation: 0, then one more at
--     each change of the trigger (SetModelRouterMode), in the transaction
--     that changes it.
--
--   - session_routing.mode_generation: the trigger's generation, read in
--     the one statement that read the mode the row records. A session's
--     pick applies while the trigger reads enforcing at that generation.
--
-- Why not the instants: considered_at and model_router_mode_changed_at
-- both read now(), the instant their transaction began. A dispatch round
-- begun before a flip to enforcing that read the trigger once the flip had
-- committed recorded mode enforcing with a considered_at earlier than the
-- flip's changed_at: the session read as enforcing and was never routed.
-- An equality of counts read in one statement has no such window.
--
-- # Existing rows
--
-- platform_settings' row reads 0. A session_routing row reads -1, a
-- generation the trigger never has, unless it was considered at or after
-- the trigger last changed (or the trigger never changed), when it reads
-- 0: what the instants said, so no session changes whether its pick
-- applies.
--
-- # Locks
--
-- Each ADD COLUMN carries a constant default and no constraint: a catalog
-- change that rewrites and scans nothing, under ACCESS EXCLUSIVE on
-- platform_settings, then on session_routing, for the file's one implicit
-- transaction, an instant once granted. The UPDATE writes the
-- session_routing rows the router considered since the trigger last
-- changed, one row per session considered, under the same lock: every
-- dispatch round that reads or writes session_routing waits for it,
-- behind any open transaction that touched either table, since
-- controlplane/migrate.go sets no lock_timeout.
--
-- # Rolling deploy
--
-- The previous binary names its columns (sqlc writes each SELECT * and
-- RETURNING * out as a column list): it never reads the new ones, and its
-- considerations write -1, so a session it considers never has its pick
-- applied; it applies none either. A change of the trigger it makes (PUT
-- /api/model-router/mode) leaves the generation as it was, but it refuses
-- enforcing: it can only take the trigger out of enforcing, which stops
-- every pick at once, and the next return to enforcing is a new pod's,
-- which counts it.
--
-- # Rolling back
--
-- The previous binary cannot boot on this version ("no migration found for
-- version 215"). With the control plane scaled to zero, either keep the
-- columns (`migrate force 214`; this file, run again, keeps them and the
-- values the new binary wrote, and gives the rows the previous binary
-- wrote meanwhile what its first run gave the existing rows) or run the
-- down, which drops them.
ALTER TABLE platform_settings
    ADD COLUMN IF NOT EXISTS model_router_mode_generation BIGINT NOT NULL DEFAULT 0;

ALTER TABLE session_routing
    ADD COLUMN IF NOT EXISTS mode_generation BIGINT NOT NULL DEFAULT -1;

UPDATE session_routing r
SET mode_generation = 0
WHERE r.mode_generation = -1
  AND NOT EXISTS (
      SELECT 1 FROM platform_settings p
      WHERE p.id = 1 AND p.model_router_mode_changed_at > r.considered_at);
