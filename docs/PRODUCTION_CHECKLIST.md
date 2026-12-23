# Production launch checklist

Every item here is grounded in something real and checkable — a config
value, a CI check, a running process's own observable state, or a drill
someone actually performed. Fewer, real items, not a complete-looking
table (the same discipline `docs/runbooks/README.md` already states for
runbooks): an item nobody can independently verify is decoration and does
not belong here.

## 1. `NARVI_ROLLOUT_MODE` is explicitly `cohort`

**Why this is item 1.** `platform.Config.RolloutMode`
(`NARVI_ROLLOUT_MODE`) defaults to `rollout.ModeOpen` when unset
(`internal/platform/config.go`) — deliberately, so Step 76 could land as
a behavior-preserving no-op. That default is exactly wrong for
production: `open` mode admits every repository named on any incoming
session-creation request unconditionally, the moment the deployment goes
live, with none of Step 76's per-repo enrollment gate (§32) actually
engaged. `docs/TECHNICAL_PLAN.md` §32 names this Step (78) as the one
that owns verifying the flip actually happened.

**Check.** On the running production process: `NARVI_ROLLOUT_MODE=cohort`
is set in its own environment (not merely in a config template file
nobody applied). Confirm behaviorally, not just by reading the env file:
attempt a session-creation request for a repository that is deliberately
NOT enrolled and confirm the channel-appropriate refusal from §32.5 (REST:
`403` "repository not enrolled"; GitHub: silent `200`, nothing posted;
Slack/Linear: an honest in-thread/agent-session denial). A boot with an
invalid value never reaches this point at all —
`platform.InvalidRolloutModeError` fails startup outright — so "the
process is running" already proves the value is either `open` or
`cohort`; this check is what distinguishes which one.

