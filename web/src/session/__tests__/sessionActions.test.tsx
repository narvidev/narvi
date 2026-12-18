// sessionActions.test.tsx -- every action on a session, wherever it is sent
// (the composer, the failed turn's card, the panel, the rail), is read back
// through the one path: from its send until a read after it answers, the
// view presents no earlier answer as the session's state (§12.2 item 1,
// technical plan §43.20). Stop session asks first on each of its buttons,
// and sends once. Each action's state belongs to the session it was asked
// on. Hooks mount with react-dom's client renderer under fake timers; views
// are clicked without a DOM (fixtures/headless.tsx).
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

vi.hoisted(() => {
  // TanStack Query decides once, as it loads, whether it runs on a server
  // (no window), where it never polls: a window is set before it loads.
  const g = globalThis as { window?: object }
  g.window ??= { addEventListener() {}, removeEventListener() {} }
})

import { act, useEffect, type ReactNode } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { notifyManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'

import type * as Endpoints from '../../api/endpoints'
import type * as ReactRouter from '@tanstack/react-router'
import type { CreateTurnResponse, StopSessionResponse } from '@narvi/contracts/rest-dtos'
import { approvePlan, createTurn, decideWorkflowStep, getSessionActivity, getSessionResult, retriggerReview, stopSession } from '../../api/endpoints'
import { ApiError } from '../../api/http'
import { sessionQueryKeys } from '../../api/queryKeys'
import { DecisionInboxRow } from '../DecisionInboxView'
import { ApprovalBar } from '../PlanModeView'
import { DecisionGate } from '../WorkflowRunsView'
import { headerChip } from '../sessionStatus'
import { StatePanelView, StopConfirm, StopSessionControl } from '../StatePanel'
import { derivePanel } from '../statePanelModel'
import { Timeline } from '../Timeline'
import { buildTimelineModel } from '../timelineModel'
import { errorText, useResume, useRetriggerReview, useSendTurn, useStopSession, usePanelActions, type PanelActionsState, type ResumeState, type SendTurnState, type StopSessionState } from '../useSessionActions'
import { REQUEST_TIMEOUT_MS, useSessionReads, type SessionActionMark, type SessionReads } from '../useSessionReads'
import { activity, outcome, QUIET_FOR_PANEL } from './fixtures/statePanel'
import { buttonNamed, click, headlessContainer, nodesIn, resolve, type Resolved } from './fixtures/headless'

vi.mock('../../api/endpoints', async (importOriginal) => {
  const actual = await importOriginal<typeof Endpoints>()
  return {
    ...actual,
    getSessionActivity: vi.fn(),
    getSessionResult: vi.fn(),
    stopSession: vi.fn(),
    createTurn: vi.fn(),
    approvePlan: vi.fn(),
    decideWorkflowStep: vi.fn(),
    retriggerReview: vi.fn(),
    listSessionTurns: vi.fn(() => new Promise(() => {})),
  }
})

// A link renders as a bare anchor: the views clicked here have no router.
vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  const { createElement } = await import('react')
  return { ...actual, Link: ({ children }: { children?: ReactNode }) => createElement('a', null, children) }
})

const A = 'sess-a'
const B = 'sess-b'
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
  for (const fn of [getSessionActivity, getSessionResult, stopSession, createTurn, approvePlan, decideWorkflowStep, retriggerReview]) vi.mocked(fn).mockReset()
  vi.mocked(getSessionResult).mockResolvedValue(outcome({ suggestedDelaySeconds: 300 }))
})

afterEach(async () => {
  await act(async () => root.unmount())
  client.clear()
  delete host.window
  delete host.IS_REACT_ACT_ENVIRONMENT
  vi.useRealTimers()
})

async function advance(ms: number): Promise<void> {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms)
  })
}

async function show(node: ReactNode): Promise<void> {
  await act(async () => {
    root.render(<QueryClientProvider client={client}>{node}</QueryClientProvider>)
  })
  await advance(0)
}

