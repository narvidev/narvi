// secrets.ts fakes Settings > Environments and Settings > Secrets
// (technical plan §14.1, §25.1, §27.1-§27.4): the environments, the
// sandbox secrets and provider credentials at each of their three scopes
// (repository, environment, global), the cloud-identity bindings, an
// environment's cluster binding, the signing-key rotation, the agent
// configuration documents (MCP servers and instructions, for any runtime)
// and the OpenCode configuration documents. A value written here is accepted and
// never stored or echoed, as on the server, which answers a fixed mask; the
// role a write needs depends on its scope, as the server's rows say.
import type { AgentConfig, CloudIdentityBinding, ClusterBinding, CreateCloudIdentityBindingRequest, CreateProviderCredentialRequest, CreateSandboxSecretRequest, Environment, OpenCodeConfig, ProviderCredential, PutAgentConfigRequest, PutClusterBindingRequest, PutOpenCodeConfigRequest, RotateCloudIdentitySigningKeyResponse, SandboxSecret, UpdateCloudIdentityBindingRequest } from '@narvi/contracts/rest-dtos'

import type { DemoAction } from './authz'
import { body, caller, fail, forbidden, noContent, now, ok, route, type DemoRoute, type Reply, type RouteContext } from './routing'

const HOUR = 3_600_000
const DAY = 24 * HOUR

/** The fixed placeholder the server answers for a stored value: proof one is set, never part of it. */
const MASKED = '••••••••'

export const ENVIRONMENT_IDS = {
  storefront: '3b1d7f01-0001-4a2c-8e6f-9d0b4c7e2a01',
  payments: '3b1d7f02-0002-4a2c-8e6f-9d0b4c7e2a02',
} as const

type Scope = { kind: 'repo'; target: string } | { kind: 'environment'; target: string } | { kind: 'global'; target: null }

const NAME_SHAPE = /^[A-Z_][A-Z0-9_]*$/
const RESERVED_PREFIXES = ['NARVI_', 'OPENCODE_', 'PI_'] as const

/** secretNameRefusal is sandboxsecret.ValidateName's message, or null. */
function secretNameRefusal(name: string): string | null {
  if (name === '') return 'invalid secret name: sandboxsecret: name is empty'
  if (name.length > 256) return `invalid secret name: sandboxsecret: name too long: ${name.length} bytes (max 256)`
  if (!NAME_SHAPE.test(name)) return `invalid secret name: sandboxsecret: name is not a valid POSIX environment variable name (uppercase letters, digits, underscore; must not start with a digit): "${name}"`
  const reserved = RESERVED_PREFIXES.find((p) => name.startsWith(p))
  if (reserved) return `invalid secret name: sandboxsecret: name is in the reserved ${reserved} namespace`
  return null
}

/** SecretsState is the configuration a sandbox receives: environments, secrets, credentials, identity bindings, agent and OpenCode documents. */
export class SecretsState {
  readonly environments: Environment[]
  readonly sandboxSecrets: SandboxSecret[]
  readonly providerCredentials: ProviderCredential[]
  readonly cloudBindings: CloudIdentityBinding[]
  readonly clusterBindings = new Map<string, ClusterBinding>()
  readonly openCodeConfigs = new Map<string, OpenCodeConfig>()
  readonly agentConfigs = new Map<string, AgentConfig>()
  signingKey: RotateCloudIdentitySigningKeyResponse

