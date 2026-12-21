# An automation dropped from a webhook delivery

Backs alert: `AutomationDispatchDroppedAny`
(`deploy/observability/alerts/reliability.json`).

## Symptom

An automation that should have run on a GitHub or Linear event (a pull
request opened, an issue labelled) never ran, and nothing in the
Automations screen says why: no invocation row exists for that delivery.
Dispatch runs inside the webhook request, under one shared budget
(`platform.Timeouts.AutomationDispatchTotalBudget`, 5.25 s at the shipped
default), and when the budget runs out before a list, throttle check or
invocation insert completes, the remaining matching automations are
dropped. The drop is permanent: the delivery is already claimed, so a
provider's redelivery stops at the duplicate check, and nothing reconciles
it later (docs/DECISIONS.md D-08, deferred).

## Confirm

```json narvi-metrics
{"metrics": ["automation_dispatch_dropped_total"]}
```

- `automation_dispatch_dropped_total` moved, by `stage`: `list` (the list
  of active automations never completed; every automation the delivery
  would have matched is dropped, counted once), `throttle_check` or
  `create` (one automation dropped).
- The WARN lines carry `reason=dispatch_budget_exhausted` and say which
  call ran out: `"automation: list active github automations: total time
  budget exhausted ..."`, `"automation: dispatch: total time budget
  exhausted before this automation's own recent-invocation count could
  complete ..."` or `"automation: create invocation for github dispatch:
  total time budget exhausted ..."` (and their Linear twins).

## Remediation

1. **Postgres latency.** The budget covers each call's own retries with
   room to spare, so a drop is almost always Postgres answering slowly:
   check the replica's query pool ([control-plane.md](control-plane.md))
   and the database's own load at the time of the drop.
2. **Fan-out.** One delivery matching many automations spends the budget
   on each in turn; D-08 accepts this limit rather than solving it inline.
   If one repository's event shape routinely matches many automations,
   consolidate them.
3. **The work it would have started.** Nothing redelivers the dropped
   automation, and an automation has no manual run: start that work as an
   ordinary session, or let the automation's next matching event start it.

## Resilience scenario

None in §9.3. The drop and its count are tested in `internal/app/automation`
(`dispatchmetrics_test.go` and the dispatch tests that exhaust the budget).
