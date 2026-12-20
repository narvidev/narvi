-- Reverses the review_finding_outcomes up. With turns.review_given_findings
-- goes the set of findings each turn's already-answered block listed, and
-- with review_verdict_findings.outcome every outcome a verdict stated; the
-- history rows of presence `answered` stay, as rows with no outcome. The
-- turns, the verdicts and every status stay.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary without
-- this version. Do not run it against live pods of a binary that carries it:
-- its turn insert and its history insert name the columns, and every read
-- that returns a whole turn row names one, so each fails with SQLSTATE 42703
-- until the older binary replaces the pod; and a pod that restarts first
-- applies this version again at boot. Guarded: IF EXISTS, so it also runs
-- when the columns are already gone. Catalog changes that rewrite nothing,
-- under ACCESS EXCLUSIVE on turns and review_verdict_findings for the
-- file's one implicit transaction.
ALTER TABLE review_verdict_findings DROP COLUMN IF EXISTS outcome;
ALTER TABLE turns DROP COLUMN IF EXISTS review_given_findings;
