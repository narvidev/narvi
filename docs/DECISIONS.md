# Open decisions

Decisions this design cannot take for itself, and where each one is recorded.

## What this file is, and what it deliberately is not

It is an **index**, not a second copy. Where a decision belongs to a Step row or a technical-plan
section, that row or section stays authoritative and carries the full reasoning; this file holds a
pointer and one line of context. Copying the reasoning here would produce two records of the same
decision, free to drift apart — the failure this repository has now named in three separate places
and fixed in three more.

The exception is the last table. Those decisions have no row yet, precisely because taking them is
what would create one, so this file holds them in full until it does not have to.

**Not decided and decided-to-defer are different states.** A decision sitting here untouched is the
first. Recording a deferral is itself a decision, and it moves the entry to *taken* with `defer` as
its outcome and a reason — which is a materially different thing from an entry nobody has read. The
whole point of a register is that the difference stays visible; an open item that quietly reads as
"we're fine without it" is the same shape as an unassessed review rendering as a clean one.

Nothing here is a commitment to build. A decision to reject is as complete an outcome as a decision
to adopt, and an entry that leaves with `reject` and a reason has done its job.

## Taken, recorded in the row that owns them

| Decision | Outcome | Recorded in |
|---|---|---|
| How `sandbox-agent` stops running git against a runtime-owned `.git` | The separate git-dir — the only one of three shapes measured against real git rather than reasoned about | Step 171 |
| How `objects` is shared between the agent-owned git-dir and the runtime's own `.git` | A directory symlink, not `objects/info/alternates` — alternates was measured and rejected: an agent-written object never became visible to the runtime's own git through it, and this design needs both directions to stay pushable/committable from either side | Step 171 |
| Whether `packed-refs`/`index` symlinks survive git's own lockfile-based writes (`pack-refs --all`, `gc`, a packed stash's own pop) | Yes, measured directly — git's own lockfile machinery resolves the symlink and renames the new content over the TARGET it points at, never replacing the symlink itself, so the agent-owned link is never orphaned | Step 171 |
| How a repository stops being eligible for session creation (un-entitlement) | Explicit operator revocation, the only form that is true without network reachability. Shipped: admin-only revoke and restore, read in the same statement as eligibility, re-read at spawn, at dispatch, before a receipt re-send and before an automatic re-review; it does not pause automations itself, but their refused invocations count strikes | Step 152 |
| How the bot token's egress is scoped | Its own independent required-set entry, never folded into another | Step 153 |
| What a plan document reads from | The `plan_documents` snapshot is the read; recomputation is the fallback, not the reverse | Step 161 |
| Whether this project takes an RWX account | **Yes** (2026-09-17). The real-binary test loses its skip, so `Resume` is settled empirically — Step 57's first exit criterion, never once run. Unblocks Phases 17 and 18 | Step 163 |
| Mode B: kill, defer or build | **Build** (2026-09-17), in the separate repository, where it is already specified as Steps E5-E7. Building it in this repository was never one of the three. Step 107's baseline readout stays the reference input and its window keeps accruing; the decision was taken without waiting for it, deliberately rather than by oversight | Step 108 |
| Whether to expose this system to existing MCP clients | **Adopt** (2026-09-17). Independent of any native-client decision, and the bulk of the cost is an authentication surface Step 158's device flow does not provide | Step 180 onward |
| Whether a newly created automation can reach its secrets | **Adopt** (2026-09-17). Taken together with the line below rather than left separate | Step 184 |
| Whether the `automation` secret scope is completed | **Adopt** (2026-09-17). It has been schema-only since migration 000090 -- the column shipped so the follow-up would need no second migration, and this is that follow-up: CRUD at the scope, and candidate resolution in the sandbox delivery path. The register had named this a separate decision; it was taken with D-02 instead, and the row says so | Step 184 |
| How automation env vars reach a session | **Real process environment** (2026-09-17), not only the prompt preamble they are today. The generic `cmd.Env` mechanism already exists and carries two sources; this is a third contributor on a built path, and the append order it joins has to be decided rather than inherited. The preamble stays -- knowing a value and resolving it in a shell are different needs | Step 187 |
| What a check reports for a review that did not complete | **`action_required`** (2026-09-18). The only conclusion whose GitHub semantics match the truth: it does not satisfy a required check, and it tells a human an action is expected. Rejected `failure` (blocks, but lies by excess) and a permanent `in_progress` (honest, but indistinguishable from a crashed worker) | Step 174 |
| Whether a repository may make the review check required | **Yes** (2026-09-18), with a `queued` check published as soon as a PR enters scope, before any review starts -- otherwise a PR nobody triggered a review on carries no check at all and becomes mergeable by absence | Step 174 |
| What the check says when enforcement is off | **Exactly what it says when enforcement is on** (2026-09-18). A check that gates nothing is still a statement to every human reading the pull request | Step 174 |
| Whether browser-side errors and user feedback are captured | **Adopt** (2026-09-17). Server traces do not cover browser failures; reading them as coverage would be a capability claimed by adjacency | Step 185 |
| Whether session replay is adopted | **Adopt** (2026-09-17), decided separately from the line above because it is a choice about other people's data. Masking, activation and per-deployment data destination are all open inside the Step | Step 186 |
| Whether `ProviderFailureDiagnostic.Message` (§7.3) retains a provider's own error text verbatim, even when the provider echoes request content or a masked credential fragment back into it | **Retained verbatim** (2026-09-22). Less diagnostic information is the wrong direction for an allowlist built specifically so a support conversation with the provider is possible at all; the plan row's own "neither credentials nor request content" exit criterion is met a different way — containment is JSON-string encoding at the wire/journal boundary (`json.Marshal`'s default HTML-escaping, `translate.go`), never redacting or truncating text on suspicion, since Message is untrusted PROVIDER output, not this adapter's own construction. `buildProviderFailureDiagnostic` (internal/adapters/outbound/opencode/diagnostic.go) copies `err.Data.Message` unfiltered; `hostileProviderMessage` (internal/adapters/outbound/opencode/diagnostic_test.go) is the regression test pinning it, exercised through the same real json.Unmarshal→build→marshal path the credential-allowlist test uses. Reverses if a real provider is ever observed constructing an error message FROM raw provider-side secret material it should not have echoed at all, rather than merely reflecting content already visible to the requester (a request header, a fragment of the prompt) back at them — that is a different, worse failure mode a verbatim policy cannot answer for | Step 177 |
| Whether this deployment runs a pool of GitHub Apps | **Adopt** (2026-09-25), without waiting for a measured saturation. Justified in this design by roles one credential cannot hold (a check run can only be created by an App, and the one App this deployment mints for must stay read-only for §30.4), by rotation without an outage, and by one identity for each kind of write; adding Apps for rate-limit headroom is the operator's choice, recorded below | Phase 20 (Steps 190-197), §44 |
| Whether review quality is measured from a human's ruling on each finding (D-10) | **Adopt** (2026-09-28): a ruling per finding with a precision role per value, the measures recorded where they happen, and readouts that state their populations. Most of the mechanisms this needs already exist here; the defects found in them are Phase 11 rows | Steps 206-208, §21.5 |
| Whether a second agent runtime and provider accounts are adopted (D-11) | **Adopt** (2026-09-28), same request. A reading of the provider's terms on subscription credentials comes before any code (Step 209); a real turn on the real SDK in CI is the adapter's first exit criterion (Step 210); an account a user connects, subscription or API key, is used only where its owner selected it, never by automatic resolution | Steps 209-211, §45 |
| Whether Apps may be added to the pool for rate-limit headroom | **The operator's choice** (2026-09-28). The pool stays justified by roles; the runbook states the choice beside Section H of GitHub's Terms of Service, and the plan neither promises nor forbids it | Step 197, §44.1 |
| Which way an unreadable diff routes | **Deep** (2026-09-28). A missing size costs a thorough review, a missing scope costs a finding; §26.3's fail-open-to-light rule stays for the router's own errors | Step 199, §26.3 |
| Whether an unresolved review conversation blocks auto-merge eligibility | **Yes**, through a per-repository setting on by default (2026-09-28), so repositories without GitHub's conversation-resolution rule are covered too; a thread this system started with no human reply does not count | Step 215, §21.2 |
| Whether a train may be replanned | **Yes, on a human's explicit request** (2026-09-28): only links not yet started are replaced, started ones stay immutable, refused while a spawn is claimed | Step 147, §39.5b |
| What a session created over MCP records as its source | **`spawn_source = mcp`** (2026-09-28), set by the server from the MCP grant the /mcp authentication attaches, never from the request or the principal's credential type; opened among the contracts' open enums by a prior PR, then the migration. Rejected: recording it as `web`, which makes an MCP client's sessions indistinguishable from the browser's | Step 183, §43.1 |
| Whether the MCP surface is braked per grant (row 182's owner decision D5, which deferred it to row 183) | **Adopt** (2026-09-29), with the first tool that writes: `POST /mcp` is braked per grant after the bearer gate, a burst of 30 calls then one a second, answered `429` before anything runs; and `narvi_create_session` is braked per grant on its own, a burst of 5 calls then one a minute, a same-key retry counting as a call, since each session spends on models. Both are in memory, per replica, logged and never audited. Rejected: keying by client network, which brakes everyone behind one proxy as one; and no brake, which leaves nothing to bound a runaway client that can start sessions | Step 183, §43.6, §43.8 |
| Whether a narrowed review request may stand for the whole pull request (D-13) | **Never** (2026-09-28). One rule, recorded once, gives each verdict its kind from the turn it is attributed to; a follow-up mention is whole only when its text is exactly the re-run command, never by a model's reading; the mention that opens a review session is always a whole review, its text carried as a question; every reader reads whole verdicts only | Step 212, §21.1b |
| Whether OpenCode is upgraded or replaced by pi (D-14) | **Replace** (2026-12-02). Step 175's upgrade is closed; pi reaches §45.2's parity through its own per-process tool allowlist, a Narvi extension and one process per sub-agent, runs offline from a read-only agent directory, and OpenCode is removed once the stated criteria hold | Steps 210, 211, 271, 272 |
| Whether the review engine leaves the session harness and runs in target repositories' CI (D-15) | **Adopt** (2026-12-02), on five conditions: one engine, two hosts; the control plane stays the authority; the policy read from the default branch; no secret on a fork's run, model calls through an attempt-scoped relay; engine releases immutable, addressed by digest | Phase 24, Steps 276-285 |
| Whether a review may run code, tests or builds (D-15) | **Never** (2026-12-03), in either host: a review reads the tree under review and never executes it | Steps 279, 284 |
| Where Step 267's bench keeps its results and baselines | **Repository files** (2026-12-03): JSON under `evals/baselines/`, reviewed in pull requests and versioned with the prompts; never Postgres, since the bench runs in CI with no database | Step 267 |
| Step 267's first case set | **Twelve review cases and three clean pull requests** (2026-12-03): each case a defect this project's own adversarial reviews confirmed, rebuilt on Narvi's own code; plan and build cases join before Step 272's flip | Step 267 |
| Step 267's live-run spend ceiling | **10 USD by default, 25 USD at most** (2026-12-03) | Step 267 |
| Where the verdict's wire-to-domain conversion lives, shared by the endpoint and Step 267's bench | **An inbound-adapter package, `internal/adapters/inbound/verdictwire`** (2026-12-03): domain code never imports `restdtos`, and the bench need not import all of `httpapi` | Step 267 |
| How Step 267 matches a finding to a known defect | **Path equal and line inside one of the defect's locations, at most one defect per finding** (2026-12-03): a finding with no line matches nothing, severity is not compared, and a maximum matching keeps one finding on shared lines from counting several defects; precision counts only the findings that matching kept, so a duplicate counts against it | Step 267 |
| What Step 267 counts when a reviewer posts nothing usable | **The case stays measured** (2026-12-03): a refused payload or no verdict counts its defects as missed and is reported apart, since excluding it would raise recall exactly when the reviewer fails; on a clean case it fails the clean-pass ratio, which only a payload accepted with no finding passes | Step 267 |
| What a Step 267 case lists, and which commits it reads | **Every confirmed defect in its diff, at the narrowest commit pair** (2026-12-03): the commit that introduced the defect and its parent, with the ref that fetches it; listing one defect only would penalise a reviewer for finding a real one | Step 267 |
| How Step 267 chooses a clean case | **A small mechanical change where a defect is implausible** (2026-12-03): a rename, a moved constant, a dependency bump with its `go.sum`, a test-only fix, read for a promise its code does not keep; a docs-only pull request only if no code change qualifies. A review that recorded zero findings is not enough: four such pull requests in a row (#84, #89, #9, #83) held a promise-versus-code gap, and #83, still in the set when its gap was found, became a thirteenth review case with that defect (still on main, so its fixing commit is `null`). #256 replaced it | Step 267 |
| Where Step 267's stamp takes the model and effort from | **A committed `evals/target.json`, per depth** (2026-12-03), since the review model is deployment configuration, not code: the light path's model and effort, the deep path's model, effort (pinned to the `high` production forces) and counter-reviewer model, each `null` until the first live run names it, and while any is, nothing is measured; each recorded run carries the model, effort and counter-reviewer model it ran, which must be the stamp's for its depth | Step 267 |
| How Step 267 binds a recorded run to the depth triage gives its case | **The case carries its diff's triage signals, and replay recomputes the depth with the current `reviewtriage.Decide`** (2026-12-03), under the default configuration and size exclusions: a run at another depth reads "not measured". `make eval-triage`, run in the required checks job with the full history and every case's pull-request ref fetched, recomputes the signals from `git diff base...head` (every diff option pinned) with production's parsers and fails on a difference, a missing commit, a diff past production's 4 MiB read cap or no case, so a parser change or a hand edit cannot merge with a stale signal; the signals are left out of the case hash, so such a change moves only the cases whose depth moves. Chosen over a fingerprint of `reviewtriage.DefaultConfig()` in the stamp, which a change to a threshold, a glob or a parser in the code would not move | Step 267 |
| How Step 267's target says no counter-reviewer model is pinned | **The name `none`** (2026-12-03), as `extensionLockfile` does: `null` means not named yet and blocks every measurement, while production pins no counter-reviewer for a human-authored pull request or a single-provider deployment, the counter-review then running on the session's model | Step 267 |
| What binds a Step 267 recorded result besides its stamp | **The case each run ran, and the set's source** (2026-12-03): each run carries its case's hash and head, so a run of a case edited since reads "not measured" while the other cases stay measured, and a baseline is compared only with the same version of each case; a set marked `seed` is never measured, whatever its stamp, and `live` stays declarative until the live workflow records its run id. CI names a pull request touching `evals/cases/` or `evals/recorded/` | Step 267 |
| Which pi version Step 271 pins, and the Node it runs on | **pi 1.8.0** (2026-12-08), the latest stable release, with the pi-ai version it pins itself (1.8.0), on **Node 24.23.0** exactly, a Node 24 LTS of its own, apart from the image's Node 20. 2026-12-03 named pi 1.7.0; the owner moved it to 1.8.0 on 2026-12-08 because nothing ran on pi yet, so no measurement was lost. A later version only through a pull request that regenerates the catalogue and runs the bench live. Rejected: a floating 24.x; the image's Node 20 | Step 271 (decision 1) |
| Where Step 271's one pinned value lives | **`piruntime/package.json`, embedded in Go by `piruntime/embed.go`** (2026-12-08): its `narvi` block holds the runtime's name, the lockfile's SHA-256, the integrity of pi and pi-ai, Node's SHA-256 per architecture, and rg's and fd's version, release target and SHA-256 per architecture; CI and the image build read it with `jq`, the control plane and the sandbox agent through `piruntime.Pin()`. Rejected: a Go constant, which CI and the image build cannot read; Dockerfile ARGs; a bare text file with no binding to the lockfile | Step 271 (decision 2) |
| What pi's agent directory holds | **`/opt/narvi/pi/agent`, baked into the image, root-owned, 0555 and 0444, holding only `bin/rg` and `bin/fd`** (2026-12-08). Rejected: a writable or per-session agent directory; seeding a `settings.json`, which pi ignores in a read-only directory and which, writable, could redirect its provider calls through `httpProxy`. Measured the same day, on pi 1.7.0 and 1.8.0: with only `bin/` there, pi selects no model, since it refreshes model availability by opening and locking `auth.json` in that directory; an `auth.json` there that is a symlink to a file the runtime's user can write restores it. Where that file lives is decided below. Measured on 1.8.0 by the closed-spawn PR: a `settings.json` pi can read that declares a package runs its `npmCommand` at start, offline and under every closed flag (a lookup of global packages through `npm root -g`), so it is this directory being read-only, not a flag, that keeps such a file unread | Step 271 (decision 5) |
| What pi's model catalogue holds, and where it comes from | **Generated from the pinned pi-ai package's bundled model data by `piruntime/catalog/generate.mjs`, with no network** (2026-12-08): the three providers (`anthropic`, `google`, `openai`), chat models only; each model's `variants` from pi-ai's `getSupportedThinkingLevels`, in pi's order, and its `defaultLevel` from `clampThinkingLevel(model, "medium")`, so `off` for a model without reasoning; base prices plus `tiers`; `toolCall: true`; **a model whose input or output price is not strictly positive is unpriced, `cost: null`, never 0**; a `source` header names the package, its version and when its data was generated. The generated file is `internal/app/modelcatalog/snapshot.json`, which CI regenerates and compares; OpenCode's hand-kept snapshot becomes `opencode_snapshot.json` and still serves `/api/models` until Step 272. Rejected: `pi --list-models`, which lists only providers with a credential and prints no price; re-implementing pi's level logic in Go | Step 271 (decision 8) |
| Where pi's `rg` and `fd` come from | **Pinned release tarballs, each checked against a SHA-256 recorded in the pin** (2026-12-08): rg 14.1.1 against its published checksums, fd 10.5.2 against values computed from the release assets over HTTPS, since that project publishes none. Rejected: OS packages (older, not pinned); letting pi download the latest (refused offline, and not pinned); bumping rg in this Step | Step 271 (decision 9) |
| What the image fingerprint takes as its runtime input | **`opencode@<v>;pi@<v>;node@<v>;pin@<sha256>`** (2026-12-08), the digest covering `piruntime/package.json`, `piruntime/package-lock.json` and every file under `piruntime/extension/`; it flows wherever the OpenCode version flowed, the cache lineage's key included, and `NARVI_OPENCODE_RUNTIME_VERSION` still sets only the OpenCode part. Rejected: a window with both schemes, since Narvi is deployed nowhere | Step 271 (decision 10) |
| Where pi's argv and environment builders live | **`piruntime.Args` and `piruntime.Env`, pure, standard library only** (2026-12-08), so Step 279's engine driver and the sandbox agent share one closed profile; file checks, spawning, the version check and the RPC client stay in `internal/sandboxagent/piproc`. Rejected: everything in `piproc`, which would make the engine driver import a sandbox-agent package | Step 271 (decision 15) |
| How CI reads the pinned Node | **A `jq -r .engines.node piruntime/package.json` step feeding setup-node's `node-version`** (2026-12-08). Rejected: `node-version-file`, since which `package.json` field setup-node reads is that action's rule, not this repository's | Step 271 (decision 19) |
| The exact flags pi starts with | **One pure builder, `piruntime.Args`** (2026-12-08): `--mode rpc --offline --no-approve --no-extensions --extension <Narvi's extension> --no-mcp --no-skills [--skill <absolute path>/SKILL.md]... --no-prompt-templates --no-themes --no-context-files --agent-dir <absolute> --session-dir <absolute> --session-id <id> --append-system-prompt <instructions file>`, then `--tools <entry>,...,mcp__` or `--no-tools`; every pi process goes through it. It refuses a relative path, an empty tool list unless no tools is asked for, a tool entry that starts with `+` or `-` or holds `*`, a comma or whitespace, a session id pi would not accept, and a skill path that is not a `SKILL.md`, lies under the working directory or appears twice. The fixed `mcp__` entry names no tool and turns on pi's MCP filtering, behind `--no-mcp` and `--no-extensions`. Never `--model`, `--models`, `--provider`, `--api-key`, `--thinking`, `--approve`, `--system-prompt`, `--prompt-template`, `--theme`, `--session`, `--continue`, `--resume` or `--fork`. Rejected: those flags; `+name`/`-name` entries, which edit pi's defaults (`read`, `bash`, `edit`, `write`) instead of naming an allowlist; a pattern entry; a directory passed to `--skill` | Step 271 (decision 3) |
| How sandbox secrets reach the commands pi runs | **`BASH_ENV`** (2026-12-08): pi's environment names `/run/narvi/pi/command-env.sh`, written before every spawn, root-owned and readable by the runtime's group only (0440), which every bash pi starts reads: automation env vars, sandbox secrets, cloud identity and kubeconfig as single-quoted `export`s inside a guard, so a nested bash keeps a script's own changes, then `HOME` set back to the runtime's home and pi's `TMPDIR` unset. Node never reads it, so a secret such as `HTTPS_PROXY` or `NODE_EXTRA_CA_CERTS` never reaches pi's own provider calls. Rejected: the `shellPath` setting, ignored in a read-only agent directory; a wrapper in Narvi's extension, which stays empty; inheriting the sandbox agent's environment | Step 271 (decision 4) |
| Where pi's sessions and instructions live | **Sessions in `<runtime home>/pi-sessions`, 0700, the runtime's user; instructions in `/run/narvi/pi/instructions.md`, root-owned and readable by the runtime's group only (0440), rewritten before every spawn** (2026-12-08). The sandbox agent creates the session directory before spawning, since pi 1.8.0 creates it only when it writes the first session file, and checks the instructions file's owner, mode and size at spawn, since pi reads an instructions path it cannot open as literal text. Rejected: sessions in the agent directory; instructions as argv text, visible in `/proc/*/cmdline` | Step 271 (decision 6) |
| pi's process environment | **Built from nothing** (2026-12-08): `PATH`, `HOME`, `LANG=C.UTF-8`, `BASH_ENV`, `PI_OFFLINE=1`, `PI_SKIP_VERSION_CHECK=1`, `NODE_DISABLE_COMPILE_CACHE=1`, `JITI_FS_CACHE=0`, `TMPDIR`, and one key name per delivered API-key credential (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`); never `ANTHROPIC_OAUTH_TOKEN`, a proxy variable in either case, or any other `NODE_*` variable. `HOME` is pi's own, `/run/narvi/pi/home`: root-owned, empty and read-only, recreated before every spawn, never the runtime's home, which the runtime's user writes (Node falls back to `~/.node_modules` and `~/.node_libraries` for a bare `require` the lockfile does not satisfy, and the google provider's code makes two; `npm` and pi read their configuration from there); the commands pi runs get the runtime's home back from the command environment file. `TMPDIR` is pi's own too, `/run/narvi/pi/tmp`, the runtime user's since pi writes temporary files there, recreated empty before every spawn; the commands get the system's temporary directory back. Since pi shares the runtime's user, every on-disk cache whose entries pi later loads as code is off, the two recorded exceptions to "nothing else": `NODE_DISABLE_COMPILE_CACHE=1`, the one `NODE_*` variable, since pi's entry point turns Node's compile cache on and a forged entry runs in place of pi, its version check included; and `JITI_FS_CACHE=0`, since jiti, which loads Narvi's extension, keeps its transpiled modules in a file cache whose entries carry only a hash anyone can compute, and a forged one ran inside pi before readiness and persisted across spawns (both measured on 1.8.0). The installed tree holds no other cache loaded as code; the rest pi writes is data (output files under `TMPDIR`), and what it reads from a home (provider profiles, cloud credentials, skills) finds the empty one. Rejected: starting from the sandbox agent's own environment less a few names; the runtime's home or the system's temporary directory as pi's | Step 271 (decision 7) |
| How OAuth credentials reach pi | **They do not** (2026-12-08): only API keys reach pi, by environment; Steps 209 and 272 decide subscriptions. pi-ai would read an Anthropic access token from `ANTHROPIC_OAUTH_TOKEN`, which pi's environment never holds. Rejected: a credential in `auth.json`; any refresh token in the sandbox | Step 271 (decision 11) |
| How a real turn on Claude and GPT runs in CI | **Its own workflow, `.github/workflows/pi-live.yml`** (2026-12-08), started by the `pi-live` label or by hand, never on a fork's pull request, advisory and never a required check: one short turn on a current Claude model and a current GPT model, both in pi's generated catalogue, with the tools `read` and the `mcp__` entry and no `bash`, asked for one `read` of a fixture file. The keys come from the CI secrets `LIVE_ANTHROPIC_API_KEY` and `LIVE_OPENAI_API_KEY`, named once for it and for Step 267's live workflow; without them the job says so and passes. Rejected: a required check; a turn with `bash` while a key is in pi's environment | Step 271 (decision 12) |
| Whether the commands pi runs see pi's provider keys | **No: the command environment file `unset`s every key name pi's environment can hold** (2026-12-08). A guard, not a boundary: pi and its commands share a user, so `/proc/<pi>/environ` still exposes them; the relay (Steps 283 and 279, D-18) is the boundary where one is needed. Rejected: leaving them, which puts a key in every environment dump a command prints | Step 271 (decision 14) |
| The form of a skill pi is given | **One `--skill <absolute path>/SKILL.md` per delivered skill** (2026-12-08), outside the working directory, each path once; no caller passes one until Step 290. Rejected: a directory, which, without a `SKILL.md` at its root, makes pi load the files around it | Step 271 (decision 16) |
| Whether pi accepts `/skill:name` over RPC | **Yes, recorded on pi 1.8.0** (2026-12-08): `prompt`, `steer` and `follow_up` expand it into the skill's body inline, with no tool call, and an unknown name reaches the model as literal text. Narvi sends none in this Step; how a turn's invocation is recognised stays Step 291's | Step 271 (decision 17) |
| How a model and effort change is confirmed on pi | **`set_model`, then `set_thinking_level` with an explicit level, then `get_state`; any difference in provider, model or level refuses** (2026-12-08), since `set_thinking_level` silently moves an unsupported level to a supported one and reports success (measured on 1.8.0: `max` on a model without it reads back `high`). Rejected: trusting `success: true` | Step 271 (decision 18) |
| Where the `auth.json` pi locks lives | **`/run/narvi/pi/auth/auth.json`, behind a root-owned symlink `auth.json` in the read-only agent directory** (2026-12-08). Before every spawn the sandbox agent removes `/run/narvi/pi/auth/`, recreates it, writes `{}` there (0600) and gives the file, then the directory (0700), to the runtime's user; no credential is ever written there, keys reaching pi by environment alone. The directory must be the runtime user's: pi locks the resolved file by creating `auth.json.lock` beside it, and measured on 1.8.0, in a directory that user cannot write the lock fails with `EACCES` and pi selects no model. What pi or a command can write there moves no provider: for `anthropic`, `openai` and `google` the file holds credentials only, a key (possibly a `!command`) with an `env` map pi-ai reads for cache retention and workload federation, or OAuth tokens, while base URLs come from the model and a proxy from pi's own environment at start; the one credential field that moves a base URL, an OAuth `enterpriseUrl`, belongs to a provider Narvi never selects. A key or command a command plants there reaches nothing pi's environment does not already expose to that user (decision 14), and lasts until the next spawn. Rejected: a root-owned directory (no model); a read-only `auth.json` (no model); a writable agent directory | Step 271 |
| What a snapshot records of the runtime it was minted under, beside its version | **The runtime's name, as the minting sandbox agent reports it** (2026-12-08): `snapshot_ready`'s `provenance.runtimeName`, `"opencode"` until Step 210 or 272 moves a session onto pi, recorded with the rest of the snapshot's provenance (migration `000189`) and keyed by the snapshot's id in a column of its own, since the previous control-plane binary's statement moves the provenance's key and not the name: a snapshot it records reads its name as not recorded, never an earlier snapshot's. A name outside `^[a-z][a-z0-9-]{0,31}$` is recorded as not reported. Nothing decides a restore on it yet; Step 272 refreshes or refuses a snapshot minted without one. Rejected: inferring the name from the runtime's version; stamping a name the control plane holds (§35.5b, migration `000170`) | Step 271 (decision 13) |
| Step 272's no-regression threshold, and the window between the flip and the removal | **At most 5 points below the OpenCode baseline** in review recall and in review precision, build cases at least as good, no case left "not measured" (2026-12-03); **two weeks** from the flip to the removal | Step 272 |
| Step 269's defect classes | **Eight** (2026-12-03): input validation, error path, concurrency and ordering, authorization and identity, resource bounds, data integrity, contract and compatibility, test only | Step 269 |
| How Step 275's owner approves a predicate | **A commit signed with the owner's SSH key** (2026-12-03), a key no agent holds, its signature verified in CI | Step 275 |
| Whether each of Step 268's platform switches can afford a read per request | **Yes, all seven, read uncached** (2026-12-04): a webhook already inserts its dedupe row, `/mcp` already looks its bearer up on every call, the authorization server's routes are low volume, and GitHub outbound is read once per outbox tick and attempt, as the freeze is. The read scans a table of at most seven rows; a cached "on" would let a delivery out after the off committed (§5.1) | Step 268 |
| Step 268's snapshot bound | **None: no snapshot ships, so no timeout is added** (2026-12-04). A later site that cannot afford a read takes `PlatformSwitchSnapshotMaxAge` = 5 s, linked in `Validate` by `AutonomyFreezeRecheckInterval >= PlatformSwitchSnapshotMaxAge + MinTimeoutMargin`, its zero value read as expired and so as off. A timeout nothing reads is dead configuration | Step 268 |
| Where a runtime off is stored | **A child table, `platform_switch_off`, one row per switch turned off** (2026-12-04), beside the freeze's `platform_settings` and through the same store: its primary key answers a second off 409, `DELETE ... RETURNING` gives the audit what was cleared, and a new switch is one edit to a CHECK list. Rejected: 21 columns on the singleton (seven foreign keys, fourteen queries); one JSONB column (no foreign key, no CHECK on the reason). There is no "on" column, so nothing stored can widen the configuration | Step 268 |
| How soon a delivery a switch holds is retried | **`AutonomyFreezeRecheckInterval`** (2026-12-04), as the row names: clearing a switch then shows as fast as lifting the freeze | Step 268 |
| How the outbox lanes a switch and the freeze | **Three disjoint lanes per tick: switch-held, then freeze-held, then delivering** (2026-12-04); a kind sits in exactly one, the switch beats the freeze, and every surface shares the one switch lane, since held rows only defer | Step 268 |
| Whether a switch holds a row born in shadow | **No** (2026-12-04), the freeze's exemption: its delivery only writes to the suppression ledger, and holding it would block shadow-to-live activation | Step 268 |
| What a runtime off answers | **Ingress: `http.NotFound`, byte for byte an unmounted route's answer; MCP, CIMD and DCR: the existing 503 disabled body** (2026-12-04): the environment's own off, as the row asks | Step 268 |
| Whether a switch the environment already has off can be turned off at runtime | **Yes** (2026-12-04): it only narrows, and replicas can disagree about the environment during a rolling configuration change. A second off answers 409 and keeps the first; clearing a switch that is not off answers 409 | Step 268 |
| Who reads the platform switches | **Every signed-in role** (`view_sessions`, 2026-12-04), as the freeze's read: during an incident anyone can see why a surface is quiet. Turning one off or clearing it is `manage_platform_switches`, admin only | Step 268 |
| How an agent-held credential is kept from changing a switch | **Cookie-only routes, plus a 403 in the handler when an MCP grant is on the request** (2026-12-04), so the refusal still holds if a device token ever reaches the cookie gate | Step 268 |
| What a runtime off of GitHub outbound covers | **Every bot call, not only the outbox kinds** (2026-12-04), as the environment's off stops two workers and every request-time bot read: the call sites read the switch through one reader method, and an `internal/ops` scan rule classifies every site. Until those sites read it, `outbound_github` cannot be turned off at runtime (409) | Step 268 |
| Where GitHub outbound's runtime off is read | **By the workers at the top of every tick and again for each unit of work: the auto-merge worker per candidate, before its auth guard, and right before each merge, beside the freeze's two reads; the release-manifest worker before each claim, since a claim spends the row's one attempt. Once per request at every request-time bot-call site, the decision inbox once per load before its per-row reads** (2026-12-05, per candidate and per claim after review), each site then taking the branch the environment's off takes, so an off committed mid-tick stops every merge and claim still to come. A request-time consumer handed no reader reads the environment's value (tests only, as the MCP mechanisms' readers do); the two workers refuse to be built without one, as without the freeze's gate | Step 268 |
| Whether `release_manifest_pending` has an age bound a long runtime off would cross (Step 268's open question 6) | **No** (2026-12-05): a pending row is never expired or purged (the purge touches only running checks), is claimed oldest first when the worker next ticks, and its check reads the pull requests live, so a row held through a long off runs on the first ticks after the clear, five per tick; meanwhile the session's status reads it as scheduled work already due. The one bound a long off crosses is auto-merge's `AutoMergeCandidateLookback`, which §40.2 already lists | Step 268 |
| What a sentinel-fix session that pushes while GitHub outbound is off at runtime does (Step 268's open question 4) | **Skips opening its pull request, a bounded tail** (2026-12-05), as the freeze's tails are: the branch stays pushed without a pull request, and the outbox-delivery runbook names it. A retry is a follow-up. Likewise an automatic re-review whose debounce fires while it is off is dropped, its pending head cleared as a failed read (unlike the freeze, which re-arms it): the runbook says to press the re-review button or push again after the clear | Step 268 |
| How the scan rule classifies a bot-call site | **Per file, as `held_lane`, `worker_tick`, `ingress` or `reads_switch`, the last two naming the function that reads the switch** (2026-12-05): a worker's tick names `OutboundGitHub`, a request-time site calls `GitHubOutbound(`. A file with a `.BotToken()` call and no entry, or an entry whose file has none, fails the build. The reading function is named rather than taken to be the enclosing one because the decision inbox reads once per load, in `Build`, and makes its bot call per row | Step 268 |
| Whether a verdict's findings go inline on the diff (D-09) | **Adopt** (2026-09-28), in the same write as the formal review | Step 213 |
| Whether a stack layer may be re-reviewed as a delta when only its ancestors moved (D-12) | **Adopt, experimental** (2026-09-28): off by default, capped per period, run in a shadow session of its own beside the full review, which stays the review of record, with no effect but its record, and paired with it in the readout per instruction version; letting a delta replace the full review is a later decision taken on that readout | Step 214, §24.8 |
| What happens to a pending blocking review once a newer verdict exists | **It is posted as a comment**, its text kept visible as §21.1 keeps a stale result in history, and only once a newer WHOLE verdict has been recorded: a newer attempt that recorded no whole verdict, or a narrowed verdict, never removes a block (2026-09-28, following the review of this plan's own amendment, which had let it fail open) | Step 190, §21.1b |
| How a turn that ended without its mandated artifact records it (§36.2) | **`failed` through the existing `TriggerFail` edge, the contract named in a new open column, `turns.missing_artifact`** (`verdict`, `step_outcome`, `answer`; TEXT with no CHECK, as `end_reason`), `failure_reason` staying `failed` (2026-12-05). Rejected: a new failure reason, since `session_failure_reason` is a closed Postgres enum and `Session.failureReason` a closed contract enum, so a value would grade MAJOR | Step 141 (decision 1) |
| What a backstopped turn's push and plan record follow | **The agent's own end; the status, the workflow, the notification and the accounting follow the recorded outcome** (2026-12-05): a failed turn pushes nothing, so a step that forgot its outcome call must not hold back real work. Rejected: letting the backstop suppress the push | Step 141 (decision 2) |
| What an automation run's mandate is | **Whatever its turn carries; accounting reads the turn's status** (2026-12-05), with no prerequisite declared at the automation level. Rejected: an opt-in list of required tools per automation (migration, contract and UI work), and inferring an external prerequisite from tool names (a guess, against §36.2's first limit). §36.2's "only when nothing worked" limit has nothing to apply to yet: deferred, see the Deferred table | Step 141 (decision 3) |
| Where a workflow step's mandate to report its outcome comes from | **An explicit flag on the step definition, `requires_outcome`, false by default, exposed as an optional `requiresOutcome`** (2026-12-05). Rejected: deriving it from a `needs_fix` edge, which is implicit and cannot mandate an ok/blocked-only step | Step 141 (decision 4) |
| How a mandated step learns to call the step-outcome tool | **A server-rendered tool block appended to its dispatched prompt and to its reminder, on the upload tool's placeholders every deployed agent already substitutes** (2026-12-05), so no image rebuild. Rejected: leaving it to the author's template, since nothing tells an agent how to call the tool today | Step 141 (decision 5) |
| What counts as evidence that a verdict was posted | **A new `turns.verdict_posted_at`, stamped by the verdict endpoint on the turn the verdict is attributed to, in the transaction of its outbox row** (2026-12-05). Rejected: reading `review_verdicts` and the outbox, since that insert is skipped for a turn with no head and outbox rows carry no turn id | Step 141 (decision 6) |
| When the verdict reminder's follow-up turn is created | **In the terminal turn's own transaction: decided, re-checked and inserted under the session-row lock every person's turn creation also takes** (2026-12-05). Rejected: recording the decision and creating the turn later from a timer, a window in which accounting reads the attempt as finished | Step 141 (decision 7) |
| What drops the reminder, applying the backstop instead | **Another open turn in the session, a standing stop or the turn's own stop flag, the autonomy freeze, or a session-guard refusal** (2026-12-05); a failed, cancelled or timed-out end never reaches the decision. Rejected: holding the reminder until the obstacle clears, which would leave the not-assessed emission waiting with no bound | Step 141 (decision 8) |
| How the autonomy freeze treats a reminder | **It drops it and records a skip at a new site, `artifact_reminder`** (2026-12-05). Rejected: holding it as a held workflow advance is held (new hold machinery) | Step 141 (decision 9) |
| How a narrowed review request is told apart before Step 212 ships | **One function, `turn.IsNarrowedRequest`: a pull request's review session, not a review attempt, a head recorded, no request trigger, not a reminder, and not the release composition pass** (2026-12-05), the mention on an existing review session. Step 212 replaces its body with the turn's review mode. Rejected: adding the review-mode column here, which row 212 gives to 212 or 207 | Step 141 (decision 10) |
| The follow-up turn's deadline | **No new timeout: the ordinary turn deadline from its own dispatch** (2026-12-05). Rejected: a dedicated, shorter bound with its own constant and `Validate` link | Step 141 (decision 11) |
| The reason a not-assessed check gives after a backstop | **A new internal reason, `no_verdict`, carried in the outbox payload only** (2026-12-05), with no contract change. Rejected: empty, indistinguishable from a review that ran and failed | Step 141 (decision 12) |
| How "best effort" is implemented | **Evidence is read inside a savepoint: a failed read rolls back to it, the turn completes as the agent reported, and the metric records `unreadable`** (2026-12-05). Rejected: reading in the main transaction, where the first failed read aborts it and the whole end is retried | Step 141 (decision 13) |
| How the session journal shows a broken contract | **One plain persisted `warning`, with no scope, naming the missing artifact** (2026-12-05). Rejected: a new scope, `contract`, which nothing groups | Step 141 (decision 14) |
| What a verdict posted after the turn's end does | **The endpoint still stamps and records it as data; nothing rewrites the turn's `status` or `missing_artifact` after its terminal commit** (2026-12-05). Rejected: reconciling the turn, which §36.2 forbids | Step 141 (decision 15) |
| Which turns of a step that requires an outcome report carry the tool's block | **Only the step's tracked attempt, the turn the mandate applies to and the backstop reminds; a turn resolved against the step but untracked -- queued behind the live attempt, or beside a HITL gate -- carries nothing** (2026-12-06). Rejected: every turn resolved against the step, which would let a queued turn report onto an attempt it is not, or find none | Step 141 (decision 16) |
| Whether a built-in workflow may mandate an outcome report | **No: `ValidateDefinition` refuses a built-in definition with a step that requires one** (2026-12-06), so a later seed cannot make every ordinary review and request turn owe a report, and a reminder when it forgets, that §25.8's zero-config workflows were never meant to need. Rejected: relying on the seeded value alone, which nothing checks | Step 141 (decision 17) |
| What a narrowed request that is also a mandated step's attempt records, and whether it still replies | **The no-answer reply is owed whenever a narrowed turn ends without an answer, once, whatever the step owes; `missing_artifact` keeps one value, in the precedence verdict, then step outcome, then answer** (2026-12-06): a failed turn names the mandated contract it broke (`step_outcome`), and a turn that stays completed -- unmandated, or reminded for the report -- records `answer`, its follow-up recording its own miss. Rejected: letting the step's reminder or backstop stand in for the reply, which left the requester with no word at all | Step 141 (decision 18) |
| Whether this repository lints, delivers, measures and records Agent Skills | **Adopt** (2026-12-07), as Phase 25 on four conditions: one bench, the turn is the record, no content in a turn's facts, a skill is an instruction (D-16) | Phase 25, §46 |
| Where a work session's skills come from | **The default branch, at a commit recorded on the session** (2026-12-07), per repository and off by default; never in a review, never from a fork's head (D-17) | Step 290, §46.2 |
| How Step 267's live run executes a case that runs code | **A control plane the live workflow starts for the run** (2026-12-07), with a database it discards, the sandbox provider's credential read by it alone, its sessions suppressed and their model calls going through the relay (Step 283), so no model key enters a sandbox; results as files; owned by Step 267 (D-18) | Step 267, §46.7 |
| Whether a database the live run discards contradicts "the bench runs in CI with no database" | **No** (2026-12-07): no result is kept in it, and the files stay the record | Step 267 |
| Where a turn's skill and routing facts live | **On the turn** (2026-12-07), on §25.15's path; OTel a projection, a cursor feed its reader (D-19) | Steps 291, 274, §46.4 |
| Whether the model router enforces a tier on a turn that loads skills | **Only when a live run stamped with that policy version measured that exact skill set** (2026-12-07), the empty set included; any other such turn runs the fallback with the reason `skills_not_measured` | Step 274 |
| Which cases the Phase 24 amendment of Step 267's stamp covers | **Review cases only** (2026-12-07): plan, build and skill cases keep the prompts' hash, the runtime version and the lockfile hash, and carry the skill set's hash | Step 267 |
| Whether the bench's report format is published in `/contracts` | **Yes, at Step 286** (2026-12-07), with no field changed, validated against the bench's own output | Step 286 |
| Where a skill declares its contract | **A file beside `SKILL.md`** (2026-12-07), its name fixed at Step 288; the frontmatter's `metadata` holds strings only | Step 288, §46.2 |
| Which Step publishes a skill's contract | **Step 288** (2026-12-07), graded client-to-platform, since repositories write it; taken out of Step 286, where the compatibility checker's `*Request` suffix rule would have graded it platform-to-client and let a breaking change pass as compatible | Step 288, §46.9 |
| How a turn's facts name its repository | **By its full name, `owner/name`** (2026-12-07): every table keys a repository by it and no opaque identifier exists; it is a span attribute and a field of the feed, never a metric attribute (§33.3). Rejected: an opaque identifier made for this alone, which every reader would have to resolve back to a name | Step 286, §46.4 |
| Whether a session the bench runs receives the context this system injects into a turn | **No, unless its case pins it** (2026-12-07): pinned context is part of the case and its hash joins the stamp, so context that moved reads "not measured" and is never taken for a skill's effect | Step 294, §46.6 |
| Whether a turn's facts carry what became of its work | **Yes, joined by id from what is already recorded** (2026-12-07): the merge or close of the pull request its session opened, that pull request's latest verdict class, and the rulings on its findings once recorded; never inferred, unknown until known, a revert not claimed since nothing records one | Step 293, §46.4 |
| How the skill linter counts tokens | **An estimate, `ceil(UTF-8 bytes / 4)`, labelled "estimated"** (2026-12-07): deterministic and tied to no model, which a linter needs; no tokenizer of a provider | Step 287, §46.3 |
| The skill linter's default severities | **The open format's rules and the link rules fail the run; the budgets the format only recommends warn** (2026-12-07): about 100 estimated tokens for a name and description, which is stricter than the format's 1024 characters of description, and 500 lines and 5000 estimated tokens for a body | Step 287, §46.3 |
| The budget on the always-loaded text of a repository's skills, and who may raise it | **1500 estimated tokens by default, raised in the repository's configuration by a reviewed pull request** (2026-12-07); the check fails the run. The value is a first figure, to be adjusted on real repositories | Step 287, §46.3 |
| How a target repository gets the skill linter | **`go install github.com/narvidev/narvi/cmd/narvi-eval@<version>`** (2026-12-07); no published binary until someone asks for one | Step 287 |
| The procedure convention the skill linter reads | **A numbered list of at least two steps, each carrying a line that starts `Check:`; a recovery section titled "Error recovery" or "Troubleshooting", holding a `\| Failure \| Fix \|` table or a `- **failure**: fix` list; a fix from the vague list ("try again", "re-run it", "check the logs") holding no command is refused** (2026-12-07) | Step 288, §46.3 |
| The procedure rules' severities | **Warnings by default; under the strict profile a step with no `Check:` line, a missing recovery section or a vague fix fails the run, while a step with no command stays a warning, since a step can be a decision rather than an action** (2026-12-07): these rules are this system's conventions, beyond the open format | Step 288, §46.3 |
| The name of a skill's contract file | **`SKILL.contract.json`, beside `SKILL.md`** (2026-12-07): tied to the skill's file by its name, and unlikely to clash with a file the skill holds | Step 288, §46.2 |
| How a skill is linted under the strict profile | **By name, in `strictSkills` of `.narvi/skill-lint.json`** (2026-12-07), so the skills most used can be held to it one by one; a strict skill must have a contract | Step 288 |
| Whether a turn's facts carry a cost per skill activation | **Yes, as the cost from the activation to the end of the turn** (2026-12-07), under that name, never summed across skills nor presented as a skill's own cost; whether a skill pays for itself is measured by an ablation | Step 291, §46.4 |
| What class an open blocking finding forces | **`needs_human`, whatever its severity; the formal-event rule keeps its shape** (2026-12-06): `block` still gives `REQUEST_CHANGES`, and so does `blockOnHighRisk` with high risk, now read from the verdict's derived risk, so a repository that opted into `blockOnHighRisk` gets `REQUEST_CHANGES` for an open high finding. A `REQUEST_CHANGES` stays on the pull request until a person dismisses it, nothing here dismisses one (§21.1b), and the merge path refuses whenever changes are requested, so one high finding would take the pull request out of the merge path for good, even after a fix; `block` keeps meaning code that is not reviewable. Rejected: a high finding making the class `block`, and so `REQUEST_CHANGES` unconditionally | Step 233 (decision 1) |
| Whether an open low finding blocks | **Yes: it forces `needs_human` in the class, exactly as eligibility already counts it** (2026-12-06). Severity has no rubric until Step 234 puts one in the instruction, so "low" does not yet mean "optional", and no stored finding records which instruction rated it; making low non-blocking now would loosen the merge gate over every low finding already stored. Reopens once Step 234's rubric ships: one predicate (`reviewpost.TallyOpenFindings`) then changes for the class and eligibility together, with a policy version bump. Rejected: low not blocking, in the class or in eligibility | Step 233 (decision 2) |
| Where the class's open-findings count comes from | **The store, inside the verdict's own transaction, after this verdict's findings are upserted, through the one pure tally the decision inbox and the merge path use** (2026-12-06), every row of the pull request read and `FindingStatus.BlocksMerge` deciding which count; it reaches `BuildVerdict` as a server fact (`VerdictInput.OpenFindings`), never from the payload. A re-review is told not to re-report earlier findings, so the payload alone would render `auto` while those findings still block in the inbox. Rejected: tallying the payload's findings; re-implementing the upsert's status rule in Go | Step 233 (decision 3) |
| What severity a re-reported finding counts at | **The latest publication's: the upsert sets `severity = EXCLUDED.severity`**, the way `reported_source` and `addition_check` already follow the latest publication (2026-12-06). First-report-wins left a finding re-reported higher below what the comment's appendix shows, and raise-only would leave one re-reported lower above it; under decision 2 lowering a severity changes no merge outcome. Revisit, raise-only, if a severity ever unblocks. Rejected: first report wins (the old behaviour); raise-only | Step 233 (decision 4) |
| How a verdict's risk is set (§26.2 amended) | **The server derives it: the reviewer's reported risk raised to the highest severity among the open findings the class counts, never lowered** (2026-12-06). `review_verdicts.risk_level` stores the derived value and a new `reported_risk_level` keeps the reviewer's own beside it (NULL on older rows, where the two were equal), so the label, the formal review, the budget notice's label re-sync, triage and the web risk chip all read one value. Lowering a reviewer's high would need its own decision. Rejected: lowering a high no finding backs; keeping `risk_level` as the reported risk and deriving only the label, which the budget notice would move back down | Step 233 (decision 5) |
| Whether contested points add a blocker | **Yes, on every path: a `digest.contestedPoints` non-blank after trimming adds a `needs_human` blocker, rendered as contested points `present`** (2026-12-06), so no reviewer text enters the server's header list. Blank is already the light path's normal value, and disagreement written on a light path is still disagreement. Rejected: the deep path only; rendering the text in the blocker line | Step 233 (decision 6) |
| When a finding resolved after its verdict stops counting | **The live open-findings count drops it at once; the class drops it at the next whole verdict, never retroactively** (2026-12-06); an acceptance (§21.1b) still waives the class. Recomputing at read time would give one verdict two classes, and the counter-review's corroboration is not stored to recompute from. Rejected: recomputing the class at read time from the live findings | Step 233 (decision 7) |
| Which policy version a verdict records | **The older of the version stamped at dispatch and the posting binary's `CurrentPolicyVersion`** (`autoapproval.RecordedPolicyVersion`, applied before the insert and the review-check payload) (2026-12-06). The version is stamped at fetch and two replicas run, so during a rollout a turn a new replica dispatched could post to an old one and record the new version beside the old class; with the minimum, a bump merges only once this rule runs on every replica. Rejected: the bump alone; a new column only the new binary writes | Step 233 (decision 8) |
| What happens to verdicts already posted | **Nothing is rewritten: comment, formal review, label and `review_verdicts` row stay; no relabel and no re-review sweep** (2026-12-06). Each old verdict becomes ineligible through its policy version once it is bumped, and its next whole verdict re-derives everything. Formal reviews are history (§21.1b), and a sweep would make external writes and spend nobody asked for. Rejected: a sweep that relabels and re-renders, or enqueues a re-review per eligible pull request | Step 233 (decision 9) |
| Whether the comment shows what its findings blocker counts | **Yes: open findings carried over from earlier verdicts are listed under their own heading in the appendix, and a reported finding the tally does not count (rebutted, or a fix in flight) is marked with its stored status** (2026-12-06). Otherwise a blocker would count findings the comment never shows. Rejected: the counts alone | Step 233 (decision 10) |
| Which findings count after a repository leaves shadow | **Every open finding, in the live era as before it, shadow-era findings included: the class, its blocker count, the risk label, and eligibility in the inbox, the merge click and the worker count every row `FindingStatus.BlocksMerge` keeps, through the one tally, and the re-review prompt's already-answered block is unfenced** (2026-12-07, the owner's decision). Merge stays safe and no defect is lost: a defect a shadow review recorded keeps holding the merge until it is resolved, whatever a later review reports. Rejected: a promotion fence (count only findings a live verdict reported since the promotion), which made the merge gate depend on the reviewer re-reporting a shadow-era defect, and leaked through the prompt's already-answered block, then through the agent's conversation history, which still holds the shadow-era "do not re-report" | Step 233 (decision 11) |
| What a live comment shows of a finding only shadow reviews recorded | **Its count, never its text: a verdict delivered live lists a carried-over open finding that no live verdict has reported as one server line of counts by severity, while its class, blocker count and risk label still count it** (2026-12-07). `review_findings.live_seen_at` (migration 000188, display only, set by a live delivery's sighting and never cleared) tells the two apart; its backfill marks every existing row as reported live, so it can never hide a finding a live verdict already showed. No status is ever rewritten. Rejected: quoting every carried-over finding (shadow-era text on a customer-visible surface, §30.8); hiding them entirely (a blocker counting findings the comment never accounts for) | Step 233 (decision 12) |
| How a session gets onto pi while OpenCode stays the default (Step 210) | **`NARVI_AGENT_RUNTIME_DEFAULT`, `opencode` by default or `pi`, validated at boot and resolved once at session creation into `sessions.agent_runtime`, then carried to the sandbox as `SESSION_CONFIG.agentRuntime`** (2026-12-09); a session's runtime never changes, Step 211 adds the per-session choice and Step 272 flips the default. Rejected: a sandbox-side variable or image default; a per-repository allowlist; a platform switch, which turns a surface off rather than choosing a default. The contract key ships in the adapter's PR, read by the sandbox agent; the variable, the column and the sending in the choice's PR | Step 210 (decision 1; PR 1 contract and agent side, PR 2 control plane) |
| How a turn records its runtime (§46.4) | **`turns.runtime_name` and `turns.runtime_version`, written in the same update that sets `dispatched_at`, from the session's runtime and the version the control-plane binary pins (`piruntime.Pin().PiVersion` for pi, `NARVI_OPENCODE_RUNTIME_VERSION` for OpenCode), set once** (2026-12-09); a re-send changes neither. Rejected: a version the sandbox reports (§46.4 forbids it); leaving it to Step 211 | Step 210 (decision 2; PR 2) |
| How the control plane proves a gen runs the runtime its session names | **The agent states `ready.runtimeName`, its adapter's own name; the control plane records it per gen and gates dispatch on it as it gates control-plane push** (2026-12-09): wait for a gen with no ready, refuse a fresh gen that names another runtime, retire one with a snapshot. Rejected: trusting `SESSION_CONFIG`, which an agent older than the key ignores while it runs OpenCode. The adapter's PR sends the key and the control plane reads it leniently, recording nothing; the record and the gate are the choice's PR | Step 210 (decision 3; PR 1 key and lenient read, PR 2 record and gate) |
| Where a runtime's capability ALLOW list lives | **One static table in `internal/domain/agentruntime`, keyed by runtime name: the capabilities it declares, and for each provider the credential kinds it accepts; `ports.AgentRuntime.Capabilities()` returns the adapter's row, and a test pins equality** (2026-12-09). pi declares `plan_mode`, `compaction`, `resume` and `cost_per_step` with API keys only after the adapter's PR; `sub_tasks` and `sentinel_fix_restriction` join with the PRs that build them. Rejected: a method on the adapters only, which the control plane cannot call; per-deployment configuration | Step 210 (decision 4; PR 1, extended by PRs 3 and 4) |
| What a turn needs, and how a missing capability is refused | **A pure `agentruntime.Needs` over the turn and its session: `plan_mode`, `sentinel_fix_restriction`, `verdict_tool`, `review_sub_agents` and `sub_tasks` for any review or composition-review session, `skills` (Step 290); every turn needs `compaction`, `resume` and `cost_per_step`. A turn needing what its runtime does not declare ends `never_started` through the personal-link refusal path, generalised, its reason naming the capability and the runtime, a review check closing as not assessed (`runtime_capability`)** (2026-12-09). The sandbox adapter refuses the same turn as a backstop. Rejected: degrading silently (§45.2); refusing in the sandbox only | Step 210 (decision 5; PR 1 `Needs` and the sandbox backstop, PR 2 the dispatch refusal) |
| How the commands a pi process starts stop outliving it | **Each pi process starts under its own child subreaper, `sandbox-agent pi-reaper`, a re-exec of the sandbox agent's own binary: root, `oom_score_adj` -1000, pi forked in its own process group under the runtime's credential, everything reparented to it reaped, and once pi's exit is seen its direct children killed and reaped until none is left, bounded by `PiLeftoverSweepTimeout`** (2026-12-09). Rejected: a PID namespace (needs `CAP_SYS_ADMIN`); a cgroup per process (needs a delegated cgroupfs); a sweep of the runtime's uid (takes a sibling's commands); an environment marker (a command clears it); the sandbox agent as the only subreaper (an orphan cannot be told apart by process). Where the kernel refuses a subreaper the reaper runs pi plainly, says so, and the residual stays open there | Step 210 (decision 6; PR 1) |
| Where several pi processes keep their run directories | **One slot directory per process, `/run/narvi/pi/proc/<n>/`, holding `agent/` (root, 0555: `bin/rg`, `bin/fd` and the `auth.json` symlink, and since Step 273 pi's `models.json` when a prompt declares a model added in Settings), `auth/`, `home/` and `tmp/`, each reset at spawn and reused only once its holder's exit is confirmed** (2026-12-09); the baked `/opt/narvi/pi/agent` stays the template the image job checks. Amends Step 271's decisions on the agent directory and on where `auth.json` lives. Rejected: the shared `/run/narvi/pi/{auth,home,tmp}`, which a second spawn would wipe under a running process | Step 210 (decision 7; PR 1) |
| How a pi process learns its mode | **Its allowlist (`--tools`) decides its tools; `--narvi-mode plan\|build\|sentinel_fix`, a flag Narvi's extension registers, decides the extension's behaviour; readiness requires the extension's `ready:<mode>` status before the first `get_state` answer** (2026-12-09). Rejected: an environment variable (the environment is a closed allowlist); a mode file; inferring the mode from the tool list. The handshake proves the extension loaded with that mode | Step 210 (decision 8; PR 1) |
| Whether pi warms the prompt cache | **Never: the extension answers every `cache_warming_decision` with `stop`, in a handler that cannot throw, and a `usage` entry outside a turn is a breach the adapter stops the process for, warns about and counts** (2026-12-09). Rejected: a `settings.json` turning it off (the agent directory holds no settings); pi's default `idle`, which spends during runs and for up to 30 minutes after one | Step 210 (decision 9; PR 1) |
| How a pi turn's cost is reported | **One `step_finish` per assistant `message_end`, from that message's `usage`; one per successful compaction, from its summary usage; one per tool result that carries usage. `usd` is `usage.cost.total`, except null when pi's generated catalogue lists the model unpriced or does not list it, and when an aborted or errored message reports zero tokens; every `step_finish` precedes `execution_complete`** (2026-12-09). Never `get_session_stats`, never `message_update.usage` (but for decision 18). Rejected: re-pricing in Go; cumulative totals re-anchored. pi reports usage per message, so nothing needs re-anchoring | Step 210 (decision 10; PR 1) |
| When a pi turn ends, and its outcome | **At `agent_settled`, never at `agent_end`; the outcome comes from `aborted`, the last assistant `stopReason`, a final failed retry, a refused prompt, a `handled` disposition, and the existing rule that a turn with no output failed** (2026-12-09). Retries and overflow compaction are pi's own; the adapter retries nothing. Rejected: ending at `agent_end`, which retries and compaction follow; OpenCode's adapter-side retries | Step 210 (decision 11; PR 1) |
| How a pi prompt resolves its conversation | **The conversation id is pi's session id; a prompt naming none gets a fresh UUID; after a spawn, `get_state.messageCount` above zero means resumed, and zero with a named id means not held** (2026-12-09). The adapter's PR logs and counts the resolution and proceeds; Step 139's amendment adds its frame and sends nothing on not held. Rejected: trusting `--session-id`, under which pi silently creates a session it does not have | Step 210 (decision 12; PR 1) |
| A pi turn's model and effort when it names none | **`SESSION_CONFIG.agentRuntime.defaultModel`, from `NARVI_PI_DEFAULT_MODEL`, which boot refuses unless pi's generated catalogue lists it; the effort is the catalogue's default level, set explicitly through `set_model` and `set_thinking_level` on every turn** (2026-12-09). Rejected: letting pi choose, which depends on which keys are present; the first provider with a credential | Step 210 (decision 13; PR 1 the agent side, PR 2 the variable) |
| How keys, secrets and instructions reach a pi session | **API keys are fetched before every turn, a changed set restarting the process on the same session before the prompt; OAuth credentials never reach pi; sandbox secrets reach its commands through the command environment file, as they reached OpenCode's; the generated manifest (§6.4) is rendered into its instructions file** (2026-12-09). Rejected: fetching keys once at boot | Step 210 (decision 14; PR 1) |
| When pi starts | **Lazily, at the first prompt, which names the session; at boot a preflight runs the file checks and the version check** (2026-12-09), so a mismatched image fails boot visibly and a snapshot's provenance has the version before any turn. Rejected: spawning at boot with a throwaway session | Step 210 (decision 15; PR 1) |
| How a pi turn asks for a sub-agent | **An extension tool, `narvi_task`, calls `ctx.ui.input("narvi.subagent.v1", <JSON>, {signal})` and the adapter answers with an `extension_ui_response`, as untrusted input that never widens the turn's mode; every other dialog is answered `cancelled` at once** (2026-12-09). Rejected: a loopback HTTP endpoint; the extension spawning pi itself. An unanswered dialog blocks pi forever, so the cancellation of unknown dialogs ships with the adapter | Step 210 (decision 16; PR 1 unknown dialogs, PR 3 the channel) |
| What a pi sub-agent may be | **Two closed types: `general` (the build tools without `narvi_task`) and `explore` (`read`, `grep`, `find`, `ls`), intersected with the turn's mode; the primary's mode flag, model and effort; a fresh session id each; flat; at most 4 at once and 16 per turn** (2026-12-09). Rejected: free tool lists; nesting | Step 210 (decision 17; PR 3) |
| How a pi turn's sub-agents drain, and spend nobody reported | **`execution_complete` waits for every sub-agent process of the turn to exit, up to `PiSubAgentDrainTimeout`, then the reaper's group is killed; a message without `message_end` is recorded as a `step_finish` with its last cumulative `message_update.usage` and `usd` null** (2026-12-09). Rejected: dropping it; inventing a price | Step 210 (decision 18; PR 3, the unpriced rule also applying to the primary in PR 1) |
| How a sentinel fix's edits are held on pi | **§17.2's globs move to one Go value rendered as a JSON file beside the extension (CI regenerates and compares); the extension blocks an `edit` or `write` whose path begins with `~` or `file:` or holds a NUL, or, after pi's own normalisation and resolution against `cwd` with the deepest existing ancestor through `realpath`, lies outside the workspace or matches no glob** (2026-12-09). A guard; §17.4 stays the authority. Rejected: copying the globs into TypeScript; re-implementing pi's `~` and `file:` expansion. As shipped (2026-12-10, amended 2026-12-11 by the owner): the patterns are repository-relative, so a path is allowed only when it lies inside a repository, a directory `<workspace>/<name>` holding `.git` (every repository is cloned there), and a pattern matches its real path relative to that repository, the path §17.4 checks; a path at the workspace's root or in any other directory there is blocked (matching relative to the workspace too would let `docs/**` cover every file of a repository named `docs`); `realpath` is the kernel's `realpath(3)` (`realpathSync.native`), since Node's own resolves a link's target lexically, cancelling `S/..` before following `S`, which let a chained link land elsewhere than the place checked; an ancestor that exists but does not resolve (a dangling symlink, a loop, a file used as a directory) blocks the call, as does anything else the check cannot decide; the grammar is closed (`**` segments, `*` within a segment, literals), and the two matchers share one table of paths | Step 210 (decision 19; PR 4) |
| How a pi turn says it ended because the sandbox stopped | **The pi adapter sets `execution_complete.interruption` to `sandbox_stopping` when its turn ends because the agent process is stopping** (2026-12-09); delivering it before the agent exits stays Step 140's. Rejected: reusing OpenCode's legacy text | Step 210 (decision 20; PR 1) |
| Whether a pi turn has an inactivity fallback | **No: pi's exit is seen directly, and `turn_deadline` bounds the turn** (2026-12-09). Rejected: reusing `SSEInactivityTimeout`, which a silent long command would trip | Step 210 (decision 21; PR 1) |
| What a pi tool is called on the wire | **pi's own names (`find`, `ls`, `narvi_task`); `read`, `bash`, `edit` and `write` keep theirs** (2026-12-09). Rejected: renaming to OpenCode's (`glob`, `list`, `task`); Step 291 keys on `read`, which is unchanged | Step 210 (decision 22; PR 1) |
| How Step 210 is cut | **Four pull requests: the adapter, the choice and its gate, sub-agents, the sentinel guard** (2026-12-09). Rejected: three, which puts the adapter and the control plane's choice in one pull request too large to review | Step 210 (decision 23) |
| The one check of a model against a session's runtime (Step 211) | **One pure check, `agentruntime.CheckModel`, over the runtime's declaration and three facts about the turn's effective model (whether the runtime's catalogue lists it, its provider, and the kind of the credential the session resolves for that provider), its arms in order: a turn with no model known here passes; a closed catalogue that does not list the model refuses `not_in_catalogue`; a provider outside Narvi's credential table passes on a runtime with open providers and is refused `provider_not_run` otherwise, as is a provider the runtime does not declare; a resolved credential of a kind the runtime does not accept for that provider refuses `credential_kind`** (2026-12-12). The declaration gains two facts: `OpenProviders` (OpenCode, which also reads provider keys from sandbox secrets) and `ClosedCatalogue` (pi, whose `set_model` refuses a model it does not know). Rejected: a check per call site; a model allowlist owned by Narvi | Step 211 (decision 1; PR 1, its other callers in PRs 3, 4 and 6) |
| How a deployment's runtimes reach the check | **A domain value, `agentruntime.Offer`: the default runtime and, for each offered runtime, its declaration and the default model the control plane knows for it; pi is offered only while `NARVI_PI_DEFAULT_MODEL` is set, OpenCode always until Step 272; `platform.Config.RuntimeOffer()` builds it once, and the composition root hands it to the session actor, in place of its pi default model, and to the session store, in place of `WithAgentRuntime`** (2026-12-12). A test can build an offer in which a runtime lacks a capability, the only way to test a refusal no shipped runtime causes. Rejected: a new required parameter on every session-creation caller; a second configuration read in the API layer | Step 211 (decision 2; PR 1 the value and the actor, PR 3 the store) |
| Where the check runs | **At dispatch, on every pending turn whatever inserted it, through the dispatch gate, which is the authority; earlier, with the arms that read no credential, at session create, at REST and MCP turn creation and at workflow definition save; at automation create (the same arms) and at its launch (every arm)** (2026-12-12). Never at plan approval, nor at the creation of a review session or a sentinel fix child: their turns meet the dispatch gate, where a refusal closes the pull request's check and leaves a failed turn, while a refusal at creation would strand the plan or be only a log line. Rejected: refusing at plan approval; refusing review and sentinel-fix sessions at creation | Step 211 (decision 3; PR 1 dispatch, PR 3 the interactive entry points, PR 4 automations) |
| Which credential kind the check reads | **The kind of the credential the session's resolution picks for the model's provider, as the sandbox's delivery picks it, read once per dispatch round through `credentialscope`, which answers kinds rather than presence, and shared with the personal-link gate; read only when the runtime does not accept every kind for that provider; a provider with no resolved credential is not this check's business** (2026-12-12). OpenCode also reads keys from sandbox secrets, so no Narvi credential does not mean it cannot run. Rejected: refusing a turn with no credential; falling back to a lower-priority credential of an accepted kind, which is a per-account choice (§45.1, Step 209) | Step 211 (decision 4; PR 1) |
| A model pi's catalogue does not list | **Refused at dispatch, `not_in_catalogue`, before anything is spawned, the model and the runtime named** (2026-12-12). The list is pi's own, since its `set_model` refuses a model it does not know, so "never a model allowlist" still holds; Step 273 extends the list. Rejected: letting it reach the sandbox, where it fails after a spawn with nothing named | Step 211 (decision 5; PR 1) |
| Who may add a model in Settings (the owner's) | **Administrators only, one new action, `ActionManageAddedModels`; every role reads the rows** (2026-12-15, the owner): a model's prices feed every session's spend cap and Step 274's router for the whole deployment, as the runtime choice is an administrator's. Rejected: administrators and maintainers adding and editing, only administrators confirming an out-of-band price | Step 273 (decision 2; PR 1) |
| The price band of a model added in Settings (the owner's) | **Per provider and price kind, from one tenth of the lowest to ten times the highest price of that kind among the provider's priced models in the running binary's generated catalogue; a cache price of 0 always in band; outside it, an administrator other than the one who set the prices confirms them, bound to the revision and voided by a price edit; a deployment with one administrator cannot activate such a model while that administrator is the one who set its prices** (2026-12-15, the owner): a price wrong by a factor of a million, and a per-thousand price typed as per-million on most models, falls outside, while a new flagship at up to ten times today's dearest needs no second person. Rejected: a tighter band (a third to three times, with the output-to-input ratio checked), which makes every new price tier take two administrators | Step 273 (decision 3; PRs 1 and 3) |
| Whether an automation carries a model | **Yes: `automations.model_id`, NULL for the runtime's default, set at creation or through `PUT /api/automations/{automationID}/model` by whoever may manage the automation, checked as a session's model is; a launch whose model is added in Settings and not active is held, never struck** (2026-12-15, the owner). Rejected: leaving the automation's model to Step 274, which would leave the hold only the runtime's default to read, always a generated model | Step 273 (decision 4; PR 5) |
| Whether a model added in Settings is active | **Derived on every read, never stored: one pure function, `addedmodel.Status`, from the row, its current revision's probes recorded at this binary's pin, the band and whether the generated catalogue lists the id** (2026-12-15). A probe is recorded per runtime version, so during a rolling deploy each binary serves the model once a probe at its own pin passed, and a pin bump re-probes before it serves with nothing written at boot. Rejected: a stored state machine with a `runtime_changed` transition, true for one pin and false for another during a deploy | Step 273 (decision 8; PR 3) |
| How pi learns a model added in Settings | **pi's own models file in each slot's agent directory, written read-only from a closed struct (the provider's chat API from the generated catalogue, the prices, every level not kept hidden), delivered with the prompt only to a sandbox that advertised `capabilities.modelsFile`; a prompt declares the turn's own model alone** (2026-12-15). A file field the form does not have cannot reach pi, and declaring every active model on every prompt would restart every pi session at each activation elsewhere. Rejected: `modelOverrides`, ignored for an unknown id; `--model`, which runs an unknown id at another model's prices | Step 273 (decision 19; PRs 2 and 4) |
| Whether the probe checks the provider's own billed cost | **No: none of the three providers reports a billed cost to pi-ai 1.8.0, which reads one only from a provider Narvi delivers no key for, and `StepFinish` has no field for it; the probe records none, and the check is filed for the day such a provider is added** (2026-12-15). Rejected: inventing a figure to compare against | Step 273 (decision 18; PR 3) |
| Which model the check reads | **The turn's `model_id` or, when it names none, the runtime's default model known to the control plane: `NARVI_PI_DEFAULT_MODEL` for pi, none for OpenCode, which picks its own (`Offer.EffectiveModel`)** (2026-12-12). A pi turn naming no model runs on the default, whose provider can resolve a credential pi cannot take. Rejected: checking only named models | Step 211 (decision 6; PR 1) |
| What a model refusal says, and the review check's reason | **"this session's runtime `R` cannot run the model `P/m`: " followed by "its catalogue does not list it", "it does not run provider `P`", or "the credential this session resolves for `P` is `K`, and `R` accepts only `A` for it"; a review attempt's check closes not assessed with a new reason, `runtime_model`** (2026-12-12). Rejected: reusing `runtime_capability`, whose remedy (another runtime) is not a model's (another model or credential) | Step 211 (decision 7; PR 1) |
| Whether Step 211 checks a turn's effort | **No: Step 272 owns the effort rule and adds an effort arm to the same check, which its facts leave room for** (2026-12-12). Rejected: refusing now an effort pi does not list, which Step 272's translation of OpenCode's effort names would undo | Step 272 (Step 211's decision 8) |
| How a session's runtime is chosen on the wire | **An optional `runtime` on `CreateSessionRequest` and `CreateSessionToolRequest`, with `TurnFacts.runtimeName`'s pattern, not an enum, validated through `Offer.Resolve` (an unknown name, or pi while it is not offered, is a 422); absent means the deployment default; `SessionStore.Create` records the resolved name, and nothing ever updates it, which a source test pins** (2026-12-12). Rejected: an enum, which would lose `opencode` at Step 272 in a MAJOR change | Step 211 (decision 9; PR 3) |
| Backfilling `sessions.agent_runtime`, and its default | **Migration 000191 backfills `opencode`, sets it as the column's default and adds a `NOT VALID` not-null check; 000192 validates the check, sets `NOT NULL` and drops the check** (2026-12-12). The default means "an insert that names no runtime ran on OpenCode", true of every binary older than 000190; Step 272's flip leaves it, and its removal of OpenCode drops it. As shipped (2026-12-13), 000191 runs its ALTERs first and its UPDATE last, so its ACCESS EXCLUSIVE lock is granted before it locks any row and is never upgraded: run first, the UPDATE would hold row locks while the ALTER waited, and an actor holding a lock on sessions while it waits for one of those rows would close a deadlock; an older replica's insert still open when 000191 starts commits before the lock is granted and is backfilled with the rest, so 000192 writes no row; 000192's down puts the `NOT VALID` check back, so its up runs again over it; and 000191 drops the check if it exists before adding it, so it runs again after `migrate force 190`. Rejected: no default, which fails an older replica's insert during a roll; a default flipped at Step 272, which would let an older replica record pi for a session it runs on OpenCode | Step 211 (decision 10; PR 2) |
| Turns dispatched before migration 000190 | **Not backfilled: `turns.runtime_name` stays NULL, read as "not recorded"** (2026-12-12), since §46.4 writes it at dispatch and never reconstructs it. Rejected: backfilling `opencode` | Step 211 (decision 11; PR 5 reads it) |
| A child session's runtime | **The deployment default, never its parent's** (2026-12-12): a choice never passes to a child (§45.1), and inheriting would pin every sentinel fix child to its review session's runtime. Rejected: inheriting the parent's | Step 211 (decision 12; PR 3) |
| An automation's runtime | **`automations.agent_runtime`, `NOT NULL`, default `opencode`, backfilled, resolved at create from the request or the deployment default; fan-out passes it to the session; a launch check before any sandbox (the runtime known and offered, the baseline capabilities, every arm of the model check on the effective model with the target repository's credentials) refuses through the existing failed run, so the existing closeout counts the strike; `automation_runs.failure_reason` records a closed reason, shown in the runs panel** (2026-12-12). Rejected: resolving the deployment default at every launch | Step 211 (decision 13; PR 4) |
| Whether an automation's runtime can change after creation (the owner's) | **Yes: `PUT /api/automations/{id}/runtime`, audited, applying from the next launch; a running session keeps its runtime; who may call it follows the next row** (2026-12-12, the owner). Rejected: creation only, which would leave an existing automation unable to move to pi before Step 272 moves it | Step 211 (decision 14; PR 4) |
| Who may choose a runtime other than the deployment default (the owner's) | **An admin only, everywhere: a new authorization action gates it at session create (REST and MCP), at automation create and on the automation runtime route; naming the default, or none, needs only the route's own permission; a refusal is a 403 naming the runtime that writes nothing; an automation an admin pinned launches without a role check** (2026-12-12, the owner, changing the design's recommendation). After Step 272's flip the same rule makes choosing OpenCode the admin's act, with no code change; pi is still offered only while `NARVI_PI_DEFAULT_MODEL` is set. Rejected: anyone who may create the session or the automation | Step 211 (decision 15; PRs 3 and 4) |
| A runtime picker in the web (the owner's) | **A runtime select in the new-automation form, defaulting to the deployment default and shown read-only at it to a non-admin; the runtime shown everywhere** (2026-12-12, the owner). The web creates no sessions, and an automation is where a person pins a runtime for unattended work. Rejected: showing only, with the choice made through the API and MCP | Step 211 (decision 16; PR 4) |
| Where a session's and a turn's runtime are shown | **`Session.runtime`, and the rail's present "runtime" row (the agent's version and image) relabelled "agent" beside a "runtime" row; `GET /api/sessions/{id}/turns` returning each turn's model, effort and runtime, from which the timeline shows one quiet line per turn; `PlatformAnalytics.costByRuntime`, a null name meaning "not recorded"; `runtime` on MCP's create and get, and no MCP turn tool** (2026-12-12). Rejected: a new timeline event, since events carry no turn id (§46.4); an MCP turn list | Step 211 (decision 17; PRs 2, 3 and 5) |
| The model list each runtime offers | **Unchanged by Step 211: `GET /api/models` stays OpenCode's catalogue until Step 272 moves it to pi; until then the composer may offer a pi session a model pi does not list, which is refused by name** (2026-12-12). Rejected: a per-runtime list now, since pi prices some models as null and the catalogue's `cost` is required, a MAJOR change | Step 272 (Step 211's decision 18) |
| How the counter-reviewer meets the session's runtime | **`ResolveCounterReviewerModel` takes candidates already filtered by the runtime's declared providers, its accepted kinds and its own catalogue, and returns the pin with an outcome, `opposed` or `same_family`; the outcome is recorded with the gen at spawn and copied onto the verdict that gen posts; a deep review whose counter-review ran `same_family` says so in one line of the posted comment** (2026-12-12), since §45.2 forbids a silent degradation. Rejected: a log line only, as before; recomputing at verdict time, which would read the credentials as they are later | Step 211 (decision 19; PR 6) |
| How Step 211 is cut | **Six pull requests: the dispatch check, the backfill, the session choice, automations, the readers, the counter-reviewer** (2026-12-12), each with its own tests and rollback. Rejected: four | Step 211 (decision 20) |
| How a twin's 422 reaches an MCP client (the owner's) | **As a tool error carrying REST's own text, like 400, 403, 404 and 409: the tool-error row of the MCP bridge's outcome table takes 422 (§43.8, amended); REST keeps its 422** (2026-12-13, the owner). Step 211's third pull request is the first to send a 422 through the bridge: a runtime the deployment does not offer, or one that cannot serve the plan mode or the model asked for, refused by `narvi_create_session`, `narvi_send_prompt` and `narvi_request_plan_revision`, which the spec meant to name the runtime or the model. Before it, the table sent every status it did not name to `-32603` "internal error" without the text. Rejected: answering 400 for these refusals, which would part the REST route from decision 9; leaving 422 on `-32603`, which hides a refusal the caller can act on behind what reads as an outage | Step 211 (PR 3, a deviation from the spec's §43.8 premise) |
| Who may read a session's turns, and how the timeline names a turn (the owner's) | **`GET /api/sessions/{sessionID}/turns` is gated exactly as `GET /api/sessions/{sessionID}`, through the one function both call: 401 signed out, 404 for an unknown session, 200 for every signed-in member, a participant or not. An ended turn is joined to the read by its end alone: the turn id of the control plane's synthetic end, or the `promptMessageId` the agent's `execution_complete` names (sandbox-ws 1.42.0, added by a contract change of its own); the live turn by the `promptMessageId` of its last prompt receipt, except after the control plane ended a turn whose agent received it and may still run: until a new generation, every card is keyed by its end alone, its line absent while it runs, never another turn's. An agent end naming no prompt leaves its turn without a runtime line. `SessionTurn.modelId` and `effort` carry no pattern** (2026-12-14, the owner). The spec assumed a non-participant is refused on the session's own read, which refuses only the signed-out caller and the unknown session, and that the agent's end carries the prompt's messageId, while both adapters mint a fresh one; turns record a model id and an effort as typed. Rejected: a participant gate on this read alone, stricter than the session and its events; joining a turn by its rank in the list, or by its receipts once it has ended; TurnFacts' patterns on model and effort, which the server could then emit against its own contract | Step 211 (PR 5, a deviation from the spec's gate, join and patterns) |
| Whether a session can be shared outside the deployment, and who creates the link (the owner's) | **Yes, admins only: a frozen snapshot behind `NARVI_SESSION_SHARE_ENABLED`, off by default; inside the deployment, the share is the session's own URL** (2026-12-14, the owner). Rejected: no outside link at all; maintainers, or the session's own creator, creating links | §47.1, §47.4, §47.9 |
| Whether cost, plan documents and review readouts join a shared snapshot (the owner's) | **Never in this version: `SessionShareSnapshot` has no field for them** (2026-12-14, the owner). Rejected: a field for each, filled when the creating admin opts in for that link | §47.2, §47.9 |
| How a deployment whose first user signed in as a member gets an admin (the owner's) | **`control-plane admin grant -email <address>`, audited like the Members route; no one is promoted at sign-in** (2026-12-14, the owner). Rejected: promoting a listed email at sign-in while the deployment has no admin | §48.3, §48.8 |
| What a member sees on the first-run checklist (the owner's) | **Each line's state, and only that; a line's fact, source, time and fix are an admin's** (2026-12-14, the owner). Rejected: some lines shown whole to every role and the others withheld from members; counts in place of withheld lines | §48.4, §48.8 |
| The logo and the palette it brings (the owner's) | **The final brand kit, `final-exact-v3`, everywhere** (2026-12-14, the owner): its 41 files replace the v2 kit in `docs/design/brand/`, and the web UI's favicons, manifest and inline logo follow; the dark ground becomes the kit's `#0C0F16` and `--spark` its `#3EC4F8` dark and `#0EA5E9` light. The text accent (`#38BDF8` dark, `#0369A1` light), the light ink `#0B0F17`, the light ground and the status colors stay; the accent because white on the light spark `#0EA5E9` is 2.8:1, under AA's 4.5:1, and in the dark theme it stays decision 42's. Rejected: the new logo on the v2 ground and spark. Amended on 2026-12-16 by the next row: the accent, the ink, the grounds, the light spark and all six status color values change, and every color but the three status hues now derives from the kit | Mockups decisions 42 and 61, `docs/design/brand/README.md` |
| The product's color system (the owner's) | **The logo palette, everywhere: every color derives from the kit by a stated calculation, the page is the logo's own ground with content rising from it in three levels, one accent (the spark), and a state told by a mark, a mono-caps overline and words, never a tinted fill** (2026-12-16, the owner). The three status hues keep their roles with new values (`#4ADE80`, `#FBBF24`, `#FF7B72` dark; `#126B34`, `#924A06`, `#B42318` light) and are the only colors not derived from the kit. The mockups carry it first, with the five choices it left open taken there: a recessed area drops to the page level, disabled alone is dashed (muted words on a dashed control edge), a diff line is marked in its gutter, a chart takes state colors and the kit's steel and never the accent or the spark, and a running turn in a list is the spark's dot with no halo; `web/` follows in its own change, then the type scale. Rejected: the palette of 2026-12-14, whose three dark levels were near-identical and whose states were tinted blocks | Mockups decision 65 (amending 42 and 61), `docs/design/brand/README.md` |
| Whether a sandbox base image reference that names no digest is refused or accepted (the owner's) | **Accepted, with the digest unknown** (2026-12-16, the owner): `NARVI_SANDBOX_BASE_IMAGE` given by tag, or left at its placeholder default, boots; every gen booted from it reports its image digest `unknown`, and the control plane logs one warning at start naming the reference. A reference whose `@` is not followed by a digest is a malformed pin, refused at load. Rejected: refusing at boot a reference with no digest; a setting that refuses it in production only | Step 298, §5.3 |
| What the session guard does with a capped session's unpriced spend (the owner's) | **One persisted warning per session, ever, and no refusal at admission** (2026-12-08, the owner): a step whose tokens arrived without a cost above zero, on a model with no price here or because it ended before its cost was known, is recorded as unpriced and is not in the sum the cap compares; a session with an effective cap and such a step is told once, at a per-session message id, by the guard's read at each turn's dispatch and by the step that records a turn's first unpriced step, with no outbox notice, and its cap refusal says part of its spend is not in the figure. Rejected: refusing a cap-gated turn on a model with no price at admission; folding an estimate into the spend; a warning per crossing or a notice | Step 148 (unpriced lot) |
| What analytics show of unpriced spend (the owner's) | **Priced spend only, said in the plan text** (2026-12-14, the owner): the cost KPI, cost by model and cost by runtime keep summing `turns.cost_usd`, which never holds an unpriced step as $0, so a turn whose every step was unpriced leaves the costed sample; no contract, query or screen change (§12.2 item 6, §45.3). Rejected: a count of turns with an unpriced step per model and per runtime, which needed a contracts MINOR, a second partial index and a change to the analytics screen | Step 148 (unpriced lot) |
| The no-progress budget's defaults (the owner's) | **4 h of agent time, 40 turns and $50 of priced spend since the session's last observable progress, one budget for every session** (2026-12-08, the owner): `NoProgressActiveTime`, `NoProgressMaxTurns` and `NoProgressSpendCents` in `platform.Timeouts`, any one reached refusing the session's next automatic turn (§40.3, §5.4). Rejected: the earlier proposal of 2 h, 20 turns and $20; a per-repository setting, which needed an audited write and a contract nobody asked for | Step 148 |
| Whether an MCP-driven turn is bounded by the no-progress budget (the owner's) | **Bounded like an automatic turn; an MCP call is never a resumption** (2026-12-14, the owner): a prompt, a plan revision or a plan approval made through an MCP grant is refused past the budget and never opens a new window (§40.3). Rejected: counting an MCP-driven act as a person's, which would reset the window and leave an MCP-driven loop unbounded | Step 148 |
| Whether the automatic re-review is inside the no-progress budget (the owner's) | **Inside, like every automatic producer** (2026-12-14, the owner): past the budget a re-review firing is dropped, spending none of §24.6's budget and keeping the pushed head; a person's mention of the bot, the review button or the pull request's merge opens a new window, after which the next push reviews (§40.3). Rejected: exempting the re-review, a one-line change in `Decide`'s caller should review sessions prove too tight | Step 148 |
| What a session's outside link shows of a turn (the owner's) | **The request as recorded at ingress for a person lane, and the system line otherwise, never the stored prompt** (2026-12-15, the owner), which can hold a review's pre-fetched diff, a Linear issue's context or an automation's env vars. An automation run's turn is not a person lane, so it shows its system line, never its configured prompt. Rejected: no request at all on the outside link | §47.2, §49.1, §49.8 |
| Whether a question an agent declared reaches the decision inbox, and where it ranks (the owner's) | **A fifth kind, `awaiting_answer`, ranked right after `ready_to_merge`** (2026-12-15, the owner): an answer is usually a sentence, and it blocks an agent. Rejected: a sub-case of `awaiting_approval` told apart by a field; no inbox row | §16.1, §49.2, Step 305 |
| Whose inbox lists an open question (the owner's) | **The session's creator and its joined participants; for an automation run's session, the automation's creator** (2026-12-15, the owner). Answering stays open to whoever may prompt the session. No production code enrols a participant today, so the row reaches the creator alone until something does. Rejected: everyone who may prompt the session, every administrator and maintainer for every question | §49.2, Step 305 |
| Whether turns written before the request is recorded are backfilled (a default) | **No: such a turn shows "request not recorded"** (2026-12-15, a default taken as recommended, open to the owner's revision). Rejected: a backfill from the stored prompt, which would show a workflow template, a diff or an issue's context as a person's words for some rows | §49.1, §49.8, Step 300 |
| Whether an open question expires (a default) | **After `QuestionOpenTTL`, 7 days** (2026-12-15, a default taken as recommended, open to the owner's revision). Rejected: no expiry, which keeps a forgotten question's session awaiting in every list and every MCP wait | §49.2, §49.8, Step 303 |
| Whether the finding that a non-plan turn's end on Slack and Linear posts a fixed outcome line, never the agent's reply, is filed (the owner's) | **Filed, in the same phase as §49** (2026-12-15, the owner). The owner decided to file the finding, not its form: what the message carries instead is §49.4's design, and each channel's bound is decided at the Step | §49.4, §49.8, Step 307 |
| How finely the unmet merge criteria are listed | **One entry per independent criterion** (2026-12-16): a chain whose later checks presuppose the earlier stays one entry, so the verdict's freshness is one entry carrying `CheckFreshness`'s first reason; the CI read and the CI result are two (`ci_read`, `ci`); the required checks give one entry per unsatisfied check, its name as subject, plus one for requirements that could not be read. "Base moved" beside "stale verdict" would be noise, and two CI criteria keep a half read with a confirmed failure honest. Rejected: one entry per `Reason` constant | Step 242 (decision 1) |
| What a pull request an exclusion holds for lists | **That exclusion alone** (2026-12-16): a draft, a sentinel-fix follow-up, a handoff or a release cut is not a code-review merge decision, so what remains is that one fact. Platform authorship is not an exclusion: a person reviewing such a pull request gains from the full list. Rejected: listing every criterion for them too | Step 242 (decision 2) |
| The kinds of an unmet criterion | **Five, `unread`, `review`, `failed`, `waiting` and `needs_person`, by criterion and state** (2026-12-16): a failed or partial read is unread; the verdict, its freshness, its class and open findings are review; CI or a required check that failed is failed; still running or not yet reported is waiting; a label, a requested change, a size or path rule, an exclusion or CI with no result needs a person. The same criterion moves between kinds, and the kind is what tells waiting from refused. Rejected: one fixed kind per criterion | Step 242 (decision 3) |
| Where the list is computed, and how the single-reason engine relates to it | **One pure function, `autoapproval.AssessMerge`; `ComputeEligible` and `ComputeEligibleWithAcceptance` read their answer from its engine part** (2026-12-16): the first unwaived entry, or else the first waived one, with the texts they always returned, so every caller's answer is unchanged byte for byte. A frozen copy of the sequential decision in the test file pins "empty exactly when eligible" over a grid. A class computed from its blockers cannot contradict them. Rejected: a second, parallel function pinned only by a test | Step 242 (decision 4) |
| How the engine reads CI | **`EligibilityInput.CI`, a `CIState` (`passed`, `failed`, `pending`, `no_result`), its zero value "not read" and failing closed** (2026-12-16), in place of `CIGreen bool`; `CIConclusionDegraded` stays. Two booleans could disagree. Rejected: a `CIPending` boolean beside `CIGreen` | Step 242 (decision 5) |
| Where "CI still running" comes from | **A `pending` value at the port, produced only by the open pull request's live CI read** (2026-12-16): a check run with no conclusion, or a pending combined status with statuses, when no check failed and the read was complete. A cancelled run stays `unknown`; the release path never produces `pending`, and its converter maps it to `unknown`. Rejected: a separate type for the head's CI; a cancelled run read as pending, which never finishes by itself | Step 242 (decision 6) |
| What CI with no result waits on | **A person (`needs_person`)** (2026-12-16): no check at all, or only cancelled, skipped or stale runs, moves only when someone re-runs or adds CI. The seconds after a push before checks are created are the one transient case, and a verdict arrives minutes later. Rejected: `waiting` | Step 242 (decision 7) |
| Whether the merge paths stop reading at the first cheap refusal | **No: both read every fact, keeping only freshness's own dependency** (2026-12-16): the live base and ancestry reads happen when the verdict is at the current head with a recorded context. A probe that stops on running CI hides "base moved" until CI finishes; the inbox's extra reads are cached per base branch. Rejected: keeping the probes and listing skipped criteria as "not checked" | Step 242 (decision 8) |
| How an acceptance shows in the list | **Each entry carries `waived`; the waivable set is one table, the verdict's class and the diff size** (2026-12-16). Eligible means no unwaived entry, and an inbox row is `ready_to_merge` only when the list is empty, so an accepted pull request stays `needs_review`. Rejected: dropping waived entries, which would hide that a person accepted it | Step 242 (decision 9) |
| How many assessments an inbox row computes | **One, with the applicable acceptance** (2026-12-16): the kind, `AcceptanceMergeable`, `AcceptanceMergeBlockedReason` (the first unwaived entry), `MergeableIfRequiredChecksPass`, the degraded flag and the contested signal are all read from it, and the second eligibility computation with its own first-reason chain goes. Rejected: keeping it, a third sequential implementation of the same policy | Step 242 (decision 10) |
| When an inbox row is marked degraded | **When a failed GitHub read is listed and every other unmet engine criterion, the label aside, is also such a read** (2026-12-16), so a retry could make the row eligible. One case differs from today: a failed freshness read beside a still-running required check, which a retry cannot decide. Rejected: copying today's probe-derived rule | Step 242 (decision 11) |
| What the Merge refusal carries | **The 409 keeps `error`, now naming every criterion, and gains `unmetCriteria`, an array of the schema's `MergeCriterion`** (2026-12-16). Error bodies are outside the contracts' compatibility policy, as the `reason` key's precedent shows, and the element type is graded through the inbox row; a pull request no longer open or assigned stays a plain 409. Rejected: a response schema for one route's 409, the route table's first | Step 242 (decision 12) |
| How the list goes on the wire | **`$defs/MergeCriterion` (`criterion`, `kind`, `subject`, `reason`, `waived`) and an optional `DecisionInboxItem.unmetCriteria`, `criterion` and `kind` open enums, contracts 1.52.0 MINOR** (2026-12-16): absent on rows that are not pull requests, `[]` exactly on a `ready_to_merge` row. Step 215 and Step 238 may add criteria, and a value added to a closed enum costs a MAJOR. Rejected: a closed `kind` | Step 242 (decision 13) |
| How a failed read of platform authorship is listed | **`unread`; a pull request no platform session authored, `needs_person`** (2026-12-16). Both refuse, as today, where a store error read as "not authored by a platform session"; only the kind is honest now. Rejected: keeping the error read as false | Step 242 (decision 14) |
| What a store error does on the Merge click | **It stays a 500** (2026-12-16): the open-findings count, the verdict, the acceptance and the configuration are not properties of the pull request, and retrying is the answer. The inbox keeps failing closed per row. Rejected: `unread` entries in a 409 | Step 242 (decision 15) |
| What the auto-merge worker records of a refusal | **One Info line per refused candidate, with `unmet_criteria` (each criterion, kind and subject) and `reason` (the joined text), and no metric** (2026-12-16): counting is Step 270's, which registers these identifiers. Rejected: a counter now | Step 242 (decision 16) |
| Whether the Merge click and the auto-merge worker refuse a release cut (the owner's) | **Refused on every path** (2026-12-16, the owner): both read the release-cut fact and list `release_cut` alone, as the inbox does. Until now only the inbox treated a release cut as never mergeable, so a platform-authored release cut meeting every other criterion merged on a click or on the worker's tick. Rejected: the inbox only, leaving the two paths' lists different for a release cut | Step 242 (decision 17) |
| How a person sees what remains (the owner's) | **One muted line under a pull-request row's provenance line** (2026-12-16, the owner): the entries grouped by kind in a fixed order (failed, needs a person, from the review, could not be read, waiting), short labels with the server's sentence as a tooltip, an unknown criterion shown by its sentence; the CI chip follows the CI entry ("CI running", "CI failed", "CI not read", "CI: no result"); a refused Merge lists the entries under its buttons; mockup decision 64. Rejected: one chip per criterion, which would repeat the chips already shown | Step 242 (decision 18) |

## Deferred — and what reopens each

A deferral is a decision, so it leaves the open list. It is **not** a closed decision, so it does not
go in the table above: a row under a heading that says *Taken* reads as settled, and nothing would
ever look at it again.

**Every entry names a condition someone can evaluate.** That is the whole content of the section. A
deferral without one is indistinguishable from an item nobody got round to, which is the state this
register exists to make impossible.

`internal/ops`'s `TestDeferredDecisionsNameATrigger` fails the build when an entry here has no
reopen condition. **What that check cannot do, stated so nobody reads it as more than it is: it
cannot tell whether a condition has already fired.** It stops a deferral being recorded without a
trigger; it does not watch the world. Evaluating these is a human act, and the natural moment is
whenever this file is opened to record a new decision.

| Decision | Deferred | Reopens when |
|---|---|---|
| A platform-supplied plugin mode (D-03) | 2026-09-17 | A repository needs a platform-pinned tool that the sandbox's own runtime configuration cannot supply. The cost that made deferral easy is the half that gets forgotten: convergence after restore — installing what is expected **and removing** what survives inside a snapshot (§35.5b) |
| Deleting a prepared medium against its quota (D-04) | 2026-09-17 | A slot quota is actually wanted. It is a different resource from a byte quota, and whoever reopens this must name bytes, slots, video duration and cancelled captures together — a design naming two of the four is wrong at the boundary |
| Triaging events from an unlinked/unauthorized GitHub or Linear actor via automation dispatch (D-06) | 2026-09-18 | Someone explicitly asks for "triage every new issue, including from outsiders" as a product capability **and** a separate, reviewed containment design exists for untrusted webhook payload text reaching an agent's prompt while that agent holds this deployment's repository credentials. This is not a flag flip: fail-closed is the ONLY thing standing between an anonymous internet actor and a sandboxed agent run today, and the untrusted-text-reaches-the-prompt path this batch traced (see PR body) is a prompt-injection surface, not a UX preference — containing it is separate work from authorizing the sender |
| A Linear automation can never fire on a machine-reported (non-`"user"`) actor (D-07) | 2026-09-19 | Linear publishes, or this deployment otherwise directly observes against a real delivery, a confirmed, exhaustive register of `actor.type` wire values for non-human actors (today `ClassifyLinearActorOrigin` (internal/domain/automation/dispatch.go) only confirms `"user"`) **and** that register is structural rather than sender-chosen — e.g. tied to the event's own category the way GitHub's `check_run`/`status` are, not to which intake path (an Integration, Zapier, an email-to-issue form) happened to file the same "Issue"/"Comment" category. Absent both, denying is the only sound default: see D-06 above for why substituting a weaker authorization path here was the bug, not a feature |
| A dispatch drop from a budget-exhausted delivery is visible, but not retried or reconciled (D-08) | 2026-09-19 | Inline webhook-request dispatch stops being this deployment's only live-dispatch path — e.g. an outbox-style deferred dispatch decoupling fan-out from the webhook request itself, mirroring how `Engine` (internal/app/automation/engine.go)'s own background pump already decouples invocation creation from fan-out. Until then, `recordAutomationDispatchDropped` (internal/app/automation/dispatchmetrics.go) is the mitigation, not the fix: it makes a permanent drop OBSERVABLE, it does not make dispatch retried, reconciled, or redelivered |
| `revalidateCore` has no release-cut gate (revalidate.go) | 2026-09-19 | A release-cut PR — accepted override or not — reaches `ok=true` through `RevalidateForMerge`/`RevalidateForAutoMerge` while its own persisted §15.2 manifest check (`release_manifest_checks`) still carries a non-zero findings count. Evaluable directly from that merge's own audit row plus the PR's manifest-check row; no new instrumentation required |
| A dispatch drop caused by `AuthorizeLinkedActorVerdict` (internal/app/actorauthz/authorize.go) failing under an expired dispatch budget, inside `dispatchOneGitHubAutomation`'s own machine-origin gate (internal/app/automation/githubdispatch.go), is not counted by `automation_dispatch_dropped_total` (internal/app/automation/dispatchmetrics.go) | 2026-09-19 | `AuthorizeLinkedActorVerdict` (internal/app/actorauthz/authorize.go) stops collapsing a budget-expired lookup and an ordinary transient lookup failure into the same `LinkedActorError` verdict, discarding the underlying error — e.g. by returning it, or reporting a distinct verdict for a context-deadline failure — so this call site could increment `automation_dispatch_dropped_total` (internal/app/automation/dispatchmetrics.go) for a genuine budget exhaustion without also mislabeling an ordinary lookup failure that merely races the same deadline, which is the risk this entry defers against rather than accepting silently |
| A failed turn's provider-failure diagnostic (§7.3) has no dedicated web rendering | 2026-09-22 | Timeline.tsx (or another web/ surface) needs to show a failed turn's root cause to a signed-in user without them reading the raw GET .../events response or the sandbox-ws replay payload by hand today, the outcome's own "reason" string is the only thing rendered, and the full allowlisted record (message, union member, status code, provider request id, model, runtime version, sandbox id) sits unread in the persisted event and the operator log alike. This defers only the dedicated UI treatment -- the record itself is already fully persisted and reachable both ways, satisfying §7.3's own "traced from the diagnostic to its cause" exit criterion at the data layer |
| `git push`'s own `http.<url>.proxy` vector is not closed (`githarden.go`, `cmd/sandbox-agent`'s `pushOneRepo`) | 2026-09-23 | A repository-authored `http.<the-exact-push-url>.proxy` still routes a push through an attacker-chosen proxy: `RemoteProxyArg` closes the sibling `remote.<name>.proxy` vector for push (the remote name is always known, from `sandboxws.Push.Repos[].Remote`), the same unconditional, remote-NAME-keyed guarantee `hardeningFlags`' own `remote.origin.proxy=` already gives every OTHER network-touching git invocation that contacts a remote by name (`gitclone`'s fetch/ls-remote helpers in `sync.go`, which target `origin`). `RepoURLProxyArg` closes the URL-keyed vector too, but only at `gitclone.cloneOne`, the one call site where the contacted url IS the invocation's own command-line argument rather than a name resolved through the repository's own runtime-owned config -- `sandboxws.Push.Repos[]` carries only name/branch/remote, never a url, and reading `remote.<name>.url` back from that same runtime-owned `.git/config` to build the override would be racy (the runtime could rewrite it between the read and the push) and circular (the value read could itself be the attacker's own rewrite). Reopens when `sandboxws.Push.Repos[]` gains a validated url of its own (mirroring `sessionconfig.SessionConfigReposElem`), or gitclone exposes a race-free, non-runtime-sourced way to know the exact url a given push targets -- whichever lands first lets `RepoURLProxyArg` close this the same way it already closes clone |
| Session-actor ownership by a lease row and heartbeat, instead of a session-level advisory lock held for the actor's lifetime (§2) | 2026-09-28 | A transaction-mode connection pooler — or any proxy that hands a Postgres backend to another client between transactions — becomes required in front of the database. Session-level advisory locks cannot survive one, which is why §5.1 states it is unsupported: each replica holds all its actors' locks on one dedicated connection, `lockHolder` (internal/app/sessionactor/lockholder.go). A per-operation transaction lock was considered and rejected outright, not deferred: it gives no ownership and adds nothing over the epoch fence `transact` already applies (internal/app/sessionactor/actor.go). The cost that made deferral easy is the half that gets forgotten: a lease turns failover after a crash from immediate (a dead backend releases its locks at once) into one lease TTL, adds a heartbeat write per live session, and needs a migration plus a mixed-fleet rollout in which old pods take the lock and new pods the lease — dual owners bounded only by the epoch fence until the last old pod is gone — and the kill-pod resilience timings change with it |
| Agent Substrate as what runs the Kubernetes provider's sandboxes, in place of pods this system manages itself (§42.9). AX above it is rejected there, not deferred | 2026-09-29 | Phase 18 opens, that is, work starts on its first Step, the adapter (§42.8): re-read Substrate's then-current API and roadmap against §42.9's list of costs before writing the adapter, since its API was renamed twice in the week of the study. Or earlier, if a deployment needs snapshot restore or in-place resume on its own cluster, the two capabilities §42's pod design reports `false` |
| Pushing and opening a pull request as whoever prompted a follow-up, instead of as the session's creator (§8.11). The rule today, accepted v1: the push credential and the PR token are the creator's, whoever prompted the turn; `pushBlockedByMissingGitHubIdentity` and `decryptCreatorGitHubToken` (internal/app/sessionactor/pushpr.go) both read the session's `created_by`. The same shape as the model seat (§29.10, item 4) | 2026-09-30 | A deployment asks for a follow-up prompted by someone other than the creator (a member who joined the session, or an admin or maintainer, whom `ActionPromptSession` (internal/domain/authz/action.go) lets prompt any session) to push and open its pull request as that person; or a pull request is found attributed to its session's creator for work someone else prompted, where a reviewer or an audit needed the other name. The cost that made deferral easy is the half that gets forgotten: no turn records who prompted it (the `turns` table has no user column), so the prompter has to be recorded first; the push credential and the PR token then resolve per turn rather than per session; a pull request the creator opened goes on receiving pushes made as someone else; and a prompter with no usable GitHub token needs a rule of its own that never falls back to the creator's token or the bot's, for the reason §41.3 gives for removing the bot fallback |
| §36.2's second limit, "only when nothing worked", for a contract about an external prerequisite: the broken-contract backstop (Step 141) reports a mandated artifact that never arrived, and nothing yet declares a prerequisite whose failures it would count | 2026-12-05 | A turn or an automation gains a declared external prerequisite -- Step 143's mandatory closing report is the first candidate -- so a failure-with-zero-successes count has a contract to apply to; the limit is then specified with it, never inferred from tool names |
| A bench run in a target team's own context, over its own skills, real prompts and outcomes, which this repository's cases can never hold (never a customer's code) | 2026-12-07 | A first deployment of this system exists, or a bench installable in a target repository's CI is proposed on Step 285's model; either way the bench's report contract (Step 286), and a live-run request once Step 267's live half defines one, stay the interface |

### Deferrals that live in a plan row

These were deferred before this register existed, each inside the row that owns it. The rows stay
authoritative; this index exists because a deferral recorded only where it was found is one nobody
goes looking for. Read the row for the reasoning and the condition.

| Subject | Row |
|---|---|
| Warm boot: dependency-work reduction, the parts not in the first landing | Step 43 |
| Handoff-readiness sentinel, the deferred half | Step 49 |
| Review: learned false-positive patterns | Step 63 |
| Review triage: deterministic light/deep routing | Step 68 |
| Sandbox secrets and OpenCode config | Step 72 |
| Shadow operator surface | Step 104 |
| The embeddings provider as an un-closed egress channel — **no longer deferred**, see the mode B decision above | Step 156 |
| The `automation` secret scope, schema-only since migration 000090 — **no longer deferred**, taken with D-02 above. It was recorded only in that migration's comment and in `internal/domain/automation/doc.go`, findable from neither | Step 184 |

§31.9 carries its own block of deliberate deferrals for the knowledge capability, each surfacing at
its own Step rather than silently defaulting. That block is the authority for those; it is named
here so the set is findable from one place.

## Open, owned by a row that already names them

Each of these is stated as an open question inside the row that needs it, with its options and what
it gates. They are listed here so the set is visible in one place, not so it is described twice.

| Decision | What it gates | Stated in |
|---|---|---|
| Which cluster, and whether its node pool has the hypervisor capability — that acceptance run is what decides Kata against gVisor, not a preference | Step 167's first exit criterion, its acceptance run, and every Step the phase's execution order puts after it; the egress row's exit and the Phase 18 milestone also run on that cluster. Not the adapter row that opens the phase, which is gated on Step 163 and exits on `kind` in CI | Step 167 |
| Whether a trigger consults a stack's direct parent or its ultimate target | The stack policy's incremental diff, implemented by Step 142 | §24.8 — the row itself does not raise it |
| Whether a native client is built at all | Steps 158 and 159, which are not started on speculation. Steps 180-183 and 217 were opened by D-01's MCP adoption, and they and Step 157 have shipped | Phase 16 preamble |
| Whether a provider's subscription credentials may drive automated sessions | Step 209's first exit criterion, before any code: a reading of the provider's terms, recorded with its date; API-key accounts only if they forbid it | §45.1, Step 209 |
| Which sessions may use the pool's `work` role, in particular whether a creator with no linked GitHub identity may push through a bounded App credential | Step 195's first consumer: until decided, the binding is built and exercised by tests only. Left open when OIDC sign-in shipped: such a creator cannot push until they link GitHub. The answer must also say how the push is bounded, since the sandbox never holds a `work` installation token. That bound now exists: a session's push goes through the control plane's push endpoint (§30.4), which updates only the session's own branch, so a `work` credential would be resolved there, on the control plane | §44.4, §30.4, Step 195 |
| The path a repository's skills are read from, and who may turn `skills_enabled` on | Step 290's delivery | Step 290 |
| How the turn's composer recognises, on the pinned pi, that a turn invokes a skill (`/skill:name` over RPC, or otherwise) | `user_invoked` in Step 291's activations | Step 291 |
| The cursor's mechanism and the token scope's name | Step 293's feed | Step 293 |
| The runs per case and the interval method | Step 294's ablation result | Step 294 |
| How a stub tool server reaches a session on pi | Step 295's golden cases | Step 295 |
| The judge's model, its agreement threshold and where the graded cases live | Whether Step 296's judge counts | Step 296 |

**What the build decision on mode B turns on.** Step 156 stops being conditional: a hosted
embeddings provider receiving customer-derived prose is a real egress channel, and the wire-compatible
adapter that lets a self-hoster serve the same corpus is now required work rather than deferred work.
Steps 109 and 110 also come back into play — both need Step 108's corpus tables, and both were dead
under a kill. Phase 9's exit is written as a disjunction precisely so neither branch reads as the
only outcome; the build branch is the one that carries more work, not less.

## Open, with no home until they are taken

Raised by the documentation-gap inventory under `docs/analyses/`. Each is a capability an
analysis found and this design does not have. **That an analysis found something is
not an argument for adopting it** — these are listed as questions, with what each answer costs,
because the alternative is that they disappear from tracking and get rediscovered in a year as
though they were new.

### D-01 — Expose this system to existing MCP clients — **ADOPTED 2026-09-17**

Recorded here until its Step rows exist; once they do, they become authoritative and this entry
keeps only the pointer. The reasoning below is what the decision was taken against, and the
rejected alternatives are kept so they are not re-proposed as improvements: deferring (cheap only
if Phase 16's three prerequisites are built client-agnostically, and the real risk of deferral was
never the delay but building them FOR one client and encoding its assumptions), and rejecting
(which would have left Phase 16 as Step 157 alone).

**The question.** Whether an external MCP client may drive sessions here: discover repositories and
models, read session state, delegate work, send a prompt, approve or reject a plan, stop a run.

**Why it cannot be defaulted.** Phase 16 already describes three prerequisites — stable contracts,
native-client authentication, a resumable event stream — and none of them is this. The MCP
mentions in §27 run the other way: servers *consumed* from a sandbox's own runtime configuration.
Reading those as coverage would be a capability claimed by adjacency, which is the failure Phase 17
exists to correct.

**What adoption costs.** A separate authentication story is the bulk of it. Step 158's device flow
is for a native client and does not extend to third-party clients by itself: an OAuth surface needs
discovery, client registration, consent, refresh and revocation, plus scopes that gate both tool
invocation *and* tool discovery — a client that cannot use a tool should not be told it exists. It
must stay distinct from both the model-provider OAuth and the deployment's own secrets. Beyond
that: a compact session state with a suggested poll interval, a bounded wait that distinguishes
queued from running from awaiting-approval from finished (a non-empty queue must never render as
idle), and plan approval keeping every permission check it has on the existing paths.

**What deferral costs.** Little that compounds, provided the three Phase 16 prerequisites are built
without assuming a single client. The risk is building them *for* one client and discovering later
that they encode its assumptions.

**Independent of** any decision about a native desktop client. These are two questions that look
like one.

### D-02 — Reach secrets directly from a newly created automation — **ADOPTED 2026-09-17** — see Step 184

**The question.** Whether creating an automation offers a direct path to the secrets it will need,
and whether personal settings are visually and permissively distinct from deployment settings.

**Why it cannot be defaulted.** The existence of a Settings area and a secrets store is not this
feature, and presenting it as already covered is the precise thing to avoid.

**What adoption costs.** If retained, it reuses the existing secret scopes. A scope meaning "secret
belonging to one automation" would be an extension of the model and a **separate** decision — worth
naming now so it is not smuggled in as an implementation detail of this one.

### D-03 — A platform-supplied plugin mode — **DEFERRED 2026-09-17** — see the Deferred table above for what reopens it

**The question.** Whether the platform supplies plugins to a sandbox's runtime, enabled explicitly
per repository.

**Why it cannot be defaulted.** That a developer uses such a tool locally establishes nothing about
a product capability here, and no mandatory dependency follows from the comparison.

**What adoption costs.** Pinned versions and an update policy, plus a convergence rule after
restore: install what is expected *and* remove installations or capabilities that survive inside a
snapshot but should no longer be enabled. The second half is the one that gets forgotten, and it is
the same shape as §35.5b — a snapshot carries what it was minted with, whatever the current
configuration says.

### D-04 — Delete a prepared medium and reclaim its quota — **DEFERRED 2026-09-17** — see the Deferred table above for what reopens it

**The question.** Whether a medium that is already prepared can be explicitly deleted with its
quota returned, and whether a capture tool would show its limits before a capture starts.

**Why it cannot be defaulted.** Per-file and per-session upload ceilings, confirmation control and
abandoned-upload cleanup already exist. A slot quota is a different resource from a byte quota and
must not be assimilated into the upload system without a decision.

**What adoption costs.** The relation between bytes, any slot count, video duration, and what
happens to each on a failed or cancelled capture — four quantities that interact, and a design that
names only two of them will be wrong at the boundary.

### D-05 — Browser-side error capture, user feedback, and session replay — **ADOPTED 2026-09-17, both halves** — errors and feedback at Step 185, replay at Step 186

**The question.** Whether front-end error capture and user feedback complement the existing
OTel/OTLP foundation — and, **separately**, whether session replay is adopted.

**Why it cannot be defaulted.** Server traces and metrics do not cover browser-side failures; the
existing instrumentation is not partial coverage of this, it is coverage of something else.

**What adoption costs.** For errors and feedback: a configurable endpoint, source maps, and
association with the correct release — a stack trace that cannot be symbolicated against the
release it came from is a diagnostic that reads as present and is not. For replay: masking, an
activation decision, and where the data goes per deployment. A shared collection project and
unmasked replay are not defaults to inherit; they are choices, and the second one is a choice about
other people's data.

### D-06 — Triage events from unlinked/unauthorized GitHub or Linear actors — **DEFERRED 2026-09-18** — see the Deferred table above for what reopens it

**The question.** An adversarial review of live automation dispatch (§8.4) found that ANY GitHub
account that can open an issue, post a comment, or open a fork PR on a watched public repository —
and, for Linear, any workspace whose deliveries are signed with this app's shared webhook secret —
could create an automation invocation, and therefore a sandboxed agent run holding this deployment's
own repository credentials, with no authorization check at all. The fix landed here is fail-closed,
on both paths, at the actor level: for GitHub, a HUMAN-originated event (pull_request, issues,
issue_comment, push) requires the event's own sender to already be a known, linked, authorized
identity; a MACHINE-originated event (check_run, status — GitHub itself is always the actor, never a
human account, so a sender-based check is structurally unsatisfiable for these two) instead requires
the automation's OWN creator to be that same known, linked, authorized identity — both reuse the SAME
`AuthorizeLinkedActor` (internal/app/actorauthz/authorize.go) gate the pre-existing @mention pipeline
already enforces, never a second, independently-invented check. For Linear, a human-origin actor (the
event's own top-level `actor` field reporting `"user"`, Linear's own "User, OAuth client, or
Integration" vocabulary) is resolved through `LookupLinkedUserID` (internal/app/identitylink/service.go)
— a pure, side-effect-free lookup, never `Resolve` (internal/app/identitylink/service.go)'s own
auto-linking algorithm the pre-existing AgentSessionEvent path still legitimately runs — then
authorized through the identical `AuthorizeLinkedActor` (internal/app/actorauthz/authorize.go) gate;
the sending workspace having an installation is tenant scoping, a separate, additional check, never a
substitute for authorizing the actor who acted. A non-"user" (machine-reported) Linear actor is denied
outright rather than authorized any other way — see D-07 below for that narrower, separate limitation
and its own reopen condition (`ClassifyLinearActorOrigin` (internal/domain/automation/dispatch.go)
names exactly what decides it). Fail-closed on an unauthorized/unlinked HUMAN actor, on both
providers, closes the hole this entry is about, but it also forecloses a legitimate product shape —
"triage every new issue, including one filed by someone who has never signed into Narvi" — that
fail-closed cannot express. Whether to build an opt-in for that shape is the open question this entry
defers.

**Why it cannot be defaulted.** Fail-closed was the correct FIRST fix for a HIGH-severity,
confirmed-exploitable gap — it is not the correct LAST word on what this deployment is allowed to
do. But an opt-in cannot be added by flipping a flag on the authorization check alone: an unlinked,
unauthorized actor's comment/issue body is untrusted text, and this same audit traced whether that
text already reaches an agent's own prompt on this path (see the PR body's own traceability finding).
Removing the authorization gate without ALSO containing that text is not "triage from outsiders" —
it is prompt injection with this deployment's repository credentials sitting on the other side of it,
which is a materially worse position than the one D2 fixed.

**What adoption costs.** A real containment design for untrusted webhook payload text reaching an
agent's prompt — sanitisation, a trust boundary the agent's own tool calls respect, or a narrower
capability set for a run whose triggering actor is unauthenticated — reviewed and built as its own
piece of work, not assumed as a side effect of relaxing D2's own gate. Until that exists, an opt-in
here is a second copy of the exact vulnerability this batch just closed, wearing a configuration flag
instead of a code path.

### D-07 — Fire a Linear automation on a machine-reported (non-`"user"`) actor — **DEFERRED 2026-09-19** — see the Deferred table above for what reopens it

**The question.** A second adversarial review of live automation dispatch (§8.4), this time of D-06's
own fix, found that D-06's Linear half had reopened the exact class of gap it closed: it decided
"human vs. machine origin" from `actor.type`, read by `buildLinearEventInput`
(internal/adapters/inbound/linear/automationdispatch.go) — a per-payload field the SAME "Issue"/
"Comment" event category carries either value for depending only on which intake path (a direct
sign-in, an Integration, Zapier, a customer-facing form, email-to-issue) happened to file it — not a
structural fact about the event the way GitHub's check_run/status are (`GitHubEventOrigin`
(internal/domain/automation/dispatch.go) is keyed on the event TYPE, which the sender never
supplies). The shipped fix, `ClassifyLinearActorOrigin` (internal/domain/automation/dispatch.go), now
denies a `LinearEventOriginMachine` actor outright — `dispatchAutomationsBestEffort`
(internal/adapters/inbound/linear/automationdispatch.go) returns without ever listing an automation —
rather than authorizing it through the automation's own creator the way `GitHubEventOriginMachine`
legitimately does. This entry defers the resulting functional gap: a genuinely machine-originated
Linear event can never fire an automation today, even one whose creator is fully authorized.

**Why it cannot be defaulted.** The creator-authorization substitute is sound for GitHub specifically
because `check_run`/`status` are structurally impossible to originate from a human account — there is
no sender identity that substitute could ever be bypassing. Linear has published no equivalent
structural signal, and this deployment has never observed a real, confirmed wire value for a non-
`"user"` `actor.type` (Linear's own docs name "OAuth client" and "Integration" as the two non-human
kinds without giving their exact strings) — a security decision rebuilt on an unobserved external
value would repeat the exact defect this entry exists to close. Denying is therefore the only sound
default until BOTH conditions in the Deferred table row above are met.

**What adoption costs.** A structural signal Linear actually publishes and this deployment can verify
against a real delivery — not a fresh guess at another payload field to key on, which is what
produced this defect the first time. Absent that, the honest, durable fix is the one already shipped:
deny, and name the gap here rather than paper over it with a second unverified field.

### D-08 — Retry or reconcile a budget-exhausted automation dispatch drop — **DEFERRED 2026-09-19** — see the Deferred table above for what reopens it

**The question.** A live webhook delivery matching more automations than
`AutomationDispatchTotalBudget` (internal/platform/timeouts.go) can fully retry, or hitting enough
per-call Postgres latency, drops the remaining matching automations' own dispatch entirely — logged
(`recordAutomationDispatchDropped` (internal/app/automation/dispatchmetrics.go), W4 audit fix's own
visibility half) but never retried: the webhook delivery's own claim is already taken
(`CreateInvocationForDelivery` (internal/app/automation/invocationenqueue.go)), so a provider
redelivery returns at the duplicate check before dispatch ever runs again, and nothing reconciles
`automation_invocations.source_delivery_id` against the set of automations that SHOULD have fired for
it. Whether to build a retry/reconciliation mechanism for this specific gap is the open question this
entry defers.

**Why it cannot be defaulted.** Dispatch runs inline, on the webhook request path, specifically so a
matching automation fires with the lowest possible latency and no separate worker to keep alive — see
`DispatchGitHubWebhookEvent` (internal/app/automation/githubdispatch.go)'s and `DispatchLinearWebhookEvent`
(internal/app/automation/lineardispatch.go)'s own doc comments. A design that must ALSO guarantee delivery for an unbounded number of matching
automations per webhook needs dispatch off the request path entirely (an outbox-style deferred
dispatch, mirroring how `Engine` (internal/app/automation/engine.go)'s own background pump already
decouples invocation creation from fan-out) — a materially larger architectural change than adding a
retry loop to the existing inline path, which could not by itself fix the ROOT cause (a request-path
call is bounded by the provider's own webhook delivery timeout, full stop).

**What adoption costs.** Either an outbox-style deferred-dispatch redesign (the honest fix, sized like
a new Step, not a patch), or, as a narrower interim step, a periodic reconciler comparing each active
automation's own trigger config against recent deliveries it should have matched — itself nontrivial,
since "should have matched" requires re-deriving the SAME trigger-matching decision
(`MatchesGitHubTrigger`/`MatchesLinearTrigger` (internal/domain/automation/trigger.go)) outside the
request path, against whatever delivery history this deployment retains. Until either exists,
`automation_dispatch_dropped_total` is the honest, shipped mitigation: a drop is now OBSERVABLE
(alertable via `AutomationDispatchDroppedAny`, deploy/observability/alerts/reliability.json), never
retried.

### D-09 - Publish a verdict's findings as inline comments on the diff - **ADOPTED 2026-09-28** - see Step 213

Raised on 2026-09-25.

**The question.** Whether a verdict's findings are also posted as inline review comments anchored to
the commit that was reviewed, and whether a finding this system already raised in an open thread of
its own is cited rather than posted a second time.

**Why it could not be defaulted.** Today the formal review carries a body and an event, and the body
is the verdict, with its findings in a collapsed appendix. Inline comments change what a reviewer
sees on the pull request and open threads that people answer, which this system then has to read
without ever overwriting a person's conversation.

**What adoption costs, as adopted.** The comments ride the formal review's own create call, so there
is one write and one receipt, rather than an inline review and a verdict comment written separately
with the partial state between them accepted; Step 190's create-once write is the
prerequisite. Anchoring on the commit actually reviewed, with a finding that cannot be anchored still
readable in the body. Citing an open thread decided from GitHub's live thread state, never from a
mirror of past webhooks, and never when a person has replied in it. And the review sandbox posts
nothing itself: every inline write is the server's.

### D-10 - Record a human's ruling on one finding, and measure review quality from it - **ADOPTED 2026-09-28** - see Steps 206-208

Raised on 2026-09-25.

**The question.** Whether a maintainer can rule on an individual finding (false positive, accepted
risk, policy disagreement, fixed later, duplicate, unverified) as a record of its own, distinct from the
finding's status; and whether review quality is measured from it: the nature of findings
(a demonstrated defect against missing coverage), the light or deep routing actually applied, what
the fact-check pass removed against what it saw, and how often consecutive verdicts repeat a finding.

**Why it cannot be defaulted.** Pieces exist: rebuttals keyed on finding identity (Step 48), learned
false-positive patterns (Step 63), acceptance of a whole verdict (Step 188), and the review depth
persisted with each verdict (the triage decision and its reason on the turn), with the fact-check
outcome. None of them is a ruling on one finding, and an
accepted risk is not a false positive: folding the two corrupts every precision number built on them.

**As adopted.** Steps 206-208 and §21.5 are authoritative: a ruling vocabulary kept apart from Step
188's acceptance, denominators recorded where they are observed, each finding's presence in each
verdict kept as history, and "not measured" kept distinct from zero on every view.

### D-11 - A second agent runtime, and provider accounts managed in the product - **ADOPTED 2026-09-28** - see Steps 209-211

Raised on 2026-09-25.

**The question.** Whether a session or an automation may run on a second agent runtime beside OpenCode
(one built on a provider's own agent SDK), selected per session or per automation, and whether a model
provider's accounts, including subscription sign-in, are managed as product objects.

**Why it cannot be defaulted.** The runtime port was designed to take a second adapter (§4.2), so the
question is not whether one can exist but what parity it must reach before a session may select it:
the review, stack and auto-fix tools this design gives its agents, credential selection, cancellation
and resume. The easy shapes are the wrong ones: any signed-in user administering the accounts, the
first connected account silently becoming the default for sessions that pinned none, a runtime
missing this design's own tools, and no check running a real turn on it.

**As adopted.** §45 and Steps 209-211 are authoritative. Parity is §45.2's list, declared as an allow
list and refused at dispatch when missing; an account a user connects, subscription or API key, is
used only where its owner selected it, never by automatic resolution (§45.1); one real end-to-end turn in CI; and a reading of the
provider's terms before any account code.

**Amended by D-14 (2026-12-02):** the second runtime is pi, and it replaces OpenCode rather than sitting beside it; "a provider's own agent SDK" above reads "a runtime other than OpenCode".

### D-12 - Re-review a stack layer as a delta when only its ancestors moved - **ADOPTED 2026-09-28, experimental** - see Step 214

Raised on 2026-09-28.

**The question.** When an ancestor of a stacked pull request moves and the layer's own patch is
unchanged, whether the replacement review may be a delta turn: a real review turn whose prompt
carries the last published whole verdict and the ancestors' diff, asked to assess first
whether that change can reach this layer and to review in full when it can or when unsure.

**Why it could not be defaulted.** Carrying the verdict forward with no turn when the files are
disjoint is the tempting shape, and it lets a contract changed in a file the layer does not touch
(`charge(amountCents)` becoming `charge(amountEuros)`) pass unseen. The delta turn
answers that objection, but only by instruction: nothing shows the model re-assesses every
interaction correctly. Nothing here re-reviews a layer on an ancestor's move today either: that
lifecycle is §24.8's membership routing, which Step 142 builds.

**As adopted.** Step 214 is authoritative: the delta review runs in a shadow session of its own beside
the full review, which stays the review of record, so neither reads the other's reasoning, nothing
waits on the experiment, the delta verdict has no effect but its record, and the pair is the
measurement;
eligibility read from the last whole verdict's attempt, never the last launch; an identical own patch
by fingerprint; readable, bounded ancestor diffs; a cap per period; the mode and
its instructions carried in the verdict's provenance rather than exempted from the policy version. Letting a delta verdict replace the full review is a decision of
its own, taken later on the paired readout.

### D-13 - A review asked about part of a pull request, and the verdict that covers all of it - **DECIDED 2026-09-28: never** - see Step 212

Raised on 2026-09-28.

**The question.** A mention can narrow what a person wants reviewed ("review only the transfer
method"), and each mention here dispatches a review turn whose verdict joins the pull request's
history like any other. Whether such a verdict may become the one §21.1b reads for eligibility, or
whether a narrowed request is answered without replacing the verdict that covers the whole change.

**Why it could not be defaulted.** A verdict's context records head, base, ancestors and policy, and
the attempt beside it, but not a scope; and several readers decide by attempt time, so a focused
verdict would replace the whole one as the current verdict.

**As decided.** Step 212 is authoritative. One rule, applied once by the verdict endpoint and
recorded, gives a verdict the kind of the turn it is attributed to: whole for a review attempt
(`turns.is_review_attempt`) that is not a delta turn, delta for a delta turn, narrowed otherwise; the
kind stays out of the context so two attempts on identical code still share it. A follow-up mention is
a review attempt only when its whole text after the handle is the re-run command a verdict
recommends, never by a model's reading. The mention that opens a review session is always a whole
review, its text carried as a question answered beside it, which is the one case that could otherwise
let a first "review only X" stand for the whole. Every reader reads whole verdicts only.

### D-14 - Replace OpenCode with pi as the agent runtime - **ADOPTED 2026-12-02** - see Steps 210, 211, 271, 272

Raised on 2026-12-02.

**The question.** Whether OpenCode, pinned at 1.17.15 and behind the models in use, is upgraded, or
replaced by pi (`@earendil-works/pi-coding-agent`), a smaller harness driven over RPC on stdio.

**Why it cannot be defaulted.** OpenCode carries what this design relies on natively (plan mode,
sub-agents, per-tool permissions), and its behaviour is pinned by real-binary tests across the
adapter; pi has none of the three and would carry them through its per-process tool allowlist, a Narvi-owned
extension and one process per sub-agent. An upgrade keeps
that coverage; a replacement trades it for a lighter runtime Narvi controls more of.

**As adopted.** Replace. Step 175's upgrade is closed by this decision and its preservation criteria
move to Steps 210 and 272. Step 210 builds pi to §45.2's parity, its missing capabilities from its own
per-process tool allowlist, a Narvi extension and one pi process per sub-agent; Step 271 pins it, starts it closed and offline from a read-only
agent directory and generates the catalogue from it; Step 272 flips the default once the stated
criteria hold and removes OpenCode within one release. Rejected: upgrading OpenCode; and pi as a
second runtime beside OpenCode, which would keep two adapters, two catalogues and two sets of
real-binary tests for good.

### D-15 - Extract the review engine from the session harness, and run it in target repositories' CI - **ADOPTED 2026-12-02** - see Steps 276-285

Raised on 2026-12-02.

**The question.** Whether the review engine (its prompts, its passes and the run they produce) stays
inside the review session's sandbox, or becomes one artefact that the sandbox and a target
repository's CI both run, with an installation in that repository.

**Why it cannot be defaulted.** A second host changes who holds credentials, who decides which code
runs, and where the authority over a verdict sits; each easy shape is a known failure: a workflow the
pull request can edit reviewing that pull request, long-lived model keys in every repository, a class
computed by whichever engine version a repository pinned, and two engines that agree by convention.

**As adopted.** Extract, on five conditions: one engine, two hosts; the control plane remains the
authority, a CI run publishing a run record it ingests, bound to the exact head; the review policy is
read from the default branch; no secret on a fork's run, model calls through a Narvi relay scoped to
the attempt; engine releases immutable, addressed by digest. Phase 24 is authoritative. Also adopted:
the class is computed at ingest only; the engine drives the passes, not the reviewer; a CI attempt is a
turn of the review session with no sandbox; no policy file in the repository in the first version;
self-hosted runners refused; each run stateless, continuity carried by the bundle; Narvi dispatches
the CI run, by `workflow_dispatch` on the default branch, so the workflow that runs is never one the
pull request edited. Decided on 2026-12-03: a review never runs code, tests or builds, in either host; it reads the tree
under review and never executes it. Rejected: keeping the engine inside the harness; a CI-only engine.

### D-16 - Lint, deliver, measure and record Agent Skills in this repository - **ADOPTED 2026-12-07** - see Steps 286-296

Raised on 2026-12-07.

**The question.** Whether a repository's Agent Skills (`SKILL.md` directories in the open format) are
checked, loaded, measured and recorded by this system, and on what terms.

**Why it cannot be defaulted.** A skill is an instruction the agent follows. Loading one touches the
runtime's closed profile (Step 271); measuring one touches the bench (Step 267); recording its use
touches the turn's record (§25.15) and what leaves this system. Each easy shape is a known failure: a
second bench that agrees with the first by convention, a second registry of costs, telemetry that
carries what the agent read.

**As adopted.** Adopt, as Phase 25 and §46, on four conditions: one bench, Step 267's; the turn is the
record; nothing a turn's facts carry is content; a skill is an instruction (D-17). A catalogue,
promotion between tiers, comparisons across repositories and retirement campaigns are not built here
(§34.6.1). Rejected: a separate skill runner; a separate invocation registry; organisation-level
features in this repository.

### D-17 - Whether a work session loads a repository's skills, and from where - **ADOPTED 2026-12-07** - see Step 290

Raised on 2026-12-07.

**The question.** Whether a session loads the skills a repository holds, and which copy of them.

**Why it cannot be defaulted.** The copy decides who instructs the agent. A skill read from a pull
request's head is an instruction its author wrote, the reason the review policy is read from the
default branch (D-15).

**As adopted.** Per repository, off by default; read from the default branch at a commit recorded on
the session, written read-only outside the repository's tree, passed to the runtime explicitly with
discovery off. Never in a review session, in either host; never from a fork's head; a skill a review
ever needs lives in the engine's image, covered by its digest. Rejected: the session's branch or the
pull request's head; on by default.

### D-18 - How Step 267's live run executes a case that runs code - **ADOPTED 2026-12-07** - see Step 267, §46.7

Raised on 2026-12-07.

**The question.** Plan, build and skill cases run code, and Step 267's live run takes its model keys
from CI secrets; how such a case runs without those keys being reachable by the code the agent runs.

**Why it cannot be defaulted.** The bench's results live in files and the bench runs in CI with no
database (Step 267); this system is deployed nowhere yet; the original requirement for skills was a
run in this system's own sandboxes, under its session machine. Each host satisfies some of these and
breaks another. Step 272's flip needs build cases, so the answer is on its path too.

**As adopted.** A control plane the live workflow starts for the run, with a database it discards; the
sandbox provider's credential read by that control plane alone; every session it creates suppressed
(§30.8); the sandbox's model calls going through the model relay (Step 283) on an attempt-scoped
token, since pi and every shell it spawns share a user (§30.5) and a key pi held would be readable
by the code the agent runs; results leaving as the run's files, nothing in that database outliving the run. Owned by Step
267, by amendment; a database discarded at the end of the run does not contradict "no database",
since no result is kept in it. Rejected: a deployment's sessions, since none exists; the CI runner
alone behind the model relay, since the relay is a control plane's anyway. The host for a target
team's own bench is deferred (table above).

### D-19 - Where a turn's skill and routing facts live - **ADOPTED 2026-12-07** - see Steps 291, 274

Raised on 2026-12-07.

**The question.** Where the record of what a turn did with its skills lives, and whether it is the
same record the model router writes in shadow.

**Why it cannot be defaulted.** §25.15 attributes cost to the turn as each event lands, since
`events` carry no turn id; a second registry would reconstruct the same attribution differently and
drift from it. Telemetry export is best-effort (§33.3), so it cannot be the record.

**As adopted.** On the turn: its delivered skill set, purpose, runtime and, from Step 274, the router's
shadow record, written at dispatch; its activations and tokens written as events land, on §25.15's
path; OTel a projection of it; a cursor feed reading it. A result of the bench is never a database row
of record (Step 267's files are). Rejected: a separate invocation registry; OTel as the only record.

### D-20 - A filter between agents and the people they ask - open

Raised on 2026-12-07.

**The question.** Whether a question an agent sends a person (a decision-inbox item, a chat message)
first passes through a filter that may deliver it rewritten for its reader, merge it with another open
question for the same person, return it as already answered by citing the recorded decision, who made
it and when, return it as not a person's decision, or cut a progress post that carries nothing new.

**Why it cannot be defaulted.** Questions that lack context or were already answered cost the people
this system waits on, and the decision inbox (§16) shows them as they come. A filter that rewrites can
also change what a person approves. Its guards would be requirements, not details: the options are
typed values bound to the buttons and never rewritten; nothing disappears silently, a returned question
keeping its owner waiting with a deadline and the reason; when the filter is down the question goes
out as written, marked as not reviewed; it answers nothing itself. A shadow period and a hand review of
its decisions would precede any action, and a "useful / not useful" signal on what reaches a person
would measure it.

**Options.** Build it on the decision inbox, in shadow first; or not.

**Where a declared question meets it (2026-12-15).** §49.2's question carries at most four options as
typed values, buttons that fill the composer and never send, so a filter, if adopted, sits between
the declaration and its delivery and never rewrites them.

## Recording an outcome

Move the entry out of the last table and into *Taken*, with the outcome, one line of reasoning, and
the options rejected. If the decision creates work, the Step row becomes authoritative and this file
keeps only the pointer. Where a decision is deferred or rejected, it stays here with that outcome —
a rejected decision that vanishes is one that gets proposed again.
