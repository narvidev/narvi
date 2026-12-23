-- name: LockRepoRequestStore :one
-- Technical plan §52.4: a repository's opt-in before a write, under the
-- row's lock, so the write's audit row names the value it replaced and two
-- writers never both report the same change. No row: the repository was
-- never configured (off).
SELECT rs.request_store_enabled FROM repo_settings AS rs
WHERE rs.repo_full_name = sqlc.arg('repo_full_name')
FOR UPDATE;

-- name: SetRepoRequestStore :exec
-- §52.4: a repository's opt-in to the request store, column-scoped as
-- every repo_settings toggle is, run inside the caller's transaction
-- beside the audit row and, when it turns the store off, the deletion of
-- the repository's stored requests.
INSERT INTO repo_settings (repo_full_name, request_store_enabled, updated_at)
VALUES (sqlc.arg('repo_full_name'), sqlc.arg('enabled'), now())
ON CONFLICT (repo_full_name)
DO UPDATE SET request_store_enabled = EXCLUDED.request_store_enabled, updated_at = now();

-- name: LockRepoRequestStores :many
-- §52.4: the opt-in of each repository named (lower-case owner/repo),
-- read under a share lock, so a write that turns one off waits for the
-- caller's transaction, or the caller waits for it and reads it off. A
-- repository with no row is absent: the caller reads it as off. Taken
-- before the turn's own lock, in the order SetRepoRequestStore and the
-- deletion take them (a repository, then turns), so the two never wait
-- on each other in a cycle.
SELECT lower(rs.repo_full_name)::text AS repo, rs.request_store_enabled
FROM repo_settings AS rs
WHERE lower(rs.repo_full_name) = ANY(sqlc.arg('repos')::text[])
ORDER BY rs.repo_full_name
FOR SHARE;

-- name: ReadRepoRequestStores :many
-- §52.4: the opt-in of each repository named (lower-case owner/repo),
-- read without a lock: a dispatch's first look, which writes nothing and
-- takes no lock when a repository is off, so a turn of a session whose
-- store is off costs one read. Only when every one reads on does the
-- dispatch take LockRepoRequestStores and record the decision.
SELECT lower(rs.repo_full_name)::text AS repo, rs.request_store_enabled
FROM repo_settings AS rs
WHERE lower(rs.repo_full_name) = ANY(sqlc.arg('repos')::text[])
ORDER BY rs.repo_full_name;

-- name: SetTurnRequestStore :execrows
-- §52.4: whether the turn stores its steps' requests, decided at its first
-- dispatch, and the session's repositories then (lower-case owner/repo,
-- empty for a session with none). Written once: a turn already decided
-- (its repositories recorded) keeps its decision. Returns rows updated.
UPDATE turns
SET request_store = sqlc.arg('request_store'), request_store_repos = sqlc.arg('repos')::text[]
WHERE id = sqlc.arg('turn_id') AND request_store_repos IS NULL;

-- name: StopTurnRequestStore :exec
-- §52.4: the turn stores no longer, its session's repositories having
-- changed since it was decided. The repositories it was decided under stay
-- recorded, so turning one of them off still deletes what it stored.
UPDATE turns SET request_store = false WHERE id = sqlc.arg('turn_id') AND request_store;

-- name: GetTurnRequestStore :one
-- §52.4: the turn's decision and its repositories, without a lock, to
-- know which repositories to lock (they never change once recorded).
SELECT t.session_id, t.request_store, t.request_store_repos, t.request_store_bytes, t.created_at, t.completed_at
FROM turns AS t WHERE t.id = sqlc.arg('turn_id');

-- name: LockRequestStoreSession :one
-- §52.4: the session's FOR KEY SHARE lock, the one a step's insert takes
-- for its foreign key anyway, taken first, before the repository's and
-- the turn's: a session's actor locks the session FOR UPDATE before it
-- writes the session's turns, so a step's write that locked the turn
-- first and the session second would wait on the actor in a cycle. It
-- conflicts only with that lock and the session's deletion.
SELECT s.id FROM sessions AS s WHERE s.id = sqlc.arg('session_id') FOR KEY SHARE;

-- name: LockTurnRequestStoreBytes :one
-- §52.4: the turn's stored bytes under its row lock, so two writes never
-- both pass the turn's bound.
SELECT t.request_store_bytes FROM turns AS t WHERE t.id = sqlc.arg('turn_id') FOR UPDATE;

-- name: AddTurnRequestStoreBytes :exec
UPDATE turns SET request_store_bytes = request_store_bytes + sqlc.arg('charge')::bigint WHERE id = sqlc.arg('turn_id');

-- name: InsertTurnRequestChunks :exec
-- §52.4: chunks of the turn's requests, in one statement, the arrays one
-- element per chunk. Run under the turn's row lock with the chunks it does
-- not hold yet, so none conflicts.
INSERT INTO turn_request_segments (turn_id, digest, chunk, chunks, key_id, nonce, ciphertext, bytes)
SELECT sqlc.arg('turn_id'), unnest(sqlc.arg('digests')::text[]), unnest(sqlc.arg('places')::int[]),
       unnest(sqlc.arg('counts')::int[]), sqlc.arg('key_id'), unnest(sqlc.arg('nonces')::bytea[]),
       unnest(sqlc.arg('ciphertexts')::bytea[]), unnest(sqlc.arg('sizes')::int[]);

