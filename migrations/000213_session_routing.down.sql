-- Reverses the session_routing up. With the table goes every decision the
-- model router recorded for a session; with the columns, what each turn
-- recorded. Nothing a turn ran depends on either: in shadow the router
-- only records. Record them first if they matter:
--   SELECT * FROM session_routing ORDER BY considered_at;
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary without
-- this version. Do not run it against live pods of a binary that carries it:
-- its dispatch round writes these columns and its actor reads and writes the
-- table, so each fails with SQLSTATE 42703 or 42P01 until the older binary
-- replaces the pod; and a pod that restarts first applies this version again
-- at boot. Guarded: IF EXISTS throughout, so it also runs when they are
-- already gone.
--
-- Locks: ACCESS EXCLUSIVE on turns for the column drops, a catalog change
-- that rewrites nothing; then the table's drop, which removes its foreign
-- keys' triggers on sessions and model_router_parameters, all for the
-- file's one implicit transaction. With the control plane scaled to zero,
-- as above, nothing is waiting.
ALTER TABLE turns
    DROP COLUMN IF EXISTS router_ran_model,
    DROP COLUMN IF EXISTS router_parameters_id,
    DROP COLUMN IF EXISTS router_pick_effort,
    DROP COLUMN IF EXISTS router_pick_model,
    DROP COLUMN IF EXISTS router_reason,
    DROP COLUMN IF EXISTS router_applied,
    DROP COLUMN IF EXISTS router_mode;
DROP TABLE IF EXISTS session_routing;
