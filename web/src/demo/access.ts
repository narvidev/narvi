// access.ts fakes Settings > Members & access and the connected MCP apps
// (technical plan §13.2-§13.3, §43.15-§43.18): the members with their roles
// and linked identities, the audit log every administrator action of the
// demo writes to, each person's connected MCP clients, and the clients an
// administrator registered. A role change applies at once, the signed-in
// persona's own included, and the last administrator cannot be demoted,
// as on the server. No token exists anywhere: the server holds hashes only.
import type { AuditLogEntry, CreateMCPClientRequest, LinkMemberIdentityRequest, MCPAuthorization, MCPClient, Member, PendingLinkPrompt, UpdateMemberRoleRequest } from '@narvi/contracts/rest-dtos'

import { SECOND_ADMIN } from './models'
import { DEMO_ROLES, PERSONAS } from './personas'
import { body, caller, fail, forbidden, noContent, now, ok, route, type DemoRoute, type RouteContext } from './routing'

const MINUTE = 60_000
const HOUR = 60 * MINUTE
const DAY = 24 * HOUR

const PROVIDERS: readonly Member['identities'][number]['provider'][] = ['github', 'slack', 'linear', 'google', 'oidc']

/** AuditEntry is one audit_log row before it is answered: the demo dates it on its own clock. */
type AuditEntry = AuditLogEntry

/** AccessState is who may sign in and what they connected: members, pending link prompts, the audit log, MCP clients and authorizations. */
export class AccessState {
  readonly members: Member[]
  readonly pendingLinkPrompts: PendingLinkPrompt[]
  readonly auditLog: AuditEntry[] = []
  readonly clients: MCPClient[]
  readonly authorizations: (MCPAuthorization & { userId: string })[]
  private auditSeq = 0

  constructor(startMs: number) {
    const iso = (agoMs: number) => new Date(startMs - agoMs).toISOString()
    const withIdentity = (m: Member, id: string, provider: Member['identities'][number]['provider'], externalId: string, agoMs: number): Member => ({
      ...m,
      identities: [...m.identities, { id, provider, externalId, linkedVia: provider === 'slack' ? 'auto_email' : 'admin', createdAt: iso(agoMs) }],
    })
    this.members = [
      withIdentity(PERSONAS.admin, '1d0a0011-0000-4000-8000-0000000000b1', 'slack', 'U04MAYAOK', 80 * DAY),
      withIdentity(PERSONAS.maintainer, '1d0a0012-0000-4000-8000-0000000000c1', 'linear', 'tomas-reyes', 40 * DAY),
      withIdentity(PERSONAS.member, '1d0a0013-0000-4000-8000-0000000000b1', 'slack', 'U07PRIYAN', 20 * DAY),
      PERSONAS.viewer,
      SECOND_ADMIN,
      { id: 'f8c6b7a9-6a7b-4c8d-9e95-0f1a2b3c4d06', email: 'sam-kowalski@acme.example', displayName: 'Sam Kowalski', role: 'member', disabled: true, createdAt: iso(200 * DAY), identities: [] },
    ]
    this.pendingLinkPrompts = [{ provider: 'linear', externalId: 'jonas-berg', expiresAt: new Date(startMs + 5 * DAY).toISOString(), createdAt: iso(2 * DAY) }]
    this.clients = [
      { id: '4c2e8a01-0001-4d3b-9a7c-1e5f2b8d4a01', clientId: 'narvi-acme-cli', clientName: 'Acme CLI', kind: 'preregistered', redirectUris: ['http://127.0.0.1:33418/callback'], clientUri: null, createdAt: iso(90 * DAY), disabledAt: null },
      { id: '4c2e8a02-0002-4d3b-9a7c-1e5f2b8d4a02', clientId: 'dcr-7f3a91c2', clientName: 'Workbench desktop', kind: 'dynamic', redirectUris: ['http://localhost:7777/oauth/callback'], clientUri: null, createdAt: iso(12 * DAY), disabledAt: null },
      { id: '4c2e8a03-0003-4d3b-9a7c-1e5f2b8d4a03', clientId: 'https://notebook.example/client.json', clientName: 'Notebook agent', kind: 'metadata_document', redirectUris: ['https://notebook.example/oauth/callback'], clientUri: 'https://notebook.example', createdAt: iso(30 * DAY), disabledAt: iso(4 * DAY) },
    ]
    const grant = (n: number, userId: string, client: MCPClient, createdAgo: number, usedAgo: number | null, scopes: string[]): MCPAuthorization & { userId: string } => ({
      id: `5d3f9b0${n}-000${n}-4e4c-8b8d-2f6a3c9e5b0${n}`,
      userId,
      clientId: client.clientId,
      clientName: client.clientName,
      clientKind: client.kind,
      scopes,
      createdAt: iso(createdAgo),
      expiresAt: new Date(startMs - createdAgo + 90 * DAY).toISOString(),
      lastUsedAt: usedAgo === null ? null : iso(usedAgo),
    })
    const [cli, desktop, notebook] = this.clients as [MCPClient, MCPClient, MCPClient]
    this.authorizations = [
      grant(1, PERSONAS.admin.id, cli, 40 * DAY, 25 * MINUTE, ['mcp:read', 'mcp:write']),
      grant(2, PERSONAS.admin.id, notebook, 28 * DAY, 5 * DAY, ['mcp:read']),
      grant(3, PERSONAS.maintainer.id, desktop, 12 * DAY, 3 * HOUR, ['mcp:read', 'mcp:write']),
      grant(4, PERSONAS.member.id, cli, 9 * DAY, 2 * DAY, ['mcp:read', 'mcp:write']),
      grant(5, PERSONAS.viewer.id, desktop, 6 * DAY, null, ['mcp:read']),
    ]
    const seed = (agoMs: number, actor: string | null, action: string, resourceType: string, resourceId: string, detail: Record<string, unknown>) => this.record(iso(agoMs), actor, action, resourceType, resourceId, detail)
    seed(80 * DAY, null, 'member.created', 'member', PERSONAS.viewer.id, { via: 'oidc_first_sign_in' })
    seed(30 * DAY, PERSONAS.admin.id, 'member.role_changed', 'member', PERSONAS.maintainer.id, { from: 'member', to: 'maintainer' })
    seed(20 * DAY, PERSONAS.admin.id, 'member.disabled', 'member', 'f8c6b7a9-6a7b-4c8d-9e95-0f1a2b3c4d06', {})
    seed(6 * DAY, SECOND_ADMIN.id, 'autonomy.frozen', 'autonomy', 'platform', { reason: 'Provider outage: hold every automatic merge until it is over.' })
    seed(6 * DAY - 2 * HOUR, SECOND_ADMIN.id, 'autonomy.unfrozen', 'autonomy', 'platform', {})
    seed(4 * DAY, PERSONAS.admin.id, 'mcp_client.disabled', 'mcp_client', '4c2e8a03-0003-4d3b-9a7c-1e5f2b8d4a03', {})
    seed(3 * DAY, PERSONAS.admin.id, 'platform_switch.turned_off', 'platform_switch', 'ingress_linear', { reason: 'Linear redelivers every webhook of the last day after their incident: off until the queue drains.' })
    seed(2 * DAY, PERSONAS.maintainer.id, 'mcp_authorization.revoked', 'mcp_authorization', '5d3f9b06-0006-4e4c-8b8d-2f6a3c9e5b06', { reason: 'self' })
    seed(26 * HOUR, PERSONAS.admin.id, 'repo_entitlement.revoked', 'repo', 'acme/legacy-billing', { reason: 'Archived: no new sessions on it.' })
  }

