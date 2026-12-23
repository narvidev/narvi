// modelsPanelForm.test.tsx -- the Models tab's add and edit form
// (ModelForm, modelsFormat.ts's draftErrors): it refuses what the server
// refuses (prices above 0, efforts a non-empty subset in pi's order, the
// default among them, the context window's bounds, the model id's pattern,
// the probe repository's shape), naming each field as the server's 422
// does, sends exactly the body the server reads, and shows the server's
// own 422 text for what only the server can judge.
import { describe, expect, it, vi, afterEach } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactQuery from '@tanstack/react-query'

import { ApiError } from '../../api/http'
import { ModelForm } from '../ModelsPanel'
import { EMPTY_DRAFT, ONE_ADMIN_NOTICE, type AddedModelDraft, draftErrors, draftToCreateRequest, draftToUpdateRequest, toggleEffort } from '../modelsFormat'
import { addedModel } from './fixtures/addedModel'

// A result the next useMutation reports in place of its own, when set: how
// a static render shows a mutation that the server refused.
const hooks = vi.hoisted(() => ({ forcedMutation: undefined as object | undefined }))

vi.mock('@tanstack/react-query', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactQuery>()
  const useMutation = ((...args: Parameters<typeof actual.useMutation>) => {
    const result = actual.useMutation(...args)
    return hooks.forcedMutation === undefined ? result : { ...result, ...hooks.forcedMutation }
  }) as typeof actual.useMutation
  return { ...actual, useMutation }
})

afterEach(() => {
  hooks.forcedMutation = undefined
})

const VALID: AddedModelDraft = {
  provider: 'anthropic',
  modelId: 'claude-next-2',
  name: 'Claude Next 2',
  efforts: ['low', 'medium', 'high'],
  defaultEffort: 'medium',
  contextWindow: '200000',
  prices: { input: '3', output: '15', cacheRead: '0.3', cacheWrite: '3.75' },
  probeRepoUrl: 'https://github.com/acme/narvi',
}

const withPrice = (kind: keyof AddedModelDraft['prices'], value: string): AddedModelDraft => ({ ...VALID, prices: { ...VALID.prices, [kind]: value } })

