// composerAddedModels.test.tsx -- the composer offers the models added in
// Settings (GET /api/models's settingsModels, technical plan §45.3) on a pi
// session only, after the catalogue, each marked "added in Settings", with
// the efforts its probe kept; never on an OpenCode session, where a turn
// naming one would be refused.
import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import type { ModelCatalog } from '@narvi/contracts/rest-dtos'

import { modelCatalogQueryKeys } from '../../api/queryKeys'
import { Composer } from '../Composer'
import { selectableModel, settingsModelsFor } from '../composerModels'

const SONNET = { id: 'claude-sonnet-5', name: 'Claude Sonnet 5', contextWindow: 200_000, toolCall: true, reasoning: true, variants: ['low', 'medium', 'high'], cost: { input: 3, output: 15, cacheRead: 0.3, cacheWrite: 3.75 } }

const CATALOG: ModelCatalog = {
  providers: [{ id: 'anthropic', models: [SONNET] }],
  settingsModels: [
    { runtime: 'pi', provider: 'anthropic', id: 'claude-next-1', name: 'Claude Next', contextWindow: 200_000, variants: ['medium', 'high'], defaultEffort: 'medium', cost: { input: 2.5, output: 10, cacheRead: 0.25, cacheWrite: 3 } },
    { runtime: 'pi', provider: 'openai', id: 'gpt-next', name: 'gpt-next', contextWindow: 400_000, variants: ['low'], defaultEffort: 'low', cost: { input: 2, output: 8, cacheRead: 0.2, cacheWrite: 0 } },
  ],
}

function render(runtime: string): string {
  const client = new QueryClient()
  client.setQueryData(modelCatalogQueryKeys.all(), CATALOG)
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <Composer sessionId="s1" sessionRuntime={runtime} sandboxStatus="ready" hasOpenTurn={false} mayPrompt />
    </QueryClientProvider>,
  )
}

describe('Composer -- models added in Settings', () => {
  it('offers them on a pi session, after the catalogue, each marked "added in Settings"', () => {
    const html = render('pi')
    expect(html).toContain('<optgroup label="Added in Settings">')
    expect(html).toContain('<option value="anthropic/claude-next-1">Claude Next (added in Settings)</option>')
    expect(html).toContain('<option value="openai/gpt-next">gpt-next (added in Settings)</option>')
    expect(html.indexOf('Claude Sonnet 5')).toBeLessThan(html.indexOf('Added in Settings'))
  })

  it('never offers them on an OpenCode session', () => {
    const html = render('opencode')
    expect(html).toContain('Claude Sonnet 5')
    expect(html).not.toContain('added in Settings')
    expect(html).not.toContain('Added in Settings')
    expect(settingsModelsFor(CATALOG, 'opencode')).toEqual([])
  })

  it('offers the efforts its probe kept, its default named, on pi alone', () => {
    expect(selectableModel(CATALOG, 'pi', 'anthropic/claude-next-1')).toEqual({ reasoning: true, variants: ['medium', 'high'], defaultEffort: 'medium' })
    expect(selectableModel(CATALOG, 'opencode', 'anthropic/claude-next-1')).toBeUndefined()
    expect(selectableModel(CATALOG, 'pi', 'anthropic/claude-sonnet-5')).toEqual({ reasoning: true, variants: ['low', 'medium', 'high'], defaultEffort: null })
  })

  it('lists one option per name when the catalogue also has an added id, the added one on pi', () => {
    const both: ModelCatalog = { ...CATALOG, providers: [{ id: 'anthropic', models: [{ ...SONNET, id: 'claude-next-1', name: 'Claude Next (catalogue)' }] }] }
    const client = new QueryClient()
    client.setQueryData(modelCatalogQueryKeys.all(), both)
    const html = renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <Composer sessionId="s1" sessionRuntime="pi" sandboxStatus="ready" hasOpenTurn={false} mayPrompt />
      </QueryClientProvider>,
    )
    expect(html.split('value="anthropic/claude-next-1"').length - 1).toBe(1)
    expect(html).toContain('Claude Next (added in Settings)')
    // The effort select offers what the probe kept, never the catalogue entry's variants.
    expect(selectableModel(both, 'pi', 'anthropic/claude-next-1')).toEqual({ reasoning: true, variants: ['medium', 'high'], defaultEffort: 'medium' })
    expect(selectableModel(both, 'opencode', 'anthropic/claude-next-1')).toEqual({ reasoning: true, variants: ['low', 'medium', 'high'], defaultEffort: null })
  })
})
