-- A session's sandbox gens, oldest first (technical plan §3.2, §51.5,
-- docs/runbooks/sandbox-history.md).
--
-- One row per gen: the superseded ones from sandbox_history, which the
-- claim that replaces a gen writes in its own statement
-- (UpsertSandboxForSpawn, migrations/000223), then the live one from
-- sandboxes, whose replaced_at and replaced_by are NULL.
--
--   - status: the gen's last status. A gen replaced while spawning,
--     connecting, booting or ready was given up on as stuck;
--   - began_at: when its claim committed. NULL when the gen before it left
--     no row, so its beginning is unknown;
--   - lived_seconds: from began_at to its last sign of life. 0 for a gen
--     never heard from;
--   - waited_seconds: from its last sign of life to its replacement: the
--     time the session needed no sandbox, or waited for the next one;
--   - replaced_by: what replaced it (internal/domain/sandbox.Replacement):
--     spawn, fresh_lineage (a spawn that lost the agent's context),
--     force_respawn (given up on as stuck), restore, resume or rotation;
--   - missing_before: how many gens before this one left no row: a release
--     older than 000223 replaced them.
--
-- Parameter: $1 the session's id (uuid). docs/runbooks/sandbox-history.md
-- shows how to run it from psql.
WITH gens AS (
    SELECT h.gen, h.status::text AS status, h.created_at AS began_at, h.last_seen_at,
           h.archived_at AS replaced_at, h.replaced_by
    FROM sandbox_history AS h
    WHERE h.session_id = $1::uuid
    UNION ALL
    SELECT s.gen, s.status::text,
           COALESCE((SELECT max(p.archived_at) FROM sandbox_history AS p
                     WHERE p.session_id = s.session_id AND p.gen = s.gen - 1),
                    CASE WHEN s.gen = 1 THEN s.created_at END),
           s.last_seen_at, NULL, NULL
    FROM sandboxes AS s
    WHERE s.session_id = $1::uuid
)
SELECT gen, status, began_at, last_seen_at, replaced_at, replaced_by,
       round(EXTRACT(EPOCH FROM GREATEST(last_seen_at, began_at) - began_at))::bigint AS lived_seconds,
       CASE WHEN replaced_at IS NOT NULL
            THEN GREATEST(round(EXTRACT(EPOCH FROM replaced_at - GREATEST(last_seen_at, began_at))), 0)::bigint
       END AS waited_seconds,
       gen - 1 - COALESCE(lag(gen) OVER (ORDER BY gen), 0) AS missing_before
FROM gens
ORDER BY gen;
