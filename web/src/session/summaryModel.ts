// summaryModel.ts -- the Session view's Summary reading (§12.2 item 1;
// mockups decision 69), as a pure model: where the session stands for this
// reader (For you, Results, Cost), the queued turns, then the turns latest
// first, the last one open. It is built from what three routes and the
// event log already carry, with no route of its own: the timeline model
// (buildTimelineModel, from the session's events), GET
// /api/sessions/{sessionID}/turns and GET /api/sessions/{sessionID}/result,
// with the state panel's own model for what waits on the reader and
// GET /api/decision-inbox for whether a pull request is in the reader's
// queue. No tool call, input or output is in it: a step is a line of the
// agent's own text and a count of its calls, each line naming the anchor
// of its event in the Timeline (Timeline.tsx), which a link opens.
import type { ListDecisionInboxResponse, ListSessionTurnsResponse, SessionOutcome, SessionOutcomeReview, SessionTurn } from '@narvi/contracts/rest-dtos'

import type { EventEnvelope } from '../ws/types'
import { asStepFinish, asToken } from './eventPayloads'
import { partText, type CutFrame } from './tokenCut'
import { classifyStepCost } from './costRollup'
import { formatUsd } from './money'
import type { Reader, SessionRights } from './sessionRights'
import type { StatusChip } from './sessionStatus'
import { historyNotReadLine, reviewChip, type PanelAction, type PanelModel, type Seg } from './statePanelModel'
import { MAX_RENDERED_TURNS } from './timelineModel'
import type { StepNode, TimelineModel, TurnNode } from './timelineModel'
import { indexSessionTurns } from './turnRuntime'


/** A turn of more than this many steps is folded but for its first step, its last two, and any with a failure, a pull request or the live work. */
export const FOLD_ABOVE_STEPS = 6

/** The Timeline's element ids, which the Summary's links name in the route's search parameters. */
export const anchorOf = {
  turn: (turn: Pick<TurnNode, 'firstEventId'>) => `turn-${turn.firstEventId}`,
  step: (step: Pick<StepNode, 'firstEventId'>) => `step-${step.firstEventId}`,
}

/** The id of the Summary's element linking to anchor: where Back to the summary returns the focus. */
export function summaryLineId(anchor: string): string {
  return `sum-${anchor}`
}

export interface SummaryStep {
  anchor: string
  state: 'done' | 'live' | 'fail'
  /** The step's first sentence of text, the agent's own; null when the step said nothing. */
  text: string | null
  calls: number
}

/** A run of the steps a fold hides, shown in place when opened. */
export type SummaryRow = { kind: 'step'; step: SummaryStep } | { kind: 'fold'; steps: SummaryStep[] }

export interface SummaryReply {
  /** The turn's reply, read by SessionOutcome.lastRun.summary's rule; null when the turn left no text. */
  text: string | null
  /** True when the result read cut it at 4,000 characters: the whole text is in the Timeline. */
  truncated: boolean
  /** True when it is a frame cut on its way from the sandbox (§6.1), as the result read or the log says. */
  cut: boolean
}

export interface SummaryPr {
  label: string
  href: string | null
  /** Where its code review stands, in the review chip's words, when the result read reports it. */
  review: string | null
}

export interface SummaryTurn {
  key: number
  anchor: string
  /** "Turn N", its rank in the turns read; null once that read is truncated, before it answers, or for a turn it does not hold. */
  name: string | null
  /** When the turn was created, as the turns read holds it, else when its first step began. */
  at: string | null
  chip: StatusChip
  /** The turn's priced spend: the result read's for the last run, else its stored steps'; null when none was priced. */
  usd: number | null
  live: boolean
  rows: SummaryRow[]
  calls: number
  prs: SummaryPr[]
  reply: SummaryReply
  /** "provider/model · effort", as the turns read records the turn's dispatch; null when it holds no such turn. */
  model: string | null
  /** The latest turn is open, the earlier ones folded to their header. */
  open: boolean
}

export interface QueuedSummaryTurn {
  id: string
  name: string | null
  at: string
}

export type ForYouItem =
  | { kind: 'act'; key: string; text: Seg[]; actions: PanelAction[] }
  | {
      kind: 'review'
      key: string
      repoFullName: string
      number: number
      /** The pull request's page, when the result read names it (SessionOutcomePullRequest.url); null for the pull request this session reviews, whose review view the item opens instead. */
      href: string | null
      risk: string
      /** True only when GET /api/decision-inbox lists the pull request to this reader. */
      inQueue: boolean
    }

