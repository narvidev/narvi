// timelineModel.ts -- turns an id-ordered EventEnvelope[] (always
// SessionStream.getSnapshot().events, web/src/ws/sessionStream.ts) into
// the render model Timeline.tsx draws: turns, each holding steps, each
// holding tool calls, each optionally holding sub-task lanes (§7.1) --
// decision 4 ("A timeline of typed events... the UI merely renders the
// generated contracts") and §12.2 item 1's own "sub-task fan-out, as
// collapsed labeled sub-lanes nested under the spawning tool call, never
// interleaved, with a live count while active and a distinct color/icon
// for a failed or cancelled sub-lane vs. completed."
//
// # Why "collapsed" sub-lanes carry no tool-call content of their own
//
// §12.2 item 1 says "COLLAPSED labeled sub-lanes" -- a sub-task's own
// label + live/completed/failed/cancelled state, not a full nested
// transcript. This module therefore does not track a sub-task's own
// tool_call/tool_result/token events at all: every event that carries a
// non-null subTaskId is routed away from the main lane the instant it is
// classified, and dropped once classified (never attached to the
// sub-task, never rendered) -- §7.1's own "the model is flat, a sub-task
// cannot itself spawn a further-nested sub-task" is exactly what makes
// this safe: there is no deeper structure being lost by not tracking it.
//
// # Turn/step correlation, and what this module does NOT trust
//
// A turn boundary is inferred from execution_complete (the turn's own
// terminal event, §3.3: the agent's, or the synthetic one the control
// plane writes when a turn ends without it -- asTurnEnd) -- everything
// from the end of the PREVIOUS
// execution_complete (or session start) up to and including the next one
// is one turn; a trailing turn with no execution_complete yet is the
// live, in-progress one (Timeline.tsx's own ".stream" card). A tool_call
// carries no stepId of its own (only step_start/step_finish do) -- this
// module attributes a tool_call/tool_result/token to whichever step is
// currently OPEN (the most recent step_start not yet closed by a
// matching step_finish) within the current turn, auto-opening an
// implicit step if one somehow arrives with none open (a producer that
// skips step_start is not this module's contract to enforce -- dropping
// the event would be a worse failure than showing it under a synthetic
// step).
//
// A text part is the exception, once it has a row: a `token` whose
// messageId (the part id) already has an entry in the current turn updates
// THAT entry, in whatever step it sits, rather than landing in the open
// step. A part is placed where its first frame appeared. Its later frames
// are normally right behind it, but not always: the turn still running
// when the control plane is deployed onto per-frame storage gets its
// parts' later frames back at the tail of the turn, after the steps that
// followed them (internal/app/sessionactor/tokenframe.go, "The turn
// running at deploy"). Placed by the open step, that text would show under
// the wrong step, or a synthesized one, and its own step would stay blank.
//
// A part's text is read from all its frames, not only the newest: a frame
// the sandbox-agent cut on its way to the control plane (its `cut` set,
// technical plan §6.1) can be stored before or after the whole text it was
// taken from, and gives way to it either way (tokenCut.ts's partText, the
// same rule plan.FinalText applies server-side, held to one shared vector
// file). A part whose only text is cut reads as cut, its marker in the
// text and its `cut` on the stream.
//
// # Pairing, by the ids the events share
//
// Every event the runtime adapter derives from a part of an assistant
// message carries that message's id as its messageId (technical plan
// §6.1), so ids pair them, never their order alone:
//   - a tool_result pairs with its tool_call by callId;
//   - a step_finish pairs with its step_start by stepId when they share
//     one, and otherwise -- the runtime's own shape, the two being two
//     parts with two part ids -- with the open step its messageId started;
//   - a sub-task hangs under the tool call that spawned it. A
//     sub_task_start's parentCallId names that call, and the two pair by it
//     whichever arrives first: the adapter emits the sub_task_start before
//     its tool_call when the call's first running update already names the
//     sub-task, after it otherwise, and two parallel task calls in one
//     message can both precede either sub-task. One without parentCallId --
//     an agent built before it, or the legacy subtask part -- names only its
//     message, which may hold several calls: it hangs under the latest
//     `task` call of its message, or else the next one, never under another
//     tool's call. Two parallel task calls of such an agent are the one case
//     this cannot tell apart: either lane may hang under either call.
//
// A sub-task that has found no call when its turn ends -- or, in the live
// turn, has not found one yet -- is shown as a lane of the turn itself
// (TurnNode.subTasks), never dropped. Only a sub_task_finish with no start
// at all surfaces in `orphanedSubTasks`.
import type { EventEnvelope } from '../ws/types'
import {
  asArtifact,
  asBootProgress,
  asPromptReceived,
  asReady,
  asSandboxError,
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
  readyGen,
} from './eventPayloads'
import { asSandboxStatusChange, endsBootPhase } from './sandboxSnapshot'
import { type CutFrame, type FrameCut, partText } from './tokenCut'
import type { TurnRef } from './turnRuntime'