  member(userId: string): Member | null {
    return this.members.find((m) => m.id === userId) ?? null
  }

  /** record appends one audit_log row; the log answers newest first. */
  record(at: string, actorUserId: string | null, action: string, resourceType: string, resourceId: string, detail: Record<string, unknown>): void {
    this.auditSeq += 1
    this.auditLog.push({ id: `6e4a${String(this.auditSeq).padStart(4, '0')}-0c8b-4f5d-9c9e-3a7b4d0f6c1e`, actorUserId, action, resourceType, resourceId, detail, correlationId: null, createdAt: at })
  }

  authorizationsOf(userId: string): MCPAuthorization[] {
    return this.authorizations.filter((a) => a.userId === userId).map((a) => ({ id: a.id, clientId: a.clientId, clientName: a.clientName, clientKind: a.clientKind, scopes: [...a.scopes], createdAt: a.createdAt, expiresAt: a.expiresAt, lastUsedAt: a.lastUsedAt }))
  }
}

/** redirectRefusal is mcpclient.ValidateRedirectURI's message for raw, or null: https anywhere, http on loopback only, no fragment, no user information. */
function redirectRefusal(raw: string): string | null {
  const bad = (why: string) => `invalid redirect URI: ${why}`
  if (raw === '') return bad('empty')
  if ([...raw].some((c) => c.charCodeAt(0) <= 0x20 || c.charCodeAt(0) >= 0x7f)) return bad('contains a space, control or non-ASCII character')
  if (raw.includes('#')) return bad('must not contain a fragment')
  let u: URL
  try {
    u = new URL(raw)
  } catch {
    return bad('does not parse')
  }
  if (u.host === '') return bad('must be an absolute URI with a host')
  if (u.username !== '' || u.password !== '') return bad('must not carry user information')
  if (u.protocol === 'https:') return null
  if (u.protocol === 'http:') return ['127.0.0.1', '[::1]', 'localhost'].includes(u.hostname) ? null : bad('http is allowed only for 127.0.0.1, [::1] or localhost; use https')
  return bad(`scheme "${u.protocol.replace(/:$/, '')}" is not allowed (https, or http on loopback)`)
}

