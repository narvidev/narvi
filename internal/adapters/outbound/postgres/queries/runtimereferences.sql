-- Queries backing the control plane's runtime-references subcommand
-- (technical plan §45.3, internal/app/runtimereferences): every stored
-- model and effort a turn on pi would run on, with who it belongs to. Read
-- in one read-only transaction; each lists only the rows that name a model
-- or an effort, since a row naming neither runs on pi's default model at
-- its default level.

-- name: ListPendingTurnModelReferences :many
-- Every turn not yet handed to a sandbox (pending) that names a model or
-- an effort, with its session's creator, oldest first: the dispatch gate
-- reads it when the turn is dispatched.
SELECT t.id, t.session_id, t.model_id, t.effort,
       s.created_by AS owner_id, u.primary_email AS owner_email, u.display_name AS owner_name
FROM turns t
JOIN sessions s ON s.id = t.session_id
LEFT JOIN users u ON u.id = s.created_by
WHERE t.status = 'pending'
  AND (t.model_id IS NOT NULL OR t.effort IS NOT NULL)
ORDER BY t.created_at, t.id;

-- name: ListSessionBuildModelReferences :many
-- Every session not archived whose build model or build effort is set,
-- with its creator, oldest first: the build turn a plan's approval creates
-- runs on them.
SELECT s.id, s.build_model_id, s.build_effort,
       s.created_by AS owner_id, u.primary_email AS owner_email, u.display_name AS owner_name
FROM sessions s
LEFT JOIN users u ON u.id = s.created_by
WHERE NOT s.archived
  AND (s.build_model_id IS NOT NULL OR s.build_effort IS NOT NULL)
ORDER BY s.created_at, s.id;

-- name: ListWorkflowStepModelReferences :many
-- Every workflow step that names a model or an effort, with its
-- definition, by definition then step order: a workflow run's turn for
-- that step runs on them. A definition records no creator.
SELECT st.id, st.step_order, st.model_id, st.effort,
       d.id AS workflow_definition_id, d.name AS workflow_name, d.is_built_in
FROM workflow_step_definitions st
JOIN workflow_definitions d ON d.id = st.workflow_definition_id
WHERE st.model_id IS NOT NULL OR st.effort IS NOT NULL
ORDER BY d.name, d.id, st.step_order, st.id;

-- name: ListAutomationModelReferences :many
-- Every automation that names a model, active or paused, with its owner,
-- by name: its runs' first turn runs on it. An automation stores no
-- effort.
SELECT a.id, a.name, a.model_id,
       a.created_by AS owner_id, u.primary_email AS owner_email, u.display_name AS owner_name
FROM automations a
LEFT JOIN users u ON u.id = a.created_by
WHERE a.model_id IS NOT NULL
ORDER BY a.name, a.id;

-- name: ListSandboxSecretNames :many
-- Every sandbox secret's name with its scope, by scope then target then
-- name: the subcommand names the ones the sandbox agent drops. Never a
-- value, encrypted or not.
SELECT s.id, s.scope, s.scope_target_id, s.name
FROM sandbox_secrets s
ORDER BY s.scope, s.scope_target_id NULLS FIRST, s.name;

-- name: ListAutomationEnvVarNames :many
-- Every automation's environment variable names, with its owner, by
-- automation then in the order stored: the subcommand names the ones the
-- sandbox agent drops. Never a value.
SELECT a.id, a.name AS automation_name, (v.entry->>'name')::text AS env_var_name,
       a.created_by AS owner_id, u.primary_email AS owner_email, u.display_name AS owner_name
FROM automations a
CROSS JOIN LATERAL jsonb_array_elements(
    CASE WHEN jsonb_typeof(a.env_vars) = 'array' THEN a.env_vars ELSE '[]'::jsonb END
) WITH ORDINALITY AS v(entry, position)
LEFT JOIN users u ON u.id = a.created_by
WHERE v.entry->>'name' IS NOT NULL
ORDER BY a.name, a.id, v.position;

-- name: ListAgentConfigSecretNames :many
-- Every sandbox secret an agent configuration document names for an MCP
-- server, by scope then target, server and value: the subcommand names the
-- references no session resolves. The document's literal values are never
-- read.
SELECT c.id, c.scope, c.scope_target_id, s.server_name::text AS server_name,
       r.value_kind::text AS value_kind, r.value_name::text AS value_name, (r.reference->>'secret')::text AS secret_name
FROM agent_configs c
CROSS JOIN LATERAL jsonb_each(
    CASE WHEN jsonb_typeof(c.document->'mcpServers') = 'object' THEN c.document->'mcpServers' ELSE '{}'::jsonb END
) AS s(server_name, server)
CROSS JOIN LATERAL (
    SELECT 'env' AS value_kind, e.value_name, e.reference
    FROM jsonb_each(CASE WHEN jsonb_typeof(s.server->'secretEnv') = 'object' THEN s.server->'secretEnv' ELSE '{}'::jsonb END) AS e(value_name, reference)
    UNION ALL
    SELECT 'header', h.value_name, h.reference
    FROM jsonb_each(CASE WHEN jsonb_typeof(s.server->'secretHeaders') = 'object' THEN s.server->'secretHeaders' ELSE '{}'::jsonb END) AS h(value_name, reference)
) AS r
WHERE r.reference->>'secret' IS NOT NULL
ORDER BY c.scope, c.scope_target_id NULLS FIRST, s.server_name, r.value_kind, r.value_name;

-- name: ListCloudIdentityBindingEnvVarNames :many
-- The variable every generic cloud identity binding publishes its token's
-- path under, by scope then target: the subcommand names the ones the
-- sandbox agent refuses, leaving the binding out.
SELECT b.id, b.scope, b.scope_target_id, (b.params->>'envVar')::text AS env_var_name
FROM cloud_identity_bindings b
WHERE b.kind = 'generic' AND b.params->>'envVar' IS NOT NULL
ORDER BY b.scope, b.scope_target_id NULLS FIRST, b.id;

-- name: ListClusterBindingSecretNames :many
-- The sandbox secret every static cluster binding reads its kubeconfig
-- from, by environment: the subcommand names the ones no session resolves.
SELECT b.id, b.environment_id, b.name AS cluster_name, (b.params->>'secretName')::text AS secret_name
FROM cluster_bindings b
WHERE b.auth_kind = 'static' AND b.params->>'secretName' IS NOT NULL
ORDER BY b.environment_id, b.id;
