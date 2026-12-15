-- Technical plan §45.3: the probe of a model added in Settings
-- (migrations/000200's added_models). A model becomes active at a pin only
-- once a probe at its current revision, run at that pin, passed: a
-- session the control plane creates with no creator, on pi, in the row's
-- probe repository, with one turn per declared effort, whose turns
-- completed with a priced step (and, for the first, a read-only tool call
-- that succeeded). Whether a model is active is still never stored:
-- internal/domain/addedmodel.Status derives it from the row and these
-- probes on every read.
--
--   - added_model_probes: one row per probe, at one revision of one model.
--       - queued_for_version is the pin of the binary that queued it; only
--         a binary at that pin runs it (internal/app/modelprobe), so a
--         rolling deploy's two binaries each probe at their own pin.
--       - runtime_name and runtime_version are the probe's turns' own
--         (turns.runtime_name and runtime_version, stamped at dispatch),
--         NULL until a verdict is written: Status reads a finished probe
--         at the pin its turns ran on.
--       - trigger is why it was queued: added, edited (an edit, a default
--         picked, a restore, a confirmation of an edit's prices) and
--         requested (an administrator's "Probe again"), each with the
--         administrator who wrote it in requested_by; runtime_changed and
--         retry, the runner's own, automatic, held by the autonomy freeze,
--         with none. requested_by never decides whose credentials the
--         probe uses: its session has no creator.
--       - status follows internal/domain/addedmodel's probe machine:
--         queued -> running -> passed | failed | inconclusive, and queued
--         or running -> superseded (a newer revision, a retire). reason is
--         a failed probe's verdict or why it was inconclusive;
--         kept_efforts and removed_efforts ({"xhigh": "refused"}) a
--         passed one's.
--       - not_before holds a retry until its backoff ends.
--       - At most one queued or running probe per (model, revision, pin)
--         (added_model_probes_one_open_idx): every replica's queue is an
--         INSERT ... ON CONFLICT DO NOTHING on it, so they queue one.
--   - sessions.added_model_probe_id: the probe a session runs, NULL for
--     every other session. The dispatch gate admits a probe session's
--     turn on its probed model, at a declared effort, while its probe
--     runs, and nothing else beyond what any session may run.
--   - sandboxes.models_file_gen: the gen whose latest ready advertised
--     capabilities.modelsFile (contracts 1.44.0), recorded as
--     review_checkout_gen is: a probe turn carries its model's models-file
--     entry, and is sent only to such a gen.
--
-- Every verdict is one audit_log row with no actor
-- (added_model.probe_verdict) in the transaction that writes it.
--
-- To read the probes of a model:
--   SELECT revision, queued_for_version, runtime_version, trigger, status,
--          reason, kept_efforts, removed_efforts, session_id, finished_at
--   FROM added_model_probes WHERE added_model_id = $1 ORDER BY created_at;
--
-- # Locks
--
-- golang-migrate sends this file as one batch, one implicit transaction.
--   - The CREATE TABLE's foreign keys add referential triggers to
--     added_models, users and sessions, taking SHARE ROW EXCLUSIVE on each
--     until the file ends: their writes wait, their reads do not.
--   - The two ALTER TABLE sessions statements and the one on sandboxes
--     are catalog changes (a nullable column with no default rewrites
--     nothing) that take ACCESS EXCLUSIVE on sessions and on sandboxes
--     until the file ends. Each waits behind every open transaction that
--     has read or written the table -- every session actor's transaction
--     holds its session row -- and while it waits every new read and write
--     of it queues behind it; controlplane/migrate.go sets no
--     lock_timeout.
--   - The foreign key on sessions is added NOT VALID, then validated: the
--     validation reads every session once, under the ACCESS EXCLUSIVE the
--     column's addition already holds, and finds no value to check (the
--     column was added NULL in this same file). Held for that one scan of
--     sessions.
--
-- # Rolling deploy
--
-- The previous binary works with all of it in place:
--   - Every statement it sends names its columns (sqlc writes each
--     SELECT * and RETURNING * out as a column list), so it neither reads
--     nor writes the two new columns, and a session it creates has no
--     probe; it records no models_file_gen, so a gen whose ready it
--     recorded reads as not advertising the models file, and this
--     release's probe turn is not sent to it (the turn is refused naming
--     why, and the probe retries).
--   - It never names added_model_probes. Its POST .../probe still answers
--     202 with nothing queued; this release's replicas queue and run the
--     probes.
--
-- # Rolling back
--
-- Every control-plane boot runs the embedded migrations up
-- (controlplane/migrate.go), and golang-migrate refuses a database whose
-- version it has no file for, so once this file is applied the previous
-- binary cannot boot ("no migration found for version N", N this file's
-- number). With the control plane scaled to zero, either:
--   - keep the probes: `migrate force 200`. The previous binary works with
--     the table and the columns, as above; this file, run again when this
--     release is deployed again, keeps every row and value (IF NOT
--     EXISTS); or
--   - run the down (`migrate goto 200`), which drops the table, every
--     probe and verdict with it, and both columns: every added model then
--     reads probe_pending again, and is probed again once this release
--     runs. audit_log keeps every verdict.
CREATE TABLE IF NOT EXISTS added_model_probes (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    added_model_id     UUID NOT NULL REFERENCES added_models(id),
    revision           INTEGER NOT NULL
        CONSTRAINT added_model_probes_revision_positive CHECK (revision >= 1),
    runtime_name       TEXT,
    runtime_version    TEXT,
    queued_for_version TEXT NOT NULL,
    trigger            TEXT NOT NULL
        CONSTRAINT added_model_probes_trigger_known CHECK (trigger IN ('added', 'edited', 'requested', 'runtime_changed', 'retry')),
    requested_by       UUID REFERENCES users(id),
    status             TEXT NOT NULL DEFAULT 'queued'
        CONSTRAINT added_model_probes_status_known CHECK (status IN ('queued', 'running', 'passed', 'failed', 'inconclusive', 'superseded')),
    reason             TEXT,
    kept_efforts       TEXT[],
    removed_efforts    JSONB,
    session_id         UUID REFERENCES sessions(id),
    not_before         TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at         TIMESTAMPTZ,
    finished_at        TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS added_model_probes_one_open_idx
    ON added_model_probes (added_model_id, revision, queued_for_version)
    WHERE status IN ('queued', 'running');

CREATE INDEX IF NOT EXISTS added_model_probes_model_idx
    ON added_model_probes (added_model_id, revision, runtime_version, finished_at DESC);

ALTER TABLE sessions ADD COLUMN IF NOT EXISTS added_model_probe_id UUID;
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'sessions_added_model_probe_id_fkey') THEN
        ALTER TABLE sessions ADD CONSTRAINT sessions_added_model_probe_id_fkey
            FOREIGN KEY (added_model_probe_id) REFERENCES added_model_probes(id) NOT VALID;
    END IF;
END $$;
ALTER TABLE sessions VALIDATE CONSTRAINT sessions_added_model_probe_id_fkey;

ALTER TABLE sandboxes ADD COLUMN IF NOT EXISTS models_file_gen INTEGER;
