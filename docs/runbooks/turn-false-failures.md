# Turn false failures

Backs alert: `TurnFalseFailureAny`
(`deploy/observability/alerts/reliability.json`). Dashboard:
[turns-and-delivery.json](../../deploy/observability/dashboards/turns-and-delivery.json)
(`turn-false-failure-rate` panel).

## Symptom

A user sees their turn reported as failed (`failure_reason: timeout`), but
the agent was, in fact, still genuinely working and later actually
finished — the failure was the control plane's own inference (its
`turn_deadline` fired with no terminal event yet), not a real agent
failure or crash.

## Confirm

```json narvi-metrics
{"metrics": ["turn_false_failure_total"]}
```

- `turn_false_failure_total` (counter, no attributes — see the
  instrument's own doc comment, `internal/app/sessionactor/opsmetrics.go`,
  for why one narrow gate needs no label) — increments when a real, late,
  genuinely FIRST-seen `execution_complete{outcome:completed}` wire event
  arrives for a session whose own currently-derived state is ALREADY
  `Failed` with `failure_reason=timeout`.
- Log: `"sessionactor: execution_complete arrived with no turn in
  processing; ignoring"` — this line fires for EVERY late
  `execution_complete` regardless of outcome (a duplicate redelivery of an
  already-completed turn's own event looks identical in the log); only
  the metric distinguishes the specific "this one was a real success we
  wrongly called a failure" case from an ordinary, harmless redelivery.
- **A wire-level redelivery of the false-failure event itself does not
  re-increment.** §6.1's ack protocol buffers and resends the 6 critical
  event types (`execution_complete` included) until acked, and this is
  exactly the class of scenario where the connection is unhealthy enough
  for that to matter — so a false failure's own triggering event can
  itself arrive more than once. `completeProcessingTurn`
  (`internal/app/sessionactor/pushpr.go`) gates the counter on
  `appendRawEvent`'s own `inserted` result (true only the first time a
  given `execution_complete` messageID is ever seen), so a resend of the
  SAME event is persisted and acked like any other redelivery, but counts
  at most once. This is a distinct case from the ordinary-redelivery one in
  the paragraph above — that one describes a redelivery of a turn that was
  ALREADY reconciled normally (never a false failure at all); this one
  covers redelivery of the event that IS the false failure.
- The affected turn/session row itself: `turns.status = 'failed'`,
  `sessions.failure_reason = 'timeout'` — confirms which specific turn this
  was, but **the turn is never un-failed** by this event (see below).

## What this is NOT

