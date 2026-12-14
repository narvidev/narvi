-- Reverses the turn_unpriced_steps up. With it goes the whole unpriced
-- record: every step row with a NULL cost is deleted, so the NOT NULL can
-- come back, and every turn's count of unpriced steps is dropped. Priced
-- step rows and turns.cost_usd are untouched. A step deleted here that is
-- replayed afterwards claims its key again: under the previous binary, an
-- OpenCode one adds $0 and a pi one records nothing, as before the up.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary
-- without this version. Do not run it against live pods of a binary that
-- carries it: every query of that binary that returns a whole turn row
-- names unpriced_steps (sqlc writes each SELECT * and RETURNING * out as a
-- column list), so each fails with SQLSTATE 42703 and no turn is created,
-- dispatched or completed until the older binary replaces the pod; and a
-- pod that restarts first applies this version again at boot.
--
-- Locks: turns first, as the up and the control plane take them. The drop
-- is a catalog change under ACCESS EXCLUSIVE on turns. SET NOT NULL is
-- not: it scans the whole of turn_step_costs, under ACCESS EXCLUSIVE on
-- it, to prove no NULL is left -- the DELETE above it removed them, in the
-- same transaction. Both locks are held until the file ends.
--
-- Guarded: IF EXISTS, and the DELETE and SET NOT NULL are no-ops the
-- second time, so it also runs when the up's changes are already gone.
ALTER TABLE turns DROP COLUMN IF EXISTS unpriced_steps;
DELETE FROM turn_step_costs WHERE cost_usd IS NULL;
ALTER TABLE turn_step_costs ALTER COLUMN cost_usd SET NOT NULL;
