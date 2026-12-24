// Centralized TanStack Query key factory (§12.1's own "-> query
// invalidation" pipeline stage, ws/invalidation.ts, needs a single source
// of truth for these keys -- a view's own useQuery call and a reducer's
// own invalidateQueries call independently constructing "the same" key by
// hand is exactly the kind of drift this factory exists to make
// impossible). No view consumes this yet; it lands here because the WS
// pipeline (ws/invalidation.ts) is its first consumer.
//
// Keys are plain arrays, not objects, and namespaced by the REST resource
// they mirror (api/endpoints.ts) -- `sessionQueryKeys.detail(id)` names
// exactly the same conceptual resource GET /api/sessions/:id returns.
export const sessionQueryKeys = {
  /** All session-scoped queries for one session -- invalidating this key invalidates every query below it too (TanStack Query's own prefix-matching). */
  all: (sessionId: string) => ['session', sessionId] as const,
  detail: (sessionId: string) => ['session', sessionId, 'detail'] as const,
  events: (sessionId: string) => ['session', sessionId, 'events'] as const,
  artifacts: (sessionId: string) => ['session', sessionId, 'artifacts'] as const,
  /** GET /api/sessions/:id/status (SessionActivity, technical plan §43.20). */
  activity: (sessionId: string) => ['session', sessionId, 'activity'] as const,
  /** GET /api/sessions/:id/result (SessionOutcome, technical plan §43.20): the last run, the pull requests the session opened, and the one it reviews. */
  result: (sessionId: string) => ['session', sessionId, 'result'] as const,
  /** The session's latest action from this browser (useSessionReads' SessionActionMark): never fetched, written by startSessionAction and settleSessionAction. */
  action: (sessionId: string) => ['session', sessionId, 'action'] as const,
  /** GET /api/sessions/:id/turns (ListSessionTurnsResponse, technical plan §45.3): each turn's runtime, model and effort, the timeline's per-turn line. */
  turns: (sessionId: string) => ['session', sessionId, 'turns'] as const,
}

// sessionListQueryKeys (§12.2 item 1) -- the sidebar's own list
// query, namespaced separately from sessionQueryKeys above (which is
// always parameterized per single session id): the list is parameterized
// per FILTER instead ("mine"/"all"), a completely different axis.
export const sessionListQueryKeys = {
  list: (filter: 'mine' | 'all') => ['sessions', 'list', filter] as const,
}

// decisionInboxQueryKeys (§16.2/§16.3, decisions 32-34) -- the home view's
// own read model. One key, no params: GET /api/decision-inbox always
// returns the CURRENT caller's own queue (there is no server-side filter
// param) -- the repo filter the view offers is applied client-side over
// this ONE cached list, mirroring reviewQueryKeys' own single-key shape
// for a response that is inherently scoped to "the current caller", not
// parameterized by anything a client chooses.
export const decisionInboxQueryKeys = {
  list: () => ['decision-inbox', 'list'] as const,
}

// autonomyFreezeQueryKeys (technical plan §40.2) -- the platform-wide
// freeze, GET /api/autonomy: one key, no params, like the inbox's. A freeze
// or an unfreeze also changes what the inbox shows (its banner, its held
// rows), so the mutations invalidate decisionInboxQueryKeys too.
export const autonomyFreezeQueryKeys = {
  detail: () => ['autonomy-freeze'] as const,
}

// platformSwitchQueryKeys (technical plan §40.2's amendment) -- every
// platform switch, GET /api/platform-switches: one key, no params. Turning
// one off and clearing it each answer the whole list, written straight in.
export const platformSwitchQueryKeys = {
  list: () => ['platform-switches'] as const,
}

