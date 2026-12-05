-- Reverses the broken_contract up. With the columns go every follow-up's
-- link to the turn it reminded (a follow-up still open then runs as an
-- ordinary turn, its verdict attributed to itself), every turn's record of
-- the artifact it ended without, and every verdict's evidence on its turn.
-- The turns themselves, and their statuses, stay.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary
-- without this version. Do not run it against live pods of a binary that
-- carries it: every query of that binary that returns a whole turn row
-- names the columns, so each fails with SQLSTATE 42703 and no turn is
-- created, dispatched or completed until the older binary replaces the
-- pod; and a pod that restarts first applies this version again at boot.
-- Guarded: IF EXISTS, so it also runs when they are already gone. Each drop
-- is a catalog change that rewrites nothing, under ACCESS EXCLUSIVE on
-- turns for the file's one implicit transaction.
ALTER TABLE turns DROP CONSTRAINT IF EXISTS turns_reminder_not_attempt;
DROP INDEX IF EXISTS turns_one_reminder_per_turn;
ALTER TABLE turns DROP COLUMN IF EXISTS verdict_posted_at;
ALTER TABLE turns DROP COLUMN IF EXISTS missing_artifact;
ALTER TABLE turns DROP COLUMN IF EXISTS reminder_of;