/** Where a read stands: not answered yet, failed, or answered. */
export type ReadState = 'pending' | 'failed' | 'answered'

/**
 * For you reads three things: the status read, the result read and who the
 * reader is (GET /api/me). While any is pending it is reading; once none
 * is, it lists what it can and names what could not be read, so it says
 * nothing waits on the reader only when all three answered.
 */
export type ForYouState = { state: 'reading' } | { state: 'answered'; items: ForYouItem[]; unread: string[] }

export interface SummaryModel {
  forYou: ForYouState
  results: Seg[][]
  cost: Seg[]
  queued: QueuedSummaryTurn[]
  turns: SummaryTurn[]
  /** The turns the Summary, as the Timeline, does not show: older than the newest MAX_RENDERED_TURNS (Timeline.tsx). */
  hiddenTurns: number
  /** Whether the turns read is truncated: no turn is named by its number. */
  truncated: boolean
}

export interface SummaryInput {
  /** True once the history has been read to its end: until then the log is partial, and the Summary concludes nothing from it, as the panel concludes nothing. */
  historyLoaded: boolean
  /** True when the history, never read to its end yet, stopped being read short of it: the Summary says so where it would say it is reading it, and still concludes nothing from the log. */
  historyFailed: boolean
  model: TimelineModel
  /** The turns read; undefined before it answers or when it failed. */
  turnsRead: ListSessionTurnsResponse | undefined
  status: { state: 'pending' } | { state: 'failed' } | { state: 'answered'; activity: { inFlightTurn: { turnId: string } | null; pendingTurns: number; activity: string } }
  result: { state: 'pending' } | { state: 'failed' } | { state: 'answered'; outcome: SessionOutcome }
  reader: Reader | null
  /** Where GET /api/me stands: reader is null while it is pending or when it failed. */
  readerRead: ReadState
  /** The state panel's model at this moment: For you offers what it offers, under the same rules. */
  panel: PanelModel
  rights: Pick<SessionRights, 'prompt' | 'approvePlan'>
  /** The decision inbox as it lists to this reader; undefined before it answers, when it failed, or when nothing asks it. */
  inbox: ListDecisionInboxResponse | undefined
  /** The header's chip: the open turn's, so the Summary tells the state the header tells. */
  headerChip: StatusChip
  /** The session's priced spend, summed from its stored step_finish events, every lane's (stepCosts): null when no step was priced. */
  sessionUsd: number | null
  /** The steps recorded unpriced across the session, counted apart, never as $0. */
  unpricedSteps: number
  /** The open turn's priced spend so far (costRollup.ts's turnUsd). */
  openTurnUsd: number | null
  /** A turn's priced spend from the stored step_finish events between its first event and the next turn's: null when none was priced. */
  turnUsd: (turn: TurnNode, next: TurnNode | undefined) => number | null
  /** A turn's reply as the log holds it, by SessionOutcome.lastRun.summary's rule (replyFromLog): for a turn the result read does not name. */
  replyOf: (turn: TurnNode, next: TurnNode | undefined) => SummaryReply
}

const ROLES_OFFERED_REVIEW = new Set(['member', 'maintainer', 'admin'])

/** mayBeOfferedReview says whether a reader of this role is offered a pull request's review: a member, a maintainer or an admin, never a viewer nor a role this client predates. */
export function mayBeOfferedReview(role: Reader['role']): boolean {
  return ROLES_OFFERED_REVIEW.has(role)
}

/**
 * reviewAsksForAPerson is the review item's rule (mockups decision 69; the
 * owner's, 2026-12-17): the newest attempt posted a verdict (assessed, never
 * not_assessed, whose older verdict no attempt stands behind), the verdict
 * asks for a person (needs_human), and it is current (never stale,
 * unconfirmed, or not_applicable, a merged or closed pull request).
 */
export function reviewAsksForAPerson(review: SessionOutcomeReview): boolean {
  return review.state === 'assessed' && review.verdict !== null && review.verdict.shippable === 'needs_human' && review.freshness.state === 'current'
}

