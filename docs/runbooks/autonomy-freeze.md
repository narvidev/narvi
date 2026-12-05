# The autonomy freeze

An operator control, not a failure mode: no alert backs it. The freeze
(`docs/TECHNICAL_PLAN.md` §40.2) stops every action that starts without a
person asking for it right then, platform-wide, at once -- the control to
reach for during an incident instead of turning off auto-merge repository by
repository and pausing automations one by one. It never stops a person, and
it never severs a turn already running.

It is one row, `platform_settings` (id = 1): `autonomy_frozen`, and the
when, who and why of the freeze in force. Every site reads it on every
action, with no cache, so a freeze takes effect on each site's next read on
every replica, with no restart.

## What holds while frozen

| Site (`site` label) | What does not happen | Where the held action waits |
|---|---|---|
| `auto_merge` | the auto-merge worker merges nothing, reads nothing from GitHub, confirms nothing | the auto-approved verdict, listed again on the next tick |
| `sentinel_fix_merge` | an allowed sentinel-fix merge gate does not merge | the fix pull request stays open as an ordinary review item; its audit row says `"skipped": "frozen"`. The gate runs once per close event, so it is not re-run after the freeze lifts |
| `sentinel_auto_fix_spawn` | no fix branch, no fix session | its outbox row: pending, attempt not counted, due again every minute (a row born in shadow is not held: see below) |
| `description_autofix` | no rewrite of a pull request's description | its outbox row: pending, attempt not counted, due again every minute (a row born in shadow is not held: see below) |
| `auto_re_review` | no automatic review turn, no budget spent, no GitHub read | the debounce timer, re-armed every minute, with the pushed head kept as its target |
| `automation_cron` | a matched schedule is not fired or claimed | nothing: see "After the freeze lifts" |
| `automation_fan_out` | an invocation starts no run and no session; no failed run, no strike, no auto-pause | the invocation, pending and unclaimed |
| `artifact_reminder` | a review that completed without posting its verdict gets no follow-up turn asking for it (technical plan §36.2): it is failed at once for the missing verdict, its check not assessed, as when the follow-up misses | nothing: the decision is made in the turn's own terminal transaction, never held |
| `workflow_advance` | a workflow run does not advance to its next step on its own: no next attempt, no turn, no session-guard check, no notice. The attempt that just ended is finished as always, its outcome stored. Completing or escalating a run is not held -- a circuit-breaker escalation included, which escalates at once and sends its one notice | a `workflow_advance_holds` row, the run still `running` with no live attempt; the session's status reads `scheduled`, never settled |

An event-triggered automation (GitHub, the issue tracker, the generic
webhook) still records its invocation while frozen -- the webhook still
answers 202 -- and the invocation waits at fan-out.

**Pausing an automation defers its backlog; it does not discard it.** A
paused automation's invocations are not fanned out while it stays paused,
frozen or not, but pausing and resuming touch no invocation: when the
automation is resumed, every invocation it recorded meanwhile -- the ones
held through the freeze included -- fans out, five per tick per replica,
each starting its runs and sessions on today's code. Nothing in the product
discards them yet: keep a runaway automation paused until it can be
resumed safely. A supported way to discard an automation's held invocations
is not built: it remains a follow-up of the freeze's admin action, which
sets and lifts the freeze only, and is planned as Step 232
(`docs/IMPLEMENTATION_PLAN.md`).

An outbox row of the two held kinds that was born in shadow (its
`suppressed_in_shadow` stamp set at enqueue, `docs/TECHNICAL_PLAN.md` §30.8)
is not held: it can only ever be recorded in the suppression ledger, so its
delivery starts nothing. It resolves into the ledger as usual while frozen,
and a person's shadow-to-live Activate, which waits for every such row to
settle, is never kept waiting by the freeze.

## What does not hold

- **A person's command**: a prompt (web, MCP, chat, the issue tracker, a
  code-host mention), a plan approval, the decision inbox's Merge click, the
  label and button re-trigger, a workflow step decision, a stop, a resume.
- **A person's owed review request**: a request that met a moved pull
  request is re-run for its requester (§24.9), frozen or not.
- **A turn already enqueued**, whoever asked for it: holding it would also
  hold every person's prompt queued behind it.
- **A turn already running.** Nothing is sent to its sandbox; it ends on its
  own, or at its deadline (§32.8).
- **Notifications about work already done**, and every other outbox kind.
- **A release's composition review**, the second half of a review a person
  asked for.
