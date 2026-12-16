// modelsPanelConfirm.test.tsx -- a price outside the band takes a second
// administrator (technical plan §45.3, decision 10): Confirm prices is
// offered to an administrator other than the one who set this revision's
// prices, never to that one, who is told another must confirm; a
// deployment with one administrator is told it cannot activate the model;
// and every other row action follows what the server accepts in the row's
// state.
import { createElement, type ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'

import type { AddedModel } from '@narvi/contracts/rest-dtos'

import { memberQueryKeys, addedModelQueryKeys } from '../../api/queryKeys'
import { AddedModelRow, ModelsPanel } from '../ModelsPanel'
import { CONFIRM_NEEDED_NOTICE, ONE_ADMIN_NOTICE, adminCountOf, rowActions } from '../modelsFormat'
import { ADMIN_ID, NOW_MS, OTHER_ADMIN_ID, addedModel, awaitingConfirmation, passedProbe } from './fixtures/addedModel'

// A probe's session link is a TanStack Router <Link>, which a static render
// cannot build without a router: it renders as a bare anchor.
vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  return { ...actual, Link: ({ children }: { children?: ReactNode }) => createElement('a', null, children) }
})

function renderRow(model: AddedModel, userId: string, adminCount: number | null = 2): string {
  return renderToStaticMarkup(
    <QueryClientProvider client={new QueryClient()}>
      <table>
        <tbody>
          <AddedModelRow model={model} isAdmin userId={userId} adminCount={adminCount} nowMs={NOW_MS} />
        </tbody>
      </table>
    </QueryClientProvider>,
  )
}

const CONFIRM = '>Confirm prices</button>'

describe('Confirm prices -- an administrator other than the price setter', () => {
  it('is offered to an administrator who did not set the prices', () => {
    const html = renderRow(awaitingConfirmation(OTHER_ADMIN_ID), ADMIN_ID)
    expect(html).toContain(CONFIRM)
    expect(html).not.toContain('You set these prices')
  })

  it('is never offered to the administrator who set them, who is told another must confirm', () => {
    const html = renderRow(awaitingConfirmation(ADMIN_ID), ADMIN_ID)
    expect(html).not.toContain(CONFIRM)
    expect(html).toContain('You set these prices, so another administrator must confirm them.')
    expect(html).not.toContain('>Probe again</button>')
  })

  it('is offered for nothing in band: an active model, or one whose probe is pending', () => {
    expect(renderRow(addedModel(), ADMIN_ID)).not.toContain(CONFIRM)
    expect(renderRow(addedModel({ status: 'inactive', inactiveReason: 'probe_pending', lastProbe: undefined }), ADMIN_ID)).not.toContain(CONFIRM)
  })

  it('tells the administrator who set these prices, alone on the deployment, that they can never be confirmed', () => {
    const html = renderRow(awaitingConfirmation(ADMIN_ID), ADMIN_ID, 1)
    expect(html).toContain(ONE_ADMIN_NOTICE)
    expect(renderRow(awaitingConfirmation(ADMIN_ID), ADMIN_ID, 2)).not.toContain(ONE_ADMIN_NOTICE)
  })

  it('offers the sole administrator who did not set the prices Confirm prices, never the notice that nobody can', () => {
    const html = renderRow(awaitingConfirmation(OTHER_ADMIN_ID), ADMIN_ID, 1)
    expect(html).toContain(CONFIRM)
    expect(html).toContain(CONFIRM_NEEDED_NOTICE)
    expect(html).not.toContain(ONE_ADMIN_NOTICE)
  })

  it('counts the enabled administrators only', () => {
    expect(adminCountOf([{ role: 'admin', disabled: false }, { role: 'admin', disabled: true }, { role: 'maintainer', disabled: false }])).toBe(1)
  })

  it('reads the administrator count from the members list, for an administrator', () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(addedModelQueryKeys.list(), { models: [awaitingConfirmation(ADMIN_ID)] })
    client.setQueryData(memberQueryKeys.list(), { members: [{ id: ADMIN_ID, email: 'a@acme.example', displayName: 'A', role: 'admin', disabled: false, createdAt: '2026-01-01T00:00:00Z', identities: [] }], pendingLinkPrompts: [] })
    const html = renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <ModelsPanel role="admin" userId={ADMIN_ID} nowMs={NOW_MS} />
      </QueryClientProvider>,
    )
    expect(html.split(ONE_ADMIN_NOTICE).length - 1).toBe(2)
  })
})

describe('the row actions follow what the server accepts', () => {
  const admin = { isAdmin: true, userId: ADMIN_ID }
  const CASES: { name: string; model: AddedModel; want: string[] }[] = [
    { name: 'active', model: addedModel(), want: ['edit', 'probeAgain', 'retire'] },
    { name: 'awaiting confirmation, someone else set the prices', model: awaitingConfirmation(OTHER_ADMIN_ID), want: ['edit', 'confirmPrices', 'retire'] },
    { name: 'awaiting confirmation, the caller set the prices', model: awaitingConfirmation(ADMIN_ID), want: ['edit', 'confirmBySomeoneElse', 'retire'] },
    { name: 'probe running', model: addedModel({ status: 'inactive', inactiveReason: 'probe_running' }), want: ['edit', 'retire'] },
    {
      name: 'default removed',
      model: addedModel({ status: 'inactive', inactiveReason: 'default_removed', defaultEffort: 'xhigh', declaredEfforts: ['low', 'xhigh'], lastProbe: passedProbe({ keptEfforts: ['low'], removedEfforts: { xhigh: 'refused' } }) }),
      want: ['edit', 'pickDefault', 'probeAgain', 'retire'],
    },
    { name: 'probe failed', model: addedModel({ status: 'inactive', inactiveReason: 'probe_failed' }), want: ['edit', 'probeAgain', 'retire'] },
    { name: 'superseded', model: addedModel({ status: 'inactive', inactiveReason: 'superseded' }), want: ['retire'] },
    { name: 'retired', model: addedModel({ status: 'inactive', inactiveReason: 'retired', retiredAt: '2026-11-30T08:00:00Z' }), want: ['restore'] },
  ]

  it.each(CASES)('$name', ({ model, want }) => {
    const actions = rowActions(model, admin)
    expect(
      Object.entries(actions)
        .filter(([, on]) => on)
        .map(([name]) => name)
        .sort(),
    ).toEqual([...want].sort())
  })

  it('offers Pick default among the efforts the probe kept, and Restore alone on a retired model', () => {
    const picked = renderRow(addedModel({ status: 'inactive', inactiveReason: 'default_removed', defaultEffort: 'xhigh', declaredEfforts: ['low', 'medium', 'xhigh'], lastProbe: passedProbe({ keptEfforts: ['low', 'medium'], removedEfforts: { xhigh: 'refused' } }) }), ADMIN_ID)
    expect(picked).toContain('>Pick default</button>')
    expect(picked).toContain('<option value="low">low</option><option value="medium" selected="">medium</option></select>')
    const retired = renderRow(addedModel({ status: 'inactive', inactiveReason: 'retired', retiredAt: '2026-11-30T08:00:00Z' }), ADMIN_ID)
    expect(retired).toContain('>Restore</button>')
    for (const other of ['>Edit</button>', '>Retire</button>', '>Probe again</button>', CONFIRM]) expect(retired).not.toContain(other)
  })
})
