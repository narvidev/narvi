-- Reverses the turn_interruption up. With the columns goes every turn's
-- record of an interruption: a turn in flight that was interrupted is then
-- re-sent without the interrupted-turn context.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary
-- without this version. Do not run it against live pods of a binary that
-- carries it: every query of that binary that returns a whole turn row
-- names the columns (sqlc writes each SELECT * and RETURNING * out as a
-- column list), so each fails with SQLSTATE 42703 and no turn is created,
-- dispatched or completed until the older binary replaces the pod; and a
-- pod that restarts first applies this version again at boot. Guarded: IF
-- EXISTS, so it also runs when the columns are already gone. Each drop is
-- a catalog change: it rewrites nothing, but takes ACCESS EXCLUSIVE on
-- turns for the file's one implicit transaction, and touches no other
-- table.
ALTER TABLE turns DROP COLUMN IF EXISTS interruption_reason;
ALTER TABLE turns DROP COLUMN IF EXISTS interrupted_at;
ALTER TABLE turns DROP COLUMN IF EXISTS interrupted_gen;
