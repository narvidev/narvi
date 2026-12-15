-- Queries backing EventStore (§4.3, §6.1's append-only per-session event
-- log). CreateEvent appends; ListEventsForSession is the cursor-paginated
-- read this same table's own migration comment predicted ("reads
-- (cursor-paginated fetch_history) land with the client WS hub") -- this
-- is that work, backing both the client WS hub's own
-- fetch_history/replay and the REST GET .../events endpoint (one
-- implementation, two callers).

-- name: CreateEvent :one
-- Upsert-on-(session_id, message_id) (§6.1: "receiver dedupes by
-- upsert-on-messageId") -- a resend of an already-seen messageId hits the
-- unique index (migrations/000019_events_message_id.up.sql) and this
-- DO UPDATE (a deliberate, self-referential no-op: type is set back to
-- its own current value) guarantees RETURNING yields exactly one row
-- either way for an existing session, so callers never need a separate
-- "0 rows means duplicate" branch. `(xmax = 0) AS inserted` is the
-- standard Postgres idiom for "was this row just inserted by THIS
-- statement" (xmax is 0 only immediately after a fresh insert, non-zero
-- after any update) -- callers use it to decide whether to (re-)broadcast
-- this event to live subscribers.
--
-- message_id is the wire messageId, with two exceptions. Every frame of a
-- `token` part shares the part's messageId, and a plain first-wins key
-- would keep only the first one. So the session actor stores a part's
-- FIRST frame under the bare messageId, like any other event, and each
-- later distinct frame under messageId + "#" + a hash of its text
-- (sessionactor/tokenframe.go). The first frame keeps the bare key so
-- that a binary predating per-frame keys, which dedupes every frame on
-- it, still finds it. And a `tool_call`, `tool_result` or `step_finish`
-- carries its enclosing assistant message's id, which that message's
-- `step_start` stores first, so each is stored under messageId + "#" +
-- its type + ":" + its callId or stepId (internal/domain/eventkey).
-- Readers never see the storage key -- they read the payload, whose
-- messageId is untouched.
--
-- # Why the session row is locked before the id is drawn
--
-- Every `id > cursor` reader of this table -- ListEventsForSession's own
-- REST/fetch_history pagination, the web client's backfill (web/src/ws/
-- sessionStream.ts, highestId()), MaxEventIDForSession's high-water
-- mark -- relies on one guarantee: within one session, ids are allocated
-- in commit order. events.id is a single global sequence, and nextval
-- runs when the row is formed, not when it commits, so that guarantee
-- only holds if every insert for a session is serialized on something
-- per-session BEFORE nextval runs.
--
-- The session actor already serializes its own writes on the session row
-- (GetSessionActorEpochForUpdate, FOR UPDATE, the first statement of
-- every transact). Writers outside the actor -- httpapi's upload confirm,
-- uploadsweep, ShadowSCMWriteStore.AppendSuppressionEvent -- did not: a
-- plain INSERT reaches the session row only through the foreign-key
-- check, which runs at the end of the statement, after nextval. Such a
-- writer drew id N, then blocked on the actor's lock; the actor's next
-- event drew N+1 and committed first; a reader between the two commits
-- saw N+1, moved its cursor past N, and never saw N.
--
-- session_row takes that per-session lock inside this statement, so it
-- covers every caller -- in a transaction or autocommit, present or
-- future -- without any of them having to remember to. In the plan the
-- CTE is a LockRows node under the CTE Scan whose output projection is
-- where nextval('events_id_seq') is evaluated, so the id is drawn only
-- once the lock is granted. MATERIALIZED states that ordering rather
-- than enabling it: Postgres 17 plans the NOT MATERIALIZED form
-- identically.
--
-- FOR NO KEY UPDATE is the weakest mode that conflicts both with itself
-- (two outside writers serialize) and with the actor's FOR UPDATE, while
-- not conflicting with FOR KEY SHARE, so it never blocks the foreign-key
-- checks of inserts into other tables that reference sessions. FOR KEY
-- SHARE or FOR SHARE here would still wait behind the actor, but would
-- let two outside writers interleave exactly as before. Inside the
-- actor's own transaction it waits for nothing: that transaction already
-- holds FOR UPDATE. The lock is held until the inserting transaction
-- ends, which is exactly the window in which a later id must not become
-- visible first.
--
-- A nonexistent session yields no session_row, so nothing is inserted and
-- RETURNING yields no row: the caller gets pgx.ErrNoRows (previously the
-- foreign-key violation, SQLSTATE 23503). Every caller treats either as a
-- failure; none inspects the error code.
--
-- Two sqlc-driven details: the CTE qualifies sessions.id because sqlc
-- resolves it with the INSERT's target table in scope (a bare `id` is
-- reported ambiguous), and the select list inserts sqlc.arg(session_id)
-- rather than session_row.id -- the same value, gated by FROM
-- session_row either way -- so sqlc numbers session_id $1 and
-- CreateEventParams keeps its field order.
WITH session_row AS MATERIALIZED (
    SELECT sessions.id FROM sessions WHERE sessions.id = sqlc.arg(session_id) FOR NO KEY UPDATE
)
INSERT INTO events (session_id, type, message_id, payload)
SELECT sqlc.arg(session_id), sqlc.arg(type)::text, sqlc.arg(message_id)::text, sqlc.arg(payload)::jsonb
FROM session_row
ON CONFLICT (session_id, message_id) DO UPDATE SET type = events.type
RETURNING *, (xmax = 0) AS inserted;

