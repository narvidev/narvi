// summaryModel.test.ts -- the Summary reading as a model (§12.2 item 1;
// mockups decision 69): the review item's rule, its rights and its queue;
// For you as the state panel offers it; the folding rule; a turn with no
// text; the turns past the Timeline's mounted ones; a truncated turns read
// naming no turn by its number; the reply by SessionOutcome.lastRun.summary's
// rule; and Cost from what the routes carry, never $0.
import { describe, expect, it } from 'vitest'

import type { SessionOutcomeReview } from '@narvi/contracts/rest-dtos'

import { derivePanel, segText } from '../statePanelModel'
import { buildTimelineModel, MAX_RENDERED_TURNS } from '../timelineModel'
import { foldSteps, replyFromLog, reviewAsksForAPerson, reviewItems, stepCosts, type SummaryModel, type SummaryRow } from '../summaryModel'
import { activity, ABSENT_REVIEW, needsAPerson, outcome, panelInput, pullRequest, READERS } from './fixtures/statePanel'
import { inboxListing, SessionLog, summaryOf } from './fixtures/summary'

const reviewedOutcome = (review: SessionOutcomeReview = needsAPerson()) => outcome({ reviewScope: 'produced', pullRequests: [pullRequest({ review })] })

function rowsShape(rows: SummaryRow[]): (string | string[])[] {
  return rows.map((r) => (r.kind === 'step' ? r.step.anchor : r.steps.map((s) => s.anchor)))
}

function textOfModel(model: SummaryModel): string {
  return JSON.stringify(model)
}

describe('the review item: a pull request whose code review asks for a person', () => {
  // MUTATION TEST: drop the freshness check from reviewAsksForAPerson and
  // re-run -- a stale or unconfirmed verdict is offered.
  it.each<[string, SessionOutcomeReview, boolean]>([
    ['assessed, needs_human, current', needsAPerson('current'), true],
    ['assessed, needs_human, stale', needsAPerson('stale'), false],
    ['assessed, needs_human, unconfirmed', needsAPerson('unconfirmed'), false],
    ['assessed, needs_human, not_applicable (merged or closed)', needsAPerson('not_applicable'), false],
    ['not_assessed, its older verdict needs_human', { ...ABSENT_REVIEW, state: 'not_assessed', supersededVerdict: needsAPerson().verdict, freshness: { state: 'not_applicable', reason: null } }, false],
    ['in_progress, its older verdict needs_human', { ...ABSENT_REVIEW, state: 'in_progress', supersededVerdict: needsAPerson().verdict }, false],
    ['absent', ABSENT_REVIEW, false],
    ['assessed, auto, current', { ...needsAPerson(), verdict: { ...needsAPerson().verdict!, shippable: 'auto' } }, false],
    ['assessed, block, current', { ...needsAPerson(), verdict: { ...needsAPerson().verdict!, shippable: 'block' } }, false],
  ])('%s: offered %s', (_name, review, offered) => {
    expect(reviewAsksForAPerson(review)).toBe(offered)
    expect(reviewItems(reviewedOutcome(review), READERS.creator, undefined)).toHaveLength(offered ? 1 : 0)
  })

  // MUTATION TEST: let reviewItems offer every role and re-run -- a viewer
  // is offered the review.
  it.each([
    ['a member who started the session', READERS.creator, true],
    ['a member who did not', READERS.otherMember, true],
    ['a maintainer', READERS.maintainer, true],
    ['an admin', READERS.admin, true],
    ['a viewer', READERS.viewer, false],
  ] as const)('%s: offered %s', (_who, reader, offered) => {
    expect(reviewItems(reviewedOutcome(), reader, undefined)).toHaveLength(offered ? 1 : 0)
  })

  it('is offered to no reader before GET /api/me answers', () => {
    expect(reviewItems(reviewedOutcome(), null, undefined)).toEqual([])
  })

  // MUTATION TEST: set inQueue to true whenever the inbox answered, or match
  // on the number alone, and re-run -- the item says "in your queue" for a
  // pull request the inbox does not list to the reader.
  it.each([
    ['the inbox lists it', inboxListing({ repo: 'acme/narvi', number: 1204 }), true],
    ['the inbox lists it, its repository in other case', inboxListing({ repo: 'ACME/narvi', number: 1204 }), true],
    ['the inbox lists another pull request', inboxListing({ repo: 'acme/narvi', number: 1205 }), false],
    ['the inbox lists the same number in another repository', inboxListing({ repo: 'acme/payroll-api', number: 1204 }), false],
    ['the inbox lists nothing', inboxListing(), false],
    ['the inbox has not answered, or failed', undefined, false],
  ] as const)('in the queue only when %s: %s', (_case, inbox, inQueue) => {
    const [item] = reviewItems(reviewedOutcome(), READERS.creator, inbox)
    expect(item).toMatchObject({ kind: 'review', inQueue })
  })

  it("offers the pull request this session reviews, opening its review view rather than a page the result read does not name", () => {
    const items = reviewItems(outcome({ reviewScope: 'reviewed', reviewedPullRequest: { repoFullName: 'acme/narvi', number: 1300, review: needsAPerson() } }), READERS.maintainer, undefined)
    expect(items).toEqual([{ kind: 'review', key: 'acme/narvi#1300', repoFullName: 'acme/narvi', number: 1300, href: null, risk: 'medium risk · current', inQueue: false }])
  })

  it('offers each pull request once, the one it opened carrying its page', () => {
    const items = reviewItems(outcome({ pullRequests: [pullRequest()], reviewedPullRequest: { repoFullName: 'acme/narvi', number: 1204, review: needsAPerson() } }), READERS.admin, undefined)
    expect(items).toHaveLength(1)
    expect(items[0]).toMatchObject({ href: 'https://github.example/acme/narvi/pull/1204' })
  })
})

