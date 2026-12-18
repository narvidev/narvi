-- Technical plan §50.1 and §50.2 (Step 274): the model router's trigger
-- and its parameter versions.
--
--   - model_router_parameters: one row per version an administrator
--     saved, never updated or deleted (no query in
--     internal/adapters/outbound/postgres/queries writes either, which
--     TestModelRouterParametersAreAppendOnly pins). content is the
--     version's parameters as the domain writes them
--     (internal/domain/modelrouter.Parameters); content_sha256 the SHA-256
--     of their canonical JSON (modelrouter.Canonical); version its name,
--     "rp-" and the digest's first 12 hexadecimal characters, the policy
--     version a bench run's stamp carries. Saving the same content again
--     matches the unique digest and writes nothing. created_by becomes
--     NULL if the administrator's user row is deleted.
--
--   - platform_settings.model_router_mode: the trigger, off, shadow or
--     enforcing, shadow by default. model_router_mode_changed_at, _by and
--     _reason say who last changed it, when and why, all NULL until an
--     administrator first does (platform_settings_model_router_mode_shape;
--     _by alone becomes NULL if that user row is deleted).
--
--   - platform_settings.model_router_parameters_id: the active version,
--     NULL while none is. A version that is or was active is never
--     deleted, and the foreign key keeps an active one from going.
--
-- Nothing reads the trigger or the versions but their own routes
-- (/api/model-router, internal/adapters/inbound/httpapi/modelrouter.go):
-- no session, turn or review changes with this migration.
--
-- To read the trigger and the active version:
--   SELECT p.model_router_mode, p.model_router_mode_changed_at,
--          p.model_router_mode_reason, v.version
--   FROM platform_settings p
--   LEFT JOIN model_router_parameters v ON v.id = p.model_router_parameters_id
--   WHERE p.id = 1;
--
-- # Existing rows
--
-- The one platform_settings row reads shadow, never changed, with no
-- active version: the router's default, which costs nothing until a
-- version is saved. Nothing is backfilled.
--
-- # Locks
--
-- The create takes SHARE ROW EXCLUSIVE on users for its foreign key, an
-- instant once granted, waiting behind any open transaction that wrote to
-- users (a sign-in creating a user, a role change). The ALTER of
-- platform_settings rewrites nothing (a constant default is stored in the
-- catalog) but takes ACCESS EXCLUSIVE on platform_settings, checks the
-- shape constraint over its one row, and takes SHARE ROW EXCLUSIVE on
-- users and on the new table for its foreign keys, all for the file's one
-- implicit transaction. Every automatic-action site reads the autonomy
-- freeze from platform_settings with no cache (internal/app/autonomy.Gate),
-- so those reads wait for the lock: an instant once granted, but
-- controlplane/migrate.go sets no lock_timeout, so an open transaction
-- that read the freeze holds the migration until it ends, and the freeze
-- reads queued behind the migration wait with it.
--
-- # Rolling deploy
--
-- The previous binary names its columns (sqlc writes each SELECT * and
-- RETURNING * out as a column list) and never names the new table: its
-- freeze and unfreeze write only the freeze's columns, and the new ones
-- keep their values. During a deploy a replica of the previous binary
-- serves no /api/model-router route.
--
-- # Rolling back
--
-- The previous binary cannot boot on this version ("no migration found for
-- version 211"). With the control plane scaled to zero, either keep the
-- table and the columns (`migrate force 210`; this file, run again, keeps
-- them and their values) or run the down, which drops them with every
-- version and the trigger's state; record them first (the query above,
-- and SELECT version, content, note, created_by, created_at FROM
-- model_router_parameters ORDER BY created_at). Their history stays in
-- audit_log (model_router.mode_changed, model_router.parameters_created,
-- model_router.parameters_activated).
CREATE TABLE IF NOT EXISTS model_router_parameters (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    version        TEXT NOT NULL
        CONSTRAINT model_router_parameters_version_key UNIQUE,
    content_sha256 TEXT NOT NULL
        CONSTRAINT model_router_parameters_content_sha256_key UNIQUE
        CONSTRAINT model_router_parameters_sha_shape CHECK (content_sha256 ~ '^[0-9a-f]{64}$'),
    content        JSONB NOT NULL
        CONSTRAINT model_router_parameters_content_object CHECK (jsonb_typeof(content) = 'object'),
    note           TEXT
        CONSTRAINT model_router_parameters_note CHECK (note IS NULL OR char_length(btrim(note)) BETWEEN 1 AND 500),
    created_by     UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT model_router_parameters_version_of_sha CHECK (version = 'rp-' || left(content_sha256, 12))
);

ALTER TABLE platform_settings
    ADD COLUMN IF NOT EXISTS model_router_mode TEXT NOT NULL DEFAULT 'shadow'
        CONSTRAINT platform_settings_model_router_mode_known CHECK (model_router_mode IN ('off', 'shadow', 'enforcing')),
    ADD COLUMN IF NOT EXISTS model_router_mode_changed_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS model_router_mode_changed_by UUID REFERENCES users(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS model_router_mode_reason TEXT,
    ADD COLUMN IF NOT EXISTS model_router_parameters_id UUID REFERENCES model_router_parameters(id);

-- Dropped first so this file runs again after `migrate force 210`.
ALTER TABLE platform_settings DROP CONSTRAINT IF EXISTS platform_settings_model_router_mode_shape;
ALTER TABLE platform_settings
    ADD CONSTRAINT platform_settings_model_router_mode_shape CHECK (
        (model_router_mode_changed_at IS NULL
            AND model_router_mode_changed_by IS NULL
            AND model_router_mode_reason IS NULL)
        OR (model_router_mode_changed_at IS NOT NULL
            AND model_router_mode_reason IS NOT NULL
            AND char_length(btrim(model_router_mode_reason)) BETWEEN 1 AND 500));
