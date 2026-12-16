// platform.ts fakes Settings > General and the platform-wide reads beside
// it: the autonomy freeze (technical plan §40.2, which the decision inbox
// banner reads too), the platform switches with their runtime offs, the
// ingress integrations, the caller's ChatGPT link (a device flow the demo
// completes on its own clock, since no one can sign in to a provider from
// here), the licensed capabilities (none installed, as in an open-source
// build), and the prompt templates with their preview. Every write is the
// administrator's the server's role rows name, refused to anyone else with
// its 403, and audited as the server audits it.
import type { AutonomyFreeze, CapabilitiesResponse, ChatGPTLinkStatus, Integration, PlatformSwitch, PlatformSwitches, PreviewIntentTemplateRequest, PromptTemplate, UpsertIntentTemplateRequest } from '@narvi/contracts/rest-dtos'

import { PERSONAS } from './personas'
import { body, caller, fail, forbidden, noContent, now, ok, reasonRefusal, route, type DemoRoute, type RouteContext } from './routing'

const MINUTE = 60_000
const HOUR = 60 * MINUTE
const DAY = 24 * HOUR

type SwitchName = PlatformSwitch['name']

/** Every switch, in the server's display order (platformswitch.All). */
const SWITCHES: readonly SwitchName[] = ['ingress_slack', 'ingress_linear', 'ingress_github', 'outbound_github', 'mcp', 'mcp_cimd', 'mcp_dcr']
/** A switch reads off while one of these is off (platformswitch.impliedBy): GitHub ingress, while outbound GitHub is. */
const IMPLIED_BY: Partial<Record<SwitchName, SwitchName[]>> = { ingress_github: ['outbound_github'] }
/** The switches an administrator may change at runtime (platformswitch.Writable): every one but dynamic client registration. */
const WRITABLE = new Set<SwitchName>(['ingress_slack', 'ingress_linear', 'ingress_github', 'outbound_github', 'mcp', 'mcp_cimd'])
/** The switches this demo deployment's environment configures on: dynamic client registration is left off. */
const CONFIGURED = new Set<SwitchName>(['ingress_slack', 'ingress_linear', 'ingress_github', 'outbound_github', 'mcp', 'mcp_cimd'])

/** The one template whose text may name a variable (httpapi's knownTemplateVars). */
const INTENT_CLASSIFIER = 'intent_classifier_system'
const KNOWN_TEMPLATE_VARS: Readonly<Record<string, readonly string[]>> = { [INTENT_CLASSIFIER]: ['surface'] }
const PLACEHOLDER = /\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}/g

interface SwitchOff {
  at: string
  byUserId: string
  reason: string
}

interface ChatGPTLink {
  status: ChatGPTLinkStatus['status']
  startedAtMs: number
}

/** How long after "Connect" the demo's device flow reads as linked: the time a person would take to enter the code elsewhere. */
const CHATGPT_LINK_COMPLETES_AFTER_MS = 12_000

/** PlatformState is the platform-wide settings the demo holds. */
export class PlatformState {
  freeze: AutonomyFreeze = { frozen: false, frozenAt: null, frozenByUserId: null, frozenByDisplayName: null, reason: null }
  readonly offs = new Map<SwitchName, SwitchOff>()
  readonly chatgpt = new Map<string, ChatGPTLink>()
  readonly templates: PromptTemplate[]
  private readonly startMs: number

  constructor(startMs: number) {
    this.startMs = startMs
    const iso = (agoMs: number) => new Date(startMs - agoMs).toISOString()
    this.offs.set('ingress_linear', { at: iso(3 * DAY), byUserId: PERSONAS.admin.id, reason: 'Linear redelivers every webhook of the last day after their incident: off until the queue drains.' })
    this.chatgpt.set(PERSONAS.maintainer.id, { status: 'linked', startedAtMs: startMs - 10 * DAY })
    this.templates = [
      {
        name: INTENT_CLASSIFIER,
        template:
          'You sort one request that arrived through {{surface}} into exactly one lane: review (a pull request to read), request (code to change), or plan (a change to propose before any code). Answer with the lane and one sentence saying why.',
        updatedAt: iso(14 * DAY),
      },
      { name: 'review_digest_footer', template: 'Reviewed by Narvi. Reply to a finding to rebut it; a maintainer can re-run the review from the session.', updatedAt: iso(40 * DAY) },
    ]
  }

  /** switches is GET /api/platform-switches: each switch's environment value, its runtime off, and whether it is on. */
  switches(): PlatformSwitches {
    return {
      switches: SWITCHES.map((name) => {
        const off = this.offs.get(name)
        const impliedOffBy = (IMPLIED_BY[name] ?? []).find((other) => this.offs.has(other)) ?? null
        const configured = CONFIGURED.has(name)
        const by = off ? Object.values(PERSONAS).find((p) => p.id === off.byUserId) : undefined
        return {
          name,
          configured,
          turnedOff: off !== undefined,
          effective: configured && off === undefined && impliedOffBy === null,
          impliedOffBy,
          turnedOffAt: off?.at ?? null,
          turnedOffByUserId: off?.byUserId ?? null,
          turnedOffByDisplayName: by?.displayName ?? null,
          reason: off?.reason ?? null,
        }
      }),
    }
  }

