// script.ts builds the event sequences the demo's sessions replay: what a
// sandbox agent sends (typed as the contract's SandboxEvent union, so a
// contract change breaks this file's typecheck), plus the few events the
// control plane writes itself, which no contract types (a sandbox status
// change, the synthetic end of a turn the control plane stops). Each
// emission carries its offset in milliseconds from the start of the
// script: the demo backend either lays a script down as history (offsets
// from a moment in the past) or plays it live (offsets from now).
import type { Session } from '@narvi/contracts/rest-dtos'
import type { SandboxEvent, StepFinish } from '@narvi/contracts/sandbox-ws-events'

import type { ParsedArtifact } from '../session/artifactPayloads'
import type { DemoBackend } from './backend'

export type SandboxRowStatus = NonNullable<Session['sandboxStatus']>

/** The payload of the execution_complete the control plane writes when it ends a dispatched turn itself (internal/app/sessionactor/syntheticend.go). No contract types it; session/eventPayloads.ts's asTurnEnd is its reader, and the demo's tests fold every script through it. */
export interface ControlPlaneTurnEnd {
  turn_id: string
  synthetic: true
  reason: string
  dispatched: true
}

export type SessionPatch = Partial<Pick<Session, 'status' | 'failureReason' | 'title'>>

/**
 * One turn a script runs, as the control plane records it when it
 * dispatches it (technical plan §45.3): the model and effort the turn
 * asked for, and whether it plans. The runtime and its version are the
 * session's, recorded at dispatch. turnId names a turn the backend already
 * created (a turn the composer sent) or one the control plane ends itself,
 * which its synthetic end names; null lets the backend mint it.
 */
export interface DemoTurn {
  turnId: string | null
  modelId: string | null
  effort: string | null
  planMode: boolean
}

/** One change a script makes to a session, in the order the backend applies it. */
export type DemoAppend =
  | { kind: 'agent'; event: SandboxEvent }
  | { kind: 'turn_dispatched'; turn: DemoTurn; promptMessageId: string }
  | { kind: 'sandbox_status'; gen: number; status: SandboxRowStatus }
  | { kind: 'turn_end_by_control_plane'; payload: ControlPlaneTurnEnd }
  | { kind: 'session'; patch: SessionPatch }
  | { kind: 'artifact_row'; row: Omit<ParsedArtifact, 'createdAt'> }
  /** A change the turn makes outside the session's own rows (a workflow attempt's outcome, a plan version, a posted verdict), applied when the script reaches it, with that moment's time. */
  | { kind: 'effect'; run: (backend: DemoBackend, iso: string) => void }

export interface ScriptedEmission {
  /** Milliseconds from the start of the script. */
  at: number
  append: DemoAppend
}

export interface StepCostSpec {
  input: number
  output: number
  cached: number
  usd: number
}

export interface SubTaskSpec {
  label: string
  agentType: string
  outcome: 'completed' | 'failed' | 'cancelled'
}

export interface ToolSpec {
  ms: number
  isError?: boolean
  subTask?: SubTaskSpec
}

/** The fingerprint a sandbox built and booted as a deployment does reports (technical plan §5.3): the commit the image build stamped into the agent, and the digest of the image reference the gen booted, which the control plane states. The rail shows the first seven characters of each. */
const AGENT_VERSION = '3f9c2a1b7d4e6f8091a2b3c4d5e6f708192a3b4c'
const IMAGE_DIGEST = 'sha256:5e0c8d1a9b7f43e2c6d18a0f4b9e27c35d6a1f80e4b2c97d3a5f6e1b08c4d2a7'

/**
 * ScriptBuilder writes one session's script, one generation of its sandbox
 * at a time. Every method appends at the builder's current offset and
 * wait() moves it forward, so a script reads in the order it plays.
 */
export class ScriptBuilder {
  private readonly sessionId: string
  private readonly tag: string
  private gen: number
  private t = 0
  private seq = 0
  private messageId = ''
  private stepId = ''
  private promptMessageId = ''
  private readonly out: ScriptedEmission[] = []

