// statePanel.test.tsx -- the Session view's state panel (§12.2 item 1;
// mockups decisions 67 and 68), in each state and each zero value the
// mockups draw, and for each reader: what happened, what happens next, who
// may act, and the actions offered, each a route's own. The model is
// statePanelModel.ts's derivePanel; the view is rendered whole with
// react-dom/server, the router's <Link> standing as a bare anchor.
import type { ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import type * as ReactRouter from '@tanstack/react-router'

import { StatePanelView } from '../StatePanel'
import { derivePanel, lastProgressEvent, NO_RECENT_EVENT_MS, segText, STOP_CONFIRM_TEXT, STOP_CONFIRM_TITLE, type PanelInput, type PanelModel } from '../statePanelModel'
import type { PanelActionsState, StopSessionState } from '../useSessionActions'
import { RESUME_EXPLANATION } from '../Timeline'
import { ABSENT_REVIEW, activity, NOW, outcome, panelInput, pullRequest, READERS, REVIEWED } from './fixtures/statePanel'

/** The log an input names; a log not read to its end (null) names nothing. */
function logOf(input: PanelInput): NonNullable<PanelInput['log']> {
  return input.log ?? { openTurn: null, lastEvent: null, bootPhases: [] }
}

vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  const { createElement } = await import('react')
  return { ...actual, Link: ({ children, className }: { children?: ReactNode; className?: string }) => createElement('a', { className }, children) }
})

const IDLE_ACTIONS: PanelActionsState = { pending: false, refusal: null, approve: () => {}, resume: () => {} }
const IDLE_STOP: StopSessionState = { confirming: null, pending: false, refusal: null, reached: null, askedAt: null, ask: () => {}, cancel: () => {}, confirm: () => {} }
const TARGETS = { liveTurnId: 'turn-1', openCallId: 'call-c9', failureId: 'turn-1', planId: 'p2' }

function render(model: PanelModel, options: { actions?: PanelActionsState; stop?: StopSessionState } = {}): string {
  return renderToStaticMarkup(<StatePanelView sessionId="s1" model={model} targets={TARGETS} actions={options.actions ?? IDLE_ACTIONS} stop={options.stop ?? IDLE_STOP} onReadAgain={() => {}} />)
}

