package ops

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stepRefPin is one (file, Step number) pair Step 128's sweep verified
// against docs/IMPLEMENTATION_PLAN.md, paired with the exact title the
// plan gave that row at verification time (2026-09-08, after correcting
// the six citations the sweep found already wrong -- see this Step's own
// PR description for which and why). The key is the PAIR, not the number
// alone -- see stepref_pin.go's own top doc comment for the mutation that
// an earlier, number-only draft of this pin let through silently.
type stepRefPin struct {
	File  string
	Num   string
	Title string
}

// stepRefPins is the golden table. Adding a NEW citation under
// stepRefPinScanRoots means adding its (file, number) pair here too, after
// verifying it the way the sweep did: find the row whose TITLE AND CONTENT
// match what the citing text claims, never by arithmetic. That is what
// keeps this table honest rather than a rubber stamp -- an entry asserts "a
// human checked this pairing," not "a scanner once saw a number in this
// file."
var stepRefPins = []stepRefPin{
	{".github/workflows/ci.yml", "17", "OpenCode adapter"},
	{".github/workflows/ci.yml", "74", "sandbox substrate: docker, egress policy, toolchain"},
	{".github/workflows/ci.yml", "80", "ui data layer"},
	{".github/workflows/ci.yml", "162", "control-plane packaging"},
	{"deploy/observability/alerts/reliability.json", "26", "image builds"},
	{"deploy/observability/alerts/reliability.json", "216", "a live session actor pins a query connection"},
	{"deploy/observability/dashboards/control-plane.json", "216", "a live session actor pins a query connection"},
	{"deploy/observability/dashboards/sandbox-lifecycle.json", "26", "image builds"},
	{"deploy/sandbox-image/Dockerfile", "13", "sandbox-agent: supervisor"},
	{"deploy/sandbox-image/Dockerfile", "74", "sandbox substrate: docker, egress policy, toolchain"},
	{"deploy/seed/example.yaml", "75", "config/data seeding"},
	{"docs/DECISIONS.md", "148", "the spend cap (shipped: PRs 1 to 3 and the unpriced lot -- the turn-admission guard and the absolute cap; the audited raise; the unpriced record and its warning; the no-progress budget, its mark and its enforcement)"},
	{"docs/DECISIONS.md", "175", "the pinned agent runtime, its stream, its catalogue and its image drift apart (closed 2026-12-02 by D-14)"},
	{"docs/DECISIONS.md", "271", "pi is pinned once, starts closed and offline, and its catalogue is generated (PRs 1-4 of 4 shipped: pi 1.8.0, its Node, rg and fd are pinned once and installed in the sandbox image, and the image fingerprint takes the pin; pi's catalogue is generated from the pinned pi-ai package, and CI fails on any difference; pi starts closed, offline and version-checked, from an allowlisted environment, sandbox secrets reaching only the commands it runs; a snapshot's provenance records the runtime's name, as the agent reports it) (shipped)"},
	{"docs/DECISIONS.md", "255", "an incompatible snapshot's runtime is refreshed, not its workspace thrown away"},
	{"docs/DECISIONS.md", "272", "pi replaces OpenCode, at a functional parity proven by tests (PRs 1 to 6, 7a to 7f and 7h of 18 shipped: an effort its model does not serve is refused where it enters and at dispatch, one rule, `agentruntime.ResolveEffort`, over the levels `modelcatalog.Resolver` reads, #543; the sandbox agent resolves a turn's effort with the same rule before pi starts, translating OpenCode's `none`, a refused one ending the turn `failed` with the refusal named before any process starts and a refused sub-agent failing alone, #549; a text part reaches the control plane in at most two `token` frames on pi, as on OpenCode, its text when it opens and its whole text when it ends, coalesced in pi's adapter and pinned on the pinned pi by a real-binary test, the wire unchanged; Step 175's preservation criteria proven on pi: an earlier turn's late frames neither end nor extend the current turn, an agent's end now completing only the turn whose prompt it names, a superseded gen's late answer is rejected, a compaction's summary is never a turn's text, a restored sandbox runs the current binary's tools and a forged or foreign media key is refused; a snapshot minted under another runtime than its session's, one recording none read as OpenCode's, is refused before every other arm of the restore decision, the session starting a fresh lineage with its recap, until Step 255's refresh, #548; a report of every stored model and effort pi cannot run, `control-plane runtime-references`, each refused reference named with its table, row and owner, #557; a linked ChatGPT account's models join pi's catalogue, `openai-codex` accepted on the ChatGPT link alone, and a linked user's `openai/<id>` refusal naming it, #563; the sandbox agent writes the link's access token into pi's auth file before every spawn, never a refresh token, a changed token restarting pi on the same session, #571; organization and environment MCP servers and instructions are kept for any runtime in a closed document, `agent_configs`, edited in Settings by the roles of OpenCode's and audited, #570, and delivered to pi from a session's boot, the MCP servers in its read-only agent directory and their credentials named by sandbox secret, never in a review session, #578; the providers OpenCode ran on a key from a sandbox secret join pi's catalogue, the fifteen of the eighteen the owner opened that the pinned OpenCode's bundled catalogue lists and that sell a deployment key (`zai`, served from a subscription plan's endpoint, left out), a provider whose chat models use two APIs recording none, every provider recording the variables pi-ai reads its key from, and their key variables join the one key table, held to that record, pi's own key never reaching the commands pi runs while a sandbox secret under such a name still does until PR 7f reserves the names, pi still refusing their models until Narvi's credential table holds them (PR 7f), #581; the credential table holds the fifteen, so a key is stored for one in Settings and its generated models run on pi, their key variables become reserved names, `control-plane runtime-references` naming each sandbox secret and automation variable stored under one, which no session receives any more, and a model may be added in Settings under any provider pi serves through one API, its entry sent only to an agent that says it reads it, #600; a release's composition pass runs on pi, the one turn of a review session that needs no review capability, #601; `GET /api/models` and `narvi_list_models` list the catalogue of the deployment's default runtime, the first part of PR 8, and a model already chosen in the web that the list no longer holds stays shown and changeable; the owner's PR 7g, the flip (the rest of PR 8) and the removal (PRs 9 to 11) are to come; the decisions are in docs/DECISIONS.md)"},
	{"docs/DECISIONS.md", "281", "the sandbox host runs the engine"},
	{"docs/DECISIONS.md", "253", "a turn ends on the runtime's own completion rule, never on silence (shipped)"},
	{"docs/DECISIONS.md", "257", "what a review session's runtime loads besides the code under review (shipped)"},
	{"docs/DECISIONS.md", "298", "the sandbox fingerprint names the agent's build and the image it booted (shipped)"},
	{"docs/DECISIONS.md", "276", "the review engine's contracts: a bundle in, a run record out (PRs 1-3 of 3 shipped: the bundle's and the run record's schemas, contracts 1.66.0; a run record read against its attempt's head, its expected engine and the relay's calls per pass, `internal/domain/reviewengine`; the bundle's limits and the host's preflight, `verdictwire.ValidateBundle` and `PreflightRunRecord`) (shipped)"},
	{"docs/DECISIONS.md", "282", "a CI run proves who it is and gets an attempt token"},
	{"docs/DECISIONS.md", "239", "a defect the review missed is recorded, and holds the pull request"},
	{"docs/DECISIONS.md", "279", "the engine on pi: a driver, an output-tool extension, a closed launch profile, a credential-free tree"},
	{"docs/DECISIONS.md", "285", "installing, updating and removing the CI host in a repository"},
	{"docs/DECISIONS.md", "284", "the CI host runs review attempts"},
	{"docs/DECISIONS.md", "283", "the model relay: attempt-scoped, metered, capped (PRs 1-2 of 5 shipped: what a call may ask, what it can cost at most and what it has cost, for Anthropic's Messages API, `internal/domain/modelrelay`, held to the requests the pinned pi sends; `maxTokens` in pi's generated catalogue; an attempt's scope, its token per pass and its ledger, `internal/app/modelrelay`, migration 000228, the reason `relay_ceiling`; the call itself, from the token to the last event, and Anthropic's client, `modelrelay.Relay` and `internal/adapters/outbound/modelprovider`; no route yet)"},
	{"docs/DECISIONS.md", "267", "an evaluation bench: a changed review prompt, model or runtime is measured before it ships (the recorded half shipped, #419; the live half shipped for review cases on OpenCode, read-only: the live run's ceiling, meter, stop and live block, #486; the review prompt's tool substitution and cost-budget server moved out of sandbox-agent, #488; the read-only OpenCode executor, its verdict caught on loopback, #489; the `eval-live` workflow, the import of its set and the check of a committed set against its run, #493. The live half is dormant on this repository: no live run is made here and no provider key is kept as its secret, by the owner's decision of 2026-12-17 (docs/DECISIONS.md), so the recorded set stays the seed set and a live run waits on a run environment that brings its own keys. Waiting: review cases on pi, on the engine (Steps 276, 278 and 279, with Step 283's relay run by the workflow host); the engine's digest in the stamp, on Step 280; plan, build and skill cases, on Step 283 and the workflow host's sandbox path, whose host is an open question; arms, repetitions, stub tools and the judge, on Steps 294 to 296)"},
	{"docs/DECISIONS.md", "280", "the engine is one image, addressed by its digest"},
	{"docs/DECISIONS.md", "268", "a platform switch can be turned off at runtime, never on beyond its configuration (PRs 1-3 of 3 shipped: ingress, the MCP surface, the outbox for every kind, and GitHub outbound's two worker ticks and every request-time bot call; the Settings card) (shipped)"},
	{"docs/DECISIONS.md", "269", "a finding says how wide its fix must be, and a defect class that comes back asks for a rethink (PRs 1-3 of 3 shipped: a finding names its defect class, from a closed list versioned in `internal/domain/review` (version 1: the owner's eight classes, each defined by what fails), and its repair scope (`local`, `pattern` with a locator, `rethink`), refused by `ValidateVerdictInput` on a medium or high finding when the turn's stored prompt carried the list, stored on the finding and in its verdict's history (migration 000219) and shown in the comment (contracts 1.69.0); a finding whose class came back after another finding's fix reached the head asks for a `rethink`, recorded beside the reviewer's scope with the earlier finding and that head (migration 000221) and named in the comment; the Code review view shows the class, the scope and why a rethink is asked for (contracts 1.73.0); the decisions are in docs/DECISIONS.md)"},
	{"docs/DECISIONS.md", "275", "one formal model of a turn and its timers, checked in CI"},
	{"docs/DECISIONS.md", "274", "a model router, in shadow first (PRs 1-8 of 8 shipped: the plan's amendment, #523; one trigger, `off`, `shadow` or `enforcing`, and versioned parameters, written and read by their own routes alone, `enforcing` refused until the fourth, #529; a session's first prompt rated once and its pick recorded beside each turn's model, in shadow, #542; enforcing runs a routed session's turns on the pick, written before the dispatch gate, #564; the readout compares parameter versions, replays one over another's stated distributions and suggests calibration factors from administrators' labels, #582; the Session view says what the router decided, to everyone, and never names as run a model that did not run, #614; the server answers what a new version of the parameters may name, judged by the check that saves one, and the default instruction, #621; Settings holds the trigger, the versions and the readout, changed by an administrator alone, #622)"},
	{"migrations/000211_model_router.up.sql", "274", "a model router, in shadow first (PRs 1-8 of 8 shipped: the plan's amendment, #523; one trigger, `off`, `shadow` or `enforcing`, and versioned parameters, written and read by their own routes alone, `enforcing` refused until the fourth, #529; a session's first prompt rated once and its pick recorded beside each turn's model, in shadow, #542; enforcing runs a routed session's turns on the pick, written before the dispatch gate, #564; the readout compares parameter versions, replays one over another's stated distributions and suggests calibration factors from administrators' labels, #582; the Session view says what the router decided, to everyone, and never names as run a model that did not run, #614; the server answers what a new version of the parameters may name, judged by the check that saves one, and the default instruction, #621; Settings holds the trigger, the versions and the readout, changed by an administrator alone, #622)"},
	{"migrations/000214_session_routing.up.sql", "274", "a model router, in shadow first (PRs 1-8 of 8 shipped: the plan's amendment, #523; one trigger, `off`, `shadow` or `enforcing`, and versioned parameters, written and read by their own routes alone, `enforcing` refused until the fourth, #529; a session's first prompt rated once and its pick recorded beside each turn's model, in shadow, #542; enforcing runs a routed session's turns on the pick, written before the dispatch gate, #564; the readout compares parameter versions, replays one over another's stated distributions and suggests calibration factors from administrators' labels, #582; the Session view says what the router decided, to everyone, and never names as run a model that did not run, #614; the server answers what a new version of the parameters may name, judged by the check that saves one, and the default instruction, #621; Settings holds the trigger, the versions and the readout, changed by an administrator alone, #622)"},
	{"migrations/000217_model_router_mode_generation.up.sql", "274", "a model router, in shadow first (PRs 1-8 of 8 shipped: the plan's amendment, #523; one trigger, `off`, `shadow` or `enforcing`, and versioned parameters, written and read by their own routes alone, `enforcing` refused until the fourth, #529; a session's first prompt rated once and its pick recorded beside each turn's model, in shadow, #542; enforcing runs a routed session's turns on the pick, written before the dispatch gate, #564; the readout compares parameter versions, replays one over another's stated distributions and suggests calibration factors from administrators' labels, #582; the Session view says what the router decided, to everyone, and never names as run a model that did not run, #614; the server answers what a new version of the parameters may name, judged by the check that saves one, and the default instruction, #621; Settings holds the trigger, the versions and the readout, changed by an administrator alone, #622)"},
	{"migrations/000220_session_routing_label.up.sql", "274", "a model router, in shadow first (PRs 1-8 of 8 shipped: the plan's amendment, #523; one trigger, `off`, `shadow` or `enforcing`, and versioned parameters, written and read by their own routes alone, `enforcing` refused until the fourth, #529; a session's first prompt rated once and its pick recorded beside each turn's model, in shadow, #542; enforcing runs a routed session's turns on the pick, written before the dispatch gate, #564; the readout compares parameter versions, replays one over another's stated distributions and suggests calibration factors from administrators' labels, #582; the Session view says what the router decided, to everyone, and never names as run a model that did not run, #614; the server answers what a new version of the parameters may name, judged by the check that saves one, and the default instruction, #621; Settings holds the trigger, the versions and the readout, changed by an administrator alone, #622)"},
	{"docs/DECISIONS.md", "286", "the contracts of a skill and of a turn's facts"},
	{"docs/DECISIONS.md", "287", "a skill is linted: its format, its budgets, its links"},
	{"docs/DECISIONS.md", "288", "a procedure says how each step is checked and how a failure is recovered"},
	{"docs/DECISIONS.md", "290", "a session loads only the skills Narvi passes it"},
	{"docs/DECISIONS.md", "291", "what a turn did with its skills, and its tokens, recorded on the turn"},
	{"docs/DECISIONS.md", "293", "an outside reader reads the turns' facts from a cursor"},
	{"docs/DECISIONS.md", "294", "the bench measures skills, and compares two skill sets"},
	{"docs/DECISIONS.md", "295", "a case controls its tools and injects failures"},
	{"docs/DECISIONS.md", "296", "a blind judge, counted only once calibrated"},
	{"docs/DECISIONS.md", "300", "every turn records its origin, and every person lane its request and author"},
	{"docs/DECISIONS.md", "302", "two enums opened before a value is added (shipped)"},
	{"docs/DECISIONS.md", "303", "an agent declares a question, dark"},
	{"docs/DECISIONS.md", "304", "an open question in the session's activity, and its event"},
	{"docs/DECISIONS.md", "305", "an open question in the decision inbox"},
	{"docs/DECISIONS.md", "307", "the end-of-turn message on Slack and Linear carries the agent's reply"},
	{"docs/DECISIONS.md", "309", "the request cards, the question card, the inbox's fifth family and the linked-sessions block, drawn (shipped)"},
	{"docs/DECISIONS.md", "310", "the timeline shows each turn's request"},
	{"docs/DECISIONS.md", "311", "the question card, the answer mode and the inbox row; the question turns on"},
	{"docs/DECISIONS.md", "313", "the Session view redrawn: a state panel above the conversation, and the Summary reading by default (shipped)"},
	{"docs/DECISIONS.md", "316", "the session read names its creator (shipped)"},
	{"docs/DECISIONS.md", "314", "the Session view's state panel, its header chip and Stop session (shipped)"},
	{"docs/DECISIONS.md", "315", "the Summary reading, with the timeline one gesture away (shipped)"},
	{"docs/DECISIONS.md", "317", "the sessions list carries each session's activity (shipped)"},
	{"docs/DECISIONS.md", "318", "the sessions list drawn with each session's activity (shipped)"},
	{"docs/DECISIONS.md", "319", "every row of the sessions list shows its session's activity (shipped)"},
	{"docs/DECISIONS.md", "264", "why an automation did, or did not, run is answerable afterwards"},
	{"docs/DECISIONS.md", "320", "telemetry an operator can act on: every instrument read, every sensitive write audited, every stall and failure share counted (shipped, six pull requests: every registered instrument is named by an alert, a dashboard panel, an SLO or a runbook, or excused with a reason in `deploy/observability/unread.json`, `TestEveryInstrumentIsRead` failing either way and on an alert whose condition and metrics disagree; the `control-plane` and `security` dashboards, the three others extended; alerts `ImageBuildFailureStreakAny`, `ActorLockConnLostAny`, `DBPoolSaturated` and `PlatformSwitchUnreadableAny`, and every alert names a runbook; the seven platform switches registered as switch-family guards; ONCALL and the production checklist name directories, and §33 and Phase 10 record Steps 111 and 112, #573; every writing route the control plane registers is bound in `RouteAudits` to the audit action it records, or exempt with a kind of a closed list and a reason, `TestEveryWritingRouteIsAudited` failing on a route that is neither, on a stale entry and on a later Step's exemption once that Step ships; the writes of sandbox secrets, provider credentials, the OpenCode config, the repository settings, workflow definitions and bindings, cluster bindings, workflow step decisions and applied suggestions each record one audit row in their transaction, a marker planted in a value in none; every turn's end is counted on `turn_end_total` by the one recorder that writes it, and every step's spend on `turn_spend_usd_total` or `turn_unpriced_steps_total` by the record that claimed the step, each once its transaction has committed, read by `TurnFailureShareHigh`, `SpendRateHigh` and three panels; every route is served through `otelhttp`, which is shown neither path nor header, refused webhooks, MCP calls, sandbox sockets and capabilities, code-host errors and circuit-breaker escalations are counted by closed lists, the outbox's instruments carry their channel, and `APIServerErrorShareHigh`, `WebhookSignatureRejectedHigh` and `GitHubAPIErrorsHigh` read them; a superseded sandbox gen leaves one `sandbox_history` row in the statement that supersedes it, naming what replaced it (migration 000223), the oldest processing turn and the oldest due timer are gauges read from Postgres, a failed read recording nothing, each of the nineteen interval loops counts its ticks on `worker_ticks_total`, `TestEveryIntervalLoopCountsItsTicks` failing one that does not, `TurnProcessingStuck`, `TimerPumpBehind` and `WorkerStalled` read them, each process exports under its own `service.instance.id` and every alert says how it combines the replicas, `sandbox-history.sql` and `review-latency.sql` answer for one session and for the reviews, scenario 20's cap half is written; and each rating of the model router's counts on `model_router_ratings_total` by outcome and mode, read by `ModelRouterRatingFailureShareHigh` while the router enforces)"},
	{"docs/DECISIONS.md", "107", "mode A: arch-decisions block, mode buffer, write hygiene"},
	{"docs/DECISIONS.md", "57", "RWX provider + previews"},
	{"docs/DECISIONS.md", "43", "warm boot: dependency-work reduction (3 PRs — (a)+(b)+(c) all shipped)"},
	{"docs/DECISIONS.md", "49", "handoff-readiness sentinel"},
	{"docs/DECISIONS.md", "63", "review: learned false-positive patterns"},
	{"docs/DECISIONS.md", "68", "review triage: deterministic light/deep routing"},
	{"docs/DECISIONS.md", "72", "sandbox secrets & opencode config"},
	{"docs/DECISIONS.md", "104", "shadow operator surface"},
	{"docs/DECISIONS.md", "184", "secrets reachable from a newly created automation"},
	{"docs/DECISIONS.md", "185", "browser-side error capture and user feedback"},
	{"docs/DECISIONS.md", "186", "session replay"},
	{"docs/DECISIONS.md", "187", "automation env vars reach the process, not just the prompt"},
	{"docs/DECISIONS.md", "174", "the review has no GitHub-native result surface"},
	{"docs/DECISIONS.md", "157", "`/contracts` as a stable external API"},
	{"docs/DECISIONS.md", "109", "kb_search — **routed out**"},
	{"docs/DECISIONS.md", "180", "the MCP surface: entry point, transport, and the tools it exposes"},
	{"docs/DECISIONS.md", "108", "mode B: index & retrieval — **routed out**"},
	{"docs/DECISIONS.md", "141", "the broken-contract backstop (PRs 1-3 of 3 shipped: the backstop and the one reminder for the verdict contract, the narrowed request's answer; a workflow step that requires an outcome report, with the same one reminder; the canvas toggle that sets it) (shipped)"},
	{"docs/DECISIONS.md", "233", "a verdict's class, its risk label and its formal review follow its own findings (PRs 1-2 of 2 shipped: the class, the risk and its label, and the formal review derived from the open findings, with the recorded policy version the older of the dispatch stamp and the binary's; the policy version bumped to 2, so a verdict recorded before is not eligible) (shipped)"},
	{"docs/DECISIONS.md", "234", "what a finding's severity means (PRs 1-4 of 4 shipped: one predicate, `reviewpost.StoredFinding.Standing`, decides what each finding holds for the class, the inbox, the Merge click and the auto-merge worker, so a coverage finding rated low leaves the author's count and `testsCoverage: insufficient` no longer raises the class; a finding resting on what the reviewer could not read raises its own `could_not_read` input, with no producer yet; the policy version bumped to 3, #504. The review instruction carries the severity rubric and the reviewing rules, the turn prompt and the verdict reminder alike; every publication records the rubric version its turn's prompt carried and whether it rated the finding above low, so a low finding published under the rubric and never rated higher is optional, a row stored before still blocking; the prompt hashes regenerated, #507. A finding names what the reviewer could not read in a typed field (a closed kind and a non-blank reference), refused otherwise; it keeps its severity, leaves the author's count and holds the pull request for a person, through the verdict's class and, live, a merge criterion of its own that only an acceptance lifts, the rubric's rule 7 asking for it; the readout serves each finding's standing and the inbox row its could-not-read count, contracts 1.53.0, #509. The web shows each finding's standing as a chip, \"a person decides\" naming what was not read, counts \"N blocking\" by standing, and puts \"1 for a person\" beside the inbox row's findings chip, mockup decision 72 and the plan text, #510; the decisions are in docs/DECISIONS.md) (shipped)"},
	{"docs/DECISIONS.md", "142", "base-branch gate, retarget lane, write-time refusals"},
	{"docs/DECISIONS.md", "143", "outcome reporting and the structural cycle guard"},
	{"docs/DECISIONS.md", "152", "no un-entitlement, ever"},
	{"docs/DECISIONS.md", "153", "the bot token is an egress credential in the ingress bundle"},
	{"docs/DECISIONS.md", "156", "the embeddings provider is an un-closed egress channel"},
	{"docs/DECISIONS.md", "158", "native-client authentication"},
	{"docs/DECISIONS.md", "161", "`plan_documents` is written by one place and read by none"},
	{"docs/DECISIONS.md", "163", "sandbox provider selection"},
	{"docs/DECISIONS.md", "167", "the boundary: RuntimeClass, fail-closed"},
	{"docs/DECISIONS.md", "171", "sandbox-agent must not run git against a runtime-owned `.git`"},
	{"docs/DECISIONS.md", "177", "a provider failure names its union member and nothing that locates it"},
	{"docs/DECISIONS.md", "147", "self-correction before escalation, and the three failure modes"},
	{"docs/DECISIONS.md", "183", "plan, revision and stop over MCP (4 PRs — the mcp source, delegation, plan decisions and stop, all shipped)"},
	{"docs/DECISIONS.md", "188", "human acceptance of a verdict the engine refuses"},
	{"docs/DECISIONS.md", "189", "root's git follows symlinks the runtime plants under its own `.git` (shipped)"},
	{"docs/DECISIONS.md", "190", "a verdict's formal review is posted twice, on the wrong commit, or blocking after it was replaced"},
	{"docs/DECISIONS.md", "195", "a turn's work App, bound durably"},
	{"docs/DECISIONS.md", "197", "the operator surface and runbook"},
	{"docs/DECISIONS.md", "199", "an unreadable diff routes light, under the reason of a small one (shipped)"},
	{"docs/DECISIONS.md", "206", "a human's ruling on one finding"},
	{"docs/DECISIONS.md", "208", "review quality, readable"},
	{"docs/DECISIONS.md", "209", "provider accounts under this deployment's roles"},
	{"docs/DECISIONS.md", "210", "a second agent runtime, at parity (PRs 1-4 of 4 shipped: the pi adapter behind the runtime port, each pi process under its own reaper in a slot of its own; the control plane's choice of a session's runtime, its record on the turn, and the dispatch gates on the gen's runtime and the runtime's capabilities, OpenCode staying the default; a pi turn's sub-agents, within its mode; a sentinel fix's edits held to test and doc paths on pi) (shipped)"},
	{"docs/DECISIONS.md", "139", "fresh-lineage continuity (shipped)"},
	{"docs/DECISIONS.md", "140", "a deadline stop is an interruption"},
	{"docs/DECISIONS.md", "211", "choosing the runtime (PRs 1-6 of 6 shipped: a turn whose model its session's runtime cannot run is refused at dispatch; every session records its runtime, backfilled and NOT NULL, shown in the API, MCP and the session rail; a session's runtime is chosen at creation, another than the default by an admin alone, and refused early where a model enters; an automation pins its runtime at creation or later, another than the default by an admin alone, and a run its runtime cannot serve fails before any session, with its reason; each turn's runtime, model and effort are readable after the fact and shown on its timeline line, and the analytics break cost down by runtime; the counter-reviewer is pinned only to a model its session's runtime runs, and a deep review whose counter-review was not cross-family says so) (shipped)"},
	{"docs/DECISIONS.md", "273", "a model enters the catalogue from Settings only once a turn has run on it with a price (PRs 1-6 of 6 shipped: the row, priced, banded and audited, #477; pi learns a model from its models file, #476; the probe activates a model once a priced turn ran on it, #478; dispatch serves the active models and refuses the inactive ones, naming why, #479; an automation's model, and its launch held while that model is inactive, never struck, #480; the Models tab in Settings, the composer's added models on pi sessions, the automation's model and held Health, and the plan text, #484; and the probe runner's claim, which never rolls back a transaction it could not begin, #483) (shipped)"},
	{"docs/DECISIONS.md", "207", "what the review measures need, recorded where it happens (PRs 1-2 of 3 shipped: each verdict records its kind, `review_verdicts.kind` (`whole` for a review attempt, `unknown` for any other turn until Step 212 records a turn's mode, NULL before the column), and each finding's presence in it, `review_verdict_findings` (reported or carried over, with its severity, stored status, standing, source, addition check and first publication; migration 000207), written in the verdict's own transaction, #516; and whether the turn's trace shows the primary fact-check run the verdict reported done, `review_verdicts.fact_check_corroborated` (true, false, or NULL when the run was reported skipped or the trace could not show it; migration 000210), recorded only; PR 3, each run's counts and the counter-review's removals from the engine's run record after Steps 276 and 278, is to come; the decisions are in docs/DECISIONS.md)"},
	{"docs/DECISIONS.md", "212", "a narrowed review request never stands for the whole pull request (1 of 6 pull requests shipped: each turn records what its review covers, `turns.review_mode`, whole for a review attempt and narrowed for a mention that is none, and a verdict's kind is read off it, migration 000230)"},
	{"docs/DECISIONS.md", "213", "a verdict's findings, inline on the diff"},
	{"docs/DECISIONS.md", "214", "a delta re-review of a stack layer (experimental, shadow)"},
	{"docs/DECISIONS.md", "215", "an unresolved review conversation blocks auto-merge"},
	{"docs/DECISIONS.md", "236", "the fact-check and the counter-review carry their own instruction"},
	{"docs/DECISIONS.md", "237", "a finding re-reported after its fix blocks again (shipped)"},
	{"docs/DECISIONS.md", "238", "how a blocking finding stops blocking: fixed, or dismissed (PRs 1-4 of 4 shipped: a rebuttal records its head, `review_findings.rebutted_head_sha` (the head of the pull request's latest verdict, NULL when it has none; migration 000209), and a rebutted finding reads as dismissed, a standing of its own listed apart from every count; the four finding-status enums are open (contracts 1.55.0); a dismissed finding keeps its pull request from the auto-merge worker through the merge criterion `dismissed_findings`, and a person's Merge click merges it by naming each one through a confirmation, an applicable acceptance being the click's only exception (contracts 1.57.0, mockups decision 80); a review states which answered findings it found fixed: every lane that composes the already-answered block records the identities it lists on the turn (`turns.review_given_findings`, migration 000213), and a verdict's typed outcome per answered finding (`findingOutcomes`, `fixed`) is matched against that set and recorded in its history (contracts 1.60.0); a fix a later whole review confirms stops blocking: a finding given to a whole review that states it fixed, after its file changed by blob since the head where it was raised, becomes `fixed` (`review_findings.fixed_head_sha`, migration 000216), and lapses back to open when a verdict restates it or is posted at a head where it was stated, applied and merged fixes lapsing the same way, only the newest attempt's verdict confirming or ending a fix (contracts 1.65.0, mockups decision 81); the decisions are in docs/DECISIONS.md) (shipped)"},
	{"migrations/000209_review_findings_rebutted_head.up.sql", "238", "how a blocking finding stops blocking: fixed, or dismissed (PRs 1-4 of 4 shipped: a rebuttal records its head, `review_findings.rebutted_head_sha` (the head of the pull request's latest verdict, NULL when it has none; migration 000209), and a rebutted finding reads as dismissed, a standing of its own listed apart from every count; the four finding-status enums are open (contracts 1.55.0); a dismissed finding keeps its pull request from the auto-merge worker through the merge criterion `dismissed_findings`, and a person's Merge click merges it by naming each one through a confirmation, an applicable acceptance being the click's only exception (contracts 1.57.0, mockups decision 80); a review states which answered findings it found fixed: every lane that composes the already-answered block records the identities it lists on the turn (`turns.review_given_findings`, migration 000213), and a verdict's typed outcome per answered finding (`findingOutcomes`, `fixed`) is matched against that set and recorded in its history (contracts 1.60.0); a fix a later whole review confirms stops blocking: a finding given to a whole review that states it fixed, after its file changed by blob since the head where it was raised, becomes `fixed` (`review_findings.fixed_head_sha`, migration 000216), and lapses back to open when a verdict restates it or is posted at a head where it was stated, applied and merged fixes lapsing the same way, only the newest attempt's verdict confirming or ending a fix (contracts 1.65.0, mockups decision 81); the decisions are in docs/DECISIONS.md) (shipped)"},
	{"migrations/000213_review_finding_outcomes.up.sql", "238", "how a blocking finding stops blocking: fixed, or dismissed (PRs 1-4 of 4 shipped: a rebuttal records its head, `review_findings.rebutted_head_sha` (the head of the pull request's latest verdict, NULL when it has none; migration 000209), and a rebutted finding reads as dismissed, a standing of its own listed apart from every count; the four finding-status enums are open (contracts 1.55.0); a dismissed finding keeps its pull request from the auto-merge worker through the merge criterion `dismissed_findings`, and a person's Merge click merges it by naming each one through a confirmation, an applicable acceptance being the click's only exception (contracts 1.57.0, mockups decision 80); a review states which answered findings it found fixed: every lane that composes the already-answered block records the identities it lists on the turn (`turns.review_given_findings`, migration 000213), and a verdict's typed outcome per answered finding (`findingOutcomes`, `fixed`) is matched against that set and recorded in its history (contracts 1.60.0); a fix a later whole review confirms stops blocking: a finding given to a whole review that states it fixed, after its file changed by blob since the head where it was raised, becomes `fixed` (`review_findings.fixed_head_sha`, migration 000216), and lapses back to open when a verdict restates it or is posted at a head where it was stated, applied and merged fixes lapsing the same way, only the newest attempt's verdict confirming or ending a fix (contracts 1.65.0, mockups decision 81); the decisions are in docs/DECISIONS.md) (shipped)"},
	{"migrations/000216_review_findings_fixed_head.up.sql", "238", "how a blocking finding stops blocking: fixed, or dismissed (PRs 1-4 of 4 shipped: a rebuttal records its head, `review_findings.rebutted_head_sha` (the head of the pull request's latest verdict, NULL when it has none; migration 000209), and a rebutted finding reads as dismissed, a standing of its own listed apart from every count; the four finding-status enums are open (contracts 1.55.0); a dismissed finding keeps its pull request from the auto-merge worker through the merge criterion `dismissed_findings`, and a person's Merge click merges it by naming each one through a confirmation, an applicable acceptance being the click's only exception (contracts 1.57.0, mockups decision 80); a review states which answered findings it found fixed: every lane that composes the already-answered block records the identities it lists on the turn (`turns.review_given_findings`, migration 000213), and a verdict's typed outcome per answered finding (`findingOutcomes`, `fixed`) is matched against that set and recorded in its history (contracts 1.60.0); a fix a later whole review confirms stops blocking: a finding given to a whole review that states it fixed, after its file changed by blob since the head where it was raised, becomes `fixed` (`review_findings.fixed_head_sha`, migration 000216), and lapses back to open when a verdict restates it or is posted at a head where it was stated, applied and merged fixes lapsing the same way, only the newest attempt's verdict confirming or ending a fix (contracts 1.65.0, mockups decision 81); the decisions are in docs/DECISIONS.md) (shipped)"},
	{"docs/DECISIONS.md", "242", "eligibility names every unmet criterion (PRs 1-5 of 5 shipped: one pure function lists every unmet merge criterion with its kind, the single-reason engine read off it, #492; the GitHub adapter reports CI still running at an open pull request's head as pending, #495; the Merge click, the inbox and the auto-merge worker each assess once and name every criterion, a release cut refused on every path, #496; the inbox row and the Merge refusal carry the list on the wire, contracts 1.52.0, #501; and the inbox row and a refused Merge list what remains, mockup decision 64 and the plan text, #502) (shipped)"},
	{"docs/DECISIONS.md", "270", "every guard counts what it refused, and one that never refuses, or is never evaluated, is listed (PRs 1-5 of 5 shipped: one registry, `guard.Registry` in `internal/domain/guard`, names the seven verdict floors, the nineteen merge criteria, the two session bounds and the two operator switches, with each one's host, closed reasons, existing event counter, counting and readout; a floor refuses above the reported risk's baseline (`ShippableAssessment.AboveBaseline`), a criterion when unmet, unwaived and not waiting, and `MergeAssessment.Evaluated` and `reviewpost.CounterReviewEvaluated` say which were read, with no class, criterion or eligibility answer changed; `ops.ScanGuardRegistry` fails the build on a guard the domain declares with no entry, a floor or criterion built outside its registered producers, an unregistered caller of the evaluating functions, a production call of `ComputeEligible`, a switch site that stops counting, and a guard with no refusal test; #514; a verdict's floors are counted once per pull request and head: `guard_cases` (migration 000208) records each case, `guardcount.Recorder` writes it after the verdict's commit and adds `guard_cases_evaluated_total`, `guard_cases_refused_total` and `guard_host_cases_total`, every registered series starting at 0, and a recorder that fails or is absent changes nothing the endpoint answers or stores, #515; the merge criteria are counted at the Merge click and at the auto-merge worker's tick, once per pull request and live head under each host, from `MergeAssessment.Evaluated` and its unmet, unwaived entries that are not waiting, so a tick repeated on one head is one case, and neither host's answer depends on the recorder, #520; the session guard's two bounds are counted once per session under the host turn_admitted, an admission's in the admitting transaction and a refusal's where every refusal path records it, each in a savepoint, so a recorder that fails, or a statement of its own that fails, changes nothing the guard answers or writes, #521; the readout ships as the `GuardNeverEvaluated` alert, the guards dashboard and the case query `queries/guard-cases.sql` in `deploy/observability/`, with `docs/runbooks/guard-readout.md`, over the owner's 7 days and 20 cases, \"never evaluated\" alone alerting, and `TestGuardReadout_CoversRegistry` reads the readout against the registry; docs/DECISIONS.md Step 270 decisions 1-21, technical plan §33.6) (shipped)"},
	{"docs/DECISIONS.md", "277", "one attempt composer, and the bundle stored on the turn (4 of 5 pull requests shipped: each dispatch of a review session's turn records on it what its gen was told of its counter-reviewer and what its prompt asked of a verdict's findings, migration 000227; the four lanes that create a review turn compose its attempt in one place, `internal/app/reviewattempt`; a composed attempt gives the review engine's bundle, within its limits, and that bundle renders back to the same prompt; that bundle is stored with the attempt's turn, or why it has none, migration 000229, and each send of the turn renders its prompt from it, the text still stored beside it)"},
	{"docs/DECISIONS.md", "278", "the review's passes are run by the engine, not by the reviewer"},
	{"docs/DECISIONS.md", "321", "decision tracing filed in the plan (shipped)"},
	{"docs/DECISIONS.md", "322", "each step of a pi turn records what was in its context and the decision it took (PRs (a) and (b) of 2 shipped: the control plane's half, the domain normaliser `decisiontrace.Normalize` at the exact and class levels, free text kept only as an HMAC under the optional `NARVI_TRACE_KEY`, `turn_step_manifests` on §25.15's key and attribution (migration 000212), the `step_manifest` event consumed and never stored in events, `GET /api/sessions/{sessionID}/turns/{turnID}/steps`, contracts 1.58.0, and §46.5's checks extended, #539; pi's half, Narvi's extension tracing each provider request of the `anthropic-messages` family from `before_provider_request` without changing it, pi's adapter joining its spans with the tool facts into units and sending `step_manifest` after each step's `step_finish`, the `decision_trace` capability declared by pi alone and read as `ListTurnStepsResponse.trace`, contracts 1.59.0) (shipped)"},
	{"docs/DECISIONS.md", "323", "a step's context, an influence measure and the units' aggregate, drawn (shipped)"},
	{"docs/DECISIONS.md", "324", "each unit's presence across a deployment's sessions (shipped)"},
	{"docs/DECISIONS.md", "327", "the exact provider request of each step, kept 14 days on a repository's opt-in (shipped)"},
	{"docs/DECISIONS.md", "328", "a stored step replayed with units removed, and the feasibility tool (PRs 1 and 2 of 3 shipped: the planner and its statistics, `internal/domain/influence`, which decides from counts alone which masks to replay and what they say; the arms, each unit tied to its bytes in the stored request, and the decision read from a response; nothing calls them yet)"},
	{"docs/DECISIONS.md", "329", "the feasibility measure, run once against its written thresholds"},
	{"docs/DECISIONS.md", "331", "an administrator measures what weighed on one decision"},
	{"docs/DECISIONS.md", "333", "a repository's hooks run as the runtime's user, as its services do (shipped)"},
	{"docs/DECISIONS.md", "334", "Docker in a session, under the runtime's user, designed later"},
	{"docs/DECISIONS.md", "48", "sentinels + suggestions"},
	{"docs/DECISIONS.md", "337", "a turn that owes an artifact is told before its time runs out, designed before it is built"},
	{"docs/guides/README.md", "64", "plan mode: follow-up intent classification (amend vs answer)"},
	{"docs/guides/README.md", "77", "ops"},
	{"docs/guides/README.md", "78", "launch readiness"},
	{"docs/guides/README.md", "165", "the document and its drift test"},
	{"docs/guides/README.md", "178", "the guide drift check only runs in the direction that does not fail"},
	{"docs/guides/github.md", "48", "sentinels + suggestions"},
	{"docs/guides/github.md", "63", "review: learned false-positive patterns"},
	{"docs/guides/github.md", "65", "review: automatic re-review on new commits"},
	{"docs/guides/github.md", "69", "review deep path: adversarial counter-review + readout measurement"},
	{"docs/guides/slack.md", "64", "plan mode: follow-up intent classification (amend vs answer)"},
	{"docs/runbooks/README.md", "73", "cloud identity: OIDC federation + kubeconfig"},
	{"docs/runbooks/README.md", "74", "sandbox substrate: docker, egress policy, toolchain"},
	{"docs/runbooks/README.md", "76", "cohort rollout"},
	{"docs/runbooks/autonomy-freeze.md", "232", "a held automation invocation can be fanned out, never discarded"},
	{"docs/runbooks/control-plane.md", "216", "a live session actor pins a query connection"},
	{"docs/runbooks/image-builds.md", "26", "image builds"},
	{"docs/runbooks/sandbox-capability-refusals.md", "74", "sandbox substrate: docker, egress policy, toolchain"},
	{"docs/runbooks/signing-key-rotation.md", "73", "cloud identity: OIDC federation + kubeconfig"},
	{"docs/runbooks/signing-key-rotation.md", "74", "sandbox substrate: docker, egress policy, toolchain"},
	{"docs/runbooks/signing-key-rotation.md", "76", "cohort rollout"},
	{"docs/runbooks/slow-boot-and-spawn.md", "77", "ops"},
	{"docs/runbooks/watchdog-false-alarms.md", "24", "two-phase terminalization"},
	{"migrations/000015_sandbox_token_hash.up.sql", "13", "sandbox-agent: supervisor"},
	{"migrations/000015_sandbox_token_hash.up.sql", "15", "sandbox-agent: git + credentials"},
	{"migrations/000015_sandbox_token_hash.up.sql", "18", "wshub: sandbox socket"},
	{"migrations/000015_sandbox_token_hash.up.sql", "21", "e2e happy path"},
	{"migrations/000016_ws_tokens.up.sql", "18", "wshub: sandbox socket"},
	{"migrations/000016_ws_tokens.up.sql", "20", "auth v1"},
	{"migrations/000017_auth_v1.up.sql", "21", "e2e happy path"},
	{"migrations/000018_session_repos.up.sql", "4", "postgres: core schema"},
	{"migrations/000018_session_repos.up.sql", "21", "e2e happy path"},
	{"migrations/000022_sandbox_snapshot_id.up.sql", "21", "e2e happy path"},
	{"migrations/000022_sandbox_snapshot_id.up.sql", "22", "snapshots & restore"},
	{"migrations/000023_sandbox_pre_suspect_status.up.sql", "24", "two-phase terminalization"},
	{"migrations/000024_image_builds.up.sql", "26", "image builds"},
	{"migrations/000025_mock_config_contract_drift.up.sql", "10", "domain: Environment scoping"},
	{"migrations/000025_mock_config_contract_drift.up.sql", "27", "mocking + contract drift"},
	{"migrations/000026_turn_dispatch_gen.up.sql", "28", "turn recovery"},
	{"migrations/000027_webhook_deliveries.up.sql", "31", "webhook toolkit"},
	{"migrations/000027_webhook_deliveries.up.sql", "32", "GitHub ingress"},
	{"migrations/000027_webhook_deliveries.up.sql", "33", "Slack ingress"},
	{"migrations/000027_webhook_deliveries.up.sql", "34", "Linear ingress"},
	{"migrations/000028_github_pr_sessions.up.sql", "31", "webhook toolkit"},
	{"migrations/000028_github_pr_sessions.up.sql", "32", "GitHub ingress"},
	{"migrations/000029_slack_thread_sessions.up.sql", "33", "Slack ingress"},
	{"migrations/000030_linear_agent_sessions.up.sql", "34", "Linear ingress"},
	{"migrations/000140_identities_oidc_provider.up.sql", "164", "OIDC sign-in"},
	{"migrations/000149_session_spawn_source_mcp.up.sql", "183", "plan, revision and stop over MCP (4 PRs — the mcp source, delegation, plan decisions and stop, all shipped)"},
	{"migrations/000150_session_create_idempotency_key.up.sql", "183", "plan, revision and stop over MCP (4 PRs — the mcp source, delegation, plan decisions and stop, all shipped)"},
	{"migrations/000151_session_stop_requested_at.up.sql", "217", "stopping a session, and every session it started"},
	{"migrations/000031_linear_installations.up.sql", "20", "auth v1"},
	{"migrations/000031_linear_installations.up.sql", "34", "Linear ingress"},
	{"migrations/000032_github_pr_sessions_session_id_idx.up.sql", "32", "GitHub ingress"},
	{"migrations/000032_github_pr_sessions_session_id_idx.up.sql", "35", "outbox delivery"},
	{"migrations/000033_intent_classifier.up.sql", "36", "intent classifier"},
	{"migrations/000034_plan_mode.up.sql", "33", "Slack ingress"},
	{"migrations/000034_plan_mode.up.sql", "34", "Linear ingress"},
	{"migrations/000034_plan_mode.up.sql", "36", "intent classifier"},
	{"migrations/000034_plan_mode.up.sql", "37", "plan mode (web)"},
	{"migrations/000034_plan_mode.up.sql", "38", "plan mode (cross-channel)"},
	{"migrations/000035_plan_mode_cross_channel.up.sql", "37", "plan mode (web)"},
	{"migrations/000035_plan_mode_cross_channel.up.sql", "38", "plan mode (cross-channel)"},
	{"migrations/000036_identity_link_prompts.up.sql", "39", "identities + full RBAC"},
	{"migrations/000038_turn_progress_notified.up.sql", "35", "outbox delivery"},
	{"migrations/000039_image_builds_shared_fingerprint.up.sql", "41", "warm boot: shared image fingerprint"},
	{"migrations/000040_image_builds_refresh_pump.up.sql", "42", "warm boot: refresh pump + hook policy"},
	{"migrations/000044_repo_settings.up.sql", "47", "server-side verdict"},
	{"migrations/000045_sessions_child_sessions.up.sql", "48", "sentinels + suggestions"},
	{"migrations/000046_review_findings.up.sql", "45", "domain/review"},
	{"migrations/000046_review_findings.up.sql", "48", "sentinels + suggestions"},
	{"migrations/000046_review_findings.up.sql", "62", "review verdict persistence, analytics, digest & automated approval"},
	{"migrations/000046_review_findings.up.sql", "63", "review: learned false-positive patterns"},
	{"migrations/000047_sentinel_fixes.up.sql", "48", "sentinels + suggestions"},
	{"migrations/000048_repo_settings_sentinel_autofix.up.sql", "47", "server-side verdict"},
	{"migrations/000048_repo_settings_sentinel_autofix.up.sql", "48", "sentinels + suggestions"},
	{"migrations/000049_handoff_sentinel_runs.up.sql", "49", "handoff-readiness sentinel"},
	{"migrations/000050_release_manifest_pending.up.sql", "32", "GitHub ingress"},
	{"migrations/000051_automations.up.sql", "51", "automations: engine"},
	{"migrations/000051_automations.up.sql", "52", "automations: triggers & extras"},
	{"migrations/000052_automation_invocations.up.sql", "52", "automations: triggers & extras"},
	{"migrations/000052_automation_invocations.up.sql", "76", "cohort rollout"},
	{"migrations/000053_automation_runs.up.sql", "76", "cohort rollout"},
	{"migrations/000055_automations_triggers_and_extras.up.sql", "51", "automations: engine"},
	{"migrations/000055_automations_triggers_and_extras.up.sql", "52", "automations: triggers & extras"},
	{"migrations/000055_automations_triggers_and_extras.up.sql", "53", "provider credential injection"},
	{"migrations/000056_provider_credentials.up.sql", "52", "automations: triggers & extras"},
	{"migrations/000056_provider_credentials.up.sql", "53", "provider credential injection"},
	{"migrations/000056_provider_credentials.up.sql", "54", "domain/workflow + loopguard + schema"},
	{"migrations/000057_workflows.up.sql", "54", "domain/workflow + loopguard + schema"},
	{"migrations/000057_workflows.up.sql", "55", "workflow execution engine"},
	{"migrations/000057_workflows.up.sql", "56", "workflow HITL gate + circuit breaker"},
	{"migrations/000057_workflows.up.sql", "91", "workflow canvas editor"},
	{"migrations/000058_workflow_hitl.up.sql", "54", "domain/workflow + loopguard + schema"},
	{"migrations/000058_workflow_hitl.up.sql", "56", "workflow HITL gate + circuit breaker"},
	{"migrations/000059_repo_settings_rwx_preview.up.sql", "48", "sentinels + suggestions"},
	{"migrations/000059_repo_settings_rwx_preview.up.sql", "57", "RWX provider + previews"},
	{"migrations/000060_artifacts_upload_lifecycle.up.sql", "58", "uploads"},
	{"migrations/000061_provider_credentials_user_scope.up.sql", "59", "models"},
	{"migrations/000062_chatgpt_oauth_credentials.up.sql", "59", "models"},
	{"migrations/000063_turn_session_effort.up.sql", "59", "models"},
	{"migrations/000064_workflow_step_definitions_effort.up.sql", "59", "models"},
	{"migrations/000065_decision_inbox_indexes.up.sql", "60", "decision inbox: read model + API"},
	{"migrations/000066_builder_epistemic_check.up.sql", "61", "domain/turn: builder epistemic pre-action check"},
	{"migrations/000067_review_verdicts.up.sql", "45", "domain/review"},
	{"migrations/000067_review_verdicts.up.sql", "46", "review sessions"},
	{"migrations/000067_review_verdicts.up.sql", "47", "server-side verdict"},
	{"migrations/000067_review_verdicts.up.sql", "62", "review verdict persistence, analytics, digest & automated approval"},
	{"migrations/000068_github_pr_sessions_pending_head_sha.up.sql", "46", "review sessions"},
	{"migrations/000068_github_pr_sessions_pending_head_sha.up.sql", "62", "review verdict persistence, analytics, digest & automated approval"},
	{"migrations/000069_repo_settings_auto_approval.up.sql", "62", "review verdict persistence, analytics, digest & automated approval"},
	{"migrations/000070_auto_approval_outcomes.up.sql", "62", "review verdict persistence, analytics, digest & automated approval"},
	{"migrations/000071_digest_send_state.up.sql", "62", "review verdict persistence, analytics, digest & automated approval"},
	{"migrations/000072_turns_review_head_sha.up.sql", "46", "review sessions"},
	{"migrations/000072_turns_review_head_sha.up.sql", "47", "server-side verdict"},
	{"migrations/000072_turns_review_head_sha.up.sql", "61", "domain/turn: builder epistemic pre-action check"},
	{"migrations/000072_turns_review_head_sha.up.sql", "62", "review verdict persistence, analytics, digest & automated approval"},
	{"migrations/000073_review_false_positive_patterns.up.sql", "59", "models"},
	{"migrations/000073_review_false_positive_patterns.up.sql", "63", "review: learned false-positive patterns"},
	{"migrations/000074_plan_followup.up.sql", "64", "plan mode: follow-up intent classification (amend vs answer)"},
	{"migrations/000075_github_pr_sessions_retrigger.up.sql", "46", "review sessions"},
	{"migrations/000075_github_pr_sessions_retrigger.up.sql", "65", "review: automatic re-review on new commits"},
	{"migrations/000076_repo_settings_auto_retrigger_review.up.sql", "47", "server-side verdict"},
	{"migrations/000076_repo_settings_auto_retrigger_review.up.sql", "65", "review: automatic re-review on new commits"},
	{"migrations/000077_review_verdicts_digest.up.sql", "62", "review verdict persistence, analytics, digest & automated approval"},
	{"migrations/000077_review_verdicts_digest.up.sql", "66", "review digest: verdict as merge readout"},
	{"migrations/000078_review_verdicts_description_adequacy.up.sql", "66", "review digest: verdict as merge readout"},
	{"migrations/000078_review_verdicts_description_adequacy.up.sql", "67", "review digest: description adequacy + graduated remediation"},
	{"migrations/000079_repo_settings_description_autofix.up.sql", "47", "server-side verdict"},
	{"migrations/000079_repo_settings_description_autofix.up.sql", "67", "review digest: description adequacy + graduated remediation"},
	{"migrations/000080_turns_review_depth.up.sql", "68", "review triage: deterministic light/deep routing"},
	{"migrations/000081_review_verdicts_review_path.up.sql", "62", "review verdict persistence, analytics, digest & automated approval"},
	{"migrations/000081_review_verdicts_review_path.up.sql", "68", "review triage: deterministic light/deep routing"},
	{"migrations/000082_repo_settings_review_depth.up.sql", "47", "server-side verdict"},
	{"migrations/000082_repo_settings_review_depth.up.sql", "67", "review digest: description adequacy + graduated remediation"},
	{"migrations/000082_repo_settings_review_depth.up.sql", "68", "review triage: deterministic light/deep routing"},
	{"migrations/000083_turns_review_depth_decision.up.sql", "36", "intent classifier"},
	{"migrations/000083_turns_review_depth_decision.up.sql", "46", "review sessions"},
	{"migrations/000083_turns_review_depth_decision.up.sql", "68", "review triage: deterministic light/deep routing"},
	{"migrations/000084_review_verdicts_counter_review.up.sql", "66", "review digest: verdict as merge readout"},
	{"migrations/000084_review_verdicts_counter_review.up.sql", "69", "review deep path: adversarial counter-review + readout measurement"},
	{"migrations/000085_repo_settings_review_cost_budget.up.sql", "69", "review deep path: adversarial counter-review + readout measurement"},
	{"migrations/000086_review_digest_section_feedback.up.sql", "63", "review: learned false-positive patterns"},
	{"migrations/000086_review_digest_section_feedback.up.sql", "69", "review deep path: adversarial counter-review + readout measurement"},
	{"migrations/000087_image_cache_versions.up.sql", "43", "warm boot: dependency-work reduction (3 PRs — (a)+(b)+(c) all shipped)"},
	{"migrations/000088_plan_builtin_passthrough.up.sql", "37", "plan mode (web)"},
	{"migrations/000088_plan_builtin_passthrough.up.sql", "38", "plan mode (cross-channel)"},
	{"migrations/000088_plan_builtin_passthrough.up.sql", "55", "workflow execution engine"},
	{"migrations/000088_plan_builtin_passthrough.up.sql", "56", "workflow HITL gate + circuit breaker"},
	{"migrations/000088_plan_builtin_passthrough.up.sql", "91", "workflow canvas editor"},
	{"migrations/000089_turns_dispatched_event_id.up.sql", "71", "review: post-hoc sub-task corroboration"},
	{"migrations/000090_sandbox_secrets.up.sql", "52", "automations: triggers & extras"},
	{"migrations/000090_sandbox_secrets.up.sql", "53", "provider credential injection"},
	{"migrations/000090_sandbox_secrets.up.sql", "72", "sandbox secrets & opencode config"},
	{"migrations/000091_opencode_configs.up.sql", "72", "sandbox secrets & opencode config"},
	{"migrations/000092_oidc_signing_keys.up.sql", "73", "cloud identity: OIDC federation + kubeconfig"},
	{"migrations/000093_cloud_identity_bindings.up.sql", "73", "cloud identity: OIDC federation + kubeconfig"},
	{"migrations/000094_cluster_bindings.up.sql", "72", "sandbox secrets & opencode config"},
	{"migrations/000094_cluster_bindings.up.sql", "73", "cloud identity: OIDC federation + kubeconfig"},
	{"migrations/000095_environment_docker_egress.up.sql", "74", "sandbox substrate: docker, egress policy, toolchain"},
	{"migrations/000096_repo_settings_sessions_enabled.up.sql", "47", "server-side verdict"},
	{"migrations/000096_repo_settings_sessions_enabled.up.sql", "76", "cohort rollout"},
	{"migrations/000096_repo_settings_sessions_enabled.up.sql", "104", "shadow operator surface"},
	{"migrations/000097_release_manifest_checks.up.sql", "84", "ui code review + release review"},
	{"migrations/000101_repo_settings_live_egress_enabled.up.sql", "104", "shadow operator surface"},
	{"migrations/000103_outbox_shadow_epoch.up.sql", "104", "shadow operator surface"},
	{"migrations/000125_platform_analytics_indexes.up.sql", "120", "analytics: platform-wide rollup"},
	{"migrations/000127_release_manifest_checks_composition.up.sql", "125", "release composition findings"},
	{"migrations/000131_turns_dispatched_message_id.up.sql", "173", "a review verdict does not know what it reviewed"},
	{"migrations/000187_review_verdicts_reported_risk_level.up.sql", "233", "a verdict's class, its risk label and its formal review follow its own findings (PRs 1-2 of 2 shipped: the class, the risk and its label, and the formal review derived from the open findings, with the recorded policy version the older of the dispatch stamp and the binary's; the policy version bumped to 2, so a verdict recorded before is not eligible) (shipped)"},
	{"migrations/000188_review_findings_live_seen_at.up.sql", "233", "a verdict's class, its risk label and its formal review follow its own findings (PRs 1-2 of 2 shipped: the class, the risk and its label, and the formal review derived from the open findings, with the recorded policy version the older of the dispatch stamp and the binary's; the policy version bumped to 2, so a verdict recorded before is not eligible) (shipped)"},
}

