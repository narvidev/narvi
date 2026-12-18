// Every event the demo stores reads as the app reads a deployment's: each
// agent event passes the app's own narrowing (session/eventPayloads.ts),
// each event the control plane writes (a sandbox status, the synthetic end
// of a turn), which no contract types, passes the reader the app has for
// it, and each session folds into the timeline it is meant to show. The
// agent events are typed by the contract at compile time already; this is
// the runtime half for the shapes no contract covers.
import { beforeAll, describe, expect, it } from 'vitest'

import type { SessionTurn } from '@narvi/contracts/rest-dtos'

import * as endpoints from '../../api/endpoints'
import { parseArtifacts } from '../../session/artifactPayloads'
import {
  asArtifact,
  asBootProgress,
  asPromptReceived,
  asReady,
  asSessionTitle,
  asStepFinish,
  asStepStart,
  asSubTaskFinish,
  asSubTaskStart,
  asToken,
  asToolCall,
  asToolResult,
  asTurnEnd,
  asWarning,
} from '../../session/eventPayloads'
import { runtimeLabel } from '../../session/sandboxRail'
import { asSandboxStatusChange } from '../../session/sandboxSnapshot'
import { buildTimelineModel, type TurnNode } from '../../session/timelineModel'
import { indexSessionTurns, turnRuntimeLine } from '../../session/turnRuntime'
import type { EventEnvelope } from '../../ws/types'
import { SESSION_IDS, SESSION_SEEDS } from '../sessions'
import { startDemo } from './harness'

const READERS: Record<string, (env: EventEnvelope) => unknown> = {
  tool_call: asToolCall,
  tool_result: asToolResult,
  step_start: asStepStart,
  step_finish: asStepFinish,
  token: asToken,
  execution_complete: asTurnEnd,
  sub_task_start: asSubTaskStart,
  sub_task_finish: asSubTaskFinish,
  artifact: asArtifact,
  session_title: asSessionTitle,
  boot_progress: asBootProgress,
  ready: asReady,
  warning: asWarning,
  sandbox_status: asSandboxStatusChange,
  prompt_received: asPromptReceived,
}

/** Event types the session view does not read at all: stored, replayed, and never narrowed. */
const UNREAD = new Set(['push_complete'])

/** envelopes reads an events page the way ws/sessionStream.ts does: an element that is not an event is dropped, never cast. */
function envelopes(raw: readonly { [k: string]: unknown }[]): EventEnvelope[] {
  return raw.flatMap((e) => (typeof e.id === 'number' && typeof e.type === 'string' && typeof e.createdAt === 'string' ? [{ id: e.id, type: e.type, payload: e.payload, createdAt: e.createdAt }] : []))
}

/** lines is each card's runtime line, as the timeline shows it: the card's key looked up in the turns read. */
function lines(cards: readonly TurnNode[], turns: readonly SessionTurn[]): (string | null)[] {
  const lookup = indexSessionTurns([...turns])
  return cards.map((card) => {
    const turn = lookup(card.turnRef)
    return turn === null ? null : turnRuntimeLine(turn)
  })
}

