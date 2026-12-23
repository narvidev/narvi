-- Technical plan §45.5 (the model relay's ledger): what one review attempt
-- may call through the relay, the tokens its passes call under, and every
-- call made, with what it cost.
--
--   - model_relay_scopes: one row per attempt, keyed by its turn. models is
--     the list the attempt may call, each "provider/model"; ceiling_micros
--     the most its calls may cost, in micro-dollars; charged_micros what
--     they have cost under every issuance, a call not ended counting its
--     reservation. Every reservation and every settlement takes this row's
--     lock, so two calls never pass the ceiling together. issuance counts
--     the times tokens were issued: the attempt handed to another sandbox
--     gen gets new ones, and the earlier ones stop. revoked_at ends the
--     attempt for good. refusal is the first bound that refused a call of
--     the current issuance ('ceiling', 'call_limit'), NULL when none did.
--     kind is 'review_attempt', the one kind so far.
--
--   - model_relay_tokens: one row per pass and issuance. token_hash is the
--     sha256 of the token, which is stored nowhere (the CHECK refuses
--     anything that is not one); pass is the engine's pass
--     (reviewengine.Pass) every call under that token counts for.
--
--   - model_relay_calls: one row per call the relay let through, written
--     with its reservation before the provider is called. state is 'open'
--     until the call ends, then 'answered' (the provider finished its
--     message) or 'failed'; a call cut off by a crash stays 'open' and its
--     reservation charged. cost_micros is what it was charged in the end,
--     the reservation when its cost is not known. The token counts and
--     answered_model are the provider's words, NULL when it gave none.
--     Neither a request nor an answer is stored.
--
-- Every row goes with its turn, and so with its session, by ON DELETE
-- CASCADE.
--
-- # Locks
--
-- CREATE TABLE and its indexes lock the new relations alone; the foreign
-- key on turns takes a SHARE ROW EXCLUSIVE lock on it for the moment of the
-- CREATE, and reads no row.
--
-- # Rolling deploy
--
-- The previous binary never reads these tables, and nothing issues a token
-- yet.
--
-- # Rolling back
--
-- The previous binary cannot boot on this version ("no migration found for
-- version 227"). With the control plane scaled to zero, either keep the
-- tables (`migrate force` to the previous binary's last version; this file,
-- run again, keeps their rows) or run the down, which drops them with every
-- cost they recorded.
CREATE TABLE IF NOT EXISTS model_relay_scopes (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    kind           TEXT        NOT NULL DEFAULT 'review_attempt' CHECK (kind = 'review_attempt'),
    turn_id        UUID        NOT NULL UNIQUE REFERENCES turns(id) ON DELETE CASCADE,
    models         TEXT[]      NOT NULL CHECK (cardinality(models) >= 1),
    ceiling_micros BIGINT      NOT NULL CHECK (ceiling_micros > 0),
    charged_micros BIGINT      NOT NULL DEFAULT 0 CHECK (charged_micros >= 0),
    issuance       INTEGER     NOT NULL DEFAULT 1 CHECK (issuance >= 1),
    expires_at     TIMESTAMPTZ NOT NULL,
    revoked_at     TIMESTAMPTZ,
    refusal        TEXT        CHECK (refusal ~ '^[a-z_]{1,32}$'),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS model_relay_tokens (
    token_hash TEXT        PRIMARY KEY CHECK (token_hash ~ '^[0-9a-f]{64}$'),
    scope_id   UUID        NOT NULL REFERENCES model_relay_scopes(id) ON DELETE CASCADE,
    issuance   INTEGER     NOT NULL CHECK (issuance >= 1),
    pass       TEXT        NOT NULL CHECK (pass ~ '^[a-z_]{1,32}$'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (scope_id, issuance, pass)
);

CREATE TABLE IF NOT EXISTS model_relay_calls (
    id                    UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    scope_id              UUID        NOT NULL REFERENCES model_relay_scopes(id) ON DELETE CASCADE,
    issuance              INTEGER     NOT NULL CHECK (issuance >= 1),
    pass                  TEXT        NOT NULL CHECK (pass ~ '^[a-z_]{1,32}$'),
    model                 TEXT        NOT NULL CHECK (model <> ''),
    state                 TEXT        NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'answered', 'failed')),
    reserved_micros       BIGINT      NOT NULL CHECK (reserved_micros > 0),
    cost_micros           BIGINT      CHECK (cost_micros >= 0),
    answered_model        TEXT,
    input_tokens          BIGINT,
    cache_read_tokens     BIGINT,
    cache_write_tokens    BIGINT,
    cache_write_1h_tokens BIGINT,
    output_tokens         BIGINT,
    http_status           INTEGER,
    started_at            TIMESTAMPTZ NOT NULL,
    ended_at              TIMESTAMPTZ,
    CONSTRAINT model_relay_calls_ended CHECK (
        (state = 'open') = (cost_micros IS NULL) AND (state = 'open') = (ended_at IS NULL))
);

CREATE INDEX IF NOT EXISTS model_relay_calls_scope_idx ON model_relay_calls (scope_id);