function memberWrite(ctx: RouteContext): Member | ReturnType<typeof fail> {
  const refused = forbidden(ctx, 'manage_members')
  if (refused) return refused
  const m = ctx.backend.access.member(ctx.params.userId ?? '')
  return m ?? fail(404, 'member not found')
}

function isMember(value: Member | ReturnType<typeof fail>): value is Member {
  return 'email' in value
}

function clientToggle(ctx: RouteContext, disable: boolean) {
  const refused = forbidden(ctx, 'manage_integrations')
  if (refused) return refused
  const client = ctx.backend.access.clients.find((c) => c.id === ctx.params.clientId)
  if (!client) return fail(404, 'client not found')
  if ((client.disabledAt !== null) === disable) return fail(409, disable ? 'client is already disabled' : 'client is not disabled')
  client.disabledAt = disable ? now(ctx) : null
  ctx.backend.audit(caller(ctx).id, disable ? 'mcp_client.disabled' : 'mcp_client.enabled', 'mcp_client', client.id, {})
  return ok({ ...client })
}

export const ACCESS_ROUTES: readonly DemoRoute[] = [
  route('listMembers', 'GET', '/api/members', (ctx) => {
    const refused = forbidden(ctx, 'manage_members')
    if (refused) return refused
    const a = ctx.backend.access
    return ok({ members: a.members.map((m) => ({ ...m, identities: [...m.identities] })), pendingLinkPrompts: [...a.pendingLinkPrompts] })
  }),
  route('updateMemberRole', 'PATCH', '/api/members/:userId/role', (ctx) => {
    const m = memberWrite(ctx)
    if (!isMember(m)) return m
    const role = DEMO_ROLES.find((r) => r === body<UpdateMemberRoleRequest>(ctx).role)
    if (!role) return fail(400, 'unrecognized role')
    const admins = ctx.backend.access.members.filter((x) => x.role === 'admin' && !x.disabled)
    if (m.role === 'admin' && role !== 'admin' && admins.length <= 1) return fail(409, 'cannot demote the last remaining admin')
    const from = m.role
    m.role = role
    ctx.backend.audit(caller(ctx).id, 'member.role_changed', 'member', m.id, { from, to: role })
    return ok({ ...m, identities: [...m.identities] })
  }),
  route('linkMemberIdentity', 'POST', '/api/members/:userId/identities', (ctx) => {
    const m = memberWrite(ctx)
    if (!isMember(m)) return m
    const req = body<LinkMemberIdentityRequest>(ctx)
    const provider = PROVIDERS.find((p) => p === req.provider)
    if (!provider) return fail(400, 'unrecognized provider')
    const externalId = typeof req.externalId === 'string' ? req.externalId.trim() : ''
    if (externalId === '') return fail(400, 'externalId is required')
    const owner = ctx.backend.access.members.find((x) => x.identities.some((i) => i.provider === provider && i.externalId === externalId))
    if (owner && owner.id !== m.id) return fail(409, 'this identity is already linked to a different member')
    if (!owner) m.identities = [...m.identities, { id: ctx.backend.nextId(), provider, externalId, linkedVia: 'admin', createdAt: now(ctx) }]
    ctx.backend.audit(caller(ctx).id, 'member.identity_linked', 'member', m.id, { provider, externalId })
    return ok({ ...m, identities: [...m.identities] })
  }),
  route('unlinkMemberIdentity', 'DELETE', '/api/members/:userId/identities/:identityId', (ctx) => {
    const m = memberWrite(ctx)
    if (!isMember(m)) return m
    const identity = m.identities.find((i) => i.id === ctx.params.identityId)
    if (!identity) return fail(404, 'identity not found')
    m.identities = m.identities.filter((i) => i !== identity)
    ctx.backend.audit(caller(ctx).id, 'member.identity_unlinked', 'member', m.id, { provider: identity.provider })
    return ok({ ...m, identities: [...m.identities] })
  }),
  route('listAuditLog', 'GET', '/api/audit-log', (ctx) => {
    const refused = forbidden(ctx, 'manage_members')
    if (refused) return refused
    const limit = Math.min(Math.max(Number(ctx.query.get('limit') ?? 50) || 50, 1), 200)
    const offset = Math.max(Number(ctx.query.get('offset') ?? 0) || 0, 0)
    // Newest first; two rows of one instant in the order they were written, the later first.
    const newestFirst = ctx.backend.access.auditLog.map((e, i) => ({ e, i })).sort((a, b) => (a.e.createdAt < b.e.createdAt ? 1 : a.e.createdAt > b.e.createdAt ? -1 : b.i - a.i))
    return ok({ entries: newestFirst.slice(offset, offset + limit).map(({ e }) => ({ ...e })) })
  }),
  route('listMyMCPAuthorizations', 'GET', '/api/me/mcp-authorizations', (ctx) => {
    const refused = forbidden(ctx, 'view_own_profile')
    if (refused) return refused
    return ok({ authorizations: ctx.backend.access.authorizationsOf(caller(ctx).id) })
  }),
  route('revokeMyMCPAuthorization', 'DELETE', '/api/me/mcp-authorizations/:authorizationId', (ctx) => {
    const refused = forbidden(ctx, 'revoke_own_mcp_authorization')
    if (refused) return refused
    const a = ctx.backend.access
    const me = caller(ctx)
    const i = a.authorizations.findIndex((x) => x.id === ctx.params.authorizationId && x.userId === me.id)
    if (i < 0) return fail(404, 'authorization not found')
    a.authorizations.splice(i, 1)
    ctx.backend.audit(me.id, 'mcp_authorization.revoked', 'mcp_authorization', ctx.params.authorizationId ?? '', { reason: 'self' })
    return noContent()
  }),
  route('listMemberMCPAuthorizations', 'GET', '/api/members/:userId/mcp-authorizations', (ctx) => {
    const m = memberWrite(ctx)
    if (!isMember(m)) return m
    return ok({ authorizations: ctx.backend.access.authorizationsOf(m.id) })
  }),
  route('revokeMemberMCPAuthorization', 'DELETE', '/api/members/:userId/mcp-authorizations/:authorizationId', (ctx) => {
    const m = memberWrite(ctx)
    if (!isMember(m)) return m
    const a = ctx.backend.access
    const i = a.authorizations.findIndex((x) => x.id === ctx.params.authorizationId && x.userId === m.id)
    if (i < 0) return fail(404, 'authorization not found')
    a.authorizations.splice(i, 1)
    ctx.backend.audit(caller(ctx).id, 'mcp_authorization.revoked', 'mcp_authorization', ctx.params.authorizationId ?? '', { reason: 'admin', memberId: m.id })
    return noContent()
  }),
  route('listMCPClients', 'GET', '/api/mcp-clients', (ctx) => {
    const refused = forbidden(ctx, 'manage_integrations')
    if (refused) return refused
    return ok({ clients: ctx.backend.access.clients.map((c) => ({ ...c, redirectUris: [...c.redirectUris] })) })
  }),
  route('createMCPClient', 'POST', '/api/mcp-clients', (ctx) => {
    const refused = forbidden(ctx, 'manage_integrations')
    if (refused) return refused
    const req = body<CreateMCPClientRequest>(ctx)
    const name = typeof req.clientName === 'string' ? req.clientName.trim() : ''
    if (name === '') return fail(400, 'client name is required')
    if (name.length > 100) return fail(400, 'client name is longer than 100 characters')
    const uris = Array.isArray(req.redirectUris) ? req.redirectUris : []
    if (uris.length === 0 || uris.length > 10) return fail(400, 'between 1 and 10 redirect URIs are required')
    for (const uri of uris) {
      const problem = redirectRefusal(String(uri))
      if (problem) return fail(400, problem)
    }
    const at = now(ctx)
    const client: MCPClient = { id: ctx.backend.nextId(), clientId: `narvi-${ctx.backend.nextId().slice(-8)}`, clientName: name, kind: 'preregistered', redirectUris: [...new Set(uris.map(String))], clientUri: req.clientUri ? req.clientUri : null, createdAt: at, disabledAt: null }
    ctx.backend.access.clients.push(client)
    ctx.backend.audit(caller(ctx).id, 'mcp_client.created', 'mcp_client', client.id, { clientName: name })
    return ok({ ...client }, 201)
  }),
  route('deleteMCPClient', 'DELETE', '/api/mcp-clients/:clientId', (ctx) => {
    const refused = forbidden(ctx, 'manage_integrations')
    if (refused) return refused
    const a = ctx.backend.access
    const client = a.clients.find((c) => c.id === ctx.params.clientId)
    if (!client) return fail(404, 'client not found')
    a.clients.splice(a.clients.indexOf(client), 1)
    for (let i = a.authorizations.length - 1; i >= 0; i -= 1) if (a.authorizations[i]?.clientId === client.clientId) a.authorizations.splice(i, 1)
    ctx.backend.audit(caller(ctx).id, 'mcp_client.deleted', 'mcp_client', client.id, {})
    return noContent()
  }),
  route('disableMCPClient', 'POST', '/api/mcp-clients/:clientId/disable', (ctx) => clientToggle(ctx, true)),
  route('enableMCPClient', 'POST', '/api/mcp-clients/:clientId/enable', (ctx) => clientToggle(ctx, false)),
]
