// The demo's models added in Settings (technical plan §45.3): one per state
// the Models tab draws, and the rules the server applies to them, enough
// for every row action to do what it does on a deployment. Status is
// derived on every read, never stored, as addedmodel.Status derives it: the
// demo pins pi 1.8.0, and a probe that passed at another version reads
// runtime_changed. The band is the one the generated catalogue gives the
// three providers on pi 1.8.0 for input and output (the spec's figures);
// the demo applies the input band to the cache prices, a simplification
// no screen can tell apart. A probe the demo queues runs on the demo's
// clock and passes, keeping every declared effort; the demo has no probe
// session to link, so its probes name none. One simplification of the
// holds: the demo has no fan-out, so an automation whose model is inactive
// reads held at once (./backend.ts's refreshHolds), where a deployment
// holds it only when an invocation of it reaches the fan-out.
import type { AddedModel, AddedModelPriceOutsideBand, AddedModelPrices, AddedModelProbe, Member, ModelCatalogSettingsModel } from '@narvi/contracts/rest-dtos'

import { draftErrors } from '../session/modelsFormat'
import { PERSONAS } from './personas'

/** The pi version this demo pins (RUNTIME_VERSIONS.pi in ./backend.ts). */
export const DEMO_PI_PIN = '1.8.0'

const HOUR = 3_600_000
const DAY = 24 * HOUR

/** A second administrator, who set the prices of the model awaiting confirmation, so the signed-in administrator is the one who may confirm them. Not a persona: no one signs in as her. */
export const SECOND_ADMIN: Member = {
  id: 'e7b5a6f8-5f6a-4b7c-8d84-9e0f1a2b3c05',
  email: 'lena-vogt@acme.example',
  displayName: 'Lena Vogt',
  role: 'admin',
  disabled: false,
  createdAt: '2026-03-02T09:00:00Z',
  identities: [],
}

/** Every member GET /api/members lists in the demo: the four personas and the second administrator. */
export function demoMembers(): Member[] {
  return [...Object.values(PERSONAS), SECOND_ADMIN]
}

/**
 * checkDraft is the demo's addedmodel.Validate: the first field a create's
 * or an edit's body breaks, in the server's words, or null. It reads the
 * body through the form's own rules (modelsFormat.ts's draftErrors, which
 * mirror the server's), so the demo refuses exactly what the screen
 * refuses before sending; a deployment's server is the one that also
 * refuses what the screen cannot see.
 */
export function checkDraft(body: { provider?: string; modelId?: string; name?: string | null; declaredEfforts?: string[]; defaultEffort?: string; contextWindow?: number; prices?: Partial<AddedModelPrices>; probeRepoUrl?: string }, opts: { forEdit: boolean }): string | null {
  const price = (v: number | undefined) => (typeof v === 'number' ? String(v) : '')
  const errors = draftErrors(
    {
      provider: body.provider ?? '',
      modelId: body.modelId ?? '',
      name: body.name ?? '',
      efforts: body.declaredEfforts ?? [],
      defaultEffort: body.defaultEffort ?? '',
      contextWindow: typeof body.contextWindow === 'number' ? String(body.contextWindow) : '',
      prices: { input: price(body.prices?.input), output: price(body.prices?.output), cacheRead: price(body.prices?.cacheRead), cacheWrite: price(body.prices?.cacheWrite) },
      probeRepoUrl: body.probeRepoUrl ?? '',
    },
    opts,
  )
  return errors[0]?.message ?? null
}

type Kind = 'input' | 'output' | 'cacheRead' | 'cacheWrite'
const KINDS: readonly Kind[] = ['input', 'output', 'cacheRead', 'cacheWrite']

const BANDS: Record<string, { input: [number, number]; output: [number, number] }> = {
  anthropic: { input: [0.01, 100], output: [0.05, 500] },
  google: { input: [0.01, 40], output: [0.04, 200] },
  openai: { input: [0.005, 300], output: [0.04, 1800] },
}

