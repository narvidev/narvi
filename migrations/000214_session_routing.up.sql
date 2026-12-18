-- Technical plan §50.3 to §50.6 (Step 274): what the model router decided
-- for a session, and what it recorded on each turn.
--
--   - session_routing: one row per session the router considered, written
--     when it considers the session's first turn, before its sandbox is
--     spawned. mode is the trigger then (the router writes nothing while it
--     is off); parameters_id the active version (NULL when none was, the
--     row then reading no_parameters). A session the router does not route
--     is decided at once, reason naming why. A routed one starts a rating
--     (rating_started_at, rater_model) and stays undecided (reason and
--     decided_at NULL) until the answer comes back or the decision's
--     deadline passes: answered_at, answer (answered or failed), latency_ms,
--     cost_usd (NULL when the port could not price the call) and the
--     stated distribution (raw_distribution) record the call; ready_at is
--     the instant the session's first turn was dispatched, from which the
--     deadline runs; late is whether the answer came after it. The decision
--     records the level, the calibrated distribution (NULL when the rating
--     was not usable), the pick (pick_model, pick_effort, NULL for the
--     runtime's default level), where it came from (pick_source) and why it
--     fell to the default (default_cause). Deleted with its session.
--
--   - turns.router_*: what each turn dispatched while the trigger was not
--     off records, written once at its first dispatch: router_mode (shadow
--     until the router can enforce), router_applied (always false in
--     shadow), router_reason (session_pick, explicit_choice,
--     session_not_routed), router_pick_model and router_pick_effort (the
--     session's pick, for a turn that follows it; filled when the decision
--     lands after the turn's dispatch), router_parameters_id (the version
--     the session was decided under) and router_ran_model (the model the
--     turn was dispatched with, its own or the runtime's default the
--     control plane knows; NULL when the runtime picks its own). No CHECK
--     and no foreign key on turns, as for review_verdicts.kind (000207): Go
--     writes the values, and neither a constraint check nor a reference
--     check scans or locks the table further.
--
-- Nothing changes what a turn runs: in shadow every turn runs on the model
-- it would have run, and the router's pick is only recorded.
--
-- # Existing rows
--
-- Nothing is backfilled: no session was considered before this, and every
-- turn reads NULL, recorded before the router existed.
--
-- # Locks
--
-- The create takes SHARE ROW EXCLUSIVE on sessions and on
-- model_router_parameters for its foreign keys, an instant once granted,
-- waiting behind any open transaction that wrote to sessions. The ALTER of
-- turns adds nullable columns with no default and no constraint: a catalog
-- change that rewrites and scans nothing, under ACCESS EXCLUSIVE on turns
-- for the file's one implicit transaction, an instant once granted; every
-- read and write of turns waits for it, behind any open transaction that
-- touched turns, since controlplane/migrate.go sets no lock_timeout.
--
-- # Rolling deploy
--
-- The previous binary names its columns (sqlc writes each SELECT * and
-- RETURNING * out as a column list) and never names the new table: its
-- dispatches leave the new columns NULL, and it considers no session.
--
-- # Rolling back
--
-- The previous binary cannot boot on this version ("no migration found for
-- version 213"). With the control plane scaled to zero, either keep the
-- table and the columns (`migrate force 212`; this file, run again, keeps
-- them and their values) or run the down, which drops them with every
-- record.
CREATE TABLE IF NOT EXISTS session_routing (
    session_id              UUID PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    mode                    TEXT NOT NULL
        CONSTRAINT session_routing_mode_known CHECK (mode IN ('shadow', 'enforcing')),
    parameters_id           UUID REFERENCES model_router_parameters(id),
    considered_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    reason                  TEXT
        CONSTRAINT session_routing_reason_known CHECK (reason IN (
            'review', 'child_session', 'explicit_choice', 'runtime_not_routed',
            'personal_credential', 'no_parameters',
            'rated', 'rating_late', 'rating_failed', 'rating_invalid', 'uncalibrated')),
    rater_model             TEXT,
    rating_started_at       TIMESTAMPTZ,
    answered_at             TIMESTAMPTZ,
    answer                  TEXT
        CONSTRAINT session_routing_answer_known CHECK (answer IN ('answered', 'failed')),
    latency_ms              BIGINT
        CONSTRAINT session_routing_latency_positive CHECK (latency_ms >= 0),
    cost_usd                NUMERIC(12, 6)
        CONSTRAINT session_routing_cost_positive CHECK (cost_usd >= 0),
    raw_distribution        JSONB,
    late                    BOOLEAN NOT NULL DEFAULT false,
    ready_at                TIMESTAMPTZ,
    decided_at              TIMESTAMPTZ,
    level                   TEXT
        CONSTRAINT session_routing_level_known CHECK (level IN ('XS', 'S', 'M', 'L', 'XL')),
    calibrated_distribution JSONB,
    pick_model              TEXT,
    pick_effort             TEXT,
    pick_source             TEXT
        CONSTRAINT session_routing_pick_source_known CHECK (pick_source IN ('level', 'fallback', 'default')),
    default_cause           TEXT
        CONSTRAINT session_routing_default_cause_known CHECK (default_cause IN ('level_unmapped', 'not_eligible')),
    CONSTRAINT session_routing_decided_shape CHECK ((reason IS NULL) = (decided_at IS NULL)),
    CONSTRAINT session_routing_in_flight_shape CHECK (reason IS NOT NULL OR rating_started_at IS NOT NULL),
    CONSTRAINT session_routing_answer_shape CHECK ((answer IS NULL) = (answered_at IS NULL))
);

ALTER TABLE turns
    ADD COLUMN IF NOT EXISTS router_mode TEXT,
    ADD COLUMN IF NOT EXISTS router_applied BOOLEAN,
    ADD COLUMN IF NOT EXISTS router_reason TEXT,
    ADD COLUMN IF NOT EXISTS router_pick_model TEXT,
    ADD COLUMN IF NOT EXISTS router_pick_effort TEXT,
    ADD COLUMN IF NOT EXISTS router_parameters_id UUID,
    ADD COLUMN IF NOT EXISTS router_ran_model TEXT;
