-- Queries backing ReviewFindingStore ("sentinels + suggestions",
-- §17/§22.1) -- see migrations/000046_review_findings.up.sql's own doc
-- comment for the full table design.

-- name: UpsertReviewFinding :one
-- The one write every verdict post with findings makes, once per finding
-- (internal/adapters/inbound/httpapi/reviewverdict.go) -- idempotent
-- create-or-update keyed on (repo_full_name, pr_number, identity_hash),
-- mirroring repo_settings'/github_pr_sessions' own established "INSERT
-- ... ON CONFLICT" idiom. A re-report of the SAME identity overwrites
-- last_seen_at, last_seen_head_sha and the latest-publication columns
-- below, and ORs in live_seen_at and rubric_blocking. rebuttal_text,
-- rebutted_by, rebutted_at, fix_child_session_id and fix_pr_number are
-- always PRESERVED, and so is status, with one exception below: a finding
-- re-reported on a LATER commit still reads as "already rebutted" or
-- "already fix_open" rather than silently reverting to looking brand new.
--
-- The exception (§22.1.2's amendment, migrations/000206): a re-report of a
-- finding whose status is fix_applied (apply-suggestion committed its
-- suggested fix) or fix_merged (the sentinel fix merged) returns it to
-- 'open'. Both claim a fix that reached the head, and the verdict that
-- restates the finding says the defect is still there: the applied
-- suggestion did not fix it, or the fix was reverted or dropped by a force
-- push. Kept, those statuses would never block again (FindingStatus.
-- BlocksMerge). Every verdict that restates the finding reopens it,
-- whatever its turn: the endpoint cannot tell a whole re-review from a
-- narrowed one yet (a follow-up mention's turn is never a review attempt,
-- whether it asks for a whole review or a part), and reading the unknown
-- as narrowed would leave a reverted fix non-blocking; a shadow verdict's
-- findings count like a live one's. fix_pending and fix_open are kept:
-- their fix has not landed. fix_recorded is kept: it already blocks, and
-- its suggested fix was recorded, never committed. A verdict that does not
-- restate a finding writes nothing to its row, so silence reopens nothing.
-- A finding a later whole review confirmed fixed (status 'fixed',
-- §22.1.2, migrations/000216) is reopened the same way: a verdict restating
-- it says the defect is back, and the reopen clears fixed_head_sha, which
-- is set only while the status is 'fixed' or 'fix_applied', and fixed_at,
-- when that fix or a merged one was recorded (§26.1, migrations/000221).
-- A late write for the fix that preceded the reopen leaves the reopened
-- row as is: MarkReviewFindingFixOpen and
-- MarkReviewFindingsFixMergedByFixSession are guarded on the status they
-- move from, which an open row is not. MarkReviewFindingFixApplied is
-- unguarded, but apply-suggestion writes it only once its own commit of
-- the suggestion landed, on the file as it read it after finding the row
-- open (the contents API refuses a commit on a file changed since), so
-- after a reopen it records a new application, never the old one.
--
-- last_seen_head_sha (migrations/000206) is the head the publishing
-- verdict's attributed turn was reviewed at, NULL when that turn recorded
-- none: it follows the latest publication like severity, NULL included,
-- so it is the head that reopened a finding and, in general, the head
-- where the finding was last raised.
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
-- appendix shows. Severity alone never reopens or resolves anything.
--
-- live_seen_at (§30.8, migrations/000188) records that a verdict that was
-- not suppressed in shadow published this finding: set when live_reported
-- is true, never cleared. It is display data only -- a live verdict's
-- comment quotes a carried-over finding's text only when a live verdict
-- reported it -- and no count, gate or status reads it.
--
-- severity_rubric and rubric_blocking (§26.1, migrations/000204):
-- severity_rubric is the severity-rubric version of this, the latest,
-- publication, like severity; rubric_blocking is ORed in and never cleared,
-- so once a rubric-rated publication rated the finding above low, a later
-- one rating it low does not release it (reviewpost.StoredFinding.Standing).
-- A caller that names neither (a server-built finding) publishes at rubric
-- 0 and leaves rubric_blocking as it was.
--
-- could_not_read_kind and could_not_read_reference (§26.1, migrations/
-- 000205) follow the latest publication, like severity: both set when it
-- named what the reviewer could not read, both NULL when it named nothing.
--
-- defect_class, defect_class_version, repair_scope and repair_locator
-- (§26.1, migrations/000219) follow the latest publication, like severity:
-- what fails, the class list it was named under, how wide the fix must be
-- and a pattern's locator, NULL when the publication named none (a
-- server-built finding, or a turn whose prompt predates the class list).
-- Nothing that decides a standing, a count, a class or a merge reads them.
--
-- rethink_after_identity and rethink_after_head_sha (§26.1, migrations/
-- 000221) are always PRESERVED: a verdict that judges the finding for a
-- rethink writes its answer right after its upserts
-- (SetReviewFindingRethink), and one that does not judge leaves them.
--
-- inserted (§21.5, migrations/000207) is true exactly when this call created
-- the row, the "(xmax = 0) AS inserted" idiom of
-- queries/automationinvocations.sql: the verdict endpoint records it as the
-- finding's first publication in its history (review_verdict_findings).
INSERT INTO review_findings (
    repo_full_name, pr_number, identity_hash, sentinel_kind, severity,
    file_path, line, description, suggested_fix,
    reported_source, addition_check, live_seen_at,
    severity_rubric, rubric_blocking,
    could_not_read_kind, could_not_read_reference,
    last_seen_head_sha,
    defect_class, defect_class_version, repair_scope, repair_locator
)
VALUES ($1, $2, $3, sqlc.narg('sentinel_kind'), $4, $5, sqlc.narg('line'), $6, sqlc.narg('suggested_fix'),
    sqlc.narg('reported_source'), sqlc.narg('addition_check'),
    CASE WHEN sqlc.arg('live_reported')::bool THEN now() END,
    sqlc.arg('severity_rubric'), sqlc.arg('rubric_blocking'),
    sqlc.narg('could_not_read_kind'), sqlc.narg('could_not_read_reference'),
    sqlc.narg('last_seen_head_sha'),
    sqlc.narg('defect_class'), sqlc.narg('defect_class_version'), sqlc.narg('repair_scope'), sqlc.narg('repair_locator'))
