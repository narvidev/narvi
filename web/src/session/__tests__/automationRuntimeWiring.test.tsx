// automationRuntimeWiring.test.tsx -- an automation's runtime in the web
// (technical plan §45.3, decision 16), rendered through the real
// components: the /automations route hands each automation it listed to
// its row, which shows the runtime as a chip; a run the launch check
// refused shows its reason; and the new-automation form offers the
// runtimes GET /api/agent-runtimes says the caller may name -- every
// offered runtime to an admin, the default alone, read-only, to anyone
// else -- naming one in its create only when it is not the default.
//
// The suite runs in plain Node (vitest.config.ts: no DOM). The route's
// own hooks are the real ones, against a QueryClient whose cache holds
// what they read; what a static render cannot have is replaced: the
// router (createFileRoute, and <Link>).
import { describe, expect, it, vi } from 'vitest'
import type { ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'

import type { AgentRuntimesResponse, Automation, AutomationInvocation, AutomationRun, Member } from '@narvi/contracts/rest-dtos'

import { automationQueryKeys } from '../../api/queryKeys'
import { meQueryOptions } from '../../auth/session'
// Types only: the route's createFileRoute call needs the route tree's
// FileRoutesByPath, which only the app's own program includes otherwise.
import type {} from '../../routeTree.gen'
import { Route } from '../../routes/automations'
import { newAutomationRequest } from '../automationFormat'
import { NewAutomationForm, RunRow } from '../AutomationsView'

vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  const { createElement } = await import('react')
  return {
    ...actual,
    createFileRoute: () => (options: object) => ({ options }),
    Link: ({ children }: { children?: ReactNode }) => createElement('a', null, children),
  }
})

function automation(id: string, name: string, runtime: string): Automation {
  return {
    id,
    name,
    prompt: null,
    repos: [{ name: 'widgets', url: 'https://github.com/acme/widgets', branch: null }],
    status: 'active',
    consecutiveFailures: 0,
    createdBy: null,
    createdAt: '2026-12-13T08:00:00Z',
    updatedAt: '2026-12-13T08:00:00Z',
    triggerType: 'manual',
    triggerConfig: {},
    sandboxPathScope: null,
    sandboxMockConfigured: false,
    sandboxContractsPath: null,
    envVars: [],
    lastRunAt: null,
    lastRunStatus: null,
    artifactSummary: null,
    creatorUnauthorizedSince: null,
    sessionSpendCapUsd: null,
    runtime,
    modelId: null,
    heldModelId: null,
    heldReason: null,
  }
}

function me(role: Member['role']): Member {
  return { id: 'u1', email: 'u1@example.com', displayName: 'U1', role, disabled: false, createdAt: '2026-12-13T08:00:00Z', identities: [] }
}

function render(node: ReactNode, client: QueryClient): string {
  return renderToStaticMarkup(<QueryClientProvider client={client}>{node}</QueryClientProvider>)
}

/** selectOf is the runtime select's markup, from its tag to its end. */
function selectOf(html: string): string {
  const start = html.indexOf('aria-label="Runtime"')
  expect(start).toBeGreaterThan(-1)
  const open = html.lastIndexOf('<select', start)
  return html.slice(open, html.indexOf('</select>', start) + '</select>'.length)
}

describe('the automations route -- hands each automation it listed to its row, which shows its runtime', () => {
  // MUTATION TEST: render a constant, or another field, in RuntimeChip's
  // place in AutomationRow and re-run -- the rows no longer read pi and
  // opencode.
  it('each row shows the runtime of the automation it lists', () => {
    const client = new QueryClient()
    client.setQueryData(meQueryOptions.queryKey, me('member'))
    client.setQueryData(automationQueryKeys.list({}), { automations: [automation('a1', 'on pi', 'pi'), automation('a2', 'on the default', 'opencode')] })
    const Page = Route.options.component
    if (!Page) throw new Error('the automations route has no component')
    const html = render(<Page />, client)
    expect(html).toMatch(/<b>on pi<\/b> <span class="chip neutral"[^>]*>pi<\/span>/)
    expect(html).toMatch(/<b>on the default<\/b> <span class="chip neutral"[^>]*>opencode<\/span>/)
  })
})