  constructor(startMs: number) {
    const iso = (agoMs: number) => new Date(startMs - agoMs).toISOString()
    this.environments = [
      { id: ENVIRONMENT_IDS.payments, pathScope: null, mockConfigured: false, contractsPath: null, dockerRequired: true, egressPolicyMode: 'allowlist', egressPolicyAllowlist: ['proxy.golang.org', 'sum.golang.org', 'api.payments.example'], createdAt: iso(12 * DAY) },
      { id: ENVIRONMENT_IDS.storefront, pathScope: ['apps/storefront', 'packages/ui'], mockConfigured: true, contractsPath: 'contracts/api', dockerRequired: false, egressPolicyMode: 'open', egressPolicyAllowlist: null, createdAt: iso(45 * DAY) },
    ]
    const secret = (n: number, scope: Scope, name: string, agoMs: number): SandboxSecret => ({ id: `2a0c6e0${n}-000${n}-4b1d-9f5a-8c3e1d7b9f0${n}`, scope: scope.kind, scopeTarget: scope.target, name, maskedValue: MASKED, createdAt: iso(agoMs), updatedAt: iso(agoMs / 2) })
    this.sandboxSecrets = [
      secret(1, { kind: 'global', target: null }, 'NPM_TOKEN', 60 * DAY),
      secret(2, { kind: 'global', target: null }, 'SENTRY_DSN', 30 * DAY),
      secret(3, { kind: 'environment', target: ENVIRONMENT_IDS.payments }, 'PAYMENTS_SANDBOX_KEY', 12 * DAY),
      secret(4, { kind: 'repo', target: 'acme/payroll-api' }, 'DATABASE_URL', 20 * DAY),
      secret(5, { kind: 'repo', target: 'acme/storefront-web' }, 'CMS_PREVIEW_TOKEN', 8 * DAY),
    ]
    const credential = (n: number, scope: Scope, provider: ProviderCredential['provider'], agoMs: number): ProviderCredential => ({ id: `1f9b5d0${n}-000${n}-4a0c-8e4f-7b2d0c6a8e0${n}`, scope: scope.kind, scopeTarget: scope.target, provider, maskedValue: MASKED, createdAt: iso(agoMs), updatedAt: iso(agoMs) })
    this.providerCredentials = [
      credential(1, { kind: 'global', target: null }, 'anthropic', 90 * DAY),
      credential(2, { kind: 'global', target: null }, 'openai', 25 * DAY),
      credential(3, { kind: 'environment', target: ENVIRONMENT_IDS.payments }, 'anthropic', 12 * DAY),
    ]
    this.cloudBindings = [
      { id: '0e8a4c01-0001-4f9b-8d3e-6a1c9f5b7d01', scope: 'global', scopeTarget: null, kind: 'aws', audience: 'sts.amazonaws.com', params: { roleArn: 'arn:aws:iam::000000000000:role/narvi-sandbox-read' }, sub: 'narvi:global', createdAt: iso(50 * DAY), updatedAt: iso(50 * DAY) },
      { id: '0e8a4c02-0002-4f9b-8d3e-6a1c9f5b7d02', scope: 'environment', scopeTarget: ENVIRONMENT_IDS.payments, kind: 'gcp', audience: '//iam.googleapis.com/projects/000000000000/locations/global/workloadIdentityPools/narvi/providers/sandbox', params: { serviceAccount: 'payments-sandbox@acme-demo.iam.gserviceaccount.example' }, sub: `narvi:environment:${ENVIRONMENT_IDS.payments}`, createdAt: iso(11 * DAY), updatedAt: iso(11 * DAY) },
    ]
    this.clusterBindings.set(ENVIRONMENT_IDS.payments, { environmentId: ENVIRONMENT_IDS.payments, name: 'payments-staging', serverUrl: 'https://k8s.payments.example', caBundle: null, authKind: 'cloud', params: { cluster: 'payments-staging' }, createdAt: iso(10 * DAY), updatedAt: iso(10 * DAY) })
    this.openCodeConfigs.set('global', { scope: 'global', scopeTarget: null, document: { $schema: 'https://opencode.ai/config.json', permission: { edit: 'allow', bash: 'allow' }, autoupdate: false }, createdAt: iso(70 * DAY), updatedAt: iso(9 * DAY) })
    this.openCodeConfigs.set(ENVIRONMENT_IDS.storefront, { scope: 'environment', scopeTarget: ENVIRONMENT_IDS.storefront, document: { instructions: ['apps/storefront/AGENTS.md'] }, createdAt: iso(40 * DAY), updatedAt: iso(40 * DAY) })
    this.agentConfigs.set('global', { scope: 'global', scopeTarget: null, document: { mcpServers: { 'docs-search': { command: '/usr/local/bin/docs-mcp', args: ['--stdio'] } }, instructions: ['Run the package tests before every commit.'] }, createdAt: iso(20 * DAY), updatedAt: iso(6 * DAY) })
    this.agentConfigs.set(ENVIRONMENT_IDS.payments, { scope: 'environment', scopeTarget: ENVIRONMENT_IDS.payments, document: { mcpServers: { 'payments-ledger': { url: 'https://mcp.payments.example/v1', secretHeaders: { Authorization: { secret: 'PAYMENTS_SANDBOX_KEY', prefix: 'Bearer ' } } } } }, createdAt: iso(9 * DAY), updatedAt: iso(9 * DAY) })
    this.signingKey = { activeKid: 'narvi-2026-11-a', activeCreatedAt: iso(34 * DAY), retiredKid: null, retiredAt: null, publishableUntil: null }
  }
}

