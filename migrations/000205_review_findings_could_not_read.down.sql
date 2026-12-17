-- Reverses the review_findings_could_not_read up. With the two columns goes
-- the record of what each finding's claim rested on that the reviewer could
-- not read: every such open finding counts in the author's count of
-- blocking findings again, as before. The rows, their statuses and their
-- severities stay.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary without
-- this version. Do not run it against live pods of a binary that carries it:
-- its upsert and every read that returns a whole finding row name the
-- columns, so each fails with SQLSTATE 42703 until the older binary replaces
-- the pod; and a pod that restarts first applies this version again at boot.
-- Guarded: IF EXISTS, so it also runs when the columns are already gone. A
-- catalog change that rewrites nothing, under ACCESS EXCLUSIVE on
-- review_findings for the file's one implicit transaction.
ALTER TABLE review_findings DROP CONSTRAINT IF EXISTS review_findings_could_not_read_pair;
ALTER TABLE review_findings DROP COLUMN IF EXISTS could_not_read_reference;
ALTER TABLE review_findings DROP COLUMN IF EXISTS could_not_read_kind;
