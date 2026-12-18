-- Reverses 000207_review_verdict_findings.up.sql: the history table goes
-- with every row it held, and review_verdicts.kind with every stored kind.
-- Nothing can rebuild either, so after a re-up every verdict posted before
-- this down reads kind NULL and has no history. The verdict rows and
-- review_findings stay.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary without
-- this version. Do not run it against live pods of a binary that carries it:
-- its verdict insert names the column and writes the table, so every verdict
-- post fails (SQLSTATE 42703 or 42P01) until the older binary replaces the
-- pod; and a pod that restarts first applies this version again at boot.
-- Guarded: IF EXISTS, so it also runs when both are already gone. Catalog
-- changes: ACCESS EXCLUSIVE on review_verdicts and the dropped table for the
-- file's one implicit transaction.
DROP TABLE IF EXISTS review_verdict_findings;
ALTER TABLE review_verdicts DROP COLUMN IF EXISTS kind;