-- name: GetEventIDByMessageID :one
-- The id of the event session_id stores under message_id, the key
-- CreateEvent dedupes on. The session actor reads it, for an assistant
-- message's id, before storing a `tool_call`, `tool_result` or
-- `step_finish` of that message (sessionactor/toolevent.go): the row under
-- the bare id is the message's `step_start`, the first event of the
-- message, and lying at or below the Processing turn's dispatched_event_id
-- it places the message in an earlier turn. One probe of
-- events_session_id_message_id_idx (migrations/000019), the unique index on
-- exactly these two columns, under a custom plan and a generic one alike.
-- pgx.ErrNoRows means nothing is stored under the key.
SELECT id FROM events
WHERE session_id = sqlc.arg(session_id) AND message_id = sqlc.arg(message_id)::text;

-- name: ListEventsForSession :many
-- afterID = 0 means "from the beginning" -- matches a null fetch_history
-- cursor / a REST ?cursor= default. The monotonic BIGSERIAL id is the
-- natural pagination cursor (events_session_id_id_idx,
-- migrations/000008_events.up.sql's own doc comment).
SELECT * FROM events
WHERE session_id = $1 AND id > $2
ORDER BY id ASC
LIMIT $3;

-- name: ListEventPageExtentForSession :many
-- One page of the log, measured before it is read (technical plan §6.2,
-- §6.3): walks session_id's events after after_id one at a time, oldest
-- first, over events_session_id_id_idx, adding up each event's size, and
-- stops after max_rows events or after the first event past the first that
-- takes the sum past max_bytes -- that event is returned too, so the
-- caller learns the page stopped at its budget. A first event alone over
-- max_bytes does not stop the walk: the page holds it all the same, and
-- the walk goes on to the next event, which then takes the sum past
-- max_bytes, so a page of one oversized event still learns whether more
-- follow. It returns ids and sums only: no payload leaves the database
-- here, and a payload is converted to text, to be measured, only for the
-- events walked -- the page's own, and at most one more -- never for the
-- rest of max_rows. ListEventsForSessionByIDs then reads the events that
-- fit.
--
-- An event's size is an upper bound on what it takes in a page as the
-- control plane writes one (eventWireMap, marshaled, and a comma): the
-- payload's text, plus five bytes for each character encoding/json writes
-- as a six-byte escape and jsonb's text does not ('<', '>', '&', U+2028,
-- U+2029); six bytes for each byte of its type, the most encoding/json
-- writes for one, since a sandbox chooses the type and it may hold any
-- character; and 128 bytes for the id, createdAt and the keys. jsonb's
-- text is never shorter than its compacted form, so a page that fits by
-- this measure fits as written.
--
-- Every lookup starts at the cursor on events_session_id_id_idx and reads
-- one entry, a few buffers however deep the cursor, under a custom plan and
-- a generic one alike, however many events a session the planner expects
-- (TestEventPage_WalkIsPositionedOnTheSessionIndex). pgx caches this
-- statement on each connection, and Postgres may run it on a generic plan
-- from its sixth run on, made without the parameters' values. So each
-- lookup is one row comparison, (session_id, id) > (session_id, cursor),
-- ordered by (session_id, id), the index's own order, under LIMIT 1: the
-- index scan starts at the cursor and stops at the next entry. The session
-- is tested outside the LIMIT, on the row the lookup returns, which ends
-- the walk when the session's events do -- at the cost of one entry of the
-- next session. Each other shape tried read far more:
--   - a plain `id > $2` let a generic plan scan events_pkey from the
--     cursor and filter every other session's events out;
--   - a plain `session_id = $1` in the lookup becomes the index scan's
--     start key in place of the cursor, so each lookup reads the session
--     from its first event, and paging a long session is quadratic -- or
--     the planner scans events_pkey from the table's first id;
--   - ORDER BY id alone is not the index's order: the planner scans
--     events_pkey from the table's first id, and, with no upper bound, the
--     lookup returns another session's event;
--   - a second row comparison in the lookup, (session_id, id) <=
--     (session_id, the largest id), reduces with the first to a range of
--     session_id alone, which, where the planner expects few events a
--     session -- a generic plan on a log of small sessions, or a custom
--     plan for a session that grew after the table was last analyzed -- it
--     reads through events_session_id_message_id_idx from the session's
--     first event, sorting by id and filtering on the cursor.
--
-- The non-recursive term reads its one event in a subquery with LIMIT, and
-- each payload's text is computed once, behind OFFSET 0, so the measure is
-- taken only for the event the index returns. The recursive term's filter
-- on the walk's own columns is applied before the next event is read:
-- nothing is measured once the walk has stopped. Neither session test is
-- moved into its LIMIT subquery, which Postgres never does.
WITH RECURSIVE page (id, n, running) AS (
    (
        SELECT head.id, 1::bigint,
               (octet_length(t.p)
                + 5 * (char_length(t.p) - char_length(translate(t.p, '<>&' || chr(8232) || chr(8233), '')))
                + 6 * octet_length(head.type) + 128)::bigint
        FROM (
            SELECT e.session_id, e.id, e.type, e.payload FROM events e
            WHERE (e.session_id, e.id) > (sqlc.arg(session_id)::uuid, sqlc.arg(after_id)::bigint)
            ORDER BY e.session_id ASC, e.id ASC
            LIMIT 1
        ) head
        CROSS JOIN LATERAL (SELECT head.payload::text AS p OFFSET 0) t
        WHERE head.session_id = sqlc.arg(session_id)::uuid
    )
    UNION ALL
    (
        SELECT nxt.id, page.n + 1,
               page.running
               + (octet_length(t.p)
                  + 5 * (char_length(t.p) - char_length(translate(t.p, '<>&' || chr(8232) || chr(8233), '')))
                  + 6 * octet_length(nxt.type) + 128)::bigint
        FROM page
        CROSS JOIN LATERAL (
            SELECT e.session_id, e.id, e.type, e.payload FROM events e
            WHERE (e.session_id, e.id) > (sqlc.arg(session_id)::uuid, page.id)
            ORDER BY e.session_id ASC, e.id ASC
            LIMIT 1
        ) nxt
        CROSS JOIN LATERAL (SELECT nxt.payload::text AS p OFFSET 0) t
        WHERE page.n < sqlc.arg(max_rows)::bigint AND (page.running <= sqlc.arg(max_bytes)::bigint OR page.n = 1)
          AND nxt.session_id = sqlc.arg(session_id)::uuid
    )
)
SELECT id, n, running FROM page ORDER BY id ASC;