/** The turns the Timeline mounts, the newest (Timeline.tsx's MAX_RENDERED_TURNS); the Summary shows the same ones. */
export const MAX_RENDERED_TURNS = 30

export interface SubTaskNode {
  subTaskId: string
  label: string
  subAgentType: string | null
  startedAt: string | null
  finishedAt: string | null
  status: 'running' | 'completed' | 'failed' | 'cancelled'
}

export interface ToolCallNode {
  callId: string
  messageId: string
  toolName: string
  input: unknown
  startedAt: string
  result: { output: unknown; isError: boolean; finishedAt: string } | null
  subTasks: SubTaskNode[]
}

export interface TokenStream {
  messageId: string
  /** The part's text: its newest non-empty frame that yields to no other (tokenCut.ts's partText). */
  text: string
  /** The cut of the frame text was read from, when the part reads as a frame cut on its way from the sandbox (§6.1); null when it is whole. */
  cut: FrameCut | null
  /** The part's non-empty frames in this turn, in log order -- what text and cut are read from. */
  frames: CutFrame[]
}

export interface StepCost {
  inputTokens: number
  outputTokens: number
  cachedTokens: number | null
  usd: number | null
}

/** A pull request the agent reported opening (its `artifact` event of type pr), on the step that was open when it came. */
export interface StepPullRequest {
  url: string
  /** The repository and number its metadata names; null when the metadata names none. */
  repo: string | null
  number: number | null
}

export interface StepNode {
  stepId: string
  /** The id of the event that opened this step in the log: where the Summary's line for it, and a link to it, lands in the timeline. */
  firstEventId: number
  toolCalls: ToolCallNode[]
  tokens: TokenStream[]
  cost: StepCost | null
  startedAt: string | null
  finishedAt: string | null
  live: boolean
  /** The pull requests reported while this step was open, in log order: rendered by the rail, read by the Summary's folding rule. */
  pullRequests: StepPullRequest[]
}

export interface TurnOutcome {
  outcome: 'completed' | 'failed' | 'cancelled'
  reason: string | null
}

export interface TurnNode {
  /** The id of the first event folded into this turn -- a stable React key (event ids are strictly monotonic, never reused, eventLog.ts's own top comment). */
  firstEventId: number
  steps: StepNode[]
  /** Sub-tasks that found no spawning tool call -- by the turn's end, or, in the live turn, yet: lanes of the turn itself, never dropped. */
  subTasks: SubTaskNode[]
  outcome: TurnOutcome | null
  /** True while this turn has no outcome yet AND is the last turn in the log -- the ".stream" card. */
  live: boolean
  /**
   * The key GET /api/sessions/:id/turns names this turn by (technical plan
   * §45.3), which no other turn-scoped event carries. An ended turn's comes
   * from its end alone: the turn id of the control plane's synthetic end,
   * or the promptMessageId of the agent's -- the prompt the agent ran, its
   * dispatched_message_id. Null for an agent end that carries none (an
   * agent built before it): never a key guessed from the turn's receipts
   * or its rank. The live turn's is the promptMessageId of the last prompt
   * receipt folded into it, so a resent turn joins on its last prompt, not
   * its first; null until one arrives. Null too, until its end, for a card
   * opened after the control plane ended a turn its agent had received, on
   * the same generation: that agent may still be running, its late events
   * in this card, and the receipt in it the next turn's.
   */
  turnRef: TurnRef | null
}

export interface TimelineNotice {
  id: number
  createdAt: string
  message: string
}

