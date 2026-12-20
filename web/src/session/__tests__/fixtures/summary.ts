// Fixtures for the Summary's tests: a session's event log written turn by
// turn as an agent streams it (a prompt's receipt, steps with their text,
// calls and costs, a pull request, the turn's end), the turns read that
// names those turns, and a Summary input with the fields a test does not
// name at a plain default.
import type { ListDecisionInboxResponse, ListSessionTurnsResponse, SessionTurn } from '@narvi/contracts/rest-dtos'

import type { EventEnvelope } from '../../../ws/types'
import type { Reader } from '../../sessionRights'
import { headerChip } from '../../sessionStatus'
import { derivePanel } from '../../statePanelModel'
import { buildSummary, replyFromLog, stepCosts, type SummaryInput, type SummaryModel } from '../../summaryModel'
import { buildTimelineModel } from '../../timelineModel'
import { activity, outcome, panelInput } from './statePanel'

export interface StepSpec {
  /** The step's text, as one part; none when omitted. */
  text?: string
  /** Its calls: each with an input and an output a test can look for. */
  calls?: number
  /** Its last call's result is an error. */
  fail?: boolean
  /** A pull request reported while it is open. */
  pr?: number
  /** Its priced cost; null for a step recorded unpriced. */
  usd?: number | null
  /** Its last call gets no result: the turn ends before it returns. */
  noResult?: boolean
}

export interface LoggedTurn {
  id: string
  prompt: string
}

/** SessionLog writes a session's events in the order an agent streams them, one second apart. */
export class SessionLog {
  readonly events: EventEnvelope[] = []
  readonly turns: LoggedTurn[] = []
  private id = 1
  private at = Date.parse('2026-12-18T14:00:00Z')
  private seq = 0

  private push(type: string, payload: Record<string, unknown>): void {
    this.at += 1000
    this.events.push({ id: this.id++, type, payload, createdAt: new Date(this.at).toISOString() })
  }

  private next(prefix: string): string {
    this.seq += 1
    return `${prefix}${this.seq}`
  }

  /** turn writes one turn: its receipt, its steps, and its end unless `open` (the live turn). */
  turn(steps: StepSpec[], options: { open?: boolean; outcome?: 'completed' | 'failed' | 'cancelled'; reason?: string | null } = {}): LoggedTurn {
    const prompt = this.next('prm')
    const logged = { id: `t${this.turns.length + 1}`, prompt }
    this.turns.push(logged)
    this.push('prompt_received', { messageId: `prompt_received:${prompt}`, promptMessageId: prompt, duplicate: false })
    for (const spec of steps) {
      const messageId = this.next('msg')
      const stepId = this.next('step')
      this.push('step_start', { messageId, stepId })
      if (spec.text !== undefined) this.push('token', { messageId: this.next('prt'), text: spec.text })
      for (let c = 0; c < (spec.calls ?? 0); c += 1) {
        const callId = this.next('call')
        this.push('tool_call', { messageId, callId, toolName: 'bash', input: { command: `SECRET-INPUT-${callId}` } })
        if (spec.noResult === true && c === (spec.calls ?? 0) - 1) continue
        this.push('tool_result', { messageId, callId, output: { output: `SECRET-OUTPUT-${callId}` }, isError: spec.fail === true && c === (spec.calls ?? 0) - 1 })
      }
      if (spec.pr !== undefined) this.push('artifact', { messageId: this.next('art'), artifactType: 'pr', url: `https://github.example/acme/narvi/pull/${spec.pr}`, metadata: { repo: 'acme/narvi', number: spec.pr } })
      this.push('step_finish', { messageId, stepId, cost: { tokens: { input: 100, output: 20 }, usd: spec.usd === undefined ? 0.01 : spec.usd } })
    }
    if (!options.open) this.push('execution_complete', { messageId: this.next('end'), ackId: 'x', outcome: options.outcome ?? 'completed', reason: options.reason ?? null, promptMessageId: prompt })
    return logged
  }

