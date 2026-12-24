// automationModel.test.tsx -- an automation's model (technical plan §45.3,
// mockups.html decision 62): the new-automation form offers a model beside
// the runtime (the runtime's default, the catalogue, and on pi the models
// added in Settings and active) and names it as modelId on create; an
// existing automation's model is set through PUT .../model, null for the
// runtime's default, the server's 422 shown as written; and the Health of a
// held automation shows a held chip naming the model and why, with a link
// to Settings → Models, never a strike.
import { createElement, type ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactQuery from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'

import type { AgentRuntimesResponse, Automation, ModelCatalog } from '@narvi/contracts/rest-dtos'

import * as endpoints from '../../api/endpoints'
import { ApiError } from '../../api/http'
import { automationQueryKeys, modelCatalogQueryKeys } from '../../api/queryKeys'
import { AutomationModelEditor, AutomationRow, NewAutomationForm } from '../AutomationsView'
import { modelGroups } from '../composerModels'
import { heldText, newAutomationRequest, nextRunSummary } from '../automationFormat'

// Links render as anchors naming their target and search, as a static render has no router.
vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  return { ...actual, Link: ({ children, to, search }: { children?: ReactNode; to?: string; search?: object }) => createElement('a', { 'data-to': to, 'data-search': JSON.stringify(search ?? null) }, children) }
})

// Every useMutation's options, in call order; and a result the next useMutation reports in place of its own.
const hooks = vi.hoisted(() => ({ mutations: [] as { mutationFn?: (arg: unknown) => Promise<unknown> }[], forcedMutation: undefined as object | undefined }))

vi.mock('@tanstack/react-query', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactQuery>()
  const useMutation = ((...args: Parameters<typeof actual.useMutation>) => {
    hooks.mutations.push(args[0] as { mutationFn?: (arg: unknown) => Promise<unknown> })
    const result = actual.useMutation(...args)
    return hooks.forcedMutation === undefined ? result : { ...result, ...hooks.forcedMutation }
  }) as typeof actual.useMutation
  return { ...actual, useMutation }
})

afterEach(() => {
  hooks.mutations.length = 0
  hooks.forcedMutation = undefined
  vi.restoreAllMocks()
})

const CATALOG: ModelCatalog = {
  providers: [{ id: 'anthropic', models: [{ id: 'claude-sonnet-5', name: 'Claude Sonnet 5', contextWindow: 200_000, toolCall: true, reasoning: true, variants: ['low', 'medium', 'high'], cost: { input: 3, output: 15, cacheRead: 0.3, cacheWrite: 3.75 } }] }],
  settingsModels: [{ runtime: 'pi', provider: 'anthropic', id: 'claude-next-1', name: 'Claude Next', contextWindow: 200_000, variants: ['medium'], defaultEffort: 'medium', cost: { input: 2.5, output: 10, cacheRead: 0.25, cacheWrite: 3 } }],
}

function automation(overrides: Partial<Automation> = {}): Automation {
  return {
    id: 'a1',
    name: 'Nightly flaky-test sweep',
    prompt: null,
    repos: [{ name: 'acme/narvi', url: 'https://github.com/acme/narvi', branch: null }],
    status: 'active',
    consecutiveFailures: 0,
    createdBy: 'u1',
    createdAt: '2026-12-01T02:00:00Z',
    updatedAt: '2026-12-15T02:00:00Z',
    triggerType: 'cron',
    triggerConfig: { schedule: '0 3 * * *' },
    sandboxPathScope: null,
    sandboxMockConfigured: false,
    sandboxContractsPath: null,
    envVars: [],
    lastRunAt: null,
    lastRunStatus: null,
    artifactSummary: null,
    creatorUnauthorizedSince: null,
    sessionSpendCapUsd: null,
    runtime: 'pi',
    modelId: 'anthropic/claude-next-2',
    heldModelId: null,
    heldReason: null,
    ...overrides,
  }
}

const held = (overrides: Partial<Automation> = {}) => automation({ heldModelId: 'anthropic/claude-next-2', heldReason: 'awaiting_confirmation', ...overrides })

function render(node: ReactNode, setup: (client: QueryClient) => void = () => undefined): string {
  const client = new QueryClient()
  client.setQueryData(modelCatalogQueryKeys.all(), CATALOG)
  setup(client)
  return renderToStaticMarkup(<QueryClientProvider client={client}>{node}</QueryClientProvider>)
}

function renderRow(a: Automation, canManage = true): string {
  return render(
    <table>
      <tbody>
        <AutomationRow automation={a} canManage={canManage} />
      </tbody>
    </table>,
  )
}

