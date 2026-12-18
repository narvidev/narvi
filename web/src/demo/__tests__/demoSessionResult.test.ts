// demoSessionResult.test.ts -- the demo's result and stop routes (technical
// plan §43.20, §3.3), and the creator its session read names: the result agrees
// with the status route on every session, a pull request's review session
// is told by its reviewedPullRequest, and a stop ends the open turn
// cancelled, refused as the server refuses it (§13.3).
import { afterEach, describe, expect, it } from 'vitest'

import * as endpoints from '../../api/endpoints'
import { ApiError } from '../../api/http'
import { FORBIDDEN_MESSAGE } from '../authz'
import { PERSONAS, type DemoRole } from '../personas'
import { SESSION_IDS } from '../sessions'
import { startDemo, type DemoHarness } from './harness'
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

async function refusal(call: () => Promise<unknown>): Promise<{ status: number; message: string } | null> {
  try {
    await call()
    return null
  } catch (err) {
    if (err instanceof ApiError) return { status: err.status, message: err.message }
    throw err
  }
}

describe('the demo result route, consistent with its status route', () => {
  it.each(Object.entries(SESSION_IDS))('%s: the result names the activity and the last run the status names', async (_name, id) => {
    open('admin')
    const status = await endpoints.getSessionActivity(id)
    const result = await endpoints.getSessionResult(id)
    expect(result.sessionId).toBe(id)
    expect(result.activity).toBe(status.activity)
    expect(result.lastRun?.turnId ?? null).toBe(status.lastRun?.turnId ?? null)
    expect(result.lastRun?.outcome ?? null).toBe(status.lastRun?.outcome ?? null)
    expect(result.lastRun?.failureReason ?? null).toBe(status.lastRun?.failureReason ?? null)
    expect(result.lastRun?.finishedAt ?? null).toBe(status.lastRun?.finishedAt ?? null)
  })

  it("tells the pull request's review session by its reviewedPullRequest, with its verdict", async () => {
    open('admin')
    const result = await endpoints.getSessionResult(SESSION_IDS.review)
    expect(result.reviewScope).toBe('reviewed')
    expect(result.reviewedPullRequest).toMatchObject({ repoFullName: 'acme/storefront-web', number: 1187, review: { state: 'assessed', verdict: { shippable: 'needs_human', riskLevel: 'high' } } })
    expect(result.pullRequests).toEqual([])
  })

  it('lists the pull requests a session opened, with their reviews, and reviews none', async () => {
    open('admin')
    const done = await endpoints.getSessionResult(SESSION_IDS.done)
    expect(done.reviewedPullRequest).toBeNull()
    expect(done.reviewScope).toBe('produced')
    expect(done.pullRequests).toHaveLength(1)
    expect(done.pullRequests[0]).toMatchObject({ repoFullName: 'acme/payroll-api', number: 1198, review: { state: 'assessed', verdict: { shippable: 'auto' }, freshness: { state: 'current' } } })
    const mcp = await endpoints.getSessionResult(SESSION_IDS.mcp)
    expect(mcp.pullRequests[0]?.review).toEqual({ state: 'absent', verdict: null, supersededVerdict: null, freshness: { state: 'not_applicable', reason: null } })
  })

  it('answers 404 for an unknown session', async () => {
    open('admin')
    expect((await refusal(() => endpoints.getSessionResult('00000000-0000-4000-8000-000000000000')))?.status).toBe(404)
  })
})

describe('the demo status route, in session.DeriveActivity\'s precedence', () => {
  // MUTATION TEST: put busy() back ahead of the queue in activity() and
  // re-run -- the live session reads running while its sandbox boots.
  it('reads a turn queued while its sandbox boots, and running once dispatched', async () => {
    const harness = open('member', true)
    await harness.scheduler.advance(500)
    const booting = await endpoints.getSessionActivity(SESSION_IDS.live)
    expect(booting.activity).toBe('queued')
    expect(booting.pendingTurns).toBeGreaterThan(0)
    expect(booting.inFlightTurn).toBeNull()
    await harness.scheduler.advance(10_000)
    expect((await endpoints.getSessionActivity(SESSION_IDS.live)).activity).toBe('running')
  })
})

describe("the demo's live session queues a real turn, which a stop cancels", () => {
  it('lists its first turn pending before the script dispatches it', async () => {
    const harness = open('member', true)
    await harness.scheduler.advance(500)
    const turns = (await endpoints.listSessionTurns(SESSION_IDS.live)).turns
    expect(turns.map((t) => t.status)).toEqual(['pending'])
    expect((await endpoints.getSessionActivity(SESSION_IDS.live)).pendingTurns).toBe(1)
  })

  // MUTATION TEST: leave a stopped pending turn pending and re-run -- the status reads queued, or no turn yet.
  it('a stop while it is queued cancels that turn, and the next status says it was stopped', async () => {
    const harness = open('member', true)
    await harness.scheduler.advance(500)
    const answer = await endpoints.stopSession(SESSION_IDS.live)
    expect(answer.openTurns).toBe(1)
    const status = await endpoints.getSessionActivity(SESSION_IDS.live)
    expect(status.activity).toBe('finished')
    expect(status.lastRun).toMatchObject({ outcome: 'cancelled', failureReason: 'cancelled' })
    expect((await endpoints.getSessionResult(SESSION_IDS.live)).lastRun).toMatchObject({ outcome: 'cancelled' })
    // The script it would have run applies nothing.
    await harness.scheduler.advance(60_000)
    await settle()
    expect((await endpoints.getSessionActivity(SESSION_IDS.live)).activity).toBe('finished')
    expect((await endpoints.listSessionTurns(SESSION_IDS.live)).turns.map((t) => t.status)).toEqual(['cancelled'])
  })
})

