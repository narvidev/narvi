// analytics.ts fakes the analytics screen (technical plan §12.2 items 5-6,
// §21.1, §21.3): the platform rollup over a 30-day window, and for a known
// repository its review-risk rollups and the channels its next daily digest
// would reach. The series are fixed numbers shaped like a busy month, the
// same on every load; a repository with too few reviews reads "not yet
// computed", as the server's sample-size gates make it.
import type { PlatformAnalytics, PlatformAnalyticsDayOutcomeBucket, RepoDigestScope, ReviewAnalytics, ReviewAnalyticsDayBucket } from '@narvi/contracts/rest-dtos'

import { fail, ok, route, type DemoRoute, type RouteContext } from './routing'

const DAY = 24 * 3_600_000
const WINDOW_DAYS = 30

/** A month's daily session counts, oldest first: weekdays busy, weekends quiet. */
const SESSIONS_PER_DAY = [14, 17, 3, 2, 19, 22, 18, 21, 16, 4, 3, 20, 24, 23, 19, 25, 5, 2, 21, 26, 22, 24, 20, 6, 4, 23, 27, 25, 22, 12] as const

function dayOf(startMs: number, daysAgo: number): string {
  return new Date(startMs - daysAgo * DAY).toISOString().slice(0, 10)
}

function platformAnalytics(startMs: number): PlatformAnalytics {
  const sessionsPerDay: PlatformAnalyticsDayOutcomeBucket[] = SESSIONS_PER_DAY.map((total, i) => {
    const daysAgo = SESSIONS_PER_DAY.length - 1 - i
    const failed = Math.round(total * 0.08)
    const cancelled = Math.round(total * 0.05)
    const active = daysAgo === 0 ? 4 : 0
    const stillCreated = daysAgo === 0 ? 1 : 0
    // The five counts are each session's status now, so they sum to the day's sessions.
    return { day: dayOf(startMs, daysAgo), createdCount: stillCreated, activeCount: active, completedCount: total - failed - cancelled - active - stillCreated, failedCount: failed, cancelledCount: cancelled }
  })
  const sessions = SESSIONS_PER_DAY.reduce((a, b) => a + b, 0)
  return {
    windowDays: WINDOW_DAYS,
    sessionsTotalComputed: true,
    sessionsTotal: sessions,
    sessionsPerDayComputed: true,
    sessionsPerDay,
    successRateComputed: true,
    successRatePercent: 87.4,
    successRateSampleSize: sessions - 5,
    falseFailureCountComputed: true,
    falseFailureCount: 3,
    costComputed: true,
    costTotalUsd: 412.86,
    costMedianPerSessionUsd: 0.61,
    costSampleSize: sessions - 5,
    costByModelComputed: true,
    costByModel: [
      { modelId: 'anthropic/claude-opus-5', totalUsd: 236.4 },
      { modelId: 'anthropic/claude-sonnet-5', totalUsd: 139.12 },
      { modelId: 'anthropic/claude-next-1', totalUsd: 21.9 },
      { modelId: 'anthropic/claude-haiku-4-5', totalUsd: 15.44 },
    ],
    costByRuntimeComputed: true,
    costByRuntime: [
      { runtimeName: 'opencode', totalUsd: 371.05 },
      { runtimeName: 'pi', totalUsd: 38.2 },
      { runtimeName: null, totalUsd: 3.61 },
    ],
    bootP95Computed: true,
    bootP95Seconds: 41.3,
    bootP95SampleSize: 212,
    topFailureReasonsComputed: true,
    topFailureReasons: [
      { reason: 'timeout', count: 19 },
      { reason: 'failed', count: 14 },
      { reason: 'cancelled', count: 9 },
      { reason: 'never_started', count: 2 },
    ],
  }
}

/** The repositories with enough reviews for every rollup; any other known one reads "not yet computed". */
const REVIEWED: Readonly<Record<string, { scale: number; contested: number }>> = {
  'acme/payroll-api': { scale: 1, contested: 6.2 },
  'acme/storefront-web': { scale: 0.6, contested: 11.8 },
}

