// summaryRendering.test.tsx -- the Summary reading as drawn (§12.2 item 1;
// mockups decision 69): no tool call, input or output in it; a folded turn;
// a turn with no text; the turns past the Timeline's mounted ones; a
// truncated turns read showing no turn number; the review item to a member,
// a maintainer and an admin, never a viewer, in the queue only when the
// inbox lists it; and For you's actions, the panel's own, with the panel's
// refusal (summaryInteractions.test.tsx clicks them).
import { describe, expect, it, vi } from 'vitest'
import type { ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import type * as ReactRouter from '@tanstack/react-router'

import { SessionSummary, type ForYouActions } from '../SessionSummary'
import type { SummaryModel } from '../summaryModel'
import { MAX_RENDERED_TURNS } from '../timelineModel'
import { activity, outcome, pullRequest, READERS } from './fixtures/statePanel'
import { inboxListing, SessionLog, summaryOf } from './fixtures/summary'

vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  const { createElement } = await import('react')
  return { ...actual, Link: ({ children, className }: { children?: ReactNode; className?: string }) => createElement('a', { className }, children) }
})

function run(overrides: Partial<ForYouActions> = {}): ForYouActions {
  return {
    sessionId: 's1',
    targets: { liveTurnId: null, openCallId: null, failureId: null, planId: 'p1' },
    actions: { pending: false, refusal: null, approve: () => {}, resume: () => {} },
    stop: { confirming: null, pending: false, refusal: null, reached: null, askedAt: null, ask: () => {}, cancel: () => {}, confirm: () => {} },
    onReadAgain: () => {},
    onOpen: () => {},
    ...overrides,
  }
}

function view(model: SummaryModel, actions: ForYouActions = run()) {
  return <SessionSummary model={model} run={actions} focusAnchor={null} historyLoaded notices={[]} onOpenEvent={() => {}} onOpenTimeline={() => {}} focusDocument={() => undefined} />
}

function html(model: SummaryModel): string {
  return renderToStaticMarkup(view(model))
}