/** pricesOutsideBand is each price outside the demo's band for provider, in the order input, output, cacheRead, cacheWrite; a cache price of 0 is always in band. */
export function pricesOutsideBand(provider: string, prices: AddedModelPrices): AddedModelPriceOutsideBand[] {
  const band = BANDS[provider]
  return KINDS.flatMap((kind): AddedModelPriceOutsideBand[] => {
    const price = prices[kind]
    if (kind !== 'input' && kind !== 'output' && price === 0) return []
    if (!band) return [{ kind, price, bandMin: null, bandMax: null }]
    const [min, max] = kind === 'output' ? band.output : band.input
    return price < min || price > max ? [{ kind, price, bandMin: min, bandMax: max }] : []
  })
}

/** A model as the demo stores it: the row, and its latest probe at its current revision. */
export type StoredModel = Omit<AddedModel, 'status' | 'inactiveReason' | 'pricesOutsideBand'>

/** statusOf is the demo's addedmodel.Status, in the server's precedence. */
export function statusOf(m: StoredModel): { status: 'active' | 'inactive'; inactiveReason: string | null } {
  const inactive = (reason: string) => ({ status: 'inactive' as const, inactiveReason: reason })
  if (m.retiredAt !== null) return inactive('retired')
  if (pricesOutsideBand(m.provider, m.prices).length > 0 && m.priceConfirmedByUserId === null) return inactive('awaiting_confirmation')
  const probe = m.lastProbe
  if (probe === undefined || probe.status === 'queued') return inactive('probe_pending')
  if (probe.status === 'running') return inactive('probe_running')
  if (probe.status === 'failed') return inactive('probe_failed')
  if (probe.status === 'inconclusive') return inactive('probe_inconclusive')
  if (probe.runtimeVersion !== DEMO_PI_PIN) return inactive('runtime_changed')
  if (!(probe.keptEfforts ?? []).includes(m.defaultEffort)) return inactive('default_removed')
  return { status: 'active', inactiveReason: null }
}

/** answer is the model as GET /api/models/added answers it. */
export function answer(m: StoredModel): AddedModel {
  return { ...m, ...statusOf(m), pricesOutsideBand: pricesOutsideBand(m.provider, m.prices) }
}

/** keptVariants is the declared efforts the probe kept, in pi's order; never empty for an active model, whose default is among them. */
function keptVariants(declared: readonly string[], kept: readonly string[]): [string, ...string[]] {
  const [first, ...rest] = declared.filter((e) => kept.includes(e))
  if (first === undefined) throw new Error('demo: an active model keeps at least its default effort')
  return [first, ...rest]
}

/** settingsModel is an active model as GET /api/models lists it: at the efforts its probe kept. */
export function settingsModel(m: StoredModel): ModelCatalogSettingsModel {
  const kept = m.lastProbe?.keptEfforts ?? []
  return {
    runtime: m.runtime,
    provider: m.provider,
    id: m.modelId,
    name: m.name ?? m.modelId,
    contextWindow: m.contextWindow,
    variants: keptVariants(m.declaredEfforts, kept),
    defaultEffort: m.defaultEffort,
    cost: m.prices,
  }
}

export function probe(fields: Partial<AddedModelProbe> & Pick<AddedModelProbe, 'status' | 'revision' | 'queuedAt'>): AddedModelProbe {
  return { trigger: 'added', reason: null, runtimeName: null, runtimeVersion: null, sessionId: null, finishedAt: null, ...fields }
}

