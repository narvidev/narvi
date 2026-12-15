-- Technical plan §45.3 and §3.5: an automation's model, and the hold of a
-- launch whose model is not active.
--
--   - automations.model_id: the model every run of the automation names
--     on its first turn, "<provider>/<model id>" as a turn names it; NULL
--     (every automation before this file) means the runtime's default
--     model, as every run used before. Set at creation (POST
--     /api/automations, modelId) and by PUT
--     /api/automations/{automationID}/model, each checked through the
--     model resolver (agentruntime.CheckModel), and audited on the route
--     as automation_model.set, as the runtime is.
--   - automation_model_holds: one row per inactive spell of an
--     automation's model. When a fan-out finds the automation's model is
--     a model added in Settings that is not active at the binary's pin
--     (internal/domain/addedmodel.Status), it gives the invocation's claim
--     back and opens one row here, instead of a failed run: no run, no
--     strike. While a row is open (resolved_at NULL), ListDueForFanOut and
--     the cron pump skip the automation, as they skip a paused one; each
--     fan-out tick first resolves the open rows whose model now reads
--     active, and the held invocations fan out oldest first.
--       - At most one open row per automation
--         (automation_model_holds_one_open_idx): every fan-out's open is
--         an INSERT ... ON CONFLICT DO NOTHING on it, so every held launch
--         of one spell, on any replica, finds the one row. A later spell
--         is a new row.
--       - model_id and reason are the model the hold read and why it is
--         not active (an addedmodel.Status reason: probe_pending,
--         runtime_changed, probe_failed, ...), kept current by each tick
--         while the row is open; pin is the pi version of the binary that
--         opened it.
--       - The decision inbox shows an open row as needs_attention to the
--         automation's creator and to administrators, and the automation's
--         Health names its model and reason, until it resolves.
--
-- To read an automation's spells:
--   SELECT model_id, reason, pin, opened_at, resolved_at
--   FROM automation_model_holds WHERE automation_id = $1 ORDER BY opened_at;
--
-- # Locks
--
-- golang-migrate sends this file as one batch, one implicit transaction.
--   - ALTER TABLE automations ADD COLUMN, a nullable column with no
--     default, is a catalog change that rewrites nothing; it takes ACCESS
--     EXCLUSIVE on automations until the file ends. It waits behind every
--     open transaction that has read or written automations (a fan-out's
--     claim joins it, a close-out locks a row of it), and while it waits
--     every new read and write of automations queues behind it;
--     controlplane/migrate.go sets no lock_timeout.
--   - The CREATE TABLE's foreign key adds referential triggers to
--     automations, under the lock the column's addition already holds.
--   - Both indexes are built on the new, empty table.
--
-- # Rolling deploy
--
-- The previous binary works with both in place:
--   - Every statement it sends names its columns (sqlc writes each
--     SELECT * and RETURNING * out as a column list), so it neither reads
--     nor writes model_id: an automation it creates has none, and a run it
--     launches names no model, so it runs on the runtime's default model
--     even when this release set one. That differs only while replicas are
--     mixed, and only for an automation that names a model.
--   - It never names automation_model_holds: its fan-out does not skip a
--     held automation, so an invocation it claims launches as before
--     this release, on the runtime's default model, and its cron pump
--     fires a held automation's occurrences. Both stop once the last of
--     its replicas does.
--
-- # Rolling back
--
-- Every control-plane boot runs the embedded migrations up
-- (controlplane/migrate.go), and golang-migrate refuses a database whose
-- version it has no file for, so once this file is applied the previous
-- binary cannot boot ("no migration found for version N", N this file's
-- number). With the control plane scaled to zero, either:
--   - keep the models and the spells: `migrate force 201`. The previous
--     binary works with the column and the table, as above (it launches
--     every automation on its runtime's default model and holds none);
--     this file, run again when this release is deployed again, keeps
--     every value and row (IF NOT EXISTS); or
--   - run the down (`migrate goto 201`), which drops the table, every
--     spell with it, and the column, every automation's model with it:
--     each automation runs on its runtime's default model again. audit_log
--     keeps every automation_model.set.
ALTER TABLE automations ADD COLUMN IF NOT EXISTS model_id TEXT;

CREATE TABLE IF NOT EXISTS automation_model_holds (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    automation_id UUID NOT NULL REFERENCES automations(id),
    model_id      TEXT NOT NULL,
    reason        TEXT NOT NULL,
    pin           TEXT NOT NULL,
    opened_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at   TIMESTAMPTZ,
    CONSTRAINT automation_model_holds_resolved_after_opened CHECK (resolved_at IS NULL OR resolved_at >= opened_at)
);

CREATE UNIQUE INDEX IF NOT EXISTS automation_model_holds_one_open_idx
    ON automation_model_holds (automation_id)
    WHERE resolved_at IS NULL;

CREATE INDEX IF NOT EXISTS automation_model_holds_automation_idx
    ON automation_model_holds (automation_id, opened_at);
