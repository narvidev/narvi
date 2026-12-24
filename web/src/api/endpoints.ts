// Typed endpoint functions over http.ts's generic request<T> -- the
// "typed API client" half of §12.1's data layer. Every request/response
// shape below is imported from contracts/gen/ts/rest-dtos.ts (via the
// "@narvi/contracts" alias); this file adds no field, renames no key, and
// declares no interface of its own for any of them -- see http.ts's own
// top comment for the full "why a thin wrapper, not a bigger generator"
// writeup.
//
// Routes mirrored 1:1 from cmd/control-plane/main.go's own router blocks
// (§6.3). This file described a four-route skeleton -- create a session,
// read it back, mint a WS token, page its events -- and said the rest
// would be added "as each one needs a route". They were: the whole UI is
// built on this file now, across every screen. The description outlived
// what it described by an entire phase, which is why it is worth saying
// plainly that a header comment naming a current SCOPE goes stale by
// default, while one naming a PATTERN does not.
//
// The pattern is the durable part and still holds: every route goes
// through the same request<T> plus a generated type from rest-dtos.ts,
// and nothing here declares an interface of its own.
import type {
  AddedModel,
  AddedModelList,
  AgentConfig,
  AgentRuntimesResponse,
  ApplySuggestionResponse,
  Automation,
  ArtifactsResponse,
  AuditLogEntry,
  AuthCapabilitiesResponse,
  AutonomyFreeze,
  CapabilitiesResponse,
  ChatGPTLinkStatus,
  CloudIdentityBinding,
  ConfirmAddedModelPricesRequest,
  ClusterBinding,
  ConfirmUploadResponse,
  CreateAddedModelRequest,
  CreateAutomationRequest,
  CreateMCPClientRequest,
  CreateModelRouterVersionRequest,
  CreateAutomationResponse,
  CreateCloudIdentityBindingRequest,
  CreateProviderCredentialRequest,
  CreateSandboxSecretRequest,
  CreateSessionRequest,
  CreateTurnRequest,
  CreateTurnResponse,
  CreateWorkflowDefinitionRequest,
  Environment,
  EventsResponse,
  FalsePositivePattern,
  FreezeAutonomyRequest,
  LabelModelRouterSessionRequest,
  LinkMemberIdentityRequest,
  ListAuditLogResponse,
  ListAutomationInvocationsResponse,
  ListAutomationsResponse,
  ListCloudIdentityBindingsResponse,
  ListDecisionInboxResponse,
  ListEnvironmentsResponse,
  ListFalsePositivePatternsResponse,
  ListIntegrationsResponse,
  ListMCPAuthorizationsResponse,
  ListMCPClientsResponse,
  ListMembersResponse,
  ListPlansResponse,
  ListSessionTurnsResponse,
  ListPromptTemplatesResponse,
  ListProviderCredentialsResponse,
  ListSandboxSecretsResponse,
  ListSessionsResponse,
  ListWorkflowBindingsResponse,
  ListWorkflowDefinitionsResponse,
  ListWorkflowRunsResponse,
  MCPClient,
  Member,
  MergePullRequestRequest,
  MergePullRequestResponse,
  MintUploadRequest,
  MintUploadResponse,
  ModelCatalog,
  ModelRouter,
  ModelRouterChoices,
  ModelRouterReadout,
  ModelRouterVersion,
  OpenCodeConfig,
  PlanActionResponse,
  PreviewIntentTemplateRequest,
  PlatformAnalytics,
  PlatformSwitch,
  PlatformSwitches,
  PostReleaseCompositionDecisionResponse,
  PreviewIntentTemplateResponse,
  ProviderCredential,
  PutAgentConfigRequest,
  PutClusterBindingRequest,
  PutOpenCodeConfigRequest,
  PutWorkflowBindingRequest,
  RebutFindingRequest,
  ReleaseManifestReadout,
  RepoDigestScope,
  RepoEntitlement,
  RepoSettings,
  ReviewAnalytics,
  ReviewFinding,
  ReviewReadout,
  RevokeRepoEntitlementRequest,
  RotateCloudIdentitySigningKeyResponse,
  SandboxSecret,
  Session,
  SetAddedModelDefaultRequest,
  SetAutomationModelRequest,
  SetModelRouterModeRequest,
  SessionActivity,
  SessionOutcome,
  SessionRoutingDecision,
  ShadowLedgerSummary,
  StopSessionResponse,
  TurnPlatformSwitchOffRequest,
  UpdateAddedModelRequest,
  UpdateAutoApprovalSettingsRequest,
  UpdateAutoMergeToggleRequest,
  UpdateAutoRetriggerReviewToggleRequest,
  UpdateCloudIdentityBindingRequest,
  UpdateDescriptionAutofixToggleRequest,
  UpdateMemberRoleRequest,
  UpdateProviderCredentialRequest,
  UpdateReviewCostBudgetRequest,
  UpdateReviewDepthConfigRequest,
  UpdateRepoSettingsRequest,
  UpdateSandboxSecretRequest,
  UpdateWorkflowDefinitionRequest,
  UpsertIntentTemplateRequest,
  WorkflowBinding,
  WorkflowDefinition,
  WorkflowRunDetail,
  WorkflowStepDecideRequest,
  WorkflowStepDecideResponse,
  WSTokenResponse,
} from '@narvi/contracts/rest-dtos'

import { request } from './http'

// -- decision inbox / home view (§16.2/§16.3, decisions 32-34). --

/** listDecisionInbox calls GET /api/decision-inbox -- the home view's own read model: every pending decision addressed to the signed-in caller (ready_to_merge/needs_review/awaiting_approval, plus needs_attention: every row for an admin caller, and for any other caller the held automations they created, technical plan §45.3 -- enforced server-side, decisioninbox.Build itself, never a client-side filter), already ranked by decision cost then age (§16.1) -- a caller renders this order as-is, never re-sorts. */
export function listDecisionInbox(signal?: AbortSignal): Promise<ListDecisionInboxResponse> {
  return request<ListDecisionInboxResponse>('/api/decision-inbox', { signal })
}

/**
 * mergePullRequest calls POST /api/decision-inbox/merge (§16.2's own Merge
 * endpoint, mockups.html decision 33: "Auto-approved still means
 * human-merged... re-validates CI, approval state, and RBAC server-side at
 * click time"). Sent unconditionally, regardless of the calling
 * component's own role/eligibility check -- RevalidateForMerge
 * (decisioninbox.go) re-checks CI/approval-state/Authorize against live
 * SCM data at click time; the rendered queue this request's own body was
 * built from is never trusted as authority. A 403/409 the server returns
 * surfaces as a genuine ApiError carrying the server's own message,
 * never a generic failure a caller could misattribute.
 */
export function mergePullRequest(body: MergePullRequestRequest, signal?: AbortSignal): Promise<MergePullRequestResponse> {
  return request<MergePullRequestResponse>('/api/decision-inbox/merge', { method: 'POST', body, signal })
}

// -- the autonomy freeze (technical plan §40.2). --

/** getAutonomyFreeze calls GET /api/autonomy -- whether autonomy is frozen platform-wide, and since when, by whom and why. Readable by every signed-in role (the decision inbox shows every role the same banner). */
export function getAutonomyFreeze(signal?: AbortSignal): Promise<AutonomyFreeze> {
  return request<AutonomyFreeze>('/api/autonomy', { signal })
}

/** postFreezeAutonomy calls POST /api/autonomy/freeze -- no automatic action then starts anywhere until the freeze is lifted; a person's own commands are never held, and a turn already running finishes. Admin-only server-side (authz.ActionManageAutonomyFreeze). The reason is required, 1 to 500 characters after trimming (a 400 ApiError says which bound failed); a 409 ApiError means autonomy is already frozen, and the first freeze is kept. Returns the freeze in force. */
export function postFreezeAutonomy(body: FreezeAutonomyRequest, signal?: AbortSignal): Promise<AutonomyFreeze> {
  return request<AutonomyFreeze>('/api/autonomy/freeze', { method: 'POST', body, signal })
}

/** postUnfreezeAutonomy calls POST /api/autonomy/unfreeze -- lifts the freeze; held actions start within about a minute, except a scheduled automation run held past its ten-minute catch-up window, which waits for its next occurrence; a sentinel fix held from merging, which stays open for a person; and a pull request auto-approved more than seven days ago, which waits for a person's Merge click (technical plan §40.2's three bounds). Admin-only server-side; a 409 ApiError means autonomy is not frozen. Returns autonomy no longer frozen. */
export function postUnfreezeAutonomy(signal?: AbortSignal): Promise<AutonomyFreeze> {
  return request<AutonomyFreeze>('/api/autonomy/unfreeze', { method: 'POST', signal })
}

// -- the platform switches (technical plan §40.2's amendment). --

/** getPlatformSwitches calls GET /api/platform-switches -- every platform switch, in display order: its environment value on the replica that answered, its runtime off (when, by whom, why) and whether it is on. Readable by every signed-in role. */
export function getPlatformSwitches(signal?: AbortSignal): Promise<PlatformSwitches> {
  return request<PlatformSwitches>('/api/platform-switches', { signal })
}

/** postTurnPlatformSwitchOff calls POST /api/platform-switches/{switch}/off -- the surface stops at once, as when the environment has it off, until an administrator clears it. Admin-only server-side (authz.ActionManagePlatformSwitches), from an interactive session. The reason is required, 1 to 500 characters after trimming (a 400 ApiError says which bound failed); a 409 ApiError means the switch is already off, and the first off is kept. Returns every switch. */
export function postTurnPlatformSwitchOff(name: PlatformSwitch['name'], body: TurnPlatformSwitchOffRequest, signal?: AbortSignal): Promise<PlatformSwitches> {
  return request<PlatformSwitches>(`/api/platform-switches/${encodeURIComponent(name)}/off`, { method: 'POST', body, signal })
}