describe('RunRow -- a run the launch check refused shows its reason', () => {
  const invocation: AutomationInvocation = { id: 'i1', automationId: 'a1', status: 'failed', totalRuns: 1, closedAt: '2026-12-13T08:00:00Z', createdAt: '2026-12-13T08:00:00Z', runs: [] }
  function run(failureReason: AutomationRun['failureReason']): AutomationRun {
    return {
      id: 'r1',
      invocationId: 'i1',
      automationId: 'a1',
      target: { name: 'widgets', url: 'https://github.com/acme/widgets', branch: null },
      sessionId: null,
      status: 'failed',
      startedAt: '2026-12-13T08:00:00Z',
      runningAt: null,
      completedAt: '2026-12-13T08:00:00Z',
      failureReason,
    }
  }
  // MUTATION TEST: drop the failureReason line from RunRow and re-run.
  it.each(['runtime_unknown', 'runtime_unconfigured', 'runtime_capability', 'runtime_model'] as const)('%s', (reason) => {
    const html = render(<RunRow invocation={invocation} run={run(reason)} />, new QueryClient())
    expect(html).toContain(`reason: ${reason} · `)
  })
  it('a run with no reason says none', () => {
    const html = render(<RunRow invocation={invocation} run={run(undefined)} />, new QueryClient())
    expect(html).not.toContain('reason:')
  })
})

describe('NewAutomationForm -- the runtime select reads the runtimes the caller may name', () => {
  const offered: AgentRuntimesResponse = { defaultRuntime: 'opencode', runtimes: ['opencode', 'pi'] }
  const defaultOnly: AgentRuntimesResponse = { defaultRuntime: 'opencode', runtimes: ['opencode'] }

  // MUTATION TEST: hard-code the select's options, or never disable it,
  // and re-run -- one of the two cases below fails.
  it('an admin chooses among every offered runtime, the default selected', () => {
    const client = new QueryClient()
    client.setQueryData(automationQueryKeys.agentRuntimes(), offered)
    const select = selectOf(render(<NewAutomationForm onDone={() => {}} />, client))
    expect(select).not.toContain('disabled')
    expect(select).toContain('<option value="opencode" selected="">opencode (default)</option>')
    expect(select).toContain('<option value="pi">pi</option>')
  })

  it('anyone else sees the default alone, read-only', () => {
    const client = new QueryClient()
    client.setQueryData(automationQueryKeys.agentRuntimes(), defaultOnly)
    const select = selectOf(render(<NewAutomationForm onDone={() => {}} />, client))
    expect(select).toContain('disabled')
    expect(select).toContain('<option value="opencode" selected="">opencode (default)</option>')
    expect(select).not.toContain('pi')
  })

  it('a pi default is selected and labelled as the default', () => {
    const client = new QueryClient()
    client.setQueryData(automationQueryKeys.agentRuntimes(), { defaultRuntime: 'pi', runtimes: ['opencode', 'pi'] })
    const select = selectOf(render(<NewAutomationForm onDone={() => {}} />, client))
    expect(select).toContain('<option value="pi" selected="">pi (default)</option>')
  })

  // MUTATION TEST: always send runtime, or never, and re-run.
  it('names a runtime in its create only when it is not the default', () => {
    const fields = { name: 'nightly', repoName: 'acme/widgets', repoUrl: 'https://github.com/acme/widgets', prompt: '' }
    expect(newAutomationRequest({ ...fields, runtime: 'pi' }, offered).runtime).toBe('pi')
    expect('runtime' in newAutomationRequest({ ...fields, runtime: 'opencode' }, offered)).toBe(false)
    expect('runtime' in newAutomationRequest({ ...fields, runtime: '' }, offered)).toBe(false)
    expect('runtime' in newAutomationRequest({ ...fields, runtime: 'pi' }, undefined)).toBe(false)
  })
})
