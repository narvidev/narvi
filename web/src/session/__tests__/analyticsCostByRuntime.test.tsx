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

// The block's own markup: from its heading to the next chart.
function costByRuntimeBlock(html: string): string {
  const start = html.indexOf('<h4>Cost by runtime</h4>')
  expect(start).toBeGreaterThan(-1)
  const end = html.indexOf('<div class="chart">', start)
  return html.slice(start, end === -1 ? undefined : end)
}

// Each bar's label and amount, in order.
function bars(block: string): string[] {
  return [...block.matchAll(/<span class="hl">([^<]*)<\/span>.*?<span class="hv">([^<]*)<\/span>/g)].map((m) => `${m[1]} ${m[2]}`)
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

  // MUTATION TEST: read costByModelComputed instead of costByRuntimeComputed
  // and re-run -- the block draws nothing instead of saying why.
  it('says "not available yet" when no turn was costed in the window', () => {
    const data = { ...(JSON.parse(RESPONSE) as PlatformAnalytics), costByRuntimeComputed: false, costByRuntime: null }
    const block = costByRuntimeBlock(renderRoute(data))
    expect(block).toContain('Not available yet -- no costed turns in this window.')
    expect(bars(block)).toEqual([])
  })
})
