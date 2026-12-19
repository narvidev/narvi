// sessionRouteMounted.test.tsx -- the Session view's route mounted, its hooks
// and effects running (§12.2 item 1; mockups decision 69): a URL carrying the
// Timeline and an event lands on that event, once; a reading chosen in the
// switch is kept and shown on the next mount; the decision inbox is really
// read when a review is offered; and choosing the Summary from an anchored
// Timeline the reader reached from a line steps back, as Back to the summary
// does, leaving no entry behind; and a history whose read stopped short of
// its end is said so, never as loading, the reading landing on what it holds.
//
// Plain Node: the route is resolved inline in a probe mounted with
// react-dom's client renderer (fixtures/headless.tsx), the parts with hooks
// of their own that these cases do not need kept opaque. The document a
// landing looks the element up in is built from what the probe drew, so a
// landing finds only an element the view really renders with that id.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

vi.hoisted(() => {
  const g = globalThis as { window?: object }
  g.window ??= { addEventListener() {}, removeEventListener() {} }
})

import { act, useLayoutEffect, type ReactNode } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { notifyManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'

import type * as Endpoints from '../../api/endpoints'
import type { Member, Session, SessionActivity, SessionOutcome } from '@narvi/contracts/rest-dtos'
import { listDecisionInbox } from '../../api/endpoints'
import { authQueryKeys, sessionQueryKeys } from '../../api/queryKeys'
// Types only: the route's createFileRoute call needs the route tree's
// FileRoutesByPath, which only the app's own program includes otherwise.
import type {} from '../../routeTree.gen'
import { Route } from '../../routes/session/$sessionId'
import { READING_STORAGE_KEY } from '../readingState'
import type { SessionStreamSnapshot } from '../../ws/sessionStream'
import type { EventEnvelope, SyncState } from '../../ws/types'
import { buttonNamed, click, headlessContainer, nodesIn, resolve, textOf, type Host, type Resolved } from './fixtures/headless'
import { activity, outcome, pullRequest } from './fixtures/statePanel'
import { inboxListing, SessionLog } from './fixtures/summary'

const SESSION = vi.hoisted(() => 'sess-open')

type Search = { reading?: 'summary' | 'timeline' | 'details'; event?: string }
const routeSearch = vi.hoisted(() => ({ value: {} as Search, navigations: [] as { search: Search; replace?: boolean }[] }))
vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  const { createElement } = await import('react')
  const navigate = (options: { search: Search; replace?: boolean }) => {
    routeSearch.navigations.push(options)
    return Promise.resolve()
  }
  return {
    ...actual,
    createFileRoute: () => (options: object) => ({ options, useParams: () => ({ sessionId: SESSION }), useSearch: () => routeSearch.value, useNavigate: () => navigate }),
    useParams: () => ({ sessionId: SESSION }),
    Link: ({ children, className }: { children?: ReactNode; className?: string }) => createElement('a', { className }, children),
  }
})

vi.mock('../../api/endpoints', async (importOriginal) => {
  const actual = await importOriginal<typeof Endpoints>()
  const never = () => new Promise(() => {})
  return { ...actual, listDecisionInbox: vi.fn(never), getSessionActivity: vi.fn(never), getSessionResult: vi.fn(never), listSessionTurns: vi.fn(never), listPlans: vi.fn(never), getSession: vi.fn(never), getMe: vi.fn(never) }
})