// stepRefPinKey is the map key TestStepRefsPinnedToPlanRows and the
// mutation-boundary test both use to match a scanned StepCitation to a
// stepRefPin: (file, number), never number alone.
func stepRefPinKey(file, num string) string { return file + "\x00" + num }

// TestStepRefsPinnedToPlanRows is Step 128's second half: rather than
// banning a Step citation under these roots (stepref.go's own
// TestNoStepRefInSource does that for internal/cmd/controlplane/extension/
// contracts/web-src, and stepref_pin.go's own top doc comment says why that
// is the wrong shape here), this PINS each one -- asserting it still
// resolves to the plan row it named when Step 128's sweep verified it, by
// title, not merely by number.
//
// Three ways to fail, all meaningful:
//
//  1. A citation exists in source whose row's title has moved on from the
//     pin. This is "a renumber silently invalidates a citation" made
//     concrete -- the number still resolves to SOME row, so nothing but a
//     title comparison catches it.
//  2. A citation exists with no pin for its (file, number) pair. Either
//     it is new since the last sweep (add it to stepRefPins above, after
//     verifying it against the plan) or an existing citation was edited to
//     name a different number (the same failure, because the OLD pin no
//     longer matches anything and the new pair is unpinned).
//  3. A pin has no matching citation left in source, so stepRefPins cannot
//     silently accumulate entries for citations since edited or removed.
func TestStepRefsPinnedToPlanRows(t *testing.T) {
	root := repoRoot(t)

	titles, err := LoadPlanStepTitles(root)
	if err != nil {
		t.Fatalf("LoadPlanStepTitles: %v", err)
	}
	if len(titles) == 0 {
		t.Fatal("LoadPlanStepTitles returned no rows at all -- the plan's table format probably changed under planStepRowPattern")
	}

	citations, err := ScanStepCitationsForPinning(root, stepRefPinScanRoots)
	if err != nil {
		t.Fatalf("ScanStepCitationsForPinning: %v", err)
	}

	cited := make(map[string][]StepCitation)
	for _, c := range citations {
		cited[stepRefPinKey(c.File, c.Num)] = append(cited[stepRefPinKey(c.File, c.Num)], c)
	}

	pins := make(map[string]stepRefPin, len(stepRefPins))
	for _, p := range stepRefPins {
		pins[stepRefPinKey(p.File, p.Num)] = p
	}

	for key, refs := range cited {
		pin, ok := pins[key]
		if !ok {
			t.Errorf("%s cites Step %s with no pin for this (file, number) pair (%s)\n"+
				"Either this is a new citation -- verify it against docs/IMPLEMENTATION_PLAN.md's own row %s "+
				"(title/content, never by shifting a number) and add it to stepRefPins -- or an existing "+
				"citation was edited to a different number, which is exactly the failure this check exists to catch.",
				refs[0].File, refs[0].Num, formatLocations(refs), refs[0].Num)
			continue
		}
		live, exists := titles[pin.Num]
		if !exists {
			t.Errorf("%s is pinned to Step %s (%q) but docs/IMPLEMENTATION_PLAN.md no longer has a row %s at all (%s)\n"+
				"The plan was renumbered out from under this citation -- find the row that now carries this content and re-pin.",
				pin.File, pin.Num, pin.Title, pin.Num, formatLocations(refs))
			continue
		}
		if live != pin.Title {
			t.Errorf("%s's Step %s citation has drifted from its pin: pinned=%q live=%q (%s)\n"+
				"This is what a renumber invalidating a citation looks like -- re-verify against the CURRENT plan "+
				"and either update stepRefPins or fix the citation in source.",
				pin.File, pin.Num, pin.Title, live, formatLocations(refs))
		}
	}

	for _, pin := range stepRefPins {
		if _, ok := cited[stepRefPinKey(pin.File, pin.Num)]; !ok {
			t.Errorf("stepRefPins has %s pinned to Step %s (%q) but no citation of it remains in that file under any of %v -- "+
				"remove the stale pin.", pin.File, pin.Num, pin.Title, stepRefPinScanRoots)
		}
	}
}

