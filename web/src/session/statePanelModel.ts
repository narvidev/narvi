// statePanelModel.ts -- the Session view's state panel (§12.2 item 1;
// mockups decisions 67 and 68), as a pure model: what happened,
// what happens next, who may act and the actions, for each
// SessionActivity.activity, each awaiting.kind and each lastRun.outcome,
// while the history loads, when its read stopped short of its end, while the
// status read has not answered, and when it failed. The state is read, never
// inferred: it comes from GET
// /api/sessions/{sessionID}/status (SessionActivity) and GET
// /api/sessions/{sessionID}/result (SessionOutcome). The event log only
// names what the state already says -- the open turn's calls, the call
// still waiting for its result, the last boot phase -- and never a state the
// status read contradicts; a log not read to its end names nothing (log:
// null). StatePanel.tsx renders this model.
import type { SessionActivity, SessionOutcome, SessionOutcomePullRequest, SessionOutcomeReview } from '@narvi/contracts/rest-dtos'

import { formatUsd } from './money'
import type { BootPhase } from './sandboxRail'
import { whoMayLine, whoMayStopLine, type Reader, type ReviewSessionKnowledge, type SessionRights } from './sessionRights'
import type { StatusChip, StatusTone } from './sessionStatus'
import { RESUME_EXPLANATION } from './resume'

/**
 * NO_RECENT_EVENT_MS: after this long with no event while a turn is open,
 * pending or running, the panel says No recent event and offers Stop
 * session (mockups decisions 67 and 68; a default recorded in
 * docs/DECISIONS.md, open to the owner's revision).
 */
export const NO_RECENT_EVENT_MS = 60_000

/** What the panel, the Summary and the sync banner say when the history's read stopped short of its end, in the words of the view's other failed reads. */
export const HISTORY_NOT_READ_IN_FULL = "The session's history could not be read in full"

/** What the Summary, the rail and the composer say in place of what the log would show while the history is not read to its end: being read, or its read stopped short. */
export function historyNotReadLine(historyFailed: boolean): string {
  return historyFailed ? HISTORY_NOT_READ_IN_FULL : "Reading the session's history…"
}


export type PanelTone = 'live' | 'ok' | 'warn' | 'crit' | 'neutral'

/** A run of text, or a value kept whole on one line (decision 66: a time, an age or an amount is never broken inside itself). */
export type Seg = string | { nw: string }

export type PanelActionKind =
  | 'jump_live'
  | 'open_call'
  | 'open_turn'
  | 'open_plan'
  | 'approve'
  | 'open_runs'
  | 'reply'
  | 'open_pr'
  | 'resume'
  | 'open_failure'
  | 'stop'
  | 'read_again'

export interface PanelAction {
  kind: PanelActionKind
  label: string
  /** The one filled action of the row, at most (decision 65). */
  filled: boolean
  /** The pull request's page, for open_pr. */
  href?: string
}

/** Which of the panel's states the model is: what the tests name. */
export type PanelStateKey =
  | 'history_loading'
  | 'history_failed'
  | 'status_failed'
  | 'status_pending'
  | 'idle'
  | 'queued'
  | 'queued_quiet'
  | 'live'
  | 'live_quiet'
  | 'delivering'
  | 'scheduled'
  | 'awaiting_plan'
  | 'awaiting_step'
  | 'awaiting_escalation'
  | 'awaiting_unknown'
  | 'completed'
  | 'failed'
  | 'stopped'
  | 'no_run'
  | 'unknown_activity'
  | 'unknown_outcome'

export interface PanelModel {
  key: PanelStateKey
  tone: PanelTone
  /** The ring mark's glyph; null for Live, whose mark is the spark's dot. */
  mark: string | null
  overline: string
  fact: Seg[]
  when: Seg[] | null
  next: Seg[] | null
  who: string | null
  actions: PanelAction[]
}

/** The open turn as the event log shows it: its calls, the call still waiting for a result, and where it sits in the timeline. */
export interface LogOpenTurn {
  /** The turn's card in the timeline (TurnNode.firstEventId), for Jump to live and Open turn. */
  firstEventId: number
  calls: number
  /** The latest call of the turn with no result yet. */
  openCall: { callId: string; toolName: string; input: unknown; startedAt: string } | null
}

