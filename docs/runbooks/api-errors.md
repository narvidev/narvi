# The control plane answers with server errors

Backs alert: `APIServerErrorShareHigh`
(`deploy/observability/alerts/reliability.json`).

## Symptom

More than one answer in twenty over 10 minutes is a 500, a 502 or a 504.
People see actions that fail with "internal error", or a page that does not
load its data.

## Confirm

```json narvi-metrics
{"metrics": ["http.server.request.duration"]}
```

- `http.server.request.duration` counts and times every request by
  `http.route` (the route's pattern), `http.request.method` and
  `http.response.status_code`. Group the 5xx by route first: one route is a
  defect or one dependency of its own; every route is something they share.
- A panic is counted: it is answered 500, and its stack is on the process's
  stderr.
- Every request is also a trace span, when the deployment exports to a
  collector (`NARVI_OTLP_ENDPOINT`): its `correlation_id` is the one on the
  request's log lines and in the `X-Correlation-Id` header of its answer. A
  span never carries the path, the query, a header or a body.
- The `ERROR` lines of the same `correlation_id` name the failure. The
  answer never does.

- With Postgres gone, a request that carries a session cookie is answered 500
  on every route: the session cannot be read. One without a cookie is still
  answered 401.
- A request whose client left while it was served is counted with the status
  its handler wrote to nobody, often a 500. A burst of them follows slowness,
  not a defect.

503 is not in the alert, because it is mostly an answer given on purpose: a
surface that is turned off or was never configured, a session another replica
holds, a request its client gave up on. Three failures are answered 503 too:

| What failed | Where it shows |
|---|---|
| The code host did not answer whether a person may read a repository, so a session is not created | `GitHubAPIErrorsHigh` ([github-api-errors.md](github-api-errors.md)) |
| Postgres did not answer a repository gate | this alert: the same outage answers 500 elsewhere |
| The single sign-on provider did not answer | **no alert**. The `control-plane` dashboard's requests by route, 503 on `/auth/oidc/login` and `/auth/oidc/callback`, and an `ERROR` line that says `oidc` and `discovery failed` |

## Remediation

1. **Every route at once.** Postgres: `GET /health`, which is not in the
   alert, answers 503 when it cannot be reached, and [control-plane.md](control-plane.md) reads the
   query pool. Then the last deploy.
2. **One route.** Read its `ERROR` lines. A route that calls the code host
   or the sandbox provider fails with it:
   [github-api-errors.md](github-api-errors.md),
   [slow-boot-and-spawn.md](slow-boot-and-spawn.md).
3. **Webhook routes.** A 5xx there loses the delivery on GitHub, which does
   not send it again by itself: redeliver from the App's settings once the
   cause is gone.

## Resilience scenario

None in §9.3. What the instrument and the span carry, and that a panic is
counted, is tested in `internal/platform` (`httptelemetry_test.go`); that
this alert's own condition fires on the production router once Postgres is cut
off, in `controlplane` (`databaseoutage_integration_test.go`).
