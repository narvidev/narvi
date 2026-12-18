-- Technical plan §52.3 (decision tracing): one row per model step of a pi
-- turn, the step's manifest -- what was in its request, unit by unit, and
-- the decision it took, with no text.
--
-- Keyed like turn_step_costs (migrations 000099, 000100): (session_id,
-- step_id), the stepId a step's step_start and step_finish carry, so a
-- replayed step_manifest writes nothing again; turn_id is the turn
-- processing when the event lands (§25.15's attribution), so the record is
-- the turn's, never a second registry (D-19). A table of its own rather
-- than columns of turn_step_costs, where a row with a NULL cost means
-- unpriced: a manifest-only row there would read as an unpriced step.
--
--   - lane: '' for the turn's main lane, else the sub-task lane's id.
--   - step_index: the step's position in its lane, from 1.
--   - capture: 'recorded', or 'missing' when the runtime opened the step
--     with no request recorded for it (any lower-case word is kept: a
--     later value is stored, never refused).
--   - segmented, rebased: whether the request was cut into labelled spans;
--     whether entered is the full listing (else a delta).
--   - entered: the units that entered (JSON array), left_ordinals: those
--     that left. A unit carries a kind, an origin (a path, a name), a
--     repository and a version (a git id, a sha256 of public text, or an
--     HMAC of content); never text.
--   - decision: the step's tool calls normalised to a class and a target
--     (JSON array); every free text as an HMAC under key_id, or dropped
--     when key_id is NULL (no NARVI_TRACE_KEY).
--   - response_model, effort, stop_reason, input_transformed,
--     server_tools, payload_sha256, payload_bytes: the response's and the
--     request's facts.
--
-- Kept as long as its turn (the owner's decision of 2026-12-18): it goes
-- with its turn and its session by ON DELETE CASCADE.
--
-- # Locks
--
-- CREATE TABLE and its index take locks on the new relation alone; the
-- foreign keys take a SHARE ROW EXCLUSIVE lock on sessions and turns for
-- the moment of the CREATE, and read no row of them.
--
-- # Rolling deploy
--
-- The previous binary never reads or writes this table. No agent sends a
-- step_manifest yet; one that reaches the previous binary is stored as a
-- raw event, which nothing reads.
--
-- # Rolling back
--
-- The previous binary cannot boot on this version ("no migration found for
-- version 212"). With the control plane scaled to zero, either keep the
-- table (`migrate force` to the version before this one; this file, run
-- again, keeps its rows) or run the down, which drops it and every
-- manifest recorded.
CREATE TABLE IF NOT EXISTS turn_step_manifests (
    session_id        UUID        NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    step_id           TEXT        NOT NULL CHECK (step_id <> ''),
    turn_id           UUID        NOT NULL REFERENCES turns(id) ON DELETE CASCADE,
    lane              TEXT        NOT NULL DEFAULT '',
    step_index        INTEGER     NOT NULL CHECK (step_index >= 1),
    capture           TEXT        NOT NULL CHECK (capture ~ '^[a-z_]{1,32}$'),
    segmented         BOOLEAN     NOT NULL,
    rebased           BOOLEAN     NOT NULL,
    entered           JSONB       NOT NULL CHECK (jsonb_typeof(entered) = 'array'),
    left_ordinals     INTEGER[]   NOT NULL DEFAULT '{}',
    decision          JSONB       NOT NULL CHECK (jsonb_typeof(decision) = 'array'),
    key_id            TEXT        CHECK (key_id ~ '^[0-9a-f]{16}$'),
    response_model    TEXT,
    effort            TEXT,
    stop_reason       TEXT,
    input_transformed BOOLEAN     NOT NULL DEFAULT false,
    server_tools      BOOLEAN     NOT NULL DEFAULT false,
    payload_sha256    TEXT        CHECK (payload_sha256 ~ '^[0-9a-f]{64}$'),
    payload_bytes     BIGINT      CHECK (payload_bytes >= 0),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (session_id, step_id)
);

CREATE INDEX IF NOT EXISTS turn_step_manifests_turn ON turn_step_manifests (turn_id, lane, step_index);
