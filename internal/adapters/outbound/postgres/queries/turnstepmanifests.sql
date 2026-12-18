-- name: RecordTurnStepManifest :execrows
-- Technical plan §52.3: one model step's manifest, on §25.15's key and
-- attribution, exactly as RecordTurnStepCost records its cost: the CTE
-- resolves the turn processing for the sandbox-authenticated session when
-- the event lands (turns_one_processing_per_session guarantees at most
-- one), and the INSERT claims (session_id, step_id) or conflicts away to
-- nothing, so a replayed step_manifest writes nothing again -- even one
-- landing after the turn boundary, under another processing turn.
--
-- Returns rows inserted (0 or 1). 0 means a replay or no turn processing
-- for the session; the caller only logs it. The values are the keyed
-- manifest (decisiontrace.Key): no digest of content reaches this
-- statement unkeyed.
WITH target AS (
    SELECT t.id FROM turns AS t WHERE t.session_id = sqlc.arg('session_id') AND t.status = 'processing'
)
INSERT INTO turn_step_manifests (
    session_id, step_id, turn_id, lane, step_index, capture, segmented, rebased,
    entered, left_ordinals, decision, key_id, response_model, effort, stop_reason,
    input_transformed, server_tools, payload_sha256, payload_bytes
)
SELECT sqlc.arg('session_id'), sqlc.arg('step_id'), target.id, sqlc.arg('lane'), sqlc.arg('step_index'),
       sqlc.arg('capture'), sqlc.arg('segmented'), sqlc.arg('rebased'), sqlc.arg('entered'),
       sqlc.arg('left_ordinals')::integer[], sqlc.arg('decision'), sqlc.narg('key_id'),
       sqlc.narg('response_model'), sqlc.narg('effort'), sqlc.narg('stop_reason'),
       sqlc.arg('input_transformed'), sqlc.arg('server_tools'), sqlc.narg('payload_sha256'),
       sqlc.narg('payload_bytes')
FROM target
ON CONFLICT (session_id, step_id) DO NOTHING;

-- name: ListTurnStepManifests :many
-- Technical plan §52.3: a turn's step manifests, for the read of its
-- steps: the main lane ('') first, then each sub-task lane by id, each in
-- step order. Scoped by the session too, so a turn id of another session
-- reads nothing. Bounded by max_steps.
SELECT step_id, lane, step_index, capture, segmented, rebased, entered, left_ordinals,
       decision, key_id, response_model, effort, stop_reason, input_transformed,
       server_tools, payload_sha256, payload_bytes, created_at
FROM turn_step_manifests
WHERE session_id = sqlc.arg('session_id') AND turn_id = sqlc.arg('turn_id')
ORDER BY lane, step_index, step_id
LIMIT sqlc.arg('max_steps');
