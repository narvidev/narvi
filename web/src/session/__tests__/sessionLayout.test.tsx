// sessionLayout.test.tsx -- the Session view's layout across a move from one
// session to the next (§12.2 item 1): the sessions list stays the same
// mounted component, so its filter and its scroll are kept, while the
// session's own part is keyed by the session's id and mounted afresh. React
// keeps a component's instance, and its state and DOM with it, exactly when
// its type and key stay the same at the same place; so the route's tree is
// read at each session, its sidebar and its session part left opaque, and
// their keys compared. The list's open row reads the header's chip from the
// session's reads in the cache.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

vi.hoisted(() => {
  const g = globalThis as { window?: object }
  g.window ??= { addEventListener() {}, removeEventListener() {} }
})

import { act, useEffect, type ReactNode } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { notifyManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'

import { sessionQueryKeys } from '../../api/queryKeys'
// Types only: the route's createFileRoute call needs the route tree's
// FileRoutesByPath, which only the app's own program includes otherwise.
import type {} from '../../routeTree.gen'
import { Route } from '../../routes/session/$sessionId'
import { headerChip, type StatusReadState } from '../sessionStatus'
import { activity } from './fixtures/statePanel'
import { headlessContainer, nodesIn, resolve, type Resolved } from './fixtures/headless'

const params = vi.hoisted(() => ({ sessionId: 'sess-a' }))

// The route's search parameters (readingState.ts): none, the Summary by default, unless a test names a reading.
const routeSearch = vi.hoisted(() => ({ value: {} as { reading?: 'summary' | 'timeline' | 'details'; event?: string }, navigate: (() => Promise.resolve()) as (options: unknown) => Promise<void> }))

vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  const { createElement } = await import('react')
  return {
    ...actual,
    createFileRoute: () => (options: object) => ({ options, useParams: () => ({ sessionId: params.sessionId }), useSearch: () => routeSearch.value, useNavigate: () => routeSearch.navigate }),
    useParams: () => ({ sessionId: params.sessionId }),
    Link: ({ children }: { children?: ReactNode }) => createElement('a', null, children),
  }
})

const host = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean; window?: object }
let root: Root
let client: QueryClient

beforeEach(() => {
  vi.useFakeTimers()
  notifyManager.setScheduler((cb) => setTimeout(cb, 0))
  const { container, view } = headlessContainer()
  host.IS_REACT_ACT_ENVIRONMENT = true
  host.window = view
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  root = createRoot(container)
})

afterEach(async () => {
  await act(async () => root.unmount())
  client.clear()
  delete host.window
  delete host.IS_REACT_ACT_ENVIRONMENT
  vi.useRealTimers()
})

const seen: { tree?: Resolved[] } = {}

// The route's layout resolved inline: its own hooks are the driver's, its
// sidebar and its session part kept as nodes with their keys.
function LayoutDriver({ sessionId }: { sessionId: string }) {
  const Workspace = Route.options.component
  if (!Workspace) throw new Error('the session route has no component')
  // The route reads the session from its params, which show() sets.
  const tree = resolve(<Workspace key={sessionId} />, new Set(['SessionSidebar', 'SessionWorkspaceOf']))
  useEffect(() => {
    seen.tree = tree
  })
  return null
}

async function show(sessionId: string): Promise<{ sidebar: Resolved; part: Resolved; layout: Resolved }> {
  params.sessionId = sessionId
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <LayoutDriver sessionId={sessionId} />
      </QueryClientProvider>,
    )
  })
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0)
  })
  const tree = seen.tree ?? []
  const layout = tree[0]
  if (layout === undefined || typeof layout === 'string') throw new Error('the route draws no layout')
  const [sidebar, part] = layout.children
  if (sidebar === undefined || part === undefined) throw new Error('the layout lacks its sidebar or its session part')
  return { sidebar, part, layout }
}

const tagOf = (n: Resolved) => (typeof n === 'string' ? n : n.tag)
const keyOf = (n: Resolved) => (typeof n === 'string' ? undefined : n.key)

describe('a move to another session keeps the sessions list, and mounts the session afresh', () => {
  // MUTATION TEST: key the whole layout (the sidebar inside the keyed part)
  // and re-run -- the sidebar is no longer the same unkeyed node at the same
  // place, so its filter and its scroll would be lost.
  it('the sidebar stays the same unkeyed component at the same place, the session part takes the new id', async () => {
    const a = await show('sess-a')
    expect([tagOf(a.sidebar), keyOf(a.sidebar)]).toEqual(['SessionSidebar', null])
    expect([tagOf(a.part), keyOf(a.part)]).toEqual(['SessionWorkspaceOf', 'sess-a'])
    const b = await show('sess-b')
    expect([tagOf(b.sidebar), keyOf(b.sidebar)]).toEqual(['SessionSidebar', null])
    expect([tagOf(b.part), keyOf(b.part)]).toEqual(['SessionWorkspaceOf', 'sess-b'])
    expect(tagOf(b.layout)).toBe(tagOf(a.layout))
    expect(nodesIn([b.layout], 'SessionSidebar')).toHaveLength(1)
  })

  it("gives the list's open row the status read of the session open, from the cache", async () => {
    client.setQueryData(sessionQueryKeys.activity('sess-a'), activity({ activity: 'running', settled: false, inFlightTurn: { turnId: 't1', state: 'processing', dispatchedAt: null } }))
    const a = await show('sess-a')
    expect(typeof a.sidebar === 'string' ? null : headerChip(a.sidebar.props.openRead as StatusReadState).label).toBe('running')
    const b = await show('sess-b')
    expect(typeof b.sidebar === 'string' ? null : headerChip(b.sidebar.props.openRead as StatusReadState).label).toBe('reading status')
  })
})