- **Infrastructure**: the reconciler, image builds, digests, sweeps, token
  refresh, sandbox rotation, idle stop.
- **A person's decision on a workflow step** awaiting one: an approval or a
  revision dispatches the next attempt, frozen or not. A person's own turn
  on a session whose run holds its advance runs too, untracked by the run.

A person's stop still reaches a held workflow advance: the stop request drops
it and cancels its run in the request's own transaction, so it is never
applied, even when the session is resumed a moment later.

## Confirm

```json narvi-metrics
{"metrics": ["autonomy_freeze_skip_total"]}
```

- `autonomy_freeze_skip_total{site, reason}` counts every action a site
  skipped. `reason` is `frozen`, or `freeze_unreadable` when the freeze
  could not be read: a read that fails is a skip, never a pass, so a
  database problem holds automatic actions rather than letting them run.
- Each pump logs one Info line per tick with how many actions it held,
  with `outcome=skipped`. The workflow engine logs each advance it holds,
  with `outcome=skipped`.
- A held outbox row's `last_error` reads
  `skipped (frozen): the autonomy freeze holds this delivery; attempt not
  counted`, and its `attempts` does not move: that is what tells it from a
  failed delivery.
- The workflow advances held: `SELECT workflow_run_id, step_run_id,
  session_id, held_at FROM workflow_advance_holds ORDER BY held_at;`
- To read the freeze in force, on the control plane's database:
  `SELECT autonomy_frozen, autonomy_frozen_at, autonomy_frozen_by,
  autonomy_freeze_reason FROM platform_settings WHERE id = 1;` -- a missing
  row reads as not frozen.

## Setting and lifting it

An administrator sets and lifts the freeze; every signed-in role can see it.

- **Settings → General → Autonomy freeze.** The card shows the freeze in
  force to every role. An administrator sees **Freeze autonomy**, with a
  required reason, while autonomy runs, and **Unfreeze** while it is
  frozen.
- **The routes behind it**, for a script or an incident tool:
  `POST /api/autonomy/freeze` with `{"reason": "..."}` and
  `POST /api/autonomy/unfreeze` (no body), both admin only
  (`manage_autonomy_freeze`); `GET /api/autonomy` reads the freeze for any
  signed-in role. The reason is required, 1 to 500 characters (`400`
  otherwise). Freezing while frozen answers `409` and keeps the first
  freeze's who, when and why; unfreezing when nothing is frozen answers
  `409` too.

Each change is audited in its own transaction -- `autonomy.frozen` with
the reason, `autonomy.unfrozen` naming the freeze it lifted (when, by whom,
why) and how long it held, the administrator as actor, resource
`platform`/`autonomy` -- so a freeze is never set or lifted without its
audit row. The history is the audit log (Settings → Members, "Audit log").

While frozen, every role's decision inbox shows a banner naming when, by
whom and why. A `ready_to_merge` row in a repository with auto-merge armed
is marked held -- the automatic merge waits; a person's Merge click still
merges it -- and the workflow runs whose next step is held are listed under
the banner, to whoever may decide their steps.

Do not write `platform_settings` by hand: the admin action is the one
supported writer, and a hand write leaves no audit row. The one exception is
lifting a freeze after a rollback to a release without the admin action:
see "Rolling back past the admin action" below.

## The tail

An action whose last read of the freeze came before the freeze committed
finishes, the way a running turn does. Each is bounded:

- auto-merge: a merge whose read right before the merge preceded the freeze,
  one per candidate, within `GitHubMergePRTimeout`;
- the outbox: a delivery already started, within `OutboxDeliveryTimeout`;
- the automatic re-review: an insert whose read preceded the freeze, one
  turn per session, which then dispatches;
- cron: a claim whose read preceded the freeze -- one pending invocation,
  then held at fan-out;
- fan-out: an invocation whose read preceded the freeze, one per replica;
- the workflow engine: an advance whose read, in the transaction ending its
  step's turn, preceded the freeze, one turn per run, which then dispatches;
- a turn enqueued automatically before the freeze dispatches.

## After the freeze lifts

Every held candidate is still a candidate:

- auto-merge and fan-out: on the next tick, within a minute. Held
  invocations fan out in the order they were created.
