-- Queries backing ReviewFindingStore ("sentinels + suggestions",
-- §17/§22.1) -- see migrations/000046_review_findings.up.sql's own doc
-- comment for the full table design.

-- name: UpsertReviewFinding :one
-- The one write every verdict post with findings makes, once per finding
-- (internal/adapters/inbound/httpapi/reviewverdict.go) -- idempotent
-- create-or-update keyed on (repo_full_name, pr_number, identity_hash),
-- mirroring repo_settings'/github_pr_sessions' own established "INSERT
-- ... ON CONFLICT" idiom. Critically, ONLY last_seen_head_sha/last_seen_at
-- (and the latest-publication and live-era columns below) are overwritten
-- on a re-report of the SAME identity -- status,
-- rebuttal_text, rebutted_by, rebutted_at, fix_child_session_id, and
-- fix_pr_number are all PRESERVED (never reset back to 'open'/NULL),
-- which is exactly what makes a finding re-reported on a LATER commit
-- still read as "already rebutted"/"already fix_open" rather than
-- silently reverting to looking brand new.
--
-- reported_source/addition_check (§26.6's amendment, migrations/
-- 000154_review_findings_source.up.sql) describe the finding's LATEST
-- publication, so a re-report overwrites them just as it moves
-- last_seen_at: a counter-review addition published unverified and later
-- re-published checked, or re-reported by the primary reviewer, reads as
-- that later publication says. A row first published before 000154 gets
-- both on its next publication.
--
-- severity follows the latest publication too (§26.1, docs/
-- DECISIONS.md): the verdict's class, risk and label count each
-- open finding at its stored severity (reviewpost.TallyOpenFindings, read
-- right after these upserts in the same transaction), so a finding
-- re-reported at another severity counts at the one the verdict's own
-- appendix shows.
--
-- The live era (§30.8 as amended, migrations/000188): live_sighting is
-- true exactly when the posting verdict is not suppressed in shadow (the
-- repository is live now, the deployment is not in NARVI_SHADOW_MODE, and
-- the attempt was prepared in the current live era), and only such a
-- publication sets live_seen_at, the column the era fence reads; a
-- suppressed verdict leaves it as it was (NULL on a row it inserts).
-- last_seen_at and live_seen_at take clock_timestamp(), not now(): this
-- statement runs after the verdict transaction's per-pull-request lock, so
-- a post that waited on it records its sighting after the wait, never at
-- its transaction's start.
--
-- A live sighting that brings a row into the live era -- its live_seen_at
-- NULL or before the promotion -- also clears a rebuttal recorded before
-- the promotion, setting the row back to 'open': a rebuttal made in shadow
-- (or before a demotion and the re-promotion since) answers nothing in the
-- live era, and the stored row, the readout, the web's dismiss action and
-- the tally must agree on that. A rebuttal recorded at or after the
-- promotion stands. Otherwise status and the rebuttal fields are preserved.
WITH era AS (
    SELECT (SELECT rs.live_egress_promoted_at FROM repo_settings rs WHERE rs.repo_full_name = $1) AS since
)
INSERT INTO review_findings (
    repo_full_name, pr_number, identity_hash, sentinel_kind, severity,
    file_path, line, description, suggested_fix,
    reported_source, addition_check, last_seen_at, live_seen_at
)
VALUES ($1, $2, $3, sqlc.narg('sentinel_kind'), $4, $5, sqlc.narg('line'), $6, sqlc.narg('suggested_fix'),
    sqlc.narg('reported_source'), sqlc.narg('addition_check'), clock_timestamp(),
    CASE WHEN sqlc.arg('live_sighting')::bool THEN clock_timestamp() END)