describe('For you lists what the state panel says waits on this reader, with its actions, under its rights', () => {
  const log = new SessionLog()
  log.turn([{ text: 'Planned the change.', calls: 1 }])
  const plan = activity({ activity: 'awaiting_approval', awaiting: { kind: 'plan', id: 'p1', since: '2026-12-18T14:20:00Z' }, lastRun: { turnId: 't1', outcome: 'completed', failureReason: null, finishedAt: '2026-12-18T14:19:00Z' } })
  const failed = activity({ activity: 'finished', lastRun: { turnId: 't1', outcome: 'failed', failureReason: 'timeout', finishedAt: '2026-12-18T14:19:00Z' } })
  const stopped = activity({ activity: 'finished', lastRun: { turnId: 't1', outcome: 'cancelled', failureReason: 'cancelled', finishedAt: '2026-12-18T14:19:00Z' } })
  const step = activity({ activity: 'awaiting_approval', awaiting: { kind: 'workflow_step', id: 'r1', since: '2026-12-18T14:20:00Z' } })

  // MUTATION TEST: list panel items whatever the rights say and re-run -- a
  // viewer and another member are offered Approve & build and Resume.
  it.each([
    ['a plan, to the member who started it', plan, READERS.creator, ['open_plan', 'approve']],
    ['a plan, to a maintainer', plan, READERS.maintainer, ['open_plan', 'approve']],
    ['a plan, to another member', plan, READERS.otherMember, null],
    ['a plan, to a viewer', plan, READERS.viewer, null],
    ['a failed run, to the member who started it', failed, READERS.creator, ['resume', 'open_failure']],
    ['a failed run, to an admin', failed, READERS.admin, ['resume', 'open_failure']],
    ['a failed run, to a viewer', failed, READERS.viewer, null],
    ['a failed run, to another member', failed, READERS.otherMember, null],
    ['a workflow step, to the member who started it', step, READERS.creator, ['open_runs']],
    ['a workflow step, to a viewer', step, READERS.viewer, null],
    ['a stopped session, to the member who started it', stopped, READERS.creator, null],
  ] as const)('%s', (_case, status, reader, kinds) => {
    const model = summaryOf(log, { status: { state: 'answered', activity: status }, reader })
    expect(model.forYou.state).toBe('answered')
    const items = model.forYou.state === 'answered' ? model.forYou.items : []
    if (kinds === null) expect(items).toEqual([])
    else expect(items.map((i) => (i.kind === 'act' ? i.actions.map((a) => a.kind) : []))).toEqual([kinds])
  })

  it("repeats the panel's own actions, their labels and their filled one, never a jump in the view or Stop session", () => {
    const model = summaryOf(log, { status: { state: 'answered', activity: plan }, reader: READERS.creator })
    const items = model.forYou.state === 'answered' ? model.forYou.items : []
    expect(items[0]).toMatchObject({ kind: 'act', actions: [{ kind: 'open_plan', label: 'Open plan', filled: false }, { kind: 'approve', label: 'Approve & build', filled: true }] })
  })

  it("says it is reading while the status read has not answered, and that the state could not be read when it failed, listing nothing", () => {
    expect(summaryOf(log, { status: { state: 'pending' } }).forYou).toEqual({ state: 'reading' })
    expect(summaryOf(log, { status: { state: 'failed' } }).forYou).toEqual({ state: 'answered', items: [], unread: ["the session's state"] })
  })
})

