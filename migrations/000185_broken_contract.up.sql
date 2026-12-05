-- Technical plan §36: a turn that ends without the artifact it was mandated
-- to emit is failed, with a typed reason naming the contract it broke; for
-- the verdict contract, one reminder precedes the backstop.
--
-- turns.reminder_of: the turn a follow-up was created to remind, NULL for
-- every other turn. A follow-up asks for the verdict of the review its
-- reminded turn completed without posting one, and that verdict is
-- attributed to the reminded turn (httpapi's PostReviewVerdict). Once per
-- reminded turn: turns_one_reminder_per_turn. A follow-up is never a review
-- attempt itself: turns_reminder_not_attempt. ON DELETE CASCADE: a follow-up
-- means nothing without the turn it reminds, and a turn goes only with its
-- session, which takes both.
--
-- turns.missing_artifact: the mandated artifact a turn ended without --
-- 'verdict' (a failed turn, the backstop), 'answer' (a narrowed review
-- request that ended without one: the turn stays completed) -- NULL for
-- every other turn. TEXT with no CHECK, as end_reason (000159): a later
-- release adds 'step_outcome'. Written once, in the terminal transaction,
-- and never rewritten after it.
--
-- turns.verdict_posted_at: when the verdict endpoint recorded a verdict
-- attributed to this turn, in the transaction of its outbox row; the
-- evidence the backstop reads. NULL until then. A verdict posted after the
-- turn ended still stamps it, as data; it changes neither status nor
-- missing_artifact.
--
-- No backfill, no default: every turn that exists when this runs reads as
-- no reminder, nothing missing, and no verdict evidence.
--
-- # Locks
--
-- golang-migrate sends this file as one batch, one implicit transaction,
-- holding ACCESS EXCLUSIVE on turns from the first ADD COLUMN to the end of
-- the file. The columns rewrite nothing, but three statements each read the
-- whole table once under that lock: the foreign key's validation, the
-- partial unique index's build (a plain build: CREATE INDEX CONCURRENTLY is
-- not safe under this runner, for the reason 000144 gives) and the CHECK's
-- validation. Every value they read is NULL, so each pass is a sequential
-- scan with nothing to look up; turns holds one row a prompt, far fewer
-- than events, whose 3M rows 000144 measured in about 0.6 s. Every read
-- and write of turns waits for the file to end.
--
-- # Rolling deploy
--
-- The previous binary works with these columns present: every statement it
-- sends names its columns (sqlc writes each SELECT * and RETURNING * out as
-- a column list), so it neither reads nor writes them, and it never sets
-- reminder_of, so neither the index nor the CHECK can refuse its writes.
-- During the window it completes a review attempt with no verdict as
-- before, without a reminder. A follow-up this release created and that
-- binary dispatches runs as an ordinary turn: its verdict, posted to that
-- binary's endpoint, is attributed to the follow-up itself, and the
-- reminded attempt's check stays as it was until the pull request's next
-- review. Both are bounded to the deploy window.
--
-- # Rolling back
--
-- The previous binary cannot boot on this version ("no migration found for
-- version 185"). With the control plane scaled to zero, either keep the
-- columns (`migrate force 184`; this file, run again, keeps their values
-- and its guarded statements create nothing twice) or run the down.
ALTER TABLE turns
    ADD COLUMN IF NOT EXISTS reminder_of UUID REFERENCES turns(id) ON DELETE CASCADE,
    ADD COLUMN IF NOT EXISTS missing_artifact TEXT,
    ADD COLUMN IF NOT EXISTS verdict_posted_at TIMESTAMPTZ;

CREATE UNIQUE INDEX IF NOT EXISTS turns_one_reminder_per_turn
    ON turns (reminder_of) WHERE reminder_of IS NOT NULL;

ALTER TABLE turns DROP CONSTRAINT IF EXISTS turns_reminder_not_attempt;
ALTER TABLE turns ADD CONSTRAINT turns_reminder_not_attempt
    CHECK (reminder_of IS NULL OR is_review_attempt = false);
