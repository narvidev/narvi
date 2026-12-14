// The endpoints the demo does not answer yet, each with its reason. A call
// to one gets the server's error shape with status 501, which the screen
// renders as a failed request. __tests__/endpointCoverage.test.ts fails
// when an endpoints.ts function is neither answered by a route in
// ./server.ts nor listed here, when a listed one is in fact answered, and
// when a listed one does not get that 501.
import type { EndpointName } from './server'

const screen = (name: string) => `The ${name} is not faked yet: the demo's second part covers it.`

const REVIEW = screen('code review readout')
const RELEASE = screen('release review screen')
const PLAN = screen('plan mode screen')
const AUTOMATIONS = screen('automations screen')
const WORKFLOWS = screen('workflow editor')
const RUNS = screen('workflow runs view')
const SETTINGS = screen('settings screen')
const REPO_SETTINGS = screen('repository settings screen')
const ANALYTICS = screen('analytics screen')
const NO_SCREEN = 'No screen calls it yet, so nothing in the demo would reach it.'

export const NOT_FAKED_YET: Partial<Record<EndpointName, string>> = {
  createSession: 'No screen calls it: sessions start from Slack, Linear, GitHub, the MCP server or the API.',
  getSessionActivity: RUNS,
  getAutonomyFreeze: SETTINGS,
  postFreezeAutonomy: SETTINGS,
  postUnfreezeAutonomy: SETTINGS,
  getPlatformSwitches: SETTINGS,
  postTurnPlatformSwitchOff: SETTINGS,
  postClearPlatformSwitch: SETTINGS,
  getReviewReadout: REVIEW,
  retriggerReview: REVIEW,
  rebutReviewFinding: REVIEW,
  applySuggestion: REVIEW,
  listFalsePositivePatterns: REVIEW,
  retireFalsePositivePattern: REVIEW,
  getReleaseManifestReadout: RELEASE,
  blockReleaseComposition: RELEASE,
  acknowledgeReleaseComposition: RELEASE,
  unblockReleaseComposition: RELEASE,
  listPlans: PLAN,
  rejectPlan: PLAN,
  listAutomations: AUTOMATIONS,
  createAutomation: AUTOMATIONS,
  getAutomation: NO_SCREEN,
  listAutomationInvocations: AUTOMATIONS,
  pauseAutomation: NO_SCREEN,
  getAgentRuntimes: AUTOMATIONS,
  listMembers: SETTINGS,
  updateMemberRole: SETTINGS,
  linkMemberIdentity: NO_SCREEN,
  unlinkMemberIdentity: NO_SCREEN,
  listAuditLog: SETTINGS,
  getIntegrations: SETTINGS,
  getCapabilities: REPO_SETTINGS,
  startChatGPTLink: SETTINGS,
  getChatGPTLinkStatus: SETTINGS,
  unlinkChatGPTAccount: SETTINGS,
  listMyMCPAuthorizations: SETTINGS,
  revokeMyMCPAuthorization: SETTINGS,
  listMemberMCPAuthorizations: SETTINGS,
  revokeMemberMCPAuthorization: SETTINGS,
  listMCPClients: SETTINGS,
  createMCPClient: SETTINGS,
  deleteMCPClient: SETTINGS,
  disableMCPClient: SETTINGS,
  enableMCPClient: SETTINGS,
  listEnvironments: SETTINGS,
  listPromptTemplates: SETTINGS,
  previewIntentTemplate: SETTINGS,
  upsertIntentTemplate: SETTINGS,
  getRepoDigestScope: ANALYTICS,
  getReviewAnalytics: ANALYTICS,
  getPlatformAnalytics: ANALYTICS,
  getRepoSettings: REPO_SETTINGS,
  putRepoSettings: REPO_SETTINGS,
  putAutoApprovalSettings: REPO_SETTINGS,
  putAutoMergeToggle: REPO_SETTINGS,
  putAutoRetriggerReviewToggle: REPO_SETTINGS,
  putDescriptionAutofixToggle: REPO_SETTINGS,
  putReviewDepthConfig: REPO_SETTINGS,
  putReviewCostBudget: REPO_SETTINGS,
  getShadowLedger: REPO_SETTINGS,
  postActivateShadowLedger: REPO_SETTINGS,
  getRepoEntitlement: REPO_SETTINGS,
  postRevokeRepoEntitlement: REPO_SETTINGS,
  postRestoreRepoEntitlement: REPO_SETTINGS,
  listSandboxSecrets: SETTINGS,
  createSandboxSecret: SETTINGS,
  updateSandboxSecretValue: NO_SCREEN,
  deleteSandboxSecret: SETTINGS,
  listProviderCredentials: SETTINGS,
  createProviderCredential: SETTINGS,
  updateProviderCredentialValue: NO_SCREEN,
  deleteProviderCredential: SETTINGS,
  listCloudIdentityBindings: SETTINGS,
  createCloudIdentityBinding: SETTINGS,
  updateCloudIdentityBinding: NO_SCREEN,
  deleteCloudIdentityBinding: SETTINGS,
  getEnvironmentClusterBinding: NO_SCREEN,
  putEnvironmentClusterBinding: NO_SCREEN,
  deleteEnvironmentClusterBinding: NO_SCREEN,
  rotateCloudIdentitySigningKey: SETTINGS,
  getOpenCodeConfig: SETTINGS,
  putOpenCodeConfig: SETTINGS,
  deleteOpenCodeConfig: SETTINGS,
  listWorkflowDefinitions: WORKFLOWS,
  createWorkflowDefinition: WORKFLOWS,
  putWorkflowDefinition: WORKFLOWS,
  listWorkflowBindings: WORKFLOWS,
  putWorkflowBinding: WORKFLOWS,
  listSessionWorkflowRuns: RUNS,
  getWorkflowRun: RUNS,
  decideWorkflowStep: RUNS,
}
