// modelsPanelWrites.test.tsx -- what each write of the Models tab sends and
// refreshes (ModelsPanel.tsx). An edit is sent at the revision its draft
// was read at, never the row's latest, so a row another administrator
// changed meanwhile answers 409 instead of being overwritten; after a 409
// the draft is read again from the fresh row. Every row action sends the
// body the server reads, at the row's revision; every write refreshes the
// catalogue's key, under which both the list and GET /api/models'
// settingsModels sit; and a draft the server would refuse is never sent.
//
// A static render keeps no state between two renders, so React's useState
// is replaced, for the components under test alone, by slots that persist
// across renders in call order: what React does for an instance it does not
// remount. useMutation is wrapped to record each call's options.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactQuery from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'
import type * as React from 'react'

import type { AddedModel } from '@narvi/contracts/rest-dtos'

import * as endpoints from '../../api/endpoints'
import { ApiError } from '../../api/http'
import { addedModelQueryKeys, modelCatalogQueryKeys } from '../../api/queryKeys'
import { AddedModelRow, ModelForm } from '../ModelsPanel'
import { type DraftError, draftFromModel, submitUnlessRefused } from '../modelsFormat'
import { ADMIN_ID, NOW_MS, OTHER_ADMIN_ID, addedModel, awaitingConfirmation, passedProbe } from './fixtures/addedModel'

type Captured = { mutationFn?: (arg?: unknown) => Promise<unknown>; onSuccess?: (...args: unknown[]) => unknown; onError?: (...args: unknown[]) => unknown }

const hooks = vi.hoisted(() => ({ mutations: [] as Captured[], persist: false, slots: [] as unknown[], next: 0 }))

vi.mock('react', async (importOriginal) => {
  const actual = await importOriginal<typeof React>()
  const useState = ((initial: unknown) => {
    if (!hooks.persist) return actual.useState(initial)
    const i = hooks.next++
    if (!(i in hooks.slots)) hooks.slots[i] = typeof initial === 'function' ? (initial as () => unknown)() : initial
    const set = (value: unknown) => {
      hooks.slots[i] = typeof value === 'function' ? (value as (prev: unknown) => unknown)(hooks.slots[i]) : value
    }
    return [hooks.slots[i], set]
  }) as typeof actual.useState
  return { ...actual, useState }
})

// A probe's session link is a TanStack Router <Link>, which a static render
// cannot build without a router: it renders as a bare anchor.
vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  const { createElement } = await import('react')
  return { ...actual, Link: ({ children }: { children?: React.ReactNode }) => createElement('a', null, children) }
})

vi.mock('@tanstack/react-query', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactQuery>()
  const useMutation = ((...args: Parameters<typeof actual.useMutation>) => {
    hooks.mutations.push(args[0] as Captured)
    return actual.useMutation(...args)
  }) as typeof actual.useMutation
  return { ...actual, useMutation }
})

afterEach(() => {
  hooks.mutations.length = 0
  hooks.persist = false
  hooks.slots.length = 0
  hooks.next = 0
  vi.restoreAllMocks()
})

function newClient(): QueryClient {
  const client = new QueryClient()
  client.setQueryData(modelCatalogQueryKeys.all(), { providers: [], settingsModels: [] })
  client.setQueryData(addedModelQueryKeys.list(), { models: [] })
  return client
}

/** renderForm renders the edit form of model as one instance would be rendered again: its state kept from the last render. */
function renderForm(client: QueryClient, model: AddedModel): { html: string; save: Captured } {
  hooks.persist = true
  hooks.next = 0
  hooks.mutations.length = 0
  const html = renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <ModelForm model={model} adminCount={2} onDone={() => undefined} />
    </QueryClientProvider>,
  )
  return { html, save: hooks.mutations[0] ?? {} }
}

const AT_3 = addedModel({ revision: 3, prices: { input: 2.5, output: 10, cacheRead: 0.25, cacheWrite: 3 } })
const AT_4 = addedModel({ revision: 4, prices: { input: 3, output: 10, cacheRead: 0.25, cacheWrite: 3 } })

describe('an edit is sent at the revision its draft was read at', () => {
  it('sends the older revision when the list reloads at a higher one under the open form, so the server answers 409', async () => {
    const put = vi.spyOn(endpoints, 'updateAddedModel').mockResolvedValue(AT_4)
    const client = newClient()
    renderForm(client, AT_3)
    const { html, save } = renderForm(client, AT_4)
    expect(html).toContain('value="2.5"')
    await save.mutationFn?.(draftFromModel(AT_3))
    expect(put.mock.calls.map((c) => [c[0], c[1].revision, c[1].prices.input])).toEqual([[AT_3.id, 3, 2.5]])
  })

  it('reads the draft again from the fresh row after a 409, and sends it at the fresh revision', async () => {
    const put = vi.spyOn(endpoints, 'updateAddedModel').mockResolvedValue(AT_4)
    const client = newClient()
    renderForm(client, AT_3)
    const { save } = renderForm(client, AT_4)
    save.onError?.(new ApiError(409, 'this model changed since you read it: read it again', null), undefined, undefined)
    expect(client.getQueryState(modelCatalogQueryKeys.all())?.isInvalidated).toBe(true)
    renderForm(client, AT_4)
    const reread = renderForm(client, AT_4)
    expect(reread.html).toContain('value="3"')
    expect(reread.html).not.toContain('value="2.5"')
    await reread.save.mutationFn?.(draftFromModel(AT_4))
    expect(put.mock.calls.map((c) => c[1].revision)).toEqual([4])
  })

  it('creates a model from its draft, with no revision', async () => {
    const post = vi.spyOn(endpoints, 'createAddedModel').mockResolvedValue(AT_3)
    hooks.mutations.length = 0
    renderToStaticMarkup(
      <QueryClientProvider client={newClient()}>
        <ModelForm adminCount={2} onDone={() => undefined} />
      </QueryClientProvider>,
    )
    await hooks.mutations[0]?.mutationFn?.(draftFromModel(AT_3))
    expect(post.mock.calls[0]?.[0]).toMatchObject({ provider: 'anthropic', modelId: 'claude-next-1', prices: { input: 2.5 } })
    expect(Object.keys(post.mock.calls[0]?.[0] ?? {})).not.toContain('revision')
  })
})

