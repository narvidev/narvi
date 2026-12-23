-- Technical plan §26.4: the review engine's bundle of a review attempt,
-- stored with its turn in the transaction that creates the turn, and read
-- by the dispatch that sends it: the attempt's prompt is rendered from the
-- bundle, not taken from turns.prompt.
--
--   - turn_id: the attempt's turn. One row per attempt composed by a binary
--     that carries this version; a follow-up mention, which is no attempt,
--     has none, and neither does an earlier turn.
--   - refused: why the attempt has no bundle, a lower-case word
--     (internal/app/reviewattempt's Refusal), NULL when it has one. Such a
--     turn is sent the text it stores, as before.
--   - cuts: what the composer left out to stay within the bundle's bounds,
--     how many of each, a JSON object (reviewattempt.Cuts); NULL for none.
--   - envelope: the turn's text around the attempt's prompt, split where
--     that prompt goes: a workflow step's template and outcome block, the
--     plan instruction. The text sent is its parts joined by the prompt, so
--     a template naming the prompt twice has three.
--   - bundle: the bundle as encoding/json wrote it (ReviewEngineBundle,
--     contracts/rest/v1). BYTEA, not JSONB: JSONB refuses an escaped NUL
--     and reorders the keys, and the engine is handed these very bytes.
--   - sha256: the bundle's, in hexadecimal, checked when it is read.
--
-- A table of its own, not columns of turns: every actor round and every
-- browser that opens a session read whole turn rows, and a bundle carries
-- the diff.
--
-- Go writes the values; no CHECK on refused, so a later reason needs no
-- migration. Nothing purges the table: a row lives as long as its turn
-- (docs/TECHNICAL_PLAN.md §26.4 has its size).
--
-- # Existing rows
--
-- None: nothing is backfilled, and a turn with no row is sent its stored
-- text.
--
-- # Locks
--
-- CREATE TABLE locks the new relation alone; its foreign key takes a SHARE
-- ROW EXCLUSIVE lock on turns for the moment of the CREATE, reading no row.
-- It waits behind any open transaction that has written turns, and every new
-- write of the table queues behind it, an instant once granted.
--
-- # Rolling deploy
--
-- The previous binary neither reads nor writes the table: a turn it creates
-- has no row, and one it dispatches is sent turns.prompt, which every turn
-- still stores.
--
-- # Rolling back
--
-- The previous binary cannot boot on this version ("no migration found for
-- version 229"). With the control plane scaled to zero, either keep the
-- table (`migrate force` to the version before this one; this file, run
-- again, keeps it and its rows) or run the down, which drops it.
CREATE TABLE IF NOT EXISTS review_attempt_bundles (
    turn_id    UUID PRIMARY KEY REFERENCES turns (id) ON DELETE CASCADE,
    refused    TEXT,
    cuts       JSONB,
    envelope   TEXT[],
    bundle     BYTEA,
    sha256     TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (num_nulls(envelope, bundle, sha256) = CASE WHEN refused IS NULL THEN 0 ELSE 3 END)
);