export interface PanelInput {
  /** True once the history has been read to its end at least once (the stream's first complete sync). */
  historyLoaded: boolean
  /** True when the history, never read to its end yet, stopped being read short of it (the stream's 'failed'): what the log holds is all there is until Read again, a live event or a reconnect reads on. */
  historyFailed: boolean
  eventCount: number
  status: { state: 'pending' } | { state: 'failed'; failedAt: number } | { state: 'answered'; activity: SessionActivity }
  result: { state: 'pending' } | { state: 'failed' } | { state: 'answered'; outcome: SessionOutcome }
  reader: Reader | null
  creatorName: string | null
  rights: SessionRights
  review: ReviewSessionKnowledge
  /** The turns read (GET /api/sessions/{sessionID}/turns): a turn's rank, null once the read is truncated, before it answers, or for a turn it does not hold. */
  turnRank: (turnId: string) => number | null
  /** The oldest queued turn the turns read holds: its id and when it was sent. */
  oldestPending: { id: string; createdAt: string } | null
  /**
   * What the event log says, or null while the log is not read to its end
   * (the history loading, or its read stopped short): a cut log can stop
   * mid-turn, so it then names no open turn, no call, no last event, no boot
   * phase and no failure to open, and no quiet is counted from it.
   */
  log: {
    openTurn: LogOpenTurn | null
    /** The latest event of the log: its type and when it was stored. */
    lastEvent: { type: string; at: string } | null
    bootPhases: readonly BootPhase[]
  } | null
  /** The plan awaiting approval as the plans read holds it, matched by awaiting.id; null before it answers. */
  plan: { version: number } | null
  build: { modelId: string | null; effort: string | null }
  /** Whether no event has come for NO_RECENT_EVENT_MS while a turn is open, and since when, on the database's clock. */
  quiet: { stale: boolean; sinceMs: number | null }
  /** Now, on the database's clock as the status read last told it. */
  nowMs: number
}

const PRE_READY = new Set(['pending', 'spawning', 'connecting', 'booting'])

/** What a log not read to its end says: nothing. */
const UNREAD_LOG: NonNullable<PanelInput['log']> = { openTurn: null, lastEvent: null, bootPhases: [] }

export function timeOfDay(at: string | number): string {
  return new Date(at).toLocaleTimeString()
}

function hoursMinutes(at: string | number): string {
  return new Date(at).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })
}

/** formatAgo says a span in its largest whole unit, its number and unit joined by a no-break space. */
export function formatAgo(ms: number): string {
  const seconds = Math.max(0, Math.floor(ms / 1000))
  if (seconds < 60) return `${seconds} s`
  const minutes = Math.floor(seconds / 60)
  if (minutes < 60) return `${minutes} min`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return `${hours} h`
  return `${Math.floor(hours / 24)} d`
}

/** turnName names a turn by its rank in the turns read, or, once that read is truncated or before it answers, by its place (decision 69). */
function turnName(rank: number | null, fallback: string): string {
  return rank === null ? fallback : `Turn ${rank}`
}

/** A call's input in a few words: the command, path or pattern it names, as text only. */
export function callSummary(input: unknown): string | null {
  if (input === null || typeof input !== 'object') return null
  const record = input as Record<string, unknown>
  for (const key of ['command', 'filePath', 'path', 'pattern', 'url', 'description']) {
    const value = record[key]
    if (typeof value === 'string' && value.trim() !== '') {
      const text = value.trim().replace(/\s+/g, ' ')
      return text.length > 60 ? `${text.slice(0, 59)}…` : text
    }
  }
  return null
}

const EVENT_WORDS: Record<string, string> = {
  token: "the agent's text",
  tool_call: 'a call',
  tool_result: "a call's result",
  step_start: 'a step starting',
  step_finish: 'a step ending',
  boot_progress: 'a boot phase',
  ready: 'the agent connecting',
  sandbox_status: "the sandbox's status",
  sub_task_start: 'a sub-task starting',
  sub_task_finish: 'a sub-task ending',
  prompt_received: 'the prompt received',
  warning: 'a warning',
  error: 'an error',
}

function eventWords(type: string): string {
  return EVENT_WORDS[type] ?? type.replace(/_/g, ' ')
}

