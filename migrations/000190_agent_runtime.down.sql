-- Reverses 000190_agent_runtime.up.sql. With the columns go every
-- session's agent runtime, the runtime and version each turn was
-- dispatched to, and the runtime each sandbox gen's agent stated. Nothing
-- a binary without 000190 reads; a binary with it that runs 000190 again
-- reads every session as OpenCode, every turn as dispatched to no
-- recorded runtime, and every live gen as having stated none, so a pi
-- session's turn waits for, or refuses, a gen until its agent states pi in
-- a new gen's ready.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary without
-- 000190. Do not run it against live pods of a binary that carries 000190,
-- for two reasons:
--   - Every query of that binary that returns a whole session, turn or
--     sandbox row names these columns (sqlc writes each SELECT * and
--     RETURNING * out as a column list): creating and reading sessions,
--     turns and sandboxes among them. After this down each of them fails
--     with SQLSTATE 42703 (column does not exist), so no session is
--     created and no turn is dispatched or completed until the older
--     binary replaces the pod.
--   - A pod that carries 000190 and restarts before the older binary
--     replaces it applies 000190 again at boot, which locks the older
--     binary out again ("no migration found for version 190").
-- Guarded: IF EXISTS, so it also runs when the columns are already gone --
-- this down ran, the recorded version was then forced back to 190, and the
-- down runs again. Each drop is a catalog change: it rewrites nothing, but
-- takes ACCESS EXCLUSIVE on its table for the file's one implicit
-- transaction.
ALTER TABLE sandboxes DROP COLUMN IF EXISTS ready_runtime_name_gen;
ALTER TABLE sandboxes DROP COLUMN IF EXISTS ready_runtime_name;
ALTER TABLE turns DROP COLUMN IF EXISTS runtime_version;
ALTER TABLE turns DROP COLUMN IF EXISTS runtime_name;
ALTER TABLE sessions DROP COLUMN IF EXISTS agent_runtime;