-- name: ListEventsForSessionByIDs :many
-- The events of one page ListEventPageExtentForSession measured, read by
-- their ids, oldest first: a lookup of events_pkey by each, so the read is
-- the page's own events and no other under any plan. session_id guards
-- that the ids are the session's, and is tested outside an OFFSET 0 the
-- planner does not see through: beside id = ANY, a custom plan for a
-- session that grew after the table was last analyzed read the session's
-- every event by session_id and filtered on the ids
-- (TestEventPage_WalkIsPositionedOnTheSessionIndex). It replaces a range
-- read through the page's last id, whose generic plan was a range of
-- events_pkey that read every other session's events in it.
SELECT * FROM (
    SELECT * FROM events WHERE id = ANY(sqlc.arg(ids)::bigint[]) OFFSET 0
) page
WHERE session_id = sqlc.arg(session_id)
ORDER BY id ASC;

-- name: ListRecentEventsForSession :many
-- The mirror-image pagination direction from ListEventsForSession's own
-- oldest-first cursor page: returns up to $2 of session_id's own MOST
-- RECENT events, newest id first -- for a caller that needs only the TAIL
-- of a possibly-long event log, without scanning forward from the very
-- beginning of a session's entire history. Same events_session_id_id_idx
-- index (migrations/000008_events.up.sql) serves this DESC scan equally
-- well. No reader of a turn's text uses it any more: each reads its turn's
-- own window of `token` frames (ListTokenFramesInWindow,
-- sessionactor.ReadWindowFinal), since a later turn's tool calls, results
-- and step ends, about four rows a step, pushed an earlier turn's text out
-- of a tail of every type, whose read also carried every tool payload in
-- it.
SELECT * FROM events
WHERE session_id = $1
ORDER BY id DESC
LIMIT $2;

