// repos.ts fakes the repository settings screen (technical plan §21,
// §26.7-§26.8, §30.6-§30.8, §4.1.2): each known repository's policy flags,
// each written by its own route under its own role row as the server splits
// them; the shadow ledger, with one repository still in shadow that can be
// made live and one whose unhandled shadow-era rows refuse it; and the
// repository entitlement, one repository already revoked. A repository the
// deployment never saw answers the server's 404.
import type { RepoEntitlement, RepoSettings, RevokeRepoEntitlementRequest, ShadowLedgerSummary, UpdateAutoApprovalSettingsRequest, UpdateReviewCostBudgetRequest, UpdateReviewDepthConfigRequest, UpdateRepoSettingsRequest } from '@narvi/contracts/rest-dtos'

import type { DemoAction } from './authz'
import { demoAuthorize, FORBIDDEN_MESSAGE } from './authz'
import { PERSONAS } from './personas'
import { body, caller, fail, forbidden, now, ok, reasonRefusal, route, type DemoRoute, type Reply, type RouteContext } from './routing'
import { SESSION_IDS } from './sessions'

const MINUTE = 60_000
const HOUR = 60 * MINUTE
const DAY = 24 * HOUR

/** Every repository the demo deployment knows: the ones its sessions and reviews name. */
export const KNOWN_REPOS = ['acme/payroll-api', 'acme/storefront-web', 'acme/billing-worker', 'acme/web-console', 'acme/narvi', 'acme/legacy-billing'] as const

const BLAST_TAGS: readonly NonNullable<RepoSettings['sensitiveBlastRadiusTags']>[number][] = ['auth', 'migrations', 'contracts', 'secrets', 'infra', 'public_api', 'data_layer', 'dependencies']
const DEPTH_MODES = ['auto', 'always_light', 'always_deep'] as const

function defaults(repoFullName: string): RepoSettings {
  return {
    repoFullName,
    blockOnHighRisk: false,
    sentinelAutofixEnabled: false,
    autoMergeEnabled: false,
    maxAutoApproveFilesChanged: null,
    sensitiveBlastRadiusTags: null,
    contradictionRateComputed: false,
    contradictionRatePercent: null,
    contradictionSampleSize: 4,
    autoRetriggerReviewEnabled: false,
    descriptionAutofixEnabled: false,
    reviewDepthMode: null,
    reviewDepthDeepPaths: null,
    reviewCostBudgetLightUsd: null,
    reviewCostBudgetDeepUsd: null,
    sessionSpendCapUsd: null,
  }
}

/** RepoState is the per-repository tables the demo holds: repo_settings, the shadow ledger, and repository entitlements. */
export class RepoState {
  readonly settings = new Map<string, RepoSettings>()
  readonly ledgers = new Map<string, ShadowLedgerSummary>()
  readonly entitlements = new Map<string, RepoEntitlement>()

