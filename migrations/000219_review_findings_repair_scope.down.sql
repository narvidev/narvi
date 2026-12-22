-- Reverses the review_findings_repair_scope up. With the columns go the
-- record of each finding's defect class and repair scope, on the findings
-- and in each verdict's history; the rows, their statuses, severities and
-- standings stay, and nothing that decides a standing, a count, a verdict's
-- class or a merge ever read them.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary without
-- this version. Do not run it against live pods of a binary that carries it:
-- its upsert, its history insert and every read that returns a whole
-- finding row name the columns, so each fails with SQLSTATE 42703 until the
-- older binary replaces the pod; and a pod that restarts first applies this
-- version again at boot. Guarded: IF EXISTS, so it also runs when the
-- columns are already gone. Catalog changes that rewrite nothing, each table
-- under ACCESS EXCLUSIVE for the file's one implicit transaction.
ALTER TABLE review_verdict_findings DROP CONSTRAINT IF EXISTS review_verdict_findings_defect_class_pair;
ALTER TABLE review_verdict_findings DROP COLUMN IF EXISTS repair_scope;
ALTER TABLE review_verdict_findings DROP COLUMN IF EXISTS defect_class_version;
ALTER TABLE review_verdict_findings DROP COLUMN IF EXISTS defect_class;

ALTER TABLE review_findings DROP CONSTRAINT IF EXISTS review_findings_repair_locator_pattern;
ALTER TABLE review_findings DROP CONSTRAINT IF EXISTS review_findings_defect_class_pair;
ALTER TABLE review_findings DROP COLUMN IF EXISTS repair_locator;
ALTER TABLE review_findings DROP COLUMN IF EXISTS repair_scope;
ALTER TABLE review_findings DROP COLUMN IF EXISTS defect_class_version;
ALTER TABLE review_findings DROP COLUMN IF EXISTS defect_class;