const stream = vi.hoisted(() => ({ events: [] as EventEnvelope[], syncState: 'complete' as SyncState }))
vi.mock('../useSessionStream', async () => {
  const { initialSessionActivityState } = await import('../../ws/reducer')
  const snapshot = (): SessionStreamSnapshot => ({
    connectionStatus: 'open',
    syncState: stream.syncState,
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

const host = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean; window?: object; document?: unknown }
let root: Root
let client: QueryClient
const kept = new Map<string, string>()
const history = { back: vi.fn() }

/** What the probe drew last, and every landing. */
const drawn: { tree: Resolved[] } = { tree: [] }
const landings: string[] = []

function findId(nodes: readonly Resolved[], id: string): Host | null {
  for (const n of nodes) {
    if (typeof n === 'string') continue
    if (n.props.id === id) return n
    const inner = findId(n.children, id)
    if (inner !== null) return inner
  }
  return null
}

beforeEach(() => {
  vi.useFakeTimers()
  notifyManager.setScheduler((cb) => setTimeout(cb, 0))
  const { container, view } = headlessContainer()
  host.IS_REACT_ACT_ENVIRONMENT = true
  host.window = { ...view, localStorage: { getItem: (k: string) => kept.get(k) ?? null, setItem: (k: string, v: string) => void kept.set(k, v) }, history }
  // The browser's document, as the readings land in it (anchorFocus.ts): what the probe drew.
  host.document = {
    getElementById: (id: string) =>
      findId(drawn.tree, id) === null ? null : { scrollIntoView: () => void landings.push(`scroll ${id}`), focus: () => void landings.push(`focus ${id}`) },
  }
  // Every read is the cache's: nothing fetches unless a query asks for it itself.
  client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } })
  root = createRoot(container)
  kept.clear()
  landings.length = 0
  history.back.mockReset()
  routeSearch.value = {}
  routeSearch.navigations = []
  stream.syncState = 'complete'
  vi.mocked(listDecisionInbox).mockClear()
})

afterEach(async () => {
  await act(async () => root.unmount())
  client.clear()
  delete host.window
  delete host.document
  delete host.IS_REACT_ACT_ENVIRONMENT
  vi.useRealTimers()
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

const ANA: Member = { id: 'u-ana', email: 'ana@acme.example', displayName: 'Ana Ruiz', role: 'member', disabled: false, createdAt: '2026-01-01T00:00:00Z', identities: [] }
const FINISHED: SessionActivity = activity({ activity: 'finished', lastRun: { turnId: 't2', outcome: 'completed', failureReason: null, finishedAt: '2026-12-18T14:02:00Z' } })

function seed(log: SessionLog, result: SessionOutcome = outcome()): void {
  stream.events = log.events
  client.setQueryData(sessionQueryKeys.detail(SESSION), session())
  client.setQueryData(sessionQueryKeys.activity(SESSION), FINISHED)
  client.setQueryData(sessionQueryKeys.result(SESSION), result)
  client.setQueryData(sessionQueryKeys.turns(SESSION), log.read())
  client.setQueryData(authQueryKeys.me(), ANA)
}

/** The route's components that keep their own hooks out of the probe; the readings named in `alsoOpaque` too. */
const OPAQUE = ['SessionSidebar', 'Composer', 'SessionRail', 'SessionHeader', 'ToolCallList', 'FailureCard', 'SubTaskLanes']

function Probe({ opaque }: { opaque: readonly string[] }) {
  const Workspace = Route.options.component
  if (!Workspace) throw new Error('the session route has no component')
  // Resolved inline: the route's hooks are the probe's. What it drew is kept
  // in a layout effect, which runs before every passive effect, a landing's
  // included, so a landing looks up this very tree.
  const tree = resolve(<Workspace />, new Set([...OPAQUE, ...opaque]))
  useLayoutEffect(() => {
    drawn.tree = tree
  })
  return null
}

async function show(opaque: readonly string[] = [], key = 'one'): Promise<void> {
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <Probe key={key} opaque={opaque} />
      </QueryClientProvider>,
    )
  })
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0)
  })
}

function twoTurns(): SessionLog {
  const log = new SessionLog()
  log.turn([{ text: 'Reading the export.', calls: 1 }, { text: 'Changing the retry.', calls: 2 }])
  log.turn([{ text: 'Opened the pull request.', calls: 1, pr: 1204 }])
  return log
}

/** The pressed entry of the reading switch. */
function pressed(): string {
  return nodesIn(drawn.tree, 'button')
    .filter((b) => b.props['aria-pressed'] === true)
    .map((b) => b.children.join(''))
    .join()
}

describe('a URL carrying the Timeline and an event, the route mounted', () => {
  // MUTATION TEST: hand the Timeline no anchor (anchor={null} in the route)
  // and re-run -- the Timeline opens on no event.
  it('opens the Timeline with the focus on that event, and lands once as live events arrive', async () => {
    const log = twoTurns()
    seed(log)
    const step = log.events.filter((e) => e.type === 'step_start')[1]
    const anchor = `step-${step?.id}`
    routeSearch.value = { reading: 'timeline', event: anchor }
    await show(['SessionSummary'])
    expect(pressed()).toBe('Timeline')
    expect(findId(drawn.tree, anchor)).not.toBeNull()
    expect(landings).toEqual([`scroll ${anchor}`, `focus ${anchor}`])
    log.turn([{ text: 'A new turn, live.', calls: 1 }], { open: true })
    stream.events = [...log.events]
    await show(['SessionSummary'])
    expect(landings).toHaveLength(2)
  })
})