/** postClearPlatformSwitch calls POST /api/platform-switches/{switch}/clear -- lifts the runtime off, returning the switch to its environment value and never beyond: a switch the environment has off stays off. Admin-only server-side; a 409 ApiError means the switch is not off. Returns every switch. */
export function postClearPlatformSwitch(name: PlatformSwitch['name'], signal?: AbortSignal): Promise<PlatformSwitches> {
  return request<PlatformSwitches>(`/api/platform-switches/${encodeURIComponent(name)}/clear`, { method: 'POST', signal })
}

export function createSession(body: CreateSessionRequest, signal?: AbortSignal): Promise<Session> {
  return request<Session>('/api/sessions', { method: 'POST', body, signal })
}

export function getSession(sessionId: string, signal?: AbortSignal): Promise<Session> {
  return request<Session>(`/api/sessions/${encodeURIComponent(sessionId)}`, { signal })
}

/** getSessionActivity calls GET /api/sessions/:id/status (technical plan §43.20) -- what the session's work is doing now, derived by the server in one snapshot, including the workflow escalation still open (`escalation`), which the run view features by. Same gate as getSession. */
export function getSessionActivity(sessionId: string, signal?: AbortSignal): Promise<SessionActivity> {
  return request<SessionActivity>(`/api/sessions/${encodeURIComponent(sessionId)}/status`, { signal })
}

/** getSessionResult calls GET /api/sessions/:id/result (technical plan §43.20) -- what the session has produced: its last run, the pull requests it opened, each one's review with its freshness, and the pull request it reviews (`reviewedPullRequest`, null when it reviews none). Same gate as getSession. */
export function getSessionResult(sessionId: string, signal?: AbortSignal): Promise<SessionOutcome> {
  return request<SessionOutcome>(`/api/sessions/${encodeURIComponent(sessionId)}/result`, { signal })
}

/** stopSession calls POST /api/sessions/:id/stop (technical plan §3.3) -- stops the session and every session it started, answering 202 with the sessions it reached. Who may stop is §13.3's (authz.ActionStopSession): a 403 ApiError carries the server's refusal. */
export function stopSession(sessionId: string, signal?: AbortSignal): Promise<StopSessionResponse> {
  return request<StopSessionResponse>(`/api/sessions/${encodeURIComponent(sessionId)}/stop`, { method: 'POST', signal })
}

// -- §12.2 item 1: the session workspace sidebar's own list. --

/**
 * listSessions calls GET /api/sessions?filter=mine|all -- the sidebar's
 * own data source (status chips, My sessions/All filter). filter mirrors
 * the REST route's own two accepted values exactly (listsessions.go);
 * this wrapper does not default it itself, so the query key a caller
 * builds always names the actual filter in effect.
 */
export function listSessions(filter: 'mine' | 'all', signal?: AbortSignal): Promise<ListSessionsResponse> {
  return request<ListSessionsResponse>(`/api/sessions?filter=${filter}`, { signal })
}

export function listSessionEvents(sessionId: string, options: { cursor?: string; limit?: number } = {}, signal?: AbortSignal): Promise<EventsResponse> {
  const params = new URLSearchParams()
  if (options.cursor !== undefined) params.set('cursor', options.cursor)
  if (options.limit !== undefined) params.set('limit', String(options.limit))
  const query = params.size > 0 ? `?${params.toString()}` : ''
  return request<EventsResponse>(`/api/sessions/${encodeURIComponent(sessionId)}/events${query}`, { signal })
}

export function mintWsToken(sessionId: string, signal?: AbortSignal): Promise<WSTokenResponse> {
  return request<WSTokenResponse>(`/api/sessions/${encodeURIComponent(sessionId)}/ws-token`, { method: 'POST', signal })
}

export function createTurn(sessionId: string, body: CreateTurnRequest, signal?: AbortSignal): Promise<CreateTurnResponse> {
  return request<CreateTurnResponse>(`/api/sessions/${encodeURIComponent(sessionId)}/turns`, { method: 'POST', body, signal })
}

// -- §12.2 item 7, §13.1: the sign-in view's own two endpoints. --

/**
 * getMe calls GET /api/me -- the authenticated caller's own role +
 * currently-linked identities (internal/adapters/inbound/httpapi/me.go),
 * reusing the SAME generated Member shape GET /api/members returns for
 * each row. Resolves to a 401 ApiError (via http.ts's own request<T>)
 * when no valid session cookie is present -- callers distinguish "not
 * signed in" from a genuine failure by checking `error instanceof
 * ApiError && error.status === 401`, never by string-matching the
 * message.
 */
export function getMe(signal?: AbortSignal): Promise<Member> {
  return request<Member>('/api/me', { signal })
}

/**
 * logout calls POST /auth/logout (internal/adapters/inbound/auth/
 * logout.go) -- revokes the real user_sessions row server-side and clears
 * the narvi_auth_session cookie in the response. Idempotent (see that
 * handler's own doc comment); the 204 it returns carries no body, so
 * http.ts's own request<T> resolves this to undefined -- there is nothing
 * for a caller to do with the result beyond knowing the call completed.
 */
export function logout(signal?: AbortSignal): Promise<undefined> {
  return request<undefined>('/auth/logout', { method: 'POST', signal })
}

/**
 * getAuthCapabilities calls GET /auth/capabilities (§41.3) -- the ONE
 * public, UNAUTHENTICATED signal the sign-in view needs before a visitor
 * is signed in at all: whether this deployment has a generic OIDC SSO
 * provider configured, so its SSO button can link to /auth/oidc/login
 * instead of staying permanently disabled. Deliberately NOT GET
 * /api/capabilities (getCapabilities, below) -- that is a different,
 * auth-gated read model (licensed-module capabilities) a signed-out
 * visitor cannot call at all.
 */
export function getAuthCapabilities(signal?: AbortSignal): Promise<AuthCapabilitiesResponse> {
  return request<AuthCapabilitiesResponse>('/auth/capabilities', { signal })
}

// -- §12.2 item 1 / §28: the composer's model/effort selector,
// file attachment, and the rail's own artifacts panel. --

/** listArtifacts calls GET /api/sessions/:id/artifacts (§6.3) -- the rail's own Artifacts panel data source, invalidated automatically on every 'artifact' WS event (ws/invalidation.ts's own existing EVENT_TYPE_INVALIDATION entry, wired before this Step ever needed it). */
export function listArtifacts(sessionId: string, signal?: AbortSignal): Promise<ArtifactsResponse> {
  return request<ArtifactsResponse>(`/api/sessions/${encodeURIComponent(sessionId)}/artifacts`, { signal })
}

/** getModelCatalog calls GET /api/models (§8.8) -- the composer's own model/effort selector data source. Available to every authenticated role including viewer (modelcatalog.go's own doc comment). */
export function getModelCatalog(signal?: AbortSignal): Promise<ModelCatalog> {
  return request<ModelCatalog>('/api/models', { signal })
}

// -- models added in Settings (technical plan §45.3). --

/** listAddedModels calls GET /api/models/added -- every model an administrator added beside pi's generated catalogue, retired ones included, each with its status at the answering replica's pin. Readable by every signed-in role (authz.ActionViewAnalytics, as GET /api/models): prices are not secret. */
export function listAddedModels(signal?: AbortSignal): Promise<AddedModelList> {
  return request<AddedModelList>('/api/models/added', { signal })
}

/** createAddedModel calls POST /api/models/added -- admin only server-side (authz.ActionManageAddedModels); 422 naming the field a draft breaks, 409 for an id the generated catalogue lists or one already added. */
export function createAddedModel(body: CreateAddedModelRequest, signal?: AbortSignal): Promise<AddedModel> {
  return request<AddedModel>('/api/models/added', { method: 'POST', body, signal })
}

function addedModelPath(addedModelId: string, action?: string): string {
  const base = `/api/models/added/${encodeURIComponent(addedModelId)}`
  return action === undefined ? base : `${base}/${action}`
}

/** updateAddedModel calls PUT /api/models/added/:id -- a new revision, probed again before it serves; 409 when the revision read is stale. Admin only server-side. */
export function updateAddedModel(addedModelId: string, body: UpdateAddedModelRequest, signal?: AbortSignal): Promise<AddedModel> {
  return request<AddedModel>(addedModelPath(addedModelId), { method: 'PUT', body, signal })
}

/** confirmAddedModelPrices calls POST /api/models/added/:id/confirm-prices -- a second administrator confirms the prices outside the band of the revision they read; 403 for the administrator who set them. */
export function confirmAddedModelPrices(addedModelId: string, body: ConfirmAddedModelPricesRequest, signal?: AbortSignal): Promise<AddedModel> {
  return request<AddedModel>(addedModelPath(addedModelId, 'confirm-prices'), { method: 'POST', body, signal })
}

/** setAddedModelDefault calls POST /api/models/added/:id/default -- picks the default effort as a new revision (after the probe removed the default). Admin only server-side. */
export function setAddedModelDefault(addedModelId: string, body: SetAddedModelDefaultRequest, signal?: AbortSignal): Promise<AddedModel> {
  return request<AddedModel>(addedModelPath(addedModelId, 'default'), { method: 'POST', body, signal })
}