function bootSentence(phases: readonly BootPhase[]): Seg[] {
  if (phases.length === 0) return ['The sandbox is booting.']
  const out: Seg[] = ['The sandbox is booting: ']
  phases.forEach((p, i) => {
    if (i > 0) out.push(', ')
    if (p.open) out.push(`${p.phase}…`)
    else if (p.seconds !== null) out.push(`${p.phase} `, { nw: `${p.seconds < 10 ? p.seconds.toFixed(1) : Math.round(p.seconds)} s` })
    else out.push(p.phase)
  })
  out.push('.')
  return out
}

function queuedNext(sandboxStatus: SessionActivity['sandboxStatus'], phases: readonly BootPhase[]): Seg[] {
  if (sandboxStatus === null) return ['A sandbox starts for it.']
  if (PRE_READY.has(sandboxStatus)) return bootSentence(phases)
  if (sandboxStatus === 'ready' || sandboxStatus === 'snapshotting') return ['It is sent to the sandbox next.']
  return ['It is sent once a sandbox takes it.']
}

const FRESHNESS_WORDS: Record<SessionOutcomeReview['freshness']['state'], string> = {
  current: 'current',
  stale: 'stale',
  unconfirmed: 'not confirmed',
  not_applicable: 'no longer open',
}

/** reviewSentence says where a pull request's code review stands, from SessionOutcomePullRequest.review. */
export function reviewSentence(review: SessionOutcomeReview): string {
  switch (review.state) {
    case 'assessed': {
      const verdict = review.verdict
      if (verdict === null) return 'Its code review has a verdict.'
      const tail = `${verdict.riskLevel} risk, ${FRESHNESS_WORDS[review.freshness.state]}.`
      if (verdict.shippable === 'needs_human') return `Its code review asks for a person: ${tail}`
      if (verdict.shippable === 'block') return `Its code review blocks it: ${tail}`
      return `Its code review passed: ${tail}`
    }
    case 'in_progress':
      return 'Its code review is running.'
    case 'not_assessed':
      return 'Its last code review ended without a verdict.'
    default:
      return 'No code review has run on it yet.'
  }
}

/** The pull requests the last run opened: those recorded once it had started, the session's delivery opening them after the turn ends. */
function openedByRun(outcome: SessionOutcome | null, startedAt: string | null): SessionOutcomePullRequest[] {
  if (outcome === null || startedAt === null) return []
  const from = Date.parse(startedAt)
  return outcome.pullRequests.filter((pr) => Date.parse(pr.createdAt) >= from)
}

function prName(pr: SessionOutcomePullRequest): string {
  return `PR #${pr.number}`
}

const FAILED_FACT: Record<string, string> = {
  timeout: 'ran out of time',
  never_started: 'never started',
}

function action(kind: PanelActionKind, label: string, filled = false, href?: string): PanelAction {
  return href === undefined ? { kind, label, filled } : { kind, label, filled, href }
}

/**
 * derivePanel is the panel for one moment. Precedence: a failed status read
 * first (it is actionable, Read again), then a history still loading (the
 * panel concludes nothing), then a history whose read stopped short while
 * the status read has not answered (actionable, Read again), then a status
 * read not answered yet, then the activity the read answered. Once the
 * status read answers, a history read short of its end hides none of the
 * session's actions: the activity is the status read's, the view's banner
 * says the history is not read in full and offers Read again, and the
 * panel reads nothing from the cut log (log: null).
 */