describe('the reading chosen in the switch is kept for the next visit', () => {
  // MUTATION TEST: drop rememberReading from the route's choose and re-run
  // -- the switch moves the reading, and the next mount shows the Summary.
  it('choosing the Timeline writes it to this browser, and the next mount shows it', async () => {
    seed(twoTurns())
    await show(['SessionSummary', 'SessionTimelineBody'])
    expect(pressed()).toBe('Summary')
    await act(async () => click(buttonNamed(drawn.tree, 'Timeline')))
    expect(kept.get(READING_STORAGE_KEY)).toBe('timeline')
    expect(routeSearch.navigations.at(-1)).toMatchObject({ search: { reading: 'timeline' }, replace: true })
    // The next visit: a fresh mount, the URL naming no reading.
    await act(async () => root.unmount())
    root = createRoot(headlessContainer().container)
    await show(['SessionSummary', 'SessionTimelineBody'], 'two')
    expect(pressed()).toBe('Timeline')
  })
})

describe('the decision inbox is read when a review is offered', () => {
  // MUTATION TEST: never enable the inbox query (enabled: false) and re-run
  // -- the request is never made, and "in your queue" is never said.
  it('asks GET /api/decision-inbox for a member offered a review, and says the queue from its answer', async () => {
    seed(twoTurns(), outcome({ reviewScope: 'produced', pullRequests: [pullRequest()] }))
    vi.mocked(listDecisionInbox).mockResolvedValue(inboxListing({ repo: 'acme/narvi', number: 1204 }))
    await show(['SessionTimelineBody'])
    expect(listDecisionInbox).toHaveBeenCalledTimes(1)
    await show(['SessionTimelineBody'])
    const words = drawn.tree.map(textOf).join(' ')
    expect(words).toContain('in your queue')
  })

  it('does not ask it when no review is offered', async () => {
    seed(twoTurns())
    await show(['SessionTimelineBody'])
    expect(listDecisionInbox).not.toHaveBeenCalled()
  })
})

describe('choosing the Summary from a Timeline anchored by a line is Back to the summary', () => {
  // MUTATION TEST: make the switch name the reading in place whatever the
  // anchor (drop switchStep from choose) and re-run -- the line's Summary
  // entry is left behind: one back only moves the focus.
  it('steps back to the line the reader came from, adding no entry', async () => {
    seed(twoTurns())
    await show(['SessionSummary', 'SessionTimelineBody'])
    const summary = nodesIn(drawn.tree, 'SessionSummary')[0]
    if (summary === undefined) throw new Error('the Summary is not drawn')
    const anchor = 'step-9'
    await act(async () => (summary.props.onOpenEvent as (a: string) => void)(anchor))
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0)
    })
    expect(routeSearch.navigations).toEqual([
      { search: { reading: 'summary', event: anchor }, replace: true, resetScroll: false },
      { search: { reading: 'timeline', event: anchor }, resetScroll: false },
    ])
    routeSearch.value = { reading: 'timeline', event: anchor }
    await show(['SessionSummary', 'SessionTimelineBody'])
    await act(async () => click(buttonNamed(drawn.tree, 'Summary')))
    expect(history.back).toHaveBeenCalledTimes(1)
    expect(routeSearch.navigations).toHaveLength(2)
    expect(kept.get(READING_STORAGE_KEY)).toBe('summary')
  })

  it('opens the Summary on that line, in place, when the reader came by a link from elsewhere', async () => {
    seed(twoTurns())
    routeSearch.value = { reading: 'timeline', event: 'step-9' }
    await show(['SessionSummary', 'SessionTimelineBody'])
    await act(async () => click(buttonNamed(drawn.tree, 'Summary')))
    expect(history.back).not.toHaveBeenCalled()
    expect(routeSearch.navigations).toEqual([{ search: { reading: 'summary', event: 'step-9' }, replace: true, resetScroll: false }])
  })
})