ON CONFLICT (repo_full_name, pr_number, identity_hash)
DO UPDATE SET last_seen_at = now(),
    status = CASE WHEN review_findings.status IN ('fix_applied', 'fix_merged', 'fixed') THEN 'open' ELSE review_findings.status END,
    fixed_head_sha = CASE WHEN review_findings.status IN ('fix_applied', 'fix_merged', 'fixed') THEN NULL ELSE review_findings.fixed_head_sha END,
    fixed_at = CASE WHEN review_findings.status IN ('fix_applied', 'fix_merged', 'fixed') THEN NULL ELSE review_findings.fixed_at END,
    last_seen_head_sha = EXCLUDED.last_seen_head_sha,
    severity = EXCLUDED.severity,
    reported_source = EXCLUDED.reported_source,
    addition_check = EXCLUDED.addition_check,
    live_seen_at = COALESCE(EXCLUDED.live_seen_at, review_findings.live_seen_at),
    severity_rubric = EXCLUDED.severity_rubric,
    rubric_blocking = review_findings.rubric_blocking OR EXCLUDED.rubric_blocking,
    could_not_read_kind = EXCLUDED.could_not_read_kind,
    could_not_read_reference = EXCLUDED.could_not_read_reference,
    defect_class = EXCLUDED.defect_class,
    defect_class_version = EXCLUDED.defect_class_version,
    repair_scope = EXCLUDED.repair_scope,
    repair_locator = EXCLUDED.repair_locator
RETURNING sqlc.embed(review_findings), (xmax = 0)::bool AS inserted;

-- name: GetReviewFinding :one
-- Looked up by the rebut/apply-suggestion endpoints (identityHash comes
-- straight off the URL path).
SELECT * FROM review_findings
WHERE repo_full_name = $1 AND pr_number = $2 AND identity_hash = $3;

