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

503 is not in the alert. It is what a surface answers when it is turned off
or was never configured, and what a sandbox is told when another replica
holds its session.

## Remediation

1. **Every route at once.** Postgres: `GET /health` answers 503 when it
   cannot be reached, and [control-plane.md](control-plane.md) reads the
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
counted, is tested in `internal/platform` (`httptelemetry_test.go`).
