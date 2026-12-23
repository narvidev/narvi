# The model router's rater fails while the router enforces

Backs alert: `ModelRouterRatingFailureShareHigh`
(`deploy/observability/alerts/reliability.json`).
Dashboard: [turns-and-delivery.json](../../deploy/observability/dashboards/turns-and-delivery.json)
(the model router's ratings).

## Symptom

Nobody sees an error. The router rates a session's first request to choose
its model; with no usable rating, the session runs at its version's
no-rating level (`L` unless the version says otherwise), on that level's
model. A trivial question may cost what a large change does, or a hard one
run on too small a model. No turn fails for it, and none waits longer than
the decision's deadline.

## Confirm

```json narvi-metrics
{"metrics": ["model_router_ratings_total"]}
```

`model_router_ratings_total{outcome, mode}` counts each rated session once.
The alert reads `mode="enforcing"` alone: in `shadow` nothing a turn runs
depends on the rating.

| `outcome` | What it means |
|---|---|
| `failed` | the call failed, or the deployment has no key to make it with |
| `late` | no answer by the decision's deadline: the sandbox's readiness plus 600 ms |
| `invalid` | the rater answered something that is not a distribution over the five levels |
| `ok` | a distribution, in time |

A call that fails logs `"the model router's rating call failed"` at WARN,
with the session, the rater's model and a `code`: `no_api_key`, `timeout`,
`invalid_output`, `api_error` or `unsupported_provider`. An `invalid` with no
such line answered numbers that do not add up to one.

The alert needs 5 ratings in the hour. A deployment that starts fewer routed
sessions than that is not covered by it: read the panel.

## Remediation

1. **Stop the effect first, if it matters.** An administrator sets the
   trigger to `shadow` (`PUT /api/model-router/mode`, audited): at once,
   every session runs on what it would have run without the router, and the
   ratings go on being counted.
2. **`failed`.** By its `code`: `no_api_key` is `NARVI_ANTHROPIC_API_KEY`,
   missing or removed; `api_error` is the provider, or a rater model it no
   longer serves; `timeout` is a provider slower than the 10 s the call is
   given.
3. **`late`.** The rater is slower than a sandbox takes to be ready. The
   readout (`GET /api/model-router/readout`) gives the ratings' median and
   95th-percentile latency for the version.
4. **`invalid`.** The active version's rater model or instruction: activate
   the version before it.

The intent classifier calls the same provider with the same key: when both
fail, it is the provider or the key, not the router.

## Resilience scenario

None in §9.3. Every way a rating comes out, and that one is counted once its
decision has committed and never before, is tested in
`internal/app/sessionactor` (`routerratings_integration_test.go`); the
alert's condition is evaluated in `internal/ops`
(`TestModelRouterRatingFailureShareHigh`).
