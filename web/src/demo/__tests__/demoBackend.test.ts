// The demo behaves like the server where the screens can tell: roles are
// refused what the server refuses them, with its message; actions change
// what the next read returns; and the real session pipeline
// (ws/sessionStream.ts) reads the fake WebSocket as it reads a deployment.
import { QueryClient } from '@tanstack/react-query'
import { afterEach, describe, expect, it } from 'vitest'

import * as endpoints from '../../api/endpoints'
import { ApiError } from '../../api/http'
import { buildTimelineModel } from '../../session/timelineModel'
import { parseSandboxSnapshot } from '../../session/sandboxSnapshot'
import { RESUME_PROMPT } from '../../session/Timeline'
import { buildClientWsUrl } from '../../ws/url'
import { SessionStream } from '../../ws/sessionStream'
import { FORBIDDEN_MESSAGE } from '../authz'
import { demoWebSocketConstructor } from '../fakeWebSocket'
import { AUTOMATION_ID } from '../inbox'
import type { DemoRole } from '../personas'
import { PLAN_ID, SESSION_IDS } from '../sessions'
import { ORIGIN, startDemo, type DemoHarness } from './harness'
import { settle } from './manualScheduler'

let demo: DemoHarness | null = null
afterEach(() => {
  demo?.restore()
  demo = null
})

function open(persona: DemoRole, startLive = false): DemoHarness {
  demo = startDemo(persona, { startLive })
  return demo
}

async function statusOf(call: () => Promise<unknown>): Promise<number> {
  try {
    await call()
    return 200
  } catch (err) {
    if (err instanceof ApiError) return err.status
    throw err
  }
}

const turn = { prompt: 'Add a test for the refill', modelId: null, effort: null, planMode: false }

describe('authorization by role, as the server enforces it', () => {
  const cases: { name: string; persona: DemoRole; call: () => Promise<unknown>; status: number }[] = [
    { name: 'a viewer cannot prompt any session', persona: 'viewer', call: () => endpoints.createTurn(SESSION_IDS.live, turn), status: 403 },
    { name: 'a member prompts a session they started', persona: 'member', call: () => endpoints.createTurn(SESSION_IDS.live, turn), status: 200 },
    { name: "a member cannot prompt someone else's session", persona: 'member', call: () => endpoints.createTurn(SESSION_IDS.failed, turn), status: 403 },
    { name: "a maintainer prompts anyone's session", persona: 'maintainer', call: () => endpoints.createTurn(SESSION_IDS.done, turn), status: 200 },
    { name: 'a viewer cannot merge', persona: 'viewer', call: () => endpoints.mergePullRequest({ repoFullName: 'acme/payroll-api', prNumber: 1204 }), status: 403 },
    { name: 'a member merges a pull request addressed to them', persona: 'member', call: () => endpoints.mergePullRequest({ repoFullName: 'acme/payroll-api', prNumber: 1204 }), status: 200 },
    { name: 'a member approves the plan of their own session', persona: 'member', call: () => endpoints.approvePlan(SESSION_IDS.plan, PLAN_ID), status: 200 },
    { name: 'a viewer cannot approve a plan', persona: 'viewer', call: () => endpoints.approvePlan(SESSION_IDS.plan, PLAN_ID), status: 403 },
    { name: 'a member cannot resume an automation', persona: 'member', call: () => endpoints.resumeAutomation(AUTOMATION_ID), status: 403 },
    { name: 'a maintainer resumes an automation', persona: 'maintainer', call: () => endpoints.resumeAutomation(AUTOMATION_ID), status: 200 },
    { name: "a member cannot attach a file to someone else's session", persona: 'member', call: () => endpoints.mintUpload(SESSION_IDS.done, { filename: 'a.txt', contentType: 'text/plain', sizeBytes: 3 }), status: 403 },
  ]

  it.each(cases)('$name', async ({ persona, call, status }) => {
    open(persona)
    expect(await statusOf(call)).toBe(status)
  })

  it('refuses with the message the server writes, which the screens show', async () => {
    open('viewer')
    await expect(endpoints.createTurn(SESSION_IDS.live, turn)).rejects.toThrow(FORBIDDEN_MESSAGE)
  })
})

describe('the decision inbox', () => {
  const visible = async (persona: DemoRole) => {
    open(persona)
    const { items } = await endpoints.listDecisionInbox()
    demo?.restore()
    return items
  }

  it('shows needs-attention rows to an administrator alone', async () => {
    expect((await visible('admin')).filter((i) => i.kind === 'needs_attention')).toHaveLength(3)
    for (const persona of ['maintainer', 'member', 'viewer'] as const) {
      expect((await visible(persona)).filter((i) => i.kind === 'needs_attention')).toEqual([])
    }
  })

  it('shows a plan to those who may approve it, never to a viewer', async () => {
    const hasPlan = async (persona: DemoRole) => (await visible(persona)).some((i) => i.planId === PLAN_ID)
    expect(await hasPlan('admin')).toBe(true)
    expect(await hasPlan('member')).toBe(true)
    expect(await hasPlan('viewer')).toBe(false)
  })

  it('drops a merged pull request and an approved plan from the next read', async () => {
    open('admin')
    await endpoints.mergePullRequest({ repoFullName: 'acme/payroll-api', prNumber: 1204 })
    await endpoints.approvePlan(SESSION_IDS.plan, PLAN_ID)
    const { items } = await endpoints.listDecisionInbox()
    expect(items.some((i) => i.prNumber === 1204)).toBe(false)
    expect(items.some((i) => i.planId === PLAN_ID)).toBe(false)
    await expect(endpoints.approvePlan(SESSION_IDS.plan, PLAN_ID)).rejects.toMatchObject({ status: 409 })
  })

  it('resumes the auto-paused automation once, then refuses as the server does', async () => {
    open('admin')
    const resumed = await endpoints.resumeAutomation(AUTOMATION_ID)
    expect(resumed.status).toBe('active')
    await expect(endpoints.resumeAutomation(AUTOMATION_ID)).rejects.toMatchObject({ status: 409, message: 'automation is not paused' })
    expect((await endpoints.listDecisionInbox()).items.some((i) => i.automationId === AUTOMATION_ID)).toBe(false)
  })
})