export function derivePanel(input: PanelInput): PanelModel {
  const { status, rights, reader, creatorName } = input
  const log = input.log ?? UNREAD_LOG
  // The quiet is counted from the log's last event: none from a cut log.
  const stale = input.log !== null && input.quiet.stale

  if (status.state === 'failed') {
    return {
      key: 'status_failed',
      tone: 'neutral',
      mark: '?',
      overline: 'State not available',
      fact: ["The session's state could not be read"],
      when: ['status read failed at ', { nw: timeOfDay(status.failedAt) }],
      next: ['Nothing here says it finished: the history below is what has loaded.'],
      who: null,
      actions: [action('read_again', 'Read again')],
    }
  }
  if (!input.historyLoaded && !input.historyFailed) {
    return {
      key: 'history_loading',
      tone: 'neutral',
      mark: '↓',
      overline: 'Loading history',
      fact: ["Reading the session's history"],
      when: [{ nw: `${input.eventCount} event${input.eventCount === 1 ? '' : 's'}` }, ' so far'],
      next: ['Nothing is concluded until the history is complete.'],
      who: null,
      actions: [],
    }
  }
  if (!input.historyLoaded && input.historyFailed && status.state === 'pending') {
    return {
      key: 'history_failed',
      tone: 'neutral',
      mark: '?',
      overline: 'History not read in full',
      fact: [HISTORY_NOT_READ_IN_FULL],
      when: [{ nw: `${input.eventCount} event${input.eventCount === 1 ? '' : 's'}` }, ' read'],
      next: ['Nothing is concluded until the history is complete.'],
      who: null,
      actions: [action('read_again', 'Read again')],
    }
  }
  if (status.state === 'pending') {
    return {
      key: 'status_pending',
      tone: 'neutral',
      mark: '↓',
      overline: 'Reading status',
      fact: ["Reading the session's state"],
      when: null,
      next: ['Nothing is concluded until the status read answers.'],
      who: null,
      actions: [],
    }
  }

  const activity = status.activity
  const outcome = input.result.state === 'answered' ? input.result.outcome : null
  const stopWho = whoMayStopLine(reader, creatorName, rights, input.review, input.result.state === 'failed')
  const stopAction = rights.stop ? [action('stop', 'Stop session')] : []
  const ago = (sinceMs: number) => formatAgo(input.nowMs - sinceMs)

  switch (activity.activity) {
    case 'idle':
      return {
        key: 'idle',
        tone: 'neutral',
        mark: '·',
        overline: 'No turn yet',
        fact: ['Nothing has been asked yet'],
        when: null,
        next: ['The first message starts the sandbox.'],
        who: whoMayLine('write', reader, creatorName, rights, rights.prompt),
        actions: [],
      }

    case 'queued': {
      const pending = input.oldestPending
      const queuedName = turnName(pending === null ? null : input.turnRank(pending.id), 'A turn')
      if (stale) {
        const lastPhase = log.bootPhases[log.bootPhases.length - 1]
        const since = pending !== null ? Date.parse(pending.createdAt) : input.quiet.sinceMs
        const when: Seg[] | null =
          lastPhase !== undefined
            ? [`last boot phase: ${lastPhase.phase} · `, { nw: timeOfDay(lastPhase.startedAt) }]
            : log.lastEvent !== null
              ? [`last event: ${eventWords(log.lastEvent.type)} · `, { nw: timeOfDay(log.lastEvent.at) }]
              : null
        return {
          key: 'queued_quiet',
          tone: 'warn',
          mark: '!',
          overline: 'No recent event',
          fact: since === null ? [`${queuedName} is queued, no event since`] : [`${queuedName} queued `, { nw: ago(since) }, ' ago, no event since'],
          when,
          next: ['No progress has come since: the log alone does not say whether the turn will start.'],
          who: stopWho,
          actions: stopAction,
        }
      }
      return {
        key: 'queued',
        tone: 'warn',
        mark: '…',
        overline: 'Queued, not started',
        fact: [`${queuedName} is queued, not started`],
        when: pending === null ? null : ['sent ', { nw: timeOfDay(pending.createdAt) }],
        next: queuedNext(activity.sandboxStatus, log.bootPhases),
        who: null,
        actions: [],
      }
    }

    case 'running': {
      const inFlight = activity.inFlightTurn
      const rank = inFlight === null ? null : input.turnRank(inFlight.turnId)
      const name = turnName(rank, 'The open turn')
      const open = log.openTurn
      const reviewer = input.review === 'review_session' ? 'reviewer' : 'agent'
      if (stale) {
        const call = open?.openCall ?? null
        if (call !== null) {
          const summary = callSummary(call.input)
          return {
            key: 'live_quiet',
            tone: 'warn',
            mark: '!',
            overline: 'No recent event',
            fact: ['Call sent ', { nw: ago(Date.parse(call.startedAt)) }, ' ago, no result'],
            when: [[call.toolName, summary, rank === null ? 'the open turn' : `turn ${rank}`].filter((part): part is string => part !== null).join(' · ') + ' · ', { nw: timeOfDay(call.startedAt) }],
            next: [`The log alone does not say whether the ${reviewer} is still working.`],
            who: stopWho,
            actions: [action('open_call', 'Open call'), ...stopAction],
          }
        }
        const last = log.lastEvent
        return {
          key: 'live_quiet',
          tone: 'warn',
          mark: '!',
          overline: 'No recent event',
          fact: input.quiet.sinceMs === null ? [`${name} has sent nothing lately`] : [`${name} has sent nothing for `, { nw: ago(input.quiet.sinceMs) }],
          when: last === null ? null : [`last event: ${eventWords(last.type)} · `, { nw: timeOfDay(last.at) }],
          next: [`The log alone does not say whether the ${reviewer} is still working.`],
          who: stopWho,
          actions: [...(open !== null ? [action('open_turn', 'Open turn')] : []), ...stopAction],
        }
      }
      const calls = open?.calls ?? 0
      const fact = calls === 0 ? `${name} is running` : `${name} is running, ${calls} call${calls === 1 ? '' : 's'} so far`
      const last = log.lastEvent
      const when: Seg[] | null = last === null ? null : ['last event ', { nw: timeOfDay(last.at) }, ' · ', { nw: `${ago(Date.parse(last.at))} ago` }]
      const jump = open !== null ? [action('jump_live', 'Jump to live')] : []
      const gate = activity.awaiting
      const base = { key: 'live' as const, tone: 'live' as const, mark: null, overline: 'Live', fact: [fact], when }
      if (gate !== null && gate.kind === 'workflow_escalation') {
        return {
          ...base,
          next: ['A workflow run escalated for review at ', { nw: hoursMinutes(gate.since) }, '; new work sent once this turn ends answers it.'],
          who: whoMayLine('answer', reader, creatorName, rights, rights.prompt),
          actions: [...jump, action('open_runs', 'Open runs')],
        }
      }
      if (gate !== null && gate.kind === 'plan') {
        const plan = input.plan === null ? 'A plan' : `Plan v${input.plan.version}`
        return {
          ...base,
          next: [`${plan} has been awaiting approval since `, { nw: hoursMinutes(gate.since) }, '.'],
          who: whoMayLine('approve', reader, creatorName, rights, rights.approvePlan),
          actions: [...jump, action('open_plan', input.plan === null ? 'Open plan' : `Open plan v${input.plan.version}`)],
        }
      }
      if (gate !== null && gate.kind === 'workflow_step') {
        return {
          ...base,
          next: ['A workflow step has been awaiting a decision since ', { nw: hoursMinutes(gate.since) }, '.'],
          who: whoMayLine('decide', reader, creatorName, rights, rights.prompt),
          actions: [...jump, action('open_runs', 'Open runs')],
        }
      }
      return {
        ...base,
        next: [rights.prompt ? 'A reply can be sent once this turn ends; you can write it now.' : 'A reply can be sent once this turn ends.'],
        who: whoMayLine('act', reader, creatorName, rights, rights.prompt),
        actions: jump,
      }
    }

    case 'delivering': {
      const last = activity.lastRun
      const name = turnName(last === null ? null : input.turnRank(last.turnId), 'The last run')
      return {
        key: 'delivering',
        tone: 'warn',
        mark: '↑',
        overline: 'Delivering',
        fact: [`${name} completed, pushing the branch`],
        when: last?.finishedAt ? ['finished ', { nw: timeOfDay(last.finishedAt) }] : null,
        next: ['The pull request opens with no new input.'],
        who: null,
        actions: [],
      }
    }

    case 'scheduled':
      return {
        key: 'scheduled',
        tone: 'neutral',
        mark: '↻',
        overline: 'Scheduled',
        fact: ['Work is scheduled, no turn yet'],
        when: null,
        next: ["A re-review after a push, or a release's manifest check, can start a turn with no new input."],
        who: null,
        actions: [],
      }

    case 'awaiting_approval': {
      const gate = activity.awaiting
      // A gate this view does not know, or none named: said as neutral, and offered no action.
      const unknownGate: PanelModel = { key: 'awaiting_unknown', tone: 'neutral', mark: '→', overline: 'Awaiting a person', fact: ['The session is awaiting a person'], when: null, next: ['This view does not know that gate yet.'], who: null, actions: [] }
      if (gate === null) return unknownGate
      const since: Seg[] = ['since ', { nw: hoursMinutes(gate.since) }]
      if (gate.kind === 'plan') {
        const planLabel = input.plan === null ? 'Open plan' : `Open plan v${input.plan.version}`
        const model = input.build.modelId === null ? null : input.build.effort === null ? input.build.modelId : `${input.build.modelId} · ${input.build.effort}`
        return {
          key: 'awaiting_plan',
          tone: 'warn',
          mark: '→',
          overline: rights.approvePlan ? 'Awaiting your approval' : 'Awaiting approval',
          fact: [input.plan === null ? 'A plan is awaiting approval' : `Plan v${input.plan.version} is awaiting approval`],
          when: since,
          next: model === null ? ['Approve & build starts the build turn.'] : ['Approve & build starts the build turn on ', { nw: model }, '.'],
          who: whoMayLine('approve', reader, creatorName, rights, rights.approvePlan),
          actions: [action('open_plan', planLabel), ...(rights.approvePlan ? [action('approve', 'Approve & build', true)] : [])],
        }
      }
      if (gate.kind === 'workflow_step') {
        return {
          key: 'awaiting_step',
          tone: 'warn',
          mark: '⇥',
          overline: 'Awaiting a decision',
          fact: ['A workflow step is awaiting a decision'],
          when: since,
          next: ['The decision is taken in the workflow run.'],
          who: whoMayLine('decide', reader, creatorName, rights, rights.prompt),
          actions: [action('open_runs', 'Open runs')],
        }
      }
      if (gate.kind !== 'workflow_escalation') return unknownGate
      return {
        key: 'awaiting_escalation',
        tone: 'warn',
        mark: '↗',
        overline: 'Escalated for review',
        fact: ['A workflow run escalated for review'],
        when: since,
        next: ['New work sent to this session answers it.'],
        who: whoMayLine('answer', reader, creatorName, rights, rights.prompt),
        actions: [action('open_runs', 'Open runs'), ...(rights.prompt ? [action('reply', 'Reply')] : [])],
      }
    }

    case 'finished': {
      const last = activity.lastRun
      if (last === null) {
        return {
          key: 'no_run',
          tone: 'neutral',
          mark: '∅',
          overline: 'No run',
          fact: ['No turn has run'],
          when: null,
          next: ['Turns were sent and each ended before it ran: a review whose pull request moved, or a turn the session guard refused, the session having spent its cap or run its budget with no progress.'],
          who: whoMayLine('write', reader, creatorName, rights, rights.prompt),
          actions: rights.prompt ? [action('reply', 'Reply')] : [],
        }
      }
      const name = turnName(input.turnRank(last.turnId), 'The last run')
      const finishedAt = last.finishedAt
      if (last.outcome === 'completed') {
        const run = outcome?.lastRun?.turnId === last.turnId ? outcome.lastRun : null
        const opened = openedByRun(outcome, run?.startedAt ?? null)
        const first = opened[0]
        const fact = first === undefined ? `${name} completed` : `${name} completed, ${prName(first)}${opened.length > 1 ? ` and ${opened.length - 1} more` : ''} opened`
        const when: Seg[] = []
        if (finishedAt !== null) when.push('finished ', { nw: timeOfDay(finishedAt) })
        if (run !== null && run.costUsd !== null) when.push(when.length > 0 ? ' · ' : '', { nw: formatUsd(run.costUsd) })
        return {
          key: 'completed',
          tone: 'ok',
          mark: '✓',
          overline: 'Completed',
          fact: [fact],
          when: when.length > 0 ? when : null,
          next: [first === undefined ? 'Nothing is running: a reply starts a new turn.' : reviewSentence(first.review)],
          who: whoMayLine('act', reader, creatorName, rights, rights.prompt),
          actions: [...(first !== undefined ? [action('open_pr', `Open ${prName(first)}`, false, first.url)] : []), ...(rights.prompt ? [action('reply', 'Reply')] : [])],
        }
      }
      if (last.outcome === 'cancelled') {
        return {
          key: 'stopped',
          tone: 'neutral',
          mark: '■',
          overline: 'Stopped',
          fact: [`${name} was stopped`],
          when: finishedAt === null ? null : ['stopped at ', { nw: timeOfDay(finishedAt) }],
          next: ['Nothing is running: Resume or a reply starts a new turn.'],
          who: whoMayLine('act', reader, creatorName, rights, rights.prompt),
          actions: rights.prompt ? [action('resume', 'Resume turn'), action('reply', 'Reply')] : [],
        }
      }
      if (last.outcome !== 'failed') {
        // An outcome this view does not know: never read as failed.
        return {
          key: 'unknown_outcome',
          tone: 'neutral',
          mark: '·',
          overline: 'Finished',
          fact: [`${name} ended: ${String(last.outcome)}`],
          when: finishedAt === null ? null : ['finished ', { nw: timeOfDay(finishedAt) }],
          next: ['This view does not know how that run ended.'],
          who: null,
          actions: [],
        }
      }
      const reason = last.failureReason
      const when: Seg[] = [`reason: ${reason ?? 'not recorded'}`]
      if (finishedAt !== null) when.push(' · ', { nw: timeOfDay(finishedAt) })
      return {
        key: 'failed',
        tone: 'crit',
        mark: '✕',
        overline: 'Failed',
        fact: [`${name} ${(reason !== null && FAILED_FACT[reason]) || 'failed'}`],
        when,
        next: [RESUME_EXPLANATION],
        who: whoMayLine('resume', reader, creatorName, rights, rights.prompt),
        // Open failure opens the failed turn's card in the log: none in a cut log.
        actions: [...(rights.prompt ? [action('resume', 'Resume turn', true)] : []), ...(input.log !== null ? [action('open_failure', 'Open failure')] : [])],
      }
    }

    default:
      return {
        key: 'unknown_activity',
        tone: 'neutral',
        mark: '?',
        overline: String(activity.activity),
        fact: [`The session reads ${String(activity.activity)}`],
        when: null,
        next: ['This view does not know that state yet.'],
        who: null,
        actions: [],
      }
  }
}