/** probeAddedModel calls POST /api/models/added/:id/probe -- "Probe again": queues a probe at the row's revision and this replica's pin (202), none when one is already open there. Admin only server-side. */
export function probeAddedModel(addedModelId: string, signal?: AbortSignal): Promise<AddedModel> {
  return request<AddedModel>(addedModelPath(addedModelId, 'probe'), { method: 'POST', signal })
}

/** retireAddedModel calls POST /api/models/added/:id/retire -- the row is kept, since turns keep naming it, and never serves. Admin only server-side. */
export function retireAddedModel(addedModelId: string, signal?: AbortSignal): Promise<AddedModel> {
  return request<AddedModel>(addedModelPath(addedModelId, 'retire'), { method: 'POST', signal })
}

/** restoreAddedModel calls POST /api/models/added/:id/restore -- a new revision, probed before it serves. Admin only server-side. */
export function restoreAddedModel(addedModelId: string, signal?: AbortSignal): Promise<AddedModel> {
  return request<AddedModel>(addedModelPath(addedModelId, 'restore'), { method: 'POST', signal })
}

/** getModelRouter calls GET /api/model-router (technical plan §50.7) -- the model router's trigger and every version of its parameters. Readable by every signed-in role (authz.ActionViewAnalytics): the Session view's chip reads a version's limits from it. */
export function getModelRouter(signal?: AbortSignal): Promise<ModelRouter> {
  return request<ModelRouter>('/api/model-router', { signal })
}

/** getModelRouterChoices calls GET /api/model-router/choices (technical plan §50.2) -- what a version of the parameters may name now: every model with the efforts it serves, the providers the rater may run on, and the instruction a first version starts from. Readable by every signed-in role (authz.ActionViewAnalytics). */
export function getModelRouterChoices(signal?: AbortSignal): Promise<ModelRouterChoices> {
  return request<ModelRouterChoices>('/api/model-router/choices', { signal })
}

/** setModelRouterMode calls PUT /api/model-router/mode (technical plan §50.1) -- the deployment's trigger, with a required reason; answers the router. Admin only server-side (authz.ActionManageModelRouter); 409 for the mode it already has. It applies with no restart. */
export function setModelRouterMode(body: SetModelRouterModeRequest, signal?: AbortSignal): Promise<ModelRouter> {
  return request<ModelRouter>('/api/model-router/mode', { method: 'PUT', body, signal })
}

/** createModelRouterVersion calls POST /api/model-router/parameters (technical plan §50.2) -- saves a version, never active until it is activated. Admin only server-side; 422 naming the first field it refuses, 409 naming the version that already holds the same content. */
export function createModelRouterVersion(body: CreateModelRouterVersionRequest, signal?: AbortSignal): Promise<ModelRouterVersion> {
  return request<ModelRouterVersion>('/api/model-router/parameters', { method: 'POST', body, signal })
}

/** activateModelRouterVersion calls POST /api/model-router/parameters/:id/activate (technical plan §50.2) -- makes a saved version the one sessions are decided under; answers the router. Admin only server-side; 422 when a model it names can no longer be picked, 409 when it is already the active one. */
export function activateModelRouterVersion(versionId: string, signal?: AbortSignal): Promise<ModelRouter> {
  return request<ModelRouter>(`/api/model-router/parameters/${encodeURIComponent(versionId)}/activate`, { method: 'POST', signal })
}

/** getModelRouterReadout calls GET /api/model-router/readout (technical plan §50.6) -- what the router recorded under one version (the active one when none is named) since an instant, or over the whole window, and another version replayed over the same sessions when compare names one. Counts only, no content. Readable by every signed-in role; 404 when none is named and none is active. */
export function getModelRouterReadout(query: { parameters?: string; compare?: string; since?: string }, signal?: AbortSignal): Promise<ModelRouterReadout> {
  const params = new URLSearchParams(Object.entries(query).filter((e): e is [string, string] => e[1] !== undefined))
  const search = params.toString()
  return request<ModelRouterReadout>(`/api/model-router/readout${search === '' ? '' : `?${search}`}`, { signal })
}

/** labelModelRouterSession calls PUT /api/model-router/sessions/:id/label (technical plan §50.6) -- an administrator's say on how hard a rated session's work truly was; answers the session's routing decision with its label. Admin only server-side (authz.ActionManageModelRouter); 409 for a session whose rater stated nothing to label. It changes no turn. */
export function labelModelRouterSession(sessionId: string, body: LabelModelRouterSessionRequest, signal?: AbortSignal): Promise<SessionRoutingDecision> {
  return request<SessionRoutingDecision>(`/api/model-router/sessions/${encodeURIComponent(sessionId)}/label`, { method: 'PUT', body, signal })
}

/** mintUpload calls POST /api/sessions/:id/uploads (§28.4/§28.5) -- the browser-facing mint variant (attachments.ts's own runUpload calls this as step 1 of mint -> PUT -> confirm). */
export function mintUpload(sessionId: string, body: MintUploadRequest, signal?: AbortSignal): Promise<MintUploadResponse> {
  return request<MintUploadResponse>(`/api/sessions/${encodeURIComponent(sessionId)}/uploads`, { method: 'POST', body, signal })
}

/** confirmUpload calls POST /api/sessions/:id/uploads/:uploadId/complete (§28.4/§28.6) -- attachments.ts's own runUpload calls this as step 3, after the direct-to-storage PUT. */
export function confirmUpload(sessionId: string, uploadId: string, signal?: AbortSignal): Promise<ConfirmUploadResponse> {
  return request<ConfirmUploadResponse>(`/api/sessions/${encodeURIComponent(sessionId)}/uploads/${encodeURIComponent(uploadId)}/complete`, { method: 'POST', signal })
}

// -- code review + release review (§26.1/§12.2 item 2, §15.2/§15.3/§12.2 item 9). --

/** getReviewReadout calls GET /api/sessions/:id/review -- the code-review view's own merge-readout data source (digest, findings, history, epistemic heads-up). */
export function getReviewReadout(sessionId: string, signal?: AbortSignal): Promise<ReviewReadout> {
  return request<ReviewReadout>(`/api/sessions/${encodeURIComponent(sessionId)}/review`, { signal })
}

/** getReleaseManifestReadout calls GET /api/sessions/:id/release-manifest -- the dedicated release-review screen's own data source. */
export function getReleaseManifestReadout(sessionId: string, signal?: AbortSignal): Promise<ReleaseManifestReadout> {
  return request<ReleaseManifestReadout>(`/api/sessions/${encodeURIComponent(sessionId)}/release-manifest`, { signal })
}

/** blockReleaseComposition calls POST /api/sessions/:id/release-manifest/block (§12.2 item 9) -- admin/maintainer only server-side (authz.ActionEditReviewVerdict). */
export function blockReleaseComposition(sessionId: string, signal?: AbortSignal): Promise<PostReleaseCompositionDecisionResponse> {
  return request<PostReleaseCompositionDecisionResponse>(`/api/sessions/${encodeURIComponent(sessionId)}/release-manifest/block`, { method: 'POST', signal })
}

/** acknowledgeReleaseComposition calls POST /api/sessions/:id/release-manifest/acknowledge (§12.2 item 9) -- admin only server-side (authz.ActionAcknowledgeReleaseComposition), an explicit override of an already-computed composition finding. */
export function acknowledgeReleaseComposition(sessionId: string, signal?: AbortSignal): Promise<PostReleaseCompositionDecisionResponse> {
  return request<PostReleaseCompositionDecisionResponse>(`/api/sessions/${encodeURIComponent(sessionId)}/release-manifest/acknowledge`, { method: 'POST', signal })
}

/** unblockReleaseComposition calls POST /api/sessions/:id/release-manifest/unblock (§12.2 item 9, confirmed-major "unblock path" fix) -- admin only server-side (authz.ActionUnblockReleaseComposition), reopening an already-blocked release back to "pending" so the SAME admin-only Acknowledge & ship action above remains reachable afterward. */
export function unblockReleaseComposition(sessionId: string, signal?: AbortSignal): Promise<PostReleaseCompositionDecisionResponse> {
  return request<PostReleaseCompositionDecisionResponse>(`/api/sessions/${encodeURIComponent(sessionId)}/release-manifest/unblock`, { method: 'POST', signal })
}

/** retriggerReview calls POST /api/sessions/:id/review/retrigger (§12.2 item 2's "re-run action") -- admin/maintainer only server-side (authz.ActionRetriggerReview); the button itself is rendered role-aware but the server is the real gate. */
export function retriggerReview(sessionId: string, signal?: AbortSignal): Promise<CreateTurnResponse> {
  return request<CreateTurnResponse>(`/api/sessions/${encodeURIComponent(sessionId)}/review/retrigger`, { method: 'POST', signal })
}

/** rebutReviewFinding calls POST /api/sessions/:id/review/findings/:identityHash/rebut (§22.1) -- maintainer+ only server-side. */
export function rebutReviewFinding(sessionId: string, identityHash: string, body: RebutFindingRequest, signal?: AbortSignal): Promise<ReviewFinding> {
  return request<ReviewFinding>(`/api/sessions/${encodeURIComponent(sessionId)}/review/findings/${encodeURIComponent(identityHash)}/rebut`, { method: 'POST', body, signal })
}

/** applySuggestion calls POST /api/sessions/:id/review/findings/:identityHash/apply-suggestion (§12.2 item 2) -- maintainer+ only server-side. */
export function applySuggestion(sessionId: string, identityHash: string, signal?: AbortSignal): Promise<ApplySuggestionResponse> {
  return request<ApplySuggestionResponse>(`/api/sessions/${encodeURIComponent(sessionId)}/review/findings/${encodeURIComponent(identityHash)}/apply-suggestion`, { method: 'POST', signal })
}

