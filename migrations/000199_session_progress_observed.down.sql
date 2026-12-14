-- Reverses the session_progress_observed up: drops the start of every
-- session's no-progress window and the kind of signal that opened it. Every
-- mark is lost; an up run after it opens every session's window at that
-- up's own instant, with a NULL kind, as the first up did.
--
-- RUN IT WITH THE CONTROL PLANE SCALED TO ZERO, then deploy a binary
-- without this version. Do not run it against live pods of a binary that
-- carries it: every query of that binary that returns a whole session row
-- names both columns (sqlc writes each SELECT * and RETURNING * out as a
-- column list), so each fails with SQLSTATE 42703 and no session is read,
-- created or advanced until the older binary replaces the pod; and a pod
-- that restarts first applies this version again at boot.
--
-- Locks: two catalog changes under ACCESS EXCLUSIVE on sessions, held until
-- the file ends; no rewrite, no scan.
--
-- Guarded: IF EXISTS, so it also runs when the columns are already gone.
ALTER TABLE sessions DROP COLUMN IF EXISTS progress_observed_kind;
ALTER TABLE sessions DROP COLUMN IF EXISTS progress_observed_at;
