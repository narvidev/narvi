# Turns failing for one reason, or spending faster than usual

Backs alerts: `TurnFailureShareHigh` and `SpendRateHigh`
(`deploy/observability/alerts/reliability.json`).

## Symptom

- `TurnFailureShareHigh`: more than a fifth of the turns that ended over
  30 minutes failed for one same reason. People see failed turns across
  sessions that have nothing in common but the model, the runtime or the
  sandbox provider they use.
- `SpendRateHigh`: the last hour's priced spend is more than three times
  the deployment's own hourly average over the week before it, and at
  least 10 US dollars. No session need be over its own cap: many sessions
  under theirs add up to it.

## Confirm

```json narvi-metrics
{"metrics": ["turn_end_total", "turn_spend_usd_total", "turn_unpriced_steps_total"]}
```

- `turn_end_total{outcome, reason, runtime}` counts every turn that
  reached a terminal state, once its transaction committed. `reason` is
  one closed list:

  | `reason` | What ended the turn | Read by the alert |
  |---|---|---|
  | `none` | it completed | no |
  | `failed` | the agent reported a failure, or the turn ended without the artifact it was mandated to emit ([turn-false-failures.md](turn-false-failures.md)) | yes |
  | `timeout` | its deadline passed, or the control plane gave up on it once processing: a prompt that never reached the sandbox, a cohort or repository refusal at dispatch | yes |
  | `never_started` | it was given up on before it reached a sandbox: a refused spawn, a model or a capability its runtime cannot run, a checkout that failed | yes |
  | `cancelled` | a person's stop, or an end the agent reported as cancelled | no |
  | `spend_cap`, `no_progress` | the session guard ended it while it was queued | no |
  | `context_moved` | a queued review whose pull request moved before it started | no |

  `runtime` is the runtime the turn was dispatched to, `none` for a turn
  never dispatched: `never_started` therefore mostly reads `none`.
- `turn_spend_usd_total{runtime, model}` is priced spend in US dollars,
  each step counted once even when a reconnect replays it. `model` is
  `unlisted` for a model the runtime's catalogue does not list, and for a
  turn whose model the control plane does not know.
- `turn_unpriced_steps_total{runtime}` counts the steps that reported
  tokens and no price. What they cost is in no figure above and outside
  every session's cap, so `SpendRateHigh` cannot see it: a rise here beside
  a flat spend is not a saving.
- For `failed`, the WARN line `sessionactor: turn failed with a
  provider-reported diagnostic` carries the provider's status code, error
  kind and model (`diagnostic_status_code`, `diagnostic_union_member`,
  `diagnostic_model`) whenever the runtime reported them. The metric never
  carries any of it.
- For the other two, the control plane ended the turn itself, and the
  synthetic end it wrote says why. This lists them, a person's stops and
  the turns ended while queued among them:

  ```sql
  SELECT payload->>'reason' AS why, count(*) AS turns
  FROM events
  WHERE type = 'execution_complete' AND payload->>'synthetic' = 'true'
    AND created_at >= now() - interval '30 minutes'
  GROUP BY 1 ORDER BY 2 DESC;
  ```

## Remediation

### `TurnFailureShareHigh`, by reason

1. **`failed`.** Group the diagnostic lines by status code and model. One
   provider answering 401 or 403 is a key revoked or out of its scope:
   replace the provider credential at the scope that serves it (repository,
   environment or global). 429 is a quota. 5xx is the provider's own outage:
   run new turns on another provider's model until it is over. A model it
   does not know is a model id mistyped or retired. No diagnostic
   at all, on one runtime alone, points to the runtime rather than to a
   provider: compare with the last sandbox image or runtime change.
2. **`timeout`.** Read the reasons above. Deadlines passing on turns whose
   sandbox was alive are slow turns; sends that failed are a sandbox
   connection problem, and `sandbox_liveness_gap_seconds` moves with them
   ([watchdog-false-alarms.md](watchdog-false-alarms.md)).
3. **`never_started`.** The sandbox provider refusing or failing spawns is
   the usual cause: see
   [slow-boot-and-spawn.md](slow-boot-and-spawn.md) and
   [sandbox-capability-refusals.md](sandbox-capability-refusals.md).

A failed turn is not retried by itself. Once the cause is gone, a person
resumes the session from its failure card.

### `SpendRateHigh`

1. **Find who spends.** The panel gives the model and the runtime; the
   sessions are only in Postgres, never on a metric:

   ```sql
   SELECT session_id, count(*) AS steps, sum(cost_usd) AS usd
   FROM turn_step_costs
   WHERE created_at >= now() - interval '1 hour' AND cost_usd IS NOT NULL
   GROUP BY session_id ORDER BY usd DESC LIMIT 20;
   ```

2. **Stop what should not run.** Stop a session from its page (Stop
   session). If work nobody asked for right then is what loops, freeze it:
   the freeze stops every action that starts without a person, and never
   severs a turn already running
   ([autonomy-freeze.md](autonomy-freeze.md)).
3. **Bound the next one.** A repository or an automation can carry a
   session spend cap; it bounds each session, not their number.
4. **Expected work.** A large batch asked for on purpose fires this once.
   A deployment with less than a week of history fires it on any hour over
   the floor, until its trailing week fills.

## Resilience scenario

None in §9.3. The counts, the replayed step counted once and the end whose
transaction never commits are tested in `internal/app/sessionactor`
(`turnend_integration_test.go`). Neither alert has been run against a
collector: the thresholds are chosen, as `reliability.json` says.