This is observability only — `domain/turn`'s own state machine
(`internal/domain/turn/state.go`) has no `Failed -> Completed` edge, by
deliberate design (see that file's own top comment): a session already
showing `failed`/`timeout` stays exactly that in the product, even after
this metric records that the underlying agent run actually succeeded.
There is currently no automated remediation that resurrects the turn or
retroactively opens whatever PR/push the late completion implies —
building that is a real, separate design decision (a `Failed ->
Completed` edge, or a distinct "recovered" state) this Step deliberately
does not make.

## An interrupted turn is not a false failure

A turn whose sandbox stops under it -- the sandbox reached the end of its
lifetime, or its provider stopped it -- is interrupted, never failed
(technical plan §35.4). It stays `processing`, no `execution_complete` is
stored for the stopped sandbox, and the same turn is sent again to the
sandbox that replaces it, so it never reaches the path above. What it
leaves instead:

- one persisted `warning` on the session, messageId
  `turn_interrupted:{turn id}:{gen}`, scope `continuity`, saying the turn
  was interrupted and is sent again; it is posted to no channel;
- `turn_interruption_total{source, reason}`: `source` is `typed` (the
  agent reported the stop), `legacy_text` (an older agent's cancellation
  text) or `silent` (the sandbox was declared dead at its terminal grace
  past its recorded deadline); `reason` is `sandbox_lifetime` (its
  recorded deadline had passed) or `sandbox_stopped`;
- `turn_sandbox_lost_total{deadline}`: every sandbox declared dead at its
  terminal grace while a turn ran on it, by its deadline at that moment --
  `passed` (recorded as an interruption), `ahead` or `unknown` (ordinary
  turn recovery: the turn is sent again with no warning). `ahead` counts
  every sandbox lost before its deadline while a turn ran on it, whatever
  silenced it: an agent crash, an out-of-memory kill, a network partition,
  or a provider stopping it early. A steady rate of it is worth tracing,
  starting from the sandbox and agent logs, before taking it to the
  provider.

Such a turn ends only by its own end on a replacement, or by its
`turn_deadline`, which still counts from its first dispatch: a turn whose
sandboxes keep stopping under it times out there, once, as any timed-out
turn does. If the agent's real end arrives in the seconds before its
sandbox dies, its push can be lost with it (a stated limit).

## A turn failed for a missing artifact is a true failure

A turn whose agent completed but never posted the artifact it was
mandated to emit -- a whole review's verdict -- is failed on purpose
(technical plan §36.2): `turns.missing_artifact` names the contract
(`verdict`), and the session records one `warning` saying so. A review
that completes without its verdict is first reminded once: one follow-up
turn in the same session (`turns.reminder_of`) asks for the verdict alone,
and the review stays `completed`; only a follow-up that misses too, or a
reminder that another open turn, a person's stop, the autonomy freeze or
the session guard dropped, fails the turn. A narrowed request (a mention
on an existing review session) that ended without an answer records
`answer`, stays `completed`, and its requester is told on the pull
request. None of these is a false failure, and none is ever rewritten by
a verdict that arrives later.

A turn of a workflow step whose definition requires an outcome report
(`workflow_step_definitions.requires_outcome`, `requiresOutcome` on the
wire) is mandated the same way: one that completes without posting it
through the step-outcome tool gets one follow-up asking for the report
alone, its step attempt left running until the follow-up ends; a
follow-up that misses too, or a reminder something dropped, records
`step_outcome` and fails the turn, and the step finishes failed with
outcome `blocked`, so the run takes its blocked edge or escalates. A
step that does not require the report is never reminded and advances on
an implicit `ok`. A review attempt of a mandated step that misses both
gets one follow-up asking for both, and records `verdict` if it misses
both again. A narrowed request that is the attempt of such a step and
ends without an answer still tells its requester once: it records
`answer` when it stays completed (unmandated, or reminded for the
report), and `step_outcome` when it is failed for the report.

**Before rolling back past this release (migration 000186), drain the
open follow-ups.** This binary leaves a reminded turn's step attempt
running until its follow-up ends, and finishes it from the follow-up's
end through `reminder_of`; the previous binary's lookup matches the
attempt's own turn only, so a follow-up that ends on it finishes nothing,
and the attempt and its run stay `running` for good -- every later turn
of the session then resolves untracked against that stale step, since a
session holds one running run at most. While this binary still runs,
wait until this returns no row, or stop each session it lists (the stop
cancels the follow-up and ends its run cancelled):

```sql
SELECT session_id, id FROM turns
WHERE reminder_of IS NOT NULL AND status IN ('pending', 'dispatched', 'processing');
```

If one ended on the previous binary anyway, finish the attempt it left --
completed when an outcome was posted onto it, failed and `blocked`
otherwise -- and hand its run to a person (`needs_review`, which frees the
session for a new run; no escalation notice is sent, so tell its people).
Run it while `turns.reminder_of` still exists (before any down of 000185):

```sql
WITH stale AS (
  SELECT sr.id, sr.workflow_run_id FROM workflow_step_runs sr
  JOIN turns r ON r.id = sr.turn_id
  JOIN turns f ON f.reminder_of = r.id
  WHERE sr.status = 'running'
    AND f.status IN ('completed', 'failed', 'cancelled')
), finished AS (
  UPDATE workflow_step_runs sr
  SET status = CASE WHEN sr.outcome_status IS NULL THEN 'failed' ELSE 'completed' END::workflow_step_run_status,
      outcome_status = COALESCE(sr.outcome_status, 'blocked'), finished_at = now(), updated_at = now()
  FROM stale WHERE sr.id = stale.id
  RETURNING sr.workflow_run_id
)
UPDATE workflow_runs SET status = 'needs_review', updated_at = now()
WHERE id IN (SELECT workflow_run_id FROM finished) AND status = 'running';
```

```json narvi-metrics
{"metrics": ["turn_artifact_end_total"]}
```

- `turn_artifact_end_total{contract, outcome}`: `contract` is `verdict`,
  `step_outcome`, `answer` or `unknown` (the evidence could not be read;
  a decision about both contracts counts under `verdict`); `outcome` is
  `reminded`, `backstopped` (a follow-up missed), `reminder_dropped`,
  `answered`, `no_answer` or `unreadable`. A rising `unreadable` means the
  backstop is failing open: those turns ended as their agents reported.
  The log line `broken-contract backstop: a turn's end was decided`
  carries `turn_id`, `contract`, `decision`, `dropped` (why a reminder was
  dropped) and `follow_up_turn_id`.

## Remediation

1. **Per-occurrence**: tell the affected user their turn actually finished
   — the agent's own output/artifacts from that run are typically still
   recoverable from whatever the sandbox managed to push/report before the
   session tore down (check `push_complete`/`artifact` events already
   persisted for that session, `internal/adapters/inbound/wshub`'s own
   event log), even though the session's OWN status still reads `failed`.
2. **If this fires more than rarely**: `TurnDeadline` (60 minutes,
   `platform.Timeouts.TurnDeadline`, "chosen with margin below
   `SupervisorTurnCap`" 90 minutes) may be too tight for the workload
   actually running — a sustained pattern of false failures right around
   the 60-minute mark is the signal to reconsider that budget, not to
   silence the alert.
3. **If it never fires but you suspect it should be**: confirm the
   instrument itself is wired — `go test
   ./internal/app/sessionactor/... -run
   TestHandleTurnDeadlineTimer_ThenLateExecutionComplete_RecordsFalseFailure
   -tags=integration` reproduces the exact scenario end to end.

## Resilience scenario

§9.3 scenario #4 ("late `execution_complete`") is the closely related,
but NOT identical, mechanism — stated precisely rather than overclaimed:
scenario #4's own covered case is a real completion arriving while the
turn is STILL `Processing` (the Suspect-recovery-during-grace path,
`internal/app/sessionactor/sandboxevent.go`) — genuinely reconciled, no
false failure at all, since the turn never actually terminalized wrong.
`turn_false_failure_total` (this Step, 77) covers the OTHER half of that
same timing question: a completion arriving AFTER `turn_deadline` itself
already fired first. Both are proven by real tests:

- `TestHandleSandboxEvent_LateExecutionComplete_RecoversSandboxTurnAndSession`
  — `internal/app/sessionactor/suspectrecovery_integration_test.go`
  (scenario #4's own still-Processing case).
- `TestHandleTurnDeadlineTimer_ThenLateExecutionComplete_RecordsFalseFailure`
  — `internal/app/sessionactor/opsmetrics_integration_test.go` (this
  Step's own already-Failed case).
