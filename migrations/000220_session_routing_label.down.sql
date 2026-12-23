-- Reverses the session routing label up. The readout's two indexes go
-- first: the labelled sessions' names label_level, and neither serves a
-- binary without this version. With the columns goes every calibration
-- label an administrator set; nothing a session ran depends on them. Each
-- label is also in audit_log (model_router.session_labelled, the level
-- before and after), from which they can be rebuilt. Record them first if
-- they matter:
--   SELECT session_id, label_level, labelled_at, labelled_by
--   FROM session_routing WHERE label_level IS NOT NULL;
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary without
-- this version. Do not run it against live pods of a binary that carries it:
-- its label route and its readout read and write these columns, and its
-- session read reads them, so each fails with SQLSTATE 42703 until the
-- older binary replaces the pod; and a pod that restarts first applies this
-- version again at boot. Guarded: IF EXISTS throughout, so it also runs
-- when they are already gone.
--
-- Locks: ACCESS EXCLUSIVE on session_routing for the index and column
-- drops, catalog changes that rewrite nothing, the last of which also
-- removes the foreign key's triggers on users, for the file's one implicit
-- transaction. With the control plane scaled to zero, as above, nothing is
-- waiting.
DROP INDEX IF EXISTS session_routing_labelled_considered_idx;
DROP INDEX IF EXISTS session_routing_parameters_considered_idx;

ALTER TABLE session_routing
    DROP CONSTRAINT IF EXISTS session_routing_label_rated,
    DROP CONSTRAINT IF EXISTS session_routing_label_shape,
    DROP COLUMN IF EXISTS labelled_by,
    DROP COLUMN IF EXISTS labelled_at,
    DROP COLUMN IF EXISTS label_level;