ON CONFLICT (repo_full_name, pr_number, identity_hash)
DO UPDATE SET last_seen_at = clock_timestamp(),
    severity = EXCLUDED.severity,
    reported_source = EXCLUDED.reported_source,
    addition_check = EXCLUDED.addition_check,
    live_seen_at = COALESCE(EXCLUDED.live_seen_at, review_findings.live_seen_at),
    status = CASE WHEN EXCLUDED.live_seen_at IS NOT NULL AND review_findings.status = 'rebutted'
            AND (review_findings.live_seen_at IS NULL OR review_findings.live_seen_at < (SELECT since FROM era))
            AND (review_findings.rebutted_at IS NULL OR review_findings.rebutted_at < (SELECT since FROM era))
        THEN 'open' ELSE review_findings.status END,
    rebuttal_text = CASE WHEN EXCLUDED.live_seen_at IS NOT NULL AND review_findings.status = 'rebutted'
            AND (review_findings.live_seen_at IS NULL OR review_findings.live_seen_at < (SELECT since FROM era))
            AND (review_findings.rebutted_at IS NULL OR review_findings.rebutted_at < (SELECT since FROM era))
        THEN NULL ELSE review_findings.rebuttal_text END,
    rebutted_by = CASE WHEN EXCLUDED.live_seen_at IS NOT NULL AND review_findings.status = 'rebutted'
            AND (review_findings.live_seen_at IS NULL OR review_findings.live_seen_at < (SELECT since FROM era))
            AND (review_findings.rebutted_at IS NULL OR review_findings.rebutted_at < (SELECT since FROM era))
        THEN NULL ELSE review_findings.rebutted_by END,
    rebutted_at = CASE WHEN EXCLUDED.live_seen_at IS NOT NULL AND review_findings.status = 'rebutted'
            AND (review_findings.live_seen_at IS NULL OR review_findings.live_seen_at < (SELECT since FROM era))
            AND (review_findings.rebutted_at IS NULL OR review_findings.rebutted_at < (SELECT since FROM era))
        THEN NULL ELSE review_findings.rebutted_at END
RETURNING *;

-- name: GetReviewFinding :one
-- Looked up by the rebut/apply-suggestion endpoints (identityHash comes
-- straight off the URL path).
SELECT * FROM review_findings
WHERE repo_full_name = $1 AND pr_number = $2 AND identity_hash = $3;

-- name: ListAllReviewFindingsForPR :many
-- §26.1 item 5's own merge-readout appendix (§12.2 item 2): EVERY
-- finding ever posted for one PR, regardless of status -- unlike
-- the re-review prompt's already-answered block (which deliberately
-- excludes fix_pending/fix_open/fix_merged/fix_applied, internal/app/
-- reviewcontext's alreadyAnsweredStatuses), a human reading the merge readout needs to see a finding's
-- full remediation history too, not just the subset still "live". Ordered
-- oldest-first, mirroring that query's own stable ordering.
SELECT * FROM review_findings
WHERE repo_full_name = $1 AND pr_number = $2
ORDER BY first_seen_at ASC;

-- name: ListReviewFindingsForPRWithLiveEra :many
-- Every finding of one PR, oldest-first like ListAllReviewFindingsForPR,
-- each carrying its repository's live era: repo_settings.
-- live_egress_promoted_at, the moment of its last promotion out of shadow
-- (§30.8, migrations/000104), read in the same statement so the rows and
-- the era are one snapshot. NULL when the repository is in shadow now
-- (never promoted, or demoted since) or has no settings row.
--
-- The one read behind a PR's open findings (§26.1 and §30.8, docs/
-- DECISIONS.md): the verdict endpoint's class count, inside its
-- transaction; eligibility's live count (the decision inbox, a person's
-- Merge click, the auto-merge worker); and the re-review prompt's
-- already-answered block. The era itself is applied in Go, by one pure
-- function (reviewpost.InLiveEra): a finding last seen before the era
-- began, written in shadow, is not part of it, so its text, severity and
-- existence never reach a customer-visible surface after promotion, and a
-- rebuttal recorded before it resolves nothing in it.
SELECT rf.*,
    (SELECT rs.live_egress_promoted_at FROM repo_settings rs WHERE rs.repo_full_name = rf.repo_full_name)::timestamptz AS live_era_since
FROM review_findings rf
WHERE rf.repo_full_name = $1 AND rf.pr_number = $2
ORDER BY rf.first_seen_at ASC;

-- name: MarkReviewFindingRebutted :one
-- The rebuttal endpoint's own write (POST .../findings/{identityHash}/rebut,
-- maintainer+ only, authz.ActionEditReviewVerdict) -- sets status,
-- rebuttal_text, rebutted_by, rebutted_at together, atomically.
UPDATE review_findings
SET status = 'rebutted', rebuttal_text = $4, rebutted_by = $5, rebutted_at = now()
WHERE repo_full_name = $1 AND pr_number = $2 AND identity_hash = $3
RETURNING *;

