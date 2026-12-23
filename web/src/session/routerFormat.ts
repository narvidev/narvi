// routerFormat.ts -- what the Session view says of the model router's
// decision (technical plan §50.7; mockups.html decision 87): the chip that
// closes the header's line and the detail it opens, read from
// Session.routing and each turn's record (SessionTurn.router). Pure: no I/O,
// no rendering.
//
// One rule holds everywhere: a model is named as what the session runs only
// when the last turn sent is known to have run the pick. Otherwise the chip
// says which turn did not, or names no model while the turns are not read.
//
// The enums it reads are open (contracts/manifest.json): a value this bundle
// does not know is shown as it arrived, and nothing is concluded from it.
import type { ModelRouterThresholds, SessionRoutingDecision, SessionTurn } from '@narvi/contracts/rest-dtos'

export type RouterLevel = NonNullable<SessionRoutingDecision['level']>

/** The five levels, from the easiest work to the hardest. */
export const ROUTER_LEVELS: readonly RouterLevel[] = ['XS', 'S', 'M', 'L', 'XL']

/** The work each level means (technical plan §50.4), as it reads after "as". */
export const LEVEL_WORK: Readonly<Record<RouterLevel, string>> = {
  XS: 'a question, or a trivial edit in one place',
  S: 'a small, well-located change in one or two files',
  M: 'a feature or a fix over a few files, with tests',
  L: 'work across packages, a migration, security, or a cause not yet known',
  XL: 'an ambiguous goal, or a redesign that needs a plan',
}

/** The turns read (GET /api/sessions/:id/turns), as far as it got. */
export type RoutedTurns = { state: 'pending' } | { state: 'failed' } | { state: 'answered'; turns: readonly SessionTurn[]; truncated: boolean }

/** How a turn that was sent stands to its session's pick. */
interface SentTurn {
  turn: SessionTurn
  /** Its place in the session, from 1; null when the read left older turns out. */
  rank: number | null
  onPick: boolean
}

/**
 * ranPick reports whether a sent turn ran the session's pick: what its
 * record says (router.applied). A turn with no record was sent while the
 * trigger was off, so it ran the pick only if it names that very model and
 * effort itself.
 */
function ranPick(turn: SessionTurn, routing: SessionRoutingDecision): boolean {
  if (turn.router) return turn.router.applied
  return routing.pickModel !== null && turn.modelId === routing.pickModel && turn.effort === routing.pickEffort
}

/** sentTurns is the turns that were sent, oldest first: a turn still queued, or stopped before it was sent, ran nothing. */
function sentTurns(read: { turns: readonly SessionTurn[]; truncated: boolean }, routing: SessionRoutingDecision): SentTurn[] {
  return read.turns.flatMap((turn, i) => (turn.dispatchedAt === null ? [] : [{ turn, rank: read.truncated ? null : i + 1, onPick: ranPick(turn, routing) }]))
}

/**
 * shortModel is a model with its provider dropped. A gateway's model keeps
 * it: "openrouter/anthropic/claude-sonnet-5" without its first part is the
 * name of another model, the one Anthropic serves itself.
 */
export function shortModel(model: string): string {
  const id = model.slice(model.indexOf('/') + 1)
  return id.includes('/') ? model : id
}

/** The pick, its model short: "claude-sonnet-5 medium" on the chip, "claude-sonnet-5 at medium" in a sentence. */
function shortPick(routing: SessionRoutingDecision, joint: ' ' | ' at ' = ' '): string {
  const model = routing.pickModel === null ? 'the default model' : shortModel(routing.pickModel)
  return routing.pickEffort === null ? model : `${model}${joint}${routing.pickEffort}`
}

/** A model and its effort, in full: "anthropic/claude-sonnet-5 at medium". */
function fullModel(model: string | null, effort: string | null): string {
  const name = model ?? 'the runtime’s default model'
  return effort === null ? name : `${name} at ${effort}`
}

