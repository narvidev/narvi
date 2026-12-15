// backend.ts is the demo's whole server-side state, in memory: the signed-in
// persona, the sessions with their event logs and sandboxes, the decision
// inbox, and the scripts that unfold live. It holds what the control plane
// holds and changes it the way the control plane does (an event appended to
// a session's log, its sandbox row moved, a broadcast to every subscriber),
// so the real SPA's own pipeline (ws/sessionStream.ts) reads it exactly as
// it reads a deployment. Nothing persists: a reload starts over.
import type { AddedModel, AddedModelList, AddedModelProbe, Automation, AutomationInvocation, DecisionInboxItem, ListDecisionInboxResponse, ListSessionTurnsResponse, Member, ModelCatalogSettingsModel, Session, SessionTurn } from '@narvi/contracts/rest-dtos'
import type { FetchHistoryResponse, SubscribedPayload } from '@narvi/contracts/client-ws'

import type { ParsedArtifact } from '../session/artifactPayloads'
import type { Participant } from '../session/participants'
import type { SandboxSnapshot } from '../session/sandboxSnapshot'
import type { EventEnvelope } from '../ws/types'
import { heldRow, seedAutomations, seedInbox, type DemoInboxRow } from './inbox'
import { answer, DEMO_PI_PIN, probe, seedAddedModels, settingsModel, statusOf, type StoredModel } from './models'
import { PERSONAS, type DemoRole } from './personas'
import type { DemoScheduler } from './scheduler'
import { ScriptBuilder, type DemoAppend, type DemoTurn, type ScriptedEmission } from './script'
import { SESSION_IDS, SESSION_SEEDS, approvedPlanBuildScript, followUpScript, liveSessionScript, resumeFailedScript } from './sessions'

/** What the subscribe reply and fetch_history replay at most per frame (wshub/client.go's initialReplayLimit; fetch_history's default page). */
const REPLAY_LIMIT = 200
const WS_TOKEN_TTL_MS = 5 * 60_000
const STALE_AFTER_SECONDS = 48 * 3600
/** The most turns GET /api/sessions/:id/turns lists, the newest (platform.MaxTurnsListed). */
const MAX_TURNS_LISTED = 500

/** The version this release pins for each runtime, which a dispatch records on its turn (technical plan §46.4, sessionactor's pinnedRuntimeVersion): OpenCode's default NARVI_OPENCODE_RUNTIME_VERSION, pi's pinned version. */
const RUNTIME_VERSIONS: Readonly<Record<string, string>> = { opencode: '1.17.15', pi: '1.8.0' }

type WireRow = { [k: string]: unknown }

/** A script waiting for its session's running one to end: written when it starts, so it reads the sandbox as it is then. */
type QueuedScript = (b: ScriptBuilder, rec: SessionRecord) => void

interface SessionRecord {
  session: Session
  events: EventEnvelope[]
  sandbox: SandboxSnapshot | null
  artifacts: ParsedArtifact[]
  /** The session's turns as the turns table holds them: created, dispatched, ended. */
  turns: SessionTurn[]
  correlationId: string | null
  /** Scripts written for this session so far: salts the ids of the next one. */
  scripts: number
  playing: boolean
  queue: QueuedScript[]
}

export type BroadcastListener = (frame: unknown) => void

export interface UploadRecord {
  sessionId: string
  filename: string
  contentType: string
  sizeBytes: number
  stored: boolean
}

function stamp(append: DemoAppend, iso: string): DemoAppend {
  if (append.kind !== 'agent') return append
  const event = append.event
  if (event.type === 'ready' || event.type === 'boot_progress' || event.type === 'heartbeat') return { kind: 'agent', event: { ...event, timestamp: iso } }
  return append
}

function toWire(row: object): WireRow {
  return Object.fromEntries(Object.entries(row))
}

export class DemoBackend {
  readonly scheduler: DemoScheduler
  me: Member | null
  readonly automations = new Map<string, Automation>()
  /** The models added in Settings, by id (./models.ts). */
  readonly addedModels = new Map<string, StoredModel>()
  readonly uploads = new Map<string, UploadRecord>()
  private readonly records = new Map<string, SessionRecord>()
  private readonly listeners = new Map<string, Set<BroadcastListener>>()
  private readonly wsTokens = new Map<string, { sessionId: string; expiresAtMs: number }>()
  private readonly startedAtMs: number
  private inbox: DemoInboxRow[]
  private nextEventId = 1
  private seq = 0