  /** turn tells apart the ids of two scripts written for one session and generation (two follow-up turns on one warm sandbox). */
  constructor(sessionId: string, gen: number, turn: number) {
    this.sessionId = sessionId
    this.tag = `${sessionId.slice(0, 4)}t${turn}`
    this.gen = gen
  }

  /** The sandbox generation the next emission belongs to. */
  get generation(): number {
    return this.gen
  }

  build(): ScriptedEmission[] {
    return [...this.out]
  }

  wait(ms: number): this {
    this.t += ms
    return this
  }

  private push(append: DemoAppend): void {
    this.out.push({ at: this.t, append })
  }

  private nextId(prefix: string): string {
    this.seq += 1
    return `${prefix}_${this.tag}${this.gen}_${this.seq}`
  }

  private envelope(messageId = this.messageId): { messageId: string; sessionId: string; gen: number } {
    return { messageId, sessionId: this.sessionId, gen: this.gen }
  }

  private agent(event: SandboxEvent): this {
    this.push({ kind: 'agent', event })
    return this
  }

  sandbox(status: SandboxRowStatus): this {
    this.push({ kind: 'sandbox_status', gen: this.gen, status })
    return this
  }

  /** Starts the sandbox's next generation: a resume on a fresh sandbox. */
  nextGeneration(): this {
    this.gen += 1
    return this
  }

  session(patch: SessionPatch): this {
    this.push({ kind: 'session', patch })
    return this
  }

  /** The control plane's spawn, the agent's dial-in and its boot phases, as the session view's boot rail shows them (spawning, connecting, booting, ready). The `timestamp` fields are stamped when the event is stored. */
  boot(phases: readonly { phase: string; ms: number }[]): this {
    this.sandbox('spawning').wait(900)
    this.sandbox('connecting').wait(700)
    this.agent({
      type: 'ready',
      ...this.envelope(this.nextId('rdy')),
      timestamp: '',
      agentVersion: AGENT_VERSION,
      imageDigest: IMAGE_DIGEST,
      capabilities: { promptReceipt: true, reviewCheckout: true, skipRepoHooks: true, controlPlanePush: true },
    })
    this.sandbox('booting')
    for (const { phase, ms } of phases) {
      this.wait(150)
      this.agent({ type: 'boot_progress', ...this.envelope(this.nextId('boot')), phase, timestamp: '' })
      this.wait(ms)
    }
    return this.sandbox('ready').wait(300)
  }

  /**
   * The control plane dispatches turn to this generation's agent, which
   * answers with its receipt of the prompt: the turns read lists the turn
   * as dispatched from here, the live turn card takes its key from the
   * receipt, and the turn's end names the same prompt.
   */
  dispatch(turn: DemoTurn): this {
    this.promptMessageId = this.nextId('prm')
    this.push({ kind: 'turn_dispatched', turn, promptMessageId: this.promptMessageId })
    this.wait(150)
    return this.agent({ type: 'prompt_received', ...this.envelope(`prompt_received:${this.promptMessageId}`), promptMessageId: this.promptMessageId, duplicate: false })
  }

  /** Opens an assistant message: the tool calls and steps that follow carry its id. */
  message(): this {
    this.messageId = this.nextId('msg')
    return this
  }

  stepStart(): this {
    this.stepId = this.nextId('step')
    return this.agent({ type: 'step_start', ...this.envelope(), stepId: this.stepId })
  }

  stepFinish(cost: StepCostSpec): this {
    const finish: StepFinish = {
      type: 'step_finish',
      ...this.envelope(),
      stepId: this.stepId,
      cost: { tokens: { input: cost.input, output: cost.output, cached: cost.cached }, usd: cost.usd },
    }
    return this.agent(finish).wait(250)
  }

  /** Streams a text part: each frame carries the whole text so far, as the runtime's part updates do (session/tokenCut.ts reads a part from its newest whole frame). */
  say(text: string, options: { wordsPerFrame?: number; everyMs?: number } = {}): this {
    const wordsPerFrame = options.wordsPerFrame ?? 7
    const everyMs = options.everyMs ?? 420
    const partId = this.nextId('prt')
    const words = text.split(' ')
    for (let shown = wordsPerFrame; ; shown += wordsPerFrame) {
      const done = shown >= words.length
      this.agent({ type: 'token', ...this.envelope(partId), text: done ? text : words.slice(0, shown).join(' ') })
      if (done) break
      this.wait(everyMs)
    }
    return this.wait(300)
  }