export interface TimelineModel {
  turns: TurnNode[]
  warnings: TimelineNotice[]
  errors: (TimelineNotice & { fatal: boolean })[]
  latestTitle: string | null
  orphanedSubTasks: SubTaskNode[]
  /**
   * The most recent named boot_progress phase, or null when none has been
   * reported since the server last reported a status that ends a boot (a
   * sandbox_status event, sandboxSnapshot.ts's endsBootPhase) -- the phase
   * the "session still booting" empty state names. Whether the session IS
   * still booting is the server's status, never this log's
   * (sessionStatus.ts's isStillBooting): the agent's `ready` is the first
   * event of a connection, ahead of the boot (technical plan §3.2), so it
   * ends nothing here.
   */
  latestBootPhase: string | null
  /**
   * True once the agent's `ready` is in the log. Read only for rollout
   * compatibility, while the control plane reports no sandbox row
   * (sessionStatus.ts's isStillBooting): the boot then ends there, as it
   * did before the server reported its status.
   */
  sawAgentReady: boolean
}

function subTaskStatusFromOutcome(outcome: 'completed' | 'failed' | 'cancelled'): SubTaskNode['status'] {
  return outcome
}

/** The runtime's sub-agent tool: the one whose call spawns a sub-task (technical plan §7.1). */
const TASK_TOOL_NAME = 'task'

/** A sub-task that has found no spawning call yet, with what it names of one. */
interface PendingSubTask {
  node: SubTaskNode
  parentMessageId: string
  parentCallId: string | null
}