  /** chatgptStatus is the caller's link at nowMs: a pending device flow reads linked once a person would have entered the code. */
  chatgptStatus(userId: string, nowMs: number): ChatGPTLinkStatus {
    const link = this.chatgpt.get(userId)
    if (!link) return { status: 'unlinked', verificationUrl: null, userCode: null, expiresAt: null }
    if (link.status === 'pending' && nowMs - link.startedAtMs >= CHATGPT_LINK_COMPLETES_AFTER_MS) link.status = 'linked'
    if (link.status !== 'pending') return { status: link.status, verificationUrl: null, userCode: null, expiresAt: null }
    return { status: 'pending', verificationUrl: 'https://auth.example/device', userCode: 'ACME-4821', expiresAt: new Date(link.startedAtMs + 15 * MINUTE).toISOString() }
  }

  integrations(): Integration[] {
    const iso = (agoMs: number) => new Date(this.startMs - agoMs).toISOString()
    return [
      { surface: 'slack', configured: true, lastInboundAt: iso(14 * MINUTE), lastOutboundAt: iso(9 * HOUR), lastOutboundStatus: 'dead_letter', lastOutboundError: 'channel_not_found: the channel was archived' },
      { surface: 'linear', configured: true, lastInboundAt: iso(3 * DAY), lastOutboundAt: iso(3 * DAY), lastOutboundStatus: 'delivered', lastOutboundError: null },
      { surface: 'github', configured: true, lastInboundAt: iso(2 * MINUTE), lastOutboundAt: iso(6 * MINUTE), lastOutboundStatus: 'delivered', lastOutboundError: null },
    ]
  }
}

function switchWrite(ctx: RouteContext): SwitchName | ReturnType<typeof fail> {
  const refused = forbidden(ctx, 'manage_platform_switches')
  if (refused) return refused
  const name = SWITCHES.find((s) => s === ctx.params.switchName)
  if (!name) return fail(404, 'unknown platform switch')
  if (!WRITABLE.has(name)) return fail(409, 'this platform switch cannot be changed at runtime yet')
  return name
}

function isSwitch(value: SwitchName | ReturnType<typeof fail>): value is SwitchName {
  return typeof value === 'string'
}

const CAPABILITIES: CapabilitiesResponse = {
  gatekeeperInstalled: false,
  licenseExpiresAt: null,
  capabilities: [
    { name: 'organization_governance', state: 'not_installed' },
    { name: 'compliance', state: 'not_installed' },
    { name: 'knowledge_retrieval', state: 'not_installed' },
  ],
}

/** placeholders is every variable a template's text names, in order, once each. */
function placeholders(template: string): string[] {
  return [...new Set([...template.matchAll(PLACEHOLDER)].map((m) => m[1] ?? ''))]
}

/** templateRefusal is intent.ValidateTemplate's 400: a variable the template's name does not allow. */
function templateRefusal(name: string, template: string): string | null {
  const allowed = KNOWN_TEMPLATE_VARS[name] ?? []
  const unknown = placeholders(template).filter((v) => !allowed.includes(v))
  return unknown.length === 0 ? null : `intent: template references unknown placeholder(s): ${unknown.join(', ')}`
}

