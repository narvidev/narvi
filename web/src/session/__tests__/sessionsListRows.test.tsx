// sessionsListRows.test.tsx -- every row of the sessions list shows its
// session's activity (§12.2 item 1, §43.20): in the Session view's sidebar
// and in the Sessions list view, each row's chip is the header's, by one
// derivation over the row's Session.activity, never Session.status; while
// that activity is queued and the sandbox is on its pre-ready path, the
// boot's progression is the row's bar (decision 2), never the chip's
// words; a row served without the activity says status not read; and the
// open session's row shows the header's chip, from the Session view's own
// status read, its bar from that same answer.
//
// The suite runs in plain Node (vitest.config.ts: no DOM): each view is
// rendered to markup against a QueryClient whose cache holds the list's
// answer; the router (the open session's id, and <Link>) is replaced.
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'

import type { Session } from '@narvi/contracts/rest-dtos'

import { ApiError } from '../../api/http'
import { sessionListQueryKeys, sessionQueryKeys } from '../../api/queryKeys'
import { SessionSidebar } from '../SessionSidebar'
import { SessionsListView } from '../SessionsListView'
import type { ViewStatusRead } from '../sessionStatus'
import { activity } from './fixtures/statePanel'
import { bootIn, chipsIn, listed, ROW_CASES, rowSession } from './fixtures/listRows'

// The open session, as the route's params name it: none unless a test opens one.
const open = vi.hoisted(() => ({ sessionId: undefined as string | undefined }))

vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  const { createElement } = await import('react')
  return {
    ...actual,
    useParams: () => ({ sessionId: open.sessionId }),
    Link: ({ children, className }: { children?: ReactNode; className?: string }) => createElement('a', { className }, children),
  }
})

beforeEach(() => {
  open.sessionId = undefined
})

type ListRead = { sessions: Session[] } | 'pending' | { failedAfter: Session[] } | { refetching: Session[] }

function clientWith(list: ListRead): QueryClient {
  const client = new QueryClient()
  const key = sessionListQueryKeys.list('mine')
  if (list === 'pending') return client
  if ('failedAfter' in list) {
    // A later read that failed after an earlier answer: the answer is still cached.
    client.setQueryData(key, { sessions: list.failedAfter })
    client.getQueryCache().find({ queryKey: key })?.setState({ status: 'error', error: new ApiError(500, 'internal error', null), errorUpdatedAt: Date.parse('2026-12-18T14:40:00Z'), fetchStatus: 'idle' })
    return client
  }
  if ('refetching' in list) {
    client.setQueryData(key, { sessions: list.refetching })
    client.getQueryCache().find({ queryKey: key })?.setState({ fetchStatus: 'fetching' })
    return client
  }
  client.setQueryData(key, list)
  return client
}

function renderSidebar(list: ListRead, openRead: ViewStatusRead | null = null): string {
  return renderToStaticMarkup(
    <QueryClientProvider client={clientWith(list)}>
      <SessionSidebar openRead={openRead} />
    </QueryClientProvider>,
  )
}

function renderListView(list: ListRead): string {
  return renderToStaticMarkup(
    <QueryClientProvider client={clientWith(list)}>
      <SessionsListView />
    </QueryClientProvider>,
  )
}

/** The sidebar's row of the session titled title. */
function sidebarRow(html: string, title: string): string {
  const rows = html.split('<a class="sess').slice(1)
  return rows.find((r) => r.includes(`<span class="t">${title}</span>`)) ?? ''
}

/** The Sessions list view's row of the session titled title. */
function listViewRow(html: string, title: string): string {
  const rows = html.split('<tr>').slice(1)
  return rows.find((r) => r.includes(`>${title}</a>`)) ?? ''
}

const VIEWS = [
  { view: 'a sidebar row', row: (s: Session) => sidebarRow(renderSidebar({ sessions: [s] }), s.title ?? '') },
  { view: 'a Sessions list row', row: (s: Session) => listViewRow(renderListView({ sessions: [s] }), s.title ?? '') },
] as const

describe.each(VIEWS)('$view shows its session activity, never Session.status', ({ row }) => {
  // MUTATION TEST: draw a row's chip from Session.status (the old
  // deriveStatusChip(session, session.sandboxStatus)) in SessionSidebar.tsx
  // or SessionsListView.tsx and re-run -- the first turn reads created, the
  // later one completed, the booting one booting 2/4.
  it.each(ROW_CASES)('$name', (c) => {
    const html = row(rowSession(c))
    expect(html, 'the row is drawn').not.toBe('')
    expect(chipsIn(html)).toEqual([c.chip])
    for (const word of c.never) expect(chipsIn(html).map((chip) => chip.label)).not.toContain(word)
    // MUTATION TEST: draw the boot bar whatever the activity, or say the
    // boot in the chip's words, and re-run -- the running row on a booting
    // sandbox draws a bar, or the queued one reads booting 2/4.
    expect(bootIn(html)).toBe(c.boot)
  })

  // MUTATION TEST: fall back to Session.status for a row without activity
  // and re-run -- the row reads completed, or running with a boot bar.
  it('a row without activity, served by a binary that predates it, shows status not read and no bar', () => {
    for (const s of [listed({ status: 'completed' }), listed({ status: 'active', sandboxStatus: 'booting' }), listed({ status: 'failed', failureReason: 'timeout' })]) {
      const html = row(s)
      expect(chipsIn(html)).toEqual([{ tone: 'neutral', label: 'status not read' }])
      expect(bootIn(html)).toBeNull()
    }
  })
})