-- name: ListOpenAndRebuttedReviewFindings :many
-- §22.1's own reconciliation read: every 'open', 'rebutted', or
-- 'fix_recorded' finding for one PR, oldest-first (a stable, deterministic
-- order — see internal/domain/reviewpost.RenderAlreadyAnsweredFacts' own
-- doc comment on why ordering matters for a byte-for-byte-repeatable
-- render). 'open' is included deliberately, not just 'rebutted': an
-- already-reported-but-not-yet-rebutted finding should still read as
-- "already told you about this" to a re-reviewing agent, not as brand new
-- -- see reviewpost.ReconciledFinding's own doc comment. fix_pending/
-- fix_open/fix_merged/fix_applied findings are DELIBERATELY excluded
-- here: those already have their own separate, stronger signal (a
-- referenced fix PR, or a merged one) that the verdict-update step
-- (§17.3) posts directly onto the PR, and re-surfacing them in the SAME
-- "already answered, do not re-report" block a plain rebuttal uses would
-- blur two different kinds of resolution together. 'fix_recorded'
-- (§30.7/§30.9 -- the manual apply-suggestion endpoint's own commit was
-- shadow-suppressed) is included for the OPPOSITE reason: it claims no
-- such stronger signal at all -- nothing reached the real repository -- so
-- a re-reviewing agent must keep treating it as still open, never as
-- already resolved. 'fixed' (§22.1.2, a later whole review confirmed the
-- fix) is included so the next review checks it again at its head: the
-- block lists it with its status, and a restatement reopens it.
SELECT * FROM review_findings
WHERE repo_full_name = $1 AND pr_number = $2 AND status IN ('open', 'rebutted', 'fix_recorded', 'fixed')
ORDER BY first_seen_at ASC;

-- name: ListAllReviewFindingsForPR :many
-- §26.1 item 5's own merge-readout appendix (§12.2 item 2): EVERY
-- finding ever posted for one PR, regardless of status -- unlike
-- ListOpenAndRebuttedReviewFindings above (which deliberately excludes
-- fix_pending/fix_open/fix_merged/fix_applied for re-review reconciliation
-- purposes), a human reading the merge readout needs to see a finding's
-- full remediation history too, not just the subset still "live". Ordered
-- oldest-first, mirroring that query's own stable ordering.
SELECT * FROM review_findings
WHERE repo_full_name = $1 AND pr_number = $2
ORDER BY first_seen_at ASC;

-- name: ListRebuttedReviewFindingsWithRebutter :many
-- The dismissed findings of one pull request (§26.1: status rebutted, the
-- dismissed standing), with who rebutted each, for the confirmation the
-- decision inbox's Merge opens: the rebutting user's display name as it
-- reads now, NULL when no user is recorded or the account is gone. Display
-- data only; the merge criterion reads the count (ListAllReviewFindingsForPR).
-- Oldest first, as the tally lists them.
SELECT f.identity_hash, f.file_path, f.description, f.rebuttal_text, f.rebutted_by,
       u.display_name AS rebutted_by_name
FROM review_findings f
LEFT JOIN users u ON u.id = f.rebutted_by
WHERE f.repo_full_name = $1 AND f.pr_number = $2 AND f.status = 'rebutted'
ORDER BY f.first_seen_at ASC;