/** listFalsePositivePatterns calls GET /api/repos/:owner/:repo/false-positive-patterns (§22.4) -- the per-repo audit view, maintainer+ only server-side (authz.ActionManageFalsePositivePatterns). */
export function listFalsePositivePatterns(owner: string, repo: string, signal?: AbortSignal): Promise<ListFalsePositivePatternsResponse> {
  return request<ListFalsePositivePatternsResponse>(`/api/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/false-positive-patterns`, { signal })
}

/** retireFalsePositivePattern calls POST /api/repos/:owner/:repo/false-positive-patterns/:patternId/retire (§22.4) -- maintainer+ only server-side. */
export function retireFalsePositivePattern(owner: string, repo: string, patternId: string, signal?: AbortSignal): Promise<FalsePositivePattern> {
  return request<FalsePositivePattern>(`/api/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/false-positive-patterns/${encodeURIComponent(patternId)}/retire`, { method: 'POST', signal })
}

/**
 * listSessionTurns calls GET /api/sessions/:id/turns (technical plan
 * §45.3): every turn of the session, oldest first, each with the model,
 * effort and runtime it was dispatched with -- a null runtime is "not
 * recorded", never reconstructed. Bounded server-side (platform.MaxTurnsListed);
 * past the bound the newest turns, with truncated set.
 */
export function listSessionTurns(sessionId: string, signal?: AbortSignal): Promise<ListSessionTurnsResponse> {
  return request<ListSessionTurnsResponse>(`/api/sessions/${encodeURIComponent(sessionId)}/turns`, { signal })
}

// -- plan mode (§8.1/§12.2 item 3). --

/** listPlans calls GET /api/sessions/:id/plans -- every plan VERSION for the session, ordered by version, each carrying its own best-effort-extracted content (restdtos.Plan.content's own doc comment). */
export function listPlans(sessionId: string, signal?: AbortSignal): Promise<ListPlansResponse> {
  return request<ListPlansResponse>(`/api/sessions/${encodeURIComponent(sessionId)}/plans`, { signal })
}

/**
 * approvePlan calls POST /api/sessions/:id/plans/:planId/approve
 * (§12.2 item 3's "Approve & build"). Own/joined-aware server-side
 * (authz.ActionApprovePlan, planauthz.go) -- this call is sent regardless
 * of what the client-side affordance decided to render; a caller not
 * actually authorized gets a real 403 back, never a client-side-only
 * refusal (see PlanModeView.tsx's own top doc comment).
 */
export function approvePlan(sessionId: string, planId: string, signal?: AbortSignal): Promise<PlanActionResponse> {
  return request<PlanActionResponse>(`/api/sessions/${encodeURIComponent(sessionId)}/plans/${encodeURIComponent(planId)}/approve`, { method: 'POST', signal })
}

/** rejectPlan calls POST /api/sessions/:id/plans/:planId/reject (§12.2 item 3's "Reject") -- same server-side authorization as approvePlan above. */
export function rejectPlan(sessionId: string, planId: string, signal?: AbortSignal): Promise<PlanActionResponse> {
  return request<PlanActionResponse>(`/api/sessions/${encodeURIComponent(sessionId)}/plans/${encodeURIComponent(planId)}/reject`, { method: 'POST', signal })
}

// -- automations (§8.4/§12.2 item 4). --

/** listAutomations calls GET /api/automations, optionally filtered by creator/status (§8.4's own "creator/status filters" -- mockups.html's "My automations ▾ / All statuses ▾" toolbar). No extra RBAC beyond signed-in (automations.go's own doc comment). */
export function listAutomations(filter: { createdBy?: 'me' | string; status?: 'active' | 'paused' } = {}, signal?: AbortSignal): Promise<ListAutomationsResponse> {
  const params = new URLSearchParams()
  if (filter.createdBy !== undefined) params.set('createdBy', filter.createdBy)
  if (filter.status !== undefined) params.set('status', filter.status)
  const query = params.size > 0 ? `?${params.toString()}` : ''
  return request<ListAutomationsResponse>(`/api/automations${query}`, { signal })
}

/** createAutomation calls POST /api/automations -- admin/maintainer only server-side (authz.ActionManageAutomations); the button itself is rendered role-aware but the server is the real gate. */
export function createAutomation(body: CreateAutomationRequest, signal?: AbortSignal): Promise<CreateAutomationResponse> {
  return request<CreateAutomationResponse>('/api/automations', { method: 'POST', body, signal })
}

/** getAutomation calls GET /api/automations/:id. */
export function getAutomation(automationId: string, signal?: AbortSignal): Promise<Automation> {
  return request<Automation>(`/api/automations/${encodeURIComponent(automationId)}`, { signal })
}

/** listAutomationInvocations calls GET /api/automations/:id/invocations (the automations UI's own "runs table" addition) -- this automation's own most recent invocations, newest first, each with its own nested runs (automationinvocations.go's own doc comment). */
export function listAutomationInvocations(automationId: string, signal?: AbortSignal): Promise<ListAutomationInvocationsResponse> {
  return request<ListAutomationInvocationsResponse>(`/api/automations/${encodeURIComponent(automationId)}/invocations`, { signal })
}

/** pauseAutomation calls POST /api/automations/:id/pause -- admin/maintainer only server-side (authz.ActionManageAutomations). */
export function pauseAutomation(automationId: string, signal?: AbortSignal): Promise<Automation> {
  return request<Automation>(`/api/automations/${encodeURIComponent(automationId)}/pause`, { method: 'POST', signal })
}

/** resumeAutomation calls POST /api/automations/:id/resume -- same server-side gate as pauseAutomation above; this is the mockup's own "auto-paused chip + Resume" action. */
export function resumeAutomation(automationId: string, signal?: AbortSignal): Promise<Automation> {
  return request<Automation>(`/api/automations/${encodeURIComponent(automationId)}/resume`, { method: 'POST', signal })
}

/** setAutomationModel calls PUT /api/automations/:id/model (technical plan §45.3) -- the model every run names on its first turn, null for the runtime's default, from the next launch; 422 naming why when the automation's runtime cannot run it (a model added in Settings that is not active included). Gated like every automation write (authz.ActionManageAutomations). */
export function setAutomationModel(automationId: string, body: SetAutomationModelRequest, signal?: AbortSignal): Promise<Automation> {
  return request<Automation>(`/api/automations/${encodeURIComponent(automationId)}/model`, { method: 'PUT', body, signal })
}

/** getAgentRuntimes calls GET /api/agent-runtimes (technical plan §45.3) -- the deployment's default runtime, and the runtimes this caller may name when creating an automation: every offered runtime for an admin, the default alone for anyone else. Readable by every signed-in role. The new-automation form's runtime select reads it. */
export function getAgentRuntimes(signal?: AbortSignal): Promise<AgentRuntimesResponse> {
  return request<AgentRuntimesResponse>('/api/agent-runtimes', { signal })
}

// -- members & access, audit log (§13.2/§13.3, §12.2 item 5). --

/** listMembers calls GET /api/members -- every user with role/disabled and their own currently-linked identities, plus every system-wide still-pending link prompt. Admin-only server-side (authz.ActionManageMembers). */
export function listMembers(signal?: AbortSignal): Promise<ListMembersResponse> {
  return request<ListMembersResponse>('/api/members', { signal })
}

/** updateMemberRole calls PATCH /api/members/:userId/role -- admin-only server-side. */
export function updateMemberRole(userId: string, body: UpdateMemberRoleRequest, signal?: AbortSignal): Promise<Member> {
  return request<Member>(`/api/members/${encodeURIComponent(userId)}/role`, { method: 'PATCH', body, signal })
}

/** linkMemberIdentity calls POST /api/members/:userId/identities -- admin manual link, admin-only server-side. */
export function linkMemberIdentity(userId: string, body: LinkMemberIdentityRequest, signal?: AbortSignal): Promise<Member> {
  return request<Member>(`/api/members/${encodeURIComponent(userId)}/identities`, { method: 'POST', body, signal })
}

/** unlinkMemberIdentity calls DELETE /api/members/:userId/identities/:identityId -- admin-only server-side. */
export function unlinkMemberIdentity(userId: string, identityId: string, signal?: AbortSignal): Promise<Member> {
  return request<Member>(`/api/members/${encodeURIComponent(userId)}/identities/${encodeURIComponent(identityId)}`, { method: 'DELETE', signal })
}

/**
 * listAuditLog calls GET /api/audit-log -- ONE PAGE of audit_log rows,
 * newest first, never the whole log (members.go's own ListAuditLog:
 * defaultAuditLogPageSize 50, maxAuditLogPageSize 200, plus ?offset=).
 *
 * The page size is passed explicitly rather than defaulted so the caller
 * cannot mistake the response for the complete table: this comment used to
 * say "every audit_log row", and the members screen was built on that
 * reading -- filtering a 50-row page client-side and then rendering "No
 * entries." as though it were a statement about a member's entire history.
 * On an audit surface that is the worst possible thing to get wrong, so the
 * shape of this signature now makes the paging impossible to overlook.
 */
export function listAuditLog(params: { limit: number; offset: number }, signal?: AbortSignal): Promise<ListAuditLogResponse> {
  const query = new URLSearchParams({ limit: String(params.limit), offset: String(params.offset) })
  return request<ListAuditLogResponse>(`/api/audit-log?${query.toString()}`, { signal })
}

// -- integrations & ChatGPT-account (Codex) linking (§12.5, §29.3/§29.9,
// §12.2 item 5). --

