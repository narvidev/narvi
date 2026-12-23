// modelsPanel.test.tsx -- Settings → Models (ModelsPanel.tsx, technical plan
// §45.3, mockups.html decision 62): every row reads its status chip, in the
// tone decision 62 gives it, with the reason under it; the efforts, prices
// and last probe as the server answered them; an empty list says so; and
// every administrator-typed string stays text.
//
// Plain Node, no DOM, like every render test here: the real hooks run
// against a QueryClient whose cache holds the server's answer. A probe's
// session link is a TanStack Router <Link>, which a static render cannot
// build: it renders as an anchor naming its target.
import { createElement, type ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'

import type { AddedModel } from '@narvi/contracts/rest-dtos'

import { addedModelQueryKeys } from '../../api/queryKeys'
import { AddedModelRow, ModelsPanel } from '../ModelsPanel'
import { addedModelChip, addedModelReasonText, formatUsd, lastProbeLines } from '../modelsFormat'
import { ADMIN_ID, NOW_MS, addedModel, awaitingConfirmation, passedProbe } from './fixtures/addedModel'

vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  return { ...actual, Link: ({ children, to, params }: { children?: ReactNode; to?: string; params?: Record<string, string> }) => createElement('a', { 'data-to': to, 'data-params': JSON.stringify(params ?? {}) }, children) }
})

function renderRow(model: AddedModel, opts: { isAdmin?: boolean; userId?: string; adminCount?: number | null } = {}): string {
  const client = new QueryClient()
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <table>
        <tbody>
          <AddedModelRow model={model} isAdmin={opts.isAdmin ?? false} userId={opts.userId} adminCount={opts.adminCount ?? null} nowMs={NOW_MS} />
        </tbody>
      </table>
    </QueryClientProvider>,
  )
}

function renderPanel(models: AddedModel[], role = 'viewer'): string {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(addedModelQueryKeys.list(), { models })
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <ModelsPanel role={role} userId={ADMIN_ID} nowMs={NOW_MS} />
    </QueryClientProvider>,
  )
}

const inactive = (reason: string, overrides: Partial<AddedModel> = {}) => addedModel({ status: 'inactive', inactiveReason: reason, ...overrides })

// Each reason the server answers (AddedModel.inactiveReason), the chip
// decision 62 draws for it, and words the line under it must carry.
const CASES: { name: string; model: AddedModel; tone: string; label: string; reason: string[] | null }[] = [
  { name: 'active', model: addedModel(), tone: 'ok', label: 'active', reason: null },
  { name: 'awaiting confirmation', model: awaitingConfirmation(ADMIN_ID), tone: 'warn', label: 'awaiting confirmation', reason: ['input $3,000.00 is outside $0.01 to $100.00. Another administrator must confirm these prices before the model is probed.'] },
  { name: 'probe pending', model: inactive('probe_pending', { lastProbe: undefined }), tone: 'warn', label: 'probe pending', reason: ['Waiting for its probe at this revision.'] },
  {
    name: 'probe pending, a retry due after an inconclusive probe',
    model: inactive('probe_pending', { lastProbe: passedProbe({ status: 'inconclusive', reason: 'deadline', keptEfforts: undefined }) }),
    tone: 'warn',
    label: 'probe pending',
    reason: ['inconclusive (deadline: it did not finish before its deadline); a retry is due.'],
  },
  { name: 'probe running', model: inactive('probe_running', { lastProbe: passedProbe({ status: 'running', finishedAt: null, runtimeVersion: null, keptEfforts: undefined }) }), tone: 'warn', label: 'probe running', reason: ['Its probe at this revision is running'] },
  { name: 'runtime changed', model: inactive('runtime_changed', { lastProbe: passedProbe({ runtimeVersion: '1.7.2' }) }), tone: 'warn', label: 'runtime changed', reason: ['The runtime version changed since its last passing probe; it is probed again automatically.'] },
  {
    name: 'default removed',
    model: inactive('default_removed', { declaredEfforts: ['low', 'medium', 'high', 'xhigh'], defaultEffort: 'xhigh', lastProbe: passedProbe({ keptEfforts: ['low', 'medium', 'high'], removedEfforts: { xhigh: 'refused' } }) }),
    tone: 'warn',
    label: 'default removed',
    reason: ['The probe did not keep xhigh, the default. Pick one of low, medium, high.'],
  },
  {
    name: 'probe failed',
    model: inactive('probe_failed', { lastProbe: passedProbe({ status: 'failed', reason: 'no_deployment_credential', keptEfforts: undefined, sessionId: null }) }),
    tone: 'crit',
    label: 'probe failed',
    reason: ['no_deployment_credential: the probe repository resolves no deployment credential pi accepts for this provider; no session was created. Edit it, or probe it again.'],
  },
  { name: 'probe inconclusive', model: inactive('probe_inconclusive', { lastProbe: passedProbe({ status: 'inconclusive', reason: 'mixed_runtime_versions', keptEfforts: undefined }) }), tone: 'crit', label: 'probe inconclusive', reason: ['up to the retry cap. Probe it again.', 'mixed_runtime_versions: its turns ran on two runtime versions'] },
  { name: 'unpriced', model: inactive('unpriced'), tone: 'crit', label: 'unpriced', reason: ['An input or output price is not above 0'] },
  { name: 'superseded', model: inactive('superseded'), tone: 'neutral', label: 'superseded', reason: ["pi&#x27;s generated catalogue now lists this id, so the generated model serves; this row never does."] },
  { name: 'retired', model: inactive('retired', { retiredAt: '2026-11-30T08:00:00Z' }), tone: 'neutral', label: 'retired', reason: ['Retired 2026-11-30. Restoring it is a new revision, probed before it serves.'] },
  { name: 'a reason this client predates', model: inactive('provider_sunset'), tone: 'neutral', label: 'provider sunset', reason: ['Not active: provider_sunset.'] },
]

