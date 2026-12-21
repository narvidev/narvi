# A replica's lock connection lost, or its query pool saturated

Backs alerts: `ActorLockConnLostAny`, `DBPoolSaturated`
(`deploy/observability/alerts/reliability.json`).
Dashboard: [control-plane.json](../../deploy/observability/dashboards/control-plane.json).

Both are about the two kinds of Postgres connection one control-plane
replica holds (technical plan §2, Step 216): **one lock connection**,
outside the pool, holding the advisory lock of every session actor the
replica hosts; and **the query pool** (`NARVI_DB_POOL_MAX_CONNS`), shared
by every HTTP handler, worker claim and actor transaction. Actors hold no
pool connection.

## Confirm

```json narvi-metrics
{"metrics": ["session_actor_lock_conn_lost", "session_actors_live", "session_actor_hydrations", "db_pool_acquired_conns", "db_pool_max_conns", "db_pool_empty_acquires"]}
```

- `session_actor_lock_conn_lost` moved on one replica, and its
  `session_actors_live` fell to 0 at the same moment. The log line
  `"sessionactor: lock connection lost; stopped every actor whose advisory
  lock it held"` (ERROR) names the generation, how many actors stopped and
  the cause.
- `db_pool_acquired_conns` sits at `db_pool_max_conns` while
  `db_pool_empty_acquires` climbs: callers are queueing for a connection.
  `session_actor_hydrations{outcome="unavailable"}` rising alongside is the
  same saturation seen from the actors (a hydration gives up after
  `ActorHydrateTimeout`).

## A lost lock connection

What it does: every actor the replica hosted stops at once. Each of their
sessions answers "elsewhere" on every replica until the lost backend lets
its locks go (at once if the server heard the close; otherwise when the
replica's next lock connection terminates it, or the server's keepalives
reap it within `ActorLockServerReapTime`, 25 s at the shipped settings),
then rehydrates on its next command. The replica dials a new lock
connection in the background straight away. A replica shutting down never
counts a loss.

1. **One loss, then quiet.** Recovery is automatic; check the cause in the
   log line. A Postgres failover or restart explains it; so does a network
   blip between the replica and Postgres.
2. **Losses that repeat on one replica.** Read its network path to Postgres
   and the server's own log for terminated or timed-out backends. The lock
   connection's statements run under a bound; a server too slow to answer
   within it is presumed lost, so a saturated Postgres shows up here too.
3. **Losses on every replica at once.** Postgres itself: a failover, a
   restart, or a connection limit reached (`max_connections` must cover
   replicas times `NARVI_DB_POOL_MAX_CONNS + 1`, the budget the control
   plane logs at startup).

## A saturated query pool

What it does: every caller on the replica waits for a connection, so
requests slow down, worker claims fall behind and hydrations end
`unavailable` (the session is retried, not lost).

1. **Is it load or a leak?** A pool full while request and session counts
   are high is load: raise `NARVI_DB_POOL_MAX_CONNS` within the Postgres
   budget above, or add replicas. A pool full while traffic is low is
   connections held and not released: read Postgres's `pg_stat_activity`
   for this replica's long-running or `idle in transaction` backends.
2. **Is one query slow?** A slow query holds its connection for its whole
   duration; a few of them fill a small pool. Postgres's slow-query log, or
   `pg_stat_activity` ordered by `query_start`, names them.
3. **Is it only during a deploy?** A rolling deploy rehydrates many actors
   at once; the alert waits 10 minutes before firing so that a burst alone
   does not.

## Resilience scenario

§9.3 scenario 1 (control-plane pod killed mid-turn) and scenario 12
(rolling deploy) exercise rehydration; the Step 216 fix that moved the
locks off the pool has its own tests in
`internal/app/sessionactor/lockholder_*integration_test.go` (a lost
connection, a partition, recovery and redial).
