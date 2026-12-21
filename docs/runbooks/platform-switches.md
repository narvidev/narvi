# The platform switches could not be read

Backs alert: `PlatformSwitchUnreadableAny`
(`deploy/observability/alerts/reliability.json`).
Dashboard: [guards.json](../../deploy/observability/dashboards/guards.json)
(the platform switches' panel).

## Symptom

Surfaces close together with nobody having turned anything off: Slack,
Linear or GitHub webhooks answer as an unmounted route would, `/mcp` and
the OAuth routes answer `503`, notifications stop leaving the outbox and
the auto-merge worker skips its ticks. Each platform switch (technical
plan §40.2's amendment) is read from `platform_switch_off` on every call,
with no cache, and a read that fails reads every switch as off: the safe
answer, and the one this alert exists to tell apart from an operator's.

## Confirm

```json narvi-metrics
{"metrics": ["platform_switch_refused_total"]}
```

- `platform_switch_refused_total{reason="unreadable"}` moved, by `switch`
  and `site`: which surfaces closed, and where. The WARN line
  `"platformswitch: the runtime switches could not be read; the switch
  reads as off"` carries the read's error.
- `reason="off"` is different: an administrator turned that switch off,
  recorded in the audit log as `platform_switch.turned_off` with who and
  why, and listed by `GET /api/platform-switches`. It never alerts.

## Remediation

1. **Read the error.** The read is one `SELECT` on `platform_switch_off`
   through the replica's query pool, so its failure is Postgres's: the
   database unreachable, the pool saturated (see
   [control-plane.md](control-plane.md)), or the table missing on a
   database the migrations have not reached.
2. **Nothing to reset.** Every gate reads again on its next call, so the
   surfaces reopen on their own once the read succeeds; outbox rows held
   meanwhile are delivered on a later attempt, never dead-lettered for it.
3. **If a switch should stay off**, turn it off on purpose from Settings
   (or `POST /api/platform-switches/{name}/off`) once the read works, so
   the refusal is an operator's, recorded, rather than a failure's.

## Resilience scenario

None in §9.3. The behaviour is tested where each gate reads the switches:
`TestPlatformSwitches_ProductionRouter` (`controlplane/`),
`TestOutbox_SwitchOff_ImpliedAndUnreadable`
(`internal/app/outboxworker/`) and `TestReader_On`
(`internal/app/platformswitch/`).
