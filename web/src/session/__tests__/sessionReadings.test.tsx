// sessionReadings.test.tsx -- the Session view's route rendered whole with
// its readings (§12.2 item 1; mockups decisions 69 and 70): the Summary by
// default; a URL carrying the reading and an event opens the Timeline on
// that event, Back to the summary beside the switch; the reading
// remembered in this browser is the one shown after a reload; the rail's
// content under Details on one side of the 760 px rule and beside the
// centre column on the other, the sessions list kept on both; and the
// Summary, the panel and the header tell one state.
//
// Plain Node, as sessionViewWiring.test.tsx: the route's hooks are the real
// ones against a cache holding each read's answer; the router, the
// session's stream and the grid's measure (useRailPlacement, which
// railPlacement.test.ts covers) are replaced.
import { readFileSync } from 'node:fs'

import { afterEach, describe, expect, it, vi } from 'vitest'
import type { ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'

import type { Member, Session, SessionActivity, SessionOutcome } from '@narvi/contracts/rest-dtos'

import { authQueryKeys, decisionInboxQueryKeys, sessionQueryKeys } from '../../api/queryKeys'
// Types only: the route's createFileRoute call needs the route tree's
// FileRoutesByPath, which only the app's own program includes otherwise.
import type {} from '../../routeTree.gen'
import { Route } from '../../routes/session/$sessionId'
import { READING_STORAGE_KEY } from '../readingState'
import type { SessionStreamSnapshot } from '../../ws/sessionStream'
import type { EventEnvelope } from '../../ws/types'
import { activity, outcome, pullRequest } from './fixtures/statePanel'
import { inboxListing, SessionLog } from './fixtures/summary'

const SESSION = vi.hoisted(() => 'sess-open')

const routeSearch = vi.hoisted(() => ({ value: {} as { reading?: 'summary' | 'timeline' | 'details'; event?: string } }))
vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  const { createElement } = await import('react')
  return {
    ...actual,
    createFileRoute: () => (options: object) => ({ options, useParams: () => ({ sessionId: SESSION }), useSearch: () => routeSearch.value, useNavigate: () => () => Promise.resolve() }),
    useParams: () => ({ sessionId: SESSION }),
    Link: ({ children, className }: { children?: ReactNode; className?: string }) => createElement('a', { className }, children),
  }
})

const stream = vi.hoisted(() => ({ events: [] as EventEnvelope[], syncing: false }))
vi.mock('../useSessionStream', async () => {
  const { initialSessionActivityState } = await import('../../ws/reducer')
  const snapshot = (): SessionStreamSnapshot => ({
    connectionStatus: 'open',
    syncState: stream.syncing ? 'syncing' : 'complete',
    events: stream.events,
    activity: initialSessionActivityState,
    lastError: null,
    sandboxState: null,
    serverReportsSandbox: true,
    correlationIdState: null,
    participantsState: [],
  })
  return { useSessionStream: () => snapshot() }
})

// Where the measure of the grid put the rail (railPlacement.test.ts measures it).
const placement = vi.hoisted(() => ({ underDetails: false }))
vi.mock('../railPlacement', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../railPlacement')>()
  return { ...actual, useRailPlacement: () => ({ ref: () => {}, underDetails: placement.underDetails }) }
})

const host = globalThis as { window?: object }

afterEach(() => {
  routeSearch.value = {}
  placement.underDetails = false
  stream.events = []
  stream.syncing = false
  delete host.window
})

function session(): Session {
  return {
    id: SESSION,
    title: 'Retry the payroll export',
    status: 'completed',
    failureReason: null,
    archived: false,
    spawnSource: 'web',
    createdBy: 'u-ana',
    createdAt: '2026-12-18T14:00:00Z',
    updatedAt: '2026-12-18T14:00:00Z',
    repos: [{ name: 'acme/narvi', url: 'https://github.example/acme/narvi', branch: null }],
    sandboxStatus: null,
    buildModelId: null,
    buildEffort: null,
    runtime: 'pi',
    creator: { userId: 'u-ana', displayName: 'Ana Ruiz' },
  }
}