// modelRouterQueryKeys (technical plan §50.7) -- the model router: its
// trigger and every version of its parameters (GET /api/model-router, whose
// limits the Session view's chip reads too), what a version may name
// (/choices), and the readout, by the version read, the one it is compared
// with and how many days back. Every readout sits under readouts(), which a
// label or a change of the trigger or of the active version invalidates.
export const modelRouterQueryKeys = {
  detail: () => ['model-router', 'detail'] as const,
  choices: () => ['model-router', 'choices'] as const,
  readouts: () => ['model-router', 'readout'] as const,
  readout: (versionId: string | null, compareId: string | null, days: number | null) => ['model-router', 'readout', versionId, compareId, days] as const,
}

// authQueryKeys (§13.1) -- the sign-in view's own "am I signed
// in, and as whom" query (GET /api/me). One key, no params: there is only
// ever one meaningful "current caller" per browser session, unlike
// sessionQueryKeys above (which is parameterized per session id).
export const authQueryKeys = {
  me: () => ['auth', 'me'] as const,
  // capabilities (§41.3) -- the sign-in view's own PUBLIC, unauthenticated
  // "is OIDC configured" probe (GET /auth/capabilities), fetched even
  // while signed out -- unlike me() above, which 401s until a real
  // session exists.
  capabilities: () => ['auth', 'capabilities'] as const,
}

// modelCatalogQueryKeys (§8.8) -- the composer's own model/effort
// selector. One key, no params: GET /api/models returns one deployment-
// wide catalog (a compiled-in snapshot, modelcatalog.go's own doc
// comment), not something parameterized per session.
export const modelCatalogQueryKeys = {
  all: () => ['models'] as const,
}

// addedModelQueryKeys (technical plan §45.3) -- Settings → Models, GET
// /api/models/added: one key, no params. It sits under modelCatalogQueryKeys'
// prefix on purpose: a write to an added model changes which ones GET
// /api/models lists as settingsModels too, so invalidating the catalogue's
// key refreshes both.
export const addedModelQueryKeys = {
  list: () => ['models', 'added'] as const,
}

// reviewQueryKeys (§26.1/§12.2 item 2, §15.2/§15.3/§12.2 item 9) -- the
// code-review and release-review views' own data sources, both scoped by
// session id like sessionQueryKeys above.
export const reviewQueryKeys = {
  readout: (sessionId: string) => ['session', sessionId, 'review'] as const,
  releaseManifest: (sessionId: string) => ['session', sessionId, 'release-manifest'] as const,
}

// falsePositivePatternQueryKeys (§22.4) -- the per-repo audit view,
// parameterized by repoFullName (owner/repo combined, matching the
// server's own repo_full_name convention) rather than owner+repo
// separately, since every caller already has the combined form on hand.
export const falsePositivePatternQueryKeys = {
  list: (repoFullName: string) => ['false-positive-patterns', repoFullName] as const,
}

// planQueryKeys (§8.1/§12.2 item 3) -- the plan-mode view's own
// data source, scoped by session id like sessionQueryKeys above.
export const planQueryKeys = {
  list: (sessionId: string) => ['session', sessionId, 'plans'] as const,
}

// automationQueryKeys (§8.4/§12.2 item 4) -- the automations
// view's own list (parameterized by the SAME creator/status filter shape
// listAutomations accepts) and per-automation detail/invocations queries.
export const automationQueryKeys = {
  /** GET /api/agent-runtimes (technical plan §45.3): the runtimes this caller may name, and the default. */
  agentRuntimes: () => ['agent-runtimes'] as const,
  list: (filter: { createdBy?: string; status?: string }) => ['automations', 'list', filter.createdBy ?? null, filter.status ?? null] as const,
  detail: (automationId: string) => ['automations', automationId, 'detail'] as const,
  invocations: (automationId: string) => ['automations', automationId, 'invocations'] as const,
}