describe("the open session's row shows the header's chip", () => {
  const OPEN = 'sess-open'
  const QUEUED_ON_BOOT = { activity: 'queued', awaiting: null, lastRun: null } as const
  const openSession = listed({ id: OPEN, title: 'The open session', status: 'created', sandboxStatus: 'booting', activity: QUEUED_ON_BOOT })
  const otherSession = listed({ id: 'sess-other', title: 'Another session', status: 'created', sandboxStatus: 'booting', activity: QUEUED_ON_BOOT })

  // MUTATION TEST: give the open row the list's read (listedStatusRead)
  // instead of the header's and re-run -- the open row reads queued, with a
  // bar, while the header reads running. And draw the open row's bar from
  // the list's sandbox status and re-run -- the bar says 3 where the
  // header's answer says 2, and shows where that answer says ready.
  it.each<{ name: string; read: ViewStatusRead; chip: { tone: string; label: string }; boot: number | null }>([
    { name: 'running while the list still says queued', read: { state: 'answered', activity: activity({ activity: 'running', settled: false }) }, chip: { tone: 'run', label: 'running' }, boot: null },
    { name: "queued on a booting sandbox, the bar from the header's answer", read: { state: 'answered', activity: activity({ activity: 'queued', settled: false, sandboxStatus: 'connecting' }) }, chip: { tone: 'warn', label: 'queued' }, boot: 2 },
    { name: "queued on a sandbox the header's answer reads ready, no bar", read: { state: 'answered', activity: activity({ activity: 'queued', settled: false, sandboxStatus: 'ready' }) }, chip: { tone: 'warn', label: 'queued' }, boot: null },
    { name: 'reading status until the header read answers', read: { state: 'pending' }, chip: { tone: 'neutral', label: 'reading status' }, boot: null },
    { name: 'status not read when the header read failed', read: { state: 'failed' }, chip: { tone: 'neutral', label: 'status not read' }, boot: null },
  ])('$name', ({ read, chip, boot }) => {
    open.sessionId = OPEN
    const html = renderSidebar({ sessions: [openSession, otherSession] }, read)
    const openRow = sidebarRow(html, 'The open session')
    expect(chipsIn(openRow)).toEqual([chip])
    expect(bootIn(openRow)).toBe(boot)
    // Every other row keeps the list's own activity.
    const otherRow = sidebarRow(html, 'Another session')
    expect(chipsIn(otherRow)).toEqual([{ tone: 'warn', label: 'queued' }])
    expect(bootIn(otherRow)).toBe(3)
  })

  it('a row whose session is not open takes the list read, even when the view holds a read', () => {
    open.sessionId = 'sess-elsewhere'
    const html = renderSidebar({ sessions: [openSession] }, { state: 'answered', activity: activity({ activity: 'running', settled: false }) })
    expect(chipsIn(sidebarRow(html, 'The open session'))).toEqual([{ tone: 'warn', label: 'queued' }])
  })
})

describe("the Sessions list view's rows take the list read, never a status read in the cache", () => {
  // MUTATION TEST: have SessionsListView.tsx draw a row from the status
  // read the Session view left in the cache for its session (openRowView
  // over sessionQueryKeys.activity) and re-run -- the row reads running,
  // with no bar, where the list says queued on a booting sandbox.
  it('a session whose status read is in the cache, saying otherwise, shows the list read', () => {
    const queued = listed({ id: 'sess-cached', title: 'Cached elsewhere', status: 'created', sandboxStatus: 'connecting', activity: { activity: 'queued', awaiting: null, lastRun: null } })
    const client = clientWith({ sessions: [queued] })
    client.setQueryData(sessionQueryKeys.activity('sess-cached'), activity({ sessionId: 'sess-cached', activity: 'running', settled: false, sandboxStatus: 'ready' }))
    const html = renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <SessionsListView />
      </QueryClientProvider>,
    )
    const row = listViewRow(html, 'Cached elsewhere')
    expect(chipsIn(row)).toEqual([{ tone: 'warn', label: 'queued' }])
    expect(bootIn(row)).toBe(2)
  })
})

describe('no row shows a chip from Session.status while the list loads, refetches or fails', () => {
  const rows = [listed({ id: 'a', title: 'Running one', status: 'created', activity: { activity: 'running', awaiting: null, lastRun: null } }), listed({ id: 'b', title: 'Untitled one', status: 'created', activity: { activity: 'idle', awaiting: null, lastRun: null } })]

  it.each([
    { view: 'the sidebar', render: renderSidebar },
    { view: 'the Sessions list view', render: renderListView },
  ])('$view: no chip while loading, the activity while refetching, and no chip once a read failed', ({ render }) => {
    const loading = render('pending')
    expect(loading).toContain('Loading sessions…')
    expect(chipsIn(loading)).toEqual([])

    const refetching = render({ refetching: rows })
    expect(chipsIn(refetching).map((c) => c.label)).toEqual(['running', 'idle'])

    const failed = render({ failedAfter: rows })
    expect(failed).toContain('Couldn&#x27;t load sessions.')
    expect(chipsIn(failed)).toEqual([])
  })
})
