-- Step 233 (technical plan §30.8, §26.1): which findings a live verdict has
-- reported, for display only. Every open finding counts -- for a verdict's
-- class, its blocker count and its risk label, and for eligibility -- shadow-
-- era ones included; but a verdict delivered live never quotes the text of a
-- carried-over finding that only shadow reviews recorded, showing one line of
-- counts by severity instead. review_findings is written in shadow exactly as
-- live (§30.6), so this column is what tells the two apart.
--
-- review_findings.live_seen_at: when a verdict that was not suppressed in
-- shadow last published the finding, NULL when none ever did. The verdict
-- endpoint's upsert sets it for a live delivery and leaves it unchanged for a
-- suppressed one; it is never cleared. Nothing counts by it, no gate reads it,
-- and no status is ever rewritten from it.
--
-- # Backfill
--
-- Every row that exists when the column is added is marked as reported live
-- (live_seen_at = last_seen_at). Which of them a live verdict published was
-- never recorded, and the one error this must not make is hiding the text of
-- a finding a live verdict already showed; the cost is that a row only shadow
-- recorded before this migration can be quoted. The backfill runs only while
-- the column has no default, so running this file again (`migrate force
-- 187`, then up) never marks as reported live a row this version wrote
-- unreported.
--
-- # The default
--
-- Set after the backfill, so it never applies to an existing row: an insert
-- that names no live_seen_at -- the previous binary's, during a rolling
-- deploy -- is marked as reported live, again never hiding a live verdict's
-- text. This binary always names the column, NULL for a suppressed verdict.
--
-- # Locks
--
-- ADD COLUMN with no default and SET DEFAULT rewrite nothing; the backfill
-- rewrites every row of review_findings, a table bounded per pull request.
-- All run under ACCESS EXCLUSIVE on review_findings for the file's one
-- implicit transaction; every read and upsert of the table waits for it.
--
-- # Rolling deploy and rolling back
--
-- The previous binary names its columns, so it neither reads nor writes
-- live_seen_at; its inserts take the default, its re-reports leave the
-- column as it was. It cannot boot on this version ("no migration found for
-- version 188"): with the control plane scaled to zero, either keep the
-- column (`migrate force 187`) or run the down.
ALTER TABLE review_findings ADD COLUMN IF NOT EXISTS live_seen_at TIMESTAMPTZ;

-- Only while the column has no default yet, that is on the run that added
-- it: a later run finds the default this file sets below and backfills
-- nothing.
UPDATE review_findings
SET live_seen_at = last_seen_at
WHERE live_seen_at IS NULL
  AND (SELECT column_default FROM information_schema.columns
       WHERE table_schema = current_schema() AND table_name = 'review_findings' AND column_name = 'live_seen_at') IS NULL;

ALTER TABLE review_findings ALTER COLUMN live_seen_at SET DEFAULT now();
