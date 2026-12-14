// turnRuntime.test.ts -- the timeline's runtime line (technical plan §45.3):
// the key each turn card carries (TurnNode.turnRef, timelineModel.ts), the
// join of that key to GET /api/sessions/:id/turns, and the line itself.
import { describe, expect, it } from 'vitest'

import type { SessionTurn } from '@narvi/contracts/rest-dtos'

import type { EventEnvelope } from '../../ws/types'
import { buildTimelineModel } from '../timelineModel'
import { indexSessionTurns, turnRuntimeLine, turnsRefreshKey } from '../turnRuntime'

let nextId = 1
function env(type: string, payload: unknown): EventEnvelope {
  return { id: nextId++, type, payload, createdAt: '2026-12-14T09:00:00Z' }
}

const receipt = (promptMessageId: string) => env('prompt_received', { messageId: `prompt_received:${promptMessageId}`, promptMessageId, duplicate: false })
const call = (callId: string) => env('tool_call', { messageId: `m-${callId}`, callId, toolName: 'Read', input: {} })
// The agent's end, naming the prompt it closes, or none as an agent built
// before ExecutionComplete.promptMessageId sends it.
const agentEnd = (promptMessageId?: string) =>
  env('execution_complete', { messageId: `end-${nextId}`, outcome: 'completed', reason: null, ...(promptMessageId === undefined ? {} : { promptMessageId }) })
const syntheticEnd = (turnId: string) => env('execution_complete', { turn_id: turnId, synthetic: true, dispatched: true, reason: 'timeout' })
const undeliveredEnd = (turnId: string) =>
  env('execution_complete', { turn_id: turnId, synthetic: true, dispatched: true, delivered: false, reason: 'prompt not delivered' })
const ready = (gen: number) => env('ready', { messageId: `ready-${nextId}`, gen })

function sessionTurn(over: Partial<SessionTurn>): SessionTurn {
  return {
    id: 't-x',
    status: 'completed',
    createdAt: '2026-12-14T09:00:00Z',
    dispatchedAt: '2026-12-14T09:00:01Z',
    dispatchedMessageId: null,
    modelId: 'anthropic/claude-haiku-4-5',
    effort: 'high',
    planMode: false,
    runtimeName: 'pi',
    runtimeVersion: '1.8.0',
    ...over,
  }
}