describe('the turns, latest first, the last one open', () => {
  it('names each turn by its rank in the turns read, latest first, and opens the latest only', () => {
    const log = new SessionLog()
    log.turn([{ text: 'First.' }])
    log.turn([{ text: 'Second.' }])
    const model = summaryOf(log)
    expect(model.turns.map((t) => [t.name, t.open])).toEqual([
      ['Turn 2', true],
      ['Turn 1', false],
    ])
    expect(model.turns[0]?.model).toBe('anthropic/claude-sonnet-5 · medium')
  })

  // MUTATION TEST: name a turn by its index in the read whatever its
  // truncated says and re-run -- a truncated read names turns by number.
  it('names no turn by its number once the turns read is truncated, each by its time; Results and Cost say no number either', () => {
    const log = new SessionLog()
    log.turn([{ text: 'One.', pr: 9 }])
    log.turn([{ text: 'Two.' }])
    const model = summaryOf(log, {
      turnsRead: log.read({ truncated: true }),
      result: { state: 'answered', outcome: outcome({ pullRequests: [pullRequest({ number: 9, createdAt: '2026-12-18T14:00:30Z' })], lastRun: { turnId: 't2', outcome: 'completed', failureReason: null, startedAt: null, finishedAt: null, costUsd: 0.4, planMode: false, summary: { text: 'Two.', truncated: false, cut: null } } }) },
    })
    expect(model.truncated).toBe(true)
    expect(model.turns.map((t) => t.name)).toEqual([null, null])
    expect(model.turns.every((t) => t.at !== null)).toBe(true)
    const words = textOfModel(model)
    expect(words).not.toMatch(/[Tt]urn \d/)
    expect(model.results.map(segText)).toEqual([expect.stringContaining('PR #9 opened by the turn of ')])
    expect(segText(model.cost)).toContain('in the last run')
  })

  it('names no turn by its number before the turns read answers', () => {
    const log = new SessionLog()
    log.turn([{ text: 'One.' }])
    expect(summaryOf(log, { turnsRead: undefined }).turns.map((t) => t.name)).toEqual([null])
  })

  it(`shows the newest ${MAX_RENDERED_TURNS} turns, as the Timeline mounts them, and says how many it does not`, () => {
    const log = new SessionLog()
    for (let i = 0; i < MAX_RENDERED_TURNS + 12; i += 1) log.turn([{ text: `Turn ${i + 1} done.` }])
    const model = summaryOf(log)
    expect(model.turns).toHaveLength(MAX_RENDERED_TURNS)
    expect(model.hiddenTurns).toBe(12)
    expect(model.turns[0]?.name).toBe(`Turn ${MAX_RENDERED_TURNS + 12}`)
  })

  it('says a turn with no text has no message: no reply and no step line', () => {
    const log = new SessionLog()
    log.turn([{ calls: 2 }])
    const [turn] = summaryOf(log).turns
    expect(turn?.reply.text).toBeNull()
    expect(turn?.rows).toEqual([{ kind: 'step', step: expect.objectContaining({ text: null, calls: 2 }) }])
  })

  it("reads the last run's reply from the result read, an earlier turn's from the log by the same rule, and the open turn's not at all", () => {
    const log = new SessionLog()
    log.turn([{ text: 'Looking.' }, { text: 'The first answer.' }])
    log.turn([{ text: 'Done in the log.' }])
    log.turn([{ text: 'Working.' }], { open: true })
    const model = summaryOf(log, {
      status: { state: 'answered', activity: activity({ activity: 'running', inFlightTurn: { turnId: 't3', state: 'processing', dispatchedAt: '2026-12-18T14:02:30Z' }, lastRun: { turnId: 't2', outcome: 'completed', failureReason: null, finishedAt: null } }) },
      result: { state: 'answered', outcome: outcome({ lastRun: { turnId: 't2', outcome: 'completed', failureReason: null, startedAt: null, finishedAt: null, costUsd: 0.2, planMode: false, summary: { text: 'The answer as the result read holds it.', truncated: true, cut: null } } }) },
      turnsRead: log.read({ open: 't3' }),
    })
    expect(model.turns.map((t) => t.reply)).toEqual([
      { text: null, truncated: false, cut: false },
      { text: 'The answer as the result read holds it.', truncated: true, cut: false },
      { text: 'The first answer.', truncated: false, cut: false },
    ])
    expect(model.turns[0]?.live).toBe(true)
    expect(model.turns[1]?.usd).toBe(0.2)
  })

  // MUTATION TEST: carry a call's input or output into SummaryStep and
  // re-run -- the model holds the call's content.
  it('holds no tool call, no input and no output: a step is its text and a count of its calls', () => {
    const log = new SessionLog()
    log.turn([{ text: 'Ran the suite.', calls: 3 }])
    const model = summaryOf(log)
    expect(textOfModel(model)).not.toContain('SECRET-INPUT')
    expect(textOfModel(model)).not.toContain('SECRET-OUTPUT')
    expect(textOfModel(model)).not.toContain('bash')
    expect(model.turns[0]?.rows).toEqual([{ kind: 'step', step: { anchor: expect.stringMatching(/^step-\d+$/), state: 'done', text: 'Ran the suite.', calls: 3 } }])
  })

  it('takes a step line from the first sentence of its text, a numbered list never ending it', () => {
    const log = new SessionLog()
    log.turn([{ text: 'The race is on the fake clock both sweeps share. Fixing it next.' }, { text: 'Plan v2, after your note on v1: 1. add a scope; 2. copy the secrets. Nothing is deleted.' }])
    const rows = summaryOf(log).turns[0]?.rows ?? []
    expect(rows[0]).toMatchObject({ step: { text: 'The race is on the fake clock both sweeps share.' } })
    expect(rows[1]).toMatchObject({ step: { text: 'Plan v2, after your note on v1: 1. add a scope; 2. copy the secrets.' } })
  })
})

