-- turn_step_costs_unpriced_session_idx: backs the session guard's read of
-- whether a session has unpriced spend (GetSessionGuardFacts'
-- has_unpriced_steps, queries/sessionguard.sql), made before every turn
-- the guard admits and again before a queued turn is dispatched
-- (technical plan §40.1's fourth item): EXISTS over the session's
-- turn_step_costs rows whose cost is NULL.
--
-- A NULL cost on a step row means that step was unpriced, never "not yet"
-- (000197): its tokens arrived without a cost above zero, as a step's do on
-- a model with no price here, or when it ends before its cost is known. The
-- guard never folds such a step into the spend it compares with the cap; it
-- reads only whether one exists, so a capped session is told once, by a
-- persisted warning, that part of its spend is outside the cap.
--
-- No index answers the read today: turn_step_costs has its primary key,
-- (session_id, step_id), and turn_step_costs_turn_id_idx (000099). Through
-- the first, the read walks every step row of the session from the heap to
-- test its cost -- one a step, unbounded on a long review session. This
-- index holds the unpriced rows alone, keyed by session, so the read is one
-- probe of it, whatever the session's length or the table's.
-- sessionguard_plan_integration_test.go measures the read.
--
-- # What it costs a write
--
-- turn_step_costs takes one insert a step (RecordTurnStepCost,
-- RecordTurnUnpricedStep), and no statement updates it or deletes from it
-- (000197's down aside). A priced row's insert evaluates the predicate
-- and adds nothing here; an unpriced row's adds one entry, a descent of an
-- index that holds only the unpriced rows.
--
-- # A plain build, not CONCURRENTLY
--
-- This builds the index in the migration's own transaction and holds a
-- SHARE lock on turn_step_costs for the whole build, so every step cost
-- written meanwhile -- priced or unpriced, across all sessions, inside the
-- session actor's event transaction -- waits until it ends. The build scans
-- the whole table whatever the partial predicate, so the stall grows
-- linearly with the table, and more on a cold cache; with no lock_timeout,
-- a transaction already holding ROW EXCLUSIVE on turn_step_costs when the
-- build starts delays its lock, with every later step cost queued behind
-- it. turn_step_costs holds one narrow row a step, far fewer than events
-- (one a streamed frame), and 000144 measured 3M events rows in about
-- 0.6 s.
--
-- CREATE INDEX CONCURRENTLY is not safe under this runner, for the reason
-- 000144 gives: golang-migrate serializes migrators with a blocking
-- pg_advisory_lock, a migrator waiting there holds a snapshot, and a
-- concurrent build waits for every older snapshot -- a deadlock Postgres
-- breaks by cancelling the build (an INVALID index, this version dirty,
-- every control plane refusing to boot) or the waiter (its boot fails). A
-- fresh install of deploy/control-plane (replicas: 2) runs two migrators at
-- once. A plain build takes no snapshot wait, so the waiter simply waits.
--
-- # Operator guidance for a large turn_step_costs table
--
-- To avoid the stall, build the index concurrently yourself before
-- deploying this version, from psql, while no control plane is starting:
--
--   CREATE INDEX CONCURRENTLY IF NOT EXISTS turn_step_costs_unpriced_session_idx
--       ON turn_step_costs (session_id) WHERE cost_usd IS NULL;
--
-- then check it is valid:
--
--   SELECT indisvalid FROM pg_index WHERE indexrelid = 'turn_step_costs_unpriced_session_idx'::regclass;
--
-- This migration then finds the valid index and builds nothing, and takes
-- no lock on turn_step_costs: the block below looks the index up in the
-- catalog and runs the CREATE only when there is none. (A bare CREATE INDEX
-- IF NOT EXISTS would not do: it queues for the SHARE lock on
-- turn_step_costs before it sees that the index exists, so it would still
-- wait behind every open step-cost write, and stall every new one behind
-- it.) If that concurrent build fails it leaves an INVALID index behind,
-- which the block below drops so the index is rebuilt here, in this
-- transaction -- or drop it yourself (DROP INDEX CONCURRENTLY
-- turn_step_costs_unpriced_session_idx) and retry the concurrent build
-- first.
--
-- # An INVALID leftover
--
-- A name check alone would keep an INVALID index of this name -- one a
-- failed concurrent build left -- and Postgres never plans with an invalid
-- index, so every guard read would walk the session's step rows through
-- the heap instead. It is dropped first, in the same transaction, and built
-- again. That plain drop takes ACCESS EXCLUSIVE on turn_step_costs, held to
-- the end of the transaction, so through the rebuild nothing reads or
-- writes the table: the guard's read and every step cost wait.
--
-- # Rolling deploy
--
-- The previous binary works with the index present: it adds no column and
-- changes no statement's result, only the plans the planner may choose,
-- and nothing of it reads turn_step_costs. During the overlap its pods
-- admit and dispatch turns without the warning; a pod of this release
-- writes it at the session's next admission or unpriced step.
--
-- # Rolling back
--
-- Every control-plane boot runs the embedded migrations up
-- (controlplane/migrate.go), and golang-migrate refuses a database whose
-- version it has no file for. So once this migration is applied, the
-- previous binary cannot boot ("no migration found for version 198"). A
-- rollback therefore takes one of two steps first, with the control plane
-- scaled to zero:
--   - Keep the index: with the golang-migrate CLI, `migrate force 197`. The
--     previous binary then boots, and works with the index present as
--     above. When this release is deployed again, this file runs again and
--     keeps the valid index.
--   - Drop it: run this migration's down (goto 197) with this release's
--     migrations. The down file says what it removes.
-- Nothing else needs undoing: no column, timer kind or event type is added.
-- The warnings this release wrote stay in the session's events, as every
-- warning does; the previous binary reads them as any other.
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_index
        WHERE indexrelid = to_regclass('turn_step_costs_unpriced_session_idx') AND NOT indisvalid
    ) THEN
        DROP INDEX turn_step_costs_unpriced_session_idx;
    END IF;
    IF to_regclass('turn_step_costs_unpriced_session_idx') IS NULL THEN
        CREATE INDEX turn_step_costs_unpriced_session_idx
            ON turn_step_costs (session_id)
            WHERE cost_usd IS NULL;
    END IF;
END $$;
