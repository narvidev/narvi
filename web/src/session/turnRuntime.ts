// turnRuntime.ts -- the timeline's one quiet line per turn (technical plan
// §45.3, docs/DECISIONS.md): the runtime a turn was dispatched to and
// its version, its model and its effort, read from GET
// /api/sessions/:id/turns and joined to the turn cards timelineModel.ts
// folds from events, which name no turn of their own.
import type { SessionTurn } from '@narvi/contracts/rest-dtos'

/**
 * What a turn card knows of the turn it shows: the messageId of the prompt
 * it was sent with (turns.dispatched_message_id, SessionTurn.dispatchedMessageId),
 * or the turn's own id (SessionTurn.id), which the control plane's synthetic
 * end names as its turn_id.
 */
export type TurnRef = { messageId: string } | { turnId: string }

/** The separator between the parts of a turn's line. */
const SEP = ' · '

/**
 * turnRuntimeLine is the line a turn shows: "pi 1.8.0 · P/m · high" -- its
 * runtime and version, its model, its effort, each part omitted when it is
 * null. A turn dispatched with no runtime recorded (before the runtime was
 * written at dispatch) reads "runtime not recorded" in the runtime's place,
 * never a runtime guessed for it. A turn never dispatched shows no line:
 * its failure card already names why it never ran.
 */
export function turnRuntimeLine(turn: SessionTurn): string | null {
  if (turn.dispatchedAt === null) return null
  const runtime = turn.runtimeName === null ? 'runtime not recorded' : turn.runtimeVersion === null ? turn.runtimeName : `${turn.runtimeName} ${turn.runtimeVersion}`
  return [runtime, turn.modelId, turn.effort].filter((part): part is string => part !== null && part !== '').join(SEP)
}

/**
 * indexSessionTurns indexes the read's turns by the two keys a turn card can
 * carry, and returns the turn a card's ref names, or null when the card has
 * no ref or the read holds no turn it names (a turn older than the read's
 * bound, or a read not answered yet).
 */
export function indexSessionTurns(turns: readonly SessionTurn[]): (ref: TurnRef | null) => SessionTurn | null {
  const byMessageId = new Map<string, SessionTurn>()
  const byId = new Map<string, SessionTurn>()
  for (const turn of turns) {
    byId.set(turn.id, turn)
    if (turn.dispatchedMessageId !== null) byMessageId.set(turn.dispatchedMessageId, turn)
  }
  return (ref) => {
    if (ref === null) return null
    return ('turnId' in ref ? byId.get(ref.turnId) : byMessageId.get(ref.messageId)) ?? null
  }
}

/** turnRefKey is a ref as one string. */
function turnRefKey(ref: TurnRef | null): string {
  if (ref === null) return ''
  return 'turnId' in ref ? `t:${ref.turnId}` : `m:${ref.messageId}`
}

/**
 * turnsRefreshKey changes when the timeline must read the turns again: when
 * a turn card gains the key it joins on or changes it (its receipt arrives,
 * a re-send replaces it, a synthetic end names the turn), when a card
 * appears, and when the live turn ends -- each a moment a turn the last
 * read did not hold, or held still running, can have been dispatched. An
 * event that changes none of these (a tool call, a token) leaves it as it
 * was, so the read is not repeated for it.
 */
export function turnsRefreshKey(turns: readonly { turnRef: TurnRef | null; live: boolean }[]): string {
  return turns.map((turn) => `${turnRefKey(turn.turnRef)}${turn.live ? '~' : ''}`).join('|')
}
