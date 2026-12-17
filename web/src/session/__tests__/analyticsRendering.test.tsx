// analyticsRendering.test.tsx -- proves the defect this fix exists for is
// gone, at the SCREEN, not just the wire: sessionsTotal/falseFailureCount
// used to carry no computed sentinel at all, so a query failure left them
// at their Go zero value and the handler still returned 200 -- the
// Analytics view then rendered "Sessions: 0" and "False failures: 0,
// target 0" as settled fact on a query that never ran. Fixed by giving
// both fields their own sessionsTotalComputed/falseFailureCountComputed
// sentinel (contracts/rest/v1/dtos.schema.json), identical in kind to
// every other rollup on this DTO.
//
// This suite drives PlatformAnalyticsBody -- AnalyticsView.tsx's own
// pure, presentational half -- directly with hand-built
// PlatformAnalytics fixtures shaped exactly like a real degraded
// response (the *Computed field false, the value at its Go zero/null),
// mirroring workflowRunRendering.test.tsx's own "renderToStaticMarkup,
// no jsdom" precedent. Each case forces exactly ONE rollup's own fetch to
// have failed and asserts BOTH halves of the property: that rollup's own
// tile/chart renders "not available" (never a fabricated value), AND
// every other tile still renders its real, computed value (proving the
// partial-render/resilience posture this handler deliberately keeps,
// rather than failing the whole request).
import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'

import type { PlatformAnalytics, ReviewAnalytics } from '@narvi/contracts/rest-dtos'

import { FindingOutcomesChart, PlatformAnalyticsBody } from '../AnalyticsView'

// healthyAnalytics is a fully-computed baseline -- every rollup succeeded,
// every field carries a real, non-sentinel value. Each test below starts
// from this and degrades exactly ONE rollup's own field(s), the same
// shape internal/adapters/inbound/httpapi.GetPlatformAnalytics actually
// produces when exactly one of its Postgres reads returns an error.
function healthyAnalytics(overrides: Partial<PlatformAnalytics> = {}): PlatformAnalytics {
  return {
    windowDays: 30,
    sessionsTotalComputed: true,
    sessionsTotal: 42,
    sessionsPerDayComputed: true,
    sessionsPerDay: [{ day: '2026-09-07T00:00:00Z', createdCount: 1, activeCount: 1, completedCount: 3, failedCount: 1, cancelledCount: 0 }],
    successRateComputed: true,
    successRatePercent: 75,
    successRateSampleSize: 4,
    falseFailureCountComputed: true,
    falseFailureCount: 0,
    costComputed: true,
    costTotalUsd: 16,
    costMedianPerSessionUsd: 4,
    costSampleSize: 3,
    costByModelComputed: true,
    costByModel: [{ modelId: 'sonnet-5', totalUsd: 16 }],
    costByRuntimeComputed: true,
    costByRuntime: [{ runtimeName: 'pi', totalUsd: 16 }],
    bootP95Computed: true,
    bootP95Seconds: 19.05,
    bootP95SampleSize: 20,
    topFailureReasonsComputed: true,
    topFailureReasons: [{ reason: 'timeout', count: 1 }],
    ...overrides,
  }
}

function render(data: PlatformAnalytics): string {
  return renderToStaticMarkup(<PlatformAnalyticsBody data={data} />)
}

describe('PlatformAnalyticsBody -- the healthy baseline renders every real value, no sentinel text anywhere', () => {
  it('renders sessions, success rate, false failures, cost, and boot p95 as real numbers', () => {
    const html = render(healthyAnalytics())
    expect(html).toContain('<span class="big">42</span>')
    expect(html).toContain('75.0%')
    expect(html).toContain('<span class="big">0</span>')
    expect(html).toContain('$16.00')
    expect(html).toContain('19\u00a0s')
    expect(html).not.toContain('not available')
  })
})