/** getIntegrations calls GET /api/integrations -- one row per ingress surface (Slack/Linear/GitHub, §12.5's own "integrations read model & routes" amendment). Admin-only server-side (authz.ActionManageIntegrations). A DERIVED read: configured plus last-inbound/last-outbound evidence, never a stored connection row and never the secrets themselves in any form -- see restdtos.Integration's own doc comment for why configured/lastOutboundStatus are facts with timestamps, never a health verdict. */
export function getIntegrations(signal?: AbortSignal): Promise<ListIntegrationsResponse> {
  return request<ListIntegrationsResponse>('/api/integrations', { signal })
}

// -- extension & licensing boundaries (technical plan §34, docs/design/boundaries-design.md section 4). --

/** getCapabilities calls GET /api/capabilities -- one row per internal/domain/license.All entry (organization_governance, compliance, knowledge_retrieval), in that package's own fixed order. Readable by every role including viewer (authz.ActionViewCapabilities). A DERIVED read model: whether Narvi Gatekeeper's own module is composed into this binary, and each capability's installed/licensed/valid-now state -- never the licence key, a fingerprint of it, or the grant's own subject. Drives ext/useCapabilities.ts and, through it, the runtime slot registry (ext/slots.tsx) and GatekeeperAffordance. */
export function getCapabilities(signal?: AbortSignal): Promise<CapabilitiesResponse> {
  return request<CapabilitiesResponse>('/api/capabilities', { signal })
}

/** startChatGPTLink calls POST /api/me/chatgpt-link (§29.3 step 1: "Connect ChatGPT account") -- begins (or reuses a still-live) device-flow attempt for the authenticated caller. Self-service, own-user only server-side (authz.ActionLinkChatGPTAccount, member+ -- viewers excluded). */
export function startChatGPTLink(signal?: AbortSignal): Promise<ChatGPTLinkStatus> {
  return request<ChatGPTLinkStatus>('/api/me/chatgpt-link', { method: 'POST', signal })
}

/** getChatGPTLinkStatus calls GET /api/me/chatgpt-link (§29.3 step 2) -- the Settings page's own poll loop. There is no background worker driving this flow: the human sitting on the page IS the polling loop, so every call this client makes performs AT MOST one throttled upstream attempt server-side (chatgpt_link_attempts.last_polled_at) -- polling faster than the server's own throttle simply no-ops rather than double-spending attempts. */
export function getChatGPTLinkStatus(signal?: AbortSignal): Promise<ChatGPTLinkStatus> {
  return request<ChatGPTLinkStatus>('/api/me/chatgpt-link', { signal })
}

/** unlinkChatGPTAccount calls DELETE /api/me/chatgpt-link (§29.3: "unlink deletes it") -- idempotent, 204 whether or not an account was actually linked. */
export function unlinkChatGPTAccount(signal?: AbortSignal): Promise<undefined> {
  return request<undefined>('/api/me/chatgpt-link', { method: 'DELETE', signal })
}

// -- connected MCP apps (technical plan §43.15/§43.18) --

/** listMyMCPAuthorizations calls GET /api/me/mcp-authorizations -- the caller's own connected MCP clients (every role, authz.ActionViewOwnProfile). No field is a secret: tokens exist server-side only as hashes. */
export function listMyMCPAuthorizations(signal?: AbortSignal): Promise<ListMCPAuthorizationsResponse> {
  return request<ListMCPAuthorizationsResponse>('/api/me/mcp-authorizations', { signal })
}

/** revokeMyMCPAuthorization calls DELETE /api/me/mcp-authorizations/:id -- deletes one of the caller's OWN authorizations; the client's very next /mcp call is refused. 404 for an id that is not the caller's own. */
export function revokeMyMCPAuthorization(authorizationId: string, signal?: AbortSignal): Promise<undefined> {
  return request<undefined>(`/api/me/mcp-authorizations/${encodeURIComponent(authorizationId)}`, { method: 'DELETE', signal })
}

/** listMemberMCPAuthorizations calls GET /api/members/:userId/mcp-authorizations -- one member's connected MCP clients, exactly what that member sees of their own (admin only, authz.ActionManageMembers; 403 otherwise, 404 for an unknown member). Never a token: none exists in plaintext. */
export function listMemberMCPAuthorizations(userId: string, signal?: AbortSignal): Promise<ListMCPAuthorizationsResponse> {
  return request<ListMCPAuthorizationsResponse>(`/api/members/${encodeURIComponent(userId)}/mcp-authorizations`, { signal })
}

/** revokeMemberMCPAuthorization calls DELETE /api/members/:userId/mcp-authorizations/:id -- an administrator revokes one of the member's authorizations on the member's behalf; the client's very next /mcp call is refused. Admin only; 404 for an id that is not that member's own. Audited server-side (reason admin). */
export function revokeMemberMCPAuthorization(userId: string, authorizationId: string, signal?: AbortSignal): Promise<undefined> {
  return request<undefined>(`/api/members/${encodeURIComponent(userId)}/mcp-authorizations/${encodeURIComponent(authorizationId)}`, { method: 'DELETE', signal })
}

/** listMCPClients calls GET /api/mcp-clients -- every registered MCP client (admin only, authz.ActionManageIntegrations; 403 otherwise). */
export function listMCPClients(signal?: AbortSignal): Promise<ListMCPClientsResponse> {
  return request<ListMCPClientsResponse>('/api/mcp-clients', { signal })
}

/** createMCPClient calls POST /api/mcp-clients -- pre-registers an MCP client (admin only). The server generates the public clientId and refuses any redirect URI the authorization endpoint could not use (400). */
export function createMCPClient(body: CreateMCPClientRequest, signal?: AbortSignal): Promise<MCPClient> {
  return request<MCPClient>('/api/mcp-clients', { method: 'POST', body, signal })
}

/** deleteMCPClient calls DELETE /api/mcp-clients/:id -- removes the client and every authorization issued to it (admin only). */
export function deleteMCPClient(clientId: string, signal?: AbortSignal): Promise<undefined> {
  return request<undefined>(`/api/mcp-clients/${encodeURIComponent(clientId)}`, { method: 'DELETE', signal })
}

/** disableMCPClient calls POST /api/mcp-clients/:id/disable -- refuses the client wherever a client acts from its next request, deleting nothing (admin only; 409 when it is already disabled). Answers the client as it now stands. */
export function disableMCPClient(clientId: string, signal?: AbortSignal): Promise<MCPClient> {
  return request<MCPClient>(`/api/mcp-clients/${encodeURIComponent(clientId)}/disable`, { method: 'POST', signal })
}

/** enableMCPClient calls POST /api/mcp-clients/:id/enable -- undoes disableMCPClient; the client carries on with whatever it still holds (admin only; 409 when it is not disabled). */
export function enableMCPClient(clientId: string, signal?: AbortSignal): Promise<MCPClient> {
  return request<MCPClient>(`/api/mcp-clients/${encodeURIComponent(clientId)}/enable`, { method: 'POST', signal })
}

// -- environments (§14.1) --

/** listEnvironments calls GET /api/environments -- every environments row, newest-first. Maintainer+ only server-side (authz.ActionManageEnvironments); see httpapi/environments.go's own doc comment for why this is list-only, no create/update. */
export function listEnvironments(signal?: AbortSignal): Promise<ListEnvironmentsResponse> {
  return request<ListEnvironmentsResponse>('/api/environments', { signal })
}

// -- prompt templates (§18.6, §12.2 item 5). --

/** listPromptTemplates calls GET /api/intent-templates -- every prompt_templates row, ordered by name. Admin-only server-side (authz.ActionActivatePromptTemplate). */
export function listPromptTemplates(signal?: AbortSignal): Promise<ListPromptTemplatesResponse> {
  return request<ListPromptTemplatesResponse>('/api/intent-templates', { signal })
}

/** previewIntentTemplate calls POST /api/intent-templates/preview -- assembles a DRAFT template's text against real variable values, never touching Postgres. Admin-only server-side. */
export function previewIntentTemplate(body: PreviewIntentTemplateRequest, signal?: AbortSignal): Promise<PreviewIntentTemplateResponse> {
  return request<PreviewIntentTemplateResponse>('/api/intent-templates/preview', { method: 'POST', body, signal })
}

/** upsertIntentTemplate calls POST /api/intent-templates -- creates or overwrites a named template's text. Admin-only server-side. */
export function upsertIntentTemplate(body: UpsertIntentTemplateRequest, signal?: AbortSignal) {
  return request<{ name: string; template: string; updatedAt: string }>('/api/intent-templates', { method: 'POST', body, signal })
}

// -- digest scope, review analytics (§21.3/§21.1, §12.2 item 5). --

/** getRepoDigestScope calls GET /api/repos/:owner/:repo/digest-scope -- which Slack channels/Linear organizations would receive this repo's own next daily digest (derived, read-only -- see httpapi/digestscope.go's own doc comment for why there is no editable cadence/scope setting). Every role including viewer (authz.ActionViewAnalytics). */
export function getRepoDigestScope(owner: string, repo: string, signal?: AbortSignal): Promise<RepoDigestScope> {
  return request<RepoDigestScope>(`/api/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/digest-scope`, { signal })
}

/** getReviewAnalytics calls GET /api/repos/:owner/:repo/review-analytics -- the review-risk analytics section's own read model (§21.1), each rollup carrying its own independent "not yet computed" sentinel. Every role including viewer. */
export function getReviewAnalytics(owner: string, repo: string, signal?: AbortSignal): Promise<ReviewAnalytics> {
  return request<ReviewAnalytics>(`/api/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/review-analytics`, { signal })
}

