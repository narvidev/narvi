-- session_routing (technical plan §50.3 to §50.6, migrations/000214): what
-- the model router decided for a session. Written only by the session's
-- actor (internal/app/sessionactor/modelrouter.go), every instant on the
-- database's clock.

-- name: GetSessionRouting :one
-- The session's record, whether it is overdue (undecided, unanswered, and
-- its rating started more than overdue_seconds ago, so an answer lost with
-- an actor that stopped is decided late rather than never), and how many
-- microseconds remain until it would be, 0 once it is or when no rating is
-- pending. past_grace is whether the decision's deadline is reached
-- (grace_seconds after ready_at, the instant the session's first turn
-- could be sent: RecordSessionRoutingAnswer's late, read before an answer
-- comes), and until_grace_us how many microseconds remain until it is,
-- 0 once it is or while ready_at is not recorded: the instant of the
-- deadline itself is past it, so a hold that has no time left is never
-- read as undecided and on time. pgx.ErrNoRows when the router never
-- considered the session.
SELECT
    sqlc.embed(r),
    (r.decided_at IS NULL AND r.answered_at IS NULL AND r.rating_started_at IS NOT NULL
        AND r.rating_started_at < now() - make_interval(secs => sqlc.arg('overdue_seconds')::float8))::boolean AS overdue,
    COALESCE(GREATEST(0, EXTRACT(EPOCH FROM
        (r.rating_started_at + make_interval(secs => sqlc.arg('overdue_seconds')::float8) - now())) * 1000000), 0)::bigint AS until_overdue_us,
    (r.ready_at IS NOT NULL AND now() >= r.ready_at + make_interval(secs => sqlc.arg('grace_seconds')::float8))::boolean AS past_grace,
    COALESCE(GREATEST(0, EXTRACT(EPOCH FROM
        (r.ready_at + make_interval(secs => sqlc.arg('grace_seconds')::float8) - now())) * 1000000), 0)::bigint AS until_grace_us
FROM session_routing r
WHERE r.session_id = sqlc.arg('session_id');

-- name: InsertSessionRouting :one
-- Considers a session: decided at once with reason when it is not routed,
-- or a rating started now when reason is NULL. mode and mode_generation
-- are the trigger and its generation as one read returned them
-- (GetModelRouterActive). Of two considerations at once, the second
-- writes nothing and matches no row (pgx.ErrNoRows).
INSERT INTO session_routing (session_id, mode, mode_generation, parameters_id, reason, decided_at, rater_model, rating_started_at)
VALUES (
    sqlc.arg('session_id'),
    sqlc.arg('mode'),
    sqlc.arg('mode_generation'),
    sqlc.narg('parameters_id'),
    sqlc.narg('reason'),
    CASE WHEN sqlc.narg('reason')::text IS NULL THEN NULL ELSE now() END,
    sqlc.narg('rater_model'),
    CASE WHEN sqlc.narg('reason')::text IS NULL THEN now() ELSE NULL END
)
ON CONFLICT (session_id) DO NOTHING
RETURNING *;

-- name: RecordSessionRoutingReady :exec
-- Records the instant the session's first turn could be sent, from which
-- the decision's deadline runs: its first dispatch, or, in enforcing, the
-- round that holds it for the decision while its sandbox is ready. Set
-- once.
UPDATE session_routing
SET ready_at = now()
WHERE session_id = sqlc.arg('session_id') AND ready_at IS NULL;

-- name: RecordSessionRoutingAnswer :one
-- Records how the rating call ended, once, and whether the answer came
-- at or after the decision's deadline (as GetSessionRouting's past_grace
-- reads it): grace_seconds after ready_at, never late
-- while the first turn is not dispatched. pgx.ErrNoRows when it was
-- recorded already.
UPDATE session_routing
SET answered_at = now(),
    answer = sqlc.arg('answer'),
    latency_ms = sqlc.arg('latency_ms'),
    cost_usd = sqlc.narg('cost_usd'),
    raw_distribution = sqlc.narg('raw_distribution'),
    late = (ready_at IS NOT NULL AND now() >= ready_at + make_interval(secs => sqlc.arg('grace_seconds')::float8))
WHERE session_id = sqlc.arg('session_id') AND answered_at IS NULL
RETURNING *;

