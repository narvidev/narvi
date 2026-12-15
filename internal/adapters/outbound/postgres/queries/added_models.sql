-- added_models (migrations/000200): the models an administrator adds in
-- Settings beside pi's generated catalogue (technical plan §45.3). Every
-- write is one of /api/models/added's, in the transaction that writes its
-- audit_log row. Nothing here decides whether a model serves:
-- internal/domain/addedmodel.Status derives it from the row on every read.

-- name: InsertAddedModel :one
-- Adds a model at revision 1, its prices set by its creator. pgx.ErrNoRows
-- when the runtime already has this provider's model id: the first row is
-- kept as it is.
INSERT INTO added_models (
    runtime, provider, model_id, name, declared_efforts, default_effort,
    context_window, price_input, price_output, price_cache_read,
    price_cache_write, probe_repo_url, prices_set_by, created_by
) VALUES (
    @runtime, @provider, @model_id, sqlc.narg('name'), @declared_efforts::TEXT[], @default_effort,
    @context_window, @price_input, @price_output, @price_cache_read,
    @price_cache_write, @probe_repo_url, @created_by, @created_by
)
ON CONFLICT (runtime, provider, model_id) DO NOTHING
RETURNING *;

-- name: ListAddedModels :many
-- Every added model, retired ones included, by provider then model id.
SELECT * FROM added_models ORDER BY provider, model_id;

-- name: GetAddedModelForUpdate :one
-- One row, locked until the caller's transaction ends, so two writes of
-- one model are serialised and each reads the revision the other left.
SELECT * FROM added_models WHERE id = @id FOR UPDATE;

-- name: UpdateAddedModel :one
-- Writes every mutable column of a row read under GetAddedModelForUpdate's
-- lock, as the domain computed it (addedmodel.Revise for a new revision).
-- retired_at keeps its first instant while retired is true and clears when
-- it is false.
UPDATE added_models SET
    name = sqlc.narg('name'),
    declared_efforts = @declared_efforts::TEXT[],
    default_effort = @default_effort,
    context_window = @context_window,
    price_input = @price_input,
    price_output = @price_output,
    price_cache_read = @price_cache_read,
    price_cache_write = @price_cache_write,
    probe_repo_url = @probe_repo_url,
    revision = @revision,
    prices_set_by = @prices_set_by,
    price_confirmed_by = sqlc.narg('price_confirmed_by'),
    price_confirmed_revision = sqlc.narg('price_confirmed_revision'),
    retired_at = CASE WHEN @retired::BOOLEAN THEN COALESCE(retired_at, now()) ELSE NULL END,
    updated_at = now()
WHERE id = @id
RETURNING *;

-- name: GetAddedModel :one
-- One row, unlocked: what the dispatch gate and the probe runner read of
-- the model a probe is of. pgx.ErrNoRows when there is none.
SELECT * FROM added_models WHERE id = @id;

-- name: GetAddedModelByName :one
-- One row by the name a turn gives it ("<provider>/<model id>"),
-- unlocked: what the model resolver (internal/app/modelcatalog.Resolver)
-- reads for a model pi's generated catalogue does not list, on the unique
-- key. pgx.ErrNoRows when there is none.
SELECT * FROM added_models WHERE runtime = @runtime AND provider = @provider AND model_id = @model_id;
