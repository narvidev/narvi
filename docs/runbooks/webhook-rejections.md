# Webhook deliveries rejected

Backs alert: `WebhookSignatureRejectedHigh`
(`deploy/observability/alerts/reliability.json`).

## Symptom

Mentions, labels, issue events or slash commands from one provider do
nothing. No session starts, and no session says why: the delivery was
refused before anything was made of it.

## Confirm

```json narvi-metrics
{"metrics": ["webhook_rejected_total"]}
```

`webhook_rejected_total{provider, reason}` moved. `provider` is `github`,
`slack`, `linear` or `automation`.

| `reason` | What it means |
|---|---|
| `signature` | no signature, or one the configured secret does not make |
| `timestamp` | a true signature on a delivery outside its time window: a replay, or a clock that is off |
| `token` | an automation's own webhook called with no token, or one that is not its own |
| `too_large` | a body over the route's limit |
| `malformed` | a body that cannot be decoded or lacks what its event must name, or a delivery that names no id |
| `paused` | the automation the token names is paused |

A delivery that could not be checked, because Postgres did not answer, is no
rejection, and nothing here moves:

- **GitHub, Slack, Linear.** Their routes read the platform switches before
  the signature, and switches that cannot be read count as off: the delivery
  is answered 404, as if the route did not exist. `PlatformSwitchUnreadableAny`
  fires: [platform-switches.md](platform-switches.md). What GitHub sent
  meanwhile is lost the same way as a refused delivery (step 5 below).
- **An automation's own webhook.** It has no switch and is answered 500:
  [api-errors.md](api-errors.md).

A few `signature` rejections are anyone on the internet trying a public
endpoint. A changed secret rejects every delivery of its provider: the
provider's own delivery log shows 401 on each.

## Remediation

1. **`signature` on every delivery.** The secret differs between the
   provider and `NARVI_GITHUB_WEBHOOK_SECRET`, `NARVI_SLACK_SIGNING_SECRET`
   or `NARVI_LINEAR_WEBHOOK_SECRET`. Set the same value on both sides; the
   control plane reads it at boot, so restart it. There is no window in
   which both the old and the new secret work
   ([ONCALL.md](../ONCALL.md), section 3).
2. **`signature` on some.** Compare with the provider's delivery log. If it
   sent none of them, someone else did, and they were refused: nothing to
   repair.
3. **`timestamp`.** Check the control plane's clock.
4. **`token`.** The automation's token was rotated or revoked, and the
   caller still sends the old one: give its owner the new one.
5. **What was lost.** GitHub does not send a refused delivery again:
   redeliver it from its delivery log.

## Resilience scenario

None in §9.3. Each reason is tested beside its handler, a forged signature
among them.