/** The text of the drawn Summary, its tags dropped. */
function text(markup: string): string {
  return markup.replace(/<[^>]+>/g, ' ').replace(/&#x27;/g, "'").replace(/&amp;/g, '&').replace(/\s+/g, ' ')
}

describe('the Summary holds no tool call, no input and no output', () => {
  // MUTATION TEST: render a step's calls (their names, inputs or outputs)
  // in StepLine and re-run.
  it('a turn of calls shows each step as its text and a count of its calls, nothing of the calls themselves', () => {
    const log = new SessionLog()
    log.turn([{ text: 'Reading the sweep.', calls: 2 }, { text: 'Ran the suite.', calls: 1, fail: true }])
    const drawn = html(summaryOf(log))
    expect(drawn).not.toContain('SECRET-INPUT')
    expect(drawn).not.toContain('SECRET-OUTPUT')
    expect(drawn).not.toContain('bash')
    expect(text(drawn)).toContain('Reading the sweep. 2 calls →')
    expect(text(drawn)).toContain('Ran the suite. 1 call →')
  })
})

describe('a folded turn, a turn with no text, and the turns not shown', () => {
  it('folds a turn of eight steps but for its first, its last two, its failure and its pull request', () => {
    const log = new SessionLog()
    log.turn([{ text: 'One.' }, { text: 'Two.' }, { text: 'Three.' }, { text: 'Four.', calls: 1, fail: true }, { text: 'Five.' }, { text: 'Six.' }, { text: 'Seven.' }, { text: 'Eight.', pr: 4 }])
    const shown = text(html(summaryOf(log)))
    for (const kept of ['One.', 'Four.', 'Seven.', 'Eight.']) expect(shown).toContain(kept)
    for (const folded of ['Two.', 'Three.', 'Five.', 'Six.']) expect(shown).not.toContain(folded)
    expect(shown.match(/2 more steps/g)).toHaveLength(2)
  })

  it('says a turn that left no text has no message', () => {
    const log = new SessionLog()
    log.turn([{ calls: 1 }])
    const shown = text(html(summaryOf(log)))
    expect(shown).toContain('Agent · No message')
    expect(shown).toContain('No message in this step')
  })

  it(`says how many turns are not shown past the Timeline's ${MAX_RENDERED_TURNS}`, () => {
    const log = new SessionLog()
    for (let i = 0; i < MAX_RENDERED_TURNS + 12; i += 1) log.turn([{ text: `Done ${i}.` }])
    const shown = text(html(summaryOf(log)))
    expect(shown).toContain('12 earlier turns not shown · Open the Timeline →')
    expect(shown.match(/<article/g) ?? []).toHaveLength(0)
    expect(renderToStaticMarkup(view(summaryOf(log))).match(/<article class="card sturn"/g)).toHaveLength(MAX_RENDERED_TURNS)
  })

  // MUTATION TEST: name turns by their index whatever the read's truncated
  // says and re-run -- "Turn 1" shows on a truncated read.
  it('shows no turn number once the turns read is truncated: a turn reads by its time', () => {
    const log = new SessionLog()
    log.turn([{ text: 'One.', calls: 1 }])
    log.turn([{ text: 'Two.', calls: 2 }])
    const truncated = text(html(summaryOf(log, { turnsRead: log.read({ truncated: true }) })))
    expect(truncated).not.toMatch(/[Tt]urn \d/)
    expect(truncated).toContain('Show the 2 calls of this turn →')
    expect(truncated).toContain('Open this turn')
    const whole = text(html(summaryOf(log)))
    expect(whole).toContain('Turn 2')
    expect(whole).toContain('Show the 2 calls of turn 2 →')
  })
})

describe("the review item: offered to a member, a maintainer and an admin, never a viewer, in the queue only when the inbox lists it", () => {
  const log = new SessionLog()
  log.turn([{ text: 'Opened the pull request.', pr: 1204 }])
  const result = { state: 'answered' as const, outcome: outcome({ reviewScope: 'produced', pullRequests: [pullRequest()] }) }

  it.each([
    ['a member', READERS.otherMember, true],
    ['a maintainer', READERS.maintainer, true],
    ['an admin', READERS.admin, true],
    ['a viewer', READERS.viewer, false],
  ] as const)('%s: offered %s', (_who, reader, offered) => {
    const shown = text(html(summaryOf(log, { result, reader })))
    expect(shown.includes('Review PR #1204 : its code review asks for a person')).toBe(offered)
    expect(shown.includes('offered to every member, maintainer and admin while its verdict is current')).toBe(offered)
    if (!offered) expect(shown).toContain('Nothing waits on you.')
  })

  it('says "in your queue" only when the decision inbox lists the pull request to the reader', () => {
    expect(text(html(summaryOf(log, { result, reader: READERS.creator, inbox: inboxListing({ repo: 'acme/narvi', number: 1204 }) })))).toContain('in your queue')
    expect(text(html(summaryOf(log, { result, reader: READERS.creator, inbox: inboxListing({ repo: 'acme/narvi', number: 99 }) })))).not.toContain('in your queue')
    expect(text(html(summaryOf(log, { result, reader: READERS.creator, inbox: undefined })))).not.toContain('in your queue')
  })
})

describe("For you's actions are the panel's own, run through the panel's handlers", () => {
  const log = new SessionLog()
  log.turn([{ text: 'Planned.' }])
  const plan = activity({ activity: 'awaiting_approval', awaiting: { kind: 'plan', id: 'p1', since: '2026-12-18T14:20:00Z' }, lastRun: { turnId: 't1', outcome: 'completed', failureReason: null, finishedAt: null } })

  it('shows the refusal the panel shows, in the server\'s words', () => {
    const model = summaryOf(log, { status: { state: 'answered', activity: plan }, reader: READERS.creator })
    const shown = renderToStaticMarkup(view(model, run({ actions: { pending: false, refusal: 'Refused: not authorized', approve: () => {}, resume: () => {} } })))
    expect(shown).toContain('<p class="sp-refusal" role="alert">Refused: not authorized</p>')
  })

  it("draws For you's actions as secondary: the panel above carries the act's one filled action", () => {
    const model = summaryOf(log, { status: { state: 'answered', activity: plan }, reader: READERS.creator })
    const shown = renderToStaticMarkup(view(model))
    expect(shown).toContain('>Approve &amp; build</button>')
    expect(shown).not.toContain('btn primary')
  })

  it('offers a viewer nothing that writes', () => {
    const model = summaryOf(log, { status: { state: 'answered', activity: plan }, reader: READERS.viewer })
    const shown = text(renderToStaticMarkup(view(model)))
    expect(shown).not.toContain('Approve & build')
    expect(shown).toContain('Nothing waits on you.')
  })
})

describe("For you's words while a read is missing", () => {
  const log = new SessionLog()
  log.turn([{ text: 'Ran out of time.' }], { outcome: 'failed', reason: 'timeout' })
  const failed = activity({ activity: 'finished', lastRun: { turnId: 't1', outcome: 'failed', failureReason: 'timeout', finishedAt: null } })
  const completed = activity({ activity: 'finished', lastRun: { turnId: 't1', outcome: 'completed', failureReason: null, finishedAt: null } })

  it('says reading while the result or the reader is not read, never that nothing waits', () => {
    const result = text(html(summaryOf(log, { status: { state: 'answered', activity: completed }, result: { state: 'pending' } })))
    expect(result).toContain('Reading where the session stands…')
    expect(result).not.toContain('Nothing waits on you.')
    const reader = text(html(summaryOf(log, { status: { state: 'answered', activity: completed }, reader: null, readerRead: 'pending' })))
    expect(reader).toContain('Reading where the session stands…')
  })

  it('names what could not be read, alone or beside what it can still show', () => {
    const alone = text(html(summaryOf(log, { status: { state: 'answered', activity: completed }, result: { state: 'failed' } })))
    expect(alone).toContain("The session's result could not be read: nothing here says what waits on you.")
    expect(alone).not.toContain('Nothing waits on you.')
    const beside = text(html(summaryOf(log, { status: { state: 'answered', activity: failed }, result: { state: 'failed' }, reader: READERS.creator })))
    expect(beside).toContain('Resume turn')
    expect(beside).toContain("The session's result could not be read: what else waits on you is not known.")
    const state = text(html(summaryOf(log, { status: { state: 'failed' } })))
    expect(state).toContain("The session's state could not be read: nothing here says what waits on you.")
    const both = text(html(summaryOf(log, { status: { state: 'failed' }, result: { state: 'failed' }, reader: null, readerRead: 'failed' })))
    expect(both).toContain("The session's state, the session's result and who you are could not be read")
  })

  it('says that nothing waits only once the status, the result and the reader answered', () => {
    expect(text(html(summaryOf(log, { status: { state: 'answered', activity: completed } })))).toContain('Nothing waits on you.')
  })
})

describe("the review item's link", () => {
  // MUTATION TEST: drop isSafeHref from ReviewItem and re-run -- a
  // javascript: URL from the result read becomes a link.
  it('never links an address that is not http(s): it opens the review view instead', () => {
    const log = new SessionLog()
    log.turn([{ text: 'Opened.' }])
    const result = { state: 'answered' as const, outcome: outcome({ pullRequests: [pullRequest({ url: 'javascript:alert(1)' })] }) }
    const drawn = html(summaryOf(log, { result, reader: READERS.creator }))
    expect(drawn).not.toContain('javascript:')
    expect(text(drawn)).toContain('Open the review')
  })
})