/** scopeOf reads the scope a secrets route names: its route group and path parameters. */
function scopeOf(ctx: RouteContext, kind: Scope['kind']): Scope {
  if (kind === 'repo') return { kind, target: `${ctx.params.owner}/${ctx.params.repo}` }
  if (kind === 'environment') return { kind, target: ctx.params.environmentId ?? '' }
  return { kind, target: null }
}

/** scopeRefusal is the 403 for a role that may not manage secrets at scope, or the 404 for an unknown environment, else null. */
function scopeRefusal(ctx: RouteContext, scope: Scope): Reply<never> | null {
  const action: DemoAction = scope.kind === 'repo' ? 'manage_repo_secrets' : scope.kind === 'environment' ? 'manage_env_secrets' : 'manage_global_secrets'
  const refused = forbidden(ctx, action)
  if (refused) return refused
  if (scope.kind === 'environment' && !ctx.backend.secrets.environments.some((e) => e.id === scope.target)) return fail(404, 'environment not found')
  return null
}

const inScope = (scope: Scope) => (row: { scope: string; scopeTarget: string | null }) => row.scope === scope.kind && row.scopeTarget === scope.target

/** The three route groups one secrets resource is mounted at, with their path prefixes. */
const SCOPE_PATHS: readonly [Scope['kind'], string][] = [
  ['repo', '/api/repos/:owner/:repo'],
  ['environment', '/api/environments/:environmentId'],
  ['global', '/api'],
]

function sandboxSecretRoutes(): DemoRoute[] {
  return SCOPE_PATHS.flatMap(([kind, prefix]) => [
    route('listSandboxSecrets', 'GET', `${prefix}/sandbox-secrets`, (ctx) => {
      const scope = scopeOf(ctx, kind)
      const refused = scopeRefusal(ctx, scope)
      if (refused) return refused
      return ok({ sandboxSecrets: ctx.backend.secrets.sandboxSecrets.filter(inScope(scope)).map((s) => ({ ...s })) })
    }),
    route('createSandboxSecret', 'POST', `${prefix}/sandbox-secrets`, (ctx) => {
      const scope = scopeOf(ctx, kind)
      const refused = scopeRefusal(ctx, scope)
      if (refused) return refused
      const req = body<CreateSandboxSecretRequest>(ctx)
      const name = typeof req.name === 'string' ? req.name : ''
      const problem = secretNameRefusal(name)
      if (problem) return fail(400, problem)
      if (typeof req.value === 'string' && req.value.includes('\u0000')) return fail(400, 'secret value must not contain a NUL byte')
      const rows = ctx.backend.secrets.sandboxSecrets
      if (rows.some((s) => inScope(scope)(s) && s.name === name)) return fail(409, 'a secret with this name already exists at this scope -- update it instead')
      const at = now(ctx)
      const row: SandboxSecret = { id: ctx.backend.nextId(), scope: scope.kind, scopeTarget: scope.target, name, maskedValue: MASKED, createdAt: at, updatedAt: at }
      rows.push(row)
      return ok({ ...row }, 201)
    }),
    route('updateSandboxSecretValue', 'PUT', `${prefix}/sandbox-secrets/:secretId`, (ctx) => {
      const scope = scopeOf(ctx, kind)
      const refused = scopeRefusal(ctx, scope)
      if (refused) return refused
      const row = ctx.backend.secrets.sandboxSecrets.find((s) => inScope(scope)(s) && s.id === ctx.params.secretId)
      if (!row) return fail(404, 'sandbox secret not found')
      row.updatedAt = now(ctx)
      return ok({ ...row })
    }),
    route('deleteSandboxSecret', 'DELETE', `${prefix}/sandbox-secrets/:secretId`, (ctx) => {
      const scope = scopeOf(ctx, kind)
      const refused = scopeRefusal(ctx, scope)
      if (refused) return refused
      const rows = ctx.backend.secrets.sandboxSecrets
      const i = rows.findIndex((s) => inScope(scope)(s) && s.id === ctx.params.secretId)
      if (i < 0) return fail(404, 'sandbox secret not found')
      rows.splice(i, 1)
      return noContent()
    }),
  ])
}