/** The pull requests this session opened or reviews whose code review asks for a person, offered for review to a member, a maintainer or an admin, never to a viewer. */
export function reviewItems(outcome: SessionOutcome, reader: Reader | null, inbox: ListDecisionInboxResponse | undefined): ForYouItem[] {
  if (reader === null || !mayBeOfferedReview(reader.role)) return []
  const listed = (repo: string, number: number) => (inbox?.items ?? []).some((item) => item.repoFullName !== null && item.repoFullName.toLowerCase() === repo.toLowerCase() && item.prNumber === number)
  const items: ForYouItem[] = []
  const seen = new Set<string>()
  const offer = (repoFullName: string, number: number, review: SessionOutcomeReview, href: string | null) => {
    const key = `${repoFullName.toLowerCase()}#${number}`
    if (seen.has(key) || !reviewAsksForAPerson(review) || review.verdict === null) return
    seen.add(key)
    items.push({ kind: 'review', key, repoFullName, number, href, risk: `${review.verdict.riskLevel} risk · current`, inQueue: listed(repoFullName, number) })
  }
  for (const pr of outcome.pullRequests) offer(pr.repoFullName, pr.number, pr.review, pr.url)
  const reviewed = outcome.reviewedPullRequest
  if (reviewed !== null) offer(reviewed.repoFullName, reviewed.number, reviewed.review, null)
  return items
}

/** The panel's actions For you repeats: those that act on what waits, never a jump in the view or Stop session. */
const ACTS = new Set<PanelAction['kind']>(['approve', 'open_plan', 'open_runs', 'reply', 'resume', 'open_failure'])

/**
 * panelItems is what the state panel says waits on this reader, with the
 * actions it offers them for it, under its own rights (sessionRights.ts):
 * a plan to approve (approvePlan), a workflow step to decide or an
 * escalation to answer (prompt, the rule of who may decide and of new work
 * sent to the session), a failed run to resume (prompt). A stopped session,
 * a completed one or a quiet turn waits on no one: the panel offers its
 * actions there, and For you lists nothing for them.
 */
export function panelItems(panel: PanelModel, rights: Pick<SessionRights, 'prompt' | 'approvePlan'>): ForYouItem[] {
  const acts = panel.actions.filter((a) => ACTS.has(a.kind))
  const item = (may: boolean, text: Seg[], actions: PanelAction[] = acts): ForYouItem[] => (may && actions.length > 0 ? [{ kind: 'act', key: panel.key, text, actions }] : [])
  switch (panel.key) {
    case 'awaiting_plan':
      return item(rights.approvePlan, panel.fact)
    case 'awaiting_step':
    case 'awaiting_escalation':
    case 'failed':
      return item(rights.prompt, panel.fact)
    case 'live': {
      // A gate reported beside the running turn: the panel's link to it, for a reader who may act on it.
      const gate = panel.actions.filter((a) => a.kind === 'open_plan' || a.kind === 'open_runs')
      const may = gate.some((a) => a.kind === 'open_plan') ? rights.approvePlan : rights.prompt
      return item(may, panel.next ?? [], gate)
    }
    default:
      return []
  }
}

function forYouOf(input: SummaryInput): ForYouState {
  const pending = input.status.state === 'pending' || input.result.state === 'pending' || input.readerRead === 'pending' || input.panel.key === 'history_loading' || input.panel.key === 'status_pending'
  if (pending) return { state: 'reading' }
  const unread: string[] = []
  if (input.status.state === 'failed') unread.push("the session's state")
  if (input.result.state === 'failed') unread.push("the session's result")
  if (input.readerRead === 'failed') unread.push('who you are')
  // The history is not among them: what waits on the reader is the status
  // and the result reads' to say (the panel's and the review's items), and a
  // history read short of its end hides none of it (derivePanel).
  const known = input.readerRead === 'answered'
  const items = [
    ...(known && input.status.state === 'answered' ? panelItems(input.panel, input.rights) : []),
    ...(known && input.result.state === 'answered' ? reviewItems(input.result.outcome, input.reader, input.inbox) : []),
  ]
  return { state: 'answered', items, unread }
}

/** The first sentence of a text, on one line: a step's line. A full stop after a digit ends no sentence: it numbers a list ("1. add a scope"). */
export function firstSentence(text: string): string {
  const line = text.replace(/\s+/g, ' ').trim()
  const end = /(?<![0-9])[.!?](\s|$)/.exec(line)
  const sentence = end === null ? line : line.slice(0, end.index + 1)
  return sentence.length > 200 ? `${sentence.slice(0, 199)}…` : sentence
}

function stepText(step: StepNode): string | null {
  const part = step.tokens.find((t) => t.text.trim() !== '')
  return part === undefined ? null : firstSentence(part.text)
}

function stepFailed(step: StepNode, turnLive: boolean): boolean {
  return step.toolCalls.some((c) => (c.result === null ? !turnLive : c.result.isError))
}

