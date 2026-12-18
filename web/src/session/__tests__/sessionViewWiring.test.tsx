// sessionViewWiring.test.tsx -- the Session view's route rendered whole
// (§12.2 item 1): the header's chip and the open session's row in the
// sessions list come from the status read, never from Session.status; the
// other rows keep the list's own chip; the state panel sits between the
// header and the conversation; Stop session shows in the rail while a turn
// is open, to a reader who may stop, and not once none is.
//
// The suite runs in plain Node (vitest.config.ts: no DOM). The route's own
// hooks are the real ones, against a QueryClient whose cache holds each
// read's answer; what a static render cannot have is replaced: the router
// (the route's params, and <Link>) and the session's WebSocket stream.
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'

import type { Member, Session, SessionActivity, SessionOutcome } from '@narvi/contracts/rest-dtos'

import { ApiError } from '../../api/http'
import { authQueryKeys, sessionListQueryKeys, sessionQueryKeys } from '../../api/queryKeys'
// Types only: the route's createFileRoute call needs the route tree's
// FileRoutesByPath, which only the app's own program includes otherwise.
import type {} from '../../routeTree.gen'
import { Route } from '../../routes/session/$sessionId'
import type { SessionStreamSnapshot } from '../../ws/sessionStream'
import type { EventEnvelope } from '../../ws/types'
import { activity, outcome, REVIEWED } from './fixtures/statePanel'

const SESSION = vi.hoisted(() => 'sess-open')

vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  const { createElement } = await import('react')
  return {
    ...actual,
    createFileRoute: () => (options: object) => ({ options, useParams: () => ({ sessionId: SESSION }) }),
    useParams: () => ({ sessionId: SESSION }),
    Link: ({ children, className }: { children?: ReactNode; className?: string }) => createElement('a', { className }, children),
  }
})