const PROVIDERS: readonly ProviderCredential['provider'][] = ['google', 'anthropic', 'openai']

function providerCredentialRoutes(): DemoRoute[] {
  return SCOPE_PATHS.flatMap(([kind, prefix]) => [
    route('listProviderCredentials', 'GET', `${prefix}/provider-credentials`, (ctx) => {
      const scope = scopeOf(ctx, kind)
      const refused = scopeRefusal(ctx, scope)
      if (refused) return refused
      return ok({ providerCredentials: ctx.backend.secrets.providerCredentials.filter(inScope(scope)).map((c) => ({ ...c })) })
    }),
    route('createProviderCredential', 'POST', `${prefix}/provider-credentials`, (ctx) => {
      const scope = scopeOf(ctx, kind)
      const refused = scopeRefusal(ctx, scope)
      if (refused) return refused
      const req = body<CreateProviderCredentialRequest>(ctx)
      const provider = PROVIDERS.find((p) => p === req.provider)
      if (!provider) return fail(400, 'provider must be one of google, anthropic, openai')
      if (typeof req.value !== 'string' || req.value.trim() === '') return fail(400, 'value is required')
      const rows = ctx.backend.secrets.providerCredentials
      if (rows.some((c) => inScope(scope)(c) && c.provider === provider)) return fail(409, 'a credential for this provider already exists at this scope -- update it instead')
      const at = now(ctx)
      const row: ProviderCredential = { id: ctx.backend.nextId(), scope: scope.kind, scopeTarget: scope.target, provider, maskedValue: MASKED, createdAt: at, updatedAt: at }
      rows.push(row)
      return ok({ ...row }, 201)
    }),
    route('updateProviderCredentialValue', 'PUT', `${prefix}/provider-credentials/:credentialId`, (ctx) => {
      const scope = scopeOf(ctx, kind)
      const refused = scopeRefusal(ctx, scope)
      if (refused) return refused
      const row = ctx.backend.secrets.providerCredentials.find((c) => inScope(scope)(c) && c.id === ctx.params.credentialId)
      if (!row) return fail(404, 'provider credential not found')
      row.updatedAt = now(ctx)
      return ok({ ...row })
    }),
    route('deleteProviderCredential', 'DELETE', `${prefix}/provider-credentials/:credentialId`, (ctx) => {
      const scope = scopeOf(ctx, kind)
      const refused = scopeRefusal(ctx, scope)
      if (refused) return refused
      const rows = ctx.backend.secrets.providerCredentials
      const i = rows.findIndex((c) => inScope(scope)(c) && c.id === ctx.params.credentialId)
      if (i < 0) return fail(404, 'provider credential not found')
      rows.splice(i, 1)
      return noContent()
    }),
  ])
}

const BINDING_KINDS: readonly CloudIdentityBinding['kind'][] = ['aws', 'gcp', 'azure', 'generic']

/** bindingScope reads a cloud-identity route's scope, with the server's 403 and an unknown environment's 404. */
function bindingScope(ctx: RouteContext, kind: 'environment' | 'global'): Scope | Reply<never> {
  const refused = forbidden(ctx, 'manage_cloud_identity_bindings')
  if (refused) return refused
  const scope = scopeOf(ctx, kind)
  if (scope.kind === 'environment' && !ctx.backend.secrets.environments.some((e) => e.id === scope.target)) return fail(404, 'environment not found')
  return scope
}