function summaryStep(step: StepNode, turn: TurnNode, last: boolean): SummaryStep {
  const live = turn.live && (last || step.live)
  return { anchor: anchorOf.step(step), state: live ? 'live' : stepFailed(step, turn.live) ? 'fail' : 'done', text: stepText(step), calls: step.toolCalls.length }
}

/**
 * foldSteps is the folding rule: a turn of more than FOLD_ABOVE_STEPS steps
 * shows its first step, its last two, and any with a failure, a pull
 * request or the live work; each run of the others is one fold.
 */
export function foldSteps(turn: TurnNode): SummaryRow[] {
  const steps = turn.steps.map((s, i) => summaryStep(s, turn, i === turn.steps.length - 1))
  if (steps.length <= FOLD_ABOVE_STEPS) return steps.map((step) => ({ kind: 'step', step }))
  const kept = (i: number) => {
    const node = turn.steps[i]
    const step = steps[i]
    if (node === undefined || step === undefined) return false
    return i === 0 || i >= steps.length - 2 || step.state !== 'done' || node.pullRequests.length > 0
  }
  const rows: SummaryRow[] = []
  let hidden: SummaryStep[] = []
  steps.forEach((step, i) => {
    if (kept(i)) {
      if (hidden.length > 0) rows.push({ kind: 'fold', steps: hidden })
      hidden = []
      rows.push({ kind: 'step', step })
    } else {
      hidden.push(step)
    }
  })
  if (hidden.length > 0) rows.push({ kind: 'fold', steps: hidden })
  return rows
}

/**
 * replyFromLog is a turn's reply as the log holds it, by the one rule the
 * server reads a turn's final text with (plan.FinalText, which
 * SessionOutcome.lastRun.summary reads): within the turn's window of the
 * log, from its first event up to the next turn's, every token frame,
 * every lane's, a sub-task's included; a part is read from its non-empty
 * frames, untrimmed, at the frame tokenCut.ts's partText reads; and the
 * reply is the part whose first frame in the window is newest, among the
 * parts with text.
 */
export function replyFromLog(events: readonly EventEnvelope[], turn: Pick<TurnNode, 'firstEventId'>, next: Pick<TurnNode, 'firstEventId'> | undefined): SummaryReply {
  const parts = new Map<string, { firstId: number; frames: CutFrame[] }>()
  for (const event of events) {
    if (event.id < turn.firstEventId || (next !== undefined && event.id >= next.firstEventId)) continue
    const token = asToken(event)
    if (token === null) continue
    let part = parts.get(token.messageId)
    if (part === undefined) {
      part = { firstId: event.id, frames: [] }
      parts.set(token.messageId, part)
    }
    part.firstId = Math.min(part.firstId, event.id)
    if (token.text !== '') part.frames.push({ text: token.text, cut: token.cut ?? null })
  }
  let last: { firstId: number; frames: CutFrame[] } | null = null
  for (const part of parts.values()) if (part.frames.length > 0 && (last === null || part.firstId > last.firstId)) last = part
  const picked = last === null ? null : partText(last.frames)
  return picked === null ? { text: null, truncated: false, cut: false } : { text: picked.text, truncated: false, cut: picked.cut !== null }
}

function logChip(turn: TurnNode): StatusChip {
  const outcome = turn.outcome
  if (outcome === null) return { tone: 'run', label: 'running' }
  if (outcome.outcome === 'completed') return { tone: 'ok', label: 'completed' }
  if (outcome.outcome === 'cancelled') return { tone: 'neutral', label: 'cancelled' }
  const reason = outcome.reason
  return { tone: 'crit', label: reason === 'timeout' || reason === 'never_started' ? `failed · ${reason}` : 'failed' }
}

function modelLine(row: SessionTurn | null): string | null {
  if (row === null || row.dispatchedAt === null) return null
  const parts = [row.modelId ?? 'default model', row.effort].filter((p): p is string => p !== null && p !== '')
  return parts.join(' · ')
}

function prName(number: number | null, url: string): string {
  return number === null ? url : `PR #${number}`
}

/** hoursMinutes is a time of day, kept whole on one line. */
export function hoursMinutes(iso: string): string {
  return new Date(iso).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })
}