/** getPlatformAnalytics calls GET /api/analytics -- the platform-wide rollup's own read model (sessions, success rate, false failures, cost, boot p95, and their charts), un-scoped by repo. Every rollup with a real sample-size gate carries its own independent "not yet computed" sentinel, mirroring getReviewAnalytics' identical discipline; sessionsTotal/falseFailureCount never do, since a COUNT is always a real answer. Every role including viewer. */
export function getPlatformAnalytics(signal?: AbortSignal): Promise<PlatformAnalytics> {
  return request<PlatformAnalytics>('/api/analytics', { signal })
}

// -- per-repository settings (§21, §26.7, §26.8, §4.1.2): the per-repo
// policy-flag surface RepoSettingsView.tsx owns. EIGHT routes, not one --
// see httpapi/reposettings.go's own doc comments for why each PUT below is
// its own separately-gated endpoint rather than one combined write: a
// maintainer authorized only for the auto-approval-config row (§13.3 row
// 5) must never be forced through an admin-only gate (row 6) just to save
// the one field they ARE authorized for. Every PUT here carries the
// COMPLETE desired state for the fields it owns (never a partial patch,
// UpdateRepoSettingsRequest's own doc comment) -- callers load the current
// RepoSettings first, edit, then send the whole group back.

function repoSettingsPath(owner: string, repo: string, suffix?: string): string {
  const base = `/api/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/settings`
  return suffix ? `/api/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/${suffix}` : base
}

/** getRepoSettings calls GET /api/repos/:owner/:repo/settings -- every repo_settings column this screen renders, plus the §21.2 stage-2 contradiction-rate calibration read model. Readable by a maintainer authorized for ANY one of the several narrower PUT routes below, not admin-only alone (GetRepoSettings' own authorizeAny, httpapi/reposettings.go). A 404 ApiError means this deployment does not know the repo yet (resolveKnownRepo's own gate -- mirrors getRepoDigestScope's identical contract). */
export function getRepoSettings(owner: string, repo: string, signal?: AbortSignal): Promise<RepoSettings> {
  return request<RepoSettings>(repoSettingsPath(owner, repo), { signal })
}

/** putRepoSettings calls PUT /api/repos/:owner/:repo/settings -- blockOnHighRisk + sentinelAutofixEnabled ONLY. Admin-only server-side (BOTH authz.ActionConfigureBlockOnHighRisk AND authz.ActionToggleSentinelAutoFix). Deliberately excludes every §21.2 stage-1 field (maxAutoApproveFilesChanged/sensitiveBlastRadiusTags) -- see putAutoApprovalSettings below, which owns those under its own maintainer-level gate. */
export function putRepoSettings(owner: string, repo: string, body: UpdateRepoSettingsRequest, signal?: AbortSignal): Promise<RepoSettings> {
  return request<RepoSettings>(repoSettingsPath(owner, repo), { method: 'PUT', body, signal })
}

/** putAutoApprovalSettings calls PUT /api/repos/:owner/:repo/auto-approval-settings -- maxAutoApproveFilesChanged + sensitiveBlastRadiusTags. Maintainer+ server-side (authz.ActionConfigureAutoApprove, §13.3 row 5) -- the one write route on this screen a maintainer, not just an admin, is authorized for. */
export function putAutoApprovalSettings(owner: string, repo: string, body: UpdateAutoApprovalSettingsRequest, signal?: AbortSignal): Promise<RepoSettings> {
  return request<RepoSettings>(repoSettingsPath(owner, repo, 'auto-approval-settings'), { method: 'PUT', body, signal })
}

/** putAutoMergeToggle calls PUT /api/repos/:owner/:repo/auto-merge -- arms/disarms unattended merge of an auto-approved PR. Admin-only server-side (authz.ActionToggleAutoMerge). */
export function putAutoMergeToggle(owner: string, repo: string, body: UpdateAutoMergeToggleRequest, signal?: AbortSignal): Promise<RepoSettings> {
  return request<RepoSettings>(repoSettingsPath(owner, repo, 'auto-merge'), { method: 'PUT', body, signal })
}

/** putAutoRetriggerReviewToggle calls PUT /api/repos/:owner/:repo/auto-retrigger-review -- arms/disarms automatic re-review on new commits (§24.5). Admin-only server-side (authz.ActionToggleAutoRetriggerReview). */
export function putAutoRetriggerReviewToggle(owner: string, repo: string, body: UpdateAutoRetriggerReviewToggleRequest, signal?: AbortSignal): Promise<RepoSettings> {
  return request<RepoSettings>(repoSettingsPath(owner, repo, 'auto-retrigger-review'), { method: 'PUT', body, signal })
}

/** putDescriptionAutofixToggle calls PUT /api/repos/:owner/:repo/description-autofix -- arms/disarms automatic PR-description rewriting for Narvi-authored PRs (§26.2). Admin-only server-side (authz.ActionToggleDescriptionAutofix). */
export function putDescriptionAutofixToggle(owner: string, repo: string, body: UpdateDescriptionAutofixToggleRequest, signal?: AbortSignal): Promise<RepoSettings> {
  return request<RepoSettings>(repoSettingsPath(owner, repo, 'description-autofix'), { method: 'PUT', body, signal })
}

/** putReviewDepthConfig calls PUT /api/repos/:owner/:repo/review-depth -- reviewDepthMode + reviewDepthDeepPaths (§26.3/§26.8). Admin-only server-side (authz.ActionConfigureReviewDepth). */
export function putReviewDepthConfig(owner: string, repo: string, body: UpdateReviewDepthConfigRequest, signal?: AbortSignal): Promise<RepoSettings> {
  return request<RepoSettings>(repoSettingsPath(owner, repo, 'review-depth'), { method: 'PUT', body, signal })
}

/** putReviewCostBudget calls PUT /api/repos/:owner/:repo/review-cost-budget -- reviewCostBudgetLightUsd + reviewCostBudgetDeepUsd (§26.7). Admin-only server-side (authz.ActionConfigureReviewCostBudget). Zero/negative values are rejected 400 server-side (they would collide with the "unconfigured" sentinel and silently mean unlimited spend) -- callers validate this client-side too (repoSettingsFormat.ts's own parseOptionalPositiveUsd) so the refusal is never the caller's first hint. */
export function putReviewCostBudget(owner: string, repo: string, body: UpdateReviewCostBudgetRequest, signal?: AbortSignal): Promise<RepoSettings> {
  return request<RepoSettings>(repoSettingsPath(owner, repo, 'review-cost-budget'), { method: 'PUT', body, signal })
}

/** getShadowLedger calls GET /api/repos/:owner/:repo/shadow-ledger -- the shadow-operator surface's own read model (§30.6): suppressed writes grouped by category, the §30.1 LLM-spend line, and this repository's own current egress-mode state. ADMIN-ONLY server-side (authz.ActionViewShadowLedger) -- a non-admin gets 403, never a filtered/redacted body, since this ledger can hold a customer repository's own file content at rest. */
export function getShadowLedger(owner: string, repo: string, signal?: AbortSignal): Promise<ShadowLedgerSummary> {
  return request<ShadowLedgerSummary>(repoSettingsPath(owner, repo, 'shadow-ledger'), { signal })
}

/** postActivateShadowLedger calls POST /api/repos/:owner/:repo/shadow-ledger/activate -- the graduation gesture that flips this repository's own live_egress_enabled from shadow to live (§30.8). Admin-only server-side (authz.ActionActivateShadowLedger); a 409 ApiError means unhandled shadow-era rows still remain for this repository (§30.8's own quarantine) -- the caller's own message names the count. Returns the freshly-rebuilt ShadowLedgerSummary on success, so the caller never needs a follow-up GET. */
export function postActivateShadowLedger(owner: string, repo: string, signal?: AbortSignal): Promise<ShadowLedgerSummary> {
  return request<ShadowLedgerSummary>(repoSettingsPath(owner, repo, 'shadow-ledger/activate'), { method: 'POST', signal })
}

/** getRepoEntitlement calls GET /api/repos/:owner/:repo/entitlement -- whether an administrator revoked this repository's eligibility for new sessions, and when, by whom and why. ADMIN-ONLY server-side (authz.ActionManageRepoEntitlement), the read included: a non-admin gets a 403 ApiError. */
export function getRepoEntitlement(owner: string, repo: string, signal?: AbortSignal): Promise<RepoEntitlement> {
  return request<RepoEntitlement>(repoSettingsPath(owner, repo, 'entitlement'), { signal })
}

/** postRevokeRepoEntitlement calls POST /api/repos/:owner/:repo/entitlement/revoke -- no new session may then name this repository, on any surface, and its sessions' queued turns are refused; a turn already running finishes, unless its sandbox restarts or stops first. Admin-only server-side. The reason is required, 1 to 500 characters after trimming (a 400 ApiError says which bound failed); a 409 ApiError means the repository is already revoked, and the first revocation is kept. Returns the updated RepoEntitlement. */
export function postRevokeRepoEntitlement(owner: string, repo: string, body: RevokeRepoEntitlementRequest, signal?: AbortSignal): Promise<RepoEntitlement> {
  return request<RepoEntitlement>(repoSettingsPath(owner, repo, 'entitlement/revoke'), { method: 'POST', body, signal })
}

