// backend.ts is the demo's whole server-side state, in memory: the signed-in
// persona, the sessions with their event logs and sandboxes, the decision
// inbox, and the scripts that unfold live. It holds what the control plane
// holds and changes it the way the control plane does (an event appended to
// a session's log, its sandbox row moved, a broadcast to every subscriber),
// so the real SPA's own pipeline (ws/sessionStream.ts) reads it exactly as
// it reads a deployment. Every other screen's tables live in one object per
// screen (./review.ts, ./plans.ts, ./workflows.ts, ./platform.ts,
// ./access.ts, ./secrets.ts, ./repos.ts), which this one holds and their
// routes read. Nothing persists: a reload starts over.
import type { AddedModel, AddedModelList, AddedModelProbe, Automation, AutomationInvocation, CreateSessionRequest, DecisionInboxItem, ListDecisionInboxResponse, ListSessionTurnsResponse, Member, ModelCatalogSettingsModel, ModelRouter, Session, SessionActivity, SessionListActivity, SessionOutcome, SessionOutcomeReview, SessionTurn, StopSessionResponse } from '@narvi/contracts/rest-dtos'
import type { FetchHistoryResponse, SubscribedPayload } from '@narvi/contracts/client-ws'

import type { ParsedArtifact } from '../session/artifactPayloads'
import { replyFromLog, stepCosts } from '../session/summaryModel'
import { buildTimelineModel } from '../session/timelineModel'
import { indexSessionTurns } from '../session/turnRuntime'
import type { Participant } from '../session/participants'
import type { SandboxSnapshot } from '../session/sandboxSnapshot'
import type { EventEnvelope } from '../ws/types'
import { AccessState } from './access'
import { heldRow, seedAutomations, seedInbox, type DemoInboxRow } from './inbox'
import { answer, DEMO_PI_PIN, probe, seedAddedModels, settingsModel, statusOf, type StoredModel } from './models'
import { PERSONAS, type DemoRole } from './personas'
import { PlanState } from './plans'
import { PlatformState } from './platform'
import { RepoState } from './repos'
import { ReviewState } from './review'
import type { DemoScheduler } from './scheduler'
import { ScriptBuilder, type DemoAppend, type DemoTurn, type ScriptedEmission } from './script'
import { demoDecisions, demoRouter, turnRecord } from './router'
import { SecretsState } from './secrets'
import { LIVE_TURN, SESSION_IDS, SESSION_SEEDS, approvedPlanBuildScript, followUpScript, liveSessionScript, planSteps, resumeFailedScript, reviewRerunScript, type SandboxState } from './sessions'
import { WorkflowState } from './workflows'

/** What the subscribe reply and fetch_history replay at most per frame (wshub/client.go's initialReplayLimit; fetch_history's default page). */
const REPLAY_LIMIT = 200
const WS_TOKEN_TTL_MS = 5 * 60_000
const STALE_AFTER_SECONDS = 48 * 3600
/** The most turns GET /api/sessions/:id/turns lists, the newest (platform.MaxTurnsListed). */
const MAX_TURNS_LISTED = 500
/** The most characters of a run's text the result read returns (SessionOutcome.lastRun.summary.text). */
const SUMMARY_MAX_CHARS = 4_000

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
  /** Bumped by a stop: a script that started under an earlier value applies nothing more. */
  epoch: number
  /** When each ended turn reached its terminal state, by turn id: the status and result reads' finishedAt. */
  finishedAt: Map<string, string>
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

/** sandboxState is what a turn about to run finds: no sandbox yet, one that is gone (stopped or failed), or a warm one. */
function sandboxState(sandbox: SandboxSnapshot | null): SandboxState {
  if (sandbox === null) return 'none'
  return sandbox.status === 'stopped' || sandbox.status === 'failed' ? 'gone' : 'warm'
}

function toWire(row: object): WireRow {
  return Object.fromEntries(Object.entries(row))
}

/** listActivity is a status answer as the sessions list carries it (SessionListActivity): its activity, its gate's kind and its last run's outcome and reason, copied, nothing derived. */
function listActivity(status: SessionActivity): SessionListActivity {
  return {
    activity: status.activity,
    awaiting: status.awaiting === null ? null : { kind: status.awaiting.kind },
    lastRun: status.lastRun === null ? null : { outcome: status.lastRun.outcome, failureReason: status.lastRun.failureReason },
  }
}