  constructor(startMs: number) {
    const iso = (agoMs: number) => new Date(startMs - agoMs).toISOString()
    for (const repo of KNOWN_REPOS) {
      this.settings.set(repo, defaults(repo))
      this.entitlements.set(repo, { repoFullName: repo, revoked: false, revokedAt: null, revokedByUserId: null, revokedByDisplayName: null, reason: null })
      this.ledgers.set(repo, { repoFullName: repo, liveEgressEnabled: true, liveEgressPromotedAt: iso(60 * DAY), pendingShadowEraCount: 0, categories: [], totalCount: 0, llmSpendComputed: true, llmSpendUsd: 0, entries: [] })
    }
    this.settings.set('acme/payroll-api', {
      ...defaults('acme/payroll-api'),
      blockOnHighRisk: true,
      sentinelAutofixEnabled: true,
      autoMergeEnabled: true,
      maxAutoApproveFilesChanged: 12,
      sensitiveBlastRadiusTags: ['auth', 'migrations', 'secrets'],
      contradictionRateComputed: true,
      contradictionRatePercent: 7.5,
      contradictionSampleSize: 40,
      autoRetriggerReviewEnabled: true,
      descriptionAutofixEnabled: true,
      reviewDepthMode: 'auto',
      reviewDepthDeepPaths: ['migrations/**', 'internal/payout/**'],
      reviewCostBudgetLightUsd: 0.5,
      reviewCostBudgetDeepUsd: 3,
      sessionSpendCapUsd: 25,
    })
    this.settings.set('acme/storefront-web', { ...defaults('acme/storefront-web'), blockOnHighRisk: true, contradictionRateComputed: true, contradictionRatePercent: 12.5, contradictionSampleSize: 24, reviewDepthMode: 'always_deep', reviewDepthDeepPaths: null })
    this.ledgers.set('acme/storefront-web', {
      repoFullName: 'acme/storefront-web',
      liveEgressEnabled: false,
      liveEgressPromotedAt: null,
      pendingShadowEraCount: 0,
      categories: [
        { label: 'pull request comment', count: 9 },
        { label: 'formal review', count: 4 },
        { label: 'Slack message', count: 2 },
      ],
      totalCount: 15,
      llmSpendComputed: true,
      llmSpendUsd: 6.42,
      entries: [
        { source: 'scm_write', operation: 'create_review', category: 'formal review', target: 'acme/storefront-web#1187', sessionId: SESSION_IDS.review, createdAt: iso(25 * HOUR) },
        { source: 'scm_write', operation: 'create_review_comment', category: 'pull request comment', target: 'acme/storefront-web#1187', sessionId: SESSION_IDS.review, createdAt: iso(25 * HOUR) },
        { source: 'outbox', operation: 'slack_message', category: 'Slack message', target: '#storefront-reviews', sessionId: SESSION_IDS.review, createdAt: iso(25 * HOUR) },
        { source: 'scm_write', operation: 'create_review', category: 'formal review', target: 'acme/storefront-web#1183', sessionId: null, createdAt: iso(3 * DAY) },
      ],
    })
    this.ledgers.set('acme/billing-worker', { repoFullName: 'acme/billing-worker', liveEgressEnabled: false, liveEgressPromotedAt: null, pendingShadowEraCount: 2, categories: [{ label: 'pull request comment', count: 3 }], totalCount: 3, llmSpendComputed: false, llmSpendUsd: null, entries: [] })
    this.entitlements.set('acme/legacy-billing', { repoFullName: 'acme/legacy-billing', revoked: true, revokedAt: iso(26 * HOUR), revokedByUserId: PERSONAS.admin.id, revokedByDisplayName: PERSONAS.admin.displayName, reason: 'Archived: no new sessions on it.' })
  }
}

/** knownRepo is resolveKnownRepo: the repository a route names, or the server's 404 for one it never saw. */
function knownRepo(ctx: RouteContext): string | Reply<never> {
  const repo = `${ctx.params.owner}/${ctx.params.repo}`
  return ctx.backend.repos.settings.has(repo) ? repo : fail(404, 'repo not found')
}

/** The actions any one of which lets a caller read the settings screen (GetRepoSettings' authorizeAny). */
const READ_ANY: readonly DemoAction[] = ['configure_block_on_high_risk', 'configure_auto_approve', 'toggle_auto_merge', 'toggle_auto_retrigger_review', 'toggle_description_autofix', 'configure_review_depth', 'configure_review_cost_budget', 'set_session_spend_cap']

/** settingsWrite runs one group's write: the server's 403 for a role not allowed every action the group needs, 404 for an unknown repository, then write. */
function settingsWrite(ctx: RouteContext, actions: readonly DemoAction[], write: (s: RepoSettings) => Reply<never> | null): Reply<RepoSettings> {
  for (const action of actions) {
    const refused = forbidden(ctx, action)
    if (refused) return refused
  }
  const repo = knownRepo(ctx)
  if (typeof repo !== 'string') return repo
  const s = ctx.backend.repos.settings.get(repo)
  if (!s) return fail(404, 'repo not found')
  const problem = write(s)
  return problem ?? ok({ ...s })
}

function toggle(ctx: RouteContext, action: DemoAction, field: 'autoMergeEnabled' | 'autoRetriggerReviewEnabled' | 'descriptionAutofixEnabled'): Reply<RepoSettings> {
  return settingsWrite(ctx, [action], (s) => {
    const enabled = body<{ enabled: boolean }>(ctx).enabled
    if (typeof enabled !== 'boolean') return fail(400, 'malformed request body')
    s[field] = enabled
    return null
  })
}

