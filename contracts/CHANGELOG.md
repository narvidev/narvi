# Changelog

All notable changes to `/contracts` are documented here. The format is
based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/); this
bundle's own version lives in `contracts/VERSION` (kept equal to
`contracts/package.json`'s and `contracts/manifest.json`'s `"version"`
fields). See `COMPATIBILITY.md` for
what counts as a breaking (MAJOR), additive (MINOR), or annotation-only
(PATCH) change, and for the VERSION/CHANGELOG discipline
`make contracts-compat` enforces on every PR that touches a schema,
`manifest.json`, or `controlplane/testdata/routes.golden`.

## [1.77.0]

### rest/v1/dtos.schema.json

- Added (technical plan §45.5): `ModelRelayUsage` and `ModelRelayCall`,
  what a review attempt has spent on model calls through the model relay
  and every call it made. New `$defs` entries: MINOR (row 32).

### controlplane/testdata/routes.golden

- Added: `POST /model-relay/anthropic/v1/messages`, a model call through
  the relay. Its request, its answer and its errors are Anthropic's
  Messages API's own, not a schema of this bundle.
- Added: `GET /model-relay/usage`, answering `ModelRelayUsage`.

## [1.76.1]

### manifest.json

- Added: `retiredRoutes` and `retiredDefs`, the routes and root `$defs`
  entries a later version may remove in place, read from the merge-base
  manifest as `openEnums` is ("Relaxations"): the removal of one is MINOR
  (rows 40 and 31) and needs a new MAJOR version. Nothing is removed here,
  and no row of the rule table grades an entry, so the bump is a PATCH.
- Changed: an entry of any of the four lists, `openEnums` and `openPatterns`
  included, names what the tree still holds, or the check fails
  (`fc-list-entry`), and each entry a change adds is reported
  (`list-entry-added`). No entry of today is refused.
- Retired, to be removed in 2.0.0: `GET`, `PUT` and `DELETE
  /api/opencode-config` and `/api/environments/{environmentID}/opencode-config`,
  `POST /sessions/{sessionID}/opencode-config`, and the definitions
  `OpenCodeConfig` and `PutOpenCodeConfigRequest`. The same routes under
  `agent-config`, with `AgentConfig` and `PutAgentConfigRequest`, carry what
  any runtime reads: MCP servers and instructions.

## [1.76.0]

### rest/v1/dtos.schema.json

- Added (technical plan §50.2, §50.4): `ModelRouterChoices` and
  `ModelRouterChoice`, what a new version of the model router's parameters
  may name: every model a level or a fallback may name, with the efforts it
  serves, the providers the rater may run on, and the default instruction.
- Changed: `ModelRouter`'s description no longer says the trigger cannot be
  set to `enforcing`, which it can since 1.67.0. No shape changes: PATCH
  (row 35).
- Two `$defs` entries added, reached by no request: MINOR (row 32).

### controlplane/testdata/routes.golden

- Added: `GET /api/model-router/choices`. One route added: MINOR
  (row 41).

## [1.75.2]

### rest/v1/dtos.schema.json

- Changed, a description only (PATCH, row 35):
  `ReviewEngineModels.counterReviewer` is also null on the deep path when no
  known model wrote the pull request, or when the session's credentials could
  not be read: the counter-review then runs on the primary model.

## [1.75.1]

### session-config/v1/session-config.schema.json

- Changed, description only (PATCH, row 35): `skipRepoHooks` is true for
  every pull request's review session, one whose head is a branch of its
  base repository included. The field, its default and what an agent does
  with it are unchanged; only which sessions the control plane sets it for
  is.

## [1.75.0]

### sandbox-ws/v1/events.schema.json

- Added (technical plan §52.4): `RequestSegment.more`, optional, with its
  item `RequestSegmentChunk` (`sha256`, `chunk`, `chunks`, `data`): the
  other chunks an event carries. A request is cut into hundreds of short
  segments, each costing the session actor two transactions when it
  travels alone. An event carries at most 1,024 chunks, its own included,
  and 524,288 bytes of data, all of them together; one past either bound is
  dropped whole, and acked. A property added, not required, and a new
  `$defs` entry: MINOR (rows 2 and 32).
