# How long a review takes

Backs no alert: a measure to read before and after a change to the review,
and when someone says reviews are slow. Query:
[review-latency.sql](../../deploy/observability/queries/review-latency.sql).
Technical plan §51.5.

## Symptom

People wait for a verdict, or a change to the review's model, depth or
passes needs its cost in time known.

## Confirm

From psql, as a role that can read `turns` and `review_verdicts`:

```sh
{ printf 'PREPARE review_latency(timestamptz, timestamptz) AS\n'
  sed 's/;[[:space:]]*$//' deploy/observability/queries/review-latency.sql
  printf ";\nEXECUTE review_latency(now() - interval '7 days', now());\n"
} | psql "$DATABASE_URL" -v ON_ERROR_STOP=1
```

One row per path, `light` or `deep`. Read `unanswered` first: the times are
those of the attempts that posted a verdict, so a path that fails its slow
reviews looks fast. Then `moved`: the pull request moved before the attempt
ran, and its request was asked again as another turn, timed from that second
ask. With many of them, people waited longer than these times say.

## Remediation

1. **`waited_p50_s` is most of it.** The review waits: behind another turn
   of its session, or for a sandbox
   ([slow-boot-and-spawn.md](slow-boot-and-spawn.md)).
2. **`ran_p50_s` is most of it.** The review itself: its model, its depth,
   its passes.
3. **`total_p90_s` far above the median.** A few reviews, not the path: the
   largest pull requests, or a provider that slowed for a while
   (`turn_end_total` over the same window).
4. **`unanswered` rising.** [turn-ends-and-spend.md](turn-ends-and-spend.md).

## Resilience scenario

None in §9.3. The query is run over every kind of attempt by
`TestReviewLatencyQuery` (`internal/adapters/outbound/postgres`).
