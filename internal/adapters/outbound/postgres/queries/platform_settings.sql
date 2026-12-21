-- platform_settings (technical plan §40.2): the deployment's one row of
-- platform-wide settings, id = 1. Its one setting today is the autonomy
-- freeze. Every automatic-action site reads it through GetAutonomyFrozen,
-- per action and with no cache (internal/app/autonomy.Gate); the writes
-- below are the freeze and the unfreeze themselves.

-- name: GetAutonomyFrozen :one
-- Whether autonomy is frozen: one primary-key probe of a one-row table. A
-- missing row reads as never frozen, the column's own default. Run on the
-- pool, or inside a site's own transaction (PlatformSettingsStore.WithTx),
-- where READ COMMITTED sees every freeze committed before the statement
-- starts.
SELECT COALESCE((SELECT autonomy_frozen FROM platform_settings WHERE id = 1), false)::boolean AS autonomy_frozen;

-- name: GetAutonomyFreeze :one
-- The freeze in force, with the freezing administrator's display name
-- (NULL once that user is deleted: autonomy_frozen_by is ON DELETE SET
-- NULL). pgx.ErrNoRows when the row is missing, which reads as not frozen.
SELECT
    p.autonomy_frozen,
    p.autonomy_frozen_at,
    p.autonomy_frozen_by,
    p.autonomy_freeze_reason,
    p.updated_at,
    u.display_name AS autonomy_frozen_by_display_name
FROM platform_settings p
LEFT JOIN users u ON u.id = p.autonomy_frozen_by
WHERE p.id = 1;

-- name: FreezeAutonomy :one
-- Freezes autonomy, recording who (NULL for no user), when and why. Only
-- when autonomy is not frozen already: a second freeze matches no row
-- (pgx.ErrNoRows), and the first freeze's who, when and why are kept as
-- they are. The insert covers a missing row.
INSERT INTO platform_settings (id, autonomy_frozen, autonomy_frozen_at, autonomy_frozen_by, autonomy_freeze_reason, updated_at)
VALUES (1, true, now(), sqlc.narg('frozen_by'), sqlc.arg('reason'), now())
ON CONFLICT (id) DO UPDATE
SET autonomy_frozen = true,
    autonomy_frozen_at = now(),
    autonomy_frozen_by = EXCLUDED.autonomy_frozen_by,
    autonomy_freeze_reason = EXCLUDED.autonomy_freeze_reason,
    updated_at = now()
WHERE NOT platform_settings.autonomy_frozen
RETURNING *;

-- name: UnfreezeAutonomy :one
-- Lifts the freeze in force and returns what was lifted -- its when, who
-- and why -- for the audit row, and how long it held, in whole seconds.
-- Only when autonomy is frozen: pgx.ErrNoRows otherwise. The CTE reads the
-- freeze FOR UPDATE, so of two unfreezes at once the second waits for the
-- first, then reads it no longer frozen and matches no row.
--
-- frozen_seconds is measured on the database's clock, both ends: the
-- freeze stamped autonomy_frozen_at with now(), and this statement
-- subtracts it from its own now(), so a replica's clock never enters the
-- audit row (GetSandboxBootingElapsed's rule). GREATEST guards only a
-- database clock stepped back between the two.
WITH lifted AS (
    SELECT autonomy_frozen_at, autonomy_frozen_by, autonomy_freeze_reason
    FROM platform_settings
    WHERE id = 1 AND autonomy_frozen
    FOR UPDATE
)
UPDATE platform_settings AS p
SET autonomy_frozen = false,
    autonomy_frozen_at = NULL,
    autonomy_frozen_by = NULL,
    autonomy_freeze_reason = NULL,
    updated_at = now()
FROM lifted
WHERE p.id = 1 AND p.autonomy_frozen
RETURNING lifted.autonomy_frozen_at AS frozen_at,
          lifted.autonomy_frozen_by AS frozen_by,
          lifted.autonomy_freeze_reason AS reason,
          GREATEST(0, floor(EXTRACT(EPOCH FROM (now() - lifted.autonomy_frozen_at))))::bigint AS frozen_seconds;

-- platform_switch_off (technical plan §40.2's amendment, migrations/000183):
-- the platform switches an administrator has turned off at runtime, one
-- row per switch. Every gate reads ListPlatformSwitchOffs with no cache
-- (internal/app/platformswitch.Reader); the GET, the off and the clear are
-- the administrator's own.

-- name: ListPlatformSwitchOffs :many
-- The switches turned off at runtime: one scan of a table of at most seven
-- rows. No row for a switch reads as the environment's value.
SELECT switch FROM platform_switch_off ORDER BY switch;

-- name: GetPlatformSwitchOffs :many
-- Every runtime off in force, with the administrator's display name (NULL
-- once that user is deleted: turned_off_by is ON DELETE SET NULL).
SELECT
    o.switch,
    o.turned_off_at,
    o.turned_off_by,
    o.reason,
    u.display_name AS turned_off_by_display_name
FROM platform_switch_off o
LEFT JOIN users u ON u.id = o.turned_off_by
ORDER BY o.switch;

-- name: TurnPlatformSwitchOff :one
-- Turns one switch off, recording who (NULL for no user), when and why.
-- Only when that switch is not off already: a second off matches no row
-- (pgx.ErrNoRows), and the first off's who, when and why are kept.
INSERT INTO platform_switch_off (switch, turned_off_by, reason)
VALUES (sqlc.arg('switch'), sqlc.narg('turned_off_by'), sqlc.arg('reason'))
ON CONFLICT (switch) DO NOTHING
RETURNING *;

-- name: ClearPlatformSwitch :one
-- Clears one switch's runtime off and returns what was cleared -- its
-- when, who and why -- for the audit row, and how long it held, in whole
-- seconds. pgx.ErrNoRows when that switch is not off. Of two clears at
-- once, the second waits on the first's row lock, then matches no row.
--
-- off_seconds is measured on the database's clock, both ends, as
-- UnfreezeAutonomy's frozen_seconds is: the off stamped turned_off_at with
-- now(), and this statement subtracts it from its own now(). GREATEST
-- guards only a database clock stepped back between the two.
DELETE FROM platform_switch_off
WHERE switch = sqlc.arg('switch')
RETURNING turned_off_at,
          turned_off_by,
          reason,
          GREATEST(0, floor(EXTRACT(EPOCH FROM (now() - turned_off_at))))::bigint AS off_seconds;

-- The model router's trigger and its parameter versions (technical plan
-- §50.1 and §50.2, migrations/000211): the trigger is a column set of the
-- one platform_settings row, the versions rows of model_router_parameters,
-- which no query here updates or deletes
-- (TestModelRouterParametersAreAppendOnly). Only /api/model-router reads
-- or writes them.

