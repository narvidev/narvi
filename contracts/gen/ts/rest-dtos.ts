/* eslint-disable */
/**
 * This file was automatically generated from /contracts JSON Schemas by
 * json-schema-to-typescript (contracts/scripts/generate-ts.mjs).
 * DO NOT EDIT IT BY HAND — edit the source .schema.json file and re-run
 * `npm run generate` instead.
 */

/**
 * Matches internal/app/capability.State exactly (technical plan §34.5, docs/design/boundaries-design.md section 1.2) -- names WHY a capability answers the way it does, never a second way to decide behavior: 'enabled' means installed AND licensed AND valid-now; every other value is one specific reason it is not. Changing a value here is a breaking contract change now that this enum has shipped.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "CapabilityState".
 */
export type CapabilityState =
  'enabled' | 'not_installed' | 'not_licensed' | 'license_expired' | 'license_not_yet_valid' | 'license_invalid';

/**
 * REST DTOs (§6.3). SCOPE NOTE: §6.3 names the full BFF-facing route surface (sessions, events, artifacts, secrets, environments, automations, uploads, ws-token) but only sessions, events, artifacts, ws-token, and (as of §8.4 automations are specified in enough field-level detail anywhere in the technical plan to schema honestly today (§6.2's own plan row: 'REST endpoints the UI needs (create/get/events/artifacts)'). Secrets/environments/uploads DTOs are still deliberately NOT modeled here — they belong to the PRs that define those features (environments: PR-10/26/27; uploads: §8.6. This is a scope decision, not an oversight (see contracts/README.md). This schema also models the 8 members/audit-log shapes for §13.2/§13.3's own members API (Identity, Member, PendingLinkPrompt, ListMembersResponse, AuditLogEntry, ListAuditLogResponse, UpdateMemberRoleRequest, LinkMemberIdentityRequest) — promoted here as a pure migration off hand-written Go structs in internal/adapters/inbound/httpapi/members.go (see contracts/README.md's own 'Members/audit-log DTOs' section). It also models the 3 plan-mode shapes for GET/POST /api/sessions/:id/plans... (Plan, ListPlansResponse, PlanActionResponse) — audit-fix batch, closing findings M3 (a GET .../plans discoverability gap §8.1 left open) and L14/L16 (promoting planapprove.go's own hand-written planActionResponse now that this same area has a real DTO-consuming sibling endpoint). §8.4 ('automations: triggers & extras', §8.4) adds Automation/CreateAutomationRequest/CreateAutomationResponse/ListAutomationsResponse: the REST surface over migrations/000051_automations.up.sql + 000055_automations_triggers_and_extras.up.sql. triggerConfig is deliberately modeled as an opaque JSON object (mirroring AuditLogEntry.detail's own 'opaque raw-JSON passthrough' precedent immediately below), not a discriminated union keyed on triggerType -- its actual required sub-fields differ per trigger type (schedule for cron; event/action/label for github; eventType/action/teamKey for linear; empty for manual/webhook) and are validated at the application layer (internal/domain/automation's own ValidateCronTriggerConfig/ValidateGitHubTriggerConfig/ValidateLinearTriggerConfig), the same 'closed vocabulary enforced in Go, not in the schema' convention UpdateMemberRoleRequest.role/LinkMemberIdentityRequest.provider already establish. All of these shapes are independent named payloads, not a discriminated union, so there is deliberately no top-level oneOf. Field nullability convention: 'nullable' means a required key whose value may be JSON null. Enums here MUST match the Postgres enums in migrations/000004_sessions.up.sql exactly (plan-mode's own status enum instead matches migrations/000034_plan_mode.up.sql's plan_status; automation's own status/triggerType/lastRunStatus enums match migrations/000051_automations.up.sql/000055_automations_triggers_and_extras.up.sql/000052_automation_invocations.up.sql respectively). §25.1 ('provider credential injection', §25.1/§25.3) adds ProviderCredential/CreateProviderCredentialRequest/UpdateProviderCredentialRequest/ListProviderCredentialsResponse: the REST surface over this codebase's first secret-storage table (migrations/000056_provider_credentials.up.sql). ProviderCredential is deliberately write-only for its own underlying secret value -- the credential itself is accepted on create/update (CreateProviderCredentialRequest.value/UpdateProviderCredentialRequest.value) but NEVER appears in any response shape; ProviderCredential.maskedValue is a fixed, non-secret placeholder proving a value is configured, not a partial reveal of it. §25.4 ('domain/workflow + loopguard + schema', §25.4/§25.10) adds the workflow-engine DTO set over migrations/000057_workflows.up.sql: WorkflowDefinition/WorkflowStepDefinition/WorkflowEdge (the authorable graph -- WorkflowDefinition doubles as the eventual editing surface's PUT body, always the full desired state per UpdateRepoSettingsRequest's own 'never a partial patch' convention, and a PUT/DELETE against an isBuiltIn=true definition is refused unconditionally, a structural invariant, not an RBAC row -- §25.4), WorkflowBinding (which definition+version a (lane, repoFullName) resolves to; repoFullName null = the global binding, seeded per lane and never absent), the read-only WorkflowRun/WorkflowStepRun execution ledger, and WorkflowStepDecideRequest/Response (the §25.9 HITL verdict, same response shape as PlanActionResponse). All workflow enums match the Postgres workflow_* enums in migrations/000057 exactly. NO HTTP handler consumes any of these yet -- §25.4 is dark (schema/contracts/RBAC only); §25.6-56 mount the first routes. §25.10's own routes amendment adds the definition/binding/run REST surface §25.4 left dark: ListWorkflowDefinitionsResponse/CreateWorkflowDefinitionRequest/UpdateWorkflowDefinitionRequest (GET/POST/PUT/DELETE /api/workflow-definitions[/{id}]), ListWorkflowBindingsResponse/PutWorkflowBindingRequest (GET/PUT /api/workflow-bindings), and ListWorkflowRunsResponse/WorkflowRunDetail (GET /api/sessions/{id}/workflow-runs, GET /api/workflow-runs/{runId} -- a run WITH its ordered step runs). CreateWorkflowDefinitionRequest covers both the whole-document and the {sourceDefinitionId, name} duplicate forms as one flat, mode-dependent-optional-key object (never a schema-level oneOf -- see that shape's own doc comment for why); UpdateWorkflowDefinitionRequest is deliberately narrower than WorkflowDefinition itself, carrying only the fields PUT may actually write. §20 ('builder epistemic pre-action check', §20) adds CreateSessionRequest.epistemicCheckEnabled (this session's own optional override of the platform-wide default, mirroring buildModelId's own optional-key convention) and PostEpistemicOutcomeRequest/Response, the sandbox-bearer-authenticated tool POST /sessions/:id/turn/epistemic-outcome mints for the devil's-advocate preamble's own required structured signal (§20.2) -- outcome matches the Postgres turn_epistemic_outcome enum in migrations/000066 exactly, mirroring PostWorkflowStepOutcomeRequest's own shape and 'no run/step ids from the caller' convention one layer down, at the turn. §21 ('review verdict persistence, analytics, digest & automated approval', §21) extends RepoSettings with the auto-merge toggle, the eligibility engine's two per-repo criteria, and the contradiction-rate calibration triple; adds UpdateAutoApprovalSettingsRequest/UpdateAutoMergeToggleRequest, each its own separately-gated PUT endpoint (see RepoSettings/UpdateRepoSettingsRequest's own doc comments for why PutRepoSettings itself was not extended instead); and adds ReviewAnalytics, the read-only GET /api/repos/{owner}/{repo}/review-analytics response body over §21.1's three analytics rollups (timeseries, top-risk-driver breakdown, the 'Review finding outcomes' KPI) -- each carrying its own independent 'not yet computed' sentinel (internal/domain/reviewverdict's own Timeseries/TopRiskDrivers/FindingOutcomes), gated by the existing authz.ActionViewAnalytics (§13.3 row 1: every role, including viewer, may read analytics -- no new Action needed). The plan-mode-and-automations UI (§12.2 items 3/4) adds three read-only fields to existing DTOs -- Session.buildModelId/buildEffort (write-only via CreateSessionRequest before this; a session's own approval-dispatched implementation-turn model/effort was persisted but never read back) and Plan.content (the producing turn's own best-effort-extracted plan text, see Plan's own doc comment) -- plus the AutomationInvocation/AutomationRun/ListAutomationInvocationsResponse set: the REST surface over automation_invocations/automation_runs (migrations/000052/000053) that GET /api/automations/{automationID}/invocations returns, closing the 'runs table' half of mockups.html's own Automations view that the pre-existing Automation DTO's own lastRunAt/lastRunStatus/artifactSummary (automation-level, most-recent-only) could not. The shadow-operator surface (§30.6/§30.8/§30.9) adds ShadowLedgerSummary/ShadowLedgerCategory/ShadowLedgerEntry: the read-only GET /api/repos/{owner}/{repo}/shadow-ledger response (and the identical shape POST .../shadow-ledger/activate returns on success) over the §30.6 UNION read model (shadow_scm_writes + marked outbox rows) plus the §30.1 LLM-spend line -- gated by the NEW admin-only authz.ActionViewShadowLedger/ActionActivateShadowLedger, deliberately carrying no §13.3 table row (see that action's own doc comment). The extension & licensing boundaries surface (§34, docs/design/boundaries-design.md section 4) adds CapabilityState/CapabilityStatus/CapabilitiesResponse: the read-only GET /api/capabilities response over internal/app/capability.Registry, one row per internal/domain/license.All entry (organization_governance, compliance, knowledge_retrieval) in that package's own fixed order -- gated by the NEW authz.ActionViewCapabilities (§13.3 row 1: every role, including viewer, may read it), and deliberately carrying neither the licence key nor the grant's own subject, only whether each capability is installed, licensed and valid now. §12.2 item 6 (§34.6.1's own boundary) adds PlatformAnalytics: the read-only GET /api/analytics response over a NEW platform-wide (never cross-deployment) rollup computed live from this deployment's own sessions/turns/events/false_failures rows -- five KPI tiles (sessionsTotal, successRatePercent, falseFailureCount, cost totals, bootP95Seconds) and three charts (sessionsPerDay by outcome, costByModel, topFailureReasons), each of the four that need a sample size (success rate, cost, boot p95, top failure reasons -- sessionsTotal and falseFailureCount are always real, see internal/domain/platformanalytics's own doc comment for why) carrying its OWN independent computed-or-not sentinel, the SAME discipline ReviewAnalytics above already establishes. Gated by the SAME authz.ActionViewAnalytics (§13.3 row 1) -- every role including viewer. The MCP authorization server (technical plan §43.15/§43.18) adds MCPAuthorization/ListMCPAuthorizationsResponse -- the caller's own connected MCP clients, GET /api/me/mcp-authorizations (every role, authz.ActionViewOwnProfile), each revocable by DELETE /api/me/mcp-authorizations/{authorizationID} -- and MCPClient/ListMCPClientsResponse/CreateMCPClientRequest, the admin-only pre-registration of MCP clients at /api/mcp-clients (authz.ActionManageIntegrations). None of these ever carries a token, an authorization code, or any other secret: Narvi stores those only as hashes. MCPAuthorization.clientKind and MCPClient.kind match the Postgres mcp_oauth_client_kind enum exactly and are open enums.
 */
export interface RestDtos {
  [k: string]: unknown;
}
/**
 * Mirrors the sessions table (migrations/000004_sessions.up.sql). status/failureReason/spawnSource enums match session_status/session_failure_reason/session_spawn_source exactly. repos/sandboxStatus (§12.2 item 1's own GET /api/sessions list endpoint) are two additions to a DTO that otherwise predates them. buildModelId/buildEffort (§12.2 item 3, the plan-mode UI) are a THIRD, read-only addition: sessions.build_model_id/build_effort (migrations/000034_plan_mode.up.sql, 000063_turn_session_effort.up.sql) were write-only via CreateSessionRequest before this -- set once at session-creation time (meaningful only when planMode was true) and never surfaced back on any GET response, which left the plan-mode view (§12.2 item 3's own "plan-model vs build-model split visible in header") with no way to ever read back what CreateSessionRequest.buildModelId/buildEffort had written. This is the exact same shape as createdBy/repos above: an addition to a DTO that predates it, sourced from a column that already existed. creator (§13.3) is a fourth addition, optional: the single read names who started the session, and the other responses leave the key out (see its own description). activity (§43.20) is a fifth, optional: the list carries each row's activity, and the other responses leave the key out (see its own description).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "Session".
 */
export interface Session {
  id: string;
  /**
   * Null until the session_title WS event (§6.1) sets it.
   */
  title: string | null;
  /**
   * Matches Postgres session_status exactly: derived each time a turn reaches a terminal state -- 'created' until one has, 'active' when another turn was still queued or running at that moment, otherwise that turn's outcome: 'completed', 'failed' or 'cancelled'. It is not re-derived when a turn is queued or dispatched, so it does not show queued or running work, and a queued or running turn can sit under any of the five values: a first turn runs its whole life under 'created', and a follow-up under whatever the last derivation left. What the session is doing now is SessionActivity.activity, GET /api/sessions/{sessionID}/status, and on GET /api/sessions each row's activity (Session.activity).
   */
  status: 'created' | 'active' | 'completed' | 'failed' | 'cancelled';
  /**
   * Matches Postgres session_failure_reason exactly. Null except on a terminal non-completed path.
   */
  failureReason: 'cancelled' | 'failed' | 'timeout' | 'never_started' | null;
  archived: boolean;
  /**
   * Matches Postgres session_spawn_source exactly. An OPEN enum (manifest.json's openEnums): a consumer MUST tolerate a value it does not recognise.
   */
  spawnSource: 'web' | 'slack' | 'linear' | 'github' | 'mcp';
  /**
   * Null for bot/automation-created sessions with no direct human user.
   */
  createdBy: string | null;
  createdAt: string;
  updatedAt: string;
  /**
   * This session's own repo list (sessions.repos, migrations/000018_session_repos.up.sql -- "position 0 = primary; repos are always a list"), set once at session-creation time and never mutated afterward. Same shape as AutomationReposElem/CreateSessionRequest.repos' own inline item -- reused here rather than a third near-identical inline copy.
   */
  repos: AutomationReposElem[];
  /**
   * Matches Postgres sandbox_status exactly (migrations/000006_sandboxes.up.sql). Null when this session has no sandbox row yet (e.g. status='created', never dispatched). Populated by GET /api/sessions (list) only, sourced from a LEFT JOIN against sandboxes -- GET /api/sessions/{id} always returns null here: the single-session view derives its own live boot/ready state from its own event stream instead (§6.1's typed events already carry 'ready'/'boot_progress' verbatim), never from a second, potentially-stale read of this column.
   */
  sandboxStatus:
    | 'pending'
    | 'spawning'
    | 'connecting'
    | 'booting'
    | 'ready'
    | 'snapshotting'
    | 'suspect'
    | 'stopped'
    | 'failed'
    | null;
  /**
   * The model the approval-dispatched IMPLEMENTATION turn uses (or used), mirroring CreateSessionRequest.buildModelId's own doc comment exactly -- set once at session-creation time, meaningful only when this session was created with planMode true. Null means either 'use the default model catalog entry' or 'this session was never created under plan mode' -- the two are indistinguishable from this column alone, exactly like modelId's own existing null-means-default convention offers no way to distinguish 'explicit default' from 'never set' either.
   */
  buildModelId: string | null;
  /**
   * The reasoning effort the approval-dispatched IMPLEMENTATION turn uses (or used), mirroring buildModelId immediately above and CreateSessionRequest.buildEffort's own doc comment.
   */
  buildEffort: string | null;
  /**
   * The agent runtime this session runs on (technical plan §45.3, sessions.agent_runtime), resolved once when the session is created and never changed: the runtime POST /api/sessions or narvi_create_session named (CreateSessionRequest.runtime, an administrator's choice when it is not the default), and otherwise the deployment's default runtime (NARVI_AGENT_RUNTIME_DEFAULT). Every session has one: a session created before migration 000190 ran on OpenCode and reads as opencode (migration 000191). A pattern, not an enum, as TurnFacts.runtimeName, so a runtime added or removed changes no schema; this release's runtimes are opencode and pi.
   */
  runtime: string;
  /**
   * Who started this session (technical plan §13.3, §6.3): the creator's user id and display name, and nothing else about their account (no email, role or disabled flag), read with the session in one statement. Every role that may read a session reads it, a viewer included, as a session's presence already names the people connected to it (§6.2). Carried by GET /api/sessions/{sessionID} and its MCP twin narvi_get_session alone, where the key is always present: null when createdBy is null, a session no person started or one whose creator's account was deleted (sessions.created_by is ON DELETE SET NULL, migrations/000004_sessions.up.sql). Every other response that carries a Session leaves the key out: GET /api/sessions and narvi_list_sessions, POST /api/sessions and narvi_create_session, a replayed create included.
   */
  creator?: {
    /**
     * The creator's user id, createdBy's value.
     */
    userId: string;
    /**
     * The creator's display name as their account reads now (users.display_name), whether or not they are connected to the session, and also when their account is disabled: they did start the session.
     */
    displayName: string;
  } | null;
  /**
   * OPTIONAL (technical plan §50.3 to §50.6): what the model router decided for this session, carried by GET /api/sessions/{sessionID} and its MCP twin narvi_get_session alone, where the key is always present, null when the router never considered the session (the trigger was off at its first turn). The other responses leave the key out. Readable by every role that may read the session.
   */
  routing?: SessionRoutingDecision | null;
  activity?: SessionListActivity;
}
/**
 * Same shape as CreateSessionRequest's own inline repos item (name/url/branch) -- a REAL top-level $def here (unlike CreateSessionRequest.repos' own inline item schema, which go-jsonschema cannot be $ref'd across sibling $defs) so Automation/CreateAutomationRequest can both reference it directly.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "AutomationReposElem".
 */
export interface AutomationReposElem {
  name: string;
  url: string;
  /**
   * Null means create runs from the repo's default base branch.
   */
  branch: string | null;
}
/**
 * What the model router decided for a session (technical plan §50.3 to §50.5), considered once at its first turn.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "SessionRoutingDecision".
 */
export interface SessionRoutingDecision {
  /**
   * The trigger when the session was considered. An open enum.
   */
  mode: 'shadow' | 'enforcing';
  /**
   * Why the session was routed as it was, or not routed: review, child_session, explicit_choice, runtime_not_routed, no_parameters and personal_credential are not routed; rated, rating_late, rating_failed, rating_invalid and uncalibrated are routed. Null while its rating is in flight. An open enum.
   */
  reason:
    | 'review'
    | 'child_session'
    | 'explicit_choice'
    | 'runtime_not_routed'
    | 'no_parameters'
    | 'personal_credential'
    | 'rated'
    | 'rating_late'
    | 'rating_failed'
    | 'rating_invalid'
    | 'uncalibrated'
    | null;
  /**
   * The level the session was rated at, or taken without a usable rating; null when it was not routed, or is not decided yet.
   */
  level: 'XS' | 'S' | 'M' | 'L' | 'XL' | null;
  /**
   * The model the session's turns naming none follow, "provider/model": the level's, its fallback's, or the default the turn would have run; null when not routed or not decided yet.
   */
  pickModel: string | null;
  /**
   * The pick's effort; null for the runtime's default level, or no pick.
   */
  pickEffort: string | null;
  /**
   * Where the pick came from; null when there is no pick. An open enum.
   */
  source: 'level' | 'fallback' | 'default' | null;
  /**
   * The version the session was considered under; null when none was active.
   */
  parametersVersion: string | null;
  /**
   * The calibrated distribution the level was read from; null when the rating was not usable.
   */
  calibrated: ModelRouterCalibration | null;
  /**
   * Whether the rating answered after the decision's deadline, and was recorded but not applied.
   */
  late: boolean;
  /**
   * Whether the session's rater stated a distribution the router can read, on time or late: only such a session can be labelled (PUT /api/model-router/sessions/{sessionID}/label, technical plan §50.6).
   */
  rated: boolean;
  /**
   * An administrator's calibration label, the level the session's work truly was, read by the readout's suggested factors; null while unlabelled. It changes no decision and no turn.
   */
  label: 'XS' | 'S' | 'M' | 'L' | 'XL' | null;
}
/**
 * One calibration factor per level, each above 0 and at most 100 (technical plan §50.4).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterCalibration".
 */
export interface ModelRouterCalibration {
  XS: number;
  S: number;
  M: number;
  L: number;
  XL: number;
}
/**
 * What this session's work is doing now, as GET /api/sessions/{sessionID}/status answers for it at the list's own snapshot (technical plan §43.20, §12.2 item 1): the status chip's inputs, SessionListActivity. Carried by GET /api/sessions and its MCP twin narvi_list_sessions alone, on every row. Every other response that carries a Session leaves the key out: GET /api/sessions/{sessionID} and narvi_get_session, POST /api/sessions and narvi_create_session, a replayed create included; what one session is doing is its status route's to say.
 */
export interface SessionListActivity {
  /**
   * SessionActivity.activity for this session, by its rule: never Session.status, which is not re-derived when a turn is queued or dispatched.
   */
  activity: 'idle' | 'queued' | 'running' | 'delivering' | 'scheduled' | 'awaiting_approval' | 'finished';
  /**
   * The human gate open on this session, if any, whatever activity says, as SessionActivity.awaiting reports it, its kind alone; null when SessionActivity.awaiting is null.
   */
  awaiting: {
    /**
     * SessionActivity.awaiting.kind for this session, by its rule. An OPEN enum (manifest.json's openEnums), as its twin is: a consumer MUST tolerate a value it does not recognise.
     */
    kind: 'plan' | 'workflow_step' | 'workflow_escalation';
  } | null;
  /**
   * The session's last run as SessionActivity.lastRun reports it, its outcome and failure reason alone; null when SessionActivity.lastRun is null.
   */
  lastRun: {
    /**
     * SessionActivity.lastRun.outcome for this session.
     */
    outcome: 'completed' | 'failed' | 'cancelled';
    /**
     * SessionActivity.lastRun.failureReason for this session, by its rule: the session's recorded reason, given only when it can describe nothing but this run (the run is the session's newest turn, did not complete, and the session's recorded outcome is this run's); null otherwise, and always null when the run completed.
     */
    failureReason: 'cancelled' | 'failed' | 'timeout' | 'never_started' | null;
  } | null;
}
/**
 * The one CreateSessionRequest shape used by every ingress surface (§10 Phase-3 milestone: 'atomic dedupe, one CreateSessionRequest').
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "CreateSessionRequest".
 */
export interface CreateSessionRequest {
  /**
   * A closed subset of Postgres session_spawn_source: the sources an ingress surface passes in this shape. POST /api/sessions accepts only 'web' and refuses any other value with 400. 'mcp' is never accepted here: the server sets it for a session created over MCP, never from a request. The narvi_create_session MCP tool sends 'web' here because it is the one value this route accepts, not as a statement of where the request came from: the server records 'mcp' from the MCP grant the call carries. Session.spawnSource, an open enum, lists every value a session can carry.
   */
  spawnSource: 'web' | 'slack' | 'linear' | 'github';
  title: string | null;
  /**
   * Initial prompt text; null to create the session without dispatching a first turn.
   */
  prompt: string | null;
  /**
   * Same shape as SESSION_CONFIG's repos (contracts/session-config/v1) — mirrored here, not $ref'd, since REST and SESSION_CONFIG are independently versioned contracts.
   *
   * @minItems 1
   */
  repos: [
    {
      name: string;
      url: string;
      /**
       * Null means create the session branch from the repo's default base branch.
       */
      branch: string | null;
    },
    ...{
      name: string;
      url: string;
      /**
       * Null means create the session branch from the repo's default base branch.
       */
      branch: string | null;
    }[]
  ];
  /**
   * Null means use the default model catalog entry.
   */
  modelId: string | null;
  /**
   * §8.8 (§29.8). Reasoning-effort override for this session's first turn; null means use the default. Required-nullable, mirroring modelId's own convention exactly -- valid values are owned per-model by OpenCode's own catalog `variants` maps (GET /api/models, this Step's own catalog endpoint), never a Narvi-side enum.
   */
  effort: string | null;
  planMode: boolean;
  /**
   * Optional ('plan mode, web', §12.2 item 3). Like pathScope/mockConfig below, this key is genuinely OPTIONAL (may be absent from the request body entirely) -- only meaningful when planMode is true: the model the eventual approval-dispatched IMPLEMENTATION turn should use, distinct from modelId (which names the PLAN turn's own model). Absent/null means 'use the default model catalog entry', the same convention modelId itself already establishes. Stored as sessions.build_model_id (migrations/000034_plan_mode.up.sql) -- a session-level, set-once value, unlike modelId/planMode which are per-turn (CreateTurnRequest does NOT carry this field: a 'request changes' turn never resubmits it).
   */
  buildModelId?: string | null;
  /**
   * Optional (§29.8), mirroring buildModelId's own optional-key convention exactly, one field over: the reasoning effort the eventual approval-dispatched IMPLEMENTATION turn should use, distinct from effort (which names the PLAN turn's own effort). Absent/null means 'use the default'. Stored as sessions.build_effort (migrations/000063_turn_session_effort.up.sql).
   */
  buildEffort?: string | null;
  /**
   * Optional (§43.8). A UUID the caller chooses for this one create request, so a retry cannot start a second session: 8-4-4-4-12 hexadecimal digits, in either case, both cases being one key; any other spelling is refused with 400. It is scoped to the authenticated user, one namespace across this route and the narvi_create_session MCP tool, and kept with the session it created (sessions.create_idempotency_key, migrations/000150). The same key sent again with the same request answers 200 with that session as it is now, and creates, audits and dispatches nothing. Requests are compared by what they ask for, not how their JSON is written: key order, whitespace, unknown fields, this key, and an optional field absent or given the value the route reads the same way (null, false, an empty list) make no difference. The same key with a different request is refused with 409, and so is a key whose session was started the other way (by this route when the call comes over MCP, or over MCP when it does not). Absent means no replay protection, exactly as before. The narvi_create_session MCP tool always sends one.
   */
  idempotencyKey?: string;
  /**
   * Optional ('builder epistemic pre-action check', §20.4), mirroring buildModelId's own optional-key convention exactly: this session's own override of the platform-wide default for the devil's-advocate pre-action check on its own (non-plan-mode) build turns. Absent/null means 'use platform.Config's own global default' (off, unless an operator has turned the default on) -- a non-null value always wins regardless of that default. Stored as sessions.epistemic_check_enabled (migrations/000066_builder_epistemic_check.up.sql). Session-scoped, not turn-scoped, exactly like buildModelId/buildEffort -- CreateTurnRequest does NOT carry this field.
   */
  epistemicCheckEnabled?: boolean | null;
  /**
   * Optional (row 10, 'domain: Environment scoping', §14.1). Absent or null means today's exact unscoped behavior, unchanged: no environments row is created and the session's environmentId/provenanceTag stay null. A non-empty list of sparse-checkout glob patterns creates a new, session-scoped Environment row (internal/domain/environment.ValidatePathScope validates each pattern; the first invalid pattern is rejected with 400 before any Postgres write). Unlike every other field on this DTO, this key is genuinely OPTIONAL (may be absent from the request body entirely), not merely nullable -- there is no separately-managed, ID-referenced Environment entity to reference here yet (see this schema's own top-level SCOPE NOTE above).
   */
  pathScope?: string[] | null;
  /**
   * Optional (row 27, 'mocking + contract drift', §14.3). Like pathScope above, this key is genuinely OPTIONAL (may be absent from the request body entirely) and independent of it -- an Environment can be path-scoped, mock-configured, both, or neither (§14.1: 'an optional path_scope ... and an optional mock_config'). Presence of this key in the request body -- even as {} with contractsPath absent/null -- means: mark this session's Environment mock_configured=true, and store a contracts path, resolved as literal "contracts/api" when contractsPath is absent/null, otherwise the caller's own exact value. Absence of this key entirely leaves mock_configured=false and contracts_path=NULL, today's exact behavior, unchanged. A non-empty pathScope is NOT required for mockConfig to be accepted -- either optional attribute alone is sufficient to create a new, session-scoped Environment row.
   */
  mockConfig?: {
    /**
     * Repo-relative path to the contract-driven mock spec directory (§14.3: 'a shared contracts/api/*.{yaml,json} spec'). Absent or null means the literal default "contracts/api"; a non-null value is stored verbatim, with no validation beyond what mockConfig's own containing object already requires.
     */
    contractsPath?: string | null;
  } | null;
  /**
   * Optional ('sandbox substrate: docker, egress policy, toolchain', §27.5). Deliberately stays OUT of this schema's own top-level required list (unlike planMode) so every existing caller that does not yet send this key keeps working unchanged -- mirrors capabilityRestricted's own precedent in the session-config schema, not planMode's. true creates (or attaches to) this session's own session-scoped Environment (like pathScope/mockConfig below) with docker_required=true -- refused up front, before any Postgres write, if the configured sandbox provider does not report DockerInSandbox support (internal/domain/environment.CheckSubstrateCapabilities, checked again independently at dispatch time).
   */
  docker?: boolean;
  /**
   * Optional (§27.6). Like pathScope/mockConfig above, this key is genuinely OPTIONAL (may be absent from the request body entirely) and independent of docker/pathScope/mockConfig -- presence alone (with mode/allowlist both required inside it, unlike this key itself) creates a session-scoped Environment carrying this egress_policy. mode "allowlist" is refused up front, before any Postgres write, if the configured sandbox provider does not report EgressPolicy support -- the SAME CheckSubstrateCapabilities check docker uses. The server-appended allowlist floor (CP host + this session's own git hosts) is never accepted from the caller here -- it is computed and appended fresh, every time a SessionConfig is assembled from the resulting Environment row, never merely validated against what this request supplied.
   */
  egressPolicy?: {
    mode: 'open' | 'allowlist';
    allowlist: string[];
  } | null;
  /**
   * Optional (technical plan §45.3). The agent runtime the session runs on, resolved once here and never changed (Session.runtime). Absent means the deployment's default runtime (NARVI_AGENT_RUNTIME_DEFAULT); naming the default is the same choice, and either needs no more than creating the session does. Naming any other runtime is an administrator's act: POST /api/sessions refuses it to any other role with 403, before anything is written and whether or not this deployment offers that runtime. A runtime this release does not know, or one this deployment does not offer (pi while NARVI_PI_DEFAULT_MODEL is unset), is refused with 422, as is a request the runtime cannot serve: plan mode on a runtime that does not declare plan_mode, or a modelId or buildModelId it cannot run (its catalogue does not list it, or it does not run its provider); a plan-mode session naming no buildModelId has the runtime's default model checked in its place. Nothing is written on any refusal. Every other ingress surface (Slack, Linear, GitHub, a sentinel fix) creates its sessions on the deployment's default, and an automation on its own runtime (Automation.runtime). A pattern, not an enum, as Session.runtime; this release's runtimes are opencode and pi.
   */
  runtime?: string;
}
/**
 * POST /api/sessions/:id/turns ('turn recovery', §8.7 'relaunch-and-resume: conversation id replay'). Enqueues a new turn on an EXISTING session -- mirrors CreateSessionRequest's own prompt/modelId/planMode fields exactly (same shape, not reinvented) for the turn's own dispatch-time inputs. Deliberately has NO 'resume'/'conversationId' field of its own: sessions.opencode_conversation_id (already persisted across turns, §3.3) is threaded into every dispatched Prompt automatically by the control plane's own dispatch logic, so a new turn on a session that already has one continues that same OpenCode conversation on a live or restored sandbox with no separate request field needed. A sandbox spawned fresh in place of a lost one holds no such conversation (§35.5): its first prompt names none and opens with a recap of the session's earlier turns instead.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "CreateTurnRequest".
 */
export interface CreateTurnRequest {
  /**
   * The turn's prompt text. Unlike CreateSessionRequest.prompt, this is required and non-null: this request's entire purpose is enqueuing one new turn, so there is no 'no turn' case to support here.
   */
  prompt: string;
  /**
   * Null means use the default model catalog entry -- same convention as CreateSessionRequest.modelId. The model the turn will run on, this one or the model a workflow step names in its place, is refused with 422 naming the runtime and the model when the session's runtime cannot run it (a closed catalogue that does not list it, a provider it does not run), and so is a plan-mode turn on a runtime that does not declare plan mode; nothing is written (technical plan §45.3).
   */
  modelId: string | null;
  /**
   * §8.8 (§29.8). Reasoning-effort override for this turn; null means use the default -- same convention and required-nullable shape as CreateSessionRequest.effort.
   */
  effort: string | null;
  planMode: boolean;
  /**
   * Optional ('uploads, blob storage & the in-sandbox download_file tool', §28.5). Genuinely OPTIONAL -- may be absent from the request body entirely, matching CreateSessionRequest.pathScope's own precedent, never merely an empty array. Each id must name a status='ready' upload artifact of THIS session -- validated at the turn-creation chokepoint; any unknown, foreign, or not-yet-ready id is refused with a structured 4xx before any turn is created. Absent (or an empty array) means no attachment block is rendered into the turn's own prompt -- a byte-for-byte no-op, not a degraded case.
   */
  attachmentIds?: string[];
}
/**
 * 201 response body for POST /api/sessions/:id/turns: the newly created turn's own id/status only -- callers already have the full session state via GET /api/sessions/:id or the WS stream, so this endpoint's own job is confirming the enqueue, not re-describing the whole session.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "CreateTurnResponse".
 */
export interface CreateTurnResponse {
  id: string;
  /**
   * Matches Postgres turn_status exactly (migrations/000005_turns.up.sql) -- always "pending" for a freshly created turn today, but modeled as the full enum for forward-compatibility rather than a literal, matching Session.status's own precedent above.
   */
  status: 'pending' | 'dispatched' | 'processing' | 'completed' | 'failed' | 'cancelled';
}
/**
 * Technical plan §45.3, §46.4: one turn of a session, as GET /api/sessions/{sessionID}/turns reads it -- what the turn was dispatched with (its model, effort and plan mode) and what ran it (its runtime and that runtime's version), each written once, at dispatch, and never reconstructed afterwards. Property names and nullability are TurnFacts', and so are the patterns of the two runtime properties, which the platform alone writes. It carries no content: never a prompt, a response or a step.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "SessionTurn".
 */
export interface SessionTurn {
  /**
   * The turn (turns.id). The control plane's synthetic execution_complete names a turn by this id, as its turn_id.
   */
  id: string;
  /**
   * Matches Postgres turn_status exactly (migrations/000005_turns.up.sql), like CreateTurnResponse.status. An OPEN enum (manifest.json's openEnums).
   */
  status: 'pending' | 'dispatched' | 'processing' | 'completed' | 'failed' | 'cancelled';
  /**
   * When the turn was created: the order the turns are listed in.
   */
  createdAt: string;
  /**
   * When the turn was first dispatched to a sandbox; a re-send keeps it. Null while the turn has not been dispatched, and for a turn that ended without ever being dispatched (refused at dispatch, cancelled or abandoned while pending).
   */
  dispatchedAt: string | null;
  /**
   * The messageId of the prompt the turn was last sent with (turns.dispatched_message_id, migration 000131): a re-send to another sandbox mints a new one and replaces it. The agent's prompt_received receipt names it as its promptMessageId. Null while the turn has not been dispatched, for a turn that ended without ever being dispatched, and for a turn dispatched before migration 000131.
   */
  dispatchedMessageId: string | null;
  /**
   * The model the turn was dispatched with, as the turn records it (turns.model_id): the id the request named, as typed, which no request validates against a pattern, so this property carries none. Null when the turn named none, unless the model router applied its pick to it (technical plan §50.5, enforcing; router.applied once it is dispatched): then the pick, the runtime's default left null.
   */
  modelId: string | null;
  /**
   * The reasoning effort the turn was dispatched with, as the turn records it (turns.effort); its values are the model's, not this schema's. Null when none was named.
   */
  effort: string | null;
  /**
   * True for a plan-mode turn (turns.plan_mode).
   */
  planMode: boolean;
  /**
   * The agent runtime the turn was dispatched to, recorded at dispatch (turns.runtime_name, migration 000190), TurnFacts.runtimeName's pattern. Null when the turn has not been dispatched or ended without being dispatched, or was dispatched before migration 000190, or by a control plane that predates it (during a rolling deploy, or after a rollback that keeps the columns): not recorded, never reconstructed.
   */
  runtimeName: string | null;
  /**
   * That runtime's version as the control plane pinned it at dispatch (turns.runtime_version, §45.3), never a version the sandbox reports, TurnFacts.runtimeVersion's pattern. Null whenever runtimeName is, and when no version was pinned for the runtime.
   */
  runtimeVersion: string | null;
  /**
   * OPTIONAL (technical plan §50.6): what the model router recorded of this turn at its first dispatch, absent when it recorded nothing (the trigger was off, or the turn has not been dispatched, or it was dispatched before the router existed). In shadow it never changes what the turn ran: compare pickModel with ranModel.
   */
  router?: TurnRouterRecord | null;
}
/**
 * What the model router recorded of one turn at its first dispatch (technical plan §50.6), written once: a re-send keeps it.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "TurnRouterRecord".
 */
export interface TurnRouterRecord {
  /**
   * The trigger when the turn was dispatched. An open enum.
   */
  mode: 'shadow' | 'enforcing';
  /**
   * Whether the turn ran on the router's pick, written onto the turn before it was dispatched: only in enforcing, for a turn naming neither model nor effort in a session considered while the trigger read enforcing and unchanged since, the pick's provider not resolving a person's own credential when the turn was dispatched. Always false in shadow.
   */
  applied: boolean;
  /**
   * session_pick: the turn named neither model nor effort and follows its session's pick (applied says whether it ran on it); explicit_choice: it named one and ran it; session_not_routed: its session was not routed, or was never considered; decided_in_shadow: the trigger read enforcing, but the session was considered while it did not (in shadow, or before the trigger last turned to enforcing), so the turn ran what it would have run without the router, pickModel recording what it would have picked; personal_credential: the trigger enforced the session, but the pick's provider resolved a person's own credential when the turn was dispatched (one added after the decision), so the turn ran what it would have run without the router, since the router never moves spend onto a person's account, pickModel recording the pick. An open enum.
   */
  reason: 'session_pick' | 'explicit_choice' | 'session_not_routed' | 'decided_in_shadow' | 'personal_credential';
  /**
   * For session_pick, decided_in_shadow and personal_credential, the session's pick, "provider/model"; null otherwise, or while the session is not decided yet.
   */
  pickModel: string | null;
  /**
   * The pick's effort; null for the runtime's default level, or no pick.
   */
  pickEffort: string | null;
  /**
   * The version the session was decided under (ModelRouterVersion.version); null when no version was active.
   */
  parametersVersion: string | null;
  /**
   * The model the turn was dispatched with, its own or the runtime's default the control plane knows; null when the runtime picks its own.
   */
  ranModel: string | null;
}
/**
 * GET /api/sessions/{sessionID}/turns (technical plan §45.3): the session's turns, oldest first (created_at, then id), behind the same gate as GET /api/sessions/{sessionID}. Bounded by platform.MaxTurnsListed: past it the response holds the newest MaxTurnsListed turns, still oldest first, and truncated is true.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListSessionTurnsResponse".
 */
export interface ListSessionTurnsResponse {
  turns: SessionTurn[];
  /**
   * True when the session has more turns than platform.MaxTurnsListed, and the oldest are left out.
   */
  truncated: boolean;
}
/**
 * GET /api/sessions/{sessionID}/turns/{turnID}/steps (technical plan §52.3): the manifest of each model step of the turn, as the pi adapter recorded it -- what was in the step's request, unit by unit, and the decision it took, with no text. Behind the same gate as GET /api/sessions/{sessionID}: whoever may read the session may read its steps. Ordered by lane (the main lane, null, first, then each sub-task lane by id) and by index. Presence is served as each step's delta (entered and left), the way it is stored, so a turn's response grows with its units rather than with steps times units; a reader folds a lane's deltas in index order, a rebased step replacing the listing. Bounded by platform.MaxTurnStepsListed: past it the response holds the first MaxTurnStepsListed steps and truncated is true. A turn on a runtime that records no manifest (OpenCode) has no step here, and trace says so.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListTurnStepsResponse".
 */
export interface ListTurnStepsResponse {
  steps: TurnStep[];
  /**
   * True when the turn has more recorded steps than platform.MaxTurnStepsListed, and the last are left out.
   */
  truncated: boolean;
  /**
   * Technical plan §52.1: whether the session's runtime records a manifest for each model step. declared: it declares the decision_trace capability (pi), so a model step with no manifest here was not recorded (a turn run before tracing, or an event lost). not_declared: it does not (OpenCode), and none of the turn's steps is ever here; the turn ran all the same, since tracing is never a reason to refuse one. A pattern, not an enum: a later value is read, never refused.
   */
  trace: string;
}
/**
 * Technical plan §52.3: one model step's manifest (turn_step_manifests). Every digest of content it held arrived as a hex sha256 and was stored as an HMAC under the deployment's trace key, or dropped when no key was configured (keyed false).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "TurnStep".
 */
export interface TurnStep {
  /**
   * The step's id, the key turn_step_costs uses for its cost.
   */
  stepId: string;
  /**
   * The sub-task lane's id, or null for the turn's main lane.
   */
  lane: string | null;
  /**
   * The step's position in its lane, from 1.
   */
  index: number;
  /**
   * recorded, or missing: the runtime opened the step with no request recorded for it, and its listing is empty, never guessed. A pattern, not an enum: a reader shows a value it does not know as is.
   */
  capture: string;
  /**
   * Whether the request was cut into labelled spans.
   */
  segmented: boolean;
  /**
   * True when entered is the step's full listing; false when entered and left are a delta against the lane's previous step.
   */
  rebased: boolean;
  /**
   * Whether this step's listing can be rebuilt: false when the lane has no rebased step before it, or a step is missing since the last one. An incomplete listing is never presented as whole.
   */
  complete: boolean;
  /**
   * The units that entered at this step, or the full listing when rebased.
   */
  entered: TurnStepUnit[];
  /**
   * The ordinals of the units that left at this step.
   */
  left: number[];
  /**
   * The step's decision: one action per tool call, normalised, as a multiset; one respond action when the step called no tool.
   */
  decision: TurnStepAction[];
  /**
   * Whether digests of content were keyed with the trace key; false means they were dropped (no key configured).
   */
  keyed: boolean;
  /**
   * The id of the trace key the step was keyed with; null when unkeyed. Two steps keyed under different keys are never compared.
   */
  keyId: string | null;
  /**
   * The model that answered, as the response named it.
   */
  responseModel: string | null;
  /**
   * The effort the provider applied.
   */
  effort: string | null;
  /**
   * Why the response stopped.
   */
  stopReason: string | null;
  /**
   * The provider reported transforming the request's input.
   */
  inputTransformed: boolean;
  /**
   * The request declared a tool the provider executes itself.
   */
  serverTools: boolean;
  /**
   * The hex sha256 of the request's bytes.
   */
  payloadSha256: string | null;
  /**
   * The request's size in bytes.
   */
  payloadBytes: number | null;
  /**
   * When the control plane recorded the manifest.
   */
  recordedAt: string;
}
/**
 * Technical plan §52.3: one span of a step's request with one origin. Its kind is one of runtime_prompt, narvi_instructions, tool_declarations, skill_listing, skill_body, skill_file, instruction_file, adr, file, turn_prompt, tool_result, subagent_result, assistant, thinking or background; a pattern, not an enum, so a later kind is shown as is.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "TurnStepUnit".
 */
export interface TurnStepUnit {
  /**
   * The unit's number in its lane's listing.
   */
  ordinal: number;
  kind: string;
  /**
   * A path relative to its repository, a skill's name, a section's name, or a tool's name and call id; a path is kept in clear.
   */
  origin?: string;
  /**
   * The repository a file belongs to.
   */
  repo?: string;
  /**
   * A git blob or tree id, a hex sha256 of pi's or Narvi's own text, or, for content (a tool's result, a sub-agent's answer, the turn's prompt), an HMAC under the trace key; absent for content when unkeyed.
   */
  version?: string;
  /**
   * Only part of the file was read.
   */
  partial?: boolean;
  /**
   * Recognised in a bash command by the read heuristic.
   */
  heuristic?: boolean;
}
/**
 * Technical plan §52.3: one tool call of a step, normalised by its class (read, search, list, edit, write, execute, delegate, other, or respond for a step with no call; a pattern, not an enum) and its target. Two decisions are the same at the exact level when their actions match in every field but heuristic, and at the class level when their classes and paths match.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "TurnStepAction".
 */
export interface TurnStepAction {
  class: string;
  /**
   * The path the call named, relative to the workspace when inside it.
   */
  path?: string;
  /**
   * An executed command's program, or other.
   */
  program?: string;
  /**
   * A sub-agent's type, or another tool's name, or other.
   */
  tool?: string;
  /**
   * A read recognised in a bash command.
   */
  heuristic?: boolean;
  /**
   * The HMAC, under the trace key, of the call's free text (its command line, edit, content, search pattern, sub-agent prompt or other input); absent when unkeyed.
   */
  hmac?: string;
}
/**
 * GET /api/decision-trace/units (technical plan §52.7): each unit's presence across the deployment's sessions, by origin then version, folded from the step manifests of the newest turns. Gated by authz.ActionViewAnalytics (every role). Optional query parameters: repo (owner/name), the sessions one of whose repositories it is; kind, the units of that kind alone. Only units whose origin outlives one request are counted (runtime_prompt, narvi_instructions, tool_declarations, skill_listing, skill_body, skill_file, instruction_file, adr, file), so every version served is a git id or a sha256 of platform text, never a keyed digest of content. Bounded: the newest platform.MaxDecisionTraceTurnsFolded turns of the scope at most, whole, while their manifests stay within platform.MaxDecisionTraceStepsFolded; at most platform.MaxDecisionTraceOriginsListed origins, the most present first, each with at most platform.MaxDecisionTraceVersionsListed versions, the most recently seen first. No influence is measured here.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "DecisionTraceUnitsResponse".
 */
export interface DecisionTraceUnitsResponse {
  coverage: DecisionTraceCoverage;
  /**
   * The turns folded, on any runtime.
   */
  turns: number;
  /**
   * When the oldest turn folded was created; null when no turn was.
   */
  since: string | null;
  /**
   * True when the scope holds older turns than those folded, left out by the bound on turns or on manifests.
   */
  truncated: boolean;
  /**
   * The origins, by the steps they were in (most first), then by when they were last seen (latest first), then by kind, repository and origin.
   */
  origins: DecisionTraceOrigin[];
  /**
   * Every origin the turns folded held; origins lists the first platform.MaxDecisionTraceOriginsListed of them.
   */
  originCount: number;
}
/**
 * Technical plan §52.7: what the presence counts are over, among the steps of the turns folded.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "DecisionTraceCoverage".
 */
export interface DecisionTraceCoverage {
  /**
   * Every step of the turns folded, on any runtime: those with a manifest and those with a cost and no manifest (OpenCode's, which records none).
   */
  steps: number;
  /**
   * Those with a manifest.
   */
  traced: number;
  /**
   * Those whose listing the counts read: a manifest whose request was recorded and segmented and whose listing could be rebuilt. A missing capture, an unsegmented request, a listing whose lane lacks a step, and the manifests of a turn past platform.MaxTurnStepsListed are traced and not folded.
   */
  folded: number;
  /**
   * folded over steps, from 0 to 1; null when there is no step.
   */
  share: number | null;
}
/**
 * Technical plan §52.7: one origin (a kind, a repository for a file, and a path, a skill's name, a section's name or a tool's name), its presence over all its versions, and each version's.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "DecisionTraceOrigin".
 */
export interface DecisionTraceOrigin {
  /**
   * The units' kind; a pattern, not an enum, so a later kind is shown as is.
   */
  kind: string;
  /**
   * The repository a file belongs to, as its manifest named it.
   */
  repo?: string;
  /**
   * A path relative to its repository, a skill's name (and a file's path in it), a section's name or a tool's name.
   */
  origin?: string;
  /**
   * The steps folded whose context held it.
   */
  steps: number;
  /**
   * The turns those steps belong to.
   */
  turns: number;
  /**
   * The sessions those turns belong to.
   */
  sessions: number;
  /**
   * The steps it entered at: held by the step and not by the step before it in its lane, or by a lane's first step. A step after one whose request was not seen is never counted as an entry, since the unit may have entered at either.
   */
  entered: number;
  /**
   * When the earliest of those steps was recorded.
   */
  firstSeen: string;
  /**
   * When the latest of those steps was recorded.
   */
  lastSeen: string;
  /**
   * Every version seen; versions lists the first platform.MaxDecisionTraceVersionsListed of them.
   */
  versionCount: number;
  /**
   * The versions, by when they were last seen (latest first), then by the steps they were in, then by version.
   */
  versions: DecisionTraceVersion[];
}
/**
 * Technical plan §52.7: one version of an origin and its presence.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "DecisionTraceVersion".
 */
export interface DecisionTraceVersion {
  /**
   * A git blob or tree id, or a sha256 of pi's or Narvi's own text; absent when the manifest named none (a file too large to hash).
   */
  version?: string;
  /**
   * The steps folded whose context held it.
   */
  steps: number;
  /**
   * The turns those steps belong to.
   */
  turns: number;
  /**
   * The sessions those turns belong to.
   */
  sessions: number;
  /**
   * The steps it entered at: held by the step and not by the step before it in its lane, or by a lane's first step. A step after one whose request was not seen is never counted as an entry, since the unit may have entered at either.
   */
  entered: number;
  /**
   * When the earliest of those steps was recorded.
   */
  firstSeen: string;
  /**
   * When the latest of those steps was recorded.
   */
  lastSeen: string;
}
/**
 * §6.2: per-participant, hashed at rest, short-lived (expiresAt states when; mint one right before each connection), minted via POST /api/sessions/:id/ws-token.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "WSTokenResponse".
 */
export interface WSTokenResponse {
  token: string;
  expiresAt: string;
}
/**
 * GET /api/sessions/:id/events (§6.3). The envelope of client-ws/v1's FetchHistoryResponse (events, nextCursor), read through the same event-store query fetch_history uses, except that it deliberately omits FetchHistoryResponse's required sandbox: the sandbox row a fetch_history reply carries is a WS concern, what keeps an open page's sandbox status current after a sandbox_status broadcast. A REST caller reads a session's sandbox status from GET /api/sessions/:id/status (SessionActivity.sandboxStatus).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "EventsResponse".
 */
export interface EventsResponse {
  events: {
    [k: string]: unknown;
  }[];
  /**
   * Null when there are no more pages.
   */
  nextCursor: string | null;
}
/**
 * GET /api/sessions/:id/artifacts (§6.3). Unbounded (no pagination) -- this list is expected to stay small. Each element's own status/failureReason fields (§28.6) are additive here too, loosely typed like every element in this array already was -- see MintUploadResponse/ConfirmUploadResponse below for the strictly-typed upload-specific shapes this schema DOES pin.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ArtifactsResponse".
 */
export interface ArtifactsResponse {
  artifacts: {
    [k: string]: unknown;
  }[];
}
/**
 * POST /api/sessions/:id/uploads (§28.4/§28.5): declares the file about to be uploaded. The control plane checks sizeBytes against MaxUploadBytes/MaxSessionUploadBytes and returns a presigned PUT URL; an over-limit request is refused with a structured 4xx and no artifact row is created. The sandbox-bearer twin of this same mint (POST /sessions/{sessionID}/uploads, outside /api and outside auth.Middleware) accepts an IDENTICAL JSON body shape but is deliberately not itself modeled here: contracts/rest is this codebase's browser-facing (/api) surface only -- every other sandbox-bearer endpoint (scm-credentials, snapshot, review/verdict, provider-credentials) has always used a plain, un-schema'd Go struct instead of a contracts/rest definition, and this endpoint follows that same established precedent.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "MintUploadRequest".
 */
export interface MintUploadRequest {
  filename: string;
  contentType: string;
  sizeBytes: number;
}
/**
 * 201 response to MintUploadRequest (§28.4): a presigned PUT URL, its own expiry, and the exact headers the uploader must send with the PUT for the signature to verify (ports.PresignedURL.Headers, forwarded verbatim -- e.g. Content-Type).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "MintUploadResponse".
 */
export interface MintUploadResponse {
  uploadId: string;
  putUrl: string;
  headers: {
    [k: string]: string;
  };
  expiresAt: string;
}
/**
 * Response to POST /api/sessions/:id/uploads/:uploadId/complete (§28.4/§28.6): tells the caller the RECORDED outcome -- the artifacts row and its broadcast/persisted event are the durable truth regardless of what this response says (§28.6: 'the confirm response tells the agent honestly whether verification passed... while the row and the event already carry the truth regardless'). Idempotent: a retried confirm of an already-resolved row returns this SAME recorded outcome, never re-verifies, never double-appends.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ConfirmUploadResponse".
 */
export interface ConfirmUploadResponse {
  /**
   * Matches Postgres artifact_status exactly, restricted to the two terminal outcomes confirm itself can ever report (never 'pending').
   */
  status: 'ready' | 'failed';
  /**
   * Matches Postgres artifact_failure_reason exactly. Null when status is 'ready'.
   */
  failureReason: 'size_exceeded' | 'quota_exceeded' | 'verification_failed' | 'abandoned' | null;
}
/**
 * One linked-identity row's own REST wire shape (§13.2/§13.3 members API) -- returned both standalone (POST/DELETE .../identities) and nested inside Member.identities. provider/linkedVia enums match the Postgres identity_provider/identity_linked_via enums (migrations/000003_identities.up.sql) exactly.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "Identity".
 */
export interface Identity {
  id: string;
  /**
   * Matches Postgres identity_provider exactly.
   */
  provider: 'github' | 'slack' | 'linear' | 'google' | 'oidc';
  externalId: string;
  /**
   * Matches Postgres identity_linked_via exactly.
   */
  linkedVia: 'auto_email' | 'prompt' | 'admin';
  createdAt: string;
}
/**
 * One member's own REST wire shape -- role + every identity currently linked to them (§13.3: 'linked identity chips'). role matches the Postgres user_role enum exactly. Every endpoint that returns a Member (ListMembers, UpdateMemberRole) populates identities with the target's own actual currently-linked identities -- never null, empty only when the member genuinely has none linked.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "Member".
 */
export interface Member {
  id: string;
  email: string;
  displayName: string;
  /**
   * Matches Postgres user_role exactly.
   */
  role: 'admin' | 'maintainer' | 'member' | 'viewer';
  disabled: boolean;
  createdAt: string;
  identities: Identity[];
}
/**
 * One still-present identity_link_prompts row's own REST wire shape -- deliberately carries NO nonce/nonce hash (a bearer secret, never surfaced over this read endpoint), just enough for an admin-facing view to show 'someone from Slack/Linear is waiting to connect their account' (§13.2: 'pending-link state'). provider matches the Postgres identity_provider enum exactly.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PendingLinkPrompt".
 */
export interface PendingLinkPrompt {
  /**
   * Matches Postgres identity_provider exactly.
   */
  provider: 'github' | 'slack' | 'linear' | 'google' | 'oidc';
  externalId: string;
  expiresAt: string;
  createdAt: string;
}
/**
 * GET /api/members's own response body (§13.2/§13.3): every user with role/disabled and their own currently-linked identities, plus every system-wide still-pending link prompt.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListMembersResponse".
 */
export interface ListMembersResponse {
  members: Member[];
  pendingLinkPrompts: PendingLinkPrompt[];
}
/**
 * One audit_log row's own REST wire shape (migrations/000013_audit_log.up.sql).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "AuditLogEntry".
 */
export interface AuditLogEntry {
  id: string;
  /**
   * Null for a system/automation-attributed entry with no direct actor user.
   */
  actorUserId: string | null;
  action: string;
  resourceType: string;
  resourceId: string;
  /**
   * Arbitrary per-action JSON detail (audit_log.detail_json) -- always an object, defaults to {} at the DB layer. Modeled as an opaque raw-JSON passthrough (goJSONSchema -> encoding/json.RawMessage), not a decoded map[string]interface{}, so the response byte stream reproduces the stored jsonb verbatim -- a decode-into-map-then-re-marshal step would risk silently converting any integer beyond 2^53 to a lossy float64 (audit finding: LOW, decode-then-re-encode precision loss). This is still validated as a JSON object at the handler layer (members.go's own ListAuditLog) before being accepted verbatim -- see that handler's own doc comment on the per-row degrade-gracefully behavior for a malformed legacy row.
   */
  detail: {
    [k: string]: unknown;
  };
  correlationId: string | null;
  createdAt: string;
}
/**
 * GET /api/audit-log's own response body.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListAuditLogResponse".
 */
export interface ListAuditLogResponse {
  entries: AuditLogEntry[];
}
/**
 * PATCH /api/members/{userID}/role's own request body. role is deliberately modeled as an unconstrained string, not an enum matching user_role -- it is validated against that closed set at the application layer instead (members.go's own validRoles map), so an unrecognized value surfaces the handler's own specific 'unrecognized role' 400 rather than a generic schema-decode error.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "UpdateMemberRoleRequest".
 */
export interface UpdateMemberRoleRequest {
  /**
   * One of admin/maintainer/member/viewer at the application layer (matches Postgres user_role); not enforced here, see this shape's own description.
   */
  role: string;
}
/**
 * POST /api/members/{userID}/identities's own request body. provider is deliberately modeled as an unconstrained string, not an enum matching identity_provider, for the same reason UpdateMemberRoleRequest.role is: application-layer validation (members.go's own validProviders map) owns the closed set and its own 'unrecognized provider' 400 message.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "LinkMemberIdentityRequest".
 */
export interface LinkMemberIdentityRequest {
  /**
   * One of github/slack/linear/google/oidc at the application layer (matches Postgres identity_provider); not enforced here, see this shape's own description.
   */
  provider: string;
  externalId: string;
}
/**
 * One plan-mode VERSION's own REST wire shape (migrations/000034_plan_mode.up.sql), returned by GET /api/sessions/:id/plans (audit finding M3, completeness: §8.1 shipped approve/reject with no way for a web client to ever discover a planId to approve). Deliberately omits turnId and slack_channel_id/slack_message_ts, both present on the underlying plans row: turnId is an internal linkage to the producing turn's own event stream, never itself surfaced (the plan-mode UI needs what that stream CONTAINS -- content below -- never the linkage id itself); slack_channel_id/slack_message_ts (migrations/000035_plan_mode_cross_channel.up.sql) are Slack cross-channel-notify plumbing that should never leak into a REST response, mirroring PlanActionResponse's own equally minimal shape below. content (the plan-mode UI, §12.2 item 3) closes the gap this description used to name as out of scope ("not needed for a client whose job here is discovering/approving a planId") now that a client's job here also includes RENDERING the plan: the producing turn's own final streamed assistant text, best-effort recovered server-side by the SAME bounded event-log scan internal/domain/plan.ExtractContent already provides for the Slack/Linear cross-channel notifiers (internal/app/sessionactor/planapprovalcontent.go), just windowed per plan VERSION here (bounded above by the NEXT turn dispatched in this session, if any, so an already-decided plan's content is never contaminated by a later turn's own streamed text) rather than only ever the just-completed turn. content is ALWAYS present and is always the model's own freeform prose, verbatim, rendered as plain text by the client (never markdown-parsed) -- exactly like every other model-authored string this schema carries -- and never stops being computed once structured (below) exists: structured is additive, never a replacement. structured (§12.2 item 3's own 'numbered steps with file refs, scope estimate' shape, internal/domain/plan.ExtractStructured) is the SAME content string's own machine-recovered structure, present only when the producing turn emitted a valid ```plan-steps block and null otherwise -- covering, identically and deliberately, every plan that predates this field, any plan whose model never attempted one, and one that attempted and failed validation: none of these is a distinguishable 'real zero', because there is no honest partial rendering for any of them beyond content's own prose (see ExtractStructured's own doc comment for the full reasoning, including why a genuinely empty steps array is folded into this SAME null case rather than kept as a distinct empty-but-real structured value). A client renders structured as a numbered list when present, and content as plain prose otherwise -- both fields are model-authored and attacker-influenceable, so title/description/fileRefs entries get the SAME plain-text-only treatment content itself always has.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "Plan".
 */
export interface Plan {
  id: string;
  sessionId: string;
  /**
   * 1-based, monotonically increasing per session (internal/domain/plan.NextVersion) -- v1 is the first plan proposed, v2 a 'request changes' revision, and so on.
   */
  version: number;
  /**
   * Matches Postgres plan_status exactly (migrations/000034_plan_mode.up.sql).
   */
  status: 'awaiting_approval' | 'approved' | 'rejected' | 'superseded';
  /**
   * The model that produced this plan version, copied from the producing turn's own model_id AT CREATION TIME (migrations/000034_plan_mode.up.sql's own doc comment on plan_model_id). Null means that turn had no explicit model id (the default model catalog entry).
   */
  planModelId: string | null;
  createdAt: string;
  /**
   * Null while status is 'awaiting_approval'; set the moment a decision (approve/reject, from any entry point) is recorded. goJSONSchema forces the literal *time.Time type (rather than go-jsonschema's own default generated named-pointer-type wrapper, e.g. PlanModelId's own PlanPlanModelId *string above): a NAMED type whose underlying type is *time.Time (e.g. 'type PlanDecidedAt *time.Time') does NOT inherit time.Time's own UnmarshalJSON/MarshalJSON method set in Go (methods attach to the exact named type they're declared on, never promoted across a distinct named-pointer-type indirection), so encoding/json falls through to its generic struct decoder and fails on a date-time STRING value with 'cannot unmarshal string into Go struct field ... of type time.Time' -- this is the first nullable date-time field this schema has ever needed (no prior nullable-date-time property existed to surface this), caught by this batch's own new Plan round-trip test.
   */
  decidedAt: string | null;
  /**
   * The user who decided this plan's verdict. Null while status is 'awaiting_approval', or for a decision attributed to no direct human user.
   */
  decidedBy: string | null;
  /**
   * Best-effort, server-extracted plan text (see this DTO's own top doc comment) -- never empty: falls back to a fixed, honest placeholder (internal/domain/plan.ContentFallbackText) when no token event could be recovered for this version's own window, mirroring planContentFallbackText's pre-existing identical fallback for the Slack/Linear notifiers. Model-authored freeform prose -- render as plain text only, never markdown-parsed, matching every other model-authored string this schema carries.
   */
  content: string;
  /**
   * §12.2 item 3's own structured plan document -- content's own machine-recovered structure (internal/domain/plan.ExtractStructured), present only when the producing turn emitted a valid ```plan-steps block; null covers every other case identically (see this DTO's own top doc comment for the full enumeration and why they are deliberately not distinguished). A client that gets null renders content in prose instead -- structured never replaces content, which is always present regardless.
   */
  structured: {
    /**
     * Always at least one step in a non-null structured value -- ExtractStructured folds a genuinely empty steps array into the SAME null case as no structure at all, so this array is never empty here.
     *
     * @minItems 1
     */
    steps: [PlanStep, ...PlanStep[]];
    /**
     * A short, non-empty, model-authored free-text summary of the plan's overall size (the mockup's own '6 files · 2 migrations' line, docs/design/mockups.html) -- plain text only, like every other model-authored string here.
     */
    scopeEstimate: string;
  } | null;
  /**
   * The cut this plan's text carries, when it is a frame the sandbox-agent cut on its way to the control plane (technical plan §6.1): kept, the bytes of the plan's text kept, and total, its whole length, both in UTF-8 bytes of the unescaped text; both -1 when the frame carried a cut this server could not read. Read from the frames content is read from (internal/domain/plan.FinalText's cut report), never from content's text, which ends with the cut's marker line, '[text cut at <kept> of <total> bytes on its way from the sandbox]', and which a client may shorten for display. A plan with a cut cannot be approved: POST /api/sessions/{sessionID}/plans/{planId}/approve answers 409 with the reason, and a client shows that reason where Approve would be, keeping Request changes and Reject. Null when the text is whole, and for a plan whose content comes from its approval snapshot (plan_documents), which records none: such a plan was approved whole.
   */
  cut: {
    kept: number;
    total: number;
  } | null;
}
/**
 * One numbered step of a Plan's own structured document (§12.2 item 3: 'numbered steps with file refs') -- internal/domain/plan.Step's wire shape. Every field is model-authored, attacker-influenceable prose or a repository-relative path string; a client renders all three as plain text only (title/description) or inert text (fileRefs, never a clickable/navigable link built from an unvalidated path), never markup, matching content's own established discipline.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PlanStep".
 */
export interface PlanStep {
  title: string;
  description: string;
  /**
   * Repository-relative file paths this step touches, as reported by the model -- possibly empty (a step that has not yet named specific files), never null. Not validated against the repository's real tree or resolved to a link server-side: display-only, like FilesChanged elsewhere in this schema.
   */
  fileRefs: string[];
}
/**
 * GET /api/sessions/:id/plans's own response body (audit finding M3, completeness) -- every plan VERSION for the session, ordered by version, so a web client can render v1->v2 history and find the currently awaiting_approval version's own id to approve/reject. Deliberately minimal: no pagination (a session's own plan history is expected to stay small, matching ArtifactsResponse's own identical 'unbounded' precedent above) and no new WS/event notification on plan creation -- later Steps (decision inbox, plan-mode UI) are already planned to build richer surfaces; this endpoint only closes the discoverability gap.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListPlansResponse".
 */
export interface ListPlansResponse {
  plans: Plan[];
}
/**
 * 200 response body for POST /api/sessions/:id/plans/:planId/approve and its reject twin (§12.2 item 3) -- promoted from a hand-written Go struct (internal/adapters/inbound/httpapi/planapprove.go's own planActionResponse) now that GET .../plans above gives this same area a real DTO-consuming sibling endpoint, the exact condition that struct's own doc comment named as the trigger to eventually promote it.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PlanActionResponse".
 */
export interface PlanActionResponse {
  planId: string;
  /**
   * The plan's own real, current status after this call -- always 'approved' on a winning approve and 'rejected' on a winning reject in practice (a losing/conflicting call never reaches this response body at all, see DecidePlanOnTx's own doc comment), but modeled as the full plan_status enum for forward-compatibility rather than a literal, matching CreateTurnResponse.status's own identical precedent above.
   */
  status: 'awaiting_approval' | 'approved' | 'rejected' | 'superseded';
  /**
   * The newly enqueued implementation turn's id, set iff this call was ApprovePlan and it won. Always null for RejectPlan (reject never dispatches a new turn).
   */
  turnId: string | null;
}
/**
 * 202 response body for POST /api/sessions/{sessionID}/stop (technical plan §3.3): a person's request to stop a session and every session it started, accepted and written as data. No request body. Accepted is not done: every turn open at the request is flagged, and the session's actor cancels each through §3.3's own cancel transition -- a pending one at once, a running one once the sandbox's own stop, or the grace after it (StopGrace, 30s), ends it -- also while its sandbox is still delivering an earlier turn's push and pull request, and nothing is pushed for it. What waits for such a delivery is the replacement of that sandbox, for at most MCPStatusDeliveryWindow (10 minutes), and a turn created meanwhile waits with it. Turns created after the request run normally. Read GET /api/sessions/{sessionID}/status to see the session settle. Repeating the request is not a no-op: it flags whatever is open at that moment -- a turn created since the first request too, which then stops -- writes its own audit row, and answers its own requestedAt.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "StopSessionResponse".
 */
export interface StopSessionResponse {
  /**
   * The session named in the path.
   */
  sessionId: string;
  /**
   * When this request was made. A repeated request answers its own instant, later than the one before, and the session's scheduled work that would create a turn with no new input (a re-review) is then disarmed up to it, including what was scheduled since the earlier request. A person's next act that sets the session going again clears the stop: a turn they create, their approval of its plan, or their approval or revision of a workflow step awaiting their decision.
   */
  requestedAt: string;
  /**
   * Every session this request reached and stopped: the session named in the path first, then every session it started, recursively (children, then their children), in the order the walk reached them. A child whose creation raced the request is either listed here or was refused.
   */
  reachedSessionIds: string[];
  /**
   * How many turns were pending, dispatched or processing across every reached session when the request was written -- the turns it flagged to be cancelled. 0 when nothing was running; the request still stands, refusing new child sessions until a person resumes the session.
   */
  openTurns: number;
}
/**
 * Request body for POST /sessions/:id/review/verdict ('server-side verdict', §8.2/§5.2) -- the verdict-posting tool's own typed-fields call, validated server-side (internal/domain/reviewpost.ValidateVerdictInput). Mirrors internal/domain/review.Verdict's own fields exactly, EXCEPT Shippable itself, which this endpoint always recomputes server-side (review.ComputeShippable) and NEVER accepts from a caller -- see that package's own Verdict.Shippable doc comment (verdict.go) for why. factCheck/factCheckKilled and counterReview are §26.4's own additions (§26.4/§26.6, 'review deep path: adversarial counter-review + readout measurement') -- see those two properties' own doc comments below.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PostReviewVerdictRequest".
 */
export interface PostReviewVerdictRequest {
  /**
   * The reviewer's own overall risk, one of internal/domain/review.RiskLevel's three values. The server keeps it as the reported risk and derives the verdict's risk from it, raised to the highest severity among the pull request's open findings, never lowered (technical plan §26.2 as amended); the response's syncedLabel and formalReviewEvent follow the derived risk.
   */
  riskLevel: 'low' | 'medium' | 'high';
  /**
   * Matches internal/domain/review.PremiseState's own three values exactly.
   */
  premise: 'ok' | 'questionable' | 'not_a_pr';
  /**
   * Matches internal/domain/review.Tag's own fixed, closed vocabulary exactly -- an empty array is legal (the reviewer found no tagged area touched).
   */
  blastRadius: (
    'auth' | 'migrations' | 'contracts' | 'secrets' | 'infra' | 'public_api' | 'data_layer' | 'dependencies'
  )[];
  filesChanged: number;
  /**
   * Matches internal/domain/review.TestsCoverageState's own three values exactly.
   */
  testsCoverage: 'adequate' | 'insufficient' | 'skipped';
  /**
   * Matches internal/domain/review.DocsDriftState's own three values exactly.
   */
  docsDrift: 'none' | 'found' | 'skipped';
  /**
   * The MODEL's own self-report (internal/domain/review.ProposedShippable) -- advisory only, carried for audit/transparency, and structurally incapable of influencing the server-computed Shippable this endpoint returns (review.ComputeShippable's own signature does not accept it).
   */
  proposedShippable: 'auto' | 'needs_human' | 'block';
  /**
   * The agent's own free-text narrative explaining the verdict -- required, never re-parsed back out as structured data once posted (review/doc.go's own 'nothing here even imports a markdown parser, on principle' stance).
   */
  summary: string;
  /**
   * §8.2's own additive extension (§8.2/§17/§22.1): zero or more per-finding typed fields, alongside the verdict's own aggregate fields above. OPTIONAL -- absent/empty means this verdict reports no individual findings, exactly like every verdict posted before this Step. See internal/domain/reviewpost/finding.go's own doc comment for why identityHash is NEVER accepted here (server-computed only, from sentinelKind+filePath+description).
   */
  findings?: PostedFinding[];
  digest: Digest;
  /**
   * §26.4's own addition (§26.6, 'diff-only fact-check pass, both paths'): whether the primary reviewer's orchestration spawned the diff-only fact-check sub-task (§7.1's engine-native fan-out, no tool access) before posting this verdict. Matches internal/domain/reviewpost.FactCheckStatus's own two values exactly. REQUIRED UNCONDITIONALLY -- both paths, not merely deep, since the fact-check pass itself runs on every review regardless of depth. Never an input to the server-computed Shippable -- 'skipped' can only mean published findings were not additionally pruned of provably-wrong ones, never that a real defect went unverified (the deliberate, load-bearing difference from counterReview below).
   */
  factCheck: 'done' | 'skipped';
  /**
   * §26.4's own addition (§26.6): the count of findings the fact-check pass actually removed as provably wrong from the diff alone. REQUIRED UNCONDITIONALLY, alongside factCheck above -- MUST be 0 when factCheck is 'skipped' (a skipped pass, by construction, removed nothing; internal/domain/reviewpost.ValidateVerdictInput's own ErrFactCheckKilledOnSkip rejects any other combination).
   */
  factCheckKilled: number;
  /**
   * §26.4's own addition (§26.4, 'the deep path: adversarial counter-review'): whether the primary reviewer's orchestration spawned and adjudicated the counter-reviewer sub-task (§7.1's engine-native fan-out) before posting this verdict. One of 'done'/'skipped' when present, matching internal/domain/review.CounterReviewStatus's own two values -- deliberately modeled as an unconstrained nullable string here, not a schema-level enum (mirroring PostedFinding.sentinelKind's own identical precedent immediately above, itself mirroring UpdateMemberRoleRequest.role's precedent): null/absent is legal on every path (the light path never runs a counter-reviewer at all, §26.9), and the closed vocabulary plus the CONDITIONAL requirement (application-level REQUIRED whenever this session's own server-resolved review-depth is 'deep') are both enforced at the application layer (internal/domain/reviewpost.ValidateVerdictInput's own ErrInvalidCounterReview), which this JSON Schema cannot express (review-depth lives on the turn, not on this payload -- mirrors digest.archDecisions/stackRisks/unverifiedLimits' own identical conditional-requirement shape, §26.3. 'skipped' raises the server-computed Shippable floor to needs_human (review.CounterReviewFloor) -- the deliberate, load-bearing difference from factCheck above, which never raises anything.
   */
  counterReview?: string | null;
  /**
   * §26.6's amendment: the reviewer's report of the deep path's SECOND fact-check run, the diff-only pass over what the counter-review added, run after it and before publication -- 'done' or 'skipped' when present (internal/domain/reviewpost.ValidateVerdictInput's ErrInvalidAdditionsFactCheck), absent when the counter-review added nothing. Refused off the deep path (ErrCounterReviewAdditionOffDeepPath). Self-reported and recorded apart from factCheck, the first run. 'done' is necessary but never sufficient: an addition counts as checked only when the server also finds that run in the turn's own sub-task trace.
   */
  additionsFactCheck?: string | null;
  /**
   * §26.6's amendment: the count of counter-review additions the second fact-check run removed as provably wrong from the diff alone -- self-reported, and 0 or absent unless additionsFactCheck is 'done' (ErrAdditionsFactCheckKilledWithoutRun). Recorded apart from factCheckKilled.
   */
  additionsFactCheckKilled?: number | null;
  /**
   * §22.1.2's amendment: what this review states, after checking at its head, about findings its turn's already-answered block listed -- one entry per finding it found fixed, by the 12-character id the block shows it with. OPTIONAL: absent, null or empty states none, and a verdict is never refused for leaving it out. Refused (400) only when malformed (internal/domain/reviewpost.ValidateVerdictInput): an id that is not 12 lowercase hexadecimal characters, an outcome other than 'fixed', an id named twice, or more than 200 entries. The server never takes an identity from this field: each id is matched against the identities the turn was given (turns.review_given_findings, the reminded turn's for a reminder), and an id that names none of them, or two, is ignored and logged. A matched outcome is recorded in the verdict's finding history (review_verdict_findings.outcome); nothing that decides reads it yet: no status, standing, class, count or eligibility answer changes with it.
   */
  findingOutcomes?: PostedFindingOutcome[] | null;
}
/**
 * One finding's own typed fields, as posted by the verdict-posting tool call (§8.2 -- NEVER carries an identity hash (server-computed, internal/domain/reviewpost.ComputeFindingIdentity, never client-supplied -- the same 'don't trust the model with anything authoritative' discipline as PostReviewVerdictRequest.proposedShippable).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PostedFinding".
 */
export interface PostedFinding {
  /**
   * Null for an ordinary (non-sentinel) risk-map finding. One of 'coverage'/'docs_drift' when present (§17.1: only these two sentinels can ever trigger the sentinel-auto-fix flow) -- deliberately modeled as an unconstrained nullable string here, not a schema-level enum (mirroring UpdateMemberRoleRequest.role's own identical precedent): the closed vocabulary is enforced at the application layer (internal/domain/reviewpost.ValidateFindingInput), which owns the specific 'unrecognized sentinel kind' 400 message.
   */
  sentinelKind?: string | null;
  /**
   * Reuses review.RiskLevel's own three-tier vocabulary -- one finding's own severity, independent of the verdict's overall riskLevel.
   */
  severity: 'low' | 'medium' | 'high';
  filePath: string;
  /**
   * Informational only -- NEVER part of this finding's own identity hash, so a finding re-reported at a shifted line number is still recognized as the same finding (§22.1).
   */
  line?: number | null;
  description: string;
  /**
   * An optional unified-diff/patch text the apply-suggestion endpoint (§12.2 item 2) can attempt to apply.
   */
  suggestedFix?: string | null;
  /**
   * §26.6's amendment: the pass of the review that produced this finding -- 'primary' (the primary reviewer, put through the first fact-check run) or 'counter_review' (an addition the counter-reviewer surfaced on its own, deep path only, which the first fact-check run never saw). Optional in the schema; a value that is present must be 'primary' or 'counter_review' (internal/domain/reviewpost.ValidateVerdictInput's ErrInvalidFindingSource), and 'counter_review' is refused off the deep path (ErrCounterReviewAdditionOffDeepPath). An absent source is admitted in one case only: from a turn whose own stored prompt predates the source instruction (it carries no 'source' entry in its finding object), on a payload that reports no additionsFactCheck, a field only the current prompt names. The verdict body follows the review prompt, which is rendered once, when the turn is created, and re-sent as stored, so such a turn posts its findings without the field; its finding is stored with no source recorded -- read as neither primary nor an addition, exactly like a finding last published before sources were recorded. From any other turn an absent source is refused with 400, like a garbled one. Self-reported: the server records it as the payload states it (review_findings.reported_source). A 'counter_review' finding is published as checked only when the server finds, in the turn's own sub-task trace, a fact-check sub-task that started after the counter-review and completed; otherwise it is published marked unverified and counted apart.
   */
  source?: string | null;
  /**
   * Technical plan 26.1 (a finding's standing): what this finding's claim rests on that the reviewer could not read. OPTIONAL: absent or null when the claim rests on nothing of the kind. Such a finding keeps its severity, leaves the author's count of blocking findings and holds the pull request for a person instead (the could_not_read blocker); the author cannot settle it with another push. A kind outside the server's closed list, a blank reference or one over 512 bytes is refused.
   */
  couldNotRead?: FindingCouldNotRead | null;
  /**
   * Technical plan 26.1: what fails, from the closed, versioned list of defect classes the review instruction defines (version 1: input_validation, error_path, concurrency_ordering, authorization_identity, resource_bounds, data_integrity, contract_compatibility, test_only). Deliberately an unconstrained nullable string here, like sentinelKind and source: internal/domain/reviewpost.ValidateVerdictInput checks it against the list of the version the posting turn's own stored prompt carried, with its own 400 messages, and a later version may drop or split a class without a breaking change to this request. Required on a finding whose severity is medium or high when that prompt carried the class list (ErrMissingDefectClass); a value outside the list is refused on any finding (ErrInvalidDefectClass), and a coverage finding classed otherwise than test_only, or a docs_drift finding otherwise than contract_compatibility, is refused (ErrDefectClassSentinelMismatch). Absent is admitted from a turn whose prompt predates the list. The class is the reviewer's: the server never rewrites it, and it changes no severity, standing, count, verdict class or merge decision.
   */
  defectClass?: string | null;
  /**
   * Technical plan 26.1: how wide this finding's fix must be: 'local' (the cited place alone), 'pattern' (every place the same cause shows, which repairLocator finds) or 'rethink' (the approach itself). An unconstrained nullable string, checked by internal/domain/reviewpost.ValidateVerdictInput: required on a medium or high finding under the same condition as defectClass (ErrMissingRepairScope), any other value refused (ErrInvalidRepairScope). It instructs the author and changes no severity, standing, count, verdict class or merge decision.
   */
  repairScope?: string | null;
  /**
   * Technical plan 26.1: for a 'pattern' finding, the search or the symbol that finds every place the same cause shows (a grep pattern, a function or a type name); the server never runs it. Required, non-blank after trimming and placeholder stripping, when repairScope is 'pattern' (ErrPatternWithoutLocator); at most 512 bytes (ErrRepairLocatorTooLong). Dropped, not refused, beside another scope. Stored with placeholder tokens stripped and angle brackets escaped.
   */
  repairLocator?: string | null;
}
/**
 * What a finding's claim rests on that the reviewer could not read (technical plan 26.1): its kind and a reference saying exactly what. Named for what was not read, never 'unverified'. Sent by the reviewer on a posted finding, and served back on the review readout's finding.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "FindingCouldNotRead".
 */
export interface FindingCouldNotRead {
  /**
   * What kind of thing was not read. An open enum: the server refuses a kind it does not list on a posted finding, and a later kind is added without a MAJOR, so a consumer shows a kind it does not know as it arrives.
   */
  kind: 'other_repository' | 'dependency_source' | 'runtime_setting' | 'external_service';
  /**
   * Exactly what was not read: a repository and path, a module and version, a setting's name, a service's address. Non-blank after trimming and at most 512 bytes, or the posted finding is refused; stored with placeholder tokens stripped and angle brackets escaped.
   */
  reference: string;
}
/**
 * §26.1's own additive extension (§26.1, 'review digest: verdict as merge readout'): the merge-readout's typed content -- 'what this PR does', architecture choices, and risks to the stack -- that fronts the rendered verdict, ahead of the pre-existing findings/coverage/docs-drift content (now collapsed into an appendix, internal/domain/reviewpost.RenderVerdictComment). Extended by §26.2 (§26.2, 'description adequacy + graduated remediation') with descriptionAdequacy/adequacyExplanation/proposedBody below, and by §26.3 (§26.3, light/deep review-depth triage) with a CONDITIONAL requirement on three more fields. REQUIRED on the request as a whole (unlike findings above): summary/descriptionAdequacy/adequacyExplanation within it are ALWAYS hard-required (internal/domain/reviewpost.ValidateVerdictInput); archDecisions/stackRisks/unverifiedLimits are requested on every review (the review-turn prompt asks the agent to fill them, internal/domain/review.RenderTurnPrompt) and are ADDITIONALLY hard-required -- rejected when empty/blank -- whenever this session's own review-depth routing decision (turns.review_depth, resolved server-side, never a field on this request body) is 'deep'. This JSON Schema cannot express that condition itself (review-depth lives on the turn, not on this payload) -- see ValidateVerdictInput's own doc comment (validate.go) for the exact, application-level enforced rule. proposedBody remains requested but never required, on every path.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "Digest".
 */
export interface Digest {
  /**
   * 'What this PR does' -- 2-4 sentences written FROM THE DIFF, never copied from the PR's own title/body (untrusted input, §5.2). Distinct from the top-level summary above (this request's own pre-existing free-text narrative explaining the VERDICT) -- see internal/domain/reviewpost.Digest's own doc comment for the full 'why two summaries' explanation.
   */
  summary: string;
  /**
   * Zero or more structural decisions the diff makes -- schema-optional at this JSON Schema level (absent/empty always decodes fine), but application-level REQUIRED (at least one entry with real, non-blank content) whenever this session's own server-resolved review-depth is 'deep' (§26.3) -- see this object's own description, and internal/domain/reviewpost.ValidateVerdictInput's own doc comment, for the exact conditional rule this schema alone cannot express.
   */
  archDecisions?: ArchDecision[];
  /**
   * Free-text prose: coupling and deployment risks (migrations, multi-phase deploys, image rebuilds) and reversibility -- rendered alongside the verdict's own existing blastRadius. Schema-optional; application-level REQUIRED non-blank on a 'deep' review-depth turn, mirroring archDecisions above (§26.3).
   */
  stackRisks?: string | null;
  /**
   * Free-text prose: what was explicitly NOT verified (honest limits). Schema-optional; application-level REQUIRED non-blank on a 'deep' review-depth turn, mirroring archDecisions above (§26.3).
   */
  unverifiedLimits?: string | null;
  /**
   * §26.2's own addition (§26.2): the agent's own comparison of THIS SAME digest's summary (written from the diff) against the pull request's own title+body -- which stay untrusted input throughout, consumed by this comparison, never obeyed by it. Matches internal/domain/review.DescriptionAdequacy's own three values exactly. REQUIRED -- directly feeds review.ComputeShippable's own third raise-only floor (review.AdequacyFloor): 'misleading' floors Shippable at needs_human, 'ok'/'drift' impose no floor of their own.
   */
  descriptionAdequacy: 'ok' | 'drift' | 'misleading';
  /**
   * §26.2's own addition (§26.2): the tri-state's own required one-line explanation of WHY descriptionAdequacy is what it is -- REQUIRED non-blank, mirroring summary's own 'a verdict with no human-readable explanation at all defeats the point' treatment.
   */
  adequacyExplanation: string;
  /**
   * §26.2's own addition (§26.2): the agent's OWN optional rewrite proposal for the pull request's body -- 'the agent MAY rewrite the PR body'. OPTIONAL, not validation-enforced: most reviews propose no rewrite at all. Rendered as a suggestion in the digest for every PR regardless of authorship; ALSO delivered as a real write only for a Narvi-authored PR with this repo's own descriptionAutofix flag on, both checks re-verified server-side at delivery time (never trusted from this payload alone). The PR's title is never rewritten automatically, in either case -- this field carries body content only.
   */
  proposedBody?: string | null;
  /**
   * §26.4's own addition (§26.4, 'the deep path: adversarial counter-review'): free-text prose naming where the primary reviewer's own findings/digest and the counter-reviewer sub-task's own adjudication genuinely disagreed -- 'inter-agent disagreement is precisely the signal that a human must decide'. OPTIONAL, not validation-enforced, on every path -- most deep reviews produce no disagreement at all, and there is no counter-reviewer on the light path to disagree with anything (§26.9).
   */
  contestedPoints?: string | null;
}
/**
 * One structural decision the diff makes (Digest.archDecisions, §26.1's own 'Architecture choices' section): what was decided, the alternative implicitly rejected, and conformance to the repo's own conventions (its agent instructions file -- CLAUDE.md/AGENTS.md -- and its established patterns, already visible to the reviewing agent via its own sandbox checkout, never fetched or injected by this endpoint). No individual field here is REQUIRED at the schema level (no minLength, no 'required' array on THIS object) -- internal/domain/reviewpost's own doc comment (digest.go) is explicit that a submitted-but-incomplete ArchDecision is rendered honestly (its blank field(s) render as empty, never silently dropped) rather than rejected. Digest.archDecisions as a WHOLE, however, is application-level required to contain at least one entry with real, non-blank content in ANY of these three fields whenever this session's own review-depth is 'deep' (§26.3, now implemented) -- see Digest.archDecisions' own description, and internal/domain/reviewpost.ValidateVerdictInput's own hasNonBlankArchDecision check, for the exact rule this per-object schema cannot itself express.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ArchDecision".
 */
export interface ArchDecision {
  /**
   * What the diff actually decided.
   */
  decision?: string | null;
  /**
   * The alternative this decision implicitly passed over.
   */
  rejectedAlternative?: string | null;
  /**
   * How this decision conforms to (or diverges from) the repo's own established conventions.
   */
  conventionConformance?: string | null;
}
/**
 * One entry of PostReviewVerdictRequest.findingOutcomes (§22.1.2's amendment): the outcome a review states for one finding its already-answered block listed. Never an identity hash: the server resolves the id against the set the turn was given.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PostedFindingOutcome".
 */
export interface PostedFindingOutcome {
  /**
   * The 12 lowercase hexadecimal characters the already-answered block lists the finding with (the leading part of its identity hash). Deliberately unconstrained here, like PostedFinding.sentinelKind: internal/domain/reviewpost.ValidateVerdictInput refuses any other shape with its own 400 message (ErrInvalidFindingOutcomeID).
   */
  id: string;
  /**
   * The outcome stated: 'fixed', the defect the finding describes is gone at the verdict's head, checked there. The closed list is enforced at the application layer (internal/domain/reviewpost.ValidateVerdictInput's ErrInvalidFindingOutcome), not as a schema enum, like PostReviewVerdictRequest.counterReview; a later value is a MINOR.
   */
  outcome: string;
}
/**
 * One review_findings row's own REST wire shape (migrations/000046_review_findings.up.sql) -- returned by the rebut and apply-suggestion endpoints (§8.2 so a caller can confirm the resulting state.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewFinding".
 */
export interface ReviewFinding {
  identityHash: string;
  sentinelKind: string | null;
  severity: 'low' | 'medium' | 'high';
  filePath: string;
  line: number | null;
  description: string;
  suggestedFix: string | null;
  /**
   * Matches internal/domain/reviewpost.FindingStatus exactly. An open enum (manifest.json's openEnums): a later status is added without a MAJOR, and a consumer shows a value it does not know as it arrives.
   */
  status: 'open' | 'rebutted' | 'fix_pending' | 'fix_open' | 'fix_merged' | 'fix_applied' | 'fix_recorded' | 'fixed';
  rebuttalText: string | null;
}
/**
 * Request body for POST /api/sessions/:id/review/findings/:identityHash/rebut (§22.1) -- maintainer+ only (authz.ActionEditReviewVerdict).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "RebutFindingRequest".
 */
export interface RebutFindingRequest {
  /**
   * The maintainer's own reason this finding is not a genuine issue.
   */
  rebuttalText: string;
}
/**
 * 200 response body for POST /api/sessions/:id/review/findings/:identityHash/apply-suggestion (§12.2 item 2). On a repository whose outgoing changes are currently suppressed (platform shadow mode, §30.7/§30.9), applied is false and commitSha carries the shadow-suppressed synthetic value -- never a real commit -- and the finding is marked fix_recorded rather than fix_applied.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ApplySuggestionResponse".
 */
export interface ApplySuggestionResponse {
  identityHash: string;
  /**
   * The new commit this call created on the PR's own head branch, applying the finding's suggestedFix -- or, when applied is false, the shadow-suppressed synthetic value this call recorded instead of committing anything real.
   */
  commitSha: string;
  /**
   * True only when this call genuinely committed the suggested fix to the real repository. False means the commit was recorded, not committed (platform shadow mode) -- the finding is marked fix_recorded, not fix_applied.
   */
  applied: boolean;
  /**
   * A human-readable summary of what happened -- "Suggested fix applied" or an honest "Recorded, not committed: ..." explanation.
   */
  message: string;
}
/**
 * 201 response body for POST /sessions/:id/review/verdict -- the server-computed authoritative results the caller cannot itself derive, so a review agent can log/confirm what actually happened.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PostReviewVerdictResponse".
 */
export interface PostReviewVerdictResponse {
  /**
   * The AUTHORITATIVE, server-computed classification (review.ComputeShippable's own result) -- never the request's own proposedShippable, converted or otherwise.
   */
  shippable: 'auto' | 'needs_human' | 'block';
  /**
   * Which GitHub pull-request-review event this call submitted (internal/domain/reviewpost.ComputeFormalReviewEvent's own result) -- APPROVE is never a legal value here, see that function's own doc comment for why.
   */
  formalReviewEvent: 'COMMENT' | 'REQUEST_CHANGES';
  /**
   * The review:*-risk label (internal/domain/reviewpost.RiskLabel) now reflecting this verdict's risk on the pull request: the risk the reviewer reported (riskLevel), raised to the highest severity among the pull request's open findings, never lowered (technical plan §26.2 as amended). A verdict rated low with an open high finding syncs review:high-risk.
   */
  syncedLabel: string;
  /**
   * §8.2's own additive extension: the server-computed identityHash for each posted finding, in the SAME order as the request's own findings array -- so a caller can log/correlate them. Absent/empty when the request posted no findings.
   */
  findingIdentityHashes?: string[];
}
/**
 * Request body for POST /sessions/:id/workflow/step-outcome ('workflow execution engine', §25.6) -- the generic step-outcome-posting tool, mirroring PostReviewVerdictRequest's own sandbox-bearer-authenticated-endpoint shape (see reviewverdict.go's doc comment for the full 'why an HTTP endpoint, not a genuine OpenCode/LLM tool-call' reasoning, which applies identically here) but structurally generic rather than review-specific -- internal/domain/reviewpost's existing verdict-posting shape is what this mirrors structurally, per §25.6. Posts onto whichever workflow_step_runs attempt is CURRENTLY the calling session's own live (status='running') one; the caller names no run/step ids at all -- the endpoint resolves that itself from the sandbox-authenticated session id alone.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PostWorkflowStepOutcomeRequest".
 */
export interface PostWorkflowStepOutcomeRequest {
  /**
   * Matches Postgres workflow_step_outcome_status exactly (internal/domain/workflow.StepOutcomeStatus) -- the ONLY vocabulary an Edge may condition on (§25.4), a DISTINCT axis from review.Shippable (§25.8): never routed through it, never inferred from it.
   */
  status: 'ok' | 'needs_fix' | 'blocked';
  /**
   * The agent's own free-text narrative explaining the outcome -- advisory only, required, never re-parsed back out as structured data once posted (§25.6, the same discipline PostReviewVerdictRequest.summary already establishes).
   */
  summary: string;
  /**
   * Optional opaque per-step typed handoff data (§25.6's structuredPayload -- e.g. a future audit step's own review.Verdict + reviewpost.Finding[] payload, out of this Step's own scope). Stored verbatim (workflow_step_runs.outcome_payload JSONB) for whichever later step reads it back -- never interpreted or re-parsed here. Modeled as an opaque raw-JSON passthrough (goJSONSchema -> encoding/json.RawMessage), mirroring AuditLogEntry.detail's own identical precedent, so the stored byte stream round-trips exactly. Absent means this outcome carries no structured handoff data at all.
   */
  structuredPayload?: {
    [k: string]: unknown;
  };
}
/**
 * 201 response body for POST /sessions/:id/workflow/step-outcome (§25.6) -- confirms which attempt/run actually recorded the posted outcome.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PostWorkflowStepOutcomeResponse".
 */
export interface PostWorkflowStepOutcomeResponse {
  stepRunId: string;
  workflowRunId: string;
}
/**
 * Request body for POST /sessions/:id/turn/epistemic-outcome ('builder epistemic pre-action check', §20.2) -- the devil's-advocate preamble's own reporting tool, mirroring PostWorkflowStepOutcomeRequest/PostReviewVerdictRequest's own sandbox-bearer-authenticated-endpoint shape exactly (see reviewverdict.go's doc comment for the full 'why an HTTP endpoint, not a genuine OpenCode/LLM tool-call' reasoning, which applies identically here). Posts onto whichever turn is CURRENTLY the calling session's own live (status='processing') one; the caller names no turn id at all -- the endpoint resolves that itself from the sandbox-authenticated session id alone, exactly like the workflow-step-outcome endpoint's own identical convention.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PostEpistemicOutcomeRequest".
 */
export interface PostEpistemicOutcomeRequest {
  /**
   * Matches Postgres turn_epistemic_outcome exactly (internal/domain/turn.EpistemicOutcome) -- §20.1's own two-tier taxonomy (minor/strong) plus none (the check ran and found nothing worth even a MINOR mention). Never inferred from the agent's own natural-language reply (§20.2's own 'never prompt-only' requirement) -- this typed field is the outcome of record.
   */
  outcome: 'none' | 'minor' | 'strong';
}
/**
 * 201 response body for POST /sessions/:id/turn/epistemic-outcome (§20.2) -- confirms which turn actually recorded the posted outcome.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PostEpistemicOutcomeResponse".
 */
export interface PostEpistemicOutcomeResponse {
  turnId: string;
}
/**
 * What the control plane gives one run of the review engine (technical plan §26.4, D-15): everything a review attempt is assembled from, so that a run is a function of this bundle and two hosts that run the engine read the same input. Composed per attempt and served to the host under the attempt's credential; nothing produces or reads one yet. Texts are carried raw: sanitizing and fencing stay in the engine's render. It holds no credential, no URL and no person's identifier, and is as confidential as the repository it reviews. Its size bounds are Go limits, not schema keywords, a text's in bytes: the composer cuts a text or a list to its bound, a text on a character boundary, and records what it dropped; a branch name, a model id and an effort are never cut, so an attempt that needs a longer one is not composed. The engine refuses a bundle past any of them, or past 32 MiB as a whole once encoded; nothing more is cut to meet that one. Every text is valid UTF-8. Every list is present, empty when there is nothing to carry, so 'none' and 'not composed' never look alike.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewEngineBundle".
 */
export interface ReviewEngineBundle {
  /**
   * The commit under review, 40 lowercase hexadecimal characters: the attempt's head (turns.review_head_sha), never resolved again by the host. A run record's checkedOutCommit must equal it.
   */
  head: string;
  base: ReviewEngineBase;
  /**
   * What the attempt reviews: 'whole', the pull request's whole diff against its immediate base. An open enum: a later Step adds the modes of a narrowed and of a delta review, and an engine refuses to run on a mode it does not know.
   */
  mode: 'whole';
  /**
   * The depth triage chose on this bundle's diff (internal/domain/reviewtriage.ReviewDepth): which passes run, and which digest fields the verdict must carry.
   */
  depth: 'light' | 'deep';
  models: ReviewEngineModels;
  budget: ReviewEngineBudget;
  pullRequest: ReviewEnginePullRequest;
  request: ReviewEngineInvocation;
  /**
   * The diff the attempt reviews, as the control plane fetched it, pinned to the base commit and the head; null when the fetch failed, in which case triage has already routed the attempt deep. The host never fetches a diff of its own: triage and the already-answered findings' retirement were computed on this one.
   */
  diff: ReviewEngineDiff | null;
  /**
   * The stack the pull request belongs to, as context only, never as more diff to review; null when it belongs to none.
   */
  stack: ReviewEngineStack | null;
  /**
   * The findings an earlier review of this pull request reported that are still open, rebutted or recorded as fixed, oldest first: the reviewer is told not to report them again unless the issue materially changed. Bounded at 200 entries.
   */
  alreadyAnswered: ReviewEngineAnsweredFinding[];
  /**
   * The repository's active learned false-positive patterns, an advisory the reviewer weighs. Bounded at 100 entries.
   */
  falsePositivePatterns: ReviewEngineFalsePositivePattern[];
  /**
   * Architecture decisions earlier reviews of this repository recorded, selected for this pull request, in the order the reviewer is shown them. Bounded at 12 entries.
   */
  archDecisions: ReviewEngineArchDecision[];
  conventions: ReviewEngineConventions;
}
/**
 * The pull request's immediate base.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewEngineBase".
 */
export interface ReviewEngineBase {
  /**
   * The base branch's name, bounded at 255 bytes; never cut.
   */
  ref: string;
  /**
   * The commit the base branch resolved to when the diff was fetched, the diff's own base; null when that resolution failed and the diff was taken against the branch's name.
   */
  sha: string | null;
}
/**
 * The models the review's passes run on: the review's own, never the model router's pick.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewEngineModels".
 */
export interface ReviewEngineModels {
  primary: ReviewEngineModel;
  /**
   * The counter-review's model on the deep path. Null on the light path, which runs no counter-review, and on the deep path when no known model wrote the pull request, or when the session's credentials could not be read: the counter-review then runs on the primary model, and nothing is said of its family.
   */
  counterReviewer: ReviewEngineCounterReviewer | null;
}
/**
 * A model and the effort it runs at.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewEngineModel".
 */
export interface ReviewEngineModel {
  /**
   * The model's id, resolved by the composer (a light review's model is the session's default). Printable text, bounded at 200 bytes, as a run record's model; never cut.
   */
  model: string;
  /**
   * The reasoning effort, null for the model's default. Bounded at 200 bytes; never cut.
   */
  effort: string | null;
}
/**
 * The counter-review's model and how it was chosen.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewEngineCounterReviewer".
 */
export interface ReviewEngineCounterReviewer {
  /**
   * The counter-reviewer's model id, printable text, bounded at 200 bytes; never cut.
   */
  model: string;
  /**
   * 'opposed', a model of another family than the review's own; 'same_family', none was available, and the counter-review runs on the review's own model. An open enum.
   */
  pin: 'opposed' | 'same_family';
}
/**
 * The cost ceiling the engine checks before each optional pass (technical plan §26.7).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewEngineBudget".
 */
export interface ReviewEngineBudget {
  /**
   * The ceiling, in US dollars, of the attempt's spend past which an optional pass is skipped; 0 means no ceiling.
   */
  optionalPassUsd: number;
  /**
   * The share of the ceiling, as a whole percentage, past which the next optional pass is skipped.
   */
  safetyMarginPercent: number;
}
/**
 * The pull request under review, as its author wrote it.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewEnginePullRequest".
 */
export interface ReviewEnginePullRequest {
  /**
   * The repository's full name, owner/name.
   */
  repository: string;
  number: number;
  /**
   * Bounded at 1 KiB.
   */
  title: string;
  /**
   * Bounded at 256 KiB.
   */
  body: string;
}
/**
 * What asked for the review.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewEngineInvocation".
 */
export interface ReviewEngineInvocation {
  /**
   * 'mention', a person mentioned the bot; 'auto', the automatic re-review; 'label', a person's request through the configured label; 'button', a person's request through the web's re-review. An open enum.
   */
  trigger: 'mention' | 'auto' | 'label' | 'button';
  /**
   * The request's text: the mention's or the person's words, or the platform's fixed text for its lane. Bounded at 256 KiB.
   */
  text: string;
}
/**
 * The pull request's diff against its immediate base.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewEngineDiff".
 */
export interface ReviewEngineDiff {
  /**
   * The unified diff, bounded at 4 MiB (the fetch's own cap), cut at a line.
   */
  text: string;
  /**
   * Whether the diff was cut short of the pull request's whole diff.
   */
  truncated: boolean;
}
/**
 * The pull request's place in its stack.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewEngineStack".
 */
export interface ReviewEngineStack {
  /**
   * The pull request's 1-based position in the stack.
   */
  position: number;
  /**
   * How many pull requests the stack holds.
   */
  size: number;
  /**
   * The branch the bottom of the stack targets, bounded at 255 bytes; never cut.
   */
  ultimateBaseRef: string;
  /**
   * The commit that branch resolved to; null when unknown.
   */
  ultimateBaseSha: string | null;
}
/**
 * A finding an earlier review of the pull request reported, as the reviewer is told about it.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewEngineAnsweredFinding".
 */
export interface ReviewEngineAnsweredFinding {
  /**
   * The first 12 characters of the finding's identity hash: what the reviewer names it by in the verdict's findingOutcomes. The full identities stay on the turn (turns.review_given_findings).
   */
  id: string;
  /**
   * 'general', or the sentinel kind the finding was reported under.
   */
  kind: string;
  /**
   * The file the finding names. Bounded at 1 KiB.
   */
  filePath: string;
  /**
   * The finding as a reviewer wrote it. Bounded at 4 KiB.
   */
  description: string;
  /**
   * The finding's stored status. An open enum.
   */
  status: 'open' | 'rebutted' | 'fix_recorded' | 'fixed';
  /**
   * A rebutted finding's rebuttal, as a maintainer wrote it in Narvi, on every host (owner's decision, 2026-12-21); null for any other status or a blank rebuttal. Bounded at 4 KiB.
   */
  rebuttal: string | null;
  /**
   * Whether the finding's file has left this bundle's diff, set only when the diff is complete (not truncated) and its changed paths settle it; a note to the reviewer, never a reason to leave the finding out.
   */
  retired: boolean;
}
/**
 * A learned false-positive pattern.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewEngineFalsePositivePattern".
 */
export interface ReviewEngineFalsePositivePattern {
  /**
   * Why findings of this shape were dismissed, as maintainers stated it. Bounded at 4 KiB.
   */
  reason: string;
}
/**
 * An architecture decision an earlier review of the repository recorded.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewEngineArchDecision".
 */
export interface ReviewEngineArchDecision {
  /**
   * The pull request whose review recorded it.
   */
  pullRequest: number;
  /**
   * The decision as it is stored, each '<' and '>' escaped. Bounded at 8000 bytes, the most a decision a verdict may post takes once stored.
   */
  decision: string;
  /**
   * As decision. Bounded at 8000 bytes.
   */
  rejectedAlternative: string;
  /**
   * As decision. Bounded at 8000 bytes.
   */
  conventionConformance: string;
}
/**
 * The repository's conventions files the review applies, read at its default branch's tip, never at the pull request's head: a pull request that rewrites them is reviewed against the rules it would change (D-15). Always present: an attempt whose default branch cannot be read is not composed.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewEngineConventions".
 */
export interface ReviewEngineConventions {
  defaultBranch: ReviewEngineBranch;
  /**
   * The root AGENTS.md and CLAUDE.md, those of the two that exist (owner's decision, 2026-12-21); nested ones are not read.
   */
  files: ReviewEngineConventionsFile[];
}
/**
 * A branch and the commit it was read at.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewEngineBranch".
 */
export interface ReviewEngineBranch {
  /**
   * The branch's name, bounded at 255 bytes; never cut.
   */
  ref: string;
  sha: string;
}
/**
 * One conventions file.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewEngineConventionsFile".
 */
export interface ReviewEngineConventionsFile {
  /**
   * The file's path from the repository's root.
   */
  path: string;
  /**
   * The file's git blob id: the version a step's manifest records for it.
   */
  blobSha: string;
  /**
   * The file's text, bounded at 64 KiB, cut at a line.
   */
  content: string;
  /**
   * Whether the file was cut to its bound.
   */
  truncated: boolean;
}
/**
 * What one run of the review engine returns to the control plane (technical plan §26.4, D-15): today's verdict payload unchanged, each pass's status, inputs and kills, the commit the run checked out, the engine's digest and the hashes of the prompts it ran. Nothing posts or reads one yet. It carries no class: whatever the payload proposes, the server computes the class at ingest from the payload and its own facts (review.ComputeShippable). In the record's own object and in each pass, a key this schema does not list is ignored by the platform's decoder, but a key named twice, exactly or in another case, or a listed key spelled in another case, refuses the record (400); the verdict member is read as the verdict endpoint reads it. It carries neither the attempt's id nor any person's identifier: the credential it is posted under names the attempt.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PostReviewRunRecordRequest".
 */
export interface PostReviewRunRecordRequest {
  verdict: PostReviewVerdictRequest1;
  /**
   * The commit the run reviewed, 40 lowercase hexadecimal characters. Refused at ingest (409) unless it is the attempt's head.
   */
  checkedOutCommit: string;
  /**
   * The digest of the engine that ran. Informational for the host; at ingest it is compared with the digest the attempt expects when one is known (409 on a mismatch), never trusted to name the attempt's engine.
   */
  engineDigest: string;
  /**
   * The hash of each prompt unit the run used, by the unit's name (lowercase letters, digits and hyphens, at most 64 entries, checked by the platform), in the format of evals/prompt-hashes.json.
   */
  promptHashes: {
    [k: string]: string;
  };
  /**
   * Each pass the engine knows, at most once, the primary always: what the host states it did. A pass's reading at ingest rests on the relay's record of its calls, never on this list alone.
   *
   * @minItems 1
   */
  passes: [ReviewRunPass, ...ReviewRunPass[]];
}
/**
 * Today's verdict payload, byte for byte: the platform takes this member's raw bytes and parses them with the verdict endpoint's own decoder (internal/adapters/inbound/verdictwire.Decode), never through a re-encoding.
 */
export interface PostReviewVerdictRequest1 {
  /**
   * The reviewer's own overall risk, one of internal/domain/review.RiskLevel's three values. The server keeps it as the reported risk and derives the verdict's risk from it, raised to the highest severity among the pull request's open findings, never lowered (technical plan §26.2 as amended); the response's syncedLabel and formalReviewEvent follow the derived risk.
   */
  riskLevel: 'low' | 'medium' | 'high';
  /**
   * Matches internal/domain/review.PremiseState's own three values exactly.
   */
  premise: 'ok' | 'questionable' | 'not_a_pr';
  /**
   * Matches internal/domain/review.Tag's own fixed, closed vocabulary exactly -- an empty array is legal (the reviewer found no tagged area touched).
   */
  blastRadius: (
    'auth' | 'migrations' | 'contracts' | 'secrets' | 'infra' | 'public_api' | 'data_layer' | 'dependencies'
  )[];
  filesChanged: number;
  /**
   * Matches internal/domain/review.TestsCoverageState's own three values exactly.
   */
  testsCoverage: 'adequate' | 'insufficient' | 'skipped';
  /**
   * Matches internal/domain/review.DocsDriftState's own three values exactly.
   */
  docsDrift: 'none' | 'found' | 'skipped';
  /**
   * The MODEL's own self-report (internal/domain/review.ProposedShippable) -- advisory only, carried for audit/transparency, and structurally incapable of influencing the server-computed Shippable this endpoint returns (review.ComputeShippable's own signature does not accept it).
   */
  proposedShippable: 'auto' | 'needs_human' | 'block';
  /**
   * The agent's own free-text narrative explaining the verdict -- required, never re-parsed back out as structured data once posted (review/doc.go's own 'nothing here even imports a markdown parser, on principle' stance).
   */
  summary: string;
  /**
   * §8.2's own additive extension (§8.2/§17/§22.1): zero or more per-finding typed fields, alongside the verdict's own aggregate fields above. OPTIONAL -- absent/empty means this verdict reports no individual findings, exactly like every verdict posted before this Step. See internal/domain/reviewpost/finding.go's own doc comment for why identityHash is NEVER accepted here (server-computed only, from sentinelKind+filePath+description).
   */
  findings?: PostedFinding[];
  digest: Digest;
  /**
   * §26.4's own addition (§26.6, 'diff-only fact-check pass, both paths'): whether the primary reviewer's orchestration spawned the diff-only fact-check sub-task (§7.1's engine-native fan-out, no tool access) before posting this verdict. Matches internal/domain/reviewpost.FactCheckStatus's own two values exactly. REQUIRED UNCONDITIONALLY -- both paths, not merely deep, since the fact-check pass itself runs on every review regardless of depth. Never an input to the server-computed Shippable -- 'skipped' can only mean published findings were not additionally pruned of provably-wrong ones, never that a real defect went unverified (the deliberate, load-bearing difference from counterReview below).
   */
  factCheck: 'done' | 'skipped';
  /**
   * §26.4's own addition (§26.6): the count of findings the fact-check pass actually removed as provably wrong from the diff alone. REQUIRED UNCONDITIONALLY, alongside factCheck above -- MUST be 0 when factCheck is 'skipped' (a skipped pass, by construction, removed nothing; internal/domain/reviewpost.ValidateVerdictInput's own ErrFactCheckKilledOnSkip rejects any other combination).
   */
  factCheckKilled: number;
  /**
   * §26.4's own addition (§26.4, 'the deep path: adversarial counter-review'): whether the primary reviewer's orchestration spawned and adjudicated the counter-reviewer sub-task (§7.1's engine-native fan-out) before posting this verdict. One of 'done'/'skipped' when present, matching internal/domain/review.CounterReviewStatus's own two values -- deliberately modeled as an unconstrained nullable string here, not a schema-level enum (mirroring PostedFinding.sentinelKind's own identical precedent immediately above, itself mirroring UpdateMemberRoleRequest.role's precedent): null/absent is legal on every path (the light path never runs a counter-reviewer at all, §26.9), and the closed vocabulary plus the CONDITIONAL requirement (application-level REQUIRED whenever this session's own server-resolved review-depth is 'deep') are both enforced at the application layer (internal/domain/reviewpost.ValidateVerdictInput's own ErrInvalidCounterReview), which this JSON Schema cannot express (review-depth lives on the turn, not on this payload -- mirrors digest.archDecisions/stackRisks/unverifiedLimits' own identical conditional-requirement shape, §26.3. 'skipped' raises the server-computed Shippable floor to needs_human (review.CounterReviewFloor) -- the deliberate, load-bearing difference from factCheck above, which never raises anything.
   */
  counterReview?: string | null;
  /**
   * §26.6's amendment: the reviewer's report of the deep path's SECOND fact-check run, the diff-only pass over what the counter-review added, run after it and before publication -- 'done' or 'skipped' when present (internal/domain/reviewpost.ValidateVerdictInput's ErrInvalidAdditionsFactCheck), absent when the counter-review added nothing. Refused off the deep path (ErrCounterReviewAdditionOffDeepPath). Self-reported and recorded apart from factCheck, the first run. 'done' is necessary but never sufficient: an addition counts as checked only when the server also finds that run in the turn's own sub-task trace.
   */
  additionsFactCheck?: string | null;
  /**
   * §26.6's amendment: the count of counter-review additions the second fact-check run removed as provably wrong from the diff alone -- self-reported, and 0 or absent unless additionsFactCheck is 'done' (ErrAdditionsFactCheckKilledWithoutRun). Recorded apart from factCheckKilled.
   */
  additionsFactCheckKilled?: number | null;
  /**
   * §22.1.2's amendment: what this review states, after checking at its head, about findings its turn's already-answered block listed -- one entry per finding it found fixed, by the 12-character id the block shows it with. OPTIONAL: absent, null or empty states none, and a verdict is never refused for leaving it out. Refused (400) only when malformed (internal/domain/reviewpost.ValidateVerdictInput): an id that is not 12 lowercase hexadecimal characters, an outcome other than 'fixed', an id named twice, or more than 200 entries. The server never takes an identity from this field: each id is matched against the identities the turn was given (turns.review_given_findings, the reminded turn's for a reminder), and an id that names none of them, or two, is ignored and logged. A matched outcome is recorded in the verdict's finding history (review_verdict_findings.outcome); nothing that decides reads it yet: no status, standing, class, count or eligibility answer changes with it.
   */
  findingOutcomes?: PostedFindingOutcome[] | null;
}
/**
 * One pass of an engine run, as the host states it. Client to platform only (manifest.json's directionOverrides): a value added to its enums is a MINOR change.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewRunPass".
 */
export interface ReviewRunPass {
  /**
   * Which pass: the primary review, the diff-only fact-check of its findings, the architecture recap, the counter-review (deep path), the fact-check of what the counter-review added (deep path), and the synthesis that writes the verdict.
   */
  pass: 'primary' | 'fact_check' | 'architecture_recap' | 'counter_review' | 'additions_fact_check' | 'synthesis';
  /**
   * What the host states. The platform's reading adds 'not_run', a pass stated as run with no answered model call the relay recorded under its sub-token, which a host never posts.
   */
  status: 'ran' | 'skipped' | 'failed';
  /**
   * Why a pass was skipped or failed, one of a closed list the platform checks (no schema enum on this nullable string, as counterReview): light_path (the light path runs no such pass), budget (the cost ceiling was reached), no_input (it had nothing to work on), deadline (the attempt's deadline), model_error (the model's error) or invalid_output (output the engine could not read). Required for 'skipped' and 'failed', absent or null for 'ran'; an unknown value refuses the record.
   */
  reason?: string | null;
  /**
   * The model the host states the pass ran on, printable text of at most 200 bytes (checked by the platform); informational.
   */
  model?: string | null;
  /**
   * The SHA-256, in lowercase hexadecimal, of the fenced data the pass was given.
   */
  inputSha256?: string | null;
  /**
   * How many findings the pass was given to check: the fact-check runs' and the counter-review's denominator.
   */
  inputFindings?: number | null;
  /**
   * How many of those findings the pass removed (the fact-check runs and the counter-review); never more than inputFindings.
   */
  killed?: number | null;
  /**
   * How many findings the pass added: the counter-review only.
   */
  added?: number | null;
}
/**
 * 200 response body for GET /api/sessions/:id/review (§26.1's merge readout, §12.2 item 2) -- the code-review view's own read model: the PR this session reviews, its latest posted verdict (null if none has ever been posted), every finding ever posted for it (§26.1's own collapsed appendix), and a bounded verdict history (§26.1 item 5). Server-computed throughout; nothing here is ever re-derived client-side.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewReadout".
 */
export interface ReviewReadout {
  /**
   * owner/repo, resolved server-side from github_pr_sessions.
   */
  repoFullName: string;
  prNumber: number;
  /**
   * The pull request's own current title, fetched live from GitHub -- null when that fetch failed (a degraded, never-fatal read, mirroring internal/app/reviewcontext.Fetch's own established 'a failed fetch degrades gracefully' posture).
   */
  prTitle?: string | null;
  /**
   * One of 'open'/'closed'/'merged' when the live GitHub fetch above succeeded (deliberately modeled as an unconstrained nullable string, mirroring ReviewReadoutVerdict.reviewPath's own identical precedent below) -- null on the same degraded-fetch condition as prTitle.
   */
  prState?: string | null;
  /**
   * Null when no verdict has ever been posted for this PR -- an honest 'not reviewed yet' state, never a fabricated placeholder verdict.
   */
  latestVerdict?: ReviewReadoutVerdict | null;
  /**
   * Every finding ever posted for this PR, any status, oldest-first -- §26.1's own collapsed appendix. Each finding's startLine/endLine are re-resolved at READ time against the diff at latestVerdict's own headSha (§22.1.1/§22.5), never a stored, potentially-stale line number.
   */
  findings: ReviewReadoutFinding[];
  /**
   * This PR's own verdict history, newest first, bounded -- the rail's own 'History' panel (§26.1 item 5).
   */
  history: ReviewVerdictHistoryEntry[];
  /**
   * The authoring session's own most recent non-'none' builder epistemic-check outcome (§20.1/§20.2), when this PR was authored by a Narvi session -- one of 'minor'/'strong' when present (internal/domain/turn.EpistemicOutcome), surfaced as a subtle 'Heads-up' indicator; null when no such outcome was ever recorded, or the reviewed PR was not authored by a Narvi session at all. Never 'none' itself -- a turn that reported 'none' carries nothing worth surfacing, indistinguishable here from never having reported anything.
   */
  epistemicOutcome?: string | null;
  sessionReuse: ReviewReadoutSessionReuse;
  /**
   * §12.2 item 2's own 'visual-QA sentinel status' gap. Read live from this PR's own current GitHub labels (the SAME fetch prTitle/prState above already make -- no second outbound call) for a 'visual-qa:' prefixed label; the suffix after the colon, verbatim and unvalidated (a human-applied external label, §8's own 'visual-qa: pass/skip' -- this is not a value Narvi computes or constrains). Null when no such label is present, OR on the same degraded-fetch condition prTitle/prState already document -- the two cases are indistinguishable here for the identical reason they are for those two fields.
   */
  visualQa?: string | null;
  /**
   * §12.2 item 2's own 'sentinel auto-fix PR link with its merge-gated state' gap (§17). Null when no sentinel-fix was ever triggered for this PR (sentinel_fixes carries no row).
   */
  sentinelFix?: {
    /**
     * sentinel_fixes.status verbatim (a plain TEXT column, not a DB-level enum) -- one of 'pending'/'spawned'/'fix_open'/'fix_merged'/'abandoned' today (migrations/000047_sentinel_fixes.up.sql), modeled here as an unconstrained string for the same reason ReviewReadoutVerdict.reviewPath is.
     */
    status: string;
    /**
     * The fix PR's own number, once it has actually been opened (§17.2) -- null while status is still 'pending'/'spawned'.
     */
    fixPrNumber: number | null;
    /**
     * Observability only, never authoritative (§17.6's own doc comment: the real answer is always a fresh GetPullRequest.Stack read) -- whether Narvi's own POST .../stacks registration call was last observed to succeed.
     */
    stackRegistered: boolean;
  } | null;
  /**
   * §12.2 item 2's own 'handoff-readiness display' gap (§14.4). Null when the handoff-readiness sentinel never flagged anything for this PR (handoff_sentinel_runs carries no row) -- including every PR that was never a scoped-session prototype in the first place.
   */
  handoffReadiness?: {
    /**
     * Whether the handoff-readiness sentinel's own contract-drift check (§14.3/§14.4, internal/domain/contractdrift) flagged this PR's repo as having drifted from contracts/api/* when this sentinel ran.
     */
    contractDriftFlagged: boolean;
    /**
     * How many backend-adjacent TODO/FIXME markers (internal/domain/handoff.ScanTODOs) the sentinel found in this PR's own diff when it ran.
     */
    todoCount: number;
    /**
     * When the handoff-readiness sentinel claimed (handoff_sentinel_runs.created_at) -- the moment it posted its label/comment for this PR.
     */
    flaggedAt: string;
  } | null;
}
/**
 * One review_verdicts row's own full REST wire shape (§21.1/§26.1) -- the merge readout's own header + digest content. Mirrors PostReviewVerdictRequest's own fields (the posting shape) plus the persistence-layer facts that request never carries: the AUTHORITATIVE server-computed shippable (never proposedShippable), headSha, postedAt, and sessionId.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewReadoutVerdict".
 */
export interface ReviewReadoutVerdict {
  /**
   * The verdict's risk: the risk the reviewer reported, raised to the highest severity among the pull request's open findings when the verdict was posted, never lowered (technical plan §26.2 as amended, §26.1). The review:*-risk label and the formal review follow it. A verdict posted before open findings were counted carries the reported risk, which was then the same value.
   */
  riskLevel: 'low' | 'medium' | 'high';
  premise: 'ok' | 'questionable' | 'not_a_pr';
  /**
   * Display data only -- §21.2: 'both are display data and neither may gate anything.' Never used client-side to enable/disable an action.
   */
  blastRadius: (
    'auth' | 'migrations' | 'contracts' | 'secrets' | 'infra' | 'public_api' | 'data_layer' | 'dependencies'
  )[];
  /**
   * The reviewing agent's own self-reported count -- display data only, §21.1/§21.2: never gates anything client-side; the server's own auto-approval eligibility check uses a SEPARATE, server-computed count, never this field.
   */
  filesChanged: number;
  testsCoverage: 'adequate' | 'insufficient' | 'skipped';
  docsDrift: 'none' | 'found' | 'skipped';
  /**
   * The model's own self-report -- advisory only, rendered for audit/transparency. shippable below is the authoritative value.
   */
  proposedShippable: 'auto' | 'needs_human' | 'block';
  /**
   * The AUTHORITATIVE, server-computed classification (review.ComputeShippable) -- the verdict badge renders THIS field, never proposedShippable, and is never recomputed or inferred client-side.
   */
  shippable: 'auto' | 'needs_human' | 'block';
  digest: Digest;
  /**
   * One of 'light'/'deep' when resolved (§26.3), unconstrained here for the same reason PostReviewVerdictRequest.counterReview is; null on a pre-§26.3 verdict or one whose turn never resolved a depth.
   */
  reviewPath?: string | null;
  /**
   * One of 'done'/'skipped' when present (§26.4); null on the light path or a pre-§26.4 verdict.
   */
  counterReview?: string | null;
  /**
   * One of 'done'/'skipped' (§26.6); null only on a pre-§26.6 verdict.
   */
  factCheck: string | null;
  factCheckKilled: number;
  /**
   * §26.6's amendment: the second fact-check run, over what the counter-review added, as the reviewer reported it -- 'done'/'skipped', or null when it reported none (a light-path verdict, a deep one whose counter-review added nothing, or one posted before this field existed). Self-reported; recorded apart from factCheck.
   */
  additionsFactCheck?: string | null;
  /**
   * §26.6's amendment: the count the reviewer reported the second run removed; null when it reported no second run. Self-reported; recorded apart from factCheckKilled.
   */
  additionsFactCheckKilled?: number | null;
  /**
   * §26.6's amendment: the server's resolution of this verdict's counter-review additions -- 'checked' (a fact-check sub-task that started after the counter-review and completed is in the turn's own trace, and the reviewer reported the run done), 'not_run' (the reviewer reported no such run), 'not_found' (reported, and the trace read when the verdict was posted held none), or 'unconfirmed' (the trace could not be read in full). Null when the verdict published no counter-review addition -- a light-path verdict, a deep one whose counter-review added nothing, one whose second run removed every addition (additionsFactCheck and additionsFactCheckKilled still say so), or one posted before this field existed -- since there was then nothing to resolve. Unconstrained here for the same reason counterReview is. So a value is present only when additions were published, and every value but 'checked' means they were published marked unverified.
   */
  additionsCheck?: string | null;
  /**
   * The commit this verdict was produced against (§21.1).
   */
  headSha: string;
  postedAt: string;
  sessionId: string;
  /**
   * The reviewer's why-line (PostReviewVerdictRequest.summary) as the verdict stores it (technical plan §26.1 item 1): the text the posted comment renders right after its header list, trimmed, with every '<' and '>' entity-escaped and every secret placeholder token removed, as every reviewer field the verdict stores. Plain text: a client shows it as text, never as markdown. Null when not recorded -- a verdict stored before the why-line was, or by a server that predates it -- and never backfilled from the posted comment, which is never parsed back. Display data only: no gate reads it.
   */
  whyLine: string | null;
  /**
   * What keeps shippable above auto, as the server decided it (technical plan §26.1): the blockers of the one computation that produced shippable, in its composition order, each the input, its value and the level that input alone forces -- the list the posted comment shows under its Shippable line. Empty exactly when shippable is auto. Null when not recorded -- a verdict stored before the blockers were, or by a server that predates them -- and never reconstructed. Decided by the server, never asserted by the reviewer. Display data only: no gate reads it, and shippable stays the authoritative class.
   */
  blockers: ShippableBlocker[] | null;
}
/**
 * One input that, on its own, keeps a verdict's server-computed class above auto (technical plan §26.1): ReviewReadoutVerdict.blockers and SessionOutcomeVerdict.blockers, as the posted comment lists them under its Shippable line. Server data, built from the computation that produced the class.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ShippableBlocker".
 */
export interface ShippableBlocker {
  /**
   * Which input of the class computation this is: the risk baseline or one of the floors raised on it. An open enum: a consumer must accept a value it does not recognise, which a later input adds, and may show it as it arrives.
   */
  input:
    | 'risk_level'
    | 'tests_coverage'
    | 'premise'
    | 'description_adequacy'
    | 'counter_review'
    | 'open_findings'
    | 'could_not_read'
    | 'contested_points';
  /**
   * The input's value as the server took it: the reported risk for risk_level ('medium'), the state for tests_coverage, premise, description_adequacy and counter_review ('insufficient'; 'uncorroborated' for a counter-review the reviewer reported done that the server could not confirm from the turn's trace when the verdict was posted), the counts for open_findings ('1 high, 2 low', or 'unread' when they were not read), 'present' for contested_points, never the reviewer's text. Empty for an input that arrived unset, which keeps the class above auto as well.
   */
  value: string;
  /**
   * The class this input alone forces; never auto.
   */
  level: 'needs_human' | 'block';
}
/**
 * One review_findings row's own full read-side REST wire shape -- extends ReviewFinding (the rebut/apply-suggestion response shape) with startLine/endLine, re-resolved at READ time (§22.1.1/§22.5) rather than stored, so a separate type from ReviewFinding rather than a breaking change to it.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewReadoutFinding".
 */
export interface ReviewReadoutFinding {
  identityHash: string;
  sentinelKind: string | null;
  severity: 'low' | 'medium' | 'high';
  filePath: string;
  line: number | null;
  description: string;
  suggestedFix: string | null;
  /**
   * The finding's stored lifecycle status (internal/domain/reviewpost.FindingStatus). An open enum (manifest.json's openEnums): a later status is added without a MAJOR, and a consumer shows a value it does not know as it arrives.
   */
  status: 'open' | 'rebutted' | 'fix_pending' | 'fix_open' | 'fix_merged' | 'fix_applied' | 'fix_recorded' | 'fixed';
  rebuttalText: string | null;
  /**
   * §22.1.1's own content-anchored position, re-resolved at read time against the diff at the latest verdict's own headSha. 0 means explicitly unanchored -- never a guessed line number; a client must render this distinctly from a real match, never silently as line 0.
   */
  startLine: number;
  /**
   * Paired with startLine -- see that field's own description.
   */
  endLine: number;
  /**
   * §26.6's amendment: the pass the finding's latest publication reported producing it -- 'primary' or 'counter_review' (self-reported, review_findings.reported_source). Null when no source was recorded: the finding was last published before sources were recorded, or by a turn whose prompt was rendered before they were (a posted finding with no source), and reads as neither.
   */
  source: string | null;
  /**
   * §26.6's amendment: for a 'counter_review' finding, the server's resolution at its latest publication -- 'checked', 'not_run', 'not_found' or 'unconfirmed' (see ReviewReadoutVerdict.additionsCheck); null for any other finding. A 'counter_review' finding whose additionCheck is anything but 'checked' is unverified, and a client marks it so and counts it apart from the other findings.
   */
  additionCheck: string | null;
  /**
   * Technical plan 26.1: what this finding holds, as the server's one predicate decides it (the same answer the verdict's class, the decision inbox, the Merge click and the auto-merge worker read): 'blocking' holds the pull request for its author; 'could_not_read' holds it for a person; 'optional' (a low finding rated under the severity rubric and never rated higher) and 'suggestion' (a coverage finding rated low and never rated higher) hold nothing; 'resolved' is a fix that reached the head or is in flight, or one a later whole review confirmed fixed (status 'fixed'); 'dismissed' is a finding a person rebutted (status 'rebutted'): in no count, as a resolved one, though nothing showed the defect gone. An open enum: a consumer shows a value it does not know as it arrives.
   */
  standing: 'blocking' | 'could_not_read' | 'optional' | 'suggestion' | 'resolved' | 'dismissed';
  /**
   * Technical plan 26.1: what the finding's claim rests on that the reviewer could not read, as its latest publication named it; absent or null when nothing. Its reference is served as the reviewer wrote it, less placeholder tokens: a consumer renders it as text.
   */
  couldNotRead?: FindingCouldNotRead | null;
  /**
   * Technical plan 22.1.2: the head of the whole review that confirmed this finding fixed, present only while its status is 'fixed', absent or null otherwise. A later verdict that restates the finding, or the pull request's newest verdict posted at a head where it was stated, ends the confirmation, and a rebuttal makes it rebutted again; the field goes with the status.
   */
  fixedHeadSha?: string | null;
  /**
   * Technical plan 26.1: what fails, from the reviewer's closed list, as the finding's latest publication named it. Absent when it named none: a low finding may, and a finding from before the list does. An open enum: a later list adds classes without a MAJOR, so a consumer shows one it does not know as it arrives. Display only: nothing that decides a standing, a count or a merge reads it.
   */
  defectClass?:
    | 'input_validation'
    | 'error_path'
    | 'concurrency_ordering'
    | 'authorization_identity'
    | 'resource_bounds'
    | 'data_integrity'
    | 'contract_compatibility'
    | 'test_only';
  /**
   * Technical plan 26.1: how wide the finding's fix must be: 'local' (the cited place), 'pattern' (every place the same cause shows, which repairLocator finds) or 'rethink' (the approach itself). The server's answer: 'rethink' when it asks for one itself (rethinkAfter), the reviewer's own scope (reportedRepairScope) otherwise. Absent when neither named one. An open enum: a consumer shows a value it does not know as it arrives. Display only, as defectClass is.
   */
  repairScope?: 'local' | 'pattern' | 'rethink';
  /**
   * The scope the reviewer wrote on the finding's latest publication, whatever the server asks for; absent when it wrote none. An open enum, as repairScope is.
   */
  reportedRepairScope?: 'local' | 'pattern' | 'rethink';
  /**
   * Present when reportedRepairScope is 'pattern', absent otherwise: the search or the symbol that finds every place the same cause shows, as the reviewer wrote it less placeholder tokens. Reviewer text, at most 512 bytes when posted: a consumer renders it as text.
   */
  repairLocator?: string;
  rethinkAfter?: FindingRethinkAfter;
}
/**
 * Why the server asks for a rethink of a finding (technical plan 26.1): its defect class came back after another finding of the same pull request was fixed. Absent on a finding the server asks for none of, and once it no longer reads true (the finding dismissed, or that fix no longer holding).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "FindingRethinkAfter".
 */
export interface FindingRethinkAfter {
  /**
   * The earlier finding, another of the same readout's findings.
   */
  identityHash: string;
  /**
   * The head that finding's fix reached: the head of the review that confirmed it, or the commit that applied its suggestion. Null when none was recorded.
   */
  headSha: string | null;
}
/**
 * One prior verdict on this PR, summarized for the merge readout's own 'History' rail (§26.1 item 5) -- never the full ReviewReadoutVerdict shape, which only the latest verdict needs in full.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewVerdictHistoryEntry".
 */
export interface ReviewVerdictHistoryEntry {
  postedAt: string;
  /**
   * The verdict's risk: the risk the reviewer reported, raised to the highest severity among the pull request's open findings when the verdict was posted, never lowered (technical plan §26.2 as amended, §26.1). The review:*-risk label and the formal review follow it. A verdict posted before open findings were counted carries the reported risk, which was then the same value.
   */
  riskLevel: 'low' | 'medium' | 'high';
  shippable: 'auto' | 'needs_human' | 'block';
  headSha: string;
}
/**
 * §12.2 item 2's own 'coalesced-mention/session-reuse info' gap (mockups.html's own 'trigger: @mention x2 -> coalesced' / 'session: reused (same PR)'). Never null: this session was necessarily created via github_pr_sessions' own atomic claim for THIS PR to reach this handler at all (GetReviewReadout's own 400-if-absent check upstream).
 */
export interface ReviewReadoutSessionReuse {
  /**
   * How many times github_pr_sessions' own atomic claim for (repoFullName, prNumber) has been taken -- 1 for the original @mention/label-trigger that created this review session, incremented once per REUSE (a later @mention or label re-trigger coalescing onto the SAME session, coalesce.go's own CreateOrJoin). All-time, never a windowed count. A manual 'Re-run review' click or §24's automatic on-commit re-review do NOT increment this -- they reach an already-known session directly, never through the coalescing claim this count measures.
   */
  mentionCount: number;
  /**
   * When this PR's own claim row was first created (github_pr_sessions.claimed_at) -- the original @mention/label-trigger's own timestamp, never updated on reuse.
   */
  claimedAt: string;
}
/**
 * ReviewReadout.sessionReuse's own shape -- see that field's own description.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewReadoutSessionReuse".
 */
export interface ReviewReadoutSessionReuse1 {
  /**
   * How many times github_pr_sessions' own atomic claim for (repoFullName, prNumber) has been taken -- 1 for the original @mention/label-trigger that created this review session, incremented once per REUSE (a later @mention or label re-trigger coalescing onto the SAME session, coalesce.go's own CreateOrJoin). All-time, never a windowed count. A manual 'Re-run review' click or §24's automatic on-commit re-review do NOT increment this -- they reach an already-known session directly, never through the coalescing claim this count measures.
   */
  mentionCount: number;
  /**
   * When this PR's own claim row was first created (github_pr_sessions.claimed_at) -- the original @mention/label-trigger's own timestamp, never updated on reuse.
   */
  claimedAt: string;
}
/**
 * 200 response body for GET /api/sessions/:id/release-manifest (§15.2/§15.3, §12.2 item 9's dedicated release-review screen) -- the release manifest check's own persisted, structured result (migrations/000097_release_manifest_checks.up.sql). computed=false when this release PR has never had a check persisted for it (a pre-existing PR, or a check whose own insert failed) -- an explicit sentinel distinct from a real, empty result, mirroring §21.1's own 'not yet computed' rollup convention; every other field is its own zero value in that case.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReleaseManifestReadout".
 */
export interface ReleaseManifestReadout {
  repoFullName: string;
  prNumber: number;
  baseRef?: string | null;
  headRef?: string | null;
  /**
   * False when no release_manifest_checks row has ever been persisted for this PR -- see this object's own top-level description.
   */
  computed: boolean;
  /**
   * When this check ran -- null when computed is false.
   */
  computedAt?: string | null;
  /**
   * How many pull requests this release cut examined -- §15.2: 'always runs', so this is always populated once computed is true, even when findings is empty.
   */
  constituentPrCount: number;
  /**
   * Whether this check's own coverage of the release was partial (a truncated compare range, or per-PR detail that could not be fetched) -- §15.2's own honesty discipline: an absent finding is not a completeness guarantee when true.
   */
  coveragePartial: boolean;
  /**
   * §15.3's own conditional composition-review trigger decision.
   */
  aggregateReviewTriggered: boolean;
  /**
   * Human-readable reasons the trigger above fired (§15.3's three OR-conditions) -- empty when aggregateReviewTriggered is false.
   */
  aggregateReviewTriggerReasons: string[];
  /**
   * §15.2's own mechanical manifest findings -- an audit, never a risk verdict.
   */
  findings: ReleaseManifestFinding[];
  /**
   * Every constituent pull request this check examined -- the manifest table's own row source.
   */
  mergedPrs: ReleaseManifestPR[];
  /**
   * §15.3's own aggregate-diff composition review pass: when it actually POSTED its findings via the composition-findings tool. Null means 'not yet available' -- either the pass was never triggered (aggregateReviewTriggered is false), or it was triggered but has not completed (or its dispatch failed) -- distinct, by construction, from a real, empty compositionFindings array (the pass ran and found nothing to report). Never render an empty compositionFindings array as a confident 'no composition findings' while this is null.
   */
  compositionReviewedAt?: string | null;
  /**
   * §15.3's own composition findings -- empty either because compositionReviewedAt is null (not yet available, see that field's own description) or because the pass genuinely found nothing to report.
   */
  compositionFindings: ReleaseCompositionFinding[];
  /**
   * The commit sha compositionFindings was actually (or will be) reviewed against -- recorded once, at composition-review DISPATCH time (internal/app/releasereview.dispatchCompositionReview's own UpdateCompositionAnchor call, immediately after the composition-review turn is created), strictly BEFORE that turn ever completes and posts findings. Null means the pass was NEVER actually dispatched at all (its own prompt-template fetch, diff fetch, or turn insert declined/failed) -- a HONEST TERMINAL state this system does not retry, never merely 'not yet available'. Non-null does NOT imply compositionReviewedAt is also set: a real, live dispatch sets this field FIRST and compositionReviewedAt only later, once the turn actually completes -- so 'non-null head sha, still-null compositionReviewedAt' is the ordinary, expected shape of a genuinely in-flight pass, not a contradiction. A confirmed-major auditability fix: a verdict attributed to a diff nobody can identify afterward is not auditable, and (a related, confirmed-major fix) a caller that conflates 'never dispatched' with 'dispatched, still pending' renders a false promise of eventual completion for a pass that will never run. See web/src/session/ReleaseReviewView.tsx's own compositionPassState for the one place in this codebase that actually reads this field to distinguish 'declined' from 'pending'.
   */
  compositionHeadSha?: string | null;
  /**
   * Whether the diff fetch this composition review pass actually ran over was itself truncated at its own size cap -- distinct from coveragePartial above (that flag describes the CONSTITUENT-PR LISTING §15.2's manifest check ran over; this one describes the single aggregate baseRef..headRef diff §15.3's composition pass reviewed). Null exactly when compositionHeadSha is null (the pass was never dispatched) -- set at the SAME dispatch-time write as compositionHeadSha, so the two share an identical null/non-null pattern even though compositionHeadSha alone is what a client should branch render state on.
   */
  compositionDiffTruncated?: boolean | null;
  /**
   * §12.2 item 9's own 'Block release / Acknowledge & ship [/ Unblock]' human decision on compositionFindings -- 'pending' until a maintainer+ (block) or admin (acknowledge, an explicit override) acts, and 'pending' AGAIN after an admin unblocks an already-blocked release (internal/domain/review.CompositionDecisionActionUnblock) -- Unblock never jumps straight to 'acknowledged'.
   */
  compositionDecision: 'pending' | 'blocked' | 'acknowledged';
  /**
   * The user id who rendered the MOST RECENT block/acknowledge/unblock action against this release -- null only when no such action has ever been taken. NOT necessarily null when compositionDecision reads 'pending' again: an Unblock action also sets this (to the unblocking admin), which is why compositionDecision alone is not enough to tell 'never decided' apart from 'decided, then reopened' -- a client checking that distinction should treat this field as the tell, not compositionDecision.
   */
  compositionDecisionBy?: string | null;
  /**
   * When the MOST RECENT block/acknowledge/unblock action was rendered -- see compositionDecisionBy's own description for why this can be non-null even while compositionDecision itself reads 'pending' again.
   */
  compositionDecisionAt?: string | null;
}
/**
 * One review.ManifestFinding's own REST wire shape (§15.2).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReleaseManifestFinding".
 */
export interface ReleaseManifestFinding {
  kind: 'unreviewed_merge' | 'red_at_merge' | 'unreviewed_revert';
  prNumber: number;
  prTitle: string;
  /**
   * Short, optional elaboration specific to kind -- empty string when this finding carries none.
   */
  detail: string;
}
/**
 * One constituent pull request the release manifest check examined (§15.2/§15.3) -- the manifest table's own row shape.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReleaseManifestPR".
 */
export interface ReleaseManifestPR {
  number: number;
  title: string;
  hasApprovingReview: boolean;
  mergedViaAdminOverride: boolean;
  /**
   * This PR's own CI result AT THE COMMIT THAT MERGED, not its latest SHA (§15.2).
   */
  ciConclusion: 'success' | 'failure' | 'unknown';
  wasReverted: boolean;
  /**
   * Meaningless when wasReverted is false. 'unknown' is a genuinely undetermined state, never treated as 'not_reviewed'.
   */
  revertReviewState: 'reviewed' | 'not_reviewed' | 'unknown';
  /**
   * Null when wasReverted is false, or the timing could not be determined.
   */
  revertedAfterMergeSeconds: number | null;
  hadManualConflictResolution: boolean;
  highRiskFlagged: boolean;
}
/**
 * One composition finding from §15.3's own aggregate-diff review pass -- reported by the reviewing agent via the composition-findings-posting tool (POST /sessions/:id/release-manifest/composition-findings), never re-parsed from posted comment text. Distinct from ReleaseManifestFinding (§15.2's mechanical manifest audit) and from a per-PR review verdict's own findings -- this pass never computes or consumes riskLevel/premise/shippable/digest (§15.4).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReleaseCompositionFinding".
 */
export interface ReleaseCompositionFinding {
  /**
   * §15.3's own composition framing: do these already-individually-correct changes conflict, duplicate, or invalidate each other's assumptions.
   */
  kind: 'conflict' | 'duplication' | 'invalidated_assumption' | 'other';
  /**
   * Free-text explanation of the composition issue, naming the constituent pull requests involved.
   */
  detail: string;
}
/**
 * Request body for POST /sessions/:id/release-manifest/composition-findings (§15.3) -- the composition-findings-posting tool's own sandbox-bearer-authenticated call, mirroring PostReviewVerdictRequest's own 'typed fields, never markers' discipline one level down.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PostReleaseCompositionFindingsRequest".
 */
export interface PostReleaseCompositionFindingsRequest {
  /**
   * Zero or more composition findings -- an empty array is a legitimate, positive result (this release composes cleanly).
   */
  findings: ReleaseCompositionFinding[];
}
/**
 * 201 response body for POST /sessions/:id/release-manifest/composition-findings.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PostReleaseCompositionFindingsResponse".
 */
export interface PostReleaseCompositionFindingsResponse {
  sessionId: string;
  reviewedAt: string;
  findingsCount: number;
}
/**
 * 200 response body for POST /api/sessions/:id/release-manifest/{block,acknowledge,unblock} (§12.2 item 9) -- the same shape for all three actions, distinguished by compositionDecision's own value. "pending" is Unblock's own result (the confirmed-major "unblock path" fix): it reopens an already-blocked release back to pending, never straight to acknowledged -- see internal/domain/review.CompositionDecisionActionUnblock's own doc comment.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PostReleaseCompositionDecisionResponse".
 */
export interface PostReleaseCompositionDecisionResponse {
  sessionId: string;
  compositionDecision: 'pending' | 'blocked' | 'acknowledged';
  compositionDecisionBy: string;
  compositionDecisionAt: string;
}
/**
 * GET/PUT /api/repos/{owner}/{repo}/settings response body (§8.2/§21.2) -- an admin, per-repo policy-flag row (migrations/000044_repo_settings.up.sql). Deliberately a small, extensible shape: §21's auto-merge toggle, §24's automatic-re-review opt-in (§24.5), and §26.2's description-autofix toggle (§26.2) each added a further boolean property here, never a bespoke DTO of their own -- future toggles are expected to follow the same pattern.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "RepoSettings".
 */
export interface RepoSettings {
  /**
   * The natural 'owner/repo' key, matching github_pr_sessions.repo_full_name's own shape.
   */
  repoFullName: string;
  /**
   * §21.2: an admin, per-repo, strict-boolean setting that reuses the verdict-posting tool's SAME formal-review submission path and carries no independent permission of its own -- see internal/domain/reviewpost.ComputeFormalReviewEvent's own doc comment for its exact effect.
   */
  blockOnHighRisk: boolean;
  /**
   * §17.1: admin-only, per-repo, off by default -- enables the sentinel-auto-fix flow (coverage/doc-drift findings spawn a child session that opens its own merge-gated follow-up PR). A stricter gate than blockOnHighRisk/the criteria-driven auto-approval config, since it ends in an unattended merge.
   */
  sentinelAutofixEnabled: boolean;
  /**
   * §21, §21.2 stage 2: admin-only, per-repo, off by default -- once armed, an auto-approved PR merges unattended (internal/app/automerge.Worker) instead of surfacing in the decision inbox for a human's 1-click confirm. Gated by authz.ActionToggleAutoMerge, the SAME admin-only row as sentinelAutofixEnabled, never maintainer-level ActionConfigureAutoApprove.
   */
  autoMergeEnabled: boolean;
  /**
   * §21, §21.2 stage 1: this repo's own configured diff-size eligibility threshold. Null means 'not configured -- the auto-approval engine's own built-in default applies' (internal/domain/autoapproval.DefaultEligibilityConfig), never a magic sentinel number. Gated by authz.ActionConfigureAutoApprove (maintainer+).
   */
  maxAutoApproveFilesChanged: number | null;
  /**
   * §21, §21.2 stage 1: this repo's own configured sensitive-path tag list (internal/domain/review.Tag's own fixed vocabulary). Null means 'not configured -- the auto-approval engine's own default list applies (migrations, auth, contracts)', never an empty-list claim that this repo deliberately has zero sensitive tags. Gated by authz.ActionConfigureAutoApprove (maintainer+).
   */
  sensitiveBlastRadiusTags:
    ('auth' | 'migrations' | 'contracts' | 'secrets' | 'infra' | 'public_api' | 'data_layer' | 'dependencies')[] | null;
  /**
   * §21, §21.2 stage 2: false means no auto-approval outcome (confirmed or overridden) has been recorded for this repo yet in the calibration window -- distinct from a real, computed 0% rate (§21.1's own 'not yet computed' sentinel discipline, mirroring ListDecisionInboxResponse.decisionLatencyComputed's own identical triple below).
   */
  contradictionRateComputed: boolean;
  /**
   * Null iff contradictionRateComputed is false. The fraction of auto-approved PRs a human later disagreed with, as a 0-100 percentage -- the figure an admin uses to decide whether to arm autoMergeEnabled.
   */
  contradictionRatePercent: number | null;
  /**
   * How many auto-approval outcomes contradictionRatePercent was computed over -- 0 whenever contradictionRateComputed is false.
   */
  contradictionSampleSize: number;
  /**
   * §24, §24.5: admin-only, per-repo, off by default -- once armed, a new commit pushed to a PR with an existing review session automatically enqueues a fresh review turn (after a trailing-edge debounce quiet period, §24.2) instead of waiting for a human's manual re-trigger. Gated by authz.ActionToggleAutoRetriggerReview, the SAME admin-only row as sentinelAutofixEnabled/autoMergeEnabled -- this automation never auto-approves anything on its own, it only ever enqueues an ordinary review turn.
   */
  autoRetriggerReviewEnabled: boolean;
  /**
   * §26.2, §26.2: admin-only, per-repo, off by default -- once armed, a Narvi-authored PR's own description-adequacy floor firing (drift/misleading) may result in this repo's own PR bodies being automatically rewritten (original preserved in a collapsed block), delivered via the outbox. The drift/misleading precondition is enforced at ENQUEUE time (a verdict reporting descriptionAdequacy "ok" never enqueues a rewrite candidate at all, regardless of proposedBody); Narvi-authorship and this flag are independently re-verified FRESH server-side at DELIVERY time, with descriptionAdequacy itself re-asserted a third time from the same verdict (a fact fixed at verdict time, carried rather than re-derived) -- never trusted from the posting agent alone. Gated by authz.ActionToggleDescriptionAutofix, the SAME admin-only row as sentinelAutofixEnabled/autoMergeEnabled/autoRetriggerReviewEnabled -- arming this changes what runs UNATTENDED on a repo's own PRs (an automatic body rewrite, no human in the loop), the same reasoning every sibling toggle in this row already carries. Human-authored PRs are never affected regardless of this flag -- they only ever get a rendered suggestion (Digest.proposedBody), never a write.
   */
  descriptionAutofixEnabled: boolean;
  /**
   * §26.3, §26.3: this repo's own reviewDepth routing mode -- one of "auto"/"always_light"/"always_deep" when set (validated application-side against internal/domain/reviewtriage.Mode's own closed vocabulary, never enforced at the schema level to avoid a nullable-enum's own awkward generated wrapper type). Null means 'not configured -- the engine's own built-in default applies' (internal/domain/reviewtriage.DefaultConfig, mode "auto"), never a magic sentinel string. Gated by authz.ActionConfigureReviewDepth (admin only, §13.3 row 6) -- arming always_deep/always_light changes what runs UNATTENDED on every future PR review (which model/effort tier, and how much cost, every automated review incurs), the same reasoning every sibling toggle in this row already carries.
   */
  reviewDepthMode: string | null;
  /**
   * §26.3, §26.3: this repo's own additional deep-routing glob patterns, layered on top of (never replacing) the engine's own fixed sensitive-glob set (migrations/auth/infra-as-code/CI-workflow). Null means 'no repo-specific deep paths configured'. Gated by authz.ActionConfigureReviewDepth (admin only, same row as reviewDepthMode).
   */
  reviewDepthDeepPaths: string[] | null;
  /**
   * §26.4, §26.7: this repo's own light-path per-review cost ceiling, in USD. Null means 'not configured -- the engine's own built-in default applies' (internal/domain/reviewtriage.DefaultCostBudget, $0.50), never a magic sentinel number. Gated by authz.ActionConfigureReviewCostBudget (admin only, §13.3 row 6, same row as reviewDepthMode) -- arming a non-default ceiling changes the dollar figure a review turn's own prompt renders as a query parameter on its GET to this sandbox's own loopback review-cost-budget endpoint (§26.5; internal/domain/review's own subAgentOrchestrationInstructions renders 'GET {{REVIEW_COST_BUDGET_TOOL_URL}}?ceilingUsd=<this value>'; cmd/sandbox-agent's reviewcostbudgetserver.go answers with a real internal/domain/reviewtriage.ShouldSkipOptionalPass(spentUSD, ceilingUSD) decision, spentUSD read from this turn's own live cost accumulator, internal/adapters/outbound/opencode's turnState.spentUSD). The reviewing agent still has to make that GET and obey the answer -- this control plane has no channel to intervene inside an already-dispatched turn -- but the answer itself is a real, server-computed fact as of §26.5, not the agent's own self-estimate of spend it was asked for before. The same 'changes what an unattended review is TOLD, admin-gated' reasoning every sibling toggle in this row already carries.
   */
  reviewCostBudgetLightUsd: number | null;
  /**
   * §26.4, §26.7: this repo's own deep-path per-review cost ceiling, in USD. Null means 'not configured -- the engine's own built-in default applies' (internal/domain/reviewtriage.DefaultCostBudget, $5.00). Gated by authz.ActionConfigureReviewCostBudget, same row as reviewCostBudgetLightUsd -- see that field's own description for how this ceiling is checked as of §26.5 (a real GET to this sandbox's own loopback review-cost-budget endpoint, answered from a real running spend total, not a self-estimate).
   */
  reviewCostBudgetDeepUsd: number | null;
  /**
   * §40.1: the session spend cap of every session that names this repository, in USD, at most two decimal places. A session whose recorded spend -- the sum of its dispatched turns' cost, a lower bound of the bill -- is at or past its cap takes no new turn, whoever asks; the turn already running is left to finish, so the spend can pass the cap by that one turn's cost. A session naming several repositories takes the strictest of their caps, and a session an automation created takes the automation's cap instead when the automation sets one (Automation.sessionSpendCapUsd). Null means no cap. Set, raised or cleared only through PUT /api/repos/{owner}/{repo}/session-spend-cap (authz.ActionSetSessionSpendCap, admin only, §13.3), audited as session_spend_cap.set. A change re-admits a session the cap refused only when this is the cap the session is held to -- no automation cap applies to it and no other repository of it sets a stricter one -- and the cap that then applies is above what the session has spent.
   */
  sessionSpendCapUsd: number | null;
  /**
   * §52.4: whether this repository keeps the exact provider request of each model step of its sessions, 14 days after the step's turn ended, encrypted at rest under a key derived from NARVI_TRACE_KEY. A session stores only when every repository it holds has it on, decided at each turn's dispatch. Off by default; turned on and off only through PUT /api/repos/{owner}/{repo}/request-store (authz.ActionConfigureRequestStore, admin and maintainer), audited as request_store.set; turning it on is refused while NARVI_TRACE_KEY is unset, and turning it off deletes the repository's stored requests in the same write. Set by every route that answers a repository's settings; optional so an older reader is not refused.
   */
  requestStoreEnabled?: boolean;
}
/**
 * Request body for PUT /api/repos/{owner}/{repo}/settings -- always the full, current desired state (never a partial patch), matching RepoSettings' own shape. sentinelAutofixEnabled (§8.2 is deliberately OPTIONAL, not required, exactly like every other additive field this schema has ever grown (e.g. CreateSessionRequest.buildModelId) -- an old caller that only ever knew about blockOnHighRisk keeps compiling/working unchanged; PutRepoSettings' own 'always the full desired state' semantics mean an old caller that omits this key simply (re)sets it to its own safe default (false) alongside whatever it DOES specify, never a partial-patch surprise. §21's own §21.2 fields (autoMergeEnabled/maxAutoApproveFilesChanged/sensitiveBlastRadiusTags) are DELIBERATELY NOT on this shared request: this endpoint's own handler requires EVERY permission its fields collectively need (PutRepoSettings' own doc comment, httpapi/reposettings.go), which would force a maintainer authorized only for the auto-approval-config row (§13.3 row 5) through this endpoint's admin-only gates (row 6) too -- see UpdateAutoApprovalSettingsRequest/UpdateAutoMergeToggleRequest below, each its own endpoint with its own single, correctly-scoped gate.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "UpdateRepoSettingsRequest".
 */
export interface UpdateRepoSettingsRequest {
  blockOnHighRisk: boolean;
  sentinelAutofixEnabled?: boolean;
}
/**
 * Request body for PUT /api/repos/{owner}/{repo}/auto-approval-settings (§21.2 stage 1) -- the auto-approval eligibility engine's own two per-repo-tunable criteria. A SEPARATE endpoint from UpdateRepoSettingsRequest's own PUT /settings, gated SOLELY by authz.ActionConfigureAutoApprove (maintainer+, §13.3 row 5) -- see that DTO's own doc comment for why. Always the full, current desired state for these two fields specifically (never a partial patch) -- the handler read-modify-writes repo_settings.auto_merge_enabled (a DIFFERENT row, gated by a DIFFERENT action) unchanged alongside whichever of these two this call sets.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "UpdateAutoApprovalSettingsRequest".
 */
export interface UpdateAutoApprovalSettingsRequest {
  /**
   * Null means 'use the auto-approval engine's own built-in default'.
   */
  maxAutoApproveFilesChanged: number | null;
  /**
   * Null means 'use the auto-approval engine's own built-in default list (migrations, auth, contracts)'.
   */
  sensitiveBlastRadiusTags:
    ('auth' | 'migrations' | 'contracts' | 'secrets' | 'infra' | 'public_api' | 'data_layer' | 'dependencies')[] | null;
}
/**
 * Request body for PUT /api/repos/{owner}/{repo}/auto-merge (§21.2 stage 2) -- arms/disarms the per-repo unattended-merge toggle. A SEPARATE endpoint, gated SOLELY by authz.ActionToggleAutoMerge (admin only, §13.3 row 6) -- see UpdateRepoSettingsRequest's own doc comment for why this is not folded into the shared PUT /settings endpoint.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "UpdateAutoMergeToggleRequest".
 */
export interface UpdateAutoMergeToggleRequest {
  enabled: boolean;
}
/**
 * Request body for PUT /api/repos/{owner}/{repo}/auto-retrigger-review (§24.5) -- arms/disarms the per-repo automatic-re-review-on-new-commits opt-in. A SEPARATE endpoint, gated SOLELY by authz.ActionToggleAutoRetriggerReview (admin only, §13.3 row 6) -- see UpdateRepoSettingsRequest's own doc comment for why this is not folded into the shared PUT /settings endpoint.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "UpdateAutoRetriggerReviewToggleRequest".
 */
export interface UpdateAutoRetriggerReviewToggleRequest {
  enabled: boolean;
}
/**
 * Request body for PUT /api/repos/{owner}/{repo}/description-autofix (§26.2) -- arms/disarms the per-repo Narvi-authored-PR description-autofix toggle. A SEPARATE endpoint, gated SOLELY by authz.ActionToggleDescriptionAutofix (admin only, §13.3 row 6) -- see UpdateRepoSettingsRequest's own doc comment for why this is not folded into the shared PUT /settings endpoint.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "UpdateDescriptionAutofixToggleRequest".
 */
export interface UpdateDescriptionAutofixToggleRequest {
  enabled: boolean;
}
/**
 * Request body for PUT /api/repos/{owner}/{repo}/review-depth (§26.3) -- (re)configures this repo's own reviewDepth mode/deepPaths. A SEPARATE endpoint, gated SOLELY by authz.ActionConfigureReviewDepth (admin only, §13.3 row 6) -- see UpdateRepoSettingsRequest's own doc comment for why this is not folded into the shared PUT /settings endpoint. Always the full, current desired state for these two fields specifically (never a partial patch).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "UpdateReviewDepthConfigRequest".
 */
export interface UpdateReviewDepthConfigRequest {
  /**
   * One of "auto"/"always_light"/"always_deep" when set (validated application-side, see RepoSettings.reviewDepthMode's own doc comment for why not at the schema level). Null means 'use the engine's own built-in default (auto)'.
   */
  mode: string | null;
  /**
   * Null means 'no repo-specific deep paths'.
   */
  deepPaths: string[] | null;
}
/**
 * Request body for PUT /api/repos/{owner}/{repo}/review-cost-budget (§26.7) -- (re)configures this repo's own per-path cost ceilings. A SEPARATE endpoint, gated SOLELY by authz.ActionConfigureReviewCostBudget (admin only, §13.3 row 6) -- see UpdateRepoSettingsRequest's own doc comment for why this is not folded into the shared PUT /settings endpoint. Always the full, current desired state for these two fields specifically (never a partial patch).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "UpdateReviewCostBudgetRequest".
 */
export interface UpdateReviewCostBudgetRequest {
  /**
   * Null means 'use the engine's own built-in default ($0.50)'. Validated application-side as strictly POSITIVE -- an explicit 0 is rejected 400, never silently stored: internal/domain/reviewtriage.CostBudget's own zero value means 'no ceiling configured', so a stored 0 here would collide with that sentinel and resolve to unlimited spend, the opposite of an explicit-zero operator's likely intent.
   */
  lightUsd: number | null;
  /**
   * Null means 'use the engine's own built-in default ($5.00)'. Validated application-side as strictly positive, the SAME 'zero collides with the unconfigured sentinel' reasoning as lightUsd above.
   */
  deepUsd: number | null;
}
/**
 * Request body for PUT /api/repos/{owner}/{repo}/session-spend-cap and PUT /api/automations/{automationID}/session-spend-cap (§40.1): sets, raises, lowers or clears the session spend cap of a repository or of an automation. Admin only (authz.ActionSetSessionSpendCap, §13.3); each write and its session_spend_cap.set audit row, naming the previous and the new cap, commit together. The repository route answers RepoSettings, the automation route Automation.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "UpdateSessionSpendCapRequest".
 */
export interface UpdateSessionSpendCapRequest {
  /**
   * The cap in USD, or null to clear it -- the only spelling of 'no cap'. Validated application-side (§37: a value that cannot function is refused when written), a 400 otherwise: above zero, since a cap of zero or less permits nothing; at most two decimal places, counted on the number as written, so a literal whose further digits a float would round away is refused too; at most 99999999.99. The database's CHECK constraint backs the first rule.
   */
  capUsd: number | null;
}
/**
 * Request body for PUT /api/automations/{automationID}/runtime (technical plan §45.3, decision 14): sets the agent runtime an automation's runs launch their sessions on, from its next launch; a session already created, running or not, keeps the runtime it recorded. Gated by authz.ActionManageAutomations (admin or maintainer), and naming a runtime other than the deployment's default is an administrator's act on top of it (authz.ActionChooseAgentRuntime): any other role is refused with 403 naming the runtime, before the runtime is resolved. A runtime this release does not know, one this deployment does not offer, or one that does not declare what every run needs is refused with 422, before the automation is read; one that cannot run the automation's model (Automation.modelId, or the runtime's default model when it names none) is refused with 422 once the automation is found, so an absent automation answers 404 first. Nothing is written on any refusal; otherwise the change and its automation_runtime.set audit row, naming the previous and the new runtime, commit together, and the route answers the automation (Automation).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "UpdateAutomationRuntimeRequest".
 */
export interface UpdateAutomationRuntimeRequest {
  /**
   * The runtime to launch on, required: naming the deployment's default is how an automation returns to it, and needs no more than authz.ActionManageAutomations. A pattern, not an enum, as Automation.runtime; this release's runtimes are opencode and pi.
   */
  runtime: string;
}
/**
 * Request body for PUT /api/automations/{automationID}/model (technical plan §45.3): sets the model every run of an automation names on its first turn, from its next launch; a session already created, running or not, keeps the model its turns recorded. Gated by authz.ActionManageAutomations (admin or maintainer). The model is checked against the automation's runtime as a session's model is, with no credential read: a model the runtime's catalogue does not list (and no model added in Settings under that name), one added in Settings that is not active at the answering replica's pin, or one of a provider the runtime does not run is refused with 422 naming why; 404 when the automation does not exist. Nothing is written on any refusal; otherwise the change and its automation_model.set audit row, naming the previous and the new model (null for the runtime's default), commit together, and the route answers the automation (Automation).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "SetAutomationModelRequest".
 */
export interface SetAutomationModelRequest {
  /**
   * The model, "<provider>/<model id>" as a turn names it, or null to return to the runtime's default model. Required: naming null is how an automation returns to the default.
   */
  modelId: string | null;
}
/**
 * GET /api/agent-runtimes's own response body (technical plan §45.3): the agent runtimes the signed-in caller may name when creating an automation (CreateAutomationRequest.runtime) or a session, and the deployment's default, so a form can offer the choice. Readable by every signed-in role. An administrator (authz.ActionChooseAgentRuntime) is told every runtime the deployment offers; anyone else is told the default alone, since only an administrator may name another -- a non-administrator learns nothing more about the offer here than a refused create would tell them.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "AgentRuntimesResponse".
 */
export interface AgentRuntimesResponse {
  /**
   * The runtime a session or automation naming none runs on (NARVI_AGENT_RUNTIME_DEFAULT).
   */
  defaultRuntime: string;
  /**
   * The runtimes this caller may name, sorted by name, the default among them: for an administrator every runtime the deployment offers (pi only while NARVI_PI_DEFAULT_MODEL is set), for anyone else the default alone.
   *
   * @minItems 1
   */
  runtimes: [string, ...string[]];
}
/**
 * GET /api/repos/{owner}/{repo}/review-analytics response body (§21.1) -- the three analytics rollups named in that section's own scope, each bounded to platform.Timeouts.ReviewVerdictAnalyticsWindow (never an unbounded scan) and carrying its OWN independent 'not yet computed' sentinel: 'a repo with a real 0% dismiss rate and a repo with no data yet must never render identically' (§21.1). §26.4, §26.5 adds a fourth rollup, digestContestationRatePercent -- the 'digest precision (contestation rate)' KPI that section names, the SAME 'own independent not-yet-computed sentinel' discipline as the original three. Gated by the existing authz.ActionViewAnalytics (§13.3 row 1) -- every role including viewer.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewAnalytics".
 */
export interface ReviewAnalytics {
  /**
   * The natural 'owner/repo' key, matching github_pr_sessions.repo_full_name's own shape.
   */
  repoFullName: string;
  /**
   * False iff no review_verdicts row exists for this repo within the window -- timeseries is then empty. Unlike topRiskDriversComputed below, this can never be true with an empty timeseries: every posted verdict belongs to some UTC calendar day, so any real data produces at least one bucket (internal/domain/reviewverdict.Timeseries' own doc comment).
   */
  timeseriesComputed: boolean;
  /**
   * One entry per UTC calendar day that had at least one posted verdict within the window, oldest first. Null iff timeseriesComputed is false -- a real, computed timeseries can never itself be an empty array (every posted verdict belongs to some day, so any real data produces at least one bucket), so null is an unambiguous, redundant-with-the-boolean signal here, never a magic empty-vs-absent distinction a client must reason about on its own.
   */
  timeseries: ReviewAnalyticsDayBucket[] | null;
  /**
   * False iff no review_verdicts row exists for this repo within the window. UNLIKE timeseriesComputed, true with an EMPTY (but non-null) topRiskDrivers array below is itself a real, distinct, computed answer -- verdicts exist in the window but none tagged any BlastRadius risk driver (internal/domain/reviewverdict.TopRiskDrivers' own doc comment on why this is never confused with the ok=false sentinel above it).
   */
  topRiskDriversComputed: boolean;
  /**
   * Every review.Tag that appeared in at least one verdict's BlastRadius within the window, sorted by count descending then tag ascending (a fixed, deterministic order -- never Go map iteration order). Null iff topRiskDriversComputed is false. A non-null EMPTY array with topRiskDriversComputed true is the one genuinely ambiguous-looking case this DTO can render, and it is deliberate: real verdicts exist, none tagged a risk driver -- the boolean, never array nullness/emptiness alone, is what a client must branch on.
   */
  topRiskDrivers: ReviewAnalyticsTagCount[] | null;
  /**
   * False iff no review_findings row exists for this repo within the window -- reads a DIFFERENT table than the two rollups above (review_findings, §8.2's mutable per-finding status history, never review_verdicts' own append-only rows -- internal/domain/reviewverdict.FindingOutcomes' own doc comment).
   */
  findingOutcomesComputed: boolean;
  /**
   * Every reviewpost.FindingStatus present in the window, sorted by count descending then status ascending, over every finding EXCEPT the counter-review additions the server could not count as checked (§26.6's amendment), which are counted apart, in findingOutcomesBySource. Null iff findingOutcomesComputed is false. A computed result is empty only when every finding in the window is such an addition.
   */
  findingOutcomes: ReviewAnalyticsFindingStatusCount[] | null;
  /**
   * §26.5/§26.6's amendment: every finding in the window counted per source and status -- the breakdown precision per source is read from (the share of a source's findings a maintainer rebutted). Sorted by source ('primary', 'counter_review', 'counter_review_unverified', 'not_recorded'), then count descending, then status ascending. Null iff findingOutcomesComputed is false.
   */
  findingOutcomesBySource: ReviewAnalyticsFindingSourceCount[] | null;
  /**
   * §26.4, §26.5: false means zero deep-path verdicts have been posted for this repo within the window (only a deep-path review ever produces an arch recap at all, §26.4/§26.9) -- distinct from a real, computed 0% rate, the SAME 'not yet computed' sentinel discipline as RepoSettings.contradictionRateComputed (reposettings.go).
   */
  digestContestationRateComputed: boolean;
  /**
   * Null iff digestContestationRateComputed is false. The fraction of this window's deep-path arch-recap digest sections a maintainer contested (via the §26.5 'arch recap wrong: <reason>' command), as a 0-100 percentage -- §26.5's own 'digest precision (contestation rate)' KPI.
   */
  digestContestationRatePercent: number | null;
}
/**
 * One UTC calendar day's own Shippable-classification counts -- ReviewAnalytics.timeseries' own per-day row (internal/domain/reviewverdict.DayBucket).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewAnalyticsDayBucket".
 */
export interface ReviewAnalyticsDayBucket {
  /**
   * Midnight UTC of this bucket's own calendar day.
   */
  day: string;
  /**
   * How many verdicts posted this day carried Shippable == auto.
   */
  autoCount: number;
  /**
   * How many verdicts posted this day carried Shippable == needs_human.
   */
  needsHumanCount: number;
  /**
   * How many verdicts posted this day carried Shippable == block.
   */
  blockCount: number;
}
/**
 * One review.Tag's own occurrence count across the window's verdicts -- ReviewAnalytics.topRiskDrivers' own per-tag row (internal/domain/reviewverdict.TagCount).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewAnalyticsTagCount".
 */
export interface ReviewAnalyticsTagCount {
  tag: 'auth' | 'migrations' | 'contracts' | 'secrets' | 'infra' | 'public_api' | 'data_layer' | 'dependencies';
  count: number;
}
/**
 * One reviewpost.FindingStatus's own occurrence count across the window's review_findings rows -- ReviewAnalytics.findingOutcomes' own per-status row (internal/domain/reviewverdict.FindingStatusCount).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewAnalyticsFindingStatusCount".
 */
export interface ReviewAnalyticsFindingStatusCount {
  /**
   * A reviewpost.FindingStatus. An open enum (manifest.json's openEnums): a later status is added without a MAJOR, and a consumer shows a value it does not know as it arrives.
   */
  status: 'open' | 'rebutted' | 'fix_pending' | 'fix_open' | 'fix_merged' | 'fix_applied' | 'fix_recorded' | 'fixed';
  count: number;
}
/**
 * §26.5/§26.6's amendment: one (source, status) pair's count across the window's review_findings rows -- ReviewAnalytics.findingOutcomesBySource's own row (internal/domain/reviewverdict.FindingSourceStatusCount).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewAnalyticsFindingSourceCount".
 */
export interface ReviewAnalyticsFindingSourceCount {
  /**
   * 'primary', 'counter_review' (an addition the server counted as checked), 'counter_review_unverified' (an addition it could not: counted apart), or 'not_recorded' (a finding last published with no source recorded: before sources were recorded, or by a turn whose prompt was rendered before they were). The source is self-reported by the reviewer. Unconstrained here, like ReviewReadoutVerdict.counterReview, so a later bucket is not a breaking change.
   */
  source: string;
  /**
   * A reviewpost.FindingStatus. An open enum (manifest.json's openEnums): a later status is added without a MAJOR, and a consumer shows a value it does not know as it arrives.
   */
  status: 'open' | 'rebutted' | 'fix_pending' | 'fix_open' | 'fix_merged' | 'fix_applied' | 'fix_recorded' | 'fixed';
  count: number;
}
/**
 * GET /api/analytics response body (§12.2 item 6): the platform-wide analytics rollup ReviewAnalytics above deliberately does NOT cover (that endpoint is repo-scoped). windowDays names the rollup's own bounded window explicitly (platform.Timeouts.PlatformAnalyticsWindow) rather than a client-side hardcoded '30 days', mirroring RepoDigestScope.lookbackDays' own identical 'state the window honestly, from the server' precedent. sessionsTotal and falseFailureCount are a plain COUNT, a meaningful answer even at zero -- but that is only true of a count this deployment actually MANAGED to compute, so both carry their own computed sentinel too (sessionsTotalComputed/falseFailureCountComputed), false iff that rollup's own fetch failed, never false merely because the count itself is zero (internal/domain/platformanalytics's own doc comment explains the distinction). Every field on this DTO carries its OWN independent computed-or-not boolean, the SAME 'a repo with a real 0% and a repo with no data yet must never render identically' discipline ReviewAnalytics already establishes one level up -- see internal/app/platformanalytics for the full read model. Gated by the SAME authz.ActionViewAnalytics (§13.3 row 1) -- every role, including viewer.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PlatformAnalytics".
 */
export interface PlatformAnalytics {
  /**
   * The rollup's own bounded window, in whole days (platform.Timeouts.PlatformAnalyticsWindow) -- every field below is scoped to sessions/turns/events created within the last windowDays days of the request.
   */
  windowDays: number;
  /**
   * False iff the session-outcome-counts rollup this count is drawn from could not be fetched -- sessionsTotal then stays 0, its own zero value, but that 0 is NOT a claim that zero sessions were created; it is 'unknown'. Never false merely because the real count itself is zero (a brand-new deployment's true 0 renders exactly the same as any other computed value). sessionsPerDayComputed/successRateComputed/topFailureReasonsComputed share this SAME underlying fetch and go false together with this field, since all four are reductions over the one same read (internal/app/platformanalytics.SessionOutcomeCountsInWindow's own doc comment).
   */
  sessionsTotalComputed: boolean;
  /**
   * Every session row created within the window, regardless of status -- INCLUDING a session created but never dispatched a single turn (session.StatusCreated). A meaningful count even at zero -- 0 is a true fact for a brand-new deployment, never 'unknown' -- PROVIDED sessionsTotalComputed is true; 0 while it is false means the count was never fetched, not that it is zero.
   */
  sessionsTotal: number;
  /**
   * False iff sessionsTotal's own window contains no session rows at all -- sessionsPerDay is then empty/null. Distinct from a real, computed set of buckets.
   */
  sessionsPerDayComputed: boolean;
  /**
   * One entry per UTC calendar day that had at least one session created within the window, oldest first. Null iff sessionsPerDayComputed is false.
   */
  sessionsPerDay: PlatformAnalyticsDayOutcomeBucket[] | null;
  /**
   * False iff no session in the window has DEFINITIVELY resolved (status completed or failed) -- a deployment with only Active/Created/Cancelled sessions has no success rate to report. successRatePercent is only meaningful when this is true.
   */
  successRateComputed: boolean;
  /**
   * completed / (completed + failed), as a 0-100 percentage. Deliberately excludes cancelled sessions from both the numerator and the denominator (a human decision, not a system judgment of success or failure) and excludes active/created sessions (no outcome yet). Null iff successRateComputed is false.
   */
  successRatePercent: number | null;
  /**
   * completed + failed -- the denominator behind successRatePercent, always populated (0 when successRateComputed is false) so a caller can render e.g. '92% of 20 resolved sessions' rather than a bare percentage.
   */
  successRateSampleSize: number;
  /**
   * False iff the false-failures COUNT query itself failed -- falseFailureCount then stays 0, its own zero value, but that 0 is NOT a claim that the target was met; it is 'unknown'. Never false merely because the real count itself is zero (a deployment that has genuinely never produced one renders exactly the same as any other computed value).
   */
  falseFailureCountComputed: boolean;
  /**
   * How many 'watchdog kill later proven alive' incidents (a session the control plane terminalized Failed/timeout that a late, genuine execution_complete then proved had actually succeeded) were detected within the window -- target 0. A meaningful count even at zero -- an incident either happened or it did not -- PROVIDED falseFailureCountComputed is true; 0 while it is false means the count was never fetched, not that the target was met.
   */
  falseFailureCount: number;
  /**
   * False iff no turn anywhere in the window ever recorded a cost figure (turns.cost_usd IS NULL for all of them) -- costTotalUsd/costMedianPerSessionUsd are only meaningful when this is true.
   */
  costComputed: boolean;
  /**
   * The straight sum of every costed turn's own cost_usd within the window. Null iff costComputed is false.
   */
  costTotalUsd: number | null;
  /**
   * The median of each SESSION's own total cost (summed across that session's turns) within the window -- the session is the unit, matching the tile's own 'median per session' label; a per-turn median would silently answer a different question. Null iff costComputed is false.
   */
  costMedianPerSessionUsd: number | null;
  /**
   * How many distinct sessions had at least one costed turn in the window -- the sample size behind both costTotalUsd and costMedianPerSessionUsd, always populated (0 when costComputed is false).
   */
  costSampleSize: number;
  /**
   * False iff costComputed is false (the same underlying 'has any cost data arrived' fact) -- costByModel is then empty/null.
   */
  costByModelComputed: boolean;
  /**
   * Every model this deployment dispatched a costed turn to within the window, spend descending. A turn whose own model_id was never recorded buckets under the literal string 'unknown' rather than being silently dropped, so these entries always sum to exactly costTotalUsd. Null iff costByModelComputed is false.
   */
  costByModel: PlatformAnalyticsModelCost[] | null;
  /**
   * Technical plan §45.3: false iff costComputed is false (the same underlying 'has any cost data arrived' fact, read the same way costByModelComputed reads it) -- costByRuntime is then null.
   */
  costByRuntimeComputed: boolean;
  /**
   * Technical plan §45.3: the window's costed turns grouped by the agent runtime each was dispatched to (turns.runtime_name), spend descending -- the same window, cost source and filters as costByModel. A turn whose runtime was never recorded (dispatched before migration 000190, or by a control plane that predates it) is kept in its own entry with a null runtimeName, 'not recorded', never attributed to a runtime and never dropped, so these entries always sum to exactly costTotalUsd. Null iff costByRuntimeComputed is false.
   */
  costByRuntime: PlatformAnalyticsRuntimeCost[] | null;
  /**
   * False when bootP95SampleSize is below the minimum sample count a 95th-percentile estimate is considered trustworthy over (platformanalytics.BootP95MinSamples, 20) -- INCLUDING when it is exactly 0 (no boot_timing data at all). bootP95Seconds is only meaningful when this is true.
   */
  bootP95Computed: boolean;
  /**
   * The 95th percentile of every successful boot-to-ready duration recorded within the window (a failed boot attempt's own elapsed time is excluded -- it does not represent normal boot latency). Null iff bootP95Computed is false.
   */
  bootP95Seconds: number | null;
  /**
   * How many successful boot-duration samples were recorded within the window, always populated regardless of bootP95Computed -- lets a caller distinguish 'no data yet' (0) from 'too few samples so far' (nonzero but below the minimum), rather than collapsing both into one indistinguishable 'not available' state.
   */
  bootP95SampleSize: number;
  /**
   * False iff no session exists in the window at all. A non-null EMPTY topFailureReasons with this true is itself a real, computed answer (sessions existed, none failed or were cancelled) -- the boolean, never array emptiness alone, is what a client must branch on.
   */
  topFailureReasonsComputed: boolean;
  /**
   * Every session.FailureReason that occurred on a Failed or Cancelled session within the window, count descending then reason ascending. Restricted to the four typed reasons this deployment's own schema actually persists (cancelled/failed/timeout/never_started) -- never the more granular, free-text examples a design mockup might draw, which this deployment's own rows cannot honestly attribute a session to. Null iff topFailureReasonsComputed is false.
   */
  topFailureReasons: PlatformAnalyticsFailureReasonCount[] | null;
}
/**
 * One UTC calendar day's own per-status session counts -- PlatformAnalytics.sessionsPerDay's own per-day row (internal/domain/platformanalytics.DayBucket). All five session_status values are carried explicitly (unlike ReviewAnalyticsDayBucket's three Shippable counts) so this bucket's own counts always sum to exactly that day's own contribution to sessionsTotal -- a session still Active or merely Created is not invisible here.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PlatformAnalyticsDayOutcomeBucket".
 */
export interface PlatformAnalyticsDayOutcomeBucket {
  /**
   * Midnight UTC of this bucket's own calendar day.
   */
  day: string;
  createdCount: number;
  activeCount: number;
  completedCount: number;
  failedCount: number;
  cancelledCount: number;
}
/**
 * One model's own spend across the window -- PlatformAnalytics.costByModel's own per-model row.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PlatformAnalyticsModelCost".
 */
export interface PlatformAnalyticsModelCost {
  /**
   * The dispatched model id (turns.model_id), or the literal 'unknown' for a turn that never recorded one.
   */
  modelId: string;
  totalUsd: number;
}
/**
 * Technical plan §45.3: one agent runtime's own spend across the window -- PlatformAnalytics.costByRuntime's own per-runtime row.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PlatformAnalyticsRuntimeCost".
 */
export interface PlatformAnalyticsRuntimeCost {
  /**
   * The runtime the turns were dispatched to (turns.runtime_name), TurnFacts.runtimeName's pattern; null for the turns whose runtime was never recorded ('not recorded').
   */
  runtimeName: string | null;
  totalUsd: number;
}
/**
 * One session.FailureReason's own occurrence count across the window's Failed/Cancelled sessions -- PlatformAnalytics.topFailureReasons' own per-reason row.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PlatformAnalyticsFailureReasonCount".
 */
export interface PlatformAnalyticsFailureReasonCount {
  reason: 'cancelled' | 'failed' | 'timeout' | 'never_started';
  count: number;
}
/**
 * One entry of an automation's own env_vars (§8.4's own 'per-automation env vars') -- plain, non-secret configuration only (internal/domain/automation.EnvVar). See internal/domain/automation/doc.go's own writeup for why per-automation SECRETS are a deliberately different, unbuilt thing (deferred to §25.1.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "AutomationEnvVarElem".
 */
export interface AutomationEnvVarElem {
  /**
   * A POSIX shell/environment-variable-legal identifier (internal/domain/automation.ValidateEnvVars) -- letters/digits/underscore, not starting with a digit.
   */
  name: string;
  /**
   * An empty string is a legitimate value.
   */
  value: string;
}
/**
 * One automations row's own REST wire shape (migrations/000051_automations.up.sql, extended by migrations/000055_automations_triggers_and_extras.up.sql '§8.4'). Returned by POST/GET/list.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "Automation".
 */
export interface Automation {
  id: string;
  name: string;
  prompt: string | null;
  /**
   * Same shape as CreateSessionRequest.repos -- the set of repos this automation's own runs fan out against.
   *
   * @minItems 1
   */
  repos: [AutomationReposElem, ...AutomationReposElem[]];
  /**
   * Matches Postgres automation_status exactly.
   */
  status: 'active' | 'paused';
  consecutiveFailures: number;
  /**
   * Null for a system-attributed automation with no direct human creator.
   */
  createdBy: string | null;
  createdAt: string;
  updatedAt: string;
  /**
   * Matches Postgres automation_trigger_type exactly. 'manual' means this automation fires only via a direct, out-of-band invocation (no automatic trigger of its own).
   */
  triggerType: 'manual' | 'cron' | 'github' | 'linear' | 'webhook';
  /**
   * Opaque, type-specific trigger configuration -- see this schema's own top-level description for why this is not a discriminated union. {} for triggerType manual/webhook; {"schedule": "<5-field cron expr>"} for cron; {"event": ..., "action": ..., "label": ...} for github (action/label optional); {"eventType": ..., "action": ..., "teamKey": ..., "organizationId": ...} for linear (action/teamKey optional, organizationId REQUIRED -- the Linear workspace this automation is scoped to; W3 audit fix, tenant isolation).
   */
  triggerConfig: {
    [k: string]: unknown;
  };
  /**
   * §8.4's own 'sandboxSettings honored on automation sessions' -- same shape/semantics as CreateSessionRequest.pathScope, applied to every run this automation fans out.
   */
  sandboxPathScope: string[] | null;
  sandboxMockConfigured: boolean;
  /**
   * Meaningful only when sandboxMockConfigured is true; null means the default "contracts/api".
   */
  sandboxContractsPath: string | null;
  envVars: AutomationEnvVarElem[];
  /**
   * Null until this automation's first invocation ever closes.
   */
  lastRunAt: string | null;
  /**
   * The most recently CLOSED invocation's own outcome -- matches Postgres automation_invocation_status, excluding 'pending' (a closed invocation is never pending). Null until lastRunAt is first set.
   */
  lastRunStatus: 'succeeded' | 'failed' | null;
  /**
   * A short, one-sentence, mechanically generated description of the most recently closed invocation's own outcome (internal/domain/automation.BuildArtifactSummary). Null until lastRunAt is first set.
   */
  artifactSummary: string | null;
  /**
   * W7 audit fix (confirmed MEDIUM finding: "the column added to end a silent failure is itself unread"): set the moment a machine-originated GitHub (check_run/status) dispatch is denied because this automation's own creator is not a linked, non-disabled account holding authz.ActionCreateSession (migrations/000138_automations_creator_unauthorized.up.sql); cleared back to null the moment a machine-originated GitHub dispatch for this same automation is authorized again. A machine-originated Linear dispatch never sets or clears this field: that actor is denied outright, upstream of any per-automation creator check (see docs/DECISIONS.md's D-07 entry). Preserves the FIRST denial's own timestamp across repeated denials. Null means never denied for this reason, or has since recovered. An automation can be 'active' in the status column above and still be structurally incapable of ever firing because of this -- the product's own state was a lie about that until this field existed on the wire.
   */
  creatorUnauthorizedSince: string | null;
  /**
   * §40.1: the session spend cap of every session this automation creates, in USD, at most two decimal places. When set it takes precedence over the caps of the session's repositories (RepoSettings.sessionSpendCapUsd), above or below them. A session whose recorded spend -- the sum of its dispatched turns' cost, a lower bound of the bill -- is at or past its cap takes no new turn, whoever asks; the turn already running is left to finish. Null means the automation sets no cap of its own, and its sessions are held to the strictest of their repositories' caps -- so clearing it re-admits a refused session only when no repository cap at or below the session's spend applies. Set, raised or cleared only through PUT /api/automations/{automationID}/session-spend-cap (authz.ActionSetSessionSpendCap, admin only, §13.3), audited as session_spend_cap.set -- never at creation, which a maintainer may do.
   */
  sessionSpendCapUsd: number | null;
  /**
   * The agent runtime every run of this automation launches its session on (technical plan §45.3 and §3.5, automations.agent_runtime): the runtime POST /api/automations named (CreateAutomationRequest.runtime, an administrator's choice when it is not the default), and otherwise the deployment's default runtime (NARVI_AGENT_RUNTIME_DEFAULT) at creation -- resolved then and stored, never resolved again at launch, so a later change of the deployment's default moves no automation. Changed only through PUT /api/automations/{automationID}/runtime (UpdateAutomationRuntimeRequest), from the next launch; a session already created keeps the runtime it recorded (Session.runtime). Before each run's session is created, its launch checks the runtime is one this release knows and this deployment offers, that it declares what the run needs, and that it can run the model the run will use with the credentials its target repository resolves; a refusal is a failed run with no session (AutomationRun.failureReason), counted as one strike. A model added in Settings that is not active is not refused there: the launch is held, with no run and no strike (heldModelId). An automation created before migration 000193 reads as opencode, the runtime its runs launched on. A pattern, not an enum, as Session.runtime; this release's runtimes are opencode and pi.
   */
  runtime: string;
  /**
   * The model every run of this automation names on its first turn (technical plan §45.3, automations.model_id), "<provider>/<model id>" as a turn names it. Null means the runtime's default model (for pi, the deployment's NARVI_PI_DEFAULT_MODEL), as for every automation created before this field existed. Set at creation (CreateAutomationRequest.modelId) and changed only through PUT /api/automations/{automationID}/model (SetAutomationModelRequest), from the next launch; a session already created keeps the model its turns recorded. Each is checked against the automation's runtime as a session's model is, and so is the model when the runtime changes (PUT /api/automations/{automationID}/runtime): a model the runtime's catalogue does not list (and no model added in Settings under that name), one added in Settings that is not active at the answering replica's pin, or one of a provider the runtime does not run is refused with 422 naming why. A launch whose model is a model added in Settings that is not active is held, never failed: no run, no strike (heldModelId).
   */
  modelId: string | null;
  /**
   * Set while this automation's launches are held (technical plan §45.3 and §3.5): the model its runs would name -- modelId, or the runtime's default when it is null -- is a model added in Settings that is not active at the pin of the replica that read it. While held, its invocations wait unlaunched -- no run, no failed run, no strike -- and its cron trigger fires nothing; once the model is active again the held invocations launch oldest first, and a cron occurrence missed meanwhile fires at most once within the catch-up window. This is the model the hold read; null when nothing is held. One spell of holding is told once: a needs_attention row of the decision inbox, for the automation's creator and for administrators (DecisionInboxItem.heldModelId), that stays until the spell ends; a later spell is a new row.
   */
  heldModelId: string | null;
  /**
   * Why heldModelId is not active, set exactly when heldModelId is: the model's status reason, as AddedModel.inactiveReason names it (probe_pending, probe_running, runtime_changed, probe_failed, probe_inconclusive, default_removed, awaiting_confirmation, unpriced, superseded, retired; an open list a later release may add to), kept current while the hold lasts. Null when nothing is held.
   */
  heldReason: string | null;
  /**
   * §12.2 item 4's own health-column success ratio ("12/12 ok", "47/48 ok") -- an ALL-TIME count over automation_runs (postgres.AutomationRunStore.ListRunHealth), computed fresh on every read, never a persisted counter. Null when this automation has never had a terminal (succeeded/failed) run -- an honest "no runs yet", never a fabricated 0/0.
   */
  runHealth?: {
    /**
     * Runs that reached automation_run_status 'succeeded', all-time.
     */
    succeededRuns: number;
    /**
     * Runs that reached EITHER terminal status ('succeeded' or 'failed'), all-time -- the ratio's own denominator.
     */
    terminalRuns: number;
  } | null;
}
/**
 * POST /api/automations's own request body (§8.4). Admin/maintainer only (authz.ActionManageAutomations).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "CreateAutomationRequest".
 */
export interface CreateAutomationRequest {
  name: string;
  prompt: string | null;
  /**
   * @minItems 1
   */
  repos: [AutomationReposElem, ...AutomationReposElem[]];
  triggerType: 'manual' | 'cron' | 'github' | 'linear' | 'webhook';
  /**
   * Required sub-fields depend on triggerType -- see Automation.triggerConfig's own doc comment. Absent/{} is only valid for triggerType manual/webhook.
   */
  triggerConfig?: {
    [k: string]: unknown;
  };
  /**
   * Optional, like CreateSessionRequest.pathScope -- absent/null means unscoped.
   */
  sandboxPathScope?: string[] | null;
  /**
   * Optional, like CreateSessionRequest.mockConfig -- presence (even as {}) means mock_configured=true for every run this automation fans out.
   */
  sandboxMockConfig?: {
    contractsPath?: string | null;
  } | null;
  /**
   * Optional -- absent/empty means no per-automation env vars.
   */
  envVars?: AutomationEnvVarElem[];
  /**
   * Optional (technical plan §45.3). The agent runtime every run of the automation launches its session on, resolved here and stored (Automation.runtime). Absent means the deployment's default runtime (NARVI_AGENT_RUNTIME_DEFAULT) as it is now; naming the default is the same choice, and either needs no more than creating the automation does. Naming any other runtime is an administrator's act: any other role is refused with 403 naming the runtime, before anything is written and whether or not this deployment offers that runtime. A runtime this release does not know, or one this deployment does not offer (pi while NARVI_PI_DEFAULT_MODEL is unset), is refused with 422, as is one that does not declare what every run needs or cannot run the automation's model (modelId, or the runtime's default model when it is absent: its catalogue does not list it, it is a model added in Settings that is not active, or the runtime does not run its provider). Nothing is written on any refusal. A pattern, not an enum, as Session.runtime; this release's runtimes are opencode and pi.
   */
  runtime?: string;
  /**
   * Optional (technical plan §45.3): the model every run of the automation names on its first turn (Automation.modelId), "<provider>/<model id>" as a turn names it. Absent means the runtime's default model. Naming one needs no more than creating the automation does. Checked against the automation's runtime as a session's modelId is, with no credential read: a model the runtime's catalogue does not list (and no model added in Settings under that name), one added in Settings that is not active at the answering replica's pin, or one of a provider the runtime does not run is refused with 422 naming why, and nothing is written.
   */
  modelId?: string;
}
/**
 * 201 response body for POST /api/automations.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "CreateAutomationResponse".
 */
export interface CreateAutomationResponse {
  automation: Automation;
  /**
   * The PLAINTEXT inbound-webhook bearer token, set iff triggerType is 'webhook' -- returned ONLY this once (mirrors WSTokenResponse's own identical 'hashed at rest, plaintext returned exactly once' convention, platform.HashToken/GenerateToken); null for every other triggerType.
   */
  webhookToken: string | null;
}
/**
 * 200 response body for POST /api/automations/{automationID}/webhook-token (review fix: 'webhook token has no rotation/revocation/expiry'). Same 'hashed at rest, plaintext returned exactly once' convention as CreateAutomationResponse.webhookToken -- unlike that field, webhookToken here is never null: this route only ever succeeds for a triggerType 'webhook' automation, and a successful rotation always mints and returns a real fresh token.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "RotateAutomationWebhookTokenResponse".
 */
export interface RotateAutomationWebhookTokenResponse {
  automation: Automation;
  /**
   * The PLAINTEXT, freshly rotated inbound-webhook bearer token -- returned ONLY this once. The OLD token is invalidated immediately: its own hash no longer matches any automation, with no grace period.
   */
  webhookToken: string;
}
/**
 * GET /api/automations's own response body (§8.4's own 'creator/status filters', applied as ?createdBy=<uuid|me>&status=<active|paused> query params). Unbounded (no pagination), matching ListMembersResponse's own identical precedent.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListAutomationsResponse".
 */
export interface ListAutomationsResponse {
  automations: Automation[];
}
/**
 * One automation_runs row's own REST wire shape (migrations/000053_automation_runs.up.sql, §3.5/§8.4). Returned nested under AutomationInvocation.runs by GET /api/automations/{automationID}/invocations (the automations UI, §12.2 item 4, mockups.html's own Automations view: 'expandable invocation → runs rows'). target is a snapshot of automation_invocations.targets' own per-run element, taken at invocation-fan-out time (never re-derived from the parent automation's own, possibly since-changed, repos list). Carries no artifact-summary text of its own (only automations.artifact_summary does, one per CLOSED INVOCATION, already on the Automation DTO above); sessionId is this row's own honest path to the real story (the linked session's timeline/review view already renders it), never a fabricated one-line narrative. A run that failed before any session existed carries failureReason when the platform knows why.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "AutomationRun".
 */
export interface AutomationRun {
  id: string;
  invocationId: string;
  automationId: string;
  target: AutomationReposElem;
  /**
   * Null when this run failed before a session could even be created for its target (automation_runs.session_id, ON DELETE SET NULL). Non-null is this row's own real link to "what actually happened" -- the linked session's own timeline/review view.
   */
  sessionId: string | null;
  /**
   * Matches Postgres automation_run_status exactly.
   */
  status: 'starting' | 'running' | 'succeeded' | 'failed';
  startedAt: string;
  /**
   * Null until this run's own linked turn first reaches Processing (automation.RunTriggerProcessing).
   */
  runningAt: string | null;
  /**
   * Null while status is starting/running.
   */
  completedAt: string | null;
  /**
   * Why this run failed before any session was created for it, when the platform knows (technical plan §3.5 and §45.3, automation_runs.failure_reason): its automation's launch check refused the automation's runtime (Automation.runtime) before any session or sandbox existed. runtime_unknown: not a runtime this release knows. runtime_unconfigured: a runtime this deployment does not offer (pi while NARVI_PI_DEFAULT_MODEL is unset). runtime_capability: the runtime does not declare what every run needs. runtime_model: the runtime cannot run the model the run would use -- its catalogue does not list it, it does not run its provider, or the credential the target repository resolves for that provider is of a kind it does not accept. Each such run is failed, its invocation fails, and the failure counts as one strike toward auto-pause. Null or absent for every other run: one that started a session (the session says what happened), and a launch failure no reason is recorded for (a run recorded before migration 000194 included). An OPEN enum (manifest.json's openEnums): later releases add reasons, and a consumer MUST tolerate a value it does not recognise.
   */
  failureReason?: 'runtime_unknown' | 'runtime_unconfigured' | 'runtime_capability' | 'runtime_model' | null;
}
/**
 * One automation_invocations row's own REST wire shape (migrations/000052_automation_invocations.up.sql, §3.5/§8.4), WITH its own runs nested (see AutomationRun above) -- returned by GET /api/automations/{automationID}/invocations, newest first, bounded (ListInvocationsForAutomation's own LIMIT, mirroring ListPlansResponse's own 'a session's own plan history is expected to stay small' precedent one level up: an automation's own MOST RECENT invocation history, not an unbounded full archive).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "AutomationInvocation".
 */
export interface AutomationInvocation {
  id: string;
  automationId: string;
  /**
   * Matches Postgres automation_invocation_status exactly.
   */
  status: 'pending' | 'succeeded' | 'failed';
  /**
   * len(targets) at fan-out time -- automation_invocations.total_runs.
   */
  totalRuns: number;
  /**
   * Null while status is 'pending' (still waiting on one or more runs).
   */
  closedAt: string | null;
  createdAt: string;
  /**
   * Every automation_runs row fanned out for this invocation (≤ automation.MaxFanOutTargets, i.e. ≤10), oldest first.
   */
  runs: AutomationRun[];
}
/**
 * GET /api/automations/{automationID}/invocations's own response body (the automations UI, §12.2 item 4) -- see AutomationInvocation's own doc comment above for why this is bounded/newest-first rather than a full unbounded history.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListAutomationInvocationsResponse".
 */
export interface ListAutomationInvocationsResponse {
  invocations: AutomationInvocation[];
}
/**
 * One provider_credentials row's own REST wire shape (§25.1/§25.3, migrations/000056_provider_credentials.up.sql). Returned by the create/get/list routes mounted at /api/repos/{owner}/{repo}/provider-credentials, /api/environments/{environmentID}/provider-credentials, and /api/provider-credentials (global) -- scope/scopeTarget are always implied by WHICH of the 3 route groups a request hit, never accepted as a separate request field, so there is no risk of a caller's URL and body disagreeing about scope. The underlying secret value is NEVER included here -- see maskedValue.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ProviderCredential".
 */
export interface ProviderCredential {
  id: string;
  /**
   * Matches Postgres provider_credential_scope exactly.
   */
  scope: 'repo' | 'environment' | 'global';
  /**
   * The repo_full_name ('owner/repo') for scope=repo, the environments.id (stringified) for scope=environment, or null for scope=global.
   */
  scopeTarget: string | null;
  /**
   * Matches Postgres provider_credential_provider exactly. An OPEN enum (manifest.json's openEnums): a consumer MUST tolerate a value it does not recognise.
   */
  provider:
    | 'google'
    | 'anthropic'
    | 'openai'
    | 'baseten'
    | 'cerebras'
    | 'deepseek'
    | 'fireworks'
    | 'groq'
    | 'huggingface'
    | 'minimax'
    | 'minimax-cn'
    | 'mistral'
    | 'moonshotai'
    | 'openrouter'
    | 'together'
    | 'vercel-ai-gateway'
    | 'xai'
    | 'xiaomi';
  /**
   * A FIXED, non-secret placeholder (never a partial reveal of the real value, never derived from it) proving a credential is configured for this (scope, scopeTarget, provider) -- the real value is write-only from this API's own perspective and is never returned by any route, ever.
   */
  maskedValue: string;
  createdAt: string;
  updatedAt: string;
}
/**
 * POST request body for all 3 provider-credentials route groups (repo/environment/global -- see ProviderCredential's own doc comment for why scope/scopeTarget are never body fields). Gated by authz.ActionManageRepoSecrets/ActionManageEnvSecrets/ActionManageGlobalSecrets respectively (admin+maintainer for repo/environment, admin-only for global, §13.3's own already-reserved matrix rows). A duplicate (scope, scopeTarget, provider) is rejected 409 -- rotate the existing credential via PUT instead of creating a second row for it.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "CreateProviderCredentialRequest".
 */
export interface CreateProviderCredentialRequest {
  provider:
    | 'google'
    | 'anthropic'
    | 'openai'
    | 'baseten'
    | 'cerebras'
    | 'deepseek'
    | 'fireworks'
    | 'groq'
    | 'huggingface'
    | 'minimax'
    | 'minimax-cn'
    | 'mistral'
    | 'moonshotai'
    | 'openrouter'
    | 'together'
    | 'vercel-ai-gateway'
    | 'xai'
    | 'xiaomi';
  /**
   * The plaintext credential value -- encrypted at rest (platform.EncryptToken, AES-256-GCM) immediately server-side, never logged, never echoed back in any response. Must not contain a NUL byte (U+0000) -- an embedded NUL later breaks os/exec when the resolved value is written into a spawned sandbox's cmd.Env (cmd/sandbox-agent/main.go's own fetchProviderCredentialSpawnEnv); the httpapi handler enforces this same rule server-side regardless of this pattern, and refuses a line break too (400), which no provider's authentication header can hold.
   */
  value: string;
}
/**
 * PUT request body for /{scope-route}/provider-credentials/{id} -- rotates ONLY the encrypted value. scope/scopeTarget/provider are immutable once a row is created (delete-then-create if a different scope/target/provider is actually wanted) -- this DTO deliberately carries no fields for any of the three.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "UpdateProviderCredentialRequest".
 */
export interface UpdateProviderCredentialRequest {
  /**
   * The new plaintext credential value, replacing the old one -- same encrypt-immediately, never-logged, never-echoed handling as CreateProviderCredentialRequest.value, and the same NUL-byte (U+0000) and line-break exclusion -- see CreateProviderCredentialRequest.value's own description for why.
   */
  value: string;
}
/**
 * GET response body for all 3 provider-credentials route groups -- every row at that one (scope, scopeTarget) pair, one per configured provider. Unbounded (no pagination, matching ListAutomationsResponse's own identical precedent) -- bounded in practice to at most 3 rows (one per Provider) per (scope, scopeTarget).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListProviderCredentialsResponse".
 */
export interface ListProviderCredentialsResponse {
  providerCredentials: ProviderCredential[];
}
/**
 * One sandbox_secrets row's own REST wire shape (§27.1, migrations/000090_sandbox_secrets.up.sql). Returned by the create/get/list routes mounted at /api/repos/{owner}/{repo}/sandbox-secrets, /api/environments/{environmentID}/sandbox-secrets, and /api/sandbox-secrets (global) -- scope/scopeTarget are always implied by WHICH of the 3 route groups a request hit, never accepted as a separate request field, mirroring ProviderCredential's own identical posture exactly. The underlying secret value is NEVER included here -- see maskedValue.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "SandboxSecret".
 */
export interface SandboxSecret {
  id: string;
  /**
   * Matches Postgres sandbox_secret_scope, EXCLUDING 'automation' -- that scope is schema-only as of §27.1 (§27.1: no CRUD endpoint reaches it yet, mirroring how ProviderCredentialScope's own DTO excludes 'user', a scope managed through a completely separate flow).
   */
  scope: 'repo' | 'environment' | 'global';
  /**
   * The repo_full_name ('owner/repo') for scope=repo, the environments.id (stringified) for scope=environment, or null for scope=global.
   */
  scopeTarget: string | null;
  /**
   * The POSIX-shaped environment variable name this secret is injected as into the hooks and services a session spawns and the commands its agent runtime runs (on pi, those commands only, never the runtime's own process) -- validated server-side (internal/domain/sandboxsecret.ValidateName): rejects the reserved NARVI_*, OPENCODE_* and PI_* namespaces and every name another injection mechanism already owns (the provider credentials' names among them).
   */
  name: string;
  /**
   * A FIXED, non-secret placeholder (never a partial reveal of the real value, never derived from it) proving a secret is configured for this (scope, scopeTarget, name) -- the real value is write-only from this API's own perspective and is never returned by any route, ever.
   */
  maskedValue: string;
  createdAt: string;
  updatedAt: string;
}
/**
 * POST request body for all 3 sandbox-secrets route groups (repo/environment/global -- see SandboxSecret's own doc comment for why scope/scopeTarget are never body fields). Gated by authz.ActionManageRepoSecrets/ActionManageEnvSecrets/ActionManageGlobalSecrets respectively -- the SAME 3 already-reserved actions ProviderCredential's own routes use (§27.1: ''s idioms reused throughout'). A duplicate (scope, scopeTarget, name) is rejected 409 -- rotate the existing secret via PUT instead of creating a second row for it.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "CreateSandboxSecretRequest".
 */
export interface CreateSandboxSecretRequest {
  /**
   * POSIX env-var-shaped name (uppercase letters, digits, underscore; must not start with a digit), rejected if it starts with NARVI_, OPENCODE_ or PI_ or exactly matches a name another injection mechanism already owns (the provider credentials' names among them) -- the httpapi handler enforces this server-side (internal/domain/sandboxsecret.ValidateName) regardless of this field's own bare string type. The secret reaches the hooks and services a session spawns and the commands its agent runtime runs, never the runtime's own process on pi.
   */
  name: string;
  /**
   * The plaintext secret value -- encrypted at rest (platform.EncryptToken, AES-256-GCM) immediately server-side, never logged, never echoed back in any response. Must not contain a NUL byte (U+0000), mirroring CreateProviderCredentialRequest.value's own identical rule and rationale.
   */
  value: string;
}
/**
 * PUT request body for /{scope-route}/sandbox-secrets/{id} -- rotates ONLY the encrypted value. scope/scopeTarget/name are immutable once a row is created (delete-then-create if a different scope/target/name is actually wanted) -- this DTO deliberately carries no fields for any of the three, mirroring UpdateProviderCredentialRequest exactly.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "UpdateSandboxSecretRequest".
 */
export interface UpdateSandboxSecretRequest {
  /**
   * The new plaintext secret value, replacing the old one -- same encrypt-immediately, never-logged, never-echoed handling as CreateSandboxSecretRequest.value, and the same NUL-byte (U+0000) exclusion.
   */
  value: string;
}
/**
 * GET response body for all 3 sandbox-secrets route groups -- every row at that one (scope, scopeTarget) pair. Unbounded (no pagination, matching ListProviderCredentialsResponse's own identical precedent) -- in practice bounded by however many distinct secret names an admin/maintainer has configured at that one scope target.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListSandboxSecretsResponse".
 */
export interface ListSandboxSecretsResponse {
  sandboxSecrets: SandboxSecret[];
}
/**
 * One agent configuration document (§27.2, migrations/000215_agent_configs.up.sql): the MCP servers a session's agent may call and extra instructions appended to its own, whatever runtime runs it. One at the global scope, at most one per environment. Returned by GET/PUT /api/agent-config (global, admin only) and GET/PUT /api/environments/{environmentID}/agent-config (maintainers and admins). document is returned in full, plaintext: it is configuration its editors read, never secret material.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "AgentConfig".
 */
export interface AgentConfig {
  /**
   * The document's scope: one environment's, or the global one every session reads.
   */
  scope: 'environment' | 'global';
  /**
   * The environment's id for scope=environment; null for scope=global.
   */
  scopeTarget: string | null;
  document: AgentConfigDocument;
  createdAt: string;
  updatedAt: string;
}
/**
 * An agent configuration document's closed shape: mcpServers, instructions, or both, and no other key at any level; the server refuses anything else with a 400 naming where it is (internal/domain/agentconfig.Parse). Every value is literal: no runtime's substitution syntax applies to it. A credential is not written in the document: secretEnv and secretHeaders name the sandbox secret it is read from at delivery. Bounds the server enforces: 256 KiB in all, 32 servers, 32 instructions.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "AgentConfigDocument".
 */
export interface AgentConfigDocument {
  /**
   * The MCP servers an agent may call, by name: lowercase letters and digits joined by single - or _, at most 64 characters, two names differing only in - and _ refused as one.
   */
  mcpServers?: {
    [k: string]: AgentConfigMCPServer;
  };
  /**
   * Texts appended to the agent's instructions, in order. Each is non-blank, at most 64 KiB, and may hold line breaks and tabs.
   */
  instructions?: string[];
}
/**
 * One MCP server: a command (a local program speaking MCP over stdin and stdout: command, with args, env and secretEnv) or a url (an MCP server over HTTP: url, with headers and secretHeaders), never both and never neither. A command server takes no headers or secretHeaders, a url server no args, env or secretEnv. Each value is one line of at most 4 KiB; a server takes at most 64 args, and at most 64 entries in each of env, secretEnv, headers and secretHeaders.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "AgentConfigMCPServer".
 */
export interface AgentConfigMCPServer {
  /**
   * The one executable a command server runs, never a command line: it holds no whitespace, its arguments go in args. It does not start with ~, which a runtime would read as a home directory: the path is written whole.
   */
  command?: string;
  /**
   * The command's arguments, each literal: none starts with ~, which a runtime would read as a home directory.
   */
  args?: string[];
  /**
   * Added to the command's environment, by name (letters, digits and _, not starting with a digit).
   */
  env?: {
    [k: string]: string;
  };
  /**
   * Added to the command's environment too, by name (the rule env's names follow), each value read at delivery from the sandbox secret its reference names, so the document holds the secret's name and never its value. A name is in env or in secretEnv, never both.
   */
  secretEnv?: {
    [k: string]: AgentConfigSecretReference;
  };
  /**
   * A url server's endpoint: an absolute http or https URL carrying no credentials.
   */
  url?: string;
  /**
   * Sent with every request to a url server, by name (an HTTP token).
   */
  headers?: {
    [k: string]: string;
  };
  /**
   * Sent with every request to a url server too, by name (an HTTP token), each value read at delivery from the sandbox secret its reference names. A header is in headers or in secretHeaders, never both, whatever its case. A server with secretHeaders has an https url, or an http one to loopback (localhost, 127.0.0.0/8, ::1): a secret never crosses the network in clear.
   */
  secretHeaders?: {
    [k: string]: AgentConfigSecretReference;
  };
}
/**
 * A value read at delivery from a sandbox secret (§27.1): prefix, a literal, then the secret's value, the one the session's commands see under that name (repository, then environment, then global). A secret the session does not have leaves its server out of that session, which is warned of it; its other servers run.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "AgentConfigSecretReference".
 */
export interface AgentConfigSecretReference {
  /**
   * The sandbox secret's name, accepted as a sandbox secret's name is: uppercase letters, digits and _, not starting with a digit, outside the reserved names.
   */
  secret: string;
  /**
   * Comes before the secret's value: `Bearer ` for an Authorization header whose secret holds the token alone. One line of at most 4 KiB.
   */
  prefix?: string;
}
/**
 * One opencode_configs row's own REST wire shape (§27.2, migrations/000091_opencode_configs.up.sql). Returned by GET/PUT /api/environments/{environmentID}/opencode-config and GET/PUT /api/opencode-config (global). UNLIKE SandboxSecret/ProviderCredential, document is returned in FULL, plaintext -- this is configuration a human reads and edits in Settings, not secret material (that table's own top migration comment); anything secret-shaped belongs in sandbox_secrets and is referenced from document via OpenCode's own {env:VAR} substitution.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "OpenCodeConfig".
 */
export interface OpenCodeConfig {
  /**
   * Matches Postgres opencode_config_scope exactly -- deliberately no 'repo' (a repo's own committed opencode.json already occupies OpenCode's native 'project' slot, no Narvi table needed) and no 'automation' (no per-automation OpenCode config concept exists).
   */
  scope: 'environment' | 'global';
  /**
   * The environments.id (stringified) for scope=environment, or null for scope=global.
   */
  scopeTarget: string | null;
  /**
   * The raw OpenCode config document (opencode.json shape) -- validated at save only as 'parses as a JSON object, bounded size' (§27.2: OpenCode's own schema drifts with its version, so a Narvi-side copy of it would be a second, staler validator). May reference a sandbox_secrets name via OpenCode's own {env:VAR} substitution syntax; never contains a secret value directly.
   */
  document: {
    [k: string]: unknown;
  };
  createdAt: string;
  updatedAt: string;
}
/**
 * PUT request body for /api/environments/{environmentID}/opencode-config and /api/opencode-config (global) -- create-or-replace (§27.2's own 'at most one row per scope target' singleton, upserted rather than a separate POST/PUT-by-id pair the way ProviderCredential/SandboxSecret use, since there is no id for a caller to ever learn or pass). Gated by authz.ActionManageEnvSecrets (environment scope, maintainer+ -- the §13.3 row that owns environments/env secrets) / authz.ActionManageGlobalSecrets (global scope, admin only -- the §13.3 row that owns integrations/global secrets), reusing the SAME 2 already-reserved actions rather than a new OpenCode-config-specific action (§27.1's ''s idioms reused throughout' extended to §27.2).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PutOpenCodeConfigRequest".
 */
export interface PutOpenCodeConfigRequest {
  /**
   * Same validation as OpenCodeConfig.document: must parse as a JSON object; nothing deeper is checked server-side.
   */
  document: {
    [k: string]: unknown;
  };
}
/**
 * PUT request body for /api/agent-config (global) and /api/environments/{environmentID}/agent-config: create-or-replace, as there is at most one document per scope. Gated by authz.ActionManageGlobalSecrets (global, admin only) and authz.ActionManageEnvSecrets (environment, maintainers and admins), the actions OpenCodeConfig's routes take, and refused to a request carrying an MCP grant: an agent-held credential never changes what every agent runs. Each write and its audit_log row (agent_config.set) commit together.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PutAgentConfigRequest".
 */
export interface PutAgentConfigRequest {
  document: AgentConfigDocument;
}
/**
 * One explicit (from step, outcome) -> to step routing rule (§25.10's 'Edges' entity; one workflow_edges row). Named WorkflowEdge rather than the plan's bare 'Edges'/'Edge': restdtos is a flat namespace and an unprefixed generated 'Edge' type would be needlessly generic -- AutomationReposElem's own entity-prefixed-helper precedent. onStatus is the ONLY thing an edge may condition on (§25.4): the closed 3-value step-outcome vocabulary, a DISTINCT axis from review's Shippable (which is never routed through it). With no explicit edge, 'ok' advances to the next step in order and 'needs_fix'/'blocked' escalate -- fail-conservative; a retry loop is always wired explicitly (internal/domain/workflow.NextStep owns these semantics).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "WorkflowEdge".
 */
export interface WorkflowEdge {
  fromStepId: string;
  /**
   * Matches Postgres workflow_step_outcome_status exactly.
   */
  onStatus: 'ok' | 'needs_fix' | 'blocked';
  /**
   * May equal fromStepId (a wired same-step retry loop) or an earlier step (a backward loop, e.g. §25.9's fix -> audit edge).
   */
  toStepId: string;
}
/**
 * One workflow_step_definitions row plus its outgoing edges (§25.10). order is 1-based and unique per definition, not required contiguous. modelId null means inherit exactly what the session would use today (turns.model_id/sessions.build_model_id -- §25.8's zero-config proof); non-null is the same opaque 'provider/model' passthrough convention modelId fields already use (§25.1/§25.7, no Narvi-side allowlist). effort (§29.8) mirrors modelId's own shape and inherit-when-null semantics exactly, one field over. promptTemplate uses the established '{{variable_name}}' placeholder syntax (§18.6); '{{prompt}}' is the caller's own text. A non-null modelId that no runtime the deployment offers can run (§45.3: a closed catalogue that does not list it, a provider it does not run) is refused when the definition is created or replaced, with 400 naming the step; a model any offered runtime runs saves.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "WorkflowStepDefinition".
 */
export interface WorkflowStepDefinition {
  id: string;
  order: number;
  /**
   * Matches Postgres workflow_step_kind exactly -- a single-value closed enum as of §25.4 (every §25.8 shape is an ordinary agent turn); modeled as an enum, not a literal, so a later phase can add a kind without a shape change.
   */
  kind: 'agent';
  modelId: string | null;
  /**
   * §8.8, §29.8's 'workflow engine echo'. Null means inherit exactly what the session would use today (turns.effort/sessions.build_effort).
   */
  effort: string | null;
  promptTemplate: string;
  /**
   * Matches Postgres workflow_execution_scope exactly (§25.6: child_session is reserved for steps needing real isolation; same_session is the default and what every built-in step uses).
   */
  executionScope: 'same_session' | 'child_session';
  /**
   * Matches Postgres workflow_conversation_continuity exactly (§25.6: fresh is a new OpenCode conversation on the SAME session, never a child session).
   */
  conversationContinuity: 'continue' | 'fresh';
  hitlBefore: boolean;
  hitlAfter: boolean;
  /**
   * §36.2: whether this step mandates an outcome report through the step-outcome tool (POST /sessions/:id/workflow/step-outcome) before its turn ends (workflow_step_definitions.requires_outcome). When true, the step's dispatched prompt carries the tool's instructions, and a turn that completes without the report is failed, after at most one follow-up turn asking for the report alone, the step finishing failed with outcome blocked. Genuinely OPTIONAL: absent means false, the default, which leaves a completed turn with no report advancing on an implicit ok. Always false on a built-in step (§25.8's built-in prompts never call the tool). Responses always carry it.
   */
  requiresOutcome?: boolean;
  /**
   * This step's own explicit outgoing edges -- empty means pure default routing (§25.4). At most one edge per onStatus value (workflow_edges_from_status_uniq).
   */
  edges: WorkflowEdge[];
  /**
   * §25.10's optional canvas-layout attachment: this step's node position on the visual editor's canvas (§25.12). OPAQUE server-side -- stored verbatim (workflow_step_definitions.canvas_position JSONB), round-tripped, never interpreted for any behavior. Genuinely OPTIONAL (may be absent entirely, like CreateSessionRequest.pathScope) AND nullable: absent/null means no layout has ever been saved for this step (true for every built-in and every API-authored definition until a canvas first saves one).
   */
  canvasPosition?: {
    x: number;
    y: number;
  } | null;
}
/**
 * One workflow_definitions row plus its ordered steps (§25.10; mirrors internal/domain/workflow.Definition). Doubles as the eventual editing surface's PUT body -- always the full, current desired state (steps and edges included), never a partial patch, matching UpdateRepoSettingsRequest's own convention -- but NO handler consumes it yet (§25.4 is dark). isBuiltIn marks one of the three seeded system templates; a PUT/DELETE against an isBuiltIn=true definition is refused unconditionally, even for an admin -- a structural invariant (§25.4), not an RBAC row, enforced by the store/handler layer §25.6-56 add. version is a 1-based edit counter (provenance a binding/run pins), not a versioned-content archive.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "WorkflowDefinition".
 */
export interface WorkflowDefinition {
  id: string;
  /**
   * Matches Postgres workflow_lane exactly -- the closed 3-value Lane enum (§25.4, internal/domain/workflow.Lane).
   */
  lane: 'review' | 'request' | 'plan';
  /**
   * Unique per lane (workflow_definitions_lane_name_uniq).
   */
  name: string;
  isBuiltIn: boolean;
  /**
   * Why this definition cannot be edited or deleted, or null when it can. Computed server-side from the SAME check the write path enforces (refusalReasonForMutation, httpapi/workflowdefinitions.go), so a client renders a verdict rather than re-deriving the rules -- an editor that reimplemented them would carry a second copy of the refusal logic AND of its wording, and the two would drift. "has_runs" is the one a client could not derive at all: nothing about runs appears on this shape, so without this field an editor only learns a definition is frozen by failing to save it, after the operator has done the work. All three apply regardless of role, admin included (§25.11). The remedy differs per reason -- duplicate for built_in and has_runs, duplicate-or-unbind for bound -- so a screen must not collapse them into one message.
   */
  editRefusal: 'built_in' | 'bound' | 'has_runs' | null;
  version: number;
  /**
   * Every step, in order. A definition with zero steps is not executable and is rejected (internal/domain/workflow.ValidateDefinition).
   *
   * @minItems 1
   */
  steps: [WorkflowStepDefinition, ...WorkflowStepDefinition[]];
  createdAt: string;
  updatedAt: string;
}
/**
 * One workflow_bindings row (§25.10): which definition, at which version, a (lane, repoFullName) pair resolves to. repoFullName null is the GLOBAL binding for that lane -- §25.4: exactly one per lane, seeded by migration 000057 to point at the lane's system template, and from then on an ordinary, independently-repointable setting that is NEVER absent (so resolution is repo row if present, else the guaranteed global row -- never an 'absent row -> default' branch). A non-null repoFullName ('owner/repo', repo_settings.repo_full_name's exact shape) is a repo override shadowing the global binding for that one repo only. Activation is admin-only (authz.ActionActivateWorkflowBinding, §25.11) -- the same single action gates both scopes.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "WorkflowBinding".
 */
export interface WorkflowBinding {
  id: string;
  /**
   * Matches Postgres workflow_lane exactly. Always equals the bound definition's own lane -- structurally guaranteed (workflow_bindings_definition_lane_fk).
   */
  lane: 'review' | 'request' | 'plan';
  repoFullName: string | null;
  workflowDefinitionId: string;
  /**
   * The definition's version at binding/activation time -- provenance for 'what was active when', alongside WorkflowRun's own start-time pin.
   */
  definitionVersion: number;
  createdAt: string;
  updatedAt: string;
}
/**
 * One workflow_runs row (§25.10) -- READ-ONLY on the wire: runs are created and advanced exclusively by the execution engine (§25.6), never via any request DTO. lane/workflowDefinitionId/definitionVersion are pinned at start time as provenance. 'needs_review' is §25.9's escalation parking state (circuit breaker tripped, or an unrouted needs_fix/blocked outcome): non-terminal, one notice, waiting on a human decision.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "WorkflowRun".
 */
export interface WorkflowRun {
  id: string;
  sessionId: string;
  /**
   * Matches Postgres workflow_lane exactly.
   */
  lane: 'review' | 'request' | 'plan';
  workflowDefinitionId: string;
  definitionVersion: number;
  /**
   * Matches Postgres workflow_run_status exactly. The owning transition table ships with §25.6's engine (§11: every state transition through the machine's table) -- the vocabulary is fixed here so the wire contract never has to change under it.
   */
  status: 'running' | 'needs_review' | 'completed' | 'failed' | 'cancelled';
  createdAt: string;
  updatedAt: string;
  /**
   * Null while the run is non-terminal. goJSONSchema forces the literal *time.Time for the same named-pointer-type UnmarshalJSON reason Plan.decidedAt documents in full.
   */
  finishedAt: string | null;
}
/**
 * One workflow_step_runs row (§25.10) -- READ-ONLY on the wire, one row per ATTEMPT of one step within a run (a retry/revise re-execution is a NEW row, never an update-in-place -- §25.5's COUNT(*) iteration read depends on exactly that). Deliberately omits two persisted columns, mirroring Plan's own documented omissions: outcome_payload (the §25.6 typed step-to-step handoff, internal plumbing the engine consumes -- never re-parsed presentation data) and decision_text (write-side input, carried by WorkflowStepDecideRequest.text and folded into the NEXT attempt's re-execution). modelId/costUsd (§25.15) are neither of them columns on this table -- both are joined through turnId onto the ordinary turn this attempt dispatched as (turns.model_id/turns.cost_usd), since §25.6 makes a workflow step exactly that turn.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "WorkflowStepRun".
 */
export interface WorkflowStepRun {
  id: string;
  workflowRunId: string;
  stepDefinitionId: string;
  /**
   * The ordinary turn this attempt dispatched as (§25.6: 'every step is an ordinary sequential turn'). Null while an awaiting_decision (hitlBefore-gated) attempt exists before any turn does.
   */
  turnId: string | null;
  /**
   * Matches Postgres workflow_step_run_status exactly. Same dark-vocabulary note as WorkflowRun.status: the owning transition table is §25.6's.
   */
  status: 'awaiting_decision' | 'running' | 'completed' | 'failed' | 'cancelled';
  /**
   * Matches Postgres workflow_step_outcome_status exactly. Null until this attempt's own typed outcome is posted (§25.6).
   */
  outcomeStatus: 'ok' | 'needs_fix' | 'blocked' | null;
  /**
   * The posted outcome's advisory free-text summary -- never re-parsed as structured data once posted (§25.6), same discipline as PostReviewVerdictRequest.summary.
   */
  outcomeSummary: string | null;
  /**
   * Matches Postgres workflow_step_decision exactly. Null unless a HITL verdict has been rendered on this attempt (§25.9).
   */
  decision: 'approve' | 'reject' | 'revise' | null;
  /**
   * Null until a HITL verdict is recorded -- mirrors Plan.decidedAt exactly, goJSONSchema *time.Time included (see that field's own doc comment for the full named-pointer-type reason).
   */
  decidedAt: string | null;
  /**
   * The user who decided this attempt's HITL verdict. Null until decided, or for a decision attributed to no direct human user -- mirrors Plan.decidedBy.
   */
  decidedBy: string | null;
  createdAt: string;
  /**
   * Null while this attempt is live (running/awaiting_decision).
   */
  finishedAt: string | null;
  /**
   * §25.15: this attempt's own dispatched model, joined from turns.model_id through turnId -- not a new fact, since §25.6 makes a workflow step an ordinary turn and turns.model_id has persisted the dispatched model since migration 000018. Null means 'inherited whatever the session would use today' (the step definition's own model_id was NULL, §25.8's zero-config default), or that turnId itself is still null -- never a placeholder for 'not loaded yet'.
   */
  modelId: string | null;
  /**
   * §25.15: this attempt's own running cost total in USD, joined from turns.cost_usd through turnId -- accumulated onto the turn as its own step_finish events land (internal/app/sessionactor's own "step_finish" case), in the same transaction that persists each event. Null means no priced cost has arrived for this attempt: an unfinished or just-dispatched step, or one whose every step_finish was unpriced -- input or output tokens with a cost of zero or none, what a model with no price here reports, recorded as unpriced and never as $0 (§25.15) -- and it must never be rendered as a free ($0) step. 0 is a genuine $0.00: only a step_finish that counted no input or output tokens is recorded at zero, and a step with tokens at a reported zero adds nothing to this total. Deliberately NOT internal/adapters/outbound/opencode's own adapter-local turnState.spentUSD (§7.1/§26.7): that accumulator is sandbox-process-local and answers a different, live-turn-only question; this is an independent, Postgres-durable total computed from the same wire signal.
   */
  costUsd: number | null;
}
/**
 * Request body for POST /api/workflow-runs/:runId/steps/:stepRunId/decide (§25.9/§25.10) -- the same shape discipline as decideplan.go's approve/reject. NO handler is registered for this route yet: §25.4 ships the contract only (dark); §25.9 mounts the endpoint, gated by authz.ActionDecideWorkflowStep (own/joined-aware, same row as plan approval, §25.11). verdict is a schema-level enum (matching Postgres workflow_step_decision exactly) because the vocabulary is a closed domain enum, the same modeling choice as PostReviewVerdictRequest.riskLevel -- not the deliberately-unconstrained UpdateMemberRoleRequest.role shape.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "WorkflowStepDecideRequest".
 */
export interface WorkflowStepDecideRequest {
  /**
   * approve continues the run; reject ends it; revise ALWAYS re-executes the same step with text folded in as an additional instruction -- never a direct substitution of a structured artifact (§25.9, mirroring plan mode's own 'revise:' handling). Human-revision loops are exempt from the circuit breaker (§25.9).
   */
  verdict: 'approve' | 'reject' | 'revise';
  /**
   * The human's instruction. Required non-empty for verdict 'revise' (enforced at the application layer by §25.9's handler, which owns the specific 400 message); optional context for 'reject'; ignored for 'approve'.
   */
  text: string | null;
}
/**
 * 200 response body for the decide endpoint (§25.9/§25.10) -- mirrors PlanActionResponse's own minimal confirm-what-happened shape: the decided attempt, the run's resulting status, and the follow-up turn if the verdict dispatched one.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "WorkflowStepDecideResponse".
 */
export interface WorkflowStepDecideResponse {
  stepRunId: string;
  /**
   * The decided attempt's own status after this call -- the full workflow_step_run_status enum for forward-compatibility, matching PlanActionResponse.status's own precedent.
   */
  stepRunStatus: 'awaiting_decision' | 'running' | 'completed' | 'failed' | 'cancelled';
  /**
   * The owning run's status after this call -- e.g. 'failed' after a winning reject ends the run, 'running' after an approve/revise continues it.
   */
  runStatus: 'running' | 'needs_review' | 'completed' | 'failed' | 'cancelled';
  /**
   * The newly enqueued turn's id when this verdict dispatched one (an approve advancing to the next step, a revise re-executing the same step); null when it did not (a reject) -- mirrors PlanActionResponse.turnId.
   */
  turnId: string | null;
}
/**
 * 200 response for GET /api/workflow-definitions (§25.10) -- every workflow_definitions row, built-in and custom alike, each carrying its own full document shape (steps, each with its own outgoing edges). Gated by authz.ActionManageWorkflowDefinitions (maintainer+, §25.11).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListWorkflowDefinitionsResponse".
 */
export interface ListWorkflowDefinitionsResponse {
  definitions: WorkflowDefinition[];
}
/**
 * Request body for POST /api/workflow-definitions (§25.10) -- accepts EITHER a whole new definition document (lane+name+steps; sourceDefinitionId null) OR a {sourceDefinitionId, name} pair duplicating an existing definition (lane/steps omitted -- inherited from the source, deep-copied). Exactly one of the two shapes is valid input; which one applies is enforced at the application layer, never a schema-level oneOf -- the SAME 'closed vocabulary/conditional shape enforced in Go, not in the schema' convention CreateAutomationRequest.triggerConfig and Digest.archDecisions already establish (this file's own top doc comment on why: go-jsonschema produces an untyped interface{} for a nullable object-typed field reached via oneOf/$ref, so a discriminated request shape is always modeled here as one flat object with mode-dependent optional keys instead). Duplication is deep (every step, every edge) and always lands isBuiltIn=false, unbound, at version 1, whatever it was copied from (§25.10) -- the escape hatch a maintainer uses to customize a built-in without ever editing it in place, since PUT/DELETE on an isBuiltIn=true definition is refused unconditionally (§25.4). Steps carry CLIENT-SUPPLIED ids in whole-document mode (WorkflowStepDefinition.id, format uuid) -- the same convention UpdateWorkflowDefinitionRequest uses below -- so a canvas editor can wire an edge to a step it just created, before either has ever been persisted server-side.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "CreateWorkflowDefinitionRequest".
 */
export interface CreateWorkflowDefinitionRequest {
  /**
   * Non-null selects DUPLICATE mode: deep-copy this existing definition (built-in or custom -- a built-in is copyable exactly like anything else, §25.10). Null selects WHOLE-DOCUMENT mode: lane and steps below are then required.
   */
  sourceDefinitionId: string | null;
  /**
   * The new definition's own name -- unique per lane (workflow_definitions_lane_name_uniq). Always required, in both modes.
   */
  name: string;
  /**
   * Required in whole-document mode (sourceDefinitionId null); ignored in duplicate mode, where the copy always inherits the source definition's own lane.
   */
  lane?: 'review' | 'request' | 'plan';
  /**
   * Required, non-empty, in whole-document mode; ignored in duplicate mode, where every step (and edge) is deep-copied from the source instead. Re-validated server-side against internal/domain/workflow.ValidateDefinition's closed model before anything is written.
   *
   * @minItems 1
   */
  steps?: [WorkflowStepDefinition, ...WorkflowStepDefinition[]];
}
/**
 * Request body for PUT /api/workflow-definitions/{id} (§25.10) -- the complete desired state of a definition's own WRITABLE fields (name + steps, each step carrying its own outgoing edges), never a partial patch, mirroring UpdateRepoSettingsRequest's own 'always full state' convention. id/isBuiltIn/lane/version/createdAt/updatedAt are deliberately NOT on this request: id comes from the URL, isBuiltIn and lane are fixed at creation time, version is bumped server-side on every successful write, createdAt/updatedAt are server-maintained -- the same 'read-only fields never appear on the Update request' convention RepoSettings/UpdateRepoSettingsRequest already establish. Refused unconditionally -- before this body is even parsed for validation purposes -- when the target definition is isBuiltIn=true OR is referenced by any workflow_bindings row (§25.10/§25.11's own 'unbound draft' amendment): both are STRUCTURAL refusals, never an RBAC row, so an admin gets the identical refusal a maintainer does. Steps replace the ENTIRE existing set (workflow_step_definitions/workflow_edges cascade-delete from the definition and are re-inserted from this body, never hand-diffed) -- re-validated server-side against internal/domain/workflow.ValidateDefinition's closed model before anything is written; a graph the engine could not execute is rejected with a 4xx naming which rule broke, never a raw constraint violation.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "UpdateWorkflowDefinitionRequest".
 */
export interface UpdateWorkflowDefinitionRequest {
  name: string;
  /**
   * @minItems 1
   */
  steps: [WorkflowStepDefinition, ...WorkflowStepDefinition[]];
}
/**
 * 200 response for GET /api/workflow-bindings (§25.10) -- every (lane, repo) binding, the 3 seeded global rows always included (§25.4: the global binding is never absent). Gated by authz.ActionManageWorkflowDefinitions (§25.11) -- the SAME read gate as the definitions list above: an editor needs to see current bindings to know which definitions it may safely edit (the 'unbound draft' check), even though only authz.ActionActivateWorkflowBinding (admin-only, below) may CHANGE one.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListWorkflowBindingsResponse".
 */
export interface ListWorkflowBindingsResponse {
  bindings: WorkflowBinding[];
}
/**
 * Request body for PUT /api/workflow-bindings (§25.10/§25.11) -- binds (lane, repoFullName) to workflowDefinitionId at its CURRENT version (definitionVersion is pinned server-side from the target definition's own version column at write time, never a client-supplied value -- mirrors WorkflowBinding.definitionVersion's own 'provenance for what was active when' semantics). repoFullName null targets the global (org-wide) binding for lane; a non-null 'owner/repo' targets that repo's own override, shadowing the global binding for that one repo only (§25.4). Admin only (authz.ActionActivateWorkflowBinding) -- the SAME action gates both scopes (§25.11). Idempotent create-or-update: PUTting the SAME (lane, repoFullName) pair twice leaves exactly one row -- two partial unique indexes back this (workflow_bindings_global_uniq/workflow_bindings_repo_uniq, migrations/000057), so the store issues one of two scope-specific upserts, never a single ON CONFLICT that could silently miss the global row's own NULL-valued arbiter (a plain UNIQUE never matches on NULL).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PutWorkflowBindingRequest".
 */
export interface PutWorkflowBindingRequest {
  lane: 'review' | 'request' | 'plan';
  /**
   * null binds the global (org-wide) scope for lane; a non-null 'owner/repo' binds that repo's own override.
   */
  repoFullName: string | null;
  workflowDefinitionId: string;
}
/**
 * 200 response for GET /api/sessions/{id}/workflow-runs (§25.10) -- this session's own workflow_runs rows, newest first. Gated by the SAME session-read gate every other /api/sessions/{id}/... route uses (session exists + the caller is authenticated -- no separate authz.Authorize call, mirroring ListEvents/ListArtifacts' own precedent: authz.ActionViewSessions, §13.3 row 1, already allows every role including viewer, so there is nothing a per-call Authorize would add).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListWorkflowRunsResponse".
 */
export interface ListWorkflowRunsResponse {
  runs: WorkflowRun[];
}
/**
 * 200 response for GET /api/workflow-runs/{runId} (§25.10) -- the run WITH its ordered step runs ('a run without its steps answers no question anybody asks', §25.10). stepRuns is ordered oldest-first by creation -- the chronological execution sequence, including every retry/revise re-attempt (each its own row, never an update-in-place, §25.5). Same session-read gate as ListWorkflowRunsResponse above (resolved via this run's own sessionId).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "WorkflowRunDetail".
 */
export interface WorkflowRunDetail {
  run: WorkflowRun;
  stepRuns: WorkflowStepRun[];
}
/**
 * Response body for POST/GET /api/me/chatgpt-link (§29.3/§29.9): the ChatGPT-account-OAuth link flow's own status, read by the Settings page's own poll loop -- there is no background worker driving this flow forward; the human sitting on the page IS the polling loop (§29.3 point 2), so GET simply reports the current chatgpt_link_attempts/provider_credentials state and, at most, performs ONE throttled upstream poll attempt per call. DELETE /api/me/chatgpt-link (unlink) returns 204 with no body, not this shape.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ChatGPTLinkStatus".
 */
export interface ChatGPTLinkStatus {
  /**
   * unlinked: no attempt in progress and no linked account. pending: a device-flow attempt is in progress (verificationUrl/userCode/expiresAt are populated). linked: a ChatGPT account is linked and its stored token is healthy. needs_relink: was linked, but the refresh pump's own terminal failure (§29.5: invalid_grant/refresh_token_reused) means it is no longer served to any sandbox -- the Settings card's own 'reconnect your ChatGPT account' case.
   */
  status: 'unlinked' | 'pending' | 'linked' | 'needs_relink';
  /**
   * Populated only when status is 'pending' -- always the literal https://auth.openai.com/codex/device (§29.2/§29.3), included so the UI never hardcodes it independently.
   */
  verificationUrl?: string | null;
  /**
   * Populated only when status is 'pending' -- the short code the human enters at verificationUrl.
   */
  userCode?: string | null;
  /**
   * Populated only when status is 'pending' -- this device-flow attempt's own expiry (chatgpt_link_attempts.expires_at); past this time a fresh POST starts a new attempt. goJSONSchema forces the literal time.Time type (no leading '*' here, unlike Plan.decidedAt's own required-field precedent -- this key is OPTIONAL, so go-jsonschema's own omitempty pointer-wrapping already adds the one pointer level this field needs; combining that wrapping with an already-pointer goJSONSchema.type produced a double pointer, **time.Time, verified directly against a real regen during this Step).
   */
  expiresAt?: string | null;
}
/**
 * Response body for GET /api/models -- §8.8's own 'Catalog' deliverable (§8 item 8; §29; §25.2). STRUCTURAL DECISION, named here since §29 leaves it open: sourced from a control-plane-embedded snapshot of OpenCode's own GET /provider catalog (live-verified against the pinned OpenCode 1.17.15 binary during this Step's own implementation), NOT a live per-sandbox proxy -- the control-plane image does not ship the OpenCode binary (§29.9's own identical reasoning for why the ChatGPT device-flow client is a direct CP-side adapter rather than brokered through a spawned sandbox), so there is no running OpenCode server this endpoint could query live even if it wanted to. This is the SAME 'pinned known-good set' convention §7 already established for the sandbox-side per-turn fallback (the opencode adapter's own resolveProviderModel/fallbackModel), applied here as the control plane's ONLY source rather than a fallback of last resort -- OpenCode's snapshot is kept by hand until its removal and serves this endpoint; pi's catalogue is generated from the pinned runtime's model data and checked in CI, and serves no endpoint yet; settingsModels lists beside it the models an administrator added in Settings for pi that are active at the answering replica's pin (technical plan §45.3). Scope: the 3 providers §25.1 already wires credential injection for (google/anthropic/openai) -- every model id is the exact catalog id OpenCode itself recognizes, usable verbatim as the '<providerId>/<modelId>' string modelId/buildModelId/effort/buildEffort already accept end to end today (§25.1's own 'no Narvi-side allowlist' passthrough, unchanged by this catalog's existence -- it is a discovery aid, never a validating allowlist).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelCatalog".
 */
export interface ModelCatalog {
  providers: ModelCatalogProvider[];
  /**
   * The models an administrator added in Settings (GET /api/models/added) that are active at the pin of the replica that answered, by provider then model id, possibly none (technical plan §45.3): the ones a turn on a pi session may name, as "<provider>/<id>", beside pi's generated catalogue. A model that is not active (AddedModel.inactiveReason) is not listed; a turn naming it is refused. Never chosen for a review's counter-reviewer, which picks among generated models only; a person may name one.
   */
  settingsModels: ModelCatalogSettingsModel[];
}
/**
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelCatalogProvider".
 */
export interface ModelCatalogProvider {
  /**
   * The catalog provider id, e.g. "openai" -- the exact string used as the '<providerId>/...' prefix, matching internal/domain/providercredential.Provider's own values.
   */
  id: string;
  models: ModelCatalogModel[];
}
/**
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelCatalogModel".
 */
export interface ModelCatalogModel {
  /**
   * The catalog model id, e.g. "gpt-5.3-codex-spark" -- combine with the owning ModelCatalogProvider.id and a "/" to get the exact modelId/buildModelId string this Step's own generic passthrough already accepts.
   */
  id: string;
  /**
   * Human-readable display name.
   */
  name: string;
  /**
   * Total context window, in tokens.
   */
  contextWindow: number;
  /**
   * Whether this model supports tool calling -- OpenCode's own catalog capabilities.toolcall.
   */
  toolCall: boolean;
  /**
   * Whether this model exposes a reasoning-effort dial at all -- OpenCode's own catalog capabilities.reasoning. False means variants is always empty for this model: effort has nothing to override.
   */
  reasoning: boolean;
  /**
   * The valid effort/buildEffort override values for THIS model, e.g. ["none","low","medium","high","xhigh"] for an OpenAI reasoning model, or ["high","max"] for anthropic/claude-sonnet-4-5 (both live-verified during this Step) -- owned per-model by OpenCode's own catalog (§29.8), never a Narvi-side enum. The composer's own model/effort selector (§12.2 item 1, Phase 7) reads this list to populate its effort dropdown once a model is chosen.
   */
  variants: string[];
  cost: ModelCatalogCost;
}
/**
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelCatalogCost".
 */
export interface ModelCatalogCost {
  /**
   * USD per million input tokens.
   */
  input: number;
  /**
   * USD per million output tokens.
   */
  output: number;
  /**
   * USD per million cache-read tokens when this model supports prompt caching; null otherwise.
   */
  cacheRead?: number | null;
  /**
   * USD per million cache-write tokens when this model supports prompt caching; null otherwise.
   */
  cacheWrite?: number | null;
}
/**
 * One model added in Settings and active at the answering replica's pin (technical plan §45.3), as a turn may name it: on pi only, at the efforts its last probe kept, priced at the row's prices.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelCatalogSettingsModel".
 */
export interface ModelCatalogSettingsModel {
  /**
   * The runtime the model runs on: "pi" alone today.
   */
  runtime: string;
  /**
   * The provider pi reaches the model through, e.g. "anthropic": the "<provider>/" prefix of the name a turn gives it.
   */
  provider: string;
  /**
   * The provider's id of the model, with no provider prefix: a turn names it "<provider>/<id>".
   */
  id: string;
  /**
   * The display name the administrator gave it, or its id when none.
   */
  name: string;
  /**
   * Total context window, in tokens, as the administrator declared it.
   */
  contextWindow: number;
  /**
   * The efforts a turn on it may name, in pi's order (off, minimal, low, medium, high, xhigh, max): the declared efforts its last probe at this pin kept. Never empty.
   *
   * @minItems 1
   */
  variants: [string, ...string[]];
  /**
   * The effort a turn on it runs at when it names none, one of variants: the control plane sends it explicitly.
   */
  defaultEffort: string;
  cost: AddedModelPrices;
}
/**
 * A model's four base prices, in US dollars per million tokens, with at most six decimals: no tiers. input and output must be above 0, cacheRead and cacheWrite 0 or more, each at most 999999.999999; a write breaking one is refused 422 naming the price ("prices.input: must be above 0").
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "AddedModelPrices".
 */
export interface AddedModelPrices {
  /**
   * USD per million input tokens, above 0.
   */
  input: number;
  /**
   * USD per million output tokens, above 0.
   */
  output: number;
  /**
   * USD per million cache-read tokens, 0 or more.
   */
  cacheRead: number;
  /**
   * USD per million cache-write tokens, 0 or more.
   */
  cacheWrite: number;
}
/**
 * One model an administrator added in Settings beside pi's generated catalogue (technical plan §45.3): GET /api/models/added lists them (AddedModelList), and every write under /api/models/added answers the model it wrote. Readable by every signed-in role (authz.ActionViewAnalytics, as GET /api/models): prices are not secret. Every write is admin only (authz.ActionManageAddedModels) and is one audit_log row (added_model.create, .update, .confirm_prices, .set_default, .probe, .retire, .restore) in the write's own transaction. The generated catalogue is never edited: an id it lists is refused (409), and a row whose id it lists after a pin bump reads superseded. Whether a model serves is derived on every read, never stored (status, inactiveReason), from the row and its current revision's probes at the answering replica's pin (lastProbe is the latest of them). A write that needs a probe queues one in its own transaction. A turn on a pi session runs the model while it is active, declared to pi at the efforts its last probe kept and at an explicit effort, the default when the turn names none; a turn naming it while it is not active is refused at dispatch, naming why, and earlier where a model is named: a session's create and a turn's with 422, a workflow definition's save with 400. GET /api/models lists the active ones (ModelCatalog.settingsModels).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "AddedModel".
 */
export interface AddedModel {
  id: string;
  /**
   * The runtime the model is added to: "pi" alone today, since OpenCode's catalogue is open.
   */
  runtime: string;
  /**
   * The provider pi reaches the model through, with the deployment's key for it. An OPEN enum (manifest.json's openEnums): a consumer MUST tolerate a value it does not recognise.
   */
  provider:
    | 'anthropic'
    | 'baseten'
    | 'cerebras'
    | 'deepseek'
    | 'fireworks'
    | 'google'
    | 'groq'
    | 'huggingface'
    | 'minimax'
    | 'minimax-cn'
    | 'mistral'
    | 'moonshotai'
    | 'openai'
    | 'openrouter'
    | 'together'
    | 'vercel-ai-gateway'
    | 'xai'
    | 'xiaomi';
  /**
   * The provider's id of the model, with no provider prefix: a turn names it "<provider>/<modelId>", whose provider ends at the first slash. An id may hold slashes itself, as an aggregator names a maker's model ("<maker>/<model>"): the platform refuses one with a segment that is empty or does not start with a letter or a digit. An OPEN pattern (manifest.json's openPatterns): a later version may accept more, never less, so a consumer MUST tolerate a value this pattern refuses.
   */
  modelId: string;
  /**
   * The display name the administrator gave it, or null for none.
   */
  name: string | null;
  /**
   * The thinking levels the administrator declared, unique, in pi's order (off, minimal, low, medium, high, xhigh, max). The probe tests each; this list is never edited by a probe.
   *
   * @minItems 1
   */
  declaredEfforts: [
    'off' | 'minimal' | 'low' | 'medium' | 'high' | 'xhigh' | 'max',
    ...('off' | 'minimal' | 'low' | 'medium' | 'high' | 'xhigh' | 'max')[]
  ];
  /**
   * The level a turn runs at when it names none: one of declaredEfforts.
   */
  defaultEffort: 'off' | 'minimal' | 'low' | 'medium' | 'high' | 'xhigh' | 'max';
  /**
   * The context window, in tokens: from 1,024 to 10,000,000.
   */
  contextWindow: number;
  prices: AddedModelPrices;
  /**
   * The https clone URL of the repository the model's probe session runs in, with the deployment's credentials only.
   */
  probeRepoUrl: string;
  /**
   * The row's revision, from 1: every edit, default change and restore is a new one, and the model is inactive until a probe at the new revision passes. A write that names a revision (UpdateAddedModelRequest, ConfirmAddedModelPricesRequest, SetAddedModelDefaultRequest) is refused 409 when the row moved past it.
   */
  revision: number;
  /**
   * Whether a turn may run on the model at the pin of the replica that answered: active once a probe at its current revision, run at that pin, passed and kept its default effort. An OPEN enum (manifest.json's openEnums): a consumer MUST tolerate a value it does not recognise.
   */
  status: 'active' | 'inactive';
  /**
   * Why the model is inactive, null when active. An open list: a consumer MUST tolerate a value it does not recognise. In precedence: "retired" (an administrator retired it; restore it), "superseded" (the generated catalogue now lists its id, so the generated model serves), "unpriced" (its input or output price is not above 0, which no write accepts), "awaiting_confirmation" (a price is outside the band and no second administrator confirmed this revision's prices: see pricesOutsideBand), "probe_pending" (no probe at this revision and pin has answered: none was queued, one is queued, or the last was inconclusive and its retry is due), "probe_running" (its probe at this revision and pin is running), "runtime_changed" (a probe passed at another pin and none at this one has answered yet: the automatic re-probe brings it back), "probe_failed" (the last probe at this revision and pin failed: lastProbe.reason says why; an edit or POST .../probe brings it back), "probe_inconclusive" (the last probes at this revision and pin were inconclusive up to the retry cap: POST .../probe brings it back), "default_removed" (the last probe passed without keeping the default effort: pick one of lastProbe.keptEfforts, a new revision probed again).
   */
  inactiveReason: string | null;
  /**
   * Each price outside the band, in the order input, output, cacheRead, cacheWrite; empty when every price is in band. The band is computed by the replica that answered, from its generated catalogue: per provider and kind, from one tenth of the lowest to ten times the highest price of that kind among the provider's priced models; a cache price of 0 is always in band; a kind with no price above 0 there has no band. While a price is outside and unconfirmed for this revision, the model reads awaiting_confirmation and is never probed.
   */
  pricesOutsideBand: AddedModelPriceOutsideBand[];
  /**
   * The administrator who set the current prices: the one who added the model, or the last to change a price. That administrator cannot confirm them.
   */
  pricesSetByUserId: string;
  /**
   * The second administrator who confirmed the current prices, or null. A price edit voids a confirmation; any other edit keeps it.
   */
  priceConfirmedByUserId: string | null;
  /**
   * When an administrator retired the model, or null. A retired model is kept, since turns keep naming it; restoring it clears this as a new revision.
   */
  retiredAt: string | null;
  /**
   * The administrator who added the model.
   */
  createdByUserId: string;
  lastProbe?: AddedModelProbe;
  createdAt: string;
  updatedAt: string;
}
/**
 * One price of an AddedModel outside the band (AddedModel.pricesOutsideBand): the figure and the band it is outside of.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "AddedModelPriceOutsideBand".
 */
export interface AddedModelPriceOutsideBand {
  /**
   * Which price.
   */
  kind: 'input' | 'output' | 'cacheRead' | 'cacheWrite';
  /**
   * The price, in USD per million tokens.
   */
  price: number;
  /**
   * The band's lower bound, in USD per million tokens: one tenth of the lowest price of this kind among the provider's priced models in the generated catalogue. Null when that catalogue has no price of this kind above 0 for the provider, so any price above 0 needs a second administrator.
   */
  bandMin: number | null;
  /**
   * The band's upper bound: ten times the highest such price. Null whenever bandMin is.
   */
  bandMax: number | null;
}
/**
 * The latest probe of the model's current revision, at any pin, that a newer revision or a retire did not supersede. Absent when no probe was queued at this revision.
 */
export interface AddedModelProbe {
  /**
   * queued (waiting for a replica at its pin), running (its session runs its turns), passed, failed (reason says why) or inconclusive (retried after a backoff, up to a cap). An OPEN enum (manifest.json's openEnums): a consumer MUST tolerate a value it does not recognise.
   */
  status: 'queued' | 'running' | 'passed' | 'failed' | 'inconclusive';
  /**
   * Why it was queued: added or edited (an administrator's write, or the confirmation of its prices), requested (POST .../probe), runtime_changed (a replica pinning another runtime version re-probes the model) or retry (after an inconclusive probe). The last two start without a person asking and wait while autonomy is frozen. An OPEN enum (manifest.json's openEnums): a consumer MUST tolerate a value it does not recognise.
   */
  trigger: 'added' | 'edited' | 'requested' | 'runtime_changed' | 'retry';
  /**
   * The model's revision the probe tested.
   */
  revision: number;
  /**
   * Why a failed probe failed, or why an inconclusive one was; null otherwise. An open list: a consumer MUST tolerate a value it does not recognise. Failed: "refused" (the provider or pi refused the model), "unpriced" (its turns completed with no priced step), "no_tool_call" (the first turn made no tool call that succeeded), "no_runtime_version" (a turn recorded no runtime version), "no_deployment_credential" (the probe repository resolves no deployment credential of a kind pi accepts for the provider; no session was created), "repository_refused" (this deployment does not serve the probe repository; no session was created). Inconclusive: "turn_inconclusive", "mixed_runtime_versions", "deadline", "session_not_created".
   */
  reason: string | null;
  /**
   * The runtime its turns ran on, null until its verdict and when they recorded none.
   */
  runtimeName: string | null;
  /**
   * The runtime version (the pin) its turns ran on, null until its verdict and when they recorded none or two.
   */
  runtimeVersion: string | null;
  /**
   * A passed probe's efforts whose turn passed, in pi's order. Absent for any other probe.
   */
  keptEfforts?: string[];
  /**
   * A passed probe's declared efforts whose turn did not pass, each with its turn's verdict ("refused", "unpriced"). Absent for any other probe.
   */
  removedEfforts?: {
    [k: string]: string;
  };
  /**
   * The probe's session, null until it started and for a probe that failed before creating one.
   */
  sessionId: string | null;
  queuedAt: string;
  /**
   * When its verdict was written, null while queued or running.
   */
  finishedAt: string | null;
}
/**
 * One probe of a model added in Settings (technical plan §45.3): a session the control plane creates with no creator, on pi, in the model's probe repository, with the deployment's credentials only, running one short turn per declared effort -- the first, at the default effort, also asks for one read-only tool call -- each naming the model and its effort. The probe passes when the first turn's tool call succeeded and its turns completed with a step priced above 0, keeping the efforts whose turn did; the model is then active at the pin its turns ran on (runtimeVersion).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "AddedModelProbe".
 */
export interface AddedModelProbe1 {
  /**
   * queued (waiting for a replica at its pin), running (its session runs its turns), passed, failed (reason says why) or inconclusive (retried after a backoff, up to a cap). An OPEN enum (manifest.json's openEnums): a consumer MUST tolerate a value it does not recognise.
   */
  status: 'queued' | 'running' | 'passed' | 'failed' | 'inconclusive';
  /**
   * Why it was queued: added or edited (an administrator's write, or the confirmation of its prices), requested (POST .../probe), runtime_changed (a replica pinning another runtime version re-probes the model) or retry (after an inconclusive probe). The last two start without a person asking and wait while autonomy is frozen. An OPEN enum (manifest.json's openEnums): a consumer MUST tolerate a value it does not recognise.
   */
  trigger: 'added' | 'edited' | 'requested' | 'runtime_changed' | 'retry';
  /**
   * The model's revision the probe tested.
   */
  revision: number;
  /**
   * Why a failed probe failed, or why an inconclusive one was; null otherwise. An open list: a consumer MUST tolerate a value it does not recognise. Failed: "refused" (the provider or pi refused the model), "unpriced" (its turns completed with no priced step), "no_tool_call" (the first turn made no tool call that succeeded), "no_runtime_version" (a turn recorded no runtime version), "no_deployment_credential" (the probe repository resolves no deployment credential of a kind pi accepts for the provider; no session was created), "repository_refused" (this deployment does not serve the probe repository; no session was created). Inconclusive: "turn_inconclusive", "mixed_runtime_versions", "deadline", "session_not_created".
   */
  reason: string | null;
  /**
   * The runtime its turns ran on, null until its verdict and when they recorded none.
   */
  runtimeName: string | null;
  /**
   * The runtime version (the pin) its turns ran on, null until its verdict and when they recorded none or two.
   */
  runtimeVersion: string | null;
  /**
   * A passed probe's efforts whose turn passed, in pi's order. Absent for any other probe.
   */
  keptEfforts?: string[];
  /**
   * A passed probe's declared efforts whose turn did not pass, each with its turn's verdict ("refused", "unpriced"). Absent for any other probe.
   */
  removedEfforts?: {
    [k: string]: string;
  };
  /**
   * The probe's session, null until it started and for a probe that failed before creating one.
   */
  sessionId: string | null;
  queuedAt: string;
  /**
   * When its verdict was written, null while queued or running.
   */
  finishedAt: string | null;
}
/**
 * GET /api/models/added response body: every model added in Settings, retired ones included, sorted by provider then model id. Readable by every signed-in role (authz.ActionViewAnalytics).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "AddedModelList".
 */
export interface AddedModelList {
  models: AddedModel[];
}
/**
 * POST /api/models/added's request body: adds a model to pi beside its generated catalogue, at revision 1, its prices set by the caller (admin only, authz.ActionManageAddedModels). A field it breaks is refused 422 naming the field ("declaredEfforts: ..."); an id the generated catalogue lists, whatever the capitals of either, or one already added under this provider, is refused 409. Answers 201 with the AddedModel, inactive: awaiting_confirmation when a price is outside the band, probe_pending otherwise.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "CreateAddedModelRequest".
 */
export interface CreateAddedModelRequest {
  /**
   * A provider of AddedModel.provider whose models pi serves through one API, so neither fireworks nor openrouter: refused 422 otherwise, the refusal saying why.
   */
  provider: string;
  /**
   * The provider's id of the model, with no provider prefix: 1 to 128 characters, letters, digits, '.', '_', ':' or '-', in segments split by '/', each starting with a letter or a digit.
   */
  modelId: string;
  /**
   * An optional display name: at most 200 characters, no leading or trailing space, no control character. Null or empty for none.
   */
  name?: string | null;
  /**
   * At least one of pi's levels, unique, in pi's order: off, minimal, low, medium, high, xhigh, max.
   */
  declaredEfforts: string[];
  /**
   * One of declaredEfforts.
   */
  defaultEffort: string;
  /**
   * From 1,024 to 10,000,000 tokens.
   */
  contextWindow: number;
  prices: AddedModelPrices;
  /**
   * The https clone URL of the repository the probe session runs in.
   */
  probeRepoUrl: string;
}
/**
 * PUT /api/models/added/{addedModelID}'s request body: replaces every field but the provider and the model id, as a new revision (admin only, authz.ActionManageAddedModels). Refused 409 when revision is not the row's (someone changed it since you read it: read it again) or when the model is retired; 422 naming a field it breaks, as CreateAddedModelRequest; 409 when the generated catalogue now lists the model. A changed price makes the caller the prices' setter and voids a second administrator's confirmation; any other change keeps it. Answers 200 with the AddedModel.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "UpdateAddedModelRequest".
 */
export interface UpdateAddedModelRequest {
  /**
   * The revision the caller read (AddedModel.revision).
   */
  revision: number;
  /**
   * As CreateAddedModelRequest.name: absent, null or empty clears it.
   */
  name?: string | null;
  /**
   * As CreateAddedModelRequest.declaredEfforts.
   */
  declaredEfforts: string[];
  /**
   * One of declaredEfforts.
   */
  defaultEffort: string;
  /**
   * From 1,024 to 10,000,000 tokens.
   */
  contextWindow: number;
  prices: AddedModelPrices;
  /**
   * The https clone URL of the repository the probe session runs in.
   */
  probeRepoUrl: string;
}
/**
 * POST /api/models/added/{addedModelID}/confirm-prices's request body: a second administrator confirms the prices of the revision they read, outside the band (admin only, authz.ActionManageAddedModels). Refused 409 when revision is not the row's, when the model is retired, or when these prices are already confirmed; 403 when the caller set these prices; 422 when every price is in band (nothing to confirm). A deployment with one administrator cannot confirm a price outside the band. Answers 200 with the AddedModel.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ConfirmAddedModelPricesRequest".
 */
export interface ConfirmAddedModelPricesRequest {
  /**
   * The revision whose prices the caller read and confirms (AddedModel.revision).
   */
  revision: number;
}
/**
 * POST /api/models/added/{addedModelID}/default's request body: picks the level a turn runs at when it names none, as a new revision (admin only, authz.ActionManageAddedModels). Refused 409 when revision is not the row's or when the model is retired; 422 when defaultEffort is not one of the declared efforts. Answers 200 with the AddedModel.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "SetAddedModelDefaultRequest".
 */
export interface SetAddedModelDefaultRequest {
  /**
   * The revision the caller read (AddedModel.revision).
   */
  revision: number;
  /**
   * One of the model's declared efforts.
   */
  defaultEffort: string;
}
/**
 * Response body for GET /api/admin/shadow-compare ('s own 'shadow-comparison tooling for review' deliverable, reusing §9.4/§18.5's shadow-mode discipline: 'the same mechanism is used again for every future model swap'). §29 has no dedicated design subsection for this piece -- this is a deliberately minimal, from-scratch interpretation, named as such: a READ-ONLY, side-effect-free comparison of two ALREADY-COMPLETED turns (e.g. the same PR/prompt dispatched once on the active model and once on a shadow/candidate model or effort, or a session's own two differently-configured re-runs), never a re-execution orchestrator -- 'shadow' here means 'never affects either compared turn or its session', the same never-act-only-observe posture §18.5 requires stay permanent, applied to model/effort evaluation rather than classifier routing. Cost is deliberately NOT included: no per-turn cost column exists anywhere in this schema today (§7.1's own named, unclosed debt -- 'per-model cost attribution ... is not designed here'), and inventing one for this endpoint alone would be exactly the kind of shape invention this Step's own hard constraints forbid.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ShadowComparisonReport".
 */
export interface ShadowComparisonReport {
  turnA: ShadowComparisonTurn;
  turnB: ShadowComparisonTurn;
}
/**
 * One side of a ShadowComparisonReport -- mirrors the subset of the turns table (migrations/000005_turns.up.sql, 000018_session_repos.up.sql, 000063_turn_session_effort.up.sql) this comparison actually reads. No turn-level failureReason: unlike sessions.failure_reason, there is no such column on turns itself (that taxonomy is derived at the SESSION level from a turn's own outcome, internal/domain/turn/failurereason.go) -- status alone is this DTO's own outcome signal.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ShadowComparisonTurn".
 */
export interface ShadowComparisonTurn {
  turnId: string;
  sessionId: string;
  modelId: string | null;
  effort: string | null;
  /**
   * Matches Postgres turn_status exactly, same enum as CreateTurnResponse.status.
   */
  status: 'pending' | 'dispatched' | 'processing' | 'completed' | 'failed' | 'cancelled';
  createdAt: string;
  /**
   * goJSONSchema forces the literal *time.Time type -- see Plan.decidedAt's own doc comment.
   */
  dispatchedAt: string | null;
  /**
   * goJSONSchema forces the literal *time.Time type -- see Plan.decidedAt's own doc comment.
   */
  completedAt: string | null;
  /**
   * completedAt minus dispatchedAt, in seconds; null until both are set.
   */
  durationSeconds: number | null;
}
/**
 * One merge criterion a pull request does not meet (technical plan §21.2): what still stands between it and a merge, as the server's one merge assessment lists it. DecisionInboxItem.unmetCriteria lists them for a pull-request row, and the 409 of POST /api/decision-inbox/merge carries an array of them under unmetCriteria, beside its error text, when the merge criteria refuse the pull request. Listed in the server's fixed criterion order. Display data: the Merge endpoint re-reads every fact at click time.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "MergeCriterion".
 */
export interface MergeCriterion {
  /**
   * Which criterion this is, a stable identifier. The exclusions (draft, sentinel_fix_follow_up, handoff, release_cut) are listed alone; required_check is listed once per required check the head does not satisfy. An open enum: a consumer must accept a value it does not recognise, which a later criterion adds, and may show it by its reason.
   */
  criterion:
    | 'draft'
    | 'sentinel_fix_follow_up'
    | 'handoff'
    | 'release_cut'
    | 'review_decision'
    | 'changes_requested'
    | 'platform_authored'
    | 'open_findings'
    | 'could_not_read_findings'
    | 'dismissed_findings'
    | 'needs_human_label'
    | 'verdict_current'
    | 'ci_read'
    | 'required_checks_read'
    | 'required_check'
    | 'ci'
    | 'shippable'
    | 'diff_size'
    | 'blast_radius_read'
    | 'sensitive_path';
  /**
   * What the criterion waits on, which tells a pull request still waiting apart from one refused: unread, a fact that could not be read and a retry may decide; review, the verdict (none, not current, not auto) or an open finding; failed, CI or a required check that failed; waiting, CI or a required check still running or not reported yet; needs_person, a fact only a person changes (a label, a requested change, a size or path rule, an exclusion, or CI that reported no result). An open enum: a consumer must accept a value it does not recognise, and may show the entry by its reason.
   */
  kind: 'unread' | 'review' | 'failed' | 'waiting' | 'needs_person';
  /**
   * The required check's name for criterion required_check; null for every other criterion.
   */
  subject: string | null;
  /**
   * The sentence a person reads, display only: never parsed, never an instruction. The 409's error text joins the reasons of the entries that are not waived.
   */
  reason: string;
  /**
   * True when an applicable acceptance lifts this entry (technical plan §21.1b: the verdict's class or the diff size). A waived entry does not refuse, but it stays listed: the pull request is mergeable only because a person accepted it. The auto-merge worker never applies an acceptance, so it never waives.
   */
  waived: boolean;
}
/**
 * §16 ('decision inbox: read model + API', §16): one decision-inbox row. Only the fields relevant to `kind` are populated -- every OTHER field is present but null, matching this schema's own established nullability convention (this file's own top doc comment: 'nullable means a required key whose value may be JSON null'). Mirrors internal/app/decisioninbox.Item 1:1 -- see that type's own doc comment for the full per-kind field mapping (PR fields for ready_to_merge/needs_review, plan fields for awaiting_approval, session/automation/outbox fields for needs_attention). provenanceKind/provenanceRepoFullName/provenancePattern are a FLATTENED nested object (mirrors internal/domain/decisioninbox.Provenance's own three fields) rather than a nullable $ref: this schema's own codegen tooling (go-jsonschema) has no established precedent anywhere else in this file for a nullable object-typed field via oneOf/$ref, and produces an untyped interface{} for one -- flattening keeps every field here a plain, typed, nullable scalar, consistent with every other kind-conditional field on this same object.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "DecisionInboxItem".
 */
export interface DecisionInboxItem {
  /**
   * Matches internal/domain/decisioninbox.Kind's own four values exactly (§16.1). needs_attention is present for an admin caller (§16.1's own parenthetical), and for any other caller only as a held automation that caller created (heldModelId, technical plan §45.3) -- enforced server-side, never a client-side filter.
   */
  kind: 'ready_to_merge' | 'needs_review' | 'awaiting_approval' | 'needs_attention';
  /**
   * Technical plan §40.2: true on a ready_to_merge row whose repository has auto-merge armed while autonomy is frozen (ListDecisionInboxResponse.autonomyFreeze) -- the auto-merge worker would merge it, and the freeze holds that merge. The row stays listed and a person's own Merge click still works: the freeze never holds a person. False on every other row, and on every row when autonomy is not frozen or the freeze could not be read.
   */
  heldByFreeze: boolean;
  title: string;
  /**
   * When this row first became a pending decision -- the ranking (§16.1: 'by decision cost then age') and staleness reference point. For a PR row this is an APPROXIMATION (the PR's own GitHub creation time, not the instant it became assigned/eligible for this specific user) -- see internal/app/decisioninbox.Item.EnteredQueueAt's own doc comment for why, and for the direction this approximation errs in (it can only ever UNDER-state how recently a PR became a decision, so `stale` below can over-fire on an old-but-recently-assigned PR).
   */
  enteredQueueAt: string;
  /**
   * The response's own generation instant minus enteredQueueAt, in seconds.
   */
  ageSeconds: number;
  /**
   * True once age exceeds the configured staleness threshold (§16.1: '>48h, configurable').
   */
  stale: boolean;
  /**
   * Set for any PR-shaped row -- kind=ready_to_merge/needs_review, AND the handoff sub-case of kind=awaiting_approval (a PR carrying the handoff label rides awaiting_approval instead of an ordinary code-review kind, but is still a PR row); null for a plan/session/automation/outbox row.
   */
  repoFullName: string | null;
  prNumber: number | null;
  htmlUrl: string | null;
  /**
   * The PR's current head SHA at the moment this response's own scmAsOf snapshot was taken -- what a Merge click must still match server-side at click time (§16.2, §5.2).
   */
  headSha: string | null;
  /**
   * How this PR reached the user (§16.1: 'a first-class field, not a UI nicety') -- matches internal/domain/decisioninbox.ProvenanceKind's own three values exactly. Set for any PR-shaped row, exactly like repoFullName above (ready_to_merge/needs_review AND the handoff sub-case of awaiting_approval); null otherwise.
   */
  provenanceKind: 'assigned_directly' | 'requested_reviewer' | 'codeowners' | null;
  /**
   * Set iff provenanceKind=requested_reviewer (e.g. 'acme/payroll-api').
   */
  provenanceRepoFullName: string | null;
  /**
   * The winning CODEOWNERS pattern -- set iff provenanceKind=codeowners (e.g. 'internal/app/scheduler/**').
   */
  provenancePattern: string | null;
  /**
   * The PR's own current review:*-risk label, or null if never risk-labeled.
   */
  riskLabel: string | null;
  /**
   * Set for any PR-shaped row, exactly like repoFullName above (this field, findings, and isHandoff used to be nulled out for the handoff sub-case of kind=awaiting_approval, the one row isHandoff exists to identify). True only when CI passed at the current head; false says nothing more. unmetCriteria's ci entry tells CI still running (kind waiting) from CI that failed (failed), reported no result (needs_person) or could not be read (unread).
   */
  ciGreen: boolean | null;
  /**
   * Count of still-open (never rebutted/fixed) review findings on this PR, as a client shows it: every one EXCEPT the counter-review additions the server could not count as checked, which unverifiedAdditions counts apart (§26.6's amendment), so the row agrees with the Code review view. A display count only: the merge gate's own open-findings count (§26.5) is unchanged and includes those additions, so a row can be blocked by an open finding while this reads 0 and unverifiedAdditions does not. Set for any PR-shaped row -- see ciGreen's own description -- UNLESS the count itself could not be determined (a store error) -- a transient failure fails the *eligibility computation* closed (treated internally as though a blocking finding were present) but that fail-closed sentinel must never be presented on the wire as an honest, real count, so this is null in that case instead, never the synthetic value used internally.
   */
  findings: number | null;
  /**
   * §26.6's amendment: count of still-open counter-review additions on this PR that the server could not count as checked -- shown apart from findings, never in it, as the posted comment, the readout and the Code review view count them. A display count: they block merge exactly like any other open finding (§26.5). Set whenever findings is, on any PR-shaped row; null or absent when findings is null, and on a row that is not a pull request.
   */
  unverifiedAdditions?: number | null;
  /**
   * Technical plan 26.1: count of still-open findings on this PR whose claim rests on what the reviewer could not read. They are not in findings (the author's count): each holds the pull request for a person, through the verdict's could_not_read blocker. Optional; set when findings is, null when the count could not be determined.
   */
  couldNotReadFindings?: number | null;
  /**
   * True for a handoff-labeled PR (§14.4) riding kind=awaiting_approval instead of an ordinary code-review kind. Set (to true or false) for any PR-shaped row -- see ciGreen's own description; this is the field a client checks to tell a handoff PR apart from a plan awaiting approval within the SAME kind=awaiting_approval bucket.
   */
  isHandoff: boolean | null;
  /**
   * The PR's own current GitHub review-decision fact -- display only, NEVER what kind=ready_to_merge's own 'approved' means (§16.1 defines that as auto-approval by the deterministic eligibility engine, re-checked at merge time by re-validating CI/risk-label/open-findings/HasChangesRequested, never a human GitHub review). Set for any PR-shaped row, exactly like ciGreen above.
   */
  hasApprovingReview: boolean | null;
  /**
   * The PR's own current GitHub review-decision fact, reduced to each reviewer's LATEST review (so a reviewer who requested changes and has since re-reviewed and approved no longer counts here). UNLIKE hasApprovingReview above, this DOES gate an action: RevalidateForMerge treats a true value as a hard block on the Merge endpoint -- a client should use this field, not hasApprovingReview, to pre-disable/explain a disabled Merge action (this field previously did not exist on the wire at all, even though the fact it surfaces already hard-blocked the merge server-side). Set for any PR-shaped row, exactly like ciGreen above.
   */
  hasChangesRequested: boolean | null;
  /**
   * review_verdicts.id for this PR's own CURRENT latest verdict, whenever one has been posted -- null for a PR with no review verdict of record. This is the id a client names back on AcceptReviewVerdictRequest.verdictId (finding F3, adversarial review): accept-verdict binds to the ONE verdict a maintainer actually read here, never to whichever verdict happens to be latest when the request arrives, and refuses (409) on a mismatch.
   */
  verdictId: string | null;
  /**
   * The id of the acceptance named by acceptanceJustification below, set under the exact same conditions -- the id a client passes to RevokeReviewVerdictAcceptanceRequest.id (finding F11, adversarial review: before this field existed, no read surface ever returned an acceptance's own id, so revocation was reachable only by a client that had kept the 201 response body from the original accept-verdict call).
   */
  acceptanceId: string | null;
  /**
   * §21.1b's own 'human acceptance of a verdict the engine refuses': the accepting maintainer+'s own free-text justification, set iff an ACTIVE, APPLICABLE acceptance exists for this PR's own CURRENT verdict (internal/domain/reviewverdict.Acceptance.Applicable) -- null for a PR that was never accepted, whose acceptance was since revoked, or whose acceptance no longer binds to the current verdict (a new attempt, a moved base, a changed ancestor chain -- §21.1b's own three invalidating triggers). Display only: this never changes kind -- an accepted PR still renders needs_review, never ready_to_merge, because acceptance authorises a human's own Merge click rather than reclassifying the engine's judgment.
   */
  acceptanceJustification: string | null;
  /**
   * When the acceptance named by acceptanceJustification was granted -- null under the exact same conditions acceptanceJustification is null.
   */
  acceptedAt: string | null;
  /**
   * The accepting maintainer+'s own user id -- null under the exact same conditions acceptanceJustification is null (finding F6, adversarial review: this row's own acceptanceJustification/acceptedAt already told a maintainer THAT a verdict was authorised and WHEN; this field is the missing 'by whom').
   */
  acceptedBy: string | null;
  /**
   * Round 3, finding R1 (adversarial review): whether THIS row's own acceptance actually unblocks a Merge click right now -- null whenever acceptanceId is null (the question does not apply); set (true or false) iff acceptanceId is non-null. Read from the row's one merge assessment, the one unmetCriteria lists, made WITH the acceptance applied: true exactly when every entry left is waived -- never derived from acceptanceId's own presence alone, which is exactly the defect this field exists to close: a maintainer+'s own acceptance row can exist and still leave this PR blocked on a mandatory, never-waived criterion (CI green, an open review finding, changes requested, blast radius known, a moved base...), and this field is what tells a client that BEFORE it renders a Merge button that would 409. Still best-effort/non-authoritative, exactly like Kind itself (§16.2: 'the rendered queue is never trusted as authority') -- RevalidateForMerge is re-run, unconditionally, at click time regardless of what this says.
   */
  acceptanceMergeable?: boolean | null;
  /**
   * A short, human-readable explanation of why acceptanceMergeable is false: the reason of the first unmetCriteria entry the acceptance does not waive -- null whenever acceptanceMergeable is null or true. Never itself an instruction; display only, mirroring failureReason/lastError's own identical 'echo a short reason string, never markup' discipline.
   */
  acceptanceMergeBlockedReason?: string | null;
  /**
   * Technical plan 26.1: this pull request's dismissed findings (rebutted by a person), oldest first, for the confirmation its Merge opens: a person merges past them by naming each (MergePullRequestRequest.dismissedFindings). While one is not named, the merge criterion dismissed_findings refuses the click, and the auto-merge worker, which names none, never merges the pull request. Null on a row with none, on every row that is not an ordinary pull request, and when the details could not be read (the criterion still lists them).
   */
  dismissedFindings?: DismissedFinding[] | null;
  /**
   * Technical plan 26.1: true on a pull-request row with dismissed findings when every merge criterion that refuses it is dismissed_findings: a Merge click that names each of dismissedFindings would merge it. The row stays needs_review; a client offers Merge through the confirmation, and the click re-checks everything. False or null otherwise; null from a server that predates it.
   */
  dismissedMergeable?: boolean | null;
  /**
   * Technical plan §21.2: true on an ordinary pull-request row (never a handoff or a release cut) when the only thing keeping it from a Merge click is what the inbox does not read -- with this deployment's GitHub outbound off (ListDecisionInboxResponse.requiredChecksNotRead), the checks its base branch requires. Every other criterion holds, the row's acceptance applied when it carries one (acceptanceMergeable itself stays false, acceptanceMergeBlockedReason naming the unread requirements), the dismissed findings (dismissed_findings) aside: the click names those through its confirmation (dismissedFindings). The row stays needs_review, since the inbox cannot call it ready to merge; a client offers Merge on it, and the Merge endpoint reads the base's requirements itself, with the acting person's own GitHub credential, and refuses with 409, naming the check, when one is not met. False on every other pull-request row, and always false while GitHub outbound is on; null on a row that is not a pull request.
   */
  mergeableIfRequiredChecksPass?: boolean | null;
  /**
   * Technical plan §21.2: every merge criterion this pull request does not meet, from the row's one merge assessment, made with the row's applicable acceptance (its waived entries listed with waived true). Present on every pull-request row, the handoff and release-cut rows included (each lists that one entry); an empty array exactly when kind is ready_to_merge, so an accepted pull request stays needs_review with its waived entries listed. Absent on a row that is not a pull request. This server never sends null: the type admits it so that the generated clients keep an empty array apart from an absent one. A display list, never authority: the Merge endpoint re-reads every fact at click time.
   */
  unmetCriteria?: MergeCriterion[] | null;
  /**
   * True iff this PR is a release cut (§15) whose manifest check has already been computed and persisted. Set (to true or false) for any PR-shaped row, exactly like isHandoff above -- the field a client checks to render this row's own distinct release shape (a link to the release-review screen, never a Merge button: a release cut always renders under kind=needs_review) instead of the ordinary PR shape. A PR that a release-branch-pattern/label WOULD classify as a release cut but that Narvi has not yet reviewed (or reviewed too recently for the background check to have finished) renders false here -- an honest, temporary gap, never a fabricated one.
   */
  isRelease: boolean | null;
  /**
   * §15.2's own mechanical manifest-findings count (admin overrides, red-at-merge, unreviewed reverts) -- set iff isRelease is true, null otherwise. NEVER the aggregate diff review's own composition findings (§15.3/§15.4), which nothing in this system computes yet -- this count can be zero on a clean release cut, which is why it is a separate nullable field rather than folded into a chip that would render '0' identically to 'unknown'.
   */
  manifestFindingsCount: number | null;
  /**
   * True iff the constituent-PR listing that §15.2's manifest check ran over was TRUNCATED, so manifestFindingsCount above is a lower bound over an incomplete set rather than a complete audit -- the SAME fact GetReleaseManifestReadout exposes as `coveragePartial` and the posted manifest comment states in prose, for the same persisted row. Also true when the persisted findings blob could not be decoded at all, because a count that could not be read is not a count of zero. Set iff isRelease is true, null otherwise. A client must NEVER render manifestFindingsCount as a clean result while this is true: a truncated scan that found nothing and a complete scan that found nothing are different claims.
   */
  manifestCoveragePartial: boolean | null;
  /**
   * §15.3's own already-computed trigger decision (whether the constituent PRs' own shape met the criteria for an aggregate diff review, OR the constituent-PR listing was itself truncated -- a truncated scan is treated as its own trigger, never a silent skip) -- set iff isRelease is true, null otherwise. This says only that the composition pass was dispatched (or should have been); see compositionReviewed/compositionDecision below for whether it has actually completed and been decided.
   */
  aggregateReviewTriggered: boolean | null;
  /**
   * §15.3's own composition-review COMPLETION state -- the SAME fact GetReleaseManifestReadout exposes as compositionReviewedAt (non-null), rendered here as a plain boolean since this row has no use for the exact timestamp. Set iff isRelease is true, null otherwise. Confirmed-major fix: before this field existed, a client had no way to tell 'the composition pass has not run yet' apart from 'it ran, found nothing, and was decided' -- both rendered as the identical, permanent 'aggregate review needed' chip (aggregateReviewTriggered alone cannot express this: it only ever says the pass SHOULD run).
   */
  compositionReviewed?: boolean | null;
  /**
   * The SAME three-value enum GetReleaseManifestReadout's own compositionDecision renders ('pending' until a maintainer+ blocks or an admin acknowledges, and 'pending' again after an admin unblocks) -- meaningless (null) whenever compositionReviewed is false or isRelease is false. A client rendering this row's own chip should treat 'pending' identically whether compositionReviewed is true (a real decision is genuinely still outstanding) or aggregateReviewTriggered is true but compositionReviewed is false (the pass has not completed) -- decisionInboxFormat.ts's own releaseChipData is this contract's one intended reader, and it already distinguishes the two via compositionReviewed.
   */
  compositionDecision?: 'pending' | 'blocked' | 'acknowledged' | null;
  /**
   * kind=awaiting_approval, a plan (not a handoff PR) only.
   */
  planId: string | null;
  /**
   * kind=awaiting_approval, a plan (not a handoff PR) only: set, with planCutTotal, when the plan's text is a frame the sandbox-agent cut on its way to the control plane (technical plan §6.1) -- the bytes of the text kept, in UTF-8 bytes; -1 when the frame carried a cut this server could not read. Read from the plan's own turn window of the event log (internal/domain/plan.FinalText's cut report), the read the approval itself makes, so a row with a cut is one the approval refuses: a client shows the reason in place of Approve, keeping Open. Null for a whole plan, and for every other kind. Flattened like provenanceKind, per this object's own description.
   */
  planCutKept: number | null;
  /**
   * kind=awaiting_approval, a plan only: the cut text's whole length in UTF-8 bytes, set exactly when planCutKept is; -1 when the frame carried a cut this server could not read.
   */
  planCutTotal: number | null;
  /**
   * Set for a plan (kind=awaiting_approval), a failed session (kind=needs_attention), or a PR-shaped row (ready_to_merge/needs_review, including a release cut) for which Narvi has actually run a review session against this exact pull request -- a client uses this to link into that review (or release-review) screen instead of an external GitHub link. Left null for a PR-shaped row Narvi has never been mentioned on, which is common and not an error.
   */
  sessionId: string | null;
  /**
   * Matches Postgres session_failure_reason -- kind=needs_attention, a failed session, only.
   */
  failureReason: string | null;
  /**
   * kind=needs_attention, an auto-paused automation or a held one (heldModelId set), only.
   */
  automationId: string | null;
  /**
   * The automation's own last deterministic run summary (§8.4).
   */
  artifactSummary: string | null;
  /**
   * kind=needs_attention, a dead-lettered outbox delivery, only.
   */
  outboxId: string | null;
  outboxKind: string | null;
  lastError: string | null;
  /**
   * kind=needs_attention, a held automation (automationId set), only: the model its runs would name, a model added in Settings that is not active, so its launches are held -- no run, no strike -- until the model is active again (Automation.heldModelId). Shown to the automation's creator and to administrators, once per spell of holding: the row stays while the spell lasts and leaves when it ends. Null on every other row.
   */
  heldModelId: string | null;
  /**
   * Why heldModelId is not active (Automation.heldReason), set exactly when heldModelId is; null on every other row.
   */
  heldReason: string | null;
}
/**
 * Technical plan 26.1: one dismissed finding (rebutted by a person) as the decision inbox's Merge confirmation lists it.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "DismissedFinding".
 */
export interface DismissedFinding {
  /**
   * The finding's identity hash, the name a Merge click sends back (MergePullRequestRequest.dismissedFindings).
   */
  identityHash: string;
  filePath: string;
  /**
   * The finding's text as last published: reviewer text, shown as plain text.
   */
  description: string;
  /**
   * The rebuttal's text, null when none was recorded.
   */
  rebuttalText: string | null;
  /**
   * The rebutting user's id, null when none was recorded or the account is gone.
   */
  rebuttedBy: string | null;
  /**
   * The rebutting user's display name as their account reads now, null with rebuttedBy.
   */
  rebuttedByName: string | null;
}
/**
 * GET /api/decision-inbox's own response body (§16.2/§16.3 -- Phase 5 half: read model + endpoints; the UI is Phase 7).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListDecisionInboxResponse".
 */
export interface ListDecisionInboxResponse {
  /**
   * Already ranked server-side (§16.1: decision cost then age) -- a client renders this order as-is, never re-sorts.
   */
  items: DecisionInboxItem[];
  autonomyFreeze: AutonomyFreeze;
  /**
   * autonomyFreeze is the autonomy freeze as this load read it (technical plan §40.2), once and never cached, the same for every role: while frozen, a client shows one banner naming when, by whom and why, and that nothing automatic starts while a person's own actions still work. This field is true when the freeze could not be read for this load: autonomyFreeze then reads not frozen only because nothing could be read, and a client must say the freeze state is unknown, never render it as 'not frozen'. Every automatic action reads the freeze itself and treats a failed read as frozen, so an unread state here never means automatic actions run unchecked.
   */
  autonomyFreezeUnread: boolean;
  /**
   * The workflow runs whose automatic advance the autonomy freeze holds (technical plan §40.2, §25.9), oldest first, at most 100: those on sessions the caller may decide workflow steps on (authz.ActionDecideWorkflowStep -- an administrator or maintainer sees every one, a member those on sessions they created or joined, a viewer none). Empty outside a freeze, and once the freeze lifts and each advance is applied. Best-effort: a read that fails lists none, logged server-side.
   */
  heldWorkflowAdvances: DecisionInboxHeldWorkflowAdvance[];
  /**
   * How many held workflow advances the caller may see in all: more than heldWorkflowAdvances holds when the 100 bound cut the list, which then shows the oldest. 0 when none is held, or when the read failed.
   */
  heldWorkflowAdvancesTotal: number;
  /**
   * When the PR-derived rows (ready_to_merge/needs_review) were actually fetched from GitHub (§16.2: 'the response carries its as-of timestamp... never presented as live truth') -- null iff the caller has no linked GitHub identity, so no SCM read was attempted AT ALL. Distinct from scmFetchFailed below: scmAsOf==null alone used to be the ONLY signal here, which meant a GitHub outage or a revoked token (a read that WAS attempted and failed) was indistinguishable from never having linked GitHub in the first place -- a contract-abiding client would render 'no GitHub linked' for what was actually a transient failure. goJSONSchema forces the literal *time.Time type -- see Plan.decidedAt's own doc comment for why a named pointer-type wrapper silently breaks encoding/json here.
   */
  scmAsOf: string | null;
  /**
   * True iff the caller's PR-derived rows (ready_to_merge/needs_review) are a known-incomplete or degraded picture -- ONE channel fed by several independent producers: the live PR fetch failing outright (a revoked token, a GitHub incident, a timeout, or a linked-identity lookup/decrypt failure -- scmAsOf stays null in these cases, no fetch was attempted or it never returned); one of GitHub's own underlying discovery queries failing while the other still returned a real, if partial, result (scmAsOf IS set here -- a genuine, if partial, fetch happened); or an individual PR's own §17 sentinel-fix exclusion check erroring (that one row is dropped, fail-closed, but the overall read is no longer complete). UNLIKE this field's own previous doc comment claimed, scmAsOf non-null and scmFetchFailed true are NOT mutually exclusive -- a partial-but-real fetch legitimately carries both a real as-of instant and a flag telling the caller not to trust the rows present as complete. Always false alongside scmAsOf==null when no linked identity exists at all (a legitimate, non-degraded empty state). A client should render a distinct 'temporarily unable to load your pull requests, try again shortly' state whenever this is true -- never the same 'no GitHub linked' empty state scmAsOf==null with scmFetchFailed==false means, and never silently trust the rows present as a complete queue.
   */
  scmFetchFailed: boolean;
  /**
   * True when this deployment's GitHub outbound is off (NARVI_OUTBOUND_ENABLED declares no github): the inbox then reads no base branch's required checks (technical plan §21.2), so no pull request is shown as ready_to_merge, and a row carrying an acceptance names this as what blocks it. A configuration, stable across loads -- never a failure to retry, and never reported through scmFetchFailed. A client should say so in its own words, distinct from the 'temporarily unable to load' state. Merge stays available where every other criterion holds (DecisionInboxItem.mergeableIfRequiredChecksPass): the Merge endpoint reads the requirements with the acting person's own GitHub credential.
   */
  requiredChecksNotRead: boolean;
  /**
   * §16.2's own decision-latency metric -- null iff decisionLatencyComputed is false (§21.1's own 'not yet computed' sentinel, distinct from a real zero: a repo with a real 0-second median and one with no decisions yet in the window must never render identically).
   */
  decisionLatencyMedianSeconds: number | null;
  /**
   * How many already-decided items fed decisionLatencyMedianSeconds -- 0 whenever decisionLatencyComputed is false.
   */
  decisionLatencySampleSize: number;
  decisionLatencyComputed: boolean;
}
/**
 * GET /api/autonomy response body, the body POST /api/autonomy/freeze and POST /api/autonomy/unfreeze return on success, and ListDecisionInboxResponse.autonomyFreeze (technical plan §40.2): whether autonomy is frozen platform-wide. While frozen, no automatic action starts -- no auto-merge, no sentinel-fix merge, no sentinel auto-fix, no description rewrite, no automatic re-review, no automation run and no workflow advance -- and each starts again once an administrator lifts the freeze, but for §40.2's three bounds: a scheduled automation run held past its ten-minute catch-up window waits for its next occurrence, a sentinel fix held from merging is not merged automatically, and a pull request auto-approved more than seven days ago (AutoMergeCandidateLookback) is left to a person's Merge click; a person's own commands are never held, and a turn already running finishes. Readable by every signed-in role (authz.ActionViewSessions); freezing and unfreezing are admin only (authz.ActionManageAutonomyFreeze, §13.3). Every field is present; the four describing the freeze are null when autonomy is not frozen.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "AutonomyFreeze".
 */
export interface AutonomyFreeze {
  /**
   * True while a freeze is in force: no automatic action starts on any replica.
   */
  frozen: boolean;
  /**
   * When the freeze in force was set. Null when not frozen.
   */
  frozenAt: string | null;
  /**
   * The administrator who set it. Null when not frozen, or when who set it is not on record: that user no longer exists, or the freeze was written by hand, with no user, as an earlier release's runbook did.
   */
  frozenByUserId: string | null;
  /**
   * That administrator's display name. Null whenever frozenByUserId is.
   */
  frozenByDisplayName: string | null;
  /**
   * Why autonomy was frozen, as the administrator wrote it (1 to 500 characters). Null when not frozen.
   */
  reason: string | null;
}
/**
 * One workflow run whose automatic advance to its next step the autonomy freeze holds (technical plan §40.2, §25.9; ListDecisionInboxResponse.heldWorkflowAdvances): the step's attempt finished and its outcome is stored, the run is still running with no live attempt, and its next attempt starts once the freeze lifts -- exactly once. A person's stop of the session drops the hold and cancels the run instead.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "DecisionInboxHeldWorkflowAdvance".
 */
export interface DecisionInboxHeldWorkflowAdvance {
  workflowRunId: string;
  /**
   * The run's session, where the next attempt runs once the freeze lifts.
   */
  sessionId: string;
  /**
   * The session's title. Null when the session has none.
   */
  sessionTitle: string | null;
  /**
   * The name of the workflow definition the run follows.
   */
  workflowName: string;
  /**
   * When the advance was held: the end of the step's turn.
   */
  heldAt: string;
}
/**
 * POST /api/decision-inbox/merge's own request body (§16.2's own Merge endpoint, mockups.html decision 33: 'Auto-approved still means human-merged... re-validates CI, approval state, and RBAC server-side at click time').
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "MergePullRequestRequest".
 */
export interface MergePullRequestRequest {
  repoFullName: string;
  prNumber: number;
  /**
   * Technical plan 26.1: the identity hashes of the dismissed findings (rebutted by a person) this click names, from the row's dismissedFindings, after a person confirmed merging past each: each a 64-character lowercase hex identity hash, at most 1000, the server answering 400 to any other shape or count, and a name repeated counting once. The merge's audit records the names that matched a dismissed finding. While one of the pull request's dismissed findings is not named, the merge criterion dismissed_findings refuses the click (409, the criterion listed), unless an applicable acceptance waives it. A hash that matches no dismissed finding names nothing. Absent or null names none, as a client that predates it sends.
   */
  dismissedFindings?: string[] | null;
}
/**
 * 200 response body for POST /api/decision-inbox/merge -- returned only once the endpoint's own server-side re-validation (CI green, approval state, Authorize) passed AND the SourceControl.MergePR call itself succeeded.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "MergePullRequestResponse".
 */
export interface MergePullRequestResponse {
  merged: boolean;
  mergeCommitSha: string;
  message: string;
}
/**
 * POST /api/decision-inbox/accept-verdict's own request body ('human acceptance of a verdict the engine refuses', §21.1b) -- binds a new acceptance to (repoFullName, prNumber)'s own review_verdicts row NAMED by verdictId below (finding F3, adversarial review: an earlier version of this endpoint bound to whichever verdict was latest AT REQUEST TIME, server-resolved, never named by the caller -- so a maintainer could authorise a verdict that had already replaced the one they actually read; §21.1b's own contract is 'binds to ONE verdict', and only the client that read that ONE verdict can name it).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "AcceptReviewVerdictRequest".
 */
export interface AcceptReviewVerdictRequest {
  repoFullName: string;
  prNumber: number;
  /**
   * The id of the review_verdicts row the caller actually read and is accepting (DecisionInboxItem.verdictId, or ReviewReadoutLatestVerdict's own id) -- the server refuses (409) if this no longer matches (repoFullName, prNumber)'s own CURRENT latest verdict, rather than silently binding to whatever is latest now: a mismatch means a new attempt posted since the caller last read this PR, and the caller is about to authorise code it never saw.
   */
  verdictId: string;
  /**
   * The accepting maintainer+'s own required, free-text explanation (§21.1b: 'carries author, justification'). Untrusted, human-authored content.
   */
  justification: string;
}
/**
 * POST /api/decision-inbox/revoke-verdict-acceptance's own request body -- the SAME maintainer+ role as accept-verdict (§21.1b, never a stricter one), scoped to repoFullName exactly like RetireFalsePositivePattern's own identical audit-fix precedent.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "RevokeReviewVerdictAcceptanceRequest".
 */
export interface RevokeReviewVerdictAcceptanceRequest {
  repoFullName: string;
  /**
   * The acceptance's own id (ReviewVerdictAcceptance.id) -- never the verdict id or the PR number.
   */
  id: string;
}
/**
 * One review_verdict_acceptances row's own REST wire shape ('human acceptance of a verdict the engine refuses', §21.1b, migrations/000135_review_verdict_acceptances.up.sql) -- returned by accept-verdict and revoke-verdict-acceptance so a caller can confirm the resulting state.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ReviewVerdictAcceptance".
 */
export interface ReviewVerdictAcceptance {
  id: string;
  repoFullName: string;
  prNumber: number;
  /**
   * review_verdicts.id -- the ONE verdict this acceptance binds to (internal/domain/reviewverdict.Acceptance.Applicable's own doc comment).
   */
  verdictId: string;
  /**
   * The accepted verdict's own turns.id, carried verbatim for display/audit -- null for a pre-§21.1-amendment verdict.
   */
  attemptId: string | null;
  headSha: string;
  /**
   * A best-effort, no-I/O classification of which waivable eligibility criterion this acceptance most likely addresses (e.g. 'the verdict's shippable classification is not auto') -- NOT itself computed by calling autoapproval.ComputeEligible (finding F8, adversarial review: this description, and three others, previously claimed it was); display/audit only, never re-checked. The authoritative eligibility decision is always re-derived live, at merge time, by autoapproval.ComputeEligibleWithAcceptance -- a wrong guess here changes no outcome, only what a human reading the audit trail sees.
   */
  reason: string;
  justification: string;
  /**
   * The accepting maintainer+'s own user id.
   */
  acceptedBy: string;
  acceptedAt: string;
  /**
   * Null means this acceptance is still active. Non-null means a maintainer+ has explicitly revoked it -- kept, never deleted, for the audit trail.
   */
  revokedAt: string | null;
  /**
   * Null under the exact same condition revokedAt is null.
   */
  revokedBy: string | null;
  /**
   * 'explicit' (a maintainer+'s own revoke-verdict-acceptance click) or 'superseded' (a fresh accept-verdict for the SAME pull request revoked this row automatically) -- null under the exact same condition revokedAt is null (finding F4, adversarial review: before this field existed, both cases wrote the IDENTICAL revokedAt/revokedBy shape, so a superseded acceptance was indistinguishable, on this row alone, from an explicit revocation the accepting user never performed).
   */
  revocationReason: string | null;
}
/**
 * One review_false_positive_patterns row's own REST wire shape ('review: learned false-positive patterns', §22.2/§22.4, migrations/000073_review_false_positive_patterns.up.sql) -- returned by the audit-view GET and the retire POST so a caller can confirm the resulting state. Capture itself has no REST shape at all: it happens exclusively via the `false positive: <reason>` PR-thread command (§22.2, internal/adapters/inbound/github's own dispatch-before-router capture handler), never through this API.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "FalsePositivePattern".
 */
export interface FalsePositivePattern {
  id: string;
  repoFullName: string;
  /**
   * The maintainer's own free-text pattern description, captured verbatim at teach time.
   */
  reason: string;
  createdAt: string;
  /**
   * §22.4's own usage-signal bookkeeping: how many review passes have included this pattern in their own advisory block since it was taught (or since it was last retired-and-untouched -- retiring does not reset this count). Never a claim that any of those passes actually acted on it (§22.3: advisory, never a filter).
   */
  hitCount: number;
  /**
   * Null iff hitCount is 0 -- this pattern has never yet been injected into a review pass. goJSONSchema forces the literal *time.Time type -- see Plan.decidedAt's own doc comment for why a named pointer-type wrapper silently breaks encoding/json here.
   */
  lastHitAt: string | null;
  /**
   * Null means active (still injected into future review passes); non-null means a maintainer+ has explicitly retired it (§22.4) -- excluded from injection from that point on, but never deleted. goJSONSchema forces the literal *time.Time type -- see Plan.decidedAt's own doc comment for why a named pointer-type wrapper silently breaks encoding/json here.
   */
  retiredAt: string | null;
}
/**
 * GET /api/repos/{owner}/{repo}/false-positive-patterns's own response body (§22.4's own audit view) -- EVERY pattern for this repo, active or retired, newest-first.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListFalsePositivePatternsResponse".
 */
export interface ListFalsePositivePatternsResponse {
  patterns: FalsePositivePattern[];
}
/**
 * One cloud_identity_bindings row's own REST wire shape (§27.3, migrations/000093_cloud_identity_bindings.up.sql). Returned by the create/list/update routes mounted at /api/environments/{environmentID}/cloud-identity-bindings and /api/cloud-identity-bindings (global) -- scope/scopeTarget are always implied by WHICH of the 2 route groups a request hit, never accepted as a separate request field, mirroring ProviderCredential's own identical convention. params carries no secret material (identifiers only -- a role ARN, a client id, an env-var name -- never a credential value), unlike ProviderCredential.maskedValue/SandboxSecret, so it is returned in full, not masked.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "CloudIdentityBinding".
 */
export interface CloudIdentityBinding {
  id: string;
  /**
   * Matches Postgres cloud_identity_binding_scope exactly -- deliberately narrower than ProviderCredentialScope/SandboxSecretScope (no repo scope: §27.3, "a deployment target is an Environment property, not a repo property").
   */
  scope: 'environment' | 'global';
  /**
   * The environments.id (stringified, IMMUTABLE id -- environments has no name column) for scope=environment, or null for scope=global.
   */
  scopeTarget: string | null;
  /**
   * Matches Postgres cloud_identity_binding_kind exactly. A binding with kind=azure can never have scope=global -- refused at creation (400) -- see CreateCloudIdentityBindingRequest's own description for why.
   */
  kind: 'aws' | 'gcp' | 'azure' | 'generic';
  /**
   * The `aud` claim value a minted token carries when this binding is the one that matched a POST /sessions/{id}/cloud-identity-token request -- customer-set, per-binding, whatever the target cloud/consumer documents it expects (§27.3).
   */
  audience: string;
  /**
   * Identifiers, never secrets (§27.3: "params are identifiers not secrets... stored plaintext, readable") -- AWS: role ARN; GCP: workload-identity-provider resource name + optional service-account email; Azure: client id + tenant id; generic: the env-var name to publish the token path under. Modeled as an opaque raw-JSON passthrough (goJSONSchema -> encoding/json.RawMessage), the SAME precision-preserving convention AuditLogEntry.detail already establishes in this schema, rather than a decoded map[string]interface{} -- this codebase does not itself enforce a fixed key set per kind (each cloud's own expected shape is documented, not schema-validated, exactly like ProviderCredential's own precedent of not validating a value's own internal shape).
   */
  params: {
    [k: string]: unknown;
  };
  /**
   * The EXACT `sub` claim string (narvi:environment:<environment_id>) a customer must paste into their cloud-side trust policy for this binding to take effect -- §27.3's own gap-4 resolution: the management API surfaces this directly rather than making the customer construct the string format themselves. Non-null only for scope=environment (a single, fixed, well-defined Environment); null for scope=global, since a global-scope binding's own token carries a DIFFERENT sub per Environment it is ever minted for -- there is no single string to surface (see this Step's own cloudidentity package doc comment for the full "what global scope means for sub" discussion, gap 3).
   */
  sub: string | null;
  createdAt: string;
  updatedAt: string;
}
/**
 * POST request body for both cloud-identity-bindings route groups (environment/global -- see CloudIdentityBinding's own doc comment for why scope/scopeTarget are never body fields). Gated by authz.ActionManageCloudIdentityBindings (maintainer+, §13.3's own environments row). A duplicate (scope, scopeTarget, kind) is rejected 409 -- rotate the existing binding via PUT instead of creating a second row for it. kind=azure at the global route group is rejected 400 (ErrAzureGlobalScopeForbidden, internal/domain/cloudidentity) -- Azure's federated-credential matching is exact-match only on `sub`, which is always per-Environment, so a single global-scope azure binding cannot honestly promise to trust every Environment (this Step's own gap-3 resolution -- see internal/domain/cloudidentity's own doc comment for the full reasoning).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "CreateCloudIdentityBindingRequest".
 */
export interface CreateCloudIdentityBindingRequest {
  kind: 'aws' | 'gcp' | 'azure' | 'generic';
  /**
   * See CloudIdentityBinding.audience's own description.
   */
  audience: string;
  /**
   * Optional -- defaults to {} when omitted. See CloudIdentityBinding.params' own description.
   */
  params?: {
    [k: string]: unknown;
  };
}
/**
 * PUT request body for /{scope-route}/cloud-identity-bindings/{id} -- rotates ONLY audience/params. scope/scopeTarget/kind are immutable once a row is created (delete-then-create if a different scope/target/kind is actually wanted), mirroring UpdateProviderCredentialRequest's own identical "identity fields immutable, payload fields rotate in place" posture.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "UpdateCloudIdentityBindingRequest".
 */
export interface UpdateCloudIdentityBindingRequest {
  /**
   * The new audience value, replacing the old one.
   */
  audience: string;
  /**
   * Optional -- omitted means "leave params unchanged" is NOT supported; an omitted value is treated as {} (matching CreateCloudIdentityBindingRequest.params' own default), since this is a full-replace PUT, not a partial PATCH.
   */
  params?: {
    [k: string]: unknown;
  };
}
/**
 * GET response body for both cloud-identity-bindings route groups -- every row at that one (scope, scopeTarget) pair, one per configured kind. Unbounded (no pagination, matching ListProviderCredentialsResponse's own identical precedent) -- bounded in practice to at most 4 rows (one per Kind) per (scope, scopeTarget).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListCloudIdentityBindingsResponse".
 */
export interface ListCloudIdentityBindingsResponse {
  cloudIdentityBindings: CloudIdentityBinding[];
}
/**
 * 200 response body for POST /api/cloud-identity/signing-keys/rotate (§27.3/§27.8: "manual, admin-triggered rotation with the overlap window is v1" -- this Step's own gap-2 resolution, internal/domain/oidckey's own doc comment). Gated by authz.ActionManageCloudIdentityKeys (admin only). Never returns any key MATERIAL (private or public) -- only kid/timestamp metadata, proving a rotation happened and telling the caller exactly when the just-retired key (if any) stops verifying.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "RotateCloudIdentitySigningKeyResponse".
 */
export interface RotateCloudIdentitySigningKeyResponse {
  /**
   * The freshly created signing key's own kid -- the one every NEW token is minted with from this point forward.
   */
  activeKid: string;
  activeCreatedAt: string;
  /**
   * The PREVIOUSLY active key's own kid, now retired -- null only on the very first-ever rotation (bootstrapping the first key, nothing to retire).
   */
  retiredKid: string | null;
  /**
   * When retiredKid stopped signing NEW tokens -- null iff retiredKid is null. goJSONSchema forces the literal *time.Time type -- see Plan.decidedAt's own doc comment for why a named pointer-type wrapper silently breaks encoding/json here.
   */
  retiredAt: string | null;
  /**
   * retiredAt + platform.Timeouts.CloudIdentitySigningKeyOverlapWindow -- the instant retiredKid drops out of the JWKS response and stops verifying ANY token, even one already minted. Null iff retiredKid is null.
   */
  publishableUntil: string | null;
}
/**
 * One cluster_bindings row's own REST wire shape (§27.4, migrations/000094_cluster_bindings.up.sql). Returned by GET/PUT /api/environments/{environmentID}/cluster-binding -- environmentId is always implied by the route, never a separate request field, mirroring CloudIdentityBinding's own identical convention. Unlike cloud_identity_bindings there is no global scope at all (§27.4: "one cluster per Environment in v1"), so this shape carries no scope/scopeTarget pair. params carries no secret material (identifiers only), so it is returned in full, never masked -- see CloudIdentityBinding.params' own identical rationale.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ClusterBinding".
 */
export interface ClusterBinding {
  /**
   * The environments.id (stringified, IMMUTABLE id) this cluster is bound to.
   */
  environmentId: string;
  /**
   * The cluster's own name -- a human-readable label AND, for authKind='cloud', the literal cluster-name argument the cloud's own exec-credential plugin needs (see migrations/000094_cluster_bindings.up.sql's own top comment).
   */
  name: string;
  /**
   * The Kubernetes API server endpoint -- required for authKind IN ('cloud','oidc'), null/omitted for authKind='static' (that rung's own uploaded kubeconfig already carries its own server URL -- see PutClusterBindingRequest's own description).
   */
  serverUrl: string | null;
  /**
   * The PEM-encoded cluster CA certificate -- same presence rule as serverUrl.
   */
  caBundle: string | null;
  /**
   * Matches Postgres cluster_binding_auth_kind exactly -- the 3 auth rungs §27.4 names, in preference order (cloud > oidc > static). See internal/domain/clusterbinding's own doc comment for what each rung requires of serverUrl/caBundle/params.
   */
  authKind: 'cloud' | 'oidc' | 'static';
  /**
   * Auth-kind-specific identifiers, never secrets -- authKind='cloud': {cloud: "aws"|"gcp"|"azure"[, region]}; authKind='oidc': {clientId}; authKind='static': {secretName} (the §27.1 sandbox_secrets NAME whose value is the complete kubeconfig file content). Modeled as an opaque raw-JSON passthrough, the SAME precision-preserving convention CloudIdentityBinding.params already establishes in this schema.
   */
  params: {
    [k: string]: unknown;
  };
  createdAt: string;
  updatedAt: string;
}
/**
 * PUT request body for /api/environments/{environmentID}/cluster-binding -- create-or-replace (upsert), mirroring PutOpenCodeConfigRequest's own identical singleton-resource shape (there is no separate POST/id-based-PUT pair, since a caller never needs to learn or pass an id for a resource unique per Environment). Gated by authz.ActionManageClusterBindings (maintainer+, §13.3's own environments row -- see that action's own doc comment). serverUrl/caBundle are required for authKind IN ('cloud','oidc') and optional (ignored if present) for authKind='static' -- internal/domain/clusterbinding.Validate enforces this server-side (400 on a missing one); internal/domain/clusterbinding.ValidateParams enforces the matching required key inside params for each rung.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PutClusterBindingRequest".
 */
export interface PutClusterBindingRequest {
  /**
   * See ClusterBinding.name's own description.
   */
  name: string;
  /**
   * See ClusterBinding.serverUrl's own description. Optional -- omitted/null is only valid for authKind='static'.
   */
  serverUrl?: string | null;
  /**
   * See ClusterBinding.caBundle's own description. Optional -- omitted/null is only valid for authKind='static'.
   */
  caBundle?: string | null;
  authKind: 'cloud' | 'oidc' | 'static';
  /**
   * Optional -- defaults to {} when omitted, though every authKind's own ValidateParams check then requires its own specific key (cloud/clientId/secretName) to be present, so an omitted params is only ever actually accepted transiently before that check runs. See ClusterBinding.params' own description.
   */
  params?: {
    [k: string]: unknown;
  };
}
/**
 * GET /api/sessions's own response body (§12.2 item 1's own sidebar/session-list addition -- no route existed for this before now). sessions is ordered most-recently-updated first (sessions.updated_at DESC), bounded by the request's own limit (default/max enforced server-side, never truly unbounded) -- no cursor pagination in this first cut, matching ArtifactsResponse/ListPlansResponse's own identical 'expected to stay small enough, deepen later if that stops being true' precedent immediately above.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListSessionsResponse".
 */
export interface ListSessionsResponse {
  sessions: Session[];
}
/**
 * One environments row's own REST wire shape (§14.1, migrations/000021_environments.up.sql + 000025/000095). Returned by GET /api/environments (§12.2 item 5) -- the first standalone read surface over this table; environments.up.sql's own scope note is explicit that create/update stay inline-at-session-creation-time only (httpapi.CreateSession), so this DTO carries no name/repos/image-build fields -- none exist on this row. id is the only stable handle a caller has for reusing this Environment's own scoped sub-resources (sandbox-secrets, opencode-config, cloud-identity-bindings, cluster-binding), all already keyed by environments.id.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "Environment".
 */
export interface Environment {
  id: string;
  /**
   * Sparse-checkout glob patterns (§14.1). Null/absent means full access -- the ordinary, unscoped case.
   */
  pathScope: string[] | null;
  mockConfigured: boolean;
  /**
   * §14.3's own contract-drift fingerprint path; null when mockConfigured is false.
   */
  contractsPath: string | null;
  /**
   * §27.5's per-Environment Docker-in-sandbox flag.
   */
  dockerRequired: boolean;
  /**
   * §27.6's per-Environment enforced-egress mode. Null means no policy attached (unrestricted, today's unchanged behavior).
   */
  egressPolicyMode: 'open' | 'allowlist' | null;
  /**
   * The customer's own configured allowlist ONLY (§27.6) -- the non-negotiable floor (CP host + git hosts) is appended server-side at SessionConfig assembly time, never persisted here. Non-null only when egressPolicyMode is 'allowlist'.
   */
  egressPolicyAllowlist: string[] | null;
  createdAt: string;
}
/**
 * GET /api/environments's own response body (§12.2 item 5) -- every environments row that exists, newest-first. Unbounded (no pagination), matching ListAutomationsResponse's own identical precedent -- environments rows are created only when a session or automation supplies a pathScope/mockConfig/docker/egressPolicy, so volume stays small in practice.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListEnvironmentsResponse".
 */
export interface ListEnvironmentsResponse {
  environments: Environment[];
}
/**
 * One prompt_templates row's own REST wire shape (§18.6, migrations/000033_intent_classifier.up.sql). Mirrors classifiertemplates.go's own hand-written intentTemplateDTO field-for-field (name/template/updatedAt) -- that handler's own JSON output is unchanged by this schema addition; this definition exists so the NEW list endpoint (§12.2 item 5) and the web client's typed calls against the existing upsert/preview endpoints all share one generated shape instead of the frontend hand-rolling one. No version/active-shadow/divergence/editedBy fields -- §18.6's own explicit scope note is that prompt_templates has no such columns yet (see prompttemplate_store.go's own doc comment); the Settings → Prompt templates view renders that honestly rather than inventing them.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PromptTemplate".
 */
export interface PromptTemplate {
  name: string;
  template: string;
  updatedAt: string;
}
/**
 * GET /api/intent-templates's own response body (§12.2 item 5) -- every prompt_templates row, ordered by name. Unbounded (no pagination) -- bounded in practice to however many distinct template names this deployment has ever upserted.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListPromptTemplatesResponse".
 */
export interface ListPromptTemplatesResponse {
  promptTemplates: PromptTemplate[];
}
/**
 * POST /api/intent-templates's own request body -- mirrors classifiertemplates.go's own hand-written intentTemplateUpsertRequest field-for-field (name/template); that handler decodes its own identically-shaped struct, so this generated type is wire-compatible without any Go handler change.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "UpsertIntentTemplateRequest".
 */
export interface UpsertIntentTemplateRequest {
  name: string;
  template: string;
}
/**
 * POST /api/intent-templates/preview's own request body -- mirrors classifiertemplates.go's own hand-written intentTemplatePreviewRequest field-for-field (name/template/vars).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PreviewIntentTemplateRequest".
 */
export interface PreviewIntentTemplateRequest {
  name: string;
  template: string;
  /**
   * Preview-time placeholder substitution values -- never persisted, never validated against any allow-list server-side (see classifiertemplates.go's own doc comment).
   */
  vars: {
    [k: string]: string;
  };
}
/**
 * POST /api/intent-templates/preview's own success response -- mirrors classifiertemplates.go's own hand-written intentTemplatePreviewResponse field-for-field (assembled).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PreviewIntentTemplateResponse".
 */
export interface PreviewIntentTemplateResponse {
  assembled: string;
}
/**
 * GET /api/repos/{owner}/{repo}/digest-scope's own response body (§12.2 item 5, §21.3). §21.3's own design is explicit that a repo's daily digest is entirely deterministic and its scope auto-derived, fresh, from recent review-session thread history (slack_thread_sessions/linear_agent_sessions joined through github_pr_sessions) -- there is no cadence/scope SETTING to persist or edit; this read-only endpoint surfaces exactly the same derivation internal/app/digest's own pump uses (postgres.DigestChannelStore.ListSlackChannels/ListLinearOrganizations, windowed by platform.Timeouts.DigestChannelDiscoveryLookback), so Settings can show which channels are IN SCOPE for this repo's digest without inventing a second, editable copy of what is otherwise a computed fact. In scope, not guaranteed delivery: the pump enumerates recently active repos under a capped, unordered LIMIT before it ever reaches this per-repo derivation, so on a deployment with more active repos than that cap a repo can be in scope here and still receive nothing on a given tick (httpapi/digestscope.go's own doc comment).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "RepoDigestScope".
 */
export interface RepoDigestScope {
  repoFullName: string;
  /**
   * Every distinct Slack channel_id this repo's own review sessions have threaded through within the lookback window -- each receives this repo's own daily digest fan-out (§21.3).
   */
  slackChannelIds: string[];
  /**
   * Every distinct Linear organization_id this repo's own review sessions have threaded through within the lookback window -- same fan-out rule as slackChannelIds.
   */
  linearOrganizationIds: string[];
  /**
   * The window (in whole days) this derivation was computed over -- platform.Timeouts.DigestChannelDiscoveryLookback, the SAME window internal/app/digest's own real pump uses, surfaced so the UI never states a number it did not actually use.
   */
  lookbackDays: number;
}
/**
 * One row of GET /api/integrations's own response body (§12.5's own "integrations read model & routes" amendment) -- a DERIVED read, never a stored row: nothing in this shape is persisted for its own sake. surface is one of the three ingress surfaces §12.5 names (Slack/Linear/GitHub); configured is computed from platform.Config's own already-loaded secrets (internal/domain/integrations.ConfiguredSlack/ConfiguredLinear/ConfiguredGitHub), never from a stored flag -- a partially-configured surface reads configured=false, never a half-connected state. lastInboundAt/lastOutboundAt+lastOutboundStatus+lastOutboundError are two INDEPENDENT facts from two different tables (webhook_deliveries vs outbox) and must stay labelled as two -- collapsing them into one "last activity" would make a surface that receives fine but cannot post look healthy, which is exactly what §12.5 warns against.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "Integration".
 */
export interface Integration {
  /**
   * Matches internal/domain/integrations.Provider exactly -- the same three literal strings webhook_deliveries.provider stores and every outbox.kind is supposed to be prefixed with.
   */
  surface: 'slack' | 'linear' | 'github';
  /**
   * Whether every value this surface's own ingress adapter needs is present in platform.Config AND this deployment has actually enabled that surface (platform.Config.IngressEnabled, NARVI_INGRESS_ENABLED, §12.5's own ingress-optionality decision) -- NEVER the secrets themselves, not even shaped: no prefix, no length, no masked form, nothing about WHAT configures it. A surface this deployment never enabled reads false; a surface missing even one required value while enabled also reads false, never a half-working "connected but broken" state -- see internal/domain/integrations's own ConfiguredSlack/ConfiguredLinear/ConfiguredGitHub doc comments for the exact set each surface checks. A genuine two-valued field: platform.Load's own fail-fast boot gate refuses to start an enabled-but-incomplete surface, so a running deployment can only ever be observed in one of two states per surface -- enabled and fully configured (true), or not enabled here (false) -- never a third 'enabled but broken' state this field would need to distinguish. A screen must NOT present this as a live health check of anything.
   */
  configured: boolean;
  /**
   * When this surface last delivered a webhook Narvi accepted (MAX(webhook_deliveries.received_at) for this exact provider). Null means this deployment has never received one. A dedup/coalescing timestamp only -- webhook_deliveries carries no outcome at all (migrations/000027_webhook_deliveries.up.sql: "(provider, delivery_id, received_at) and NOTHING else"), so this can never be combined with or imply anything about lastOutboundStatus below. goJSONSchema forces the literal *time.Time type -- see Plan.decidedAt's own doc comment for why a named pointer-type wrapper silently breaks encoding/json here.
   */
  lastInboundAt: string | null;
  /**
   * When Narvi last attempted to POST to this surface (the most recently created outbox row whose kind attributes to this provider by prefix -- see internal/domain/integrations.ProviderForOutboxKind's own doc comment for that mapping's own documented fragility). Null means no such attempt is on record. The OTHER direction from lastInboundAt -- a surface can have a recent lastInboundAt and a null/failed lastOutboundAt at the same time, and this response never collapses that into a single verdict. goJSONSchema forces the literal *time.Time type -- see Plan.decidedAt's own doc comment for why a named pointer-type wrapper silently breaks encoding/json here.
   */
  lastOutboundAt: string | null;
  /**
   * That same outbox row's own status -- one of "pending"/"delivered"/"dead_letter", matching Postgres outbox_status exactly (left a plain string rather than a schema enum to keep the null case simple, the same reasoning RepoSettings.reviewDepthMode's own doc comment already gives). Null iff lastOutboundAt is null. A TIMESTAMPED FACT, never a health verdict: this response does not derive "healthy"/"degraded" from it -- a quiet surface and a broken one can look identical from here, and that is deliberate (§12.5's own explicit words).
   */
  lastOutboundStatus: string | null;
  /**
   * That same outbox row's own last_error, when lastOutboundStatus reflects a failed attempt still retrying or already dead-lettered. Null whenever the last attempt has no recorded error (including when lastOutboundAt itself is null).
   */
  lastOutboundError: string | null;
}
/**
 * GET /api/integrations's own response body (§12.5) -- one Integration row per internal/domain/integrations.Providers entry, in that package's own fixed order (slack, linear, github). Gated by the existing authz.ActionManageIntegrations (admin only, §13.3 row 6) -- this Step's first HTTP consumer of that action; its only prior consumer gated a Linear ingress path, not a route.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListIntegrationsResponse".
 */
export interface ListIntegrationsResponse {
  integrations: Integration[];
}
/**
 * GET/PUT /api/repos/{owner}/{repo}/preview-config response body (§4.1.2 amendment) -- the three rwx_preview_* repo_settings columns (migrations/000059_repo_settings_rwx_preview.up.sql), previously reachable only by internal/app/sessionactor/previewpr.go reading the row directly, exposed here for the first time. A DEDICATED endpoint and DTO, deliberately separate from RepoSettings/GET .../settings (see UpdatePreviewConfigRequest's own doc comment for the full "why") -- gated by the SAME admin-only authz.ActionConfigurePreviewLinks as the PUT below, mirroring how ProviderCredential/SandboxSecret's own GET routes share their POST/PUT route group's single gate rather than the broader, partially-relaxed authorizeAny RepoSettings' own GET uses -- this is a credential-adjacent settings surface, not an ordinary policy toggle.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PreviewConfig".
 */
export interface PreviewConfig {
  /**
   * The natural 'owner/repo' key, matching RepoSettings.repoFullName's own shape.
   */
  repoFullName: string;
  /**
   * An ordinary, non-secret identifier -- read and written normally, exactly like any other repo_settings field. Null means not configured yet (no repo_settings row, or this column never set) -- previews are OFF for this repo whenever any of the three preview fields is absent (internal/app/sessionactor/previewpr.go's own readPreviewSettings: partial configuration is treated identically to fully absent).
   */
  endpointTemplate: string | null;
  /**
   * An ordinary, non-secret identifier, the same read/write posture as endpointTemplate. Null means not configured yet.
   */
  orgSlug: string | null;
  /**
   * A FIXED, non-secret placeholder (mirrors ProviderCredential.maskedValue/SandboxSecret.maskedValue exactly) proving a dispatch key is configured -- null when none is set. The real key is write-only: it is NEVER returned by this or any other route, in any form -- no prefix, no length, no partial reveal, ever.
   */
  maskedDispatchKey: string | null;
}
/**
 * One grouped bucket in ShadowLedgerSummary.categories (§30.6: "summarise what was suppressed ... grouped so an operator can see the shape at a glance") -- e.g. {label: "Pull requests", count: 3}. label is prose an operator reads, never a closed enum a client branches on (internal/app/shadowoperator's own categoryForSCMOperation/categoryForOutboxKind, which this mirrors, can add a new label without a contract change).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ShadowLedgerCategory".
 */
export interface ShadowLedgerCategory {
  label: string;
  count: number;
}
/**
 * One suppressed effect from either half of the shadow-operator surface's own §30.6 UNION read model -- a shadow_scm_writes row (source "scm_write") or a ledger-terminal outbox row (source "outbox"). Deliberately narrow: this NEVER carries a row's own spec_json/result_json/heavy_content (shadow_scm_writes can hold a customer repository's own file content in full, migrations/000110_shadow_scm_writes_heavy_content.up.sql) -- an operator sees the shape (operation, category, target, which session) and follows sessionId into the session's own existing, already-render-safe view to look further, never a raw payload rendered on this surface. target/operation are attacker/customer-influenceable text (a branch name, a file path, an HTTP path) and must be rendered exactly like any other repo-derived string, never as trusted markup.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ShadowLedgerEntry".
 */
export interface ShadowLedgerEntry {
  /**
   * Which half of the UNION this entry came from -- internal/app/shadowoperator.Entry.Source, verbatim.
   */
  source: 'scm_write' | 'outbox';
  /**
   * shadow_scm_writes.operation ("create_pr", "http_post", ...) for a scm_write entry, or outbox.kind ("github_verdict", ...) for an outbox entry.
   */
  operation: string;
  /**
   * The display bucket this entry counts toward -- matches one of the ShadowLedgerCategory.label values in the SAME response's own categories array.
   */
  category: string;
  /**
   * The specific thing acted on (a branch, a PR number as text, a path) where the operation has one. Null for an outbox entry, which carries no single target in this read model, and for any scm_write entry whose own shadow_scm_writes.target column is itself null.
   */
  target: string | null;
  /**
   * The session that would have produced this effect -- §30.6's own "links into the sessions that produced them". Null when none is recorded (a shadow_scm_writes row's own session_id is ON DELETE SET NULL, migrations/000102's own doc comment: history outlives the session).
   */
  sessionId: string | null;
  createdAt: string;
}
/**
 * GET /api/repos/{owner}/{repo}/shadow-ledger response body, and the body POST .../shadow-ledger/activate also returns on success (§30.6/§30.8/§30.9) -- the shadow-operator surface's own read model over shadow_scm_writes + marked outbox rows (internal/app/shadowoperator.BuildSummary), plus the §30.1 LLM-spend line and the repository's own current egress-mode state. ADMIN-ONLY (authz.ActionViewShadowLedger) -- deliberately no §13.3 table row names this action; see that action's own doc comment (internal/domain/authz/action.go) for why: this is the one surface in the product holding customer source code at rest IN FULL, beyond even the admin-only Settings -> Members audit-log row, and its own retention/PII policy (§30.9) is still an open, deferred decision.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ShadowLedgerSummary".
 */
export interface ShadowLedgerSummary {
  /**
   * The natural 'owner/repo' key, matching RepoSettings.repoFullName's own shape.
   */
  repoFullName: string;
  /**
   * repo_settings.live_egress_enabled's own current value (§30.8) -- mirrors RepoSettings' own field of the same name; carried here too so this surface renders standalone without a second fetch.
   */
  liveEgressEnabled: boolean;
  /**
   * repo_settings.live_egress_promoted_at (§30.8's own promotion fence, migrations/000104). Null means never promoted, or demoted since the last promotion.
   */
  liveEgressPromotedAt: string | null;
  /**
   * How many outbox rows this deployment stamped suppressed_in_shadow at enqueue have not yet reached a ledger-terminal state (§30.8's own 'unhandled shadow-era row' -- internal/app/shadowoperator.ErrUnhandledShadowEraRows). Nonzero here is exactly why POST .../activate would currently refuse.
   */
  pendingShadowEraCount: number;
  /**
   * Ordered by descending count then label -- internal/app/shadowoperator's own summarizeCategories.
   */
  categories: ShadowLedgerCategory[];
  /**
   * How many entries this summary counts in total -- may exceed entries.length when the underlying read hit its own floor (internal/app/shadowoperator.DefaultEntryLimit); see entries' own doc comment.
   */
  totalCount: number;
  /**
   * §30.1's own 'surfaced, not suppressed' LLM-spend line. False means no session naming this repository has recorded a priced turn yet -- a turn whose every step was unpriced (tokens with a cost of zero or none, never recorded as $0, §25.15) is not one -- distinct from a real $0.00, mirroring RepoSettings.contradictionRateComputed's own identical 'not yet computed' sentinel discipline.
   */
  llmSpendComputed: boolean;
  /**
   * Null iff llmSpendComputed is false. The running total of every session naming this repository's own turns.cost_usd, summed -- reuses the SAME figure internal/app/sessionactor's own recordStepFinishCost maintains, never a second cost computation.
   */
  llmSpendUsd: number | null;
  /**
   * Newest first, capped at internal/app/shadowoperator.DefaultEntryLimit -- a floor for a deployment large enough to reach it (§30.8's own dedicated-evaluation-deployment framing), not a promise every suppressed effect this repository ever produced is listed.
   */
  entries: ShadowLedgerEntry[];
}
/**
 * PUT /api/repos/{owner}/{repo}/preview-config request body (§4.1.2 amendment). Its OWN endpoint, deliberately NOT folded into the combined PUT .../settings (UpdateRepoSettingsRequest) for two reasons that endpoint's own doc comment already establishes for §21's fields and apply here with even more force: that endpoint demands every permission its fields collectively need, and a request body carrying a CREDENTIAL must not share a shape with ordinary configuration -- a future caller sending "the complete desired state" through a combined endpoint would have to resend the secret or blank it, exactly the leak/footgun this separate shape avoids. endpointTemplate/orgSlug are ordinary identifiers, ALWAYS the full current desired value (never a partial patch, matching UpdateRepoSettingsRequest's own convention) -- both required on every call. dispatchKey is DELIBERATELY different: absent from the request body (or explicit JSON null) leaves the STORED credential completely untouched -- the one place on this surface partial-state semantics are correct, since a caller can never read the current value back to resend it (PreviewConfig.maskedDispatchKey is a fixed placeholder, not the real value). Present as an empty string "" is the explicit CLEAR signal (the stored key is removed; previews for this repo revert to OFF per readPreviewSettings' own all-three-required behavior, internal/app/sessionactor/previewpr.go); present as any non-empty string rotates it. Gated by the NEW admin-only authz.ActionConfigurePreviewLinks (§13.3 row 6) -- arming this makes every future push to this repo trigger a build dispatch on an external provider, unattended, the same reasoning every sibling row-6 automation toggle already carries.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "UpdatePreviewConfigRequest".
 */
export interface UpdatePreviewConfigRequest {
  endpointTemplate: string;
  orgSlug: string;
  /**
   * Absent or JSON null: leave the stored dispatch key completely unchanged. Empty string "": clear it (stored as SQL NULL). Any non-empty string: the new plaintext RWX dispatch key, replacing the old one -- never logged, never echoed back in any response (PreviewConfig.maskedDispatchKey is the fixed placeholder proving one is set). Must not contain a NUL byte (U+0000), mirroring CreateProviderCredentialRequest.value's own identical rule.
   */
  dispatchKey?: string | null;
}
/**
 * One row of GET /api/capabilities's own response body (technical plan §34, docs/design/boundaries-design.md section 4) -- one row per internal/domain/license.All entry, in that package's own fixed order. Never carries the licence key, a fingerprint of it, or the grant's own subject -- state is the only fact this shape exposes about why a capability answers the way it does.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "CapabilityStatus".
 */
export interface CapabilityStatus {
  /**
   * Matches internal/domain/license.Capability exactly -- the closed, three-value vocabulary (internal/domain/license/capability.go). Adding a value here is a deliberate contract change, mirroring that package's own 'adding one is a reviewable PR' rule.
   */
  name: 'organization_governance' | 'compliance' | 'knowledge_retrieval';
  state: CapabilityState;
}
/**
 * GET /api/capabilities's own response body (technical plan §34, docs/design/boundaries-design.md section 4) -- a DERIVED read model, mounted behind auth.Middleware and readable by every role including viewer. Drives the SPA's own runtime slot registry and GatekeeperAffordance: a capability is part of Narvi Gatekeeper, a companion module composed into a second binary from a separate repository (technical plan §34) -- this response says only whether it is installed, licensed, and valid now, never a licence key, a fingerprint of one, or the grant's own subject (technical plan §34.4's own 'a read model may say that a capability is present, absent, or unlicensed; it may never carry a licence key, a subject, or a module's own vocabulary').
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "CapabilitiesResponse".
 */
export interface CapabilitiesResponse {
  /**
   * Whether ANY module is composed into this binary, never which one -- true iff this deployment's own composition root (controlplane.Build) was given at least one extension.Module, independent of whether that module implements any particular capability. A licence key can never make this true on its own -- it is a fact about the BINARY, not the licence (technical plan §34.5's own 'a key can entitle; it can never create behavior').
   */
  gatekeeperInstalled: boolean;
  /**
   * The configured licence grant's own expiry (internal/app/capability.Registry.ExpiresAt), or null when there is no grant at all (no key configured, or a key that failed to parse). Never the key itself, never the grant's own subject -- display only, for the license_expired affordance's own 'expired on {date}' sentence.
   */
  licenseExpiresAt: string | null;
  /**
   * One row per internal/domain/license.All entry, in that package's own fixed order (organization_governance, compliance, knowledge_retrieval) -- always all three, regardless of gatekeeperInstalled or licence state.
   */
  capabilities: CapabilityStatus[];
  /**
   * contracts.Version (contracts/VERSION, §6.3) at the moment this binary was built -- e.g. "1.0.0". Deliberately optional (never in required): an older control-plane binary built before this field existed simply omits it, and a consumer generated from this schema already has to tolerate an absent optional key, so adding it here is MINOR under tools/contractscompat's own rule table, not a breaking change to GET /api/capabilities.
   */
  contractsVersion?: string;
}
/**
 * GET /auth/capabilities's own response body (technical plan §41.3, 'OIDC as a second sign-in provider') -- the ONE public, UNAUTHENTICATED signal the sign-in view needs before a visitor is signed in at all. Deliberately a SEPARATE shape from CapabilitiesResponse immediately above, not an added field on it: that response is a DIFFERENT read model entirely (§34's licensed-module capabilities), mounted behind auth.Middleware and therefore unusable by a signed-out visitor by construction -- conflating the two would either leak an unauthenticated route into an authenticated-only contract's own documented gating, or force every already-shipped CapabilitiesResponse consumer to handle a field it can never actually need. Carries no secret and no licence-shaped fact of any kind, only whether a sign-in provider is configured.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "AuthCapabilitiesResponse".
 */
export interface AuthCapabilitiesResponse {
  /**
   * Whether this deployment has a generic OIDC SSO provider configured (platform.Config.OIDCIssuer non-empty -- NARVI_OIDC_ISSUER/CLIENT_ID/CLIENT_SECRET are all-or-none, so this one boolean fully answers the question). GET /auth/oidc/login and GET /auth/oidc/callback are always mounted, regardless of this value -- false means both refuse every request with 503 rather than not existing as routes at all (mirrors the cloud-identity discovery routes' own identical 'fail closed when unset' precedent). true means they will actually complete a sign-in; false means the sign-in view's own SSO button must stay disabled -- exactly as disabled as it was before this field existed.
   */
  oidcConfigured: boolean;
}
/**
 * The narvi_list_models MCP tool's own input (technical plan §43.4) -- the tool bridge's twin of GET /api/models, which takes no query parameters at all, so this is an intentionally empty object shape. A real $def (never an inline {} literal) so the wire inputSchema every narvi_list_models tools/list response carries is byte-derived from /contracts like every other tool input, per the *Request-suffix client-to-platform convention every existing request shape here already follows (tools/contractscompat's own by-suffix direction rule).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListModelsToolRequest".
 */
export interface ListModelsToolRequest {}
/**
 * The narvi_list_sessions MCP tool's own input (technical plan §43.7) -- the tool bridge's twin of GET /api/sessions?filter=&limit=, mirroring that route's own two optional query parameters exactly (httpapi/listsessions.go: filter defaults "mine" when omitted, limit defaults listSessionsDefaultLimit and is capped at listSessionsMaxLimit server-side). Both fields are optional; the bridge builds the twin's own url.Values from whichever of these two the caller actually set, omitting the rest so the handler's own defaulting behavior runs unchanged. filter/limit carry the REAL value-space constraints below, validated by this package's own bridge (internal/adapters/inbound/mcp/schemas.go's validateArguments) before either BuildRequest or the twin ever sees an argument -- a prior revision of this $def deliberately omitted "enum"/"minimum" on the mistaken premise that the pinned MCP SDK's own raw Server.AddTool path enforced them; it enforces nothing on that path, so the omission bought no parity benefit, only a weaker contract.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListSessionsToolRequest".
 */
export interface ListSessionsToolRequest {
  /**
   * Matches GET /api/sessions's own ?filter= values exactly (httpapi/listsessions.go) -- "mine" (the default when omitted) or "all". A value outside this enum fails validation before the twin is ever invoked, and is reported as a tool execution error (isError:true), never a JSON-RPC protocol code -- see doc.go's own HTTP-outcome-to-MCP-outcome table.
   */
  filter?: 'mine' | 'all';
  /**
   * Matches GET /api/sessions's own ?limit= exactly (httpapi.listSessionsDefaultLimit/listSessionsMaxLimit): omitted means the route's own default. minimum matches the REST route's own rejection (<= 0 is refused, "malformed limit"). Deliberately NO "maximum" here, for two independent reasons: tools/contractscompat's own closed keyword allowlist does not recognize "maximum" yet (it fails closed on any schema node using it -- see that tool's own keywords.go), and a value above listSessionsMaxLimit is not actually a REST-route REJECTION either way -- like the REST route itself, it is silently clamped server-side, so declaring a hard "maximum" here would make this tool's own contract reject a value the REST route accepts, a real behavior divergence "restore the real constraints" is not asking for.
   */
  limit?: number;
}
/**
 * The narvi_get_session MCP tool's own input (technical plan §43.7) -- the tool bridge's twin of GET /api/sessions/{sessionID}, carrying the path parameter as a plain required field the bridge maps onto chi's own URLParams before invoking the twin handler in-process (technical plan §43.7's bridge).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "GetSessionToolRequest".
 */
export interface GetSessionToolRequest {
  /**
   * The session id, matching Session.id's own format exactly. "format":"uuid" is enforced by this package's own bridge (internal/adapters/inbound/mcp/schemas.go's validateArguments compiles this schema with format assertions on), so a malformed value never reaches the twin at all -- reported as a tool execution error (isError:true), not a JSON-RPC protocol code.
   */
  sessionId: string;
}
/**
 * The narvi_get_session_status MCP tool's own input (technical plan §43.20) -- the tool bridge's twin of GET /api/sessions/{sessionID}/status, carrying the path parameter as a plain required field exactly like GetSessionToolRequest.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "GetSessionStatusToolRequest".
 */
export interface GetSessionStatusToolRequest {
  /**
   * The session id, matching Session.id's own format exactly. A malformed value fails argument validation before the twin is invoked, reported as a tool execution error (isError:true).
   */
  sessionId: string;
}
/**
 * The narvi_get_session_transcript MCP tool's own input (technical plan §43.20) -- the tool bridge's twin of GET /api/sessions/{sessionID}/events?cursor=&limit=, the paginated event history. sessionId becomes the path parameter; cursor and limit, when set, become the route's own query parameters, and when omitted leave the route's own defaults to run unchanged (from the beginning, at most 100 events per page).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "GetSessionTranscriptToolRequest".
 */
export interface GetSessionTranscriptToolRequest {
  /**
   * The session id, matching Session.id's own format exactly.
   */
  sessionId: string;
  /**
   * Where the page starts: the previous page's EventsResponse.nextCursor, verbatim, or "0" (the default) for the beginning. An event id in decimal, a string like nextCursor itself; a value that names no 64-bit event id is the route's own 400, reported as a tool execution error.
   */
  cursor?: string;
  /**
   * The most events a page holds. Omitted means the route's own default (100). A page also stops at its byte budget (2 MiB of events, always at least one), so it can hold fewer and still not be the last: read on while nextCursor is set. minimum matches the route's own rejection of a value below one. Deliberately no "maximum": the route does not reject a larger value, it clamps it to 500, and tools/contractscompat's closed keyword allowlist does not recognize "maximum" (ListSessionsToolRequest.limit's own reasoning).
   */
  limit?: number;
}
/**
 * The narvi_wait_for_session MCP tool's own input (technical plan §43.20, row 182's bounded wait) -- the tool bridge's twin of GET /api/sessions/{sessionID}/status?waitSeconds=N, the blocking form of the status read: sessionId becomes the path parameter and waitSeconds the query parameter. The answer is SessionActivity with its wait object set.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "WaitForSessionToolRequest".
 */
export interface WaitForSessionToolRequest {
  /**
   * The session id, matching Session.id's own format exactly. A malformed value fails argument validation before the twin is invoked, reported as a tool execution error (isError:true).
   */
  sessionId: string;
  /**
   * The most seconds to wait for the session to settle. Omitted means the longest wait the deployment allows (25 seconds as shipped); a larger value is clamped to it, never refused. minimum: a wait of zero seconds is narvi_get_session_status. Deliberately no "maximum": the route clamps rather than rejects, and tools/contractscompat's closed keyword allowlist does not recognize "maximum" (ListSessionsToolRequest.limit's own reasoning).
   */
  waitSeconds?: number;
}
/**
 * The narvi_get_session_result MCP tool's own input (technical plan §43.20, row 182's result) -- the tool bridge's twin of GET /api/sessions/{sessionID}/result, carrying the path parameter as a plain required field exactly like GetSessionToolRequest. The answer is SessionOutcome.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "GetSessionResultToolRequest".
 */
export interface GetSessionResultToolRequest {
  /**
   * The session id, matching Session.id's own format exactly. A malformed value fails argument validation before the twin is invoked, reported as a tool execution error (isError:true).
   */
  sessionId: string;
}
/**
 * The narvi_create_session MCP tool's own input (technical plan §43.8) -- the tool bridge's twin of POST /api/sessions. Self-contained: it references no other $def. The bridge copies these fields into a CreateSessionRequest and sends that DTO, never these arguments themselves. There is no spawnSource: the server records mcp for a session created over MCP, from the MCP grant the call carries, so a spawnSource argument is refused like any other unknown field. CreateSessionRequest's environment settings (pathScope, mockConfig, docker, egressPolicy, epistemicCheckEnabled) are not offered here. The answer is Session: 201 for a session this call started, 200 for a retry with the same idempotencyKey.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "CreateSessionToolRequest".
 */
export interface CreateSessionToolRequest {
  /**
   * The session's title. Omitted means none.
   */
  title?: string;
  /**
   * The first prompt. The session's first turn is queued with it at once.
   */
  prompt: string;
  /**
   * The repositories the session works on. Each must be readable with the user's own GitHub account (the session's branch is pushed and its pull request opened with that account) and one this deployment already knows, or the call is refused exactly as POST /api/sessions refuses it, and nothing is started; a repository that account cannot read is refused with the same answer whether this deployment knows it or not.
   *
   * @minItems 1
   */
  repos: [
    {
      /**
       * The directory the repository is checked out under.
       */
      name: string;
      /**
       * The repository's clone URL, for example https://github.com/owner/repo.
       */
      url: string;
      /**
       * The branch to start from. Omitted means the repository's default branch.
       */
      branch?: string;
    },
    ...{
      /**
       * The directory the repository is checked out under.
       */
      name: string;
      /**
       * The repository's clone URL, for example https://github.com/owner/repo.
       */
      url: string;
      /**
       * The branch to start from. Omitted means the repository's default branch.
       */
      branch?: string;
    }[]
  ];
  /**
   * The model of the first turn, an id narvi_list_models lists. Omitted means the deployment's default.
   */
  modelId?: string;
  /**
   * The reasoning effort of the first turn, one of that model's variants in narvi_list_models. Omitted means the default.
   */
  effort?: string;
  /**
   * true: the first turn writes a plan and nothing is implemented until a person approves it. Omitted means false.
   */
  planMode?: boolean;
  /**
   * With planMode, the model the implementation uses once the plan is approved. Omitted means the default.
   */
  buildModelId?: string;
  /**
   * With planMode, the reasoning effort the implementation uses. Omitted means the default.
   */
  buildEffort?: string;
  /**
   * The agent runtime the session runs on, opencode or pi. Absent: the deployment's default; a session's runtime never changes. Naming the default is the same as omitting it. Only an administrator may name another runtime: for any other role the call is refused and starts nothing. A runtime this deployment does not offer (pi while it configures no pi default model) is refused, and so are plan mode, a modelId or a buildModelId that runtime cannot serve; nothing is started.
   */
  runtime?: string;
  /**
   * A new UUID for each session you mean to start, reused only to retry that same call. A retry with the same key and the same arguments returns the session the first call started and starts nothing; the same key with different arguments is refused, and so is a key the user already used to start a session another way.
   */
  idempotencyKey: string;
}
/**
 * The narvi_list_plans MCP tool's own input (technical plan §43.21) -- the tool bridge's twin of GET /api/sessions/{sessionID}/plans, carrying the path parameter as a plain required field exactly like GetSessionToolRequest. The answer is ListPlansResponse: every plan version of the session, by version, each with the id narvi_approve_plan and narvi_reject_plan take.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListPlansToolRequest".
 */
export interface ListPlansToolRequest {
  /**
   * The session id, matching Session.id's own format exactly. A malformed value fails argument validation before the twin is invoked, reported as a tool execution error (isError:true).
   */
  sessionId: string;
}
/**
 * The narvi_approve_plan MCP tool's own input (technical plan §43.21) -- the tool bridge's twin of POST /api/sessions/{sessionID}/plans/{planId}/approve, which takes no body: both path parameters are plain required fields. Self-contained: it references no other $def. The answer is PlanActionResponse, with the id of the implementation turn the approval queued.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ApprovePlanToolRequest".
 */
export interface ApprovePlanToolRequest {
  /**
   * The session id, matching Session.id's own format exactly. A malformed value fails argument validation before the twin is invoked, reported as a tool execution error (isError:true).
   */
  sessionId: string;
  /**
   * The plan version to approve: a Plan.id narvi_list_plans returns for this session, whose status is awaiting_approval. A malformed value fails argument validation before the twin is invoked, reported as a tool execution error (isError:true).
   */
  planId: string;
}
/**
 * The narvi_reject_plan MCP tool's own input (technical plan §43.21) -- the tool bridge's twin of POST /api/sessions/{sessionID}/plans/{planId}/reject, which takes no body: both path parameters are plain required fields. Self-contained: it references no other $def. The answer is PlanActionResponse, with no turn.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "RejectPlanToolRequest".
 */
export interface RejectPlanToolRequest {
  /**
   * The session id, matching Session.id's own format exactly. A malformed value fails argument validation before the twin is invoked, reported as a tool execution error (isError:true).
   */
  sessionId: string;
  /**
   * The plan version to reject: a Plan.id narvi_list_plans returns for this session, whose status is awaiting_approval. A malformed value fails argument validation before the twin is invoked, reported as a tool execution error (isError:true).
   */
  planId: string;
}
/**
 * The narvi_request_plan_revision MCP tool's own input (technical plan §43.21) -- the tool bridge's twin of POST /api/sessions/{sessionID}/turns with planMode true, the web's own request for changes to a plan. Self-contained: it references no other $def. The bridge sends a CreateTurnRequest whose prompt is feedback and whose planMode is true, never these arguments themselves; it offers no planMode (always true here) and no attachments. The answer is CreateTurnResponse: 201 for the plan-mode turn it queued, which writes the next plan version for approval when it completes. While any turn of the session is pending, dispatched or processing -- an approved implementation included -- the twin refuses it with 409 and queues nothing. A session whose runtime does not declare plan mode, or cannot run the model the turn would run on (the modelId asked for, or a workflow step's in its place), is refused with 422, a tool error naming the runtime, and nothing is queued.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "RequestPlanRevisionToolRequest".
 */
export interface RequestPlanRevisionToolRequest {
  /**
   * The session id, matching Session.id's own format exactly. A malformed value fails argument validation before the twin is invoked, reported as a tool execution error (isError:true).
   */
  sessionId: string;
  /**
   * What the next plan version should change. It becomes the prompt of a plan-mode turn in the session's own conversation.
   */
  feedback: string;
  /**
   * The model of the revision turn, an id narvi_list_models lists. Omitted means the deployment's default.
   */
  modelId?: string;
  /**
   * The reasoning effort of the revision turn, one of that model's variants in narvi_list_models. Omitted means the default.
   */
  effort?: string;
}
/**
 * The narvi_send_prompt MCP tool's own input (technical plan §43.21) -- the tool bridge's twin of POST /api/sessions/{sessionID}/turns with planMode false. Self-contained: it references no other $def. The bridge sends a CreateTurnRequest whose prompt is prompt and whose planMode is false, never these arguments themselves; it offers no planMode (narvi_request_plan_revision is the plan-mode turn) and no attachments. The answer is CreateTurnResponse: 201 for the turn it queued. While any turn of the session is pending, dispatched or processing, the twin refuses it with 409 and queues nothing. While a plan awaits approval, the twin refuses it with 409 too, unless it reads the prompt as a change to that plan, which it then queues as a revision. A turn whose model, this modelId or the model a workflow step names in its place, the session's runtime cannot run is refused with 422, a tool error naming the runtime and the model, and nothing is queued.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "SendPromptToolRequest".
 */
export interface SendPromptToolRequest {
  /**
   * The session id, matching Session.id's own format exactly. A malformed value fails argument validation before the twin is invoked, reported as a tool execution error (isError:true).
   */
  sessionId: string;
  /**
   * The prompt. The turn continues the session's own conversation.
   */
  prompt: string;
  /**
   * The model of the turn, an id narvi_list_models lists. Omitted means the deployment's default.
   */
  modelId?: string;
  /**
   * The reasoning effort of the turn, one of that model's variants in narvi_list_models. Omitted means the default.
   */
  effort?: string;
}
/**
 * The narvi_stop_session MCP tool's own input (technical plan §43.22) -- the tool bridge's twin of POST /api/sessions/{sessionID}/stop, which takes no body: the path parameter is a plain required field. Self-contained: it references no other $def. The answer is StopSessionResponse: 202 once the request is written to the session and to every session it started. Repeating it is not a no-op: it also stops whatever was started since.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "StopSessionToolRequest".
 */
export interface StopSessionToolRequest {
  /**
   * The session to stop, with every session it started: its id, matching Session.id's own format exactly. A malformed value fails argument validation before the twin is invoked, reported as a tool execution error (isError:true).
   */
  sessionId: string;
}
/**
 * GET /api/sessions/{sessionID}/status (technical plan §43.20): what one session's work is doing now, and how long to wait before reading it again. Derived at read time from the session's turn queue, a completed turn's push and pull request still under way, work the server holds that can create a turn on the session with no new input, and its human gates, all read in ONE database snapshot -- never from Session.status, which is re-derived only when a turn reaches a terminal state and so can hold any of its five values while a turn is queued or running. Carries no events and no transcript: the event history is GET /api/sessions/{sessionID}/events (EventsResponse), a separate, paginated read. With ?waitSeconds=N (a whole number of seconds; absent or 0 is the plain read, a negative or malformed value is a 400) the route waits, at most N seconds clamped to the deployment's maximum (25 as shipped), for the session to be settled, and answers the same shape with wait set: the snapshot it answers is its latest read.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "SessionActivity".
 */
export interface SessionActivity {
  sessionId: string;
  /**
   * In precedence order: 'running' when a turn is dispatched or processing (turns may be queued behind it); else 'queued' when a turn is pending -- including the gap between one turn finishing and the next being dispatched, and a whole sandbox cold start; else 'delivering' when a turn that completed is still being delivered -- its branch pushed, then its pull request opened, which happens with no new input -- for at most the deployment's delivery window from when that turn completed (10 minutes as shipped: a push that never reports back stops counting then); else 'scheduled' when the server holds work that can create a turn on this session with no new input and has neither created it nor declined yet -- an automatic re-review armed by a push to the session's pull request (a debounce, 2 minutes as shipped, counted only while the pull request's repository has opted in and its automatic re-review budget is not spent: the two conditions under which it can create a turn), or a release pull request's manifest check still to come or still running (it can add a composition review turn); else 'awaiting_approval' when a person must act (a plan awaiting approval, a workflow step awaiting a decision, or a custom workflow's run escalated for review until a turn is created on the session after it escalated -- see awaiting.kind); else 'idle' when the session has no turn at all; else 'finished' (at least one turn, every one terminal, nothing being delivered, nothing scheduled). A queued or running turn is never reported as idle or finished. 'delivering' ends once the pull request is recorded, or once the delivery ends without one: the push failed or could not be sent, the pull request could not be opened (the creator may no longer open one, or their GitHub token is no longer usable, or GitHub refused it), or the window passed. A pull request that is opened is recorded before activity leaves 'delivering', except when two pushes overlap: a sandbox records one delivery at a time, so if a later turn completes before an earlier turn's push has reported back, the earlier push's pull request ends the later delivery, and the later pull request can appear after 'finished'. 'scheduled' ends when its work comes due and either creates its turn ('queued' follows) or declines (the session reads whatever else it holds). A pull request's review session is read-only and never pushes, so its turns are never followed by 'delivering'.
   */
  activity: 'idle' | 'queued' | 'running' | 'delivering' | 'scheduled' | 'awaiting_approval' | 'finished';
  /**
   * true exactly when activity is idle, awaiting_approval or finished: nothing progresses server-side until a person acts or sends new input. Never true while a turn is queued or running, while a completed turn's push and pull request are being delivered, or while work that can create a turn is scheduled.
   */
  settled: boolean;
  /**
   * How many turns are queued (pending), not yet dispatched to a sandbox.
   */
  pendingTurns: number;
  /**
   * The turn dispatched to a sandbox or being processed; null when none is.
   */
  inFlightTurn: {
    turnId: string;
    /**
     * 'dispatched': handed to the sandbox, not yet confirmed started; 'processing': the agent is working on it.
     */
    state: 'dispatched' | 'processing';
    /**
     * When the turn was dispatched.
     */
    dispatchedAt: string | null;
  } | null;
  /**
   * The human gate open on this session, if any, whatever activity says: activity is 'awaiting_approval' only when nothing is also queued, running, being delivered or scheduled. When more than one gate is open, a plan is reported first, then a workflow step, then an escalated workflow run.
   */
  awaiting: {
    /**
     * 'plan': a plan awaiting approval (id is the plan's, decided through POST /api/sessions/{sessionID}/plans/{planId}/approve or reject); 'workflow_step': a workflow step awaiting a decision (id is the step run's); 'workflow_escalation': a custom workflow's run escalated for review (id is the run's), reported until a turn is created on the session after it escalated: while it is the session's newest workflow run and no turn other than the run's own attempts has been created since. New work sent to the session answers it; a turn created before the escalation never does, whether it is still queued, running or has ended (such as one queued behind the turn whose end escalated the run, or one sent while a step awaited the decision that escalated it), so while such a turn runs, activity says running and awaiting still reports the escalation. A built-in workflow's escalation is never reported: no person or route can act on it, and when its turn failed or was stopped, lastRun already says so.
     */
    kind: 'plan' | 'workflow_step' | 'workflow_escalation';
    id: string;
    /**
     * When the gate opened.
     */
    since: string;
  } | null;
  /**
   * The session's open workflow escalation, whatever awaiting reports: a custom workflow's run escalated for review, open under exactly the rule awaiting.kind 'workflow_escalation' states -- while it is the session's newest workflow run, ran an attempt of its own, and no turn other than its own attempts has been created since it escalated. awaiting names one gate, a plan or a workflow step before an escalation, so an escalation open beside either is reported here and not there; a client showing which workflow run a person should look at reads it here. Null when no escalation is open, a built-in workflow's included.
   */
  escalation: {
    /**
     * The escalated run's id.
     */
    id: string;
    /**
     * When the run escalated.
     */
    since: string;
  } | null;
  /**
   * The most recently created turn that reached a terminal state, leaving aside a turn that ended without ever running, for a reason of its own -- a queued automatic review whose pull request moved before it started (technical plan §24.9), or a queued turn ended before its dispatch because the session guard refuses the session new turns, as it does once the session has spent its cap (technical plan §40.1) -- which is no run of the session's; null when none has.
   */
  lastRun: {
    turnId: string;
    outcome: 'completed' | 'failed' | 'cancelled';
    /**
     * Why the run did not complete, with Session.failureReason's values. A turn carries no reason of its own, so this is the session's recorded reason, given only when it can describe nothing but this run: the run is the session's newest turn, did not complete, and the session's recorded outcome is this run's. Null otherwise, and always null when the run completed.
     */
    failureReason: 'cancelled' | 'failed' | 'timeout' | 'never_started' | null;
    /**
     * When the run reached its terminal state; null when that was not recorded.
     */
    finishedAt: string | null;
  } | null;
  /**
   * The automatic re-review of the session's pull request gave up, and why; absent when it has not (a plain read of a session that never had one is unchanged by it). An automatic review attempt that waited behind another turn checks, as it is dispatched, that the head, base and ancestor chain it was built for are still the pull request's; one whose pull request moved does not run, and the re-review asks again for the newest head. When its attempts meet a moved context more times in a row than the deployment allows (3 as shipped), it gives up instead: nothing is scheduled, so activity can read finished, and this says the automatic re-review stopped rather than was never owed. The next push to the pull request re-arms it and clears this. A person's re-review request (the label, the button, a mention) is never subject to it.
   */
  reviewRetriggerDropped?: {
    /**
     * The head the automatic re-review gave up on: the pull request's newest head when it did.
     */
    headSha: string;
    /**
     * When it gave up, on the database's clock.
     */
    droppedAt: string;
    /**
     * 'context_moved_bound': its attempts met a moved context more times in a row than the deployment allows. An OPEN enum (manifest.json's openEnums): a consumer MUST tolerate a value it does not recognise.
     */
    reason: 'context_moved_bound';
  } | null;
  /**
   * The session's sandbox status in the same snapshot, with Session.sandboxStatus's values; null when the session has no sandbox yet. Informational, and an input to suggestedDelaySeconds while queued: activity never derives from it.
   */
  sandboxStatus:
    | 'pending'
    | 'spawning'
    | 'connecting'
    | 'booting'
    | 'ready'
    | 'snapshotting'
    | 'suspect'
    | 'stopped'
    | 'failed'
    | null;
  archived: boolean;
  /**
   * How long to wait before reading this status again, in whole seconds (rounded up): short while a turn is queued on a warm sandbox, running or being delivered, longer while a sandbox starts or work is scheduled (never past the moment that work comes due, plus a few seconds for it to act), longer still while a person must act, longest once finished or idle -- always within the deployment's configured floor and ceiling (2 and 300 seconds as shipped). A hint that keeps polling quiet, never a limit: an earlier read is answered all the same.
   */
  suggestedDelaySeconds: number;
  /**
   * The database's clock when the snapshot was taken.
   */
  observedAt: string;
  /**
   * How the wait ended, present only when the read waited (?waitSeconds= one or more; narvi_wait_for_session) and absent from a plain read, whose bytes are unchanged by it. The wait reads the status at once and, while it is not settled, again every second (as shipped), so it answers a session that is queued, running, delivering or scheduled only with reason timeout, interrupted or capacity -- never settled. It wakes by reading the database, so any replica serves it.
   */
  wait?: {
    /**
     * 'settled': a read found the session settled (settled true; activity says which: finished, idle or awaiting_approval). 'timeout': the wait ran to its bound and the session is still not settled -- call the wait again, rather than sleeping. 'interrupted': the server began shutting down, and answered the latest read at once -- call again, another replica will serve it. 'capacity': the replica serving the call already runs as many concurrent waits as one of its three caps allows -- the caller's (2 as shipped, counted per MCP authorization, or per user for a signed-in browser), the user's across all of their MCP authorizations and their browser together (4), or all callers' together (32) -- so the status was read once and this read did not wait: a normal answer, never an error; the snapshot is current, and a later call waits once a slot is free.
     */
    reason: 'settled' | 'timeout' | 'interrupted' | 'capacity';
    /**
     * How long the wait blocked, in milliseconds, from its first read to its answer: 0 when the first read was answered at once (settled, or over capacity).
     */
    waitedMs: number;
  };
}
/**
 * A listed session's activity (technical plan §43.20, §12.2 item 1): the status chip's inputs and nothing else, each with the values and the rule of the SessionActivity field of the same name, and equal to what GET /api/sessions/{sessionID}/status answers for that session at the list's own snapshot. The list reads its page and the activity facts of the page's sessions in one read-only transaction at repeatable read, through the status route's own statement and derivation, two queries whatever the page's size. Its enums are the twins of SessionActivity's: the same values, and awaiting.kind open (manifest.json's openEnums) as its twin is, the other three closed as theirs are. A named definition rather than an inline object: an inline one would generate a type named as SessionActivity's.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "SessionListActivity".
 */
export interface SessionListActivity1 {
  /**
   * SessionActivity.activity for this session, by its rule: never Session.status, which is not re-derived when a turn is queued or dispatched.
   */
  activity: 'idle' | 'queued' | 'running' | 'delivering' | 'scheduled' | 'awaiting_approval' | 'finished';
  /**
   * The human gate open on this session, if any, whatever activity says, as SessionActivity.awaiting reports it, its kind alone; null when SessionActivity.awaiting is null.
   */
  awaiting: {
    /**
     * SessionActivity.awaiting.kind for this session, by its rule. An OPEN enum (manifest.json's openEnums), as its twin is: a consumer MUST tolerate a value it does not recognise.
     */
    kind: 'plan' | 'workflow_step' | 'workflow_escalation';
  } | null;
  /**
   * The session's last run as SessionActivity.lastRun reports it, its outcome and failure reason alone; null when SessionActivity.lastRun is null.
   */
  lastRun: {
    /**
     * SessionActivity.lastRun.outcome for this session.
     */
    outcome: 'completed' | 'failed' | 'cancelled';
    /**
     * SessionActivity.lastRun.failureReason for this session, by its rule: the session's recorded reason, given only when it can describe nothing but this run (the run is the session's newest turn, did not complete, and the session's recorded outcome is this run's); null otherwise, and always null when the run completed.
     */
    failureReason: 'cancelled' | 'failed' | 'timeout' | 'never_started' | null;
  } | null;
}
/**
 * GET /api/sessions/{sessionID}/result (technical plan §43.20, row 182's result): what one session has produced -- its last run, with a bounded summary of it; the pull requests it opened; and each one's review verdict, with that verdict's freshness, or its absence. Everything but freshness is read from what the database already holds, in one snapshot: the session's turns and events, its pull request artifacts, the review verdicts and review attempts on record. Freshness is the one live read: on every call, each assessed verdict's recorded context -- head, base ref and commit, ancestor chain, policy version -- is compared with the pull request as the code host reports it now, by the same comparison the merge path runs, and a read that fails or times out reports the verdict unconfirmed, never current. All of one call's live reads share one time budget (20 seconds as shipped), so the answer never waits on a slow code host past it. A pull request record the session holds that is not a pull request it opened -- one whose creation was suppressed in shadow mode, or one this server cannot read -- is listed in excludedPullRequests with why, never dropped and never failing the result. Verdicts are read as the code-review view reads them (GET /api/sessions/{sessionID}/review). The same gate as GET /api/sessions/{sessionID}: signed in, 400 for a malformed id, 404 for a session that does not exist, no per-session visibility. Carries no events and no transcript: the event history is GET /api/sessions/{sessionID}/events (EventsResponse), a separate, paginated read.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "SessionOutcome".
 */
export interface SessionOutcome {
  sessionId: string;
  /**
   * SessionActivity.activity, read in the same snapshot as the rest of this result: whether the session itself can still change it. Read while the session is queued, running, delivering or scheduled, this is not the session's final result -- a later run, or a pull request still being opened, can change it; read the status (GET /api/sessions/{sessionID}/status) or wait on it to know when it is settled. A settled session's result can still change on its own while the review of a pull request it opened is still to come; suggestedDelaySeconds is short then.
   */
  activity: 'idle' | 'queued' | 'running' | 'delivering' | 'scheduled' | 'awaiting_approval' | 'finished';
  /**
   * The most recently created turn that reached a terminal state -- SessionActivity.lastRun's turn -- with what it cost and a summary of what it said; null when no turn has ended.
   */
  lastRun: {
    turnId: string;
    outcome: 'completed' | 'failed' | 'cancelled';
    /**
     * Why the run did not complete, with Session.failureReason's values, under SessionActivity.lastRun.failureReason's rule: a turn carries no reason of its own, so this is the session's recorded reason, given only when it can describe nothing but this run -- the run is the session's newest turn, did not complete, and the session's recorded outcome is this run's. Null otherwise, and always null when the run completed.
     */
    failureReason: 'cancelled' | 'failed' | 'timeout' | 'never_started' | null;
    /**
     * When the run was dispatched to a sandbox; null when it never was.
     */
    startedAt: string | null;
    /**
     * When the run reached its terminal state; null when that was not recorded.
     */
    finishedAt: string | null;
    /**
     * The run's own cost in USD, accumulated onto the turn as its priced steps finished (turns.cost_usd, the same total WorkflowStepRun.costUsd reads). Null when no priced cost was ever recorded for it, including a run whose every step was unpriced (tokens with a cost of zero or none, recorded as unpriced and never as $0, §25.15) -- never rendered as a free run.
     */
    costUsd: number | null;
    /**
     * Whether the run was a plan-mode turn (it produced a plan to approve rather than changes).
     */
    planMode: boolean;
    /**
     * The run's final assistant text: deterministic, copied from what the run itself streamed, never written by a model.
     */
    summary: {
      /**
       * The run's last text part, verbatim -- among the parts the run streamed with any text, the one that opened last, read at its newest frame that yields to no other (a frame cut on its way from the sandbox yields to the whole text it was taken from, see cut): the one rule this system uses to read a turn's final text (the same one GET /api/sessions/{sessionID}/plans reads a plan with). Cut to at most 4,000 characters (Unicode code points). Null when the run left no text in the session's recent event history.
       */
      text: string | null;
      /**
       * true when text was cut at 4,000 characters; the full text is in the transcript.
       */
      truncated: boolean;
      /**
       * Set when the run's last text part is a frame the sandbox-agent cut on its way to the control plane (technical plan §6.1), as GET /api/sessions/{sessionID}/plans reports it for a plan: kept, the bytes of the part's text kept, and total, its whole length, both in UTF-8 bytes of the unescaped text; both -1 when the frame carried a cut this server could not read. text then ends with the cut's marker line, unless truncated cut it first; this property, never the text, says the run's text was cut. Null when the text is whole, or when there is none.
       */
      cut: {
        kept: number;
        total: number;
      } | null;
    };
  } | null;
  /**
   * Which pull requests this result reports a verdict for. 'none': the session opened no pull request and is no pull request's review session, so there is no verdict to report -- which is not a clean review: pullRequests is empty and reviewedPullRequest null (excludedPullRequests may still list a pull request the session would have opened in shadow mode, or a record that could not be read). 'produced': the session opened the pull requests in pullRequests and reviews none. 'reviewed': the session is the review session of reviewedPullRequest (pullRequests lists any pull request recorded as opened by the session; a review session is read-only and opens none).
   */
  reviewScope: 'none' | 'produced' | 'reviewed';
  /**
   * The pull requests this session opened (its pull request artifacts), oldest first; empty when it opened none. Only pull requests that exist: a record naming no real pull request is in excludedPullRequests instead.
   */
  pullRequests: SessionOutcomePullRequest[];
  /**
   * The session's pull request records that pullRequests does not list, oldest first, each with why -- so a record is never silently dropped, and one this server cannot read never fails the rest of the result. Empty when every record is a pull request the session opened.
   */
  excludedPullRequests: SessionOutcomeExcludedPullRequest[];
  /**
   * The pull request this session is the review session of (the per-pull-request claim that routes its reviews here); null when it is none's.
   */
  reviewedPullRequest: {
    /**
     * owner/repo.
     */
    repoFullName: string;
    number: number;
    review: SessionOutcomeReview;
  } | null;
  /**
   * How long to wait before reading this result again, in whole seconds (rounded up): 30 while the result can still change on its own -- the session is not settled (activity; to learn when it settles, wait on its status instead, a much cheaper read), or the review of a pull request it opened is still to come, its review session not settled (an attempt queued or running, the review reading in_progress; a re-review scheduled); 60 once neither holds and a verdict's freshness was read live in this call, since every read of the result asks the code host again; 300 when nothing was either, as nothing in the result then changes without new input -- always within the deployment's configured floor and ceiling (30 and 300 seconds as shipped). A hint that keeps polling quiet, never a limit: an earlier read is answered all the same.
   */
  suggestedDelaySeconds: number;
}
/**
 * One pull request a session opened, and its review verdict (SessionOutcome.pullRequests).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "SessionOutcomePullRequest".
 */
export interface SessionOutcomePullRequest {
  /**
   * owner/repo: the owner of the session's own repository of that name -- the one the pull request was opened from -- or, when the session's repositories cannot say, the one the pull request's URL names.
   */
  repoFullName: string;
  number: number;
  /**
   * The pull request's URL, as the code host returned it when it was opened.
   */
  url: string;
  /**
   * When the session recorded the pull request.
   */
  createdAt: string;
  review: SessionOutcomeReview;
}
/**
 * One pull request's review verdict, read from the verdicts and review attempts on record -- never re-derived -- with its freshness, or its absence (technical plan §43.20, §21.1b).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "SessionOutcomeReview".
 */
export interface SessionOutcomeReview {
  /**
   * 'absent': no verdict is on record for the pull request and no review attempt has run on it. 'in_progress': the pull request's newest review attempt has not ended. 'not_assessed': the newest review attempt ended without posting a verdict -- a review that did not complete has no risk level, and an older verdict is not its answer (supersededVerdict). 'assessed': the newest review attempt posted the verdict in verdict (or a verdict is on record with no attempt, as for verdicts recorded before attempts were).
   */
  state: 'absent' | 'in_progress' | 'not_assessed' | 'assessed';
  /**
   * The verdict that answers for the pull request -- set only when state is 'assessed'.
   */
  verdict: SessionOutcomeVerdict | null;
  /**
   * The latest verdict of an EARLIER attempt, when a newer one is running ('in_progress') or ended without posting ('not_assessed'); null otherwise. Never the current answer: the attempt after it has not confirmed it.
   */
  supersededVerdict: SessionOutcomeVerdict | null;
  /**
   * Whether verdict still describes the pull request as it stands.
   */
  freshness: {
    /**
     * 'current': the verdict's recorded context -- head, base ref and commit, ancestor chain, policy version -- matched the pull request's live facts, read from the code host during this call; never from the record alone. 'stale': the comparison proved the verdict describes other code, or was produced under other rules -- the head moved (a push, the session's own included, whatever else the verdict recorded), the base changed, the ancestor chain changed, or the policy version is older. 'unconfirmed': freshness could not be established -- the verdict recorded no context, a commit on either side is unknown, or the live read failed, timed out, or ran past this call's time budget for live reads. 'not_applicable': state is not 'assessed', or the pull request is merged (per this system's records, with no live read) or no longer open (per the live read) -- a pull request once closed and since reopened is read live like any other.
     */
    state: 'current' | 'stale' | 'unconfirmed' | 'not_applicable';
    /**
     * Why, for 'stale' and 'unconfirmed': the merge path's own reason text for the comparison's answer -- the same reason the merge path gives the same pull request -- or what could not be read, or that the time budget ran out. For 'not_applicable', why a merged or no-longer-open pull request's verdict is moot; null otherwise, and always null for 'current'.
     */
    reason: string | null;
  };
}
/**
 * One posted review verdict, copied from its record (SessionOutcomeReview.verdict/supersededVerdict).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "SessionOutcomeVerdict".
 */
export interface SessionOutcomeVerdict {
  verdictId: string;
  /**
   * The review attempt (turn) that posted it; null for a verdict recorded before attempts were.
   */
  attemptId: string | null;
  /**
   * The commit the verdict was produced against (§21.1).
   */
  headSha: string;
  /**
   * The verdict's risk: the risk the reviewer reported, raised to the highest severity among the pull request's open findings when the verdict was posted, never lowered (technical plan §26.2 as amended, §26.1). The review:*-risk label and the formal review follow it. A verdict posted before open findings were counted carries the reported risk, which was then the same value.
   */
  riskLevel: 'low' | 'medium' | 'high';
  /**
   * The server-computed classification, as ReviewReadoutVerdict.shippable.
   */
  shippable: 'auto' | 'needs_human' | 'block';
  postedAt: string;
  /**
   * The rest of what the verdict examined (§21.1's amendment), beside headSha.
   */
  context: {
    /**
     * The base branch; null when the verdict predates context tracking (its freshness then reads unconfirmed).
     */
    baseRef: string | null;
    /**
     * The base branch's commit the verdict was anchored to; null when it was not recorded or could not be established.
     */
    baseSha: string | null;
    /**
     * The eligibility policy version it was produced under; 0 for a verdict that predates the field.
     */
    policyVersion: number;
    /**
     * How many stacked ancestors it recorded (at most one today).
     */
    ancestorChainLength: number;
  };
  /**
   * The reviewer's why-line, as ReviewReadoutVerdict.whyLine: plain text; absent (or null) when not recorded. Optional here, where ReviewReadoutVerdict requires it, because this definition is reached from SessionOutcomePullRequest, whose name ends in Request, so a required property added to it would grade MAJOR (COMPATIBILITY.md, Direction vocabulary). Display data only.
   */
  whyLine?: string | null;
  /**
   * What keeps shippable above auto, as the server decided it, as ReviewReadoutVerdict.blockers: empty exactly when shippable is auto; absent (or null) when not recorded. Optional here for the reason whyLine is. Display data only.
   */
  blockers?: ShippableBlocker[] | null;
}
/**
 * One pull request record of a session that is not a pull request it opened (SessionOutcome.excludedPullRequests), and why. It has no review: there is either no pull request to review, or none this server can name.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "SessionOutcomeExcludedPullRequest".
 */
export interface SessionOutcomeExcludedPullRequest {
  /**
   * 'shadow_suppressed': the session would have opened this pull request, but outbound writes to its repository were in shadow mode, so the creation was recorded and suppressed -- no pull request exists, and there is nothing to review. 'unreadable': this server could not read the record; it may name a real pull request, whose review this result therefore cannot report (reason says what could not be read). An OPEN enum (manifest.json's openEnums): a consumer MUST tolerate a value it does not recognise.
   */
  kind: 'shadow_suppressed' | 'unreadable';
  /**
   * owner/repo, for 'shadow_suppressed': the owner of the session's own repository of the recorded name, as for pullRequests. Null when the session's repositories cannot say, and always for 'unreadable'.
   */
  repoFullName: string | null;
  /**
   * The URL the record holds, for 'unreadable' (null when it holds none). Always null for 'shadow_suppressed': no pull request exists, so there is no URL to follow.
   */
  url: string | null;
  /**
   * When the session recorded it.
   */
  createdAt: string;
  /**
   * Why it is not in pullRequests, for a person to read.
   */
  reason: string;
}
/**
 * One MCP client authorization a user granted (technical plan §43.18) -- one row of GET /api/me/mcp-authorizations (the caller's own) or, for an administrator, of GET /api/members/{userID}/mcp-authorizations (a member's), and what DELETE /api/me/mcp-authorizations/{authorizationID} or DELETE /api/members/{userID}/mcp-authorizations/{authorizationID} revokes (by id). A user holds at most one per client: consenting to the same client again renews its expiry in place and records that approval's scopes. Never carries a token, a code, or any other secret -- none exists in plaintext anywhere once it has been handed to the client, so an administrator's view of a member's authorizations is exactly what the member sees, and no more.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "MCPAuthorization".
 */
export interface MCPAuthorization {
  id: string;
  /**
   * The client's own public OAuth client_id (never a secret).
   */
  clientId: string;
  /**
   * The client's display name, as registered -- chosen by the client itself unless clientKind is preregistered, so never an identity on its own (technical plan §43.15).
   */
  clientName: string;
  /**
   * Matches Postgres mcp_oauth_client_kind exactly (migrations/000141_mcp_oauth.up.sql). How the client came to be registered (technical plan §43.15): preregistered by an administrator; metadata_document, identified by an https URL whose client ID metadata document the server fetched (clientId is that URL, and its host is the client's identity); or dynamic, registered by the client itself through RFC 7591 (off by default). An OPEN enum (manifest.json's openEnums): a consumer MUST tolerate a value it does not recognise.
   */
  clientKind: 'preregistered' | 'dynamic' | 'metadata_document';
  /**
   * The scopes of the user's most recent approval of this client, possibly none: a scope-less approval confirms who the user is but lets the client see no tool (technical plan §43.17). Display only: each access token keeps exactly the scopes approved when it was issued, so a later approval neither widens nor narrows a token issued earlier (technical plan §43.16).
   */
  scopes: string[];
  /**
   * When the user first authorized this client.
   */
  createdAt: string;
  /**
   * When this authorization itself lapses, platform.Timeouts.MCPGrantMaxLifetime after the latest consent: the latest any install of the client can keep refreshing without consenting again. Each consent's own refresh chain keeps the end it began with, MCPGrantMaxLifetime after that consent, so an install connected by an earlier consent must consent again sooner (technical plan §43.16).
   */
  expiresAt: string;
  /**
   * When the client last called /mcp under this authorization, to within platform.Timeouts.MCPGrantLastUsedWriteInterval; null if it never has. goJSONSchema forces the literal *time.Time for the same named-pointer-type reason Plan.decidedAt documents in full.
   */
  lastUsedAt: string | null;
}
/**
 * The response body of GET /api/me/mcp-authorizations and GET /api/members/{userID}/mcp-authorizations (technical plan §43.18): one user's unexpired MCP authorizations, most recently created first -- the caller's own, readable by every role (authz.ActionViewOwnProfile), or a member's, readable by an administrator (authz.ActionManageMembers).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListMCPAuthorizationsResponse".
 */
export interface ListMCPAuthorizationsResponse {
  authorizations: MCPAuthorization[];
}
/**
 * One OAuth client an MCP client program identifies itself as (technical plan §43.15) -- returned by POST /api/mcp-clients, POST /api/mcp-clients/{clientID}/disable and POST /api/mcp-clients/{clientID}/enable, and listed by GET /api/mcp-clients (admin only, authz.ActionManageIntegrations). clientId is public (a public OAuth client with PKCE has no secret), so there is no write-only field here.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "MCPClient".
 */
export interface MCPClient {
  /**
   * The internal id DELETE /api/mcp-clients/{clientID}, POST /api/mcp-clients/{clientID}/disable and POST /api/mcp-clients/{clientID}/enable take.
   */
  id: string;
  /**
   * The public OAuth client_id to configure in the MCP client program.
   */
  clientId: string;
  /**
   * The display name the consent page shows.
   */
  clientName: string;
  /**
   * Matches Postgres mcp_oauth_client_kind exactly (migrations/000141_mcp_oauth.up.sql). How the client came to be registered (technical plan §43.15): preregistered by an administrator; metadata_document, identified by an https URL whose client ID metadata document the server fetched (clientId is that URL, and its host is the client's identity); or dynamic, registered by the client itself through RFC 7591 (off by default). An OPEN enum (manifest.json's openEnums): a consumer MUST tolerate a value it does not recognise.
   */
  kind: 'preregistered' | 'dynamic' | 'metadata_document';
  /**
   * Every registered redirect URI. The authorization endpoint compares a presented URI against these exactly, except that the port of a registered http://127.0.0.1 or http://[::1] URI is ignored (technical plan §43.15).
   */
  redirectUris: string[];
  /**
   * The client's optional https homepage; null when none was registered.
   */
  clientUri: string | null;
  createdAt: string;
  /**
   * Set when an administrator disabled the client (POST /api/mcp-clients/{clientID}/disable; POST /api/mcp-clients/{clientID}/enable clears it): from its next request it is refused wherever a client acts, its authorizations included, and nothing under it is deleted. Null for an active client. goJSONSchema forces the literal *time.Time for the same named-pointer-type reason Plan.decidedAt documents in full.
   */
  disabledAt: string | null;
}
/**
 * GET /api/mcp-clients's own response body (technical plan §43.15): every registered MCP client, oldest first. Admin only (authz.ActionManageIntegrations).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ListMCPClientsResponse".
 */
export interface ListMCPClientsResponse {
  clients: MCPClient[];
}
/**
 * POST /api/mcp-clients's own request body (technical plan §43.15): pre-register an MCP client. The server generates the client_id. Every redirect URI must be at most 2048 bytes of printable ASCII: https with any host, or http on 127.0.0.1, [::1] or localhost, with a valid port if it names one, no fragment and no userinfo, and its host written in plain ASCII -- no percent sign in the authority, so an internationalized host is written in its xn-- form -- anything else is refused 400 (internal/domain/mcpclient). clientName is trimmed and must be 1 to 100 printable characters -- letters, marks, numbers, punctuation, symbols and the ASCII space -- so a control or invisible formatting character, a space other than U+0020 (a no-break, ideographic or thin space; white space at either end is trimmed, not refused), a line or paragraph separator, and a private-use or unassigned code point are all refused 400, as is a name stacking more than three combining marks on one character (the rule every registration path shares, technical plan §43.15).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "CreateMCPClientRequest".
 */
export interface CreateMCPClientRequest {
  clientName: string;
  /**
   * 1 to 10 redirect URIs, each checked by the rule above.
   *
   * @minItems 1
   */
  redirectUris: [string, ...string[]];
  /**
   * Optional https homepage of the client: at most 2048 bytes of printable ASCII, with a host and no userinfo, its host written in plain ASCII like a redirect URI's -- anything else is refused 400. The consent page shows its host.
   */
  clientUri?: string;
}
/**
 * GET /api/repos/{owner}/{repo}/entitlement response body, and the body POST .../entitlement/revoke and POST .../entitlement/restore return on success (technical plan §31.4, "Un-entitlement"): whether an administrator revoked this repository's eligibility for new sessions. A revoked repository is refused on every session-creation surface, and its sessions' pending turns are refused before they reach a sandbox, until an administrator restores it; a restore re-opens only what the deployment already knows (a repository it has seen a pull-request session for), it never grants eligibility. ADMIN-ONLY (authz.ActionManageRepoEntitlement, §13.3). Every field is present; the four describing a revocation are null when the repository is not revoked.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "RepoEntitlement".
 */
export interface RepoEntitlement {
  /**
   * The natural 'owner/repo' key, exactly as the deployment's pull-request sessions name it -- revocation matches it exactly, never case-folded.
   */
  repoFullName: string;
  /**
   * True while an administrator's revocation is in force: no new session may name this repository, and its sessions' pending turns are refused.
   */
  revoked: boolean;
  /**
   * When the revocation in force was made. Null when not revoked.
   */
  revokedAt: string | null;
  /**
   * The administrator who made it. Null when not revoked, or once that user no longer exists.
   */
  revokedByUserId: string | null;
  /**
   * That administrator's display name. Null when not revoked, or once that user no longer exists.
   */
  revokedByDisplayName: string | null;
  /**
   * Why it was revoked, as the administrator wrote it (1 to 500 characters). Null when not revoked.
   */
  reason: string | null;
}
/**
 * POST /api/repos/{owner}/{repo}/entitlement/revoke's request body (technical plan §31.4). reason is trimmed and must be 1 to 500 characters: blank is refused 400 "reason is required", longer is refused 400 "reason must be at most 500 characters", and one holding a NUL character is refused 400 "reason must not contain a NUL byte". A repository already revoked is refused 409 and keeps its first revocation's who, when and why; one the deployment does not know is refused 404.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "RevokeRepoEntitlementRequest".
 */
export interface RevokeRepoEntitlementRequest {
  /**
   * Why new sessions on this repository are revoked: 1 to 500 characters after trimming, kept with the revocation and in the audit log.
   */
  reason: string;
}
/**
 * POST /api/autonomy/freeze's request body (technical plan §40.2). reason is trimmed and must be 1 to 500 characters: blank is refused 400 "reason is required", longer is refused 400 "reason must be at most 500 characters", and one holding a NUL character is refused 400 "reason must not contain a NUL byte". Autonomy already frozen is refused 409 "autonomy is already frozen" and keeps the first freeze's who, when and why.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "FreezeAutonomyRequest".
 */
export interface FreezeAutonomyRequest {
  /**
   * Why autonomy is frozen: 1 to 500 characters after trimming, kept with the freeze, shown on every role's decision inbox while it holds, and written to the audit log.
   */
  reason: string;
}
/**
 * GET /api/platform-switches response body, and the body POST /api/platform-switches/{switch}/off and POST /api/platform-switches/{switch}/clear return on success (technical plan §40.2's amendment): every platform switch, its environment value and its runtime off. A switch can be turned off at runtime, never on beyond its configuration: clearing an off returns it to the environment's value. Readable by every signed-in role (authz.ActionViewSessions); turning a switch off and clearing it are admin only (authz.ActionManagePlatformSwitches, §13.3), from an interactive session, never through an agent-held credential.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PlatformSwitches".
 */
export interface PlatformSwitches {
  /**
   * Every switch this server knows, in display order.
   */
  switches: PlatformSwitch[];
}
/**
 * One platform switch (PlatformSwitches.switches). effective is configured and not turnedOff and impliedOffBy null: a switch off in the environment stays off whatever its runtime off says. Every field is present; the four describing a runtime off are null when turnedOff is false.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "PlatformSwitch".
 */
export interface PlatformSwitch {
  /**
   * Which switch: an ingress surface (with the outbound that rides on it for Slack and Linear), GitHub outbound, the MCP surface, or one of its two client-registration mechanisms (client ID metadata documents, dynamic client registration). An OPEN enum (manifest.json's openEnums): a consumer MUST tolerate a value it does not recognise.
   */
  name: 'ingress_slack' | 'ingress_linear' | 'ingress_github' | 'outbound_github' | 'mcp' | 'mcp_cimd' | 'mcp_dcr';
  /**
   * The environment's value on the replica that answered (NARVI_INGRESS_ENABLED, NARVI_OUTBOUND_ENABLED, NARVI_MCP_ENABLED, NARVI_MCP_CIMD_ENABLED, NARVI_MCP_DCR_ENABLED). Turning a switch on beyond it is a deployment change.
   */
  configured: boolean;
  /**
   * True while an administrator's runtime off is in force for this switch, whatever the environment says.
   */
  turnedOff: boolean;
  /**
   * Whether the switch is on: configured, not turned off, and not implied off.
   */
  effective: boolean;
  /**
   * The switch whose runtime off turns this one off with it: outbound_github for ingress_github, since GitHub ingress needs GitHub outbound. Null when none is off. An OPEN enum (manifest.json's openEnums): a consumer MUST tolerate a value it does not recognise.
   */
  impliedOffBy:
    'ingress_slack' | 'ingress_linear' | 'ingress_github' | 'outbound_github' | 'mcp' | 'mcp_cimd' | 'mcp_dcr' | null;
  /**
   * When the runtime off in force was set. Null when not turned off.
   */
  turnedOffAt: string | null;
  /**
   * The administrator who set it. Null when not turned off, or when who set it is not on record: that user no longer exists, or the off was written by hand, with no user.
   */
  turnedOffByUserId: string | null;
  /**
   * That administrator's display name. Null whenever turnedOffByUserId is.
   */
  turnedOffByDisplayName: string | null;
  /**
   * Why the switch was turned off, as the administrator wrote it (1 to 500 characters). Null when not turned off.
   */
  reason: string | null;
}
/**
 * POST /api/platform-switches/{switch}/off's request body (technical plan §40.2's amendment). reason is trimmed and must be 1 to 500 characters: blank is refused 400 "reason is required", longer is refused 400 "reason must be at most 500 characters", and one holding a NUL character is refused 400 "reason must not contain a NUL byte". An unknown switch is refused 404; a switch already off, or one this server does not let an administrator change at runtime, is refused 409, and a second off keeps the first one's who, when and why.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "TurnPlatformSwitchOffRequest".
 */
export interface TurnPlatformSwitchOffRequest {
  /**
   * Why the switch is turned off: 1 to 500 characters after trimming, kept with the off, shown on Settings while it holds, and written to the audit log.
   */
  reason: string;
}
/**
 * GET /api/model-router's response body, and the body PUT /api/model-router/mode and POST /api/model-router/parameters/{versionID}/activate return on success (technical plan §50.1, §50.2): the model router's trigger and every version of its parameters. Readable by every role that reads the analytics (authz.ActionViewAnalytics); changing the trigger, saving a version and activating one are admin only (authz.ActionManageModelRouter), from an interactive session, never through an agent-held credential.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouter".
 */
export interface ModelRouter {
  /**
   * The trigger (§50.1): off, the router does nothing, records nothing and calls nothing; shadow, the default, it decides and records, and every turn runs on the model it would have run; enforcing, a routed turn runs on the router's pick. An open enum.
   */
  mode: 'off' | 'shadow' | 'enforcing';
  /**
   * Who last changed the trigger, when and why. Null until an administrator first changes it: the mode is then its default, shadow.
   */
  modeChange: ModelRouterLastChange | null;
  /**
   * The id of the active version, one of versions. Null while no version is active: the router then records that it has no parameters and calls nothing.
   */
  activeVersionId: string | null;
  /**
   * Every version ever saved, the newest first. A version is never edited or deleted: a change is a new version.
   */
  versions: ModelRouterVersion[];
}
/**
 * The last change of the model router's trigger (technical plan §50.1), also written to the audit log as model_router.mode_changed.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterLastChange".
 */
export interface ModelRouterLastChange {
  /**
   * When the trigger was set to its present mode.
   */
  changedAt: string;
  /**
   * The administrator who set it. Null when that user no longer exists.
   */
  changedByUserId: string | null;
  /**
   * That administrator's display name. Null when that user no longer exists.
   */
  changedByDisplayName: string | null;
  /**
   * Why it was set, as the administrator wrote it, trimmed.
   */
  reason: string;
}
/**
 * One version of the model router's parameters (technical plan §50.2): immutable, named by the hash of its content. POST /api/model-router/parameters answers 201 with it.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterVersion".
 */
export interface ModelRouterVersion {
  /**
   * The version's id, which POST /api/model-router/parameters/{versionID}/activate names.
   */
  id: string;
  /**
   * The version's name: rp- and the first 12 hexadecimal characters of the SHA-256 of its parameters' canonical JSON (keys sorted, no space). It is the policy version a bench run's stamp carries, so a run made elsewhere is matched to a version by its content.
   */
  version: string;
  /**
   * What the administrator wrote about the version, trimmed. Null for none.
   */
  note: string | null;
  /**
   * When it was saved.
   */
  createdAt: string;
  /**
   * The administrator who saved it. Null when that user no longer exists.
   */
  createdByUserId: string | null;
  /**
   * That administrator's display name. Null when that user no longer exists.
   */
  createdByDisplayName: string | null;
  /**
   * Whether it is the active version.
   */
  active: boolean;
  parameters: ModelRouterParameters;
}
/**
 * The model router's parameters (technical plan §50.2, §50.4, §50.5): the rater, its calibration, the upper-tail thresholds, the level taken without a usable rating, and what each level picks. Saved as a version, checked against the catalogue when saved: a model or a fallback that is not active and priced on pi, that pi cannot run, or an effort the model does not serve, is refused 422 naming the field.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterParameters".
 */
export interface ModelRouterParameters {
  rater: ModelRouterRater;
  /**
   * One factor per level each rated probability is multiplied by before renormalising. Null for an uncalibrated rater: a session is then routed at noRatingLevel.
   */
  calibration: ModelRouterCalibration | null;
  thresholds: ModelRouterThresholds;
  /**
   * The level a session is routed at when no usable rating exists: late, failed, invalid or uncalibrated. L by default.
   */
  noRatingLevel: 'XS' | 'S' | 'M' | 'L' | 'XL';
  levels: ModelRouterLevels;
}
/**
 * The rating call (technical plan §50.4): a call of the control plane's model port, on the deployment's key, never a person's.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterRater".
 */
export interface ModelRouterRater {
  /**
   * "provider/model": the model the control plane's port calls to rate a session's first prompt. Its provider must be one the port runs.
   */
  model: string;
  /**
   * The instruction the rater is given: 1 to 8,000 characters, no NUL. The first prompt is passed to it apart, as data.
   */
  instruction: string;
  /**
   * How many characters of the first prompt the rater is shown: 1 to 32,000.
   */
  maxInputChars: number;
}
/**
 * The upper-tail rule's thresholds (technical plan §50.4), each strictly between 0 and 1: the rule stops at the first level, from XS, whose calibrated probability that the work is harder is at most its threshold, and at XL when none does.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterThresholds".
 */
export interface ModelRouterThresholds {
  XS: number;
  S: number;
  M: number;
  L: number;
}
/**
 * What each level picks (technical plan §50.5). A level left out is unmapped: a session rated at it runs on the model it would have run.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterLevels".
 */
export interface ModelRouterLevels {
  XS?: ModelRouterLevelPick;
  S?: ModelRouterLevelPick;
  M?: ModelRouterLevelPick;
  L?: ModelRouterLevelPick;
  XL?: ModelRouterLevelPick;
}
/**
 * One level's pick (technical plan §50.5): a model, active and priced on pi, and its starting effort, the effort range a later per-turn move stays within, and a fallback tried when the model cannot be picked.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterLevelPick".
 */
export interface ModelRouterLevelPick {
  /**
   * "provider/model", a model pi's generated catalogue lists with a price, or a model added in Settings and active.
   */
  model: string;
  /**
   * The effort a routed turn starts at: one the model serves.
   */
  effort: string;
  /**
   * The range's low end: an effort the model serves, not above effort in pi's order.
   */
  effortMin: string;
  /**
   * The range's high end: an effort the model serves, not below effort in pi's order.
   */
  effortMax: string;
  /**
   * "provider/model", another model held to the same checks, tried when the model cannot be picked. Null for none.
   */
  fallback: string | null;
}
/**
 * GET /api/model-router/choices's response body (technical plan §50.2, §50.4): what a new version of the model router's parameters may name at the answering replica's pin. Readable by every role that reads the analytics (authz.ActionViewAnalytics), as GET /api/model-router is. It names no credential: whether a session can pick a model also depends on the credentials it resolves, read when it picks.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterChoices".
 */
export interface ModelRouterChoices {
  /**
   * Every model a level or its fallback may name, by name: the models pi's generated catalogue lists with a price and pi can run, and the models added in Settings and active. POST /api/model-router/parameters judges a version's models by the same check, again, when it is saved: a model may stop being active in between.
   */
  models: ModelRouterChoice[];
  /**
   * The providers the control plane's model port runs, e.g. "anthropic": the rater's model must name one of them.
   */
  raterProviders: string[];
  /**
   * The rater's instruction a first version starts from: the five levels, and what is rated. Offered, never applied: a version holds the instruction it was saved with.
   */
  defaultInstruction: string;
}
/**
 * One model a version of the model router's parameters may name (technical plan §50.2).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterChoice".
 */
export interface ModelRouterChoice {
  /**
   * The name a version gives it, "provider/model".
   */
  model: string;
  /**
   * Its display name: the catalogue's, or the one the administrator who added it gave it, its id when none.
   */
  name: string;
  /**
   * Whether an administrator added it in Settings (GET /api/models/added), rather than pi's generated catalogue listing it.
   */
  addedInSettings: boolean;
  /**
   * The efforts it serves, in pi's order (off, minimal, low, medium, high, xhigh, max): what a level's effort and the ends of its range may be. Empty for a model that serves none: it may be a fallback, never a level's model.
   */
  efforts: string[];
  /**
   * The effort a turn on it runs at when it names none, one of efforts; null when it serves none.
   */
  defaultEffort: string | null;
}
/**
 * PUT /api/model-router/mode's request body (technical plan §50.1; admin only, authz.ActionManageModelRouter, from an interactive session). reason is trimmed and must be 1 to 500 characters: blank is refused 400 "reason is required", longer 400 "reason must be at most 500 characters", one holding a NUL 400. The mode the trigger already has is refused 409. In enforcing, a routed session's turns naming neither model nor effort run on the router's pick (technical plan §50.5). Answers 200 with the ModelRouter; the change and its model_router.mode_changed audit row commit together.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "SetModelRouterModeRequest".
 */
export interface SetModelRouterModeRequest {
  /**
   * The mode to set.
   */
  mode: 'off' | 'shadow' | 'enforcing';
  /**
   * Why: 1 to 500 characters after trimming, kept with the change and written to the audit log.
   */
  reason: string;
}
/**
 * POST /api/model-router/parameters's request body (technical plan §50.2; admin only, authz.ActionManageModelRouter, from an interactive session): saves a version, not active until it is activated. A key the schema does not name is refused 400. A field the catalogue or the checks refuse is 422 naming it (parameters.levels.M.model). Content already saved is refused 409 naming its version: the same content always has the same name. Answers 201 with the ModelRouterVersion; the version and its model_router.parameters_created audit row commit together.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "CreateModelRouterVersionRequest".
 */
export interface CreateModelRouterVersionRequest {
  parameters: ModelRouterParameters;
  /**
   * Optional: what the version is for, 1 to 500 characters after trimming, no NUL. Absent, null or blank for none. Not part of the content its name is derived from.
   */
  note?: string | null;
}
/**
 * PUT /api/model-router/sessions/{sessionID}/label's request body (technical plan §50.6; admin only, authz.ActionManageModelRouter, from an interactive session, never through an agent-held credential): an administrator's calibration label on a session the router rated, the level its work truly was. A key the schema does not name, or a level that is none of XS to XL, is refused 400; a session that does not exist 404; one the router never considered, or whose rater stated no distribution the router can read (not routed, failed, or not a distribution), 409. Answers 200 with the session's SessionRoutingDecision; the label and its model_router.session_labelled audit row (resource session/<id>, the level before and after) commit together. Setting the label the session already has answers 200 and writes nothing. The label changes no decision, no pick and no turn.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "LabelModelRouterSessionRequest".
 */
export interface LabelModelRouterSessionRequest {
  /**
   * The level the session's work truly was.
   */
  level: 'XS' | 'S' | 'M' | 'L' | 'XL';
}
/**
 * GET /api/model-router/readout's response body (technical plan §50.6): what the model router recorded under one version within the readout's window, counted, and, when another version is named, that version replayed over the same sessions. Bounded: never further back than windowDays, and at most the newest 10,000 sessions of the version (truncated says when more were left out). Readable by every role that reads the analytics (authz.ActionViewAnalytics). It carries no content: no prompt, no answer's text, no rater instruction and no session's id, only counts, models, levels and numbers. Query: parameters, a version's id (the active one when absent: 404 when none is active), compare, another version's id, and since, an RFC 3339 instant, read as the window's start when it is further back; a malformed one is refused 400 and a version that does not exist 404.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterReadout".
 */
export interface ModelRouterReadout {
  version: ModelRouterReadoutVersion;
  /**
   * The instant the counts start from: since as asked, or the window's start (windowDays back from the request) when since is absent or further back.
   */
  since: string;
  /**
   * The readout's window, in days (platform.Timeouts.ModelRouterReadoutWindow): no count reaches further back.
   */
  windowDays: number;
  /**
   * Whether the window held more sessions under the version than the readout reads (platform.MaxModelRouterReadoutSessions, 10,000): it then counts the newest of them, and turns and compare are those sessions'.
   */
  truncated: boolean;
  sessions: ModelRouterReadoutSessions;
  ratedByLevel: ModelRouterLevelCounts;
  ratings: ModelRouterReadoutRatings;
  /**
   * The routed sessions' picks, by model, effort and source, the most frequent first.
   */
  picks: ModelRouterReadoutPickCount[];
  turns: ModelRouterReadoutTurns;
  labels: ModelRouterReadoutLabels;
  suggestion: ModelRouterReadoutSuggestion;
  /**
   * The version named by compare, replayed over this version's routed sessions; null when none is named.
   */
  compare: ModelRouterReadoutReplay | null;
  estimatedPickCost: ModelRouterReadoutCost;
}
/**
 * A version the readout reads.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterReadoutVersion".
 */
export interface ModelRouterReadoutVersion {
  id: string;
  /**
   * Its name, the stamp a bench run carries.
   */
  version: string;
}
/**
 * The sessions the router considered under the version.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterReadoutSessions".
 */
export interface ModelRouterReadoutSessions {
  total: number;
  /**
   * Those whose rating is in flight.
   */
  undecided: number;
  /**
   * The decided ones, by reason, in SessionRoutingDecision.reason's order; a reason no session has is left out.
   */
  byReason: ModelRouterReadoutReasonCount[];
}
/**
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterReadoutReasonCount".
 */
export interface ModelRouterReadoutReasonCount {
  /**
   * As SessionRoutingDecision.reason. An open enum.
   */
  reason:
    | 'review'
    | 'child_session'
    | 'explicit_choice'
    | 'runtime_not_routed'
    | 'no_parameters'
    | 'personal_credential'
    | 'rated'
    | 'rating_late'
    | 'rating_failed'
    | 'rating_invalid'
    | 'uncalibrated';
  count: number;
}
/**
 * The sessions a usable rating decided (reason rated), by level.
 */
export interface ModelRouterLevelCounts {
  XS: number;
  S: number;
  M: number;
  L: number;
  XL: number;
}
/**
 * The rating calls of the version's sessions. Their cost is the deployment's, never a session's spend.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterReadoutRatings".
 */
export interface ModelRouterReadoutRatings {
  /**
   * Calls that returned a body.
   */
  answered: number;
  /**
   * Calls that failed.
   */
  failed: number;
  /**
   * Answers that came after the decision's deadline, recorded and never applied; a call that failed after it counts in failed alone.
   */
  answeredLate: number;
  /**
   * The priced calls' total, in USD.
   */
  costUsd: number;
  /**
   * Calls that ended with no price, not in costUsd.
   */
  unpricedCalls: number;
  /**
   * The ended calls' median latency, by nearest rank; null when none ended.
   */
  latencyMedianMs: number | null;
  /**
   * Their 95th-percentile latency, by nearest rank; null when none ended.
   */
  latencyP95Ms: number | null;
}
/**
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterReadoutPickCount".
 */
export interface ModelRouterReadoutPickCount {
  /**
   * "provider/model"; null when the default the turn would have run is the runtime's own choice.
   */
  model: string | null;
  /**
   * null for the runtime's default level.
   */
  effort: string | null;
  /**
   * As SessionRoutingDecision.source. An open enum.
   */
  source: 'level' | 'fallback' | 'default';
  count: number;
}
/**
 * The turns of the version's sessions that recorded the session's pick (TurnRouterRecord.pickModel): how many, and how many ran the pick's model. In shadow, the share whose pick is what they would have run anyway; in enforcing, the share that ran it.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterReadoutTurns".
 */
export interface ModelRouterReadoutTurns {
  withPick: number;
  ranPick: number;
}
/**
 * The version's sessions an administrator labelled.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterReadoutLabels".
 */
export interface ModelRouterReadoutLabels {
  count: number;
  /**
   * The level each labelled session was decided at against its label, a cell no session falls in left out, in level order.
   */
  byLevel: ModelRouterReadoutLabelCell[];
}
/**
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterReadoutLabelCell".
 */
export interface ModelRouterReadoutLabelCell {
  /**
   * The level the session was decided at.
   */
  level: 'XS' | 'S' | 'M' | 'L' | 'XL';
  /**
   * The level it was labelled with.
   */
  label: 'XS' | 'S' | 'M' | 'L' | 'XL';
  count: number;
}
/**
 * Calibration factors suggested from the labelled sessions rated by the version's rater (the same model, instruction and input cap), whichever version they were considered under, since the readout's instant: each level's labelled share over its mean stated probability. A level with no label keeps 1. An administrator saves them as a new version from the active one (POST /api/model-router/parameters, its calibration replaced). Fewer labels are never refused; about 80 is a useful start.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterReadoutSuggestion".
 */
export interface ModelRouterReadoutSuggestion {
  /**
   * The rater the labelled sessions were rated by.
   */
  raterModel: string;
  /**
   * The labelled sessions counted.
   */
  labels: number;
  labelsByLevel: ModelRouterLevelCounts1;
  /**
   * The suggested factors, a calibration a version may save; null when no labelled session was counted.
   */
  factors: ModelRouterCalibration | null;
  /**
   * Whether more sessions were labelled within the window, under any version, than the suggestion reads (platform.MaxModelRouterReadoutLabels, 10,000): it then reads the newest of them.
   */
  truncated: boolean;
}
/**
 * Of them, how many were labelled at each level.
 */
export interface ModelRouterLevelCounts1 {
  XS: number;
  S: number;
  M: number;
  L: number;
  XL: number;
}
/**
 * Another version replayed over the readout version's routed sessions (technical plan §50.6): each decided again from its rating as it was when it was decided (late and failed again, otherwise the distribution its rater stated), with what can be picked now at this binary's pin and the model a turn would run now without the router. As in a session, a model is picked only when a credential that is not a person's own is served for its provider, at any scope, of a kind the runtime takes; the replay reads no session's credentials and no person's own, and does not depend on who asks. Two versions whose raters differ are not comparable, and nothing is replayed.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterReadoutReplay".
 */
export interface ModelRouterReadoutReplay {
  version: ModelRouterReadoutVersion;
  comparable: boolean;
  /**
   * Why the two raters' answers cannot be compared: another rater model, another instruction, or another input cap; null when they can. An open enum.
   */
  notComparable: 'rater_model' | 'instruction' | 'input_cap' | null;
  /**
   * The sessions decided again; 0 when not comparable.
   */
  sessions: number;
  levels: ModelRouterLevelCounts2;
  /**
   * Their picks under it, the most frequent first.
   */
  picks: ModelRouterReadoutPickCount[];
  /**
   * Those decided at another level than they were.
   */
  levelDiffers: number;
  /**
   * Those decided with another model or effort than they were.
   */
  pickDiffers: number;
}
/**
 * Their levels under the replayed version.
 */
export interface ModelRouterLevelCounts2 {
  XS: number;
  S: number;
  M: number;
  L: number;
  XL: number;
}
/**
 * What the picks would have cost at their prices. Not measured until a turn's tokens are recorded on the turn (technical plan §46.4).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterReadoutCost".
 */
export interface ModelRouterReadoutCost {
  /**
   * not_measured: no turn's tokens are recorded to price. An open enum.
   */
  status: 'not_measured';
  /**
   * Null while not measured.
   */
  usd: number | null;
}
/**
 * A count per level.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRouterLevelCounts".
 */
export interface ModelRouterLevelCounts3 {
  XS: number;
  S: number;
  M: number;
  L: number;
  XL: number;
}
/**
 * Technical plan §46.4, §46.5: the facts of one ended turn, as the turn itself records them at dispatch and as its events land: what it was for, what ran it, which skills it was given and activated, its tokens, its cost, its duration and how it ended. It carries no content: every string is an enum, an identifier bound by a pattern (anchored at both ends, identifier characters only, its length bounded), a uuid carrying such a pattern, or a hash, never a prompt, a response, a file, a tool's input or output, a secret or a skill's description, and contractstest walks this definition and refuses any other string, any keyword it does not understand and any $ref it cannot resolve as written. Each property names the OTel attribute it maps to. Exported metrics carry only narvi.runtime.name, gen_ai.request.model, narvi.turn.purpose, narvi.skill.trigger and narvi.turn.end_state as attributes, never a repository, a session, a skill's name or a version (§46.5). It names no consumer (§46.9): whoever reads it, reads it as published here.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "TurnFacts".
 */
export interface TurnFacts {
  /**
   * The turn. OTel attribute: narvi.turn.id.
   */
  turnId: string;
  /**
   * The turn's session. OTel attribute: narvi.session.id.
   */
  sessionId: string;
  /**
   * The session's primary repository (the first of its repositories), as owner/name: the key every table here gives a repository, which has no other identifier. OTel attribute: narvi.repository.full_name.
   */
  repository: string;
  /**
   * §46.4: what the turn was for, derived from the turn's own columns: the first of these that applies, in this order. review_attempt: a whole review attempt of a pull request. workflow_step: the turn of a workflow step's attempt. automation: a turn an automation's run started. plan: a plan-mode turn. answer: a turn asked only for an answer, changing nothing. work: any other turn. A reminder takes the purpose of the turn it reminds (reminder). OTel attribute: narvi.turn.purpose.
   */
  purpose: 'review_attempt' | 'workflow_step' | 'automation' | 'plan' | 'answer' | 'work';
  /**
   * §46.4: true when the turn is a reminder, a follow-up asking for an artifact the turn it follows owed (§36); its purpose is then that turn's. OTel attribute: narvi.turn.reminder.
   */
  reminder: boolean;
  /**
   * The agent runtime the turn was dispatched to, recorded at dispatch. Null when the turn ended without being dispatched, or dispatched before migration 000190, or dispatched by a control plane that predates migration 000190 (during a rolling deploy, or after a rollback that keeps the columns). OTel attribute: narvi.runtime.name.
   */
  runtimeName: string | null;
  /**
   * That runtime's version as pinned at dispatch (§45.3), never a version the sandbox reports. Null when the turn ended without being dispatched, or dispatched before migration 000190, or dispatched by a control plane that predates migration 000190 (during a rolling deploy, or after a rollback that keeps the columns), or no version was pinned for its runtime. OTel attribute: narvi.runtime.version.
   */
  runtimeVersion: string | null;
  /**
   * The model the turn was dispatched with, recorded at dispatch, as a model catalogue id. A request can set a turn's model id as typed, so an id the catalogue does not list is exported as unlisted, never as requested (§46.5). Null when the turn ended without being dispatched, or was dispatched naming none. OTel attribute: gen_ai.request.model.
   */
  modelId: string | null;
  /**
   * The reasoning effort the turn was dispatched with; its values are the model's, not this schema's. Null when none was named. OTel attribute: narvi.turn.effort.
   */
  effort: string | null;
  /**
   * §46.2: the skill set delivered to the turn's session, each skill by its name and tree id, in name order. Empty when none was. OTel attribute: narvi.skills.delivered, one name@treeId string per skill.
   */
  skills: SkillRef[];
  /**
   * §46.2, §46.6: the delivered set's hash, recorded at dispatch. The empty set has a hash of its own, so a turn dispatched with no skill still carries one. Null when the turn ended without being dispatched. OTel attribute: narvi.skills.set_hash.
   */
  skillSetHash: string | null;
  /**
   * §46.4: each read of a delivered skill's SKILL.md through the runtime's read tool, in the order they happened. A skill read any other way is not observed, and is not listed. OTel span event: narvi.skill.activation, one per activation.
   */
  activations: TurnFactsActivation[];
  /**
   * §46.4: the turn's tokens as step_finish reports them (sandbox-ws events, StepFinish.cost.tokens), summed over its recorded steps: input, output and cached, the cache reads; step_finish carries no count of cache writes, and neither does this. The turn's, never split between skills. Null when the turn recorded no step: nothing recorded is not zero. OTel attribute: gen_ai.usage.input_tokens, set to input + cached, since the conventions count cached input in it; each count also maps to its own attribute.
   */
  tokens: {
    /**
     * Input tokens, as step_finish's tokens.input reports them: those not read from a cache, which cached counts. OTel attribute: narvi.usage.uncached_input_tokens.
     */
    input: number;
    /**
     * Output tokens, as step_finish's tokens.output reports them. OTel attribute: gen_ai.usage.output_tokens.
     */
    output: number;
    /**
     * Input tokens read from the provider's cache, as step_finish's tokens.cached reports them. Null when no recorded step reported one. OTel attribute: gen_ai.usage.cache_read.input_tokens.
     */
    cached: number | null;
  } | null;
  /**
   * §46.4: the turn's cost in USD, summed over its steps: the turn's, never split between skills. Null when no step was recorded or no step carried a price, never 0; null tokens tell the two apart. OTel attribute: narvi.turn.cost_usd.
   */
  costUsd: number | null;
  /**
   * §46.4: how many delivered skills the turn activated at least once, the count its tokens and cost are carried with. OTel attribute: narvi.skills.active.
   */
  skillsActive: number;
  /**
   * From the turn's dispatch to its end, in milliseconds. Null when the turn ended without being dispatched. OTel attribute: narvi.turn.duration_ms.
   */
  durationMs: number | null;
  /**
   * The turn's terminal state, one of the turn machine's three. OTel attribute: narvi.turn.end_state.
   */
  endState: 'completed' | 'failed' | 'cancelled';
}
/**
 * §46.2: a skill, identified by its name and the git tree id of its directory at the commit it was read from: a content hash, with no hashing code of its own.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "SkillRef".
 */
export interface SkillRef {
  /**
   * The skill's name: lowercase letters, digits and single inner hyphens, equal to its directory's name (§46.3). The pattern admits at most 64 letters and digits; the 64-character limit itself is the linter's (§46.3), since the keyword set /contracts accepts has no maxLength. OTel attribute: narvi.skill.name.
   */
  name: string;
  /**
   * The git tree id of the skill's directory: 40 lowercase hexadecimal digits, or 64 in a SHA-256 repository. OTel attribute: narvi.skill.tree_id.
   */
  treeId: string;
}
/**
 * §46.4: one activation of a delivered skill in a turn: a read of its SKILL.md through the runtime's read tool, recorded once per tool call however often the wire replays it.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "TurnFactsActivation".
 */
export interface TurnFactsActivation {
  /**
   * The activated skill's name: a skill of the turn's delivered set, taken from the set, never from the path the agent read (§46.4). OTel attribute: narvi.skill.name.
   */
  skill: string;
  /**
   * Its tree id, taken from the delivered set too. OTel attribute: narvi.skill.tree_id.
   */
  treeId: string;
  /**
   * user_invoked when the turn's composer recorded an invocation of the skill, agent_selected otherwise. OTel attribute: narvi.skill.trigger.
   */
  trigger: 'agent_selected' | 'user_invoked';
  /**
   * The activation's place among the turn's activations, 1 for the first. OTel attribute: narvi.skill.activation.ordinal.
   */
  ordinal: number;
  /**
   * §46.2: calls made after this activation to a tool the skill's contract forbids; 0 when it forbids none. OTel attribute: narvi.skill.forbidden_tool_calls.
   */
  forbiddenToolCalls: number;
  /**
   * The cost in USD of the turn's steps after the one holding this activation, to the turn's end: what followed the activation, never the skill's own cost, which only an ablation measures (§46.6). Null when no step after that one was recorded, or none carried a price; never 0. OTel attribute: narvi.skill.cost_from_activation_usd.
   */
  costFromActivationUsd: number | null;
}
/**
 * §46.3: the skill linter's report in JSON, beside its SARIF 2.1.0 form and its report for a person. It is not telemetry: a finding's message, and a suppressed finding's reason, are free text.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "SkillLintReport".
 */
export interface SkillLintReport {
  /**
   * Every finding; empty when every skill passes.
   */
  findings: SkillLintFinding[];
}
/**
 * §46.3: one finding of the skill linter.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "SkillLintFinding".
 */
export interface SkillLintFinding {
  /**
   * The rule that found it: lowercase words joined by hyphens, optionally grouped by `/`.
   */
  ruleId: string;
  /**
   * SARIF 2.1.0's level names.
   */
  severity: 'error' | 'warning' | 'note';
  /**
   * The file, relative to the repository: never absolute, never through `..`, no empty segment.
   */
  path: string;
  /**
   * The 1-based line. Null for a finding about the whole file.
   */
  line: number | null;
  /**
   * What is wrong, for a person.
   */
  message: string;
  /**
   * Present when the repository's configuration disables the finding's rule: the finding keeps its severity and stays in the report, and never fails the run. Absent when the finding is not suppressed.
   */
  suppressed?: {
    /**
     * The written reason the configuration gives for disabling the rule, for a person.
     */
    reason: string;
  };
}
/**
 * §46.2, §46.3: a skill's contract, the file SKILL.contract.json beside its SKILL.md: the outputs the skill must produce, and the tools it requires and forbids once it is activated. A repository writes it and this system reads it, so it is graded client-to-platform (contracts/manifest.json's directionOverrides). Each list is optional, an absent one declaring nothing, and every string is an identifier bound by a pattern, never free text. The skill linter also refuses what these keywords cannot say: an item listed twice in one list, a key set twice, a tool both required and forbidden, and a contract declaring nothing at all. A skill linted under the strict profile must have one. It names no consumer (§46.9).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "SkillContract".
 */
export interface SkillContract {
  /**
   * The outputs the skill must produce, each by its identifier: lowercase letters, digits and . _ -, at most 64 characters.
   */
  outputs?: string[];
  /**
   * The tools each of which must be called after the skill's activation, each by its name as the runtime reports it: letters, digits and . _ : / -, at most 128 characters.
   */
  requires?: string[];
  /**
   * The tools none of which may be called after the skill's activation, named as in requires; a turn counts every call of one (§46.4).
   */
  forbids?: string[];
}
/**
 * §46.6, §46.9: the review bench's report, published in the format it already had: the file `narvi-eval recorded -write-baseline` writes and evals/baselines/ stores, which a later run is compared with case by case. A case not run, run under another stamp, or whose case changed since, is not measured, never "no regression".
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "BenchReport".
 */
export interface BenchReport {
  stamp: BenchStamp;
  /**
   * One result per case, each case id once.
   */
  cases: BenchCaseResult[];
}
/**
 * What produced the result.
 */
export interface BenchStamp {
  /**
   * The combined hash of the rendered review prompts.
   */
  prompts: string;
  /**
   * The model a light review runs.
   */
  lightModel: string;
  /**
   * The effort a light review runs at.
   */
  lightEffort: string;
  /**
   * The model a deep review runs.
   */
  deepModel: string;
  /**
   * The effort a deep review runs at.
   */
  deepEffort: string;
  /**
   * The model a deep review's counter-review runs.
   */
  counterReviewerModel: string;
  /**
   * The agent runtime's name.
   */
  runtimeName: string;
  /**
   * The agent runtime's version.
   */
  runtimeVersion: string;
  /**
   * The hash of the runtime extension's lockfile, none when the runtime loads no extension.
   */
  extensionLockfile: string;
  /**
   * The routing policy's version for a routed run; empty for a run no router chose.
   */
  policyVersion: string;
}
/**
 * §46.6: one case's result.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "BenchCaseResult".
 */
export interface BenchCaseResult {
  /**
   * The case.
   */
  caseId: string;
  /**
   * The version of the case the result is for: a result is compared only with one for the same version.
   */
  caseHash: string;
  /**
   * The depth the case was reviewed at; empty when it was not run.
   */
  depth: '' | 'light' | 'deep';
  /**
   * True for a clean case, which holds no known defect.
   */
  clean: boolean;
  /**
   * What the recorded set held for the case. not_run, stamp_differs, case_changed and depth_changed are not measured; no_verdict, refused and accepted are.
   */
  outcome: 'not_run' | 'stamp_differs' | 'case_changed' | 'depth_changed' | 'no_verdict' | 'refused' | 'accepted';
  /**
   * The number of defects the case holds, measured or not.
   */
  defects: number;
  /**
   * The ids of the defects found, sorted; empty when the case is not measured.
   */
  found: string[];
  /**
   * The ids of the defects missed, sorted; empty when the case is not measured.
   */
  missed: string[];
  /**
   * The findings the reviewer reported; 0 when the case is not measured.
   */
  findings: number;
  /**
   * The findings the matching kept, one per defect found; 0 when the case is not measured.
   */
  matchingFindings: number;
}
/**
 * §46.6: what produced a bench result. A result says something only under the stamp it was recorded with; every field is an opaque string compared for equality, and a seed set, which no reviewer produced, carries "seed" in each.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "BenchStamp".
 */
export interface BenchStamp1 {
  /**
   * The combined hash of the rendered review prompts.
   */
  prompts: string;
  /**
   * The model a light review runs.
   */
  lightModel: string;
  /**
   * The effort a light review runs at.
   */
  lightEffort: string;
  /**
   * The model a deep review runs.
   */
  deepModel: string;
  /**
   * The effort a deep review runs at.
   */
  deepEffort: string;
  /**
   * The model a deep review's counter-review runs.
   */
  counterReviewerModel: string;
  /**
   * The agent runtime's name.
   */
  runtimeName: string;
  /**
   * The agent runtime's version.
   */
  runtimeVersion: string;
  /**
   * The hash of the runtime extension's lockfile, none when the runtime loads no extension.
   */
  extensionLockfile: string;
  /**
   * The routing policy's version for a routed run; empty for a run no router chose.
   */
  policyVersion: string;
}
/**
 * §21.5, §46.6: the live run that produced a review bench's recorded set, the `live` block of its set.json: required when the set's source is live, refused on a seed. Every case of the bench the run ran on is in the set's runs or in notMeasured, never both, each once; a case not measured leaves no run, so the bench's report reads it not_run (BenchCaseResult.outcome).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "BenchLiveRun".
 */
export interface BenchLiveRun {
  /**
   * The workflow run's id.
   */
  runId: number;
  /**
   * The workflow run's attempt.
   */
  runAttempt: number;
  /**
   * The workflow the run id belongs to.
   */
  workflow: 'eval-live';
  /**
   * The commit the run checked out and measured.
   */
  headSha: string;
  /**
   * The spend ceiling the run was given, in US dollars with six decimals: above zero, at most the maximum docs/DECISIONS.md records (25).
   */
  ceilingUSD: string;
  /**
   * What the run's model steps cost up to its stop, the step that stopped it included, in US dollars with six decimals. A priced step's cost is rounded up to the micro-dollar.
   */
  spentUSD: string;
  /**
   * What the steps already in flight when the run stopped cost after the stop, counted apart, in US dollars with six decimals; 0.000000 when the run did not stop on its spend.
   */
  spentAfterStopUSD: string;
  /**
   * Why the run stopped before its last case: ceiling (a step brought the spend to the ceiling or above), unpriced (a step spent tokens with no price, so the ceiling could no longer be proven to hold), run_deadline (the run's own deadline passed); empty when it did not stop. A run that stopped lists a case not measured for that reason, and only a run that stopped for ceiling, unpriced or run_deadline lists a case not measured for it.
   */
  stopped: '' | 'ceiling' | 'unpriced' | 'run_deadline';
  /**
   * Every case the run did not measure, with the reason, sorted by case id.
   */
  notMeasured: {
    /**
     * The case.
     */
    caseId: string;
    /**
     * Why the run did not measure it: ceiling or unpriced (in flight when the run stopped for that reason), not_reached (the run had stopped before it), not_selected (the run's case filter left it out), run_deadline (the run's deadline passed before or while it ran), executor_failed (the executor failed before its first model step, or after it with no verdict posted: a failure of the bench, not of the reviewer), runtime_config (its head holds the runtime's own configuration), credential (an output held a credential, so all of its outputs were dropped).
     */
    reason:
      | 'ceiling'
      | 'unpriced'
      | 'not_reached'
      | 'not_selected'
      | 'run_deadline'
      | 'executor_failed'
      | 'runtime_config'
      | 'credential';
    /**
     * What the run knows beyond the reason, when it knows more: the executor's error, scanned for credentials like every output, one to 500 characters, a longer one cut. Absent when there is nothing to add.
     */
    note?: string;
  }[];
}
/**
 * PUT /api/repos/{owner}/{repo}/request-store (technical plan §52.4): turns the repository's request store on or off. Gated by authz.ActionConfigureRequestStore (admin and maintainer). 409 when turning it on while NARVI_TRACE_KEY is unset. Turning it off deletes, in the same transaction as the write and its request_store.set audit row, the stored requests of every turn that stored under this repository. Answers the repository's settings (RepoSettings).
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "UpdateRequestStoreRequest".
 */
export interface UpdateRequestStoreRequest {
  /**
   * true turns the store on, false off.
   */
  enabled: boolean;
}
/**
 * GET /api/sessions/{sessionID}/steps/{stepID}/request (technical plan §52.4): the exact provider request of one model step, as the step sent it, reconstituted byte for byte from the turn's stored segments and checked against every segment's sha256 and the request's; or the state that says why it is not here. Behind the same gate as GET /api/sessions/{sessionID}: whoever may read the session may read its steps' requests; not audited, as no session read is. 404 when the session has no record of the step.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "StepRequestResponse".
 */
export interface StepRequestResponse {
  /**
   * The step's id, the key its manifest and its cost use.
   */
  stepId: string;
  /**
   * The turn the step was recorded on.
   */
  turnId: string;
  /**
   * stored: body holds the request. not_stored: never stored, reason says why. deleted: stored, then deleted when a repository of the session had its store turned off. expired: past its retention, 14 days after its turn ended. unreadable: stored, but not readable here, reason says why. A pattern, not an enum: a later value is read, never refused.
   */
  state: string;
  /**
   * Why the request is not stored or not readable. not_stored: store_off (a repository of the session had the store off, at the turn's dispatch or since), not_received (the turn stored, but no request came for this step), not_segmented (the step's request was not cut into spans), turn_budget (the turn had stored its 64 MiB), incomplete (a segment never arrived whole). unreadable: no_key (NARVI_TRACE_KEY is unset), key_rotated (sealed under another key), corrupt (a sealed value did not open, or the bytes did not match their digests). Null otherwise.
   */
  reason: string | null;
  /**
   * The request's sha256, the step manifest's payloadSha256; set when stored.
   */
  sha256: string | null;
  /**
   * The request's length in bytes; set when stored.
   */
  bytes: number | null;
  /**
   * The request's bytes, base64 (standard alphabet, padded); set when stored.
   */
  body: string | null;
  /**
   * The request's labelled spans, in order, as byte ranges of body's decoded bytes; the bytes between two spans are the request's frame. Empty unless stored.
   */
  spans: StepRequestSpan[];
  /**
   * When the request is deleted: 14 days after its turn ended. Null while the turn has not ended, and for a request not stored.
   */
  expiresAt: string | null;
}
/**
 * One labelled span of a stored request (technical plan §52.2): the unit kind the extension gave it, its ref, and its byte range [start, end) in the request.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "StepRequestSpan".
 */
export interface StepRequestSpan {
  /**
   * The span's kind, as a step manifest's unit kinds read (runtime_prompt, tool_declarations, turn_prompt, tool_result, assistant, thinking, background, ...). A pattern, not an enum.
   */
  kind: string;
  /**
   * The span's reference: a system section's name, a tool's name, a call id; null when it has none.
   */
  ref: string | null;
  start: number;
  end: number;
}
/**
 * GET /model-relay/usage (technical plan §45.5): what the review attempt of the presented relay token has spent on model calls, and every call it made. Read by the engine's host under any of the attempt's tokens while they are valid; 401 otherwise.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRelayUsage".
 */
export interface ModelRelayUsage {
  /**
   * The most the attempt's calls may cost. A call whose reservation would pass it is refused.
   */
  ceilingUsd: number;
  /**
   * What the attempt is charged: the sum of its calls' costUsd.
   */
  chargedUsd: number;
  /**
   * The first bound that refused a call of the current tokens for good: ceiling (what the calls may cost) or call_limit (how many there may be); null when none did. A pattern, not an enum: a later value is read, never refused.
   */
  refusal: string | null;
  /**
   * Every call of the attempt, oldest first, those made under earlier tokens included.
   */
  calls: ModelRelayCall[];
}
/**
 * One call the relay let through (technical plan §45.5). Neither its request nor its answer is kept.
 *
 * This interface was referenced by `RestDtos`'s JSON-Schema
 * via the `definition` "ModelRelayCall".
 */
export interface ModelRelayCall {
  /**
   * The call's id, which never changes: the key a host may report its cost under once.
   */
  id: string;
  /**
   * The engine pass whose token the call was made under (ReviewRunPass's names).
   */
  pass: string;
  /**
   * Whether the call was made under the attempt's current tokens, the only ones a pass is read from. False for one made before the tokens were issued again, whose cost still counts.
   */
  current: boolean;
  /**
   * The model asked for, provider/model.
   */
  model: string;
  /**
   * The model that answered, as the provider names it; null when it finished no message.
   */
  answeredModel: string | null;
  /**
   * open: reserved, and not ended. answered: the provider finished its message. failed: it ended any other way. A pattern, not an enum.
   */
  state: string;
  /**
   * What the call is charged: its reservation while it is open, then what it cost, which is that same reservation when the cost could not be known.
   */
  costUsd: number;
  /**
   * Input tokens read from no cache and written to none, as the provider counted them; null when it gave no count.
   */
  inputTokens: number | null;
  /**
   * Input tokens read from the provider's cache; null as inputTokens.
   */
  cacheReadTokens: number | null;
  /**
   * Input tokens written to the provider's cache; null as inputTokens.
   */
  cacheWriteTokens: number | null;
  /**
   * Output tokens, thinking included; null as inputTokens.
   */
  outputTokens: number | null;
  startedAt: string;
  /**
   * Null while the call is open.
   */
  endedAt: string | null;
}
