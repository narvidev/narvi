-- Queries backing AutomationStore ("automations: engine", §3.5;
-- "automations: triggers & extras", §8.4), migrations/
-- 000051_automations.up.sql, migrations/
-- 000055_automations_triggers_and_extras.up.sql.

-- name: CreateAutomation :one
-- §8.4's own real caller: httpapi.CreateAutomation (POST
-- /api/automations). trigger_type/trigger_config/webhook_token_hash back
-- this Step's own condition builder; sandbox_path_scope/
-- sandbox_mock_configured/sandbox_contracts_path back §8.4's own
-- "sandboxSettings honored on automation sessions"; env_vars back
-- §8.4's own "per-automation env vars" (plain config, never a secret --
-- see internal/domain/automation/doc.go's own deferral writeup).
-- agent_runtime (technical plan §45.3, migrations/000193) is the runtime
-- every run launches on, already resolved by the caller through the
-- deployment's offer -- the request's, else the deployment's default --
-- and never resolved again at launch. model_id (migrations/000202) is the
-- model every run's first turn names, NULL for the runtime's default,
-- already checked by the caller through the model resolver.
INSERT INTO automations (
    name, prompt, repos, created_by,
    trigger_type, trigger_config, webhook_token_hash,
    sandbox_path_scope, sandbox_mock_configured, sandbox_contracts_path,
    env_vars, agent_runtime, model_id
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
RETURNING *;

-- name: GetAutomation :one
SELECT * FROM automations
WHERE id = $1;

-- name: GetAutomationByWebhookTokenHash :one
-- Backs the webhook trigger's own inbound-auth lookup (internal/adapters/
-- inbound/httpapi's own automationwebhook.go): the presented bearer token
-- is hashed (platform.HashToken, the SAME convention ws_tokens.token_hash
-- already establishes) and looked up directly -- never a table scan
-- comparing a plaintext token against every row, and never comparing an
-- unhashed value against webhook_token_hash.
SELECT * FROM automations
WHERE webhook_token_hash = $1;

-- name: ListAutomations :many
-- Backs GET /api/automations (§8.4's own "creator/status
-- filters"). Both filters are OPTIONAL and independent -- sqlc.narg's own
-- "IS NULL OR" idiom means an absent (nil) filter matches every row, a
-- present one narrows -- so this single query serves "all automations",
-- "my automations" (createdBy set), "only paused" (status set), or both
-- combined, with no dynamic SQL string-building on the Go side. Unbounded
-- (no pagination), matching this codebase's own established "expected to
-- stay small" precedent for a workspace-wide list (ListMembers's own
-- identical shape).
SELECT * FROM automations
WHERE (sqlc.narg('created_by')::uuid IS NULL OR created_by = sqlc.narg('created_by'))
  AND (sqlc.narg('status')::automation_status IS NULL OR status = sqlc.narg('status'))
ORDER BY created_at DESC;

-- name: ListActiveCronAutomations :many
-- Backs the cron trigger pump's own per-tick scan (app/automation's own
-- new triggerpump.go) -- every active, cron-triggered automation, oldest
-- last_cron_fired_at first (NULLS FIRST: an automation that has never
-- fired at all is always evaluated before one that has, on a tie, though
-- in practice each row is evaluated every tick regardless of this
-- ordering -- this just keeps output deterministic for tests).
--
-- An automation with an open model hold (automation_model_holds,
-- migrations/000202: its model is not active) is skipped as a paused one
-- is: none of its fires is claimed, so last_cron_fired_at stays where it
-- was, and once the hold resolves the catch-up window fires a missed
-- occurrence at most once (technical plan §40.2's rule, as for a freeze).
SELECT * FROM automations a
WHERE a.trigger_type = 'cron' AND a.status = 'active'
  AND NOT EXISTS (SELECT 1 FROM automation_model_holds h WHERE h.automation_id = a.id AND h.resolved_at IS NULL)
ORDER BY a.last_cron_fired_at ASC NULLS FIRST;

-- name: ListActiveGitHubAutomations :many
-- Backs the live GitHub webhook dispatch path (§8.4, app/automation's
-- own githubdispatch.go, called inline from internal/adapters/inbound/
-- github's own handler.go) -- every active, github-triggered automation,
-- evaluated against each dispatchable webhook delivery. Mirrors
-- ListActiveCronAutomations' own shape exactly, one row over, ordered by
-- id only for deterministic test output (unlike the cron pump, there is no
-- "last fired" column this trigger type advances).
SELECT * FROM automations
WHERE trigger_type = 'github' AND status = 'active'
ORDER BY id ASC;

-- name: ListActiveLinearAutomations :many
-- The Linear twin of ListActiveGitHubAutomations immediately above --
-- backs app/automation's own lineardispatch.go, called inline from
-- internal/adapters/inbound/linear's own webhook.go.
--
-- W3 audit fix (confirmed HIGH, TENANT ISOLATION finding): this query used
-- to carry no tenant predicate at all -- the only workspace check
-- anywhere on the Linear dispatch path was "some linear_installations row
-- exists for this delivery's own organizationId" (D9), which establishes
-- that SOME workspace installed this app, never that THIS automation
-- belongs to the SAME workspace the live event came from. Unlike
-- ListActiveGitHubAutomations (whose own repo/branch scoping happens
-- entirely in-app, via TargetMatchesGitHubEvent comparing a target's own
-- clone URL against the event's repository -- GitHub needs no separate
-- tenant predicate here because a target's "owner/repo" path is already
-- globally unique), a Linear-triggered automation's own configured target
-- repos are ordinary git repositories with no relationship to which
-- Linear WORKSPACE may trigger it -- so Linear's tenant boundary has to be
-- the workspace itself, sqlc.arg('organization_id') compared directly
-- against trigger_config's own "organizationId" field
-- (LinearTriggerConfig.OrganizationID, required at creation time,
-- internal/domain/automation/trigger.go). trigger_config->>'organizationId'
-- mirrors this codebase's own existing JSONB-field-predicate precedent
-- (queries/events.sql's own payload->>'gen'/payload->>'metric' filters)
-- rather than a new dedicated column: automations is documented elsewhere
-- (ListAutomations, above) as "expected to stay small", so this predicate
-- needs no supporting index to stay a single, cheap index/seq scan over an
-- already trigger_type/status-narrowed row set. A pre-existing row with no
-- "organizationId" key at all (impossible going forward -- creation-time
-- validation now requires it -- but defensively: trigger_config->>'x' on
-- a missing key returns SQL NULL) can never equal a real, non-NULL
-- organization_id argument, so it is excluded, never matched by accident.
SELECT * FROM automations
WHERE trigger_type = 'linear' AND status = 'active'
  AND trigger_config->>'organizationId' = sqlc.arg('organization_id')::text
ORDER BY id ASC;

-- name: ClaimCronFire :one
-- The cron trigger pump's per-automation fire guard: a compare-and-swap on
-- the last_cron_fired_at the tick read (expected, NULL for an automation
-- that has never fired), setting it to the tick's own minute bucket. A
-- tick decides whether to fire from the window that value opens
-- (domain/automation.CronCatchUpFrom); once any other tick -- a second
-- replica's pump, or a slow earlier tick of this one -- has claimed since,
-- that window is stale, and this matches no row (pgx.ErrNoRows), so the
-- occurrence it saw fires once, from the claim that won. Comparing with
-- the bucket alone would not do: two replicas whose ticks straddle a
-- minute boundary each read the same value, and the later bucket passes a
-- "< bucket" guard after the earlier claim commits. The bucket must still
-- be later than the value read, so a claim never moves the fire back.
UPDATE automations
SET last_cron_fired_at = sqlc.arg('bucket')
WHERE id = sqlc.arg('id')
  AND last_cron_fired_at IS NOT DISTINCT FROM sqlc.narg('expected')
  AND (last_cron_fired_at IS NULL OR last_cron_fired_at < sqlc.arg('bucket'))
RETURNING *;

-- name: UpdateAutomationLastRun :one
-- Backs §8.4's own "last_run + artifact_summary populated" -- called by
-- app/automation's own closeout.go, the SAME closeInvocation call site
-- that already resets/increments consecutive_failures, the moment an
-- invocation's own outcome is decided. last_run_status reuses
-- automation_invocation_status verbatim (never a new, parallel taxonomy).
UPDATE automations
SET last_run_at = $2,
    last_run_status = $3,
    artifact_summary = $4,
    updated_at = now()
WHERE id = $1
RETURNING *;

-- name: PauseAutomation :one
-- The manual-admin twin of ResumeAutomation below: backs internal/domain/
-- automation.TriggerAutoPause applied by a direct admin action (POST
-- /api/automations/{id}/pause) rather than the auto-pause path -- automation.
-- go's own doc comment on TriggerAutoPause already anticipates exactly
-- this reuse ("Transition supports the edge regardless, since pausing and
-- auto-pausing land on the identical Status either way"). Guarded by "AND
-- status = 'active'" so a non-active automation's own pause attempt
-- affects zero rows, mirroring ResumeAutomation's own identical "AND
-- status = 'paused'" guard.
UPDATE automations
SET status = 'paused',
    updated_at = now()
WHERE id = $1 AND status = 'active'
RETURNING *;

-- name: LockAutomationForUpdate :one
-- Row-level lock backing the failure-strike accounting step
-- (app/automation's own closeout.go): taken in the SAME transaction as
-- MarkAutomationInvocationFailureCounted (queries/automationinvocations.sql)
-- so two invocations belonging to the SAME automation that close (fail)
-- concurrently apply their own automation.EvaluateFailureStrike
-- consequence one at a time, never as a lost update racing against each
-- other's own read-then-write of consecutive_failures. Also the first
-- statement of a session spend cap write (httpapi's
-- PutAutomationSessionSpendCap): the cap it reads is the
-- session_spend_cap.set audit row's previous value, and of two writes at
-- once the second waits and reads the first one's cap. And the first
-- statement of a runtime write (httpapi's PutAutomationRuntime), whose
-- automation_runtime.set audit row names the runtime it replaces.
SELECT * FROM automations
WHERE id = $1
FOR UPDATE;

-- name: UpdateAutomationSessionSpendCap :one
-- Technical plan §40.1's per-automation session spend cap
-- (automations.session_spend_cap_usd, migrations/000165): the cap of every
-- session the automation creates, ahead of its repositories' caps. Sets,
-- raises, lowers or clears it (NULL: no cap), touching no other column but
-- updated_at. Written only under LockAutomationForUpdate's lock, in the
-- same transaction as the session_spend_cap.set audit row. A cap of zero or
-- less, or no number at all, is refused before it reaches here
-- (sessionguard.ValidateSessionSpendCap, a 400) and by the column's CHECK
-- constraint behind it. pgx.ErrNoRows when the automation does not exist.
UPDATE automations
SET session_spend_cap_usd = $2,
    updated_at = now()
WHERE id = $1
RETURNING *;

-- name: UpdateAutomationAgentRuntime :one
-- Technical plan §45.3 (docs/DECISIONS.md, decision 14): the runtime an
-- automation's runs launch on, from its next launch -- a session already
-- created keeps the runtime it recorded, which nothing changes. Written
-- only by PUT /api/automations/{automationID}/runtime, under
-- LockAutomationForUpdate's lock, in the same transaction as its
-- automation_runtime.set audit row, after the runtime was resolved through
-- the deployment's offer. Touches no other column but updated_at.
-- pgx.ErrNoRows when the automation does not exist.
UPDATE automations
SET agent_runtime = $2,
    updated_at = now()
WHERE id = $1
RETURNING *;

-- name: UpdateAutomationModel :one
-- Technical plan §45.3: the model every run of an automation names on its
-- first turn, from its next launch (NULL: the runtime's default model) --
-- a session already created keeps the model its turns recorded. Written
-- only by PUT /api/automations/{automationID}/model, under
-- LockAutomationForUpdate's lock, in the same transaction as its
-- automation_model.set audit row, after the model was checked through the
-- model resolver on the automation's runtime. Touches no other column but
-- updated_at. pgx.ErrNoRows when the automation does not exist.
UPDATE automations
SET model_id = sqlc.narg('model_id'),
    updated_at = now()
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: ApplyFailureStrike :one
-- Records automation.EvaluateFailureStrike's own verdict -- called only
-- while still holding LockAutomationForUpdate's own row lock, in the SAME
-- transaction.
UPDATE automations
SET consecutive_failures = $2,
    status = $3,
    updated_at = now()
WHERE id = $1
RETURNING *;

-- name: ResetConsecutiveFailures :execrows
-- A succeeded invocation resets its own automation's streak to zero --
-- idempotent (no CAS guard needed the way the failure path needs one,
-- §3.5's own "at-most-one failure strike" requirement does not apply to a
-- success: applying this reset twice is harmless, unlike double-counting
-- a failure). "AND consecutive_failures <> 0" is a pure no-op-avoidance
-- optimization (skip a write when there is nothing to reset), never a
-- correctness guard.
UPDATE automations
SET consecutive_failures = 0,
    updated_at = now()
WHERE id = $1 AND consecutive_failures <> 0;

-- name: RotateAutomationWebhookToken :one
-- Review fix ("webhook token has no rotation/revocation/expiry"): backs
-- POST /api/automations/{automationID}/webhook-token. Mints a FRESH
-- webhook_token_hash (the caller has already generated a new plaintext
-- token via platform.GenerateToken()/HashToken(), the SAME mint step
-- CreateAutomation itself already runs) and overwrites the old one
-- outright -- the old hash stops matching GetAutomationByWebhookTokenHash
-- the instant this commits, with no grace period. Guarded by "AND
-- trigger_type = 'webhook'" so rotating a token on a non-webhook
-- automation (which never had a webhook_token_hash to begin with) affects
-- zero rows rather than silently writing a hash column that
-- GetAutomationByWebhookTokenHash's own trigger_type check
-- (automationwebhook/handler.go) would never actually honor anyway.
UPDATE automations
SET webhook_token_hash = $2,
    updated_at = now()
WHERE id = $1 AND trigger_type = 'webhook'
RETURNING *;

-- name: RevokeAutomationWebhookToken :one
-- Review fix, same finding as RotateAutomationWebhookToken above -- backs
-- DELETE /api/automations/{automationID}/webhook-token. Clears
-- webhook_token_hash to NULL unconditionally (no trigger_type guard,
-- unlike rotate): clearing an already-NULL hash on a non-webhook
-- automation is a harmless no-op, and the caller (httpapi.
-- RevokeAutomationWebhookToken) already runs its own existence check
-- first, mirroring Pause/Resume's identical "existence check, then a
-- guarded/unconditional single-row UPDATE" shape. Once this commits, the
-- automation has NO webhook_token_hash at all -- every future call to its
-- own inbound webhook endpoint 401s (GetAutomationByWebhookTokenHash
-- simply never matches a NULL-hash row, since that lookup only ever
-- searches by a hashed VALUE, never by presence/absence) until a
-- subsequent RotateAutomationWebhookToken mints a new one.
UPDATE automations
SET webhook_token_hash = NULL,
    updated_at = now()
WHERE id = $1
RETURNING *;

-- name: ResumeAutomation :one
-- Backs automation.TriggerResume (internal/domain/automation) -- no HTTP
-- caller exists yet in this Step (§8.4/§10 own the actual "Resume"
-- button, mockups.html's own Automations view), reserved so that surface
-- needs no store-layer change to use it. Guarded by "AND status =
-- 'paused'" so a non-paused automation's own resume attempt affects zero
-- rows rather than silently no-op-writing an already-active row.
UPDATE automations
SET status = 'active',
    consecutive_failures = 0,
    updated_at = now()
WHERE id = $1 AND status = 'paused'
RETURNING *;

-- name: MarkAutomationCreatorUnauthorized :execrows
-- U8 audit fix -- backs app/automation's own dispatchOneGitHubAutomation
-- (githubdispatch.go) only, called the moment a machine-origin (check_run/
-- status) dispatch is denied because this automation's own created_by is
-- not a linked, non-disabled account holding authz.ActionCreateSession
-- (migrations/000138_automations_creator_unauthorized.up.sql's own doc
-- comment). dispatchOneLinearAutomation never calls this: a Linear
-- machine-origin actor is denied outright, upstream, by
-- ClassifyLinearActorOrigin (internal/domain/automation/dispatch.go) --
-- see docs/DECISIONS.md's D-07 entry. "AND creator_unauthorized_since IS
-- NULL" makes this idempotent AND preserves the FIRST denial's own
-- timestamp -- a still-broken automation firing its trigger repeatedly
-- must not keep sliding this forward, or a maintainer reading it would
-- see only "just now", never how long this has actually been broken.
UPDATE automations
SET creator_unauthorized_since = now()
WHERE id = $1 AND creator_unauthorized_since IS NULL;

-- name: ClearAutomationCreatorUnauthorized :execrows
-- The self-healing half of MarkAutomationCreatorUnauthorized immediately
-- above: called the moment a machine-origin dispatch for this SAME
-- automation is authorized again (a maintainer re-attributed it, or its
-- existing creator's account was re-enabled/re-promoted) -- "AND
-- creator_unauthorized_since IS NOT NULL" is the identical no-op-avoidance
-- guard ResetConsecutiveFailures above already establishes for this
-- table, never a correctness requirement (clearing an already-NULL column
-- twice is harmless).
UPDATE automations
SET creator_unauthorized_since = NULL
WHERE id = $1 AND creator_unauthorized_since IS NOT NULL;