async function playedOut(): Promise<{ logs: Map<string, EventEnvelope[]>; turns: Map<string, SessionTurn[]> }> {
  const demo = startDemo('admin', { startLive: true })
  try {
    await endpoints.createTurn(SESSION_IDS.failed, { prompt: 'Resume', modelId: null, effort: null, planMode: false })
    await endpoints.approvePlan(SESSION_IDS.plan, (await endpoints.listDecisionInbox()).items.find((i) => i.planId !== null)?.planId ?? '')
    await endpoints.createTurn(SESSION_IDS.done, { prompt: 'Also bump pgx in the worker', modelId: 'anthropic/claude-sonnet-5', effort: 'low', planMode: false })
    await endpoints.createTurn(SESSION_IDS.live, { prompt: 'Plan the docs update', modelId: null, effort: null, planMode: true })
    await demo.scheduler.advance(10 * 60_000)
    const logs = new Map<string, EventEnvelope[]>()
    const turns = new Map<string, SessionTurn[]>()
    for (const seed of SESSION_SEEDS) {
      // Every page of the log, as the app's stream reads it; every session's
      // fits one page of 200 but the long one, whose turns outnumber what
      // the turns read lists.
      const long = seed.session.id === SESSION_IDS.long
      const events: EventEnvelope[] = []
      let cursor: string | undefined
      let pages = 0
      do {
        const page = await endpoints.listSessionEvents(seed.session.id, cursor === undefined ? { limit: 200 } : { limit: 200, cursor })
        events.push(...envelopes(page.events))
        cursor = page.nextCursor ?? undefined
        pages += 1
      } while (cursor !== undefined)
      expect(pages > 1).toBe(long)
      logs.set(seed.session.id, events)
      const read = await endpoints.listSessionTurns(seed.session.id)
      expect(read.truncated).toBe(long)
      turns.set(seed.session.id, read.turns)
    }
    return { logs, turns }
  } finally {
    demo.restore()
  }
}