/** The panel's text, tags dropped and entities read back, as a reader sees it. */
function text(model: PanelModel, options: Parameters<typeof render>[1] = {}): string {
  return render(model, options)
    .replace(/<[^>]+>/g, ' ')
    .replace(/&#x27;/g, "'")
    .replace(/&amp;/g, '&')
    .replace(/\s+/g, ' ')
    .trim()
}

const labels = (model: PanelModel) => model.actions.map((a) => a.label)
const WRITES = new Set(['approve', 'resume', 'reply', 'stop'])
const writes = (model: PanelModel) => model.actions.filter((a) => WRITES.has(a.kind)).map((a) => a.kind)

const answered = (overrides: Parameters<typeof activity>[0]): PanelInput['status'] => ({ state: 'answered', activity: activity(overrides) })
const running = answered({ activity: 'running', settled: false, inFlightTurn: { turnId: 't3', state: 'processing', dispatchedAt: '2026-12-18T14:31:00Z' }, suggestedDelaySeconds: 5 })
const queued = answered({ activity: 'queued', settled: false, pendingTurns: 1, sandboxStatus: 'booting', suggestedDelaySeconds: 10 })
const OPEN_TURN = { firstEventId: 1, calls: 9, openCall: { callId: 'c9', toolName: 'bash', input: { command: 'go test -race ./...' }, startedAt: '2026-12-18T14:36:00Z' } }
const QUIET = { stale: true, sinceMs: Date.parse('2026-12-18T14:36:00Z') }

/** Every panel state the status read can give, one input each, read by the given reader. */
function everyState(reader: PanelInput['reader'], result?: PanelInput['result']): Record<string, PanelInput> {
  const o = { reader, result }
  return {
    idle: panelInput(answered({ activity: 'idle' }), o),
    queued: panelInput(queued, o),
    queuedQuiet: panelInput(queued, { ...o, extra: { quiet: QUIET } }),
    live: panelInput(running, { ...o, extra: { log: { openTurn: OPEN_TURN, lastEvent: { type: 'tool_call', at: '2026-12-18T14:36:00Z' }, bootPhases: [] } } }),
    liveQuiet: panelInput(running, { ...o, extra: { quiet: QUIET, log: { openTurn: OPEN_TURN, lastEvent: { type: 'tool_call', at: '2026-12-18T14:36:00Z' }, bootPhases: [] } } }),
    delivering: panelInput(answered({ activity: 'delivering', lastRun: { turnId: 't3', outcome: 'completed', failureReason: null, finishedAt: '2026-12-18T14:39:00Z' } }), o),
    scheduled: panelInput(answered({ activity: 'scheduled' }), o),
    plan: panelInput(answered({ activity: 'awaiting_approval', awaiting: { kind: 'plan', id: 'p2', since: '2026-12-18T14:12:00Z' } }), { ...o, extra: { plan: { version: 2 } } }),
    step: panelInput(answered({ activity: 'awaiting_approval', awaiting: { kind: 'workflow_step', id: 'sr1', since: '2026-12-18T14:12:00Z' } }), o),
    escalation: panelInput(answered({ activity: 'awaiting_approval', awaiting: { kind: 'workflow_escalation', id: 'r1', since: '2026-12-18T14:12:00Z' } }), o),
    completed: panelInput(answered({ activity: 'finished', lastRun: { turnId: 't2', outcome: 'completed', failureReason: null, finishedAt: '2026-12-18T14:24:10Z' } }), o),
    failed: panelInput(answered({ activity: 'finished', lastRun: { turnId: 't3', outcome: 'failed', failureReason: 'timeout', finishedAt: '2026-12-18T14:36:51Z' } }), o),
    stopped: panelInput(answered({ activity: 'finished', lastRun: { turnId: 't3', outcome: 'cancelled', failureReason: 'cancelled', finishedAt: '2026-12-18T14:40:12Z' } }), o),
    noRun: panelInput(answered({ activity: 'finished', lastRun: null }), o),
  }
}

describe('the panel in each state (decision 67)', () => {
  it('while the history loads: concludes nothing, counts the events read', () => {
    const model = derivePanel({ ...panelInput(running), historyLoaded: false })
    expect(model.key).toBe('history_loading')
    expect(text(model)).toContain('Loading history')
    expect(text(model)).toContain('412 events so far')
    expect(text(model)).toContain('Nothing is concluded until the history is complete.')
    expect(model.actions).toEqual([])
  })

  // MUTATION TEST: drop derivePanel's history_failed branch, or its Read
  // again, and re-run -- a history whose read stopped short, the status read
  // pending, says it is still loading, or offers no way to read it again.
  it('a history whose read stopped short, the status read pending: says so, counts the events read, offers Read again', () => {
    const model = derivePanel({ ...panelInput({ state: 'pending' }), historyLoaded: false, historyFailed: true, log: null })
    expect(model.key).toBe('history_failed')
    const t = text(model)
    expect(t).toContain('History not read in full')
    expect(t).toContain("The session's history could not be read in full")
    expect(t).toContain('412 events read')
    expect(t).toContain('Nothing is concluded until the history is complete.')
    expect(t).not.toContain('Loading history')
    expect(model.tone).toBe('neutral')
    // Read again, as a failed status read offers it: the same control, the same words.
    const statusFailed = derivePanel(panelInput({ state: 'failed', failedAt: NOW }))
    expect(model.actions).toEqual(statusFailed.actions)
    expect(model.actions).toEqual([{ kind: 'read_again', label: 'Read again', filled: false }])
  })

  // MUTATION TEST: rank history_failed above the activity again (drop the
  // status read's pending from its branch) and re-run -- a history read
  // short of its end hides Approve, Resume, Stop and who may act, though
  // the status read answered them.
  it.each(['idle', 'delivering', 'scheduled', 'plan', 'step', 'escalation', 'completed', 'stopped', 'noRun'])(
    'a history read short of its end, the status read answered: %s keeps its state, its actions and who may act',
    (state) => {
      const input = everyState(READERS.creator)[state]
      if (input === undefined) throw new Error(`no state ${state}`)
      const whole = derivePanel(input)
      const cut = derivePanel({ ...input, historyLoaded: false, historyFailed: true, log: null })
      expect(cut.key).toBe(whole.key)
      expect(cut.fact).toEqual(whole.fact)
      expect(cut.actions).toEqual(whole.actions)
      expect(cut.who).toBe(whole.who)
    },
  )

  it('a history read short of its end, a failed run: Resume and who may resume, no failure to open in a cut log', () => {
    const input = everyState(READERS.creator).failed
    if (input === undefined) throw new Error('no failed state')
    const cut = derivePanel({ ...input, historyLoaded: false, historyFailed: true, log: null })
    expect(cut.key).toBe('failed')
    expect(labels(cut)).toEqual(['Resume turn'])
    expect(cut.who).toBe(derivePanel(input).who)
  })

  // MUTATION TEST: read the log whatever it holds (drop `?? UNREAD_LOG`'s
  // null, the quiet's guard, or Open failure's) and re-run -- a cut log
  // names an open call, a last event, a quiet or a failure to open.
  it('a log not read to its end names nothing: no call, no last event, no quiet, no failure to open', () => {
    const states = everyState(READERS.creator)
    const live = derivePanel({ ...states.live!, log: null })
    expect(live.key).toBe('live')
    expect(segText(live.fact)).toBe('Turn 3 is running')
    expect(live.when).toBeNull()
    expect(labels(live)).toEqual([])
    const quiet = derivePanel({ ...states.liveQuiet!, log: null })
    expect(quiet.key).toBe('live')
    const queuedQuiet = derivePanel({ ...states.queuedQuiet!, log: null })
    expect(queuedQuiet.key).toBe('queued')
    expect(labels(derivePanel({ ...states.failed!, log: null }))).toEqual(['Resume turn'])
    expect(labels(derivePanel(states.failed!))).toEqual(['Resume turn', 'Open failure'])
  })

  it('a history read to its end once stays loaded: a later pass that stops short changes nothing here', () => {
    expect(derivePanel({ ...panelInput(running), historyFailed: true }).key).toBe('live')
  })

  it('a failed status read said as such, never finished, with Read again', () => {
    const model = derivePanel(panelInput({ state: 'failed', failedAt: NOW }))
    expect(model.key).toBe('status_failed')
    const t = text(model)
    expect(t).toContain('State not available')
    expect(t).toContain("The session's state could not be read")
    expect(t).toContain('Nothing here says it finished')
    expect(t).not.toMatch(/Completed|Finished/)
    expect(labels(model)).toEqual(['Read again'])
  })

  it('a failed status read is said as such even while the history loads', () => {
    expect(derivePanel({ ...panelInput({ state: 'failed', failedAt: NOW }), historyLoaded: false }).key).toBe('status_failed')
    expect(derivePanel({ ...panelInput({ state: 'failed', failedAt: NOW }), historyLoaded: false, historyFailed: true }).key).toBe('status_failed')
  })

  it('a status read not answered yet concludes nothing', () => {
    const model = derivePanel(panelInput({ state: 'pending' }))
    expect(model.key).toBe('status_pending')
    expect(model.actions).toEqual([])
    expect(text(model)).toContain('Nothing is concluded until the status read answers.')
  })

  it('idle: No turn yet, the first message starts the sandbox', () => {
    const model = derivePanel(everyState(READERS.creator).idle)
    expect(text(model)).toContain('No turn yet')
    expect(text(model)).toContain('Nothing has been asked yet')
    expect(text(model)).toContain('Who may write: you, who started it, members who joined it, maintainers and admins')
  })

  it('queued: names the queued turn and the boot phases, offers no Stop before 60 s', () => {
    const input = everyState(READERS.creator).queued
    const model = derivePanel({
      ...input,
      oldestPending: { id: 't4', createdAt: '2026-12-18T14:39:02Z' },
      log: {
        ...logOf(input),
        bootPhases: [
          { phase: 'clone', startedAt: '2026-12-18T14:39:03Z', endedAt: '2026-12-18T14:39:06Z', seconds: 3.1, open: false },
          { phase: 'deps', startedAt: '2026-12-18T14:39:06Z', endedAt: null, seconds: null, open: true },
        ],
      },
    })
    expect(model.key).toBe('queued')
    expect(segText(model.fact)).toBe('Turn 4 is queued, not started')
    expect(segText(model.next)).toBe('The sandbox is booting: clone 3.1 s, deps….')
    expect(model.actions).toEqual([])
  })

  it('live: Turn 3 running and its calls, Jump to live', () => {
    const model = derivePanel(everyState(READERS.creator).live)
    expect(model.key).toBe('live')
    expect(model.mark).toBeNull()
    expect(segText(model.fact)).toBe('Turn 3 is running, 9 calls so far')
    expect(labels(model)).toEqual(['Jump to live'])
    expect(render(model)).toContain('class="smark spk"')
  })

  it('live with an escalation open: the second half names the gate and its action', () => {
    const input = everyState(READERS.creator).live
    const status = answered({
      activity: 'running',
      settled: false,
      inFlightTurn: { turnId: 't3', state: 'processing', dispatchedAt: '2026-12-18T14:31:00Z' },
      awaiting: { kind: 'workflow_escalation', id: 'r1', since: '2026-12-18T14:32:00Z' },
    })
    const model = derivePanel({ ...input, status })
    expect(model.key).toBe('live')
    expect(segText(model.next)).toContain('A workflow run escalated for review at ')
    expect(labels(model)).toEqual(['Jump to live', 'Open runs'])
  })

  it('live, no event for 60 s, a call open: names the call, offers Open call and Stop session', () => {
    const model = derivePanel(everyState(READERS.creator).liveQuiet)
    expect(model.key).toBe('live_quiet')
    expect(segText(model.fact)).toBe('Call sent 4 min ago, no result')
    expect(segText(model.when)).toContain('bash · go test -race ./... · turn 3 · ')
    expect(labels(model)).toEqual(['Open call', 'Stop session'])
    expect(render(model)).toContain('class="btn danger"')
  })

  it('live, no event for 60 s, no call open: Turn 3 has sent nothing, Open turn and Stop session', () => {
    const input = everyState(READERS.creator).liveQuiet
    const model = derivePanel({ ...input, log: { ...logOf(input), openTurn: { ...OPEN_TURN, openCall: null }, lastEvent: { type: 'token', at: '2026-12-18T14:36:00Z' } } })
    expect(segText(model.fact)).toBe('Turn 3 has sent nothing for 4 min')
    expect(segText(model.when)).toContain("last event: the agent's text · ")
    expect(labels(model)).toEqual(['Open turn', 'Stop session'])
  })

  it('queued, no event for 60 s: names the last boot phase, offers Stop session', () => {
    const input = everyState(READERS.creator).queuedQuiet
    const model = derivePanel({
      ...input,
      oldestPending: { id: 't4', createdAt: '2026-12-18T14:36:00Z' },
      log: { ...logOf(input), bootPhases: [{ phase: 'deps', startedAt: '2026-12-18T14:36:30Z', endedAt: null, seconds: null, open: true }] },
    })
    expect(model.key).toBe('queued_quiet')
    expect(segText(model.fact)).toBe('Turn 4 queued 4 min ago, no event since')
    expect(segText(model.when)).toContain('last boot phase: deps · ')
    expect(labels(model)).toEqual(['Stop session'])
  })

  it('delivering and scheduled say what their definitions say, and offer nothing', () => {
    const delivering = derivePanel(everyState(READERS.creator).delivering)
    expect(segText(delivering.fact)).toBe('Turn 3 completed, pushing the branch')
    expect(segText(delivering.next)).toBe('The pull request opens with no new input.')
    const scheduled = derivePanel(everyState(READERS.creator).scheduled)
    expect(segText(scheduled.fact)).toBe('Work is scheduled, no turn yet')
    expect(delivering.actions).toEqual([])
    expect(scheduled.actions).toEqual([])
  })

  it('awaiting a plan: plan v2, the build model, Open plan v2 and Approve & build filled', () => {
    const input = everyState(READERS.creator).plan
    const model = derivePanel({ ...input, build: { modelId: 'anthropic/claude-opus-5', effort: 'high' } })
    expect(model.overline).toBe('Awaiting your approval')
    expect(segText(model.fact)).toBe('Plan v2 is awaiting approval')
    expect(segText(model.next)).toBe('Approve & build starts the build turn on anthropic/claude-opus-5 · high.')
    expect(model.actions.map((a) => [a.label, a.filled])).toEqual([
      ['Open plan v2', false],
      ['Approve & build', true],
    ])
  })

  it('awaiting a workflow step: Open runs, where the decision is taken', () => {
    const model = derivePanel(everyState(READERS.creator).step)
    expect(segText(model.fact)).toBe('A workflow step is awaiting a decision')
    expect(labels(model)).toEqual(['Open runs'])
  })

  it('an escalated workflow run: Open runs and Reply, new work answering it', () => {
    const model = derivePanel(everyState(READERS.creator).escalation)
    expect(segText(model.fact)).toBe('A workflow run escalated for review')
    expect(labels(model)).toEqual(['Open runs', 'Reply'])
  })

  it('finished, the last run completed: its pull request and review, Open PR and Reply', () => {
    const input = everyState(READERS.creator).completed
    const result: PanelInput['result'] = {
      state: 'answered',
      outcome: outcome({ lastRun: { turnId: 't2', outcome: 'completed', failureReason: null, startedAt: '2026-12-18T14:20:00Z', finishedAt: '2026-12-18T14:24:10Z', costUsd: 0.31, planMode: false, summary: { text: null, truncated: false, cut: null } }, pullRequests: [pullRequest()], reviewScope: 'produced' }),
    }
    const model = derivePanel({ ...input, result })
    expect(segText(model.fact)).toBe('Turn 2 completed, PR #1204 opened')
    expect(segText(model.when)).toContain('$0.31')
    expect(segText(model.next)).toBe('Its code review asks for a person: medium risk, current.')
    expect(model.actions.map((a) => [a.kind, a.label, a.href])).toEqual([
      ['open_pr', 'Open PR #1204', 'https://github.example/acme/narvi/pull/1204'],
      ['reply', 'Reply', undefined],
    ])
  })

  it('finished, the last run failed: its reason, what Resume does, Resume turn filled and Open failure', () => {
    const model = derivePanel(everyState(READERS.creator).failed)
    expect(model.overline).toBe('Failed')
    expect(segText(model.fact)).toBe('Turn 3 ran out of time')
    expect(segText(model.when)).toContain('reason: timeout')
    expect(segText(model.next)).toBe(RESUME_EXPLANATION)
    expect(model.actions.map((a) => [a.label, a.filled])).toEqual([
      ['Resume turn', true],
      ['Open failure', false],
    ])
  })

  it.each([
    ['never_started', 'Turn 3 never started'],
    ['failed', 'Turn 3 failed'],
    [null, 'Turn 3 failed'],
  ] as const)('a failed run whose reason is %s reads "%s"', (reason, fact) => {
    const input = everyState(READERS.creator).failed
    const model = derivePanel({ ...input, status: answered({ activity: 'finished', lastRun: { turnId: 't3', outcome: 'failed', failureReason: reason, finishedAt: null } }) })
    expect(segText(model.fact)).toBe(fact)
    expect(segText(model.when)).toBe(`reason: ${reason ?? 'not recorded'}`)
  })

  it('finished, the last run stopped: Stopped, Resume turn and Reply, neither filled', () => {
    const model = derivePanel(everyState(READERS.creator).stopped)
    expect(model.overline).toBe('Stopped')
    expect(segText(model.fact)).toBe('Turn 3 was stopped')
    expect(model.actions.map((a) => [a.label, a.filled])).toEqual([
      ['Resume turn', false],
      ['Reply', false],
    ])
  })

  it('finished, no turn ran: No run, Reply', () => {
    const model = derivePanel(everyState(READERS.creator).noRun)
    expect(model.overline).toBe('No run')
    expect(segText(model.fact)).toBe('No turn has run')
    expect(labels(model)).toEqual(['Reply'])
  })

  it('an activity this view does not know: said as sent, nothing concluded', () => {
    const model = derivePanel(panelInput(answered({ activity: 'rehearsing' as never })))
    expect(model.key).toBe('unknown_activity')
    expect(model.actions).toEqual([])
  })

  it('every state reads without color: no two marks and overlines alike', () => {
    const seen = new Set<string>()
    for (const input of Object.values(everyState(READERS.creator))) {
      const m = derivePanel(input)
      seen.add(`${m.mark ?? 'spark'} ${m.overline}`)
    }
    expect(seen.size).toBe(Object.keys(everyState(READERS.creator)).length - 1) // live_quiet and queued_quiet share No recent event
  })

  it('offers at most one filled action in any state', () => {
    for (const reader of Object.values(READERS)) {
      for (const input of Object.values(everyState(reader))) {
        expect(derivePanel(input).actions.filter((a) => a.filled).length).toBeLessThanOrEqual(1)
      }
    }
  })
})

describe('zero values the mockups draw', () => {
  it('a truncated turns read names no turn by number', () => {
    const input = everyState(READERS.creator).live
    const model = derivePanel({ ...input, turnRank: () => null })
    expect(segText(model.fact)).toBe('The open turn is running, 9 calls so far')
    expect(segText(derivePanel({ ...everyState(READERS.creator).failed, turnRank: () => null }).fact)).toBe('The last run ran out of time')
    expect(segText(derivePanel({ ...everyState(READERS.creator).queued, turnRank: () => null }).fact)).toBe('A turn is queued, not started')
  })

  it('a running turn with no call yet says no count', () => {
    const input = everyState(READERS.creator).live
    expect(segText(derivePanel({ ...input, log: { ...logOf(input), openTurn: { ...OPEN_TURN, calls: 0, openCall: null } } }).fact)).toBe('Turn 3 is running')
  })

  it('a completed run that opened no pull request, and an unpriced run never shown as $0', () => {
    const input = everyState(READERS.creator).completed
    const result: PanelInput['result'] = {
      state: 'answered',
      outcome: outcome({ lastRun: { turnId: 't2', outcome: 'completed', failureReason: null, startedAt: '2026-12-18T14:20:00Z', finishedAt: '2026-12-18T14:24:10Z', costUsd: null, planMode: false, summary: { text: null, truncated: false, cut: null } } }),
    }
    const model = derivePanel({ ...input, result })
    expect(segText(model.fact)).toBe('Turn 2 completed')
    expect(segText(model.when)).not.toContain('$')
    expect(labels(model)).toEqual(['Reply'])
  })

  it("a pull request whose review is absent says no code review has run on it", () => {
    const input = everyState(READERS.creator).completed
    const result: PanelInput['result'] = {
      state: 'answered',
      outcome: outcome({ lastRun: { turnId: 't2', outcome: 'completed', failureReason: null, startedAt: '2026-12-18T14:20:00Z', finishedAt: null, costUsd: 0.3, planMode: false, summary: { text: null, truncated: false, cut: null } }, pullRequests: [pullRequest({ review: ABSENT_REVIEW })] }),
    }
    expect(segText(derivePanel({ ...input, result }).next)).toBe('No code review has run on it yet.')
  })

  it('a plan the plans read has not named yet: A plan, Open plan', () => {
    const model = derivePanel({ ...everyState(READERS.creator).plan, plan: null })
    expect(segText(model.fact)).toBe('A plan is awaiting approval')
    expect(labels(model)[0]).toBe('Open plan')
  })
})

describe('who may act, and the actions each reader is offered (§13.3)', () => {
  // MUTATION TEST: offer approve/resume/reply regardless of rights in
  // derivePanel and re-run -- a viewer and another member get actions that write.
  it("a viewer's panel offers no action that writes, in any state", () => {
    for (const [state, input] of Object.entries(everyState(READERS.viewer))) {
      expect([state, writes(derivePanel(input))]).toEqual([state, []])
    }
    expect(derivePanel(everyState(READERS.viewer).failed).who).toBe('You can read this session. Ana Ruiz, who started it, members who joined it, maintainers and admins may resume it.')
  })

  it("a member's panel on a session another member started offers no action that writes", () => {
    for (const [state, input] of Object.entries(everyState(READERS.otherMember))) {
      expect([state, writes(derivePanel(input))]).toEqual([state, []])
    }
    expect(derivePanel(everyState(READERS.otherMember).plan).who).toBe(
      'Who may approve: Ana Ruiz, who started it, members who joined it, maintainers and admins; this view offers it to the member who started it',
    )
  })

  it('the member who started the session is offered Approve & build, Resume, Reply and Stop session', () => {
    const all = everyState(READERS.creator)
    expect(writes(derivePanel(all.plan))).toEqual(['approve'])
    expect(writes(derivePanel(all.failed))).toEqual(['resume'])
    expect(writes(derivePanel(all.stopped))).toEqual(['resume', 'reply'])
    expect(writes(derivePanel(all.liveQuiet))).toEqual(['stop'])
  })

  const reviewResult: PanelInput['result'] = { state: 'answered', outcome: outcome({ reviewedPullRequest: REVIEWED, reviewScope: 'reviewed' }) }

  it("a member's own pull request review session offers no Stop", () => {
    const model = derivePanel(everyState(READERS.creator, reviewResult).liveQuiet)
    expect(writes(model)).toEqual([])
    expect(model.who).toBe("Stopping a pull request's review session is a maintainer's or an admin's")
    expect(segText(model.next)).toContain('whether the reviewer is still working')
  })

  it.each([
    ['an administrator', READERS.admin],
    ['a maintainer', READERS.maintainer],
  ])("%s's panel on a pull request's review session offers Stop", (_who, reader) => {
    const model = derivePanel(everyState(reader, reviewResult).liveQuiet)
    expect(writes(model)).toEqual(['stop'])
    expect(model.who).toBe('Who may stop it: maintainers and admins')
  })

  it.each([
    ['not yet answered', { state: 'pending' } as const],
    ['failed', { state: 'failed' } as const],
  ])('a result read %s offers a member no Stop, and an administrator and a maintainer Stop', (_how, result) => {
    expect(writes(derivePanel(everyState(READERS.creator, result).liveQuiet))).toEqual([])
    expect(writes(derivePanel(everyState(READERS.creator, result).queuedQuiet))).toEqual([])
    expect(writes(derivePanel(everyState(READERS.admin, result).liveQuiet))).toEqual(['stop'])
    expect(writes(derivePanel(everyState(READERS.maintainer, result).liveQuiet))).toEqual(['stop'])
  })

  it('a session with no creator names none, and offers a member nothing that writes', () => {
    const input = panelInput(answered({ activity: 'finished', lastRun: { turnId: 't3', outcome: 'failed', failureReason: 'timeout', finishedAt: null } }), { creator: null })
    const model = derivePanel(input)
    expect(writes(model)).toEqual([])
    expect(model.who).toBe('Who may resume: members who joined it, maintainers and admins; this view offers it to maintainers and admins')
  })
})

describe('Stop session in the panel (decision 68)', () => {
  // MUTATION TEST: offer Stop in the live state, not only once 60 s have
  // passed with no event, and re-run -- Stop shows on a live turn at once.
  it('is absent until 60 s pass with no event on an open turn, and present after', () => {
    const all = everyState(READERS.creator)
    expect(labels(derivePanel(all.live))).not.toContain('Stop session')
    expect(labels(derivePanel(all.queued))).not.toContain('Stop session')
    expect(labels(derivePanel(all.liveQuiet))).toContain('Stop session')
    expect(labels(derivePanel(all.queuedQuiet))).toContain('Stop session')
  })

  it('is absent from the panel once no turn is open', () => {
    const all = everyState(READERS.admin)
    for (const key of ['idle', 'delivering', 'scheduled', 'plan', 'step', 'escalation', 'completed', 'failed', 'stopped', 'noRun']) {
      const input = all[key]
      if (input === undefined) throw new Error(`no state ${key}`)
      expect(labels(derivePanel(input)), key).not.toContain('Stop session')
    }
  })

  it('waits 60 s, a named constant', () => {
    expect(NO_RECENT_EVENT_MS).toBe(60_000)
  })

  it('asks first: the confirmation says it also stops every session this one started', () => {
    const model = derivePanel(everyState(READERS.creator).liveQuiet)
    const t = text(model, { stop: { ...IDLE_STOP, confirming: 'panel' } })
    expect(t).toContain(STOP_CONFIRM_TITLE)
    expect(t).toContain(STOP_CONFIRM_TEXT)
    expect(STOP_CONFIRM_TEXT).toBe('It also stops every session this one started, and their open turns.')
    expect(render(model, { stop: { ...IDLE_STOP, confirming: 'panel' } })).toContain('role="alertdialog"')
    // While it asks, the panel's own Stop button gives way to the confirmation's.
    expect(t.match(/Stop session/g)?.length).toBe(1)
  })

  it("the rail's confirmation does not open in the panel", () => {
    const model = derivePanel(everyState(READERS.creator).liveQuiet)
    expect(render(model, { stop: { ...IDLE_STOP, confirming: 'rail' } })).not.toContain('alertdialog')
  })
})

describe('a refusal shows with the server\'s text (403, 409)', () => {
  it.each([
    ['403', 'Refused: not authorized to perform this action'],
    ['409', 'Refused: a turn is already pending, dispatched, or processing for this session'],
  ])('an action refused with %s says why, in the server\'s words', (_code, refusal) => {
    const model = derivePanel(everyState(READERS.creator).failed)
    const html = render(model, { actions: { ...IDLE_ACTIONS, refusal } })
    expect(html).toContain('role="alert"')
    expect(text(model, { actions: { ...IDLE_ACTIONS, refusal } })).toContain(refusal)
  })

  it("a stop refused says why where it was asked", () => {
    const model = derivePanel(everyState(READERS.creator).liveQuiet)
    const refused = { ...IDLE_STOP, refusal: 'Refused: not authorized to perform this action', askedAt: 'panel' as const }
    expect(text(model, { stop: refused })).toContain('Refused: not authorized to perform this action')
    expect(text(model, { stop: { ...refused, askedAt: 'rail' } })).not.toContain('Refused')
  })
})

describe('values this view does not know', () => {
  // MUTATION TEST: let an unknown awaiting.kind fall into the escalation and
  // re-run -- it offers Reply.
  it('an awaiting.kind it does not know is neutral, with no action', () => {
    const status = answered({ activity: 'awaiting_approval', awaiting: { kind: 'question' as never, id: 'q1', since: '2026-12-18T14:12:00Z' } })
    for (const reader of Object.values(READERS)) {
      const model = derivePanel(panelInput(status, { reader }))
      expect(model.key).toBe('awaiting_unknown')
      expect(model.tone).toBe('neutral')
      expect(model.actions).toEqual([])
    }
  })

  // MUTATION TEST: read an unknown outcome as failed and re-run -- it reads Failed and offers Resume.
  it('a lastRun.outcome it does not know is never read as failed', () => {
    const model = derivePanel(panelInput(answered({ activity: 'finished', lastRun: { turnId: 't3', outcome: 'abandoned' as never, failureReason: null, finishedAt: null } })))
    expect(model.key).toBe('unknown_outcome')
    expect(model.tone).toBe('neutral')
    expect(model.overline).not.toBe('Failed')
    expect(model.actions).toEqual([])
  })
})

describe('a heartbeat is not progress (a default, docs/DECISIONS.md)', () => {
  const env = (id: number, type: string, at: string) => ({ id, type, payload: {}, createdAt: at })
  it('names the latest event that is not a heartbeat', () => {
    expect(lastProgressEvent([env(1, 'tool_call', '2026-12-18T14:30:00Z'), env(2, 'heartbeat', '2026-12-18T14:30:30Z'), env(3, 'heartbeat', '2026-12-18T14:31:00Z')])).toEqual({ type: 'tool_call', at: '2026-12-18T14:30:00Z' })
    expect(lastProgressEvent([env(1, 'heartbeat', '2026-12-18T14:30:30Z')])).toBeNull()
    expect(lastProgressEvent([env(1, 'heartbeat', '2026-12-18T14:30:30Z'), env(2, 'token', '2026-12-18T14:31:00Z')])).toEqual({ type: 'token', at: '2026-12-18T14:31:00Z' })
  })

  it('a queued turn with no progress says no progress came, never that the sandbox reported nothing', () => {
    const next = segText(derivePanel(everyState(READERS.creator).queuedQuiet).next)
    expect(next).toBe('No progress has come since: the log alone does not say whether the turn will start.')
    expect(next).not.toContain('reported nothing')
  })
})
