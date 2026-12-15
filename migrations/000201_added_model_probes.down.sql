-- Reverses the added_model_probes up: drops sandboxes.models_file_gen,
-- sessions.added_model_probe_id (its foreign key with it) and the
-- added_model_probes table. EVERY PROBE AND VERDICT IS LOST: every added
-- model reads probe_pending again, and a binary that carries the up probes
-- each one again once it runs. The verdicts stay in audit_log
-- (added_model.probe_verdict). A probe session itself is kept, as any
-- session: it no longer names its probe.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary
-- without this version. Do not run it against live pods of a binary that
-- carries it: every query of that binary that returns a whole session or
-- sandbox row names the dropped columns (sqlc writes each SELECT * and
-- RETURNING * out as a column list), so each fails with SQLSTATE 42703 and
-- no session is read, created or advanced until the older binary replaces
-- the pod; and a pod that restarts first applies this version again at
-- boot.
--
-- Locks: the column drops take ACCESS EXCLUSIVE on sessions and sandboxes,
-- and the table's drop its referenced tables' (added_models, users,
-- sessions) for the file's one implicit transaction: an instant once
-- granted, no rewrite, no scan.
--
-- Guarded: IF EXISTS, so it also runs when they are already gone.
ALTER TABLE sandboxes DROP COLUMN IF EXISTS models_file_gen;
ALTER TABLE sessions DROP COLUMN IF EXISTS added_model_probe_id;
DROP TABLE IF EXISTS added_model_probes;