export class DemoBackend {
  readonly scheduler: DemoScheduler
  readonly automations = new Map<string, Automation>()
  /** The models added in Settings, by id (./models.ts). */
  readonly addedModels = new Map<string, StoredModel>()
  readonly uploads = new Map<string, UploadRecord>()
  /** The model router's trigger and versions, and what it decided for the sessions it considered, by id (./router.ts). */
  readonly router: ModelRouter
  readonly routing = demoDecisions()
  private readonly records = new Map<string, SessionRecord>()
  private readonly listeners = new Map<string, Set<BroadcastListener>>()
  private readonly wsTokens = new Map<string, { sessionId: string; expiresAtMs: number }>()
  private readonly startedAtMs: number
  private inbox: DemoInboxRow[]
  private nextEventId = 1
  private seq = 0
  /** The signed-in member's id; null once signed out. */
  private meId: string | null

  // Every other screen's tables, each in its own file.
  readonly reviews: ReviewState
  readonly plans: PlanState
  readonly workflows: WorkflowState
  readonly platform: PlatformState
  readonly access: AccessState
  readonly secrets: SecretsState
  readonly repos: RepoState

  constructor(options: { scheduler: DemoScheduler; persona: DemoRole; startLive: boolean }) {
    this.scheduler = options.scheduler
    this.meId = PERSONAS[options.persona].id
    this.startedAtMs = options.scheduler.now()
    this.reviews = new ReviewState(this.startedAtMs)
    this.plans = new PlanState(this.startedAtMs)
    this.workflows = new WorkflowState(this.startedAtMs)
    this.platform = new PlatformState(this.startedAtMs)
    this.access = new AccessState(this.startedAtMs)
    this.secrets = new SecretsState(this.startedAtMs)
    this.repos = new RepoState(this.startedAtMs)
    this.router = demoRouter(this.startedAtMs)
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
        epoch: 0,
        finishedAt: new Map(),
      }
      this.records.set(rec.session.id, rec)
      this.layHistory(rec, seed.history, startMs)
    }
    if (options.startLive) {
      // Its first turn is queued, a pending row, until the script dispatches it.
      const turn = this.queueTurn(SESSION_IDS.live, { ...LIVE_TURN })
      this.enqueue(SESSION_IDS.live, (b) => liveSessionScript(b, turn))
    }
  }

  /** The signed-in member as the members table holds them now (a role changed in Settings applies at once); null once signed out. */
  get me(): Member | null {
    return this.meId === null ? null : this.access.member(this.meId)
  }

  set me(member: Member | null) {
    this.meId = member?.id ?? null
  }

  /** When the demo started, on its clock: every fixed date is relative to it. */
  get startedAt(): number {
    return this.startedAtMs
  }

  /** audit appends one audit_log row for an action the demo performed, as the server audits it. */
  audit(actorUserId: string, action: string, resourceType: string, resourceId: string, detail: Record<string, unknown>): void {
    this.access.record(this.iso(), actorUserId, action, resourceType, resourceId, detail)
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

  /**
   * listSessions is GET /api/sessions: unarchived, newest update first, `mine` narrowed to the caller's own, each row
   * carrying its activity (Session.activity, technical plan §43.20): the fields of the answer its status route gives,
   * read from activity() itself, never a second table of states.
   */
  listSessions(filter: 'mine' | 'all'): Session[] {
    const rows = [...this.records.values()].map((r) => r.session).filter((s) => !s.archived && (filter === 'all' || s.createdBy === this.me?.id))
    rows.sort((a, b) => (a.updatedAt === b.updatedAt ? (a.id < b.id ? 1 : -1) : a.updatedAt < b.updatedAt ? 1 : -1))
    return rows.map((s) => {
      const status = this.activity(s.id)
      const row: Session = { ...s, repos: s.repos.map((r) => ({ ...r })) }
      return status === null ? row : { ...row, activity: listActivity(status) }
    })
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

  /** openedPullRequest is the first pull request the session opened (its first pr artifact), or null. */
  openedPullRequest(sessionId: string): { repoFullName: string; prNumber: number } | null {
    for (const a of this.records.get(sessionId)?.artifacts ?? []) {
      const repo = a.metadata.repo
      const number = a.metadata.number
      if (a.type === 'pr' && typeof repo === 'string' && typeof number === 'number') return { repoFullName: repo, prNumber: number }
    }
    return null
  }

  /** activity is GET /api/sessions/:id/status, derived from the session's turns and its open gates as session.DeriveActivity derives it; null for an unknown session. */
  activity(sessionId: string): SessionActivity | null {
    const rec = this.records.get(sessionId)
    if (!rec) return null
    const inFlight = rec.turns.find((t) => t.status === 'processing' || t.status === 'dispatched')
    const pending = rec.turns.filter((t) => t.status === 'pending').length
    const plan = this.plans.awaiting(sessionId)
    const step = this.workflows.awaiting(sessionId)
    const awaiting: SessionActivity['awaiting'] = plan ? { kind: 'plan', id: plan.id, since: plan.createdAt } : step ? { kind: 'workflow_step', id: step.id, since: step.createdAt } : null
    // session.DeriveActivity's precedence (technical plan §43.20): a turn dispatched or processing runs; else one pending is
    // queued, which covers a whole sandbox cold start: every script queues its turn's row before it plays.
    const activity: SessionActivity['activity'] = inFlight ? 'running' : pending > 0 ? 'queued' : awaiting ? 'awaiting_approval' : rec.turns.length === 0 ? 'idle' : 'finished'
    const last = [...rec.turns].reverse().find((t) => t.status === 'completed' || t.status === 'failed' || t.status === 'cancelled')
    const settled = activity === 'idle' || activity === 'awaiting_approval' || activity === 'finished'
    const delays: Record<SessionActivity['activity'], number> = { running: 5, queued: 10, delivering: 10, scheduled: 30, awaiting_approval: 60, idle: 300, finished: 300 }
    return {
      sessionId,
      activity,
      settled,
      pendingTurns: pending,
      inFlightTurn: inFlight ? { turnId: inFlight.id, state: inFlight.status === 'dispatched' ? 'dispatched' : 'processing', dispatchedAt: inFlight.dispatchedAt } : null,
      awaiting,
      escalation: null,
      lastRun: last
        ? { turnId: last.id, outcome: last.status as 'completed' | 'failed' | 'cancelled', failureReason: last.status !== 'completed' && last === rec.turns[rec.turns.length - 1] ? rec.session.failureReason : null, finishedAt: rec.finishedAt.get(last.id) ?? null }
        : null,
      sandboxStatus: rec.session.sandboxStatus,
      archived: rec.session.archived,
      suggestedDelaySeconds: delays[activity],
      observedAt: this.iso(),
    }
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
    const epoch = rec.epoch
    let next = 0
    const step = (): void => {
      // A stop since this script started: it applies nothing more, and the
      // stop has already ended its turn.
      if (rec.epoch !== epoch) return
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
          this.endTurn(rec, (t) => t.dispatchedMessageId === promptMessageId, event.outcome, iso)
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
        this.endTurn(rec, (t) => t.id === turnId, append.payload.reason === 'stopped' ? 'cancelled' : 'failed', iso)
        return
      }
      case 'session':
        rec.session = { ...rec.session, ...append.patch, updatedAt: iso }
        return
      case 'artifact_row':
        rec.artifacts.push({ ...append.row, createdAt: iso })
        return
      case 'effect':
        append.run(this, iso)
        return
    }
  }

  /** dispatchTurn records a turn's dispatch as the control plane writes it: the prompt's messageId, the session's runtime and its pinned version; a turn the composer created keeps its row and creation time. */
  private dispatchTurn(rec: SessionRecord, turn: DemoTurn, promptMessageId: string, iso: string): void {
    const created = rec.turns.find((t) => t.id === turn.turnId)
    const decision = this.routing.get(rec.session.id)
    const router = decision === undefined ? null : turnRecord(this.router, decision, turn, iso)
    const row: SessionTurn = {
      id: created?.id ?? turn.turnId ?? this.nextId(),
      status: 'processing',
      createdAt: created?.createdAt ?? iso,
      dispatchedAt: iso,
      dispatchedMessageId: promptMessageId,
      // The router's pick is written on the turn it applies to.
      modelId: router?.applied ? router.pickModel : turn.modelId,
      effort: router?.applied ? router.pickEffort : turn.effort,
      planMode: turn.planMode,
      runtimeName: rec.session.runtime,
      runtimeVersion: RUNTIME_VERSIONS[rec.session.runtime] ?? null,
      ...(router === null ? {} : { router }),
    }
    rec.turns = created ? rec.turns.map((t) => (t === created ? row : t)) : [...rec.turns, row]
  }

  private endTurn(rec: SessionRecord, match: (t: SessionTurn) => boolean, status: 'completed' | 'failed' | 'cancelled', iso: string): void {
    rec.turns = rec.turns.map((t) => {
      if (!match(t)) return t
      rec.finishedAt.set(t.id, iso)
      return { ...t, status }
    })
  }

  // -- the result, and a person's stop ----------------------------------

  /**
   * reviewedPullRequest is the pull request sessionId is the review session
   * of: a session holding a pull request's review that opened no pull
   * request of that name (the review session's claim, in the demo's
   * tables); null otherwise.
   */
  reviewedPullRequest(sessionId: string): { repoFullName: string; number: number } | null {
    const stored = this.reviews.stored(sessionId)
    if (stored === null) return null
    const opened = (this.records.get(sessionId)?.artifacts ?? []).some((a) => a.type === 'pr' && a.metadata.repo === stored.repoFullName && a.metadata.number === stored.prNumber)
    return opened ? null : { repoFullName: stored.repoFullName, number: stored.prNumber }
  }

  /** outcomeReview is a pull request's review as the result read reports it: the stored verdict, current, or absent when none was posted. */
  private outcomeReview(repoFullName: string, number: number): SessionOutcomeReview {
    for (const id of this.records.keys()) {
      const stored = this.reviews.stored(id)
      const verdict = stored?.latestVerdict ?? null
      if (stored === null || verdict === null || stored.repoFullName !== repoFullName || stored.prNumber !== number) continue
      return {
        state: 'assessed',
        verdict: {
          verdictId: `${id.slice(0, 24)}${String(number).padStart(12, '0')}`,
          attemptId: null,
          headSha: verdict.headSha,
          riskLevel: verdict.riskLevel,
          shippable: verdict.shippable,
          postedAt: verdict.postedAt,
          context: { baseRef: 'main', baseSha: null, policyVersion: 1, ancestorChainLength: 0 },
          whyLine: verdict.whyLine ?? null,
          blockers: verdict.blockers ?? null,
        },
        supersededVerdict: null,
        freshness: { state: 'current', reason: null },
      }
    }
    return { state: 'absent', verdict: null, supersededVerdict: null, freshness: { state: 'not_applicable', reason: null } }
  }

  /**
   * result is GET /api/sessions/:id/result: the last run the status read
   * names, the pull requests the session opened with their reviews, and
   * the one it reviews; null for an unknown session. Read from the same
   * rows as activity, so the two never disagree on the last run.
   */
  result(sessionId: string): SessionOutcome | null {
    const rec = this.records.get(sessionId)
    const activity = this.activity(sessionId)
    if (!rec || activity === null) return null
    const lastRow = activity.lastRun === null ? null : (rec.turns.find((t) => t.id === activity.lastRun?.turnId) ?? null)
    const pullRequests = rec.artifacts.flatMap((a) => {
      const repo = a.metadata.repo
      const number = a.metadata.number
      if (a.type !== 'pr' || typeof repo !== 'string' || typeof number !== 'number') return []
      return [{ repoFullName: repo, number, url: a.url, createdAt: a.createdAt, review: this.outcomeReview(repo, number) }]
    })
    const reviewed = this.reviewedPullRequest(sessionId)
    return {
      sessionId,
      activity: activity.activity,
      lastRun:
        activity.lastRun === null
          ? null
          : {
              turnId: activity.lastRun.turnId,
              outcome: activity.lastRun.outcome,
              failureReason: activity.lastRun.failureReason,
              startedAt: lastRow?.dispatchedAt ?? null,
              finishedAt: activity.lastRun.finishedAt,
              ...this.lastRunReading(rec, activity.lastRun.turnId),
              planMode: lastRow?.planMode ?? false,
            },
      reviewScope: reviewed !== null ? 'reviewed' : pullRequests.length > 0 ? 'produced' : 'none',
      pullRequests,
      excludedPullRequests: [],
      reviewedPullRequest: reviewed === null ? null : { ...reviewed, review: this.outcomeReview(reviewed.repoFullName, reviewed.number) },
      suggestedDelaySeconds: activity.settled ? 300 : 30,
    }
  }

  /**
   * lastRunReading is what the result read says of a run from the rows the
   * server reads it from: its cost, the priced step_finish events of the
   * turn (turns.cost_usd), null when none was priced; and its summary, the
   * last text part it streamed, by the one rule the server reads a turn's
   * final text with, cut at SUMMARY_MAX_CHARS.
   */
  private lastRunReading(rec: SessionRecord, turnId: string): { costUsd: number | null; summary: NonNullable<SessionOutcome['lastRun']>['summary'] } {
    const model = buildTimelineModel(rec.events)
    const rowOf = indexSessionTurns(rec.turns)
    const index = model.turns.findIndex((t) => rowOf(t.turnRef)?.id === turnId)
    const turn = model.turns[index]
    if (turn === undefined) return { costUsd: null, summary: { text: null, truncated: false, cut: null } }
    const reply = replyFromLog(rec.events, turn, model.turns[index + 1])
    const chars = reply.text === null ? [] : [...reply.text]
    return {
      costUsd: stepCosts(rec.events).turnUsd(turn, model.turns[index + 1]),
      summary: {
        text: reply.text === null ? null : chars.slice(0, SUMMARY_MAX_CHARS).join(''),
        truncated: chars.length > SUMMARY_MAX_CHARS,
        cut: reply.cut ? { kept: -1, total: -1 } : null,
      },
    }
  }

  /**
   * stop is POST /api/sessions/:id/stop once authorized: every open turn
   * ends cancelled, the one in flight with the control plane's synthetic
   * end, a queued one with none (technical plan §3.3), and the script
   * playing applies nothing more. The demo starts no child session, so the
   * request reaches this session alone. Null for an unknown session.
   */
  stop(sessionId: string): StopSessionResponse | null {
    const rec = this.records.get(sessionId)
    if (!rec) return null
    const iso = this.iso()
    const open = rec.turns.filter((t) => t.status === 'pending' || t.status === 'dispatched' || t.status === 'processing')
    rec.epoch += 1
    rec.queue = []
    rec.playing = false
    for (const t of open) {
      if (t.status !== 'pending') this.store(rec, 'execution_complete', { turn_id: t.id, synthetic: true, reason: 'stopped', dispatched: true }, iso)
      this.endTurn(rec, (x) => x.id === t.id, 'cancelled', iso)
    }
    if (open.length > 0) rec.session = { ...rec.session, status: 'cancelled', failureReason: 'cancelled', updatedAt: iso }
    return { sessionId, requestedAt: iso, reachedSessionIds: [sessionId], openTurns: open.length }
  }

  /** queueTurn writes a turn's row before it runs: pending, nothing dispatched yet. */
  queueTurn(sessionId: string, turn: Omit<DemoTurn, 'turnId'>): DemoTurn & { turnId: string } {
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
      autonomyFreeze: { ...this.platform.freeze },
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

  /** readForMerge is a Merge click's own read of the row match accepts: the row as it stands now, a pull request that moved since the inbox read it (DemoInboxRow.movedSinceRead) included, which the next read of the inbox then lists too. Null when no row matches. */
  readForMerge(match: (item: DemoInboxRow['item']) => boolean): DemoInboxRow['item'] | null {
    const row = this.inbox.find((r) => match(r.item))
    if (row === undefined) return null
    if (row.movedSinceRead !== undefined) {
      row.item = { ...row.item, ...row.movedSinceRead }
      row.movedSinceRead = undefined
    }
    return row.item
  }

  removeInboxRows(match: (item: DemoInboxRow['item']) => boolean): void {
    this.inbox = this.inbox.filter((row) => !match(row.item))
  }

  /** addInboxRow queues item now. */
  addInboxRow(item: DemoInboxRow['item']): void {
    this.inbox.push({ enteredAgoMs: this.startedAtMs - this.scheduler.now(), item })
  }

  /** patchInboxRows changes the rows match accepts, as the next read of the inbox finds them. */
  patchInboxRows(match: (item: DemoInboxRow['item']) => boolean, patch: Partial<DemoInboxRow['item']>): void {
    for (const row of this.inbox) if (match(row.item)) row.item = { ...row.item, ...patch }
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
    // The invocations screen shows an invocation by its first eight characters: they swap the automation's two halves, so two automations' invocations never read alike.
    const prefix = `${automationId.slice(4, 8)}${automationId.slice(0, 4)}`
    const id = `${prefix}${automationId.slice(8, 24)}000000000001`
    const status = a.lastRunStatus === 'failed' ? 'failed' : 'succeeded'
    return [
      {
        id,
        automationId,
        status,
        totalRuns: a.repos.length,
        closedAt: at,
        createdAt: at,
        runs: a.repos.map((target, i) => ({ id: `${prefix}${automationId.slice(8, 24)}00000000010${i}`, invocationId: id, automationId, target, sessionId: null, status, startedAt: at, runningAt: at, completedAt: at })),
      },
    ]
  }

  // -- actions ----------------------------------------------------------

  /** startTurn queues a turn on sessionId, with the model and effort it asked for: the failed session's resume on a fresh sandbox, or a scripted follow-up (on a fresh sandbox when its own is gone). */
  startTurn(sessionId: string, prompt: string, planMode: boolean, modelId: string | null, effort: string | null): string {
    const turn = this.queueTurn(sessionId, { modelId, effort, planMode })
    const rec = this.records.get(sessionId)
    if (rec?.session.status === 'failed') this.removeInboxRows((item) => item.kind === 'needs_attention' && item.sessionId === sessionId)
    this.enqueue(sessionId, (b, current) => {
      if (current.session.id === SESSION_IDS.failed && current.session.status === 'failed') {
        resumeFailedScript(b, turn)
        return
      }
      if (current.session.status !== 'active') b.session({ status: 'active', failureReason: null })
      followUpScript(b, prompt, turn, sandboxState(current.sandbox))
      if (turn.planMode) {
        const planId = this.nextId()
        const plan = planSteps(prompt)
        b.effect((backend, iso) => backend.plans.propose(backend, sessionId, planId, plan.content, plan.steps, turn.modelId, iso))
      }
    })
    return turn.turnId
  }

  /** startReviewTurn queues a re-run of the session's review: a review turn that posts a fresh verdict when it ends. */
  startReviewTurn(sessionId: string): string {
    const turn = this.queueTurn(sessionId, { modelId: 'anthropic/claude-opus-5', effort: 'high', planMode: false })
    this.enqueue(sessionId, (b, current) => {
      if (current.session.status !== 'active') b.session({ status: 'active', failureReason: null })
      reviewRerunScript(b, turn, sandboxState(current.sandbox))
      b.effect((backend, iso) => backend.reviews.postVerdict(sessionId, iso))
    })
    return turn.turnId
  }

  /**
   * createSession is POST /api/sessions: a new session on the first
   * repository the request names, its prompt run as the first turn on a
   * fresh sandbox (in plan mode when asked). The request's other options
   * (an environment's path scope, egress, docker) are accepted and not
   * modelled: no screen shows them back.
   */
  createSession(req: Pick<CreateSessionRequest, 'spawnSource' | 'title' | 'prompt' | 'repos' | 'modelId' | 'effort' | 'planMode'> & { runtime?: string }, createdBy: string): Session {
    const id = this.nextId()
    const at = this.iso()
    const session: Session = {
      id,
      title: req.title,
      status: 'active',
      failureReason: null,
      archived: false,
      spawnSource: req.spawnSource,
      createdBy,
      createdAt: at,
      updatedAt: at,
      repos: req.repos.map((r) => ({ ...r })),
      buildModelId: null,
      buildEffort: null,
      runtime: req.runtime ?? 'opencode',
      sandboxStatus: null,
    }
    this.records.set(id, { session, events: [], sandbox: null, artifacts: [], turns: [], correlationId: null, scripts: 0, playing: false, queue: [], epoch: 0, finishedAt: new Map() })
    if (req.prompt) this.startTurn(id, req.prompt, req.planMode, req.modelId, req.effort)
    return { ...session }
  }

  /** startApprovedBuild queues the build an approved plan starts, on the session's build model and effort. */
  startApprovedBuild(sessionId: string): string {
    const session = this.session(sessionId)
    const turn = this.queueTurn(sessionId, { modelId: session?.buildModelId ?? null, effort: session?.buildEffort ?? null, planMode: false })
    this.enqueue(sessionId, (b) => approvedPlanBuildScript(b, turn))
    return turn.turnId
  }
}
