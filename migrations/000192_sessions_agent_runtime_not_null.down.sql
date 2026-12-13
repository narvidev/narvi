-- Reverses 000192_sessions_agent_runtime_not_null.up.sql: the column is
-- nullable again, and 000191's NOT VALID CHECK is back, so the database is
-- as 000191 left it and the up runs again over it. The values stay.
--
-- This release's binary reads the column as NOT NULL; nothing writes NULL
-- while the CHECK is there, so it keeps working until 000191's down runs.
-- Run this file with the control plane scaled to zero anyway, then
-- 000191's down, then deploy a binary without 000191.
--
-- Guarded: DROP NOT NULL changes nothing on a nullable column, and the
-- DROP ... IF EXISTS lets the ADD run again over the constraint (this down
-- ran, the recorded version was then forced back to 192, and it runs
-- again). One statement, a catalog change that reads no row: ACCESS
-- EXCLUSIVE on sessions for an instant once granted.
ALTER TABLE sessions
    ALTER COLUMN agent_runtime DROP NOT NULL,
    DROP CONSTRAINT IF EXISTS sessions_agent_runtime_not_null,
    ADD CONSTRAINT sessions_agent_runtime_not_null CHECK (agent_runtime IS NOT NULL) NOT VALID;