  constructor(options: { scheduler: DemoScheduler; persona: DemoRole; startLive: boolean }) {
    this.scheduler = options.scheduler
    this.me = PERSONAS[options.persona]
    this.startedAtMs = options.scheduler.now()
    this.inbox = seedInbox()
    for (const automation of seedAutomations(this.startedAtMs)) this.automations.set(automation.id, automation)
    for (const model of seedAddedModels(this.startedAtMs)) this.addedModels.set(model.id, model)
    // The held automation's spell opened two hours before the demo starts.
    this.refreshHolds(2 * 3_600_000)

    for (const seed of SESSION_SEEDS) {
      const startMs = this.startedAtMs - seed.startedAgoMs
      const created = new Date(startMs).toISOString()
      const rec: SessionRecord = {
        session: { ...seed.session, createdAt: created, updatedAt: created, sandboxStatus: null },
        events: [],
        sandbox: null,
        artifacts: [],
        turns: [],
        correlationId: seed.correlationId,
        scripts: 0,
        playing: false,
        queue: [],
      }
      this.records.set(rec.session.id, rec)
      this.layHistory(rec, seed.history, startMs)
    }
    if (options.startLive) this.enqueue(SESSION_IDS.live, (b) => liveSessionScript(b))
  }

  // -- ids --------------------------------------------------------------

  /** nextId returns a fresh UUID-shaped id, distinct within this backend. */
  nextId(): string {
    this.seq += 1
    return `f0d1e2c3-b4a5-4697-8a8b-${String(this.seq).padStart(12, '0')}`
  }

  private iso(ms = this.scheduler.now()): string {
    return new Date(ms).toISOString()
  }

  // -- sessions ---------------------------------------------------------

  session(sessionId: string): Session | null {
    return this.records.get(sessionId)?.session ?? null
  }

  /** ownsOrJoined is the authz.Resource{OwnedOrJoined} the server computes: the caller created the session (the demo has no joins). */
  ownsOrJoined(sessionId: string): boolean {
    return this.me !== null && this.records.get(sessionId)?.session.createdBy === this.me.id
  }

  /** listSessions is GET /api/sessions: unarchived, newest update first, `mine` narrowed to the caller's own. */
  listSessions(filter: 'mine' | 'all'): Session[] {
    const rows = [...this.records.values()].map((r) => r.session).filter((s) => !s.archived && (filter === 'all' || s.createdBy === this.me?.id))
    rows.sort((a, b) => (a.updatedAt === b.updatedAt ? (a.id < b.id ? 1 : -1) : a.updatedAt < b.updatedAt ? 1 : -1))
    return rows.map((s) => ({ ...s, repos: s.repos.map((r) => ({ ...r })) }))
  }

  /** turns is GET /api/sessions/:id/turns: oldest first (creation, then id), at most the newest MAX_TURNS_LISTED, truncated past them. */
  turns(sessionId: string): ListSessionTurnsResponse {
    const all = [...(this.records.get(sessionId)?.turns ?? [])].sort((a, b) => (a.createdAt === b.createdAt ? (a.id < b.id ? -1 : 1) : a.createdAt < b.createdAt ? -1 : 1))
    const newest = all.slice(-MAX_TURNS_LISTED)
    return { turns: newest.map((t) => ({ ...t })), truncated: all.length > newest.length }
  }

  artifacts(sessionId: string): WireRow[] {
    return (this.records.get(sessionId)?.artifacts ?? []).map(toWire)
  }

  /** eventsPage is one fetch_history (or GET .../events) page: the events after cursor, oldest first, and a cursor while more remain. */
  eventsPage(sessionId: string, cursor: string | null, limit: number | null): { events: WireRow[]; nextCursor: string | null } {
    const events = this.records.get(sessionId)?.events ?? []
    const afterId = cursor === null ? 0 : Number(cursor)
    const pageSize = Math.min(Math.max(limit ?? REPLAY_LIMIT, 1), REPLAY_LIMIT)
    const after = events.filter((e) => e.id > (Number.isFinite(afterId) ? afterId : 0))
    const page = after.slice(0, pageSize)
    const last = page[page.length - 1]
    return { events: page.map(toWire), nextCursor: after.length > page.length && last ? String(last.id) : null }
  }