func formatLocations(refs []StepCitation) string {
	lines := make([]string, 0, len(refs))
	for _, r := range refs {
		lines = append(lines, fmt.Sprintf("%s:%d", r.File, r.Line))
	}
	return "cited at " + strings.Join(lines, ", ")
}

// TestStepRefsPinnedToPlanRows_MutationBoundary is Step 128's own
// mutation-verification, kept as a permanent test rather than a one-off
// manual check. It exercises the exact gap the manual pass against the real
// repo found (stepref_pin.go's own top doc comment): mutating a citation's
// number to ANOTHER REAL, already-pinned row must still fail, because the
// pin key is (file, number) and the mutated pair has no entry -- a
// number-only pin would have passed this silently, which is what happened
// on the first attempt at this file, before it shipped.
//
// Two independent mutations are proven, then both reverted (t.TempDir):
// (1) the plan's own row title changes under a still-cited number (a
// renumber in miniature), and (2) a citation is edited to a different,
// otherwise-valid number.
func TestStepRefsPinnedToPlanRows_MutationBoundary(t *testing.T) {
	dir := t.TempDir()

	writePlan := func(title74 string) {
		doc := "# plan\n\n| Step | Title | Content | Ref. |\n|---|---|---|---|\n" +
			"| 74 | " + title74 + " | irrelevant content | §27.5 |\n" +
			"| 75 | config/data seeding | irrelevant content | §10-P6 |\n"
		docsDir := filepath.Join(dir, "docs")
		if err := os.MkdirAll(docsDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(filepath.Join(docsDir, "IMPLEMENTATION_PLAN.md"), []byte(doc), 0o644); err != nil {
			t.Fatalf("WriteFile plan: %v", err)
		}
	}

	migDir := filepath.Join(dir, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	fixturePath := filepath.Join(migDir, "000095_fixture.up.sql")
	writeFixture := func(citedNum string) {
		src := fmt.Sprintf("-- Step %s (\"sandbox substrate: docker, egress policy, toolchain\") adds this column.\n", citedNum)
		if err := os.WriteFile(fixturePath, []byte(src), 0o644); err != nil {
			t.Fatalf("WriteFile fixture: %v", err)
		}
	}

	pins := []stepRefPin{
		{"migrations/000095_fixture.up.sql", "74", "sandbox substrate: docker, egress policy, toolchain"},
	}

	runScan := func() []string {
		titles, err := LoadPlanStepTitles(dir)
		if err != nil {
			t.Fatalf("LoadPlanStepTitles: %v", err)
		}
		citations, err := ScanStepCitationsForPinning(dir, []string{"migrations"})
		if err != nil {
			t.Fatalf("ScanStepCitationsForPinning: %v", err)
		}
		pinsByKey := make(map[string]stepRefPin, len(pins))
		for _, p := range pins {
			pinsByKey[stepRefPinKey(p.File, p.Num)] = p
		}
		var failures []string
		for _, c := range citations {
			pin, ok := pinsByKey[stepRefPinKey(c.File, c.Num)]
			if !ok {
				failures = append(failures, fmt.Sprintf("unpinned (file,num) at %s:%d: Step %s", c.File, c.Line, c.Num))
				continue
			}
			live, exists := titles[pin.Num]
			if !exists || live != pin.Title {
				failures = append(failures, fmt.Sprintf("%s:%d Step %s mismatch: pinned=%q live=%q", c.File, c.Line, c.Num, pin.Title, live))
			}
		}
		return failures
	}

	// Baseline: the fixture cites Step 74, the plan's row 74 matches the
	// pin, so the scan is clean.
	writePlan("sandbox substrate: docker, egress policy, toolchain")
	writeFixture("74")
	if failures := runScan(); len(failures) != 0 {
		t.Fatalf("expected a clean pin before mutation, got: %v", failures)
	}

	// Mutation 1: renumber-in-miniature. Step 74 now names something else
	// entirely, exactly as if a real renumber had repointed the row.
	writePlan("a completely different capability")
	failures := runScan()
	if len(failures) == 0 {
		t.Fatal("expected a renumbered plan to fail the pin, got no failures")
	}
	if !containsSubstring(failures, "000095_fixture.up.sql:1 Step 74 mismatch") {
		t.Errorf("expected a failure naming migrations/000095_fixture.up.sql:1's Step 74 mismatch, got: %v", failures)
	}
	writePlan("sandbox substrate: docker, egress policy, toolchain") // restore

	// Mutation 2: the citation itself is edited to name a DIFFERENT, real,
	// already-pinned-elsewhere row (75, "config/data seeding") instead of
	// its own 74. A number-only pin would pass this silently, since 75 is a
	// real, correctly-pinned Step somewhere else in the golden table --
	// this is the exact gap the manual sweep against the real repo found.
	writeFixture("75")
	failures = runScan()
	if len(failures) == 0 {
		t.Fatal("expected a citation repointed at a different real row to fail the pin, got no failures")
	}
	if !containsSubstring(failures, "unpinned (file,num) at "+filepath.ToSlash("migrations/000095_fixture.up.sql")+":1: Step 75") {
		t.Errorf("expected a failure naming the unpinned (file,num) pair for the repointed citation, got: %v", failures)
	}

	// Restore: back to the original citation and plan, clean again --
	// proves both failures above were the mutations, not a leftover.
	writeFixture("74")
	if failures := runScan(); len(failures) != 0 {
		t.Fatalf("expected a clean pin after restoring both mutations, got: %v", failures)
	}
}

func containsSubstring(haystack []string, needle string) bool {
	for _, h := range haystack {
		if strings.Contains(h, needle) {
			return true
		}
	}
	return false
}