// The session's stream, connected, its history read to its end: no event,
// unless a test sets the events it holds.
const stream = vi.hoisted(() => ({ events: [] as EventEnvelope[] }))
vi.mock('../useSessionStream', async () => {
  const { initialSessionActivityState } = await import('../../ws/reducer')
  const snapshot = (): SessionStreamSnapshot => ({
    connectionStatus: 'open',
    syncState: 'complete',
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

function session(overrides: Partial<Session> = {}): Session {
  return {
    id: SESSION,
    title: 'Add retry with backoff',
    status: 'created',
    failureReason: null,
    archived: false,
    spawnSource: 'web',
    createdBy: 'u-ana',
    createdAt: '2026-12-18T14:02:00Z',
    updatedAt: '2026-12-18T14:02:00Z',
    repos: [{ name: 'acme/narvi', url: 'https://github.example/acme/narvi', branch: 'agent/backoff' }],
    sandboxStatus: null,
    buildModelId: null,
    buildEffort: null,
    runtime: 'pi',
    creator: { userId: 'u-ana', displayName: 'Ana Ruiz' },
    ...overrides,
  }
}

function member(role: Member['role'], id = 'u-ana'): Member {
  return { id, email: `${id}@acme.example`, displayName: id, role, disabled: false, createdAt: '2026-01-01T00:00:00Z', identities: [] }
}

const RUNNING = activity({ activity: 'running', settled: false, inFlightTurn: { turnId: 't1', state: 'processing', dispatchedAt: '2026-12-18T14:03:00Z' }, suggestedDelaySeconds: 5 })

interface Reads {
  session?: Session
  status?: SessionActivity | 'failed'
  result?: SessionOutcome
  me?: Member
  list?: Session[]
}

function render(reads: Reads): string {
  const client = new QueryClient()
  client.setQueryData(sessionQueryKeys.detail(SESSION), reads.session ?? session())
  if (reads.status === 'failed') {
    // A failed read after an earlier answer: the answer is still cached.
    client.setQueryData(sessionQueryKeys.activity(SESSION), activity({ activity: 'finished', lastRun: { turnId: 't0', outcome: 'completed', failureReason: null, finishedAt: null } }))
    client.getQueryCache().find({ queryKey: sessionQueryKeys.activity(SESSION) })?.setState({ status: 'error', error: new ApiError(500, 'internal error', null), errorUpdatedAt: Date.parse('2026-12-18T14:33:20Z'), fetchStatus: 'idle' })
  } else if (reads.status !== undefined) {
    client.setQueryData(sessionQueryKeys.activity(SESSION), reads.status)
  }
  if (reads.result !== undefined) client.setQueryData(sessionQueryKeys.result(SESSION), reads.result)
  if (reads.me !== undefined) client.setQueryData(authQueryKeys.me(), reads.me)
  if (reads.list !== undefined) client.setQueryData(sessionListQueryKeys.list('mine'), { sessions: reads.list })
  const Workspace = Route.options.component
  if (!Workspace) throw new Error('the session route has no component')
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <Workspace />
    </QueryClientProvider>,
  )
}

/** The header's chip: the first chip inside the header. */
function headerChipLabel(html: string): string | null {
  const head = /<header class="sess-head">([\s\S]*?)<\/header>/.exec(html)?.[1] ?? ''
  return /<span class="chip [a-z]+"><span class="dot"><\/span>([^<]*)<\/span>/.exec(head)?.[1] ?? null
}

/** Every chip's words, in document order. */
function chips(html: string): string[] {
  return [...html.matchAll(/<span class="chip [a-z]+"><span class="dot"><\/span>([^<]*)<\/span>/g)].map((m) => m[1] ?? '')
}

/** The rail's Session block. */
function railSession(html: string): string {
  return /<h3>Session<\/h3>([\s\S]*?)<\/aside>/.exec(html)?.[1] ?? ''
}

describe('the header chip, from the session activity alone', () => {
  // MUTATION TEST: give SessionHeader deriveStatusChip(session) and re-run
  // -- a first turn running reads created.
  it('a first turn running reads running, never created', () => {
    const html = render({ session: session({ status: 'created' }), status: RUNNING })
    expect(headerChipLabel(html)).toBe('running')
    expect(chips(html)).not.toContain('created')
  })

  it('a later turn running after a completed one reads running, never completed', () => {
    expect(headerChipLabel(render({ session: session({ status: 'completed' }), status: RUNNING }))).toBe('running')
  })

  it('a turn queued on a booting sandbox reads queued, the boot said in the panel', () => {
    const html = render({ session: session({ status: 'created' }), status: activity({ activity: 'queued', settled: false, pendingTurns: 1, sandboxStatus: 'booting', suggestedDelaySeconds: 10 }) })
    expect(headerChipLabel(html)).toBe('queued')
    expect(html).not.toContain('booting 3/4')
    expect(html).toContain('The sandbox is booting.')
  })

  it('a status read not yet answered claims no state, never Session.status', () => {
    const html = render({ session: session({ status: 'completed' }) })
    expect(headerChipLabel(html)).toBe('reading status')
    expect(chips(html)).not.toContain('completed')
  })

  it('a status read that failed claims no state, never the answer before it nor Session.status', () => {
    const html = render({ session: session({ status: 'completed' }), status: 'failed' })
    expect(headerChipLabel(html)).toBe('status not read')
    expect(html).toContain('State not available')
    expect(chips(html)).not.toContain('completed')
    expect(chips(html)).not.toContain('finished')
  })
})

describe("the sessions list: the open session's row shows the header's chip", () => {
  // MUTATION TEST: stop passing the header's chip to SessionSidebar and
  // re-run -- the open row reads Session.status, created.
  it("shows the header's chip on the open row while another row shows the list's own", () => {
    const other = session({ id: 'sess-other', title: 'Another session', status: 'active', sandboxStatus: 'booting' })
    const open = session({ status: 'created', sandboxStatus: 'ready' })
    const html = render({ status: RUNNING, list: [open, other] })
    const sidebar = /<nav class="sidebar"[^>]*>([\s\S]*?)<\/nav>/.exec(html)?.[1] ?? ''
    const rows = sidebar.split('<span class="t">').slice(1)
    const openRow = rows.find((r) => r.startsWith('Add retry with backoff')) ?? ''
    const otherRow = rows.find((r) => r.startsWith('Another session')) ?? ''
    expect(openRow).toContain('>running<')
    expect(openRow).not.toContain('>created<')
    expect(otherRow).toContain('>booting 3/4<')
  })
})

describe('the layout: the panel between the header and the conversation', () => {
  it('draws the header, then the panel, then the composer, and the rail in decision 71 order', () => {
    const html = render({ status: RUNNING, result: outcome({ activity: 'running' }), me: member('member') })
    const head = html.indexOf('class="sess-head"')
    const panel = html.indexOf('class="spanel"')
    const composer = html.indexOf('class="composer"')
    expect(head).toBeGreaterThan(-1)
    expect(panel).toBeGreaterThan(head)
    expect(composer).toBeGreaterThan(panel)
    const order = ['<h3>Result</h3>', '<h3>Cost</h3>', '<h3>Plan</h3>', '<h3>Turns</h3>', '<span class="rh">Sandbox</span>', 'Workflow runs →', '<h3>Session</h3>'].map((h) => html.indexOf(h))
    expect(order.every((i) => i > -1)).toBe(true)
    expect([...order].sort((a, b) => a - b)).toEqual(order)
  })

  it('names the creator in the rail, and leaves "started by" out when the session has none', () => {
    expect(railSession(render({ status: RUNNING }))).toContain('<dt>started by</dt><dd>Ana Ruiz</dd>')
    expect(railSession(render({ session: session({ createdBy: null, creator: null }), status: RUNNING }))).not.toContain('started by')
  })

  it("puts the composer's status line above its field, naming the open turn", () => {
    const html = render({ status: RUNNING, me: member('member') })
    const line = html.indexOf('class="cstat"')
    expect(line).toBeGreaterThan(-1)
    expect(line).toBeLessThan(html.indexOf('<textarea'))
    expect(html).toContain('The open turn is open: Send unlocks when it ends')
  })
})

describe('Stop session in the rail (decision 68)', () => {
  it('shows while a turn is open, to the member who started a session that reviews nothing, asking first', () => {
    const rail = railSession(render({ status: RUNNING, result: outcome({ activity: 'running' }), me: member('member') }))
    expect(rail).toContain('Stop session')
    expect(rail).toContain('Asks first: it also stops every session this one started.')
  })

  it('shows while a turn is queued too', () => {
    const queued = activity({ activity: 'queued', settled: false, pendingTurns: 1, suggestedDelaySeconds: 10 })
    expect(railSession(render({ status: queued, result: outcome({ activity: 'queued' }), me: member('member') }))).toContain('Stop session')
  })

  it('is absent from the rail and the panel once no turn is open', () => {
    const finished = activity({ activity: 'finished', lastRun: { turnId: 't1', outcome: 'completed', failureReason: null, finishedAt: '2026-12-18T14:10:00Z' } })
    const html = render({ status: finished, result: outcome(), me: member('admin', 'u-maya') })
    expect(html).not.toContain('Stop session')
  })

  it("is absent for a member on a pull request's review session, and while the result read has not answered", () => {
    expect(railSession(render({ status: RUNNING, result: outcome({ activity: 'running', reviewedPullRequest: REVIEWED }), me: member('member') }))).not.toContain('Stop session')
    expect(railSession(render({ status: RUNNING, me: member('member') }))).not.toContain('Stop session')
  })

  it("shows to a maintainer and an administrator on a pull request's review session", () => {
    for (const reader of [member('maintainer', 'u-sam'), member('admin', 'u-maya')]) {
      expect(railSession(render({ status: RUNNING, result: outcome({ activity: 'running', reviewedPullRequest: REVIEWED }), me: reader }))).toContain('Stop session')
    }
  })

  it('is absent for a viewer and for a member on a session another member started', () => {
    expect(railSession(render({ status: RUNNING, result: outcome({ activity: 'running' }), me: member('viewer', 'u-lea') }))).not.toContain('Stop session')
    expect(railSession(render({ status: RUNNING, result: outcome({ activity: 'running' }), me: member('member', 'u-kofi') }))).not.toContain('Stop session')
  })

  it('is absent while the status read has not said a turn is open', () => {
    expect(railSession(render({ result: outcome(), me: member('admin', 'u-maya') }))).not.toContain('Stop session')
  })
})

afterEach(() => {
  stream.events = []
  vi.useRealTimers()
})

describe('one session at a time: the view is mounted afresh for each', () => {
  // MUTATION TEST: render SessionWorkspaceOf without its key and re-run --
  // the element carries no key, and a move to another session would keep
  // this one's confirmation, stop answer and action in flight.
  it('keys the workspace by the session id', () => {
    const Workspace = Route.options.component as () => { key: string | null }
    expect(Workspace().key).toBe(SESSION)
  })
})

const failedTurnEvents = (): EventEnvelope[] => [
  { id: 1, type: 'tool_call', payload: { messageId: 'm1', callId: 'c1', toolName: 'read', input: {} }, createdAt: '2026-12-18T14:00:00Z' },
  { id: 2, type: 'execution_complete', payload: { messageId: 'm2', outcome: 'failed', reason: 'timeout' }, createdAt: '2026-12-18T14:01:00Z' },
]
const FAILED = activity({ activity: 'finished', lastRun: { turnId: 't1', outcome: 'failed', failureReason: 'timeout', finishedAt: '2026-12-18T14:01:00Z' } })

/** The failed turn's card, in the timeline. */
function card(html: string): string {
  return /<div class="card failcard">([\s\S]*?)<\/div><\/div><\/div>/.exec(html)?.[1] ?? /<div class="card failcard">([\s\S]*)/.exec(html)?.[1] ?? ''
}

describe("the failed turn's card offers Resume by the rule of POST /turns, as the panel does", () => {
  // MUTATION TEST: offer Resume on the card whatever resume.allowed says and
  // re-run -- a viewer and another member get Resume.
  it.each([
    ['a viewer', member('viewer', 'u-lea'), false, 'You can read this session. Ana Ruiz, who started it, members who joined it, maintainers and admins may resume it.'],
    ['a member who did not start it', member('member', 'u-kofi'), false, 'Who may resume: Ana Ruiz, who started it, members who joined it, maintainers and admins; this view offers it to the member who started it'],
    ['the member who started it', member('member'), true, null],
    ['a maintainer', member('maintainer', 'u-sam'), true, null],
  ] as const)('%s', (_who, reader, offered, line) => {
    stream.events = failedTurnEvents()
    const html = render({ status: FAILED, result: outcome(), me: reader })
    const failcard = card(html)
    expect(failcard).toContain('This turn ran out of time')
    expect(failcard.includes('Resume turn')).toBe(offered)
    if (line !== null) expect(failcard.replace(/&#x27;/g, "'")).toContain(line)
  })
})

/** The composer, from its status line to its Send. */
function composer(html: string): string {
  return /<div class="composer">([\s\S]*)$/.exec(html)?.[1] ?? ''
}

describe("the composer's Send follows the rule of POST /turns: a viewer and another member send nothing", () => {
  it.each([
    ['a viewer', member('viewer', 'u-lea'), false, 'You can read this session. Ana Ruiz, who started it, members who joined it, maintainers and admins may write to it.'],
    ['a member who did not start it', member('member', 'u-kofi'), false, 'Who may write: Ana Ruiz, who started it, members who joined it, maintainers and admins; this view offers it to the member who started it'],
    ['the member who started it', member('member'), true, null],
    ['an administrator', member('admin', 'u-maya'), true, null],
  ] as const)('%s', (_who, reader, may, line) => {
    const html = composer(render({ status: COMPLETED_RUN, result: outcome(), me: reader }))
    // The field and Attach are closed to a reader who may not write; Send,
    // empty here for every reader, follows the one can-submit predicate.
    expect(/<textarea[^>]*disabled=""/.test(html)).toBe(!may)
    expect(/<button[^>]*disabled=""[^>]*aria-label="Attach a file"/.test(html)).toBe(!may)
    if (line !== null) expect(html.replace(/&#x27;/g, "'")).toContain(line)
    else expect(html).not.toContain('may write to it')
  })

  it('Send stays locked while the log shows a turn open, whatever an earlier status answer says', () => {
    stream.events = [{ id: 1, type: 'tool_call', payload: { messageId: 'm1', callId: 'c1', toolName: 'read', input: {} }, createdAt: '2026-12-18T14:00:00Z' }]
    const html = composer(render({ status: COMPLETED_RUN, result: outcome(), me: member('member') }))
    expect(html).toContain('A turn is open: Send unlocks when it ends')
  })
})

const COMPLETED_RUN = activity({ activity: 'finished', lastRun: { turnId: 't1', outcome: 'completed', failureReason: null, finishedAt: '2026-12-18T14:01:00Z' } })

describe('a heartbeat is not progress: No recent event shows while the sandbox still beats (a default)', () => {
  // MUTATION TEST: count the heartbeat in lastProgressEvent and re-run --
  // 90 s of heartbeats keep the panel Live, with no Stop.
  it('90 s of heartbeats alone on an open turn show No recent event and Stop session', () => {
    vi.useFakeTimers()
    vi.setSystemTime(Date.parse('2026-12-18T14:31:31Z'))
    stream.events = [
      { id: 1, type: 'tool_call', payload: { messageId: 'm1', callId: 'c1', toolName: 'bash', input: { command: 'go test ./...' } }, createdAt: '2026-12-18T14:30:00Z' },
      { id: 2, type: 'heartbeat', payload: { gen: 1 }, createdAt: '2026-12-18T14:30:30Z' },
      { id: 3, type: 'heartbeat', payload: { gen: 1 }, createdAt: '2026-12-18T14:31:00Z' },
      { id: 4, type: 'heartbeat', payload: { gen: 1 }, createdAt: '2026-12-18T14:31:30Z' },
    ]
    const running = activity({ activity: 'running', settled: false, inFlightTurn: { turnId: 't1', state: 'processing', dispatchedAt: '2026-12-18T14:30:00Z' }, observedAt: '2026-12-18T14:31:31Z', suggestedDelaySeconds: 5 })
    const html = render({ status: running, result: outcome({ activity: 'running' }), me: member('member') })
    const panel = /<section class="spanel"[\s\S]*?<\/section>/.exec(html)?.[0] ?? ''
    expect(panel).toContain('No recent event')
    expect(panel).toContain('Call sent ')
    expect(panel).toContain('Stop session')
    expect(panel).not.toContain('heartbeat')
  })
})

describe('a turn just sent is not quiet before any read says when it began', () => {
  // MUTATION TEST: count the quiet from the log's last event alone and
  // re-run -- a turn queued a moment ago reads "No recent event" with Stop.
  it('a queued turn the turns read does not hold yet, after an event of hours ago, reads queued, not quiet', () => {
    vi.useFakeTimers()
    vi.setSystemTime(Date.parse('2026-12-18T18:00:00Z'))
    stream.events = [{ id: 1, type: 'execution_complete', payload: { messageId: 'm1', outcome: 'completed', reason: null }, createdAt: '2026-12-18T14:00:00Z' }]
    const queued = activity({ activity: 'queued', settled: false, pendingTurns: 1, observedAt: '2026-12-18T18:00:00Z', suggestedDelaySeconds: 10 })
    const html = render({ status: queued, result: outcome({ activity: 'queued' }), me: member('member') })
    const panel = /<section class="spanel"[\s\S]*?<\/section>/.exec(html)?.[0] ?? ''
    expect(panel).toContain('Queued, not started')
    expect(panel).not.toContain('No recent event')
    expect(panel).not.toContain('Stop session')
  })
})

describe('the queued turn named by its rank in the turns read', () => {
  it('names a queued turn the turns read holds, in the panel and the composer', () => {
    vi.useFakeTimers()
    vi.setSystemTime(Date.parse('2026-12-18T14:05:10Z'))
    const client = new QueryClient()
    client.setQueryData(sessionQueryKeys.detail(SESSION), session())
    client.setQueryData(authQueryKeys.me(), member('member'))
    client.setQueryData(sessionQueryKeys.activity(SESSION), activity({ activity: 'queued', settled: false, pendingTurns: 1, observedAt: '2026-12-18T14:05:10Z', suggestedDelaySeconds: 10 }))
    client.setQueryData(sessionQueryKeys.turns(SESSION), {
      turns: [
        { id: 't1', status: 'completed', createdAt: '2026-12-18T14:00:00Z', dispatchedAt: '2026-12-18T14:00:01Z', dispatchedMessageId: 'p1', modelId: null, effort: null, planMode: false, runtimeName: 'pi', runtimeVersion: '1.8.0' },
        { id: 't2', status: 'pending', createdAt: '2026-12-18T14:05:00Z', dispatchedAt: null, dispatchedMessageId: null, modelId: null, effort: null, planMode: false, runtimeName: null, runtimeVersion: null },
      ],
      truncated: false,
    })
    const Workspace = Route.options.component
    if (!Workspace) throw new Error('the session route has no component')
    const html = renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <Workspace />
      </QueryClientProvider>,
    )
    expect(html).toContain('Turn 2 is queued, not started')
    expect(html).toContain('Turn 2 is queued: Send unlocks when it ends')
  })
})
