-- Step 233 (technical plan §30.8 as amended, §26.1): a finding enters a
-- repository's live era only through a live sighting -- a verdict that is
-- not suppressed in shadow publishing it at or after the repository's
-- promotion (repo_settings.live_egress_promoted_at). review_findings.
-- last_seen_at moves on every publication, shadow ones included (a
-- suppressed verdict under NARVI_SHADOW_MODE on an activated repository
-- among them), so it cannot be the fence: live_seen_at is.
--
-- review_findings.live_seen_at: when a non-suppressed verdict last
-- published the finding, NULL when none ever did. The verdict endpoint's
-- upsert sets it to clock_timestamp() for a live verdict -- taken after the
-- verdict transaction's per-pull-request lock, so a post that waited on
-- the lock orders its sighting after the wait -- and leaves it unchanged
-- for a suppressed one. The open-findings count, for the class and for
-- eligibility, and the re-review prompt's already-answered block read a
-- finding as part of the live era only when live_seen_at is at or after
-- the promotion (reviewpost.InLiveEra); while a repository is in shadow
-- there is no fence.
--
-- # Backfill
--
-- A row of a repository that is live now and was last seen at or after its
-- promotion is taken as live-sighted then (its last_seen_at), the reading
-- the live era had before this column existed. Every other row stays NULL:
-- a shadow repository has no fence, and a row of a live repository last
-- seen before its promotion was seen in shadow (or, for a repository
-- already live when migrations/000104 backfilled its fence, before that
-- fence existed: such a row counts again once a live review publishes it).
--
-- # The default
--
-- Set after the backfill, so it never applies to an existing row: an
-- insert that names no live_seen_at -- the previous binary's, during a
-- rolling deploy, whose verdicts on a live repository are live -- records
-- a live sighting now, so the merge gate counts that finding. This binary
-- always names the column, NULL for a suppressed verdict.
--
-- # Locks
--
-- ADD COLUMN with no default and SET DEFAULT are catalog changes that
-- rewrite nothing; the backfill rewrites only the rows it matches. All
-- three run under ACCESS EXCLUSIVE on review_findings for the file's one
-- implicit transaction; every read and upsert of the table waits for it.
--
-- # Rolling deploy and rolling back
--
-- The previous binary names its columns, so it neither reads nor writes
-- live_seen_at; its inserts take the default, its re-reports leave the
-- column as it was. It cannot boot on this version ("no migration found
-- for version 188"): with the control plane scaled to zero, either keep
-- the column (`migrate force 187`; this file, run again, changes nothing
-- already set) or run the down.
ALTER TABLE review_findings ADD COLUMN IF NOT EXISTS live_seen_at TIMESTAMPTZ;

UPDATE review_findings rf
SET live_seen_at = rf.last_seen_at
FROM repo_settings rs
WHERE rs.repo_full_name = rf.repo_full_name
  AND rs.live_egress_enabled
  AND rs.live_egress_promoted_at IS NOT NULL
  AND rf.last_seen_at >= rs.live_egress_promoted_at
  AND rf.live_seen_at IS NULL;

ALTER TABLE review_findings ALTER COLUMN live_seen_at SET DEFAULT now();