describe('the folding rule: more than six steps keep the first, the last two, and any with a failure, a pull request or the live work', () => {
  // MUTATION TEST: return every step from foldSteps (or raise the bound)
  // and re-run -- a turn of eight steps shows all eight.
  it('folds the steps between them, each run into one fold', () => {
    const log = new SessionLog()
    log.turn([{ text: 's1' }, { text: 's2' }, { text: 's3' }, { text: 's4', calls: 1, fail: true }, { text: 's5' }, { text: 's6' }, { text: 's7' }, { text: 's8', pr: 7 }])
    const turn = buildTimelineModel(log.events).turns[0]!
    const a = turn.steps.map((s) => `step-${s.firstEventId}`)
    expect(rowsShape(foldSteps(turn))).toEqual([a[0], [a[1], a[2]], a[3], [a[4], a[5]], a[6], a[7]])
  })

  it('keeps a step that opened a pull request, and the live one', () => {
    const log = new SessionLog()
    log.turn([{ text: 's1' }, { text: 's2', pr: 3 }, { text: 's3' }, { text: 's4' }, { text: 's5' }, { text: 's6' }, { text: 's7' }], { open: true })
    const turn = buildTimelineModel(log.events).turns[0]!
    const rows = foldSteps(turn)
    const a = turn.steps.map((s) => `step-${s.firstEventId}`)
    expect(rowsShape(rows)).toEqual([a[0], a[1], [a[2], a[3], a[4]], a[5], a[6]])
    expect(rows[rows.length - 1]).toMatchObject({ kind: 'step', step: { state: 'live' } })
  })

  it('folds nothing at six steps', () => {
    const log = new SessionLog()
    log.turn([{ text: 'a' }, { text: 'b' }, { text: 'c' }, { text: 'd' }, { text: 'e' }, { text: 'f' }])
    expect(foldSteps(buildTimelineModel(log.events).turns[0]!).every((r) => r.kind === 'step')).toBe(true)
  })
})

