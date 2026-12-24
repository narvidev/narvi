// The demo behaves like the server where the screens can tell: roles are
// refused what the server refuses them, with its message; actions change
// what the next read returns; and the real session pipeline
// (ws/sessionStream.ts) reads the fake WebSocket as it reads a deployment.
import { QueryClient } from '@tanstack/react-query'
import { afterEach, describe, expect, it } from 'vitest'

import * as endpoints from '../../api/endpoints'
import { ApiError } from '../../api/http'
import { routerChip } from '../../session/routerFormat'
import { buildTimelineModel } from '../../session/timelineModel'
import { parseSandboxSnapshot } from '../../session/sandboxSnapshot'
import { RESUME_PROMPT } from '../../session/Timeline'
import { buildClientWsUrl } from '../../ws/url'
import { SessionStream } from '../../ws/sessionStream'
import { FORBIDDEN_MESSAGE } from '../authz'
import { demoWebSocketConstructor } from '../fakeWebSocket'
import { AUTOMATION_ID, HELD_AUTOMATION_ID } from '../inbox'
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

  it('shows needs-attention rows to an administrator, and a held automation to its creator too', async () => {
    expect((await visible('admin')).filter((i) => i.kind === 'needs_attention')).toHaveLength(4)
    // The held automation's creator is the maintainer persona: they see its row, and no other needs-attention row.
    expect((await visible('maintainer')).filter((i) => i.kind === 'needs_attention').map((i) => [i.automationId, i.heldModelId])).toEqual([[HELD_AUTOMATION_ID, 'anthropic/claude-next-2']])
    for (const persona of ['member', 'viewer'] as const) {
      expect((await visible(persona)).filter((i) => i.kind === 'needs_attention')).toEqual([])
    }
  })

  it('shows a plan to those who may approve it, never to a viewer', async () => {
    const hasPlan = async (persona: DemoRole) => (await visible(persona)).some((i) => i.planId === PLAN_ID)
    expect(await hasPlan('admin')).toBe(true)
    expect(await hasPlan('member')).toBe(true)
    expect(await hasPlan('viewer')).toBe(false)
  })

  it('lists what remains on every pull-request row: empty exactly when ready to merge, absent on any other row', async () => {
    const items = await visible('admin')
    for (const item of items) {
      if (item.repoFullName === null) expect(item.unmetCriteria, item.title).toBeUndefined()
      else expect(item.unmetCriteria?.length === 0, item.title).toBe(item.kind === 'ready_to_merge')
    }
    const row = items.find((i) => i.prNumber === 1187)
    expect(row?.unmetCriteria?.map((e) => [e.criterion, e.kind])).toEqual([
      ['open_findings', 'review'],
      ['could_not_read_findings', 'needs_person'],
      ['ci', 'waiting'],
      ['shippable', 'review'],
    ])
  })

  it('refuses a Merge the criteria refuse with the list beside the text, the server\'s 409', async () => {
    open('admin')
    const refused = await endpoints.mergePullRequest({ repoFullName: 'acme/storefront-web', prNumber: 1187 }).catch((e: unknown) => e)
    expect(refused).toBeInstanceOf(ApiError)
    const { status, message, body } = refused as ApiError
    const row = (await endpoints.listDecisionInbox()).items.find((i) => i.prNumber === 1187)
    expect(status).toBe(409)
    expect(message).toBe(`this pull request does not meet the merge criteria: ${(row?.unmetCriteria ?? []).map((e) => e.reason).join('; ')}`)
    expect(body).toEqual({ error: message, unmetCriteria: row?.unmetCriteria })
  })

  it('refuses a pull request that moved since the inbox read it, and the next read lists it as it stands', async () => {
    open('admin')
    const before = (await endpoints.listDecisionInbox()).items.find((i) => i.prNumber === 1209)
    expect([before?.kind, before?.unmetCriteria]).toEqual(['ready_to_merge', []])
    const refused = await endpoints.mergePullRequest({ repoFullName: 'acme/storefront-web', prNumber: 1209 }).catch((e: unknown) => e)
    expect((refused as ApiError).status).toBe(409)
    const listed = ((refused as ApiError).body as { unmetCriteria: { criterion: string; kind: string }[] }).unmetCriteria
    expect(listed.map((e) => [e.criterion, e.kind])).toEqual([
      ['verdict_current', 'review'],
      ['ci', 'waiting'],
    ])
    const after = (await endpoints.listDecisionInbox()).items.find((i) => i.prNumber === 1209)
    expect([after?.kind, after?.ciGreen, after?.unmetCriteria]).toEqual(['needs_review', false, listed])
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

  it('releases a held automation once its model is confirmed and probed: its row leaves, its Health clears, and its model is offered', async () => {
    const harness = open('admin')
    const heldBefore = (await endpoints.listAutomations()).automations.find((a) => a.id === HELD_AUTOMATION_ID)
    expect([heldBefore?.heldModelId, heldBefore?.heldReason]).toEqual(['anthropic/claude-next-2', 'awaiting_confirmation'])
    const model = (await endpoints.listAddedModels()).models.find((m) => m.modelId === 'claude-next-2')
    if (!model) throw new Error('the seeded model awaiting confirmation is missing')
    const confirmed = await endpoints.confirmAddedModelPrices(model.id, { revision: model.revision })
    expect([confirmed.status, confirmed.inactiveReason, confirmed.lastProbe?.status]).toEqual(['inactive', 'probe_pending', 'queued'])
    expect((await endpoints.listAutomations()).automations.find((a) => a.id === HELD_AUTOMATION_ID)?.heldReason).toBe('probe_pending')
    await harness.scheduler.advance(10_000)
    expect((await endpoints.listAddedModels()).models.find((m) => m.id === model.id)?.status).toBe('active')
    const released = (await endpoints.listAutomations()).automations.find((a) => a.id === HELD_AUTOMATION_ID)
    expect([released?.heldModelId, released?.heldReason]).toEqual([null, null])
    expect((await endpoints.listDecisionInbox()).items.some((i) => i.automationId === HELD_AUTOMATION_ID)).toBe(false)
    expect((await endpoints.getModelCatalog()).settingsModels.map((m) => m.id)).toContain('claude-next-2')
  })

  it('refuses the confirmation to the administrator who set the prices, as the server does', async () => {
    open('admin')
    const created = await endpoints.createAddedModel({ provider: 'anthropic', modelId: 'claude-next-9', name: null, declaredEfforts: ['medium'], defaultEffort: 'medium', contextWindow: 200_000, prices: { input: 9000, output: 15, cacheRead: 0, cacheWrite: 0 }, probeRepoUrl: 'https://github.example/acme/narvi' })
    expect([created.inactiveReason, created.pricesOutsideBand.map((p) => p.kind)]).toEqual(['awaiting_confirmation', ['input']])
    await expect(endpoints.confirmAddedModelPrices(created.id, { revision: 1 })).rejects.toMatchObject({ status: 403 })
    await expect(endpoints.probeAddedModel(created.id)).rejects.toMatchObject({ status: 409 })
  })

  it('refuses a confirmation at a stale revision, as the server does', async () => {
    open('admin')
    const model = (await endpoints.listAddedModels()).models.find((m) => m.modelId === 'claude-next-2')
    if (!model) throw new Error('the seeded model awaiting confirmation is missing')
    await expect(endpoints.confirmAddedModelPrices(model.id, { revision: model.revision - 1 })).rejects.toMatchObject({ status: 409 })
    expect((await endpoints.listAddedModels()).models.find((m) => m.id === model.id)?.priceConfirmedByUserId).toBeNull()
  })

  it('voids a confirmation when a price changes, so the model awaits a second administrator again', async () => {
    open('admin')
    const model = (await endpoints.listAddedModels()).models.find((m) => m.modelId === 'claude-next-2')
    if (!model) throw new Error('the seeded model awaiting confirmation is missing')
    const confirmed = await endpoints.confirmAddedModelPrices(model.id, { revision: model.revision })
    expect(confirmed.priceConfirmedByUserId).not.toBeNull()
    const edited = await endpoints.updateAddedModel(model.id, {
      revision: confirmed.revision,
      name: null,
      declaredEfforts: confirmed.declaredEfforts,
      defaultEffort: confirmed.defaultEffort,
      contextWindow: confirmed.contextWindow,
      prices: { ...confirmed.prices, input: 4000 },
      probeRepoUrl: confirmed.probeRepoUrl,
    })
    expect([edited.priceConfirmedByUserId, edited.inactiveReason, edited.revision]).toEqual([null, 'awaiting_confirmation', confirmed.revision + 1])
  })

  it('refuses an automation a model added in Settings that is not active, naming why', async () => {
    open('admin')
    await expect(endpoints.createAutomation({ name: 'x', prompt: null, repos: [{ name: 'acme/narvi', url: 'https://github.example/acme/narvi', branch: null }], triggerType: 'manual', runtime: 'pi', modelId: 'google/gemini-next-flash' })).rejects.toMatchObject({
      status: 422,
      message: "modelId: the automation's runtime `pi` cannot run the model `google/gemini-next-flash`: it was added in Settings and is not active: probe_failed",
    })
  })

  it('resumes the auto-paused automation once, then refuses as the server does', async () => {
    open('admin')
    const resumed = await endpoints.resumeAutomation(AUTOMATION_ID)
    expect(resumed.status).toBe('active')
    await expect(endpoints.resumeAutomation(AUTOMATION_ID)).rejects.toMatchObject({ status: 409, message: 'automation is not paused' })
    expect((await endpoints.listDecisionInbox()).items.some((i) => i.automationId === AUTOMATION_ID)).toBe(false)
  })

  // §26.1 (mockups decision 72): the review carries one finding resting on
  // what the reviewer could not read; its row counts it apart from the
  // author's findings, and the verdict holds the pull request for a person.
  it('shows one finding a person decides, in the review and on its row, apart from the author\'s findings', async () => {
    open('admin')
    const readout = await endpoints.getReviewReadout(SESSION_IDS.review)
    const forPerson = readout.findings.filter((f) => f.standing === 'could_not_read')
    expect(forPerson.map((f) => [f.severity, f.status, f.couldNotRead?.kind])).toEqual([['high', 'open', 'dependency_source']])
    expect(forPerson[0]?.couldNotRead?.reference).toBeTruthy()
    expect(readout.findings.filter((f) => f.standing === 'blocking')).toHaveLength(2)
    expect(readout.latestVerdict?.blockers?.find((b) => b.input === 'could_not_read')).toEqual({ input: 'could_not_read', value: '1 high', level: 'needs_human' })
    const row = (await endpoints.listDecisionInbox()).items.find((i) => i.prNumber === 1187)
    expect([row?.findings, row?.couldNotReadFindings]).toEqual([2, 1])
  })

  // §26.1 (mockups decision 83): one finding whose cause shows in several
  // places, and one whose class came back after a finding this review
  // confirmed fixed, as the server would escalate it.
  it('shows a pattern with its search, and a rethink after a fix the same review confirmed', async () => {
    open('admin')
    const readout = await endpoints.getReviewReadout(SESSION_IDS.review)
    const pattern = readout.findings.filter((f) => f.repairScope === 'pattern')
    expect(pattern.map((f) => [f.status, Boolean(f.repairLocator)])).toEqual([['open', true]])
    const rethink = readout.findings.filter((f) => f.repairScope === 'rethink')
    expect(rethink.map((f) => [f.status, f.reportedRepairScope])).toEqual([['open', 'local']])
    const earlier = readout.findings.find((f) => f.identityHash === rethink[0]?.rethinkAfter?.identityHash)
    expect([earlier?.status, earlier?.defectClass, earlier?.fixedHeadSha]).toEqual(['fixed', rethink[0]?.defectClass, rethink[0]?.rethinkAfter?.headSha])
    expect(earlier?.fixedHeadSha).toBe(readout.latestVerdict?.headSha)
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

describe("the model router's decisions in the demo", () => {
  const chipOf = async (id: string) => {
    const [session, turns] = await Promise.all([endpoints.getSession(id), endpoints.listSessionTurns(id)])
    return routerChip(session.routing, { state: 'answered', ...turns })
  }

  it('shows one session decided in shadow and one whose last turn is off the pick, and none elsewhere', async () => {
    open('viewer')
    expect(await chipOf(SESSION_IDS.routedInShadow)).toMatchObject({ head: 'Router (shadow) · S', model: 'would run claude-haiku-4-5 high' })
    expect(await chipOf(SESSION_IDS.routedOffPick)).toMatchObject({ head: 'Routed · M', model: null, offPick: 'not turn 3' })
    expect((await endpoints.getSession(SESSION_IDS.done)).routing).toBeNull()
    for (const row of (await endpoints.listSessions('all')).sessions) expect(row).not.toHaveProperty('routing')
  })

  it('returns to the pick on the next turn that names no model', async () => {
    const harness = open('admin')
    await endpoints.createTurn(SESSION_IDS.routedOffPick, { prompt: 'Also cover zero', modelId: null, effort: null, planMode: false })
    await harness.scheduler.advance(10 * 60_000)
    expect((await endpoints.listSessionTurns(SESSION_IDS.routedOffPick)).turns.at(-1)).toMatchObject({ modelId: 'anthropic/claude-sonnet-5', effort: 'medium', router: { applied: true, reason: 'session_pick' } })
    expect(await chipOf(SESSION_IDS.routedOffPick)).toMatchObject({ model: 'claude-sonnet-5 medium', offPick: null })
  })

  it('leaves a session decided in shadow alone once the trigger enforces', async () => {
    const harness = open('admin')
    await endpoints.createTurn(SESSION_IDS.routedInShadow, { prompt: 'Also the README', modelId: null, effort: null, planMode: false })
    await harness.scheduler.advance(10 * 60_000)
    expect((await endpoints.listSessionTurns(SESSION_IDS.routedInShadow)).turns.map((t) => [t.modelId, t.router?.mode, t.router?.reason])).toEqual([
      [null, 'shadow', 'session_pick'],
      [null, 'shadow', 'session_pick'],
      [null, 'enforcing', 'decided_in_shadow'],
    ])
  })

  it('keeps an administrator’s label, and refuses the others as the server does', async () => {
    open('admin')
    expect((await endpoints.labelModelRouterSession(SESSION_IDS.routedInShadow, { level: 'M' })).label).toBe('M')
    expect((await endpoints.getSession(SESSION_IDS.routedInShadow)).routing?.label).toBe('M')
    // The label it already has writes nothing more.
    await endpoints.labelModelRouterSession(SESSION_IDS.routedInShadow, { level: 'M' })
    const audited = (await endpoints.listAuditLog({ limit: 50, offset: 0 })).entries.filter((e) => e.action === 'model_router.session_labelled')
    expect(audited.map((e) => [e.resourceId, e.detail])).toEqual([[SESSION_IDS.routedInShadow, { from: null, to: 'M' }]])
    await expect(endpoints.labelModelRouterSession(SESSION_IDS.done, { level: 'M' })).rejects.toMatchObject({ status: 409 })
  })

  it.each<DemoRole>(['maintainer', 'member', 'viewer'])('refuses a label from a %s', async (persona) => {
    open(persona)
    expect(await statusOf(() => endpoints.labelModelRouterSession(SESSION_IDS.routedInShadow, { level: 'M' }))).toBe(403)
  })
})

describe("the model router's page in the demo", () => {
  const active = async () => {
    const version = (await endpoints.getModelRouter()).versions.find((v) => v.active)
    if (!version) throw new Error('no active version')
    return version
  }

  it.each<DemoRole>(['maintainer', 'member', 'viewer'])('a %s reads it and is refused every write', async (persona) => {
    open(persona)
    const { parameters, id } = await active()
    expect((await endpoints.getModelRouterReadout({})).version.id).toBe(id)
    expect((await endpoints.getModelRouterChoices()).models.length).toBeGreaterThan(0)
    expect(await statusOf(() => endpoints.setModelRouterMode({ mode: 'off', reason: 'x' }))).toBe(403)
    expect(await statusOf(() => endpoints.createModelRouterVersion({ parameters }))).toBe(403)
    expect(await statusOf(() => endpoints.activateModelRouterVersion(id))).toBe(403)
  })

  it('refuses in the server’s words, and writes nothing', async () => {
    open('admin')
    const { parameters, version, id } = await active()
    const m = parameters.levels.M
    if (m === undefined) throw new Error('no level M')
    const levels = (pick: Partial<typeof m>) => ({ parameters: { ...parameters, levels: { ...parameters.levels, M: { ...m, ...pick } } } })
    await expect(endpoints.createModelRouterVersion({ parameters: { ...parameters } })).rejects.toThrow(`these parameters are already saved as version ${version}`)
    await expect(endpoints.createModelRouterVersion(levels({ effortMin: 'low', effortMax: 'low' }))).rejects.toThrow("parameters.levels.M.effortMax: must not be below the effort, in pi's order")
    await expect(endpoints.createModelRouterVersion(levels({ model: 'nobody/knows' }))).rejects.toThrow("parameters.levels.M.model: nobody/knows is neither in pi's generated catalogue nor added in Settings")
    await expect(endpoints.activateModelRouterVersion(id)).rejects.toMatchObject({ status: 409 })
    await expect(endpoints.setModelRouterMode({ mode: 'enforcing', reason: 'again' })).rejects.toMatchObject({ status: 409 })
    expect((await endpoints.getModelRouter()).versions).toHaveLength(3)
  })

  it('saves a version that activates nothing, then activates it, each audited', async () => {
    open('admin')
    const before = await active()
    const saved = await endpoints.createModelRouterVersion({ parameters: { ...before.parameters, noRatingLevel: 'M' }, note: ' try M ' })
    expect([saved.active, saved.note, (await active()).id]).toEqual([false, 'try M', before.id])
    await endpoints.activateModelRouterVersion(saved.id)
    expect((await active()).id).toBe(saved.id)
    expect((await endpoints.getModelRouterReadout({})).sessions.total).toBe(0)
    const actions = (await endpoints.listAuditLog({ limit: 50, offset: 0 })).entries.map((e) => e.action).filter((a) => a.startsWith('model_router.'))
    expect(actions.sort()).toEqual(['model_router.parameters_activated', 'model_router.parameters_created'])
  })

  // The page adds these up: a readout that does not would show it.
  it('gives a readout whose counts agree with each other', async () => {
    open('viewer')
    const versions = (await endpoints.getModelRouter()).versions
    const read = await endpoints.getModelRouterReadout({ compare: versions.find((v) => v.parameters.calibration === null)?.id })
    const sum = (ns: number[]) => ns.reduce((a, b) => a + b, 0)
    const routed = sum(read.sessions.byReason.filter((r) => r.reason.startsWith('rat')).map((r) => r.count))
    expect(sum(read.sessions.byReason.map((r) => r.count)) + read.sessions.undecided).toBe(read.sessions.total)
    expect(sum(read.picks.map((p) => p.count))).toBe(routed)
    expect(sum(Object.values(read.ratedByLevel))).toBe(read.sessions.byReason.find((r) => r.reason === 'rated')?.count)
    expect(sum(read.labels.byLevel.map((c) => c.count))).toBe(read.labels.count)
    expect(sum(Object.values(read.suggestion.labelsByLevel))).toBe(read.suggestion.labels)
    // A version with no factors takes every session at its no-rating level.
    expect([read.compare?.sessions, read.compare?.levels.L, sum(read.compare?.picks.map((p) => p.count) ?? [])]).toEqual([routed, routed, routed])
  })
})
