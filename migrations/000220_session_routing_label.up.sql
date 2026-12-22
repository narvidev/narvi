-- Technical plan §50.6 (Step 274): an administrator's calibration label on
-- a session the model router rated, the level the session's work truly
-- was, from which the readout suggests calibration factors
-- (modelrouter.SuggestFactors).
--
--   - session_routing.label_level: XS to XL, NULL while unlabelled.
--   - session_routing.labelled_at: when the label was last set, NULL
--     exactly while label_level is (session_routing_label_shape).
--   - session_routing.labelled_by: who set it, NULL once that user is
--     deleted.
--
-- Only a session whose rater stated a distribution can be labelled
-- (session_routing_label_rated): a label is read against that statement,
-- and Go also refuses a statement the decision itself refused
-- (modelrouter.Stated). Each label's audit_log row
-- (model_router.session_labelled, resource session/<id>) names the level
-- before and after, so the history of a label is the audit log's.
--
-- Nothing a session runs reads these columns: the label changes no
-- decision, no pick and no turn.
--
-- # Existing rows
--
-- Every session reads unlabelled; nothing is backfilled.
--
-- # Locks
--
-- One ALTER of session_routing under ACCESS EXCLUSIVE for the file's one
-- implicit transaction: three nullable columns with no default, then the
-- three CHECKs and the foreign key, each validated by a scan of
-- session_routing (one row per session considered, every new column NULL,
-- so each check passes); the foreign key takes SHARE ROW EXCLUSIVE on
-- users. Every dispatch round that reads or writes session_routing waits
-- for it, behind any open transaction that touched either table, since
-- controlplane/migrate.go sets no lock_timeout.
--
-- # Rolling deploy
--
-- The previous binary names its columns (sqlc writes each SELECT *,
-- sqlc.embed and RETURNING * out as a column list): it never reads the new
-- ones, and has no route that writes them.
--
-- # Rolling back
--
-- The previous binary cannot boot on this version ("no migration found for
-- version 220"). With the control plane scaled to zero, either keep the
-- columns (`migrate force` to the version before this one; this file, run
-- again, keeps them and their labels) or run the down, which drops them
-- with every label.
ALTER TABLE session_routing
    ADD COLUMN IF NOT EXISTS label_level TEXT
        CONSTRAINT session_routing_label_level_known CHECK (label_level IN ('XS', 'S', 'M', 'L', 'XL')),
    ADD COLUMN IF NOT EXISTS labelled_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS labelled_by UUID REFERENCES users(id) ON DELETE SET NULL;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'session_routing_label_shape') THEN
        ALTER TABLE session_routing
            ADD CONSTRAINT session_routing_label_shape CHECK ((label_level IS NULL) = (labelled_at IS NULL));
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'session_routing_label_rated') THEN
        ALTER TABLE session_routing
            ADD CONSTRAINT session_routing_label_rated CHECK (label_level IS NULL OR raw_distribution IS NOT NULL);
    END IF;
END $$;
