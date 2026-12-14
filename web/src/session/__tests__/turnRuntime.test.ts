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
      events: [env('execution_complete', { turn_id: 't9', synthetic: true, dispatched: true, delivered: false, reason: 'prompt not delivered' })],
      refs: [{ turnId: 't9' }],
    },
  ])('$name', ({ events, refs }) => {
    expect(buildTimelineModel(events).turns.map((turn) => turn.turnRef)).toEqual(refs)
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
