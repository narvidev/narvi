-- Technical plan §21.5 (each measure recorded where it happens): each
-- verdict's kind, and each finding's presence in each verdict, as history.
--
--   - review_verdicts.kind: the verdict's kind, §21.1b's one rule applied
--     once by the verdict endpoint to the turn the verdict is attributed to
--     (reviewverdict.KindOf): `whole` for a review attempt
--     (turns.is_review_attempt), `unknown` for any other turn, since a
--     follow-up mention's turn is never a review attempt whether it asks for
--     the whole pull request or a part; `narrowed` and `delta` once a turn
--     records its review mode. NULL is "recorded before the column": every
--     row that exists when this runs, and every row the previous binary
--     writes. Go writes the values; no CHECK, so a later value needs no
--     migration.
--   - review_verdict_findings: one row per (verdict, finding identity) for
--     each finding the verdict reported (presence `reported`) and each
--     stored finding it did not report that still held the pull request
--     when it was posted (`carried_over`), with what that verdict said or
--     counted: the severity, the stored status and the standing the tally
--     read right after the verdict's upserts (NULL when no stored finding
--     backs the row), the source and addition check of a reported finding,
--     and whether this verdict's upsert created the stored finding
--     (first_publication). The head, time, kind, attempt and shadow flag
--     are the verdict row's. A finding neither reported nor held has no
--     row. Written in the verdict's own transaction, right after its row;
--     a verdict that gets no row (its turn recorded no head) writes none.
--
-- # Existing rows
--
-- Nothing is backfilled: review_verdicts never recorded which findings a
-- verdict carried, and review_findings is the latest state only. Every
-- existing verdict reads kind NULL and has no history, so the history of a
-- finding first published before this runs is incomplete: no row of it has
-- first_publication, which readers take as "history incomplete".
--
-- # Locks
--
-- The ADD COLUMN takes ACCESS EXCLUSIVE on review_verdicts for the file's
-- one implicit transaction: a nullable column with no default, a catalog
-- change that rewrites and reads no row. The new table's foreign key takes
-- SHARE ROW EXCLUSIVE on review_verdicts under it. It waits behind any open
-- transaction that has read or written review_verdicts (a verdict post
-- holds its insert until it commits), and every new read and insert of the
-- table queues behind it, an instant once granted.
--
-- # Rolling deploy
--
-- The previous binary names its columns (sqlc writes each SELECT * and
-- RETURNING * out as a column list), so it neither reads nor writes kind,
-- and it never names the new table: a verdict it posts during the rollout
-- reads kind NULL and has no history, so a finding it first publishes has
-- an incomplete history, the fail-safe reading.
--
-- # Rolling back
--
-- The previous binary cannot boot on this version ("no migration found for
-- version 207"). With the control plane scaled to zero, either keep the
-- table and the column (`migrate force 206`; this file, run again, keeps
-- them and their rows) or run the down, which drops both: the history
-- cannot be rebuilt, so every verdict posted before the down reads as
-- recorded before the column after a re-up.
ALTER TABLE review_verdicts ADD COLUMN IF NOT EXISTS kind TEXT;

CREATE TABLE IF NOT EXISTS review_verdict_findings (
    verdict_id        UUID NOT NULL REFERENCES review_verdicts(id) ON DELETE CASCADE,
    identity_hash     TEXT NOT NULL,
    presence          TEXT NOT NULL,
    severity          TEXT NOT NULL,
    status            TEXT,
    standing          TEXT,
    source            TEXT,
    addition_check    TEXT,
    first_publication BOOLEAN NOT NULL DEFAULT false,
    PRIMARY KEY (verdict_id, identity_hash)
);