describe('draftErrors -- what the server refuses, in its words', () => {
  const CASES: { name: string; draft: AddedModelDraft; message: string }[] = [
    { name: 'an input price of 0', draft: withPrice('input', '0'), message: 'prices.input: must be above 0' },
    { name: 'an output price of 0.000000', draft: withPrice('output', '0.000000'), message: 'prices.output: must be above 0' },
    { name: 'a negative input price', draft: withPrice('input', '-1'), message: 'prices.input: must be a number of US dollars per million tokens' },
    { name: 'a missing output price', draft: withPrice('output', ''), message: 'prices.output: is required' },
    { name: 'a missing cache read price', draft: withPrice('cacheRead', ''), message: 'prices.cacheRead: is required' },
    { name: 'a missing cache write price', draft: withPrice('cacheWrite', ' '), message: 'prices.cacheWrite: is required' },
    { name: 'a negative cache price', draft: withPrice('cacheRead', '-0.1'), message: 'prices.cacheRead: must be a number of US dollars per million tokens' },
    { name: 'seven decimals', draft: withPrice('input', '0.0000001'), message: 'prices.input: has more than six decimals' },
    { name: 'a price past NUMERIC(12,6)', draft: withPrice('output', '1000000'), message: 'prices.output: must be at most 999999.999999' },
    { name: 'no effort', draft: { ...VALID, efforts: [], defaultEffort: '' }, message: 'declaredEfforts: must name at least one effort' },
    { name: "efforts out of pi's order", draft: { ...VALID, efforts: ['high', 'low'], defaultEffort: 'low' }, message: "declaredEfforts: must be unique and in pi's order: off, minimal, low, medium, high, xhigh, max" },
    { name: 'a default not declared', draft: { ...VALID, efforts: ['low', 'high'], defaultEffort: 'medium' }, message: 'defaultEffort: must be one of the declared efforts' },
    { name: 'a context window below 1,024', draft: { ...VALID, contextWindow: '1023' }, message: 'contextWindow: must be from 1024 to 10000000 tokens' },
    { name: 'a context window above 10,000,000', draft: { ...VALID, contextWindow: '10000001' }, message: 'contextWindow: must be from 1024 to 10000000 tokens' },
    { name: 'a model id with an empty segment', draft: { ...VALID, modelId: 'some-maker//large' }, message: "modelId: must be 1 to 128 characters: letters, digits, '.', '_', ':' or '-', in segments split by '/', each starting with a letter or digit" },
    { name: 'a model id climbing out of its segment', draft: { ...VALID, modelId: '../large' }, message: "modelId: must be 1 to 128 characters: letters, digits, '.', '_', ':' or '-', in segments split by '/', each starting with a letter or digit" },
    { name: 'a model id of 129 characters', draft: { ...VALID, modelId: 'a'.repeat(129) }, message: "modelId: must be 1 to 128 characters: letters, digits, '.', '_', ':' or '-', in segments split by '/', each starting with a letter or digit" },
    { name: 'a name with a leading space', draft: { ...VALID, name: ' Claude' }, message: 'name: must not start or end with a space' },
    { name: 'a name with a control character', draft: { ...VALID, name: 'Claude\u0007' }, message: 'name: must not contain a control character' },
    { name: 'a probe repository over http', draft: { ...VALID, probeRepoUrl: 'http://github.com/acme/narvi' }, message: 'probeRepoUrl: must be an https clone URL with a host' },
  ]

  it('accepts a valid draft, a cache price of 0 and the bounds themselves', () => {
    expect(draftErrors(VALID)).toEqual([])
    expect(draftErrors(withPrice('cacheWrite', '0'))).toEqual([])
    expect(draftErrors({ ...VALID, contextWindow: '1024', prices: { ...VALID.prices, input: '0.000001', output: '999999.999999' } })).toEqual([])
    expect(draftErrors({ ...VALID, contextWindow: '10000000' })).toEqual([])
    expect(draftErrors({ ...VALID, modelId: 'some-maker/Large-3.1:free' })).toEqual([])
    expect(draftErrors({ ...VALID, modelId: 'a'.repeat(128) })).toEqual([])
  })

  it.each(CASES)('refuses $name', ({ draft, message }) => {
    expect(draftErrors(draft).map((e) => e.message)).toEqual([message])
  })

  it('leaves the provider and the model id out of an edit, which never changes them', () => {
    expect(draftErrors({ ...VALID, modelId: 'anthropic/x' }, { forEdit: true })).toEqual([])
  })
})

describe('the form -- efforts in pi order, and the body it sends', () => {
  it('keeps toggled efforts in pi order, and moves the default when its level is removed', () => {
    let draft = toggleEffort({ ...VALID, efforts: ['high'], defaultEffort: 'high' }, 'low')
    expect(draft.efforts).toEqual(['low', 'high'])
    draft = toggleEffort(draft, 'max')
    expect(draft.efforts).toEqual(['low', 'high', 'max'])
    draft = toggleEffort(draft, 'high')
    expect([draft.efforts, draft.defaultEffort]).toEqual([['low', 'max'], 'low'])
  })

  it('sends the create body the server reads: no name as null, prices as numbers, efforts in order', () => {
    expect(draftToCreateRequest({ ...VALID, name: '', prices: { input: '3', output: '15', cacheRead: '0', cacheWrite: '0.000001' } })).toEqual({
      provider: 'anthropic',
      modelId: 'claude-next-2',
      name: null,
      declaredEfforts: ['low', 'medium', 'high'],
      defaultEffort: 'medium',
      contextWindow: 200000,
      prices: { input: 3, output: 15, cacheRead: 0, cacheWrite: 0.000001 },
      probeRepoUrl: 'https://github.com/acme/narvi',
    })
    expect(JSON.stringify(draftToCreateRequest(withPrice('cacheWrite', '0.000001')).prices)).toContain('"cacheWrite":0.000001')
  })

  it('sends an edit at the revision read, without the provider or the model id', () => {
    const body = draftToUpdateRequest(VALID, 4)
    expect(body.revision).toBe(4)
    expect(Object.keys(body)).not.toContain('provider')
    expect(Object.keys(body)).not.toContain('modelId')
  })
})

