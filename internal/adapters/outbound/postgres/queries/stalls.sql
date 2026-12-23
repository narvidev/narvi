-- name: GetStallAges :one
-- Technical plan §51.5: the ages, in seconds, behind
-- turn_processing_oldest_seconds and session_timer_due_oldest_seconds, read
-- at each metric collection. Each is 0 when there is nothing to age: no
-- turn processing, no timer due.
--
-- turn_processing counts from dispatched_at, the instant turn_deadline is
-- counted from (turn.EvaluateTurnDeadline), which a turn sent again keeps.
-- It reads turns_one_processing_per_session, which holds the processing
-- turns alone. timer_due reads the pump's own predicate (ListDueTimers): a
-- timer the pump claimed is pushed ahead by the claim, so what ages here is
-- a timer no pump has claimed at all.
SELECT
    COALESCE((SELECT EXTRACT(EPOCH FROM GREATEST(now() - min(t.dispatched_at), interval '0'))
              FROM turns AS t WHERE t.status = 'processing'), 0)::float8 AS turn_processing,
    COALESCE((SELECT EXTRACT(EPOCH FROM now() - min(st.fires_at))
              FROM session_timers AS st WHERE st.fires_at <= now()), 0)::float8 AS timer_due;
