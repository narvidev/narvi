-- Reverses the review_findings_rethink up. With the columns go the record
-- of which findings the server asked to rethink, and why, on the findings
-- and in each verdict's history, and when each fix was recorded; the rows,
-- their statuses, severities, standings and the reviewer's own scopes stay,
-- and nothing that decides a standing, a count, a verdict's class or a merge
-- ever read them. The head apply-suggestion recorded in fixed_head_sha stays
-- on its `fix_applied` rows: the previous binary reads that column only for
-- `fixed`.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary without
-- this version. Do not run it against live pods of a binary that carries it:
-- its upsert, its history insert and every read that returns a whole
-- finding row name the columns, so each fails with SQLSTATE 42703 until the
-- older binary replaces the pod; and a pod that restarts first applies this
-- version again at boot. Guarded: IF EXISTS, so it also runs when the
-- columns are already gone. Catalog changes that rewrite nothing, each table
-- under ACCESS EXCLUSIVE for the file's one implicit transaction.
ALTER TABLE review_verdict_findings DROP CONSTRAINT IF EXISTS review_verdict_findings_rethink_reported;
ALTER TABLE review_verdict_findings DROP COLUMN IF EXISTS rethink_escalated;

ALTER TABLE review_findings DROP CONSTRAINT IF EXISTS review_findings_rethink_head;
ALTER TABLE review_findings DROP COLUMN IF EXISTS fixed_at;
ALTER TABLE review_findings DROP COLUMN IF EXISTS rethink_after_head_sha;
ALTER TABLE review_findings DROP COLUMN IF EXISTS rethink_after_identity;