/** A promise the test settles when it chooses: an action still in flight until then. */
function deferred<T>(): { promise: Promise<T>; resolve: (v: T) => void; reject: (e: unknown) => void } {
  let resolve!: (v: T) => void
  let reject!: (e: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

// What each probe's hooks answered at their latest render, kept by an effect.
type Seen = { reads?: SessionReads; send?: SendTurnState; resume?: ResumeState; stop?: StopSessionState; actions?: PanelActionsState; tree?: Resolved[] }
const seen: Seen = {}
function useSeen<K extends keyof Seen>(key: K, value: Seen[K]): void {
  useEffect(() => {
    seen[key] = value
  })
}
function latest<K extends keyof Seen>(key: K): NonNullable<Seen[K]> {
  const value = seen[key]
  if (value === undefined) throw new Error(`no ${key} rendered yet`)
  return value as NonNullable<Seen[K]>
}

const RUNNING = activity({ activity: 'running', settled: false, inFlightTurn: { turnId: 't2', state: 'processing', dispatchedAt: '2026-12-18T14:41:00Z' }, suggestedDelaySeconds: 300 })
const COMPLETED = activity({ activity: 'finished', lastRun: { turnId: 't1', outcome: 'completed', failureReason: null, finishedAt: '2026-12-18T14:30:00Z' }, suggestedDelaySeconds: 300 })
const statusReads = () => vi.mocked(getSessionActivity).mock.calls.length
const resultReads = () => vi.mocked(getSessionResult).mock.calls.length

describe('the composer\'s Send is read back as every action is', () => {
  function SendProbe() {
    useSeen('reads', useSessionReads(A, 1, true))
    useSeen('send', useSendTurn(A))
    return null
  }

  // MUTATION TEST: drop startSessionAction and settleSessionAction from
  // useSendTurn and re-run -- the chip keeps saying completed after Send.
  it('presents no earlier answer from Send until a read after it answers, then the new state', async () => {
    vi.mocked(getSessionActivity).mockResolvedValueOnce(COMPLETED).mockResolvedValue(RUNNING)
    const sent = deferred<CreateTurnResponse>()
    vi.mocked(createTurn).mockReturnValue(sent.promise)
    await show(<SendProbe />)
    expect(headerChip(latest('reads').status).label).toBe('completed')
    const before = { status: statusReads(), result: resultReads() }
    const onSent = vi.fn()
    await act(async () => latest('send').send({ prompt: 'Add a test', modelId: null, effort: null, planMode: false }, onSent))
    await advance(0)
    // In flight: the earlier answer is not the session's state.
    expect(latest('reads').status.state).toBe('pending')
    expect(headerChip(latest('reads').status).label).toBe('reading status')
    expect(latest('reads').awaitingAction).toBe(true)
    sent.resolve({ id: 't2', status: 'pending' } as CreateTurnResponse)
    await advance(0)
    await advance(0)
    expect(onSent).toHaveBeenCalledTimes(1)
    expect(statusReads()).toBe(before.status + 1)
    expect(resultReads()).toBe(before.result + 1)
    expect(headerChip(latest('reads').status).label).toBe('running')
    expect(latest('reads').awaitingAction).toBe(false)
  })

  it('a refused Send is said with the server\'s text, and the session read again', async () => {
    vi.mocked(getSessionActivity).mockResolvedValue(COMPLETED)
    vi.mocked(createTurn).mockRejectedValue(new ApiError(409, 'a turn is already pending, dispatched, or processing for this session', null))
    await show(<SendProbe />)
    const before = statusReads()
    await act(async () => latest('send').send({ prompt: 'x', modelId: null, effort: null, planMode: false }, () => {}))
    await advance(0)
    await advance(0)
    expect(latest('send').refusal).toBe('Refused: a turn is already pending, dispatched, or processing for this session')
    expect(statusReads()).toBe(before + 1)
    expect(latest('reads').status.state).toBe('answered')
  })
})

describe("the failed turn's card's Resume is read back as the panel's is", () => {
  const failedTurn = buildTimelineModel([
    { id: 1, type: 'tool_call', payload: { messageId: 'm1', callId: 'c1', toolName: 'read', input: {} }, createdAt: '2026-12-18T14:00:00Z' },
    { id: 2, type: 'execution_complete', payload: { messageId: 'm2', outcome: 'failed', reason: 'timeout' }, createdAt: '2026-12-18T14:01:00Z' },
  ]).turns

  // The timeline resolved inline in the probe's own render, so its card's
  // hooks are the probe's, and its Resume is clicked through its real onClick.
  function CardProbe() {
    useSeen('reads', useSessionReads(A, 1, true))
    const tree = resolve(<Timeline sessionId={A} turns={failedTurn} resume={{ allowed: true, who: null }} />)
    useSeen('tree', tree)
    return null
  }

  // MUTATION TEST: give FailureCard its own createTurn mutation again, with
  // no mark, and re-run -- the earlier answer stays the state after Resume.
  it("Resume on the card marks the session and reads it back", async () => {
    vi.mocked(getSessionActivity).mockResolvedValueOnce(activity({ activity: 'finished', lastRun: { turnId: 't1', outcome: 'failed', failureReason: 'timeout', finishedAt: null } })).mockResolvedValue(RUNNING)
    const sent = deferred<CreateTurnResponse>()
    vi.mocked(createTurn).mockReturnValue(sent.promise)
    await show(<CardProbe />)
    expect(headerChip(latest('reads').status).label).toBe('failed · timeout')
    await act(async () => click(buttonNamed(latest('tree'), 'Resume turn')))
    await advance(0)
    expect(createTurn).toHaveBeenCalledTimes(1)
    expect(headerChip(latest('reads').status).label).toBe('reading status')
    sent.resolve({ id: 't2', status: 'pending' } as CreateTurnResponse)
    await advance(0)
    await advance(0)
    expect(headerChip(latest('reads').status).label).toBe('running')
  })

  it('a refused Resume shows the server\'s text on the card, never "Resume failed"', async () => {
    vi.mocked(getSessionActivity).mockResolvedValue(COMPLETED)
    vi.mocked(createTurn).mockRejectedValue(new ApiError(403, 'not authorized to perform this action', null))
    await show(<CardProbe />)
    await act(async () => click(buttonNamed(latest('tree'), 'Resume turn')))
    await advance(0)
    await advance(0)
    const alerts = nodesIn(latest('tree'), 'p').filter((p) => p.props.role === 'alert')
    expect(alerts.map((p) => p.children.join(''))).toEqual(['Refused: not authorized to perform this action'])
  })
})

describe('Stop session asks first, on each of its buttons, and sends once', () => {
  const quiet = derivePanel(QUIET_FOR_PANEL)
  const IDLE: PanelActionsState = { pending: false, refusal: null, approve: () => {}, resume: () => {} }
  const OPAQUE = new Set<unknown>([StopConfirm])

  function PanelDriver() {
    const stop = useStopSession(A)
    useSeen('stop', stop)
    useSeen('tree', resolve(<StatePanelView sessionId={A} model={quiet} targets={{ liveTurnId: null, openCallId: null, failureId: null, planId: null }} actions={IDLE} stop={stop} onReadAgain={() => {}} />, OPAQUE))
    return null
  }
  function RailDriver() {
    const stop = useStopSession(A)
    useSeen('stop', stop)
    useSeen('tree', resolve(<StopSessionControl stop={stop} />, OPAQUE))
    return null
  }

  const answer: StopSessionResponse = { sessionId: A, requestedAt: '2026-12-18T14:40:00Z', reachedSessionIds: [A], openTurns: 1 }

  // MUTATION TEST: make the panel's (or the rail's) Stop session button call
  // stop.confirm and re-run -- the stop is sent before any confirmation.
  it.each([
    ['the panel', PanelDriver],
    ['the rail', RailDriver],
  ])("%s's Stop session opens the confirmation and sends nothing; confirming sends one request", async (_where, Driver) => {
    vi.mocked(getSessionActivity).mockResolvedValue(RUNNING)
    vi.mocked(stopSession).mockResolvedValue(answer)
    await show(<Driver />)
    expect(nodesIn(latest('tree'), 'StopConfirm')).toHaveLength(0)
    await act(async () => click(buttonNamed(latest('tree'), 'Stop session')))
    await advance(0)
    expect(stopSession).not.toHaveBeenCalled()
    const confirm = nodesIn(latest('tree'), 'StopConfirm')
    expect(confirm).toHaveLength(1)
    const onConfirm = confirm[0]?.props.onConfirm
    if (typeof onConfirm !== 'function') throw new Error('the confirmation has no onConfirm')
    await act(async () => onConfirm())
    await advance(0)
    expect(stopSession).toHaveBeenCalledTimes(1)
    expect(stopSession).toHaveBeenCalledWith(A, expect.anything())
  })

  it.each([
    ['the panel', PanelDriver],
    ['the rail', RailDriver],
  ])("%s's confirmation, cancelled, sends nothing and gives the button back", async (_where, Driver) => {
    vi.mocked(getSessionActivity).mockResolvedValue(RUNNING)
    await show(<Driver />)
    await act(async () => click(buttonNamed(latest('tree'), 'Stop session')))
    await advance(0)
    const onCancel = nodesIn(latest('tree'), 'StopConfirm')[0]?.props.onCancel
    if (typeof onCancel !== 'function') throw new Error('the confirmation has no onCancel')
    await act(async () => onCancel())
    await advance(0)
    expect(nodesIn(latest('tree'), 'StopConfirm')).toHaveLength(0)
    expect(buttonNamed(latest('tree'), 'Stop session')).toBeDefined()
    expect(stopSession).not.toHaveBeenCalled()
  })

  // MUTATION TEST: drop the in-flight guard from confirm and re-run -- two
  // clicks send two requests.
  it('two confirmations in a row send one request', async () => {
    vi.mocked(getSessionActivity).mockResolvedValue(RUNNING)
    const sent = deferred<StopSessionResponse>()
    vi.mocked(stopSession).mockReturnValue(sent.promise)
    await show(<RailDriver />)
    await act(async () => latest('stop').ask('rail'))
    await act(async () => {
      latest('stop').confirm()
      latest('stop').confirm()
    })
    await advance(0)
    expect(stopSession).toHaveBeenCalledTimes(1)
    sent.resolve(answer)
    await advance(0)
    expect(latest('stop').reached).toBe(1)
  })
})

describe("an action's state belongs to the session it was asked on", () => {
  function SwitchProbe({ sessionId }: { sessionId: string }) {
    useSeen('stop', useStopSession(sessionId))
    useSeen('actions', usePanelActions(sessionId))
    useSeen('resume', useResume(sessionId))
    useSeen('send', useSendTurn(sessionId))
    return null
  }

  // MUTATION TEST: key the stop's confirmation on nothing (a plain state)
  // and re-run -- A's open confirmation opens on B.
  it('a confirmation open on A is not open on B, and is again on A', async () => {
    await show(<SwitchProbe sessionId={A} />)
    await act(async () => latest('stop').ask('panel'))
    expect(latest('stop').confirming).toBe('panel')
    await show(<SwitchProbe sessionId={B} />)
    expect(latest('stop').confirming).toBeNull()
    expect(latest('stop').askedAt).toBeNull()
  })

  it("a stop done on A says nothing on B", async () => {
    vi.mocked(stopSession).mockResolvedValue({ sessionId: A, requestedAt: '2026-12-18T14:40:00Z', reachedSessionIds: [A, 'child'], openTurns: 1 })
    await show(<SwitchProbe sessionId={A} />)
    await act(async () => latest('stop').ask('rail'))
    await act(async () => latest('stop').confirm())
    await advance(0)
    expect(latest('stop').reached).toBe(2)
    await show(<SwitchProbe sessionId={B} />)
    expect(latest('stop').reached).toBeNull()
    expect(latest('stop').refusal).toBeNull()
    expect(latest('stop').pending).toBe(false)
  })

  it('an action in flight on A is not in flight on B, nor its refusal shown there', async () => {
    const sent = deferred<CreateTurnResponse>()
    vi.mocked(createTurn).mockReturnValue(sent.promise)
    await show(<SwitchProbe sessionId={A} />)
    await act(async () => latest('resume').resume())
    await act(async () => latest('send').send({ prompt: 'x', modelId: null, effort: null, planMode: false }, () => {}))
    await advance(0)
    expect(latest('resume').pending).toBe(true)
    expect(latest('send').pending).toBe(true)
    await show(<SwitchProbe sessionId={B} />)
    expect(latest('resume').pending).toBe(false)
    expect(latest('actions').pending).toBe(false)
    expect(latest('send').pending).toBe(false)
    sent.reject(new ApiError(409, 'a turn is already pending, dispatched, or processing for this session', null))
    await advance(0)
    expect(latest('resume').refusal).toBeNull()
    expect(latest('send').refusal).toBeNull()
    expect(latest('actions').refusal).toBeNull()
  })
})

describe('errorText -- only a 403 and a 409 are refusals', () => {
  it.each([
    [403, 'not authorized to perform this action', 'Refused: not authorized to perform this action'],
    [409, 'a turn is already pending', 'Refused: a turn is already pending'],
    [500, 'the session was stopped, but not every session it started could be reached: repeat the request', 'the session was stopped, but not every session it started could be reached: repeat the request'],
    [404, 'session not found', 'session not found'],
  ])('a %i reads as the server wrote it', (status, message, text) => {
    expect(errorText(new ApiError(status, message, null))).toBe(text)
  })

  it('a request that never reached the server says it was not sent', () => {
    expect(errorText(new TypeError('Failed to fetch'))).toBe('Not sent: Failed to fetch')
  })
})

describe('the mark: no earlier answer is the state until a read after the action answers', () => {
  function MarkProbe() {
    useSeen('reads', useSessionReads(A, 1, true))
    useSeen('send', useSendTurn(A))
    return null
  }

  // MUTATION TEST: ignore the mark's inFlight and re-run -- an answer that
  // lands while the action is in flight is shown as the state.
  it('an answer that lands while the action is in flight is not the state', async () => {
    vi.mocked(getSessionActivity).mockResolvedValueOnce(activity({ ...COMPLETED, suggestedDelaySeconds: 2 })).mockResolvedValue(activity({ ...COMPLETED, suggestedDelaySeconds: 2 }))
    vi.mocked(createTurn).mockReturnValue(new Promise(() => {}))
    await show(<MarkProbe />)
    await act(async () => latest('send').send({ prompt: 'x', modelId: null, effort: null, planMode: false }, () => {}))
    await advance(0)
    const before = statusReads()
    await advance(2_000)
    await advance(0)
    expect(statusReads()).toBeGreaterThan(before)
    // Rendered again with that answer in the cache: still not the state.
    await show(<MarkProbe />)
    expect(latest('reads').status.state).toBe('pending')
  })

  // MUTATION TEST: compare the answers with < instead of <= and re-run --
  // the answer from before the action is shown once it settles.
  it('once the action answers, the state waits for the read made after it', async () => {
    const reread = deferred<ReturnType<typeof activity>>()
    vi.mocked(getSessionActivity).mockResolvedValueOnce(COMPLETED).mockReturnValueOnce(reread.promise)
    vi.mocked(createTurn).mockResolvedValue({ id: 't2', status: 'pending' } as CreateTurnResponse)
    await show(<MarkProbe />)
    await act(async () => latest('send').send({ prompt: 'x', modelId: null, effort: null, planMode: false }, () => {}))
    await advance(0)
    await advance(0)
    expect(latest('reads').status.state).toBe('pending')
    reread.resolve(RUNNING)
    await advance(0)
    expect(headerChip(latest('reads').status).label).toBe('running')
  })

  // MUTATION TEST: never hold the result during the action and re-run --
  // the result read before it stays the answer, and a member's Stop with it.
  it('the result is held too, so whether the session reviews a pull request is not taken from before the action', async () => {
    vi.mocked(getSessionActivity).mockResolvedValue(COMPLETED)
    vi.mocked(createTurn).mockReturnValue(new Promise(() => {}))
    await show(<MarkProbe />)
    expect(latest('reads').result.state).toBe('answered')
    await act(async () => latest('send').send({ prompt: 'x', modelId: null, effort: null, planMode: false }, () => {}))
    await advance(0)
    expect(latest('reads').result.state).toBe('pending')
  })
})

describe('every site that acts on a session marks it, from the send to the answer', () => {
  const markOf = () => client.getQueryData<SessionActionMark>(sessionQueryKeys.action(A)) ?? null
  const plan = { id: 'p2', sessionId: A, version: 2, status: 'awaiting_approval', planModelId: null, createdAt: '2026-12-18T14:00:00Z', decidedAt: null, decidedBy: null, content: 'A plan.', structured: null, cut: null } as const
  const stepRun = { id: 'sr1', workflowRunId: 'run1', stepDefinitionId: 'step-a', turnId: null, status: 'awaiting_decision', outcomeStatus: null, outcomeSummary: null, decision: null, decidedAt: null, decidedBy: null, createdAt: '2026-12-18T14:00:00Z', finishedAt: null, modelId: null, costUsd: null } as const
  const inboxItem = {
    kind: 'needs_attention', heldByFreeze: false, heldModelId: null, heldReason: null, title: 'A failed session', enteredQueueAt: '2026-12-18T14:00:00Z', ageSeconds: 60, stale: false,
    repoFullName: null, prNumber: null, htmlUrl: null, headSha: null, provenanceKind: null, provenanceRepoFullName: null, provenancePattern: null, riskLabel: null, ciGreen: null, findings: null,
    isHandoff: null, hasApprovingReview: null, hasChangesRequested: null, verdictId: null, acceptanceId: null, acceptanceJustification: null, acceptanceMergeable: null, acceptanceMergeBlockedReason: null,
    acceptedAt: null, acceptedBy: null, isRelease: null, manifestFindingsCount: null, manifestCoveragePartial: null, aggregateReviewTriggered: null, planId: null, planCutKept: null, planCutTotal: null,
    sessionId: A, failureReason: 'timeout', automationId: null, artifactSummary: null, outboxId: null, outboxKind: null, lastError: null,
  } as const

  function SiteDriver({ site }: { site: ReactNode }) {
    useSeen('tree', resolve(site))
    return null
  }
  function RerunProbe() {
    const rerun = useRetriggerReview(A)
    useSeen('tree', [{ tag: 'button', props: { onClick: () => rerun.mutate() }, children: ['Re-run review'] }])
    return null
  }
  function PanelApproveProbe() {
    const actions = usePanelActions(A)
    useSeen('tree', [{ tag: 'button', props: { onClick: () => actions.approve('p2') }, children: ['Approve & build'] }])
    return null
  }

  // MUTATION TEST: drop the mark from any one site (the plan's Approve &
  // build, the runs' Approve, the inbox's Resume, the review's re-run, the
  // panel's Approve & build) and re-run -- its case finds no mark in flight.
  it.each([
    ["the plan view's Approve & build", () => <SiteDriver site={<ApprovalBar sessionId={A} plan={plan as never} canAct />} />, 'Approve & build', approvePlan],
    ["the runs view's Approve", () => <SiteDriver site={<DecisionGate sessionId={A} runId="run1" stepRun={stepRun as never} canAct />} />, 'Approve', decideWorkflowStep],
    ["the decision inbox's Resume", () => <SiteDriver site={<DecisionInboxRow item={inboxItem as never} canMerge={false} lead />} />, 'Resume', createTurn],
    ["the review's re-run", () => <RerunProbe />, 'Re-run review', retriggerReview],
    ["the panel's Approve & build", () => <PanelApproveProbe />, 'Approve & build', approvePlan],
  ] as const)('%s', async (_site, Probe, label, endpoint) => {
    vi.mocked(getSessionActivity).mockResolvedValue(COMPLETED)
    const sent = deferred<never>()
    vi.mocked(endpoint).mockReturnValue(sent.promise)
    await show(<Probe />)
    const reads = statusReads()
    await act(async () => click(buttonNamed(latest('tree'), label)))
    await advance(0)
    expect(endpoint).toHaveBeenCalledTimes(1)
    expect(markOf()?.inFlight).toBe(1)
    sent.reject(new ApiError(409, 'refused', null))
    await advance(0)
    expect(markOf()?.inFlight).toBe(0)
    expect(statusReads()).toBeGreaterThanOrEqual(reads)
  })
})

describe('a request with no answer is given up after a named delay', () => {
  function TimeoutProbe() {
    useSeen('reads', useSessionReads(A, 1, true))
    useSeen('send', useSendTurn(A))
    return null
  }

  // MUTATION TEST: drop withinTimeout from the status read and re-run --
  // a read that never answers reads "reading status" for good.
  it('a status read that never answers is said as failed after REQUEST_TIMEOUT_MS, and Read again reads it again', async () => {
    vi.mocked(getSessionActivity).mockReturnValueOnce(new Promise(() => {})).mockResolvedValue(COMPLETED)
    await show(<TimeoutProbe />)
    expect(latest('reads').status.state).toBe('pending')
    await advance(REQUEST_TIMEOUT_MS - 1)
    expect(latest('reads').status.state).toBe('pending')
    await advance(1)
    await advance(0)
    // The read is given up as failed; the view's next render says so (an
    // error landing later is told to the observer, as above).
    expect(String(client.getQueryState(sessionQueryKeys.activity(A))?.error)).toBe(`RequestTimeoutError: no answer within ${REQUEST_TIMEOUT_MS / 1000} s`)
    await show(<TimeoutProbe />)
    expect(latest('reads').status.state).toBe('failed')
    await act(async () => latest('reads').readAgain())
    await advance(0)
    expect(latest('reads').status.state).toBe('answered')
  })

  // MUTATION TEST: set REQUEST_TIMEOUT_MS to any other value and re-run.
  it('REQUEST_TIMEOUT_MS is 15 s, the delay §12.2 item 1 names', () => {
    expect(REQUEST_TIMEOUT_MS).toBe(15_000)
  })

  // MUTATION TEST: drop the RequestTimeoutError check from
  // retryUnlessTimeout and re-run -- the client's own rule (three retries)
  // reads the status again on its own, and the read stays pending past the
  // delay instead of being said as failed.
  it('a status read given up after REQUEST_TIMEOUT_MS is not retried on its own, under the client retry rule the app runs with', async () => {
    // The app's client keeps TanStack Query's own retry rule (main.tsx: new QueryClient()).
    await act(async () => root.unmount())
    client = new QueryClient()
    root = createRoot(headlessContainer().container)
    vi.mocked(getSessionActivity).mockReturnValue(new Promise(() => {}))
    await show(<TimeoutProbe />)
    expect(statusReads()).toBe(1)
    await advance(REQUEST_TIMEOUT_MS)
    await advance(0)
    // Long past every retry delay the client's rule would wait (1, 2 and 4 s).
    await advance(30_000)
    await show(<TimeoutProbe />)
    expect(statusReads()).toBe(1)
    expect(latest('reads').status.state).toBe('failed')
  })

  it('an action that never answers is said so after REQUEST_TIMEOUT_MS, its mark released and the session read again', async () => {
    vi.mocked(getSessionActivity).mockResolvedValueOnce(COMPLETED).mockResolvedValue(RUNNING)
    vi.mocked(createTurn).mockReturnValue(new Promise(() => {}))
    await show(<TimeoutProbe />)
    await act(async () => latest('send').send({ prompt: 'x', modelId: null, effort: null, planMode: false }, () => {}))
    await advance(0)
    expect(latest('reads').awaitingAction).toBe(true)
    await advance(REQUEST_TIMEOUT_MS)
    await advance(0)
    await advance(0)
    await show(<TimeoutProbe />)
    // Said once: "No answer within 15 s", never "No answer: no answer within 15 s".
    expect(latest('send').refusal).toBe(`No answer within ${REQUEST_TIMEOUT_MS / 1000} s. The session's state is read again.`)
    expect(latest('reads').awaitingAction).toBe(false)
    expect(headerChip(latest('reads').status).label).toBe('running')
  })
})