function member(role: Member['role'], id: string): Member {
  return { id, email: `${id}@acme.example`, displayName: id, role, disabled: false, createdAt: '2026-01-01T00:00:00Z', identities: [] }
}

const log = new SessionLog()
log.turn([{ text: 'Reading the export.', calls: 1 }, { text: 'Opened the pull request.', calls: 1, pr: 1204 }])
const FINISHED: SessionActivity = activity({ activity: 'finished', lastRun: { turnId: 't1', outcome: 'completed', failureReason: null, finishedAt: '2026-12-18T14:01:00Z' } })
const RESULT: SessionOutcome = outcome({
  reviewScope: 'produced',
  pullRequests: [pullRequest({ createdAt: '2026-12-18T14:00:40Z' })],
  lastRun: { turnId: 't1', outcome: 'completed', failureReason: null, startedAt: '2026-12-18T14:00:00.500Z', finishedAt: '2026-12-18T14:01:00Z', costUsd: 0.02, planMode: false, summary: { text: 'Opened the pull request.', truncated: false, cut: null } },
})

function render(options: { me?: Member; inbox?: ReturnType<typeof inboxListing>; inboxFailed?: boolean; status?: SessionActivity; result?: SessionOutcome } = {}): string {
  stream.events = log.events
  const client = new QueryClient()
  client.setQueryData(sessionQueryKeys.detail(SESSION), session())
  client.setQueryData(sessionQueryKeys.activity(SESSION), options.status ?? FINISHED)
  client.setQueryData(sessionQueryKeys.result(SESSION), options.result ?? RESULT)
  client.setQueryData(sessionQueryKeys.turns(SESSION), log.read())
  client.setQueryData(authQueryKeys.me(), options.me ?? member('member', 'u-ana'))
  if (options.inbox !== undefined) client.setQueryData(decisionInboxQueryKeys.list(), options.inbox)
  // A later read of the inbox that failed, its earlier answer still cached.
  if (options.inboxFailed === true) client.getQueryCache().find({ queryKey: decisionInboxQueryKeys.list() })?.setState({ status: 'error', error: new Error('inbox read failed'), fetchStatus: 'idle' })
  const Workspace = Route.options.component
  if (!Workspace) throw new Error('the session route has no component')
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <Workspace />
    </QueryClientProvider>,
  )
}

/** The reading switch's entries, the pressed one marked. */
function switchEntries(html: string): string[] {
  const group = /<span class="themeseg" role="group" aria-label="Reading">([\s\S]*?)<\/span>/.exec(html)?.[1] ?? ''
  return [...group.matchAll(/<button type="button" aria-pressed="(true|false)">([^<]*)<\/button>/g)].map((m) => `${m[2]}${m[1] === 'true' ? '*' : ''}`)
}

const hasSummary = (html: string) => html.includes('<div class="r-sum" aria-label="Summary">')
const hasTimeline = (html: string) => html.includes('<div class="timeline">')
const hasList = (html: string) => html.includes('<nav class="sidebar"') || html.includes('class="sidebar"')
const railBeside = (html: string) => html.includes('<aside class="rail" aria-label="Session details">')
const railInDetails = (html: string) => /<section class="main">[\s\S]*<aside class="rail rail-details" aria-label="Session details">[\s\S]*<\/section>/.test(html)