describe('Results and Cost, from the routes, never $0', () => {
  it('names each pull request the session opened, the turn that opened it, and the one it reviews', () => {
    const log = new SessionLog()
    log.turn([{ text: 'One.' }])
    log.turn([{ text: 'Two.', pr: 1204 }])
    const model = summaryOf(log, {
      result: { state: 'answered', outcome: outcome({ pullRequests: [pullRequest({ createdAt: '2026-12-18T14:01:40Z' })], reviewedPullRequest: { repoFullName: 'acme/web', number: 12, review: ABSENT_REVIEW } }) },
    })
    expect(model.results.map(segText)).toEqual(['PR #1204 opened in turn 2 · acme/narvi · review: needs a person', 'Reviews PR #12 · acme/web · review: none yet'])
  })

  it('says no pull request yet, while reading, and when the result could not be read', () => {
    const log = new SessionLog()
    log.turn([{ text: 'One.' }])
    expect(summaryOf(log).results.map(segText)).toEqual(['No pull request yet'])
    expect(summaryOf(log, { result: { state: 'pending' } }).results.map(segText)).toEqual(["Reading the session's result…"])
    expect(summaryOf(log, { result: { state: 'failed' } }).results.map(segText)).toEqual(["The session's result could not be read"])
  })

  it('says the cost is not reported when no step was priced, and counts unpriced steps apart, never as $0', () => {
    const log = new SessionLog()
    log.turn([{ text: 'One.', usd: null }, { text: 'Two.', usd: null }])
    const model = summaryOf(log, { result: { state: 'answered', outcome: outcome({ lastRun: { turnId: 't1', outcome: 'completed', failureReason: null, startedAt: null, finishedAt: null, costUsd: null, planMode: false, summary: { text: null, truncated: false, cut: null } } }) } })
    expect(segText(model.cost)).toBe('cost not reported yet and 2 steps unpriced · not reported in turn 1')
    expect(segText(model.cost)).not.toContain('$0')
  })

  it("names the open turn's spend so far, and the last run's from the result read", () => {
    const log = new SessionLog()
    log.turn([{ text: 'One.', usd: 0.5 }])
    log.turn([{ text: 'Two.', usd: 0.25 }], { open: true })
    const running = summaryOf(log, {
      status: { state: 'answered', activity: activity({ activity: 'running', inFlightTurn: { turnId: 't2', state: 'processing', dispatchedAt: '2026-12-18T14:01:30Z' } }) },
      openTurnUsd: 0.25,
    })
    expect(segText(running.cost)).toBe('$0.75 this session · $0.25 so far in turn 2')
  })
})