function render(node: React.ReactNode): string {
  return renderToStaticMarkup(<QueryClientProvider client={new QueryClient()}>{node}</QueryClientProvider>)
}

describe('ModelForm -- what it shows', () => {
  it('fills in no price, and says what a cache price of 0 means', () => {
    const html = render(<ModelForm adminCount={2} onDone={() => undefined} />)
    for (const kind of ['input', 'output', 'cache read', 'cache write']) expect(html).toMatch(new RegExp(`<input aria-label="${kind} price"[^>]* value=""`))
    expect(html).toContain('a cache price of 0 means free: enter it only if the provider charges nothing for it')
    expect(draftErrors(EMPTY_DRAFT).map((e) => e.field)).toEqual(['modelId', 'prices.input', 'prices.output', 'prices.cacheRead', 'prices.cacheWrite', 'probeRepoUrl'])
  })

  it('names every problem of a draft before it is sent', () => {
    const html = render(<ModelForm adminCount={2} onDone={() => undefined} initialDraft={{ ...EMPTY_DRAFT, prices: { input: '0', output: '-2', cacheRead: '0', cacheWrite: '0' } }} />)
    expect(html).toContain('What the server would refuse')
    expect(html).toContain('modelId: must be 1 to 128 characters')
    expect(html).toContain('prices.input: must be above 0')
    expect(html).toContain('prices.output: must be a number of US dollars per million tokens')
    expect(html).toContain('probeRepoUrl: must be an https clone URL with a host')
  })

  it('shows the efforts as toggles in pi order, pressed as the draft has them', () => {
    const html = render(<ModelForm adminCount={2} onDone={() => undefined} />)
    const order = ['off', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max'].map((level) => html.indexOf(`</i>${level}</button>`))
    expect(order.every((at, i) => at > 0 && (i === 0 || at > (order[i - 1] ?? 0)))).toBe(true)
    expect(html).toContain('aria-pressed="true"><i>✓</i>medium</button>')
    expect(html).toContain('aria-pressed="false"><i></i>xhigh</button>')
  })

  it("shows the server's 422 text as it wrote it", () => {
    hooks.forcedMutation = { status: 'error', isError: true, isPending: false, error: new ApiError(422, 'prices.input: must be above 0', null) }
    const html = render(<ModelForm adminCount={2} onDone={() => undefined} />)
    expect(html).toContain('role="alert">prices.input: must be above 0</p>')
  })

  it("shows the server's 409 for an id pi's catalogue lists", () => {
    hooks.forcedMutation = { status: 'error', isError: true, isPending: false, error: new ApiError(409, 'the generated catalogue already lists this model: it serves as generated, and is never added', null) }
    expect(render(<ModelForm adminCount={2} onDone={() => undefined} />)).toContain('the generated catalogue already lists this model')
  })

  it('tells a deployment with one administrator that an out-of-band price can never be activated, and no other', () => {
    expect(render(<ModelForm adminCount={1} onDone={() => undefined} />)).toContain(ONE_ADMIN_NOTICE)
    expect(render(<ModelForm adminCount={2} onDone={() => undefined} />)).not.toContain(ONE_ADMIN_NOTICE)
    expect(render(<ModelForm adminCount={null} onDone={() => undefined} />)).not.toContain(ONE_ADMIN_NOTICE)
  })

  it('edits a row from what it reads, never offering its provider or model id', () => {
    const html = render(<ModelForm model={addedModel()} adminCount={2} onDone={() => undefined} />)
    expect(html).toContain('Save as a new revision')
    expect(html).toContain('changing a price voids an earlier confirmation')
    expect(html).not.toContain('>Provider<')
    expect(html).not.toContain('>Model id<')
    expect(html).toContain('value="2.5"')
  })
})
