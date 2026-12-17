// analyticsCostByRuntime.test.tsx -- the "Cost by runtime" block
// (technical plan §45.3) through the /analytics route, from a GET
// /api/analytics body as the control plane writes it (JSON text, a null
// runtimeName included) to the bars: one per runtime, spend descending as
// served, the turns with no recorded runtime labelled "not recorded", and
// the block's own "not available yet" state when nothing was costed.
//
// The suite runs in plain Node (vitest.config.ts: no DOM). The route's own
// component and hooks are the real ones, against a QueryClient whose cache
// holds the response; the router is replaced, as a static render has none.
import { describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'

import type { PlatformAnalytics } from '@narvi/contracts/rest-dtos'

import { platformAnalyticsQueryKeys } from '../../api/queryKeys'
// Types only: the route's createFileRoute call needs the route tree's
// FileRoutesByPath, which only the app's own program includes otherwise.
import type {} from '../../routeTree.gen'
import { Route } from '../../routes/analytics'

vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  return { ...actual, createFileRoute: () => (options: object) => ({ options }) }
})

// A response body as GetPlatformAnalytics marshals it: every field the
// contract requires, costByRuntime summing to costTotalUsd.
const RESPONSE = `{
  "windowDays": 30,
  "sessionsTotalComputed": true, "sessionsTotal": 3,
  "sessionsPerDayComputed": false, "sessionsPerDay": null,
  "successRateComputed": false, "successRatePercent": null, "successRateSampleSize": 0,
  "falseFailureCountComputed": true, "falseFailureCount": 0,
  "costComputed": true, "costTotalUsd": 16, "costMedianPerSessionUsd": 4, "costSampleSize": 3,
  "costByModelComputed": true, "costByModel": [{"modelId": "anthropic/claude-sonnet-5", "totalUsd": 16}],
  "costByRuntimeComputed": true,
  "costByRuntime": [{"runtimeName": "opencode", "totalUsd": 10}, {"runtimeName": "pi", "totalUsd": 4}, {"runtimeName": null, "totalUsd": 2}],
  "bootP95Computed": false, "bootP95Seconds": null, "bootP95SampleSize": 0,
  "topFailureReasonsComputed": true, "topFailureReasons": []
}`

function renderRoute(data: PlatformAnalytics): string {
  const client = new QueryClient()
  client.setQueryData(platformAnalyticsQueryKeys.detail(), data)
  const View = Route.options.component
  if (!View) throw new Error('the analytics route has no component')
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <View />
    </QueryClientProvider>,
  )
}

// A chart's own markup: from its heading to the next chart.
function chartBlock(html: string, heading: string): string {
  const start = html.indexOf(`<h4>${heading}</h4>`)
  expect(start).toBeGreaterThan(-1)
  const end = html.indexOf('<div class="chart">', start)
  return html.slice(start, end === -1 ? undefined : end)
}
const costByRuntimeBlock = (html: string) => chartBlock(html, 'Cost by runtime')

// Each bar's label and amount, in order.
function bars(block: string): string[] {
  return [...block.matchAll(/<span class="hl"[^>]*>([^<]*)<\/span>.*?<span class="hv">([^<]*)<\/span>/g)].map((m) => `${m[1]} ${m[2]}`)
}

// What a chart says in place of its bars.
function missing(block: string): string | null {
  return /<p class="notavailable">([^<]*)<\/p>/.exec(block)?.[1] ?? null
}

describe('the analytics route -- Cost by runtime', () => {
  // MUTATION TEST: drop the `?? 'not recorded'` fallback, or filter out the
  // null-named entry, and re-run -- the third bar is gone or unlabelled.
  it('draws one bar per runtime as served, the unrecorded runtimes as "not recorded"', () => {
    const block = costByRuntimeBlock(renderRoute(JSON.parse(RESPONSE) as PlatformAnalytics))
    expect(bars(block)).toEqual(['opencode $10.00', 'pi $4.00', 'not recorded $2.00'])
  })

  it('sits beside Cost by model, which still draws its own bars', () => {
    const html = renderRoute(JSON.parse(RESPONSE) as PlatformAnalytics)
    const model = html.indexOf('<h4>Cost by model</h4>')
    const runtime = html.indexOf('<h4>Cost by runtime</h4>')
    expect(model).toBeGreaterThan(-1)
    expect(runtime).toBeGreaterThan(model)
    expect(html.slice(model, runtime)).toContain('anthropic/claude-sonnet-5')
  })

  it('draws the "not recorded" bar in the lightest steel and its label in --muted, as the mockup does, and a runtime\'s in the label colour', () => {
    const block = costByRuntimeBlock(renderRoute(JSON.parse(RESPONSE) as PlatformAnalytics))
    expect(block).toContain('<span class="hl" style="color:var(--muted)">not recorded</span>')
    expect(block).toContain('<span class="hl">opencode</span>')
    expect(block.match(/class="fill nr"/g)).toHaveLength(1)
    expect(block.match(/class="fill"/g)?.length).toBeGreaterThan(0)
  })

  // The three cost reads find costed turns together (same window, same
  // filter), so a breakdown's missing bars are explained by the Cost tile
  // beside it. MUTATION TEST: say "no costed turns" whenever a breakdown is
  // not computed and re-run -- a failed read, or an older control plane,
  // claims an empty window beside a Cost tile of $16.00.
  const NO_COST = { costComputed: false, costTotalUsd: null, costMedianPerSessionUsd: null, costSampleSize: 0 }
  it.each([
    {
      name: 'nothing costed in the window: both breakdowns say so, as the Cost tile does',
      over: { ...NO_COST, costByModelComputed: false, costByModel: null, costByRuntimeComputed: false, costByRuntime: null },
      model: 'Not available yet -- no costed turns in this window.',
      runtime: 'Not available yet -- no costed turns in this window.',
    },
    {
      name: 'the runtime read failed beside a costed window: no reason it cannot vouch for',
      over: { costByRuntimeComputed: false, costByRuntime: null },
      model: null,
      runtime: "Not available -- couldn&#x27;t load this breakdown.",
    },
    {
      name: 'the model read failed beside a costed window: the same',
      over: { costByModelComputed: false, costByModel: null },
      model: "Not available -- couldn&#x27;t load this breakdown.",
      runtime: null,
    },
    {
      name: 'a control plane that predates costByRuntime: the field is absent',
      over: { costByRuntimeComputed: undefined, costByRuntime: undefined },
      model: null,
      runtime: 'Not available -- this control plane does not report it.',
    },
  ])('$name', ({ over, model, runtime }) => {
    const served = JSON.parse(RESPONSE) as Record<string, unknown>
    for (const [key, value] of Object.entries(over)) {
      if (value === undefined) delete served[key]
      else served[key] = value
    }
    const html = renderRoute(served as unknown as PlatformAnalytics)
    expect(missing(chartBlock(html, 'Cost by model'))).toBe(model)
    expect(missing(costByRuntimeBlock(html))).toBe(runtime)
    if (runtime !== null) expect(bars(costByRuntimeBlock(html))).toEqual([])
  })
})