-- name: GetModelRouter :one
-- The trigger and the active version's id, with the display name of the
-- administrator who last changed the trigger (NULL once that user is
-- deleted, or before anyone changed it). pgx.ErrNoRows when the row is
-- missing, which reads as the columns' defaults: shadow, never changed, no
-- active version.
SELECT
    p.model_router_mode,
    p.model_router_mode_changed_at,
    p.model_router_mode_changed_by,
    p.model_router_mode_reason,
    p.model_router_parameters_id,
    u.display_name AS model_router_mode_changed_by_display_name
FROM platform_settings p
LEFT JOIN users u ON u.id = p.model_router_mode_changed_by
WHERE p.id = 1;

-- name: LockModelRouter :one
-- Locks the one platform_settings row for a change of the trigger or of the
-- active version, inserting it at its defaults when it is missing, and
-- returns what is in force. Of two changes at once, the second waits on the
-- first's row lock and then reads what the first committed.
INSERT INTO platform_settings (id) VALUES (1)
ON CONFLICT (id) DO UPDATE SET id = platform_settings.id
RETURNING model_router_mode, model_router_parameters_id;

-- name: SetModelRouterMode :exec
-- Sets the trigger, recording who (NULL for no user), when and why, and
-- counts the change (model_router_mode_generation, migrations/000216):
-- a session's pick applies only while the trigger is at the generation
-- the session was considered under. Run under LockModelRouter's lock, by a
-- caller that checked the mode changes.
UPDATE platform_settings
SET model_router_mode = sqlc.arg('mode'),
    model_router_mode_generation = model_router_mode_generation + 1,
    model_router_mode_changed_at = now(),
    model_router_mode_changed_by = sqlc.narg('changed_by'),
    model_router_mode_reason = sqlc.arg('reason'),
    updated_at = now()
WHERE id = 1;

-- name: SetModelRouterParameters :exec
-- Makes a version the active one. Run under LockModelRouter's lock.
UPDATE platform_settings
SET model_router_parameters_id = sqlc.arg('parameters_id'),
    updated_at = now()
WHERE id = 1;

-- name: InsertModelRouterParameters :one
-- Saves a version. When a version with the same content digest exists, it
-- writes nothing and matches no row (pgx.ErrNoRows): the content already
-- has a name.
INSERT INTO model_router_parameters (version, content_sha256, content, note, created_by)
VALUES (sqlc.arg('version'), sqlc.arg('content_sha256'), sqlc.arg('content'), sqlc.narg('note'), sqlc.narg('created_by'))
ON CONFLICT (content_sha256) DO NOTHING
RETURNING id, version, content_sha256, content, note, created_by, created_at;

-- name: GetModelRouterParametersBySHA :one
-- The version whose content has this digest. pgx.ErrNoRows when none.
SELECT id, version, content_sha256, content, note, created_by, created_at
FROM model_router_parameters
WHERE content_sha256 = sqlc.arg('content_sha256');

-- name: GetModelRouterParameters :one
-- One version by id, with its creator's display name (NULL once that user
-- is deleted). pgx.ErrNoRows when none.
SELECT
    v.id,
    v.version,
    v.content_sha256,
    v.content,
    v.note,
    v.created_by,
    v.created_at,
    u.display_name AS created_by_display_name
FROM model_router_parameters v
LEFT JOIN users u ON u.id = v.created_by
WHERE v.id = sqlc.arg('id');

-- name: ListModelRouterParameters :many
-- Every version, the newest first, with its creator's display name (NULL
-- once that user is deleted).
SELECT
    v.id,
    v.version,
    v.content_sha256,
    v.content,
    v.note,
    v.created_by,
    v.created_at,
    u.display_name AS created_by_display_name
FROM model_router_parameters v
LEFT JOIN users u ON u.id = v.created_by
ORDER BY v.created_at DESC, v.id;

-- name: GetModelRouterActive :one
-- What the session actor reads each time the router decides (technical
-- plan §50.1): the trigger and its generation, read together (0 while it
-- never changed, migrations/000216), and the active version, its name and
-- content. pgx.ErrNoRows when the row is missing, which reads as shadow at
-- generation 0 with no version. Run inside the deciding transaction, with
-- no cache.
SELECT
    p.model_router_mode,
    p.model_router_mode_generation AS mode_generation,
    v.id AS parameters_id,
    v.version AS parameters_version,
    v.content AS parameters_content
FROM platform_settings p
LEFT JOIN model_router_parameters v ON v.id = p.model_router_parameters_id
WHERE p.id = 1;