describe('PlatformAnalyticsBody -- the session-outcome-counts query fails: BEFORE this fix this rendered "Sessions: 0" as fact; now it renders "not available"', () => {
  // internal/app/platformanalytics.SessionOutcomeCountsInWindow feeds FOUR
  // wire fields at once (sessionsTotal, sessionsPerDay, successRate,
  // topFailureReasons) -- a fetch failure degrades all four together,
  // exactly as httpapi.GetPlatformAnalytics' own doc comment states.
  const degraded = healthyAnalytics({
    sessionsTotalComputed: false,
    sessionsTotal: 0,
    sessionsPerDayComputed: false,
    sessionsPerDay: null,
    successRateComputed: false,
    successRatePercent: null,
    successRateSampleSize: 0,
    topFailureReasonsComputed: false,
    topFailureReasons: null,
  })
  const html = render(degraded)

  it('the Sessions tile renders "not available", never a fabricated 0', () => {
    expect(html).toContain('Sessions')
    expect(html).toContain('couldn&#x27;t load this count')
    // The specific defect: this string must NEVER appear paired with the
    // Sessions tile's own zero value once sessionsTotalComputed is false.
    expect(html).not.toMatch(/Sessions<\/span>\s*<span class="big">0<\/span>/)
  })

  it('the "Sessions per day" chart renders "not available", not an empty/silent chart', () => {
    expect(html).toContain('Not available yet -- no sessions created in this window.')
  })

  it('the "Top failure reasons" chart renders "not available"', () => {
    expect(html).toContain('Not available yet -- no sessions in this window.')
  })

  it('the Success rate tile still renders its own honest "not available" (unaffected in KIND, since it always had a sentinel)', () => {
    expect(html).toContain('Success rate')
    expect(html).toContain('no resolved sessions yet')
  })

  it('False failures, Cost, and Boot p95 -- rollups that did NOT fail -- still render their real computed values', () => {
    expect(html).toContain('False failures')
    expect(html).toContain('target 0 · watchdog kills later proven alive')
    expect(html).toContain('$16.00')
    expect(html).toContain('19\u00a0s')
  })
})

describe('PlatformAnalyticsBody -- the false-failures COUNT query fails: BEFORE this fix this rendered "target 0, met" as fact; now it renders "not available"', () => {
  const degraded = healthyAnalytics({ falseFailureCountComputed: false, falseFailureCount: 0 })
  const html = render(degraded)

  it('the False failures tile renders "not available", never a fabricated 0/"target met"', () => {
    expect(html).toContain('False failures')
    expect(html).toContain('couldn&#x27;t load this count')
    expect(html).not.toContain('target 0 · watchdog kills later proven alive')
    expect(html).not.toMatch(/False failures<\/span>\s*<span class="big">0<\/span>/)
  })

  it('every other tile -- Sessions, success rate, cost, boot p95 -- still renders its real computed value', () => {
    expect(html).toContain('<span class="big">42</span>')
    expect(html).toContain('75.0%')
    expect(html).toContain('$16.00')
    expect(html).toContain('19\u00a0s')
  })
})

describe('PlatformAnalyticsBody -- the cost-summary query fails', () => {
  // CostByModelInWindow's own doc comment: costByModelComputed mirrors
  // costComputed, "the same underlying 'has any cost data arrived' fact"
  // -- so both degrade together on this one query's failure.
  const degraded = healthyAnalytics({
    costComputed: false,
    costTotalUsd: null,
    costMedianPerSessionUsd: null,
    costSampleSize: 0,
    costByModelComputed: false,
    costByModel: null,
    costByRuntimeComputed: false,
    costByRuntime: null,
  })
  const html = render(degraded)

  it('the Cost tile and the "Cost by model" and "Cost by runtime" charts render "not available", never a fabricated $0.00', () => {
    expect(html).toContain('Cost')
    expect(html).toContain('no costed turns yet')
    expect(html).toContain('Not available yet -- no costed turns in this window.')
    expect(html).not.toContain('$0.00')
  })

  it('Sessions and False failures -- unaffected rollups -- still render their real values', () => {
    expect(html).toContain('<span class="big">42</span>')
    expect(html).toContain('<span class="big">0</span>')
  })
})

describe('PlatformAnalyticsBody -- the boot-p95 query fails', () => {
  const degraded = healthyAnalytics({ bootP95Computed: false, bootP95Seconds: null, bootP95SampleSize: 0 })
  const html = render(degraded)

  it('the Boot p95 tile renders "not available", never a fabricated 0 s', () => {
    expect(html).toContain('Boot p95')
    expect(html).toContain('not available yet')
    expect(html).not.toContain('0\u00a0s')
  })

  it('Sessions and Cost -- unaffected rollups -- still render their real values', () => {
    expect(html).toContain('<span class="big">42</span>')
    expect(html).toContain('$16.00')
  })
})