export function buildTimelineModel(events: readonly EventEnvelope[]): TimelineModel {
  const turns: TurnNode[] = []
  const warnings: TimelineNotice[] = []
  const errors: (TimelineNotice & { fatal: boolean })[] = []
  const orphanedSubTasks: SubTaskNode[] = []
  let latestTitle: string | null = null
  let latestBootPhase: string | null = null
  let sawAgentReady = false

  let currentTurn: TurnNode | null = null
  // The promptMessageId of a prompt receipt that arrived while no turn was
  // open: the prompt of the turn the next turn-scoped event opens.
  let pendingPromptMessageId: string | null = null
  // The turn the control plane's own synthetic execution_complete ended,
  // while nothing since shows a later turn under way. Its agent may still
  // be running (turn_deadline does not stop it): its own end of the turn
  // ends nothing, and a sub-task it starts joins that turn. A turn event
  // opens the next turn and clears it, and so do the two events that show a
  // later prompt under way: the agent's receipt of a prompt, and the `ready`
  // of a new generation.
  let endedByControlPlane: TurnNode | null = null
  // True once the control plane ended a turn its agent had received (a
  // synthetic end not marked `"delivered": false`), until a new generation's
  // `ready`. That agent may still be running (turn_deadline does not stop it,
  // and the next turn goes to the same sandbox), so its late events open a
  // card while the next turn's receipt arrives: no receipt then names a card
  // for certain. A card takes its key from its own end alone, and a receipt
  // names none -- the line absent while the turn runs, never another turn's.
  // The gen fence drops every later event of the old agent, so a new
  // generation ends it.
  let receiptsNameNoCard = false
  // The highest generation a `ready` in the log has named so far.
  let latestReadyGen: number | null = null
  // Per-turn correlation state -- reset every time a new turn opens
  // (this module's own top comment: turn-scoped, never bled across a
  // turn boundary even if a producer somehow reused an id).
  let taskCallsByMessageId = new Map<string, ToolCallNode[]>()
  let toolCallsByCallId = new Map<string, ToolCallNode>()
  let stepsByStepId = new Map<string, StepNode>()
  let stepsByMessageId = new Map<string, StepNode[]>()
  let pendingSubTasks: PendingSubTask[] = []
  let subTasksById = new Map<string, SubTaskNode>()
  let tokensByMessageId = new Map<string, TokenStream>()
  let openStepId: string | null = null

  function resetTurnState(): void {
    taskCallsByMessageId = new Map()
    toolCallsByCallId = new Map()
    stepsByStepId = new Map()
    stepsByMessageId = new Map()
    pendingSubTasks = []
    subTasksById = new Map()
    tokensByMessageId = new Map()
    openStepId = null
  }

  function ensureTurn(firstEventId: number): TurnNode {
    if (currentTurn === null) {
      const turnRef = pendingPromptMessageId === null ? null : { messageId: pendingPromptMessageId }
      pendingPromptMessageId = null
      currentTurn = { firstEventId, steps: [], subTasks: [], outcome: null, live: true, turnRef }
      turns.push(currentTurn)
      resetTurnState()
      endedByControlPlane = null
    }
    return currentTurn
  }

  // A prompt receipt names the prompt of the open turn -- the last receipt
  // wins, so a re-send to another sandbox replaces the first send's -- or,
  // with no turn open, of the turn the next turn-scoped event opens; none
  // while an agent the control plane cut may still be running
  // (receiptsNameNoCard).
  function notePromptReceipt(promptMessageId: string): void {
    if (receiptsNameNoCard) return
    if (currentTurn !== null) currentTurn.turnRef = { messageId: promptMessageId }
    else pendingPromptMessageId = promptMessageId
  }

  // A sub-task waiting for its call ends as a lane of the turn itself: at
  // the turn's end, or, for the live turn, as the log stands.
  function settleUnattachedSubTasks(turn: TurnNode): void {
    for (const pending of pendingSubTasks) turn.subTasks.push(pending.node)
    pendingSubTasks = []
  }

  function ensureOpenStep(turn: TurnNode, event: EventEnvelope): StepNode {
    if (openStepId !== null) {
      const existing = stepsByStepId.get(openStepId)
      if (existing) return existing
    }
    // No open step (either none ever started, or the tracked one is
    // missing from the map, which cannot really happen but is guarded
    // anyway) -- synthesize one so this event is never silently dropped.
    const implicit: StepNode = {
      stepId: `implicit:${event.id}`,
      firstEventId: event.id,
      toolCalls: [],
      tokens: [],
      cost: null,
      startedAt: event.createdAt,
      finishedAt: null,
      live: true,
      pullRequests: [],
    }
    stepsByStepId.set(implicit.stepId, implicit)
    turn.steps.push(implicit)
    openStepId = implicit.stepId
    return implicit
  }

  // A sub-task with parentCallId hangs under that call; one without hangs
  // under the latest task call of its message (this file's top comment).
  // False when it has found no call yet.
  function attachSubTask(node: SubTaskNode, parentMessageId: string, parentCallId: string | null): boolean {
    if (parentCallId !== null) {
      const call = toolCallsByCallId.get(parentCallId)
      if (!call) return false
      call.subTasks.push(node)
      return true
    }
    const taskCalls = taskCallsByMessageId.get(parentMessageId)
    const latest = taskCalls?.[taskCalls.length - 1]
    if (!latest) return false
    latest.subTasks.push(node)
    return true
  }

  // The sub-tasks waiting for call: those naming its callId, and, for a
  // task call, those of its message that name no call.
  function takePendingSubTasks(call: ToolCallNode): SubTaskNode[] {
    const taken: SubTaskNode[] = []
    pendingSubTasks = pendingSubTasks.filter((pending) => {
      const mine =
        pending.parentCallId !== null
          ? pending.parentCallId === call.callId
          : call.toolName === TASK_TOOL_NAME && pending.parentMessageId === call.messageId
      if (mine) taken.push(pending.node)
      return !mine
    })
    return taken
  }

  for (const event of events) {
    // Session/connection-lifecycle events never carry a subTaskId and
    // are never turn-scoped (§6.1's own "session/connection-lifecycle
    // events ... never populate it" list) -- handled first, before any
    // ensureTurn call, so a session_title/warning/error never spuriously
    // opens an empty turn.
    const title = asSessionTitle(event)
    if (title !== null) {
      latestTitle = title.title
      continue
    }
    const warning = asWarning(event)
    if (warning !== null) {
      warnings.push({ id: event.id, createdAt: event.createdAt, message: warning.message })
      continue
    }
    const sandboxError = asSandboxError(event)
    if (sandboxError !== null) {
      errors.push({ id: event.id, createdAt: event.createdAt, message: sandboxError.message, fatal: sandboxError.fatal })
      continue
    }
    const bootProgress = asBootProgress(event)
    if (bootProgress !== null) {
      latestBootPhase = bootProgress.phase
      continue
    }
    // The agent's `ready` opens its connection, ahead of its boot: it
    // ends no phase. The server's own status report does, once the boot
    // is over -- or a new generation starts one afresh.
    const ready = asReady(event)
    if (ready !== null) {
      sawAgentReady = true
      // A new generation's sandbox, its `ready` naming a generation above
      // every earlier one's in the log: the gen fence drops every later
      // event of an earlier generation, the agent's end of a turn the
      // control plane ended included, so an end after it is a later turn's.
      // A reconnect of the same generation sends its `ready` too, and
      // changes nothing.
      const gen = readyGen(ready)
      if (gen !== null && (latestReadyGen === null || gen > latestReadyGen)) {
        latestReadyGen = gen
        endedByControlPlane = null
        receiptsNameNoCard = false
      }
      continue
    }
    // The agent's receipt of a prompt (technical plan §3.3), stored once, at
    // the first copy that reached the control plane: a prompt dispatched
    // after the turn the control plane ended, whose receipt came when it
    // reached the sandbox -- the ended turn's came long before, but for a
    // re-send the deadline overtook. The end that follows is that later
    // turn's, which may send nothing else before it: a prompt the runtime
    // refuses ends at once.
    //
    // The receipt also names the live turn's prompt (TurnNode.turnRef): the
    // open turn's, a re-send to another sandbox replacing the first send's;
    // with no turn open, the next turn's; none while an agent the control
    // plane cut may still be running (receiptsNameNoCard). The turn's end
    // replaces it.
    const receipt = asPromptReceived(event)
    if (receipt !== null) {
      endedByControlPlane = null
      notePromptReceipt(receipt.promptMessageId)
      continue
    }
    const statusChange = asSandboxStatusChange(event)
    if (statusChange !== null) {
      if (endsBootPhase(statusChange.status)) latestBootPhase = null
      continue
    }
    // Artifact events (pr/preview/upload) are the rail's own content
    // (§12.2 item 1's own "right rail... artifacts: PR / preview /
    // uploads"), never drawn in the timeline. A pull request is noted on
    // the step open when it came, for the Summary's folding rule, which
    // keeps a step that opened one (§12.2 item 1, mockups decision 69); it
    // opens no turn and no step of its own.
    const artifact = asArtifact(event)
    if (artifact !== null) {
      // currentTurn is set by ensureTurn, a closure, so read through its declared type.
      const turnNow = currentTurn as TurnNode | null
      if (artifact.artifactType === 'pr' && turnNow !== null) {
        const open = openStepId === null ? undefined : stepsByStepId.get(openStepId)
        const step = open ?? turnNow.steps[turnNow.steps.length - 1]
        if (step !== undefined) {
          const repo = artifact.metadata.repo
          const number = artifact.metadata.number
          step.pullRequests.push({ url: artifact.url, repo: typeof repo === 'string' ? repo : null, number: typeof number === 'number' ? number : null })
        }
      }
      continue
    }

    const subTaskStart = asSubTaskStart(event)
    if (subTaskStart !== null) {
      const node: SubTaskNode = {
        subTaskId: subTaskStart.subTaskId,
        label: subTaskStart.label,
        subAgentType: subTaskStart.subAgentType ?? null,
        startedAt: event.createdAt,
        finishedAt: null,
        status: 'running',
      }
      const parentCallId = subTaskStart.parentCallId ?? null
      if (endedByControlPlane !== null) {
        // The agent of a turn the control plane ended, starting a sub-task:
        // the server stores it however late (§26.4's corroboration reads it),
        // and it joins that turn -- under its call, or else as a lane of the
        // turn -- and opens none, which nothing would end.
        subTasksById.set(node.subTaskId, node)
        if (!attachSubTask(node, subTaskStart.parentMessageId, parentCallId)) endedByControlPlane.subTasks.push(node)
        continue
      }
      // Opens/reuses the current turn BEFORE touching pendingSubTasks/
      // subTasksById below -- both are turn-scoped state that resetTurnState()
      // (inside ensureTurn) would otherwise wipe out from under a sub-task
      // that arrived before its own turn had opened any OTHER event yet
      // (e.g. a sub_task_start as the very first event of a turn).
      ensureTurn(event.id)
      subTasksById.set(node.subTaskId, node)
      // Not found yet: it waits for its call (takePendingSubTasks), or ends
      // as a lane of its turn.
      if (!attachSubTask(node, subTaskStart.parentMessageId, parentCallId)) {
        pendingSubTasks.push({ node, parentMessageId: subTaskStart.parentMessageId, parentCallId })
      }
      continue
    }
    const subTaskFinish = asSubTaskFinish(event)
    if (subTaskFinish !== null) {
      // A finish closes a lane the log already opened, so it never opens a
      // turn: with no turn open it is the agent closing a sub-task of the
      // turn that just ended -- the control plane ends a turn without
      // stopping its agent, and a sub_task_finish, critical, is stored
      // however late -- and it reaches that turn's lane, still in
      // subTasksById, or else orphanedSubTasks. A turn opened at it would
      // never end.
      const existing = subTasksById.get(subTaskFinish.subTaskId)
      if (existing) {
        existing.status = subTaskStatusFromOutcome(subTaskFinish.outcome)
        existing.finishedAt = event.createdAt
      } else {
        // A finish with no matching start anywhere in this turn's own
        // history -- either genuinely out-of-order beyond this reducer's
        // single pass, or hostile/corrupt. Surfaced honestly rather than
        // dropped (this module's own top comment).
        orphanedSubTasks.push({
          subTaskId: subTaskFinish.subTaskId,
          label: '(sub-task start not seen)',
          subAgentType: null,
          startedAt: null,
          finishedAt: event.createdAt,
          status: subTaskStatusFromOutcome(subTaskFinish.outcome),
        })
      }
      continue
    }

    // Every remaining recognized type below is turn-scoped -- open (or
    // reuse) the current turn before routing further. Every one of these
    // ALSO carries an optional subTaskId (§6.1/§7.1): a non-null value
    // means this event belongs to a sub-task lane this module does not
    // render the internals of (this file's own top comment) -- skip it
    // once the turn/parsing has been acknowledged, never attach it to
    // the main lane.
    const toolCall = asToolCall(event)
    if (toolCall !== null) {
      const turn = ensureTurn(event.id)
      if (toolCall.subTaskId) continue
      const step = ensureOpenStep(turn, event)
      const node: ToolCallNode = {
        callId: toolCall.callId,
        messageId: toolCall.messageId,
        toolName: toolCall.toolName,
        input: toolCall.input,
        startedAt: event.createdAt,
        result: null,
        subTasks: [],
      }
      node.subTasks.push(...takePendingSubTasks(node))
      if (node.toolName === TASK_TOOL_NAME) {
        const taskCalls = taskCallsByMessageId.get(node.messageId) ?? []
        taskCalls.push(node)
        taskCallsByMessageId.set(node.messageId, taskCalls)
      }
      toolCallsByCallId.set(node.callId, node)
      step.toolCalls.push(node)
      continue
    }
    const toolResult = asToolResult(event)
    if (toolResult !== null) {
      ensureTurn(event.id)
      if (toolResult.subTaskId) continue
      const node = toolCallsByCallId.get(toolResult.callId)
      if (node) {
        node.result = { output: toolResult.output, isError: toolResult.isError, finishedAt: event.createdAt }
      }
      continue
    }
    const stepStart = asStepStart(event)
    if (stepStart !== null) {
      const turn = ensureTurn(event.id)
      if (stepStart.subTaskId) continue
      let step = stepsByStepId.get(stepStart.stepId)
      if (!step) {
        step = { stepId: stepStart.stepId, firstEventId: event.id, toolCalls: [], tokens: [], cost: null, startedAt: event.createdAt, finishedAt: null, live: true, pullRequests: [] }
        stepsByStepId.set(step.stepId, step)
        const ofMessage = stepsByMessageId.get(stepStart.messageId) ?? []
        ofMessage.push(step)
        stepsByMessageId.set(stepStart.messageId, ofMessage)
        turn.steps.push(step)
      }
      openStepId = step.stepId
      continue
    }
    const stepFinish = asStepFinish(event)
    if (stepFinish !== null) {
      const turn = ensureTurn(event.id)
      if (stepFinish.subTaskId) continue
      // Its own step_start by a shared stepId, or else the step its
      // message started and nothing has closed: the runtime gives the two
      // parts two ids and the message's id to both (this file's top
      // comment).
      let step = stepsByStepId.get(stepFinish.stepId) ?? stepsByMessageId.get(stepFinish.messageId)?.find((s) => s.finishedAt === null)
      if (!step) {
        // step_finish with no matching step_start -- still surfaced, not
        // dropped (this module's own top comment on honest handling of
        // out-of-order/adversarial input).
        step = { stepId: stepFinish.stepId, firstEventId: event.id, toolCalls: [], tokens: [], cost: null, startedAt: null, finishedAt: null, live: true, pullRequests: [] }
        stepsByStepId.set(step.stepId, step)
        turn.steps.push(step)
      }
      step.cost = {
        inputTokens: stepFinish.cost.tokens.input,
        outputTokens: stepFinish.cost.tokens.output,
        cachedTokens: stepFinish.cost.tokens.cached ?? null,
        usd: stepFinish.cost.usd ?? null,
      }
      step.finishedAt = event.createdAt
      step.live = false
      if (openStepId === step.stepId) openStepId = null
      continue
    }
    const token = asToken(event)
    if (token !== null) {
      const turn = ensureTurn(event.id)
      if (token.subTaskId) continue
      // Upsert-by-messageId, cumulative replace (§6.1), wherever in this
      // turn the part's first frame placed it (this file's top comment).
      // The part reads as its newest non-empty frame that yields to no
      // other: a frame cut on its way from the sandbox gives way to the
      // whole text it was taken from, whichever was stored first
      // (tokenCut.ts) -- with no cut, simply the newest non-empty frame.
      let stream = tokensByMessageId.get(token.messageId)
      if (!stream) {
        stream = { messageId: token.messageId, text: '', cut: null, frames: [] }
        ensureOpenStep(turn, event).tokens.push(stream)
        tokensByMessageId.set(stream.messageId, stream)
      }
      if (token.text !== '') stream.frames.push({ text: token.text, cut: token.cut ?? null })
      const picked = partText(stream.frames)
      stream.text = picked?.text ?? ''
      stream.cut = picked?.cut ?? null
      continue
    }
    // The agent's execution_complete, or the one the control plane writes
    // when a turn ends without one (asTurnEnd): either ends the turn.
    const turnEnd = asTurnEnd(event)
    if (turnEnd !== null) {
      // The agent's own end of a turn the control plane already ended, with
      // nothing between them that shows a later turn under way: the server
      // records nothing for it (completeProcessingTurn finds no turn
      // processing and leaves the turn as its synthetic end left it), and
      // neither does the page -- a turn opened at it would be one the server
      // never had. A later turn whose end is its only event -- its prompt
      // refused at once -- is told from it by its prompt's receipt, or by a
      // new generation. From an agent that sends no receipt, on the same
      // generation, the two are the same events, and read as this one.
      if (!turnEnd.synthetic && endedByControlPlane !== null) continue
      // The end of a turn whose prompt never reached the sandbox
      // (`"delivered": false`): its agent never ran, so the log holds no
      // event of it but this end, and none can follow. With no turn open, it
      // closes a card of its own and leaves the turn state as it was -- the
      // turn the control plane ended before it, and that turn's calls -- so
      // the agent of that earlier turn, still running, has its late end
      // read as that turn's and its late sub-task attached under its call.
      // A turn open on the page holds events the server stored in this
      // turn's window, and this end closes it.
      if (!turnEnd.delivered && currentTurn === null) {
        turns.push({
          firstEventId: event.id,
          steps: [],
          subTasks: [],
          outcome: { outcome: turnEnd.outcome, reason: turnEnd.reason },
          live: false,
          turnRef: turnEnd.turnId === null ? null : { turnId: turnEnd.turnId },
        })
        continue
      }
      const turn = ensureTurn(event.id)
      if (turnEnd.subTaskId) continue
      turn.outcome = { outcome: turnEnd.outcome, reason: turnEnd.reason }
      turn.live = false
      // An ended turn's key is its end's: the synthetic end's turn id, or the
      // prompt the agent's end closes; none when the agent's names none.
      turn.turnRef =
        turnEnd.turnId !== null ? { turnId: turnEnd.turnId } : turnEnd.promptMessageId !== null ? { messageId: turnEnd.promptMessageId } : null
      for (const step of turn.steps) step.live = false
      settleUnattachedSubTasks(turn)
      currentTurn = null // the NEXT turn-scoped event (if any) starts fresh
      endedByControlPlane = turnEnd.synthetic ? turn : null
      if (turnEnd.synthetic && turnEnd.delivered) receiptsNameNoCard = true
      continue
    }
    // Every other recognized/unrecognized type (heartbeat, git_sync,
    // boot_timing, push_complete, push_error, snapshot_ready, or a
    // genuinely unknown future type) is not part of
    // this timeline model -- session-workspace-wide status (the rail) or
    // simply out of this file's own rendering scope. Never a
    // crash either way: an unrecognized type is a documented no-op, not
    // a thrown error.
  }

  // The live turn shows what has found no call yet as lanes of its own.
  const liveTurn = turns[turns.length - 1]
  if (liveTurn?.live) settleUnattachedSubTasks(liveTurn)

  return { turns, warnings, errors, latestTitle, orphanedSubTasks, latestBootPhase, sawAgentReady }
}