  /** event appends one event as the agent streams it: for a test that needs a shape the turn writer does not write. */
  event(type: string, payload: Record<string, unknown>): void {
    this.push(type, payload)
  }

  /** read is the turns read of this log's turns, oldest first, dispatched as they were written. */
  read(options: { truncated?: boolean; open?: string | null } = {}): ListSessionTurnsResponse {
    const rows: SessionTurn[] = this.turns.map((t, i) => ({
      id: t.id,
      status: t.id === options.open ? 'processing' : 'completed',
      createdAt: new Date(Date.parse('2026-12-18T14:00:00Z') + i * 60_000).toISOString(),
      dispatchedAt: new Date(Date.parse('2026-12-18T14:00:00Z') + i * 60_000 + 500).toISOString(),
      dispatchedMessageId: t.prompt,
      modelId: 'anthropic/claude-sonnet-5',
      effort: 'medium',
      planMode: false,
      runtimeName: 'pi',
      runtimeVersion: '1.8.0',
    }))
    return { turns: rows, truncated: options.truncated ?? false }
  }
}

/** An inbox that lists, to its reader, the pull requests named. */
export function inboxListing(...prs: { repo: string; number: number }[]): ListDecisionInboxResponse {
  return {
    items: prs.map((pr) => ({ kind: 'needs_review', repoFullName: pr.repo, prNumber: pr.number }) as ListDecisionInboxResponse['items'][number]),
    autonomyFreeze: { frozen: false, frozenAt: null, frozenByUserId: null, frozenByDisplayName: null, reason: null } as unknown as ListDecisionInboxResponse['autonomyFreeze'],
    autonomyFreezeUnread: false,
    heldWorkflowAdvances: [],
    heldWorkflowAdvancesTotal: 0,
    scmAsOf: '2026-12-18T14:30:00Z',
    scmFetchFailed: false,
    requiredChecksNotRead: false,
    decisionLatencyMedianSeconds: null,
    decisionLatencySampleSize: 0,
    decisionLatencyComputed: false,
  } as ListDecisionInboxResponse
}

/** summaryOf builds the Summary of `log` as the view does, for a session that finished its last run unless `input` says otherwise. */
export function summaryOf(log: SessionLog, input: Partial<SummaryInput> & { reader?: Reader | null } = {}): SummaryModel {
  const status = input.status ?? { state: 'answered' as const, activity: activity({ activity: 'finished', lastRun: { turnId: log.turns[log.turns.length - 1]?.id ?? 't1', outcome: 'completed', failureReason: null, finishedAt: '2026-12-18T14:30:00Z' } }) }
  const result = input.result ?? { state: 'answered' as const, outcome: outcome() }
  const statusForPanel = status.state === 'answered' ? { state: 'answered' as const, activity: activity(status.activity as never) } : status.state === 'failed' ? { state: 'failed' as const, failedAt: 0 } : status
  const panelIn = panelInput(statusForPanel, { reader: input.reader, result })
  const costs = stepCosts(log.events)
  const model = input.model ?? buildTimelineModel(log.events)
  return buildSummary({
    historyLoaded: input.historyLoaded ?? true,
    historyFailed: input.historyFailed ?? false,
    model,
    turnsRead: 'turnsRead' in input ? input.turnsRead : log.read(),
    status,
    result,
    reader: panelIn.reader,
    readerRead: input.readerRead ?? 'answered',
    panel: input.panel ?? derivePanel(panelIn),
    rights: input.rights ?? panelIn.rights,
    inbox: input.inbox,
    headerChip: input.headerChip ?? headerChip(statusForPanel),
    sessionUsd: input.sessionUsd === undefined ? costs.sessionUsd : input.sessionUsd,
    unpricedSteps: input.unpricedSteps ?? costs.unpricedSteps,
    openTurnUsd: input.openTurnUsd ?? null,
    turnUsd: input.turnUsd ?? costs.turnUsd,
    replyOf: input.replyOf ?? ((turn, next) => replyFromLog(log.events, turn, next)),
  })
}