describe('sign-in', () => {
  it('answers who is signed in, then 401 after sign-out, with capabilities still public', async () => {
    open('maintainer')
    expect((await endpoints.getMe()).role).toBe('maintainer')
    await endpoints.logout()
    await expect(endpoints.getMe()).rejects.toMatchObject({ status: 401 })
    await expect(endpoints.listSessions('all')).rejects.toMatchObject({ status: 401 })
    expect(await endpoints.getAuthCapabilities()).toEqual({ oidcConfigured: true })
  })
})

describe('sessions', () => {
  it("lists a member's own sessions under mine, and every session under all", async () => {
    const { backend } = open('member')
    const mine = await endpoints.listSessions('mine')
    expect(mine.sessions.length).toBeGreaterThan(0)
    expect(mine.sessions.every((s) => s.createdBy === backend.me?.id)).toBe(true)
    const all = await endpoints.listSessions('all')
    expect(all.sessions.length).toBeGreaterThan(mine.sessions.length)
    const updated = all.sessions.map((s) => s.updatedAt)
    expect(updated).toEqual([...updated].sort().reverse())
  })
})

/** streamOf runs the app's own SessionStream against the demo's WebSocket, as useSessionStream does in the browser. */
function streamOf(harness: DemoHarness, sessionId: string): SessionStream {
  const DemoSocket = demoWebSocketConstructor(WebSocket, harness.backend, harness.scheduler, ORIGIN)
  const stream = new SessionStream({
    sessionId,
    wsUrl: buildClientWsUrl(sessionId, { protocol: 'http:', host: new URL(ORIGIN).host }),
    clientId: 'demo-test-client',
    getToken: async () => (await endpoints.mintWsToken(sessionId)).token,
    queryClient: new QueryClient(),
    wsFactory: (url) => new DemoSocket(url),
    minFetchHistoryIntervalMs: 0,
  })
  stream.start()
  return stream
}

describe('the live session stream, through the real SessionStream', () => {
  it('replays the boot and the turn as they happen, and ends with the pull request', async () => {
    const harness = open('admin', true)
    const stream = streamOf(harness, SESSION_IDS.live)
    await harness.scheduler.advance(9_000)
    const early = stream.getSnapshot()
    expect(early.connectionStatus).toBe('open')
    expect(parseSandboxSnapshot(early.sandboxState)?.status).toBe('ready')

    await harness.scheduler.advance(60_000)
    await settle()
    const late = stream.getSnapshot()
    expect(late.events.length).toBeGreaterThan(early.events.length)
    expect(late.syncState).toBe('complete')
    const model = buildTimelineModel(late.events)
    expect(model.turns).toHaveLength(1)
    expect(model.turns[0]?.outcome).toEqual({ outcome: 'completed', reason: null })
    expect(model.latestTitle).toBe('Add per-tenant rate limiting to the export API')
    expect((await endpoints.listArtifacts(SESSION_IDS.live)).artifacts).toHaveLength(1)
    stream.stop()
  })

  it('resumes the failed session on a fresh sandbox when Resume sends its turn', async () => {
    const harness = open('admin')
    const stream = streamOf(harness, SESSION_IDS.failed)
    await harness.scheduler.advance(1_000)
    expect(buildTimelineModel(stream.getSnapshot().events).turns.at(-1)?.outcome).toEqual({ outcome: 'failed', reason: 'timeout' })

    await endpoints.createTurn(SESSION_IDS.failed, { prompt: RESUME_PROMPT, modelId: null, effort: null, planMode: false })
    expect((await endpoints.getSession(SESSION_IDS.failed)).status).toBe('active')
    await harness.scheduler.advance(60_000)
    await settle()

    const snapshot = stream.getSnapshot()
    expect(parseSandboxSnapshot(snapshot.sandboxState)).toMatchObject({ gen: 2, status: 'ready' })
    const turns = buildTimelineModel(snapshot.events).turns
    expect(turns).toHaveLength(2)
    expect(turns[1]?.outcome).toEqual({ outcome: 'completed', reason: null })
    expect((await endpoints.listDecisionInbox()).items.some((i) => i.sessionId === SESSION_IDS.failed)).toBe(false)
    stream.stop()
  })

  it('refuses a WebSocket token minted for another session', async () => {
    const harness = open('admin')
    const { token } = await endpoints.mintWsToken(SESSION_IDS.done)
    expect(harness.backend.subscribe(SESSION_IDS.live, token, () => {})).toBeNull()
  })
})
