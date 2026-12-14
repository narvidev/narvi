// Every event the demo stores reads as the app reads a deployment's: each
// agent event passes the app's own narrowing (session/eventPayloads.ts),
// each event the control plane writes (a sandbox status, the synthetic end
// of a turn), which no contract types, passes the reader the app has for
// it, and each session folds into the timeline it is meant to show. The
// agent events are typed by the contract at compile time already; this is
// the runtime half for the shapes no contract covers.
import { beforeAll, describe, expect, it } from 'vitest'

import * as endpoints from '../../api/endpoints'
import { parseArtifacts } from '../../session/artifactPayloads'
import {
  asArtifact,
  asBootProgress,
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
import { asSandboxStatusChange } from '../../session/sandboxSnapshot'
import { buildTimelineModel } from '../../session/timelineModel'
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
}

/** Event types the session view does not read at all: stored, replayed, and never narrowed. */
const UNREAD = new Set(['push_complete'])

/** envelopes reads an events page the way ws/sessionStream.ts does: an element that is not an event is dropped, never cast. */
function envelopes(raw: readonly { [k: string]: unknown }[]): EventEnvelope[] {
  return raw.flatMap((e) => (typeof e.id === 'number' && typeof e.type === 'string' && typeof e.createdAt === 'string' ? [{ id: e.id, type: e.type, payload: e.payload, createdAt: e.createdAt }] : []))
}

async function playedOut(): Promise<Map<string, EventEnvelope[]>> {
  const demo = startDemo('admin', { startLive: true })
  try {
    await endpoints.createTurn(SESSION_IDS.failed, { prompt: 'Resume', modelId: null, effort: null, planMode: false })
    await endpoints.approvePlan(SESSION_IDS.plan, (await endpoints.listDecisionInbox()).items.find((i) => i.planId !== null)?.planId ?? '')
    await endpoints.createTurn(SESSION_IDS.done, { prompt: 'Also bump pgx in the worker', modelId: null, effort: null, planMode: false })
    await endpoints.createTurn(SESSION_IDS.live, { prompt: 'Plan the docs update', modelId: null, effort: null, planMode: true })
    await demo.scheduler.advance(10 * 60_000)
    const out = new Map<string, EventEnvelope[]>()
    for (const seed of SESSION_SEEDS) {
      const page = await endpoints.listSessionEvents(seed.session.id, { limit: 200 })
      expect(page.nextCursor).toBeNull()
      out.set(seed.session.id, envelopes(page.events))
    }
    return out
  } finally {
    demo.restore()
  }
}

describe('demo scripts', () => {
  let logs = new Map<string, EventEnvelope[]>()
  beforeAll(async () => {
    logs = await playedOut()
  })

  it.each(SESSION_SEEDS.map((s) => [s.session.title ?? s.session.id, s.session.id] as const))('%s: every event passes the reader the app has for it', (_title, id) => {
    const events = logs.get(id) ?? []
    expect(events.length).toBeGreaterThan(0)
    const unreadable = events.filter((env) => !UNREAD.has(env.type) && (READERS[env.type] === undefined || READERS[env.type]?.(env) === null))
    expect(unreadable.map((env) => `${env.id} ${env.type}`)).toEqual([])
  })

  const outcomes = (id: string) => buildTimelineModel(logs.get(id) ?? []).turns.map((t) => t.outcome)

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
