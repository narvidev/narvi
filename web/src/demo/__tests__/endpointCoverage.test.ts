// The demo's coverage guard: every function web/src/api/endpoints.ts
// exports is either answered by a route of the demo server or listed in
// NOT_FAKED_YET with its reason, never both, never neither. Each call below
// goes through the real endpoint function (its real path and method) to the
// demo, so a route that claims an endpoint but does not match its request
// fails here too; and an endpoint listed as not faked must get the 501 error
// every screen renders as a failed request, never a silent success.
import { afterEach, beforeEach, describe, expect, it } from 'vitest'

import * as endpoints from '../../api/endpoints'
import { ApiError } from '../../api/http'
import { ADDED_MODEL_AUTOMATION_ID, AUTOMATION_ID } from '../inbox'
import { NOT_FAKED_YET } from '../notFakedYet'
import { PERSONAS } from '../personas'
import { ENVIRONMENT_IDS } from '../secrets'
import { DEMO_ROUTES, NOT_FAKED_STATUS, type EndpointName } from '../server'
import { PLAN_ID, SESSION_IDS } from '../sessions'
import { CUSTOM_DEFINITION_ID, WORKFLOW_RUN_ID } from '../workflows'
import { ORIGIN, startDemo, type DemoHarness } from './harness'

const S = SESSION_IDS.live

const global = { kind: 'global' } as const
const environment = { kind: 'environment', environmentId: ENVIRONMENT_IDS.payments } as const

/** An open finding with a suggested fix on the reviewed pull request. */
const OPEN_FINDING = 'b7d2e8f1a043'