function isScope(value: Scope | Reply<never>): value is Scope {
  return 'target' in value
}

function cloudIdentityRoutes(): DemoRoute[] {
  const groups: readonly ['environment' | 'global', string][] = [
    ['environment', '/api/environments/:environmentId/cloud-identity-bindings'],
    ['global', '/api/cloud-identity-bindings'],
  ]
  return groups.flatMap(([kind, base]) => [
    route('listCloudIdentityBindings', 'GET', base, (ctx) => {
      const scope = bindingScope(ctx, kind)
      if (!isScope(scope)) return scope
      return ok({ cloudIdentityBindings: ctx.backend.secrets.cloudBindings.filter(inScope(scope)).map((b) => ({ ...b })) })
    }),
    route('createCloudIdentityBinding', 'POST', base, (ctx) => {
      const scope = bindingScope(ctx, kind)
      if (!isScope(scope)) return scope
      const req = body<CreateCloudIdentityBindingRequest>(ctx)
      const bindingKind = BINDING_KINDS.find((k) => k === req.kind)
      if (!bindingKind) return fail(400, 'kind must be one of aws, gcp, azure, generic')
      const audience = typeof req.audience === 'string' ? req.audience.trim() : ''
      if (audience === '') return fail(400, 'audience is required')
      const rows = ctx.backend.secrets.cloudBindings
      if (rows.some((b) => inScope(scope)(b) && b.kind === bindingKind)) return fail(409, 'a binding for this kind already exists at this scope -- update it instead')
      const at = now(ctx)
      const row: CloudIdentityBinding = { id: ctx.backend.nextId(), scope: scope.kind === 'global' ? 'global' : 'environment', scopeTarget: scope.target, kind: bindingKind, audience, params: req.params ?? {}, sub: scope.kind === 'global' ? 'narvi:global' : `narvi:environment:${scope.target}`, createdAt: at, updatedAt: at }
      rows.push(row)
      return ok({ ...row }, 201)
    }),
    route('updateCloudIdentityBinding', 'PUT', `${base}/:bindingId`, (ctx) => {
      const scope = bindingScope(ctx, kind)
      if (!isScope(scope)) return scope
      const row = ctx.backend.secrets.cloudBindings.find((b) => inScope(scope)(b) && b.id === ctx.params.bindingId)
      if (!row) return fail(404, 'cloud identity binding not found')
      const req = body<UpdateCloudIdentityBindingRequest>(ctx)
      const audience = typeof req.audience === 'string' ? req.audience.trim() : ''
      if (audience === '') return fail(400, 'audience is required')
      Object.assign(row, { audience, params: req.params ?? row.params, updatedAt: now(ctx) })
      return ok({ ...row })
    }),
    route('deleteCloudIdentityBinding', 'DELETE', `${base}/:bindingId`, (ctx) => {
      const scope = bindingScope(ctx, kind)
      if (!isScope(scope)) return scope
      const rows = ctx.backend.secrets.cloudBindings
      const i = rows.findIndex((b) => inScope(scope)(b) && b.id === ctx.params.bindingId)
      if (i < 0) return fail(404, 'cloud identity binding not found')
      rows.splice(i, 1)
      return noContent()
    }),
  ])
}

/** The environment a cluster-binding route names, after the server's 403 and an unknown environment's 404. */
function clusterEnvironment(ctx: RouteContext): string | Reply<never> {
  const refused = forbidden(ctx, 'manage_cluster_bindings')
  if (refused) return refused
  const id = ctx.params.environmentId ?? ''
  return ctx.backend.secrets.environments.some((e) => e.id === id) ? id : fail(404, 'environment not found')
}