describe('stepCosts: priced spend and unpriced steps from the stored step_finish events', () => {
  it('counts a step with no usd, or a zero one for tokens spent, as unpriced, and sums each turn by its events', () => {
    const log = new SessionLog()
    log.turn([{ text: 'a', usd: 0.5 }, { text: 'b', usd: null }])
    log.turn([{ text: 'c', usd: 0.25 }])
    // A zero usd for tokens spent is unpriced too (§25.15).
    log.events.push({ id: 999, type: 'step_finish', payload: { messageId: 'mz', stepId: 'sz', cost: { tokens: { input: 5, output: 5 }, usd: 0 } }, createdAt: '2026-12-18T14:59:00Z' })
    const costs = stepCosts(log.events)
    const [t1, t2] = buildTimelineModel(log.events).turns
    expect(costs.unpricedSteps).toBe(2)
    expect(costs.sessionUsd).toBe(0.75)
    expect(costs.turnUsd(t1!, t2)).toBe(0.5)
    expect(costs.turnUsd(t2!, undefined)).toBe(0.25)
  })

  it('reads null, never 0, for a turn with no priced step', () => {
    const log = new SessionLog()
    log.turn([{ text: 'a', usd: null }])
    const [t1] = buildTimelineModel(log.events).turns
    expect(stepCosts(log.events).turnUsd(t1!, undefined)).toBeNull()
    expect(stepCosts(log.events).sessionUsd).toBeNull()
  })
})

describe('while the history loads, the Summary concludes nothing from the log', () => {
  // MUTATION TEST: build the turns and the cost whether or not the history
  // is loaded and re-run -- a partial log's last turn reads as the newest.
  it('draws no turn and no spend until the history is read to its end, as the panel concludes nothing', () => {
    const log = new SessionLog()
    log.turn([{ text: 'One.', usd: 0.5 }])
    log.turn([{ text: 'Two, its end not read yet.', usd: 0.25 }], { open: true })
    const loading = summaryOf(log, { historyLoaded: false })
    expect(loading.turns).toEqual([])
    expect(loading.hiddenTurns).toBe(0)
    expect(segText(loading.cost)).toBe("Reading the session's history…")
    expect(summaryOf(log).turns).toHaveLength(2)
  })

  // MUTATION TEST: say the cost as reading whether or not the history's read
  // failed (drop historyFailed from costOf) and re-run -- the Summary says
  // it is reading a history nothing reads.
  it('says the history could not be read in full once its read stopped short, still drawing no turn and no spend', () => {
    const log = new SessionLog()
    log.turn([{ text: 'One.', usd: 0.5 }])
    log.turn([{ text: 'Two, its end never read.', usd: 0.25 }], { open: true })
    const failed = summaryOf(log, { historyLoaded: false, historyFailed: true })
    expect(failed.turns).toEqual([])
    expect(segText(failed.cost)).toBe("The session's history could not be read in full")
  })
})

