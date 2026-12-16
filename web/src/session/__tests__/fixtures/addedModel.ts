// A model added in Settings (technical plan §45.3), as GET /api/models/added
// answers it, for the Models tab's tests: active by default, every field a
// test does not name filled in as the server would.
import type { AddedModel, AddedModelProbe } from '@narvi/contracts/rest-dtos'

export const ADMIN_ID = 'a3f1c2d4-1b2c-4d3e-8f40-5a6b7c8d9e01'
export const OTHER_ADMIN_ID = 'e7b5a6f8-5f6a-4b7c-8d84-9e0f1a2b3c05'

/** The fixed "now" the tests date probes against: 2026-12-15 12:00 UTC. */
export const NOW_MS = Date.parse('2026-12-15T12:00:00Z')

export function passedProbe(overrides: Partial<AddedModelProbe> = {}): AddedModelProbe {
  return {
    status: 'passed',
    trigger: 'added',
    revision: 1,
    reason: null,
    runtimeName: 'pi',
    runtimeVersion: '1.8.0',
    keptEfforts: ['low', 'medium', 'high'],
    sessionId: '0f1e2d3c-4b5a-4968-8776-655443322110',
    queuedAt: '2026-12-15T09:50:00Z',
    finishedAt: '2026-12-15T10:00:00Z',
    ...overrides,
  }
}

export function addedModel(overrides: Partial<AddedModel> = {}): AddedModel {
  return {
    id: '5a1b2c3d-0001-4e5f-8a6b-7c8d9e0f1a01',
    runtime: 'pi',
    provider: 'anthropic',
    modelId: 'claude-next-1',
    name: 'Claude Next',
    declaredEfforts: ['low', 'medium', 'high'],
    defaultEffort: 'medium',
    contextWindow: 200_000,
    prices: { input: 2.5, output: 10, cacheRead: 0.25, cacheWrite: 3 },
    probeRepoUrl: 'https://github.com/acme/narvi',
    revision: 1,
    status: 'active',
    inactiveReason: null,
    pricesOutsideBand: [],
    pricesSetByUserId: OTHER_ADMIN_ID,
    priceConfirmedByUserId: null,
    retiredAt: null,
    createdByUserId: OTHER_ADMIN_ID,
    createdAt: '2026-12-01T09:00:00Z',
    updatedAt: '2026-12-15T10:00:00Z',
    lastProbe: passedProbe(),
    ...overrides,
  }
}

/** awaitingConfirmation is a model whose input price is outside the band and unconfirmed, its prices set by setBy. */
export function awaitingConfirmation(setBy: string): AddedModel {
  return addedModel({
    modelId: 'claude-next-2',
    name: null,
    prices: { input: 3000, output: 15, cacheRead: 0.3, cacheWrite: 3.75 },
    status: 'inactive',
    inactiveReason: 'awaiting_confirmation',
    pricesOutsideBand: [{ kind: 'input', price: 3000, bandMin: 0.01, bandMax: 100 }],
    pricesSetByUserId: setBy,
    lastProbe: undefined,
  })
}
