-- Reverses 000195_sandbox_counter_review_pin.up.sql: the columns go, and
-- every gen's record of its counter-reviewer with them. Run it after
-- 000196's down.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary without
-- 000195. Do not run it against live pods of a binary that carries 000195:
-- every query of that binary that returns a whole sandbox row names the
-- columns (sqlc writes each SELECT * and RETURNING * out as a column list),
-- so each fails with SQLSTATE 42703 and no sandbox is spawned or read until
-- the older binary replaces the pod.
--
-- Guarded: IF EXISTS, so it also runs when the columns are already gone,
-- after `migrate force 194` kept them and the version was forced back over
-- this file. The drops are catalog changes that read no row: ACCESS
-- EXCLUSIVE on sandboxes for the file's one implicit transaction, an
-- instant once granted, and no other table.
ALTER TABLE sandboxes DROP COLUMN IF EXISTS counter_review_pin_gen;
ALTER TABLE sandboxes DROP COLUMN IF EXISTS counter_reviewer_model;
ALTER TABLE sandboxes DROP COLUMN IF EXISTS counter_review_pin;
