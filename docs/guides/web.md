# Web guide

The web surface is Narvi's own browser-facing REST API (`spawnSource:
"web"`) — every route below is under `/api/...` except the sign-in routes
(GitHub OAuth, generic OIDC SSO, and the public sign-in-capabilities probe)
and the live session WebSocket, both listed in their own sections. Every
request (except sign-in itself) is authenticated by the
`narvi_auth_session` cookie either `GET /auth/github/callback` or
`GET /auth/oidc/callback` mints (an OAuth/OIDC redirect, never a
client-initiated `POST` — see the machine-checked block below); a request
with no valid cookie gets `401`.

Two things this guide deliberately does **not** cover — see
[README.md](README.md#what-this-check-cannot-catch) for why: the
per-automation inbound-webhook trigger
(`POST /webhooks/automations/{automationID}`), and the sandbox-agent-only
bearer-authenticated routes under `/sessions/{sessionID}/...` — those are
machine-to-machine plumbing, not something a human using the web app ever
calls. `GET /sessions/{sessionID}/ws` (below) is a different case: it is
NOT on that excluded list — it is the real, human-facing live-stream
connection this guide documents.

## Sign-in

```json narvi-command
{"name": "Sign in with GitHub", "route": "GET /auth/github/login"}
```

```json narvi-command
{"name": "GitHub OAuth callback (completes sign-in)", "route": "GET /auth/github/callback"}
```

```json narvi-command
{"name": "Sign in with SSO (OIDC)", "route": "GET /auth/oidc/login"}
```

```json narvi-command
{"name": "OIDC callback (completes sign-in)", "route": "GET /auth/oidc/callback"}
```

```json narvi-command
{"name": "Sign-in capabilities probe (whether OIDC SSO is configured for this deployment; public, unauthenticated)", "route": "GET /auth/capabilities"}
```

```json narvi-command
{"name": "Sign out", "route": "POST /auth/logout"}
```

**Negatives.** GitHub OAuth and generic OIDC SSO are the *only* two
sign-in methods — there is no password, no magic-link login, and no
other OAuth provider. `GET /auth/oidc/login`/`GET /auth/oidc/callback`
are always mounted, but refuse every request with `503` unless this
deployment configures
`NARVI_OIDC_ISSUER`/`NARVI_OIDC_CLIENT_ID`/`NARVI_OIDC_CLIENT_SECRET`
(all-or-none) — mirroring the cloud-identity discovery routes' own
identical "fail closed when unset" behavior below, rather than the route
not existing at all; `GET /auth/capabilities` reports
`oidcConfigured: false` in that case, and the sign-in view keeps its SSO
button disabled. Signing in via
either provider requires a **verified** email — GitHub's own
primary/verified `/user/emails` entry, or the OIDC ID token's own `email`
claim with `email_verified` strictly `true` (absent, `false`, or any
non-boolean value is refused, never trusted) — matching this deployment's
own allowlist (`NARVI_ALLOWED_EMAIL_DOMAINS`/`NARVI_ALLOWED_GITHUB_ORGS`/
`NARVI_ALLOWED_EMAILS`; GitHub org membership is a GitHub-only mechanism,
not available to an OIDC sign-in). An account that matches none of the
allowed mechanisms is refused sign-in outright, with no self-service way
to request access — an admin has to widen the allowlist or add the person
to `NARVI_INITIAL_ADMIN_EMAILS`. A brand-new user's role always starts at
**viewer** (§13.3's own lowest role) unless they're on the admin allowlist
— nobody self-elevates. A verified email that already matches an existing
user (by primary email or another linked identity's own verified email)
merges onto that SAME account instead of creating a second one — the
identical graph-merge rule §13.2 already applies to Slack/Linear identities.

```json narvi-command
{"name": "Consume an identity-link magic link (posted privately in a Slack/Linear reply, never a real sign-in route)", "route": "GET /auth/identity-link/{nonce}"}
```

This route is **not** a second way to sign in — it is what a Slack/Linear
identity-linking notice's own private link points at, one-time-use,
short-lived (`platform.Timeouts.IdentityLinkPromptTTL`, 24h), and it only
ever *links* a Slack/Linear identity onto an already-signed-in-or-signing-
in GitHub account.

## Sessions

```json narvi-command
{"name": "Create a session", "route": "POST /api/sessions"}
```

Requires **member role or above** (§13.3: viewer can view but never
create). The request body's `repos` field is always a list — never a
single repo, even for a one-repo session (`docs/TECHNICAL_PLAN.md`'s own
"repos are always a list" invariant). An optional `planMode` boolean
picks plan-vs-build for the session's very first turn — **this is the
one and only way the web surface picks Mode**: unlike Slack/Linear/GitHub,
a web-created session's routing decision is recorded with `source:
"explicit"`, never `"classifier"` — the LLM intent classifier is never
invoked for a REST-created session at all. The body's `spawnSource`
must be `"web"`; any other value is refused with `400` before anything is
written. The session records `web` — or `mcp` when the request is an MCP
app's `narvi_create_session` call, which reaches this same route (see
[mcp.md](mcp.md)); the server decides that from how the request was
authorized, never from the body.

Every repository in `repos` must be readable with your own GitHub
account, and one this deployment knows and has not revoked. Your account
is what pushes the session's branch and opens its pull request, so a
session it cannot read could not deliver. Reading is enough: push access
is not required (GitHub itself refuses a push your account may not make).
This is checked when the session is created, not again when you send it
a turn. No refusal creates a session. In the order the server checks:

1. The request's shape, before GitHub is asked anything: `400` naming the
   field for a malformed name, URL or branch; `400` `repos[j].name:
   duplicates repos[i].name` for two repositories with the same checkout
   `name`; `400` `repos[i].url: ...` for a repository on `github.com`
   whose owner or name GitHub could not hold (an owner is 1 to 39
   letters, digits, hyphens or underscores; a name is 1 to 100 letters,
   digits, dots, hyphens or underscores, and neither `.` nor `..`; the
   path holds no percent-encoded character).
2. Your GitHub account, once, if there is a repository to ask GitHub
   about (a repository on `github.com` before the first URL that names
   none): `403` `starting a session on a repository needs a GitHub
   account linked to you; sign in with GitHub to link one, then retry`
   when no GitHub account with a usable token is linked to you.
3. Each repository in request order, the first refusal answering (a
   repository named twice is asked about once):
   - a URL that names no repository on `github.com` is not asked about:
     it is refused with `403` `repository not entitled: <url>` (step 4),
     and the repositories after it are not checked here;
   - `403` `GitHub refused your authorization; sign in with GitHub
     again` -- GitHub refused your stored token;
   - `403` `repository not available to you: owner/repo` -- your GitHub
     account cannot read it, whether this deployment knows the repository
     or not;
   - `503` `could not check your access to owner/repo on GitHub; nothing
     was created` -- GitHub did not answer in time, limited your
     requests, answered something that says nothing about the
     repository, or has been failing for this deployment in the last
     two minutes, or checking every repository took longer than 45
     seconds; retry later.
4. Then, for the repositories you can read: `403` `repository not
   entitled: owner/repo` when this deployment does not know one yet (it
   knows a repository once the bot has been mentioned on one of its pull
   requests), or `403` `repository entitlement revoked by an
   administrator: owner/repo`.

GitHub's answer about your access to a repository is kept for up to 10
minutes, so access you have just been given or lost on GitHub can take
that long to show here. A retry with an `idempotencyKey` you already used
answers from the session it created, without checking again.

An optional `runtime` names the agent runtime the session runs on, for
good (`opencode` or `pi`). Leaving it out, or naming the deployment's
default, uses the default. Naming another runtime is an admin's act: any
other role is refused with `403` naming the runtime, before anything else
about it is checked, and nothing is written. An unknown runtime, one this
deployment does not offer (pi while `NARVI_PI_DEFAULT_MODEL` is unset), or
one that cannot serve the request (plan mode it does not declare, a
`modelId` or `buildModelId` it cannot run) is refused with `422` naming
the runtime and the capability or the model, and nothing is written. The
idempotency comparison counts `runtime`, so a retry naming another runtime
is refused with `409`.

An optional `idempotencyKey` (a UUID you choose) makes a create safe to
retry: sending the same key again with the same request answers `200` with
the session the first request created, as it is now, and creates, audits
and starts nothing more. Requests are compared by what they ask for, not by
how the JSON is written: key order, spacing, and an optional field left
out or given the value that means the same (`null`, `false`, `[]`) make no
difference. The same key with a different request is refused with `409`.
A key is yours alone — another user's identical key is a different key —
and yours across this route and your MCP apps' `narvi_create_session`
([mcp.md](mcp.md)): a key an app already used is refused here with `409`,
and the other way round. The key is written as 8-4-4-4-12 hexadecimal
digits, in either case (both are one key); any other spelling is refused
with `400`. Without a key, every request creates a session, as before.

```json narvi-command
{"name": "List sessions", "route": "GET /api/sessions"}
```

```json narvi-command
{"name": "Get a session", "route": "GET /api/sessions/{sessionID}"}
```

A session's `status` is worked out again each time a turn finishes —
`created` until one has, `active` if another turn was still waiting or
running at that moment, otherwise that turn's outcome: `completed`,
`failed` or `cancelled`. It is not updated when a turn is queued or
starts, so it does not tell you whether the session is busy: a turn can
wait and run under any of those five values. The status route answers
that instead. Its `activity` is `queued` (a turn waits, including while a
sandbox starts), `running`, `delivering` (the last turn is done, and its
branch is being pushed and its pull request opened), `scheduled` (nothing
queued, running or being delivered, but the server holds work that may
start a turn on its own and has not yet started or dropped it: an
automatic re-review after a push to the pull request, while the
repository has opted in and the pull request still has automatic
re-reviews left, or a release pull request's manifest check, which can
add a composition review), `awaiting_approval` (nothing
queued, running, being delivered or scheduled, and a plan or a workflow
step waits for a person, or a custom workflow stopped and handed its run
to a person — until a turn is created on the session after that; a turn
sent before it, even one that runs or ends afterwards, does not close
it), `idle` (no turn yet) or `finished` — a queued or running turn is
never reported as idle or finished, and `settled` is true only for
`idle`, `awaiting_approval` and `finished`.

One known limit: when a pull request's review session pushes its work to
that pull request's own branch, the automatic re-review that push causes
is set up only when GitHub's notice of the push arrives. Until then the
session can read `finished` and `settled`; once it arrives, `scheduled`,
then `queued` and `running` when the re-review starts. The same happens
when the push reached GitHub but the sandbox reported it as failed.

A pull request that a delivery opens is listed before `delivering` ends,
except when two pushes overlap: a sandbox tracks one delivery at a time,
so if a later turn finishes before an earlier turn's push has reported
back, the earlier push's pull request ends the later delivery, and the
later pull request can appear after `finished`. `delivering` can also end
with no pull request at all: the push failed or could not be sent, the
pull request could not be opened (its creator can no longer open one,
their GitHub token no longer works, or GitHub refused it), or ten minutes
passed with no word from the push. So `finished` with no pull request and
no failed push does not mean one is listed. It also says how many turns
wait, which turn is running, what waits for a person and since when, how
the last finished turn ended, and `suggestedDelaySeconds`: how long to
wait before asking again (2 to 300 seconds). It never carries the
session's events — read those, a page at a time, from the events route.

To wait for a session instead of asking again and again, add
`?waitSeconds=N`: the route reads the status at once and then about
every second, and answers as soon as `settled` is true — or, once N
seconds have passed (25 at most), with the latest status. A queued,
running, delivering or scheduled session never ends the wait early. The
answer is the same status with a `wait` object: its `reason` is
`settled`, `timeout` (still not settled — wait again), `interrupted`
(the server is restarting — wait again) or `capacity` (the server that
took the request already runs two of your waits from the browser, four of
yours in all — your MCP clients' included — or 32 from everyone, so this
one read the status once and answered at once), and `waitedMs` says how
long it waited. No `waitSeconds`, or `0`, is the plain read; a
negative or malformed value is refused.

```json narvi-command
{"name": "Get what a session is doing now, and when to ask again", "route": "GET /api/sessions/{sessionID}/status"}
```

The result route says what a session has produced. `lastRun` is the
last turn that ended: how it ended (and why, when the session's own
recorded reason can only be that turn's), when it started and finished,
what it cost, and a `summary` — the turn's final text, copied as the
agent wrote it, cut at 4,000 characters with `truncated` set. It is
never written by a model; the whole text stays in the events route.
`activity` is the status's, from the same moment, so you can tell
whether the session can still change the result.

`pullRequests` lists the pull requests the session opened, and
`reviewedPullRequest` the one it reviews, if it is a pull request's
review session. `reviewScope` says which of these apply — `none` means
there is nothing to review, which is not the same as a clean review.
`excludedPullRequests` lists, apart, the session's pull request records
that are not pull requests it opened, each with a `kind` and a
`reason`: `shadow_suppressed` when the repository was in shadow mode, so the pull
request was never created, and `unreadable` when the record could not
be read. They never make the rest of the result fail.
Each pull request carries its `review`: `absent` (never reviewed),
`in_progress` (a review is running), `not_assessed` (the latest review
ended without a verdict; an older one, if any, is in
`supersededVerdict`, and is not the answer) or `assessed`, with the
verdict. An assessed verdict has a `freshness`, checked against GitHub on
every read, the same check a merge makes: `current` (the pull request
still matches what was reviewed), `stale` (it has moved on — a new push,
a changed base, or an older policy — with the reason), `unconfirmed` (it
could not be checked, or the verdict predates the details needed to
check it, or GitHub did not answer in time, with the reason) or
`not_applicable` (no assessed verdict, or the pull request is merged or
no longer open). A verdict is never `current` unless GitHub confirmed it
during that read. Because every read asks GitHub again,
`suggestedDelaySeconds` says how long to wait before the next one. It
stays short while the session can still change the result, and while
the review of a pull request it opened is still to come — running,
queued, or due to run again — since the result then changes on its own.
To learn when a session settles, wait on its status instead. The result
never carries the session's events.

```json narvi-command
{"name": "Get what a session produced, and its review verdicts", "route": "GET /api/sessions/{sessionID}/result"}
```

```json narvi-command
{"name": "List a session's events", "route": "GET /api/sessions/{sessionID}/events"}
```

```json narvi-command
{"name": "List a session's artifacts", "route": "GET /api/sessions/{sessionID}/artifacts"}
```

A session's turns, oldest first, each with the model, effort and plan
mode it was dispatched with and the agent runtime and version that ran
it, as the turn recorded them at dispatch: a runtime that was never
recorded (a turn dispatched before turns recorded it) reads `null`, never
a guess, and a turn that never ran has no dispatch time, prompt messageId
or runtime. Readable by whoever may read the session; at most 500 turns,
the newest, with `truncated` set when older ones are left out. The
timeline's line under each turn ("pi 1.8.0 · model · effort") comes from
it.

```json narvi-command
{"name": "List a session's turns, with the model and runtime each ran on", "route": "GET /api/sessions/{sessionID}/turns"}
```

A turn's model steps, each with its manifest: the units its request held
when the model was called (Narvi's and pi's own text, the tool
declarations, skills, instruction files, ADRs, files read, tool results),
each by kind, origin and version, and the decision the step took, its tool
calls normalised to a class and a target. No text is kept: a path is shown
as written, a file by its git id, and a command line, an edit or a tool's
result only as an HMAC under the deployment's `NARVI_TRACE_KEY` (or not at
all when it is unset, `keyed: false`). Presence comes as each step's delta,
the units that entered and left, with `complete` saying whether the step's
listing can be rebuilt from its lane. Only a pi turn records steps; a turn
on OpenCode has none, and `trace` says which: `declared` on pi,
`not_declared` on OpenCode. Readable by whoever may read the session; at most
1000 steps, the first, with `truncated` set when later ones are left out.

```json narvi-command
{"name": "List a turn's steps, with what each step's context held and the decision it took", "route": "GET /api/sessions/{sessionID}/turns/{turnID}/steps"}
```

A model step's exact provider request, where every repository of the
session has the request store on (below): the bytes the step sent, base64
in `body`, rebuilt from the turn's stored segments and checked against
each segment's sha256 and the request's, with its labelled `spans` (a
system section, a tool declaration, a message's block) as byte ranges.
When the request is not here, `state` says why: `not_stored` (with a
`reason`: the store was off, nothing came for the step, the request was not
cut into spans, the turn had stored its 64 MiB, or a segment never arrived
whole), `deleted` (the store was turned off since), `expired` (14 days after
its turn ended) or `unreadable` (no `NARVI_TRACE_KEY`, another key, or bytes
that do not match). Readable by whoever may read the session, not audited;
a step the session has no record of answers `404`.

```json narvi-command
{"name": "Read a step's exact provider request", "route": "GET /api/sessions/{sessionID}/steps/{stepID}/request"}
```

```json narvi-command
{"name": "Mint a live-session WebSocket token", "route": "POST /api/sessions/{sessionID}/ws-token"}
```

```json narvi-command
{"name": "Open the live session WebSocket", "route": "GET /sessions/{sessionID}/ws"}
```

**Negatives.** The WS connection must send its own `subscribe{token,
clientId}` frame within `platform.Timeouts.ClientSubscribeTimeout` (30s)
of connecting, or the server closes it (code `4001`, "re-auth required").
The minted token expires after `platform.Timeouts.WSTokenTTL` (2 min):
mint one right before each connection; a token presented after that is
refused (code `4002`, "token expired") and needs a fresh mint. The mint
answers `403` to a caller who may not read the session. At `subscribe`,
and every `platform.Timeouts.ClientWSAccessRecheckInterval` (60s) while
the connection is open, the server checks again that the token's user
may still read the session: a no closes the connection with `4001`
("re-auth required"), even after `subscribed`, and a check the server
cannot make closes it with `1011`; either way, mint again and reconnect.
The server pings every
`platform.Timeouts.ClientWSPingInterval` (30s); an unanswered ping closes
the connection (code `4003`, "idle timeout"). A `fetch_history` frame
sent more than once per `platform.Timeouts.ClientFetchHistoryMinInterval`
(250ms) on the same connection is logged and dropped — the connection
stays open, but that one request is silently ignored.

## Turns (prompting an existing session)

```json narvi-command
{"name": "Add a turn (send a prompt) to a session", "route": "POST /api/sessions/{sessionID}/turns"}
```

**Negative — the busy behavior is REST-specific.** If the session already
has a non-terminal turn (`Pending`/`Dispatched`/`Processing`), this
endpoint refuses with **`409 Conflict`** (`CreateTurnPolicy.RejectIfOpen`,
`internal/adapters/inbound/httpapi/turn.go`) — it never silently queues a
second turn behind the first, and it never silently drops your message
either. This is deliberately different from every other surface: Slack
and Linear *drop* a message sent to a busy session (an honest in-thread
"still working" reply, nothing queued — see [slack.md](slack.md) /
[linear.md](linear.md)), and GitHub *always* queues a backlog turn behind
the current one, never refuses (see [github.md](github.md)). A web client
that gets a `409` here has to retry once the in-flight turn actually
finishes — there is no built-in queuing to fall back on.

**Negative — an awaiting-approval plan can also produce this `409`, with
one exception.** If `planMode` is `false` and the session has a plan in
`plan.StatusAwaitingApproval`, this same endpoint refuses with `409`
again (same core, a different message) — UNLESS the `plan_followup`
classifier reads the prompt as a confident amendment, in which case the
turn is silently promoted to a real plan-revision turn instead of being
refused. This is the exact same `createTurnLocked` mechanism
[slack.md](slack.md)'s own "Plan mode" section documents in full — it is
not Slack-specific, it is shared by every surface this core serves,
including this REST endpoint.

**Negative: a turn the session's runtime cannot serve.** The model the
turn will run on (your `modelId`, or the model a workflow step names in
its place) when the session's runtime cannot run it (its catalogue does
not list it, or it does not run the provider), or `planMode` on a runtime
that does not declare plan mode, is refused with `422` naming the runtime
and the model or the capability, before anything is queued. The turn would otherwise be refused
when it is dispatched.

## Stopping a session

```json narvi-command
{"name": "Stop a session and every session it started", "route": "POST /api/sessions/{sessionID}/stop"}
```

No body. Answers **`202 Accepted`** with `StopSessionResponse`
(`sessionId`, `requestedAt`, `reachedSessionIds`, `openTurns`): the request
is written, not yet done. Every turn open at that instant is cancelled — a
queued one at once and never dispatched, a running one through the
sandbox's own `stop`, or once `platform.Timeouts.StopGrace` (30s) has
passed if the agent does not answer. When the agent answers, the sandbox
is kept and idles out. When it does not, that sandbox is stopped and your
next turn starts on a new one, restored from the last snapshot where there
is one, so what the stopped turn changed in the workspace since that
snapshot is not carried over. A sandbox still pushing an earlier turn's
work and opening its pull request is not stopped before that is done, for
at most `platform.Timeouts.MCPStatusDeliveryWindow` (10 minutes). The
stopped turn is cancelled all the same, once the grace has passed, and
nothing is pushed for it; a prompt you send meanwhile is accepted, waits,
and runs on the new sandbox. Every session it started is stopped
the same way (`reachedSessionIds`), and a new child of it is refused until
you resume it. Poll `GET /api/sessions/{sessionID}/status` to watch it
settle.

The session's status follows its last turn, as always: it reads
`cancelled` when that turn is one the stop cancelled. A session with
nothing open when you stop it keeps its status, and a turn that completed
before the stop reached it stays completed. A stop does not undo what
already happened: that turn keeps its push and pull request, and a plan
awaiting approval stays awaiting approval. While the stop stands, a
workflow run the session is in ends `cancelled` when its running step
ends, instead of moving on to its next step. A step waiting for your
decision keeps waiting: approving or revising it
(`POST /api/workflow-runs/{runId}/steps/{stepRunId}/decide`) resumes the
session, and the run goes on; rejecting it ends the run `failed` and
leaves the stop standing. A stop is not an archive either — the next
prompt you send (`POST /api/sessions/{sessionID}/turns`), approving the
session's plan, or approving or revising a workflow step runs normally
and resumes the session.

Repeating the request is not a no-op: it flags whatever is open at that
moment, a turn you created since the first request included, which then
stops too, and it writes its own audit entry. `requestedAt` is that
request's own instant, and a re-review that a push scheduled since your
previous stop is called off, as one scheduled before it was.

**Negatives.** A malformed id answers `400` and an unknown session `404`,
as `GET /api/sessions/{sessionID}` does. A member may stop only a session
they created or joined, and never a pull request's review session, which
every review of that pull request shares (`403`); a viewer may stop none.
An admin or maintainer may stop any session. If a session the stop
reached could not be written, the answer is `500` with a body saying to
repeat the request: what was written stands, and repeating the request
reaches the rest, flagging, as above, whatever is open by then. Any other
`500` (`internal error`) wrote nothing, and repeating it is safe too. Once
the session named is stopped, your connection dropping does not cut short
the stop of the sessions it started.

## Plan mode

```json narvi-command
{"name": "List a session's plans", "route": "GET /api/sessions/{sessionID}/plans"}
```

```json narvi-command
{"name": "Approve a plan", "route": "POST /api/sessions/{sessionID}/plans/{planId}/approve"}
```

```json narvi-command
{"name": "Reject a plan", "route": "POST /api/sessions/{sessionID}/plans/{planId}/reject"}
```

Approving/rejecting requires §13.3's `approve_plan` action — own/joined
sessions for member and above, ANY session for maintainer/admin; viewer
never. This is the exact same `httpapi.DecidePlan` core every surface's
own approve/reject path (Slack buttons and typed keywords, Linear typed
keywords, the "Request changes" modal) calls — a plan decided first on
one surface is decided everywhere; a later attempt on another surface
sees (and is told) the outcome the first attempt already produced, never
a second, conflicting decision.

## Review

```json narvi-command
{"name": "Re-trigger a review", "route": "POST /api/sessions/{sessionID}/review/retrigger"}
```

```json narvi-command
{"name": "Rebut a review finding", "route": "POST /api/sessions/{sessionID}/review/findings/{identityHash}/rebut"}
```

```json narvi-command
{"name": "Apply a review finding's suggested fix", "route": "POST /api/sessions/{sessionID}/review/findings/{identityHash}/apply-suggestion"}
```

```json narvi-command
{"name": "Get a session's code-review readout", "route": "GET /api/sessions/{sessionID}/review"}
```

**Negative.** Re-trigger/rebut/apply-suggestion all require maintainer
role or above (§13.3: "Edit review verdicts; re-trigger reviews ...
admin/maintainer" only) — a member or viewer gets `403`, even on a
session they created or joined. This is stricter than plan approval on
purpose: an ordinary member can approve their own plan, but cannot
re-open or rebut a review verdict. The readout GET carries no extra RBAC
beyond session visibility — a viewer may read it.

## Release review

The dedicated release-review screen (§12.2 item 9): a read model plus
three composition-finding actions over the same underlying
`release_manifest_checks` row.

```json narvi-command
{"name": "Get a session's release-manifest readout", "route": "GET /api/sessions/{sessionID}/release-manifest"}
```

```json narvi-command
{"name": "Block a release on a composition finding", "route": "POST /api/sessions/{sessionID}/release-manifest/block"}
```

```json narvi-command
{"name": "Acknowledge a composition finding and ship anyway", "route": "POST /api/sessions/{sessionID}/release-manifest/acknowledge"}
```

```json narvi-command
{"name": "Unblock a previously blocked release", "route": "POST /api/sessions/{sessionID}/release-manifest/unblock"}
```

**Negative — three different rows, not one RBAC gate.** Block requires
maintainer role or above (the same §13.3 row as re-triggering a review) —
blocking is the safety-additive response to a composition finding.
Acknowledge and Unblock are **admin-only**: both are a human electing to
ship (or re-open) despite an already-computed cross-PR risk signal, and
that override sits in the stricter, admin-only §13.3 row, not the
maintainer one Block uses. All three reject a transition that the
finding's own current state does not allow (an already-decided
composition, or one whose own composition review has not completed yet)
with a structured error rather than silently no-op'ing.

## Decision inbox

```json narvi-command
{"name": "List the decision inbox", "route": "GET /api/decision-inbox"}
```

```json narvi-command
{"name": "Merge a pull request from the decision inbox", "route": "POST /api/decision-inbox/merge"}
```

```json narvi-command
{"name": "Accept a review verdict the engine refused to publish as low-risk", "route": "POST /api/decision-inbox/accept-verdict"}
```

```json narvi-command
{"name": "Revoke a previously accepted verdict", "route": "POST /api/decision-inbox/revoke-verdict-acceptance"}
```

**Negative.** Accept/revoke both require maintainer role or above
(§13.3's `accept_review_verdict` action) — this is the human-acceptance
surface [github.md](github.md)'s own "Review verdicts and decision inbox"
section describes from the GitHub-ingress side; accepting binds to one
exact verdict, attempt, and review context, and a new attempt or a moved
base makes the acceptance inapplicable again, never silently still-valid.

**Negative.** Merge answers `409` for a pull request whose base branch
requires a check that has not reported at the head, is still running, or
did not pass, and the message names the check (and the App the base
names, if any); it answers `409` too while the base's requirements cannot
be read. It reads them with the clicking person's own GitHub token. A
check the base does not require still blocks when it fails (technical
plan §21.2). With the deployment's GitHub outbound off, the inbox reads no
base branch's requirements: its response carries `requiredChecksNotRead`,
no row is ready to merge, and the web inbox shows a notice saying so --
not the "temporarily unable" warning. A row that meets everything else
carries `mergeableIfRequiredChecksPass` and still shows Merge, with a line
saying the required checks are read when you merge: the click reads them
with your own token, and answers `409` naming the check when one is unmet.

**What remains before a merge.** Every pull-request row carries
`unmetCriteria` (technical plan §21.2): each merge criterion it does not
meet, with its `kind` (`unread`, `review`, `failed`, `waiting` or
`needs_person`, what it waits on), its `reason`, a required check's name
in `subject`, and `waived` for what an acceptance lifted. The list is empty
exactly on a `ready_to_merge` row and absent on a row that is not a pull
request. The web inbox shows it as one muted line under the row's
provenance, grouped by kind (failed, needs a person, from the review,
could not be read, waiting), each entry a short label whose tooltip is the
server's sentence, and the CI chip follows it: `CI running`, `CI failed`,
`CI: no result` or `CI not read`. A refused Merge answers `409` with an
`error` naming every criterion that refused and the same list under
`unmetCriteria`, which the web lists under the buttons, a line each. Both
are display data: the click reads every fact again. Against a server that
predates the list, the web shows the CI chip from `ciGreen` and the
refusal's text, as before.

**After an upgrade that bumps the eligibility policy version, re-run the
reviews you want to merge.** A verdict records the policy it was produced
under, and one recorded under an earlier policy is no longer evidence. The
first bump (version 1 to 2) came with the review's class counting the pull
request's open findings and contested points (technical plan §21.1,
§26.1): every verdict recorded before it is refused as "produced under an
earlier eligibility policy". Its row leaves ready-to-merge, a Merge click
answers `409` with that reason (accepting the verdict does not lift it),
the auto-merge worker skips it, and a session's result calls the verdict
stale. Nothing is rewritten and the upgrade starts no review: re-trigger
the review (the review screen's button, or the route under
[Review](#review)), and the new verdict, recorded under the current
policy, is what the inbox reads.

While autonomy is frozen (technical plan §40.2, "Autonomy freeze" below),
every role's inbox shows one banner naming when, by whom and why. A
`ready_to_merge` row in a repository with auto-merge armed carries
`heldByFreeze` and a "held" chip: the automatic merge waits, and your own
Merge click still merges it. The workflow runs whose next step the freeze
holds are listed under the banner (`heldWorkflowAdvances`), to whoever may
decide their steps. When the freeze cannot be read, the response carries
`autonomyFreezeUnread` and the inbox says the freeze state is unknown --
never "not frozen".

## Uploads

```json narvi-command
{"name": "Mint an upload URL", "route": "POST /api/sessions/{sessionID}/uploads"}
```

```json narvi-command
{"name": "Confirm an upload completed", "route": "POST /api/sessions/{sessionID}/uploads/{uploadID}/complete"}
```

```json narvi-command
{"name": "Fetch uploaded content", "route": "GET /api/sessions/{sessionID}/uploads/{uploadID}/content"}
```

**Negatives.** Uploads are **feature-flagged off entirely** unless this
deployment configured object storage (`NARVI_OBJECT_STORE_ENDPOINT` and
friends) — every route above 404s/refuses cleanly on a deployment that
never set it up, rather than half-working. A minted upload URL expires
after `platform.Timeouts.UploadPresignPutTTL` (15 min); a mint that is
never confirmed within `platform.Timeouts.UploadPendingSweepAfter` (24h)
is swept away automatically (`platform.Timeouts.
UploadAbandonmentSweepInterval`, every 15 min) — there is no way to
resurrect an abandoned upload, only to mint a new one.

## Models

```json narvi-command
{"name": "Get the model catalog", "route": "GET /api/models"}
```

`providers` is the catalogue of the deployment's default runtime. On pi it
always holds `anthropic`, `google` and `openai`; another provider while the
deployment, a repository or an environment stores a key for it (a person's
own key lists none); and `openai-codex` for a caller whose ChatGPT account is
linked. A model with no known price is left out. The list only helps choose:
a model it leaves out still runs when named, if the session's runtime runs
it, and one it cannot run is refused, naming why.

**Models added in Settings.** An administrator adds a pi model beside the
generated catalogue, never inside it: the provider (one a deployment stores
a key for, but fireworks and openrouter, whose models pi serves through two
APIs), the provider's model id, an optional name, the thinking levels it
declares (pi's, in pi's order) and its default, its context window, its four
base prices in USD per million tokens, and the repository its probe will run
in. Every edit, default change and restore is a new revision, and a write
that names a revision answers `409` once the row moved past it. A price
outside the band (per provider and kind, from one tenth of the lowest to ten
times the highest price of that kind among the provider's priced models in
the generated catalogue; a cache price of 0 is always in) waits for a second
administrator's confirmation, and a price edit voids it, and the model is
never probed meanwhile. Every other write queues a probe at the new revision:
a session with no creator, on pi, in the probe repository, with the
deployment's credentials only, running one short turn per declared effort.
The model reads active once a probe at its revision passed at the answering
replica's pin and kept its default effort; otherwise inactive with its
reason (`probe_pending`, `probe_running`, `runtime_changed`, `probe_failed`,
`probe_inconclusive`, `default_removed`, ...), and `lastProbe` shows the
latest probe, its kept and removed efforts and why it failed. Asking for a
probe answers `202` and queues one unless one is already queued or running.
An active model serves pi sessions: `GET /api/models` lists it under
`settingsModels`, at the efforts its probe kept, and a turn, a session or an
automation naming one that is not active is refused, naming why (an
automation's launch is held, never struck). Settings → Models shows every
row to every role, and its writes to an administrator.

```json narvi-command
{"name": "List the models added in Settings", "route": "GET /api/models/added"}
```

```json narvi-command
{"name": "Add a model in Settings", "route": "POST /api/models/added"}
```

```json narvi-command
{"name": "Edit a model added in Settings", "route": "PUT /api/models/added/{addedModelID}"}
```

```json narvi-command
{"name": "Confirm an added model's prices as the second administrator", "route": "POST /api/models/added/{addedModelID}/confirm-prices"}
```

```json narvi-command
{"name": "Pick an added model's default effort", "route": "POST /api/models/added/{addedModelID}/default"}
```

```json narvi-command
{"name": "Ask for an added model's probe", "route": "POST /api/models/added/{addedModelID}/probe"}
```

```json narvi-command
{"name": "Retire an added model", "route": "POST /api/models/added/{addedModelID}/retire"}
```

```json narvi-command
{"name": "Restore a retired added model", "route": "POST /api/models/added/{addedModelID}/restore"}
```

**Negative.** Every write is **admin-only** (`manage_added_models`,
§13.3): a maintainer, member or viewer gets `403`; reading the list is open
to every signed-in role. A field the draft breaks answers `422` naming it (a
missing or non-positive input or output price, a negative cache price, an
effort outside pi's levels or out of order, a default not declared, a
context window outside 1,024 to 10,000,000, a price with more than six
decimals). An id the generated catalogue lists, whatever its capitals, or
one already added under that provider, answers `409`. The administrator who set the prices cannot
confirm them (`403`), and confirming prices that are all in band answers
`422`. A retired model refuses every write but restore (`409`). Each write
is audited (`added_model.create`, `.update`, `.confirm_prices`,
`.set_default`, `.probe`, `.retire`, `.restore`) in its own transaction.

**The model router's trigger and parameters.** The model router (technical
plan §50) has one trigger for the deployment: `off` (it does nothing),
`shadow` (the default: it decides and records, and every turn runs on the
model it would have run) or `enforcing` (a routed turn runs on its pick).
Its parameters are saved as versions, each named `rp-` and the first 12
hexadecimal characters of the SHA-256 of its content, and one of them is
active. A version is never edited or deleted: a change is a new version, and
saving the same content again answers `409` naming the version that holds
it. A version names the rater's model and instruction, how much of a
session's first prompt the rater is shown, the calibration factors (or none),
the thresholds, the level taken without a usable rating, and for each level a
model, an effort, an effort range and a fallback. It is checked against the
catalogue when it is saved and again when it is activated.

Settings → Models → Model router is their page: the trigger, with a question
before `enforcing`; the active version and every other; a new version started
from one of them, where a refused field shows the server's words; and what
the router decided, read as a sentence and a drawing per question, with a
second version to compare. Every role reads it; an administrator changes it.

In the Session view, a chip closes the header of a session the router
routed, for every reader: at `enforcing`, `Routed · M` and the model and
effort its turns run, or `not turn 3` in the model's place when the last
turn sent did not run the pick; in `shadow`, what it would have run. The
chip opens why this level, the chance of each, what was picked and what ran.

```json narvi-command
{"name": "Read the model router", "route": "GET /api/model-router"}
```

```json narvi-command
{"name": "Read what a version of the model router's parameters may name", "route": "GET /api/model-router/choices"}
```

It lists every model a level or its fallback may name now, with the efforts
each serves: the models pi's generated catalogue lists with a price and pi
can run, and the models added in Settings and active, by the check saving a
version makes. It also gives the providers the rater may run on, and the
instruction a first version starts from.

```json narvi-command
{"name": "Set the model router's trigger", "route": "PUT /api/model-router/mode"}
```

```json narvi-command
{"name": "Save a version of the model router's parameters", "route": "POST /api/model-router/parameters"}
```

```json narvi-command
{"name": "Activate a version of the model router's parameters", "route": "POST /api/model-router/parameters/{versionID}/activate"}
```

**Negative.** Every write is **admin-only** (`manage_model_router`, §13.3),
from an interactive session: a maintainer, member or viewer gets `403`, and
so does a request carrying an agent's MCP grant. Reading is open to every
role that reads the analytics. Setting the trigger needs a reason of 1 to
500 characters (`400` otherwise); setting the mode it already has answers
`409`. A version naming a model that is not active and priced on pi, that pi cannot run, or an effort
the model does not serve answers `422` naming the field, and so does
activating a version whose checks no longer pass; activating the active
version answers `409`. Each write is audited (`model_router.mode_changed`,
`model_router.parameters_created`, `model_router.parameters_activated`) in
its own transaction.

**The model router's readout and calibration labels.** The readout (technical
plan §50.6) counts what the router recorded under one version (the active one
when none is named) over the last 30 days, or since a later instant when one
is given: the sessions by reason, the rated ones by level, the rating calls'
outcomes, cost and latency, the picks, the turns that ran their session's
pick, the labels against the levels, and calibration factors suggested from
the labelled sessions of the version's rater. It counts at most the newest
10,000 sessions and reads the newest 10,000 labels, and says when it left
older ones out. Naming another version with `compare` replays it over the
same sessions from what their rater stated, unless the two raters differ (the
model, the instruction or the input cap), which reads "not comparable"; as in
a session, a model is picked only when a key that is not a person's own is
stored for its provider. The picks' estimated cost reads "not measured" until
a turn's tokens are recorded. It carries no prompt, answer text, instruction
or session id. An
administrator labels a rated session with the level its work truly was, from
the chip's detail in the Session view or through this route; the
label changes no decision and no turn. To save the suggested factors, save a
new version from the active one with them as its calibration.

```json narvi-command
{"name": "Read the model router's readout", "route": "GET /api/model-router/readout"}
```

```json narvi-command
{"name": "Label a session for the model router's calibration", "route": "PUT /api/model-router/sessions/{sessionID}/label"}
```

**Negative.** The readout is open to every role that reads the analytics; a
malformed version id or instant answers `400`, a version that does not exist
`404`, and so does naming none while none is active. Labelling is
**admin-only** (`manage_model_router`), from an interactive session: a
maintainer, member or viewer gets `403`, and so does a request carrying an
agent's MCP grant. A level other than XS, S, M, L or XL answers `400`, a
session that does not exist `404`, and one whose rater stated no distribution
the router can read (never considered, not routed, failed, or not a
distribution) `409`. Each label is audited (`model_router.session_labelled`,
the level before and after) in its own transaction; setting the label the
session already has writes nothing.

## Members, identities, and audit log

```json narvi-command
{"name": "List members", "route": "GET /api/members"}
```

```json narvi-command
{"name": "Change a member's role", "route": "PATCH /api/members/{userID}/role"}
```

```json narvi-command
{"name": "Link an identity to a member", "route": "POST /api/members/{userID}/identities"}
```

```json narvi-command
{"name": "Unlink an identity from a member", "route": "DELETE /api/members/{userID}/identities/{identityID}"}
```

```json narvi-command
{"name": "List the audit log", "route": "GET /api/audit-log"}
```

**Negative.** Changing roles/linking/unlinking identities is admin-only
(§13.3's own last row: "members & roles ... admin" only) — maintainer and
below get `403`. The audit log records completed state changes only; a
denied/refused request (a `403`, a rollout refusal, an authz denial) is
never itself an audit-log row (see [github.md](github.md)'s own "silent
refusal" section for the sharpest example of this).

## ChatGPT account link

```json narvi-command
{"name": "Start a ChatGPT account link", "route": "POST /api/me/chatgpt-link"}
```

```json narvi-command
{"name": "Get ChatGPT link status", "route": "GET /api/me/chatgpt-link"}
```

```json narvi-command
{"name": "Remove a ChatGPT account link", "route": "DELETE /api/me/chatgpt-link"}
```

**Negative.** Your link runs the sessions you create and run yourself, a
multiplayer session you opened included. It never runs a pull request's
review session, even one your own mention opened, nor a session the
platform starts from another one: those run on the deployment's
credentials (technical plan §29.4). In such a session that you created, a
turn whose model only your link could run fails before it starts, naming
`personal_link_only` in the session's warning and its terminal event. In
one someone else created, the same turn is dispatched and fails inside the
coding agent without that name: only a session's creator's link is
checked.

## Connected apps (MCP clients)

Connecting an MCP app — an editor plugin or desktop assistant — approving
what it may do, managing your connected apps in Settings, and what an app
can then do through `POST /mcp`, starting sessions included, is documented
in [mcp.md](mcp.md).

## Administration & configuration

Everything below is settings/configuration surface, not day-to-day
session use — grouped here rather than given the same prose treatment as
the sections above because each one is a straightforward CRUD endpoint
over one settings table. Every write endpoint in this section requires
maintainer role or above at minimum; several (global secrets/credentials,
integrations, prompt-template activation, per-repo auto-merge and
sentinel-auto-fix toggles) are admin-only (§13.3's own last two rows) —
a maintainer gets `403` on those specifically, not a degraded response.

**Automations**

```json narvi-command
{"name": "Create an automation", "route": "POST /api/automations"}
```

```json narvi-command
{"name": "List automations", "route": "GET /api/automations"}
```

```json narvi-command
{"name": "Get an automation", "route": "GET /api/automations/{automationID}"}
```

```json narvi-command
{"name": "List an automation's invocations", "route": "GET /api/automations/{automationID}/invocations"}
```

```json narvi-command
{"name": "Pause an automation", "route": "POST /api/automations/{automationID}/pause"}
```

```json narvi-command
{"name": "Resume an automation", "route": "POST /api/automations/{automationID}/resume"}
```

```json narvi-command
{"name": "Rotate an automation's inbound webhook token", "route": "POST /api/automations/{automationID}/webhook-token"}
```

```json narvi-command
{"name": "Revoke an automation's inbound webhook token", "route": "DELETE /api/automations/{automationID}/webhook-token"}
```

Every run of an automation launches its session on the automation's
runtime (technical plan §45.3), shown as a chip on its row and as
`runtime` on every automation the API serves. A create may name it
(`"runtime": "pi"`); naming none, or the deployment's default, stores the
default as it is at creation, and a later change of the deployment's
default moves no automation. The new-automation form offers the runtimes
you may name, the default selected; anyone but an admin sees the default
alone, read-only.

```json narvi-command
{"name": "List the runtimes you may name", "route": "GET /api/agent-runtimes"}
```

```json narvi-command
{"name": "Set an automation's runtime", "route": "PUT /api/automations/{automationID}/runtime"}
```

The body is `{"runtime": "pi"}`. The change applies from the automation's
next launch; a session already created, running or not, keeps its own.
Each change is audited as `automation_runtime.set`, naming the runtime it
replaced.

**Negative: choosing a runtime, and a run its runtime cannot serve.**
Naming a runtime other than the deployment's default, at creation or on
the runtime route, is an admin's act: a maintainer gets `403` naming the
runtime, before anything else about it is checked, and nothing is
written. An unknown runtime, one this deployment does not offer (pi while
`NARVI_PI_DEFAULT_MODEL` is unset), or one that cannot serve the
automation's runs is refused with `422`. Before each run's session is
created, its launch is checked against the automation's runtime and the
credentials the target repository resolves; a run its runtime cannot
serve fails with no session and its reason in the runs panel
(`runtime_unknown`, `runtime_unconfigured`, `runtime_capability` or
`runtime_model`), and the failure counts toward auto-pause like any
other. A run launches on its automation's runtime whoever created it.

An automation may also name the model its runs use on their first turn
(technical plan §45.3), as `modelId` on every automation the API serves:
`null`, as every older automation reads, means the runtime's default
model. A create may name it (`"modelId": "anthropic/claude-sonnet-4-5"`).

```json narvi-command
{"name": "Set an automation's model", "route": "PUT /api/automations/{automationID}/model"}
```

The body is `{"modelId": "anthropic/claude-sonnet-4-5"}`, or
`{"modelId": null}` to return to the runtime's default. Whoever may manage
the automation may set it; the change applies from the next launch, and
each change is audited as `automation_model.set`, naming the model it
replaced. The runtime route checks the automation's model on the new
runtime the same way.

**Negative: a model the runtime cannot run, and a held launch.** A model
the runtime's catalogue does not list, a model added in Settings that is
not active, or one of a provider the runtime does not run is refused with
`422` naming why, at creation and on both routes, and nothing is written.
A model added in Settings that turns inactive later (a probe is pending
or failed, the runtime's pin changed) does not fail the automation's
runs: its launches are held, with no run and no strike, its cron trigger
fires nothing, and the automation shows `heldModelId` and `heldReason`.
Its creator and admins see it once in the decision inbox as
`needs_attention` for as long as the hold lasts. When the model is active
again, the held invocations launch oldest first, and a cron occurrence
missed meanwhile fires at most once within the catch-up window.

**Intent classifier templates**

```json narvi-command
{"name": "List intent-classifier prompt templates", "route": "GET /api/intent-templates"}
```

```json narvi-command
{"name": "Preview an intent-classifier prompt template", "route": "POST /api/intent-templates/preview"}
```

```json narvi-command
{"name": "Upsert an intent-classifier prompt template", "route": "POST /api/intent-templates"}
```

**Environments**

```json narvi-command
{"name": "List environments", "route": "GET /api/environments"}
```

**Integrations**

```json narvi-command
{"name": "List configured ingress integrations", "route": "GET /api/integrations"}
```

One row per ingress surface (Slack, Linear, GitHub) — a derived read
model, never a connect/disconnect write; there is no POST/PUT/DELETE on
this route at all.

**Autonomy freeze** — an administrator can freeze autonomy platform-wide,
with a reason, and lift the freeze later (technical plan §40.2). While
frozen, nothing automatic starts: no auto-merge, no sentinel-fix merge,
no sentinel auto-fix, no description rewrite, no automatic re-review, no
automation run and no workflow advance. Held actions start again within
about a minute of the freeze being lifted, with three exceptions: a
scheduled automation run held more than ten minutes waits for its next
occurrence; a sentinel fix held from merging is not merged automatically,
and stays open for a person; and a pull request auto-approved more than
seven days ago is left to a person's Merge click. A person's
own commands -- a prompt, a plan approval, a Merge click, a re-review
request, a workflow step decision, a stop -- are never held, and a turn
already running finishes. Settings → General shows the freeze to every
role and offers Freeze and Unfreeze to an administrator; the decision
inbox shows a banner while it holds. The operator's runbook is
[autonomy-freeze.md](../runbooks/autonomy-freeze.md).

```json narvi-command
{"name": "Get the autonomy freeze", "route": "GET /api/autonomy"}
```

```json narvi-command
{"name": "Freeze autonomy platform-wide", "route": "POST /api/autonomy/freeze"}
```

```json narvi-command
{"name": "Lift the autonomy freeze", "route": "POST /api/autonomy/unfreeze"}
```

**Negative.** Freezing and unfreezing are **admin-only**
(`manage_autonomy_freeze`, §13.3): a maintainer, member or viewer gets
`403`. Reading the freeze is open to every signed-in role. The reason is
required, 1 to 500 characters; a blank or longer one answers `400`.
Freezing while frozen answers `409` and keeps the first freeze's who, when
and why; unfreezing when nothing is frozen answers `409`. Each change is
audited (`autonomy.frozen`, `autonomy.unfrozen`) in its own transaction.

**Platform switches** — an administrator can turn a platform switch off
at runtime, with a reason, and clear it later, with no restart (technical
plan §40.2's amendment). The switches are the environment's own: Slack,
Linear and GitHub ingress (`NARVI_INGRESS_ENABLED`; Slack's and Linear's
outbound ride on their ingress), GitHub outbound (`NARVI_OUTBOUND_ENABLED`),
the MCP surface (`NARVI_MCP_ENABLED`) and its two client-registration
mechanisms (`NARVI_MCP_CIMD_ENABLED`, `NARVI_MCP_DCR_ENABLED`). Off behaves
exactly as the environment's off: a webhook answers `404`, as an unmounted
route does; the MCP surface, `/oauth/register` and a client registered
through a mechanism that is off are refused as they are when the
environment has them off. A Slack, Linear or GitHub delivery due while its
surface is off is held in the outbox, never dead-lettered, and delivered
once the switch is cleared. Turning GitHub outbound off turns GitHub ingress
off with it. A switch can be turned off at runtime, never on: clearing it
returns it to the environment's value, so a switch the environment has off
stays off, and turning a surface on is a deployment change. GitHub outbound
off stops every call this deployment makes on GitHub as its bot, as the
environment's off does: auto-merge and the release-manifest checks pause
(candidates and pending checks are kept, and run once it is cleared), the
review readout and a session's result show no live pull request data,
verdict findings stay unanchored, the decision inbox shows no pull request
ready to merge, the re-review button runs without a pre-fetched context,
and an automatic re-review due meanwhile is dropped: press the re-review
button, or push again, once the switch is cleared. Settings → General shows
every switch to every role, below the autonomy freeze, and offers an
administrator Turn off, with a reason, on a switch that is on, and Clear on
one turned off at runtime, whose confirmation says whether the switch comes
back on or stays off because the configuration has it off.

```json narvi-command
{"name": "Get the platform switches", "route": "GET /api/platform-switches"}
```

```json narvi-command
{"name": "Turn a platform switch off", "route": "POST /api/platform-switches/{switch}/off"}
```

```json narvi-command
{"name": "Clear a platform switch's runtime off", "route": "POST /api/platform-switches/{switch}/clear"}
```

**Negative.** Turning a switch off and clearing it are **admin-only**
(`manage_platform_switches`, §13.3), from an interactive session: a
maintainer, member or viewer gets `403`, and so does a request made with an
agent-held credential. Reading the switches is open to every signed-in
role. An unknown switch answers `404`. The reason is required, 1 to 500
characters; a blank or longer one answers `400`. Turning off a switch
already off answers `409` and keeps the first off's who, when and why;
clearing a switch that is not off answers `409`. Each change is audited
(`platform_switch.turned_off`, `platform_switch.cleared`) in its own
transaction.

**Capabilities**

```json narvi-command
{"name": "Get the extension & licensing capability set", "route": "GET /api/capabilities"}
```

Read-only, and open to every role including viewer
(`authz.ActionViewCapabilities`, §13.3 row 1) — everyone needs to know
what this deployment is licensed for, not just an admin. Two other routes
in this section are every-role-including-viewer too (platform analytics
and your profile, both immediately below) — this is not unique to it.

**Platform analytics**

```json narvi-command
{"name": "Get the platform-wide analytics rollup", "route": "GET /api/analytics"}
```

The un-scoped sibling of `GET /api/repos/{owner}/{repo}/review-analytics`
below — same `authz.ActionViewAnalytics` gate (every role, including
viewer).

**What was in the agents' context**

```json narvi-command
{"name": "Read each unit's presence across the deployment's sessions", "route": "GET /api/decision-trace/units"}
```

Each unit a pi step's request held, by origin (a skill, an instruction
file, an ADR, a file of a repository, pi's or Narvi's own text, a tool's
declaration) then by version (a git id, or a sha256 of platform text):
the steps, turns and sessions it was in, the steps it entered at, and
when it was first and last seen, folded from the step manifests of the
newest turns. `coverage` says what that is over: every step of those
turns on any runtime, those with a manifest, and those whose listing was
read, with `share` the last over the first; an OpenCode turn records no
manifest and lowers it. `?repo=owner/name` keeps the sessions on that
repository, `?kind=adr` (or any kind) the units of that kind. Bounded: the
newest 1000 turns at most, whole, while their manifests stay within
10,000, with `truncated` set when older turns were left out and `since`
the oldest turn read; the 500 most present origins, each with its 20 most
recently seen versions. No text, and no keyed digest of content: a turn's
prompt and tool results are never aggregated. Same
`authz.ActionViewAnalytics` gate (every role, including viewer).

**Your profile**

```json narvi-command
{"name": "Get your own profile", "route": "GET /api/me"}
```

The sign-in view's identity auto-link panel and already-signed-in state
read. Deliberately not `/api/members/{userID}` with a self filter — see
httpapi/me.go's own doc comment — and, like capabilities above, open to
every role including viewer (`authz.ActionViewOwnProfile`).

**Per-repo settings**

```json narvi-command
{"name": "Get a repo's settings", "route": "GET /api/repos/{owner}/{repo}/settings"}
```

```json narvi-command
{"name": "Update a repo's settings", "route": "PUT /api/repos/{owner}/{repo}/settings"}
```

```json narvi-command
{"name": "List a repo's false-positive review patterns", "route": "GET /api/repos/{owner}/{repo}/false-positive-patterns"}
```

```json narvi-command
{"name": "Retire a false-positive review pattern", "route": "POST /api/repos/{owner}/{repo}/false-positive-patterns/{patternID}/retire"}
```

```json narvi-command
{"name": "Update a repo's auto-approval eligibility settings", "route": "PUT /api/repos/{owner}/{repo}/auto-approval-settings"}
```

```json narvi-command
{"name": "Toggle a repo's auto-merge", "route": "PUT /api/repos/{owner}/{repo}/auto-merge"}
```

```json narvi-command
{"name": "Toggle a repo's automatic re-review", "route": "PUT /api/repos/{owner}/{repo}/auto-retrigger-review"}
```

```json narvi-command
{"name": "Toggle a repo's description auto-fix", "route": "PUT /api/repos/{owner}/{repo}/description-autofix"}
```

```json narvi-command
{"name": "Update a repo's review-depth config", "route": "PUT /api/repos/{owner}/{repo}/review-depth"}
```

```json narvi-command
{"name": "Update a repo's review cost budget", "route": "PUT /api/repos/{owner}/{repo}/review-cost-budget"}
```

```json narvi-command
{"name": "Get a repo's review analytics", "route": "GET /api/repos/{owner}/{repo}/review-analytics"}
```

```json narvi-command
{"name": "Get a repo's digest scope", "route": "GET /api/repos/{owner}/{repo}/digest-scope"}
```

Read-only derived view of which Slack channels/Linear organizations are
"in scope for" this repo's own daily digest — not "will receive": the
scope is computed fresh on every read, never stored.

```json narvi-command
{"name": "Get a repo's preview-link config", "route": "GET /api/repos/{owner}/{repo}/preview-config"}
```

```json narvi-command
{"name": "Update a repo's preview-link config", "route": "PUT /api/repos/{owner}/{repo}/preview-config"}
```

A further, separately-gated route — deliberately NOT folded into
`PUT /settings` above, because a preview-link config's request body
carries a credential, and a credential-carrying body must never share a
shape with ordinary configuration.

```json narvi-command
{"name": "Get a repo's shadow-mode ledger", "route": "GET /api/repos/{owner}/{repo}/shadow-ledger"}
```

```json narvi-command
{"name": "Activate a repo from shadow mode to live", "route": "POST /api/repos/{owner}/{repo}/shadow-ledger/activate"}
```

**Negative.** The shadow ledger pair is **admin-only** and carries no
§13.3 table row at all — see that action's own doc comment
(`internal/domain/authz/action.go`) for why: this ledger holds a
customer's source code at rest in full, and that is treated as a
strictly narrower audience than the rest of this section's already
admin-gated rows.

**Repository entitlement** — an administrator can revoke a repository's
eligibility for new sessions, with a reason, and restore it later (§31.4).
While a repository is revoked, no surface can start a session on it —
the web, MCP, Slack, Linear, a pull-request mention, an automation, a
sentinel auto-fix — and its existing sessions' queued turns are ended
before they reach a sandbox; a turn already running finishes, unless its
sandbox restarts or stops while the repository is revoked, which ends it. The
Repository settings screen shows the status and offers both actions. A
revocation names the repository by its owner and name: if the repository
is renamed or moved on the code host, revoke the new name too.

```json narvi-command
{"name": "Get a repo's entitlement status", "route": "GET /api/repos/{owner}/{repo}/entitlement"}
```

```json narvi-command
{"name": "Revoke a repo's eligibility for new sessions", "route": "POST /api/repos/{owner}/{repo}/entitlement/revoke"}
```

```json narvi-command
{"name": "Restore a repo's eligibility for new sessions", "route": "POST /api/repos/{owner}/{repo}/entitlement/restore"}
```

**Negative.** All three are **admin-only** (`manage_repo_entitlement`,
§13.3), the status read included: a maintainer, member or viewer gets
`403`. A repository this deployment has never seen a pull-request session
for answers `404`. Revoking a repository already revoked, or restoring one
that is not, answers `409`, and a second revoke keeps the first one's who,
when and why. Restoring never makes a repository eligible that was not
already: it only lifts the revocation.

**Session spend cap** — an administrator can cap what any one session may
spend (technical plan §40.1): on a repository, for every session that
names it, and on an automation, for every session it creates. Once a
session's recorded spend reaches its cap it takes no new turn, whoever
asks — a prompt, a plan approval, a workflow step, the review button, every
automatic producer — and it is not failed: the turn already running
finishes, so the spend can pass the cap by that turn's cost, and the
session records a warning saying so. The cap a session is held to is its
automation's, when the automation that created it sets one, whether above or
below its repositories' caps; otherwise the strictest cap among the
repositories it names. The refusal names that cap and where it was set. A
change re-admits the session only when it changes that cap and the cap
that then applies is above what the session has spent: clearing an
automation's cap leaves its sessions to their repositories' caps, and
raising one repository's cap changes nothing while a stricter one, or the
automation's, still applies. When it does, the next turn the session is
asked for is admitted at once. There is no Settings screen for it yet: the
repository's cap reads back on `GET /api/repos/{owner}/{repo}/settings`,
the automation's on `GET /api/automations/{automationID}`.

```json narvi-command
{"name": "Set a repo's session spend cap", "route": "PUT /api/repos/{owner}/{repo}/session-spend-cap"}
```

```json narvi-command
{"name": "Set an automation's session spend cap", "route": "PUT /api/automations/{automationID}/session-spend-cap"}
```

The body is `{"capUsd": 25}`, in dollars, or `{"capUsd": null}` to clear
the cap.

**Negative.** Both are **admin-only** (`set_session_spend_cap`, §13.3): a
maintainer, member or viewer gets `403` — a maintainer who manages an
automation included. A cap of zero or less, with more than two decimal
places as written (a long literal a float would round is refused too), or
above 99999999.99, and a body without `capUsd`, answer `400`. A
repository this deployment has never seen a pull-request session for, or
an automation that does not exist, answers `404`. Each write is audited as
`session_spend_cap.set`, naming the cap it replaced, in its own
transaction.

**Request store**: a repository's maintainer or an administrator can keep
the exact provider request of each model step of its sessions (technical
plan §52.4), for 14 days after the step's turn ended, encrypted at rest
under a key derived from `NARVI_TRACE_KEY`. Off by default. A session
stores only when every repository it holds has the store on, decided when
each turn is dispatched; a turn stores at most 64 MiB. Turning it off
deletes the repository's stored requests in the same write. Only pi turns
record requests. There is no Settings screen for it yet: it reads back as
`requestStoreEnabled` on `GET /api/repos/{owner}/{repo}/settings`.

```json narvi-command
{"name": "Turn a repo's request store on or off", "route": "PUT /api/repos/{owner}/{repo}/request-store"}
```

The body is `{"enabled": true}` or `{"enabled": false}`.

**Negative.** Admin and maintainer only (`configure_request_store`): a
member or viewer gets `403`. Turning it on while `NARVI_TRACE_KEY` is unset
answers `409`; turning it off always works. A repository this deployment
has never seen a pull-request session for answers `404`. Each write is
audited as `request_store.set`, naming the value it replaced and what it
deleted, in the same transaction.

**Per-repo, per-environment, and global provider credentials / sandbox
secrets** — the SAME four-verb CRUD shape at three different scopes
(§27.1/§27.2); a value set at a narrower scope always wins over a wider
one at resolution time, never the other way around.

```json narvi-command
{"name": "Create a repo provider credential", "route": "POST /api/repos/{owner}/{repo}/provider-credentials"}
```

```json narvi-command
{"name": "List a repo's provider credentials", "route": "GET /api/repos/{owner}/{repo}/provider-credentials"}
```

```json narvi-command
{"name": "Update a repo provider credential", "route": "PUT /api/repos/{owner}/{repo}/provider-credentials/{credentialID}"}
```

```json narvi-command
{"name": "Delete a repo provider credential", "route": "DELETE /api/repos/{owner}/{repo}/provider-credentials/{credentialID}"}
```

```json narvi-command
{"name": "Create an environment provider credential", "route": "POST /api/environments/{environmentID}/provider-credentials"}
```

```json narvi-command
{"name": "List an environment's provider credentials", "route": "GET /api/environments/{environmentID}/provider-credentials"}
```

```json narvi-command
{"name": "Update an environment provider credential", "route": "PUT /api/environments/{environmentID}/provider-credentials/{credentialID}"}
```

```json narvi-command
{"name": "Delete an environment provider credential", "route": "DELETE /api/environments/{environmentID}/provider-credentials/{credentialID}"}
```

```json narvi-command
{"name": "Create a global provider credential", "route": "POST /api/provider-credentials"}
```

```json narvi-command
{"name": "List global provider credentials", "route": "GET /api/provider-credentials"}
```

```json narvi-command
{"name": "Update a global provider credential", "route": "PUT /api/provider-credentials/{credentialID}"}
```

```json narvi-command
{"name": "Delete a global provider credential", "route": "DELETE /api/provider-credentials/{credentialID}"}
```

```json narvi-command
{"name": "Create a repo sandbox secret", "route": "POST /api/repos/{owner}/{repo}/sandbox-secrets"}
```

```json narvi-command
{"name": "List a repo's sandbox secrets", "route": "GET /api/repos/{owner}/{repo}/sandbox-secrets"}
```

```json narvi-command
{"name": "Update a repo sandbox secret", "route": "PUT /api/repos/{owner}/{repo}/sandbox-secrets/{secretID}"}
```

```json narvi-command
{"name": "Delete a repo sandbox secret", "route": "DELETE /api/repos/{owner}/{repo}/sandbox-secrets/{secretID}"}
```

```json narvi-command
{"name": "Create an environment sandbox secret", "route": "POST /api/environments/{environmentID}/sandbox-secrets"}
```

```json narvi-command
{"name": "List an environment's sandbox secrets", "route": "GET /api/environments/{environmentID}/sandbox-secrets"}
```

```json narvi-command
{"name": "Update an environment sandbox secret", "route": "PUT /api/environments/{environmentID}/sandbox-secrets/{secretID}"}
```

```json narvi-command
{"name": "Delete an environment sandbox secret", "route": "DELETE /api/environments/{environmentID}/sandbox-secrets/{secretID}"}
```

```json narvi-command
{"name": "Create a global sandbox secret", "route": "POST /api/sandbox-secrets"}
```

```json narvi-command
{"name": "List global sandbox secrets", "route": "GET /api/sandbox-secrets"}
```

```json narvi-command
{"name": "Update a global sandbox secret", "route": "PUT /api/sandbox-secrets/{secretID}"}
```

```json narvi-command
{"name": "Delete a global sandbox secret", "route": "DELETE /api/sandbox-secrets/{secretID}"}
```

**Negative.** A provider credential holding a line break or a NUL byte is
refused (`400`): a key copied with the end of its line authenticates
nothing. A sandbox secret cannot take the name of a provider's key variable
(`HF_TOKEN`, `GROQ_API_KEY`); one stored under it before stays listed, but no
session is given it, and the session's `AGENTS.md` says so. A pull request's
review session is given no sandbox secret at all, since a review reads the code
and runs none of it, and its `AGENTS.md` says that too.
A provider credential's or a sandbox secret's own value is
**write-only** once saved — every GET above returns a masked placeholder
proving a value is configured, never a partial or full reveal of the
real secret. There is no "show value" endpoint anywhere in this surface;
recovering a forgotten value means rotating it (setting a new one), never
reading the old one back.

**Environment cloud-identity, cluster binding, and OpenCode config**

```json narvi-command
{"name": "Create an environment cloud-identity binding", "route": "POST /api/environments/{environmentID}/cloud-identity-bindings"}
```

```json narvi-command
{"name": "List an environment's cloud-identity bindings", "route": "GET /api/environments/{environmentID}/cloud-identity-bindings"}
```

```json narvi-command
{"name": "Update an environment cloud-identity binding", "route": "PUT /api/environments/{environmentID}/cloud-identity-bindings/{bindingID}"}
```

```json narvi-command
{"name": "Delete an environment cloud-identity binding", "route": "DELETE /api/environments/{environmentID}/cloud-identity-bindings/{bindingID}"}
```

```json narvi-command
{"name": "Create a global cloud-identity binding", "route": "POST /api/cloud-identity-bindings"}
```

```json narvi-command
{"name": "List global cloud-identity bindings", "route": "GET /api/cloud-identity-bindings"}
```

```json narvi-command
{"name": "Update a global cloud-identity binding", "route": "PUT /api/cloud-identity-bindings/{bindingID}"}
```

```json narvi-command
{"name": "Delete a global cloud-identity binding", "route": "DELETE /api/cloud-identity-bindings/{bindingID}"}
```

```json narvi-command
{"name": "Rotate the cloud-identity OIDC signing key", "route": "POST /api/cloud-identity/signing-keys/rotate"}
```

```json narvi-command
{"name": "Get an environment's cluster binding", "route": "GET /api/environments/{environmentID}/cluster-binding"}
```

```json narvi-command
{"name": "Set an environment's cluster binding", "route": "PUT /api/environments/{environmentID}/cluster-binding"}
```

```json narvi-command
{"name": "Delete an environment's cluster binding", "route": "DELETE /api/environments/{environmentID}/cluster-binding"}
```

```json narvi-command
{"name": "Get an environment's OpenCode config", "route": "GET /api/environments/{environmentID}/opencode-config"}
```

```json narvi-command
{"name": "Set an environment's OpenCode config", "route": "PUT /api/environments/{environmentID}/opencode-config"}
```

```json narvi-command
{"name": "Delete an environment's OpenCode config", "route": "DELETE /api/environments/{environmentID}/opencode-config"}
```

```json narvi-command
{"name": "Get the global OpenCode config", "route": "GET /api/opencode-config"}
```

```json narvi-command
{"name": "Set the global OpenCode config", "route": "PUT /api/opencode-config"}
```

```json narvi-command
{"name": "Delete the global OpenCode config", "route": "DELETE /api/opencode-config"}
```

**Agent config: MCP servers and instructions, for any runtime**

One document at the global scope (administrators) and one per environment
(maintainers and administrators): the MCP servers a session's agent may
call and extra instructions appended to its own. Its shape is closed: a
JSON object holding `mcpServers`, `instructions`, or both, each server a
`command` (with `args` and `env`) or a `url` (with `headers`). Any other
key, at any level, is refused with a `400` naming where it is. Values are
literal, and the document is returned in full: it is configuration, never
a secret; a `command` or an argument starting with `~` is refused, so a
path is written whole. A credential goes in `secretEnv` or `secretHeaders`
instead, each entry naming a sandbox secret and an optional literal
prefix, as in `"Authorization": {"secret": "DOCS_TOKEN", "prefix":
"Bearer "}`: the document holds the secret's name, and the value is read
when a sandbox boots. A server given `secretHeaders` has an `https` url,
or an `http` one to loopback. A write is refused to an agent-held
credential and audited.

A pi session reads both documents when its sandbox boots, never in a pull
request's review: the environment's server replaces the global one of the
same name, and the instructions follow the agent's own, global ones first.
A server whose secret the session does not have is left out of that
sandbox, and the session's first turn says so, naming the server and the
secret, and the provider when its name is now that provider's key variable. A server that fails to start is named in a warning too, with its
state and a cause Narvi knows (its command was not found, it answered HTTP
403, it asks for a sign-in), never the text of its error, which may quote
what the server wrote. A turn's text starting with `/mcp` reaches the
agent as written. A plan-mode turn calls no MCP server. An edit reaches
the next sandbox a session boots.

```json narvi-command
{"name": "Get the global agent config", "route": "GET /api/agent-config"}
```

```json narvi-command
{"name": "Set the global agent config", "route": "PUT /api/agent-config"}
```

```json narvi-command
{"name": "Delete the global agent config", "route": "DELETE /api/agent-config"}
```

```json narvi-command
{"name": "Get an environment's agent config", "route": "GET /api/environments/{environmentID}/agent-config"}
```

```json narvi-command
{"name": "Set an environment's agent config", "route": "PUT /api/environments/{environmentID}/agent-config"}
```

```json narvi-command
{"name": "Delete an environment's agent config", "route": "DELETE /api/environments/{environmentID}/agent-config"}
```

**Workflow definitions, bindings, and runs**

The workflow definition & run API (§25.10/§25.11): authoring a workflow
definition, activating it onto a repo via a binding, and the HITL
approve/reject/revise gate a running workflow step can stop at.

```json narvi-command
{"name": "List workflow definitions", "route": "GET /api/workflow-definitions"}
```

```json narvi-command
{"name": "Create a workflow definition", "route": "POST /api/workflow-definitions"}
```

```json narvi-command
{"name": "Get a workflow definition", "route": "GET /api/workflow-definitions/{id}"}
```

```json narvi-command
{"name": "Replace a workflow definition", "route": "PUT /api/workflow-definitions/{id}"}
```

```json narvi-command
{"name": "Delete a workflow definition", "route": "DELETE /api/workflow-definitions/{id}"}
```

```json narvi-command
{"name": "List workflow bindings", "route": "GET /api/workflow-bindings"}
```

```json narvi-command
{"name": "Activate a workflow binding", "route": "PUT /api/workflow-bindings"}
```

```json narvi-command
{"name": "Get a workflow run", "route": "GET /api/workflow-runs/{runId}"}
```

```json narvi-command
{"name": "List a session's workflow runs", "route": "GET /api/sessions/{sessionID}/workflow-runs"}
```

```json narvi-command
{"name": "Decide a workflow HITL step", "route": "POST /api/workflow-runs/{runId}/steps/{stepRunId}/decide"}
```

**Negative.** Definition reads/writes require maintainer role or above
(`authz.ActionManageWorkflowDefinitions`); a definition already built-in
or already bound to a repo refuses delete with a structured error rather
than silently orphaning the binding. Binding writes are **admin-only**
(`authz.ActionActivateWorkflowBinding`) — a maintainer may author a
definition but not activate it onto a repo. The two session-scoped GETs
(a run, a session's own run list) carry no RBAC beyond session
visibility, like every other session-read route in this guide.

**Diagnostics**

```json narvi-command
{"name": "View the shadow-mode classifier comparison report", "route": "GET /api/admin/shadow-compare"}
```

This one is read-only diagnostics for the intent classifier's own §18.5
shadow mode — see [github.md](github.md)'s own "shadow classification"
section for what shadow mode actually means (and does not yet do).