// §26.5/§26.6's amendment: the finding-outcomes KPI never mixes the
// counter-review additions the server could not count as checked into its
// distribution; they are counted apart, and the per-source breakdown
// gives each source's findings and rebuttals.
function reviewAnalytics(overrides: Partial<ReviewAnalytics> = {}): ReviewAnalytics {
  return {
    repoFullName: 'acme/widgets',
    timeseriesComputed: false,
    timeseries: null,
    topRiskDriversComputed: false,
    topRiskDrivers: null,
    findingOutcomesComputed: true,
    findingOutcomes: [
      { status: 'open', count: 3 },
      { status: 'rebutted', count: 1 },
    ],
    findingOutcomesBySource: [
      { source: 'primary', status: 'open', count: 3 },
      { source: 'primary', status: 'rebutted', count: 1 },
      { source: 'counter_review_unverified', status: 'rebutted', count: 1 },
      { source: 'counter_review_unverified', status: 'open', count: 1 },
    ],
    digestContestationRateComputed: false,
    digestContestationRatePercent: null,
    ...overrides,
  }
}

describe('FindingOutcomesChart -- unverified counter-review additions counted apart (§26.6)', () => {
  it('counts the unverified additions on their own line and lists each source with its rebuttals', () => {
    const html = renderToStaticMarkup(<FindingOutcomesChart data={reviewAnalytics()} />)
    expect(html).toContain('open 3')
    expect(html).toContain('rebutted 1')
    expect(html).toContain('2 unverified counter-review additions, counted apart')
    expect(html).toContain('<dt>primary reviewer</dt><dd>4 findings, 1 rebutted</dd>')
    expect(html).toContain('<dt>counter-review, unverified</dt><dd>2 findings, 1 rebutted</dd>')
  })

  it('draws each status in its state color, as the mockups and the Code review chips do (decision 65)', () => {
    const outcomes = [
      { status: 'fix_merged', count: 6 },
      { status: 'fix_applied', count: 5 },
      { status: 'rebutted', count: 4 },
      { status: 'fix_open', count: 3 },
      { status: 'fix_pending', count: 2 },
      { status: 'open', count: 1 },
    ] as const
    const html = renderToStaticMarkup(<FindingOutcomesChart data={reviewAnalytics({ findingOutcomes: [...outcomes] })} />)
    const want: Record<string, string> = { fix_merged: 'ok', fix_applied: 'ok', rebutted: 'neutral', fix_open: 'warn', fix_pending: 'warn', open: 'crit' }
    for (const o of outcomes) {
      const label = o.status.replace('_', ' ')
      expect(html).toContain(`background:var(--${want[o.status]})" title="${label} · ${o.count}"`)
      expect(html).toContain(`<span><i style="background:var(--${want[o.status]})"></i>${label} ${o.count}</span>`)
    }
    expect(html).not.toContain('var(--accent)')
  })

  it('renders no unverified line when there is none', () => {
    const html = renderToStaticMarkup(
      <FindingOutcomesChart data={reviewAnalytics({ findingOutcomesBySource: [{ source: 'primary', status: 'open', count: 3 }] })} />,
    )
    expect(html).not.toContain('unverified')
  })

  it('a window holding only unverified additions renders their count, and no distribution bar', () => {
    const html = renderToStaticMarkup(
      <FindingOutcomesChart data={reviewAnalytics({ findingOutcomes: [], findingOutcomesBySource: [{ source: 'counter_review_unverified', status: 'open', count: 1 }] })} />,
    )
    expect(html).toContain('1 unverified counter-review addition, counted apart')
    expect(html).not.toContain('outcomebar')
  })

  it('renders "not available" when nothing was computed', () => {
    const html = renderToStaticMarkup(
      <FindingOutcomesChart data={reviewAnalytics({ findingOutcomesComputed: false, findingOutcomes: null, findingOutcomesBySource: null })} />,
    )
    expect(html).toContain('Not available yet')
    expect(html).not.toContain('unverified')
  })
})