-- name: GetLatestTokenFrameForPart :one
-- The newest stored frame (highest id) of one streamed text part, plus the
-- id and text of the part's FIRST stored frame, found by the payload's own
-- messageId (the part id) rather than by the storage key, which carries a
-- per-frame suffix on every frame but the first (CreateEvent above). The
-- session actor reads them before storing a `token` frame
-- (sessionactor/tokenframe.go): first_id places the part in a turn's
-- window -- a part first stored at or below the Processing turn's
-- dispatched_event_id belongs to an earlier turn, and a late frame of it
-- adds no row -- and text and first_text let it add no row for a frame
-- that is a stored one again or an older one replayed late. first_text is
-- needed because the first frame is stored under the bare part id, which
-- a resend of it, keyed like any later frame, no longer matches.
--
-- events_token_part_idx (migrations/000144_events_token_part_idx.up.sql)
-- serves both halves, the newest frame as a backward scan and the first
-- one as a forward one: the literal type = 'token' matches that partial
-- index's predicate, and the expression must stay byte-for-byte
-- payload->>'messageId' for the index to apply.
-- TestEventStore_StoredTokenPart_UsesPartIndex EXPLAINs the SQL this store
-- actually sends, so a drift here fails there. The first frame always
-- exists when the newest does -- the newest is itself a frame of the part
-- -- so the join never drops a row. pgx.ErrNoRows means no frame of this
-- part is stored yet.
--
-- cut and first_cut are the two frames' `cut` properties, raw (JSON null
-- when a frame carries none): a frame the sandbox-agent cut on its way to
-- the control plane records it there (§6.1), and the session actor adds no
-- row for a cut frame that yields to the stored whole text it was taken
-- from (internal/domain/framecut). They read the payload already fetched,
-- so the index still serves both halves.
SELECT latest.id, COALESCE(latest.payload->>'text', '')::text AS text,
    first_frame.id AS first_id,
    COALESCE(first_frame.payload->>'text', '')::text AS first_text,
    COALESCE(latest.payload->'cut', 'null'::jsonb)::jsonb AS cut,
    COALESCE(first_frame.payload->'cut', 'null'::jsonb)::jsonb AS first_cut
FROM events AS latest
CROSS JOIN LATERAL (
    SELECT part_frame.id, part_frame.payload
    FROM events AS part_frame
    WHERE part_frame.session_id = sqlc.arg(session_id)
      AND part_frame.type = 'token'
      AND part_frame.payload->>'messageId' = sqlc.arg(part_id)::text
    ORDER BY part_frame.id ASC
    LIMIT 1
) AS first_frame
WHERE latest.session_id = sqlc.arg(session_id)
  AND latest.type = 'token'
  AND latest.payload->>'messageId' = sqlc.arg(part_id)::text
ORDER BY latest.id DESC
LIMIT 1;

