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
import { DEMO_ROUTES, NOT_FAKED_STATUS, type EndpointName } from '../server'
import { PLAN_ID, SESSION_IDS } from '../sessions'
import { startDemo, type DemoHarness } from './harness'

const S = SESSION_IDS.live

/** For an endpoint the demo refuses before reading its arguments: none of them is looked at. */
const unread = {} as never

const global = { kind: 'global' } as const

const CALLS: Record<EndpointName, () => Promise<unknown>> = {
  // faked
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
  // not faked yet
  createSession: () => endpoints.createSession(unread),
  getSessionActivity: () => endpoints.getSessionActivity(S),
  getAutonomyFreeze: () => endpoints.getAutonomyFreeze(),
  postFreezeAutonomy: () => endpoints.postFreezeAutonomy(unread),
  postUnfreezeAutonomy: () => endpoints.postUnfreezeAutonomy(),
  getPlatformSwitches: () => endpoints.getPlatformSwitches(),
  postTurnPlatformSwitchOff: () => endpoints.postTurnPlatformSwitchOff(unread, unread),
  postClearPlatformSwitch: () => endpoints.postClearPlatformSwitch(unread),
  getReviewReadout: () => endpoints.getReviewReadout(S),
  getReleaseManifestReadout: () => endpoints.getReleaseManifestReadout(S),
  blockReleaseComposition: () => endpoints.blockReleaseComposition(S),
  acknowledgeReleaseComposition: () => endpoints.acknowledgeReleaseComposition(S),
  unblockReleaseComposition: () => endpoints.unblockReleaseComposition(S),
  retriggerReview: () => endpoints.retriggerReview(S),
  rebutReviewFinding: () => endpoints.rebutReviewFinding(S, 'f1', unread),
  applySuggestion: () => endpoints.applySuggestion(S, 'f1'),
  listFalsePositivePatterns: () => endpoints.listFalsePositivePatterns('acme', 'payroll-api'),
  retireFalsePositivePattern: () => endpoints.retireFalsePositivePattern('acme', 'payroll-api', 'p1'),
  listPlans: () => endpoints.listPlans(S),
  rejectPlan: () => endpoints.rejectPlan(SESSION_IDS.plan, PLAN_ID),
  getAutomation: () => endpoints.getAutomation(AUTOMATION_ID),
  pauseAutomation: () => endpoints.pauseAutomation(AUTOMATION_ID),
  updateMemberRole: () => endpoints.updateMemberRole('u1', unread),
  linkMemberIdentity: () => endpoints.linkMemberIdentity('u1', unread),
  unlinkMemberIdentity: () => endpoints.unlinkMemberIdentity('u1', 'i1'),
  listAuditLog: () => endpoints.listAuditLog({ limit: 50, offset: 0 }),
  getIntegrations: () => endpoints.getIntegrations(),
  getCapabilities: () => endpoints.getCapabilities(),
  startChatGPTLink: () => endpoints.startChatGPTLink(),
  getChatGPTLinkStatus: () => endpoints.getChatGPTLinkStatus(),
  unlinkChatGPTAccount: () => endpoints.unlinkChatGPTAccount(),
  listMyMCPAuthorizations: () => endpoints.listMyMCPAuthorizations(),
  revokeMyMCPAuthorization: () => endpoints.revokeMyMCPAuthorization('a1'),
  listMemberMCPAuthorizations: () => endpoints.listMemberMCPAuthorizations('u1'),
  revokeMemberMCPAuthorization: () => endpoints.revokeMemberMCPAuthorization('u1', 'a1'),
  listMCPClients: () => endpoints.listMCPClients(),
  createMCPClient: () => endpoints.createMCPClient(unread),
  deleteMCPClient: () => endpoints.deleteMCPClient('c1'),
  disableMCPClient: () => endpoints.disableMCPClient('c1'),
  enableMCPClient: () => endpoints.enableMCPClient('c1'),
  listEnvironments: () => endpoints.listEnvironments(),
  listPromptTemplates: () => endpoints.listPromptTemplates(),
  previewIntentTemplate: () => endpoints.previewIntentTemplate(unread),
  upsertIntentTemplate: () => endpoints.upsertIntentTemplate(unread),
  getRepoDigestScope: () => endpoints.getRepoDigestScope('acme', 'payroll-api'),
  getReviewAnalytics: () => endpoints.getReviewAnalytics('acme', 'payroll-api'),
  getPlatformAnalytics: () => endpoints.getPlatformAnalytics(),
  getRepoSettings: () => endpoints.getRepoSettings('acme', 'payroll-api'),
  putRepoSettings: () => endpoints.putRepoSettings('acme', 'payroll-api', unread),
  putAutoApprovalSettings: () => endpoints.putAutoApprovalSettings('acme', 'payroll-api', unread),
  putAutoMergeToggle: () => endpoints.putAutoMergeToggle('acme', 'payroll-api', unread),
  putAutoRetriggerReviewToggle: () => endpoints.putAutoRetriggerReviewToggle('acme', 'payroll-api', unread),
  putDescriptionAutofixToggle: () => endpoints.putDescriptionAutofixToggle('acme', 'payroll-api', unread),
  putReviewDepthConfig: () => endpoints.putReviewDepthConfig('acme', 'payroll-api', unread),
  putReviewCostBudget: () => endpoints.putReviewCostBudget('acme', 'payroll-api', unread),
  getShadowLedger: () => endpoints.getShadowLedger('acme', 'payroll-api'),
  postActivateShadowLedger: () => endpoints.postActivateShadowLedger('acme', 'payroll-api'),
  getRepoEntitlement: () => endpoints.getRepoEntitlement('acme', 'payroll-api'),
  postRevokeRepoEntitlement: () => endpoints.postRevokeRepoEntitlement('acme', 'payroll-api', unread),
  postRestoreRepoEntitlement: () => endpoints.postRestoreRepoEntitlement('acme', 'payroll-api'),
  listSandboxSecrets: () => endpoints.listSandboxSecrets(global),
  createSandboxSecret: () => endpoints.createSandboxSecret(global, unread),
  updateSandboxSecretValue: () => endpoints.updateSandboxSecretValue(global, 's1', unread),
  deleteSandboxSecret: () => endpoints.deleteSandboxSecret(global, 's1'),
  listProviderCredentials: () => endpoints.listProviderCredentials(global),
  createProviderCredential: () => endpoints.createProviderCredential(global, unread),
  updateProviderCredentialValue: () => endpoints.updateProviderCredentialValue(global, 'p1', unread),
  deleteProviderCredential: () => endpoints.deleteProviderCredential(global, 'p1'),
  listCloudIdentityBindings: () => endpoints.listCloudIdentityBindings(global),
  createCloudIdentityBinding: () => endpoints.createCloudIdentityBinding(global, unread),
  updateCloudIdentityBinding: () => endpoints.updateCloudIdentityBinding(global, 'b1', unread),
  deleteCloudIdentityBinding: () => endpoints.deleteCloudIdentityBinding(global, 'b1'),
  getEnvironmentClusterBinding: () => endpoints.getEnvironmentClusterBinding('e1'),
  putEnvironmentClusterBinding: () => endpoints.putEnvironmentClusterBinding('e1', unread),
  deleteEnvironmentClusterBinding: () => endpoints.deleteEnvironmentClusterBinding('e1'),
  rotateCloudIdentitySigningKey: () => endpoints.rotateCloudIdentitySigningKey(),
  getOpenCodeConfig: () => endpoints.getOpenCodeConfig(global),
  putOpenCodeConfig: () => endpoints.putOpenCodeConfig(global, unread),
  deleteOpenCodeConfig: () => endpoints.deleteOpenCodeConfig(global),
  listWorkflowDefinitions: () => endpoints.listWorkflowDefinitions(),
  createWorkflowDefinition: () => endpoints.createWorkflowDefinition(unread),
  putWorkflowDefinition: () => endpoints.putWorkflowDefinition('w1', unread),
  listWorkflowBindings: () => endpoints.listWorkflowBindings(),
  putWorkflowBinding: () => endpoints.putWorkflowBinding(unread),
  listSessionWorkflowRuns: () => endpoints.listSessionWorkflowRuns(S),
  getWorkflowRun: () => endpoints.getWorkflowRun('r1'),
  decideWorkflowStep: () => endpoints.decideWorkflowStep('r1', 's1', unread),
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