  /** A tool call that never gets its result: the turn ends before it returns. */
  hangingTool(toolName: string, input: Record<string, unknown>): this {
    return this.agent({ type: 'tool_call', ...this.envelope(), callId: this.nextId('call'), toolName, input })
  }

  /** A tool call and, ms later, its result. A sub-task spec makes it the runtime's `task` call, whose sub-agent lane opens under it and closes before the result. */
  tool(toolName: string, input: Record<string, unknown>, output: string, spec: ToolSpec): this {
    const callId = this.nextId('call')
    this.agent({ type: 'tool_call', ...this.envelope(), callId, toolName, input })
    if (spec.subTask) {
      const subTaskId = this.nextId('sub')
      const subMessageId = this.nextId('msg')
      this.wait(200)
      this.agent({
        type: 'sub_task_start',
        ...this.envelope(subMessageId),
        subTaskId,
        label: spec.subTask.label,
        parentMessageId: this.messageId,
        parentCallId: callId,
        subAgentType: spec.subTask.agentType,
      })
      this.wait(spec.ms)
      this.agent({
        type: 'sub_task_finish',
        ...this.envelope(subMessageId),
        ackId: `sub_task_finish:${subMessageId}`,
        subTaskId,
        outcome: spec.subTask.outcome,
      })
      this.wait(150)
    } else {
      this.wait(spec.ms)
    }
    this.agent({ type: 'tool_result', ...this.envelope(), callId, output: { output }, isError: spec.isError ?? false })
    return this.wait(200)
  }

  title(title: string): this {
    this.agent({ type: 'session_title', ...this.envelope(this.nextId('ttl')), title })
    return this.session({ title })
  }

  warning(message: string): this {
    return this.agent({ type: 'warning', ...this.envelope(this.nextId('warn')), message })
  }

  /** A pull request the agent opened: the agent's artifact event, and the row the session rail's Artifacts panel lists (written first, so the refetch the event prompts finds it). */
  pullRequest(repo: string, number: number, branch: string, sha: string): this {
    const url = `https://github.example/${repo}/pull/${number}`
    this.push({
      kind: 'artifact_row',
      row: { id: this.nextId('art'), type: 'pr', url, status: 'ready', failureReason: null, filename: null, sizeBytes: null, contentType: null, metadata: { repo, number } },
    })
    const pushId = this.nextId('push')
    this.agent({ type: 'push_complete', ...this.envelope(pushId), ackId: `push_complete:${pushId}`, repos: [{ name: repo, branch, sha }] })
    return this.agent({ type: 'artifact', ...this.envelope(this.nextId('art')), artifactType: 'pr', url, metadata: { repo, number } })
  }

  /** The agent's own end of the turn, naming the prompt it ends (sandbox-ws 1.42.0's promptMessageId) once dispatch() sent one. */
  end(outcome: 'completed' | 'failed' | 'cancelled', reason: string | null = null): this {
    const messageId = this.messageId || this.nextId('msg')
    const prompt = this.promptMessageId === '' ? {} : { promptMessageId: this.promptMessageId }
    return this.agent({ type: 'execution_complete', ...this.envelope(messageId), ackId: `execution_complete:${messageId}`, outcome, reason, ...prompt })
  }

  /** effect runs run on the backend when the script reaches this point: what the turn changes beside the session's events. */
  effect(run: (backend: DemoBackend, iso: string) => void): this {
    this.push({ kind: 'effect', run })
    return this
  }

  /** The control plane's own end of a dispatched turn, for reason (`timeout` when the turn deadline passes). */
  endedByControlPlane(turnId: string, reason: string): this {
    this.push({ kind: 'turn_end_by_control_plane', payload: { turn_id: turnId, synthetic: true, reason, dispatched: true } })
    return this
  }
}