- Added: `RequestSegment.ackId`, optional, the id the control plane acks
  the event by once the fate of every chunk it carries is settled: held,
  or never to be (the turn does not store, its bound is reached, the
  prompt is another turn's). An event whose write failed or was given up
  is not acked. The agent keeps no segment to replay on a reconnect: it
  sends again, with the turn's next step, the segments that step's request
  holds and no ack answered. A property added, not required: MINOR (row 2).
- A control plane that reads both states `X-Request-Segments: 2` in the
  sandbox handshake's response, and an agent sends the event to no other.
- Described: `RequestSegment` says so. A description changed: PATCH
  (row 35).

### sandbox-ws/v1/commands.schema.json

- Described: `Ack` also answers a `request_segment`. A description
  changed: PATCH (row 35).

## [1.74.0]

### rest/v1/dtos.schema.json

- Changed: `ProviderCredential.provider`,
  `CreateProviderCredentialRequest.provider` and `AddedModel.provider` gain
  the fifteen providers opened to pi: `baseten`, `cerebras`, `deepseek`,
  `fireworks`, `groq`, `huggingface`, `minimax`, `minimax-cn`, `mistral`,
  `moonshotai`, `openrouter`, `together`, `vercel-ai-gateway`, `xai` and
  `xiaomi` (MINOR, row 11, open enums).
- Changed: `AddedModel.modelId` accepts slashes and capitals (MINOR, row 22,
  an open pattern).
- Changed, descriptions only (PATCH, row 35): `CreateAddedModelRequest` says
  which providers and ids the server takes, and that an id differing from a
  generated one only in its capitals is refused 409;
  `CreateProviderCredentialRequest.value` and
  `UpdateProviderCredentialRequest.value` say that a line break is refused
  400, as a NUL byte is.

### sandbox-ws/v1/commands.schema.json

- Changed: `ModelsFileEntry.provider` gains the same fifteen providers
  (MINOR, row 11, an open enum) and `ModelsFileEntry.id` accepts slashes and
  capitals (MINOR, row 22, an open pattern). An agent that predates them
  drops the whole prompt that carries such an entry, so the control plane
  sends one only to a gen whose `ready` advertised
  `capabilities.modelsFileOpened`.

### sandbox-ws/v1/events.schema.json

- Added: optional `Ready.capabilities.modelsFileOpened` (MINOR, row 2).

### session-config/v1/session-config.schema.json

- Changed: `agentRuntime.defaultModel` accepts a slash in the model's id, and
  an id starting with `~` (MINOR, row 22, an open pattern). An agent that
  predates it refuses to boot on such a default, as it does on any its own
  generated catalogue does not list: update the sandbox image before setting
  one.

## [1.73.0]

### rest/v1/dtos.schema.json

- Added (technical plan §26.1): five optional properties of
  `ReviewReadoutFinding`. `defectClass` is what fails, as the finding's
  latest publication named it. `repairScope` is how wide its fix must be, as
  the server answers it: `rethink` when the server asks for one,
  `reportedRepairScope`, the reviewer's own, otherwise. `repairLocator` is a
  `pattern`'s search. `rethinkAfter` (`FindingRethinkAfter`) is the earlier
  finding whose class came back after its fix, and the head that fix
  reached. Each is absent when there is nothing to say.
- Changed: `ReviewReadoutFinding.couldNotRead`'s `reference` is served as
  the reviewer wrote it, `<` and `>` no longer entity-escaped, as
  `repairLocator` is. A consumer renders both as text.

### manifest.json

- Added: `ReviewReadoutFinding`'s `defectClass`, `repairScope` and
  `reportedRepairScope` join `openEnums`.

## [1.72.0]

### sandbox-ws/v1/commands.schema.json

- Added (technical plan §52.4): `Prompt.requestStore`, optional, sent only
  as `true` on a turn that stores its steps' exact provider requests:
  every repository of its session has the request store on and the
  deployment has a trace key, decided when the control plane sends the
  prompt. Absent on every other turn, whose prompt is byte for byte what
  it was, and when the frame with it would be longer than the agent
  reads. A property added, not required: MINOR (row 2).

### sandbox-ws/v1/events.schema.json

- Added (technical plan §52.4): `RequestSegment`, the `request_segment`
  event, a new member of the root `oneOf`: one chunk (at most 524288 bytes
  of data, base64) of one segment of a step's request, named by the
  segment's sha256, its chunk and chunk count, and the `promptMessageId`
  of the turn it belongs to. Sent only on a turn whose prompt set
  `requestStore`, and only on a connection whose handshake response
  carries `X-Request-Segments: 1` (`platform.RequestSegmentsHeader`),
  which a control plane that consumes the event sends; the control plane
  consumes it into the request store and never stores it in the session's
  events. Not critical: no `ackId`.
  A new `$defs` entry (row 32) and a new member of a discriminated union
  (row 28) grade MINOR. Its upper bounds (512 KiB of data, 129 chunks) are
  held by the control plane, which checks them before it decodes the data:
  the compatibility checker grades no maximum.
- Added: `StepManifest.requestParts`, optional, with its item `RequestPart`
  (`sha256`, `bytes`, `kind`, `ref`): the step's request laid out in parts,
  each a segment by its sha256 and length, on a turn that stores. Every
  string is bound by a pattern, so the manifest still carries no text but
  paths. A property added, not required, and a new `$defs` entry: MINOR
  (rows 2 and 32). The layout's bounds (10240 parts, 64 MiB announced) are
  the domain's (`decisiontrace.RequestLayout.Validate`).

## [1.71.0]

### rest/v1/dtos.schema.json

- Added (technical plan §27.2, docs/DECISIONS.md "Where an MCP server's
  credential comes from"): `AgentConfigMCPServer.secretEnv` (a command
  server's) and `AgentConfigMCPServer.secretHeaders` (a url server's), by
  name, each value an `AgentConfigSecretReference`: the name of the
  sandbox secret the value is read from at delivery, and an optional
  literal `prefix` before it (`Bearer ` for an `Authorization` header whose
  secret holds the token alone). The document holds the secret's name and
  never its value. A name is in `env` or in `secretEnv`, a header in
  `headers` or in `secretHeaders` whatever its case, never both: a `400`
  naming where. The server refuses a secret's name that a sandbox secret
  could not have, as it refuses any other mistake in the document; whether
  the secret exists is read at delivery, where one the session does not
  have leaves its server out of that session, which is warned of it.
- Added: `AgentConfigSecretReference`, `{ secret, prefix? }`.
- Described: `AgentConfigMCPServer.command` and each of its `args` does
  not start with `~`, which a runtime would read as a home directory (pi
  reads it as its own, not the server's), and a server with
  `secretHeaders` has an `https` url, or an `http` one to loopback
  (`localhost`, 127.0.0.0/8, `::1`), so a secret never crosses the network
  in clear. The server refuses either with a `400` naming where; the
  sandbox agent leaves a stored document holding one out, with a warning.
  A description changed: PATCH (row 35).
- Two optional properties added to a definition a request and a response
  both reach, and one `$defs` entry added: MINOR (rows 2 and 32). Every
  other document stored before reads unchanged.

### controlplane/testdata/routes.golden

- Added: `POST /sessions/{sessionID}/agent-config`, the sandbox agent's
  delivery route of the agent configuration documents (the global one and
  the session's environment's, authenticated as every delivery route is,
  neither for a pull request's review session). One route added: MINOR
  (row 41).

No MCP tool's schema changed.

## [1.70.1]

### manifest.json

- Added: `openPatterns`, the patterns a later version may widen, read from
  the merge-base manifest as `openEnums` is ("Relaxations"): a changed
  pattern it lists is MINOR when the new pattern accepts every string the
  old one did, which the checker proves over the two patterns, and MAJOR
  otherwise (row 22). It lists `AddedModel.modelId`, `ModelsFileEntry.id`
  and `SessionConfig.agentRuntime.defaultModel`.
- Changed: `ProviderCredential.provider` and `ModelsFileEntry.provider`
  join `openEnums`. No value is added and no pattern widened here: opening
  one and using the opening are two different changes, and no row of the
  rule table grades an entry, so the bump is a PATCH.

### rest/v1/dtos.schema.json

- Changed, descriptions only (PATCH, row 35): `ProviderCredential.provider`
  is an open enum and `AddedModel.modelId` an open pattern.

### sandbox-ws/v1/commands.schema.json

- Changed, descriptions only (PATCH, row 35): `ModelsFileEntry.provider` is
  an open enum and `ModelsFileEntry.id` an open pattern; an agent that
  predates a later value refuses it with the whole command.

### session-config/v1/session-config.schema.json

- Changed, descriptions only (PATCH, row 35): `agentRuntime.defaultModel` is
  an open pattern; an agent that predates a later value refuses to boot on
  it.

## [1.70.0]

### rest/v1/dtos.schema.json

- Added (technical plan §50.6): `ModelRouterReadout`, the body `GET
  /api/model-router/readout` answers: for one version, the sessions the
  model router considered by reason, the rated ones by level, the rating
  calls' outcomes, cost and latency, the picks, the turns that ran their
  session's pick, the labels against the levels, the calibration factors
  suggested from the labelled sessions of the version's rater, another
  version replayed over the same sessions (or why it cannot be), and the
  picks' estimated cost, `not_measured` until a turn's tokens are
  recorded. It is bounded: `since` is the instant it counts from, never
  further back than `windowDays` (30 by default), and it counts at most
  the version's newest 10,000 sessions and reads the newest 10,000
  labels, `truncated` and `suggestion.truncated` saying when more were
  left out. A replay picks a model only when a credential that is not a
  person's own is served for its provider. It carries no content. Its
  parts are
  `ModelRouterReadoutVersion`, `ModelRouterReadoutSessions`,
  `ModelRouterReadoutReasonCount`, `ModelRouterLevelCounts`,
  `ModelRouterReadoutRatings`, `ModelRouterReadoutPickCount`,
  `ModelRouterReadoutTurns`, `ModelRouterReadoutLabels`,
  `ModelRouterReadoutLabelCell`, `ModelRouterReadoutSuggestion`,
  `ModelRouterReadoutReplay` and `ModelRouterReadoutCost`. `$defs`
  entries added, referenced by no existing schema: MINOR (row 32).
  `ModelRouterReadoutReasonCount.reason`,
  `ModelRouterReadoutPickCount.source`,
  `ModelRouterReadoutReplay.notComparable` and
  `ModelRouterReadoutCost.status` are open enums, listed in
  `manifest.json`'s `openEnums`.
- Added (technical plan §50.6): `LabelModelRouterSessionRequest`, the body
  of `PUT /api/model-router/sessions/{sessionID}/label`, an
  administrator's calibration label on a rated session (`level`, XS to
  XL). A `$defs` entry added: MINOR (row 32).
- Added (technical plan §50.6): `SessionRoutingDecision.rated`, whether
  the session's rater stated a distribution the router can read, so it
  can be labelled, and `SessionRoutingDecision.label`, the administrator's
  label, null while unlabelled. Two properties added to a response, always
  present: MINOR (row 3, platform to client). The MCP twin of get session
  carries them (`tools.golden.json` regenerated).

### controlplane/testdata/routes.golden

- Added: `GET /api/model-router/readout` and `PUT
  /api/model-router/sessions/{sessionID}/label`. Routes added: MINOR
  (row 41).

## [1.69.1]

### rest/v1/dtos.schema.json

- Changed, descriptions only (PATCH, row 35): the review engine bundle's
  descriptions name every bound the platform checks in Go
  (`verdictwire.ValidateBundle`), and what is never cut to meet one.
  `ReviewEngineBundle`: the whole bundle at 32 MiB once encoded, every text
  valid UTF-8 and cut on a character boundary. `ReviewEngineBase.ref`,
  `ReviewEngineBranch.ref` and `ReviewEngineStack.ultimateBaseRef`: 255
  bytes, never cut. `ReviewEngineModel.model` and `effort` and
  `ReviewEngineCounterReviewer.model`: 200 bytes, never cut, a model
  printable text. `ReviewEngineArchDecision`'s three texts: 8000 bytes, was
  2000, the size a decision a verdict may post can take once stored.
- Changed, description only (PATCH, row 35): `ReviewRunPass.model` is
  printable text of at most 200 bytes, was 128, so any model a bundle names
  can be stated back. No type, enum, pattern or bound of the schema
  changed.

## [1.69.0]

### rest/v1/dtos.schema.json

- Added (technical plan §26.1): `PostedFinding.defectClass`,
  `PostedFinding.repairScope` and `PostedFinding.repairLocator`, each an
  optional string or null. `defectClass` names what fails from the closed,
  versioned list of defect classes the review instruction defines (version
  1: `input_validation`, `error_path`, `concurrency_ordering`,
  `authorization_identity`, `resource_bounds`, `data_integrity`,
  `contract_compatibility`, `test_only`); `repairScope` says how wide the
  fix must be (`local`, `pattern` or `rethink`); `repairLocator` is the
  search or the symbol that finds every place of a `pattern` finding. The
  vocabularies are checked by `internal/domain/reviewpost.ValidateVerdictInput`
  against the list of the version the posting turn's stored prompt
  carried, never by the schema, so a later list may drop or split a class.
  A class and a scope are required on a medium or high finding when that
  prompt carried the list. Request properties added, not required: MINOR
  (row 2). The review engine's run record, whose `verdict` is a `$ref` to
  `PostReviewVerdictRequest` (`PostReviewRunRecordRequest.verdict`), carries
  them with no change of its own.

## [1.68.1]

### rest/v1/dtos.schema.json

- Changed, descriptions only (PATCH, row 35): `PostReviewRunRecordRequest`
  no longer says that every key the schema does not list is ignored: in
  the record's own object and in each pass, a key named twice, exactly or
  in another case, or a listed key spelled in another case, refuses the
  record (400), the verdict member being read as the verdict endpoint
  reads it; `ReviewRunPass.model` is printable text of at most 128 bytes,
  checked by the platform; `ReviewRunPass.status`'s `not_run` is a pass
  stated as run with no answered model call the relay recorded under its
  sub-token. No type, enum, pattern or bound of the schema changed.

## [1.68.0]

### rest/v1/dtos.schema.json

- Added (technical plan §52.4): `UpdateRequestStoreRequest`, `{ enabled }`,
  the body of `PUT /api/repos/{owner}/{repo}/request-store`, which turns a
  repository's request store on or off; `StepRequestResponse` and
  `StepRequestSpan`, the answer of
  `GET /api/sessions/{sessionID}/steps/{stepID}/request`: one model step's
  exact provider request (`body`, base64, with its `sha256`, `bytes` and
  labelled `spans`), or the `state` that says why it is not here
  (`not_stored`, `deleted`, `expired`, `unreadable`) and its `reason`, and
  `expiresAt`. `state`, `reason` and a span's `kind` are strings bound by a
  pattern, not enums, so a later value is read, never refused. New `$defs`
  entries grade MINOR (row 32).
- Added: `RepoSettings.requestStoreEnabled`, optional, set by every route
  that answers a repository's settings. A property added, not required:
  MINOR (row 2).

### controlplane/testdata/routes.golden

- Added `PUT /api/repos/{owner}/{repo}/request-store`, behind sign-in and
  `authz.ActionConfigureRequestStore` (admin and maintainer), and
  `GET /api/sessions/{sessionID}/steps/{stepID}/request`, a session read.
  A route added grades MINOR (row 41).

No MCP tool's schema changed: none embeds these definitions.

## [1.67.0]

### rest/v1/dtos.schema.json

- Added (technical plan §50.5): `decided_in_shadow`, a value of the open
  enum `TurnRouterRecord.reason`, listed in `manifest.json`'s `openEnums`:
  the trigger read enforcing when the turn was dispatched, but its session
  was considered while it did not (in shadow, or before the trigger last
  turned to enforcing), so the turn ran what it would have run without the
  router, `pickModel` recording what it would have picked. An enum value
  added to an open enum: MINOR (row 11).
- Added (technical plan §50.5): `personal_credential`, a value of the same
  open enum: the trigger enforced the turn's session, but its pick's
  provider resolved a person's own credential when the turn was dispatched
  (one added after the decision), so the turn ran what it would have run
  without the router, `pickModel` recording the pick. MINOR (row 11), in
  this same MINOR.
- Changed, descriptions only (PATCH, within this MINOR):
  `SessionTurn.modelId` is the router's pick for a turn the router applied
  it to (enforcing), the runtime's default left null;
  `TurnRouterRecord.applied` is true only in enforcing, for a turn naming
  neither model nor effort in a session considered while the trigger read
  enforcing and unchanged since, the pick's provider not resolving a
  person's own credential when the turn was dispatched;
  `TurnRouterRecord.pickModel` is carried for `decided_in_shadow` and
  `personal_credential` too; `SetModelRouterModeRequest` no longer refuses
  `enforcing` (`PUT /api/model-router/mode` accepts it: a status the route
  stops answering, no schema change).

## [1.66.0]

### rest/v1/dtos.schema.json

- Added (technical plan §26.4, D-15): `ReviewEngineBundle`, what the
  control plane gives one run of the review engine: the head commit, the
  immediate `base`, the review `mode` and `depth`, the `models` its passes
  run on (the review's own, never the model router's pick), the `budget`
  checked before each optional pass, the `pullRequest` as its author wrote
  it, the `request` that asked for the review, the `diff` and whether it
  was truncated, the `stack` position, the findings `alreadyAnswered`
  (with their rebuttal text, on both hosts), the learned
  `falsePositivePatterns`, the recorded `archDecisions` and the
  `conventions` read at the default branch's tip. Its parts are
  `ReviewEngineBase`, `ReviewEngineModels`, `ReviewEngineModel`,
  `ReviewEngineCounterReviewer`, `ReviewEngineBudget`,
  `ReviewEnginePullRequest`, `ReviewEngineInvocation`, `ReviewEngineDiff`,
  `ReviewEngineStack`, `ReviewEngineAnsweredFinding`,
  `ReviewEngineFalsePositivePattern`, `ReviewEngineArchDecision`,
  `ReviewEngineConventions`, `ReviewEngineBranch` and
  `ReviewEngineConventionsFile`. `conventions.files` holds the root
  `AGENTS.md` and `CLAUDE.md` of the default branch only, each with its
  blob sha, bounded at 64 KiB and marked when truncated. The bundle
  carries no credential of any kind. Nothing composes or serves one yet
  (Steps 277, 281, 282); the size bounds its descriptions state are
  enforced in Go.
- Added: `PostReviewRunRecordRequest`, what one engine run returns: the
  `verdict`, a `PostReviewVerdictRequest` whose bytes are today's
  verdict payload unchanged, the `checkedOutCommit`, the `engineDigest`
  (`sha256:` and 64 hex), the `promptHashes` and one `ReviewRunPass` per
  pass (`pass`, `status`, and the pass's `reason`, `model`,
  `inputSha256`, `inputFindings`, `killed` and `added` where they
  apply). `pass` and `status` are closed enums; `reason` is a nullable
  string the platform checks against a closed list, with no schema enum,
  as `counterReview`. It carries no class: the server computes the class
  at ingest. Nothing posts or reads one yet.
- Eighteen `$defs` entries added, referenced by no existing schema: MINOR
  (row 32), in this file because a schema file of their own would force a
  MAJOR bump (row 38). The bundle's parts are reachable from the bundle
  alone and grade platform-to-client; `PostReviewRunRecordRequest` and
  `ReviewRunPass` grade client-to-platform, and the
  `PostReviewVerdictRequest` it references keeps its own direction.

### manifest.json

- Changed: this surface's `directionOverrides` gains
  `{"ReviewRunPass": "client-to-platform"}`. A host writes a run's passes
  and this system reads them, but the name does not end in `Request`, so
  `by-suffix` alone would grade it both ways (it is its own root and the
  run record reaches it). It names a definition new in this change, so no
  definition's grading moves.
- Changed: `ReviewEngineBundle.mode`, `ReviewEngineAnsweredFinding.status`,
  `ReviewEngineInvocation.trigger` and `ReviewEngineCounterReviewer.pin`
  join `openEnums` in the change that creates them: each is known to grow
  (a narrowed and a delta mode, a fixed status, a later trigger lane, a
  later pinning rule), so a later value is a MINOR change. The engine
  refuses to run on a mode it does not know and renders any other unknown
  value as given. `depth` stays closed.

## [1.65.0]

### rest/v1/dtos.schema.json

- Added (technical plan §22.1.2, §21.2): `fixed` to the four finding-status
  enums (`ReviewFinding`, `ReviewReadoutFinding`,
  `ReviewAnalyticsFindingStatusCount` and `ReviewAnalyticsFindingSourceCount`,
  each `/properties/status`, open since 1.55.0): a finding a later whole
  review confirmed fixed, after the code under it changed since the head
  where it was last raised. It no longer blocks, and lapses back to `open`
  when a verdict restates it or when the pull request's newest verdict is
  posted at a head where it was stated. An enum value added to an open enum:
  MINOR (row 11).
- Added: `ReviewReadoutFinding.fixedHeadSha`, optional string or null: the
  head of the review that confirmed the finding fixed, present only while
  its status is `fixed`. A response property added, not required: MINOR
  (row 2).
- Changed (description): `ReviewReadoutFinding.standing` says `resolved`
  also covers a finding confirmed fixed. Row 35, PATCH.

## [1.64.0]

### rest/v1/dtos.schema.json

- Added (technical plan §27.2): `AgentConfig`, one agent configuration
  document, the MCP servers a session's agent may call and extra
  instructions appended to its own, whatever runtime runs it: its `scope`
  (`environment` or `global`), `scopeTarget` (the environment's id, null
  for the global document), `document` and its times. The document is
  returned in full: it is configuration its editors read, never secret
  material.
- Added: `AgentConfigDocument`, the document's closed shape: `mcpServers`
  (by name, each an `AgentConfigMCPServer`), `instructions` (texts appended
  in order), or both, and no other key. `AgentConfigMCPServer` is a command
  (`command`, `args`, `env`) or a url (`url`, `headers`), never both. The
  server refuses any other key at any level with a `400` naming where it
  is, and enforces the bounds each description states. Every value is
  literal.
- Added: `PutAgentConfigRequest`, `{ document }`, the create-or-replace
  body of both scopes' `PUT`.
- Four `$defs` entries added, referenced by no existing schema: MINOR
  (row 32). `AgentConfigDocument` and `AgentConfigMCPServer` are reachable
  from a request and from a response, so a later change to either is
  graded in both directions.

### controlplane/testdata/routes.golden

- Added: `GET`, `PUT` and `DELETE /api/agent-config` (the global document,
  admin only, `authz.ActionManageGlobalSecrets`) and `GET`, `PUT` and
  `DELETE /api/environments/{environmentID}/agent-config` (one
  environment's, maintainers and admins, `authz.ActionManageEnvSecrets`),
  the actions the OpenCode configuration routes take. A `GET` with nothing
  stored and a `DELETE` with nothing to delete answer `404`. Both writes
  refuse a request carrying an MCP grant with a `403`, and each commits
  with its audit row (`agent_config.set`, `agent_config.deleted`). Six
  routes added: MINOR (row 41).

No MCP tool's schema changed: no tool reads or writes an agent
configuration.

## [1.63.0]

### rest/v1/dtos.schema.json

- Added (technical plan §52.7): `DecisionTraceUnitsResponse`,
  `DecisionTraceCoverage`, `DecisionTraceOrigin` and `DecisionTraceVersion`,
  the response of `GET /api/decision-trace/units`: each unit's presence
  across the deployment's sessions, by origin (`kind`, `repo`, `origin`)
  then `version`, as the `steps`, `turns` and `sessions` whose context held
  it, the steps it `entered` at, and when it was `firstSeen` and
  `lastSeen`; the `coverage` (every step of the turns folded, on any
  runtime, those with a manifest, those whose listing was read, and the
  `share`); and what the bounds left out (`turns`, `since`, `truncated`,
  `originCount`, `versionCount`). Only units whose origin outlives a request
  are aggregated, so a `version` is a git id or a sha256 of platform text,
  never a keyed digest of content. No influence field yet. New `$defs`
  entries grade MINOR (row 32).

### controlplane/testdata/routes.golden

- Added `GET /api/decision-trace/units`, behind sign-in and
  `authz.ActionViewAnalytics`. A route added grades MINOR (row 41).

No MCP tool's schema changed: none embeds the aggregate.

## [1.62.0]

### rest/v1/dtos.schema.json

- Added (technical plan §50.3 to §50.6): `SessionRoutingDecision`, what the
  model router decided for a session: the trigger when it was considered
  (`mode`), why it was routed as it was or not routed (`reason`, null while
  its rating is in flight), the level, the pick (`pickModel`, `pickEffort`),
  where the pick came from (`source`), the version it was considered under
  (`parametersVersion`), the calibrated distribution (`calibrated`, a
  `ModelRouterCalibration` or null) and whether the rating answered after
  the decision's deadline (`late`). `mode`, `reason` and `source` are open
  enums listed in `manifest.json`'s `openEnums`.
- Added: `Session.routing`, optional, a `SessionRoutingDecision` or null,
  carried by `GET /api/sessions/{sessionID}` and its MCP twin
  `narvi_get_session` alone, where the key is always present, null when the
  router never considered the session; every other response leaves it out.
  A property added, not required: MINOR (row 2).
- Added: `TurnRouterRecord`, what the router recorded of a turn at its first
  dispatch: the trigger then (`mode`), whether the pick was applied
  (`applied`, always false in shadow), why (`reason`: `session_pick`,
  `explicit_choice`, `session_not_routed`), the session's pick, the version
  and the model the turn was dispatched with (`ranModel`). `mode` and
  `reason` are open enums.
- Added: `SessionTurn.router`, optional, a `TurnRouterRecord`, served by
  `GET /api/sessions/{sessionID}/turns` for each turn that recorded one and
  absent otherwise. A property added, not required: MINOR (row 2).
- Two `$defs` entries added, referenced by no existing schema until the two
  properties above: MINOR (row 32).

### manifest.json

- Changed: `TurnRouterRecord.mode`, `TurnRouterRecord.reason`,
  `SessionRoutingDecision.mode`, `SessionRoutingDecision.reason` and
  `SessionRoutingDecision.source` join `openEnums`, so a later value is a
  MINOR change.

## [1.61.0]

### rest/v1/dtos.schema.json

- Added (technical plan §43.20, §12.2 item 1): `$defs/SessionListActivity`,
  `{ activity, awaiting, lastRun }`, `awaiting` being `{ kind }` or null and
  `lastRun` `{ outcome, failureReason }` or null: the status chip's inputs,
  each with the values and the rule of the `SessionActivity` field of the
  same name. A named definition, since an inline object would generate a Go
  type named as `SessionActivity`'s, whose schema and generated types are
  unchanged. A `$defs` entry added: MINOR (row 32).
- Added: `Session.activity`, optional, a `$ref` to `SessionListActivity`.
  `GET /api/sessions` and its MCP twin `narvi_list_sessions` set it on
  every row, equal to what `GET /api/sessions/{sessionID}/status` answers
  for that session at the list's own snapshot; `GET /api/sessions/{sessionID}`,
  `narvi_get_session`, `POST /api/sessions` (a replayed create included) and
  `narvi_create_session` leave the key out. A property added, not required:
  MINOR (row 2).
- Changed (descriptions): `Session` names the addition, and
  `Session.status` names the list's activity beside the status route.
  Row 35, PATCH.

### manifest.json

- Changed: `SessionListActivity.awaiting.kind` joins `openEnums` in the PR
  that creates it, as its twin `SessionActivity.awaiting.kind` is open, so a
  later gate kind is added to both as a MINOR. The list's `activity`,
  `lastRun.outcome` and `lastRun.failureReason` stay closed, as their twins
  are; a contracts test (`TestSessionListActivity_EnumsMatchTheirTwins`)
  fails when one of the four differs from its twin in values or openness.
- The MCP tool `narvi_list_sessions` publishes the new field
  (`internal/adapters/inbound/mcp/testdata/tools.golden.json`), the list's
  `awaiting.kind` open, its values as `examples`; `narvi_get_session` and
  `narvi_create_session` publish it too, since they share the `Session`
  definition, and never set it.

## [1.60.0]

### rest/v1/dtos.schema.json

- Added (technical plan §22.1.2, §21.5): `PostReviewVerdictRequest.findingOutcomes`,
  optional array of `PostedFindingOutcome` or null: what a review states,
  after checking at its head, about findings its turn's already-answered
  block listed, one entry per finding it found fixed. Refused (400) only when
  malformed: an id that is not 12 lowercase hexadecimal characters, an
  outcome other than `fixed`, an id named twice, more than 200 entries;
  never refused for being absent. Each id is matched against the identities
  the turn was given and an id naming none of them, or two, is ignored and
  logged. A matched outcome is recorded in the verdict's finding history;
  nothing that decides reads it. A request property added, not required:
  MINOR (row 2).
- Added: `PostedFindingOutcome` (`id`, `outcome`, both required), one entry
  of that list; `outcome` is an unconstrained string whose closed list
  (`fixed`) the server enforces, so a later value is MINOR. A definition
  added: MINOR (row 32).

## [1.59.0]

### rest/v1/dtos.schema.json

- Added (technical plan §52.1): `ListTurnStepsResponse.trace`, required,
  whether the session's runtime records a manifest for each model step:
  `declared` for a runtime that declares the `decision_trace` capability
  (pi), `not_declared` for one that does not (OpenCode), whose turns have
  no step here and are never refused for it. A string bound by a pattern,
  not an enum, as the manifest's other open lists, so a later value is
  read and never refused. A property added to a platform-produced shape,
  required, grades MINOR (row 3). The pi adapter now sends the
  `step_manifest` event 1.58.0 added (Step 322's second pull request); its
  schema is unchanged.

No MCP tool's schema changed: none embeds a turn's steps.

## [1.58.0]

### sandbox-ws/v1/events.schema.json

- Added (technical plan §52.2, §52.3): `StepManifest`, the new
  `step_manifest` event, appended to the root `oneOf`, with its two item
  definitions `TraceUnit` and `TraceAction`. One per model step, keyed by
  the step's `stepId`: the units of the step's request that entered and
  left (or the full listing when `rebased`), each by `kind`, `origin`,
  `repo` and `version`; the step's `decision`, its tool calls normalised to
  a `class` and a target, free text only as a hex sha256 `digest`; and the
  response's `responseModel`, `effort`, `stopReason`, `inputTransformed`,
  `serverTools`, `payloadSha256` and `payloadBytes`. `capture`, `kind` and
  `class` are strings bound by a pattern, not enums, so a later value is
  read and never refused. Not critical: it carries no `ackId`, and the six
  critical types are unchanged. The control plane consumes it into
  `turn_step_manifests` and never stores it in a session's events; no agent
  sends it yet (the pi adapter's, Step 322's second pull request). A new
  `$defs` entry grades MINOR (row 32), and a discriminated variant added
  under shape A grades MINOR (row 28); `step_manifest` was never assigned in
  an earlier release, so row 46 does not apply.

### rest/v1/dtos.schema.json

- Added (technical plan §52.3): `ListTurnStepsResponse`, `TurnStep`,
  `TurnStepUnit` and `TurnStepAction`, the response of
  `GET /api/sessions/{sessionID}/turns/{turnID}/steps`: each model step's
  manifest as stored, its presence as a delta with `complete` saying
  whether its listing can be rebuilt, its decision with each free text as
  an `hmac` under the trace key (absent when `keyed` is false), and the
  key's `keyId`. New `$defs` entries grade MINOR (row 32).

### controlplane/testdata/routes.golden

- Added `GET /api/sessions/{sessionID}/turns/{turnID}/steps`, behind the
  session read gate of `GET /api/sessions/{sessionID}`. A route added grades
  MINOR (row 41).

No MCP tool's schema changed: none embeds a turn's steps.

## [1.57.0]

### rest/v1/dtos.schema.json

- Added (technical plan §26.1, §21.2): `dismissed_findings` to
  `MergeCriterion.criterion` (already an open enum): the dismissed findings
  (rebutted by a person) the merge does not name, kind `needs_person`,
  waivable by an applicable acceptance like `could_not_read_findings`. The
  auto-merge worker names none and honours no acceptance, so it never merges
  a pull request that has one. An enum value added to an open enum: MINOR
  (row 11).
- Added: `MergePullRequestRequest.dismissedFindings`, optional array of
  identity hashes or null (the server refuses more than 1000 with a 400): the dismissed findings a person's
  Merge click names after confirming each. A click that does not name every
  dismissed finding is refused (409, `dismissed_findings` listed) unless an
  applicable acceptance waives it. A request property added, not required:
  MINOR (row 2).
- Added: `DismissedFinding` (`identityHash`, `filePath`, `description`,
  `rebuttalText`, `rebuttedBy`, `rebuttedByName`), one dismissed finding as
  the Merge confirmation lists it. A definition added: MINOR (row 32).
- Added: `DecisionInboxItem.dismissedFindings`, optional array of
  `DismissedFinding` or null, and `DecisionInboxItem.dismissedMergeable`,
  optional boolean or null: the row's dismissed findings for the
  confirmation, and whether naming them is all a Merge click needs.
  Response properties added, not required: MINOR (row 2).
- Changed (descriptions): `DecisionInboxItem.mergeableIfRequiredChecksPass`
  is set with the row's dismissed findings aside, which the click names
  through its confirmation; `MergePullRequestRequest.dismissedFindings`
  says each name is a 64-character lowercase hex identity hash and that
  the audit records the names that matched a dismissed finding. Row 35,
  PATCH.

## [1.56.0]

### rest/v1/dtos.schema.json

- Added (technical plan §50.1, §50.2): `ModelRouter`, the body of
  `GET /api/model-router`, and of a successful `PUT /api/model-router/mode`
  or `POST /api/model-router/parameters/{versionID}/activate`: the model
  router's trigger (`mode`: `off`, `shadow`, the default, or `enforcing`, an
  open enum listed in `manifest.json`'s `openEnums`), its last change
  (`modeChange`, a `ModelRouterLastChange` or null: when, by whom, why), the
  active version's id (`activeVersionId`, null for none), and every version
  saved, the newest first.
- Added: `ModelRouterVersion`, one immutable version: its id, its name
  (`version`, `rp-` and the first 12 hexadecimal characters of the SHA-256
  of its parameters' canonical JSON, the policy version a bench run's stamp
  carries), its note, when and by whom it was saved, whether it is active,
  and its `parameters`. `POST /api/model-router/parameters` answers `201`
  with it.
- Added: `ModelRouterParameters` and its parts, `ModelRouterRater`,
  `ModelRouterCalibration`, `ModelRouterThresholds`, `ModelRouterLevels` and
  `ModelRouterLevelPick`: the rater's model, instruction and input cap; one
  calibration factor per level, or null for an uncalibrated rater; the
  upper-tail thresholds of XS, S, M and L; the level taken without a usable
  rating; and, for each level that is mapped, a model, its starting effort,
  an effort range and a fallback (null for none). Reachable from a request
  and a response, so a later change must be compatible both ways.
- Added: `SetModelRouterModeRequest`, the trigger's body (`mode`, and a
  `reason` of 1 to 500 characters after trimming), and
  `CreateModelRouterVersionRequest`, a version's body (`parameters`, and an
  optional `note`).
- Eleven `$defs` entries added, referenced by no existing schema, grade
  MINOR (row 32); the one `openEnums` entry relaxes only later additions.

### controlplane/testdata/routes.golden

- Added: `GET /api/model-router` (every role that reads the analytics),
  `PUT /api/model-router/mode`, `POST /api/model-router/parameters` and
  `POST /api/model-router/parameters/{versionID}/activate` (admin only,
  cookie sessions only, refused `403` with an agent-held credential; `409`
  for the mode the trigger already has, for `enforcing`, which the router
  cannot apply yet, for content already saved, naming its version, and for
  the active version activated again; `422` naming the first field a
  version's checks refuse, on save and on activation; `404` for an unknown
  version). Four routes added grade MINOR (row 41).

### manifest.json

- Changed: `ModelRouter.mode` joins `openEnums`, so a later mode is a MINOR
  change.

## [1.55.1]

### manifest.json

- Changed: `SessionActivity.awaiting.kind` and `DecisionInboxItem.kind`
  join `openEnums`. No value is added to them here: opening an enum and
  using the opening are two different PRs ("Relaxations"), so a later gate
  kind and a later inbox kind are each added as a MINOR. No schema file
  changed, and no row of the rule table grades an `openEnums` entry, so
  the bump is a PATCH.
- The MCP tools publish an open enum open (technical plan §43.10):
  `narvi_get_session_status` and `narvi_wait_for_session` now publish
  `SessionActivity.awaiting.kind` with its values as `examples` in place of
  `enum` (`internal/adapters/inbound/mcp/testdata/tools.golden.json`); no
  other tool changed. `DecisionInboxItem.kind` reaches no tool.

## [1.55.0]

### rest/v1/dtos.schema.json

- Added (technical plan §26.1): `dismissed` to `ReviewReadoutFinding.standing`
  (already an open enum): a finding a person rebutted (status `rebutted`),
  which `resolved` named until now. It is in no count, as a resolved finding
  is, and the verdict's class, the decision inbox, the Merge click and the
  auto-merge worker answer for it exactly as before; the server lists it
  apart because nothing showed the defect gone. An enum value added to an
  open enum: MINOR (row 11).
- Changed (descriptions): `ReviewReadoutFinding.standing` names `dismissed`
  and says `resolved` is a fix that reached the head or is in flight;
  `ReviewFinding.status`, `ReviewReadoutFinding.status`,
  `ReviewAnalyticsFindingStatusCount.status` and
  `ReviewAnalyticsFindingSourceCount.status` say they are open. Row 35,
  PATCH.

### manifest.json

- Changed: the four finding-status enums, `ReviewFinding.status`,
  `ReviewReadoutFinding.status`, `ReviewAnalyticsFindingStatusCount.status`
  and `ReviewAnalyticsFindingSourceCount.status`, join `openEnums`. No value
  is added to them here: opening an enum and using the opening are two
  different PRs, so a later finding status is added to them as a MINOR.

## [1.54.0]

### rest/v1/dtos.schema.json

- Added (technical plan §13.3, §6.3): `Session.creator`, optional,
  `{ userId, displayName }` or null: who started the session, read with
  the session in one statement. Carried by `GET /api/sessions/{sessionID}`
  and its MCP twin `narvi_get_session` alone, where the key is always
  present, null when `createdBy` is null (a session no person started, or
  one whose creator's account was deleted). `GET /api/sessions`,
  `POST /api/sessions` (a replayed create included), `narvi_list_sessions`
  and `narvi_create_session` leave the key out. Every role that may read a
  session reads it; no email, role or disabled flag is served. A property
  added, not required: MINOR (row 2).
- Changed (descriptions): `Session` names the addition. Row 35, PATCH.

## [1.53.0]

### rest/v1/dtos.schema.json

- Added (technical plan §26.1): `FindingCouldNotRead`, what a finding's
  claim rests on that the reviewer could not read: `kind`
  (`other_repository`, `dependency_source`, `runtime_setting`,
  `external_service`) and `reference` (non-empty: exactly what was not
  read). `kind` is an open enum, listed in `manifest.json`'s `openEnums`:
  the server refuses a kind it does not list on a posted finding, and a
  later kind is added without a MAJOR.
- Added: `PostedFinding.couldNotRead`, optional and nullable, a
  `FindingCouldNotRead`. The server refuses a kind it does not list, a
  reference blank after trimming and one over 512 bytes. Such a finding
  keeps its severity, leaves the author's count and holds the pull request
  for a person through the verdict's `could_not_read` blocker.
- Added: `ReviewReadoutFinding.standing`, required: what the finding holds
  (`blocking`, `could_not_read`, `optional`, `suggestion`, `resolved`), the
  server's one answer for the class, the decision inbox, the Merge click and
  the auto-merge worker. An open enum, listed in `openEnums`.
- Added: `ReviewReadoutFinding.couldNotRead`, optional and nullable, as the
  finding's latest publication named it.
- Added: `DecisionInboxItem.couldNotReadFindings`, optional integer or null,
  the open findings resting on what the reviewer could not read; they are
  not in `findings`.
- Added: `could_not_read` to `ShippableBlocker.input` (already an open
  enum), the blocker a finding resting on what the reviewer could not read
  raises. The server has emitted it since such a finding could be stored;
  the contract now names it.
- Added: `could_not_read_findings` to `MergeCriterion.criterion` (already
  an open enum): the open findings resting on what the reviewer could not
  read, counted live, kind `needs_person`, waivable by an applicable
  acceptance like `shippable`. It holds a pull request even when such a
  finding was recorded after the verdict whose class the merge reads.

## [1.52.0]

### rest/v1/dtos.schema.json

- Added (technical plan §21.2): `MergeCriterion`, one merge criterion a
  pull request does not meet, from the server's one merge assessment:
  `criterion` (a stable identifier: `draft`, `sentinel_fix_follow_up`,
  `handoff`, `release_cut`, `review_decision`, `changes_requested`,
  `platform_authored`, `open_findings`, `needs_human_label`,
  `verdict_current`, `ci_read`, `required_checks_read`, `required_check`,
  `ci`, `shippable`, `diff_size`, `blast_radius_read`, `sensitive_path`),
  `kind` (`unread`, `review`, `failed`, `waiting`, `needs_person`: what
  tells a pull request still waiting apart from one refused), `subject`
  (the required check's name for `required_check`, null otherwise),
  `reason` (the sentence a person reads) and `waived` (an applicable
  acceptance lifts it). `criterion` and `kind` are open enums, listed in
  `manifest.json`'s `openEnums`: a later criterion or kind is added
  without a MAJOR, and a consumer shows a value it does not know by its
  reason. A definition added grades MINOR (row 32).
- Added: `DecisionInboxItem.unmetCriteria`, optional, an array of
  `MergeCriterion`: every criterion the row's pull request does not meet,
  the row's acceptance applied. Present on every pull-request row
  (`ready_to_merge`, `needs_review`, and the handoff and release-cut rows,
  which list that one entry), `[]` exactly when the row is
  `ready_to_merge`, absent on every other row. Its type admits null so
  the generated clients keep `[]` apart from an absent key; this server
  never sends null. A property added, not required: MINOR (row 2).
- Changed (descriptions): `ciGreen` says the list's `ci` entry tells CI
  still running from CI that failed, reported no result or could not be
  read; `acceptanceMergeable` and `acceptanceMergeBlockedReason` say they
  are read from that same assessment, the reason being the first entry
  the acceptance does not waive. Row 35, PATCH.

The 409 of `POST /api/decision-inbox/merge` keeps its `error` text, which
names every unmet criterion (`this pull request does not meet the merge
criteria: ` and the reasons joined by `; `), and gains an `unmetCriteria`
key beside it, an array of `MergeCriterion`, when the merge criteria
refuse the pull request. A pull request no longer open, or no longer
assigned to the caller, keeps a plain 409 with `error` alone. Error
bodies are outside this bundle's compatibility policy, like the `reason`
key of the session guard's refusal; the element type is graded through
the inbox row. An older web ignores the key; an older server omits it,
and a client then shows the `error` text. No route changed.

## [1.51.1]

### rest/v1/dtos.schema.json

- Changed (descriptions only, annotation-only PATCH):
  `CreateSessionToolRequest.repos` now says each repository must be
  readable with the user's own GitHub account as well as known to this
  deployment (technical plan §31.4): `POST /api/sessions`, which
  `narvi_create_session` reaches, refuses a repository that account cannot
  read, with the same answer whether the deployment knows it or not, and
  starts nothing.
- `narvi_create_session` publishes `CreateSessionToolRequest` as its input
  schema, bundled from this `$def`, so `repos`' description changes there
  too, beside the tool's own description and instruction
  (`internal/adapters/inbound/mcp/testdata/tools.golden.json`); no other
  tool changed.
- No field, type, enum value or requiredness changed. A description
  grades PATCH (row 35).

## [1.51.0]

### session-config/v1/session-config.schema.json

- Added (technical plan §5.3, §6.4, Step 298): `SessionConfig.imageDigest`,
  an optional string, pattern `^(sha256:[a-f0-9]{64}|sha512:[a-f0-9]{128})$`:
  the digest named by the image reference the control plane hands the
  provider for this gen (`ports.CreateSpec.Image`, `name@sha256:...`),
  which the agent reports as its boot fingerprint's and its `ready`'s
  `imageDigest`. An image cannot carry its own digest, so the control
  plane states it. Absent for a restore, for a reference that names no
  digest, and in every document an older control plane writes; the agent
  then reports `unknown`. An agent that predates the key ignores it and
  reports `unknown` as before. A property added, not required: MINOR
  (COMPATIBILITY.md, row 2).

### sandbox-ws/v1/events.schema.json

- Changed: the descriptions of `Ready.agentVersion` and
  `Ready.imageDigest` say where each value comes from: the version is
  compiled into the binary by the image build and never read from the
  sandbox's environment (`dev` for a binary built without the stamp), and
  the digest is the one `SESSION_CONFIG` states (`unknown` when it states
  none). No field, type, enum value or requiredness changed. A
  description grades PATCH (row 35).

## [1.50.0]

### rest/v1/dtos.schema.json

- Added (technical plan §26.1 item 1): `ReviewReadoutVerdict.whyLine`,
  required, nullable: the reviewer's why-line as the verdict stores it,
  plain text, null for a verdict stored before it was recorded. A
  required property added to a platform-produced shape grades MINOR
  (COMPATIBILITY.md, row 3).
- Added: `ReviewReadoutVerdict.blockers`, required, nullable: the inputs
  that keep `shippable` above `auto`, as the server computed them with the
  class, empty exactly when `shippable` is `auto`, null for a verdict
  stored before they were recorded. Row 3, MINOR.
- Added: `SessionOutcomeVerdict.whyLine` and `blockers`, the same two
  values, optional and nullable, absent when not recorded. Optional here
  because `SessionOutcomePullRequest` reaches this definition and its
  name ends in `Request`, so `by-suffix` grades it both ways and a
  required property would be MAJOR; an optional one grades MINOR in both
  columns (row 2).
- Added: `ShippableBlocker`, one blocker: `input` (an open enum, listed in
  `manifest.json`'s `openEnums`), `value` and `level` (`needs_human` or
  `block`). A definition added grades MINOR (row 32).

Both values are display data: no gate reads them. The MCP tool
`narvi_get_session_result` embeds `SessionOutcomeVerdict`, so its output
schema gains the two fields, `ShippableBlocker.input`'s values moving to
`examples` there as every open enum's do. No route changed.

## [1.49.0]

### rest/v1/dtos.schema.json

- Added (technical plan §21.5, §46.6): `BenchLiveRun`, the `live` block
  of the review bench's recorded set, `evals/recorded/set.json`: which
  workflow run produced the set (`runId`, `runAttempt`, `workflow`, the
  commit it measured, `headSha`), the spend ceiling it was given, what it
  spent up to its stop and after it (`ceilingUSD`, `spentUSD`,
  `spentAfterStopUSD`, US dollars with six decimals), why it stopped
  (`stopped`: empty, `ceiling`, `unpriced` or `run_deadline`), and every
  case it did not measure with the reason and, when the run knows more,
  a note such as the executor's error (`notMeasured`). Required when
  the set's source is `live`, refused on a seed; `internal/evalbench`
  reads and writes it, and its tests validate the block a live run writes
  against this definition. `BenchReport` is unchanged: a case a live run
  did not measure leaves no run and reads `not_run`. A definition added
  grades MINOR (COMPATIBILITY.md, row 32).

No route changed, and no MCP tool's schema embeds a bench definition.

## [1.48.0]

### rest/v1/dtos.schema.json

- Added (technical plan §45.3): `Automation.modelId`, required, nullable:
  the model every run of the automation names on its first turn, null for
  the runtime's default model, as every automation created before it
  reads. A required property added to a platform-produced shape grades
  MINOR (COMPATIBILITY.md, row 3).
- Added: `Automation.heldModelId` and `heldReason`, required, nullable:
  set while the automation's launches are held because its model is a
  model added in Settings that is not active (no run, no strike, its cron
  trigger fires nothing), null otherwise. Row 3, MINOR.
- Added: `CreateAutomationRequest.modelId`, optional, checked against the
  automation's runtime with no credential read; a refusal is a 422 naming
  why. An optional property added grades MINOR (row 2).
- Added: `SetAutomationModelRequest`, the body of the new route below:
  `modelId`, required, a model or null for the runtime's default. A
  definition added grades MINOR (row 32).
- Added: `DecisionInboxItem.heldModelId` and `heldReason`, required,
  nullable: set on the needs_attention row of a held automation, shown to
  its creator and to administrators once per spell of holding, null on
  every other row. Row 3, MINOR.
- Changed descriptions only: `Automation.runtime`,
  `CreateAutomationRequest.runtime`, `UpdateAutomationRuntimeRequest`,
  `DecisionInboxItem.kind` (needs_attention reaches a caller who is not an
  administrator for a held automation they created) and
  `DecisionInboxItem.automationId`. A description change grades PATCH;
  the release is MINOR for the additions above.

### controlplane/testdata/routes.golden

- Added: `PUT /api/automations/{automationID}/model`, gated by the
  automation write authorisation and audited as `automation_model.set`. A
  route added grades MINOR (row 41).

No MCP tool's schema changed: none embeds `Automation`,
`CreateAutomationRequest` or `DecisionInboxItem`.

## [1.47.0]

### rest/v1/dtos.schema.json

- Added (technical plan §45.3): `ModelCatalogSettingsModel`, one model
  added in Settings and active at the answering replica's pin, as a turn
  on pi may name it: `runtime` ("pi"), `provider`, `id` (no provider
  prefix), `name` (the display name, or the id when none),
  `contextWindow`, `variants` (the efforts its last probe at this pin
  kept, in pi's order, never empty), `defaultEffort` and `cost`
  (`AddedModelPrices`). A definition added grades MINOR (COMPATIBILITY.md,
  row 32).
- Added: `ModelCatalog.settingsModels`, required, possibly empty: the
  models added in Settings that are active at the answering replica's pin,
  by provider then model id; a model that is not active is not listed. A
  required property added to a platform-produced shape grades MINOR
  (row 3). `providers` is unchanged, OpenCode's snapshot byte for byte.
- Changed descriptions only: `ModelCatalog` names `settingsModels`;
  `AddedModel` no longer says nothing outside a probe session runs an
  added model: a turn on pi runs one while it is active, at an explicit
  effort, and a turn naming one that is not active is refused at
  dispatch, naming why, and earlier at a session's create, a turn's and a
  workflow definition's save. A description change grades PATCH; the
  release is MINOR for the additions above.
- `narvi_list_models` publishes `ModelCatalog` as its output schema,
  bundled from this `$def`, so its output schema gains `settingsModels`
  with `ModelCatalogSettingsModel` and `AddedModelPrices`
  (`internal/adapters/inbound/mcp/testdata/tools.golden.json`); no other
  tool changed.

## [1.46.0]

### rest/v1/dtos.schema.json

- Added (technical plan §45.3): `AddedModelProbe`, one probe of a model
  added in Settings: `status` (queued, running, passed, failed,
  inconclusive; an OPEN enum), `trigger` (added, edited, requested,
  runtime_changed, retry; an OPEN enum), `revision`, `reason` (nullable,
  an open list, described), `runtimeName` and `runtimeVersion` (nullable:
  the runtime and pin its turns ran on), `keptEfforts` and
  `removedEfforts` (a passed probe's, absent otherwise), `sessionId`
  (nullable), `queuedAt`, `finishedAt` (nullable). A definition added
  grades MINOR (COMPATIBILITY.md, row 32).
- Added: `AddedModel.lastProbe`, optional, the latest probe of the
  model's current revision that was not superseded; absent when none was
  queued. A property added, not required, grades MINOR (row 2).
- Changed descriptions only: `AddedModel.status` can now read active (a
  probe at the current revision passed at the answering replica's pin and
  kept the default effort), and `AddedModel.inactiveReason` lists the
  probe's reasons: probe_running, runtime_changed, probe_failed,
  probe_inconclusive, default_removed. `POST /api/models/added/{id}/probe`
  now queues a probe (its route is unchanged). A description change grades
  PATCH; the release is MINOR for the additions above.
- No MCP tool changed, and `tools.golden.json` is unchanged.

### manifest.json

- `openEnums` gains `AddedModelProbe/properties/status` and
  `AddedModelProbe/properties/trigger`.

## [1.45.0]

### rest/v1/dtos.schema.json

- Added (technical plan §45.3): `AddedModel`, one model an administrator
  added in Settings beside pi's generated catalogue: `id`, `runtime`
  ("pi"), `provider` (anthropic, google, openai; an OPEN enum), `modelId`
  (the provider's id, pattern `^[a-z0-9][a-z0-9._:-]{0,127}$`, no
  provider prefix), `name` (nullable), `declaredEfforts` (pi's levels, an
  OPEN enum on the items) and `defaultEffort` (the same OPEN enum),
  `contextWindow`, `prices`, `probeRepoUrl`, `revision` (minimum 1),
  `status` (active or inactive, an OPEN enum), `inactiveReason` (a
  nullable string whose values are an open list, described: retired,
  superseded, unpriced, awaiting_confirmation, probe_pending; the probe
  adds its own later), `pricesOutsideBand`, `pricesSetByUserId`,
  `priceConfirmedByUserId` (nullable), `retiredAt` (nullable),
  `createdByUserId`, `createdAt`, `updatedAt`. Every model reads inactive
  in this release: nothing serves an added model yet. A definition added
  grades MINOR (COMPATIBILITY.md, row 32).
- Added: `AddedModelPrices` (`input`, `output`, `cacheRead`,
  `cacheWrite`, USD per million tokens, at most six decimals; input and
  output above 0, cache prices 0 or more, each at most 999999.999999),
  `AddedModelPriceOutsideBand` (`kind`, `price`, `bandMin` and `bandMax`,
  null when the generated catalogue has no price of that kind above 0 for
  the provider) and `AddedModelList` (`models`, by provider then model
  id), the body of `GET /api/models/added`. Definitions added grade MINOR
  (row 32).
- Added: the request bodies `CreateAddedModelRequest`,
  `UpdateAddedModelRequest` (with the `revision` the caller read),
  `ConfirmAddedModelPricesRequest` (`revision`) and
  `SetAddedModelDefaultRequest` (`revision`, `defaultEffort`). A
  definition added grades MINOR (row 32).
- No MCP tool changed: no tool reads or writes added models, and
  `tools.golden.json` is unchanged.

### manifest.json

- `openEnums` gains `AddedModel/properties/provider`,
  `AddedModel/properties/declaredEfforts/items`,
  `AddedModel/properties/defaultEffort` and `AddedModel/properties/status`.

### controlplane/testdata/routes.golden

- Added `GET /api/models/added`, `POST /api/models/added`,
  `PUT /api/models/added/{addedModelID}`, and
  `POST /api/models/added/{addedModelID}/confirm-prices`, `/default`,
  `/probe`, `/retire` and `/restore`. Every write is admin only
  (`manage_added_models`) and one audit row; `/probe` answers 202 with
  nothing queued until the probe lands. A route added grades MINOR
  (row 41).

## [1.44.0]

### sandbox-ws/v1/commands.schema.json

- Added (technical plan §45.3, Step 273): `Prompt.models`, optional, an
  array of at least one `ModelsFileEntry`: the models added in Settings
  that the turn's pi may select beside its generated catalogue, which the
  agent declares to pi through the models file of each pi process it
  starts for the turn, sub-agents included. A turn carrying another set,
  or none, restarts pi on the same session before it runs. Sent only to a
  gen whose `ready` advertised `capabilities.modelsFile`; absent, the
  agent writes no models file. A property added, not required, grades
  MINOR (COMPATIBILITY.md, row 2). No control plane sends it yet.
- Added: `ModelsFileEntry` (`provider`, an enum of `anthropic`, `google`
  and `openai`; `id`, with the pattern `^[a-z0-9][a-z0-9._:-]{0,127}$`;
  `name`; `efforts`, at least one of pi's seven levels; `defaultLevel`;
  `contextWindow`, at least 1024; `cost`, the four base prices in USD per
  million tokens, each at least 0), every key required. The closed set of
  facts the agent builds a models-file entry from: the chat API comes
  from the agent's own generated catalogue, every level not listed is
  hidden, and nothing else is written, so no key, header, base URL or
  command reaches pi through it. What the schema's keywords cannot say
  (input and output above 0, a context window up to 10,000,000, the
  default among the efforts, the efforts in pi's order, a models file of
  at most 4 MiB) the agent refuses, the turn ending failed. An entry whose
  id the agent's generated catalogue lists is left out, the catalogue's
  model serving instead. A definition added grades MINOR (row 32).

### sandbox-ws/v1/events.schema.json

- Added: `Ready.capabilities.modelsFile`, optional boolean: the agent
  declares a prompt's `models` to pi, prices their steps from them and
  sets `execution_complete.refusal`. Advertised only by an agent whose
  runtime is pi. A property added, not required, grades MINOR (row 2).
- Added: `ExecutionComplete.refusal`, optional, an enum of
  `model_refused` and `effort_not_applied`: the turn ended before its
  prompt was sent because the runtime refused its model, or took the
  model and did not apply its effort. Set on the turn's own end only,
  with outcome `failed`. A plain string, never null, absence its one
  spelling of no value, as `interruption` and `promptMessageId`. A
  property added, not required, grades MINOR (row 2).
- The control plane's own decode of an `execution_complete` strips
  `refusal` before the generated type sees it, as it strips
  `interruption`, so a value a later agent adds never costs a turn its
  end.

### manifest.json

- `openEnums` gains `ExecutionComplete/properties/refusal`.

## [1.43.1]

### rest/v1/dtos.schema.json

- Changed (descriptions only, annotation-only PATCH): a `step_finish`
  with input or output tokens and a cost of zero or none is now recorded
  as unpriced, never as $0 (technical plan §25.15, Step 148), so
  `turns.cost_usd` stays null for a turn whose every step was unpriced.
  `WorkflowStepRun.costUsd` no longer says a null cost only means "not
  yet" and a reported $0.00 is always a real 0: null now also means every
  step of the attempt was unpriced, and 0 is a genuine $0.00 that only a
  step with no input or output tokens records. `SessionOutcome.lastRun.costUsd`
  says the same of a run, and `ShadowLedgerSummary.llmSpendComputed` says
  a turn whose every step was unpriced is not a priced turn.
- `narvi_get_session_result` publishes `SessionOutcome` in its output
  schema, bundled from this `$def`, so `lastRun.costUsd`'s description
  changes there too (`internal/adapters/inbound/mcp/testdata/
  tools.golden.json`); no other tool changed.
- No field, type, enum value or requiredness changed. A description
  grades PATCH (row 35).

## [1.43.0]

### rest/v1/dtos.schema.json

- Added (technical plan §45.3 and §46.4, Step 211): `SessionTurn`, one
  turn of a session as the new route `GET /api/sessions/{sessionID}/turns`
  reads it: `id`, `status` (Postgres `turn_status`, like
  `CreateTurnResponse.status`, an OPEN enum), `createdAt`, `dispatchedAt`,
  `dispatchedMessageId`, `modelId`, `effort`, `planMode`, `runtimeName` and
  `runtimeVersion`. Names and nullability are `TurnFacts`', and so are the
  patterns of `runtimeName` and `runtimeVersion`, which the platform alone
  writes. `modelId` and `effort` carry no pattern: the turn records them as
  the request typed them, and no request validates them against one. A
  runtime recorded as NULL stays null: a turn dispatched before migration
  000190, or never dispatched (refused at dispatch, cancelled or abandoned
  while pending), is "not recorded", never reconstructed. A definition
  added grades MINOR (COMPATIBILITY.md, row 32).
- Added: `ListSessionTurnsResponse` (`turns`, oldest first, and
  `truncated`), the body of `GET /api/sessions/{sessionID}/turns`, behind
  the same gate as `GET /api/sessions/{sessionID}`. It holds at most
  `platform.MaxTurnsListed` turns: past that bound, the newest ones, still
  oldest first, with `truncated` true. A definition added grades MINOR
  (row 32).
- Added: `PlatformAnalytics.costByRuntimeComputed` and
  `PlatformAnalytics.costByRuntime`, both required, mirroring
  `costByModelComputed` and `costByModel` (`GET /api/analytics`): the
  window's costed turns grouped by `turns.runtime_name`, spend descending,
  over the same window, cost source and filters as `costByModel`. Turns
  whose runtime was never recorded are kept in one entry with a null
  `runtimeName` ("not recorded"), so the entries sum to `costTotalUsd`. A
  required property added to a platform-to-client definition grades MINOR
  (row 3).
- Added: `PlatformAnalyticsRuntimeCost` (`runtimeName`, `string` or
  `null` with `TurnFacts.runtimeName`'s pattern, and `totalUsd`), the
  per-runtime row of `costByRuntime`. A definition added grades MINOR
  (row 32).
- No MCP tool changed: no tool lists a session's turns or reads the
  platform analytics (decision 17), and `tools.golden.json` is unchanged.

### manifest.json

- `openEnums` gains `SessionTurn/properties/status`.

### controlplane/testdata/routes.golden

- Added `GET /api/sessions/{sessionID}/turns`. A route added grades MINOR
  (row 41).

## [1.42.0]

### sandbox-ws/v1/events.schema.json

- Added (technical plan §6.1, Step 211): optional
  `ExecutionComplete.promptMessageId`, a plain string: the `messageId` of
  the `prompt` command whose turn the event ends, as
  `PromptReceived.promptMessageId` names the prompt it answers. The
  event's own `messageId` is a fresh id the agent mints, so until now
  nothing in an agent's `execution_complete` named its turn; a reader
  joins this key to `turns.dispatched_message_id` (the web timeline's
  per-turn runtime and model line, the next part of Step 211). Both agent
  runtime adapters set it on the turn's own end (`subTaskId` absent or
  null) whatever the outcome, the `sandbox_stopping` interruption
  included, and never on a sub-task's; the schema cannot say "only when
  `subTaskId` is absent", so a sub-task frame carrying it still
  validates. A plain string rather than `["string", "null"]`: absence is
  its one spelling of no value, as for `interruption`, and the events
  file is graded under both directions, so null could never be added or
  removed later without a MAJOR change (rows 9 and 10). Version skew,
  both ways: a control plane built before this release decodes the frame
  through a generated `UnmarshalJSON` that checks only the required keys
  and then runs a plain `json.Unmarshal`, which drops a key the struct
  does not name, and it stores the frame's raw bytes, key included; this
  release's control plane decodes a frame from an older agent, which
  lacks the key, because the key is not required. The control plane
  stores and forwards the event as before and reads nothing new; its own
  synthetic end (`{turn_id, synthetic, reason}`) is not this event and
  does not change. A property added, not required, grades MINOR (row 2)
  under both of the events file's directions; the `execution_complete`
  union member changes only by that property (row 30, recursing into
  row 2).

## [1.41.0]

### rest/v1/dtos.schema.json

- Added (technical plan §45.3 and §3.5, Step 211): `Automation.runtime`, a
  required string with `Session.runtime`'s pattern
  `^[a-z0-9](-?[a-z0-9]){0,31}$`: the agent runtime every run of the
  automation launches its session on (`automations.agent_runtime`),
  resolved when the automation is created and stored, never resolved
  again at launch. Every `Automation` the platform serves carries it:
  `POST /api/automations` (inside `CreateAutomationResponse`),
  `GET /api/automations`, `GET /api/automations/{automationID}`,
  `POST /api/automations/{automationID}/pause` and `/resume`,
  `POST` and `DELETE /api/automations/{automationID}/webhook-token`
  (inside `RotateAutomationWebhookTokenResponse` for the `POST`),
  `PUT /api/automations/{automationID}/session-spend-cap`, and the new
  `PUT /api/automations/{automationID}/runtime`. An automation created
  before migration 000193 reads as `opencode`, the runtime its runs
  launched on. A required property added to a platform-to-client
  definition grades MINOR (COMPATIBILITY.md, row 3).
- Added: `CreateAutomationRequest.runtime`, an optional string with the
  same pattern (`POST /api/automations`). Absent means the deployment's
  default as it is at creation; naming the default is the same. Naming
  another runtime is an administrator's act: any other role (a
  maintainer, who may otherwise create automations) is refused with 403
  naming the runtime, before anything is written. An unknown runtime,
  one the deployment does not offer (pi while `NARVI_PI_DEFAULT_MODEL` is
  unset), or one that does not declare what every run needs or cannot run
  its own default model is refused with 422, writing nothing. An optional
  property added to a client-to-platform definition grades MINOR (row 2).
- Added: `AutomationRun.failureReason`, optional, `string` or `null`, an
  enum of `runtime_unknown`, `runtime_unconfigured`, `runtime_capability`
  and `runtime_model` (`GET /api/automations/{automationID}/invocations`):
  why a run failed before any session existed for it -- its automation's
  launch check refused the runtime -- recorded on
  `automation_runs.failure_reason` (migration 000194). Null or absent for
  every other run. An OPEN enum, listed in `manifest.json`'s `openEnums`,
  so later Steps add reasons as MINOR. An optional property added grades
  MINOR (row 2).
- Added: `UpdateAutomationRuntimeRequest` (`{"runtime": <name>}`, required,
  the same pattern), the body of the new route
  `PUT /api/automations/{automationID}/runtime`, which answers
  `Automation`: the runtime the automation's runs launch on from its next
  launch, a session already created keeping its own. Gated by
  `authz.ActionManageAutomations`, and naming a runtime other than the
  default is an administrator's act on top of it (403, before the runtime
  is resolved); 422 as for creation; audited as `automation_runtime.set`
  with the previous and the new runtime. A definition added grades MINOR
  (row 32).
- Added: `AgentRuntimesResponse` (`defaultRuntime`, and `runtimes`, the
  runtimes the caller may name, sorted), the body of the new route
  `GET /api/agent-runtimes`, readable by every signed-in role: an
  administrator is told every runtime the deployment offers, anyone else
  the default alone. The web's new-automation form reads it. A definition
  added grades MINOR (row 32).
- Changed (descriptions only): `CreateSessionRequest.runtime` now says an
  automation creates its sessions on its own runtime, and
  `AutomationRun`'s description no longer says a run carries no failure
  reason.
- No MCP tool changed: no tool reaches the automation routes, and
  `tools.golden.json` is unchanged.

### manifest.json

- `openEnums` gains `AutomationRun/properties/failureReason`.

### controlplane/testdata/routes.golden

- Added `GET /api/agent-runtimes` and
  `PUT /api/automations/{automationID}/runtime`. A route added grades
  MINOR (row 41).

## [1.40.0]

### rest/v1/dtos.schema.json

- Added (technical plan §45.3, Step 211): `CreateSessionRequest.runtime`
  and `CreateSessionToolRequest.runtime`, optional strings with
  `Session.runtime`'s pattern `^[a-z0-9](-?[a-z0-9]){0,31}$`: the agent
  runtime a session created by `POST /api/sessions` or MCP
  `narvi_create_session` runs on, resolved once and never changed. Absent
  means the deployment's default runtime, as before; naming the default
  is the same. Naming another runtime is an administrator's act: any
  other role is refused with 403 (an MCP tool error), before anything is
  written. An unknown runtime, one the deployment does not offer (pi
  while `NARVI_PI_DEFAULT_MODEL` is unset), or a request the runtime
  cannot serve (plan mode it does not declare; a `modelId` or
  `buildModelId` it cannot run) is refused with 422,
  writing nothing. The idempotency comparison counts `runtime`, so a
  retry naming another runtime is refused; a request without it compares
  as before. A pattern rather than an enum, so a runtime added or removed
  changes no schema. Optional properties added to client-to-platform
  definitions grade MINOR (COMPATIBILITY.md, row 2).
- Changed (description only): `Session.runtime` now says the runtime is
  the one the create named, else the deployment's default.
- Changed (description only, technical plan §45.3): the early refusals
  where a model enters an existing session or a workflow are named where
  a caller reads them. `CreateTurnRequest.modelId` (`POST
  /api/sessions/{sessionID}/turns`): the model the turn will run on (its
  own, or the model a workflow step names in its place) that the
  session's runtime cannot run, or a plan-mode turn on a runtime that
  does not declare plan mode, is refused with 422 and nothing is written. `SendPromptToolRequest` and
  `RequestPlanRevisionToolRequest` (MCP `narvi_send_prompt` and
  `narvi_request_plan_revision`, that route's twins): the same refusal, a
  tool error naming the runtime, nothing queued. `WorkflowStepDefinition`
  (`POST /api/workflow-definitions` and `PUT
  /api/workflow-definitions/{id}`): a step `modelId` that no runtime the
  deployment offers can run is refused with 400 naming the step.

## [1.39.0]

### rest/v1/dtos.schema.json

- Added (technical plan §45.3, Step 211): `Session.runtime`, a required
  string, pattern `^[a-z0-9](-?[a-z0-9]){0,31}$` (`TurnFacts.runtimeName`'s),
  the agent runtime the session runs on (`sessions.agent_runtime`),
  resolved once when the session is created and never changed. Every
  `Session` the platform serves carries it: `GET /api/sessions/{id}`,
  `GET /api/sessions`, `POST /api/sessions` and MCP
  `narvi_list_sessions`, `narvi_get_session` and `narvi_create_session`.
  A session created before migration 000190 reads as `opencode`, the
  runtime it ran on (migrations 000191 and 000192 backfill the column
  and make it NOT NULL). A pattern rather than an enum, so a runtime
  added or removed changes no schema. A required property added to a
  platform-to-client definition grades MINOR (COMPATIBILITY.md, row 3).

## [1.38.2]

### sandbox-ws/v1/events.schema.json

- Changed (descriptions only, annotation-only PATCH): `SubTaskStart.subAgentType`
  now names pi's sub-agent types (technical plan §45.3, Step 210): on pi
  it is `narvi_task`'s own `type`, one of the closed list `general` (the
  turn's own tools without `narvi_task`) or `explore` (`read`, `grep`,
  `find` and `ls`), either intersected with the turn's mode, and never a
  review sub-agent's name, so a pi sub-task corroborates no counter-review
  or fact-check. `SubTaskStart.subTaskId` now says that on pi it is the
  sub-agent's own session id.
- No field, type, enum value or requiredness changed. A description
  grades PATCH (row 35).

## [1.38.1]

### rest/v1/dtos.schema.json

- Changed (descriptions only, annotation-only PATCH): `TurnFacts.runtimeName`
  and `TurnFacts.runtimeVersion` now say they are also null for a turn
  dispatched before migration 000190, which added the columns they are
  read from (`turns.runtime_name`, `turns.runtime_version`, technical
  plan §45.3, §46.4), and for a turn dispatched by a control plane that
  predates that migration: an older replica during a rolling deploy, or
  the previous binary after a rollback that keeps the columns, neither of
  which writes them. A control plane carrying the migration records both
  in the write that dispatches a turn, from the session's runtime and the
  version its own binary pins (Step 210).
- No field, type, enum value or requiredness changed. A description
  grades PATCH (row 35).

## [1.38.0]

### session-config/v1/session-config.schema.json

- Added (technical plan §45.3, Step 210): `SessionConfig.agentRuntime`,
  an optional object, closed, `{name, defaultModel}`: `name` is required
  and the closed enum `["opencode", "pi"]`, the runtime the session runs
  on; `defaultModel` is an optional `"provider/model"` string, pattern
  `^[a-z][a-z0-9-]*/[A-Za-z0-9][A-Za-z0-9._:-]*$`, the model a turn naming
  none runs on, which an agent booting pi requires and checks against
  pi's generated catalogue. Absent means OpenCode, as every document an
  older control plane writes; an agent that predates the key ignores it
  and runs OpenCode, and one that does not know a name refuses to boot.
  No control plane sends it yet (Step 210's second pull request will). A
  property added, not required: MINOR (COMPATIBILITY.md, row 2).

### sandbox-ws/v1/events.schema.json

- Added (technical plan §45.3, Step 210): `Ready.runtimeName`, a
  string, pattern `^[a-z][a-z0-9-]{0,31}$` (the snapshot provenance's),
  not required: the name of the runtime the agent built its adapter for,
  `"opencode"` or `"pi"`, a fact of the agent and never echoed from
  `SESSION_CONFIG`. The control plane strips it before the generated
  decode and reads it on its own, leniently, as it reads
  `lifetimeRemainingSeconds`; a value outside the pattern reads as not
  reported. Absent on an agent built before this release, which runs
  OpenCode. A property added, not required: MINOR (COMPATIBILITY.md,
  row 2).

## [1.37.0]

### sandbox-ws/v1/events.schema.json

- Added (technical plan §35.5b, §45.3): `SnapshotReady.provenance.runtimeName`,
  `["string", "null"]`, pattern `^[a-z][a-z0-9-]{0,31}$`, not required:
  the name of the agent runtime the sandbox-agent spawned, as its adapter
  for that runtime names it (`"opencode"` on every agent until sessions
  move to pi). The control plane records it with the snapshot's
  provenance, keyed by the snapshot's id, and records a value that does
  not match the pattern as not reported. Absent on an agent built before
  this release, whose snapshot records no runtime name. A property
  added, not required: MINOR (COMPATIBILITY.md, row 2).
- Changed (description only): `SnapshotReady.provenance` names the
  runtime's name beside its version.

## [1.36.3]

### rest/v1/dtos.schema.json

- Changed (descriptions only, annotation-only PATCH): `SandboxSecret.name`
  and `CreateSandboxSecretRequest.name` now say that the `NARVI_`,
  `OPENCODE_` and `PI_` namespaces are reserved, `PI_` being new (pi, the
  agent runtime that replaces OpenCode, exports `PI_*` variables to the
  commands it runs, technical plan §45.3), and that a secret reaches the
  hooks and services a session spawns and the commands its agent runtime
  runs, never the runtime's own process on pi. The server refused
  `OPENCODE_*` names before this description said so.
- No field, type, enum value or requiredness changed. A description
  grades PATCH (row 35).

## [1.36.2]

### rest/v1/dtos.schema.json

- Changed (description only, annotation-only PATCH): `ModelCatalog`, the
  body of `GET /api/models`, no longer says its snapshot is refreshed by
  hand at every OpenCode bump. OpenCode's snapshot is kept by hand until
  its removal and serves this endpoint; pi's catalogue is generated from
  the pinned runtime's model data and checked in CI (technical plan
  §45.3), and serves no endpoint yet. The endpoint's body is unchanged,
  byte for byte.
- No field, type, enum value or requiredness changed. A description
  grades PATCH (row 35).

## [1.36.1]

### rest/v1/dtos.schema.json

- Changed (descriptions only, annotation-only PATCH): `riskLevel` on
  `ReviewReadoutVerdict`, `ReviewVerdictHistoryEntry` and
  `SessionOutcomeVerdict` is the verdict's risk, derived by the server:
  the risk the reviewer reported, raised to the highest severity among
  the pull request's open findings when the verdict was posted, never
  lowered (technical plan §26.2 as amended, §26.1). A verdict posted
  before open findings were counted carries the reported risk, which was
  then the same value.
- Changed (description only): `PostReviewVerdictRequest.riskLevel` is
  the reviewer's own risk, which the server keeps as the reported risk
  and derives the verdict's risk from.
- Changed (description only): `PostReviewVerdictResponse.syncedLabel`
  reflects the derived risk, so a verdict rated low with an open high
  finding syncs `review:high-risk`.
- No field, type, enum value or requiredness changed. A description
  grades PATCH (row 35).

## [1.36.0]

### rest/v1/dtos.schema.json

- Added (technical plan §46.2, §46.3, §46.9): `SkillContract`, a skill's
  contract, the file `SKILL.contract.json` beside its `SKILL.md`:
  `outputs` (output identifiers), `requires` and `forbids` (tool names),
  each an optional array, every string bound by a pattern and none free
  text. The skill linter reads it, refusing as well what these keywords
  cannot say (an item twice, a key twice, a tool both required and
  forbidden, a contract declaring nothing), and requires it of a skill
  linted under the strict profile. A new definition: MINOR
  (COMPATIBILITY.md, row 32), in this file because a schema file of its
  own would force a MAJOR bump (row 38).
- Changed (manifest.json): this surface's row gains `directionOverrides`,
  `{"SkillContract": "client-to-platform"}`. Repositories write a
  skill's contract and this system reads it, but its name does not end
  in `Request` (it is no request), so `by-suffix` alone would grade it
  platform-to-client and let a later pull request tighten it (a new
  required field, a narrower pattern) as MINOR. The override grades it,
  and every definition only it reaches, client-to-platform
  (COMPATIBILITY.md, "Direction vocabulary"). It names a definition new
  in this change, so no definition's grading moves.

## [1.35.0]

### rest/v1/dtos.schema.json

- Added (technical plan §46.3): `SkillLintFinding.suppressed`, optional,
  `{reason}`. A finding whose rule the repository's configuration
  disables, with its written reason, keeps its real severity and stays in
  the report, carrying that reason here; it never fails the run. Absent
  when the finding is not suppressed. The reason is free text, as a
  finding's message already is: the report is not telemetry. An optional
  property on a platform-to-client document: MINOR (COMPATIBILITY.md,
  row 2).

## [1.34.0]

### rest/v1/dtos.schema.json

- Added (technical plan §46.9): four documents about Agent Skills and
  the review bench, in this file because a schema file of their own
  would force a MAJOR bump (row 38) for a change that breaks nobody.
  None is produced, served or read yet; only contractstest uses the
  generated types. None names a consumer.
- `TurnFacts` (with `TurnFactsActivation` and `SkillRef`), §46.4,
  §46.5: the facts of one ended turn: the turn, its session and its
  primary repository; its purpose, a closed enum derived in this order,
  the first that applies (`review_attempt`, `workflow_step`,
  `automation`, `plan`, `answer`, `work`), and `reminder`, a required
  boolean, since a reminder takes the purpose of the turn it reminds;
  the runtime's name and the version pinned at dispatch, never one the
  sandbox reports; the model, a catalogue id, exported as `unlisted`
  when the catalogue does not list the requested id; the effort; the
  delivered skill set (each skill's name and git tree id) and the
  set's hash; each activation (a skill of the delivered set, never a
  path the agent read; its tree id; trigger `agent_selected` or
  `user_invoked`; ordinal; forbidden tool calls counted after it; cost
  from it to the turn's end); the tokens as `step_finish` reports them
  (`input`, `output` and `cached`, the cache reads), null when no step
  was recorded; the cost, null when no step was recorded or no step
  carried a price, never 0, null tokens telling the two apart; the
  count of skills active; the duration; and the end state
  (`completed`, `failed`, `cancelled`, the turn machine's terminal
  states). It carries no content: every string is an enum, an
  identifier bound by a pattern, a uuid carrying such a pattern (its
  format alone is not enough, since a validator need not assert one),
  or a hash. `contractstest`'s `TestTurnFactsCarryNoContent` walks the
  definition and refuses any other string, any keyword it does not
  understand and any `$ref` other than `#/$defs/<name>`, and judges each
  pattern from its parsed syntax: anchored at both ends, identifier
  characters only (letters, digits and `._:/@+-`), at most 256
  characters. Each property's description names the OTel attribute it
  maps to: the GenAI semantic conventions' name where one exists,
  `narvi.` otherwise. No routing field yet.
- `SkillLintReport` (with `SkillLintFinding`), §46.3: the skill
  linter's findings: rule id, severity (`error`, `warning`, `note`),
  path relative to the repository, line (nullable), message.
- `BenchReport` (with `BenchStamp` and `BenchCaseResult`), §46.6: the
  review bench's report, the file `narvi-eval recorded -write-baseline`
  writes under `evals/baselines/`, published in its existing format with
  no field added, changed or renamed. `internal/evalbench`'s tests
  validate the committed baseline and the one the bench writes from the
  committed seed set against it.
- Each `$defs` entry added grades MINOR (row 32).

### session-config/v1/session-config.schema.json

- Added: optional `skills`, an array of `{name, treeId}` (technical plan
  §46.2): the skills the session loads, read from the default branch of
  its primary repository at the commit recorded on the session. Absent or
  empty means no skill. A name appears at most once, and a review session
  carries none; the control plane holds both, not the schema. No control
  plane writes it and no agent reads it yet. A property added, not
  required, grades MINOR (row 2).

## [1.33.0]

### rest/v1/dtos.schema.json

- Added: `WorkflowStepDefinition.requiresOutcome`, an optional boolean
  (technical plan §36.2): whether the step mandates an outcome report
  through the step-outcome tool before its turn ends. When true, the
  step's dispatched prompt carries the tool's instructions, and a turn
  that completes without the report is failed, after at most one
  follow-up turn asking for the report alone, the step finishing failed
  with outcome `blocked`. Absent means false; responses always carry it;
  a built-in step never sets it. Not listed as required, so a client
  that never sends it keeps working, and its PUT resets it to false as
  the full desired state, like every other optional step field.
- One optional property added to a def used in both directions grades
  MINOR (row 2).

## [1.32.1]

### rest/v1/dtos.schema.json

- Changed (description only, annotation-only PATCH):
  `TurnPlatformSwitchOffRequest` no longer names `outbound_github` as a
  switch an administrator cannot change at runtime: every bot call now
  reads GitHub outbound's runtime off (technical plan §40.2's amendment),
  so it is turned off and cleared like the others. No field, type, enum
  value or requiredness changed. A description grades PATCH (row 35).

## [1.32.0]

### rest/v1/dtos.schema.json

- Added: `PlatformSwitches`, the body of `GET /api/platform-switches` and
  of a successful `POST /api/platform-switches/{switch}/off` or
  `POST /api/platform-switches/{switch}/clear` (technical plan §40.2's
  amendment): every platform switch, with its environment value
  (`configured`), whether an administrator turned it off at runtime
  (`turnedOff`, with `turnedOffAt`, `turnedOffByUserId`,
  `turnedOffByDisplayName` and `reason`, null when not turned off), the
  switch whose off implies it (`impliedOffBy`: `outbound_github` for
  `ingress_github`), and the answer every gate acts on (`effective`). A
  switch can be turned off at runtime and never on beyond its
  configuration.
- Added: `PlatformSwitch`, one entry of `PlatformSwitches.switches`.
  `name` and `impliedOffBy` are open enums of the seven switches
  (`ingress_slack`, `ingress_linear`, `ingress_github`, `outbound_github`,
  `mcp`, `mcp_cimd`, `mcp_dcr`), listed in `manifest.json`'s `openEnums`
  so a later switch is a MINOR change.
- Added: `TurnPlatformSwitchOffRequest`, the off's body: a `reason` of 1
  to 500 characters after trimming.
- Three `$defs` entries added, referenced by no existing schema, grade MINOR
  (row 32); the two `openEnums` entries relax only later additions.

### controlplane/testdata/routes.golden

- Added: `GET /api/platform-switches` (every signed-in role),
  `POST /api/platform-switches/{switch}/off` and
  `POST /api/platform-switches/{switch}/clear` (admin only, cookie
  sessions only, refused `403` with an agent-held credential; `404` for an
  unknown switch; `409` for a second off, a clear of a switch not off, and
  `outbound_github`, which cannot be changed at runtime yet). Three routes
  added grade MINOR (row 41).

## [1.31.0]

### sandbox-ws/v1/events.schema.json

- Added: optional boolean `Ready.capabilities.controlPlanePush`: the agent
  pushes a repo through the control plane's push endpoint when a `push`
  command sets `viaControlPlane`, authenticating with its sandbox
  credential, and asks scm-credentials only for a read-only credential
  scoped to one repository (technical plan §30.4). The control plane
  records it against the gen, and keeps it for the gen once recorded: a
  later `ready` of the same gen that does not advertise it does not clear
  it. Absent means the agent predates it and pushes to the repository's
  own remote. A property added, not required, grades MINOR (row 2) under
  both of the events file's directions; the `ready` union member changes
  only by that property (row 30, recursing into row 2).

### sandbox-ws/v1/commands.schema.json

- Added: optional boolean `Push.viaControlPlane`: the agent pushes each
  repo to the control plane's push endpoint for that repo,
  `/sessions/{sessionId}/git/{name}`, rather than to the repo's own
  remote. The control plane sets it only for a gen whose `ready`
  advertised `capabilities.controlPlanePush`; the agent then refuses a
  repo naming a remote other than null. An agent that predates it ignores
  the key (the generated decoder ignores unknown keys) and pushes to the
  remote as before; it is never sent one. A property added, not required,
  grades MINOR (row 2); the `push` union member changes only by that
  property (row 30, recursing into row 2).

### controlplane/testdata/routes.golden

- Added: `GET /sessions/{sessionID}/git/{repoName}/info/refs` and
  `POST /sessions/{sessionID}/git/{repoName}/git-receive-pack`, git's
  smart-HTTP receive-pack service for the session's repo `repoName`,
  outside `/api` and authenticated by the sandbox credential (HTTP Basic:
  the gen as the username, the sandbox bearer as the password; `401` with
  a `WWW-Authenticate: Basic` challenge when it is missing). The endpoint
  accepts an update of exactly `refs/heads/<branch>` of a live repository,
  never a deletion, only while the delivery the control plane started is
  open, and authenticates to the code host with the session creator's
  credential, which never leaves the control plane. `403` for upload-pack,
  a review session, a shadow session, a request outside the delivery, or a
  command the endpoint refuses; `404`, `410`, `403` and `401` for the same
  sandbox fences as `scm-credentials`. Two routes added grade MINOR
  (row 41).

## [1.30.2]

### rest/v1/dtos.schema.json

- Changed (descriptions only, annotation-only PATCH):
  `CreateTurnRequest` no longer says every new turn continues the
  session's conversation. It does on a live or restored sandbox; a
  sandbox spawned fresh in place of a lost one holds no such conversation
  (technical plan §35.5), so its first prompt names none and opens with a
  recap of the session's earlier turns instead. No field, type, enum
  value or requiredness changed. A description grades PATCH (row 35).

## [1.30.1]

### rest/v1/dtos.schema.json

- Changed (descriptions only, annotation-only PATCH): `WSTokenResponse`
  says a ws-token is short-lived, `expiresAt` stating when, and is minted
  right before each connection (technical plan §6.2, amended); it no
  longer states a 24h TTL. The lifetime itself is now 2 minutes: the
  token's only use is its connection's `subscribe` frame. A client that
  mints right before it dials, as the web client does, sees no
  difference; one that kept a token for later connections mints again.
  No field, type, enum value or requiredness changed. A description
  grades PATCH (row 35).

### client-ws/v1/protocol.schema.json

- Changed (descriptions only, annotation-only PATCH): the protocol
  description says 4001 may also close an open socket after `subscribed`
  -- the server re-checks the subscriber's access at subscribe and
  periodically (technical plan §6.2, §13.3) -- and that a client then
  mints a token again and reconnects, as for 4001 at the handshake. No
  close code is added: a check that cannot be made closes with the
  standard 1011. No field, type, enum value or requiredness changed. A
  description grades PATCH (row 35).

## [1.30.0]

### sandbox-ws/v1/events.schema.json

- Added: optional `ExecutionComplete.interruption`, an enum with one
  value, `sandbox_stopping` (technical plan §35.4): the turn did not end
  on its own account but because the sandbox running it is stopping --
  the agent's process was told to stop while the turn ran. An agent sets
  it only on the turn's own end (`subTaskId` absent or null), never on a
  sub-task's, and only when the outcome is not `completed`; `reason` and
  `diagnostic` stay the runtime's own. It says what the agent saw, never
  why the sandbox stopped: whether that was the sandbox's lifetime
  deadline is the control plane's call, from the deadline it persisted
  (§35.2). Absent: the turn ended on its own account, as every end did
  before. Nothing sets it yet, and nothing acts on it yet. A control
  plane built before this release ignores the key. This release's control
  plane decodes an `execution_complete` without the key and reads the key
  on its own, leniently, any non-empty string counting as an
  interruption, so no value it holds can cost the frame. A property
  added, not required, grades MINOR (row 2) under both of the events
  file's directions; the `execution_complete` union member changes only
  by that property (row 30, recursing into row 2).
- Added: `sandbox-ws/v1/events.schema.json#/$defs/ExecutionComplete/properties/interruption`
  to `manifest.json`'s `openEnums`, so a later value grades MINOR: a
  reader MUST read a value it does not recognise as an interruption,
  never refuse the frame over it. The entry is not itself a graded
  finding; read from the merge base, it applies from the next release.

## [1.29.0]

### sandbox-ws/v1/events.schema.json

- Added: optional string `Warning.scope`: what the warning is about, for a
  reader that groups warnings (technical plan §35.5). `continuity` marks a
  warning that tells a reader the agent's working context was lost or
  rewound; every other warning carries none. A plain string, not an enum,
  so a later value is no contract change; a reader treats a value it does
  not know as absent. Nothing writes or reads it yet: the control plane
  will set it on the continuity notices it stores itself. The generated
  decoders ignore a key they do not know, so a reader built before this
  release reads such a warning as it did, without the scope. A property
  added, not required, grades MINOR (row 2); the `warning` union member
  changes only by that property (row 30, recursing into row 2).

## [1.28.0]

### session-config/v1/session-config.schema.json

- Added: optional boolean `skipRepoHooks`, default `false` (technical plan
  §6.4, §27.1, §30.4): true when the sandbox boots without the
  repository's hooks -- a pull request's review session whose head is not
  known to be a branch of its base repository, so code the pull request
  brings never runs at boot. The sandbox-agent then runs, in every boot
  mode, none of `setup.sh`, `sync.sh` and `start.sh`, and starts none of
  the services `.narvi/services.yml` declares, for every repo. The control
  plane decides it from the session's pull request claim each time it
  assembles the document for a spawn or a restore. Absent or false is the
  previous behavior, the hooks run; an older control plane never writes
  it. An agent that predates it ignores the key and runs the hooks, so the
  control plane sends no turn of a session whose document sets it to a gen
  whose `ready` did not advertise `capabilities.skipRepoHooks`. A property
  added, not required, grades MINOR (row 2).

### sandbox-ws/v1/events.schema.json

- Added: optional boolean `Ready.capabilities.skipRepoHooks`: the agent
  honours SESSION_CONFIG's `skipRepoHooks` in every boot mode. Absent
  means it predates the key. A property added, not required, grades MINOR
  (row 2); the `ready` union member changes only by that property (row 30,
  recursing into row 2).

## [1.27.0]

### rest/v1/dtos.schema.json

- Added: `UpdateSessionSpendCapRequest` (`capUsd`, a number or null,
  required; `additionalProperties: false`), the body of the two session
  spend cap routes below (technical plan §40.1): the cap in USD, or null
  to clear it -- the only spelling of "no cap". `capUsd` is required, so
  an empty body never clears a cap. The rules a cap must meet are the
  handler's, stated in the `description` and answered `400`, as for
  `UpdateReviewCostBudgetRequest`: above zero, at most two decimal places
  counted on the number as written (a literal whose further digits a
  float would round away is refused too), at most 99999999.99; the
  database's CHECK constraint backs the first. No `minimum` in the schema.
  A new `$def` grades MINOR (row 32).
- Added: required `RepoSettings.sessionSpendCapUsd` (a number or null):
  the session spend cap of every session that names the repository, null
  for none. A session whose recorded spend is at or past its cap takes no
  new turn, whoever asks; a session naming several repositories takes the
  strictest of their caps, and a session an automation created takes the
  automation's cap instead when it sets one. A change to this cap
  re-admits a refused session only when it is the cap the session is held
  to and the cap that then applies is above what the session has spent.
  Answered by every route that answers `RepoSettings`. Platform-to-client only: no `*Request` root reaches this
  def. A required property added grades MINOR on the platform-to-client
  side (row 3).
- Added: required `Automation.sessionSpendCapUsd` (a number or null): the
  cap of every session the automation creates, which takes precedence
  over the caps of the session's repositories, above or below them; null
  for none, when the strictest of the session's repositories' caps applies
  instead -- so clearing it re-admits a refused session only when no
  repository cap at or below the session's spend applies. Written only by
  the route below, never by
  `CreateAutomationRequest`, which a maintainer may send. Platform-to-client
  only. A required property added grades MINOR on the platform-to-client
  side (row 3).
- Changed: `SessionActivity.lastRun`'s `description` also leaves aside a
  queued turn ended before its dispatch because the session guard refuses
  the session new turns, as it does once the session has spent its cap
  (§40.1) -- such a turn never ran, so it is no run of the session's, as
  the queued review whose pull request moved already is not. A
  `description` change grades PATCH (row 35).
- Unchanged: no existing property, no enum.

### controlplane/testdata/routes.golden

- Added: `PUT /api/repos/{owner}/{repo}/session-spend-cap` (answers
  `RepoSettings`) and `PUT /api/automations/{automationID}/session-spend-cap`
  (answers `Automation`), each taking `UpdateSessionSpendCapRequest`. Both
  are admin only (`authz.ActionSetSessionSpendCap`, §13.3) -- the
  automation route stricter than the automation's other writes, which a
  maintainer may make -- and each write commits with its
  `session_spend_cap.set` audit row, naming the cap it replaced and the
  cap it set. `400` for a cap that is not above zero, is written with more
  than two decimal places or is above 99999999.99, or a body without
  `capUsd`; `404` for a repository this deployment does not know or an
  automation that does not exist. A write re-admits a session the cap
  refused only when it changes the cap the session is held to and the cap
  that then applies is above what the session has spent. Two routes added
  grade MINOR (row 41).

## [1.26.0]

### rest/v1/dtos.schema.json

- Added: `AutonomyFreeze` (`frozen`, and `frozenAt`, `frozenByUserId`,
  `frozenByDisplayName`, `reason`, each null when autonomy is not
  frozen; every field required, `additionalProperties: false`), the body
  of the three autonomy routes below and of
  `ListDecisionInboxResponse.autonomyFreeze`: whether autonomy is frozen
  platform-wide, and since when, by whom and why (technical plan §40.2).
  While frozen no automatic action starts; once the freeze is lifted each
  held action starts again, but for the three bounds §40.2 names (a
  scheduled automation run held past its ten-minute catch-up window waits
  for its next occurrence, a sentinel fix's automatic merge is not
  retried, and a pull request auto-approved more than seven days ago is
  left to a person's Merge click).
  Who set it is null when that is not on record: the user no longer
  exists, or the freeze was written by hand, as an earlier release's
  runbook did. A new `$def` grades MINOR (row 32).
- Added: `FreezeAutonomyRequest` (`reason`, required, `minLength` 1), the
  freeze route's request body. The reason is trimmed, must be 1 to 500
  characters and must hold no NUL character; as for
  `RevokeRepoEntitlementRequest`, the 500-character cap is the handler's
  (a 400) and the table's (a CHECK), stated in the `description`. A new
  `$def` grades MINOR (row 32).
- Added: `DecisionInboxHeldWorkflowAdvance` (`workflowRunId`, `sessionId`,
  `sessionTitle`, nullable, `workflowName`, `heldAt`; every field
  required, `additionalProperties: false`): one workflow run whose
  automatic advance the freeze holds (§40.2, §25.9). A new `$def` grades
  MINOR (row 32).
- Added: required `ListDecisionInboxResponse.autonomyFreeze`
  (`AutonomyFreeze`), required boolean
  `ListDecisionInboxResponse.autonomyFreezeUnread` -- true when the
  freeze could not be read for the load, so a client never renders a
  failed read as "not frozen" -- and required
  `ListDecisionInboxResponse.heldWorkflowAdvances`, an array of
  `DecisionInboxHeldWorkflowAdvance`: the held advances on sessions the
  caller may decide workflow steps on, oldest first, at most 100 -- and
  required integer `ListDecisionInboxResponse.heldWorkflowAdvancesTotal`,
  how many there are, so a list the bound cut says so. Every role reads
  the same freeze. Platform-to-client only: no `*Request` root
  reaches this def. Each required property added grades MINOR on the
  platform-to-client side (row 3).
- Added: required boolean `DecisionInboxItem.heldByFreeze`: true on a
  `ready_to_merge` row whose repository has auto-merge armed while
  autonomy is frozen -- the merge the worker would make is held; a
  person's Merge click still works. False on every other row.
  Platform-to-client only, reached only through
  `ListDecisionInboxResponse.items`. A required property added grades
  MINOR on the platform-to-client side (row 3).
- Unchanged: no existing property, no enum.

### controlplane/testdata/routes.golden

- Added: `GET /api/autonomy`, `POST /api/autonomy/freeze` and
  `POST /api/autonomy/unfreeze` -- every signed-in role reads the freeze
  (`authz.ActionViewSessions`); an administrator freezes autonomy with a
  reason and lifts the freeze (`authz.ActionManageAutonomyFreeze`, admin
  only, §13.3), each change audited as `autonomy.frozen` or
  `autonomy.unfrozen` in its own transaction. All three answer
  `AutonomyFreeze`. Freeze answers `400` for a blank or over-long reason,
  or one holding a NUL character, and `409` "autonomy is already frozen",
  keeping the first freeze; unfreeze takes no body and answers `409`
  "autonomy is not frozen". Three routes added grade MINOR (row 41).

## [1.25.0]

### sandbox-ws/v1/events.schema.json

- Added: optional integer `Ready.lifetimeRemainingSeconds`: the whole
  seconds, counted when the `ready` was written, that the sandbox's
  provider will still let it run, as the provider stated it to the sandbox
  (technical plan §35.2). Absent when the provider stated nothing, which
  is every sandbox today. The control plane keeps the earlier of now plus
  this and its own estimate, so a report only ever brings the deadline
  earlier. Deliberately no `minimum`, so a negative value still
  validates; a reader clamps it. The control plane reads the key itself,
  leniently, and decodes the rest of the frame without it
  (`internal/app/sessionactor/lifetimereport.go`, `framekey.go`), so no
  value of it costs a `ready` its `promptReceipt` or `maxFrameBytes`. A
  property added, not required, grades MINOR (row 2); the `ready` union
  member changes only by that property (row 30, recursing into row 2).
- Added: optional integer `Heartbeat.lifetimeRemainingSeconds`, the same
  value, on every `heartbeat`. Graded as the `ready` one: MINOR (rows 2
  and 30).
- Added: optional object `SnapshotReady.provenance`, `{agentProtocol,
  runtimeVersion}`: what the snapshotted sandbox holds, as its own
  sandbox-agent reports it (technical plan §35.5b) -- the `contracts`
  VERSION its binary was compiled with, and the agent runtime version it
  discovered, or null when it discovered none. Never a version the control
  plane supplied. Absent on an agent that predates it, which reads as
  provenance unknown. Neither member is required, and neither carries a
  `pattern`. The control plane decodes `snapshot_ready` without the key
  (`internal/app/sessionactor/framekey.go`), so no value of it costs the
  snapshot. A property added, not required, grades MINOR (row 2; an added property
  is not recursed into); the `snapshot_ready` union member changes only by
  that property (row 30, recursing into row 2).

## [1.24.0]

### session-config/v1/session-config.schema.json

- Added: optional `repos[].ref`, a nullable string matching
  `^refs/pull/[1-9][0-9]*/head$`: the pull request's head ref in its base
  repository (technical plan §21.1, §30.4). The control plane sets it on a
  pull request's review session, when the repo's `url` names that base
  repository, each time it assembles the document; it is never stored.
  When set, the sandbox clones `url` and checks out the ref's tip,
  detached, and `branch` is never checked out. An agent that predates it
  ignores the key and clones as before; an older control plane never
  writes it. A property added, not required, grades MINOR (row 2).

### sandbox-ws/v1/commands.schema.json

- Added: `Checkout`, the new `checkout` command, appended to the root
  `oneOf`: for each repo it names (`name`, `ref`, and `sha`, a full SHA-1
  name of 40 lowercase hex characters; SHA-256 repositories are not
  supported, since the agent's own git-dir is SHA-1), the agent fetches
  the pull request's ref from the base repository, checks out `sha`
  detached and forced, removes untracked files and keeps ignored ones, and
  answers with one `checkout_result`. The control plane sends it only to a
  gen whose `ready` advertised `capabilities.reviewCheckout`; nothing sends
  it in this release. A new `$defs` entry grades MINOR (row 32), and a
  discriminated variant added under shape A grades MINOR (row 28);
  `checkout` was never assigned in an earlier release, so row 46 does not
  apply.

### sandbox-ws/v1/events.schema.json

- Added: optional boolean `Ready.capabilities.reviewCheckout`: the agent
  runs the `checkout` command. Absent means it does not, and skips the
  command as an unknown one. A property added, not required, grades MINOR
  (row 2); the `ready` union member changes only by that property (row 30,
  recursing into row 2).
- Added: `CheckoutResult`, the new `checkout_result` event, appended to the
  root `oneOf`: `commandMessageId` names the command it answers, and each
  repo entry carries its `outcome` (`checked_out`, `sha_absent`,
  `fetch_failed`, `busy` or `failed`), the `headSha` the worktree holds
  after a checkout, the `refSha` the ref's tip was fetched at, and an
  `error`. `messageId` is deterministic,
  `checkout_result:{commandMessageId}`, so every copy of one command's
  result is stored once, by whichever control-plane binary stores it. Not
  critical: it carries no `ackId`, and the six critical types are
  unchanged. A new `$defs` entry grades MINOR (row 32), and a
  discriminated variant added under shape A grades MINOR (row 28);
  `checkout_result` was never assigned in an earlier release, so row 46
  does not apply.
- Added: `sandbox-ws/v1/events.schema.json#/$defs/CheckoutResult/properties/repos/items/properties/outcome`
  to `manifest.json`'s `openEnums`, so a later outcome grades MINOR: a
  reader MUST treat an outcome it does not recognise as `failed`. The
  entry is not itself a graded finding; read from the merge base, it
  applies from the next release.

## [1.23.0]

### rest/v1/dtos.schema.json

- Added: optional `SessionActivity.reviewRetriggerDropped`, nullable (an
  object, closed, of the required `headSha`, `droppedAt` and `reason`):
  the automatic re-review of the session's pull request gave up
  (technical plan §24.9). An automatic review attempt that waited behind
  another turn checks, as it is dispatched, that the head, base and
  ancestor chain it was built for are still the pull request's; one whose
  pull request moved does not run, and the re-review asks again for the
  newest head. When its attempts meet a moved context more times in a row
  than the deployment allows, it gives up: nothing is scheduled, so the
  session can read `finished`, and this property says the automatic
  re-review stopped rather than was never owed -- `headSha` the head it
  gave up on, `droppedAt` when, `reason` why. The next push to the pull
  request clears it. Absent otherwise, so a plain read of every other
  session is unchanged byte for byte. A property added, not required,
  grades MINOR (row 2). `narvi_get_session_status` and
  `narvi_wait_for_session` publish it in their output schema, bundled
  from this `$def` (`internal/adapters/inbound/mcp/testdata/
  tools.golden.json`).
- Added: `rest/v1/dtos.schema.json#/$defs/SessionActivity/properties/reviewRetriggerDropped/properties/reason`
  to `manifest.json`'s `openEnums`, with one value, `context_moved_bound`,
  so a later reason grades MINOR: a consumer MUST tolerate a `reason` it
  does not recognise. The entry is not itself a graded finding.
- Changed (description only, annotation-only PATCH):
  `SessionActivity.lastRun` says it leaves aside a turn that ended without
  ever running, for a reason of its own -- a queued automatic review whose
  pull request moved before it started -- which is no run of the
  session's; `SessionOutcome.lastRun`, its turn, follows. No field, type,
  enum value or requiredness changed. A description grades PATCH (row
  35).
- Unchanged: no route, and `SessionOutcome`, whose `activity` is read from
  the same snapshot, does not carry the drop.

## [1.22.0]

### sandbox-ws/v1/events.schema.json

- Added: optional `parentCallId` on `SubTaskStart`, a string: the `callId`
  of the main-lane `tool_call` whose invocation spawned the sub-task
  (technical plan §6.1, §7.1). `parentMessageId` names a message, which may
  hold several tool calls, and the runtime adapter emits a sub-task's
  `sub_task_start` before its `tool_call` when the call's first running
  update already names the sub-task, after it otherwise, and two parallel
  `task` calls in one message can both precede either sub-task; nothing on
  the wire named the call. The web timeline pairs a sub-task with its call
  by this property, whichever arrives first. The OpenCode adapter sets it
  on the task-tool path; it is absent on the legacy subtask-part path,
  which has no tool call to name, and on any agent built before it, for
  which the timeline falls back to a `task` call of `parentMessageId`'s
  message. A property added, not required, grades MINOR (row 2); the union
  member changes only by that property (row 30, recursing into row 2).

## [1.21.1]

### rest/v1/dtos.schema.json

- Changed (descriptions only, annotation-only PATCH):
  `GetSessionTranscriptToolRequest.limit` now says it is the most events a
  page holds, not how many it holds: a page of the events route also stops
  at its 2 MiB byte budget (technical plan §6.3), so it can hold fewer and
  still not be the last, and a reader goes on while `nextCursor` is set.
  The request's own description says "at most 100 events per page" for
  the default. No field, type, enum value or requiredness changed. A
  description grades PATCH (row 35).

## [1.21.0]

### sandbox-ws/v1/events.schema.json

- Added: optional `cut` on `Token`, `ToolCall` and `ToolResult` (an
  object, closed, of the required integers `kept`, minimum 0, and
  `total`, minimum 1): set only on a frame the sandbox-agent cut to fit
  what the control plane's connection reads (technical plan §6.1), absent
  on a whole frame. The cut shortens one string at a UTF-8 boundary -- a
  `token`'s `text`, the longest string in a `tool_call`'s `input` or a
  `tool_result`'s `output` -- and ends it with a line of its own,
  `[text cut at <kept> of <total> bytes on its way from the sandbox]`;
  `kept` is the bytes of that string kept and `total` its whole length,
  in UTF-8 bytes of the unescaped string. Readers learn a cut only from
  this property, never from the text, and a cut frame yields to the stored
  whole text it was taken from and to a cut of that text keeping more.
  Nothing produces it yet: this release adds the readers, before the
  writer. A control plane that does not know it stores the raw payload,
  so the property survives, and shows the marker in the text. A property
  added, not required, grades MINOR (row 2), three times; each union
  member changes only by that property (row 30, recursing into row 2).

### rest/v1/dtos.schema.json

- Added: `Plan.cut`, required and nullable (an inline object of the
  required integers `kept` and `total`): the cut a plan's text carries
  when it is a frame the sandbox-agent cut, read from the frames `content`
  is read from (`plan.FinalText`'s cut report), never from the text; both
  -1 when the frame carried a cut the server could not read. Null for a
  whole plan, and for one whose `content` comes from its approval
  snapshot. A plan with a cut cannot be approved: the approve route
  answers `409` with the reason, and clients show it in place of Approve.
  A required property added grades MINOR producer-to-client (row 3);
  `Plan` is reachable from no request.
- Added: `DecisionInboxItem.planCutKept` and `planCutTotal`, each a
  required, nullable integer, flattened like `provenanceKind`: set on an
  awaiting plan whose text is cut, from the plan's own turn window, the
  read the approval itself makes; null otherwise. Row 3, twice, MINOR.
- Added: `SessionOutcome.lastRun.summary.cut`, required and nullable (the
  same inline object): set when the run's last text part is a cut frame.
  Row 3, MINOR.
- Changed: `SessionOutcome.lastRun.summary.text`'s description says the
  part is read at its newest frame that yields to no other. A description
  grades PATCH (row 35).
- Unchanged: no route; a cut plan's refused approval is a `409` with the
  existing `{"error": ...}` body, which this bundle does not grade.

## [1.20.0]

### sandbox-ws/v1/events.schema.json

- Added: optional `Ready.capabilities.maxFrameBytes` (integer, `minimum`
  1): the largest message, in bytes, this agent reads. An agent built from
  this release states it on every `ready`, with or without
  `promptReceipt`: its read limit, `MaxPromptFrameBytes`, 33554432. The
  control plane records it against the gen, the latest `ready` deciding,
  and holds every prompt frame to that gen to it, and never past its own
  `MaxPromptFrameBytes` (technical plan §3.3, §6.1). Absent, the gen is
  held to `MaxPromptFrameBytes` when the `ready` advertises
  `promptReceipt`, and otherwise to the WebSocket library's default read
  limit, 32768 bytes: a prompt over its gen's bound fails its turn at
  dispatch, naming both sizes, instead of being written to an agent that
  would lose it. A control plane that predates the property ignores it and
  still measures against `MaxPromptFrameBytes`, which an agent that states
  it reads. A property added, not required, grades MINOR (row 2), under the
  existing `capabilities` object; the `ready` union member changes only by
  that property (row 30, recursing into row 2).
- Unchanged: every other event, and the six critical types.

## [1.19.0]

### rest/v1/dtos.schema.json

- Added: `RepoEntitlement` (`repoFullName`, `revoked`, and `revokedAt`,
  `revokedByUserId`, `revokedByDisplayName`, `reason`, each null when the
  repository is not revoked; every field required,
  `additionalProperties: false`), the body of the three entitlement routes
  below: whether an administrator revoked a repository's eligibility for
  new sessions (technical plan §31.4, "Un-entitlement"), and when, by whom
  and why. A new `$def` grades MINOR (row 32).
- Added: `RevokeRepoEntitlementRequest` (`reason`, required, `minLength`
  1), the revoke route's request body. The reason is trimmed, must be 1
  to 500 characters and must hold no NUL character; `maxLength` is not a
  keyword this bundle's compatibility checker grades, so the
  500-character cap is the handler's (a 400) and the table's (a CHECK),
  stated in the `description`. A new `$def` grades MINOR (row 32).
- Unchanged: no existing `$def`, no enum.

### controlplane/testdata/routes.golden

- Added: `GET /api/repos/{owner}/{repo}/entitlement`,
  `POST /api/repos/{owner}/{repo}/entitlement/revoke` and
  `POST /api/repos/{owner}/{repo}/entitlement/restore` -- an
  administrator reads a repository's entitlement, revokes its eligibility
  for new sessions with a reason, and restores it (technical plan §31.4).
  All three answer `RepoEntitlement`; `403` unless
  `authz.ActionManageRepoEntitlement` admits the caller (admin only,
  §13.3), `404` for a repository the deployment does not know. Revoke
  answers `400` for a blank or over-long reason, or one holding a NUL
  character, and `409` when the repository is already revoked, keeping
  the first revocation; restore takes no body and answers `409` when the
  repository is not revoked.
  While revoked, session creation on every surface answers the refusal
  `repository entitlement revoked by an administrator: <repo>` (`403` over
  REST, a tool error over MCP), distinct from the `repository not entitled`
  refusal of an unknown repository. Three routes added grade MINOR
  (row 41).

## [1.18.0]

### sandbox-ws/v1/commands.schema.json

- Added: optional `Prompt.receiptRequested` (boolean, no `default`).
  True asks the agent to answer the prompt, and every later copy of it,
  with a `prompt_received` event and never to run a copy twice (technical
  plan §3.3, prompt receipts). The control plane sets it only on a prompt
  to a gen whose `ready` advertised `capabilities.promptReceipt`, so an
  older agent is never sent it, and a prompt to such an agent is
  byte-identical to before. An agent that ignores unknown keys runs the
  prompt once and sends no receipt. A property added, not required,
  grades MINOR (row 2).

### sandbox-ws/v1/events.schema.json

- Added: optional `Ready.capabilities` (object, closed), with one optional
  boolean, `promptReceipt`: what this gen's agent supports beyond the base
  protocol, sent on every `ready`. Absent means no capability; the control
  plane never infers one from `agentVersion`. A property added, not
  required, grades MINOR (row 2); the `ready` union member changes only by
  that property (row 30, recursing into row 2).
- Added: `PromptReceived`, the new `prompt_received` event, appended to the
  root `oneOf`: `promptMessageId` names the prompt it answers, `duplicate`
  says the agent had already received it and did not run it again, and
  `messageId` is deterministic, `prompt_received:{promptMessageId}`, so
  every copy of one prompt's receipt is stored once, by whichever
  control-plane binary stores it. Not critical: it carries no `ackId`, and
  the six critical types are unchanged. A new `$defs` entry grades MINOR
  (row 32), and a discriminated variant added under shape A grades MINOR
  (row 28); `prompt_received` was never assigned in an earlier release, so
  row 46 does not apply.
- Changed: the root description says why `prompt_received` is not among
  the critical types. A description grades PATCH (row 35).

## [1.17.0]

### rest/v1/dtos.schema.json

- Added: `PostedFinding.source` (optional, string or null), the pass of the
  review that produced a posted finding: `primary` or `counter_review`
  (technical plan §26.6's amendment). Optional in the schema. A value
  that is present must be one of the two (a garbled one is refused with
  `400`), and `counter_review` is refused off the deep path. An absent one
  is accepted in one case only: from a turn whose own stored prompt
  predates the source instruction, on a payload that reports no
  `additionsFactCheck` (a field only the new prompt names); it is stored
  as "source not recorded", the state a finding last published before
  this change already has. That case exists because this body follows the
  review prompt, which is rendered once, when the turn is created, and
  re-sent as stored: a turn rendered before this change -- queued,
  running, or re-dispatched to a respawned sandbox while the control plane
  is deployed -- posts its findings without the field, and refusing them
  would refuse a request an older client's instructions shaped. From a
  turn whose prompt asked for the field, an absent one is refused with
  `400`, like a garbled one, so an addition its reviewer forgot to label is
  never published as an ordinary finding. Self-reported: the server
  records it as stated. A property added, not required, with every older
  client's body still accepted, grades MINOR (row 2).
- Added: `PostReviewVerdictRequest.additionsFactCheck` (optional, string or
  null: `done` or `skipped`) and `additionsFactCheckKilled` (optional,
  integer or null, minimum 0), the reviewer's report of the second, diff-only
  fact-check run over what the counter-review added, recorded apart from
  `factCheck`/`factCheckKilled`. Refused off the deep path; a kill count is
  refused unless the run is reported `done`. Two properties added, not
  required, grade MINOR (row 2).
- Added: `ReviewReadoutFinding.source` and `ReviewReadoutFinding.additionCheck`
  (required, string or null): the source the finding's latest publication
  reported, null when none was recorded (a finding last published before
  this change, or posted with no source by a turn rendered before it),
  and, for a `counter_review` finding, the server's
  resolution -- `checked`, `not_run`, `not_found` or `unconfirmed`. Every
  value but `checked` marks the finding unverified. Required properties
  added to a platform-produced shape grade MINOR (row 3).
- Added: `ReviewReadoutVerdict.additionsFactCheck`,
  `additionsFactCheckKilled` and `additionsCheck` (optional, nullable): the
  second run as the reviewer reported it, and the server's resolution of
  the counter-review additions the verdict published. `additionsCheck` is
  null when the verdict published none -- including when the second run
  removed every addition, whose report and kill count are still carried --
  so every value but `checked` means additions were published marked
  unverified. Properties added, not required, grade MINOR (row 2).
- Added: `ReviewAnalytics.findingOutcomesBySource` (required, array or
  null) and the `ReviewAnalyticsFindingSourceCount` `$def` (`source`,
  `status`, `count`): every finding in the window counted per source --
  `primary`, `counter_review`, `counter_review_unverified`, `not_recorded`
  -- and status, the breakdown precision per source is read from
  (technical plan §26.5); `not_recorded` counts every finding last
  published with no source recorded. A required property added to a
  platform-produced shape grades MINOR (row 3); a new `$def` grades MINOR
  (row 32).
- Added: `DecisionInboxItem.unverifiedAdditions` (optional, integer or
  null): the still-open counter-review additions on a pull request that
  the server could not count as checked, shown apart from `findings`, as
  the posted comment, the readout and the Code review view show them. Set
  whenever `findings` is. A property added, not required, grades MINOR
  (row 2).
- Changed (description only): `DecisionInboxItem.findings` now leaves out
  those unverified additions, so the inbox row agrees with the Code review
  view. It is a display count: the merge gate's own open-findings count
  (technical plan §26.5) is unchanged and still includes them. PATCH
  (row 35).
- Changed (description only): `ReviewAnalytics.findingOutcomes` now counts
  every finding except the counter-review additions the server could not
  count as checked, which are counted apart in `findingOutcomesBySource`;
  a computed result is empty only when every finding in the window is
  such an addition. PATCH (row 35).
- Unchanged: no route, no enum. Every new string is unconstrained, like
  `ReviewReadoutVerdict.counterReview`, so a later value is not a breaking
  change.

## [1.16.0]

### client-ws/v1/protocol.schema.json

- Added: `FetchHistoryResponse.sandbox` (required, an object or null): the
  session's sandbox as the control plane holds it when the reply is
  assembled, in `SubscribedPayload.state.sandbox`'s shape; null when the
  session has no sandbox yet. The control plane now stores and broadcasts a
  `sandbox_status` event (payload `{"sandbox": {"gen", "status"}}`) in the
  transaction of every change of the sandbox's status or generation, so the
  `fetch_history` that broadcast prompts brings an open page the status the
  server derives (technical plan §3.2, §6.2) without a resubscribe. A
  required property added to a platform-produced shape grades MINOR (row 3).
  A client that predates it ignores the property, and skips the event as a
  type it does not know; a stored event's payload is outside this policy
  (`SubscribedPayload.events` elements), and this one keeps its values under
  `sandbox`, never at the top level, so a reader of an agent event's
  top-level `gen` never takes it for one. Only the control plane writes
  one: a frame typed `sandbox_status` from the sandbox socket is dropped,
  never stored or broadcast, with the control plane's other own event
  types (`image_decision`, `shadow_egress_suppressed`); the sandbox-ws
  contract defines none of them, and its own types are stored as before.
  So is a sandbox frame without a type, or with a top-level `events`,
  `nextCursor` or `sandbox` key, none of which a sandbox-ws event has:
  broadcast raw, it would read like a `fetch_history` reply. A client takes
  a frame for that reply only when it has no `type`, which the reply never
  has (`additionalProperties: false`).
- Unchanged: `SubscribeRequest`, `SubscribedPayload`, `FetchHistoryRequest`.

### rest/v1/dtos.schema.json

- Added: `SessionActivity.escalation` (required, object or null: `id`, the
  escalated run's, and `since`), the workflow escalation still open under
  `awaiting.kind` `workflow_escalation`'s rule, reported whatever gate
  `awaiting` names first (technical plan §43.20): an escalation open beside
  a plan awaiting approval or a workflow step awaiting a decision is not in
  `awaiting`, and a client showing which workflow run a person should look
  at reads it here. A required property added to a platform-produced shape
  grades MINOR (row 3). The MCP status and wait tools' output schemas carry
  it (`internal/adapters/inbound/mcp/testdata/tools.golden.json`).
- Changed, description only: `EventsResponse` no longer claims to mirror
  `FetchHistoryResponse` exactly. It is that reply's `events` and
  `nextCursor`, read through the same query, and deliberately omits the
  `sandbox` row the WS reply now carries: that row is a WS concern, what
  keeps an open page's sandbox status current after a `sandbox_status`
  broadcast, and a REST caller reads the sandbox status from
  `GET /api/sessions/:id/status` (`SessionActivity.sandboxStatus`). The MCP
  transcript tool's output schema carries the new description. Its shape
  is unchanged.
- Unchanged: no route, no enum; no other `$def` changes.

## [1.15.0]

### rest/v1/dtos.schema.json

- Added: `ListDecisionInboxResponse.requiredChecksNotRead` (required
  boolean), true when the deployment's GitHub outbound is off: the inbox
  then reads no base branch's required checks (technical plan §21.2), so
  no pull request is shown as `ready_to_merge`. A configuration, stable
  across loads, never reported through `scmFetchFailed`; the Merge
  endpoint reads the requirements itself, with the acting person's own
  credential. A required property added to a platform-produced shape
  grades MINOR (row 3).
- Added: `DecisionInboxItem.mergeableIfRequiredChecksPass` (optional,
  boolean or null), true on an ordinary pull-request row when the only
  thing keeping it from a Merge click is that the inbox, with GitHub
  outbound off, does not read its base's required checks: every other
  criterion holds, the row stays `needs_review`, and a client offers
  Merge, whose endpoint reads the requirements and refuses with 409,
  naming the check, when one is unmet. False on every other pull-request
  row, null on a row that is not a pull request. A property added, not
  required, grades MINOR (row 2).
- Unchanged: no route, no enum, no other `$def`.

## [1.14.0]

### rest/v1/dtos.schema.json

- Added: `StopSessionToolRequest` (`sessionId`), the input of the new
  `narvi_stop_session` MCP tool (technical plan §43.22, row 183), whose twin
  is `POST /api/sessions/{sessionID}/stop`. Self-contained: it references no
  other `$def`. The tool sends the route no body, as a browser sends none. A
  new `$def` grades MINOR (row 32).
- Unchanged: the tool's output reuses `StopSessionResponse`, which holds no
  enum to publish open. The MCP tool list gains the tool
  (`internal/adapters/inbound/mcp/testdata/tools.golden.json`). No route
  changes.

## [1.13.0]

### rest/v1/dtos.schema.json

- Added: `StopSessionResponse`, the `202` body of the new stop route below
  (technical plan §3.3): `sessionId`, `requestedAt` (when this request
  was made -- a repeated request answers its own, later instant),
  `reachedSessionIds` (the session named first, then every session it
  started, recursively) and `openTurns` (the turns the request flagged to
  be cancelled, across every reached session). A new `$def` grades MINOR
  (row 32).

### controlplane/testdata/routes.golden

- Added: `POST /api/sessions/{sessionID}/stop` -- a person's request to
  stop a session and every session it started (technical plan §3.3). No
  body. `400` for a malformed id and `404` for a session that does not
  exist, as `GET /api/sessions/{sessionID}` answers; `403` unless
  `authz.ActionStopSession` admits the caller: admin and maintainer on any
  session, a member on their own or joined sessions except a pull
  request's review session, a viewer never.
  Answers `202 StopSessionResponse` once the request is written: turns open
  at that instant are cancelled -- a pending one at once, a running one
  through the sandbox's own `stop`, or once `StopGrace` (30s) has passed,
  also while its sandbox still delivers an earlier turn's push and pull
  request, which then pushes nothing for it -- and turns created later run
  normally. The stopped turn's sandbox is replaced only once such a
  delivery is over, for at most `MCPStatusDeliveryWindow` (10 minutes),
  and a turn created meanwhile waits for it. A route added, graded MINOR
  (row 41).

## [1.12.0]

### rest/v1/dtos.schema.json

- Added: five `$defs`, the inputs of the MCP tools that read, approve and
  reject plans, request a plan revision and send a prompt (technical plan
  §43.21, row 183). Each is self-contained, references no other `$def`,
  and names the REST route its tool is bridged to:
  - `ListPlansToolRequest` (`sessionId`), for `narvi_list_plans` over
    `GET /api/sessions/{sessionID}/plans`;
  - `ApprovePlanToolRequest` and `RejectPlanToolRequest` (`sessionId`,
    `planId`), for `narvi_approve_plan` and `narvi_reject_plan` over
    `POST /api/sessions/{sessionID}/plans/{planId}/approve` and `/reject`;
  - `RequestPlanRevisionToolRequest` (`sessionId`, `feedback`, optional
    `modelId` and `effort`), for `narvi_request_plan_revision` over
    `POST /api/sessions/{sessionID}/turns` with `planMode: true` and the
    feedback as the prompt;
  - `SendPromptToolRequest` (`sessionId`, `prompt`, optional `modelId` and
    `effort`), for `narvi_send_prompt` over the same route with
    `planMode: false`.

  A new `$def` grades MINOR (row 32). The feedback and the prompt are
  non-empty. Neither turn tool offers `planMode` or `attachmentIds`;
  adding an optional property to one later is MINOR (row 2).
- Unchanged: the tools' outputs reuse `ListPlansResponse`,
  `PlanActionResponse` and `CreateTurnResponse`, whose status enums are
  already open. The MCP tool list gains the five tools
  (`internal/adapters/inbound/mcp/testdata/tools.golden.json`). No route
  changes.

## [1.11.0]

### rest/v1/dtos.schema.json

- Added: `CreateSessionRequest.idempotencyKey`, optional, `format: uuid`
  (technical plan §43.8, row 183). A caller-chosen key, scoped to the
  authenticated user and kept with the session it created: the same key
  with the same request answers `200` with that session and starts
  nothing; the same key with a different request is refused `409`, and so
  is a key whose session was started the other way (by cookie or over
  MCP). Requests are compared by what they ask for, however their JSON is
  written. The key is 8-4-4-4-12 hexadecimal digits in either case, both
  cases one key; any other spelling is refused `400`. An optional property
  added to a client-to-platform shape grades MINOR (row 2). Absent, `POST
  /api/sessions` behaves exactly as before.
- Added: `CreateSessionToolRequest`, the input of the new
  `narvi_create_session` MCP tool, whose twin is `POST /api/sessions`. A
  new `$def` grades MINOR (row 32). It is self-contained and has no
  `spawnSource`: the server records `mcp` from the MCP grant, so a
  caller-supplied source is refused as an unknown argument.
  `idempotencyKey` is required there. `CreateSessionRequest`'s environment
  settings are not offered; adding one later is MINOR (row 2).
- Changed (description only, annotation-only PATCH):
  `CreateSessionRequest.spawnSource` says that the MCP tool sends `web`,
  the one value the route accepts, and that the server records `mcp`.
  The field stays closed with its four values.
- The MCP tool list gains `narvi_create_session`, whose output schema
  reuses `Session` (`internal/adapters/inbound/mcp/testdata/
  tools.golden.json`). No route changes.

## [1.10.0]

### rest/v1/dtos.schema.json

- Added: `mcp` to `Session.spawnSource` -- the source a session created
  over MCP records (technical plan §43.1, row 183), set by the server from
  the MCP grant the /mcp authentication attaches, never read from a
  request. Nothing records it yet: this release makes the value exist and
  be understood by every consumer in this repository before any path
  writes it. The enum has been listed in `openEnums` since 1.9.2, so the
  value added to this platform-to-client shape grades MINOR (row 11).
  Consumers already tolerate a value they do not recognise; the web UI now
  labels this one "MCP" instead of "other".
- Unchanged, deliberately: `CreateSessionRequest.spawnSource` keeps its
  four values. The REST create path refuses any caller-supplied source
  other than `web`; an MCP session's source is never the caller's to
  choose.
- Changed (description only, annotation-only PATCH):
  `CreateSessionRequest.spawnSource` no longer says it matches Postgres
  `session_spawn_source` exactly, which stopped being true once `mcp` was
  added. It now says the field is a closed subset of the sources: `POST
  /api/sessions` accepts only `web`, and `mcp` is set by the server, never
  read from a request.
- The MCP tool output schemas that carry a `Session` list the value among
  the open enum's `examples` (`internal/adapters/inbound/mcp/testdata/
  tools.golden.json`).

## [1.9.2]

### rest/v1/dtos.schema.json

- Changed: `Session.spawnSource` is now an open enum.
  `rest/v1/dtos.schema.json#/$defs/Session/properties/spawnSource` is
  added to `manifest.json`'s `openEnums`, and the field's description says
  so. Consumers MUST tolerate a `spawnSource` value they do not recognise.
  No value is added in this release: a following release adds `mcp`, the
  source a session created over MCP records (technical plan §43.1, row
  183). `openEnums` is read from the merge base, so that addition grades
  MINOR only once this entry is already on `main`. The description change
  is annotation-only (row 35, PATCH); the `openEnums` entry is not itself
  a graded finding.
- Unchanged, deliberately: `CreateSessionRequest.spawnSource` stays out of
  `openEnums`. It is client-to-platform, where an added enum value already
  grades MINOR (row 11), and the REST create path refuses any
  caller-supplied source other than `web`, so listing it would promise a
  tolerance the platform does not offer there.

## [1.9.1]

### rest/v1/dtos.schema.json

- Changed (descriptions only, annotation-only PATCH):
  `SessionActivity.activity` and `SessionActivity.settled` no longer state
  a limit about a pull request review session's own push: a review session
  is read-only and never pushes, so the limit no longer exists, and
  `activity` now says its turns are never followed by `delivering`.
  `SessionOutcome.reviewScope`'s `reviewed` value no longer gives a review
  session's own push as an example of a pull request it opened: it opens
  none. No field, type, enum value or requiredness changed.

## [1.9.0]

### controlplane/testdata/routes.golden

- Added: `GET /api/sessions/{sessionID}/result` -- what one session has
  produced (technical plan §43.20, row 182's result). Answers the new
  `SessionOutcome`; the same gate as `GET /api/sessions/{sessionID}`
  (signed in, `400` for a malformed id, `404` for a session that does not
  exist, no per-session visibility). It is also the twin of the new
  `narvi_get_session_result` MCP tool. A route added, graded MINOR (row
  41).

### rest/v1/dtos.schema.json

- Added: `SessionOutcome` -- the response of the result route above:
  `activity` (`SessionActivity.activity` at the same snapshot, so a
  reader knows whether the result can still change); `lastRun` (the last
  turn that ended: outcome, `failureReason` under
  `SessionActivity.lastRun.failureReason`'s rule, `startedAt`,
  `finishedAt`, `costUsd` as `WorkflowStepRun.costUsd` reads it,
  `planMode`, and `summary` -- the run's final text, copied as streamed,
  never written by a model, cut at 4,000 characters with `truncated`);
  `reviewScope` (`none`, `produced` or `reviewed`: `none` says there is
  no pull request to review, so an empty list never reads as a clean
  review); `pullRequests` (the pull requests the session opened);
  `excludedPullRequests` (the session's pull request records that name no
  pull request it opened -- a creation suppressed in shadow mode, or a
  record the server cannot read -- each listed with why, so none is
  dropped and none fails the result); `reviewedPullRequest` (the one it is
  the review session of); and `suggestedDelaySeconds` (how long to wait
  before reading the result again: 30 seconds while the result can still
  change on its own -- the session is not settled, or the review of a pull
  request it opened is still to come -- 60 once neither holds and a
  freshness was read live, 300 when nothing was either, as shipped).
  Carries no events. A `$defs` entry added, graded MINOR (row 32).
- Added: `SessionOutcomePullRequest`, `SessionOutcomeReview` and
  `SessionOutcomeVerdict` -- a pull request with its review:
  `state` (`absent`, `in_progress`, `not_assessed` -- with the older
  verdict in `supersededVerdict`, never the answer -- or `assessed`),
  `verdict`, `supersededVerdict`, and `freshness` (`current` only when the
  verdict's recorded context matched the pull request's live facts, read
  from the code host in that call; `stale` or `unconfirmed` with a
  `reason` -- the merge path's own for a verdict the record decides, the
  head read live first, and `unconfirmed` when the call's time budget for
  live reads ran out; `not_applicable` for any state but `assessed`, a
  pull request merged per this system's records, or one the live read
  finds no longer open). A verdict copies its record: id, attempt, head,
  risk level, shippable, when it was posted, and its context (base ref
  and commit, null when never recorded; policy version; ancestor chain
  length). `$defs` entries added, graded MINOR (row 32).
- Added: `SessionOutcomeExcludedPullRequest` -- one entry of
  `excludedPullRequests`: `kind` (`shadow_suppressed`: the creation was
  suppressed because egress to the repository was in shadow mode, so no
  pull request exists; `unreadable`: the record could not be read),
  `repoFullName` (null when it cannot be named), `url` (the one an
  unreadable record holds; always null for a suppressed creation),
  `createdAt` and `reason`. It has no review. A `$defs` entry added, graded
  MINOR (row 32).
- Added: `rest/v1/dtos.schema.json#/$defs/SessionOutcomeExcludedPullRequest/properties/kind`
  to `manifest.json`'s `openEnums`, so a later kind of excluded record
  grades MINOR: a consumer MUST tolerate a `kind` it does not recognise.
- Added: `GetSessionResultToolRequest` -- the input schema of the new
  `narvi_get_session_result` MCP tool (`sessionId`), whose output is
  `SessionOutcome`. A `$defs` entry added, graded MINOR (row 32).

## [1.8.0]

### rest/v1/dtos.schema.json

- Added: `SessionActivity.wait` -- how a wait on
  `GET /api/sessions/{sessionID}/status?waitSeconds=N` ended (technical
  plan §43.20, row 182's bounded wait): `reason` (`settled`, `timeout`,
  `interrupted` -- the server began shutting down -- or `capacity` -- the
  replica serving it already runs the most waits one of its three caps
  allows: the caller's (per MCP authorization, or per user for a browser),
  the user's across all of their authorizations and their browser, or all
  callers' -- so the read did not wait: a normal answer, never an error)
  and `waitedMs`. Present
  only on a read that waited; a plain read (no `waitSeconds`, or `0`) is
  byte-for-byte what it was. A property added, not required, to a
  platform-to-client shape, graded MINOR (row 2).
- Changed: `SessionActivity`'s description now documents the route's new
  `waitSeconds` query parameter: a whole number of seconds, clamped to the
  deployment's maximum (25 as shipped); absent or `0` is the plain read, a
  negative or malformed value a `400`. The route itself is unchanged in
  `routes.golden`. A description changed, graded PATCH (row 35).
- Added: `WaitForSessionToolRequest` -- the input schema of the new
  `narvi_wait_for_session` MCP tool (`sessionId`, and an optional
  `waitSeconds` with `minimum: 1`, omitted meaning the longest wait the
  deployment allows), whose output is `SessionActivity` with `wait` set. A
  `$defs` entry added, graded MINOR (row 32).

## [1.7.0]

### controlplane/testdata/routes.golden

- Added: `GET /api/sessions/{sessionID}/status` -- what one session's work
  is doing now, and how long to wait before reading it again (technical
  plan §43.20). Answers the new `SessionActivity`; the same gate as
  `GET /api/sessions/{sessionID}` (signed in, `400` for a malformed id,
  `404` for a session that does not exist, no per-session visibility). It
  is also the twin of the new `narvi_get_session_status` MCP tool. A route
  added, graded MINOR (row 41).
- Unchanged as a route: `GET /api/sessions/{sessionID}/events` is now also
  the twin of the new `narvi_get_session_transcript` MCP tool; its request
  and response are unchanged.

### rest/v1/dtos.schema.json

- Added: `SessionActivity` -- the response of the status route above:
  `activity` (`idle`, `queued`, `running`, `delivering` -- a completed
  turn's branch being pushed and its pull request opened, bounded by the
  deployment's delivery window; a pull request it opens is recorded before
  it ends, except when two pushes overlap, and it can end with none --
  `scheduled` -- the server holds work that may create a turn with no new
  input and has neither created it nor declined yet: an automatic
  re-review's debounce, counted only while the pull request's repository
  has opted in and its automatic re-review budget is not spent; a release
  manifest check waiting or running --
  `awaiting_approval`, `finished`), `settled` (never while queued,
  running, delivering or scheduled; one stated limit: when a pull
  request's review session pushes to that pull request's head, the
  automatic re-review the push causes is armed only when the code host's
  notification of it arrives, so the session can read `finished` and
  settled until then, then `scheduled` and `queued` -- the same after a
  push that reached the remote but reported a failure), `pendingTurns`,
  `inFlightTurn`,
  `awaiting` (the open human gate: a plan, a workflow step, or a custom
  workflow's escalated run until a turn is created on the session after
  it escalated -- never a built-in workflow's; a turn created before the
  escalation, queued, running or ended, never closes it), `lastRun`,
  `sandboxStatus`, `archived`,
  `suggestedDelaySeconds` and `observedAt`. Derived from the session's
  turn queue, its push/PR delivery, the work armed to create a turn and
  its human gates in one database snapshot, never from `Session.status`,
  and carrying no events. A `$defs` entry added, graded MINOR (row 32).
- Added: `GetSessionStatusToolRequest` and `GetSessionTranscriptToolRequest`
  -- the input schemas of the `narvi_get_session_status` and
  `narvi_get_session_transcript` MCP tools (technical plan §43.20), whose
  outputs are the existing `SessionActivity` and `EventsResponse`.
  `sessionId` is a required uuid in both; the transcript's optional
  `cursor` is a decimal event id (the previous page's `nextCursor`) and its
  optional `limit` has `minimum: 1` and no maximum (the route clamps at
  500). Two `$defs` entries added, graded MINOR (row 32).
- Changed (description only, annotation-only PATCH): `Session.status` now
  says what it is -- derived each time a turn reaches a terminal state
  (`created` until one has, `active` when another turn was still open,
  otherwise that turn's outcome), not re-derived when a turn is queued or
  dispatched, so it does not show queued or running work and a queued or
  running turn can sit under any of its five values -- and points at
  `SessionActivity.activity` for what a session is doing now. No field,
  type, enum value or requiredness changed.

## [1.6.0]

### controlplane/testdata/routes.golden

- Added: `GET /api/members/{userID}/mcp-authorizations` and
  `DELETE /api/members/{userID}/mcp-authorizations/{authorizationID}` --
  an administrator's view of one member's MCP authorizations, and their
  revocation on the member's behalf (technical plan §43.18), admin only
  (`authz.ActionManageMembers`, `403` for every other role). The list
  answers the existing `ListMCPAuthorizationsResponse`, the very shape
  `GET /api/me/mcp-authorizations` answers; `404` when `userID` names no
  user. The revocation answers `204`, or `404` for an authorization that is
  not that member's -- whoever's it is -- and is audited as
  `mcp_authorization.revoked` with reason `admin`. Two routes added,
  graded MINOR (row 41).
- Added: `POST /api/mcp-clients/{clientID}/disable` and
  `POST /api/mcp-clients/{clientID}/enable` -- an administrator disables
  or enables one MCP client of any kind (technical plan §43.15), admin only
  (`authz.ActionManageIntegrations`, `403` for every other role). No
  request body; each answers `200` with the existing `MCPClient`, as it now
  stands, `404` when `clientID` names no client, and `409` when the client
  is already in the state asked for. A disabled client is refused wherever
  a client acts from its next request, and nothing under it is deleted;
  its row is never swept, and a disabled metadata-document client's
  document is never fetched again. Audited as `mcp_client.disabled` and
  `mcp_client.enabled`. Two routes added, graded MINOR (row 41).
- Unchanged as routes, changed in behaviour: `GET /oauth/authorize` and
  `POST /oauth/token` are now braked per client network (technical plan
  §43.14). Over the budget, the authorization endpoint answers its HTML
  error page with `429` and `Retry-After` (never a redirect), and the
  token endpoint `429` with `Retry-After` and the JSON body
  `{"error":"temporarily_unavailable",...}`. `GET /oauth/authorize` also
  refuses a client that already has 100 authorization requests waiting for
  a decision, with an HTML error page (`503`), storing nothing. Neither
  route's request or success response changed, and neither is a
  `/contracts` schema.

### rest/v1/dtos.schema.json

- Changed (descriptions only, annotation-only PATCH):
  `MCPAuthorization` and `ListMCPAuthorizationsResponse` now also name the
  two admin routes above, and say that an administrator's view of a
  member's authorizations is exactly what the member sees. `MCPClient`, its
  `id` and its `disabledAt` now name the disable and enable routes, and
  `disabledAt` says what a disabled client is refused. No field, type,
  enum value or requiredness changed.

## [1.5.0]

### controlplane/testdata/routes.golden

- Added: `POST /oauth/register` -- the MCP authorization server's RFC 7591
  dynamic client registration endpoint (technical plan §43.14/§43.15).
  Mounted unconditionally like every `/oauth` route; it answers the
  surface's disabled response unless the deployment sets
  `NARVI_MCP_DCR_ENABLED` (off by default), and is rate-limited per client
  address. A route added, graded MINOR (row 41). Its request and response
  are RFC 7591's own JSON shapes, not `/contracts` schemas.
- Unchanged as routes, changed in behaviour: `GET /oauth/authorize` now
  also accepts an `https` `client_id` -- a client ID metadata document,
  fetched through an SSRF-guarded fetcher (`NARVI_MCP_CIMD_ENABLED`, on by
  default) -- and `GET /.well-known/oauth-authorization-server/oauth`
  advertises `client_id_metadata_document_supported` and
  `registration_endpoint` while each mechanism is on.

### rest/v1/dtos.schema.json

- Changed (descriptions only, annotation-only PATCH):
  `MCPAuthorization.clientKind` and `MCPClient.kind` no longer say only
  `preregistered` is produced: `metadata_document` and `dynamic` are
  produced now, and each value is described. Both stay open enums, with
  the same three values. `MCPAuthorization.clientName` now says a
  self-registered client chose its own name. `CreateMCPClientRequest`
  describes the stricter client-name rule every registration path now
  shares -- printable characters only, spelled out, and at most three
  combining marks stacked on one character -- and the redirect-URI and
  `clientUri` rules as they now stand: printable ASCII of at most 2048
  bytes, and the host written in plain ASCII (no percent sign in the
  authority; an internationalized host in its `xn--` form). Three kinds of
  `POST /api/mcp-clients` request that 1.4.1 accepted are now refused 400:
  - a client name with, anywhere but at either end, a character 1.4.1 let
    through that is not printable: a space other than U+0020 (a no-break,
    ideographic or thin space, and the other Unicode spaces), a line or
    paragraph separator (U+2028, U+2029), or a private-use or unassigned
    code point. 1.4.1 refused only control and invisible formatting
    characters. White space at either end is still trimmed, not refused;
  - a client name stacking more than three combining marks on one
    character;
  - a redirect or homepage URI with a percent sign in its authority: a
    percent-encoded host, or an IPv6 zone identifier.

  Nothing 1.4.1 refused is accepted now. In the schema only descriptions
  changed: no field, type, enum value or requiredness.

## [1.4.1]

### rest/v1/dtos.schema.json

- Changed (description only, annotation-only PATCH):
  `MCPAuthorization.expiresAt` now says what it is since refresh chains
  keep their own end (technical plan §43.16): when the authorization
  itself lapses, `MCPGrantMaxLifetime` after the latest consent, which is
  the latest any install of the client can keep refreshing. An install
  connected by an earlier consent must consent again sooner, when that
  consent's own chain ends. The field, its type and its value are
  unchanged.

### controlplane/testdata/routes.golden

- Added (not `/api/`, so not graded by `tools/contractscompat`'s own
  `DiffRoutes`; recorded for the same VERSION/CHANGELOG discipline):
  `POST /oauth/revoke` -- the MCP authorization server's RFC 7009 token
  revocation endpoint (technical plan §43.14/§43.16). `POST /oauth/token`
  is unchanged as a route; it now also accepts
  `grant_type=refresh_token`, and its responses carry a `refresh_token`.
  No `/api/` route changed and no DTO changed shape, so the highest
  finding class is PATCH.

## [1.4.0]

### rest/v1/dtos.schema.json

- Added: `MCPAuthorization`, `ListMCPAuthorizationsResponse` -- the
  response of `GET /api/me/mcp-authorizations` (technical plan §43.18):
  the caller's own connected MCP clients, each revocable by
  `DELETE /api/me/mcp-authorizations/{authorizationID}`.
- Added: `MCPClient`, `ListMCPClientsResponse`, `CreateMCPClientRequest`
  -- admin pre-registration of MCP clients at `GET`/`POST
  /api/mcp-clients` and `DELETE /api/mcp-clients/{clientID}` (technical
  plan §43.15). `CreateMCPClientRequest` is classified client-to-platform
  by the existing `*Request`-suffix rule; the others platform-to-client.
- All five are wholly new, independent named shapes, additive to this
  schema; no existing shape changed. None carries a token, code or other
  secret. `MCPAuthorization.clientKind` and `MCPClient.kind` are open
  enums (`manifest.json`'s `openEnums` gains both pointers): only
  `preregistered` is produced today, so consumers must tolerate the two
  values reserved for later client-registration mechanisms.

### controlplane/testdata/routes.golden

- Added: `GET /api/me/mcp-authorizations`,
  `DELETE /api/me/mcp-authorizations/{authorizationID}`,
  `GET /api/mcp-clients`, `POST /api/mcp-clients`,
  `DELETE /api/mcp-clients/{clientID}` -- the Settings routes above.
- Added (not `/api/`, so not graded by `tools/contractscompat`'s own
  `DiffRoutes`, recorded for the same VERSION/CHANGELOG discipline): the
  MCP authorization server's own routes (technical plan §43.14) --
  `GET /.well-known/oauth-protected-resource/mcp`,
  `GET /.well-known/oauth-authorization-server/oauth`,
  `GET /oauth/authorize`, `GET /oauth/consent`, `POST /oauth/consent`,
  `POST /oauth/token`. `POST /mcp` is unchanged as a route; it now accepts
  only a bearer token from that authorization server (technical plan
  §43.2).

## [1.3.0]

### rest/v1/dtos.schema.json

- Added: `ListModelsToolRequest`, `ListSessionsToolRequest`,
  `GetSessionToolRequest` -- the input shapes for the first three MCP
  tools (`narvi_list_models`, `narvi_list_sessions`, `narvi_get_session`;
  technical plan §43, "the MCP surface", Step 180). Each is the exact
  wire `inputSchema` its tool's `tools/list` entry carries, passed
  verbatim (never reflected) into the official Go SDK's `mcp.Tool.
  InputSchema`. All three are wholly new, independent named shapes,
  additive to this schema -- no existing shape changed. Classified
  client-to-platform by the existing `*Request`-suffix `by-suffix`
  direction rule (`manifest.json`), no checker change needed. The three
  tools' OUTPUT shapes are NOT new `$defs`: they reuse `ModelCatalog`,
  `ListSessionsResponse`, and `Session` unchanged, bundled with their own
  transitive `$defs` at boot (`internal/adapters/inbound/mcp/schemas.go`).

### controlplane/testdata/routes.golden

- Added: `POST /mcp` -- the MCP Streamable HTTP endpoint (§43), mounted
  unconditionally (gated 503 at request time by `NARVI_MCP_ENABLED`,
  default off). Not an `/api/` route, so `tools/contractscompat`'s own
  `DiffRoutes` (rows 40/41) does not grade it either way -- recorded here
  only for the same VERSION/CHANGELOG discipline every schema-touching PR
  follows.

## [1.2.0]

### rest/v1/dtos.schema.json

- Added: `Identity.properties.provider.enum` and
  `PendingLinkPrompt.properties.provider.enum` each gain `"oidc"` --
  `identities.provider` (Postgres) widened the same way in migration
  000140 to support generic OIDC sign-in (technical plan §41.3): an
  OIDC-linked identity now legitimately appears in `GET /api/me` and
  `GET /api/members`'s own `identities` array. Both fields are already
  open enums as of 1.1.0 (`manifest.json`'s `openEnums`), so
  `tools/contractscompat` classifies this as additive (MINOR), not
  breaking -- consumers were already required to tolerate an
  unrecognised value on these two fields. `LinkMemberIdentityRequest.
  properties.provider`'s own description is updated to match (that field
  was already an unconstrained string, application-layer-validated --
  `internal/adapters/inbound/httpapi/members.go`'s `validProviders` map
  gains the same `oidc` entry).
- Added: `AuthCapabilitiesResponse` (`oidcConfigured`) -- the response body
  of a NEW public, unauthenticated route, `GET /auth/capabilities`
  (technical plan §41.3), letting the sign-in view learn whether this
  deployment has a generic OIDC SSO provider configured before a visitor
  is signed in at all. A wholly new, independent named shape, additive to
  this schema -- no existing shape changed.

## [1.1.0]

### rest/v1/dtos.schema.json

#### Changed

- `Identity.provider` and `PendingLinkPrompt.provider` are now open enums (listed in `manifest.json`'s `openEnums`). Consumers MUST tolerate a provider value they do not recognise on these two fields. No value is added in this release; a following release adds `oidc` (second sign-in provider, technical plan §41.3).

## [1.0.0]

Baseline: `/contracts` becomes a versioned, policy-governed external API
(technical plan §6.3). No schema content changed in this release — this
entry establishes the starting point every future entry diffs against.

### rest/v1/dtos.schema.json

- Added: optional `CapabilitiesResponse.contractsVersion`, mirroring
  `contracts.Version` (this bundle's own `contracts/VERSION`), so a caller
  of `GET /api/capabilities` can see which contracts version the running
  control plane was built against.

### client-ws/v1/protocol.schema.json

- No content change; now governed by `contracts/manifest.json` and
  `tools/contractscompat`.

### sandbox-ws/v1/commands.schema.json

- No content change; now governed by `contracts/manifest.json` and
  `tools/contractscompat`.

### sandbox-ws/v1/events.schema.json

- No content change; now governed by `contracts/manifest.json` and
  `tools/contractscompat`.

### session-config/v1/session-config.schema.json

- No content change; now governed by `contracts/manifest.json` and
  `tools/contractscompat`.