-- name: InsertTurnStepRequest :execrows
-- §52.4: a step's stored request (its sealed layout) or why it is not
-- stored, once: a replay conflicts away to nothing. Returns rows inserted.
INSERT INTO turn_step_requests (session_id, step_id, turn_id, state, key_id, nonce, sealed, request_bytes)
VALUES (sqlc.arg('session_id'), sqlc.arg('step_id'), sqlc.arg('turn_id'), sqlc.arg('state'), sqlc.narg('key_id'),
        sqlc.narg('nonce'), sqlc.narg('sealed'), sqlc.narg('request_bytes'))
ON CONFLICT (session_id, step_id) DO NOTHING;

-- name: GetTurnStepRequest :one
-- §52.4: a step's stored request and its turn, for the read.
SELECT r.turn_id, r.state, r.key_id, r.nonce, r.sealed, r.request_bytes, r.created_at,
       t.request_store, t.request_store_repos, t.created_at AS turn_created_at, t.completed_at AS turn_completed_at
FROM turn_step_requests AS r
JOIN turns AS t ON t.id = r.turn_id
WHERE r.session_id = sqlc.arg('session_id') AND r.step_id = sqlc.arg('step_id');

-- name: ListTurnRequestChunks :many
-- §52.4: every chunk held of the named segments of a turn, by segment
-- then chunk.
SELECT s.digest, s.chunk, s.chunks, s.key_id, s.nonce, s.ciphertext, s.bytes
FROM turn_request_segments AS s
WHERE s.turn_id = sqlc.arg('turn_id') AND s.digest = ANY(sqlc.arg('digests')::text[])
ORDER BY s.digest, s.chunk;

-- name: DeleteRepoRequestSegments :execrows
-- §52.4: turning a repository's store off deletes every segment of every
-- turn that stored under it, in the same transaction as the opt-in's write.
-- Driven by the segments themselves (at most 14 days of them), each joined
-- to its turn by key.
DELETE FROM turn_request_segments AS s
USING turns AS t
WHERE s.turn_id = t.id AND sqlc.arg('repo')::text = ANY(t.request_store_repos);

-- name: MarkRepoStepRequestsDeleted :execrows
-- §52.4: the same deletion for the steps: each stored step keeps a row
-- reading 'deleted', its sealed layout dropped, so a read says the store
-- was turned off rather than that the request never arrived. The sweep
-- removes the row with its turn's others.
UPDATE turn_step_requests AS r
SET state = 'deleted', key_id = NULL, nonce = NULL, sealed = NULL
FROM turns AS t
WHERE r.turn_id = t.id AND r.state = 'stored' AND sqlc.arg('repo')::text = ANY(t.request_store_repos);

-- name: ListExpiredRequestStoreTurns :many
-- §52.4: turns holding stored requests (or a step's record of one) whose
-- end, or creation when they never recorded one, is at or before cutoff
-- (the read calls a request expired from that instant), at most max_turns
-- of them.
WITH held AS (
    SELECT DISTINCT r.turn_id FROM turn_step_requests AS r
    UNION
    SELECT DISTINCT s.turn_id FROM turn_request_segments AS s
)
SELECT held.turn_id
FROM held
JOIN turns AS t ON t.id = held.turn_id
WHERE COALESCE(t.completed_at, t.created_at) <= sqlc.arg('cutoff')
ORDER BY held.turn_id
LIMIT sqlc.arg('max_turns');

-- name: DeleteTurnsRequestSegments :execrows
DELETE FROM turn_request_segments WHERE turn_id = ANY(sqlc.arg('turn_ids')::uuid[]);

-- name: DeleteTurnsStepRequests :execrows
DELETE FROM turn_step_requests WHERE turn_id = ANY(sqlc.arg('turn_ids')::uuid[]);

-- name: RecordSandboxGenCredential :exec
-- §52.4, the served credential: each provider credential the delivery
-- endpoint served a sandbox gen, first and last time.
INSERT INTO sandbox_gen_credentials (session_id, gen, provider, credential_id, scope)
VALUES (sqlc.arg('session_id'), sqlc.arg('gen'), sqlc.arg('provider'), sqlc.arg('credential_id'), sqlc.arg('scope'))
ON CONFLICT (session_id, gen, provider, credential_id)
DO UPDATE SET last_served_at = now();

-- name: ListSandboxGenCredentials :many
SELECT provider, credential_id, scope, first_served_at, last_served_at
FROM sandbox_gen_credentials
WHERE session_id = sqlc.arg('session_id') AND gen = sqlc.arg('gen')
ORDER BY provider, credential_id;

-- name: ListTurnRequestChunkSizes :many
-- §52.4: which chunks of the named segments a turn holds, and their
-- sizes, without their bytes: what a step's write checks before it records
-- the step as stored.
SELECT s.digest, s.chunk, s.chunks, s.bytes
FROM turn_request_segments AS s
WHERE s.turn_id = sqlc.arg('turn_id') AND s.digest = ANY(sqlc.arg('digests')::text[])
ORDER BY s.digest, s.chunk;

-- name: GetStepManifestTurn :one
-- §52.4: the turn a step's manifest was recorded on, for a read of a step
-- whose request has no row.
SELECT m.turn_id, t.request_store, t.created_at AS turn_created_at, t.completed_at AS turn_completed_at
FROM turn_step_manifests AS m
JOIN turns AS t ON t.id = m.turn_id
WHERE m.session_id = sqlc.arg('session_id') AND m.step_id = sqlc.arg('step_id');
