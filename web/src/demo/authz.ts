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
  prompt_session: { allow: ['admin', 'maintainer'], allowIfOwned: ['member'] },
  approve_plan: { allow: ['admin', 'maintainer'], allowIfOwned: ['member'] },
  upload_to_session: { allow: ['admin', 'maintainer'], allowIfOwned: ['member'] },
  merge_pr: { allow: ['admin', 'maintainer'], allowIfOwned: ['member'] },
  manage_automations: { allow: ['admin', 'maintainer'], allowIfOwned: [] },
  manage_members: { allow: ['admin'], allowIfOwned: [] },
  manage_added_models: { allow: ['admin'], allowIfOwned: [] },
} as const satisfies Record<string, MatrixRow>

export type DemoAction = keyof typeof DEMO_AUTHZ_MATRIX

export const FORBIDDEN_MESSAGE = 'not authorized to perform this action'

export function demoAuthorize(role: DemoRole, action: DemoAction, ownedOrJoined: boolean): boolean {
  const row: MatrixRow = DEMO_AUTHZ_MATRIX[action]
  if (row.allow.includes(role)) return true
  return ownedOrJoined && row.allowIfOwned.includes(role)
}
