-- Reverses the sandbox_history_replaced_by up. With the columns go what
-- replaced each gen and when it was last heard from. The rows whose
-- beginning is unknown go too: created_at is NOT NULL again, and no value
-- would be true for them.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary without
-- this version. Do not run it against live pods of a binary that carries it:
-- its UpsertSandboxForSpawn names the columns, so every spawn, restore and
-- resume fails with SQLSTATE 42703 until the older binary replaces the pod;
-- and a pod that restarts first applies this version again at boot. Guarded:
-- it also runs when the columns are already gone.
DELETE FROM sandbox_history WHERE created_at IS NULL;
ALTER TABLE sandbox_history ALTER COLUMN created_at SET NOT NULL;
ALTER TABLE sandbox_history DROP COLUMN IF EXISTS last_seen_at;
ALTER TABLE sandbox_history DROP COLUMN IF EXISTS replaced_by;