  // -- the client WebSocket ----------------------------------------------

  mintWsToken(sessionId: string): { token: string; expiresAt: string } {
    const expiresAtMs = this.scheduler.now() + WS_TOKEN_TTL_MS
    const token = `demo-ws-${this.nextId()}`
    this.wsTokens.set(token, { sessionId, expiresAtMs })
    return { token, expiresAt: this.iso(expiresAtMs) }
  }

  /** subscribe checks token (single session, unexpired, as the server's own check) and registers listener for the session's live broadcasts; null for a token the server would refuse. */
  subscribe(sessionId: string, token: string, listener: BroadcastListener): { payload: SubscribedPayload; unsubscribe: () => void } | null {
    const grant = this.wsTokens.get(token)
    const rec = this.records.get(sessionId)
    if (!grant || !rec || grant.sessionId !== sessionId || grant.expiresAtMs < this.scheduler.now()) return null
    let set = this.listeners.get(sessionId)
    if (!set) {
      set = new Set()
      this.listeners.set(sessionId, set)
    }
    set.add(listener)
    const page = rec.events.slice(0, REPLAY_LIMIT)
    const payload: SubscribedPayload = {
      sessionId,
      state: { sandbox: rec.sandbox === null ? null : toWire(rec.sandbox), correlationId: rec.correlationId },
      events: page.map(toWire),
      eventsTruncated: rec.events.length > page.length,
      artifacts: rec.artifacts.map(toWire),
      participants: this.participants(rec).map(toWire),
    }
    return { payload, unsubscribe: () => set.delete(listener) }
  }

  fetchHistory(sessionId: string, cursor: string | null, limit: number | null): FetchHistoryResponse {
    const rec = this.records.get(sessionId)
    const page = this.eventsPage(sessionId, cursor, limit)
    return { ...page, sandbox: rec?.sandbox ? toWire(rec.sandbox) : null }
  }

  /** Who is looking at the session now: the caller, and the creator of a session still at work. */
  private participants(rec: SessionRecord): Participant[] {
    const people: Participant[] = []
    const creator = Object.values(PERSONAS).find((p) => p.id === rec.session.createdBy)
    if (creator && rec.session.status === 'active') people.push({ userId: creator.id, displayName: creator.displayName })
    if (this.me && !people.some((p) => p.userId === this.me?.id)) people.push({ userId: this.me.id, displayName: this.me.displayName })
    return people
  }

  // -- scripts ------------------------------------------------------------

  private layHistory(rec: SessionRecord, write: (b: ScriptBuilder) => void, startMs: number): void {
    rec.scripts += 1
    const b = new ScriptBuilder(rec.session.id, 1, rec.scripts)
    write(b)
    for (const emission of b.build()) this.apply(rec, emission.append, this.iso(startMs + emission.at))
  }

  /** enqueue plays write's script on the session now, or after the script already playing there ends (the server's own pending turn). */
  enqueue(sessionId: string, write: QueuedScript): void {
    const rec = this.records.get(sessionId)
    if (!rec) return
    rec.queue.push(write)
    if (!rec.playing) this.playNext(rec)
  }

  /** busy reports whether a script is playing or waiting on sessionId: a turn in flight. */
  busy(sessionId: string): boolean {
    const rec = this.records.get(sessionId)
    return rec !== undefined && (rec.playing || rec.queue.length > 0)
  }

  private playNext(rec: SessionRecord): void {
    const write = rec.queue.shift()
    if (!write) {
      rec.playing = false
      return
    }
    rec.playing = true
    rec.scripts += 1
    const b = new ScriptBuilder(rec.session.id, rec.sandbox?.gen ?? 1, rec.scripts)
    write(b, rec)
    this.play(rec, b.build(), () => this.playNext(rec))
  }

  private play(rec: SessionRecord, emissions: readonly ScriptedEmission[], done: () => void): void {
    const start = this.scheduler.now()
    let next = 0
    const step = (): void => {
      const elapsed = this.scheduler.now() - start
      while (next < emissions.length && (emissions[next]?.at ?? 0) <= elapsed) {
        const emission = emissions[next]
        next += 1
        if (emission) this.apply(rec, emission.append, this.iso())
      }
      const upcoming = emissions[next]
      if (!upcoming) {
        done()
        return
      }
      this.scheduler.later(upcoming.at - elapsed, step)
    }
    step()
  }

