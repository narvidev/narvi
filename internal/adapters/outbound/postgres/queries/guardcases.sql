-- name: RecordGuardCase :many
-- Technical plan §33.6: records one guard's evaluation in one case, and
-- its refusal when refused_reason is set. A new row is inserted, its
-- refusal with it; an existing row gains a refusal only when it has none
-- (the first refusal is kept, never overwritten); anything else changes
-- nothing. It returns the row when it changed -- inserted reports which --
-- and nothing when it did not, so a counter that adds one per returned
-- row counts each case once (migrations/000208).
INSERT INTO guard_cases (host, subject_kind, subject_ref, subject_rev, guard, refused_at, refused_reason)
VALUES (
    @host, @subject_kind, @subject_ref, @subject_rev, @guard,
    CASE WHEN sqlc.narg('refused_reason')::TEXT IS NULL THEN NULL ELSE now() END,
    sqlc.narg('refused_reason')::TEXT
)
ON CONFLICT (host, subject_kind, subject_ref, subject_rev, guard) DO UPDATE
    SET refused_at = now(), refused_reason = EXCLUDED.refused_reason
    WHERE guard_cases.refused_reason IS NULL AND EXCLUDED.refused_reason IS NOT NULL
RETURNING guard, refused_reason, (xmax = 0)::BOOLEAN AS inserted;
