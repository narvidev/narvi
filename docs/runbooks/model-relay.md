# Model relay: calls cut short, or refused

Backs alert: `ModelRelayCallsCutHigh`
(`deploy/observability/alerts/reliability.json`).

The model relay (technical plan §45.5) makes a review engine's model calls
with the deployment's key. Each attempt has a ceiling: a call is reserved at
the most it can cost, then charged at what it cost. A call that is cut stays
charged its reservation, since what the provider billed is not known.

## Symptom

Reviews end with no verdict, their check saying that their model calls
reached the most one attempt may make or spend, while the provider's own bill
stays far lower.

## Confirm

```json narvi-metrics
{"metrics": ["model_relay_calls_total", "model_relay_refused_total"]}
```

`model_relay_calls_total{model, outcome}` moved on `reserved` or
`unrecorded`. The control plane's log says why, one line a call:

| Log line | Cause |
|---|---|
| `the call was cut`, `the provider went silent` or `ended before its message did` | the provider, or a proxy between it and this control plane |
| `the call was cut`, `context canceled` | the host left, or a proxy in front of this control plane closed its connection; on a deploy, this process shutting down |
| `the provider did not answer the call`, a 502 or a 504 | the provider's side, or a proxy on the way to it |
| `the call's end could not be recorded` | Postgres |

## What a proxy in front of the control plane must allow

- **No gathering of the answer** on `/model-relay/`: events must pass as they
  come. The relay sends `X-Accel-Buffering: no`, which nginx reads; another
  proxy needs its own setting.
- **60 seconds of silence at least** on an open answer. The relay writes a
  comment every 15 seconds when the provider says nothing, but only once the
  provider has begun its answer.
- **An answer of 15 minutes**, and a request body of 16 MiB.

## What the deployment's key needs

- **A key of the deployment.** Settings, at the environment, the repository
  or the global scope: a person's own is never used. Without one, every call
  is answered 403, and the log says `no API key of the deployment serves this
  review's provider`.
- **A default geography** on the workspace of that key, when the workspace
  restricts them: the relay names none, and the provider answers 400
  (`inference_geo_required`) when there is no default either
  (https://platform.claude.com/docs/en/api/messages/create).

## When requests are refused

`model_relay_refused_total{reason}` costs nothing. The log names the field:

- `unknown_field`, `not_allowed`: the engine sends something the relay has no
  rule for. On every review at once, the engine is newer than this control
  plane: upgrade the control plane. On one pull request, its content made the
  engine ask for something no review needs, and the relay did its work.
- `model_not_allowed`, `model_unpriced`: the attempt's models. A model added
  in Settings needs a price, and to be active.
- `ceiling`, `call_limit`: the attempt is at its bound. Raising the
  repository's review budget raises the ceiling, to three times that budget
  at least.
- `token_*`: a host that calls for an attempt that ended or moved on. Nothing
  to do.
- `replica_full`: see [Memory](#memory).
- `shutting_down`: a call that came while a replica was stopping, on a deploy.
  Nothing to do.

## Memory

A replica holds 64 MiB of request bodies at most and relays 16 calls at once,
each for as long as it lasts, up to 15 minutes. Past either, a call is answered
503 and counted as `replica_full`. The engine tries again for a while, 14
seconds with pi's own settings, then the review fails: add a replica as soon as
that reason moves.

One review takes half of each at most: past that it is answered 429 and counted
as `calls_in_flight`. A body sent with no `Content-Length` counts as the longest
until it is read: behind a proxy that removes the header, a review sends a body
only once the provider has begun to answer the one before, and two reviews that
send at once keep the others out.