describe('ModelsPanel -- each status chip, and the reason under it', () => {
  it.each(CASES)('$name', ({ model, tone, label, reason }) => {
    expect(addedModelChip(model)).toEqual({ tone, label })
    const html = renderRow(model)
    expect(html).toContain(`<span class="chip ${tone}"><span class="dot"></span>${label}</span>`)
    if (reason === null) {
      expect(addedModelReasonText(model)).toBeNull()
    } else {
      for (const words of reason) expect(html).toContain(words)
    }
  })
})

describe('ModelsPanel -- what a row reads', () => {
  it('names the model as a turn names it, its display name, window and revision, the default effort marked, and the four prices', () => {
    const html = renderRow(addedModel({ revision: 2 }))
    expect(html).toContain('anthropic/claude-next-1')
    expect(html).toContain('Claude Next · 200,000\u00a0tokens · revision 2')
    expect(html).toContain('<span class="nw">low</span></span><span> <span class="nw">· <b>medium</b></span></span><span> <span class="nw">· high</span></span>')
    for (const price of ['in $2.50', 'out $10.00', 'cache read $0.25', 'cache write $3.00']) expect(html).toContain(price)
  })

  it('marks an out-of-band price, and a removed effort with its verdict', () => {
    expect(renderRow(awaitingConfirmation(ADMIN_ID))).toContain('<span class="outband">in $3,000.00</span>')
    const html = renderRow(inactive('default_removed', { declaredEfforts: ['low', 'medium', 'high', 'xhigh'], defaultEffort: 'xhigh', lastProbe: passedProbe({ keptEfforts: ['low', 'medium', 'high'], removedEfforts: { xhigh: 'refused' } }) }))
    expect(html).toContain('<s>xhigh</s>')
    expect(html).toContain('xhigh removed: refused')
  })

  const free = (what: string, them: string) => `<div class="idline warntext">${what} $0.00, which counts as free: if the provider charges for ${them}, this model&#x27;s recorded cost is too low.</div>`

  it.each([
    { provider: 'anthropic', cacheRead: 0, cacheWrite: 2.5, warning: free('cache read is', 'it'), marked: ['cache read $0.00'] },
    { provider: 'google', cacheRead: 0, cacheWrite: 2.5, warning: free('cache read is', 'it'), marked: ['cache read $0.00'] },
    { provider: 'openai', cacheRead: 0, cacheWrite: 2.5, warning: free('cache read is', 'it'), marked: ['cache read $0.00'] },
    { provider: 'anthropic', cacheRead: 0.2, cacheWrite: 0, warning: free('cache write is', 'it'), marked: ['cache write $0.00'] },
    { provider: 'google', cacheRead: 0.2, cacheWrite: 0, warning: null, marked: [] },
    { provider: 'openai', cacheRead: 0.2, cacheWrite: 0, warning: null, marked: [] },
    { provider: 'anthropic', cacheRead: 0, cacheWrite: 0, warning: free('cache read and cache write are', 'them'), marked: ['cache read $0.00', 'cache write $0.00'] },
    { provider: 'google', cacheRead: 0, cacheWrite: 0, warning: free('cache read is', 'it'), marked: ['cache read $0.00'] },
    { provider: 'anthropic', cacheRead: 0.000001, cacheWrite: 0.000001, warning: null, marked: [] },
  ] as const)('$provider, cache read $cacheRead and write $cacheWrite beside a paid input: warns where 0 looks like a mistake', ({ provider, cacheRead, cacheWrite, warning, marked }) => {
    const prices = { input: 2, output: 8, cacheRead, cacheWrite }
    for (const model of [addedModel({ provider, prices }), inactive('retired', { provider, prices })]) {
      const html = renderRow(model)
      if (warning === null) expect(html).not.toContain('counts as free')
      else expect(html).toContain(warning)
      expect([...html.matchAll(/<span class="warntext">([^<]*)<\/span>/g)].map((m) => m[1])).toEqual(marked)
    }
  })

  it('warns of no cache price beside an unpaid input', () => {
    expect(renderRow(addedModel({ prices: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 } }))).not.toMatch(/warntext|counts as free/)
  })

  it("reads the last probe's status, pin and age, and links its session by its id", () => {
    const html = renderRow(addedModel())
    expect(html).toContain('passed · pi 1.8.0')
    expect(html).toContain('2\u00a0h ago')
    expect(html).toContain('data-to="/session/$sessionId" data-params="{&quot;sessionId&quot;:&quot;0f1e2d3c-4b5a-4968-8776-655443322110&quot;}"')
    expect(lastProbeLines(undefined, NOW_MS)).toEqual({ head: 'none at this revision', when: null })
    expect(lastProbeLines(passedProbe({ status: 'queued', trigger: 'retry', finishedAt: null, queuedAt: '2026-12-15T11:57:00Z' }), NOW_MS)).toEqual({ head: 'queued (retry)', when: 'since 3\u00a0min' })
  })

  it('formats a price with two to six decimals and grouped thousands', () => {
    expect([formatUsd(3), formatUsd(0.000001), formatUsd(1800), formatUsd(0.125)]).toEqual(['$3.00', '$0.000001', '$1,800.00', '$0.125'])
  })

  it('keeps an administrator-typed id, name and probe repository as text', () => {
    const html = renderRow(addedModel({ modelId: 'x<img src=x onerror=alert(1)>', name: '<script>alert(1)</script>' }), { isAdmin: true, userId: ADMIN_ID })
    expect(html).not.toContain('<img')
    expect(html).not.toContain('<script>')
    expect(html).toContain('&lt;script&gt;')
  })
})

describe('ModelsPanel -- the table, and the empty state', () => {
  it('lists every model the server answered, in its order, under the five columns', () => {
    const html = renderPanel([addedModel(), awaitingConfirmation(ADMIN_ID)])
    expect(html).toContain('<th>Model</th><th>Efforts</th><th>Prices per million tokens</th><th>Status</th><th>Last probe</th>')
    expect(html.indexOf('anthropic/claude-next-1')).toBeLessThan(html.indexOf('anthropic/claude-next-2'))
    expect(html).toContain('pi only · audited · the generated catalogue is never edited')
  })

  it('says no model has been added, and draws no table, when the list is empty', () => {
    const html = renderPanel([])
    expect(html).toContain('No model has been added.')
    expect(html).not.toContain('<table')
  })
})