-- name: MarkReviewFindingFixPending :one
-- Set the moment the sentinel-auto-fix outbox worker claims this finding
-- for a child session (§17.2) -- suppresses the manual apply-suggestion
-- action from this point on (§17.3: "the two remediation paths are
-- mutually exclusive per finding"). Guarded on status IN ('open',
-- 'fix_pending') -- audit fix, mirrors MarkReviewFindingFixOpen's own
-- identical "WHERE ... AND status = ..." discipline immediately below:
-- internal/app/outboxworker's own sentinelAutoFixNotifier.Deliver
-- (sentinelautofix.go) now RETURNS a genuine per-finding store failure
-- here instead of discarding it, so outboxworker's builder.go retries the
-- whole delivery -- and that retry re-runs this SAME write for every
-- finding in the payload, including ones an earlier, partially-failed
-- attempt already reached successfully. Re-running with status still
-- 'fix_pending' is a harmless no-op (same values rewritten); WITHOUT this
-- guard, re-running for a finding that has SINCE progressed past
-- fix_pending (fix_open/fix_merged/fix_applied -- e.g. the fix session
-- finished and its PR already opened before the retry ran) would silently
-- regress it back to fix_pending. With the guard, that case is instead a
-- harmless pgx.ErrNoRows no-op, exactly like a finding whose row has
-- since disappeared entirely.
UPDATE review_findings
SET status = 'fix_pending', fix_child_session_id = $4
WHERE repo_full_name = $1 AND pr_number = $2 AND identity_hash = $3
  AND status IN ('open', 'fix_pending')
RETURNING *;

-- name: MarkReviewFindingFixOpen :one
-- Set once the fix session's own fix PR has actually been opened
-- (pushpr.go's own createSentinelFixPRBestEffort).
UPDATE review_findings
SET status = 'fix_open', fix_pr_number = $2
WHERE fix_child_session_id = $1 AND status = 'fix_pending'
RETURNING *;

-- name: MarkReviewFindingFixApplied :one
-- Set by the manual apply-suggestion endpoint once it has successfully
-- committed a finding's own SuggestedFix directly (§12.2 item 2) -- the
-- OTHER of the two mutually-exclusive remediation paths.
UPDATE review_findings
SET status = 'fix_applied'
WHERE repo_full_name = $1 AND pr_number = $2 AND identity_hash = $3
RETURNING *;

-- name: MarkReviewFindingFixRecorded :one
-- Set by the manual apply-suggestion endpoint instead of
-- MarkReviewFindingFixApplied when the endpoint's own UpdateFileContent
-- call came back shadow-suppressed (§30.7/§30.9): the commit SHA it
-- received is shadowscm's own self-evidently synthetic value, not a real
-- git object, so nothing was actually committed to the repository.
-- Deliberately a DISTINCT status from 'fix_applied' -- see
-- reviewpost.FindingStatusFixRecorded's own doc comment for why marking
-- this 'fix_applied' would let §24's automatic re-review re-detect the
-- SAME unfixed defect while this row still claims it was already
-- resolved, and internal/app/reviewcontext's alreadyAnsweredStatuses for
-- why this status is included in re-review reconciliation while
-- 'fix_applied' is not.
UPDATE review_findings
SET status = 'fix_recorded'
WHERE repo_full_name = $1 AND pr_number = $2 AND identity_hash = $3
RETURNING *;

-- name: ListReviewFindingStatusesInWindow :many
-- §21's own "Review finding outcomes" analytics KPI (§21.1/§12.2
-- item 6) -- every finding FIRST seen for repoFullName after sinceTime,
-- bounded by limit (§21.1's own "bounded from day one" discipline). Only
-- the columns the pure reduction reads are selected: the status, and
-- (§26.5/§26.6's amendment, migrations/000154) the reported source and
-- the addition check, so an unverified counter-review addition is counted
-- apart and precision can be read per source
-- (internal/domain/reviewverdict.FindingOutcomesBySource), mirroring
-- internal/app/decisioninbox.Metrics' own identical "select only the
-- columns the pure reduction actually needs" precedent.
SELECT status, reported_source, addition_check FROM review_findings
WHERE repo_full_name = $1 AND first_seen_at > $2
ORDER BY first_seen_at ASC
LIMIT $3;

-- name: MarkReviewFindingsFixMergedByFixSession :many
-- Merge-gating's own terminal write (§17.4, once all four checks pass and
-- the fix PR actually merges) -- every finding this ONE fix session was
-- addressing transitions to 'fix_merged' together.
UPDATE review_findings
SET status = 'fix_merged'
WHERE fix_child_session_id = $1 AND status IN ('fix_pending', 'fix_open')
RETURNING *;
