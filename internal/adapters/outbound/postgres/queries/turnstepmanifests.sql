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

-- name: ListDecisionTraceTurns :many
-- Technical plan §52.7: the turns the aggregate of units' presence folds,
-- the newest first, at most max_turns of them: every turn of the
-- deployment, or, when repo is not '', every turn of a session one of
-- whose repositories is repo ("owner/name", compared without case). A
-- repository is read from its clone URL as reposource.ParseOwnerRepo reads
-- it: the URL's path, its slashes trimmed and one ".git" suffix dropped.
--
-- Each turn comes with how many of its steps have a manifest (traced) and
-- how many have a cost and no manifest (untraced): every runtime records a
-- step's cost (§25.15), so an OpenCode turn's steps are all untraced, and
-- traced plus untraced is every step of the turn. Both counts run on the
-- turn's indexes (turn_step_manifests_turn, turn_step_costs_turn_id_idx)
-- for the max_turns turns alone; finding them sorts the scope's turns by
-- creation (a top-N sort, no index on turns.created_at). A turn ended for
-- a reason of its own (end_reason, §24.9: context_moved) never ran and has
-- no step, so it takes no place among them.
WITH recent AS (
    SELECT t.id, t.session_id, t.created_at
    FROM turns AS t
    JOIN sessions AS s ON s.id = t.session_id
    WHERE t.end_reason IS NULL
      AND (sqlc.arg('repo')::text = ''
           OR EXISTS (
               SELECT 1
               FROM jsonb_array_elements(CASE WHEN jsonb_typeof(s.repos) = 'array' THEN s.repos ELSE '[]'::jsonb END) AS r(repo)
               WHERE lower(regexp_replace(
                         btrim(substring(r.repo->>'url' from '^[A-Za-z][A-Za-z0-9+.-]*://[^/?#]*([^?#]*)'), '/'),
                         '\.git$', '')) = lower(sqlc.arg('repo')::text)
           ))
    ORDER BY t.created_at DESC, t.id DESC
    LIMIT sqlc.arg('max_turns')
)
SELECT recent.id, recent.session_id, recent.created_at,
       (SELECT count(*) FROM turn_step_manifests AS m WHERE m.turn_id = recent.id)::integer AS traced,
       (SELECT count(*)
        FROM turn_step_costs AS c
        WHERE c.turn_id = recent.id
          AND NOT EXISTS (
              SELECT 1 FROM turn_step_manifests AS m
              WHERE m.session_id = c.session_id AND m.step_id = c.step_id
          ))::integer AS untraced
FROM recent
ORDER BY recent.created_at DESC, recent.id DESC;