describe('the reading switch: the Summary by default, the Timeline one gesture away', () => {
  it('opens on the Summary, its switch saying so, the Timeline not drawn', () => {
    const html = render()
    expect(switchEntries(html)).toEqual(['Summary*', 'Timeline'])
    expect(hasSummary(html)).toBe(true)
    expect(hasTimeline(html)).toBe(false)
    expect(html).not.toContain('Back to the summary')
  })

  // MUTATION TEST: ignore the event in the route (anchor the Timeline on
  // nothing) and re-run -- the Timeline opens on no event and offers no
  // way back to the line.
  it('a URL carrying the reading and an event opens the Timeline on that event, with Back to the summary', () => {
    const turn = log.events.find((e) => e.type === 'step_start')
    routeSearch.value = { reading: 'timeline', event: `step-${turn?.id}` }
    const html = render()
    expect(switchEntries(html)).toEqual(['Summary', 'Timeline*'])
    expect(hasTimeline(html)).toBe(true)
    expect(hasSummary(html)).toBe(false)
    expect(html).toContain(`id="step-${turn?.id}"`)
    expect(html).toContain('← Back to the summary')
  })

  // MUTATION TEST: drop storedReading from the route (always the Summary
  // when the URL names none) and re-run.
  it('shows the reading this browser remembers when the URL names none: the Timeline after a reload once chosen', () => {
    const kept = new Map([[READING_STORAGE_KEY, 'timeline']])
    host.window = { localStorage: { getItem: (k: string) => kept.get(k) ?? null, setItem: (k: string, v: string) => void kept.set(k, v) } }
    const html = render()
    expect(switchEntries(html)).toEqual(['Summary', 'Timeline*'])
    expect(hasTimeline(html)).toBe(true)
  })
})

describe("the rail's content under Details whenever keeping the rail would leave the centre column under 760 px, the list kept", () => {
  it('beside the centre column on one side of the rule: no Details, the rail and the list drawn', () => {
    const html = render()
    expect(html).toContain('<div class="app">')
    expect(railBeside(html)).toBe(true)
    expect(switchEntries(html)).not.toContain('Details')
    expect(hasList(html)).toBe(true)
  })

  // MUTATION TEST: keep the rail beside whatever the measure says and
  // re-run -- the rail stays beside a centre column under 760 px.
  it('under Details on the other: a third entry, no rail beside, the list drawn', () => {
    placement.underDetails = true
    const html = render()
    expect(html).toContain('<div class="app no-rail">')
    expect(railBeside(html)).toBe(false)
    expect(switchEntries(html)).toEqual(['Summary*', 'Timeline', 'Details'])
    expect(hasList(html)).toBe(true)
  })

  it("Details shows the rail's content in the reading's place, in decision 71's order", () => {
    placement.underDetails = true
    routeSearch.value = { reading: 'details' }
    const html = render()
    expect(switchEntries(html)).toEqual(['Summary', 'Timeline', 'Details*'])
    expect(railInDetails(html)).toBe(true)
    expect(hasSummary(html) || hasTimeline(html)).toBe(false)
    const heads = [...html.matchAll(/<h3>([^<]*)<\/h3>/g)].map((m) => m[1])
    expect(heads.slice(0, 4)).toEqual(['Result', 'Cost', 'Plan', 'Turns'])
  })

  it('a URL naming Details while the rail fits beside it shows the remembered reading, the rail beside', () => {
    routeSearch.value = { reading: 'details' }
    const html = render()
    expect(switchEntries(html)).toEqual(['Summary*', 'Timeline'])
    expect(railBeside(html)).toBe(true)
    expect(railInDetails(html)).toBe(false)
  })
})

