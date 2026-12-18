// sessionRailWiring.test.tsx -- the session's runtime (Session.runtime,
// technical plan §45.3) from the session the route reads to the rail's
// "runtime" row, rendered whole: the route hands SessionRail the runtime
// of the session it read, and SessionRail hands it to its sandbox panel.
// sessionRailRendering.test.tsx pins the panel's rows; this pins the two
// hand-offs above it, each with a runtime other than opencode, so a
// constant in either place fails.
//
// The suite runs in plain Node (vitest.config.ts: no DOM). The route's
// own hooks are the real ones, against a QueryClient whose cache holds the
// session; what a static render cannot have is replaced: the router (the
// route's params, and <Link>) and the session's WebSocket stream.
import { describe, expect, it, vi } from 'vitest'
import type { ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'

import type { Session } from '@narvi/contracts/rest-dtos'

import { sessionQueryKeys } from '../../api/queryKeys'
// Types only: the route's createFileRoute call needs the route tree's
// FileRoutesByPath, which only the app's own program includes otherwise.
import type {} from '../../routeTree.gen'
import { Route } from '../../routes/session/$sessionId'
import { buildCostRollup } from '../costRollup'
import type { SandboxRailModel } from '../sandboxRail'
import { SessionRail } from '../SessionRail'
import type { SessionStreamSnapshot } from '../../ws/sessionStream'

const SESSION = vi.hoisted(() => 'sess-1')

// A static render has no router: the route reads SESSION as its param,
// and a <Link> renders as a bare anchor.
// The route's search parameters (readingState.ts): none, the Summary by default, unless a test names a reading.
const routeSearch = vi.hoisted(() => ({ value: {} as { reading?: 'summary' | 'timeline' | 'details'; event?: string }, navigate: (() => Promise.resolve()) as (options: unknown) => Promise<void> }))

vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  const { createElement } = await import('react')
  return {
    ...actual,
    createFileRoute: () => (options: object) => ({ options, useParams: () => ({ sessionId: SESSION }), useSearch: () => routeSearch.value, useNavigate: () => routeSearch.navigate }),
    useParams: () => ({ sessionId: SESSION }),
    Link: ({ children }: { children?: ReactNode }) => createElement('a', null, children),
  }
})

// The session's stream, connected and complete, with no event yet.
vi.mock('../useSessionStream', async () => {
  const { initialSessionActivityState } = await import('../../ws/reducer')
  const snapshot: SessionStreamSnapshot = {
    connectionStatus: 'open',
    syncState: 'complete',
    events: [],
    activity: initialSessionActivityState,
    lastError: null,
    sandboxState: null,
    serverReportsSandbox: false,
    correlationIdState: null,
    participantsState: [],
  }
  return { useSessionStream: () => snapshot }
})

function session(runtime: string): Session {
  return {
    id: SESSION,
    title: 'A session',
    status: 'active',
    failureReason: null,
    archived: false,
    spawnSource: 'web',
    createdBy: null,
    createdAt: '2026-12-13T08:00:00Z',
    updatedAt: '2026-12-13T08:00:00Z',
    repos: [],
    sandboxStatus: null,
    buildModelId: null,
    buildEffort: null,
    runtime,
  }
}

function sandbox(): SandboxRailModel {
  return {
    status: 'ready',
    gen: 1,
    lastSeenAt: '2026-12-13T08:00:02Z',
    bootPhases: [],
    transitions: [],
    hasSandbox: true,
    agentVersion: 'v1.4.2',
    imageDigest: 'sha256:9f31c00',
  }
}

function render(node: ReactNode, client = new QueryClient()): string {
  return renderToStaticMarkup(<QueryClientProvider client={client}>{node}</QueryClientProvider>)
}

describe('SessionRail -- hands the session runtime to its sandbox panel', () => {
  // MUTATION TEST: pass SandboxPanel sessionRuntime="opencode" in
  // SessionRail and re-run -- the runtime row reads opencode, not pi.
  // SessionRail reads the runtime from the session it is given.
  it('shows the runtime it is given under "runtime", beside the agent', () => {
    const html = render(<SessionRail session={session('pi')} sandbox={sandbox()} cost={buildCostRollup([])} correlationId={null} result={{ state: 'pending' }} />)
    expect(html).toContain('<dt>runtime</dt><dd>pi</dd>')
    expect(html).toContain('<dt>agent</dt><dd class="ident">v1.4.2 · img 9f31c00</dd>')
  })
})

describe('the session route -- hands SessionRail the runtime of the session it read', () => {
  // MUTATION TEST: pass SessionRail any other field of the session, or a
  // constant, as sessionRuntime and re-run -- the runtime row no longer
  // reads the session's runtime.
  it.each(['pi', 'opencode'])('a session on %s shows it under "runtime"', (runtime) => {
    const client = new QueryClient()
    client.setQueryData(sessionQueryKeys.detail(SESSION), session(runtime))
    const Workspace = Route.options.component
    if (!Workspace) throw new Error('the session route has no component')
    const html = render(<Workspace />, client)
    expect(html).toContain('aria-label="Session details"')
    expect(html).toContain(`<dt>runtime</dt><dd>${runtime}</dd>`)
  })
})
