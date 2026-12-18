-- Technical plan §33.6 (every guard is registered and counted): one row
-- per case a guard was evaluated in, so a host that evaluates the same
-- case again -- a verdict re-posted at the same head, a worker
-- re-validating the same head every tick -- counts it once.
--
--   - host: the host operation that evaluated the guard
--     (internal/domain/guard.Host, e.g. verdict_posted).
--   - subject_kind, subject_ref, subject_rev: the case. A pull request is
--     "owner/repo#123" at its head SHA; a session is its id, with an empty
--     revision.
--   - guard: the registry key of the guard evaluated
--     (internal/domain/guard.Key), or '*' for the host's own row: the
--     case the host ran, whichever guards it read.
--   - first_evaluated_at: when the guard was first evaluated in the case.
--   - refused_at, refused_reason: the case's first refusal by the guard,
--     with its reason; NULL until it refuses, and never changed after.
--     A later refusal for another reason is not recorded here.
--
-- The record is the readout's exact source; the guard_cases_* counters
-- (internal/app/guardcount) add one for each row an upsert inserts and
-- for each refusal it sets, so the two agree. Postgres keeps the case's
-- identity, which a metric label cannot carry (§33.3).
--
-- # Locks
--
-- CREATE TABLE and its indexes take locks on the new relation alone; no
-- existing table is touched.
--
-- # Rolling deploy
--
-- The previous binary never reads or writes this table. Verdicts it posts
-- during the rollout are not recorded; the next post at the same head is.
--
-- # Rolling back
--
-- The previous binary cannot boot on this version ("no migration found for
-- version 208"). With the control plane scaled to zero, either keep the
-- table (`migrate force` to the version before this one; this file, run
-- again, keeps its rows) or run the down, which drops it and every case
-- recorded.
CREATE TABLE IF NOT EXISTS guard_cases (
    host               TEXT        NOT NULL CHECK (host <> ''),
    subject_kind       TEXT        NOT NULL CHECK (subject_kind IN ('pull_request', 'session')),
    subject_ref        TEXT        NOT NULL CHECK (subject_ref <> ''),
    subject_rev        TEXT        NOT NULL DEFAULT '',
    guard              TEXT        NOT NULL CHECK (guard <> ''),
    first_evaluated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    refused_at         TIMESTAMPTZ,
    refused_reason     TEXT,
    CHECK ((refused_at IS NULL) = (refused_reason IS NULL)),
    PRIMARY KEY (host, subject_kind, subject_ref, subject_rev, guard)
);

CREATE INDEX IF NOT EXISTS guard_cases_first_evaluated_at ON guard_cases (first_evaluated_at);

CREATE INDEX IF NOT EXISTS guard_cases_refused_at ON guard_cases (refused_at) WHERE refused_at IS NOT NULL;