/** seedAddedModels is the table the demo opens on: one row per state the tab draws. */
export function seedAddedModels(nowMs: number): StoredModel[] {
  const iso = (agoMs: number) => new Date(nowMs - agoMs).toISOString()
  const maya = PERSONAS.admin.id
  const row = (fields: Partial<StoredModel> & Pick<StoredModel, 'id' | 'provider' | 'modelId' | 'declaredEfforts' | 'defaultEffort' | 'contextWindow' | 'prices'>): StoredModel => ({
    runtime: 'pi',
    name: null,
    probeRepoUrl: 'https://github.example/acme/narvi',
    revision: 1,
    pricesSetByUserId: maya,
    priceConfirmedByUserId: null,
    retiredAt: null,
    createdByUserId: maya,
    createdAt: iso(20 * DAY),
    updatedAt: iso(3 * DAY),
    ...fields,
  })
  const passed = (revision: number, kept: string[], agoMs: number, version = DEMO_PI_PIN, removed?: Record<string, string>): AddedModelProbe =>
    probe({ status: 'passed', revision, queuedAt: iso(agoMs + 10 * 60_000), runtimeName: 'pi', runtimeVersion: version, finishedAt: iso(agoMs), keptEfforts: kept, ...(removed ? { removedEfforts: removed } : {}) })
  return [
    row({
      id: '5a1b2c3d-0001-4e5f-8a6b-7c8d9e0f1a01',
      provider: 'anthropic',
      modelId: 'claude-next-1',
      name: 'Claude Next',
      declaredEfforts: ['low', 'medium', 'high'],
      defaultEffort: 'medium',
      contextWindow: 200_000,
      prices: { input: 2.5, output: 10, cacheRead: 0.25, cacheWrite: 3 },
      revision: 2,
      lastProbe: passed(2, ['low', 'medium', 'high'], 2 * HOUR),
    }),
    row({
      id: '5a1b2c3d-0002-4e5f-8a6b-7c8d9e0f1a02',
      provider: 'anthropic',
      modelId: 'claude-next-2',
      declaredEfforts: ['low', 'medium', 'high', 'max'],
      defaultEffort: 'medium',
      contextWindow: 200_000,
      prices: { input: 3000, output: 15, cacheRead: 0.3, cacheWrite: 3.75 },
      pricesSetByUserId: SECOND_ADMIN.id,
      createdByUserId: SECOND_ADMIN.id,
      updatedAt: iso(2 * HOUR),
    }),
    row({
      id: '5a1b2c3d-0003-4e5f-8a6b-7c8d9e0f1a03',
      provider: 'openai',
      modelId: 'gpt-next-mini',
      declaredEfforts: ['low', 'medium', 'high', 'xhigh'],
      defaultEffort: 'xhigh',
      contextWindow: 400_000,
      prices: { input: 0.4, output: 1.6, cacheRead: 0.1, cacheWrite: 0 },
      lastProbe: passed(1, ['low', 'medium', 'high'], 5 * HOUR, DEMO_PI_PIN, { xhigh: 'refused' }),
    }),
    row({
      id: '5a1b2c3d-0004-4e5f-8a6b-7c8d9e0f1a04',
      provider: 'openai',
      modelId: 'gpt-next',
      declaredEfforts: ['low', 'medium', 'high', 'xhigh'],
      defaultEffort: 'medium',
      contextWindow: 400_000,
      prices: { input: 2, output: 8, cacheRead: 0.2, cacheWrite: 0 },
      revision: 3,
      lastProbe: probe({ status: 'running', trigger: 'edited', revision: 3, queuedAt: iso(3 * 60_000) }),
    }),
    row({
      id: '5a1b2c3d-0005-4e5f-8a6b-7c8d9e0f1a05',
      provider: 'google',
      modelId: 'gemini-next-flash',
      declaredEfforts: ['off', 'low', 'medium', 'high'],
      defaultEffort: 'medium',
      contextWindow: 1_000_000,
      prices: { input: 0.3, output: 2.5, cacheRead: 0.03, cacheWrite: 0 },
      lastProbe: probe({ status: 'failed', revision: 1, reason: 'refused', queuedAt: iso(DAY + 10 * 60_000), runtimeName: 'pi', runtimeVersion: DEMO_PI_PIN, finishedAt: iso(DAY) }),
    }),
    row({
      id: '5a1b2c3d-0006-4e5f-8a6b-7c8d9e0f1a06',
      provider: 'anthropic',
      modelId: 'claude-next-0',
      declaredEfforts: ['low', 'medium', 'high'],
      defaultEffort: 'medium',
      contextWindow: 200_000,
      prices: { input: 3, output: 15, cacheRead: 0.3, cacheWrite: 3.75 },
      revision: 4,
      retiredAt: iso(15 * DAY),
      lastProbe: passed(4, ['low', 'medium', 'high'], 16 * DAY, '1.7.2'),
    }),
  ]
}