- the outbox and the automatic re-review: within a minute and five seconds
  (`AutonomyFreezeRecheckInterval` plus the pump's interval). The
  re-review reviews the head pushed last. A held description rewrite
  reads its repository's toggle when it is delivered, and so does a held
  sentinel auto-fix on a release with the delivery-time toggle read (this
  one; an older release spawns it whatever the toggle says -- see "Rolling
  back past the delivery-time toggle read"): one whose toggle was turned
  off meanwhile is skipped for good, and turning the toggle back on does
  not revive it.
- workflow advances: within a minute (`AutonomyFreezeRecheckInterval`, the
  releaser's tick; a replica that starts releases at once), oldest first,
  each exactly once -- every held advance in that one tick, however many a
  long freeze held: the releaser reads them a page of fifty at a time, each
  page after the last row of the one before, each release one short
  transaction. It reads the freeze again in each advance's own transaction,
  under the session's lock, deletes the hold and applies the stored outcome
  as the turn's end would have: the session guard admits the next attempt or
  escalates the run, as for any advance, and the next attempt's turn is told
  the finished step's stored summary and is dispatched like any queued turn.
  A run a person stopped meanwhile is cancelled instead.
- cron: an occurrence the freeze held fires once, on the first tick after
  the freeze lifts, if that tick comes less than ten minutes
  (`AutomationCronCatchUpWindow`) after the occurrence; otherwise it waits
  for its next occurrence. The rule behind it: each tick fires an automation
  at most once, when its schedule matches a minute after the later of its
  last fire and ten minutes before the tick, up to the tick's own minute --
  for an automation that has never fired, after the later of the minute
  before it was created and ten minutes before the tick, so its first
  occurrence is caught up like any other and nothing from before it existed
  fires. A freeze never builds up a burst. "Once" holds however many
  replicas run the pump: a fire is claimed by a compare-and-swap on the
  last fire the tick read, so when two replicas' ticks both see the
  occurrence, the second claim finds the row claimed since and creates
  nothing.

Three existing bounds still apply. An auto-merge candidate older than
`AutoMergeCandidateLookback` (seven days) ages out of the candidate list, as
it would on any idle week, and stays mergeable by a person in the decision
inbox. The cron catch-up window above. And the sentinel-fix merge gate,
evaluated once per close event of the origin pull request.

## The outbox while frozen

A held outbox row is due again every minute and held again, for as long as
the freeze lasts, and more are enqueued while reviews keep running. So while
frozen -- or while the freeze cannot be read -- each pump tick claims the two
held kinds in a lane of their own, beside the batch of every other kind:
however many rows the freeze holds, a notification is never kept waiting
behind them, and each held row is still claimed, held and counted. Each
lane reads only the due pending rows of its own kinds, through
`outbox_pending_kind_due_idx`, never the rows the outbox has delivered.

A held row's age grows with the freeze. While frozen, `outbox_lag_seconds`
leaves the held kinds out, so a long freeze does not read as a stuck outbox
(`OutboxLagHigh`, [outbox-delivery.md](outbox-delivery.md)); a delivering row
that is due is always claimed in its own lane, so the gauge still reads its
age. `outbox_due_backlog_count` counts every pending row, the held ones
included.

## Rolling back

A rollback crosses every boundary between this release and its target:
read each subsection below that the target is older than, newest first.

### Rolling back past the delivery-time toggle read

A release before the sentinel auto-fix's delivery-time toggle read
(`docs/TECHNICAL_PLAN.md` §17.2) -- the release just before this one
included, which has the freeze, the Settings card and the routes -- delivers a
sentinel auto-fix whatever `sentinel_autofix_enabled` says by then: a held
or retried fix creates its branch and its fix session even when its
repository turned the auto-fix off after it was enqueued. On this release
such a fix is skipped for good instead: no new fix branch, no fix session,
its claim released, and an audit row `sentinel_fix.spawn_skipped`. That row
names the fix branch, which exists only if an earlier, failed attempt of the
same delivery created it; nothing deletes it.

So before rolling back past it, let this release skip the fixes whose
repository has the toggle off:

1. Turn the toggle off for every repository whose pending fixes must not
   spawn.
2. A held fix is not delivered while autonomy is frozen, so it is not
   skipped either: unfreeze here (Settings → General → Unfreeze, or
   `POST /api/autonomy/unfreeze`) once the rest of the held work may move --
   "Rolling back past the admin action" lists what an unfreeze releases.
3. Wait until this query, on the control plane's database, returns no row.
   This release skips each fix within about a minute of the unfreeze, or
   once its retry back-off ends (`OutboxBackoffMax`, five minutes):

   ```sql
   SELECT o.id, o.payload->>'repoFullName' AS repo, o.attempts, o.last_error
   FROM outbox o
   LEFT JOIN repo_settings r ON r.repo_full_name = o.payload->>'repoFullName'
   WHERE o.kind = 'sentinel_auto_fix' AND o.status = 'pending'
     AND NOT COALESCE(r.sentinel_autofix_enabled, false);
   ```

Only then roll back: a fix still pending when the older release takes over
is delivered there, whatever the toggle says.

If the freeze must stay in force across the rollback instead, the held fixes
stay held on the older release, and lifting the freeze there spawns every
one of them, whatever the toggles say. The release just before this one
still refuses a fix whose origin pull request's review session a person
stopped, for as long as the stop stands -- a person's mention, review label,
Re-review click or prompt on that pull request resumes the session, and the
fix spawns -- though its fix branch may still be created, unused. Keep the
freeze there until the held fixes may spawn.

### Rolling back past the admin action

The release before the admin action (the Settings card and
`/api/autonomy`) still reads the freeze at every site, the workflow advance
included, but has no way to show it or lift it: no route, no card, no
banner. Rolling back to it changes nothing in `platform_settings`, so **a
freeze in force stays in force**, and every automatic action stays held. It
is older than the delivery-time toggle read too: follow that subsection
first.

Unfreezing is not the same as turning automatic actions off. **Held
workflow advances start again within about a minute of an unfreeze,
whatever the per-repository toggles say:** no toggle governs a workflow
run. The releaser applies each held advance on its next tick and the run's
next attempt starts. Auto-merge, the description rewrite and the automatic
re-review read their toggles again, and a paused automation neither fires
nor fans out. So choose by what the incident needs:

- **To keep everything automatic held across the rollback, keep the
  freeze.** Roll back while frozen: the older release honours it. Once the
  incident allows, lift it there with the statement below. Every held
  sentinel auto-fix then spawns, whatever the toggles say.
- **Otherwise, unfreeze before rolling back**, once everything is ready.
  First turn off the toggles and pause the automations the incident needs
  off. Then stop every session whose held workflow advances must not move.
  A person's stop drops the session's held workflow advances and cancels
  their runs, so they are never applied, even when the session is resumed a
  moment later. Then unfreeze: Settings → General → Unfreeze, or
  `POST /api/autonomy/unfreeze`. Its `autonomy.unfrozen` audit row records
  what was lifted. Last, wait for the query in "Rolling back past the
  delivery-time toggle read" to return no row before rolling back.

If a rollback already happened with the freeze on, the older release has one
way to lift it: this statement, on the control plane's database. It is the
one supported hand write of `platform_settings`, and it keeps the row's
CHECK (all four freeze columns cleared together):

```sql
SELECT autonomy_frozen_at, autonomy_frozen_by, autonomy_freeze_reason
FROM platform_settings WHERE id = 1;

UPDATE platform_settings
SET autonomy_frozen = false, autonomy_frozen_at = NULL, autonomy_frozen_by = NULL,
    autonomy_freeze_reason = NULL, updated_at = now()
WHERE id = 1 AND autonomy_frozen;
```

It writes no audit row. Record by hand, in the incident: who lifted the
freeze, when, and the freeze it lifted -- the `SELECT`'s when, who and why,
and the `autonomy.frozen` audit row it matches. Every site reads the row on
its next action, on every replica: held actions start again within about a
minute, but for the bounds in "After the freeze lifts".

### Rolling back past the freeze, or the held workflow advance

A binary without the freeze reads no freeze. Rolling back past it lifts any
freeze in force, whatever the row says: turn off auto-merge and the other
automatic toggles per repository, and pause automations, before rolling back
during an incident. A paused automation's invocations wait, and fan out when
it is resumed (above). Such a binary is older than the delivery-time toggle
read too: follow that subsection first, with the freeze lifted on this
release.

A binary without the held workflow advance reads the freeze at the other
sites but **advances every workflow run whose step's turn ends while frozen**,
as the engine did before the advance was held: rolling back past it lifts the
freeze at `workflow_advance`, whatever the row says. Before rolling back
during an incident, stop the sessions whose workflow runs must not move on
(a stop ends a run's next attempt cancelled, in either binary).

It does not know `workflow_advance_holds` either. Its migration's down
cancels every run whose advance is held, the one kind of candidate a rollback
loses; rolling back with the table kept (`migrate force`) leaves each such
run running with no live attempt -- every turn on its session untracked by the
run, and no new run starting on it -- until the release that holds them
returns and releases them. Both are spelled out in the migration's own
header.