export function buildSummary(input: SummaryInput): SummaryModel {
  const read = input.turnsRead
  const truncated = read?.truncated ?? false
  const rows = read?.turns ?? []
  const rowOf = indexSessionTurns(rows)
  const rankOf = (id: string): number | null => {
    if (read === undefined || truncated) return null
    const index = rows.findIndex((t) => t.id === id)
    return index < 0 ? null : index + 1
  }
  const outcome = input.result.state === 'answered' ? input.result.outcome : null
  const lastRunId = outcome?.lastRun?.turnId ?? null

  // A partial log names neither the newest turn nor the session's spend.
  const all = input.historyLoaded ? input.model.turns : []
  const shown = all.slice(-MAX_RENDERED_TURNS)
  const turns: SummaryTurn[] = []
  for (let i = shown.length - 1; i >= 0; i -= 1) {
    const turn = shown[i]
    if (turn === undefined) continue
    const next = shown[i + 1]
    const row = rowOf(turn.turnRef)
    const rank = row === null ? null : rankOf(row.id)
    const isLastRun = row !== null && lastRunId !== null && row.id === lastRunId && turn.outcome !== null
    const latest = i === shown.length - 1
    // The newest turn tells the header's state while the log shows it open, or once the status read says how the last run ended.
    const chip = latest && (turn.live || input.status.state !== 'answered' || input.status.activity.activity === 'finished') ? input.headerChip : logChip(turn)
    const lastRun = isLastRun ? (outcome?.lastRun ?? null) : null
    const reply: SummaryReply =
      lastRun !== null
        ? { text: lastRun.summary.text, truncated: lastRun.summary.truncated, cut: lastRun.summary.cut !== null }
        : turn.live
          ? { text: null, truncated: false, cut: false }
          : input.replyOf(turn, next)
    const prs: SummaryPr[] = turn.steps.flatMap((s) =>
      s.pullRequests.map((pr) => {
        const known = outcome?.pullRequests.find((p) => p.url === pr.url || (pr.repo !== null && p.repoFullName === pr.repo && p.number === pr.number)) ?? null
        return { label: prName(pr.number, pr.url), href: known?.url ?? pr.url, review: known === null ? null : reviewChip(known.review).label }
      }),
    )
    turns.push({
      key: turn.firstEventId,
      anchor: anchorOf.turn(turn),
      name: rank === null ? null : `Turn ${rank}`,
      at: row?.createdAt ?? turn.steps[0]?.startedAt ?? null,
      chip,
      usd: lastRun !== null ? lastRun.costUsd : input.turnUsd(turn, next),
      live: turn.live,
      rows: foldSteps(turn),
      calls: turn.steps.reduce((n, s) => n + s.toolCalls.length, 0),
      prs,
      reply,
      model: modelLine(row),
      open: latest,
    })
  }

  // The queued turns, as the turns read holds them, while the status read says turns are queued.
  const queued: QueuedSummaryTurn[] =
    input.status.state === 'answered' && input.status.activity.pendingTurns > 0
      ? rows.filter((t) => t.status === 'pending').map((t) => ({ id: t.id, name: rankOf(t.id) === null ? null : `Turn ${rankOf(t.id)}`, at: t.createdAt }))
      : []

  return {
    forYou: forYouOf(input),
    results: resultsOf(input, rows, rowOf, rankOf, truncated),
    cost: costOf(input, rankOf),
    queued,
    turns,
    hiddenTurns: all.length - shown.length,
    truncated,
  }
}

/** How a turn is named in a line: "turn N" by its rank, or, once the turns read is truncated, "the turn of 14:20" by its time; nothing when neither is known. */
function turnWords(rank: number | null, at: string | null, truncated: boolean): Seg[] {
  if (rank !== null) return [` in turn ${rank}`]
  return truncated && at !== null ? [' by the turn of ', { nw: hoursMinutes(at) }] : []
}

/**
 * openedBy names the turn that opened a pull request: the turn whose step
 * reported it in the log (its `artifact` event, StepNode.pullRequests), the
 * exact turn; when the log names none (the session's delivery opened it
 * after the turn ended), the latest turn the turns read lists as dispatched
 * before the session recorded it.
 */
function openedBy(pr: { repoFullName: string; number: number; url: string; createdAt: string }, turns: readonly TurnNode[], rowOf: (ref: TurnNode['turnRef']) => SessionTurn | null, rows: readonly SessionTurn[], rankOf: (id: string) => number | null, truncated: boolean): Seg[] {
  const reported = turns.find((t) => t.steps.some((s) => s.pullRequests.some((p) => p.url === pr.url || (p.repo === pr.repoFullName && p.number === pr.number))))
  if (reported !== undefined) {
    const row = rowOf(reported.turnRef)
    return turnWords(row === null ? null : rankOf(row.id), row?.createdAt ?? reported.steps[0]?.startedAt ?? null, truncated)
  }
  const at = Date.parse(pr.createdAt)
  let turn: SessionTurn | null = null
  for (const row of rows) if (row.dispatchedAt !== null && Date.parse(row.dispatchedAt) <= at) turn = row
  return turn === null ? [] : turnWords(rankOf(turn.id), turn.createdAt, truncated)
}