function renderRow(client: QueryClient, model: AddedModel): Captured[] {
  hooks.mutations.length = 0
  renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <table>
        <tbody>
          <AddedModelRow model={model} isAdmin userId={ADMIN_ID} adminCount={2} nowMs={NOW_MS} />
        </tbody>
      </table>
    </QueryClientProvider>,
  )
  return [...hooks.mutations]
}

describe('each row action sends the body the server reads, at the row revision', () => {
  it('confirms the prices of the revision read, and retires by id', async () => {
    const confirm = vi.spyOn(endpoints, 'confirmAddedModelPrices').mockResolvedValue(addedModel())
    const retire = vi.spyOn(endpoints, 'retireAddedModel').mockResolvedValue(addedModel())
    const model = { ...awaitingConfirmation(OTHER_ADMIN_ID), revision: 7 }
    for (const m of renderRow(newClient(), model)) await m.mutationFn?.(undefined)
    expect(confirm.mock.calls).toEqual([[model.id, { revision: 7 }]])
    expect(retire.mock.calls).toEqual([[model.id]])
  })

  it('picks the default chosen, at the row revision, and asks for a probe by id', async () => {
    const pick = vi.spyOn(endpoints, 'setAddedModelDefault').mockResolvedValue(addedModel())
    const probe = vi.spyOn(endpoints, 'probeAddedModel').mockResolvedValue(addedModel())
    vi.spyOn(endpoints, 'retireAddedModel').mockResolvedValue(addedModel())
    const model = addedModel({ revision: 5, status: 'inactive', inactiveReason: 'default_removed', declaredEfforts: ['low', 'medium', 'xhigh'], defaultEffort: 'xhigh', lastProbe: passedProbe({ keptEfforts: ['low', 'medium'], removedEfforts: { xhigh: 'refused' } }) })
    const [pickDefault, ...others] = renderRow(newClient(), model)
    await pickDefault?.mutationFn?.('low')
    for (const m of others) await m.mutationFn?.(undefined)
    expect(pick.mock.calls).toEqual([[model.id, { revision: 5, defaultEffort: 'low' }]])
    expect(probe.mock.calls).toEqual([[model.id]])
  })

  it('restores a retired model by id', async () => {
    const restore = vi.spyOn(endpoints, 'restoreAddedModel').mockResolvedValue(addedModel())
    for (const m of renderRow(newClient(), addedModel({ status: 'inactive', inactiveReason: 'retired', retiredAt: '2026-11-30T08:00:00Z' }))) await m.mutationFn?.(undefined)
    expect(restore.mock.calls).toEqual([[addedModel().id]])
  })

  it('refreshes the catalogue key on every success, the list and settingsModels with it', () => {
    const client = newClient()
    const [confirm] = renderRow(client, awaitingConfirmation(OTHER_ADMIN_ID))
    confirm?.onSuccess?.(addedModel(), undefined, undefined)
    expect(client.getQueryState(modelCatalogQueryKeys.all())?.isInvalidated).toBe(true)
    expect(client.getQueryState(addedModelQueryKeys.list())?.isInvalidated).toBe(true)
  })

  it('leaves the cache as it is on a failure other than 409', () => {
    const client = newClient()
    const [confirm] = renderRow(client, awaitingConfirmation(OTHER_ADMIN_ID))
    confirm?.onError?.(new ApiError(500, 'internal error', null), undefined, undefined)
    expect(client.getQueryState(modelCatalogQueryKeys.all())?.isInvalidated).toBe(false)
  })
})

describe('a draft the server would refuse is never sent', () => {
  const problem: DraftError = { field: 'prices.input', message: 'prices.input: must be above 0' }

  it('shows every problem instead of sending', () => {
    const send = vi.fn()
    const show = vi.fn()
    submitUnlessRefused([problem], send, show)
    expect([send.mock.calls.length, show.mock.calls.length]).toEqual([0, 1])
  })

  it('sends a draft with no problem', () => {
    const send = vi.fn()
    const show = vi.fn()
    submitUnlessRefused([], send, show)
    expect([send.mock.calls.length, show.mock.calls.length]).toEqual([1, 0])
  })
})