  private apply(rec: SessionRecord, raw: DemoAppend, iso: string): void {
    const append = stamp(raw, iso)
    switch (append.kind) {
      case 'agent': {
        const event = append.event
        if (rec.sandbox !== null) {
          rec.sandbox = {
            ...rec.sandbox,
            lastSeenAt: iso,
            ...(event.type === 'ready' ? { agentVersion: event.agentVersion, imageDigest: event.imageDigest } : {}),
          }
        }
        this.store(rec, event.type, event, iso)
        if (event.type === 'execution_complete' && !event.subTaskId && event.promptMessageId) {
          const promptMessageId = event.promptMessageId
          this.endTurn(rec, (t) => t.dispatchedMessageId === promptMessageId, event.outcome)
        }
        return
      }
      case 'turn_dispatched':
        this.dispatchTurn(rec, append.turn, append.promptMessageId, iso)
        return
      case 'sandbox_status': {
        const { gen, status } = append
        rec.sandbox =
          rec.sandbox === null || rec.sandbox.gen !== gen
            ? { id: `${rec.session.id.slice(0, 24)}${String(gen).padStart(12, '0')}`, gen, status, lastSeenAt: null, createdAt: iso, updatedAt: iso, agentVersion: null, imageDigest: null }
            : { ...rec.sandbox, status, updatedAt: iso }
        rec.session = { ...rec.session, sandboxStatus: status, updatedAt: iso }
        this.store(rec, 'sandbox_status', { sandbox: { gen, status } }, iso)
        return
      }
      case 'turn_end_by_control_plane': {
        this.store(rec, 'execution_complete', append.payload, iso)
        const turnId = append.payload.turn_id
        this.endTurn(rec, (t) => t.id === turnId, append.payload.reason === 'stopped' ? 'cancelled' : 'failed')
        return
      }
      case 'session':
        rec.session = { ...rec.session, ...append.patch, updatedAt: iso }
        return
      case 'artifact_row':
        rec.artifacts.push({ ...append.row, createdAt: iso })
        return
    }
  }

  /** dispatchTurn records a turn's dispatch as the control plane writes it: the prompt's messageId, the session's runtime and its pinned version; a turn the composer created keeps its row and creation time. */
  private dispatchTurn(rec: SessionRecord, turn: DemoTurn, promptMessageId: string, iso: string): void {
    const created = rec.turns.find((t) => t.id === turn.turnId)
    const row: SessionTurn = {
      id: created?.id ?? turn.turnId ?? this.nextId(),
      status: 'processing',
      createdAt: created?.createdAt ?? iso,
      dispatchedAt: iso,
      dispatchedMessageId: promptMessageId,
      modelId: turn.modelId,
      effort: turn.effort,
      planMode: turn.planMode,
      runtimeName: rec.session.runtime,
      runtimeVersion: RUNTIME_VERSIONS[rec.session.runtime] ?? null,
    }
    rec.turns = created ? rec.turns.map((t) => (t === created ? row : t)) : [...rec.turns, row]
  }

  private endTurn(rec: SessionRecord, match: (t: SessionTurn) => boolean, status: 'completed' | 'failed' | 'cancelled'): void {
    rec.turns = rec.turns.map((t) => (match(t) ? { ...t, status } : t))
  }

  /** createTurn writes a turn's row before it runs: pending, nothing dispatched yet. */
  private createTurn(sessionId: string, turn: Omit<DemoTurn, 'turnId'>): DemoTurn & { turnId: string } {
    const created = { ...turn, turnId: this.nextId() }
    const rec = this.records.get(sessionId)
    if (rec) {
      const row: SessionTurn = {
        id: created.turnId,
        status: 'pending',
        createdAt: this.iso(),
        dispatchedAt: null,
        dispatchedMessageId: null,
        modelId: turn.modelId,
        effort: turn.effort,
        planMode: turn.planMode,
        runtimeName: null,
        runtimeVersion: null,
      }
      rec.turns = [...rec.turns, row]
    }
    return created
  }

  /** store appends one event to the session's log and broadcasts its payload, as stored, to every subscriber (internal/app/ports/eventbroadcaster.go: no wrapper envelope). */
  private store(rec: SessionRecord, type: string, payload: object, iso: string): void {
    rec.events.push({ id: this.nextEventId, type, payload, createdAt: iso })
    this.nextEventId += 1
    for (const listener of this.listeners.get(rec.session.id) ?? []) listener(payload)
  }