describe('For you waits on who the reader is, as the route reads it (GET /api/me)', () => {
  /** The words For you says, as the route draws them. */
  function forYouWords(): string {
    return drawn.tree.map(textOf).join(' ')
  }

  // MUTATION TEST: pass readerRead 'answered' whatever GET /api/me says
  // and re-run -- with the reader not read yet, For you says nothing waits.
  it('reads while GET /api/me has not answered, never saying nothing waits', async () => {
    seed(twoTurns())
    client.removeQueries({ queryKey: authQueryKeys.me() })
    await show(['SessionTimelineBody'])
    expect(forYouWords()).toContain('Reading where the session stands…')
    expect(forYouWords()).not.toContain('Nothing waits on you.')
  })

  // MUTATION TEST: read GET /api/me's failure as pending (drop isError from
  // readerRead) and re-run -- For you reads for good when the read failed.
  it('names who the reader is as not read when GET /api/me failed, and stops reading', async () => {
    seed(twoTurns())
    client.removeQueries({ queryKey: authQueryKeys.me() })
    client.getQueryCache().build(client, { queryKey: authQueryKeys.me() }).setState({ status: 'error', error: new Error('me read failed'), fetchStatus: 'idle', data: undefined })
    await show(['SessionTimelineBody'])
    expect(forYouWords()).toContain('Who you are could not be read: nothing here says what waits on you.')
    expect(forYouWords()).not.toContain('Reading where the session stands…')
  })

  it('says nothing waits once GET /api/me, the status and the result answered', async () => {
    seed(twoTurns())
    await show(['SessionTimelineBody'])
    expect(forYouWords()).toContain('Nothing waits on you.')
  })
})

describe('the decision inbox is read only for a role the review is offered to', () => {
  // MUTATION TEST: drop the role from the route's offersReview (or test
  // `!== 'viewer'` alone) and re-run -- the inbox is read for a viewer, or
  // for a role this client predates, neither ever offered the review.
  it.each([
    ['a viewer', 'viewer'],
    ['a role this client predates', 'auditor'],
  ])('never asks GET /api/decision-inbox for %s', async (_who, role) => {
    seed(twoTurns(), outcome({ reviewScope: 'produced', pullRequests: [pullRequest()] }))
    client.setQueryData(authQueryKeys.me(), { ...ANA, id: 'u-lea', role: role as Member['role'] })
    await show(['SessionTimelineBody'])
    expect(listDecisionInbox).not.toHaveBeenCalled()
    expect(drawn.tree.map(textOf).join(' ')).not.toContain('its code review asks for a person')
  })
})

