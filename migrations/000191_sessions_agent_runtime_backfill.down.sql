-- Reverses 000191_sessions_agent_runtime_backfill.up.sql: the constraint
-- and the default go. The values stay: every session the up wrote
-- 'opencode' into ran on OpenCode, so they are true, and every reader takes
-- NULL for OpenCode anyway. After it a binary older than 000190 inserts
-- NULL again, which 000190's binary reads as OpenCode.
--
-- Run 000192's down first. Guarded: IF EXISTS, so it also runs when the
-- constraint is already gone (this down ran, the recorded version was then
-- forced back to 191, and the down runs again). Each statement is a
-- catalog change that reads no row, and takes ACCESS EXCLUSIVE on sessions
-- for the file's one implicit transaction, an instant once granted.
ALTER TABLE sessions DROP CONSTRAINT IF EXISTS sessions_agent_runtime_not_null;
ALTER TABLE sessions ALTER COLUMN agent_runtime DROP DEFAULT;