  // -- the decision inbox ---------------------------------------------------

  private visible(row: DemoInboxRow, me: Member): boolean {
    const item = row.item
    // A held automation's row is its creator's too, whatever their role (decisioninbox: needs_attention is an administrator's, and a held automation's creator's).
    if (item.kind === 'needs_attention') return me.role === 'admin' || (item.heldModelId !== null && item.automationId !== null && this.automations.get(item.automationId)?.createdBy === me.id)
    if (item.planId !== null && item.sessionId !== null) return me.role !== 'viewer' && (me.role !== 'member' || this.ownsOrJoined(item.sessionId))
    return true
  }

  listInbox(me: Member): ListDecisionInboxResponse {
    const now = this.scheduler.now()
    const items: DecisionInboxItem[] = this.inbox
      .filter((row) => this.visible(row, me))
      .map((row) => {
        const entered = this.startedAtMs - row.enteredAgoMs
        const ageSeconds = Math.max(0, Math.round((now - entered) / 1000))
        return { ...row.item, enteredQueueAt: this.iso(entered), ageSeconds, stale: ageSeconds > STALE_AFTER_SECONDS }
      })
    return {
      items,
      autonomyFreeze: { frozen: false, frozenAt: null, frozenByUserId: null, frozenByDisplayName: null, reason: null },
      autonomyFreezeUnread: false,
      heldWorkflowAdvances: [],
      heldWorkflowAdvancesTotal: 0,
      scmAsOf: this.iso(now - 90_000),
      scmFetchFailed: false,
      requiredChecksNotRead: false,
      decisionLatencyMedianSeconds: 5_400,
      decisionLatencySampleSize: 37,
      decisionLatencyComputed: true,
    }
  }

  /** findInboxRow returns the queued row match accepts, or null. */
  findInboxRow(match: (item: DemoInboxRow['item']) => boolean): DemoInboxRow['item'] | null {
    return this.inbox.find((row) => match(row.item))?.item ?? null
  }

  removeInboxRows(match: (item: DemoInboxRow['item']) => boolean): void {
    this.inbox = this.inbox.filter((row) => !match(row.item))
  }

  // -- models added in Settings, and the holds they cause ----------------------

  /** listAddedModels answers GET /api/models/added: every model, retired ones included, by provider then model id. */
  listAddedModels(): AddedModelList {
    const models = [...this.addedModels.values()].sort((a, b) => a.provider.localeCompare(b.provider) || a.modelId.localeCompare(b.modelId))
    return { models: models.map(answer) }
  }

  /** settingsModels is ModelCatalog.settingsModels: every model added in Settings and active at the demo's pin. */
  settingsModels(): ModelCatalogSettingsModel[] {
    return [...this.addedModels.values()].filter((m) => statusOf(m).status === 'active').sort((a, b) => a.provider.localeCompare(b.provider) || a.modelId.localeCompare(b.modelId)).map(settingsModel)
  }

  /** addedModelByName finds the model a turn names "<provider>/<model id>", or null. */
  addedModelByName(name: string): StoredModel | null {
    return [...this.addedModels.values()].find((m) => `${m.provider}/${m.modelId}` === name) ?? null
  }

  /** writeModel stores m, queues its probe when trigger names one and it is not awaiting a confirmation, re-reads every hold, and answers it. */
  writeModel(m: StoredModel, trigger: AddedModelProbe['trigger'] | null): AddedModel {
    let stored: StoredModel = { ...m, updatedAt: this.iso() }
    if (trigger !== null && statusOf({ ...stored, lastProbe: undefined }).inactiveReason !== 'awaiting_confirmation') {
      stored = { ...stored, lastProbe: probe({ status: 'queued', trigger, revision: stored.revision, queuedAt: this.iso() }) }
      this.runProbe(stored.id, stored.revision)
    }
    this.addedModels.set(stored.id, stored)
    this.refreshHolds()
    return answer(stored)
  }