/** postRestoreRepoEntitlement calls POST /api/repos/:owner/:repo/entitlement/restore -- lifts the revocation; it never makes eligible a repository the deployment does not already know. Admin-only server-side; a 409 ApiError means the repository is not revoked. Returns the updated RepoEntitlement. */
export function postRestoreRepoEntitlement(owner: string, repo: string, signal?: AbortSignal): Promise<RepoEntitlement> {
  return request<RepoEntitlement>(repoSettingsPath(owner, repo, 'entitlement/restore'), { method: 'POST', signal })
}

// -- secrets scope resolution (§27.1/§25.1, §12.2 item 5). --
//
// sandbox-secrets and provider-credentials both partition into the SAME
// 3 scopes (repo/environment/global), each its own separately-gated REST
// route group on the server (environments.go's own doc comment on why
// this mirrors that split). SecretScope + secretScopePath below name the
// ONE place that partition is expressed client-side, rather than 6
// independently-hand-written base-path strings (3 scopes x 2 resources)
// drifting from each other over time.

export type SecretScope = { kind: 'repo'; owner: string; repo: string } | { kind: 'environment'; environmentId: string } | { kind: 'global' }

function secretScopePath(resource: 'sandbox-secrets' | 'provider-credentials', scope: SecretScope): string {
  switch (scope.kind) {
    case 'repo':
      return `/api/repos/${encodeURIComponent(scope.owner)}/${encodeURIComponent(scope.repo)}/${resource}`
    case 'environment':
      return `/api/environments/${encodeURIComponent(scope.environmentId)}/${resource}`
    case 'global':
      return `/api/${resource}`
  }
}

/** listSandboxSecrets calls GET on the sandbox-secrets route group matching scope -- every row at that (scope, scopeTarget), NEVER the secret value itself (only SandboxSecret.maskedValue, a fixed non-secret placeholder). */
export function listSandboxSecrets(scope: SecretScope, signal?: AbortSignal): Promise<ListSandboxSecretsResponse> {
  return request<ListSandboxSecretsResponse>(secretScopePath('sandbox-secrets', scope), { signal })
}

/** createSandboxSecret calls POST on the sandbox-secrets route group matching scope. body.value is sent once, over this one request, and is never echoed back by any response this client ever reads. */
export function createSandboxSecret(scope: SecretScope, body: CreateSandboxSecretRequest, signal?: AbortSignal): Promise<SandboxSecret> {
  return request<SandboxSecret>(secretScopePath('sandbox-secrets', scope), { method: 'POST', body, signal })
}

/** updateSandboxSecretValue calls PUT on the sandbox-secrets route group matching scope -- rotates ONLY the value; name/scope are immutable once created. */
export function updateSandboxSecretValue(scope: SecretScope, secretId: string, body: UpdateSandboxSecretRequest, signal?: AbortSignal): Promise<SandboxSecret> {
  return request<SandboxSecret>(`${secretScopePath('sandbox-secrets', scope)}/${encodeURIComponent(secretId)}`, { method: 'PUT', body, signal })
}

/** deleteSandboxSecret calls DELETE on the sandbox-secrets route group matching scope. */
export function deleteSandboxSecret(scope: SecretScope, secretId: string, signal?: AbortSignal): Promise<undefined> {
  return request<undefined>(`${secretScopePath('sandbox-secrets', scope)}/${encodeURIComponent(secretId)}`, { method: 'DELETE', signal })
}

/** listProviderCredentials calls GET on the provider-credentials route group matching scope -- every row at that (scope, scopeTarget), one per configured AI provider, NEVER the credential value itself (only ProviderCredential.maskedValue). */
export function listProviderCredentials(scope: SecretScope, signal?: AbortSignal): Promise<ListProviderCredentialsResponse> {
  return request<ListProviderCredentialsResponse>(secretScopePath('provider-credentials', scope), { signal })
}

/** createProviderCredential calls POST on the provider-credentials route group matching scope. */
export function createProviderCredential(scope: SecretScope, body: CreateProviderCredentialRequest, signal?: AbortSignal): Promise<ProviderCredential> {
  return request<ProviderCredential>(secretScopePath('provider-credentials', scope), { method: 'POST', body, signal })
}

/** updateProviderCredentialValue calls PUT on the provider-credentials route group matching scope -- rotates ONLY the value. */
export function updateProviderCredentialValue(scope: SecretScope, credentialId: string, body: UpdateProviderCredentialRequest, signal?: AbortSignal): Promise<ProviderCredential> {
  return request<ProviderCredential>(`${secretScopePath('provider-credentials', scope)}/${encodeURIComponent(credentialId)}`, { method: 'PUT', body, signal })
}

/** deleteProviderCredential calls DELETE on the provider-credentials route group matching scope. */
export function deleteProviderCredential(scope: SecretScope, credentialId: string, signal?: AbortSignal): Promise<undefined> {
  return request<undefined>(`${secretScopePath('provider-credentials', scope)}/${encodeURIComponent(credentialId)}`, { method: 'DELETE', signal })
}

// -- cloud identity: OIDC bindings, cluster binding, signing-key rotation (§27.3/§27.4, §12.2 item 5). --

export type CloudIdentityBindingScope = { kind: 'environment'; environmentId: string } | { kind: 'global' }

function cloudIdentityBindingsPath(scope: CloudIdentityBindingScope): string {
  return scope.kind === 'environment' ? `/api/environments/${encodeURIComponent(scope.environmentId)}/cloud-identity-bindings` : '/api/cloud-identity-bindings'
}

/** listCloudIdentityBindings calls GET on the cloud-identity-bindings route group matching scope. A 503 ApiError means the capability is unconfigured (RequireCloudIdentityCapability, fail-closed) -- callers should render "no rotation/binding affordance at all" for that case, never retry it as a transient error. */
export function listCloudIdentityBindings(scope: CloudIdentityBindingScope, signal?: AbortSignal): Promise<ListCloudIdentityBindingsResponse> {
  return request<ListCloudIdentityBindingsResponse>(cloudIdentityBindingsPath(scope), { signal })
}

/** createCloudIdentityBinding calls POST on the cloud-identity-bindings route group matching scope. params carries identifiers only, never a secret (CloudIdentityBinding.params' own doc comment). */
export function createCloudIdentityBinding(scope: CloudIdentityBindingScope, body: CreateCloudIdentityBindingRequest, signal?: AbortSignal): Promise<CloudIdentityBinding> {
  return request<CloudIdentityBinding>(cloudIdentityBindingsPath(scope), { method: 'POST', body, signal })
}

/** updateCloudIdentityBinding calls PUT on the cloud-identity-bindings route group matching scope -- rotates audience/params; kind is immutable once created. */
export function updateCloudIdentityBinding(scope: CloudIdentityBindingScope, bindingId: string, body: UpdateCloudIdentityBindingRequest, signal?: AbortSignal): Promise<CloudIdentityBinding> {
  return request<CloudIdentityBinding>(`${cloudIdentityBindingsPath(scope)}/${encodeURIComponent(bindingId)}`, { method: 'PUT', body, signal })
}

/** deleteCloudIdentityBinding calls DELETE on the cloud-identity-bindings route group matching scope. */
export function deleteCloudIdentityBinding(scope: CloudIdentityBindingScope, bindingId: string, signal?: AbortSignal): Promise<undefined> {
  return request<undefined>(`${cloudIdentityBindingsPath(scope)}/${encodeURIComponent(bindingId)}`, { method: 'DELETE', signal })
}

/** getEnvironmentClusterBinding calls GET /api/environments/:id/cluster-binding -- the (at most one, per-Environment) cluster binding. A 404 ApiError means no binding exists for this Environment yet. */
export function getEnvironmentClusterBinding(environmentId: string, signal?: AbortSignal): Promise<ClusterBinding> {
  return request<ClusterBinding>(`/api/environments/${encodeURIComponent(environmentId)}/cluster-binding`, { signal })
}

/** putEnvironmentClusterBinding calls PUT /api/environments/:id/cluster-binding -- create-or-replace (upsert), the singleton-resource convention every §27 config table here uses. */
export function putEnvironmentClusterBinding(environmentId: string, body: PutClusterBindingRequest, signal?: AbortSignal): Promise<ClusterBinding> {
  return request<ClusterBinding>(`/api/environments/${encodeURIComponent(environmentId)}/cluster-binding`, { method: 'PUT', body, signal })
}

/** deleteEnvironmentClusterBinding calls DELETE /api/environments/:id/cluster-binding. */
export function deleteEnvironmentClusterBinding(environmentId: string, signal?: AbortSignal): Promise<undefined> {
  return request<undefined>(`/api/environments/${encodeURIComponent(environmentId)}/cluster-binding`, { method: 'DELETE', signal })
}

/** rotateCloudIdentitySigningKey calls POST /api/cloud-identity/signing-keys/rotate -- admin-only, destructive-adjacent (§27.3/§27.8): mints a fresh signing key and retires the previous one after the JWKS overlap window. Never call this without an explicit user confirmation first -- see the Settings view's own confirm-before-rotate UI. */
export function rotateCloudIdentitySigningKey(signal?: AbortSignal): Promise<RotateCloudIdentitySigningKeyResponse> {
  return request<RotateCloudIdentitySigningKeyResponse>('/api/cloud-identity/signing-keys/rotate', { method: 'POST', signal })
}

// -- OpenCode config (§27.2, §12.2 item 5). --

export type OpenCodeConfigScope = { kind: 'environment'; environmentId: string } | { kind: 'global' }

function openCodeConfigPath(scope: OpenCodeConfigScope): string {
  return scope.kind === 'environment' ? `/api/environments/${encodeURIComponent(scope.environmentId)}/opencode-config` : '/api/opencode-config'
}