describe('the demo session read names its creator', () => {
  it('names the member who started the session, by the members table', async () => {
    open('viewer')
    expect((await endpoints.getSession(SESSION_IDS.live)).creator).toEqual({ userId: PERSONAS.member.id, displayName: PERSONAS.member.displayName })
    expect((await endpoints.getSession(SESSION_IDS.review)).creator).toEqual({ userId: PERSONAS.maintainer.id, displayName: PERSONAS.maintainer.displayName })
  })

  it('leaves the creator out of the list, as the server does', async () => {
    open('admin')
    const rows = (await endpoints.listSessions('all')).sessions
    expect(rows.every((s) => !('creator' in s))).toBe(true)
  })
})

describe('the demo stop route', () => {
  it("lets the member who started the live session stop it: its open turn ends cancelled, and the status and result say so", async () => {
    const harness = open('member', true)
    // Past the boot: the live script has dispatched its turn.
    await harness.scheduler.advance(10_000)
    await settle()
    expect((await endpoints.getSessionActivity(SESSION_IDS.live)).activity).toBe('running')
    const answer = await endpoints.stopSession(SESSION_IDS.live)
    expect(answer).toMatchObject({ sessionId: SESSION_IDS.live, reachedSessionIds: [SESSION_IDS.live], openTurns: 1 })
    const status = await endpoints.getSessionActivity(SESSION_IDS.live)
    expect(status.activity).toBe('finished')
    expect(status.lastRun).toMatchObject({ outcome: 'cancelled', failureReason: 'cancelled' })
    expect(status.lastRun?.finishedAt).not.toBeNull()
    expect((await endpoints.getSessionResult(SESSION_IDS.live)).lastRun).toMatchObject({ outcome: 'cancelled' })
    // The script that was playing applies nothing more.
    const events = (await endpoints.listSessionEvents(SESSION_IDS.live, { limit: 200 })).events.length
    await harness.scheduler.advance(120_000)
    await settle()
    expect((await endpoints.listSessionEvents(SESSION_IDS.live, { limit: 200 })).events.length).toBe(events)
    expect((await endpoints.listArtifacts(SESSION_IDS.live)).artifacts).toHaveLength(0)
  })

  it('refuses a member on a session another person started, and a viewer, with the server\'s 403', async () => {
    open('member')
    expect(await refusal(() => endpoints.stopSession(SESSION_IDS.done))).toEqual({ status: 403, message: FORBIDDEN_MESSAGE })
    demo?.restore()
    open('viewer')
    expect(await refusal(() => endpoints.stopSession(SESSION_IDS.live))).toEqual({ status: 403, message: FORBIDDEN_MESSAGE })
  })

  it("refuses its creator a pull request's review session when a member, and lets a maintainer and an administrator stop it", async () => {
    const harness = open('maintainer')
    // The review session's creator is the maintainer persona: made a member, the review session takes an administrator or a maintainer.
    const setRole = (role: DemoRole) => {
      const m = harness.backend.access.member(PERSONAS.maintainer.id)
      if (m === null) throw new Error('no maintainer persona')
      m.role = role
    }
    setRole('member')
    expect(await refusal(() => endpoints.stopSession(SESSION_IDS.review))).toEqual({ status: 403, message: FORBIDDEN_MESSAGE })
    setRole('maintainer')
    expect((await endpoints.stopSession(SESSION_IDS.review)).reachedSessionIds).toEqual([SESSION_IDS.review])
    demo?.restore()
    open('admin')
    expect((await endpoints.stopSession(SESSION_IDS.review)).openTurns).toBe(0)
  })

  it('answers 404 for an unknown session', async () => {
    open('admin')
    expect((await refusal(() => endpoints.stopSession('00000000-0000-4000-8000-000000000000')))?.status).toBe(404)
  })
})

describe("the demo's data for the Session view's Summary (§12.2 item 1)", () => {
  // MUTATION TEST: put costUsd and summary back to null in result() and
  // re-run -- the Summary's reply and Cost read nothing for any run.
  it("names the last run's reply, its last text part, and its priced spend, as the result read carries them", async () => {
    open('admin')
    const result = await endpoints.getSessionResult(SESSION_IDS.folded)
    expect(result.lastRun?.summary).toEqual({
      text: 'Opened acme/payroll-api#1221: a timed-out export call is tried once more with the same idempotency key, and the tests cover a timeout followed by a success and two timeouts in a row.',
      truncated: false,
      cut: null,
    })
    // Six small steps and two medium ones (./sessions.ts).
    expect(result.lastRun?.costUsd).toBeCloseTo(6 * 0.0384 + 2 * 0.1026, 6)
  })

  it("offers the folded session's pull request for review, current, and no decision inbox lists it", async () => {
    open('member')
    const result = await endpoints.getSessionResult(SESSION_IDS.folded)
    expect(result.pullRequests).toHaveLength(1)
    expect(result.pullRequests[0]).toMatchObject({ repoFullName: 'acme/payroll-api', number: 1221, review: { state: 'assessed', verdict: { shippable: 'needs_human', riskLevel: 'medium' }, freshness: { state: 'current' } } })
    const inbox = await endpoints.listDecisionInbox()
    expect(inbox.items.filter((i) => i.prNumber === 1221)).toEqual([])
  })

  it('reads the long session\'s turns truncated, its newest 500 listed', async () => {
    open('admin')
    const read = await endpoints.listSessionTurns(SESSION_IDS.long)
    expect(read.truncated).toBe(true)
    expect(read.turns).toHaveLength(500)
  })
})