**Also confirm**: every repository that must keep working the moment this
flips has already been enrolled (§32.6, seed-manifest-only in v1) —
arming cohort mode with zero repos enrolled refuses every single new
session platform-wide, GitHub included (§32.9's own explicit warning).
Check via `repo_settings.sessions_enabled` for each repository in the
launch cohort, or the `seed.repo_setting_upserted` audit-log row the seed
tool wrote for each.

## 2. CI is green on the exact commit being deployed

Not "CI passed at some point on `main`" — the specific commit SHA this
deployment is built from. Confirm on GitHub: the `fast-checks` job (`go
build`, `go vet`, `golangci-lint`, `narvichecks`, `make
contracts-check`), the `checks` job (`go test -race ./...`), the
`test-integration` job (all four matrix groups)
and the `test-integration-postgres-floor` job (item 13) all green for that
SHA. `go test -race ./...` is where
`internal/ops`'s own `TestNoMetricDrift`, `TestEveryInstrumentIsRead` and
`TestNoGuideDrift` run: a green `checks` job is simultaneously proof that
every `deploy/observability/{dashboards,alerts}` entry names a metric the
code actually emits, that every metric the code emits is read by a
dashboard, an alert, an SLO or a runbook or excused in
`deploy/observability/unread.json`, and that every `docs/guides/*.md`
command maps to a real route or classifier-routing value, for THIS exact
commit.

## 3. The control plane boots cleanly against production config

**Check.** `GET /health` returns `200` from the deployed process, in the
target environment, with real production values for every `NARVI_*`
variable `platform.Config.Load` requires (`internal/platform/config.go`
— roughly 30 required variables: database URL, all three HMAC secrets,
GitHub/Slack/Linear app credentials and webhook secrets, the token
encryption key, the allowlist, the Modal credentials, the intent
classifier's own provider/model, ...). This single check is deliberately
NOT decomposed into one line per variable: `Load` already fails closed on
the first missing/invalid one (`errors.Join`-ing every problem found), so
a clean boot is simultaneously proof every one of those ~30 checks
passed — decomposing it further would be exactly the "an item nobody can
verify independently of the others" decoration this checklist avoids.
A clean boot also proves the embedded migrations applied successfully
(`applyMigrations` runs, advisory-locked, on every boot,
`cmd/control-plane/main.go`) — there is no separate manual migration
step to check — and that the server runs Postgres 16 or later, which boot
reads before the migrations (item 13).

**Specifically confirm `NARVI_STAGE=production`** (not `staging` left
over from a template) — `Load` accepts all three valid values equally, so
a clean boot alone does not prove this one; check it directly. Getting it
wrong weakens every auth cookie's own `Secure` attribute
(`internal/adapters/inbound/auth`'s own stage-gated cookie policy).

## 4. Each ingress surface's own webhook subscription actually reaches this deployment

A required `NARVI_*` webhook secret being set only proves the control
plane is READY to verify a real webhook — it does not prove GitHub's
App, the Slack App's Events API Request URL, or Linear's own webhook
config actually POINTS at this deployment's real
`NARVI_PUBLIC_BASE_URL`. Check each provider's own delivery log/test
button: GitHub App → recent webhook deliveries show `200`s; Slack App →
Event Subscriptions shows the URL verified (the one-time
`url_verification` handshake, `internal/adapters/inbound/slack/doc.go`);
Linear → the webhook shows recent successful deliveries. See
[docs/guides/slack.md](guides/slack.md#what-starts-a-new-session)/
[linear.md](guides/linear.md#starting-a-session)/
[github.md](guides/github.md#what-triggers-a-session-or-a-turn) for what
a real inbound event from each looks like once this is wired correctly.

## 5. The alerts in `deploy/observability/alerts/*.json` are actually evaluated somewhere

`internal/platform.SetupOTel` exports metrics and traces to **stdout
only** by default — an unset `NARVI_OTLP_ENDPOINT` is a fully supported,
byte-identical-to-before state, not a gap (Step 111, §33). Since Step
111, `cmd/control-plane/main.go` (never `cmd/sandbox-agent`, which cannot
reach one even if it wanted to — see `platform.Config.OTLPEndpoint`'s own
doc comment for why that is structural, not incidental) CAN point
`SetupOTel` at a real OTLP/HTTP collector by setting that var, in which
case both a `TracerProvider` and a `MeterProvider` export there instead of
stdout. Either way, the alert files' own schema
(`deploy/observability/alerts/`) stays deliberately backend-agnostic
(`internal/ops/schema.go`'s `PanelType`/`Alert` doc comments, precisely
because no backend is pinned): the alert rules committed to this repo are
correctly derived (see [`docs/SLOS.md`](SLOS.md) and each rule's own
`thresholdDerivation`) and CI-checked against real metric names
(`TestNoMetricDrift`, `TestEveryInstrumentIsRead`), but **evaluating** each rule's own
`condition` and paging someone is still the operator's own collector/
alerting backend's job, never this codebase's (§33.5 keeps §1's refusal
to pin a vendor).

Every control-plane process exports its own series, told apart by the
resource attribute `service.instance.id`, which it draws at each start and
logs as `service_instance_id` (technical plan §51.5). To read a pod's name
there instead, set `OTEL_RESOURCE_ATTRIBUTES=service.instance.id=<pod name>`
from the pod's own metadata: never one value for the whole deployment. The
conditions are written for that: `sum(...)` adds the replicas, `max(...)`
keeps the largest of a value each of them reads from the same rows, and "each
replica" means one evaluation a process.

**Check.** Four things, not one: (1) `NARVI_OTLP_ENDPOINT` actually points
this deployment's control plane at a real, reachable collector — an unset
value here silently leaves this whole item unmet, exactly as before Step
108, just no longer for lack of a code path; (2) the alerting backend
that collector feeds lists every alert of every file in
`deploy/observability/alerts/` (each file's `alerts[].name`; this item
names the directory rather than a count, which drifted), each pointed at
the correct routed on-call schedule (see [`docs/ONCALL.md`](ONCALL.md))
and its own `runbook`; (3) `service.instance.id` reaches that backend as a
label (a Prometheus-style one calls it `instance`) and holds as many values as
there are replicas: a collector that drops it merges the replicas' counters
into one that seems to restart at every export, and `WorkerStalled` can no
longer see a loop stopped on one of them; (4) the backend counts a series'
first point from the start time the export carries, not from that point: most
counters appear with their first event, and an alert on a single one
(`OutboxDeadLetterAny`, `TurnFalseFailureAny`) misses the first after each
start otherwise.

## 6. Uploads are either fully configured or deliberately out of launch scope

Uploads are feature-flagged entirely on `NARVI_OBJECT_STORE_ENDPOINT`
being set (`internal/platform/config.go`) — every upload route either
works end to end or refuses cleanly with nothing half-wired, but only if
this was a deliberate decision. Check: object storage is either (a)
fully configured (`NARVI_OBJECT_STORE_ENDPOINT`/`REGION`/`BUCKET` and
credentials all set, confirmed by a real mint→upload→confirm→fetch round
trip against production object storage) or (b) knowingly left unset for
this launch, with that decision recorded somewhere a later on-call
engineer investigating "uploads don't work" won't mistake for a bug.

## 7. The §32.9 rollback procedure has been drilled once against this deployment, not just read

A rollback procedure nobody has ever actually run is a plan, not a
capability. Check: someone has performed
`docs/TECHNICAL_PLAN.md` §32.9's own per-repository rollback drill
(flip one non-critical enrolled repo's `sessionsEnabled` to `false` via
the seed tool, confirm a fresh `@mention`/REST create against it is
refused per §32.5, confirm `session_rollout_refused_total` incremented,
then re-enroll it) against THIS deployment — not merely against a local
dev environment — before go-live. See [`docs/ONCALL.md`](ONCALL.md) for
the incident-time version of this same drill.

## 8. On-call coverage is real, not aspirational

Check: a named engineer is currently covering this deployment on
whatever paging rotation this organization uses, and that engineer has
actually read [`docs/ONCALL.md`](ONCALL.md) — the entry point this
checklist's own item 7 above, and every alert's own `runbook` field
(`deploy/observability/alerts/*.json`), point at.

## 9. `NARVI_SHADOW_MODE` is unset on this fleet, and no rolling change to it is planned

**Why this is here.** `platform.Config.ShadowMode` (`NARVI_SHADOW_MODE`)
is `docs/TECHNICAL_PLAN.md` §30.8's own deployment-level master switch
for platform shadow mode — read once per process at boot, forcing every
repository's egress shadow for the whole process regardless of what any
individual repository's own settings say. It is built for a
purpose-stood-up evaluation deployment that never serves real customer
traffic, not for a normal production fleet, and it is per-**process**
while a real fleet is multi-pod: changing it with a rolling restart
produces a mixed fleet in which a pod that has already picked up the new
value coexists, for the whole rollout window, with a pod still running
the old one. A shadow-to-live change made that way means a still-live pod
can really deliver an effect a shadow pod already enqueued — the exact
customer-visible leak this whole capability exists to prevent.

**Check.** On every process in this deployment's fleet: `NARVI_SHADOW_MODE`
is unset (or explicitly `false`) — confirm this on the actual running
environment, not merely a config template. If a shadow evaluation is
genuinely needed, it runs on its own, separately provisioned deployment
(§30.10's "minimal safe subset", `NARVI_SHADOW_MODE=1` plus the
credential-starvation and read-only-token work its own Steps add), never
as a value toggled on this one. A boot with an unparseable value never
reaches this point at all — `platform.InvalidShadowModeError` fails
startup outright — so, as with item 1's own `NARVI_ROLLOUT_MODE` check,
"the process is running" already rules out that failure mode; this item
is about the two values `strconv.ParseBool` DOES accept, `true` and
`false`, neither of which boot itself can distinguish from a deliberate
production choice.

## 10. The fleet's Postgres connections fit under `max_connections`

**Why this is here.** A control-plane replica opens its query pool
(`NARVI_DB_POOL_MAX_CONNS`, default 20) plus one lock connection that
holds every one of its session actors' advisory locks, whatever it hosts
(`docs/TECHNICAL_PLAN.md` §2, §5.1). No connection is held per session,
so the total is fixed by the fleet's shape, not by its load:
`replicas × (NARVI_DB_POOL_MAX_CONNS + 1)`, plus whatever else connects
to the same server (migrations run on boot through a short-lived
connection of their own, and any operator tooling). If it does not fit,
replicas fail to connect as they scale out — a failure no single replica
can see coming, since one process cannot know how many replicas there
are.

**Check.** On the production server: `SHOW max_connections;`,
`SHOW superuser_reserved_connections;` and `SHOW reserved_connections;`
(the server runs Postgres 16 or later, item 13). Confirm
`max_connections − superuser_reserved_connections − reserved_connections`
exceeds `replicas × (NARVI_DB_POOL_MAX_CONNS + 1)` with headroom, at the
fleet's maximum replica count (a rolling deploy briefly runs one extra
replica per surge slot). Each replica logs its own share at boot
(`narvi control-plane: postgres connection budget`, with
`replica_need`), and warns — never refuses — when even that one replica
does not fit.

To tell the lock connections apart from the pools: each reports an
`application_name` of `narvi-actor-locks-` followed by a nonce drawn
afresh on every dial, so a replica that redials shows a new name. Count
them with `application_name LIKE 'narvi-actor-locks-%'` in
`pg_stat_activity`, find the locks one holds in `pg_locks` by its pid, and
match it to its replica through that replica's
`sessionactor: lock connection established` log line, which carries the
same `application_name` and `backend_pid`.

**Also confirm** nothing between the control plane and Postgres is a
transaction-mode connection pooler: the actor locks are session-level
advisory locks, and a pooler that hands a backend to another client
between transactions would move them with it. Session-mode pooling, or
none, is required. Behind a session-mode pooler, three of its settings
matter too:

- **Its client-side TCP keepalives and user timeout** (PgBouncer:
  `tcp_keepalive`, `tcp_keepidle`, `tcp_keepintvl`, `tcp_keepcnt`, and
  `tcp_user_timeout`, in milliseconds). The lock connection asks the
  server for short keepalives on its end, and for a TCP user timeout of
  the same reap time (`ActorLockServerKeepalive*` in
  `internal/platform/timeouts.go`), but through a pooler that end faces
  the pooler: if a replica vanishes, only the pooler's own settings
  notice, and until they do the pooler keeps the backend holding that
  replica's session locks. Set the keepalives so their reap time,
  `tcp_keepidle + tcp_keepintvl × tcp_keepcnt`, lies above
  `ActorLockProbeInterval + ActorLockStatementTimeout` (11 s at the
  shipped values) and below `TimerClaimDuration` (30 s): the bounds
  `Validate` keeps the server side's own reap time within, for the same
  reasons. Below the floor, the pooler drops a cut-off replica's lock
  connection and resets its backend, releasing its locks to the other
  replicas, before that replica has found the loss and stopped its
  actors. Above the ceiling, a vanished replica's session locks outlive a
  timer's claim, so the first retry of those sessions' timers still finds
  them held. The server side's 10 s, 5 s and 3 (25 s) fit. Set
  `tcp_user_timeout` between the same bounds, for the same reasons
  (25000 fits): the keepalives only reap a connection with nothing in
  flight. Linux sends no keepalive probe while data it sent is
  unacknowledged, so a replica lost while the pooler's reply to one of its
  lock statements was in flight is otherwise dropped only when TCP's
  retransmissions give up — about 15 minutes at Linux's default
  `tcp_retries2` — its session locks held all the while. PgBouncer's
  default, 0, leaves it at that, and no other replica ends that backend:
  only the lost replica's own next lock connection would.
- **Its client idle timeout** (PgBouncer: `client_idle_timeout`). Leave it
  at 0, its default, or above the same floor: a lock connection sits idle
  between probes, and a pooler that closes an idle client resets its
  backend all the same.
- **How it passes `application_name` on.** It must set each client's own
  `application_name` on the backend it links, as PgBouncer does (the
  parameter is one it tracks). The first lock connection a replica dials
  after a loss terminates the lost connection's backend if it still runs
  that connection's session, found by the lost connection's own name;
  behind a pooler that left a reused backend under an earlier client's
  name, it could end another replica's live lock connection instead. To
  check: through the pooler, connect twice in turn with different
  `application_name` values, and confirm
  `SELECT current_setting('application_name')` returns each connection's
  own.

## 11. GitHub outbound is declared as intended

**Why this is here.** Whether this deployment calls GitHub as its bot
(`NARVI_OUTBOUND_ENABLED`, `docs/TECHNICAL_PLAN.md` §12.5) is a separate
axis from whether it mounts the GitHub webhook (`NARVI_INGRESS_ENABLED`).
Every review verdict, comment, label, check run, commit status, sentinel
or description rewrite, auto-merge and release-manifest check goes out
through it, and so do the live pull request reads behind the review
screens and the decision inbox's reads of base branches' required checks;
with it off, none of them happens, and the inbox shows no pull request as
ready to merge (it still offers Merge on a pull request that meets
everything else, and that click reads the requirements with the person's
own token, and merges or names the unmet check). Left unset it follows GitHub
ingress, so a deployment that never narrowed ingress has it on without
saying so, and one that did narrow ingress had to declare it to boot at
all -- and neither value is exactly how such a deployment ran before
(§12.5's "Migrating a deployment that narrowed ingress" lists what each
changes). What boot cannot tell is whether the value declared is the one
this deployment is meant to have, or whether the bot token behind it
actually works.

**Check.** The boot log carries one line, `narvi control-plane: GitHub
axes`, with `ingress`, `outbound` and `outbound_credential`: confirm
`outbound` is what this deployment intends (`true` with `bot token` for
a deployment that posts reviews).

Then, with it on, confirm the credential works end to end -- **on a
repository promoted to live**, and nowhere else. Every repository is in
§30 shadow mode until it is promoted (`repo_settings.live_egress_enabled`,
false by default; promoted by `POST
/api/repos/{owner}/{repo}/shadow-ledger/activate` or the seed manifest's
`liveEgressEnabled`), and a write made in shadow is recorded to the
ledger without GitHub ever being called -- with a wrong or revoked token
too. `GET /api/integrations` cannot tell the two apart: a shadow-ledger
row also reads `lastOutboundStatus` `delivered`, so that field does not
count for this check. After a real review on the promoted repository,
read the outbox itself:

```sql
SELECT kind, status, delivered_to_ledger, attempts, last_error, delivered_at
FROM outbox
WHERE kind LIKE 'github%'
  AND payload->>'owner' = '<owner>' AND payload->>'repo' = '<repo>'
ORDER BY created_at DESC
LIMIT 10;
```

The check passes only on a row with `status = 'delivered'` AND
`delivered_to_ledger = false` -- a call GitHub actually accepted. A row
with `delivered_to_ledger = true` is a shadow write and proves nothing
about the token; a `pending` row with a `last_error` naming a 401 means
the bot token is wrong or revoked, and every GitHub outbound kind on
every live repository will retry and dead-letter the same way
([outbox-delivery.md](runbooks/outbox-delivery.md)). This axis is not
§30's shadow mode (item 9): it decides whether GitHub is called at all,
and each repository's own live/shadow setting still decides, per write,
whether it is sent or recorded -- which is exactly why the check needs a
live repository.

## 12. A control-plane rolling deploy finishes within 30 minutes

**Why this is here.** During a rolling deploy an older pod can claim a
session timer a newer pod armed, of a kind the older binary does not know.
It keeps such a timer at the claim cadence for `UnknownTimerGrace` (1 hour)
after its last arm, then backs it off to every `UnknownTimerBackoff`
(10 minutes), and deletes it `UnknownTimerDeleteAfter` (24 hours) after its
last arm (`docs/TECHNICAL_PLAN.md` §2). The grace is sized against
`RollingDeployCeiling` (30 minutes, `internal/platform/timeouts.go`), and
nothing enforces that ceiling: a Deployment's `progressDeadlineSeconds`
only bounds the gap between two progress events, flags a rollout that
exceeds it without stopping it, and does not time a paused rollout. The
shipped `deploy/control-plane/deployment.yaml` (2 replicas, Kubernetes'
default rollout) is replaced within 20 minutes unless Kubernetes flags it,
which `internal/ops` checks; a larger fleet can take about 10 minutes per
replica without ever being flagged. A deploy that outlasts the ceiling
costs a newer kind's timers up to a backoff of latency, and one that leaves
mixed versions for a day loses them.

**Check.** The deploy pipeline waits on the rollout with a bound no longer
than the ceiling, and treats reaching it as a failed deploy to finish or
roll back -- for example `kubectl rollout status
deployment/narvi-control-plane --timeout=30m`, whose non-zero exit fails
the pipeline. No rollout is left paused with pods of two releases running.

## 13. The server runs Postgres 16 or later

**Why this is here.** The control plane runs on Postgres 16 or later, and
is tested on 17. Every subcommand reads the server's `server_version_num`
first and refuses an older server, naming both versions
(`platform.MinPostgresServerVersionNum`, `internal/platform/postgres.go`;
`docs/TECHNICAL_PLAN.md` §1 and §5.1): `serve` and `seed` before they
apply the migrations, and `routes` before it builds the router, which
reads the database and, in a binary composed with extension modules,
applies each module's own migrations. The code depends on the floor:
item 10's connection budget reads `reserved_connections`, which exists
from 16 on, and the lock connection waits for a lost connection's backend
to end when it terminates it (`pg_terminate_backend` with a timeout, from
14 on). An operator choosing a managed Postgres chooses against this
floor, before provisioning.

**What is tested.** Every Postgres-backed suite is tested on 17. CI runs
three of them on the floor as well, in the
`test-integration-postgres-floor` job (`make
test-integration-postgres-floor`, whose image `internal/ops` holds to the
floor): the postgres adapter's whole suite (every store's queries, every
migration up and down), the lock connection's tests, and boot's own reads
of the server. Every other suite runs on 17 only.

**Why this floor.** A default, not a measurement: item 10's budget needs
`reserved_connections`, and 14 reaches the end of its support in November
2026. No document named a floor before this item; item 10 read only
"and, on Postgres 16 or later, `SHOW reserved_connections;`" --
a condition that allowed an older server. Boot's refusal let two fallbacks
go: the budget's read of `reserved_connections` as 0 on a server before
16, and a terminate that only signalled a lost connection's backend on a
server before 14. Lowering the floor means restoring the fallbacks the
lower version needs, and running the three suites above on it first.

**Check.** A clean boot (item 3) proves it: an older server never gets
past the refusal. Before provisioning, read the offering's major version
on a server of the same plan (`SHOW server_version;`).


## 14. The sandbox provider gives every sandbox at least `ProviderHardCap`

**Why this is here.** The control plane never tells its sandbox provider
how long a sandbox may live: neither adapter's create or restore request
carries a lifetime. It assumes one instead. When a claim spawns or
restores a sandbox, it stamps the sandbox row's `lifetime_deadline_at`
at the database's time plus the session kind's lifetime
(`SandboxLifetimeFor`, `internal/platform/timeouts.go`;
`docs/TECHNICAL_PLAN.md` §35.2), before the provider is called. Each
kind's lifetime is held at or below `ProviderHardCap` (2 hours), the one
lifetime `timeouts.go` asserts of a provider (§5.4), and today both kinds
equal it. So the recorded deadline is never later than the provider's
own only if the provider really lets every sandbox run at least that
long, counted from no earlier than its create or restore call. Nothing
in this repository can read the provider's limit.

The pre-dispatch runway gate (§35.3) acts on the recorded deadline.
Before a turn is dispatched to a live sandbox with less than
`min(RotationRunwayFloor, lifetime/6)` of it left (13 minutes at the
shipped values), the sandbox is rotated -- snapshotted, replaced, and
restored under a new gen with a fresh deadline -- and one past it whose
agent has gone silent is suspected, given the terminal grace any silence
gets, and restored if no sign of life comes. So a provider that ends
sandboxes sooner than assumed makes every recorded deadline late, and the
gate dispatches onto a sandbox the row says has runway -- the failure §35
exists to prevent. The gate relies on the deadline from the first turn,
so check it before deploying.

A provider that lets a sandbox run longer than `ProviderHardCap` is safe,
and the longer limit goes unused: the gate reads the recorded deadline,
not the provider's, so every sandbox that still has turns queued is
rotated about 13 minutes before its 2-hour estimate, at the first turn
queued for it after then, and that turn waits for a snapshot, a restore
and the replacement's boot. A sandbox that outlives its estimate is not
cut short while its agent is still heard from: a snapshot and a push in
progress are waited for, then it is rotated through its own snapshot, so
no work is lost. Only a sandbox past its estimate whose agent has been
silent `SteadyHeartbeatBudget`, and stays silent through its terminal
grace, is replaced. Using a longer limit
means raising `ProviderHardCap`, `SandboxLifetime` and
`ReviewSandboxLifetime` in `timeouts.go`, in a release, once the provider
guarantees it.

**Check.** In the provider's own configuration or documentation for the
account this deployment uses, read the longest a sandbox may run and the
instant that is counted from, and confirm it is at least `ProviderHardCap`
counted from the create or restore call. If it is shorter, do not deploy:
`ProviderHardCap`, `SandboxLifetime` and `ReviewSandboxLifetime` are
compiled defaults (`DefaultTimeouts`), so lowering them to the provider's
limit is a change to `timeouts.go` and a release, which `Validate` checks
at boot.
