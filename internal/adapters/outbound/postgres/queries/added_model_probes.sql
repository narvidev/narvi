-- added_model_probes (migrations/000201): the probes of the models added in
-- Settings (technical plan §45.3). A write under /api/models/added queues
-- one in its own transaction; internal/app/modelprobe's runner queues the
-- automatic ones, starts each in the transaction that creates its session,
-- and writes each verdict with its audit_log row. Every status change is
-- computed by internal/domain/addedmodel's probe machine first and written
-- here as a compare-and-swap on the status it read.

-- name: InsertAddedModelProbe :one
-- Queues a probe of one model at one revision, for the binary pinned at
-- queued_for_version, not to start before not_before (now when NULL).
-- pgx.ErrNoRows when one is already queued or running at that revision and
-- pin (added_model_probes_one_open_idx): that one stands, so every
-- replica's queue of the same probe is one probe.
INSERT INTO added_model_probes (added_model_id, revision, queued_for_version, trigger, requested_by, not_before)
VALUES (
    @added_model_id, @revision, @queued_for_version, @trigger, sqlc.narg('requested_by'),
    COALESCE(sqlc.narg('not_before')::timestamptz, now())
)
ON CONFLICT (added_model_id, revision, queued_for_version) WHERE status IN ('queued', 'running') DO NOTHING
RETURNING *;

-- name: ListAddedModelProbesAtRevision :many
-- The probes of one model's revision that were not superseded, oldest
-- first: what Status reads for one row.
SELECT * FROM added_model_probes
WHERE added_model_id = @added_model_id AND revision = @revision AND status <> 'superseded'
ORDER BY created_at, id;

-- name: ListCurrentAddedModelProbes :many
-- The probes of every model's current revision that were not superseded,
-- oldest first: what the list and the runner's reconciler read.
SELECT p.* FROM added_model_probes p
JOIN added_models m ON m.id = p.added_model_id AND m.revision = p.revision
WHERE p.status <> 'superseded'
ORDER BY p.created_at, p.id;

-- name: ListOpenAddedModelProbesForUpdate :many
-- One model's queued and running probes, locked until the caller's
-- transaction ends: a write that moves the model's revision, or retires
-- it, supersedes them in its own transaction.
SELECT * FROM added_model_probes
WHERE added_model_id = @added_model_id AND status IN ('queued', 'running')
ORDER BY created_at, id
FOR UPDATE;

-- name: ClaimQueuedAddedModelProbes :many
-- Queued probes the binary pinned at pin runs, past their not_before,
-- oldest first -- when persons_first, a person's (added, edited,
-- requested) before every automatic one (runtime_changed, retry), so
-- automatic probes the autonomy freeze holds never fill the batch ahead
-- of a person's -- locked and skipped by every other replica's claim
-- until the caller's transaction ends.
SELECT * FROM added_model_probes
WHERE status = 'queued' AND queued_for_version = @pin AND not_before <= now()
ORDER BY CASE WHEN sqlc.arg('persons_first')::boolean AND trigger IN ('runtime_changed', 'retry') THEN 1 ELSE 0 END,
    created_at, id
LIMIT @max_probes
FOR UPDATE SKIP LOCKED;

-- name: ListRunningAddedModelProbeIDs :many
-- Every running probe, whichever pin started it, oldest first: a verdict
-- reads the turns' own facts, so any replica writes it, and a probe a
-- replica of the previous pin started still ends once that pin is gone.
SELECT id FROM added_model_probes
WHERE status = 'running'
ORDER BY started_at, id;

-- name: GetAddedModelProbeForUpdateSkipLocked :one
-- One probe, locked until the caller's transaction ends; pgx.ErrNoRows when
-- another replica holds it, or it does not exist.
SELECT * FROM added_model_probes WHERE id = @id FOR UPDATE SKIP LOCKED;

-- name: GetAddedModelProbe :one
SELECT * FROM added_model_probes WHERE id = @id;

-- name: StartAddedModelProbe :execrows
-- Moves a queued probe to running (the machine's start), with the session
-- it runs in. 0 when it was no longer at from_status.
UPDATE added_model_probes
SET status = @status, session_id = sqlc.narg('session_id'), started_at = now()
WHERE id = @id AND status = @from_status;

-- name: FinishAddedModelProbe :execrows
-- Writes a probe's end (passed, failed, inconclusive or superseded, the
-- machine's), its reason, its kept and removed efforts and the runtime its
-- turns ran on. 0 when it was no longer at from_status.
UPDATE added_model_probes
SET status = @status,
    reason = sqlc.narg('reason'),
    kept_efforts = sqlc.narg('kept_efforts')::TEXT[],
    removed_efforts = sqlc.narg('removed_efforts'),
    runtime_name = sqlc.narg('runtime_name'),
    runtime_version = sqlc.narg('runtime_version'),
    finished_at = now()
WHERE id = @id AND status = @from_status;