describe('a reading lands once the view above it has settled', () => {
  // MUTATION TEST: land whatever the history and the reads say (settled
  // set at once) and re-run -- the landing happens while the history
  // loads or the status read is pending, and the state panel growing
  // after it moves the reader.
  it('lands on the anchored event only once the history is read and the status and result reads answered, then never again', async () => {
    const log = twoTurns()
    seed(log)
    client.removeQueries({ queryKey: sessionQueryKeys.activity(SESSION) })
    stream.syncState = 'syncing'
    const anchor = `step-${log.events.filter((e) => e.type === 'step_start')[1]?.id}`
    routeSearch.value = { reading: 'timeline', event: anchor }
    await show(['SessionSummary'])
    expect(landings).toEqual([])
    // The history read to its end; the status read still pending.
    stream.syncState = 'complete'
    await show(['SessionSummary'])
    expect(landings).toEqual([])
    // The status read answers: the view has settled, and lands.
    client.setQueryData(sessionQueryKeys.activity(SESSION), FINISHED)
    await show(['SessionSummary'])
    expect(landings).toEqual([`scroll ${anchor}`, `focus ${anchor}`])
    // A read made again later lands nothing anew.
    await act(async () => client.removeQueries({ queryKey: sessionQueryKeys.activity(SESSION) }))
    await show(['SessionSummary'])
    client.setQueryData(sessionQueryKeys.activity(SESSION), FINISHED)
    await show(['SessionSummary'])
    expect(landings).toHaveLength(2)
  })

  // MUTATION TEST: drop historyLoaded from the route's settled and re-run --
  // the reading lands while the history still loads, the status and the
  // result having answered, and the rest of the history arriving after it
  // moves the reader.
  it('does not land while the history still loads, the status and the result answered', async () => {
    const log = twoTurns()
    seed(log)
    stream.syncState = 'syncing'
    const anchor = `step-${log.events.filter((e) => e.type === 'step_start')[1]?.id}`
    routeSearch.value = { reading: 'timeline', event: anchor }
    await show(['SessionSummary'])
    expect(findId(drawn.tree, anchor)).not.toBeNull()
    expect(landings).toEqual([])
    stream.syncState = 'complete'
    await show(['SessionSummary'])
    expect(landings).toEqual([`scroll ${anchor}`, `focus ${anchor}`])
  })

  // MUTATION TEST: leave a failed history out of the route's settled and
  // re-run -- a history whose read stopped short never lets the reading
  // land, though the status and the result answered.
  it('lands on what the history holds once its read stopped short, the status and the result answered', async () => {
    const log = twoTurns()
    seed(log)
    stream.syncState = 'failed'
    const anchor = `step-${log.events.filter((e) => e.type === 'step_start')[1]?.id}`
    routeSearch.value = { reading: 'timeline', event: anchor }
    await show(['SessionSummary'])
    expect(landings).toEqual([`scroll ${anchor}`, `focus ${anchor}`])
    expect(syncBanners()).toEqual(["The session's history could not be read in full"])
  })

  it('lands nothing for an event the history read does not hold, the banner saying the history could not be read in full', async () => {
    seed(twoTurns())
    stream.syncState = 'failed'
    routeSearch.value = { reading: 'timeline', event: 'step-9999' }
    await show(['SessionSummary'])
    expect(landings).toEqual([])
    expect(syncBanners()).toEqual(["The session's history could not be read in full"])
  })

  it('gives the focus back to a Summary line only once the view has settled', async () => {
    const log = twoTurns()
    seed(log)
    client.removeQueries({ queryKey: sessionQueryKeys.result(SESSION) })
    const anchor = `step-${log.events.filter((e) => e.type === 'step_start')[0]?.id}`
    routeSearch.value = { reading: 'summary', event: anchor }
    await show(['SessionTimelineBody'])
    expect(landings).toEqual([])
    client.setQueryData(sessionQueryKeys.result(SESSION), outcome())
    await show(['SessionTimelineBody'])
    expect(landings).toEqual([`scroll sum-${anchor}`, `focus sum-${anchor}`])
  })
})

/** The words of the sync and connection banners drawn over the reading. */
function syncBanners(): string[] {
  return nodesIn(drawn.tree, 'div')
    .filter((d) => typeof d.props.className === 'string' && d.props.className.split(' ').includes('sync-banner'))
    .map(textOf)
}

describe('a history whose read stopped short of its end, the route mounted', () => {
  // MUTATION TEST: hand the panel and the Summary no historyFailed, or draw
  // the Syncing banner for 'failed' too, and re-run -- the view says the
  // history is loading while nothing reads it.
  it('is said could not be read in full by the banner, the panel and the Summary, and nowhere said loading', async () => {
    seed(twoTurns())
    stream.syncState = 'failed'
    await show(['SessionTimelineBody'])
    const words = drawn.tree.map(textOf).join(' ')
    expect(syncBanners()).toEqual(["The session's history could not be read in full"])
    expect(words).toContain('History not read in full')
    // The banner, the panel's fact, and the Summary's cost and turns.
    expect(words.split("The session's history could not be read in full")).toHaveLength(5)
    expect(words).toContain("The session's history could not be read: nothing here says what waits on you.")
    expect(words).not.toContain('Syncing session history')
    expect(words).not.toContain('Loading history')
    expect(words).not.toContain("Reading the session's history")
    expect(nodesIn(drawn.tree, 'Composer')[0]?.props.historyLoading).toBe(false)
  })

  it('is said loading, and only loading, while a pass reads it', async () => {
    seed(twoTurns())
    stream.syncState = 'syncing'
    await show(['SessionTimelineBody'])
    const words = drawn.tree.map(textOf).join(' ')
    expect(syncBanners()).toEqual(['Syncing session history…'])
    expect(words).toContain('Loading history')
    expect(words).not.toContain('could not be read in full')
    expect(nodesIn(drawn.tree, 'Composer')[0]?.props.historyLoading).toBe(true)
  })
})
