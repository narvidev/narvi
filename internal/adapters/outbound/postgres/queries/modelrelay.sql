-- Queries backing ModelRelayStore: the model relay's ledger (technical plan
-- §45.5, migrations/000228). Every write of a scope's charge, and every
-- insert or end of a call, runs under the scope's row lock.

-- name: GetModelRelayTurnStatus :one
-- The status of the turn tokens are asked for. Without a lock: a turn's own
-- writer is never waited on.
SELECT status FROM turns WHERE id = sqlc.arg('turn_id');

-- name: IssueModelRelayScope :one
-- An attempt's scope, created or issued again: the next issuance, its
-- models, its ceiling and its deadline as given now, no refusal yet, and
-- what it was charged kept. No row for a revoked attempt.
INSERT INTO model_relay_scopes AS s (turn_id, models, ceiling_micros, expires_at)
VALUES (sqlc.arg('turn_id'), sqlc.arg('models')::text[], sqlc.arg('ceiling_micros'), sqlc.arg('expires_at'))
ON CONFLICT (turn_id) DO UPDATE
SET models = EXCLUDED.models, ceiling_micros = EXCLUDED.ceiling_micros, expires_at = EXCLUDED.expires_at,
    issuance = s.issuance + 1, refusal = NULL
WHERE s.revoked_at IS NULL
RETURNING s.id, s.issuance;

-- name: InsertModelRelayToken :exec
INSERT INTO model_relay_tokens (token_hash, scope_id, issuance, pass)
VALUES (sqlc.arg('token_hash'), sqlc.arg('scope_id'), sqlc.arg('issuance'), sqlc.arg('pass'));

-- name: RevokeModelRelayScope :execrows
-- Ends an attempt's calls for good. Returns rows updated: 0 when it was
-- already revoked, or never issued a token.
UPDATE model_relay_scopes SET revoked_at = sqlc.arg('revoked_at')
WHERE turn_id = sqlc.arg('turn_id') AND revoked_at IS NULL;

-- name: GetModelRelayToken :one
-- A token's pass, its attempt and the attempt's session, without a lock.
SELECT t.issuance AS token_issuance, t.pass, s.id AS scope_id, s.issuance, s.models, s.expires_at, s.revoked_at, u.session_id
FROM model_relay_tokens AS t
JOIN model_relay_scopes AS s ON s.id = t.scope_id
JOIN turns AS u ON u.id = s.turn_id
WHERE t.token_hash = sqlc.arg('token_hash');

-- name: LockModelRelayToken :one
-- The same under the attempt's row lock, with what it has been charged. A
-- caller that waited for the lock reads the row as the one before left it.
SELECT t.issuance AS token_issuance, t.pass, s.id AS scope_id, s.issuance, s.models, s.expires_at, s.revoked_at,
       s.ceiling_micros, s.charged_micros
FROM model_relay_tokens AS t
JOIN model_relay_scopes AS s ON s.id = t.scope_id
WHERE t.token_hash = sqlc.arg('token_hash')
FOR UPDATE OF s;

-- name: CountModelRelayCalls :one
-- An attempt's calls; those of its current issuance that can still be
-- running, open and started after running_since; and what every such call
-- holds, under any issuance. Run after the lock, in a statement of its own,
-- so it reads the calls the lock's last holder committed.
SELECT count(*) AS calls,
       count(*) FILTER (WHERE state = 'open' AND started_at > sqlc.arg('running_since') AND issuance = sqlc.arg('issuance')) AS in_flight,
       COALESCE(sum(reserved_micros) FILTER (WHERE state = 'open' AND started_at > sqlc.arg('running_since')), 0)::bigint AS running_micros
FROM model_relay_calls
WHERE scope_id = sqlc.arg('scope_id');

-- name: RecordModelRelayRefusal :exec
-- The first bound that refused a call of the current issuance.
UPDATE model_relay_scopes SET refusal = sqlc.arg('refusal')::text
WHERE id = sqlc.arg('scope_id') AND refusal IS NULL;

-- name: ChargeModelRelayScope :exec
-- Moves what an attempt is charged by delta: a reservation, or a settled
-- call's cost less its reservation.
UPDATE model_relay_scopes SET charged_micros = charged_micros + sqlc.arg('delta')::bigint
WHERE id = sqlc.arg('scope_id');

-- name: InsertModelRelayCall :one
INSERT INTO model_relay_calls (scope_id, issuance, pass, model, reserved_micros, started_at)
VALUES (sqlc.arg('scope_id'), sqlc.arg('issuance'), sqlc.arg('pass'), sqlc.arg('model'), sqlc.arg('reserved_micros'),
        sqlc.arg('started_at'))
RETURNING id;

-- name: LockModelRelayScope :exec
-- The attempt's row lock, taken before its call is read.
SELECT 1 FROM model_relay_scopes WHERE id = sqlc.arg('scope_id') FOR UPDATE;

-- name: GetModelRelayCall :one
SELECT state, reserved_micros FROM model_relay_calls
WHERE id = sqlc.arg('id') AND scope_id = sqlc.arg('scope_id');

-- name: EndModelRelayCall :exec
UPDATE model_relay_calls
SET state = sqlc.arg('state'), cost_micros = sqlc.arg('cost_micros')::bigint, answered_model = sqlc.narg('answered_model'),
    input_tokens = sqlc.narg('input_tokens'), cache_read_tokens = sqlc.narg('cache_read_tokens'),
    cache_write_tokens = sqlc.narg('cache_write_tokens'), cache_write_1h_tokens = sqlc.narg('cache_write_1h_tokens'),
    output_tokens = sqlc.narg('output_tokens'), http_status = sqlc.narg('http_status'), ended_at = sqlc.arg('ended_at')::timestamptz
WHERE id = sqlc.arg('id');

-- name: ReadModelRelayAttempt :many
-- An attempt's charge, ceiling and refusal, and how many calls of its
-- current issuance the provider answered for each pass, in one statement
-- and so one snapshot: a row per pass with such a call, or one with no pass
-- when there is none. No row at all for a turn no token was issued for.
SELECT s.charged_micros, s.ceiling_micros, s.refusal, c.pass, count(c.id) AS answered
FROM model_relay_scopes AS s
LEFT JOIN model_relay_calls AS c ON c.scope_id = s.id AND c.issuance = s.issuance AND c.state = 'answered'
WHERE s.turn_id = sqlc.arg('turn_id')
GROUP BY s.id, c.pass
ORDER BY c.pass;

-- name: ListModelRelayUsage :many
-- A token's attempt and every call it made, oldest first, in one statement
-- and so one snapshot: one row with no call when it made none, and none at
-- all for a token never issued. Without a lock.
SELECT t.issuance AS token_issuance, s.issuance, s.expires_at, s.revoked_at, s.ceiling_micros, s.refusal,
       c.id AS call_id, c.issuance AS call_issuance, c.pass, c.model, c.answered_model, c.state,
       COALESCE(c.cost_micros, c.reserved_micros, 0)::bigint AS charged_micros,
       c.input_tokens, c.cache_read_tokens, c.cache_write_tokens, c.output_tokens, c.started_at, c.ended_at
FROM model_relay_tokens AS t
JOIN model_relay_scopes AS s ON s.id = t.scope_id
LEFT JOIN model_relay_calls AS c ON c.scope_id = s.id
WHERE t.token_hash = sqlc.arg('token_hash')
ORDER BY c.started_at, c.id;