function resultsOf(input: SummaryInput, rows: readonly SessionTurn[], rowOf: (ref: TurnNode['turnRef']) => SessionTurn | null, rankOf: (id: string) => number | null, truncated: boolean): Seg[][] {
  if (input.result.state === 'pending') return [["Reading the session's result…"]]
  if (input.result.state === 'failed') return [["The session's result could not be read"]]
  const outcome = input.result.outcome
  const lines: Seg[][] = []
  const turns = input.historyLoaded ? input.model.turns : []
  for (const pr of outcome.pullRequests) lines.push([`PR #${pr.number} opened`, ...openedBy(pr, turns, rowOf, rows, rankOf, truncated), ' · ', { nw: pr.repoFullName }, ' · ', reviewChip(pr.review).label])
  const reviewed = outcome.reviewedPullRequest
  if (reviewed !== null) lines.push([`Reviews PR #${reviewed.number}`, ' · ', { nw: reviewed.repoFullName }, ' · ', reviewChip(reviewed.review).label])
  if (lines.length === 0) lines.push(['No pull request yet'])
  return lines
}

function costOf(input: SummaryInput, rankOf: (id: string) => number | null): Seg[] {
  if (!input.historyLoaded) return [historyNotReadLine(input.historyFailed)]
  const out: Seg[] = input.sessionUsd === null ? [{ nw: 'cost not reported yet' }] : [{ nw: formatUsd(input.sessionUsd) }, ' this session']
  if (input.unpricedSteps > 0) out.push(' and ', { nw: `${input.unpricedSteps} step${input.unpricedSteps === 1 ? '' : 's'} unpriced` })
  const status = input.status
  if (status.state === 'answered' && status.activity.inFlightTurn !== null) {
    const rank = rankOf(status.activity.inFlightTurn.turnId)
    const where = rank === null ? ' so far in this turn' : ` so far in turn ${rank}`
    out.push(' · ', ...(input.openTurnUsd === null ? [{ nw: 'not reported yet' }, where] : [{ nw: formatUsd(input.openTurnUsd) }, where]))
    return out
  }
  const lastRun = input.result.state === 'answered' ? input.result.outcome.lastRun : null
  if (lastRun !== null) {
    const rank = rankOf(lastRun.turnId)
    const where = rank === null ? ' in the last run' : ` in turn ${rank}`
    out.push(' · ', ...(lastRun.costUsd === null ? [{ nw: 'not reported' }, where] : [{ nw: formatUsd(lastRun.costUsd) }, where]))
  }
  return out
}

/**
 * stepCosts reads the stored step_finish events, every lane's (a
 * sub-task's spend is its turn's, as costRollup.ts counts it): how many
 * steps were recorded unpriced, and a turn's priced spend, the step_finish
 * events from its first event up to the next turn's.
 */
export function stepCosts(events: readonly EventEnvelope[]): { sessionUsd: number | null; unpricedSteps: number; turnUsd: (turn: TurnNode, next: TurnNode | undefined) => number | null } {
  const finishes: { id: number; usd: number | null }[] = []
  let unpricedSteps = 0
  for (const event of events) {
    const finish = asStepFinish(event)
    if (finish === null) continue
    // The one rule the header and the rail read a step's cost by (costRollup.ts).
    const pricing = classifyStepCost(finish.cost)
    if (pricing.kind === 'unpriced') unpricedSteps += 1
    finishes.push({ id: event.id, usd: pricing.kind === 'priced' ? pricing.usd : null })
  }
  const priced = finishes.filter((f) => f.usd !== null)
  return {
    sessionUsd: priced.length === 0 ? null : priced.reduce((sum, f) => sum + (f.usd ?? 0), 0),
    unpricedSteps,
    turnUsd: (turn, next) => {
      let usd: number | null = null
      for (const f of finishes) {
        if (f.id < turn.firstEventId || (next !== undefined && f.id >= next.firstEventId) || f.usd === null) continue
        usd = (usd ?? 0) + f.usd
      }
      return usd
    },
  }
}
