-- name: InsertReviewAttemptBundle :exec
-- Technical plan §26.4 (migrations/000229_review_attempt_bundles.up.sql):
-- a review attempt's bundle, or why it has none, in the transaction that
-- creates its turn.
INSERT INTO review_attempt_bundles (turn_id, refused, cuts, envelope, bundle, sha256)
VALUES (sqlc.arg('turn_id'), sqlc.narg('refused'), sqlc.narg('cuts'), sqlc.narg('envelope')::text[], sqlc.narg('bundle'), sqlc.narg('sha256'));

-- name: GetReviewAttemptBundle :one
-- Technical plan §26.4: the row of a review attempt's turn, read by the
-- dispatch that sends it. No row for a turn that is no attempt, or one an
-- earlier binary created.
SELECT * FROM review_attempt_bundles WHERE turn_id = sqlc.arg('turn_id');