-- name: ListTokenFramesInWindow :many
-- The `token` frames of one turn's window of session_id's log, newest id
-- first: id above lower_id (the turn's dispatched_event_id, exclusive) and,
-- when upper_id is not NULL, at or below it (the next dispatched turn's
-- dispatched_event_id, inclusive -- the bounds plan.FinalText applies,
-- sessionactor.TurnContentBounds). The decision inbox reads each awaiting
-- plan's final text through it, to report a cut plan (technical plan §16,
-- §6.1), and so does every other reader of a turn's text
-- (sessionactor.ReadWindowFinal: the approval and its snapshot, the plan
-- views' fallback, the session result's summary, the plan notices). It
-- returns only the window's token rows, capped by row_limit, newest first,
-- like every other bounded read of the log.
--
-- What it reads is the window and nothing else: the range of
-- events_token_window_idx (migrations/*_events_token_window_idx.up.sql)
-- from the window's upper bound down to its lower one -- under a generic
-- plan a backward index scan, under a custom plan that scan or a bitmap
-- scan of the same range whose rows, the window's frames alone, it then
-- sorts. Either reads a few index pages and the heap pages of the window's
-- own frames and removes no row by a filter, however much text the session
-- holds on either side of the window and however many events other
-- sessions logged inside it: at most 45 buffers for a window of 40 frames
-- across the plan test's matrix (TestEventStore_ListTokenFramesInWindow_
-- ReadsTheTurnsWindow), where this read's text before that index took up
-- to 3,225. Four things in the text keep it there. The bounds are on
-- id + 0, the expression that index holds, which neither events_pkey nor
-- events_session_id_id_idx can serve, so no plan reads the window's id
-- range across every session, or the session's whole log, instead. The
-- order is on the same expression, so a plan can read the index backward
-- and stop at row_limit: on a window of more frames than that, the generic
-- plan does, where an order on plain id makes a plan sort the whole window
-- first (TestEventStore_ListTokenFramesInWindow_GenericPlanStopsAtTheCap);
-- a custom plan, which knows the window's size, may still read the whole
-- window as a bitmap scan and sort it, a cost bounded by the window. The
-- upper bound is a range even when upper_id is NULL (the largest bigint
-- stands in), so a generic plan seeks on it rather than testing it on
-- every frame above the window. And type = 'token' is the index's
-- predicate, byte for byte, so the planner proves the partial index under
-- a generic plan too.
SELECT * FROM events
WHERE session_id = sqlc.arg(session_id)
  AND type = 'token'
  AND id + 0 > sqlc.arg(lower_id)::bigint
  AND id + 0 <= COALESCE(sqlc.narg(upper_id)::bigint, 9223372036854775807)
ORDER BY id + 0 DESC
LIMIT sqlc.arg(row_limit)::int;

-- (§26.4/§7.1's own post-hoc sub-task corroboration): the two
-- queries below are this codebase's FIRST use of a payload->>'gen' JSONB
-- extraction filter -- checked against the rest of this file and every
-- other file in this directory before writing these, since there is no
-- existing precedent for filtering events by a field INSIDE payload
-- rather than by one of the table's own real columns (session_id, type,
-- id). Every sandbox-ws wire event, sub_task_start and sub_task_finish
-- included, carries its own "gen" field in the common envelope
-- (contracts/sandbox-ws/v1/events.schema.json) -- the SAME sandbox
-- generation the emitting sandbox process was live at when it produced
-- the event, distinct from the events TABLE's own session-scoped id
-- column, which has no gen concept of its own at all.
--
-- # gen alone is NOT sufficient -- see the dispatched_event_id bound below
--
-- An earlier version of these two queries (this same Step, before an
-- adversarial review of the PR caught this) scoped strictly to
-- (session_id, type, gen) on the theory that gen alone uniquely identifies
-- a turn's own dispatch. It does not: turns.dispatched_sandbox_gen
-- (migrations/000026_turn_dispatch_gen.up.sql) reuses sandboxes.gen, the
-- fencing idiom bumped ONLY on a fresh spawn/restore/resume
-- (internal/app/sessionactor's own planFreshSpawn/planRestore/planResume,
-- `gen = gen + 1`) -- NEVER on an ordinary dispatch to an already-live
-- (Ready/Suspect) sandbox. tryPlanDispatch (dispatch.go), the path used
-- whenever a Pending turn is dispatched to a sandbox that is already up,
-- stamps dispatched_sandbox_gen := sandboxRow.Gen VERBATIM, with no bump.
-- So a session whose sandbox stays alive across multiple review turns --
-- the ORDINARY case §24's automatic re-review on new commits describes,
-- not a rare corner case -- dispatches every one of those turns at the
-- SAME gen. Scoping by gen alone therefore lets an EARLIER turn's own
-- real, genuinely-completed counter-review trace spuriously corroborate a
-- LATER turn's self-report, simply because both turns happened to run on
-- the same still-live sandbox incarnation: exactly the unverified-self-
-- report bypass this whole Step exists to close, reopened.
--
-- The fix: an ADDITIONAL `id > sqlc.arg('dispatched_event_id')` lower
-- bound, using the turn-being-verdicted's own turns.dispatched_event_id
-- (migrations/000089_turns_dispatched_event_id.up.sql): the events-log
-- high-water mark, MAX(events.id) for this session, stamped in the same
-- transaction as the dispatch itself. turns_one_processing_per_session's
-- own unique partial index (migrations/000005_turns.up.sql) guarantees
-- turns execute strictly sequentially per session, so every event
-- genuinely belonging to THIS turn has an id above this turn's own
-- watermark, and every event belonging to an EARLIER turn on the same
-- session was inserted before this turn was ever dispatched -- excluded by
-- this bound regardless of whether gen happens to match.
--
-- This bound was originally written as `created_at >= dispatched_at`, and
-- that version was NOT sound: it compared events.created_at (stamped by
-- the POSTGRES server's own now(), migrations/000008_events.up.sql)
-- against turns.dispatched_at (a Go time.Time supplied by the APPLICATION
-- process, on a different host in any real deployment). Two clocks, agreeing
-- only to whatever precision NTP happens to hold -- and asymmetric in their
-- failure: an app clock running BEHIND the database widens the window and
-- readmits an earlier turn's trace, eroding exactly the cross-turn guard
-- this bound exists to provide. events.id is a BIGSERIAL assigned by the
-- one database (migrations/000008_events.up.sql), so this comparison now
-- has no clock in it at all. See that migration's own doc comment for why
-- turns.dispatched_at is deliberately left in place and untouched (it has
-- a genuine same-clock consumer in turn.EvaluateTurnDeadline).
--
-- Neither condition alone is enough; both stay, because each closes a
-- DIFFERENT, independent gap:
--   - gen alone: as above, cannot distinguish two turns dispatched to the
--     SAME live sandbox incarnation (no gen bump between them).
--   - dispatched_event_id alone: cannot distinguish a genuinely different,
--     now-dead sandbox INCARNATION's stale, late-arriving event from a
--     current one -- a sub_task_finish sent by an old sandbox process
--     right before it died can be delivered late over the network and land
--     in Postgres (and so receive an id) AFTER a LATER turn's own
--     watermark, even though it carries the OLD gen in its own payload.
--     The gen filter is what excludes that stale cross-incarnation row;
--     the id bound alone would not.
-- Together: gen excludes cross-INCARNATION contamination (a different,
-- dead sandbox process); dispatched_event_id excludes cross-TURN-same-
-- incarnation contamination (an earlier turn dispatched to the SAME
-- still-live sandbox). The `::int` cast on gen is safe here specifically
-- because "gen" is schema-typed as a JSON integer on every event this
-- filters (never a string, unlike some other payload fields elsewhere in
-- this schema) -- a malformed/absent "gen" on some hypothetical future
-- producer would fail the cast (or NULL-compare against the arg, matching
-- nothing) rather than silently matching every gen, so this filter fails
-- toward "matches nothing", never toward "over-matches" -- the same
-- fail-conservative direction this codebase's own closed-enum defaults
-- already commit to elsewhere (review/doc.go's "fail-conservative policy
-- for every closed enum" section). The caller (readSubTaskTrace,
-- internal/adapters/inbound/httpapi/reviewverdict.go) applies the
-- identical fail-conservative treatment when dispatched_event_id itself is
-- NULL (should be unreachable -- a turn being verdicted is by definition
-- already dispatched -- but never assumed).
--
-- # The upper bound (§26.6's amendment)
--
-- The lower bound alone assumes an earlier turn is over once a later one
-- is dispatched. It is not always: a turn that exceeds TurnDeadline is
-- marked failed without its agent being stopped, the next turn goes to
-- the same sandbox at the same gen, and the first turn's late verdict is
-- still resolved by its own message id. Its trace, bounded below only,
-- then holds the later turn's sub-tasks too -- and every review runs a
-- first fact-check, which would read as the earlier turn's second run
-- over its counter-review's additions. So the read is also bounded above,
-- by next_dispatched_event_id: the watermark of the next turn dispatched
-- on the session (GetNextTurnDispatchedEventID, queries/turns.sql), NULL
-- when there is none. Every event of that later turn has an id above its
-- watermark, so `id <= next_dispatched_event_id` excludes all of them.
-- Work the earlier turn did after the later one was dispatched is
-- excluded too, deliberately unread, so the caller marks such a read cut
-- (SubTaskTrace.CutAtNextTurn), and its additions resolve to "could not
-- be confirmed" (unconfirmed) whatever the window holds: a second run
-- missing from it may lie past the cut, and one found in it may have been
-- followed, past the cut, by another counter-reviewer pass. The
-- LATER turn's read keeps the lower bound alone, and an earlier turn that
-- may still be running at its gen makes it unreadable instead
-- (ExistsEarlierTurnLeftRunning, queries/turns.sql).

-- name: ListSubTaskStartEventsForTurn :many
SELECT * FROM events
WHERE session_id = $1
  AND type = 'sub_task_start'
  AND (payload->>'gen')::int = sqlc.arg('gen')::int
  AND id > sqlc.arg('dispatched_event_id')::bigint
  AND (sqlc.narg('next_dispatched_event_id')::bigint IS NULL OR id <= sqlc.narg('next_dispatched_event_id')::bigint)
ORDER BY id ASC;

-- name: ListSubTaskFinishEventsForTurn :many
SELECT * FROM events
WHERE session_id = $1
  AND type = 'sub_task_finish'
  AND (payload->>'gen')::int = sqlc.arg('gen')::int
  AND id > sqlc.arg('dispatched_event_id')::bigint
  AND (sqlc.narg('next_dispatched_event_id')::bigint IS NULL OR id <= sqlc.narg('next_dispatched_event_id')::bigint)
ORDER BY id ASC;

-- name: GetSandboxStatusAge :one
-- The session's latest sandbox_status event (sessionactor's
-- SandboxStatusEventType, appended in the transaction of every write that
-- changes the sandbox's status or gen): whether it reports the gen and
-- status the caller holds, and how many whole seconds ago it was stored,
-- on the database's clock -- so how long the sandbox has been in that
-- status. The session actor reads it when a turn is held behind a
-- snapshot, to log how long the sandbox has been snapshotting. The
-- payload is compared as text, never cast, so no payload can fail the
-- read and the transaction it runs in. events_session_id_id_idx serves it
-- from the newest event backwards, so it reads only the events stored
-- since the sandbox last changed status or gen. pgx.ErrNoRows when the
-- session has none.
SELECT ((payload->'sandbox'->>'gen') IS NOT DISTINCT FROM sqlc.arg(gen)::text
        AND (payload->'sandbox'->>'status') IS NOT DISTINCT FROM sqlc.arg(status)::text)::boolean AS reports_it,
       FLOOR(EXTRACT(EPOCH FROM (now() - created_at)))::bigint AS age_seconds
FROM events
WHERE session_id = sqlc.arg(session_id) AND type = 'sandbox_status'
ORDER BY id DESC
LIMIT 1;

-- name: MaxEventIDForSession :one
-- The events-log high-water mark for one session, stamped into
-- turns.dispatched_event_id at dispatch (tryPlanDispatch/tryPlanReenqueue,
-- internal/app/sessionactor/dispatch.go) and used as the lower bound of
-- the two corroboration queries above. COALESCE to 0 so a session with no
-- events yet yields a real watermark rather than NULL -- 0 is below every
-- BIGSERIAL id (which starts at 1), so a turn dispatched before any event
-- exists correctly admits every event that follows it.
--
-- A high-water mark is only sound because, within one session, ids are
-- allocated in commit order: every insert takes the session row lock
-- before drawing its id and holds it until its transaction ends
-- (CreateEvent above). So every event of this session that this read
-- cannot see yet -- in flight or still to come -- gets an id above every
-- id it can see, and `id > watermark` misses none of them. The id is
-- drawn at insert, not at commit; it is the per-session lock, not the
-- sequence, that makes id order commit order.
SELECT COALESCE(MAX(id), 0)::bigint AS max_event_id FROM events WHERE session_id = $1;

-- name: GetBootP95InWindow :one
-- §12.2 item 6's own "Boot p95" KPI tile. Reads the SAME
-- best-effort "boot_timing" sandbox-ws event (§33.3, contracts/sandbox-ws/
-- v1/events.schema.json's own BootTiming def) internal/app/sessionactor's
-- own recordBootTiming (boottiming.go) already relays into the
-- sandbox_agent_boot_duration_seconds OTel histogram -- this is a
-- DIFFERENT consumer of the identical already-persisted fact (every
-- recognized event type is persisted verbatim, unconditionally,
-- appendRawEvent's own "persist ALWAYS" contract), not a second
-- measurement.
--
-- metric = 'boot_duration' selects the ONE of the four boot_timing
-- metrics that measures a whole boot-to-ready sequence (the other three
-- -- hook_rerun/git_fetch/git_checkout -- are sub-phases, not what "Boot
-- p95" names). failed IS NULL OR failed = 'false' excludes a boot attempt
-- that measured a duration but did not actually succeed -- "p95 boot
-- latency" answers "how long does a boot normally take", which a failed
-- attempt's own elapsed time (however long the sandbox spent failing to
-- boot) does not honestly represent; a failed-boot rate is a separate,
-- NOT-yet-built concern this tile does not conflate itself with.
--
-- p95_seconds is percentile_cont(0.95) over every admitted sample's own
-- (payload->>'seconds')::float8, COALESCEd to 0 rather than left NULL --
-- mirrors GetPlatformCostSummaryInWindow's own identical
-- median_cost_usd_per_session treatment (queries/turns.sql) and for the
-- same reason: the caller gates on sample_size alone and must never read
-- this column when the gate fails, so collapsing NULL to a real,
-- always-scannable 0::float8 here avoids depending on sqlc's own
-- nullability inference for an aggregate expression (which does not
-- reliably mark this NULLable) and the runtime "cannot scan NULL into
-- *float64" it would otherwise risk for the empty/too-few-samples case.
-- sample_size is additionally the input to a SECOND gate the caller
-- applies on top of "zero samples" -- a real but small sample count
-- (fewer than platformanalytics.MinBootP95Samples) still renders "too
-- few samples", because a percentile computed over a handful of points
-- is not a percentile anyone should trust, even though Postgres will
-- always compute SOME number for it.
--
-- Bounded by events_boot_timing_created_at_idx (migrations/
-- 000125_platform_analytics_indexes.up.sql).
SELECT
    COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY (payload->>'seconds')::float8), 0)::float8 AS p95_seconds,
    COUNT(*)::bigint AS sample_size
FROM events
WHERE type = 'boot_timing'
  AND payload->>'metric' = 'boot_duration'
  AND created_at >= $1
  AND (payload->>'failed' IS NULL OR payload->>'failed' = 'false');

-- name: ListProbeTurnEvents :many
-- The tool calls, tool results and turn ends of one session's events
-- after after_id and, when upto_id is set, at or below it, oldest first:
-- one probe turn's window, from its dispatch watermark
-- (turns.dispatched_event_id) to the next turn's
-- (GetNextTurnDispatchedEventID). A probe's verdict reads them
-- (internal/app/modelprobe), never their text.
SELECT id, type, payload FROM events
WHERE session_id = @session_id
  AND type IN ('tool_call', 'tool_result', 'execution_complete')
  AND id > @after_id::bigint
  AND (sqlc.narg('upto_id')::bigint IS NULL OR id <= sqlc.narg('upto_id')::bigint)
ORDER BY id ASC;