const CALLS: Record<EndpointName, () => Promise<unknown>> = {
  getMe: () => endpoints.getMe(),
  logout: () => endpoints.logout(),
  getAuthCapabilities: () => endpoints.getAuthCapabilities(),
  listDecisionInbox: () => endpoints.listDecisionInbox(),
  mergePullRequest: () => endpoints.mergePullRequest({ repoFullName: 'acme/payroll-api', prNumber: 1204 }),
  approvePlan: () => endpoints.approvePlan(SESSION_IDS.plan, PLAN_ID),
  resumeAutomation: () => endpoints.resumeAutomation(AUTOMATION_ID),
  listSessions: () => endpoints.listSessions('all'),
  getSession: () => endpoints.getSession(S),
  listSessionEvents: () => endpoints.listSessionEvents(SESSION_IDS.done, { limit: 10 }),
  listSessionTurns: () => endpoints.listSessionTurns(SESSION_IDS.done),
  mintWsToken: () => endpoints.mintWsToken(S),
  createTurn: () => endpoints.createTurn(S, { prompt: 'Add a test for the refill', modelId: null, effort: null, planMode: false }),
  listArtifacts: () => endpoints.listArtifacts(SESSION_IDS.done),
  getModelCatalog: () => endpoints.getModelCatalog(),
  mintUpload: () => endpoints.mintUpload(S, { filename: 'notes.txt', contentType: 'text/plain', sizeBytes: 12 }),
  confirmUpload: async () => endpoints.confirmUpload(S, (await endpoints.mintUpload(S, { filename: 'notes.txt', contentType: 'text/plain', sizeBytes: 12 })).uploadId),
  listAutomations: () => endpoints.listAutomations(),
  createAutomation: () => endpoints.createAutomation({ name: 'Docs sweep', prompt: null, repos: [{ name: 'acme/narvi', url: 'https://github.example/acme/narvi', branch: null }], triggerType: 'manual', runtime: 'pi', modelId: 'anthropic/claude-next-1' }),
  listAutomationInvocations: () => endpoints.listAutomationInvocations(AUTOMATION_ID),
  getAgentRuntimes: () => endpoints.getAgentRuntimes(),
  setAutomationModel: () => endpoints.setAutomationModel(ADDED_MODEL_AUTOMATION_ID, { modelId: null }),
  listMembers: () => endpoints.listMembers(),
  listAddedModels: () => endpoints.listAddedModels(),
  createAddedModel: () =>
    endpoints.createAddedModel({ provider: 'openai', modelId: 'gpt-next-nano', name: null, declaredEfforts: ['low', 'medium'], defaultEffort: 'medium', contextWindow: 400_000, prices: { input: 0.1, output: 0.4, cacheRead: 0, cacheWrite: 0 }, probeRepoUrl: 'https://github.example/acme/narvi' }),
  updateAddedModel: async () => {
    const model = (await endpoints.listAddedModels()).models.find((m) => m.modelId === 'gemini-next-flash')
    return endpoints.updateAddedModel(model?.id ?? '', { revision: model?.revision ?? 0, name: 'Gemini Next Flash', declaredEfforts: ['low', 'medium'], defaultEffort: 'medium', contextWindow: 1_000_000, prices: { input: 0.3, output: 2.5, cacheRead: 0.03, cacheWrite: 0 }, probeRepoUrl: 'https://github.example/acme/narvi' })
  },
  confirmAddedModelPrices: async () => {
    const model = (await endpoints.listAddedModels()).models.find((m) => m.inactiveReason === 'awaiting_confirmation')
    return endpoints.confirmAddedModelPrices(model?.id ?? '', { revision: model?.revision ?? 0 })
  },
  setAddedModelDefault: async () => {
    const model = (await endpoints.listAddedModels()).models.find((m) => m.inactiveReason === 'default_removed')
    return endpoints.setAddedModelDefault(model?.id ?? '', { revision: model?.revision ?? 0, defaultEffort: 'high' })
  },
  probeAddedModel: async () => endpoints.probeAddedModel((await endpoints.listAddedModels()).models.find((m) => m.inactiveReason === 'probe_failed')?.id ?? ''),
  retireAddedModel: async () => endpoints.retireAddedModel((await endpoints.listAddedModels()).models.find((m) => m.status === 'active')?.id ?? ''),
  restoreAddedModel: async () => endpoints.restoreAddedModel((await endpoints.listAddedModels()).models.find((m) => m.inactiveReason === 'retired')?.id ?? ''),
  getModelRouter: () => endpoints.getModelRouter(),
  getModelRouterChoices: () => endpoints.getModelRouterChoices(),
  setModelRouterMode: () => endpoints.setModelRouterMode({ mode: 'shadow', reason: 'Read the labels first.' }),
  createModelRouterVersion: async () => {
    const active = (await endpoints.getModelRouter()).versions.find((v) => v.active)
    if (!active) throw new Error('no active version')
    return endpoints.createModelRouterVersion({ parameters: { ...active.parameters, noRatingLevel: 'M' }, note: null })
  },
  activateModelRouterVersion: async () => endpoints.activateModelRouterVersion((await endpoints.getModelRouter()).versions.find((v) => !v.active)?.id ?? ''),
  getModelRouterReadout: () => endpoints.getModelRouterReadout({}),
  labelModelRouterSession: () => endpoints.labelModelRouterSession(SESSION_IDS.routedInShadow, { level: 'S' }),
  createSession: () =>
    endpoints.createSession({ spawnSource: 'web', title: 'Tidy the README', prompt: 'Tidy the README', repos: [{ name: 'acme/narvi', url: 'https://github.example/acme/narvi', branch: null }], modelId: null, effort: null, planMode: false }),
  getSessionActivity: () => endpoints.getSessionActivity(SESSION_IDS.workflow),
  getSessionResult: () => endpoints.getSessionResult(SESSION_IDS.done),
  stopSession: () => endpoints.stopSession(S),
  getAutomation: () => endpoints.getAutomation(AUTOMATION_ID),
  pauseAutomation: () => endpoints.pauseAutomation(ADDED_MODEL_AUTOMATION_ID),
  // review and release review
  getReviewReadout: () => endpoints.getReviewReadout(SESSION_IDS.review),
  retriggerReview: () => endpoints.retriggerReview(SESSION_IDS.review),
  rebutReviewFinding: () => endpoints.rebutReviewFinding(SESSION_IDS.review, OPEN_FINDING, { rebuttalText: 'The comparison runs on fixed-length digests.' }),
  applySuggestion: () => endpoints.applySuggestion(SESSION_IDS.review, OPEN_FINDING),
  listFalsePositivePatterns: () => endpoints.listFalsePositivePatterns('acme', 'storefront-web'),
  retireFalsePositivePattern: async () => endpoints.retireFalsePositivePattern('acme', 'storefront-web', (await endpoints.listFalsePositivePatterns('acme', 'storefront-web')).patterns.find((p) => p.retiredAt === null)?.id ?? ''),
  getReleaseManifestReadout: () => endpoints.getReleaseManifestReadout(SESSION_IDS.release),
  blockReleaseComposition: () => endpoints.blockReleaseComposition(SESSION_IDS.release),
  acknowledgeReleaseComposition: () => endpoints.acknowledgeReleaseComposition(SESSION_IDS.release),
  unblockReleaseComposition: async () => {
    await endpoints.blockReleaseComposition(SESSION_IDS.release)
    return endpoints.unblockReleaseComposition(SESSION_IDS.release)
  },
  // plan mode
  listPlans: () => endpoints.listPlans(SESSION_IDS.plan),
  rejectPlan: () => endpoints.rejectPlan(SESSION_IDS.plan, PLAN_ID),
  // workflows
  listWorkflowDefinitions: () => endpoints.listWorkflowDefinitions(),
  createWorkflowDefinition: () => endpoints.createWorkflowDefinition({ sourceDefinitionId: CUSTOM_DEFINITION_ID, name: 'Build, audit, fix (copy)' }),
  putWorkflowDefinition: async () => {
    const draft = (await endpoints.listWorkflowDefinitions()).definitions.find((d) => d.editRefusal === null)
    if (!draft) throw new Error('no editable definition')
    return endpoints.putWorkflowDefinition(draft.id, { name: `${draft.name} v2`, steps: draft.steps })
  },
  listWorkflowBindings: () => endpoints.listWorkflowBindings(),
  putWorkflowBinding: () => endpoints.putWorkflowBinding({ lane: 'request', repoFullName: 'acme/storefront-web', workflowDefinitionId: CUSTOM_DEFINITION_ID }),
  listSessionWorkflowRuns: () => endpoints.listSessionWorkflowRuns(SESSION_IDS.workflow),
  getWorkflowRun: () => endpoints.getWorkflowRun(WORKFLOW_RUN_ID),
  decideWorkflowStep: async () => {
    const waiting = (await endpoints.getWorkflowRun(WORKFLOW_RUN_ID)).stepRuns.find((s) => s.status === 'awaiting_decision')
    return endpoints.decideWorkflowStep(WORKFLOW_RUN_ID, waiting?.id ?? '', { verdict: 'approve', text: null })
  },
  // settings: general
  getAutonomyFreeze: () => endpoints.getAutonomyFreeze(),
  postFreezeAutonomy: () => endpoints.postFreezeAutonomy({ reason: 'Provider incident: hold automatic merges.' }),
  postUnfreezeAutonomy: async () => {
    await endpoints.postFreezeAutonomy({ reason: 'Provider incident: hold automatic merges.' })
    return endpoints.postUnfreezeAutonomy()
  },
  getPlatformSwitches: () => endpoints.getPlatformSwitches(),
  postTurnPlatformSwitchOff: () => endpoints.postTurnPlatformSwitchOff('mcp', { reason: 'Rotating the MCP signing setup.' }),
  postClearPlatformSwitch: () => endpoints.postClearPlatformSwitch('ingress_linear'),
  // settings: members and connected apps
  updateMemberRole: () => endpoints.updateMemberRole(PERSONAS.member.id, { role: 'maintainer' }),
  linkMemberIdentity: () => endpoints.linkMemberIdentity(PERSONAS.viewer.id, { provider: 'slack', externalId: 'U09JONASB' }),
  unlinkMemberIdentity: async () => {
    const admin = (await endpoints.listMembers()).members.find((m) => m.id === PERSONAS.admin.id)
    return endpoints.unlinkMemberIdentity(PERSONAS.admin.id, admin?.identities[0]?.id ?? '')
  },
  listAuditLog: () => endpoints.listAuditLog({ limit: 50, offset: 0 }),
  listMyMCPAuthorizations: () => endpoints.listMyMCPAuthorizations(),
  revokeMyMCPAuthorization: async () => endpoints.revokeMyMCPAuthorization((await endpoints.listMyMCPAuthorizations()).authorizations[0]?.id ?? ''),
  listMemberMCPAuthorizations: () => endpoints.listMemberMCPAuthorizations(PERSONAS.member.id),
  revokeMemberMCPAuthorization: async () => endpoints.revokeMemberMCPAuthorization(PERSONAS.member.id, (await endpoints.listMemberMCPAuthorizations(PERSONAS.member.id)).authorizations[0]?.id ?? ''),
  listMCPClients: () => endpoints.listMCPClients(),
  createMCPClient: () => endpoints.createMCPClient({ clientName: 'Docs bot', redirectUris: ['https://docs.example/oauth/callback'] }),
  deleteMCPClient: async () => endpoints.deleteMCPClient((await endpoints.listMCPClients()).clients[0]?.id ?? ''),
  disableMCPClient: async () => endpoints.disableMCPClient((await endpoints.listMCPClients()).clients.find((c) => c.disabledAt === null)?.id ?? ''),
  enableMCPClient: async () => endpoints.enableMCPClient((await endpoints.listMCPClients()).clients.find((c) => c.disabledAt !== null)?.id ?? ''),
  // settings: integrations
  getIntegrations: () => endpoints.getIntegrations(),
  getCapabilities: () => endpoints.getCapabilities(),
  startChatGPTLink: () => endpoints.startChatGPTLink(),
  getChatGPTLinkStatus: () => endpoints.getChatGPTLinkStatus(),
  unlinkChatGPTAccount: () => endpoints.unlinkChatGPTAccount(),
  // settings: environments, secrets, prompt templates
  listEnvironments: () => endpoints.listEnvironments(),
  listSandboxSecrets: () => endpoints.listSandboxSecrets(global),
  createSandboxSecret: () => endpoints.createSandboxSecret(global, { name: 'GH_PACKAGES_TOKEN', value: 'demo-value' }),
  updateSandboxSecretValue: async () => endpoints.updateSandboxSecretValue(global, (await endpoints.listSandboxSecrets(global)).sandboxSecrets[0]?.id ?? '', { value: 'rotated' }),
  deleteSandboxSecret: async () => endpoints.deleteSandboxSecret(global, (await endpoints.listSandboxSecrets(global)).sandboxSecrets[0]?.id ?? ''),
  listProviderCredentials: () => endpoints.listProviderCredentials(environment),
  createProviderCredential: () => endpoints.createProviderCredential(global, { provider: 'google', value: 'demo-value' }),
  updateProviderCredentialValue: async () => endpoints.updateProviderCredentialValue(global, (await endpoints.listProviderCredentials(global)).providerCredentials[0]?.id ?? '', { value: 'rotated' }),
  deleteProviderCredential: async () => endpoints.deleteProviderCredential(global, (await endpoints.listProviderCredentials(global)).providerCredentials[0]?.id ?? ''),
  listCloudIdentityBindings: () => endpoints.listCloudIdentityBindings(global),
  createCloudIdentityBinding: () => endpoints.createCloudIdentityBinding(global, { kind: 'gcp', audience: '//iam.googleapis.example/pools/narvi' }),
  updateCloudIdentityBinding: async () => endpoints.updateCloudIdentityBinding(global, (await endpoints.listCloudIdentityBindings(global)).cloudIdentityBindings[0]?.id ?? '', { audience: 'sts.amazonaws.example' }),
  deleteCloudIdentityBinding: async () => endpoints.deleteCloudIdentityBinding(global, (await endpoints.listCloudIdentityBindings(global)).cloudIdentityBindings[0]?.id ?? ''),
  getEnvironmentClusterBinding: () => endpoints.getEnvironmentClusterBinding(ENVIRONMENT_IDS.payments),
  putEnvironmentClusterBinding: () => endpoints.putEnvironmentClusterBinding(ENVIRONMENT_IDS.storefront, { name: 'storefront-preview', authKind: 'static' }),
  deleteEnvironmentClusterBinding: () => endpoints.deleteEnvironmentClusterBinding(ENVIRONMENT_IDS.payments),
  rotateCloudIdentitySigningKey: () => endpoints.rotateCloudIdentitySigningKey(),
  getOpenCodeConfig: () => endpoints.getOpenCodeConfig(global),
  putOpenCodeConfig: () => endpoints.putOpenCodeConfig({ kind: 'environment', environmentId: ENVIRONMENT_IDS.payments }, { document: { autoupdate: false } }),
  deleteOpenCodeConfig: () => endpoints.deleteOpenCodeConfig(global),
  getAgentConfig: () => endpoints.getAgentConfig(global),
  putAgentConfig: () => endpoints.putAgentConfig(environment, { document: { instructions: ['Answer in English.'] } }),
  deleteAgentConfig: () => endpoints.deleteAgentConfig(environment),
  listPromptTemplates: () => endpoints.listPromptTemplates(),
  previewIntentTemplate: () => endpoints.previewIntentTemplate({ name: 'intent_classifier_system', template: 'Sort the request from {{surface}}.', vars: { surface: 'web' } }),
  upsertIntentTemplate: () => endpoints.upsertIntentTemplate({ name: 'review_digest_footer', template: 'Reviewed by Narvi.' }),
  // repository settings and analytics
  getRepoSettings: () => endpoints.getRepoSettings('acme', 'payroll-api'),
  putRepoSettings: () => endpoints.putRepoSettings('acme', 'payroll-api', { blockOnHighRisk: false, sentinelAutofixEnabled: true }),
  putAutoApprovalSettings: () => endpoints.putAutoApprovalSettings('acme', 'payroll-api', { maxAutoApproveFilesChanged: 8, sensitiveBlastRadiusTags: ['auth'] }),
  putAutoMergeToggle: () => endpoints.putAutoMergeToggle('acme', 'payroll-api', { enabled: false }),
  putAutoRetriggerReviewToggle: () => endpoints.putAutoRetriggerReviewToggle('acme', 'payroll-api', { enabled: false }),
  putDescriptionAutofixToggle: () => endpoints.putDescriptionAutofixToggle('acme', 'payroll-api', { enabled: false }),
  putReviewDepthConfig: () => endpoints.putReviewDepthConfig('acme', 'payroll-api', { mode: 'always_deep', deepPaths: null }),
  putReviewCostBudget: () => endpoints.putReviewCostBudget('acme', 'payroll-api', { lightUsd: 1, deepUsd: 4 }),
  getShadowLedger: () => endpoints.getShadowLedger('acme', 'storefront-web'),
  postActivateShadowLedger: () => endpoints.postActivateShadowLedger('acme', 'storefront-web'),
  getRepoEntitlement: () => endpoints.getRepoEntitlement('acme', 'payroll-api'),
  postRevokeRepoEntitlement: () => endpoints.postRevokeRepoEntitlement('acme', 'payroll-api', { reason: 'Moving to the new monorepo.' }),
  postRestoreRepoEntitlement: () => endpoints.postRestoreRepoEntitlement('acme', 'legacy-billing'),
  getRepoDigestScope: () => endpoints.getRepoDigestScope('acme', 'payroll-api'),
  getReviewAnalytics: () => endpoints.getReviewAnalytics('acme', 'payroll-api'),
  getPlatformAnalytics: () => endpoints.getPlatformAnalytics(),
}