/** listed joins words as a sentence does: "1", "1 and 2", "1, 2 and 3". */
function listed(parts: readonly string[]): string {
  return parts.length < 2 ? parts.join('') : `${parts.slice(0, -1).join(', ')} and ${parts[parts.length - 1]}`
}

/** Past this many parts, turns are counted instead of listed. */
const MAX_LISTED_PARTS = 6

/** turnNames names turns by their place: "turn 1", "turns 1 and 2", "turns 1 to 12 and 14"; or counts them, when the read left older turns out or the list would be long. */
export function turnNames(ranks: readonly (number | null)[]): string {
  const count = `${ranks.length} turn${ranks.length === 1 ? '' : 's'}`
  const known = ranks.filter((r): r is number => r !== null)
  if (known.length !== ranks.length || known.length === 0) return count
  const runs: { from: number; to: number }[] = []
  for (const rank of known) {
    const last = runs[runs.length - 1]
    if (last !== undefined && rank === last.to + 1) last.to = rank
    else runs.push({ from: rank, to: rank })
  }
  const parts = runs.flatMap(({ from, to }) => (to - from >= 3 ? [`${from} to ${to}`] : Array.from({ length: to - from + 1 }, (_, i) => String(from + i))))
  if (parts.length > MAX_LISTED_PARTS) return count
  return `turn${known.length === 1 ? '' : 's'} ${listed(parts)}`
}

/** The last turn as the chip and the title name it. */
function lastTurnName(last: SentTurn): string {
  return last.rank === null ? 'the last turn' : `turn ${last.rank}`
}

/** percent is a probability as a reader reads it: "<1%" and ">99%" rather than a 0 or a 100 that is not one. */
export function percent(p: number): string {
  if (p > 0 && p < 0.005) return '<1%'
  if (p < 1 && p >= 0.995) return '>99%'
  return `${Math.round(p * 100)}%`
}

/** limitPercent is a version's threshold, which a person typed: to one decimal, never rounded away. */
function limitPercent(threshold: number): string {
  return `${Math.round(threshold * 1000) / 10}%`
}

// -- the chip ---------------------------------------------------------------

export type RouterChipView =
  | { kind: 'rating' }
  | {
      kind: 'decided'
      tone: 'ink' | 'neutral'
      /** "Routed · M": never dropped. */
      head: string
      /** The model, dropped on a phone; null when none can be named. */
      model: string | null
      /** "not turn 3": the last turn sent did not run the pick; never dropped. */
      offPick: string | null
    }

/**
 * routerChip is the chip of a session's decision, or null for none: the
 * router never considered the session, or did not route it (no level). While
 * its rating is in flight the chip says so and opens nothing.
 */
export function routerChip(routing: SessionRoutingDecision | null | undefined, turns: RoutedTurns): RouterChipView | null {
  if (!routing) return null
  if (routing.reason === null) return { kind: 'rating' }
  if (routing.level === null) return null
  if (routing.mode === 'shadow') return { kind: 'decided', tone: 'neutral', head: `Router (shadow) · ${routing.level}`, model: `would run ${shortPick(routing)}`, offPick: null }
  if (routing.mode !== 'enforcing') return { kind: 'decided', tone: 'neutral', head: `Router (${String(routing.mode)}) · ${routing.level}`, model: null, offPick: null }
  const head = `Routed · ${routing.level}`
  if (turns.state !== 'answered') return { kind: 'decided', tone: 'ink', head, model: null, offPick: null }
  const last = sentTurns(turns, routing).at(-1)
  if (last !== undefined && !last.onPick) return { kind: 'decided', tone: 'ink', head, model: null, offPick: `not ${lastTurnName(last)}` }
  return { kind: 'decided', tone: 'ink', head, model: shortPick(routing), offPick: null }
}

// -- the detail -------------------------------------------------------------

