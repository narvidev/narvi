-- Technical plan §52.4 (decision tracing): the exact provider request of
-- each model step of a pi turn, kept 14 days where every repository of the
-- session opted in, encrypted at rest; and which provider credential each
-- sandbox gen was served (§52.4, the served credential).
--
--   - repo_settings.request_store_enabled: the repository's opt-in, off by
--     default, written by a maintainer or an administrator in one audited
--     write. Turning it off deletes the repository's stored requests in the
--     same transaction.
--
--   - turns.request_store: whether the turn stores its steps' requests,
--     decided at its first dispatch (every repository of its session on;
--     a session with none never stores). turns.request_store_repos: the
--     session's repositories then, as lower-case owner/repo, so turning one
--     off finds the turns that stored under it without parsing clone URLs
--     again, and a write is refused once one of them is off; NULL until the
--     turn is decided. turns.request_store_bytes: what the turn has stored
--     so far, against its bound (64 MiB).
--
--   - turn_request_segments: one row per chunk of a segment of a turn's
--     requests (the system text, a tool declaration, a message), each held
--     once per turn. digest is an HMAC-SHA256, under the key derived from
--     NARVI_TRACE_KEY, of the segment's sha256, never the sha256 itself: a
--     plain hash of a short block would let a guess be confirmed. The
--     ciphertext is AES-256-GCM under the store's key (key_id names it), a
--     random 12-byte nonce per row, the turn, the digest and the chunk's
--     place as associated data. bytes is the chunk's plaintext size.
--
--   - turn_step_requests: one row per model step of a storing turn, keyed
--     like turn_step_manifests (migration 000212): state is 'stored', or
--     why the step's request is not (a lower-case word, kept as is so a
--     later reason is stored, never refused); sealed holds, encrypted as a
--     segment is, the request's ordered list of parts (each a segment, the
--     bytes between two spans included); request_bytes is the request's
--     size. Turning the store off keeps a stored step's row as 'deleted',
--     its sealed list dropped, so a read tells it from a request that never
--     arrived.
--
--   - sandbox_gen_credentials: each provider credential the delivery
--     endpoint served a sandbox gen, by provider, with its scope, so a
--     step a personal credential served is never replayed on the
--     deployment's (§52.5). A row per credential served, first and last
--     time; no foreign key to provider_credentials, so the record outlives
--     a deleted credential.
--
-- Every row of the three tables goes with its session by ON DELETE
-- CASCADE; the request store's rows are deleted 14 days after their turn
-- ended by a sweep (platform.Timeouts.RequestStoreRetention), and the
-- manifests stay.
--
-- # Existing rows
--
-- The three ADD COLUMNs carry constant defaults (or none): no table
-- rewrite. Every repository reads off, every turn stores nothing.
--
-- # Locks
--
-- ALTER TABLE takes an ACCESS EXCLUSIVE lock on repo_settings and on turns
-- for the moment of a catalog change; CREATE TABLE and its indexes lock the
-- new relations alone, their foreign keys a SHARE ROW EXCLUSIVE lock on
-- sessions and turns for the moment of the CREATE, reading no row.
--
-- # Rolling deploy
--
-- The previous binary never reads these columns or tables. No agent sends
-- a request segment yet, and nothing sets turns.request_store.
--
-- # Rolling back
--
-- The previous binary cannot boot on this version ("no migration found for
-- version 215"). With the control plane scaled to zero, either keep the
-- schema (`migrate force` to the version before this one; this file, run
-- again, keeps its rows) or run the down, which drops every stored request
-- and every served-credential record.
ALTER TABLE repo_settings ADD COLUMN IF NOT EXISTS request_store_enabled BOOLEAN NOT NULL DEFAULT false;

ALTER TABLE turns ADD COLUMN IF NOT EXISTS request_store BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE turns ADD COLUMN IF NOT EXISTS request_store_repos TEXT[];
ALTER TABLE turns ADD COLUMN IF NOT EXISTS request_store_bytes BIGINT NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS turn_request_segments (
    turn_id    UUID        NOT NULL REFERENCES turns(id) ON DELETE CASCADE,
    digest     TEXT        NOT NULL CHECK (digest ~ '^[0-9a-f]{64}$'),
    chunk      INTEGER     NOT NULL CHECK (chunk >= 0),
    chunks     INTEGER     NOT NULL CHECK (chunks >= 1 AND chunk < chunks),
    key_id     TEXT        NOT NULL CHECK (key_id ~ '^[0-9a-f]{16}$'),
    nonce      BYTEA       NOT NULL CHECK (octet_length(nonce) = 12),
    ciphertext BYTEA       NOT NULL,
    bytes      INTEGER     NOT NULL CHECK (bytes >= 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (turn_id, digest, chunk)
);

CREATE TABLE IF NOT EXISTS turn_step_requests (
    session_id    UUID        NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    step_id       TEXT        NOT NULL CHECK (step_id <> ''),
    turn_id       UUID        NOT NULL REFERENCES turns(id) ON DELETE CASCADE,
    state         TEXT        NOT NULL CHECK (state ~ '^[a-z_]{1,32}$'),
    key_id        TEXT        CHECK (key_id ~ '^[0-9a-f]{16}$'),
    nonce         BYTEA       CHECK (octet_length(nonce) = 12),
    sealed        BYTEA,
    request_bytes BIGINT      CHECK (request_bytes >= 0),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (session_id, step_id),
    CHECK ((state = 'stored') = (sealed IS NOT NULL AND nonce IS NOT NULL AND key_id IS NOT NULL))
);

CREATE INDEX IF NOT EXISTS turn_step_requests_turn ON turn_step_requests (turn_id);

CREATE TABLE IF NOT EXISTS sandbox_gen_credentials (
    session_id      UUID                      NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    gen             INTEGER                   NOT NULL CHECK (gen >= 1),
    provider        TEXT                      NOT NULL CHECK (provider <> ''),
    credential_id   UUID                      NOT NULL,
    scope           provider_credential_scope NOT NULL,
    first_served_at TIMESTAMPTZ               NOT NULL DEFAULT now(),
    last_served_at  TIMESTAMPTZ               NOT NULL DEFAULT now(),
    PRIMARY KEY (session_id, gen, provider, credential_id)
);