/** Every function endpoints.ts exports, read from the module itself rather than from any list kept by hand. */
const ENDPOINT_FUNCTIONS = Object.entries(endpoints)
  .filter(([, value]) => typeof value === 'function')
  .map(([name]) => name)
  .sort()

const FAKED = new Set<string>(DEMO_ROUTES.map((r) => r.endpoint))

describe('demo endpoint coverage', () => {
  it('has a call for every function endpoints.ts exports, and no other', () => {
    expect(Object.keys(CALLS).sort()).toEqual(ENDPOINT_FUNCTIONS)
  })

  it.each(ENDPOINT_FUNCTIONS)('%s is either faked or not faked yet with a reason, never both', (name) => {
    const reason = (NOT_FAKED_YET as Record<string, string | undefined>)[name]
    const faked = FAKED.has(name)
    expect({ faked, listed: reason !== undefined }).not.toEqual({ faked: true, listed: true })
    expect({ faked, listed: reason !== undefined }).not.toEqual({ faked: false, listed: false })
    if (reason !== undefined) expect(reason.trim().length).toBeGreaterThan(10)
  })

  it('answers a request no route matches with the 501 every screen renders as a failed request, never a success', async () => {
    const demo = startDemo('admin')
    try {
      const response = await fetch(`${ORIGIN}/api/not-a-route`)
      expect(response.status).toBe(NOT_FAKED_STATUS)
      expect(await response.json()).toEqual({ error: 'not faked in this demo yet: GET /api/not-a-route' })
    } finally {
      demo.restore()
    }
  })

  it('names only real endpoints in its routes and its not-faked list', () => {
    const known = new Set(ENDPOINT_FUNCTIONS)
    expect([...FAKED].filter((name) => !known.has(name))).toEqual([])
    expect(Object.keys(NOT_FAKED_YET).filter((name) => !known.has(name))).toEqual([])
  })

  describe('each call, as an administrator on a fresh demo', () => {
    let demo: DemoHarness
    beforeEach(() => {
      demo = startDemo('admin')
    })
    afterEach(() => demo.restore())

    it.each(ENDPOINT_FUNCTIONS)('%s gets the answer its listing promises', async (name) => {
      const call = CALLS[name as EndpointName]
      if (name in NOT_FAKED_YET) {
        const error = await call().then(
          () => null,
          (err: unknown) => err,
        )
        expect(error).toBeInstanceOf(ApiError)
        expect((error as ApiError).status).toBe(NOT_FAKED_STATUS)
        expect((error as ApiError).message).toMatch(/^not faked in this demo yet: /)
        return
      }
      // A faked endpoint answers an administrator's well-formed call; a rejection fails the test with its message.
      await call()
    })
  })
})