function openCodeRoutes(): DemoRoute[] {
  const groups: readonly ['environment' | 'global', string][] = [
    ['environment', '/api/environments/:environmentId/opencode-config'],
    ['global', '/api/opencode-config'],
  ]
  return groups.flatMap(([kind, path]) => {
    const notFound = kind === 'global' ? 'no global opencode config configured' : 'no opencode config configured for this environment'
    const keyed = (ctx: RouteContext): { key: string; scope: Scope } | Reply<never> => {
      const scope = scopeOf(ctx, kind)
      const refused = forbidden(ctx, kind === 'global' ? 'manage_global_secrets' : 'manage_env_secrets')
      if (refused) return refused
      if (scope.kind === 'environment' && !ctx.backend.secrets.environments.some((e) => e.id === scope.target)) return fail(404, 'environment not found')
      return { key: scope.target ?? 'global', scope }
    }
    return [
      route('getOpenCodeConfig', 'GET', path, (ctx) => {
        const k = keyed(ctx)
        if (!('key' in k)) return k
        const doc = ctx.backend.secrets.openCodeConfigs.get(k.key)
        return doc ? ok({ ...doc }) : fail(404, notFound)
      }),
      route('putOpenCodeConfig', 'PUT', path, (ctx) => {
        const k = keyed(ctx)
        if (!('key' in k)) return k
        const document = body<PutOpenCodeConfigRequest>(ctx).document
        if (typeof document !== 'object' || document === null || Array.isArray(document)) return fail(400, 'document must be a JSON object')
        const at = now(ctx)
        const existing = ctx.backend.secrets.openCodeConfigs.get(k.key)
        const doc: OpenCodeConfig = { scope: kind, scopeTarget: k.scope.target, document, createdAt: existing?.createdAt ?? at, updatedAt: at }
        ctx.backend.secrets.openCodeConfigs.set(k.key, doc)
        return ok({ ...doc })
      }),
      route('deleteOpenCodeConfig', 'DELETE', path, (ctx) => {
        const k = keyed(ctx)
        if (!('key' in k)) return k
        return ctx.backend.secrets.openCodeConfigs.delete(k.key) ? noContent() : fail(404, notFound)
      }),
    ]
  })
}

/** The top-level keys an agent config document may hold, as the server's closed shape (internal/domain/agentconfig). */
const AGENT_CONFIG_KEYS = ['mcpServers', 'instructions'] as const

function agentConfigRoutes(): DemoRoute[] {
  const groups: readonly ['environment' | 'global', string][] = [
    ['environment', '/api/environments/:environmentId/agent-config'],
    ['global', '/api/agent-config'],
  ]
  return groups.flatMap(([kind, path]) => {
    const notFound = kind === 'global' ? 'no global agent config configured' : 'no agent config configured for this environment'
    const keyed = (ctx: RouteContext): { key: string; scope: Scope } | Reply<never> => {
      const refused = forbidden(ctx, kind === 'global' ? 'manage_global_secrets' : 'manage_env_secrets')
      if (refused) return refused
      const scope = scopeOf(ctx, kind)
      return { key: scope.target ?? 'global', scope }
    }
    const auditDetail = (scope: Scope, doc: AgentConfig['document']) => ({ scope: scope.kind, ...(scope.target ? { environmentId: scope.target } : {}), mcpServers: Object.keys(doc.mcpServers ?? {}).sort(), instructions: doc.instructions?.length ?? 0 })
    return [
      route('getAgentConfig', 'GET', path, (ctx) => {
        const k = keyed(ctx)
        if (!('key' in k)) return k
        const doc = ctx.backend.secrets.agentConfigs.get(k.key)
        return doc ? ok({ ...doc }) : fail(404, notFound)
      }),
      route('putAgentConfig', 'PUT', path, (ctx) => {
        const k = keyed(ctx)
        if (!('key' in k)) return k
        const document = body<PutAgentConfigRequest>(ctx).document as unknown
        if (typeof document !== 'object' || document === null || Array.isArray(document)) return fail(400, 'document: the document is a JSON object')
        const unknownKey = Object.keys(document).find((key) => !(AGENT_CONFIG_KEYS as readonly string[]).includes(key))
        if (unknownKey !== undefined) return fail(400, `document: unknown key ${JSON.stringify(unknownKey)}: a document holds mcpServers and instructions only`)
        const at = now(ctx)
        const existing = ctx.backend.secrets.agentConfigs.get(k.key)
        const doc: AgentConfig = { scope: kind, scopeTarget: k.scope.target, document: document as AgentConfig['document'], createdAt: existing?.createdAt ?? at, updatedAt: at }
        ctx.backend.secrets.agentConfigs.set(k.key, doc)
        ctx.backend.audit(caller(ctx).id, 'agent_config.set', 'agent_config', k.key, auditDetail(k.scope, doc.document))
        return ok({ ...doc })
      }),
      route('deleteAgentConfig', 'DELETE', path, (ctx) => {
        const k = keyed(ctx)
        if (!('key' in k)) return k
        const existing = ctx.backend.secrets.agentConfigs.get(k.key)
        if (!existing) return fail(404, notFound)
        ctx.backend.secrets.agentConfigs.delete(k.key)
        ctx.backend.audit(caller(ctx).id, 'agent_config.deleted', 'agent_config', k.key, auditDetail(k.scope, existing.document))
        return noContent()
      }),
    ]
  })
}

