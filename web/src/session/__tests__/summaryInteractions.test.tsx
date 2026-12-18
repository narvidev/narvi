// summaryInteractions.test.tsx -- each of the Summary's links lands on its
// event in the Timeline with the focus on it, and Back to the summary
// returns the focus to the line it left (§12.2 item 1; mockups decision 69),
// a line in a fold included; a live event arriving while the reader is on an
// anchored event moves nothing; and For you's actions run through the state
// panel's own handlers. The readings mount with react-dom's client
// renderer, resolved inline in a probe (fixtures/headless.tsx): the document
// a landing looks the element up in is built from what the probe drew, so
// a landing finds only an element the reading really renders with that id.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

vi.hoisted(() => {
  const g = globalThis as { window?: object }
  g.window ??= { addEventListener() {}, removeEventListener() {} }
})

import { act, type ReactNode } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { notifyManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'

import type { FocusDocument } from '../anchorFocus'
import { SessionSummary, type ForYouActions } from '../SessionSummary'
import { summaryLineId, type SummaryModel } from '../summaryModel'
import { Timeline } from '../Timeline'
import { buildTimelineModel, type TurnNode } from '../timelineModel'
import { buttonNamed, click, headlessContainer, nodesIn, resolve, type Host, type Resolved } from './fixtures/headless'
import { activity, READERS } from './fixtures/statePanel'
import { SessionLog, summaryOf } from './fixtures/summary'

vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  const { createElement } = await import('react')
  return { ...actual, Link: ({ children }: { children?: ReactNode }) => createElement('a', null, children) }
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
  client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } })
  root = createRoot(container)
})

afterEach(async () => {
  await act(async () => root.unmount())
  client.clear()
  delete host.window
  delete host.IS_REACT_ACT_ENVIRONMENT
  vi.useRealTimers()
})

/** What the probe drew last, and every landing: the element's id, and whether it was scrolled to and focused. */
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

/** A document holding exactly what the probe drew. */
const drawnDocument = (): FocusDocument => ({
  getElementById: (id) =>
    findId(drawn.tree, id) === null
      ? null
      : { scrollIntoView: () => void landings.push(`scroll ${id}`), focus: (o) => void landings.push(`focus ${id}${o?.preventScroll ? '' : ' (scrolling)'}`) },
})

// The Timeline's parts with hooks of their own stay opaque, so the probe's
// hooks do not change as turns and calls arrive; the elements a link lands
// on (a turn's block, a step's card) are the Timeline's and StepCard's own.
const OPAQUE = new Set(['ToolCallList', 'FailureCard', 'SubTaskLanes'])

function Probe({ node }: { node: ReactNode }) {
  // Resolved inline: the reading's hooks are the probe's, and what it drew
  // is kept before its effects run, so a landing looks up this very tree.
  drawn.tree = resolve(node, OPAQUE)
  return null
}

/** show draws node in the probe; a new `reading` mounts a new probe, as the view mounts one reading in place of the other. */
async function show(node: ReactNode, reading: 'summary' | 'timeline' = 'summary'): Promise<void> {
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <Probe key={reading} node={node} />
      </QueryClientProvider>,
    )
  })
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0)
  })
}

const noActions: ForYouActions = {
  sessionId: 's1',
  targets: { liveTurnId: null, openCallId: null, failureId: null, planId: null },
  actions: { pending: false, refusal: null, approve: () => {}, resume: () => {} },
  stop: { confirming: null, pending: false, refusal: null, reached: null, askedAt: null, ask: () => {}, cancel: () => {}, confirm: () => {} },
  onReadAgain: () => {},
  onOpen: () => {},
}

function summary(model: SummaryModel, focusAnchor: string | null, onOpenEvent: (anchor: string) => void = () => {}) {
  return <SessionSummary model={model} run={noActions} focusAnchor={focusAnchor} historyLoaded notices={[]} onOpenEvent={onOpenEvent} onOpenTimeline={() => {}} focusDocument={drawnDocument} />
}

function timeline(turns: TurnNode[], anchor: string | null) {
  return <Timeline sessionId="s1" turns={turns} resume={{ allowed: false, who: null }} anchor={anchor} focusDocument={drawnDocument} />
}

