-- The guard readout's case query (technical plan §33.6, docs/runbooks/guard-readout.md).
--
-- For every case-counted guard at every host that evaluates it, over a
-- window, from guard_cases (migrations/000208), the record the recorder
-- (internal/app/guardcount) writes once per case:
--
--   - host_cases: the cases the host ran whose first record is in the
--     window (the host's own row, guard '*'): the denominator a guard never
--     evaluated is read against;
--   - evaluated: the cases the guard was first evaluated in, in the window;
--   - refused: how many of those cases the guard refused, whenever it did;
--   - status: internal/domain/guard.Classify's rules, with $2 as the
--     minimum: not_measured, never_evaluated, never_refusing,
--     always_refusing or refusing;
--   - alerts: whether that status alerts (guard.Guard.Alerts): only
--     never_evaluated, and only for a guard whose readout is alert;
--   - last_refused: the guard's last five refused cases in the window,
--     newest first, each its subject (a pull request "owner/repo#123" at
--     its head, or a session's id), revision, reason and refusal instant,
--     for a person to read what it refused.
--
-- It counts cases, not metric increments, so it is exact where a counter's
-- increase over the same window is not: a refusal set in the window on a
-- case first evaluated before it is a refusal of an evaluation outside the
-- window, counted here by neither evaluated nor refused, and a host
-- transaction that rolled back after its record had counted (the
-- over-count §33.6 keeps) left no row here.
--
-- Parameters: $1 the window's start (timestamptz; the owner's window is
-- 7 days, guard.ReadoutWindowDays), $2 the minimum (integer; the owner's
-- minimum is 20 cases, guard.ReadoutMinimumCases). A client binds them;
-- docs/runbooks/guard-readout.md shows how from psql (PREPARE, then
-- EXECUTE).
--
-- registered is every case-counted guard of internal/domain/guard's
-- registry at each of its hosts, with its readout. A guard the registry
-- gains is added here, one line per host: internal/ops'
-- TestGuardReadout_CoversRegistry reads this list against the registry and
-- fails the build until it is.
WITH registered (guard, host, readout) AS (
    VALUES
        ('floor.tests_coverage', 'verdict_posted', 'appear'),
        ('floor.premise', 'verdict_posted', 'alert'),
        ('floor.description_adequacy', 'verdict_posted', 'alert'),
        ('floor.counter_review', 'verdict_posted', 'alert'),
        ('floor.open_findings', 'verdict_posted', 'alert'),
        ('floor.could_not_read', 'verdict_posted', 'alert'),
        ('floor.contested_points', 'verdict_posted', 'alert'),
        ('criterion.draft', 'merge_click', 'alert'),
        ('criterion.draft', 'auto_merge_tick', 'alert'),
        ('criterion.sentinel_fix_follow_up', 'merge_click', 'appear'),
        ('criterion.sentinel_fix_follow_up', 'auto_merge_tick', 'appear'),
        ('criterion.handoff', 'merge_click', 'alert'),
        ('criterion.handoff', 'auto_merge_tick', 'alert'),
        ('criterion.release_cut', 'merge_click', 'alert'),
        ('criterion.release_cut', 'auto_merge_tick', 'alert'),
        ('criterion.review_decision', 'merge_click', 'alert'),
        ('criterion.review_decision', 'auto_merge_tick', 'alert'),
        ('criterion.changes_requested', 'merge_click', 'alert'),
        ('criterion.changes_requested', 'auto_merge_tick', 'alert'),
        ('criterion.platform_authored', 'merge_click', 'alert'),
        ('criterion.platform_authored', 'auto_merge_tick', 'alert'),
        ('criterion.open_findings', 'merge_click', 'alert'),
        ('criterion.open_findings', 'auto_merge_tick', 'alert'),
        ('criterion.could_not_read_findings', 'merge_click', 'alert'),
        ('criterion.could_not_read_findings', 'auto_merge_tick', 'alert'),
        ('criterion.dismissed_findings', 'merge_click', 'alert'),
        ('criterion.dismissed_findings', 'auto_merge_tick', 'alert'),
        ('criterion.needs_human_label', 'merge_click', 'alert'),
        ('criterion.needs_human_label', 'auto_merge_tick', 'alert'),
        ('criterion.verdict_current', 'merge_click', 'alert'),
        ('criterion.verdict_current', 'auto_merge_tick', 'alert'),
        ('criterion.ci_read', 'merge_click', 'alert'),
        ('criterion.ci_read', 'auto_merge_tick', 'alert'),
        ('criterion.required_checks_read', 'merge_click', 'alert'),
        ('criterion.required_checks_read', 'auto_merge_tick', 'alert'),
        ('criterion.required_check', 'merge_click', 'alert'),
        ('criterion.required_check', 'auto_merge_tick', 'alert'),
        ('criterion.ci', 'merge_click', 'alert'),
        ('criterion.ci', 'auto_merge_tick', 'alert'),
        ('criterion.shippable', 'merge_click', 'alert'),
        ('criterion.shippable', 'auto_merge_tick', 'alert'),
        ('criterion.diff_size', 'merge_click', 'alert'),
        ('criterion.diff_size', 'auto_merge_tick', 'alert'),
        ('criterion.blast_radius_read', 'merge_click', 'alert'),
        ('criterion.blast_radius_read', 'auto_merge_tick', 'alert'),
        ('criterion.sensitive_path', 'merge_click', 'alert'),
        ('criterion.sensitive_path', 'auto_merge_tick', 'alert'),
        ('session.spend_cap', 'turn_admitted', 'appear'),
        ('session.no_progress', 'turn_admitted', 'alert')
),
host_cases AS (
    SELECT host, count(*) AS cases
    FROM guard_cases
    WHERE guard = '*' AND first_evaluated_at >= $1::timestamptz
    GROUP BY host
),
evaluated AS (
    SELECT guard, host, count(*) AS evaluated, count(refused_at) AS refused
    FROM guard_cases
    WHERE guard <> '*' AND first_evaluated_at >= $1::timestamptz
    GROUP BY guard, host
),
counted AS (
    SELECT r.guard, r.host, r.readout,
           COALESCE(h.cases, 0) AS host_cases,
           COALESCE(e.evaluated, 0) AS evaluated,
           COALESCE(e.refused, 0) AS refused
    FROM registered r
    LEFT JOIN host_cases h ON h.host = r.host
    LEFT JOIN evaluated e ON e.guard = r.guard AND e.host = r.host
),
classified AS (
    SELECT c.*,
           CASE
               WHEN c.host_cases < $2::integer THEN 'not_measured'
               WHEN c.evaluated = 0 THEN 'never_evaluated'
               WHEN c.evaluated < $2::integer THEN 'not_measured'
               WHEN c.refused = 0 THEN 'never_refusing'
               WHEN c.refused >= c.evaluated THEN 'always_refusing'
               ELSE 'refusing'
           END AS status
    FROM counted c
)
SELECT c.guard, c.host, c.readout, c.host_cases, c.evaluated, c.refused, c.status,
       (c.readout = 'alert' AND c.status = 'never_evaluated') AS alerts,
       COALESCE(last.refused_cases, '[]'::jsonb) AS last_refused
FROM classified c
LEFT JOIN LATERAL (
    SELECT jsonb_agg(jsonb_build_object(
               'subject', x.subject_ref, 'revision', x.subject_rev,
               'reason', x.refused_reason, 'refusedAt', x.refused_at)
           ORDER BY x.refused_at DESC, x.subject_ref, x.subject_rev) AS refused_cases
    FROM (
        SELECT subject_ref, subject_rev, refused_reason, refused_at
        FROM guard_cases
        WHERE guard = c.guard AND host = c.host
          AND first_evaluated_at >= $1::timestamptz AND refused_at IS NOT NULL
        ORDER BY refused_at DESC, subject_ref, subject_rev
        LIMIT 5
    ) x
) last ON true
ORDER BY alerts DESC, c.host, c.guard;
