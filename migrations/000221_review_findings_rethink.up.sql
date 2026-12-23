-- Technical plan §26.1 (a defect class that comes back after a fix asks for
-- a rethink): the server's own word on a finding's repair scope, beside the
-- reviewer's (repair_scope, migration 000219), and whether each verdict
-- raised it.
--
--   - review_findings.rethink_after_identity: the identity of the earlier
--     finding of the same pull request, its fix already at the head, whose
--     defect class this finding brought back
--     (reviewpost.EscalateRepairScopes). Set or cleared in the transaction
--     of a verdict that reports the finding and judges it, a whole one of
--     the pull request's newest attempt, after its status decisions; any
--     other verdict leaves it. NULL when the server asked for nothing: the
--     finding's scope is then the reviewer's.
--   - review_findings.rethink_after_head_sha: the head that earlier
--     finding's fix reached, as fixed_head_sha held it then; NULL when none
--     was recorded, and never set alone (the CHECK below).
--   - review_findings.fixed_at: when the fix behind `fix_applied`,
--     `fix_merged` or `fixed` was recorded, on the database's clock, as
--     turns.created_at is; NULL for any other status. A review whose attempt
--     was created before it did not see the fix, so nothing it raises came
--     back after it.
--   - review_verdict_findings.rethink_escalated: whether this verdict raised
--     the finding's scope to rethink. True or false on every finding a
--     verdict that judges reported, NULL on every other row, which the rule
--     did not judge, and on every row written before this column (the CHECK
--     allows it on a reported row alone).
--
-- Nothing that decides a severity, a standing, a count, the verdict's class
-- or a merge reads any of them.
--
-- fixed_head_sha (migration 000216) keeps its column and gains a writer:
-- from this version, apply-suggestion records the commit it made there with
-- the status `fix_applied`, so it reads as the head the finding's fix
-- reached, for `fixed` and `fix_applied` alike. Every write that moves the
-- status away from either still clears it.
--
-- # Existing rows
--
-- Every row reads NULL in every column: no scope was ever raised. A finding
-- whose suggestion was applied before this runs keeps fixed_head_sha NULL,
-- and a fix recorded before this runs has no date: it counts only for a
-- review of the very head it reached. Nothing is backfilled.
--
-- # Locks
--
-- ADD COLUMN with no default rewrites no row; the CHECKs are validated by a
-- scan of each table, both bounded per pull request. Each table is held
-- under ACCESS EXCLUSIVE for the file's one implicit transaction; every
-- read and write of review_findings and review_verdict_findings waits for
-- it. It names no other table.
--
-- # Rolling deploy
--
-- The previous binary names its columns, so it neither reads nor writes
-- these. A finding it re-publishes keeps the escalation a newer binary
-- recorded, until a newer binary's verdict judges it; its apply-suggestion
-- clears fixed_head_sha, and it reads that column only for `fixed`. A fix it
-- records has no date, or keeps an earlier fix's of the same finding.
--
-- # Rolling back
--
-- The previous binary cannot boot on this version ("no migration found for
-- version 221"). With the control plane scaled to zero, either keep the
-- columns (`migrate force` to the previous binary's last version; this
-- file, run again, keeps their values) or run the down, which drops them.
ALTER TABLE review_findings ADD COLUMN IF NOT EXISTS rethink_after_identity TEXT;
ALTER TABLE review_findings ADD COLUMN IF NOT EXISTS rethink_after_head_sha TEXT;
ALTER TABLE review_findings ADD COLUMN IF NOT EXISTS fixed_at TIMESTAMPTZ;
ALTER TABLE review_findings DROP CONSTRAINT IF EXISTS review_findings_rethink_head;
ALTER TABLE review_findings ADD CONSTRAINT review_findings_rethink_head
    CHECK (rethink_after_head_sha IS NULL OR rethink_after_identity IS NOT NULL);

ALTER TABLE review_verdict_findings ADD COLUMN IF NOT EXISTS rethink_escalated BOOLEAN;
ALTER TABLE review_verdict_findings DROP CONSTRAINT IF EXISTS review_verdict_findings_rethink_reported;
ALTER TABLE review_verdict_findings ADD CONSTRAINT review_verdict_findings_rethink_reported
    CHECK (rethink_escalated IS NULL OR presence = 'reported');