/** An eight-step turn, which the Summary folds: its fourth step failed, its last opened a pull request. */
function foldedLog(): SessionLog {
  const log = new SessionLog()
  log.turn([{ text: 'One.', calls: 1 }, { text: 'Two.', calls: 1 }, { text: 'Three.', calls: 1 }, { text: 'Four.', calls: 1, fail: true }, { text: 'Five.', calls: 1 }, { text: 'Six.', calls: 1 }, { text: 'Seven.', calls: 1 }, { text: 'Eight.', calls: 1, pr: 4 }])
  return log
}

describe("a Summary line's link lands on its event in the Timeline, and Back to the summary returns the focus to the line", () => {
  // MUTATION TEST: drop the id from the line's link (or the Summary's
  // useLandOnce) and re-run -- the focus does not come back to the line.
  it('a visible line: its event gets the focus in the Timeline, and the line gets it back in the Summary', async () => {
    const log = foldedLog()
    const model = summaryOf(log)
    const opened: string[] = []
    await show(summary(model, null, (a) => opened.push(a)))
    const failedLine = nodesIn(drawn.tree, 'li').find((li) => nodesIn(li.children, 'span').some((s) => s.props['aria-label'] === 'failed'))
    const link = failedLine === undefined ? undefined : nodesIn(failedLine.children, 'button')[0]
    expect(link?.props.id).toMatch(/^sum-step-\d+$/)
    click(link as Host)
    expect(opened).toHaveLength(1)
    const anchor = opened[0] as string

    landings.length = 0
    await show(timeline(buildTimelineModel(log.events).turns, anchor), 'timeline')
    expect(landings).toEqual([`scroll ${anchor}`, `focus ${anchor}`])

    landings.length = 0
    await show(summary(model, anchor))
    expect(landings).toEqual([`scroll ${summaryLineId(anchor)}`, `focus ${summaryLineId(anchor)}`])
  })

  // MUTATION TEST: start every fold closed (FoldRow's startOpen false) and
  // re-run -- the line the reader left, inside a fold, is not drawn, and
  // the focus lands nowhere.
  it('a line inside a fold: the fold opens again on the way back, the focus on the line', async () => {
    const log = foldedLog()
    const model = summaryOf(log)
    const hidden = model.turns[0]?.rows.find((r) => r.kind === 'fold')
    if (hidden === undefined || hidden.kind !== 'fold') throw new Error('no fold in an eight-step turn')
    const anchor = hidden.steps[0]?.anchor as string
    await show(summary(model, null))
    expect(findId(drawn.tree, summaryLineId(anchor))).toBeNull()

    landings.length = 0
    await show(timeline(buildTimelineModel(log.events).turns, anchor), 'timeline')
    expect(landings).toEqual([`scroll ${anchor}`, `focus ${anchor}`])

    landings.length = 0
    await show(summary(model, anchor))
    expect(findId(drawn.tree, summaryLineId(anchor))).not.toBeNull()
    expect(landings).toEqual([`scroll ${summaryLineId(anchor)}`, `focus ${summaryLineId(anchor)}`])
  })

  // MUTATION TEST: open a TurnCard on turn.open alone (useState(turn.open))
  // and re-run -- an earlier, folded turn stays folded on the way back and
  // its line is not drawn.
  it('a line of an earlier turn, folded to its header: the turn opens again on the way back, the focus on the line', async () => {
    const log = new SessionLog()
    log.turn([{ text: 'Earlier.', calls: 1 }, { text: 'Earlier, step two.', calls: 1 }])
    log.turn([{ text: 'Latest.', calls: 1 }])
    const model = summaryOf(log)
    const earlier = model.turns[1]
    const row = earlier?.rows[1]
    if (earlier === undefined || row === undefined || row.kind !== 'step') throw new Error('no earlier turn')
    expect(earlier.open).toBe(false)
    await show(summary(model, null))
    expect(findId(drawn.tree, summaryLineId(row.step.anchor))).toBeNull()
    landings.length = 0
    // Back to the summary mounts the Summary afresh, as the view does.
    await show(summary(model, null), 'timeline')
    landings.length = 0
    await show(summary(model, row.step.anchor), 'summary')
    expect(findId(drawn.tree, summaryLineId(row.step.anchor))).not.toBeNull()
    expect(landings).toEqual([`scroll ${summaryLineId(row.step.anchor)}`, `focus ${summaryLineId(row.step.anchor)}`])
  })

  it("the turn's link lands on the turn", async () => {
    const log = foldedLog()
    const model = summaryOf(log)
    const anchor = model.turns[0]?.anchor as string
    await show(summary(model, null))
    expect(findId(drawn.tree, summaryLineId(anchor))).not.toBeNull()
    landings.length = 0
    await show(timeline(buildTimelineModel(log.events).turns, anchor), 'timeline')
    expect(landings).toEqual([`scroll ${anchor}`, `focus ${anchor}`])
  })

  // MUTATION TEST: land on every render in useLandOnce and re-run -- each
  // live event scrolls the reader back to the anchored event.
  it('lands once: a live event arriving while the reader is on the anchored event moves nothing', async () => {
    const log = foldedLog()
    const first = summaryOf(log).turns[0]?.rows[0]
    if (first === undefined || first.kind !== 'step') throw new Error('the turn has no first step')
    const anchor = first.step.anchor
    landings.length = 0
    await show(timeline(buildTimelineModel(log.events).turns, anchor), 'timeline')
    expect(landings).toHaveLength(2)
    log.turn([{ text: 'A new turn, live.', calls: 1 }], { open: true })
    await show(timeline(buildTimelineModel(log.events).turns, anchor), 'timeline')
    log.events.push({ id: 9_999, type: 'token', payload: { messageId: 'late', text: 'more' }, createdAt: '2026-12-18T15:00:00Z' })
    await show(timeline(buildTimelineModel(log.events).turns, anchor), 'timeline')
    expect(landings).toHaveLength(2)
  })

  it('lands once the anchored event is drawn, when the history arrives after the reading', async () => {
    const log = foldedLog()
    const turns = buildTimelineModel(log.events).turns
    const anchor = `step-${turns[0]?.steps[2]?.firstEventId}`
    landings.length = 0
    await show(timeline([], anchor), 'timeline')
    expect(landings).toEqual([])
    await show(timeline(turns, anchor), 'timeline')
    expect(landings).toEqual([`scroll ${anchor}`, `focus ${anchor}`])
  })
})