export const PLATFORM_ROUTES: readonly DemoRoute[] = [
  route('getAutonomyFreeze', 'GET', '/api/autonomy', (ctx) => ok({ ...ctx.backend.platform.freeze })),
  route('postFreezeAutonomy', 'POST', '/api/autonomy/freeze', (ctx) => {
    const refused = forbidden(ctx, 'manage_autonomy_freeze')
    if (refused) return refused
    const reason = body<{ reason: string }>(ctx).reason
    const bad = reasonRefusal(reason)
    if (bad) return bad
    const p = ctx.backend.platform
    if (p.freeze.frozen) return fail(409, 'autonomy is already frozen')
    const me = caller(ctx)
    p.freeze = { frozen: true, frozenAt: now(ctx), frozenByUserId: me.id, frozenByDisplayName: me.displayName, reason: String(reason).trim() }
    ctx.backend.audit(me.id, 'autonomy.frozen', 'autonomy', 'platform', { reason: p.freeze.reason })
    return ok({ ...p.freeze })
  }),
  route('postUnfreezeAutonomy', 'POST', '/api/autonomy/unfreeze', (ctx) => {
    const refused = forbidden(ctx, 'manage_autonomy_freeze')
    if (refused) return refused
    const p = ctx.backend.platform
    if (!p.freeze.frozen) return fail(409, 'autonomy is not frozen')
    p.freeze = { frozen: false, frozenAt: null, frozenByUserId: null, frozenByDisplayName: null, reason: null }
    ctx.backend.audit(caller(ctx).id, 'autonomy.unfrozen', 'autonomy', 'platform', {})
    return ok({ ...p.freeze })
  }),
  route('getPlatformSwitches', 'GET', '/api/platform-switches', (ctx) => ok(ctx.backend.platform.switches())),
  route('postTurnPlatformSwitchOff', 'POST', '/api/platform-switches/:switchName/off', (ctx) => {
    const name = switchWrite(ctx)
    if (!isSwitch(name)) return name
    const reason = body<{ reason: string }>(ctx).reason
    const bad = reasonRefusal(reason)
    if (bad) return bad
    const p = ctx.backend.platform
    if (p.offs.has(name)) return fail(409, 'this platform switch is already off')
    const me = caller(ctx)
    p.offs.set(name, { at: now(ctx), byUserId: me.id, reason: String(reason).trim() })
    ctx.backend.audit(me.id, 'platform_switch.turned_off', 'platform_switch', name, { reason: String(reason).trim() })
    return ok(p.switches())
  }),
  route('postClearPlatformSwitch', 'POST', '/api/platform-switches/:switchName/clear', (ctx) => {
    const name = switchWrite(ctx)
    if (!isSwitch(name)) return name
    const p = ctx.backend.platform
    if (!p.offs.has(name)) return fail(409, 'this platform switch is not off')
    p.offs.delete(name)
    ctx.backend.audit(caller(ctx).id, 'platform_switch.cleared', 'platform_switch', name, {})
    return ok(p.switches())
  }),
  route('getIntegrations', 'GET', '/api/integrations', (ctx) => {
    const refused = forbidden(ctx, 'manage_integrations')
    if (refused) return refused
    return ok({ integrations: ctx.backend.platform.integrations() })
  }),
  route('getCapabilities', 'GET', '/api/capabilities', () => ok({ ...CAPABILITIES, capabilities: [...CAPABILITIES.capabilities] })),
  route('getChatGPTLinkStatus', 'GET', '/api/me/chatgpt-link', (ctx) => {
    const refused = forbidden(ctx, 'link_chatgpt_account', true)
    if (refused) return refused
    return ok(ctx.backend.platform.chatgptStatus(caller(ctx).id, ctx.backend.scheduler.now()))
  }),
  route('startChatGPTLink', 'POST', '/api/me/chatgpt-link', (ctx) => {
    const refused = forbidden(ctx, 'link_chatgpt_account', true)
    if (refused) return refused
    const me = caller(ctx)
    const p = ctx.backend.platform
    const nowMs = ctx.backend.scheduler.now()
    // A still-live attempt is reused, as the server reuses it.
    if (p.chatgptStatus(me.id, nowMs).status !== 'pending') p.chatgpt.set(me.id, { status: 'pending', startedAtMs: nowMs })
    return ok(p.chatgptStatus(me.id, nowMs))
  }),
  route('unlinkChatGPTAccount', 'DELETE', '/api/me/chatgpt-link', (ctx) => {
    const refused = forbidden(ctx, 'link_chatgpt_account', true)
    if (refused) return refused
    ctx.backend.platform.chatgpt.delete(caller(ctx).id)
    return noContent()
  }),
  route('listPromptTemplates', 'GET', '/api/intent-templates', (ctx) => {
    const refused = forbidden(ctx, 'activate_prompt_template')
    if (refused) return refused
    return ok({ promptTemplates: [...ctx.backend.platform.templates].sort((a, b) => a.name.localeCompare(b.name)).map((t) => ({ ...t })) })
  }),
  route('previewIntentTemplate', 'POST', '/api/intent-templates/preview', (ctx) => {
    const refused = forbidden(ctx, 'activate_prompt_template')
    if (refused) return refused
    const req = body<PreviewIntentTemplateRequest>(ctx)
    if (typeof req.name !== 'string' || req.name === '') return fail(400, 'name is required')
    const template = typeof req.template === 'string' ? req.template : ''
    const problem = templateRefusal(req.name, template)
    if (problem) return fail(400, problem)
    const vars = req.vars ?? {}
    const missing = placeholders(template).filter((v) => !(v in vars)).sort()
    if (missing.length > 0) return fail(400, `intent: template references unknown placeholder(s): ${missing.join(', ')}`)
    return ok({ assembled: template.replace(PLACEHOLDER, (_m, v: string) => vars[v] ?? '') })
  }),
  route('upsertIntentTemplate', 'POST', '/api/intent-templates', (ctx) => {
    const refused = forbidden(ctx, 'activate_prompt_template')
    if (refused) return refused
    const req = body<UpsertIntentTemplateRequest>(ctx)
    if (typeof req.name !== 'string' || req.name === '') return fail(400, 'name is required')
    const template = typeof req.template === 'string' ? req.template : ''
    const problem = templateRefusal(req.name, template)
    if (problem) return fail(400, problem)
    const templates = ctx.backend.platform.templates
    const row = { name: req.name, template, updatedAt: now(ctx) }
    const i = templates.findIndex((t) => t.name === req.name)
    if (i >= 0) templates[i] = row
    else templates.push(row)
    return ok({ ...row })
  }),
]
