// sessionBanners.test.tsx renders the session route over a stream holding a
// sandbox error and a warning, and checks that each banner names its state
// with a mark and a word, not by the color of its bar alone (mockups
// decision 65: a state reads without color, and two states never look the
// same).
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'

import type { Session } from '@narvi/contracts/rest-dtos'

import { sessionQueryKeys } from '../../api/queryKeys'
// Loads the route tree's module augmentation so createFileRoute's own
// literal-path type checks (the route file imported below relies on it).
import type {} from '../../routeTree.gen'
import { Route } from '../../routes/session/$sessionId'
import type { SessionStreamSnapshot } from '../../ws/sessionStream'
import type { EventEnvelope } from '../../ws/types'

const SESSION = vi.hoisted(() => 'sess-banners')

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

const LOG = vi.hoisted(() => [
  { id: 1, type: 'error', payload: { messageId: 'e1', message: 'The sandbox could not clone the repository.', fatal: false }, createdAt: '2026-12-17T09:00:00Z' },
  { id: 2, type: 'warning', payload: { messageId: 'w1', message: 'The dependency cache was not restored.' }, createdAt: '2026-12-17T09:00:01Z' },
])

vi.mock('../useSessionStream', async () => {
  const { initialSessionActivityState } = await import('../../ws/reducer')
  const snapshot: SessionStreamSnapshot = {
    connectionStatus: 'open',
    syncState: 'complete',
    events: LOG as EventEnvelope[],
    activity: initialSessionActivityState,
    lastError: null,
    sandboxState: null,
    serverReportsSandbox: false,
    correlationIdState: null,
    participantsState: [],
  }
  return { useSessionStream: () => snapshot }
})

const SESSION_ROW: Session = {
  id: SESSION,
  title: 'A session',
  status: 'active',
  failureReason: null,
  archived: false,
  spawnSource: 'web',
  createdBy: null,
  createdAt: '2026-12-17T08:00:00Z',
  updatedAt: '2026-12-17T08:00:00Z',
  repos: [],
  sandboxStatus: null,
  buildModelId: null,
  buildEffort: null,
  runtime: 'pi',
}

function renderSession(): string {
  const client = new QueryClient()
  client.setQueryData(sessionQueryKeys.detail(SESSION), SESSION_ROW)
  const Workspace = Route.options.component
  if (!Workspace) throw new Error('the session route has no component')
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <Workspace />
    </QueryClientProvider>,
  )
}

describe('the session route -- an error and a warning each name their state', () => {
  // The banners as the Timeline draws them: the reader has chosen that reading.
  beforeEach(() => {
    routeSearch.value = { reading: 'timeline' }
  })
  afterEach(() => {
    routeSearch.value = {}
  })
  it('marks the error with a crit ring and the word "error", the warning with a warn ring and the word "warning"', () => {
    const html = renderSession()
    expect(html).toContain(
      '<div class="banner banner-crit"><span class="overline crit"><span class="smark" aria-hidden="true">✕</span>error</span> The sandbox could not clone the repository.</div>',
    )
    expect(html).toContain(
      '<div class="banner banner-warn"><span class="overline warn"><span class="smark" aria-hidden="true">!</span>warning</span> The dependency cache was not restored.</div>',
    )
  })
})
