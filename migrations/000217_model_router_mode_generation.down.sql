-- Reverses the model router mode generation up. With the columns goes the
-- trigger's count of its changes and, on each session the router
-- considered, the count its consideration read. Nothing recorded is lost
-- that the instants do not approximate: model_router_mode_changed_at and
-- session_routing.considered_at stay.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary without
-- this version. Do not run it against live pods of a binary that carries it:
-- its dispatch round reads both columns and its actor and the trigger's
-- route write them, so each fails with SQLSTATE 42703 until the older
-- binary replaces the pod; and a pod that restarts first applies this
-- version again at boot. Guarded: IF EXISTS throughout, so it also runs
-- when they are already gone.
--
-- Locks: ACCESS EXCLUSIVE on session_routing, then on platform_settings,
-- for the column drops, a catalog change that rewrites nothing, for the
-- file's one implicit transaction. With the control plane scaled to zero,
-- as above, nothing is waiting.
ALTER TABLE session_routing
    DROP COLUMN IF EXISTS mode_generation;
ALTER TABLE platform_settings
    DROP COLUMN IF EXISTS model_router_mode_generation;