export interface RouterDetail {
  title: string
  /** Why this level and what runs, in a sentence or two. */
  why: string
  /** The chance of each level; null without a usable rating. */
  chances: { level: RouterLevel; p: number; words: string; on: boolean }[] | null
  /** The chance of harder work, against the version's limit when it was read. */
  harder: string | null
  /** What was picked and what ran, one line per model. */
  rows: { term: string; lines: string[] }[]
}

/** noRating says what happened when no usable rating decided the level. */
function noRating(routing: SessionRoutingDecision): string {
  const taken = `so this session was taken at level ${routing.level}, the level its version sets for that.`
  switch (routing.reason) {
    case 'rating_late':
      return routing.late ? `The rating came after the sandbox was ready, too late to count, ${taken}` : `No rating came in time, ${taken}`
    case 'rating_failed':
      return `The rating call failed, ${taken}`
    case 'rating_invalid':
      return `The answer was not a rating, ${taken}`
    case 'uncalibrated':
      return `This version has no factors yet, ${taken}`
    default:
      return `The router had no usable rating (${routing.reason}), ${taken}`
  }
}

/** sourceWords is where the pick came from, after the pick's own name. */
function sourceWords(source: SessionRoutingDecision['source']): string {
  switch (source) {
    case null:
      return ''
    case 'level':
      return ', the level’s model'
    case 'fallback':
      return ', the level’s fallback'
    case 'default':
      return ', the model it runs without the router'
    default:
      return ` (${String(source)})`
  }
}

/** whyOffPick says why the last turn did not run the pick, from its record. */
function whyOffPick(last: SentTurn): string {
  const name = last.rank === null ? 'The last turn' : `Turn ${last.rank}`
  const record = last.turn.router
  if (!record) return `${name} ran without the pick: the router no longer enforces.`
  switch (record.reason) {
    case 'explicit_choice':
      return `${name} named its own ${last.turn.modelId === null ? 'effort' : 'model'} and ran it; the next turn that names none returns to the pick.`
    case 'personal_credential':
      return `${name} ran without the pick: its provider now uses a person’s own key, and the router never spends on one.`
    case 'decided_in_shadow':
      return `${name} ran without the pick: the trigger changed after this session was decided.`
    default:
      return record.mode === 'enforcing' ? `${name} ran without the pick (${record.reason}).` : `${name} ran without the pick: the router no longer enforces.`
  }
}

/** ranGroups gathers turns by what they ran, in the order each was first run. */
function ranGroups(turns: readonly SentTurn[]): { ran: string; chosen: boolean; ranks: (number | null)[] }[] {
  const groups = new Map<string, { ran: string; chosen: boolean; ranks: (number | null)[] }>()
  for (const { turn, rank } of turns) {
    const ran = fullModel(turn.router?.ranModel ?? turn.modelId, turn.effort)
    const chosen = turn.router ? turn.router.reason === 'explicit_choice' : turn.modelId !== null || turn.effort !== null
    const key = `${chosen}:${ran}`
    const group = groups.get(key)
    if (group) group.ranks.push(rank)
    else groups.set(key, { ran, chosen, ranks: [rank] })
  }
  return [...groups.values()]
}

const capitalized = (s: string): string => s.charAt(0).toUpperCase() + s.slice(1)

/**
 * routerDetail is what the chip opens on a routed session. thresholds are
 * the limits of the version the session was decided under, null while they
 * are not read: the detail then leaves the limit out.
 */
