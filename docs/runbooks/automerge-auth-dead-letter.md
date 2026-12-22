# Auto-merge stopped on an authentication failure

Backs alert: `AutoMergeAuthDeadLetterAny`
(`deploy/observability/alerts/reliability.json`).
Dashboard: [turns-and-delivery.json](../../deploy/observability/dashboards/turns-and-delivery.json)
(`automerge-auth-dead-letter-rate`).

## Symptom

Pull requests that meet every merge criterion stop merging on their own:
the decision inbox still shows them ready, and a person's Merge click
still works (it signs with the clicker's own credential), but the
auto-merge worker no longer acts. It gave up on a scope after
`domain/automerge.MaxAuthFailures` (5) consecutive authentication or
permission failures from GitHub, backing off between them
(`AutoMergeAuthBackoffBase` to `AutoMergeAuthBackoffMax`, 2 to 12 minutes),
and it stays given up for the rest of the process's life (technical plan
§17).

## Confirm

```json narvi-metrics
{"metrics": ["automerge_auth_dead_lettered_total"]}
```

- `automerge_auth_dead_lettered_total` moved: once per scope given up.
- The ERROR line `"automerge: giving up -- authentication/permission
  failure exhausted retries, dead-lettering"` names the `scope` and the
  last GitHub error.
- The audit row `automerge.auth_dead_lettered` (no actor) is the durable
  record:

  ```sql
  SELECT created_at, resource_type, resource_id, detail_json
  FROM audit_log
  WHERE action = 'automerge.auth_dead_lettered'
  ORDER BY created_at DESC;
  ```

  `resource_type = 'automerge_worker'` is the **worker-wide** scope: GitHub
  answered 401, the bot credential itself is rejected, for every
  repository. `resource_type = 'repository'` is **one repository** that
  answered 403 to the bot: its access was removed there alone.

## Remediation

1. **Worker-wide (401).** The bot credential is revoked, expired or wrong.
   Rotate it where the deployment's GitHub outbound credential is
   configured, then restart the control plane: the worker reads the
   credential at startup and a dead-lettered scope is only cleared by a new
   process.
2. **One repository (403).** Restore the bot's access to that repository
   (its collaborator or installation access), then restart the control
   plane for the same reason. Other repositories were never affected.
3. **Until then**, pull requests merge only by a person's Merge click.

## Resilience scenario

None in §9.3. The dead-letter is tested in `internal/app/automerge`
(`authguard_test.go`, and the worker's tests of a 401 and a 403).
