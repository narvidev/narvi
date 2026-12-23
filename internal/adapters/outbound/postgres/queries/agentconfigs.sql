-- Queries backing AgentConfigStore (technical plan §27.2, migrations/
-- 000215_agent_configs.up.sql): one agent configuration document at the
-- global scope and at most one per environment. Two statements per write,
-- one per scope, as opencodeconfigs.sql has them: the two scopes are kept
-- unique by two different partial unique indexes, and an ON CONFLICT
-- clause names one arbiter.

-- name: UpsertEnvironmentAgentConfig :one
-- Creates or replaces one environment's document: PUT /api/environments/
-- {environmentID}/agent-config.
INSERT INTO agent_configs (scope, scope_target_id, document)
VALUES ('environment', $1, $2)
ON CONFLICT (scope, scope_target_id) WHERE scope_target_id IS NOT NULL
DO UPDATE SET document = EXCLUDED.document, updated_at = now()
RETURNING *;

-- name: UpsertGlobalAgentConfig :one
-- Creates or replaces the global document: PUT /api/agent-config.
INSERT INTO agent_configs (scope, scope_target_id, document)
VALUES ('global', NULL, $1)
ON CONFLICT (scope) WHERE scope_target_id IS NULL
DO UPDATE SET document = EXCLUDED.document, updated_at = now()
RETURNING *;

-- name: GetEnvironmentAgentConfig :one
-- pgx.ErrNoRows: the environment has no document, an ordinary state.
SELECT * FROM agent_configs WHERE scope = 'environment' AND scope_target_id = $1;

-- name: GetGlobalAgentConfig :one
-- pgx.ErrNoRows: there is no global document, an ordinary state.
SELECT * FROM agent_configs WHERE scope = 'global' AND scope_target_id IS NULL;

-- name: DeleteEnvironmentAgentConfig :one
-- The deleted row, so its audit row names it; pgx.ErrNoRows when there was
-- none.
DELETE FROM agent_configs WHERE scope = 'environment' AND scope_target_id = $1
RETURNING *;

-- name: DeleteGlobalAgentConfig :one
-- Same as DeleteEnvironmentAgentConfig, for the global document.
DELETE FROM agent_configs WHERE scope = 'global' AND scope_target_id IS NULL
RETURNING *;

-- name: ListAgentConfigsForDelivery :many
-- The sandbox delivery route's one read (POST /sessions/{sessionID}/
-- agent-config): the global document and the session's environment's, 0,
-- 1 or 2 rows, split by scope by the caller and merged by the sandbox agent
-- (agentconfig.Merge). environment_id is NULL for a session with no
-- environment, which matches no environment row.
SELECT * FROM agent_configs
WHERE scope = 'global'
   OR (scope = 'environment' AND scope_target_id IS NOT NULL AND scope_target_id = sqlc.narg('environment_id'));
