-- Queries backing the per-verdict finding history (§21.5, migrations/
-- 000207_review_verdict_findings.up.sql).

-- name: InsertReviewVerdictFinding :exec
-- One history row: what one verdict said or counted of one finding
-- identity. Written by the verdict endpoint (internal/adapters/inbound/
-- httpapi/reviewverdict.go), in the verdict's own transaction, right after
-- its review_verdicts row, one call per reported or carried-over finding
-- (reviewpost.VerdictFindings). Append-only: nothing updates or deletes a
-- row; it goes with its verdict (ON DELETE CASCADE). outcome (migrations/
-- 000212, technical plan §22.1.2) is what the verdict stated about the
-- finding, matched against the set its turn was given; NULL when it stated
-- none.
INSERT INTO review_verdict_findings (
    verdict_id, identity_hash, presence, severity, status, standing,
    source, addition_check, first_publication, outcome
)
VALUES ($1, $2, $3, $4, sqlc.narg('status'), sqlc.narg('standing'),
    sqlc.narg('source'), sqlc.narg('addition_check'), $5, sqlc.narg('outcome'));
