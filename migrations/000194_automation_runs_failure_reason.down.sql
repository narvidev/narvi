-- Reverses 000194_automation_runs_failure_reason.up.sql: the column goes,
-- and every recorded failure reason with it. Run it before 000193's down,
-- with the control plane scaled to zero (000193's down says why).
--
-- Guarded: IF EXISTS, so it also runs after `migrate force 192` kept the
-- column and the version was forced to 194 again. A catalog change that
-- reads no row: ACCESS EXCLUSIVE on automation_runs for an instant once
-- granted.
ALTER TABLE automation_runs DROP COLUMN IF EXISTS failure_reason;