-- name: MarkReviewFindingRebutted :one
-- The rebuttal endpoint's own write (POST .../findings/{identityHash}/rebut,
-- maintainer+ only, authz.ActionEditReviewVerdict) -- sets status,
-- rebuttal_text, rebutted_by, rebutted_at and rebutted_head_sha together,
-- atomically. rebutted_head_sha (§26.1) is the head of the
-- latest whole verdict when the person rebutted it, or the head the finding
-- was raised at when no whole verdict came since, NULL when the caller does
-- not know it; every rebuttal rewrites it. A
-- rebuttal of a finding confirmed fixed makes it rebutted again (§22.1.2:
-- a confirmation older than a person's answer says nothing about it) and
-- clears fixed_head_sha, set only while the status is 'fixed' or
-- 'fix_applied', and fixed_at.
UPDATE review_findings
SET status = 'rebutted', rebuttal_text = $4, rebutted_by = $5, rebutted_at = now(),
    rebutted_head_sha = sqlc.narg('rebutted_head_sha'), fixed_head_sha = NULL, fixed_at = NULL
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
-- OTHER of the two mutually-exclusive remediation paths. fixed_head_sha is
-- the commit it made, the head the finding's fix reached (§26.1: a comment
-- naming the finding names it), NULL when the caller knows none; fixed_at is
-- now, once the commit landed (§26.1: a review already running did not see
-- it).
UPDATE review_findings
SET status = 'fix_applied', fixed_head_sha = sqlc.narg('fixed_head_sha'), fixed_at = now()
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
-- resolved, and ListOpenAndRebuttedReviewFindings' own doc comment (above)
-- for why this status is included in re-review reconciliation while
-- 'fix_applied' is not.
UPDATE review_findings
SET status = 'fix_recorded', fixed_head_sha = NULL, fixed_at = NULL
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
-- addressing transitions to 'fix_merged' together, dated now (fixed_at,
-- §26.1).
UPDATE review_findings
SET status = 'fix_merged', fixed_at = now()
WHERE fix_child_session_id = $1 AND status IN ('fix_pending', 'fix_open')
RETURNING *;

-- name: MarkReviewFindingFixed :execrows
-- Technical plan §22.1.2: a later whole review confirmed the
-- finding fixed -- the verdict endpoint's write, in the verdict's
-- transaction, after its upserts and before the tally its class reads
-- (reviewpost.DecideFindingStatuses decided it). Guarded on everything the
-- decision read: the status it moves from, and the baselines the code
-- change was judged against (the head where the finding was last raised
-- and, for a rebutted finding, the head the rebuttal recorded), so a
-- rebuttal or a publication that landed since the decision's read makes
-- it match no row and change nothing. fixed_head_sha is the confirming
-- verdict's head, and fixed_at its transaction's time.
UPDATE review_findings
SET status = 'fixed', fixed_head_sha = sqlc.arg('fixed_head_sha'), fixed_at = now()
WHERE repo_full_name = $1 AND pr_number = $2 AND identity_hash = $3
  AND status = sqlc.arg('from_status')
  AND last_seen_head_sha IS NOT DISTINCT FROM sqlc.narg('last_seen_head_sha')
  AND rebutted_head_sha IS NOT DISTINCT FROM sqlc.narg('rebutted_head_sha');

-- name: ReopenReviewFinding :execrows
-- Technical plan §22.1.2: a confirmation lapses -- a finding
-- whose fix was confirmed ('fixed'), applied ('fix_applied') or merged
-- ('fix_merged') returns to 'open' when a verdict is posted at a head where
-- a verdict reported it (reviewpost.DecideFindingStatuses' rule (a)): the
-- code is back to where the finding was stated. The verdict endpoint's
-- write, in the verdict's transaction, guarded on the status it moves
-- from; it clears fixed_head_sha and fixed_at.
UPDATE review_findings
SET status = 'open', fixed_head_sha = NULL, fixed_at = NULL
WHERE repo_full_name = $1 AND pr_number = $2 AND identity_hash = $3
  AND status = sqlc.arg('from_status');

-- name: SetReviewFindingRethink :exec
-- Technical plan §26.1: whether the server asks for a rethink of a reported
-- finding, its defect class having come back after another finding's fix
-- (reviewpost.EscalateRepairScopes decided it): that finding and the head
-- its fix reached, or both NULL when it asks for none any more. The verdict
-- endpoint's write, in the verdict's transaction, after its status
-- decisions, on a row that transaction's own upsert holds locked. It writes
-- these two columns and no other: the reviewer's own scope, the severity and
-- the status stay.
UPDATE review_findings
SET rethink_after_identity = sqlc.narg('rethink_after_identity'),
    rethink_after_head_sha = sqlc.narg('rethink_after_head_sha')
WHERE repo_full_name = $1 AND pr_number = $2 AND identity_hash = $3;
