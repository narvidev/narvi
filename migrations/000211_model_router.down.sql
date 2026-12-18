-- Reverses the model_router up. With the columns goes the trigger's state
-- (its mode and who last changed it, when and why) and the active
-- version; with the table, every version saved. Record them first:
--   SELECT model_router_mode, model_router_mode_changed_at,
--          model_router_mode_changed_by, model_router_mode_reason,
--          model_router_parameters_id
--   FROM platform_settings WHERE id = 1;
--   SELECT id, version, content, note, created_by, created_at
--   FROM model_router_parameters ORDER BY created_at;
-- Their history stays in audit_log (model_router.mode_changed,
-- model_router.parameters_created, model_router.parameters_activated). The
-- freeze's columns and value stay as they are.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary without
-- this version. Do not run it against live pods of a binary that carries it:
-- every /api/model-router route names these columns and this table, so each
-- fails with SQLSTATE 42703 or 42P01 until the older binary replaces the
-- pod; and a pod that restarts first applies this version again at boot.
-- Guarded: IF EXISTS throughout, so it also runs when they are already gone.
--
-- Locks: ACCESS EXCLUSIVE on platform_settings for the column drops, and,
-- since the drops remove foreign keys, on users and model_router_parameters;
-- then the table's drop, which removes its own foreign key's triggers on
-- users, all for the file's one implicit transaction. Every automatic-action
-- site's freeze read waits for it; with the control plane scaled to zero,
-- as above, nothing is waiting.
ALTER TABLE platform_settings
    DROP CONSTRAINT IF EXISTS platform_settings_model_router_mode_shape,
    DROP COLUMN IF EXISTS model_router_parameters_id,
    DROP COLUMN IF EXISTS model_router_mode_reason,
    DROP COLUMN IF EXISTS model_router_mode_changed_by,
    DROP COLUMN IF EXISTS model_router_mode_changed_at,
    DROP COLUMN IF EXISTS model_router_mode;
DROP TABLE IF EXISTS model_router_parameters;
