# The code host limits or fails Narvi's requests

Backs alert: `GitHubAPIErrorsHigh`
(`deploy/observability/alerts/reliability.json`).

## Symptom

Reviews are late or not posted, checks stay pending, pull requests are not
opened, or auto-merge waits, across repositories.

## Confirm

```json narvi-metrics
{"metrics": ["github_api_errors_total", "outbox_lag_seconds", "outbox_dead_letter_total"]}
```

- `github_api_errors_total{op, class}` counts each request the code host
  failed. `op` is the operation (`get_pull_request`, `create_review`,
  `git_push`, ...). `class`:

  | `class` | What the code host answered |
  |---|---|
  | `rate_limited` | 429, or a 403 that says a rate limit was reached |
  | `server_error` | a 5xx, or nothing at all |
  | `authentication` | 401, or any other 403 |
  | `other` | any other 4xx: a file or a rule that does not exist, a branch that already does. Ordinary |

- `outbox_lag_seconds{channel="github"}` and
  `outbox_dead_letter_total{channel="github"}` say whether posts are only
  late or already given up on.

A write that shadow mode suppressed never left, and is not counted. Nor is a
request its caller gave up on, or a push whose own stream broke off or went
over its limit on the way from the sandbox: the code host failed nothing.

## Remediation

1. **`server_error`.** Read the code host's status page. Nothing to do
   here: deliveries are retried ([outbox-delivery.md](outbox-delivery.md)).
2. **`rate_limited`.** Find the `op` that dominates. Reads made for every
   open pull request (`list_check_runs`, `get_pull_request`) grow with the
   number of repositories followed. The limit resets within the hour;
   freezing autonomy ([autonomy-freeze.md](autonomy-freeze.md)) stops the
   automatic share of the load meanwhile.
3. **`authentication`** does not alert. One `op` for one person is that
   person's access; `mint_installation_token` is the App's own key; every
   write at once is the bot's token
   ([automerge-auth-dead-letter.md](automerge-auth-dead-letter.md)).

## Resilience scenario

None in §9.3. Every operation and class is tested in
`internal/adapters/outbound/githubapi` (`errormetrics_test.go`).