describe('TurnNode.turnRef -- the key a turn card joins the turns read on', () => {
  // Each case: the log, and the ref of each turn card it folds into.
  it.each([
    {
      name: 'by_message_id: an ended turn carries the promptMessageId its agent end names',
      events: [receipt('p1'), call('c1'), agentEnd('p1')],
      refs: [{ messageId: 'p1' }],
    },
    {
      // MUTATION TEST: keep the receipt's key when the agent's end names no
      // prompt and re-run -- the turn joins on a key its end never gave.
      name: 'no fallback: an agent end naming no prompt leaves its turn without a key, whatever its receipts',
      events: [receipt('p1'), call('c1'), agentEnd()],
      refs: [null],
    },
    {
      name: 'synthetic_turn_id: a turn the control plane ended carries the turn id its synthetic end names, over its receipt',
      events: [receipt('p1'), call('c1'), syntheticEnd('t1')],
      refs: [{ turnId: 't1' }],
    },
    {
      name: 'live_turn: the running turn carries its receipt, arrived after its first event',
      events: [call('c1'), receipt('p1'), call('c2')],
      refs: [{ messageId: 'p1' }],
    },
    {
      // MUTATION TEST: keep the FIRST receipt of an open turn (ignore a later
      // one when turnRef is already set) and re-run -- the ref is p1, the
      // first send's, which the turn no longer records.
      name: 'resent_turn: a live turn sent again to another sandbox joins on its last prompt, not its first',
      events: [receipt('p1'), call('c1'), receipt('p2'), call('c2')],
      refs: [{ messageId: 'p2' }],
    },
    {
      name: 'resent_turn, ended: the agent that ran it names the last prompt',
      events: [receipt('p1'), call('c1'), receipt('p2'), call('c2'), agentEnd('p2')],
      refs: [{ messageId: 'p2' }],
    },
    {
      name: 'two turns: a receipt between turns is the next turn\'s, never the ended one\'s',
      events: [receipt('p1'), call('c1'), agentEnd('p1'), receipt('p2'), call('c2')],
      refs: [{ messageId: 'p1' }, { messageId: 'p2' }],
    },
    {
      name: 'a prompt that never reached the sandbox: its card carries the synthetic end\'s turn id',
      events: [undeliveredEnd('t9')],
      refs: [{ turnId: 't9' }],
    },
    {
      // MUTATION TEST: leave pendingPromptMessageId set when a card takes it
      // and re-run -- the second card, opened with no receipt of its own,
      // carries the first turn's key.
      name: 'a receipt keys one card: a card opened with no receipt of its own has no key',
      events: [receipt('p1'), call('c1'), agentEnd('p1'), call('c2')],
      refs: [{ messageId: 'p1' }, null],
    },
    {
      name: 'cut agent: a receipt after the control plane ended a received turn keys no card, the late call\'s first',
      events: [receipt('pA'), call('a1'), syntheticEnd('tA'), receipt('pB'), call('a2')],
      refs: [{ turnId: 'tA' }, null],
    },
    {
      // MUTATION TEST: let notePromptReceipt write onto the open card while
      // receiptsNameNoCard is set and re-run -- the card holding a2 carries pB.
      name: 'cut agent: a receipt arriving inside the card the late call opened names it not',
      events: [receipt('pA'), call('a1'), syntheticEnd('tA'), call('a2'), receipt('pB'), call('b1')],
      refs: [{ turnId: 'tA' }, null],
    },
    {
      name: 'cut agent: a card keeps the key its own end gives it',
      events: [receipt('pA'), call('a1'), syntheticEnd('tA'), receipt('pB'), call('a2'), agentEnd('pA'), call('b1'), agentEnd('pB')],
      refs: [{ turnId: 'tA' }, { messageId: 'pA' }, { messageId: 'pB' }],
    },
    {
      // MUTATION TEST: drop the reset at a new generation's `ready` and
      // re-run -- the next turn's card stays without a key while it runs.
      name: 'cut agent: a new generation fences the old agent off, and its receipts key cards again',
      events: [receipt('pA'), call('a1'), syntheticEnd('tA'), ready(2), receipt('pB'), call('b1')],
      refs: [{ turnId: 'tA' }, { messageId: 'pB' }],
    },
    {
      name: 'cut agent: a reconnect of the same generation fences nothing off',
      events: [ready(1), receipt('pA'), call('a1'), syntheticEnd('tA'), ready(1), receipt('pB'), call('b1')],
      refs: [{ turnId: 'tA' }, null],
    },
    {
      // MUTATION TEST: set receiptsNameNoCard on every synthetic end and
      // re-run -- the next turn's card stays without a key, though the
      // ended turn's agent never ran.
      name: 'a turn that never reached its agent leaves no agent running: the next receipt keys its card',
      events: [receipt('pA'), call('a1'), undeliveredEnd('tA'), receipt('pB'), call('b1')],
      refs: [{ turnId: 'tA' }, { messageId: 'pB' }],
    },
  ])('$name', ({ events, refs }) => {
    expect(buildTimelineModel(events).turns.map((turn) => turn.turnRef)).toEqual(refs)
  })

  // A turn_deadline ends turn A while its agent keeps running; B is
  // dispatched to the same sandbox and acknowledged, A's agent sends a late
  // call, then its own end, then B runs. At every point of the log, a card
  // with a line shows the line of the turn whose events it holds (a1, a2:
  // A; b1: B), or none: never another turn's.
  it.each([
    { name: 'the agent end names its prompt', aEnd: () => agentEnd('pA') },
    { name: 'an agent built before the end named its prompt', aEnd: () => agentEnd() },
  ])('cut agent, $name: no card ever shows another turn\'s line', ({ aEnd }) => {
    const deadlineEnd = env('execution_complete', { turn_id: 'tA', synthetic: true, dispatched: true, reason: 'turn_deadline' })
    const log = [receipt('pA'), call('a1'), deadlineEnd, receipt('pB'), call('a2'), aEnd(), call('b1'), agentEnd('pB')]
    const lookup = indexSessionTurns([
      sessionTurn({ id: 'tA', dispatchedMessageId: 'pA', modelId: 'model-a', effort: 'high' }),
      sessionTurn({ id: 'tB', dispatchedMessageId: 'pB', modelId: 'model-b', effort: 'low' }),
    ])
    const ownerOf = { a: 'tA', b: 'tB' } as const
    for (let n = 1; n <= log.length; n++) {
      for (const card of buildTimelineModel(log.slice(0, n)).turns) {
        const owners = new Set(card.steps.flatMap((step) => step.toolCalls.map((c) => ownerOf[c.callId[0] as 'a' | 'b'])))
        const shown = lookup(card.turnRef)
        if (shown === null) continue
        expect({ prefix: n, owners: [...owners] }).toEqual({ prefix: n, owners: [shown.id] })
      }
    }
  })
})