function ledgerOf(ctx: RouteContext, action: DemoAction): ShadowLedgerSummary | Reply<never> {
  const refused = forbidden(ctx, action)
  if (refused) return refused
  const repo = knownRepo(ctx)
  if (typeof repo !== 'string') return repo
  return ctx.backend.repos.ledgers.get(repo) ?? fail(404, 'repo not found')
}

function isLedger(value: ShadowLedgerSummary | Reply<never>): value is ShadowLedgerSummary {
  return 'liveEgressEnabled' in value
}

function entitlementOf(ctx: RouteContext): RepoEntitlement | Reply<never> {
  const refused = forbidden(ctx, 'manage_repo_entitlement')
  if (refused) return refused
  const repo = knownRepo(ctx)
  if (typeof repo !== 'string') return repo
  return ctx.backend.repos.entitlements.get(repo) ?? fail(404, 'repo not found')
}

function isEntitlement(value: RepoEntitlement | Reply<never>): value is RepoEntitlement {
  return 'revoked' in value
}

export const REPO_ROUTES: readonly DemoRoute[] = [
  route('getRepoSettings', 'GET', '/api/repos/:owner/:repo/settings', (ctx) => {
    if (!READ_ANY.some((action) => demoAuthorize(caller(ctx).role, action, false))) return fail(403, FORBIDDEN_MESSAGE)
    const repo = knownRepo(ctx)
    if (typeof repo !== 'string') return repo
    const s = ctx.backend.repos.settings.get(repo)
    return s ? ok({ ...s }) : fail(404, 'repo not found')
  }),
  route('putRepoSettings', 'PUT', '/api/repos/:owner/:repo/settings', (ctx) =>
    settingsWrite(ctx, ['configure_block_on_high_risk', 'toggle_sentinel_auto_fix'], (s) => {
      const req = body<UpdateRepoSettingsRequest>(ctx)
      if (typeof req.blockOnHighRisk !== 'boolean') return fail(400, 'malformed request body')
      s.blockOnHighRisk = req.blockOnHighRisk
      if (typeof req.sentinelAutofixEnabled === 'boolean') s.sentinelAutofixEnabled = req.sentinelAutofixEnabled
      return null
    }),
  ),
  route('putAutoApprovalSettings', 'PUT', '/api/repos/:owner/:repo/auto-approval-settings', (ctx) =>
    settingsWrite(ctx, ['configure_auto_approve'], (s) => {
      const req = body<UpdateAutoApprovalSettingsRequest>(ctx)
      const max = req.maxAutoApproveFilesChanged ?? null
      if (max !== null && (!Number.isInteger(max) || max < 1)) return fail(400, 'maxAutoApproveFilesChanged must be a positive integer, or null for the engine default')
      const tags = req.sensitiveBlastRadiusTags ?? null
      if (tags !== null && tags.some((t) => !BLAST_TAGS.includes(t))) return fail(400, 'sensitiveBlastRadiusTags holds an unknown tag')
      s.maxAutoApproveFilesChanged = max
      s.sensitiveBlastRadiusTags = tags
      return null
    }),
  ),
  route('putAutoMergeToggle', 'PUT', '/api/repos/:owner/:repo/auto-merge', (ctx) => toggle(ctx, 'toggle_auto_merge', 'autoMergeEnabled')),
  route('putAutoRetriggerReviewToggle', 'PUT', '/api/repos/:owner/:repo/auto-retrigger-review', (ctx) => toggle(ctx, 'toggle_auto_retrigger_review', 'autoRetriggerReviewEnabled')),
  route('putDescriptionAutofixToggle', 'PUT', '/api/repos/:owner/:repo/description-autofix', (ctx) => toggle(ctx, 'toggle_description_autofix', 'descriptionAutofixEnabled')),
  route('putReviewDepthConfig', 'PUT', '/api/repos/:owner/:repo/review-depth', (ctx) =>
    settingsWrite(ctx, ['configure_review_depth'], (s) => {
      const req = body<UpdateReviewDepthConfigRequest>(ctx)
      const mode = req.mode ?? null
      if (mode !== null && !(DEPTH_MODES as readonly string[]).includes(mode)) return fail(400, 'mode must be one of auto/always_light/always_deep, or omitted/null')
      s.reviewDepthMode = mode
      s.reviewDepthDeepPaths = req.deepPaths ?? null
      return null
    }),
  ),
  route('putReviewCostBudget', 'PUT', '/api/repos/:owner/:repo/review-cost-budget', (ctx) =>
    settingsWrite(ctx, ['configure_review_cost_budget'], (s) => {
      const req = body<UpdateReviewCostBudgetRequest>(ctx)
      const light = req.lightUsd ?? null
      const deep = req.deepUsd ?? null
      if ((light !== null && light <= 0) || (deep !== null && deep <= 0)) {
        return fail(400, "lightUsd and deepUsd must be positive (zero would collide with the built-in 'no ceiling configured' sentinel and silently mean unlimited), or null to use the built-in default")
      }
      s.reviewCostBudgetLightUsd = light
      s.reviewCostBudgetDeepUsd = deep
      return null
    }),
  ),
  route('getShadowLedger', 'GET', '/api/repos/:owner/:repo/shadow-ledger', (ctx) => {
    const ledger = ledgerOf(ctx, 'view_shadow_ledger')
    return isLedger(ledger) ? ok({ ...ledger, categories: [...ledger.categories], entries: [...ledger.entries] }) : ledger
  }),
  route('postActivateShadowLedger', 'POST', '/api/repos/:owner/:repo/shadow-ledger/activate', (ctx) => {
    const ledger = ledgerOf(ctx, 'activate_shadow_ledger')
    if (!isLedger(ledger)) return ledger
    if (ledger.pendingShadowEraCount > 0) return fail(409, `shadowoperator: ${ledger.pendingShadowEraCount} unhandled shadow-era row(s) remain for ${ledger.repoFullName}; wait for them to resolve into the ledger before activating`)
    if (!ledger.liveEgressEnabled) {
      ledger.liveEgressEnabled = true
      ledger.liveEgressPromotedAt = now(ctx)
      ctx.backend.audit(caller(ctx).id, 'shadow_ledger.activated', 'repo', ledger.repoFullName, {})
    }
    return ok({ ...ledger, categories: [...ledger.categories], entries: [...ledger.entries] })
  }),
  route('getRepoEntitlement', 'GET', '/api/repos/:owner/:repo/entitlement', (ctx) => {
    const e = entitlementOf(ctx)
    return isEntitlement(e) ? ok({ ...e }) : e
  }),
  route('postRevokeRepoEntitlement', 'POST', '/api/repos/:owner/:repo/entitlement/revoke', (ctx) => {
    const e = entitlementOf(ctx)
    if (!isEntitlement(e)) return e
    const reason = body<RevokeRepoEntitlementRequest>(ctx).reason
    const bad = reasonRefusal(reason)
    if (bad) return bad
    if (e.revoked) return fail(409, 'repository entitlement is already revoked')
    const me = caller(ctx)
    Object.assign(e, { revoked: true, revokedAt: now(ctx), revokedByUserId: me.id, revokedByDisplayName: me.displayName, reason: String(reason).trim() })
    ctx.backend.audit(me.id, 'repo_entitlement.revoked', 'repo', e.repoFullName, { reason: e.reason })
    return ok({ ...e })
  }),
  route('postRestoreRepoEntitlement', 'POST', '/api/repos/:owner/:repo/entitlement/restore', (ctx) => {
    const e = entitlementOf(ctx)
    if (!isEntitlement(e)) return e
    if (!e.revoked) return fail(409, 'repository entitlement is not revoked')
    Object.assign(e, { revoked: false, revokedAt: null, revokedByUserId: null, revokedByDisplayName: null, reason: null })
    ctx.backend.audit(caller(ctx).id, 'repo_entitlement.restored', 'repo', e.repoFullName, {})
    return ok({ ...e })
  }),
]

/** The repositories every analytics read answers for: the known ones. */
export function isKnownRepo(ctx: RouteContext, repoFullName: string): boolean {
  return ctx.backend.repos.settings.has(repoFullName)
}