describe('For you concludes nothing before the status, the result and the reader are read', () => {
  const log = new SessionLog()
  log.turn([{ text: 'Opened the pull request.', pr: 1204 }])
  const finished = { state: 'answered' as const, activity: activity({ activity: 'finished', lastRun: { turnId: 't1', outcome: 'completed', failureReason: null, finishedAt: null } }) }
  const failedRun = { state: 'answered' as const, activity: activity({ activity: 'finished', lastRun: { turnId: 't1', outcome: 'failed', failureReason: 'timeout', finishedAt: null } }) }
  const reviewed = { state: 'answered' as const, outcome: reviewedOutcome() }

  // MUTATION TEST: drop the result's or the reader's pending from forYouOf
  // and re-run -- a member's needs_human pull request reads "Nothing waits
  // on you." while the result or the reader is not read yet.
  it.each([
    ['the result read pending', { status: finished, result: { state: 'pending' as const }, reader: READERS.creator, readerRead: 'answered' as const }],
    ['the reader pending', { status: finished, result: reviewed, reader: null, readerRead: 'pending' as const }],
    ['the status read pending', { status: { state: 'pending' as const }, result: reviewed, reader: READERS.creator, readerRead: 'answered' as const }],
  ])('reads while %s', (_case, input) => {
    expect(summaryOf(log, input).forYou).toEqual({ state: 'reading' })
  })

  // MUTATION TEST: drop the failed reads from unread and re-run -- a failed
  // result or reader read says nothing waits.
  it('names the result read that failed, beside the items it can still show', () => {
    const model = summaryOf(log, { status: failedRun, result: { state: 'failed' }, reader: READERS.creator, readerRead: 'answered' })
    expect(model.forYou).toMatchObject({ state: 'answered', unread: ["the session's result"] })
    expect(model.forYou.state === 'answered' ? model.forYou.items.map((i) => i.kind) : []).toEqual(['act'])
  })

  it('names the reader read that failed, and lists nothing that needs who the reader is', () => {
    expect(summaryOf(log, { status: failedRun, result: reviewed, reader: null, readerRead: 'failed' }).forYou).toEqual({ state: 'answered', items: [], unread: ['who you are'] })
  })

  it('lists nothing and names nothing unread only once all three answered', () => {
    expect(summaryOf(log, { status: finished, result: { state: 'answered', outcome: outcome() }, reader: READERS.creator, readerRead: 'answered' }).forYou).toEqual({ state: 'answered', items: [], unread: [] })
  })

  // MUTATION TEST: name the history among forYouOf's unread again and
  // re-run -- For you says what waits is not known, though the status read
  // answered it and a history read short of its end hides none of it.
  it('a history read short of its end, the status read answered: lists what the status read says waits, the history not named unread', () => {
    const panel = derivePanel(panelInput(failedRun, { extra: { historyLoaded: false, historyFailed: true, log: null } }))
    expect(panel.key).toBe('failed')
    const model = summaryOf(log, { status: failedRun, result: { state: 'answered', outcome: outcome() }, reader: READERS.creator, readerRead: 'answered', panel, historyLoaded: false, historyFailed: true })
    expect(model.forYou).toMatchObject({ state: 'answered', unread: [] })
    expect(model.forYou.state === 'answered' ? model.forYou.items.map((i) => i.kind) : []).toEqual(['act'])
  })

  it('reads while the history read stopped short and the status read is pending', () => {
    const panel = derivePanel(panelInput({ state: 'pending' }, { extra: { historyLoaded: false, historyFailed: true, log: null } }))
    expect(panel.key).toBe('history_failed')
    expect(summaryOf(log, { status: { state: 'pending' }, result: { state: 'answered', outcome: outcome() }, reader: READERS.creator, readerRead: 'answered', panel, historyLoaded: false, historyFailed: true }).forYou).toEqual({ state: 'reading' })
  })

  // MUTATION TEST: drop history_loading from forYouOf's guard and re-run --
  // For you concludes while the history still loads.
  it('reads while the history loads, every read answered', () => {
    const loading = derivePanel(panelInput(finished, { extra: { historyLoaded: false } }))
    expect(loading.key).toBe('history_loading')
    expect(summaryOf(log, { status: finished, result: reviewed, reader: READERS.creator, panel: loading, historyLoaded: false }).forYou).toEqual({ state: 'reading' })
  })
})

describe("the newest turn's chip is the status read's, where the log says otherwise", () => {
  // MUTATION TEST: take the newest turn's chip from the log (logChip) and
  // re-run -- the turn reads running while the status read says it failed.
  it('a turn the log still shows open, the status read having said it failed, reads failed', () => {
    const log = new SessionLog()
    log.turn([{ text: 'Rendering the year.', calls: 1 }], { open: true })
    const model = summaryOf(log, { status: { state: 'answered', activity: activity({ activity: 'finished', lastRun: { turnId: 't1', outcome: 'failed', failureReason: 'timeout', finishedAt: null } }) } })
    expect(model.turns[0]?.chip).toEqual({ tone: 'crit', label: 'failed · timeout' })
  })
})

