-- Queries backing SessionStore (§4.3). Just enough to prove the pipeline
-- end to end (create + get) — full CRUD lands with the PRs that build out
-- session-actor persistence (PR-11+).

-- name: CreateSession :one
-- repos defaults to '[]'::jsonb via COALESCE (not the column's own DEFAULT
-- clause) specifically so every EXISTING call site that never set Repos
-- (every session row created before this column existed) keeps compiling
-- and behaving identically: a nil/absent []byte param binds SQL NULL, and
-- COALESCE(NULL, '[]'::jsonb) resolves to the same empty-list default a
-- bare column-default insert would have produced.
--
-- environment_id/provenance_tag (row 10, "domain: Environment scoping",
-- §14.1) are both sqlc.narg -- nullable, optional params -- so every
-- EXISTING call site that never sets them (every session created before
-- this batch) keeps compiling and behaving identically: both stay NULL,
-- byte-for-byte today's unscoped behavior.
--
-- build_model_id ("plan mode, web", §12.2 item 3) is likewise
-- sqlc.narg -- every EXISTING call site that never sets it keeps
-- compiling and behaving identically (NULL, "use the default model
-- catalog entry", migrations/000034_plan_mode.up.sql's own convention).
--
-- build_effort (migrations/000063_turn_session_effort.up.sql,
-- §29.8) mirrors build_model_id's own shape exactly, one column over --
-- same sqlc.narg treatment, same "every existing call site keeps
-- compiling and behaving identically (NULL, use the default)" guarantee.
--
-- parent_session_id/spawn_depth ("sentinels + suggestions",
-- §17.2, migrations/000045) are likewise sqlc.narg/COALESCE-defaulted --
-- every EXISTING call site (every session created before this Step) keeps
-- compiling and behaving identically: parent_session_id stays NULL,
-- spawn_depth stays 0. httpapi.CreateSessionOnTx's own ChildSessionOptions
-- (create.go) is this Step's own mechanism that supplies non-default
-- values -- either via httpapi.SpawnChildSession (childsession.go, a
-- caller with no already-open transaction of its own) or, since the
-- Finding-1 audit fix, internal/app/outboxworker's own sentinelautofix.go,
-- which calls CreateSessionOnTx directly, inline on its own
-- claim-locked transaction (see that file's own doc comment for why it
-- cannot go through SpawnChildSession's separate transaction instead).
--
-- epistemic_check_enabled ("builder epistemic pre-action check",
-- §20.4, migrations/000066) mirrors build_model_id's own sqlc.narg
-- treatment exactly: every EXISTING call site that never sets it keeps
-- compiling and behaving identically (NULL, "use platform.Config's own
-- global default" -- off, unless an operator has turned the default on).
--
-- create_idempotency_key/create_request_sha256 (§43.8, migrations/000150)
-- are sqlc.narg too: NULL for every caller that sends no key, which is every
-- caller but POST /api/sessions with an idempotencyKey. They are written
-- together or not at all (the table's own CHECK), and a second insert by
-- the same creator with the same key fails with 23505 on
-- sessions_create_idempotency_key_uniq.
--
-- agent_runtime (technical plan §45.3, migrations/000190, NOT NULL since
-- 000192) is the session's agent runtime, resolved once here and never
-- changed: sqlc.arg, so the parameter is a string and the insert always
-- names one. Every caller goes through postgres.SessionStore.Create, which
-- sets it from the store's configured default (NARVI_AGENT_RUNTIME_DEFAULT)
-- whatever the caller passed, so no creation path inserts a session
-- without one.
INSERT INTO sessions (title, spawn_source, created_by, repos, environment_id, provenance_tag, build_model_id, build_effort, parent_session_id, spawn_depth, epistemic_check_enabled, create_idempotency_key, create_request_sha256, agent_runtime)
VALUES ($1, $2, $3, COALESCE(sqlc.narg('repos'), '[]'::jsonb), sqlc.narg('environment_id'), sqlc.narg('provenance_tag'), sqlc.narg('build_model_id'), sqlc.narg('build_effort'), sqlc.narg('parent_session_id'), COALESCE(sqlc.narg('spawn_depth'), 0), sqlc.narg('epistemic_check_enabled'), sqlc.narg('create_idempotency_key'), sqlc.narg('create_request_sha256'), sqlc.arg('agent_runtime'))
RETURNING *;

-- name: GetSessionByCreateIdempotencyKey :one
-- The session one user created with one idempotency key (§43.8,
-- migrations/000150), for POST /api/sessions' replay check: at most one
-- row, since (created_by, create_idempotency_key) is unique where the key is
-- set. Read with no lock: a concurrent create with the same key is settled
-- by the unique index, not by this read.
SELECT * FROM sessions
WHERE created_by = $1 AND create_idempotency_key = $2;

-- name: GetSession :one
SELECT * FROM sessions
WHERE id = $1;

-- name: GetSessionWithCreator :one
-- Backs GET /api/sessions/{sessionID} (technical plan §13.3, §6.3): the
-- session and its creator's display name in ONE statement, so one
-- snapshot. LEFT JOIN, never INNER: created_by is NULL for a session no
-- person started, and ON DELETE SET NULL (migrations/000004_sessions.up.sql)
-- turns a deleted creator into NULL too; a non-NULL created_by has its
-- users row in the same snapshot, by the foreign key. users.display_name is
-- the only users column read: never the email, the role or the disabled
-- flag.
--
-- The model router's record of the session (technical plan §50.6,
-- migrations/000214, its label 000218) comes in the same statement: NULL
-- columns when the router never considered it. The stated distribution is
-- read to say whether the session can be labelled, and is not served.
SELECT sqlc.embed(s), u.display_name AS creator_display_name,
    r.mode AS routing_mode,
    r.reason AS routing_reason,
    r.level AS routing_level,
    r.pick_model AS routing_pick_model,
    r.pick_effort AS routing_pick_effort,
    r.pick_source AS routing_pick_source,
    r.calibrated_distribution AS routing_calibrated,
    r.late AS routing_late,
    r.raw_distribution AS routing_raw,
    r.label_level AS routing_label,
    v.version AS routing_parameters_version
FROM sessions s
LEFT JOIN users u ON u.id = s.created_by
LEFT JOIN session_routing r ON r.session_id = s.id
LEFT JOIN model_router_parameters v ON v.id = r.parameters_id
WHERE s.id = $1;

-- name: BumpActorEpoch :one
-- Increments a session's actor_epoch and returns the new value. Called
-- once, at acquisition time, when an actor takes ownership of a session
-- (§2: "bumped on each acquisition") -- never as part of an ordinary
-- state-transition write (those only READ the epoch, via
-- GetSessionActorEpochForUpdate below, to check it hasn't moved).
UPDATE sessions SET actor_epoch = actor_epoch + 1
WHERE id = $1
RETURNING actor_epoch;

-- name: GetSessionActorEpochForUpdate :one
-- Locks and reads a session's current actor_epoch. Called at the START of
-- every transactional write, inside that same transaction, to fence a
-- stale writer (an actor whose epoch no longer matches -- proof a newer
-- actor has since taken over) before it does anything else (§2: "writes
-- with a stale epoch fail").
SELECT actor_epoch FROM sessions
WHERE id = $1
FOR UPDATE;

-- name: UpdateSessionStatus :one
-- Persists a session's derived status + failure_reason --
-- internal/domain/session.DeriveStatus's output, never written directly
-- (§11: "every state transition goes through the machine's transition
-- table").
UPDATE sessions
SET status = $2, failure_reason = $3, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: UpdateSessionConversationID :one
-- Persists the session-level OpenCode conversation id (§3.3: "recorded at
-- turn start ... also reported on every heartbeat"; see
-- migrations/000018_session_repos.up.sql's own doc comment for why this is
-- session-scoped, not turns.conversation_id). Called by
-- internal/app/sessionactor's handleSandboxEvent whenever a "heartbeat"
-- event carries a non-nil ConversationId.
UPDATE sessions
SET opencode_conversation_id = $2, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: ClearSessionConversationID :execrows
-- Forgets the session's agent-runtime conversation id (technical plan
-- §35.5): the claim that spawns a sandbox fresh, rather than restoring or
-- resuming one, calls it in its own transaction, since the new box holds
-- no runtime conversation and a prompt naming the old one would name a
-- conversation that does not exist there. The first prompt to the new gen
-- then names none, the agent opens one, and its heartbeat records it
-- (UpdateSessionConversationID). updated_at is left as it is: nothing about
-- the session a person sees changed, and the decision inbox orders failed
-- sessions by it. Reports the rows it wrote: 0 when the session had none.
UPDATE sessions
SET opencode_conversation_id = NULL
WHERE id = $1
  AND opencode_conversation_id IS NOT NULL;

-- name: ReseatSessionConversationID :execrows
-- Names, for the session's next prompts, the agent-runtime conversation a
-- restored snapshot holds (technical plan §35.5): the claim that restores
-- a snapshot whose conversation was recorded at its mint
-- (sandboxes.snapshot_conversation_id, keyed by the snapshot's id) calls
-- it in its own transaction, so a restore after a fresh spawn forgot the
-- id -- or after a fresh lineage recorded one of its own -- names the
-- conversation the restored runtime holds. NULL when the snapshot was
-- minted under none. updated_at is left as it is, as
-- ClearSessionConversationID leaves it. Reports the rows it wrote: 0 when
-- the session already named that conversation.
UPDATE sessions
SET opencode_conversation_id = sqlc.narg('conversation_id')
WHERE id = sqlc.arg('id')
  AND opencode_conversation_id IS DISTINCT FROM sqlc.narg('conversation_id');

-- name: UpdateSessionIntentDecisionIfNull :execrows
-- §8.3's ("intent classifier", §18.4) write-once guarded update:
-- "UPDATE sessions SET intent_decision = ... WHERE intent_decision IS
-- NULL" -- NOT read-then-write, first decision wins, no application-level
-- lock needed. RowsAffected (via :execrows) is the caller's own win/lose
-- signal: 1 means THIS call actually set intent_decision (first writer
-- wins); 0 means some other writer already set it first -- internal/app/
-- intentclassifier's persistence path treats either outcome as success,
-- never an error, since "someone already recorded a decision for this
-- session" is exactly the expected, race-safe steady state, not a
-- failure.
UPDATE sessions
SET intent_decision = $2
WHERE id = $1 AND intent_decision IS NULL;

-- name: ListFailedSessions :many
-- §16 ("decision inbox: read model + API", §16.1)'s own
-- needs_attention row source: every session currently 'failed' -- §3.2's
-- own resume/recreate lanes make every failed session resume-eligible in
-- SOME form (recreate-from-scratch at minimum, via conversation replay --
-- see internal/app/decisioninbox's own doc comment for why this Step does
-- not further narrow "resume available" beyond the status itself, since
-- no additional per-provider capability signal is available at this read-
-- model layer). Most-recently-failed first (updated_at -- set to now() by
-- UpdateSessionStatus at the exact moment a session's own status last
-- changed, which for an unarchived, still-'failed' row is the instant it
-- became failed), bounded by $1 (§21.1's own "bounded from day one"
-- discipline -- never an unbounded scan).
--
-- ADMIN-ONLY at the RBAC/httpapi layer (§16.1's own parenthetical) -- this
-- query itself carries no per-user filter: an admin's own ops-triage view
-- is system-wide, not narrowed to sessions they personally created.
SELECT * FROM sessions
WHERE status = 'failed' AND NOT archived
ORDER BY updated_at DESC
LIMIT $1;

-- name: ListSessions :many
-- Backs GET /api/sessions (§6.3/§12.2 item 1's own sidebar addition --
-- no general session-list route existed before this;
-- ListFailedSessions immediately above is a narrower, admin-only,
-- single-status read model, not this). mine_only implements §12.2 item
-- 1's own "'My sessions' = created or joined" definition exactly:
-- created_by = user_id OR a participants row exists for (session, user) --
-- false returns every unarchived session system-wide, mirroring
-- ListFailedSessions' own "no per-user filter, gated at the httpapi layer
-- instead" precedent, since this codebase has no per-session RBAC/
-- visibility concept today (httpapi/doc.go's own "every route ... 401
-- before reaching any handler, nothing narrower"). sb.status is LEFT
-- JOINed, never INNER -- a session with no sandbox row yet (status=
-- 'created', never dispatched, or long since torn down) reads back
-- NULL/Invalid here, never a fabricated default state; sandboxes.
-- UNIQUE(session_id) (migrations/000006_sandboxes.up.sql) guarantees this
-- join can add at most one row per session, never fan it out. Most-
-- recently-updated first, id DESC as a tiebreaker for rows sharing the
-- same updated_at (e.g. a batch of sessions created in the same
-- transaction), bounded by $2 -- no cursor pagination in this first cut
-- (see ListSessionsResponse's own schema doc comment for why).
SELECT sqlc.embed(s), sb.status AS sandbox_status FROM sessions s
LEFT JOIN sandboxes sb ON sb.session_id = s.id
WHERE NOT s.archived
  AND (
    NOT sqlc.arg('mine_only')::boolean
    OR s.created_by = sqlc.arg('user_id')
    OR EXISTS (SELECT 1 FROM participants p WHERE p.session_id = s.id AND p.user_id = sqlc.arg('user_id'))
  )
ORDER BY s.updated_at DESC, s.id DESC
LIMIT sqlc.arg('row_limit');

-- name: ListSessionOutcomeCountsInWindow :many
-- §12.2 item 6's own platform-wide analytics rollup: the ONE
-- Postgres read behind FOUR distinct reductions internal/domain/
-- platformanalytics performs over its rows (mirrors internal/domain/
-- reviewverdict.ListRecordsSince's own "one fetch, several pure
-- reductions" precedent) -- the "Sessions" KPI tile (sum of every
-- session_count row), "success rate" (completed vs completed+failed),
-- "sessions per day by outcome" chart (grouped by day+status), and "top
-- failure reasons" chart (grouped by failure_reason, for status IN
-- (failed, cancelled)).
--
-- A GROUP BY reduction, deliberately NOT a bounded raw-row fetch like
-- ListRecentlyDecided/ListRecordsSince use for their own, inherently
-- narrower (per-repo or per-window-of-decisions) scopes: this rollup is
-- explicitly platform-wide (every repo, every session), so its own true
-- row count has no natural per-entity bound the way a repo-scoped fetch
-- does, and an arbitrary LIMIT here would silently UNDERCOUNT the
-- "Sessions" tile the moment a real deployment's window exceeds it --
-- the exact kind of quietly-wrong number this Step exists to replace, not
-- reintroduce. Aggregating in Postgres instead keeps the RESULT set
-- small (at most a handful of days x 5 statuses x 5 failure reasons)
-- regardless of how many session rows the window actually contains.
--
-- day is truncated to UTC calendar day (date_trunc(...) AT TIME ZONE
-- 'UTC', converting back to a real timestamptz at UTC midnight) --
-- mirrors internal/domain/reviewverdict's own truncateToUTCDay, done here
-- in SQL rather than Go specifically because the day dimension IS the
-- GROUP BY key (unlike reviewverdict's own Go-side truncation over an
-- already-fetched, small, repo-scoped row set).
--
-- Bounded by sessions_created_at_idx (migrations/
-- 000125_platform_analytics_indexes.up.sql) -- $1 is the window's own
-- start (platform.Timeouts.PlatformAnalyticsWindow), never an unbounded
-- scan.
SELECT
    (date_trunc('day', created_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC')::timestamptz AS day,
    status,
    failure_reason,
    COUNT(*) AS session_count
FROM sessions
WHERE created_at >= $1
GROUP BY (date_trunc('day', created_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC')::timestamptz, status, failure_reason
ORDER BY day;

-- name: GetSessionActivityFacts :many
-- Every fact GET /api/sessions/{sessionID}/status derives a session's
-- activity from (technical plan §43.20), one row per session named in
-- session_ids (none for an id no session has, in no set order): the status
-- and result routes name one session, and GET /api/sessions names its
-- page's, so the one SQL text serves every read of a session's activity
-- and the list's values are the status route's, at the list's snapshot.
-- In ONE statement and so one MVCC
-- snapshot: two statements under READ COMMITTED could interleave with the
-- transaction that completes a plan-mode turn and inserts its plan
-- (sessionactor's recordPlanIfNeeded) and see "turn completed, no plan
-- yet" -- a false "finished". Deliberately NOT sessions.status: that
-- column is re-derived only when a turn reaches a terminal state, so a
-- queued or running turn can sit under any of its five values; it is
-- selected here only to decide whether sessions.failure_reason still
-- describes the last run (the handler's own rule), never the activity.
--
-- turn_counts is the per-state turn histogram as a JSON object (state ->
-- count), not one column per known state: a state added to turn_status
-- later still reaches internal/domain/session.DeriveActivity, which counts
-- an unknown state as work in flight, instead of being silently dropped.
-- Aggregates and single-row lookups only -- never the turns themselves
-- (turns per session are unbounded, and each row carries its prompt).
-- Every lookup leads with session_id on an existing index (turns_session_
-- id_dispatched_message_id_idx, plans_one_awaiting_approval_per_session,
-- workflow_runs_session_id_idx, workflow_step_runs_one_live_per_run,
-- session_timers' UNIQUE (session_id, name), github_pr_sessions_session_
-- id_idx, release_manifest_pending_session_id_idx,
-- release_manifest_checks_running_session_id_idx,
-- workflow_advance_holds_session_idx); the escalation's
-- follow-up checks go by primary key, by session_id over turns, and by
-- workflow_run_id (workflow_step_runs_run_step_idx), and repo_settings and
-- repo_entitlement_revocations by their primary keys. Over a list of ids
-- each lookup still runs once per session named, on its index, and the
-- read costs no more than one read per session would
-- (TestSessionActivityFacts_ManyIDsPlanOnIndexes, 200 ids among 4,000);
-- a relation read whole is one cheaper to read once than to probe per
-- session -- sandboxes, joined plainly, which a custom plan may hash.
--
-- escalated is the session's LIVE workflow escalation, never merely a run
-- in needs_review: nothing moves a run out of needs_review, and the next
-- turn starts a fresh run beside the parked one (migrations/000057), so
-- counting every such run would gate the session for good. A needs_review
-- run is reported only while no turn has been CREATED on the session since
-- it escalated, and its definition is not a built-in one, whose escalation
-- no person or route can act on (technical plan §43.20 gives the reasons).
-- That is: it is the session's newest workflow run (a turn that started a
-- run of its own supersedes it), it ran at least one attempt of its own (a
-- run no turn ever ran is no state the session reached), and no turn other
-- than that run's own attempts (workflow_step_runs.turn_id -- among them
-- the turn whose end escalated it, in the same transaction) was created at
-- or after the instant the run escalated (workflow_runs.updated_at, which
-- EscalateWorkflowRun stamps; the notice claim that also writes it runs in
-- the escalating transaction itself, workflowengine's escalateRun, and a
-- needs_review run is never written again unless it escalates again). New
-- work sent to the session after the escalation answers it; a turn created
-- before it never does, whether it is still queued, running or has ended --
-- one queued behind the turn whose end escalated the run, or one sent while
-- a step awaited the decision that escalated it -- so whether such a turn
-- ended a moment before or after the escalation never changes the answer.
-- Both instants are the database's own now(), each its transaction's
-- start (turns.created_at, workflow_runs.updated_at); two transactions that
-- overlap are ordered by which began first.
--
-- armed_timer_names/armed_timer_fires_at are the session's armed named
-- timers (session_timers, one row per name at most -- its UNIQUE
-- (session_id, name) index), two arrays in the same order. Every kind is
-- returned, never only the ones some list here names: the handler
-- classifies each through sessionactor.TimerCountsAsScheduledWork, whose
-- table covers every kind the code declares and counts a name it does not
-- know as work, so a kind added later can never read as settled by being
-- filtered out here. review_retrigger_can_fire is whether the §24
-- re-review debounce's fire can still insert a turn at all, on the
-- conditions it reads from rows alone: the pull request's repository
-- opted in (repo_settings.auto_retrigger_review_enabled; no row means
-- off), its automatic re-review budget is not spent
-- (github_pr_sessions.auto_retrigger_count below
-- review_auto_retrigger_budget, which the caller passes from
-- sessionactor.ReviewAutoRetriggerBudget -- the one definition the fire
-- itself compares with), and an administrator has not revoked it (§31.4:
-- no repo_entitlement_revocations row for the pull request's base
-- repository, github_pr_sessions.repo_full_name, the claim key the fire
-- reads too). Each is necessary for the fire to insert a turn, so a
-- debounce armed while any fails can only decline; the fire's other
-- decline rules -- the head already reviewed, a plan awaiting approval, a
-- live fetch that fails, a revocation of only the session's clone URL (a
-- fork's name, parsed in Go) -- are deliberately not copied here, so the
-- status errs toward scheduled on them, never toward settled.
-- review_retrigger_dropped_at/_head_sha are the automatic re-review's
-- drop (technical plan §24.9), read in the same lateral as
-- review_retrigger_can_fire, so the status reads no more rows for it: its
-- attempts met a moved context more times in a row than
-- ReviewContextMoveMaxConsecutive allows at dispatch, so it gave up on the
-- pull request's newest head, which it names; NULL until then,
-- and again once a push re-arms it (UpsertPendingRetriggerHeadSHA clears
-- them; the head is '' when there is no drop, like the turn statuses
-- below). The status shows them beside a settled reading -- the debounce
-- is gone, so nothing is scheduled -- so a client can tell an automatic
-- re-review that stopped from one that was never owed.
--
-- lastrun and newest skip a turn with an end_reason (migrations/000159):
-- one ended context_moved never ran, so it is neither the last run nor the
-- turn sessions.failure_reason was derived from (session.DeriveStatus
-- skips it too), and the last run's failure reason is read against the
-- newest turn that counts.
-- release_check_pending_since/_claimed_at are a release PR's manifest
-- check still to come or still running on this session: the oldest
-- release_manifest_pending row's created_at, and the newest
-- release_manifest_checks_running row's claimed_at (migrations/000146).
-- Both the debounce and the check can create a turn on this session with
-- no new input -- technical plan §43.20's inventory -- and the handler
-- reads them as scheduled work, never settled; each is written in (or
-- before) the transaction that arms it, and removed only after the turn
-- it creates has committed.
-- workflow_advance_held is whether a workflow advance the autonomy freeze
-- holds is waiting on this session (workflow_advance_holds, technical plan
-- §40.2): once the freeze lifts, the releaser applies it and the run's
-- next attempt creates a turn with no new input, so the handler reads it
-- as scheduled work too, never settled. The hold is written in the
-- transaction that ends the step's turn and deleted in the one that
-- applies the advance, so no snapshot sees neither. A lateral lookup of
-- one row on workflow_advance_holds_session_idx: one descent per session
-- named, however many holds other sessions have. Never an EXISTS in the
-- select list: over a list of ids a generic plan expects several sessions
-- and may hash an EXISTS, reading the whole table for one session.
--
-- pr_delivery_started_at is the push and pull request a completed turn
-- handed off and that have not finished (migrations/000145): the handler
-- reads it as delivering, never settled, only within
-- platform.Timeouts.MCPStatusDeliveryWindow of observed_at, so a push that
-- never reports back cannot hold the session unsettled for good. It is
-- stamped in the transaction that completes the turn, so no snapshot holds
-- that completed turn without it.
--
-- Turn order is created_at, then id -- ListTurnsForSession's own order,
-- with id breaking a tie; workflow runs are ordered the same way.
-- observed_at is the database's own statement time, the instant the
-- snapshot was taken. The two turn statuses are text, '' when their turn
-- is absent (its id is then NULL): an enum column from an outer-joined
-- subquery would be generated as a non-nullable type that cannot scan
-- NULL.
SELECT
    s.id AS session_id,
    s.status AS session_status,
    s.failure_reason AS session_failure_reason,
    s.archived AS archived,
    sb.status AS sandbox_status,
    sb.pr_delivery_started_at AS pr_delivery_started_at,
    statement_timestamp()::timestamptz AS observed_at,
    COALESCE(tc.turn_counts, '{}'::jsonb)::jsonb AS turn_counts,
    inflight.id AS in_flight_turn_id,
    COALESCE(inflight.status::text, '')::text AS in_flight_turn_status,
    inflight.dispatched_at AS in_flight_dispatched_at,
    lastrun.id AS last_run_turn_id,
    COALESCE(lastrun.status::text, '')::text AS last_run_status,
    lastrun.completed_at AS last_run_completed_at,
    newest.id AS newest_turn_id,
    awaitingplan.id AS awaiting_plan_id,
    awaitingplan.created_at AS awaiting_plan_since,
    awaitingstep.id AS awaiting_step_id,
    awaitingstep.updated_at AS awaiting_step_since,
    escalated.id AS escalated_run_id,
    escalated.updated_at AS escalated_run_since,
    COALESCE(armed.names, '{}'::text[])::text[] AS armed_timer_names,
    COALESCE(armed.fires_at, '{}'::timestamptz[])::timestamptz[] AS armed_timer_fires_at,
    COALESCE(reretrigger.can_fire, false)::boolean AS review_retrigger_can_fire,
    reretrigger.dropped_at::timestamptz AS review_retrigger_dropped_at,
    COALESCE(reretrigger.dropped_head_sha, '')::text AS review_retrigger_dropped_head_sha,
    releasepending.pending_since::timestamptz AS release_check_pending_since,
    releaserunning.claimed_at::timestamptz AS release_check_claimed_at,
    COALESCE(held.held, false)::boolean AS workflow_advance_held
FROM sessions s
LEFT JOIN sandboxes sb ON sb.session_id = s.id
LEFT JOIN LATERAL (
    SELECT jsonb_object_agg(c.status, c.n) AS turn_counts
    FROM (
        SELECT t.status::text AS status, count(*) AS n
        FROM turns t
        WHERE t.session_id = s.id
        GROUP BY t.status
    ) c
) tc ON true
LEFT JOIN LATERAL (
    SELECT t.id, t.status, t.dispatched_at
    FROM turns t
    WHERE t.session_id = s.id AND t.status IN ('dispatched', 'processing')
    ORDER BY t.created_at, t.id
    LIMIT 1
) inflight ON true
LEFT JOIN LATERAL (
    SELECT t.id, t.status, t.completed_at
    FROM turns t
    WHERE t.session_id = s.id AND t.status IN ('completed', 'failed', 'cancelled') AND t.end_reason IS NULL
    ORDER BY t.created_at DESC, t.id DESC
    LIMIT 1
) lastrun ON true
LEFT JOIN LATERAL (
    SELECT t.id
    FROM turns t
    WHERE t.session_id = s.id AND t.end_reason IS NULL
    ORDER BY t.created_at DESC, t.id DESC
    LIMIT 1
) newest ON true
LEFT JOIN LATERAL (
    SELECT p.id, p.created_at
    FROM plans p
    WHERE p.session_id = s.id AND p.status = 'awaiting_approval'
    ORDER BY p.created_at, p.id
    LIMIT 1
) awaitingplan ON true
LEFT JOIN LATERAL (
    SELECT sr.id, sr.updated_at
    FROM workflow_step_runs sr
    JOIN workflow_runs wr ON wr.id = sr.workflow_run_id
    WHERE wr.session_id = s.id AND sr.status = 'awaiting_decision'
    ORDER BY sr.updated_at, sr.id
    LIMIT 1
) awaitingstep ON true
LEFT JOIN LATERAL (
    SELECT wr.id, wr.updated_at
    FROM (
        SELECT r.id, r.status, r.workflow_definition_id, r.updated_at
        FROM workflow_runs r
        WHERE r.session_id = s.id
        ORDER BY r.created_at DESC, r.id DESC
        LIMIT 1
    ) wr
    JOIN workflow_definitions d ON d.id = wr.workflow_definition_id
    WHERE wr.status = 'needs_review'
      AND NOT d.is_built_in
      AND EXISTS (
          SELECT 1
          FROM workflow_step_runs sr
          WHERE sr.workflow_run_id = wr.id AND sr.turn_id IS NOT NULL
      )
      AND NOT EXISTS (
          SELECT 1
          FROM turns t
          WHERE t.session_id = s.id
            AND t.created_at >= wr.updated_at
            AND NOT EXISTS (
                SELECT 1
                FROM workflow_step_runs sr
                WHERE sr.workflow_run_id = wr.id AND sr.turn_id = t.id
            )
      )
) escalated ON true
LEFT JOIN LATERAL (
    SELECT
        array_agg(st.name ORDER BY st.fires_at, st.name) AS names,
        array_agg(st.fires_at ORDER BY st.fires_at, st.name) AS fires_at
    FROM session_timers st
    WHERE st.session_id = s.id
) armed ON true
LEFT JOIN LATERAL (
    SELECT bool_or(
        COALESCE(rs.auto_retrigger_review_enabled, false)
        AND gps.auto_retrigger_count < sqlc.arg('review_auto_retrigger_budget')::integer
        AND NOT EXISTS (
            SELECT 1 FROM repo_entitlement_revocations rev
            WHERE rev.repo_full_name = gps.repo_full_name
        )
    ) AS can_fire,
    max(gps.auto_retrigger_dropped_at) AS dropped_at,
    (array_agg(gps.auto_retrigger_dropped_head_sha ORDER BY gps.auto_retrigger_dropped_at DESC NULLS LAST, gps.pr_number DESC))[1] AS dropped_head_sha
    FROM github_pr_sessions gps
    LEFT JOIN repo_settings rs ON rs.repo_full_name = gps.repo_full_name
    WHERE gps.session_id = s.id
) reretrigger ON true
LEFT JOIN LATERAL (
    SELECT min(rmp.created_at) AS pending_since
    FROM release_manifest_pending rmp
    WHERE rmp.session_id = s.id
) releasepending ON true
LEFT JOIN LATERAL (
    SELECT max(rcr.claimed_at) AS claimed_at
    FROM release_manifest_checks_running rcr
    WHERE rcr.session_id = s.id
) releaserunning ON true
LEFT JOIN LATERAL (
    SELECT true AS held
    FROM workflow_advance_holds h
    WHERE h.session_id = s.id
    LIMIT 1
) held ON true
WHERE s.id = ANY(sqlc.arg('session_ids')::uuid[]);

-- name: RequestSessionStop :one
-- A person's stop request on this session (technical plan §3.3, POST
-- /api/sessions/{sessionID}/stop, migrations/000151). The session keeps
-- the latest request's instant: a repeated request moves it forward, so
-- the stop timer's handler disarms the work-creating timers armed before
-- the latest request, not only those armed before the first
-- (sessionactor.disarmWorkCreatingTimers). GREATEST, not a plain now(): two
-- requests serialized by the lock below in the other order than their
-- transactions began never move it back. Each turn keeps its own first
-- flag (RequestStopOpenTurns), which its grace runs from. Runs under
-- GetSessionActorEpochForUpdate's own lock, in the transaction that flags
-- the session's open turns and arms its stop timer.
UPDATE sessions
SET stop_requested_at = GREATEST(stop_requested_at, now())
WHERE id = $1
RETURNING stop_requested_at;

-- name: ClearSessionStopRequest :execrows
-- A person's next act that sets the session going again clears the
-- request -- stop is not an archive: the next turn a person creates on the
-- session, the approval of its plan, or a person's decision to approve or
-- revise a workflow step awaiting it. Turns keep their own flags; only the
-- session's -- what refuses a new child session, and ends a workflow run
-- whose attempt ends -- is cleared.
UPDATE sessions
SET stop_requested_at = NULL
WHERE id = $1 AND stop_requested_at IS NOT NULL;

-- name: MarkSessionProgress :execrows
-- Technical plan §40.3's amendment, migrations/000199: the session made
-- observable progress now -- a pull request the code host confirmed was
-- created ('pr_created'), or the session guard admitted a person's act
-- ('person_resumed') -- so its no-progress window opens again at this
-- transaction's now(). GREATEST, never a plain now(): a writer whose
-- transaction began before a mark another one committed never moves the
-- window back. Every SET expression reads the row as it was, so the kind
-- changes only when the instant does, and always names the signal that
-- opened the window. Run by exactly two callers, each in a transaction
-- that already holds the session's row lock (a source scan,
-- TestProgressMarkWritersAreTheAllowedThree, allows no other).
UPDATE sessions
SET progress_observed_kind = CASE WHEN now() > progress_observed_at
                                  THEN sqlc.arg('kind')::text ELSE progress_observed_kind END,
    progress_observed_at = GREATEST(progress_observed_at, now())
WHERE id = sqlc.arg('session_id');

-- name: MarkSessionsProgressForMergedPR :execrows
-- Technical plan §40.3's amendment, migrations/000199: a pull request
-- merged, as the code host reports it (the HMAC-verified `pull_request`
-- webhook, action "closed" with merged true), is observable progress for
-- every session it belongs to -- the build sessions that opened it (a 'pr'
-- artifact with its URL, artifacts_pr_url_idx) and the review sessions
-- claiming it (github_pr_sessions' primary key) -- so their windows open
-- again at the code host's own closed_at, never at the delivery's instant.
-- GREATEST, so a redelivery writes nothing new and a late delivery never
-- moves a later mark back; the kind follows the instant, as in
-- MarkSessionProgress. The sessions are locked in id order before any is
-- written, so two deliveries touching overlapping sets wait for each other
-- rather than deadlock. An empty URL matches no artifact.
WITH targets AS (
    SELECT s.id FROM sessions AS s
    WHERE s.id IN (
        SELECT a.session_id FROM artifacts AS a
        WHERE a.type = 'pr' AND a.url = sqlc.arg('html_url')::text AND sqlc.arg('html_url')::text <> ''
        UNION
        SELECT g.session_id FROM github_pr_sessions AS g
        WHERE g.repo_full_name = sqlc.arg('repo_full_name')::text
          AND g.pr_number = sqlc.arg('pr_number')::integer
          AND g.session_id IS NOT NULL
    )
    ORDER BY s.id
    FOR UPDATE OF s
)
UPDATE sessions AS s
SET progress_observed_kind = CASE WHEN sqlc.arg('closed_at')::timestamptz > s.progress_observed_at
                                  THEN 'pr_merged' ELSE s.progress_observed_kind END,
    progress_observed_at = GREATEST(s.progress_observed_at, sqlc.arg('closed_at')::timestamptz)
FROM targets
WHERE s.id = targets.id;

-- name: GetSessionStopRequestedAtForShare :one
-- Read by httpapi.CreateSessionOnTx before it inserts a child session of
-- this one. FOR SHARE, not the foreign key's own KEY SHARE: KEY SHARE does
-- not conflict with RequestSessionStop's UPDATE and never reads the
-- request, FOR SHARE conflicts with the stop's locks and reads the row the
-- stop committed. So a child spawn racing a stop either commits first, and
-- the stop's walk of the parent's descendants finds it, or waits for the
-- stop and is refused.
SELECT stop_requested_at FROM sessions
WHERE id = $1
FOR SHARE;

-- name: ListChildSessionIDs :many
-- The direct children of one session (sessions_parent_session_id_idx),
-- oldest first: the stop request's walk reads them after the parent's own
-- stop has committed.
SELECT id FROM sessions
WHERE parent_session_id = $1
ORDER BY created_at, id;

-- name: MoveReviewSessionToBaseRepository :one
-- Technical plan §21.1, §30.4: a pull request's review session clones the
-- pull request's base repository, and reads the head from the base's
-- refs/pull/<number>/head. A review session created before its spec named
-- the base repository names its pull request's head repository -- for a
-- pull request from a fork, the fork -- with the fork's branch. This moves
-- one such session's primary repo onto the base repository its claim names
-- (github_pr_sessions.repo_full_name), on the same host, with no branch
-- (a fork's branch names nothing in the base); the name is kept, so a
-- restored workspace keeps its directory.
--
-- The session actor runs it in the transaction that is about to spawn or
-- restore the session's next gen, before that gen's SESSION_CONFIG is
-- assembled (tryPlanSpawn): the spec moves only when no gen holds the old
-- one, since a gen keeps the spec it booted with and its clone's origin
-- is the fork's -- a checkout of the base's pull ref there would fail
-- (sessionactor's reviewCheckoutTargetFor reads the spec as the one the
-- live gen booted with). The review_sessions_base_repository migration
-- moved, the same way, every such session that held no live gen when it
-- ran; this statement is its expression, for one session.
--
-- RETURNING the moved repos; pgx.ErrNoRows when there is nothing to move:
-- no claim, more than one claim, a spec that is not one https repo in
-- owner/name shape, a claim that is not, or a spec already naming the
-- claim's repository (compared without regard to case or a ".git" suffix,
-- as sessionactor's pullRequestRef compares them). Idempotent.
UPDATE sessions s
SET repos = jsonb_set(
        jsonb_set(s.repos, '{0,url}',
            to_jsonb(substring(s.repos->0->>'url' from '^(https://[^/]+/)') || g.repo_full_name || '.git')),
        '{0,branch}', 'null'::jsonb)
FROM github_pr_sessions g
WHERE s.id = sqlc.arg('session_id')
  AND g.session_id = s.id
  AND (SELECT count(*) FROM github_pr_sessions c WHERE c.session_id = s.id) = 1
  AND g.repo_full_name ~ '^[^/]+/[^/]+$'
  AND CASE WHEN jsonb_typeof(s.repos) = 'array' THEN jsonb_array_length(s.repos) END = 1
  AND s.repos->0->>'url' ~ '^https://[^/]+/[^/]+/[^/]+$'
  AND lower(regexp_replace(substring(s.repos->0->>'url' from '^https://[^/]+/(.*)$'), '\.git$', ''))
      <> lower(g.repo_full_name)
RETURNING s.repos;

-- name: SetReviewSessionHeadBranch :execrows
-- Technical plan §27.1, §30.4: a pull request's review session opened by a
-- mention that could not read the pull request's head (an issue_comment
-- whose pull request lookup failed) has a spec naming the base repository
-- with no branch, which the review-head rule reads as not the base's own
-- whatever the claim records. A later mention that reads the head in the
-- base gives the spec that head's branch here, so the session is what a
-- first mention that read the head would have opened.
--
-- The GitHub ingress runs it after the mention's claim transaction has
-- committed the record, never under the claim's row lock: every session
-- actor transaction locks its session's row before it writes the claim
-- (the automatic re-review's counters), so taking the session's row under
-- the claim's would invert that order. It needs no other lock: it writes
-- only when the claim still records the head in the base, the session is
-- that claim's only one, and its primary repo is still the url the ingress
-- read, with no branch -- so it never replaces a branch, never acts for a
-- fork's pull request, and running it twice writes once. A live gen keeps
-- the SESSION_CONFIG it booted with; the spec's branch reaches the next one.
-- 0 rows: nothing to repair.
UPDATE sessions s
SET repos = jsonb_set(s.repos, '{0,branch}', to_jsonb(sqlc.arg('branch')::text))
FROM github_pr_sessions g
WHERE s.id = sqlc.arg('session_id')
  AND g.session_id = s.id
  AND g.repo_full_name = sqlc.arg('repo_full_name')
  AND g.pr_number = sqlc.arg('pr_number')
  AND g.head_in_base
  AND (SELECT count(*) FROM github_pr_sessions c WHERE c.session_id = s.id) = 1
  AND jsonb_typeof(s.repos) = 'array'
  AND s.repos->0->>'url' = sqlc.arg('url')::text
  AND coalesce(s.repos->0->>'branch', '') = '';

-- name: SetSessionAddedModelProbe :execrows
-- Marks a session as the one a probe of a model added in Settings runs in
-- (sessions.added_model_probe_id, migrations/000201), in the transaction
-- that creates it (internal/app/modelprobe): the dispatch gate admits its
-- turns on the probed model while the probe runs.
UPDATE sessions SET added_model_probe_id = @added_model_probe_id WHERE id = @id;
