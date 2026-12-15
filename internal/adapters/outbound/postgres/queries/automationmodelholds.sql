-- Queries backing an automation's model holds (technical plan §45.3 and
-- §3.5, migrations/000202_automation_model_holds.up.sql): one row per
-- inactive spell of an automation's model, at most one open
-- (resolved_at NULL) per automation.

-- name: OpenAutomationModelHold :execrows
-- Opens automationID's hold on modelID, not active for reason at the
-- binary's pin, unless one is already open: an INSERT ... ON CONFLICT DO
-- NOTHING on automation_model_holds_one_open_idx, so every held launch of
-- one spell, on any replica, finds the one row. 1 when this call opened
-- the spell, 0 when it was already open.
INSERT INTO automation_model_holds (automation_id, model_id, reason, pin)
VALUES (sqlc.arg('automation_id'), sqlc.arg('model_id'), sqlc.arg('reason'), sqlc.arg('pin'))
ON CONFLICT (automation_id) WHERE resolved_at IS NULL DO NOTHING;

-- name: ListOpenAutomationModelHoldsForRelease :many
-- Every open hold, with its automation's runtime and model as they are
-- now, oldest first: the release pass (app/automation's PumpOnce) reads
-- each model through the resolver and resolves the hold of each that now
-- reads active. Unbounded: one row per held automation at most.
SELECT h.id, h.automation_id, h.model_id, h.reason,
       a.agent_runtime AS automation_runtime, a.model_id AS automation_model_id
FROM automation_model_holds h
JOIN automations a ON a.id = h.automation_id
WHERE h.resolved_at IS NULL
ORDER BY h.opened_at, h.id;

-- name: ResolveAutomationModelHold :execrows
-- Ends a spell: the hold's model reads active at the binary's pin. A
-- compare-and-swap on the row still being open, so two replicas' passes
-- resolve it once. 0 when it was already resolved.
UPDATE automation_model_holds
SET resolved_at = now()
WHERE id = sqlc.arg('id') AND resolved_at IS NULL;

-- name: RefreshAutomationModelHold :execrows
-- Keeps an open hold's model and reason current while its spell lasts (a
-- probe that started, failed, or the automation's model changed to
-- another that is not active either): the same spell, never a new one. 0
-- when the hold is resolved or already says so.
UPDATE automation_model_holds
SET model_id = sqlc.arg('model_id'),
    reason = sqlc.arg('reason')
WHERE id = sqlc.arg('id') AND resolved_at IS NULL
  AND (model_id, reason) IS DISTINCT FROM (sqlc.arg('model_id')::text, sqlc.arg('reason')::text);

-- name: ListOpenAutomationModelHolds :many
-- The open holds of the automations ids names: an automation's Health on
-- the REST routes (Automation.heldModelId and heldReason).
SELECT * FROM automation_model_holds
WHERE resolved_at IS NULL AND automation_id = ANY(sqlc.arg('automation_ids')::uuid[]);

-- name: ListOpenAutomationModelHoldsForInbox :many
-- The decision inbox's held automations (needs_attention), oldest spell
-- first, at most row_limit: every open hold for an administrator
-- (created_by NULL), and those of the automations created_by created for
-- anyone else.
SELECT h.id, h.automation_id, h.model_id, h.reason, h.opened_at, a.name AS automation_name
FROM automation_model_holds h
JOIN automations a ON a.id = h.automation_id
WHERE h.resolved_at IS NULL
  AND (sqlc.narg('created_by')::uuid IS NULL OR a.created_by = sqlc.narg('created_by'))
ORDER BY h.opened_at, h.id
LIMIT sqlc.arg('row_limit');