  /** runProbe runs the queued probe of revision on the demo's clock: running after a few seconds, then passed, keeping every declared effort; a newer revision or a retire meanwhile leaves it be. */
  private runProbe(id: string, revision: number): void {
    const step = (status: 'running' | 'passed') => {
      const m = this.addedModels.get(id)
      if (!m || m.revision !== revision || m.retiredAt !== null || m.lastProbe === undefined || m.lastProbe.revision !== revision) return
      const finished = status === 'passed' ? { runtimeName: 'pi', runtimeVersion: DEMO_PI_PIN, finishedAt: this.iso(), keptEfforts: m.declaredEfforts } : {}
      this.addedModels.set(id, { ...m, lastProbe: { ...m.lastProbe, status, ...finished } })
      this.refreshHolds()
    }
    this.scheduler.later(3_000, () => step('running'))
    this.scheduler.later(9_000, () => step('passed'))
  }

  /**
   * refreshHolds re-reads each automation's model, on every change to an
   * added model or an automation: an automation on pi naming a model added
   * in Settings that is not active is held (its needs_attention row opened
   * once, for the spell), and one whose model is active again is released
   * (its row dropped). A simplification: the demo has no fan-out, so it
   * holds at once, where a deployment opens a hold only when an invocation
   * of the automation reaches its fan-out (internal/app/automation's
   * modelhold.go). A spell opened here opened spellAgeMs ago.
   */
  refreshHolds(spellAgeMs = 0): void {
    for (const automation of this.automations.values()) {
      const model = automation.runtime === 'pi' && automation.modelId !== null ? this.addedModelByName(automation.modelId) : null
      const reason = model === null ? null : statusOf(model).inactiveReason
      const updated: Automation = reason === null ? { ...automation, heldModelId: null, heldReason: null } : { ...automation, heldModelId: automation.modelId, heldReason: reason }
      this.automations.set(automation.id, updated)
      const open = this.inbox.find((row) => row.item.automationId === automation.id && row.item.heldModelId !== null)
      if (reason === null) {
        if (open) this.removeInboxRows((item) => item === open.item)
      } else if (open) {
        open.item = heldRow(updated)
      } else {
        this.inbox.push({ enteredAgoMs: this.startedAtMs - (this.scheduler.now() - spellAgeMs), item: heldRow(updated) })
      }
    }
  }

  /** invocations answers GET /api/automations/:id/invocations: the latest invocation, one run per target, as its last run reads. */
  invocations(automationId: string): AutomationInvocation[] {
    const a = this.automations.get(automationId)
    const at = a?.lastRunAt ?? null
    if (!a || at === null || a.lastRunStatus === null) return []
    const id = `${automationId.slice(0, 24)}000000000001`
    const status = a.lastRunStatus === 'failed' ? 'failed' : 'succeeded'
    return [
      {
        id,
        automationId,
        status,
        totalRuns: a.repos.length,
        closedAt: at,
        createdAt: at,
        runs: a.repos.map((target, i) => ({ id: `${automationId.slice(0, 24)}00000000010${i}`, invocationId: id, automationId, target, sessionId: null, status, startedAt: at, runningAt: at, completedAt: at })),
      },
    ]
  }

  // -- actions ----------------------------------------------------------

  /** startTurn queues a turn on sessionId, with the model and effort it asked for: the failed session's resume on a fresh sandbox, or a scripted follow-up (on a fresh sandbox when its own is gone). */
  startTurn(sessionId: string, prompt: string, planMode: boolean, modelId: string | null, effort: string | null): string {
    const turn = this.createTurn(sessionId, { modelId, effort, planMode })
    const rec = this.records.get(sessionId)
    if (rec?.session.status === 'failed') this.removeInboxRows((item) => item.kind === 'needs_attention' && item.sessionId === sessionId)
    this.enqueue(sessionId, (b, current) => {
      if (current.session.id === SESSION_IDS.failed && current.session.status === 'failed') {
        resumeFailedScript(b, turn)
        return
      }
      const sandboxGone = current.sandbox === null || current.sandbox.status === 'stopped' || current.sandbox.status === 'failed'
      if (current.session.status !== 'active') b.session({ status: 'active', failureReason: null })
      followUpScript(b, prompt, turn, sandboxGone)
    })
    return turn.turnId
  }

  /** startApprovedBuild queues the build an approved plan starts, on the session's build model and effort. */
  startApprovedBuild(sessionId: string): string {
    const session = this.session(sessionId)
    const turn = this.createTurn(sessionId, { modelId: session?.buildModelId ?? null, effort: session?.buildEffort ?? null, planMode: false })
    this.enqueue(sessionId, (b) => approvedPlanBuildScript(b, turn))
    return turn.turnId
  }
}
