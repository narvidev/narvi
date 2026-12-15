-- added_models: the models an administrator adds in Settings, beside pi's
-- generated catalogue (internal/app/modelcatalog/snapshot.json), never
-- inside it (technical plan §45.3). One row per (runtime, provider, model
-- id): the model's declared thinking levels and default, its context
-- window, its four base prices in USD per million tokens, and the
-- repository its probe runs in. Nothing else reaches pi: no base URL, no
-- key, no header.
--
-- Whether a row is active is derived, never stored
-- (internal/domain/addedmodel.Status): a retired row, a row the generated
-- catalogue now lists, a row priced at 0 and a row whose prices fall
-- outside the band and are not confirmed are inactive, and so is every
-- other row until a probe at its current revision passes. Nothing reads
-- this table to serve a turn yet: the probe and the dispatch's read of it
-- land after it.
--
--   - revision counts the row's edits, from 1. Every edit and every
--     restore is a new revision; the API refuses a write that names
--     another revision than the row's (409).
--   - prices_set_by is the administrator who set the current prices.
--     price_confirmed_by is a second administrator's confirmation of
--     prices outside the band, for price_confirmed_revision; a price edit
--     clears both, any other edit carries them to the new revision. The
--     CHECKs refuse a confirmation by the administrator who set the
--     prices, and half a confirmation.
--   - The prices are NUMERIC(12,6): input and output above 0, the cache
--     prices 0 or more. A row priced at 0 is refused here, at the API, and
--     read as inactive by Status whatever its probes say.
--   - The efforts are pi's levels; the API keeps them unique and in pi's
--     order, which a CHECK cannot say.
--   - The three user columns keep their administrators on record: their
--     foreign keys take no ON DELETE action, so a user a row names cannot
--     be deleted while it does (no route deletes a user).
--
-- The history of every change lives in audit_log (added_model.create,
-- .update, .confirm_prices, .set_default, .probe, .retire, .restore, in
-- the change's own transaction), not here. A row is never deleted: turns
-- keep naming its id, so it is retired instead.
--
-- To read the rows:
--   SELECT provider, model_id, revision, price_input, price_output,
--          price_cache_read, price_cache_write, prices_set_by,
--          price_confirmed_by, price_confirmed_revision, retired_at
--   FROM added_models ORDER BY provider, model_id;
--
-- IF NOT EXISTS: see "Rolling back" -- a rollback that keeps the table
-- leaves it in place, with its rows, when this file runs again.
--
-- # Locks
--
-- The create rewrites nothing, but its three foreign keys (prices_set_by,
-- price_confirmed_by, created_by REFERENCES users) add referential
-- triggers to users, so the statement takes SHARE ROW EXCLUSIVE on users
-- for the file's one implicit transaction -- an instant once granted. It
-- conflicts with any row write: the migration waits behind an open
-- transaction that has written to users (a sign-in creating a user, a role
-- change), and while it waits, new writes to users queue behind it. Reads
-- of users are not blocked. controlplane/migrate.go sets no lock_timeout,
-- so a long transaction on users holds the boot's migration until it ends.
-- No other table is touched.
--
-- # Rolling deploy
--
-- The previous binary never names this table: during the overlap its
-- replicas neither read nor write it, and serve no added model, as this
-- release does not either. An administrator's add, served by a replica of
-- this release, is invisible to a replica of the previous one, which has
-- no route for it (404).
--
-- # Rolling back
--
-- Every control-plane boot runs the embedded migrations up
-- (controlplane/migrate.go), and golang-migrate refuses a database whose
-- version it has no file for. So once this migration is applied, the
-- previous binary cannot boot ("no migration found for version N", N being
-- this file's own number). A rollback therefore takes one of two steps
-- first, with the control plane scaled to zero, V being the version before
-- this file's:
--   - Keep the rows: with the golang-migrate CLI, `migrate force V`. The
--     previous binary then boots and never reads them; when this release
--     is deployed again, this file runs again and leaves the table and its
--     rows as they are.
--   - Drop them: run this migration's down (`migrate goto V`) with this
--     release's migrations. Every added model, its prices and its
--     confirmation are lost; audit_log keeps their history.
-- Nothing is served from these rows by this release, so either way no turn
-- changes.
CREATE TABLE IF NOT EXISTS added_models (
    id                       UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    runtime                  TEXT NOT NULL
        CONSTRAINT added_models_runtime_pi CHECK (runtime = 'pi'),
    provider                 TEXT NOT NULL
        CONSTRAINT added_models_provider_known CHECK (provider IN ('anthropic', 'google', 'openai')),
    model_id                 TEXT NOT NULL
        CONSTRAINT added_models_model_id_shape CHECK (model_id ~ '^[a-z0-9][a-z0-9._:-]{0,127}$'),
    name                     TEXT,
    declared_efforts         TEXT[] NOT NULL
        CONSTRAINT added_models_efforts_known CHECK (
            cardinality(declared_efforts) BETWEEN 1 AND 7
            AND declared_efforts <@ ARRAY['off', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max']::TEXT[]),
    default_effort           TEXT NOT NULL
        CONSTRAINT added_models_default_declared CHECK (default_effort = ANY (declared_efforts)),
    context_window           INTEGER NOT NULL
        CONSTRAINT added_models_context_window_bounds CHECK (context_window BETWEEN 1024 AND 10000000),
    price_input              NUMERIC(12,6) NOT NULL
        CONSTRAINT added_models_price_input_positive CHECK (price_input > 0),
    price_output             NUMERIC(12,6) NOT NULL
        CONSTRAINT added_models_price_output_positive CHECK (price_output > 0),
    price_cache_read         NUMERIC(12,6) NOT NULL
        CONSTRAINT added_models_price_cache_read_nonnegative CHECK (price_cache_read >= 0),
    price_cache_write        NUMERIC(12,6) NOT NULL
        CONSTRAINT added_models_price_cache_write_nonnegative CHECK (price_cache_write >= 0),
    probe_repo_url           TEXT NOT NULL,
    revision                 INTEGER NOT NULL DEFAULT 1
        CONSTRAINT added_models_revision_positive CHECK (revision >= 1),
    prices_set_by            UUID NOT NULL REFERENCES users(id),
    price_confirmed_by       UUID REFERENCES users(id),
    price_confirmed_revision INTEGER,
    retired_at               TIMESTAMPTZ,
    created_by               UUID NOT NULL REFERENCES users(id),
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT added_models_runtime_provider_model_key UNIQUE (runtime, provider, model_id),
    CONSTRAINT added_models_confirmation_whole CHECK ((price_confirmed_by IS NULL) = (price_confirmed_revision IS NULL)),
    CONSTRAINT added_models_confirmation_by_another CHECK (price_confirmed_by IS NULL OR price_confirmed_by <> prices_set_by)
);
