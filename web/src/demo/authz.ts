// The rows of the server's role matrix (internal/domain/authz/authorize.go)
// the faked routes enforce, copied as they stand there: a role in `allow`
// may act on anything, a role in `allowIfOwned` only on a session it
// created or joined. A refusal answers what httpapi's authorize helper
// writes, 403 "not authorized to perform this action", so the screens show
// their shipped refusal.
import type { DemoRole } from './personas'

interface MatrixRow {
  allow: readonly DemoRole[]
  allowIfOwned: readonly DemoRole[]
}

export const DEMO_AUTHZ_MATRIX = {
  view_sessions: { allow: ['admin', 'maintainer', 'member', 'viewer'], allowIfOwned: [] },
  view_own_profile: { allow: ['admin', 'maintainer', 'member', 'viewer'], allowIfOwned: [] },
  revoke_own_mcp_authorization: { allow: ['admin', 'maintainer', 'member', 'viewer'], allowIfOwned: [] },
  create_session: { allow: ['admin', 'maintainer', 'member'], allowIfOwned: [] },
  prompt_session: { allow: ['admin', 'maintainer'], allowIfOwned: ['member'] },
  stop_session: { allow: ['admin', 'maintainer'], allowIfOwned: ['member'] },
  approve_plan: { allow: ['admin', 'maintainer'], allowIfOwned: ['member'] },
  decide_workflow_step: { allow: ['admin', 'maintainer'], allowIfOwned: ['member'] },
  upload_to_session: { allow: ['admin', 'maintainer'], allowIfOwned: ['member'] },
  merge_pr: { allow: ['admin', 'maintainer'], allowIfOwned: ['member'] },
  link_chatgpt_account: { allow: ['admin', 'maintainer'], allowIfOwned: ['member'] },
  manage_automations: { allow: ['admin', 'maintainer'], allowIfOwned: [] },
  manage_environments: { allow: ['admin', 'maintainer'], allowIfOwned: [] },
  manage_repo_secrets: { allow: ['admin', 'maintainer'], allowIfOwned: [] },
  manage_env_secrets: { allow: ['admin', 'maintainer'], allowIfOwned: [] },
  manage_workflow_definitions: { allow: ['admin', 'maintainer'], allowIfOwned: [] },
  manage_cloud_identity_bindings: { allow: ['admin', 'maintainer'], allowIfOwned: [] },
  manage_cluster_bindings: { allow: ['admin', 'maintainer'], allowIfOwned: [] },
  edit_review_verdict: { allow: ['admin', 'maintainer'], allowIfOwned: [] },
  retrigger_review: { allow: ['admin', 'maintainer'], allowIfOwned: [] },
  configure_auto_approve: { allow: ['admin', 'maintainer'], allowIfOwned: [] },
  manage_false_positive_patterns: { allow: ['admin', 'maintainer'], allowIfOwned: [] },
  manage_integrations: { allow: ['admin'], allowIfOwned: [] },
  manage_global_secrets: { allow: ['admin'], allowIfOwned: [] },
  manage_cloud_identity_keys: { allow: ['admin'], allowIfOwned: [] },
  activate_prompt_template: { allow: ['admin'], allowIfOwned: [] },
  manage_members: { allow: ['admin'], allowIfOwned: [] },
  toggle_sentinel_auto_fix: { allow: ['admin'], allowIfOwned: [] },
  configure_block_on_high_risk: { allow: ['admin'], allowIfOwned: [] },
  toggle_auto_merge: { allow: ['admin'], allowIfOwned: [] },
  activate_workflow_binding: { allow: ['admin'], allowIfOwned: [] },
  toggle_auto_retrigger_review: { allow: ['admin'], allowIfOwned: [] },
  toggle_description_autofix: { allow: ['admin'], allowIfOwned: [] },
  configure_review_depth: { allow: ['admin'], allowIfOwned: [] },
  configure_review_cost_budget: { allow: ['admin'], allowIfOwned: [] },
  set_session_spend_cap: { allow: ['admin'], allowIfOwned: [] },
  acknowledge_release_composition: { allow: ['admin'], allowIfOwned: [] },
  unblock_release_composition: { allow: ['admin'], allowIfOwned: [] },
  view_shadow_ledger: { allow: ['admin'], allowIfOwned: [] },
  activate_shadow_ledger: { allow: ['admin'], allowIfOwned: [] },
  manage_repo_entitlement: { allow: ['admin'], allowIfOwned: [] },
  manage_autonomy_freeze: { allow: ['admin'], allowIfOwned: [] },
  manage_platform_switches: { allow: ['admin'], allowIfOwned: [] },
  manage_added_models: { allow: ['admin'], allowIfOwned: [] },
  manage_model_router: { allow: ['admin'], allowIfOwned: [] },
} as const satisfies Record<string, MatrixRow>

export type DemoAction = keyof typeof DEMO_AUTHZ_MATRIX

export const FORBIDDEN_MESSAGE = 'not authorized to perform this action'

export function demoAuthorize(role: DemoRole, action: DemoAction, ownedOrJoined: boolean): boolean {
  const row: MatrixRow = DEMO_AUTHZ_MATRIX[action]
  if (row.allow.includes(role)) return true
  return ownedOrJoined && row.allowIfOwned.includes(role)
}
