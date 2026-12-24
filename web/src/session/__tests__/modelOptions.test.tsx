// modelOptions.test.tsx -- the options of a model select and of its effort
// select (ModelOptions.tsx): the catalogue by provider, and a choice made
// that the catalogue no longer lists, which stays what the select shows.
import type { ReactNode } from 'react'
import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'

import type { ModelCatalog } from '@narvi/contracts/rest-dtos'

import { modelGroups, selectableModel } from '../composerModels'
import { EffortSelect, ModelOptions } from '../ModelOptions'

const model = (id: string, name: string, variants: string[] = ['low', 'high']) => ({ id, name, contextWindow: 200_000, toolCall: true, reasoning: variants.length > 0, variants, cost: { input: 1, output: 2, cacheRead: null, cacheWrite: null } })

const PI: ModelCatalog = {
  providers: [
    { id: 'anthropic', models: [model('claude-sonnet-5', 'Claude Sonnet 5')] },
    { id: 'openai', models: [model('gpt-5.5', 'GPT-5.5')] },
    { id: 'openai-codex', models: [model('gpt-5.5', 'GPT-5.5')] },
  ],
  settingsModels: [],
}

const select = (value: string, children: ReactNode) => renderToStaticMarkup(<select value={value} onChange={() => undefined}>{children}</select>)
const options = (catalog: ModelCatalog | undefined, value: string) => select(value, <ModelOptions catalog={catalog} runtime="pi" value={value} />)
const effort = (wireId: string, value: string | null) => renderToStaticMarkup(<EffortSelect model={selectableModel(PI, 'pi', wireId)} value={value} onChange={() => undefined} />)

describe('ModelOptions', () => {
  it('groups the models by provider, so one name sold by two is told apart', () => {
    expect(modelGroups(PI, 'pi').map((g) => g.label)).toEqual(['anthropic', 'openai', 'openai-codex · your ChatGPT account'])
    const html = options(PI, '')
    expect(html).toContain('<optgroup label="openai"><option value="openai/gpt-5.5">GPT-5.5</option></optgroup>')
    expect(html).toContain('<optgroup label="openai-codex · your ChatGPT account"><option value="openai-codex/gpt-5.5">GPT-5.5</option></optgroup>')
    expect(html).not.toContain('not listed')
  })

  it('keeps a model chosen that the list no longer has as the one selected', () => {
    const html = options(PI, 'openai/gpt-4.1')
    expect(html.split('selected=""').length - 1).toBe(1)
    expect(html).toContain('<option value="openai/gpt-4.1" selected="">openai/gpt-4.1 (not listed)</option>')
    expect(html).toContain('<option value="openai/gpt-5.5">GPT-5.5</option>')
  })

  it('says nothing of the list before it is read', () => {
    expect(options(undefined, 'openai/gpt-5.5')).toBe('<select><option value="openai/gpt-5.5" selected="">openai/gpt-5.5</option></select>')
  })

  it('offers a listed model once, selected', () => {
    const html = options(PI, 'openai/gpt-5.5')
    expect(html.split('value="openai/gpt-5.5"').length - 1).toBe(1)
    expect(html).toContain('<option value="openai/gpt-5.5" selected="">GPT-5.5</option>')
  })
})

describe('EffortSelect', () => {
  it('offers the efforts the model serves', () => {
    expect(effort('openai/gpt-5.5', 'high')).toContain('<option value="low">low</option><option value="high" selected="">high</option>')
    expect(effort('openai/gpt-5.5', null)).not.toContain('disabled')
  })

  it('keeps an effort chosen that the model, or no model listed, serves, and lets it be dropped', () => {
    for (const wireId of ['openai/gpt-5.5', 'openai/gpt-4.1']) {
      const html = effort(wireId, 'none')
      expect(html).toContain('<option value="none" selected="">none (not listed)</option>')
      expect(html).toContain('<option value="">')
      expect(html).not.toContain('disabled')
    }
  })

  it('is off when there is nothing to choose and nothing chosen', () => {
    expect(effort('openai/gpt-4.1', null)).toContain('disabled')
    expect(effort('', null)).toContain('<option value="" selected="">Effort · default</option>')
  })
})