describe('one story per frame: the Summary, the panel and the header tell one state', () => {
  it('a completed run: the header chip, the panel and the latest turn all say completed; the review offered, in the queue only when the inbox lists it', () => {
    const listed = render({ inbox: inboxListing({ repo: 'acme/narvi', number: 1204 }) })
    const head = /<header class="sess-head">([\s\S]*?)<\/header>/.exec(listed)?.[1] ?? ''
    expect(head).toContain('</span>completed</span>')
    expect(listed).toContain('Turn 1 completed, PR #1204 opened')
    const latest = /<article class="card sturn"[^>]*>([\s\S]*?)<\/header>/.exec(listed)?.[1] ?? ''
    expect(latest).toContain('</span>completed</span>')
    expect(listed).toContain('its code review asks for a person')
    expect(listed).toContain('in your queue')
    expect(render({ inbox: inboxListing() })).not.toContain('in your queue')
  })

  it('a viewer is offered no review and no action that writes', () => {
    const html = render({ me: member('viewer', 'u-lea') })
    expect(html).not.toContain('its code review asks for a person: ')
    expect(html).toContain('Nothing waits on you.')
  })
})

describe('a URL carrying a value the view does not know', () => {
  // MUTATION TEST: read search.reading as given in shownReading (no
  // isReading check) and re-run -- ?reading=foo shows the Summary with no
  // entry pressed, the remembered reading ignored.
  it('?reading=foo shows the remembered reading, its entry pressed', () => {
    const kept = new Map([[READING_STORAGE_KEY, 'timeline']])
    host.window = { localStorage: { getItem: (k: string) => kept.get(k) ?? null, setItem: (k: string, v: string) => void kept.set(k, v) } }
    routeSearch.value = { reading: 'foo' as unknown as 'summary' }
    const html = render()
    expect(switchEntries(html)).toEqual(['Summary', 'Timeline*'])
    expect(hasTimeline(html)).toBe(true)
  })

  // MUTATION TEST: take search.event as the anchor whatever its form and
  // re-run -- a malformed event offers Back to a line that does not exist.
  it('a malformed ?event= anchors nothing and offers no Back', () => {
    routeSearch.value = { reading: 'timeline', event: '<script>' }
    const html = render()
    expect(hasTimeline(html)).toBe(true)
    expect(html).not.toContain('Back to the summary')
  })
})

describe('the decision inbox, when its read failed', () => {
  // MUTATION TEST: pass inboxQuery.data whatever isError says and re-run --
  // an inbox read that failed still says "in your queue".
  it('says nothing of the queue, even with an earlier answer that listed the pull request', () => {
    const html = render({ inbox: inboxListing({ repo: 'acme/narvi', number: 1204 }), inboxFailed: true })
    expect(html).toContain('its code review asks for a person')
    expect(html).not.toContain('in your queue')
  })
})

describe('the sync banner takes no height over the reading', () => {
  // MUTATION TEST: draw the banners above the switch again, outside the
  // overlay, and re-run -- their coming and going moves the reading.
  it('draws the banner inside the overlay under the switch, never in the column above the reading', () => {
    stream.syncing = true
    const html = render()
    expect(html).toMatch(/<div class="svswitch-wrap"><div class="sync-overlay"><div class="sync-banner" role="status">Syncing session history…<\/div><\/div><div class="svswitch">/)
  })

  // MUTATION TEST: drop position: absolute from .sync-overlay and re-run.
  it('lays the overlay out of the flow, under the switch', () => {
    const css = readFileSync(new URL('../../styles/session.css', import.meta.url), 'utf8')
    expect(/\.svswitch-wrap \{[^}]*position: relative;/.test(css)).toBe(true)
    expect(/\.sync-overlay \{[^}]*position: absolute;[^}]*top: 100%;/.test(css)).toBe(true)
  })
})

describe("the rail's place holds still beside a classic scrollbar", () => {
  // MUTATION TEST: drop the scrollbar-gutter rule and re-run. Measured in the
  // browser: without it, a short session at a 1300 to 1314 px window with a
  // 15 px scrollbar moved the rail beside and under Details without end.
  it('keeps the page\'s scrollbar gutter while the Session view shows', () => {
    const css = readFileSync(new URL('../../styles/session.css', import.meta.url), 'utf8')
    expect(/:root:has\(\.svswitch-wrap\) \{\s*scrollbar-gutter: stable;\s*\}/.test(css)).toBe(true)
  })
})
