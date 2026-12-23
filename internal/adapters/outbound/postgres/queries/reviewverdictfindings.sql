-- Queries backing the per-verdict finding history (§21.5, migrations/
-- 000207_review_verdict_findings.up.sql).

-- name: InsertReviewVerdictFinding :exec
-- One history row: what one verdict said or counted of one finding
-- identity. Written by the verdict endpoint (internal/adapters/inbound/
-- httpapi/reviewverdict.go), in the verdict's own transaction, right after
-- its review_verdicts row, one call per reported or carried-over finding
-- (reviewpost.VerdictFindings). Append-only: nothing updates or deletes a
-- row; it goes with its verdict (ON DELETE CASCADE). outcome (migrations/
-- 000213, technical plan §22.1.2) is what the verdict stated about the
-- finding, matched against the set its turn was given; NULL when it stated
-- none. rethink_escalated (migrations/000221, §26.1) is whether this verdict
-- raised a reported finding's repair scope to rethink; NULL on a row the
-- rule did not judge.
INSERT INTO review_verdict_findings (
    verdict_id, identity_hash, presence, severity, status, standing,
    source, addition_check, first_publication, outcome,
    defect_class, defect_class_version, repair_scope, rethink_escalated
)
VALUES ($1, $2, $3, $4, sqlc.narg('status'), sqlc.narg('standing'),
    sqlc.narg('source'), sqlc.narg('addition_check'), $5, sqlc.narg('outcome'),
    sqlc.narg('defect_class'), sqlc.narg('defect_class_version'), sqlc.narg('repair_scope'),
    sqlc.narg('rethink_escalated'));

-- name: ListFindingStatementHistory :many
-- Technical plan §22.1.2: for each of identity_hashes, the
-- heads of every verdict of the pull request that reported it (presence
-- 'reported', the whole history, no window) and whether its history is
-- complete (one of its rows recorded its first publication, §21.5). The
-- verdict endpoint reads it in the verdict's transaction, before its own
-- history is written, so the heads are earlier verdicts'. An identity with
-- no history row is absent from the result: no stated head, history
-- incomplete.
SELECT f.identity_hash,
       COALESCE(array_agg(DISTINCT v.head_sha) FILTER (WHERE f.presence = 'reported'), '{}')::text[] AS stated_heads,
       bool_or(f.first_publication)::bool AS history_complete
FROM review_verdict_findings f
JOIN review_verdicts v ON v.id = f.verdict_id
WHERE v.repo_full_name = $1 AND v.pr_number = $2
  AND f.identity_hash = ANY(sqlc.arg('identity_hashes')::text[])
GROUP BY f.identity_hash
ORDER BY f.identity_hash;