describe('the new-automation form -- a Model selector beside Runtime', () => {
  const runtimes = (defaultRuntime: string, offered: [string, ...string[]]): AgentRuntimesResponse => ({ defaultRuntime, runtimes: offered })

  it("offers the runtime's default, the catalogue, and on a pi default the models added in Settings", () => {
    const html = render(<NewAutomationForm onDone={() => undefined} />, (c) => c.setQueryData(automationQueryKeys.agentRuntimes(), runtimes('pi', ['pi'])))
    expect(html).toContain('aria-label="Model"')
    expect(html).toContain('<option value="" selected="">the runtime’s default</option>')
    expect(html).toContain('<option value="anthropic/claude-sonnet-5">Claude Sonnet 5</option>')
    expect(html).toContain('<optgroup label="Added in Settings"><option value="anthropic/claude-next-1">Claude Next (added in Settings)</option></optgroup>')
    expect(html.indexOf('aria-label="Runtime"')).toBeLessThan(html.indexOf('aria-label="Model"'))
  })

  it('never offers a model added in Settings for an OpenCode automation', () => {
    const html = render(<NewAutomationForm onDone={() => undefined} />, (c) => c.setQueryData(automationQueryKeys.agentRuntimes(), runtimes('opencode', ['opencode', 'pi'])))
    expect(html).not.toContain('added in Settings')
    expect(modelGroups(CATALOG, 'opencode').map((g) => g.label)).toEqual(['anthropic'])
    expect(modelGroups(CATALOG, 'pi').at(-1)).toEqual({ label: 'Added in Settings', options: [{ value: 'anthropic/claude-next-1', label: 'Claude Next (added in Settings)' }] })
  })

  it("names the model on create only when one is chosen, the runtime's default otherwise", () => {
    const fields = { name: 'n', repoName: 'acme/narvi', repoUrl: 'https://github.com/acme/narvi', prompt: '', runtime: 'pi' }
    expect(newAutomationRequest({ ...fields, modelId: 'anthropic/claude-next-1' }, runtimes('opencode', ['opencode', 'pi'])).modelId).toBe('anthropic/claude-next-1')
    expect(Object.keys(newAutomationRequest({ ...fields, modelId: '' }, runtimes('opencode', ['opencode', 'pi'])))).not.toContain('modelId')
  })
})

describe("an existing automation's model -- PUT /api/automations/{id}/model", () => {
  it("sends the model chosen, and null for the runtime's default", async () => {
    const put = vi.spyOn(endpoints, 'setAutomationModel').mockResolvedValue(automation())
    render(<AutomationModelEditor automation={automation()} />)
    const save = hooks.mutations[0]
    await save?.mutationFn?.('anthropic/claude-next-1')
    await save?.mutationFn?.('')
    expect(put.mock.calls.map((c) => [c[0], c[1]])).toEqual([
      ['a1', { modelId: 'anthropic/claude-next-1' }],
      ['a1', { modelId: null }],
    ])
  })

  it("shows the server's 422 as it wrote it", () => {
    hooks.forcedMutation = { status: 'error', isError: true, isPending: false, error: new ApiError(422, "modelId: the automation's runtime `pi` cannot run the model `anthropic/claude-next-2`: it was added in Settings and is not active: awaiting_confirmation", null) }
    const html = render(<AutomationModelEditor automation={automation()} />)
    expect(html).toContain('it was added in Settings and is not active: awaiting_confirmation')
  })

  it("offers the models of the automation's own runtime: those added in Settings on pi, never on OpenCode", () => {
    expect(render(<AutomationModelEditor automation={automation({ runtime: 'opencode', modelId: null })} />)).not.toContain('added in Settings')
    expect(render(<AutomationModelEditor automation={automation({ runtime: 'pi', modelId: null })} />)).toContain('Claude Next (added in Settings)')
  })

  it('keeps showing the model it names when the list no longer has it, and saves nothing by itself', () => {
    const put = vi.spyOn(endpoints, 'setAutomationModel')
    for (const runtime of ['pi', 'opencode']) {
      const html = render(<AutomationModelEditor automation={automation({ runtime, modelId: 'openai/gpt-4.1' })} />)
      expect(html).toContain('<option value="openai/gpt-4.1" selected="">openai/gpt-4.1 (not listed)</option>')
      expect(html).toContain('<option value="">the runtime’s default</option>')
      expect(html).toContain('<option value="anthropic/claude-sonnet-5">Claude Sonnet 5</option>')
      expect(html).toMatch(/<button[^>]*disabled=""[^>]*>Save model<\/button>/)
    }
    expect(put).not.toHaveBeenCalled()
  })

  it("is offered in a manager's expanded row only, the model named as a chip beside the runtime", () => {
    const html = renderRow(automation())
    expect(html).toContain('title="The model every run of this automation names on its first turn">anthropic/claude-next-2</span>')
    expect(renderRow(automation({ modelId: null }))).not.toContain('names on its first turn')
  })
})

describe('Health -- a held automation', () => {
  it('shows a held chip naming the model and why, and a link to Settings → Models, never a strike', () => {
    const html = renderRow(held({ consecutiveFailures: 1 }))
    expect(html).toContain('<span class="dot"></span>held</span>')
    expect(html).toContain('anthropic/claude-next-2 · awaiting confirmation · no run, no strike')
    expect(html).toContain('data-to="/settings" data-search="{&quot;tab&quot;:&quot;models&quot;}"')
    expect(html).not.toContain('strikes before auto-pause')
    expect(nextRunSummary(held())).toBe('held')
  })

  it("shows the hold beside the creator's lost authorization when an automation is both", () => {
    const html = renderRow(held({ creatorUnauthorizedSince: '2026-12-14T09:00:00Z' }))
    expect(html).toContain('creator unauthorized')
    expect(html).toContain('anthropic/claude-next-2 · awaiting confirmation · no run, no strike')
  })

  it('shows the hold beside the auto-pause and its Resume when an automation is both', () => {
    const html = renderRow(held({ status: 'paused', consecutiveFailures: 3 }))
    expect(html).toContain('no run, no strike')
    expect(html).toContain('auto-paused')
    expect(html).toContain('>Resume</button>')
  })

  it('names a reason this client predates as the server wrote it', () => {
    expect(heldText({ heldModelId: 'openai/gpt-next', heldReason: 'provider_sunset' })).toBe('openai/gpt-next · provider sunset · no run, no strike')
    expect(heldText({ heldModelId: null, heldReason: null })).toBeNull()
  })

  it('shows no hold for an automation that is not held', () => {
    const html = renderRow(automation())
    expect(html).not.toContain('no run, no strike')
    expect(html).not.toContain('>held</span>')
  })
})
