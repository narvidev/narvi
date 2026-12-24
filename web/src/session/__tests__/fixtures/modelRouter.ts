// The model router's page's three reads (technical plan §50.7), as the
// server answers them: the router with two versions, what a version may
// name, and a readout whose counts add up.
import type { ModelRouter, ModelRouterChoices, ModelRouterParameters, ModelRouterReadout, ModelRouterReadoutReplay, ModelRouterVersion } from '@narvi/contracts/rest-dtos'

export const PARAMETERS: ModelRouterParameters = {
  rater: { model: 'anthropic/claude-haiku-4-5', instruction: 'Rate how hard the work is.', maxInputChars: 8000 },
  calibration: { XS: 1.43, S: 0.49, M: 1.14, L: 1.03, XL: 1 },
  thresholds: { XS: 0.3, S: 0.3, M: 0.255, L: 0.2 },
  noRatingLevel: 'L',
  levels: {
    XS: { model: 'anthropic/claude-haiku-4-5', effort: 'low', effortMin: 'low', effortMax: 'medium', fallback: 'anthropic/claude-sonnet-5' },
    S: { model: 'anthropic/claude-haiku-4-5', effort: 'high', effortMin: 'medium', effortMax: 'high', fallback: null },
    M: { model: 'anthropic/claude-sonnet-5', effort: 'medium', effortMin: 'medium', effortMax: 'high', fallback: 'openai/gpt-5.5' },
    L: { model: 'anthropic/claude-opus-5', effort: 'high', effortMin: 'medium', effortMax: 'xhigh', fallback: 'anthropic/claude-sonnet-5' },
  },
}

export function version(overrides: Partial<ModelRouterVersion> = {}): ModelRouterVersion {
  return { id: 'v-active', version: 'rp-a8ff3034d395', note: 'the first factors', createdAt: '2026-12-04T10:12:00Z', createdByUserId: 'u-admin', createdByDisplayName: 'Mira Tanaka', active: true, parameters: PARAMETERS, ...overrides }
}

export const SECOND = version({ id: 'v-second', version: 'rp-655209c4d2a0', note: null, active: false, createdByDisplayName: null, parameters: { ...PARAMETERS, calibration: null } })

export function router(overrides: Partial<ModelRouter> = {}): ModelRouter {
  return {
    mode: 'shadow',
    modeChange: { changedAt: '2026-11-01T10:20:00Z', changedByUserId: 'u-admin', changedByDisplayName: 'Mira Tanaka', reason: 'wait for the labels' },
    activeVersionId: 'v-active',
    versions: [SECOND, version()],
    ...overrides,
  }
}

export const CHOICES: ModelRouterChoices = {
  models: [
    { model: 'anthropic/claude-haiku-4-5', name: 'Claude Haiku 4.5', addedInSettings: false, efforts: ['off', 'low', 'medium', 'high'], defaultEffort: 'medium' },
    { model: 'anthropic/claude-opus-5', name: 'Claude Opus 5', addedInSettings: false, efforts: ['off', 'low', 'medium', 'high', 'xhigh', 'max'], defaultEffort: 'medium' },
    { model: 'anthropic/claude-sonnet-5', name: 'Claude Sonnet 5', addedInSettings: false, efforts: ['off', 'low', 'medium', 'high', 'xhigh', 'max'], defaultEffort: 'medium' },
    { model: 'openai/gpt-5.5', name: 'GPT-5.5', addedInSettings: false, efforts: ['low', 'medium'], defaultEffort: 'medium' },
  ],
  raterProviders: ['anthropic'],
  defaultInstruction: 'Rate how hard the requested work is.',
}

/** 23 routed of 40 considered, 20 of them rated in time; 60 of 100 turns ran the pick; 8 labels, 5 right, 2 too hard, 1 too easy. */
export function readout(overrides: Partial<ModelRouterReadout> = {}): ModelRouterReadout {
  return {
    version: { id: 'v-active', version: 'rp-a8ff3034d395' },
    since: '2026-11-23T17:00:00Z',
    windowDays: 30,
    truncated: false,
    sessions: {
      total: 40,
      undecided: 1,
      byReason: [
        { reason: 'review', count: 10 },
        { reason: 'explicit_choice', count: 6 },
        { reason: 'rated', count: 20 },
        { reason: 'rating_late', count: 2 },
        { reason: 'rating_failed', count: 1 },
      ],
    },
    ratedByLevel: { XS: 2, S: 4, M: 10, L: 3, XL: 1 },
    ratings: { answered: 22, failed: 1, answeredLate: 2, costUsd: 0.0123, unpricedCalls: 0, latencyMedianMs: 640, latencyP95Ms: 1910 },
    picks: [
      { model: 'anthropic/claude-sonnet-5', effort: 'medium', source: 'level', count: 10 },
      { model: 'anthropic/claude-opus-5', effort: 'high', source: 'level', count: 6 },
      { model: 'anthropic/claude-haiku-4-5', effort: 'high', source: 'level', count: 4 },
      { model: 'anthropic/claude-haiku-4-5', effort: 'low', source: 'level', count: 2 },
      { model: null, effort: null, source: 'default', count: 1 },
    ],
    turns: { withPick: 100, ranPick: 60 },
    labels: { count: 8, byLevel: [{ level: 'M', label: 'M', count: 5 }, { level: 'M', label: 'S', count: 1 }, { level: 'L', label: 'XS', count: 1 }, { level: 'S', label: 'L', count: 1 }] },
    suggestion: { raterModel: 'anthropic/claude-haiku-4-5', labels: 9, labelsByLevel: { XS: 1, S: 2, M: 5, L: 1, XL: 0 }, factors: { XS: 0.9, S: 1.09, M: 0.84, L: 1.24, XL: 1 }, truncated: false },
    compare: null,
    estimatedPickCost: { status: 'not_measured', usd: null },
    ...overrides,
  }
}

export function replay(overrides: Partial<ModelRouterReadoutReplay> = {}): ModelRouterReadoutReplay {
  return {
    version: { id: 'v-second', version: 'rp-655209c4d2a0' },
    comparable: true,
    notComparable: null,
    sessions: 23,
    levels: { XS: 1, S: 9, M: 6, L: 6, XL: 1 },
    picks: [
      { model: 'anthropic/claude-haiku-4-5', effort: 'high', source: 'level', count: 9 },
      { model: 'anthropic/claude-sonnet-5', effort: 'medium', source: 'level', count: 6 },
    ],
    levelDiffers: 5,
    pickDiffers: 6,
    ...overrides,
  }
}