function reviewAnalytics(startMs: number, repoFullName: string): ReviewAnalytics {
  const reviewed = REVIEWED[repoFullName]
  if (!reviewed) {
    return { repoFullName, timeseriesComputed: false, timeseries: null, topRiskDriversComputed: false, topRiskDrivers: null, findingOutcomesComputed: false, findingOutcomes: null, findingOutcomesBySource: null, digestContestationRateComputed: false, digestContestationRatePercent: null }
  }
  const k = reviewed.scale
  const timeseries: ReviewAnalyticsDayBucket[] = SESSIONS_PER_DAY.map((n, i) => ({
    day: dayOf(startMs, SESSIONS_PER_DAY.length - 1 - i),
    autoCount: Math.round(n * 0.4 * k),
    needsHumanCount: Math.round(n * 0.25 * k),
    blockCount: i % 7 === 3 ? 1 : 0,
  }))
  const scaled = (n: number) => Math.max(1, Math.round(n * k))
  return {
    repoFullName,
    timeseriesComputed: true,
    timeseries,
    topRiskDriversComputed: true,
    topRiskDrivers: [
      { tag: 'migrations', count: scaled(31) },
      { tag: 'auth', count: scaled(22) },
      { tag: 'dependencies', count: scaled(18) },
      { tag: 'public_api', count: scaled(11) },
      { tag: 'secrets', count: scaled(4) },
    ],
    findingOutcomesComputed: true,
    findingOutcomes: [
      { status: 'fix_merged', count: scaled(48) },
      { status: 'fix_applied', count: scaled(17) },
      { status: 'fixed', count: scaled(7) },
      { status: 'rebutted', count: scaled(12) },
      { status: 'open', count: scaled(9) },
      { status: 'fix_open', count: scaled(3) },
    ],
    findingOutcomesBySource: [
      { source: 'primary', status: 'fix_merged', count: scaled(40) },
      { source: 'primary', status: 'rebutted', count: scaled(10) },
      { source: 'counter_review', status: 'fix_merged', count: scaled(8) },
      { source: 'counter_review_unverified', status: 'rebutted', count: scaled(2) },
      { source: 'not_recorded', status: 'open', count: scaled(3) },
    ],
    digestContestationRateComputed: true,
    digestContestationRatePercent: reviewed.contested,
  }
}

const DIGEST_CHANNELS: Readonly<Record<string, { slack: string[]; linear: string[] }>> = {
  'acme/payroll-api': { slack: ['C04PAYROLL', 'C05RELEASES'], linear: ['acme-payroll'] },
  'acme/storefront-web': { slack: ['C06STOREFRONT'], linear: [] },
}

function knownRepo(ctx: RouteContext): string | null {
  const repo = `${ctx.params.owner}/${ctx.params.repo}`
  return ctx.backend.repos.settings.has(repo) ? repo : null
}

export const ANALYTICS_ROUTES: readonly DemoRoute[] = [
  route('getPlatformAnalytics', 'GET', '/api/analytics', (ctx) => ok(platformAnalytics(ctx.backend.startedAt))),
  route('getReviewAnalytics', 'GET', '/api/repos/:owner/:repo/review-analytics', (ctx) => {
    const repo = knownRepo(ctx)
    return repo === null ? fail(404, 'repo not found') : ok(reviewAnalytics(ctx.backend.startedAt, repo))
  }),
  route('getRepoDigestScope', 'GET', '/api/repos/:owner/:repo/digest-scope', (ctx) => {
    const repo = knownRepo(ctx)
    if (repo === null) return fail(404, 'repo not found')
    const channels = DIGEST_CHANNELS[repo] ?? { slack: [], linear: [] }
    const scope: RepoDigestScope = { repoFullName: repo, slackChannelIds: [...channels.slack], linearOrganizationIds: [...channels.linear], lookbackDays: 30 }
    return ok(scope)
  }),
]