describe('demo scripts', () => {
  let logs = new Map<string, EventEnvelope[]>()
  let turnsRead = new Map<string, SessionTurn[]>()
  beforeAll(async () => {
    ;({ logs, turns: turnsRead } = await playedOut())
  })

  it.each(SESSION_SEEDS.map((s) => [s.session.title ?? s.session.id, s.session.id] as const))('%s: every event passes the reader the app has for it', (_title, id) => {
    const events = logs.get(id) ?? []
    expect(events.length).toBeGreaterThan(0)
    const unreadable = events.filter((env) => !UNREAD.has(env.type) && (READERS[env.type] === undefined || READERS[env.type]?.(env) === null))
    expect(unreadable.map((env) => `${env.id} ${env.type}`)).toEqual([])
  })

  const outcomes = (id: string) => buildTimelineModel(logs.get(id) ?? []).turns.map((t) => t.outcome)

  it('every ready reports a stamped fingerprint, which the rail shows by the first seven characters of each', () => {
    const readies = [...logs.values()].flat().flatMap((env) => {
      const ready = asReady(env)
      return ready === null ? [] : [ready]
    })
    expect(readies.length).toBeGreaterThan(0)
    for (const ready of readies) {
      expect(ready.agentVersion).toMatch(/^[0-9a-f]{40}$/)
      expect(ready.imageDigest).toMatch(/^sha256:[0-9a-f]{64}$/)
      expect(runtimeLabel(ready.agentVersion, ready.imageDigest)).toBe(`${ready.agentVersion.slice(0, 7)} · img ${ready.imageDigest.slice('sha256:'.length, 'sha256:'.length + 7)}`)
    }
  })

  it('the live session runs one turn to completion, every tool call answered, its sub-agent lane closed', () => {
    const model = buildTimelineModel(logs.get(SESSION_IDS.live) ?? [])
    expect(model.turns.map((t) => t.outcome?.outcome)).toEqual(['completed', 'completed'])
    const calls = model.turns[0]?.steps.flatMap((s) => s.toolCalls) ?? []
    expect(calls.every((c) => c.result !== null && !c.result.isError)).toBe(true)
    expect(calls.flatMap((c) => c.subTasks).map((s) => s.status)).toEqual(['completed'])
  })

  it('the failed session failed on the turn deadline, then completed on its second sandbox', () => {
    expect(outcomes(SESSION_IDS.failed)).toEqual([
      { outcome: 'failed', reason: 'timeout' },
      { outcome: 'completed', reason: null },
    ])
    const gens = (logs.get(SESSION_IDS.failed) ?? []).map(asSandboxStatusChange).flatMap((c) => (c === null ? [] : [c.gen]))
    expect(new Set(gens)).toEqual(new Set([1, 2]))
  })

  it('the stopped session reads as cancelled, the plan and its build as two completed turns', () => {
    expect(outcomes(SESSION_IDS.cancelled)).toEqual([{ outcome: 'cancelled', reason: 'stopped' }])
    expect(outcomes(SESSION_IDS.plan)).toEqual([
      { outcome: 'completed', reason: null },
      { outcome: 'completed', reason: null },
    ])
  })

  const shownLines = (id: string) => lines(buildTimelineModel(logs.get(id) ?? []).turns, turnsRead.get(id) ?? [])

  // MUTATION TEST: drop the promptMessageId from the script's agent end, or
  // the turn_dispatched append, and re-run -- the agent-ended cards lose
  // their line.
  it.each(SESSION_SEEDS.map((s) => [s.session.title ?? s.session.id, s.session.id] as const))('%s: every turn card shows its runtime line, and every turn ended', (_title, id) => {
    const shown = shownLines(id)
    expect(shown.length).toBeGreaterThan(0)
    // Every card the turns read holds shows its line: the long session's
    // read holds its newest 500 turns, so its oldest card, and it alone,
    // shows none.
    const unread = Math.max(0, shown.length - (turnsRead.get(id) ?? []).length)
    expect(shown.slice(unread).filter((line) => line === null)).toEqual([])
    expect(shown.slice(0, unread).filter((line) => line !== null)).toEqual([])
    expect(unread).toBe(id === SESSION_IDS.long ? 1 : 0)
    expect((turnsRead.get(id) ?? []).filter((t) => !['completed', 'failed', 'cancelled'].includes(t.status))).toEqual([])
  })

  it('each line names the runtime and version the session runs on, and the model and effort its turn asked for', () => {
    expect(shownLines(SESSION_IDS.done)).toEqual(['pi 1.8.0 · anthropic/claude-haiku-4-5', 'pi 1.8.0 · anthropic/claude-sonnet-5 · low'])
    expect(shownLines(SESSION_IDS.failed)).toEqual(['opencode 1.17.15 · anthropic/claude-opus-5 · high', 'opencode 1.17.15'])
    expect(shownLines(SESSION_IDS.plan)).toEqual(['opencode 1.17.15 · anthropic/claude-opus-5 · max', 'opencode 1.17.15 · anthropic/claude-sonnet-5 · medium'])
    expect(shownLines(SESSION_IDS.cancelled)).toEqual(['opencode 1.17.15 · anthropic/claude-sonnet-5 · low'])
  })

  it('a turn the control plane ended reads as its synthetic end left it: failed past its deadline, cancelled when stopped', () => {
    const statuses = (id: string) => (turnsRead.get(id) ?? []).map((t) => t.status)
    expect(statuses(SESSION_IDS.failed)).toEqual(['failed', 'completed'])
    expect(statuses(SESSION_IDS.cancelled)).toEqual(['cancelled'])
  })

  it('every pull request the agents open is listed in the rail', async () => {
    const demo = startDemo('admin')
    try {
      const { artifacts } = await endpoints.listArtifacts(SESSION_IDS.done)
      expect(parseArtifacts(artifacts).map((a) => [a.type, a.url])).toEqual([['pr', 'https://github.example/acme/payroll-api/pull/1198']])
    } finally {
      demo.restore()
    }
  })
})

describe('the turns read while the live turn runs', () => {
  // MUTATION TEST: drop the prompt_received the script's dispatch sends, and
  // re-run -- the running card has no key, and no line.
  it('lists the turn as processing once dispatched, and its card shows the line, keyed by its receipt', async () => {
    const demo = startDemo('admin', { startLive: true })
    try {
      await demo.scheduler.advance(12_000)
      const cards = buildTimelineModel(envelopes((await endpoints.listSessionEvents(SESSION_IDS.live, { limit: 200 })).events)).turns
      const { turns } = await endpoints.listSessionTurns(SESSION_IDS.live)
      expect(cards.map((card) => card.outcome)).toEqual([null])
      expect(turns.map((t) => t.status)).toEqual(['processing'])
      expect(lines(cards, turns)).toEqual(['opencode 1.17.15 · anthropic/claude-sonnet-5 · high'])
    } finally {
      demo.restore()
    }
  })
})