export function routerDetail(routing: SessionRoutingDecision, turns: RoutedTurns, thresholds: ModelRouterThresholds | null): RouterDetail {
  const level = routing.level
  const enforcing = routing.mode === 'enforcing'
  const sent = turns.state === 'answered' ? sentTurns(turns, routing) : null
  const last = sent?.at(-1)
  const offPick = enforcing && last !== undefined && !last.onPick ? last : null
  const pick = `${fullModel(routing.pickModel, routing.pickEffort)}${sourceWords(routing.source)}`

  let title = enforcing ? `Routed at level ${level}` : `Level ${level}, ${routing.mode === 'shadow' ? 'in shadow' : String(routing.mode)}`
  if (offPick !== null) title += `, but not ${lastTurnName(offPick)}`
  else if (routing.calibrated === null) title += ', without a rating'

  // Why this level, then what that runs. "Runs its turns on" is said only
  // when no turn sent says otherwise and the turns were read.
  const work = level === null ? undefined : LEVEL_WORK[level]
  const readAs = `The router read this session’s first request as ${work ?? `level ${level}`}`
  const why: string[] = []
  if (routing.calibrated === null) why.push(noRating(routing))
  else if (!enforcing || offPick !== null || routing.source !== 'level') why.push(`${readAs}.`)
  else why.push(`${readAs}, and ${sent === null ? 'picked' : 'runs its turns on'} ${shortPick(routing, ' at ')}.`)
  if (enforcing && routing.source === 'fallback') why.push('That level’s model could not be picked, so it runs on the level’s fallback.')
  if (enforcing && routing.source === 'default') why.push('No model could be picked for that level, so it runs the model it would have run without the router.')
  if (routing.mode === 'shadow') why.push('It only records: every turn ran the model it would have run without it.')
  if (offPick !== null) {
    const on = (sent ?? []).filter((t) => t.onPick)
    if (on.length > 0) why.push(`${capitalized(turnNames(on.map((t) => t.rank)))} ran on the router’s pick.`)
    why.push(whyOffPick(offPick))
  }

  let chances: RouterDetail['chances'] = null
  let harder: string | null = null
  if (routing.calibrated !== null) {
    const p = routing.calibrated
    chances = ROUTER_LEVELS.map((l) => ({ level: l, p: p[l], words: percent(p[l]), on: l === level }))
    const at = level === null ? -1 : ROUTER_LEVELS.indexOf(level)
    if (level === 'XL') harder = 'No lower level was sure enough.'
    else if (level !== null && at >= 0) {
      const tail = ROUTER_LEVELS.slice(at + 1).reduce((sum, l) => sum + p[l], 0)
      harder = `${percent(Math.min(1, tail))} chance that it is harder than ${level}.`
      if (thresholds !== null) harder += ` This version stops at ${level} when that is ${limitPercent(thresholds[level])} or less.`
    }
  }

  return { title, why: why.join(' '), chances, harder, rows: detailRows(routing, turns, sent, pick) }
}

/** detailRows is what was picked and what ran, a turn on the pick apart from one that is not. */
function detailRows(routing: SessionRoutingDecision, read: RoutedTurns, sent: SentTurn[] | null, pick: string): RouterDetail['rows'] {
  const noTurns = read.state === 'failed' ? 'couldn’t read this session’s turns' : read.state === 'pending' ? 'reading this session’s turns' : 'no turn yet'
  if (routing.mode !== 'enforcing') {
    const ran = ranGroups(sent ?? []).map((g) => `${g.ran}, ${turnNames(g.ranks)}`)
    return [
      { term: routing.mode === 'shadow' ? 'would run' : 'picked', lines: [pick] },
      { term: 'ran', lines: ran.length === 0 ? [noTurns] : ran },
    ]
  }
  const on = (sent ?? []).filter((t) => t.onPick).map((t) => t.rank)
  const off = ranGroups((sent ?? []).filter((t) => !t.onPick))
  if (off.length === 0) {
    return [
      { term: 'ran it', lines: [on.length === 0 ? noTurns : turnNames(on)] },
      { term: 'picked', lines: [pick] },
    ]
  }
  return [
    on.length === 0 ? { term: 'picked', lines: [pick] } : { term: turnNames(on), lines: [`${fullModel(routing.pickModel, routing.pickEffort)}, the pick`] },
    ...off.map((g) => ({ term: turnNames(g.ranks), lines: [`${g.ran}, ${g.chosen ? 'chosen' : 'without the pick'}`] })),
  ]
}