/** getOpenCodeConfig calls GET on the opencode-config route matching scope -- returned in FULL, plaintext (this is configuration, not secret material -- OpenCodeConfig's own doc comment). A 404 ApiError means no document has been saved for this scope yet. */
export function getOpenCodeConfig(scope: OpenCodeConfigScope, signal?: AbortSignal): Promise<OpenCodeConfig> {
  return request<OpenCodeConfig>(openCodeConfigPath(scope), { signal })
}

/** putOpenCodeConfig calls PUT on the opencode-config route matching scope -- create-or-replace. */
export function putOpenCodeConfig(scope: OpenCodeConfigScope, body: PutOpenCodeConfigRequest, signal?: AbortSignal): Promise<OpenCodeConfig> {
  return request<OpenCodeConfig>(openCodeConfigPath(scope), { method: 'PUT', body, signal })
}

/** deleteOpenCodeConfig calls DELETE on the opencode-config route matching scope. */
export function deleteOpenCodeConfig(scope: OpenCodeConfigScope, signal?: AbortSignal): Promise<undefined> {
  return request<undefined>(openCodeConfigPath(scope), { method: 'DELETE', signal })
}

// -- Agent config (§27.2): MCP servers and instructions, for any runtime. --

export type AgentConfigScope = { kind: 'environment'; environmentId: string } | { kind: 'global' }

function agentConfigPath(scope: AgentConfigScope): string {
  return scope.kind === 'environment' ? `/api/environments/${encodeURIComponent(scope.environmentId)}/agent-config` : '/api/agent-config'
}

/** getAgentConfig calls GET on the agent-config route matching scope: the document in full (configuration, never secret). A 404 ApiError means no document has been saved for this scope yet. */
export function getAgentConfig(scope: AgentConfigScope, signal?: AbortSignal): Promise<AgentConfig> {
  return request<AgentConfig>(agentConfigPath(scope), { signal })
}

/** putAgentConfig calls PUT on the agent-config route matching scope: create-or-replace. A document outside the closed shape is a 400 ApiError naming where. */
export function putAgentConfig(scope: AgentConfigScope, body: PutAgentConfigRequest, signal?: AbortSignal): Promise<AgentConfig> {
  return request<AgentConfig>(agentConfigPath(scope), { method: 'PUT', body, signal })
}

/** deleteAgentConfig calls DELETE on the agent-config route matching scope. */
export function deleteAgentConfig(scope: AgentConfigScope, signal?: AbortSignal): Promise<undefined> {
  return request<undefined>(agentConfigPath(scope), { method: 'DELETE', signal })
}

// -- workflow canvas editor: definitions + bindings (§25.10/§25.11/§25.12). --

/** listWorkflowDefinitions calls GET /api/workflow-definitions -- every workflow_definitions row, built-in and custom alike, each carrying its own full document (steps, each with its own outgoing edges) -- a definition is ONE document, never assembled from per-step/per-edge routes (§25.10: no such routes exist). Maintainer+ only server-side (authz.ActionManageWorkflowDefinitions). */
export function listWorkflowDefinitions(signal?: AbortSignal): Promise<ListWorkflowDefinitionsResponse> {
  return request<ListWorkflowDefinitionsResponse>('/api/workflow-definitions', { signal })
}

/**
 * createWorkflowDefinition calls POST /api/workflow-definitions -- EITHER a
 * whole new document (body.sourceDefinitionId null; lane/steps required) OR
 * a deep duplicate of an existing definition (body.sourceDefinitionId set;
 * lane/steps ignored, inherited from the source). The duplicate path is this
 * screen's own one-click escape hatch out of every structural edit refusal
 * (built-in / bound / has run history, §25.10) -- the copy always lands
 * unbound, not built-in, at version 1, whatever it was copied from.
 * Maintainer+ only server-side.
 */
export function createWorkflowDefinition(body: CreateWorkflowDefinitionRequest, signal?: AbortSignal): Promise<WorkflowDefinition> {
  return request<WorkflowDefinition>('/api/workflow-definitions', { method: 'POST', body, signal })
}

/**
 * putWorkflowDefinition calls PUT /api/workflow-definitions/:id -- the
 * complete desired state (name + steps, each with its own outgoing edges),
 * never a partial patch (§25.10, mirrors putRepoSettings' own "always full
 * state" convention). Maintainer+ only server-side; refused unconditionally
 * (409, a real ApiError this call surfaces to the caller verbatim -- never
 * swallowed) when the target definition is built-in, bound by any
 * workflow_bindings row, or has run history -- all three are STRUCTURAL
 * refusals, never an RBAC row, so an admin gets the identical refusal a
 * maintainer does (workflowdefinitions.go's own refusalReasonForMutation).
 */
export function putWorkflowDefinition(id: string, body: UpdateWorkflowDefinitionRequest, signal?: AbortSignal): Promise<WorkflowDefinition> {
  return request<WorkflowDefinition>(`/api/workflow-definitions/${encodeURIComponent(id)}`, { method: 'PUT', body, signal })
}

/** listWorkflowBindings calls GET /api/workflow-bindings -- every (lane, repo) binding, the 3 seeded global rows always included (§25.4: the global binding is never absent). Maintainer+ only server-side -- the SAME read gate as listWorkflowDefinitions above: an editor needs to see current bindings to know which definitions are safe to edit (the "unbound draft" check, §25.11's own amendment). */
export function listWorkflowBindings(signal?: AbortSignal): Promise<ListWorkflowBindingsResponse> {
  return request<ListWorkflowBindingsResponse>('/api/workflow-bindings', { signal })
}

/**
 * putWorkflowBinding calls PUT /api/workflow-bindings -- binds (lane,
 * repoFullName) to workflowDefinitionId at that definition's CURRENT
 * version, pinned server-side (never a client-supplied value). repoFullName
 * null targets the global (org-wide) binding for lane; a non-null
 * 'owner/repo' targets that repo's own override, shadowing the global
 * binding for that one repo only (§25.4). Admin-only server-side
 * (authz.ActionActivateWorkflowBinding, §25.11) -- activation is the ONE
 * action that changes what actually drives production dispatch, so this is
 * sent unconditionally regardless of the calling component's own role
 * check; a 403 the server returns surfaces as a genuine ApiError, an
 * authorization refusal, never a generic "save failed" (mirrors
 * settingsAuthorization.test.ts's own established proof for this exact
 * client-always-sends-the-real-request pattern).
 */
export function putWorkflowBinding(body: PutWorkflowBindingRequest, signal?: AbortSignal): Promise<WorkflowBinding> {
  return request<WorkflowBinding>('/api/workflow-bindings', { method: 'PUT', body, signal })
}

// -- workflow runs & the human decision gate (§25.9/§25.10, §25.15): the
// run view's own two reads plus the HITL decide endpoint. --

/** listSessionWorkflowRuns calls GET /api/sessions/:id/workflow-runs -- this session's own workflow_runs rows, newest first (§25.10). Same session-read gate as every other /api/sessions/:id/... route in this file (every role including viewer, mirrors listArtifacts/listPlans' own identical precedent) -- unlike listWorkflowDefinitions/listWorkflowBindings above, there is no separate maintainer+ gate on this read. */
export function listSessionWorkflowRuns(sessionId: string, signal?: AbortSignal): Promise<ListWorkflowRunsResponse> {
  return request<ListWorkflowRunsResponse>(`/api/sessions/${encodeURIComponent(sessionId)}/workflow-runs`, { signal })
}

/** getWorkflowRun calls GET /api/workflow-runs/:runId -- the run WITH its ordered step runs (§25.10: "a run without its steps answers no question anybody asks"). Same session-read gate as listSessionWorkflowRuns above, resolved server-side via this run's own sessionId -- the URL itself carries no sessionId. */
export function getWorkflowRun(runId: string, signal?: AbortSignal): Promise<WorkflowRunDetail> {
  return request<WorkflowRunDetail>(`/api/workflow-runs/${encodeURIComponent(runId)}`, { signal })
}

/**
 * decideWorkflowStep calls POST /api/workflow-runs/:runId/steps/:stepRunId/decide
 * (§25.9) -- approve/reject/revise the human decision gate the engine parks
 * a run's own attempt on. Own/joined-aware server-side
 * (authz.ActionDecideWorkflowStep, the SAME matrix row as
 * ActionApprovePlan, §25.11) -- sent unconditionally regardless of what the
 * calling component's own client-side approximation rendered enabled,
 * mirroring approvePlan/rejectPlan's own identical "the client always sends
 * the real request" precedent above; a caller not actually authorized gets
 * a real 403 back. A 409 means the target attempt was already decided (by
 * this verdict or another), or stepRunId/runId named a stale/mismatched
 * pair -- the server's own guarded UPDATE (decideworkflowstep.go). verdict
 * 'revise' requires body.text non-empty; the server rejects a blank one
 * with its own 400 regardless of what this call is given, so any
 * client-side check is a courtesy, never the real guarantee.
 */
export function decideWorkflowStep(runId: string, stepRunId: string, body: WorkflowStepDecideRequest, signal?: AbortSignal): Promise<WorkflowStepDecideResponse> {
  return request<WorkflowStepDecideResponse>(`/api/workflow-runs/${encodeURIComponent(runId)}/steps/${encodeURIComponent(stepRunId)}/decide`, { method: 'POST', body, signal })
}

export type { Environment, Member, AuditLogEntry, SandboxSecret, ProviderCredential, CloudIdentityBinding, ClusterBinding, OpenCodeConfig, AgentConfig, ReviewAnalytics, RepoDigestScope, WorkflowDefinition, WorkflowBinding }