export const SECRETS_ROUTES: readonly DemoRoute[] = [
  route('listEnvironments', 'GET', '/api/environments', (ctx) => {
    const refused = forbidden(ctx, 'manage_environments')
    if (refused) return refused
    return ok({ environments: ctx.backend.secrets.environments.map((e) => ({ ...e })) })
  }),
  ...sandboxSecretRoutes(),
  ...providerCredentialRoutes(),
  ...cloudIdentityRoutes(),
  route('getEnvironmentClusterBinding', 'GET', '/api/environments/:environmentId/cluster-binding', (ctx) => {
    const id = clusterEnvironment(ctx)
    if (typeof id !== 'string') return id
    const binding = ctx.backend.secrets.clusterBindings.get(id)
    return binding ? ok({ ...binding }) : fail(404, 'no cluster binding configured for this environment')
  }),
  route('putEnvironmentClusterBinding', 'PUT', '/api/environments/:environmentId/cluster-binding', (ctx) => {
    const id = clusterEnvironment(ctx)
    if (typeof id !== 'string') return id
    const req = body<PutClusterBindingRequest>(ctx)
    const name = typeof req.name === 'string' ? req.name.trim() : ''
    if (name === '') return fail(400, 'name is required')
    if (req.authKind !== 'cloud' && req.authKind !== 'oidc' && req.authKind !== 'static') return fail(400, 'authKind must be one of cloud, oidc, static')
    const at = now(ctx)
    const existing = ctx.backend.secrets.clusterBindings.get(id)
    const binding: ClusterBinding = { environmentId: id, name, serverUrl: req.serverUrl ?? null, caBundle: req.caBundle ?? null, authKind: req.authKind, params: req.params ?? {}, createdAt: existing?.createdAt ?? at, updatedAt: at }
    ctx.backend.secrets.clusterBindings.set(id, binding)
    return ok({ ...binding })
  }),
  route('deleteEnvironmentClusterBinding', 'DELETE', '/api/environments/:environmentId/cluster-binding', (ctx) => {
    const id = clusterEnvironment(ctx)
    if (typeof id !== 'string') return id
    return ctx.backend.secrets.clusterBindings.delete(id) ? noContent() : fail(404, 'no cluster binding configured for this environment')
  }),
  route('rotateCloudIdentitySigningKey', 'POST', '/api/cloud-identity/signing-keys/rotate', (ctx) => {
    const refused = forbidden(ctx, 'manage_cloud_identity_keys')
    if (refused) return refused
    const s = ctx.backend.secrets
    const at = now(ctx)
    const generation = Number(/-(\d+)$/.exec(s.signingKey.activeKid)?.[1] ?? '0') + 1
    s.signingKey = { activeKid: `narvi-2026-12-${generation}`, activeCreatedAt: at, retiredKid: s.signingKey.activeKid, retiredAt: at, publishableUntil: new Date(ctx.backend.scheduler.now() + DAY).toISOString() }
    ctx.backend.audit(caller(ctx).id, 'cloud_identity_signing_key.rotated', 'cloud_identity_signing_key', s.signingKey.activeKid, { retiredKid: s.signingKey.retiredKid })
    return ok({ ...s.signingKey })
  }),
  ...openCodeRoutes(),
  ...agentConfigRoutes(),
]
