-- Reverses the review_findings_fixed_head up. Every finding in status
-- `fixed` goes back to `open` first: the previous binary reads `fixed` as
-- not blocking, its upsert never reopens it and its already-answered block
-- leaves it out, so a confirmed fix it kept would never block again, however
-- often a review restated it. The next review judges each such finding
-- again. Then the column goes, with the head each fix was confirmed at; the
-- rows and every other status stay.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary without
-- this version. Do not run it against live pods of a binary that carries it:
-- its upsert, its status writes and every read that returns a whole finding
-- row name the column, so each fails with SQLSTATE 42703 until the older
-- binary replaces the pod; and a pod that restarts first applies this
-- version again at boot. Guarded: the UPDATE matches nothing the second time
-- and the DROP is IF EXISTS, so it also runs when the column is already
-- gone. The UPDATE takes ROW EXCLUSIVE and rewrites only the `fixed` rows;
-- the DROP is a catalog change that rewrites nothing, under ACCESS EXCLUSIVE
-- on review_findings for the file's one implicit transaction.
UPDATE review_findings SET status = 'open' WHERE status = 'fixed';
ALTER TABLE review_findings DROP COLUMN IF EXISTS fixed_head_sha;