/**
 * lastProgressEvent is the log's latest event that says the work moved, for
 * the panel's quiet threshold and its last-event line: every type but the
 * sandbox's heartbeat, which the agent sends every 30 s while its sandbox
 * lives and which says nothing of the turn (a default, docs/DECISIONS.md).
 */
export function lastProgressEvent(events: readonly { type: string; createdAt: string }[]): { type: string; at: string } | null {
  for (let i = events.length - 1; i >= 0; i -= 1) {
    const e = events[i]
    if (e !== undefined && e.type !== 'heartbeat') return { type: e.type, at: e.createdAt }
  }
  return null
}

/** segText flattens a run of segments to plain text, for a label or a test. */
export function segText(segs: readonly Seg[] | null): string {
  if (segs === null) return ''
  return segs.map((s) => (typeof s === 'string' ? s : s.nw)).join('')
}

/** The words the confirmation of Stop session says, the panel's and the rail's alike (decision 68). */
export const STOP_CONFIRM_TITLE = 'Stop this session?'
export const STOP_CONFIRM_TEXT = 'It also stops every session this one started, and their open turns.'

/** The ids of the timeline's elements the panel's actions go to (Timeline.tsx sets them). */
export const timelineAnchor = {
  turn: (firstEventId: number) => `turn-${firstEventId}`,
  call: (callId: string) => `call-${callId}`,
}

/** The composer's field, which Reply focuses. */
export const COMPOSER_FIELD_ID = 'composer-prompt'

/** reviewChip is a pull request's review in a chip's words, from SessionOutcomePullRequest.review: whether its code review asks for a person, passed or blocks, and a verdict no longer current said so. */
export function reviewChip(review: SessionOutcomeReview): StatusChip {
  const tone = (t: StatusTone, label: string): StatusChip => ({ tone: t, label: `review: ${label}` })
  switch (review.state) {
    case 'assessed': {
      const stale = review.freshness.state === 'current' ? '' : ` · ${review.freshness.state === 'not_applicable' ? 'no longer open' : review.freshness.state}`
      if (review.verdict?.shippable === 'needs_human') return tone('warn', `needs a person${stale}`)
      if (review.verdict?.shippable === 'block') return tone('crit', `blocks${stale}`)
      return tone('ok', `passed${stale}`)
    }
    case 'in_progress':
      return tone('neutral', 'running')
    case 'not_assessed':
      return tone('neutral', 'not assessed')
    default:
      return tone('neutral', 'none yet')
  }
}