describe('indexSessionTurns -- a ref names the read turn with that prompt messageId or that id', () => {
  const read = [sessionTurn({ id: 't1', dispatchedMessageId: 'p1' }), sessionTurn({ id: 't2', dispatchedMessageId: 'p2', runtimeName: 'opencode' })]
  const lookup = indexSessionTurns(read)
  it.each([
    { ref: { messageId: 'p2' }, want: 't2' },
    { ref: { turnId: 't1' }, want: 't1' },
    { ref: { messageId: 't1' }, want: null },
    { ref: { turnId: 'p1' }, want: null },
    { ref: null, want: null },
  ])('$ref -> $want', ({ ref, want }) => {
    expect(lookup(ref)?.id ?? null).toBe(want)
  })
})

describe('turnRuntimeLine -- one quiet line, a null part left out', () => {
  it.each([
    { name: 'runtime and version, model, effort', turn: sessionTurn({}), want: 'pi 1.8.0 · anthropic/claude-haiku-4-5 · high' },
    { name: 'no effort', turn: sessionTurn({ effort: null }), want: 'pi 1.8.0 · anthropic/claude-haiku-4-5' },
    { name: 'no model named', turn: sessionTurn({ modelId: null }), want: 'pi 1.8.0 · high' },
    { name: 'no version pinned', turn: sessionTurn({ runtimeVersion: null }), want: 'pi · anthropic/claude-haiku-4-5 · high' },
    { name: 'dispatched before the runtime was recorded', turn: sessionTurn({ runtimeName: null, runtimeVersion: null }), want: 'runtime not recorded · anthropic/claude-haiku-4-5 · high' },
    // MUTATION TEST: drop the dispatchedAt check and re-run -- a turn never
    // dispatched reads "runtime not recorded", which its failure card
    // already explains otherwise.
    { name: 'never dispatched', turn: sessionTurn({ dispatchedAt: null, dispatchedMessageId: null, runtimeName: null, runtimeVersion: null }), want: null },
  ])('$name', ({ turn, want }) => {
    expect(turnRuntimeLine(turn)).toBe(want)
  })
})

describe('turnsRefreshKey -- the timeline reads the turns again when a card gains its key or ends, not on every event', () => {
  const keyOf = (events: EventEnvelope[]) => turnsRefreshKey(buildTimelineModel(events).turns)
  const live = [call('c1')]
  const withReceipt = [call('c1'), receipt('p1')]
  // MUTATION TEST: leave `live` out of the key and re-run -- the live turn
  // ending no longer reads the turns again.
  it.each([
    { name: 'the live turn gains its receipt', before: live, after: withReceipt, changes: true },
    { name: 'the live turn ends', before: withReceipt, after: [...withReceipt, agentEnd('p1')], changes: true },
    { name: 'a synthetic end names the turn', before: withReceipt, after: [...withReceipt, syntheticEnd('t1')], changes: true },
    { name: 'a re-send replaces the receipt', before: withReceipt, after: [...withReceipt, receipt('p2')], changes: true },
    { name: 'a tool call in the live turn', before: withReceipt, after: [...withReceipt, call('c2')], changes: false },
  ])('$name: changes $changes', ({ before, after, changes }) => {
    expect(keyOf(after) !== keyOf(before)).toBe(changes)
  })
})