describe("For you's actions are the panel's own, run through the panel's handlers", () => {
  // MUTATION TEST: give For you an Approve & build of its own that calls
  // approvePlan without usePanelActions and re-run -- the click reaches no
  // panel action, and nothing reads the session back.
  it('Approve & build approves the plan the panel names, through the same action', async () => {
    const log = new SessionLog()
    log.turn([{ text: 'Planned.' }])
    const plan = activity({ activity: 'awaiting_approval', awaiting: { kind: 'plan', id: 'p1', since: '2026-12-18T14:20:00Z' }, lastRun: { turnId: 't1', outcome: 'completed', failureReason: null, finishedAt: null } })
    const approved: string[] = []
    const model = summaryOf(log, { status: { state: 'answered', activity: plan }, reader: READERS.creator })
    const actions = { ...noActions, targets: { ...noActions.targets, planId: 'p1' }, actions: { pending: false, refusal: null, approve: (id: string) => void approved.push(id), resume: () => {} } }
    await show(<SessionSummary model={model} run={actions} focusAnchor={null} historyLoaded notices={[]} onOpenEvent={() => {}} onOpenTimeline={() => {}} focusDocument={drawnDocument} />)
    click(buttonNamed(drawn.tree, 'Approve & build'))
    expect(approved).toEqual(['p1'])
  })

  it('Resume resumes through the same action, on a failed run', async () => {
    const log = new SessionLog()
    log.turn([{ text: 'Ran out of time.' }], { outcome: 'failed', reason: 'timeout' })
    const failed = activity({ activity: 'finished', lastRun: { turnId: 't1', outcome: 'failed', failureReason: 'timeout', finishedAt: null } })
    let resumed = 0
    const model = summaryOf(log, { status: { state: 'answered', activity: failed }, reader: READERS.creator })
    const actions = { ...noActions, actions: { pending: false, refusal: null, approve: () => {}, resume: () => void (resumed += 1) } }
    await show(<SessionSummary model={model} run={actions} focusAnchor={null} historyLoaded notices={[]} onOpenEvent={() => {}} onOpenTimeline={() => {}} focusDocument={drawnDocument} />)
    click(buttonNamed(drawn.tree, 'Resume turn'))
    expect(resumed).toBe(1)
  })
})