describe("the reply by the server's rule (plan.FinalText)", () => {
  // MUTATION TEST: skip sub-task frames, or trim a part's text, in
  // replyFromLog and re-run.
  it("reads a sub-task's part and a part of spaces, untrimmed: the part whose first frame is newest", () => {
    const log = new SessionLog()
    log.turn([{ text: 'The main lane answer.' }], { open: true })
    log.event('token', { messageId: 'sub-part', subTaskId: 'sub1', text: 'The sub-task said this last.' })
    const turn = buildTimelineModel(log.events).turns[0]!
    expect(replyFromLog(log.events, turn, undefined)).toEqual({ text: 'The sub-task said this last.', truncated: false, cut: false })
    log.event('token', { messageId: 'spaces', text: '   ' })
    expect(replyFromLog(log.events, turn, undefined)).toEqual({ text: '   ', truncated: false, cut: false })
  })

  // MUTATION TEST: order the parts by their newest frame in replyFromLog
  // (firstId the latest frame's id) and re-run -- the first part, grown
  // after the rival opened, is read as the reply.
  it('orders parts by their first frame, not their newest, and passes over a part with no text', () => {
    const log = new SessionLog()
    log.turn([{ text: 'The first part.' }], { open: true })
    const firstPart = log.events.find((e) => e.type === 'token')
    if (firstPart === undefined) throw new Error('no token in the log')
    // A rival part opens after the first part's first frame and before its later one.
    log.event('token', { messageId: 'rival', text: 'A rival part, opened second.' })
    log.event('token', { messageId: (firstPart.payload as { messageId: string }).messageId, text: 'The first part, grown last.' })
    log.event('token', { messageId: 'empty', text: '' })
    const turn = buildTimelineModel(log.events).turns[0]!
    // The rival's first frame is the newest first frame: it is the reply, though the first part grew after it.
    expect(replyFromLog(log.events, turn, undefined).text).toBe('A rival part, opened second.')
    log.event('token', { messageId: 'third', text: 'A newer part.' })
    expect(replyFromLog(log.events, turn, undefined).text).toBe('A newer part.')
  })

  it('reads within the turn: up to the next turn, never its text', () => {
    const log = new SessionLog()
    log.turn([{ text: 'Turn one.' }])
    log.turn([{ text: 'Turn two.' }])
    const [t1, t2] = buildTimelineModel(log.events).turns
    expect(replyFromLog(log.events, t1!, t2).text).toBe('Turn one.')
  })
})

describe('the turn that opened a pull request, from the log', () => {
  // MUTATION TEST: name the turn by the times alone (drop the artifact
  // lookup in openedBy) and re-run -- turn 2 is named.
  it('names the turn whose step reported it, where the times would name a later one', () => {
    const log = new SessionLog()
    log.turn([{ text: 'One.', pr: 1204 }])
    log.turn([{ text: 'Two.' }])
    // Recorded after turn 2 was dispatched: the times alone would say turn 2.
    const model = summaryOf(log, { result: { state: 'answered', outcome: outcome({ pullRequests: [pullRequest({ createdAt: '2026-12-18T14:01:50Z' })] }) } })
    expect(model.results.map(segText)).toEqual(['PR #1204 opened in turn 1 · acme/narvi · review: needs a person'])
  })

  it('falls back to the turn dispatched before the pull request was recorded, when the log names none', () => {
    const log = new SessionLog()
    log.turn([{ text: 'One.' }])
    log.turn([{ text: 'Two.' }])
    const model = summaryOf(log, { result: { state: 'answered', outcome: outcome({ pullRequests: [pullRequest({ createdAt: '2026-12-18T14:01:50Z' })] }) } })
    expect(model.results.map(segText)).toEqual(['PR #1204 opened in turn 2 · acme/narvi · review: needs a person'])
  })
})

describe('a step marked failed', () => {
  // MUTATION TEST: read a call with no result as done in stepFailed and
  // re-run.
  it('marks a step whose call got no result in a turn that ended failed, and one whose call failed', () => {
    const log = new SessionLog()
    log.turn([{ text: 'Ran out of time.', calls: 1, noResult: true }, { text: 'Ok.', calls: 1 }], { outcome: 'failed', reason: 'timeout' })
    log.turn([{ text: 'An error.', calls: 1, fail: true }, { text: 'Fine.', calls: 1 }])
    const states = summaryOf(log).turns.map((t) => t.rows.map((r) => (r.kind === 'step' ? r.step.state : 'fold')))
    expect(states).toEqual([
      ['fail', 'done'],
      ['fail', 'done'],
    ])
  })

  it('reads a call with no result in the open turn as live work, never failed', () => {
    const log = new SessionLog()
    log.turn([{ text: 'Running.', calls: 1, noResult: true }], { open: true })
    expect(summaryOf(log).turns[0]?.rows[0]).toMatchObject({ step: { state: 'live' } })
  })
})
