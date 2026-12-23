-- How long a review takes, per path, over a window (technical plan §51.5,
-- docs/runbooks/review-latency.md): from the turn that asked for it to its
-- verdict posted.
--
-- One row per path (light, deep, or unknown for a turn that recorded none),
-- over the review attempts created in the window:
--
--   - asked: the attempts, each in exactly one of the next four;
--   - posted: a verdict was posted. The times below are theirs alone;
--   - unanswered: the attempt ended with no verdict. A path that posts fast
--     and often answers nothing is not a fast path, so read it first;
--   - open: not ended yet;
--   - suppressed: a verdict was recorded and shadow mode posted none;
--   - waited_p50_s: from the ask to the dispatch: the queue, the sandbox's
--     boot and the checkout;
--   - ran_p50_s: from the dispatch to the verdict;
--   - total_p50_s, total_p90_s, total_max_s: from the ask to the verdict.
--
-- An attempt whose pull request moved before it ran ends context_moved, and
-- its request is run again as another turn (§24.9). It is not counted: its
-- re-run is, from the instant the request was first made. The first verdict
-- of an attempt is its answer.
--
-- Parameters: $1 the window's start, $2 its end (timestamptz).
-- docs/runbooks/review-latency.md shows how to run it from psql.
WITH attempts AS (
    SELECT t.id, t.status, t.dispatched_at,
           COALESCE(NULLIF(t.review_depth, ''), 'unknown') AS path,
           COALESCE((SELECT m.created_at
                     FROM turns AS m
                     WHERE t.context_moves > 0
                       AND m.session_id = t.session_id
                       AND m.is_review_attempt
                       AND m.end_reason = 'context_moved'
                       AND m.created_at < t.created_at
                     ORDER BY m.created_at DESC
                     OFFSET GREATEST(t.context_moves - 1, 0) LIMIT 1),
                    t.created_at) AS asked_at
    FROM turns AS t
    WHERE t.is_review_attempt
      AND t.created_at >= $1::timestamptz
      AND t.created_at < $2::timestamptz
      AND t.end_reason IS DISTINCT FROM 'context_moved'
), answered AS (
    SELECT a.*,
           (SELECT min(v.created_at) FROM review_verdicts AS v
            WHERE v.attempt_id = a.id AND NOT v.suppressed_in_shadow) AS posted_at,
           EXISTS (SELECT 1 FROM review_verdicts AS v
                   WHERE v.attempt_id = a.id AND v.suppressed_in_shadow) AS suppressed
    FROM attempts AS a
), timed AS (
    SELECT path, status, posted_at, suppressed,
           EXTRACT(EPOCH FROM dispatched_at - asked_at) AS waited,
           EXTRACT(EPOCH FROM posted_at - dispatched_at) AS ran,
           EXTRACT(EPOCH FROM posted_at - asked_at) AS total
    FROM answered
)
SELECT path,
       count(*) AS asked,
       count(*) FILTER (WHERE posted_at IS NOT NULL) AS posted,
       count(*) FILTER (WHERE posted_at IS NULL AND NOT suppressed
                          AND status IN ('completed', 'failed', 'cancelled')) AS unanswered,
       count(*) FILTER (WHERE posted_at IS NULL AND NOT suppressed
                          AND status NOT IN ('completed', 'failed', 'cancelled')) AS open,
       count(*) FILTER (WHERE posted_at IS NULL AND suppressed) AS suppressed,
       round(percentile_cont(0.5) WITHIN GROUP (ORDER BY waited) FILTER (WHERE posted_at IS NOT NULL))::bigint AS waited_p50_s,
       round(percentile_cont(0.5) WITHIN GROUP (ORDER BY ran) FILTER (WHERE posted_at IS NOT NULL))::bigint AS ran_p50_s,
       round(percentile_cont(0.5) WITHIN GROUP (ORDER BY total) FILTER (WHERE posted_at IS NOT NULL))::bigint AS total_p50_s,
       round(percentile_cont(0.9) WITHIN GROUP (ORDER BY total) FILTER (WHERE posted_at IS NOT NULL))::bigint AS total_p90_s,
       round(max(total) FILTER (WHERE posted_at IS NOT NULL))::bigint AS total_max_s
FROM timed
GROUP BY path
ORDER BY path;
