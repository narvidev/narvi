// composerModelChange.test.tsx -- the model list changes under a choice the
// composer already holds (GET /api/models follows the deployment's default
// runtime and the credentials it stores, technical plan §45.3): the choice
// stays the one shown, marked "not listed", what is sent is what is shown,
// and the person can change it. The composer mounts with react-dom's client
// renderer, resolved inline in a probe (fixtures/headless.tsx).
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

vi.hoisted(() => {
  const g = globalThis as { window?: object }
  g.window ??= { addEventListener() {}, removeEventListener() {} }
})

import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { notifyManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'

import type { ModelCatalog } from '@narvi/contracts/rest-dtos'

import * as endpoints from '../../api/endpoints'
import { modelCatalogQueryKeys } from '../../api/queryKeys'
import { Composer } from '../Composer'
import { buttonNamed, click, headlessContainer, nodesIn, resolve, textOf, type Host, type Resolved } from './fixtures/headless'

const host = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean; window?: object }
let root: Root
let client: QueryClient
let drawn: Resolved[] = []

function Probe() {
  drawn = resolve(Composer({ sessionId: 's1', sessionRuntime: 'pi', sandboxStatus: 'ready', hasOpenTurn: false, mayPrompt: true }), new Set(['AttachmentChip']))
  return null
}

const catalog = (provider: string, id: string, name: string, variants: string[]): ModelCatalog => ({
  providers: [{ id: provider, models: [{ id, name, contextWindow: 200_000, toolCall: true, reasoning: true, variants, cost: { input: 1, output: 2, cacheRead: null, cacheWrite: null } }] }],
  settingsModels: [],
})
const OPENCODES = catalog('openai', 'gpt-4.1', 'GPT-4.1', ['none', 'high'])
const PIS = catalog('openai', 'gpt-5.5', 'GPT-5.5', ['off', 'high'])

beforeEach(async () => {
  notifyManager.setScheduler((cb) => setTimeout(cb, 0))
  const { container, view } = headlessContainer()
  host.IS_REACT_ACT_ENVIRONMENT = true
  host.window = view
  client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } })
  client.setQueryData(modelCatalogQueryKeys.all(), OPENCODES)
  root = createRoot(container)
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <Probe />
      </QueryClientProvider>,
    )
  })
})

afterEach(async () => {
  await act(async () => root.unmount())
  client.clear()
  delete host.window
  delete host.IS_REACT_ACT_ENVIRONMENT
  vi.restoreAllMocks()
})

const field = (tag: string, label: string): Host => {
  const found = nodesIn(drawn, tag).find((n) => n.props['aria-label'] === label)
  if (!found) throw new Error(`no ${label}`)
  return found
}
/** What a select shows: the text of the option its value names, or null when none does, where a browser shows its first option. */
const shown = (label: string): string | null => {
  const select = field('select', label)
  const option = nodesIn(select.children, 'option').find((o) => o.props.value === select.props.value)
  return option ? textOf(option) : null
}
const change = (tag: string, label: string, value: string) => act(async () => (field(tag, label).props.onChange as (e: object) => void)({ target: { value } }))
const listBecomes = (next: ModelCatalog) =>
  act(async () => {
    client.setQueryData(modelCatalogQueryKeys.all(), next)
    await new Promise((done) => setTimeout(done, 0))
  })

it('keeps the model and the effort chosen shown, and sends them, once the list has neither', async () => {
  const sent = vi.spyOn(endpoints, 'createTurn').mockReturnValue(new Promise(() => undefined))
  await change('select', 'Model', 'openai/gpt-4.1')
  await change('select', 'Reasoning effort', 'none')
  expect([shown('Model'), shown('Reasoning effort')]).toEqual(['GPT-4.1', 'none'])

  await listBecomes(PIS)
  expect([shown('Model'), shown('Reasoning effort')]).toEqual(['openai/gpt-4.1 (not listed)', 'none (not listed)'])
  expect(field('select', 'Reasoning effort').props.disabled).toBe(false)

  await change('textarea', 'Prompt', 'go')
  await act(async () => click(buttonNamed(drawn, 'Send')))
  expect(sent.mock.calls[0]?.[1]).toMatchObject({ prompt: 'go', modelId: 'openai/gpt-4.1', effort: 'none' })
})

it('lets the person choose another, or the default, and forgets the one not listed', async () => {
  await change('select', 'Model', 'openai/gpt-4.1')
  await change('select', 'Reasoning effort', 'none')
  await listBecomes(PIS)
  await change('select', 'Model', 'openai/gpt-5.5')
  expect([shown('Model'), shown('Reasoning effort')]).toEqual(['GPT-5.5', 'Default effort'])
  expect(textOf(field('select', 'Model'))).not.toContain('not listed')

  await change('select', 'Model', '')
  expect([shown('Model'), shown('Reasoning effort')]).toEqual(['Default model', 'Effort · default'])
})
