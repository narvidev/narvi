-- Technical plan §27.2 (docs/DECISIONS.md "The configuration
-- documents on pi"): the configuration an organization keeps for the
-- agents its sessions run, whatever runtime runs them -- the MCP servers an
-- agent may call and extra instructions appended to its own.
--
-- One document at the global scope and at most one per environment, as
-- opencode_configs (000091) holds OpenCode's: the same two scopes, the same
-- polymorphic scope_target_id (an environments.id, stringified, for scope
-- 'environment'; NULL for 'global'), the same pair of partial unique
-- indexes making "at most one global row, one per environment" structural.
--
-- document is plaintext JSONB, read in full by whoever may edit it, and of
-- a closed shape: a JSON object holding mcpServers, instructions, or both
-- (internal/domain/agentconfig.Parse checks every level before a write).
-- The two CHECKs below hold the top level here too, so no writer stores a
-- setting no runtime of Narvi's delivers. Each write and its audit_log row
-- (agent_config.set, agent_config.deleted) commit together. Every statement
-- here runs again harmlessly.
CREATE TABLE IF NOT EXISTS agent_configs (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    scope            TEXT NOT NULL,
    scope_target_id  TEXT,
    document         JSONB NOT NULL,

    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT agent_configs_scope_known CHECK (scope IN ('environment', 'global')),
    CONSTRAINT agent_configs_scope_target_id_shape CHECK (
        (scope = 'global' AND scope_target_id IS NULL) OR
        (scope = 'environment' AND scope_target_id IS NOT NULL AND scope_target_id <> '')
    ),
    CONSTRAINT agent_configs_document_object CHECK (jsonb_typeof(document) = 'object'),
    CONSTRAINT agent_configs_document_closed CHECK (
        jsonb_typeof(document) <> 'object' OR document - 'mcpServers' - 'instructions' = '{}'::jsonb
    )
);

CREATE UNIQUE INDEX IF NOT EXISTS agent_configs_scoped_uniq
    ON agent_configs (scope, scope_target_id)
    WHERE scope_target_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS agent_configs_global_uniq
    ON agent_configs (scope)
    WHERE scope_target_id IS NULL;
