-- Reverses the turns_review_mode up. With the column goes what each turn's
-- review covered, and its CHECK. The turns stay, and so does
-- is_review_attempt, which the previous binary reads.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary without
-- this version. Do not run it against live pods of a binary that carries it:
-- every turn it inserts writes the column and every read that returns a
-- whole turn row names it, so each fails with SQLSTATE 42703 until the older
-- binary replaces the pod; and a pod that restarts first applies this
-- version again at boot. Guarded: IF EXISTS, so it also runs when the column
-- is already gone. A catalog change that rewrites nothing, under ACCESS
-- EXCLUSIVE on turns for the file's one implicit transaction.
ALTER TABLE turns DROP CONSTRAINT IF EXISTS turns_review_mode_attempt;
ALTER TABLE turns DROP COLUMN IF EXISTS review_mode;
