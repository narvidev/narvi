# Guard readout

Backs alert: `GuardNeverEvaluated`
(`deploy/observability/alerts/guards.json`). Dashboard:
[guards.json](../../deploy/observability/dashboards/guards.json). Case
query: [guard-cases.sql](../../deploy/observability/queries/guard-cases.sql).
Technical plan §33.6.

A guard is anything that refuses or holds an action: a verdict floor, a
merge criterion, a session bound or an operator switch. Every one is named
once in `internal/domain/guard`'s registry, with the host operation that
evaluates it (a verdict posted, the Merge click, the auto-merge worker's
tick, a turn admitted), its reasons and its readout. The floors, the
criteria and the session bounds are counted once per case (a pull request
at one head, or a session) in `guard_cases`, and by three counters; the
switches keep their own event counters.

## Confirm

```json narvi-metrics
{"metrics": ["guard_host_cases_total", "guard_cases_evaluated_total", "guard_cases_refused_total"]}
```

- `guard_host_cases_total{host}`: the cases each host ran.
- `guard_cases_evaluated_total{guard, host, readout}`: the cases each guard
  was first evaluated in.
- `guard_cases_refused_total{guard, host, reason, readout}`: the cases each
  guard refused, at the case's first refusal.

Every registered series starts at 0 when the control plane starts, so a
guard never evaluated reads 0, not an absent series.

## The states, over 7 days, with a minimum of 20 cases

The window, the minimum and which state alerts are the owner's decisions
of 2026-12-18 (docs/DECISIONS.md, the guard readout's rows).
`guard.Classify` is the rule; the case query applies it.

| State | Reads | Alerts |
|---|---|---|
| not measured | the host ran fewer than 20 cases, or the guard was evaluated in fewer than 20 | no |
| never evaluated | the host ran at least 20 cases and the guard was evaluated in none | yes, for a guard whose readout is `alert` |
| never refusing | evaluated in at least 20 cases, refused none | no |
| always refusing | evaluated in at least 20 cases, refused every one | no |
| refusing | evaluated in at least 20 cases, refused some | no |

## Run the case query

The query is exact (it counts cases, where a counter's increase can stray
at the window's edge) and it is the only place that says which pull request
or session a guard refused. It binds two parameters: the window's start and
the minimum. From psql, as a role that can read `guard_cases`:

```sh
{ printf 'PREPARE guard_cases(timestamptz, integer) AS\n'
  sed 's/;[[:space:]]*$//' deploy/observability/queries/guard-cases.sql
  printf ";\nEXECUTE guard_cases(now() - interval '7 days', 20);\n"
} | psql "$DATABASE_URL" -v ON_ERROR_STOP=1
```

Each row is one guard at one host: `host_cases`, `evaluated`, `refused`,
`status`, `alerts`, and `last_refused`, its last five refused cases in the
window (subject, revision, reason, instant).

## Never evaluated (the alert)

The host keeps running and no longer reaches the guard: a code defect, with
no right answer but a fix. The guard's tests still pass, since they build
the configuration that reaches it.

1. Find the guard's entry in `internal/domain/guard/registry.go`: its host
   and its `Note`, which says when it is evaluated (the counter-review
   floor only on the deep path, the criteria after an exclusion not at
   all).
2. Find what the host evaluates now: the verdict endpoint's floors come
   from `reviewpost.BuildVerdict`, the criteria from
   `autoapproval.AssessMerge`'s `Evaluated`, the session bounds from
   `sessionguard.Decide`. A change that stopped passing the input the guard
   reads, or that returns before it, is the cause.
3. Confirm against the case query: `evaluated` 0, `host_cases` 20 or more.
   A deployment whose traffic never reaches the guard's path (no deep
   review in a week) reads the same, and the fix is then the guard's
   readout or the traffic, a decision for a person.

## Never refusing, or always refusing

Neither alerts: whether either is right is a person's reading.

- **Never refusing**: the guard protects against something that has not
  happened here in the window, or its condition can no longer hold. Read
  its reasons in the registry against the cases it was evaluated in. A
  backstop (`floor.tests_coverage`) and a guard that never refuses by
  design (`criterion.sentinel_fix_follow_up`) read this way and are marked
  in the registry.
- **Always refusing**: every case the guard saw, it blocked. Read
  `last_refused`: the same reason every time (an unread fact, say
  `criterion.ci_read`) is a broken read the guard depends on, not a
  policy working.

## What it cannot tell

- The switches (`switch.autonomy_freeze`, `switch.rollout_cohort`, and the
  seven platform switches from `switch.ingress_slack` to `switch.mcp_dcr`)
  refuse exactly when an operator sets them; they are read by their event
  counters on the dashboard, never by case. A platform switch's refusal
  for a failed read (`reason="unreadable"`) is the one that alerts, on its
  own: see [platform-switches.md](platform-switches.md).
- `session.spend_cap` is evaluated only for a capped session, and no cap is
  set by default: it appears, never alerts.
- A host transaction that rolls back after a session's first admission or
  refusal was recorded leaves the counters one case ahead of
  `guard_cases`; the case query reads the table and is exact.
- A guard refused again in the same case for another reason keeps its
  first reason; the host's log line carries the later one.
