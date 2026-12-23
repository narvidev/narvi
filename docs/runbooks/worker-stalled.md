# A background loop stopped

Backs alert: `WorkerStalled`
(`deploy/observability/alerts/reliability.json`).
Dashboard: [control-plane.json](../../deploy/observability/dashboards/control-plane.json)
(the loops' ticks by worker and outcome).

## Symptom

One thing the control plane does by itself no longer happens on a replica,
or on all of them, and nothing says so: the table below names what each
loop does.

## Confirm

```json narvi-metrics
{"metrics": ["worker_ticks_total"]}
```

`worker_ticks_total{worker, outcome}` moved by no `ok` on the replica for the
worker's window, which the alert's condition lists. The replica is the
series' `service.instance.id` (`instance` in a Prometheus-style backend): the
process logged it at its start, as `service_instance_id`. It is running: the
alert leaves out a replica that a deploy replaced.

- `error` rising instead: the loop runs and each tick fails. Its `ERROR`
  line (`tick failed`, or `sweep failed` for the request store) carries the
  cause. Every worker of a replica at once is Postgres:
  [control-plane.md](control-plane.md).
- Neither moving: the loop hangs inside a tick. A tick counts when it ends.

| `worker` | What stops with it |
|---|---|
| `timer_pump` | every deadline, idle stop, dispatch and debounce ([stuck-turns-and-timers.md](stuck-turns-and-timers.md)) |
| `actor_lock_probe` | a lost lock connection is found late ([control-plane.md](control-plane.md)) |
| `outbox` | replies, notices, checks and merges' follow-ups ([outbox-delivery.md](outbox-delivery.md)) |
| `reconciler` | orphan sandboxes are not reaped ([orphan-sandboxes.md](orphan-sandboxes.md)) |
| `image_build`, `image_refresh` | prebuilt images are not built, or go stale ([image-builds.md](image-builds.md)) |
| `auto_merge` | armed pull requests are not merged |
| `release_review` | release pull requests' manifest checks wait |
| `automation_triggers`, `automation_fan_out` | schedules do not fire, or their sessions are not started |
| `automation_reconcile`, `automation_sweep` | automation runs stay shown as running |
| `workflow_release` | workflow steps an autonomy freeze held stay held after it lifts ([autonomy-freeze.md](autonomy-freeze.md)) |
| `model_probe` | models added in Settings stay unproven |
| `digest` | the daily digest is not sent |
| `upload_sweep` | abandoned uploads are not closed |
| `chatgpt_refresh` | linked ChatGPT accounts are not renewed, and expire |
| `expired_credentials` | expired tokens' rows stay; none is honoured |
| `request_store_sweep` | stored provider requests are kept past their 14 days |

`auto_merge` and `release_review` read GitHub outbound's switch first. A tick
that finds it off, or cannot read it, does nothing and counts `ok`: that
state is `PlatformSwitchUnreadableAny`'s
([platform-switches.md](platform-switches.md)).

A loop added by a composed module is that module's to count: it is not in
this instrument.

## Remediation

1. **One replica.** Restart it: each loop starts again with the process. Its
   work is rows in Postgres, which waited and are not lost. If nothing moves
   at all, end the process with `SIGQUIT` rather than `SIGTERM`: it prints
   every goroutine on stderr, and with them the call a hung tick waits in.
2. **Every replica.** A dependency of that loop: its `ERROR` lines name it.
3. **Again after the restart.** A defect in that loop: keep the dump.

## Resilience scenario

None in §9.3. `TestRun_EveryWorkerCountsItsTicks` (`controlplane`) runs every
loop, with its database and then without, and `internal/ops` fails a loop
that counts no tick (`TestEveryIntervalLoopCountsItsTicks`) and a window that
is not the shipped timeouts' (`TestStallAlertsReadTheShippedTimeouts`).
