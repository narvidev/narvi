# A turn nothing ends, or timers nothing claims

Backs alerts: `TurnProcessingStuck`, `TimerPumpBehind`
(`deploy/observability/alerts/reliability.json`).
Dashboards: [turns-and-delivery.json](../../deploy/observability/dashboards/turns-and-delivery.json)
(the oldest turn processing) and
[control-plane.json](../../deploy/observability/dashboards/control-plane.json)
(the oldest due timer, the loops' ticks).

## Symptom

- `TurnProcessingStuck`: a session shows a turn running for over an hour.
  Everything sent to that session waits behind it, since a session runs one
  turn at a time.
- `TimerPumpBehind`: nothing time-driven happens, in every session at once:
  new prompts are not picked up, idle sandboxes are not stopped, deadlines
  pass without effect.

## Confirm

```json narvi-metrics
{"metrics": ["turn_processing_oldest_seconds", "session_timer_due_oldest_seconds"]}
```

- `turn_processing_oldest_seconds`: the age of the oldest processing turn,
  counted from its first dispatch, as `turn_deadline` is. Ordinary work
  never passes 3600, where that timer ends the turn.
- `session_timer_due_oldest_seconds`: how long the oldest due timer has
  waited for a pump. A pump claims a due timer within 5 s and pushes it 30 s
  ahead, so a timer that was claimed and not handled does not age here.
- Every replica reads the same rows. Take the maximum, never the sum. No
  point from a replica means its read failed, and it logged
  `"could not read the oldest processing turn and the oldest due timer"`: it
  is never a 0.

Both firing together is one cause, the pump: start with the timers.

## The timers are behind

1. **Is a pump ticking?** `worker_ticks_total{worker="timer_pump"}` by
   replica. `error` rising: read the `"sessionactor: timer pump tick failed"`
   lines, whose cause is almost always Postgres
   ([control-plane.md](control-plane.md)). Neither moving on any replica:
   [worker-stalled.md](worker-stalled.md).
2. **Ticking and still behind.** More timers come due than the pumps claim,
   50 a tick each. A replica that cannot take up sessions hands its batch
   back after the first failure, with `"session actors unavailable on this
   replica"` at WARN: [control-plane.md](control-plane.md), its lock
   connection or its pool. Otherwise it is load: add a replica.

Nothing is lost meanwhile. A timer is a row, and it fires once a pump claims
it.

## A turn is stuck

1. **Find it.**

   ```sql
   SELECT t.id, t.session_id, t.dispatched_at, st.fires_at AS turn_deadline
   FROM turns AS t
   LEFT JOIN session_timers AS st ON st.session_id = t.session_id AND st.name = 'turn_deadline'
   WHERE t.status = 'processing' ORDER BY t.dispatched_at LIMIT 5;
   ```

2. **`turn_deadline` keeps moving 30 s ahead**: the pump claims it and its
   delivery fails every time. The session's `ERROR` lines say why, by
   `session_id`.
3. **`turn_deadline` is NULL**: the timer is gone and nothing will end the
   turn. It is a defect: keep the session's log lines and events for it.
4. **Free the session.** A person's stop on the session ends the turn, and
   the next one is dispatched. A stop is a timer too: if deliveries to that
   session fail, their cause comes first.

## Resilience scenario

§9.3 scenario 1 (control-plane pod killed mid-turn) requires that no turn is
left processing, and scenario 22 (a prompt lost on its way) that one whose
sandbox never got it ends at its deadline. These alerts are the same
requirement, read in production.