// settingsQueryKeys (§12.2 item 5) -- the Settings/Analytics
// views' own data sources: members & audit log (§13.2/§13.3),
// environments (§14.1), prompt templates (§18.6), the 3 secret-scope
// resources (§27.1/§25.1), cloud identity (§27.3/§27.4), OpenCode config
// (§27.2), per-repo review analytics (§21.1) and digest scope (§21.3).
// Secret-scope keys are namespaced by a plain, serializable tuple (never
// the SecretScope union directly, which TanStack Query would need to
// deep-compare structurally anyway) so two different scopes never collide
// on the same cache entry.
function scopeKeyParts(scope: { kind: string; owner?: string; repo?: string; environmentId?: string }): readonly [string, string | null, string | null] {
  if (scope.kind === 'repo') return ['repo', scope.owner ?? null, scope.repo ?? null] as const
  if (scope.kind === 'environment') return ['environment', scope.environmentId ?? null, null] as const
  return ['global', null, null] as const
}

export const memberQueryKeys = {
  list: () => ['members', 'list'] as const,
}

export const auditLogQueryKeys = {
  // The page bounds are part of the key: two different pages of the audit
  // log are two different cached results, not one that silently overwrites
  // the other. list() stays as the prefix every page shares, so a mutation
  // that writes an audit row can invalidate all of them at once.
  list: () => ['audit-log', 'list'] as const,
  page: (limit: number, offset: number) => ['audit-log', 'list', { limit, offset }] as const,
}

export const environmentQueryKeys = {
  list: () => ['environments', 'list'] as const,
}

// integrationQueryKeys (§12.5) -- the Integrations screen's own ingress-surface read model. One key, no params: GET /api/integrations always returns one row per surface, deployment-wide.
export const integrationQueryKeys = {
  list: () => ['integrations', 'list'] as const,
}

// capabilityQueryKeys (technical plan §34, docs/design/boundaries-design.md section 4) -- ext/useCapabilities.ts's own data source. One key, no params: GET /api/capabilities always returns one row per internal/domain/license.All entry, deployment-wide, like integrationQueryKeys above.
export const capabilityQueryKeys = {
  list: () => ['capabilities', 'list'] as const,
}

// chatgptLinkQueryKeys (§29.3/§29.9) -- the Integrations screen's own ChatGPT-account link status, scoped to "the current caller" like authQueryKeys above, not parameterized per user (there is no admin view of another member's link).
export const chatgptLinkQueryKeys = {
  status: () => ['chatgpt-link', 'status'] as const,
}

// mcpAuthorizationQueryKeys (technical plan §43.18) -- the Integrations screen's own "Connected apps" list, scoped to the current caller like chatgptLinkQueryKeys above (mine), and the Members & access screen's per-member "Connected apps" drawer, an admin's view of one member's (member). all() is the prefix both share, so a change that can touch any user's list -- deleting a client, revoking on a member's behalf -- invalidates every cached one at once.
export const mcpAuthorizationQueryKeys = {
  all: () => ['mcp-authorizations'] as const,
  mine: () => ['mcp-authorizations', 'mine'] as const,
  member: (userId: string) => ['mcp-authorizations', 'member', userId] as const,
}

// mcpClientQueryKeys (technical plan §43.15) -- the admin-only registered MCP clients list, deployment-wide like integrationQueryKeys above.
export const mcpClientQueryKeys = {
  list: () => ['mcp-clients', 'list'] as const,
}

export const promptTemplateQueryKeys = {
  list: () => ['prompt-templates', 'list'] as const,
}

export const repoDigestScopeQueryKeys = {
  detail: (repoFullName: string) => ['repo-digest-scope', repoFullName] as const,
}

export const repoAnalyticsQueryKeys = {
  reviewAnalytics: (repoFullName: string) => ['repo-review-analytics', repoFullName] as const,
}

// platformAnalyticsQueryKeys -- AnalyticsView.tsx's own platform-wide
// rollup (GET /api/analytics), un-scoped by repo -- a single fixed key,
// mirroring repoAnalyticsQueryKeys' shape one level up minus the
// parameter, since there is only ever one platform-wide result to cache.
export const platformAnalyticsQueryKeys = {
  detail: () => ['platform-analytics'] as const,
}

