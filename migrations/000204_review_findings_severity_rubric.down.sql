-- Reverses the review_findings_severity_rubric up. With the two columns
-- goes the record of which findings were rated under the severity rubric
-- and which a rubric-rated publication ever rated above low: every open low
-- finding blocks again, as before the rubric. The rows, their statuses and
-- their severities stay.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary without
-- this version. Do not run it against live pods of a binary that carries it:
-- its upsert and every read that returns a whole finding row name the
-- columns, so each fails with SQLSTATE 42703 until the older binary replaces
-- the pod; and a pod that restarts first applies this version again at boot.
-- Guarded: IF EXISTS, so it also runs when the columns are already gone. A
-- catalog change that rewrites nothing, under ACCESS EXCLUSIVE on
-- review_findings for the file's one implicit transaction.
ALTER TABLE review_findings DROP COLUMN IF EXISTS rubric_blocking;
ALTER TABLE review_findings DROP COLUMN IF EXISTS severity_rubric;