-- name: DecideSessionRouting :one
-- Records the decision, once. pgx.ErrNoRows when the session was decided
-- already.
UPDATE session_routing
SET reason = sqlc.arg('reason'),
    decided_at = now(),
    level = sqlc.arg('level'),
    calibrated_distribution = sqlc.narg('calibrated_distribution'),
    pick_model = sqlc.narg('pick_model'),
    pick_effort = sqlc.narg('pick_effort'),
    pick_source = sqlc.arg('pick_source'),
    default_cause = sqlc.narg('default_cause')
WHERE session_id = sqlc.arg('session_id') AND decided_at IS NULL
RETURNING *;

-- name: LockSessionRoutingForLabel :one
-- The session's stated distribution and label, its row locked until the
-- transaction ends, so a label and its audit row read the label they
-- replace (PUT /api/model-router/sessions/{sessionID}/label).
-- pgx.ErrNoRows when the router never considered the session.
SELECT raw_distribution, label_level
FROM session_routing
WHERE session_id = sqlc.arg('session_id')
FOR UPDATE;

-- name: LabelSessionRouting :exec
-- Sets an administrator's calibration label on the session (technical
-- plan §50.6, migrations/000220). The label changes no decision and no
-- turn.
UPDATE session_routing
SET label_level = sqlc.arg('label_level')::text,
    labelled_at = now(),
    labelled_by = sqlc.arg('labelled_by')
WHERE session_id = sqlc.arg('session_id');

-- name: ListSessionRoutingReadout :many
-- The newest sessions the router considered under one version since an
-- instant, at most row_limit of them, newest first, as the readout counts
-- them (GET /api/model-router/readout): never a prompt, an answer's text
-- or a session's id. A backward range of
-- session_routing_parameters_considered_idx (migrations/000220), stopped
-- by the limit: the caller asks one row past its bound to know whether it
-- left any out.
SELECT
    reason,
    answer,
    late,
    latency_ms,
    cost_usd,
    raw_distribution,
    level,
    pick_model,
    pick_effort,
    pick_source,
    label_level
FROM session_routing
WHERE parameters_id = sqlc.arg('parameters_id')
  AND considered_at >= sqlc.arg('since')::timestamptz
ORDER BY considered_at DESC, session_id DESC
LIMIT sqlc.arg('row_limit');

-- name: ListLabelledSessionRatings :many
-- The newest labelled sessions considered since an instant, at most
-- row_limit of them, newest first, each with the rater of the version it
-- was considered under: the suggested factors keep those of one rater
-- (modelrouter.SuggestFactors). A backward range of
-- session_routing_labelled_considered_idx (migrations/000220), which holds
-- the labelled sessions alone; a label needs a stated distribution
-- (session_routing_label_rated).
SELECT
    r.raw_distribution,
    r.label_level,
    (v.content -> 'rater')::jsonb AS rater
FROM session_routing r
JOIN model_router_parameters v ON v.id = r.parameters_id
WHERE r.label_level IS NOT NULL
  AND r.considered_at >= sqlc.arg('since')::timestamptz
ORDER BY r.considered_at DESC, r.session_id DESC
LIMIT sqlc.arg('row_limit');

-- name: CountSessionRoutingTurnPicks :one
-- Of the turns of the sessions ListSessionRoutingReadout reads (the newest
-- row_limit considered under one version since an instant), how many
-- recorded the session's pick, and how many of them ran the pick's model.
-- The sessions are the same range of the same index, in a MATERIALIZED CTE,
-- which the planner gives no parallel worker: the generic plan otherwise
-- scanned session_routing whole across workers while its visibility map was
-- unset. Each session's turns are counted on their own, in a LATERAL that
-- aggregates, which the planner cannot turn into a join: it probes
-- turns_session_id_dispatched_message_id_idx once per session counted, at
-- most row_limit times, where a plain join could read the whole of turns.
WITH counted AS MATERIALIZED (
    SELECT session_id
    FROM session_routing
    WHERE parameters_id = sqlc.arg('parameters_id')
      AND considered_at >= sqlc.arg('since')::timestamptz
    ORDER BY considered_at DESC, session_id DESC
    LIMIT sqlc.arg('row_limit')
)
SELECT
    COALESCE(sum(picks.with_pick), 0)::bigint AS with_pick,
    COALESCE(sum(picks.ran_pick), 0)::bigint AS ran_pick
FROM counted c
CROSS JOIN LATERAL (
    SELECT
        count(*) AS with_pick,
        count(*) FILTER (WHERE t.router_ran_model = t.router_pick_model) AS ran_pick
    FROM turns t
    WHERE t.session_id = c.session_id
      AND t.router_pick_model IS NOT NULL
) picks;