// repoSettingsQueryKeys -- RepoSettingsView.tsx's own data source (§21,
// §26.7, §26.8, §4.1.2), parameterized by repoFullName like
// falsePositivePatternQueryKeys/repoAnalyticsQueryKeys above. One key: all
// eight endpoints (GET plus seven separately-gated PUTs) read/write the
// SAME repo_settings row, so every mutation invalidates this one entry
// rather than each owning a disjoint slice of the cache.
export const repoSettingsQueryKeys = {
  detail: (repoFullName: string) => ['repo-settings', repoFullName] as const,
}

// shadowLedgerQueryKeys -- the shadow-operator surface's own read model
// (§30.6), a SEPARATE admin-only endpoint from repoSettingsQueryKeys
// above (GET .../shadow-ledger, not GET .../settings) -- kept as its own
// cache entry rather than folded into repoSettingsQueryKeys' single key,
// since activating (POST .../shadow-ledger/activate) changes
// repo_settings.live_egress_enabled too and both views need to
// invalidate independently of each other's own unrelated fields.
export const shadowLedgerQueryKeys = {
  detail: (repoFullName: string) => ['shadow-ledger', repoFullName] as const,
}

// repoEntitlementQueryKeys -- an administrator's revocation of a
// repository's eligibility for new sessions (GET .../entitlement), its own
// admin-only endpoint and cache entry: revoking or restoring changes no
// repo_settings field, so it never invalidates repoSettingsQueryKeys.
export const repoEntitlementQueryKeys = {
  detail: (repoFullName: string) => ['repo-entitlement', repoFullName] as const,
}

export const sandboxSecretQueryKeys = {
  list: (scope: Parameters<typeof scopeKeyParts>[0]) => ['sandbox-secrets', ...scopeKeyParts(scope)] as const,
}

export const providerCredentialQueryKeys = {
  list: (scope: Parameters<typeof scopeKeyParts>[0]) => ['provider-credentials', ...scopeKeyParts(scope)] as const,
}

export const cloudIdentityBindingQueryKeys = {
  list: (scope: Parameters<typeof scopeKeyParts>[0]) => ['cloud-identity-bindings', ...scopeKeyParts(scope)] as const,
}

export const clusterBindingQueryKeys = {
  detail: (environmentId: string) => ['cluster-binding', environmentId] as const,
}

export const openCodeConfigQueryKeys = {
  detail: (scope: Parameters<typeof scopeKeyParts>[0]) => ['opencode-config', ...scopeKeyParts(scope)] as const,
}

export const agentConfigQueryKeys = {
  detail: (scope: Parameters<typeof scopeKeyParts>[0]) => ['agent-config', ...scopeKeyParts(scope)] as const,
}

// workflowDefinitionQueryKeys/workflowBindingQueryKeys (§25.10/§25.12) --
// the workflow canvas editor's own two data sources. Each is one key, no
// params: GET /api/workflow-definitions and GET /api/workflow-bindings each
// return their ENTIRE respective table in one response (no server-side
// filter param on either route) -- the per-lane/per-definition grouping
// WorkflowEditorView.tsx renders is a client-side reduction over these two
// cached lists, mirroring decisionInboxQueryKeys' own single-key shape for
// an unfiltered, wholesale GET.
export const workflowDefinitionQueryKeys = {
  list: () => ['workflow-definitions', 'list'] as const,
}

export const workflowBindingQueryKeys = {
  list: () => ['workflow-bindings', 'list'] as const,
}

// workflowRunQueryKeys (§25.10/§25.15, §25.9) -- the run view's own two
// data sources. listForSession is scoped by session id like
// sessionQueryKeys above (GET /api/sessions/:id/workflow-runs); detail is
// scoped by the run's own id -- unlike every other per-session key above,
// GET /api/workflow-runs/{runId}'s own URL carries no sessionId at all
// (§25.10: it resolves the owning session from the run row itself), so the
// key cannot be nested under ['session', sessionId, ...] the way
// planQueryKeys/reviewQueryKeys are.
export const workflowRunQueryKeys = {
  listForSession: (sessionId: string) => ['session', sessionId, 'workflow-runs'] as const,
  detail: (runId: string) => ['workflow-run', runId, 'detail'] as const,
}
