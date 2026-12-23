// modelRouterFormat.ts -- what Settings → Models → Model router says and
// sends (technical plan §50.7; mockups.html decisions 84 to 86): the
// trigger's rows and what each change does, a version as a draft and back,
// where a refused field's words go, and the readout in sentences. Pure: no
// I/O, no rendering.
//
// The enums it reads are open (contracts/manifest.json): a value this bundle
// does not know is shown as it arrived, and nothing is concluded from it.
import type {
  CreateModelRouterVersionRequest,
  ModelRouter,
  ModelRouterCalibration,
  ModelRouterChoice,
  ModelRouterChoices,
  ModelRouterLevelPick,
  ModelRouterParameters,
  ModelRouterReadout,
  ModelRouterReadoutPickCount,
  ModelRouterReadoutReplay,
  ModelRouterVersion,
} from '@narvi/contracts/rest-dtos'

import { ROUTER_LEVELS, shortModel, type RouterLevel } from './routerFormat'

export type RouterMode = ModelRouter['mode']

// -- the trigger ------------------------------------------------------------

/** The trigger's three states, in the order the server lists them. */
export const TRIGGER_MODES: readonly { mode: RouterMode; label: string; does: string; action: string }[] = [
  { mode: 'off', label: 'Off', does: 'Does nothing: rates nothing, records nothing, calls nothing.', action: 'Turn off' },
  { mode: 'shadow', label: 'Shadow', does: 'Rates each session and records its pick. Every turn runs on the model it would have run without the router.', action: 'Set to shadow' },
  { mode: 'enforcing', label: 'Enforcing', does: 'Rates each session, and one that names no model runs on its pick.', action: 'Turn on enforcing' },
]

/** changeEffect is what setting the trigger from one state to another does, and when. */
export function changeEffect(from: RouterMode, to: RouterMode): string {
  if (to === 'enforcing') return 'From the next session on, a pi session that names no model runs on the model and effort the router picks for it; a session already started keeps the model it has.'
  const back = from === 'enforcing' ? 'At its next turn, every session goes back to the model it would run without the router.' : null
  const stops = to === 'off' ? 'The router stops rating sessions and recording its picks; what it recorded stays readable.' : 'From the next session on, the router rates each pi session that names no model, one call each on the deployment’s key, and records what it would have run.'
  if (back === null) return stops
  return to === 'off' ? `${back} ${stops}` : back
}

/** activeVersion is the version sessions are decided under, or null. */
export function activeVersion(router: ModelRouter): ModelRouterVersion | null {
  return router.versions.find((v) => v.id === router.activeVersionId) ?? null
}

/** modelAt is a model and an effort in one line: "claude-sonnet-5 · medium". */
export function modelAt(model: string | null, effort: string | null): string {
  const name = model === null ? 'the runtime’s default model' : shortModel(model)
  return effort === null ? name : `${name} · ${effort}`
}

/** levelRuns is what each level runs, neighbours on one model gathered: "XS, S" runs "claude-haiku-4-5 at low, high". */
export function levelRuns(parameters: ModelRouterParameters): { levels: string; runs: string }[] {
  const out: { levels: RouterLevel[]; model: string | null; efforts: string[] }[] = []
  for (const level of ROUTER_LEVELS) {
    const pick = parameters.levels[level]
    const last = out[out.length - 1]
    if (last !== undefined && last.model === (pick?.model ?? null)) {
      last.levels.push(level)
      if (pick) last.efforts.push(pick.effort)
    } else out.push({ levels: [level], model: pick?.model ?? null, efforts: pick ? [pick.effort] : [] })
  }
  return out.map((g) => ({ levels: g.levels.join(', '), runs: g.model === null ? 'no model: runs as without the router' : `${shortModel(g.model)} at ${g.efforts.join(', ')}` }))
}

/** times is a calibration factor: "× 1.43". */
export function times(factor: number): string {
  return `× ${factor.toFixed(2)}`
}

/** limitText is a threshold as a percentage, to one decimal. */
export function limitText(threshold: number): string {
  return `${Math.round(threshold * 1000) / 10}%`
}

// -- a version as a draft ---------------------------------------------------

export type LimitLevel = Exclude<RouterLevel, 'XL'>
export const LIMIT_LEVELS: readonly LimitLevel[] = ['XS', 'S', 'M', 'L']
export const isLimitLevel = (level: RouterLevel): level is LimitLevel => level !== 'XL'

/** One level as typed; an empty model leaves the level unmapped, an empty fallback names none. */
export interface LevelDraft {
  model: string
  effort: string
  effortMin: string
  effortMax: string
  fallback: string
}

/** A version as typed: its numbers are text until it is sent. */
export interface VersionDraft {
  levels: Record<RouterLevel, LevelDraft>
  limits: Record<LimitLevel, string>
  /** Whether the version has calibration factors. */
  calibrated: boolean
  factors: Record<RouterLevel, string>
  noRatingLevel: RouterLevel
  raterModel: string
  instruction: string
  maxInputChars: string
  note: string
}

const NO_LEVEL: LevelDraft = { model: '', effort: '', effortMin: '', effortMax: '', fallback: '' }

function levelDraft(pick: ModelRouterLevelPick | undefined): LevelDraft {
  return pick === undefined ? { ...NO_LEVEL } : { model: pick.model, effort: pick.effort, effortMin: pick.effortMin, effortMax: pick.effortMax, fallback: pick.fallback ?? '' }
}

/** draftFrom starts a version from another: every field but the note. */
export function draftFrom(p: ModelRouterParameters): VersionDraft {
  const factor = (l: RouterLevel) => (p.calibration === null ? '' : String(p.calibration[l]))
  return {
    levels: { XS: levelDraft(p.levels.XS), S: levelDraft(p.levels.S), M: levelDraft(p.levels.M), L: levelDraft(p.levels.L), XL: levelDraft(p.levels.XL) },
    limits: { XS: String(p.thresholds.XS), S: String(p.thresholds.S), M: String(p.thresholds.M), L: String(p.thresholds.L) },
    calibrated: p.calibration !== null,
    factors: { XS: factor('XS'), S: factor('S'), M: factor('M'), L: factor('L'), XL: factor('XL') },
    noRatingLevel: p.noRatingLevel,
    raterModel: p.rater.model,
    instruction: p.rater.instruction,
    maxInputChars: String(p.rater.maxInputChars),
    note: '',
  }
}

/** firstDraft is where the first version starts: nothing is chosen but level L without a usable rating, and the instruction the server offers. */
export function firstDraft(choices: ModelRouterChoices | undefined): VersionDraft {
  return {
    levels: { XS: { ...NO_LEVEL }, S: { ...NO_LEVEL }, M: { ...NO_LEVEL }, L: { ...NO_LEVEL }, XL: { ...NO_LEVEL } },
    limits: { XS: '', S: '', M: '', L: '' },
    calibrated: false,
    factors: { XS: '', S: '', M: '', L: '', XL: '' },
    noRatingLevel: 'L',
    raterModel: '',
    instruction: choices?.defaultInstruction ?? '',
    maxInputChars: '',
    note: '',
  }
}

/** withModel sets a level's model. The efforts it serves keep what they can: an effort it does not serve becomes its default, so the range stays around the effort. */
export function withModel(level: LevelDraft, model: string, choice: ModelRouterChoice | undefined): LevelDraft {
  if (choice === undefined || choice.efforts.length === 0) return { ...level, model }
  const start = choice.efforts.includes(level.effort) ? level.effort : (choice.defaultEffort ?? choice.efforts[0] ?? '')
  const at = choice.efforts.indexOf(start)
  const min = choice.efforts.indexOf(level.effortMin)
  const max = choice.efforts.indexOf(level.effortMax)
  return { ...level, model, effort: start, effortMin: min >= 0 && min <= at ? level.effortMin : start, effortMax: max >= at ? level.effortMax : start }
}

/** withFactors turns the factors on or off; turned on with none typed, each starts at 1, which changes nothing. */
export function withFactors(draft: VersionDraft, calibrated: boolean): VersionDraft {
  if (!calibrated) return { ...draft, calibrated }
  const at = (l: RouterLevel) => (draft.factors[l].trim() === '' ? '1' : draft.factors[l])
  return { ...draft, calibrated, factors: { XS: at('XS'), S: at('S'), M: at('M'), L: at('L'), XL: at('XL') } }
}

/** A field a version cannot be sent with, or that the server refused, named as the request names it. */
export interface FieldProblem {
  field: string
  problem: string
}

/**
 * draftRequest is the request a draft is sent as, or the fields that are not
 * a number and so cannot be sent as one. It judges nothing else: what the
 * catalogue, the bounds and the order of the efforts allow is the server's
 * to say, and its words are shown.
 */
export function draftRequest(draft: VersionDraft): { request: CreateModelRouterVersionRequest } | { problems: FieldProblem[] } {
  const problems: FieldProblem[] = []
  const number = (field: string, text: string, whole = false): number => {
    const value = Number(text)
    if (text.trim() === '') problems.push({ field, problem: 'is required' })
    else if (!Number.isFinite(value)) problems.push({ field, problem: 'must be a number' })
    else if (whole && !Number.isInteger(value)) problems.push({ field, problem: 'must be a whole number' })
    return value
  }
  const limit = (l: LimitLevel) => number(`parameters.thresholds.${l}`, draft.limits[l])
  const factor = (l: RouterLevel) => number(`parameters.calibration.${l}`, draft.factors[l])
  const thresholds = { XS: limit('XS'), S: limit('S'), M: limit('M'), L: limit('L') }
  const calibration = draft.calibrated ? { XS: factor('XS'), S: factor('S'), M: factor('M'), L: factor('L'), XL: factor('XL') } : null
  const maxInputChars = number('parameters.rater.maxInputChars', draft.maxInputChars, true)
  if (problems.length > 0) return { problems }
  const levels: ModelRouterParameters['levels'] = {}
  for (const l of ROUTER_LEVELS) {
    const d = draft.levels[l]
    if (d.model.trim() !== '') levels[l] = { model: d.model.trim(), effort: d.effort, effortMin: d.effortMin, effortMax: d.effortMax, fallback: d.fallback.trim() === '' ? null : d.fallback.trim() }
  }
  return {
    request: {
      parameters: { rater: { model: draft.raterModel.trim(), instruction: draft.instruction, maxInputChars }, calibration, thresholds, noRatingLevel: draft.noRatingLevel, levels },
      note: draft.note.trim() === '' ? null : draft.note.trim(),
    },
  }
}

/** refusedField reads the field a 422 names ("parameters.levels.M.effortMax: must not be ..."), or null when it names none. */
export function refusedField(message: string): FieldProblem | null {
  const m = /^(note|parameters(?:\.[A-Za-z]+)+): ([\s\S]+)$/.exec(message)
  return m === null ? null : { field: m[1] as string, problem: m[2] as string }
}

/** Where a field's problem is shown: on its level's row, or under its own field; null for one the form does not draw, whose words then stand alone. */
export type FieldPlace = { level: RouterLevel; column: string } | { field: 'raterModel' | 'instruction' | 'maxInputChars' | 'noRatingLevel' | 'note' } | null

const OWN_FIELDS: Readonly<Record<string, Extract<FieldPlace, { field: string }>['field']>> = {
  'parameters.rater.model': 'raterModel',
  'parameters.rater.instruction': 'instruction',
  'parameters.rater.maxInputChars': 'maxInputChars',
  'parameters.noRatingLevel': 'noRatingLevel',
  note: 'note',
}
const LEVEL_FIELDS: readonly string[] = ['model', 'effort', 'effortMin', 'effortMax', 'fallback']

export function fieldPlace(field: string): FieldPlace {
  const own = OWN_FIELDS[field]
  if (own !== undefined) return { field: own }
  const [, group, level, column, ...rest] = field.split('.')
  const known = ROUTER_LEVELS.find((l) => l === level)
  if (known === undefined || rest.length > 0) return null
  if (group === 'levels' && column !== undefined && LEVEL_FIELDS.includes(column)) return { level: known, column }
  if (group === 'thresholds' && column === undefined && isLimitLevel(known)) return { level: known, column: 'limit' }
  if (group === 'calibration' && column === undefined) return { level: known, column: 'factor' }
  return null
}

/** effortsOffered is what an effort select lists: what the model serves, and the value held when the model is not one the choices name. */
export function effortsOffered(choice: ModelRouterChoice | undefined, held: string): string[] {
  const efforts = choice?.efforts ?? []
  return efforts.includes(held) || held === '' ? efforts : [...efforts, held]
}

/** raterChoices is the models offered for the rater: the ones on a provider the control plane's model port runs. */
export function raterChoices(choices: ModelRouterChoices): ModelRouterChoice[] {
  return choices.models.filter((m) => choices.raterProviders.some((p) => m.model.startsWith(`${p}/`)))
}

// -- the readout ------------------------------------------------------------

type Reason = ModelRouterReadout['sessions']['byReason'][number]['reason']

const ROUTED: Readonly<Partial<Record<Reason, string>>> = {
  rated: 'rated in time',
  rating_late: 'the rating came too late',
  rating_failed: 'the rating call failed',
  rating_invalid: 'the answer was not a rating',
  uncalibrated: 'the version has no factors',
}
const NOT_ROUTED: Readonly<Partial<Record<Reason, string>>> = {
  review: 'a code review',
  child_session: 'started by another session',
  explicit_choice: 'a model or an effort was chosen',
  runtime_not_routed: 'on another runtime than pi',
  no_parameters: 'no version was active',
  personal_credential: 'on a person’s own key',
}

export interface ReasonGroup {
  total: number
  rows: { label: string; count: number }[]
}

/** reasonGroups splits the sessions by whether they were routed; a reason this bundle does not know is in neither, under its own name. */
export function reasonGroups(byReason: ModelRouterReadout['sessions']['byReason']): { routed: ReasonGroup; notRouted: ReasonGroup; unknown: ReasonGroup } {
  const group = (label: (r: Reason) => string | undefined): ReasonGroup => {
    const rows = byReason.flatMap(({ reason, count }) => {
      const words = label(reason)
      return words === undefined ? [] : [{ label: words, count }]
    })
    return { total: rows.reduce((n, r) => n + r.count, 0), rows }
  }
  return { routed: group((r) => ROUTED[r]), notRouted: group((r) => NOT_ROUTED[r]), unknown: group((r) => (ROUTED[r] === undefined && NOT_ROUTED[r] === undefined ? String(r) : undefined)) }
}

/** unrated is how many sessions were routed without a usable rating. */
export function unrated(readout: ModelRouterReadout): number {
  return reasonGroups(readout.sessions.byReason).routed.total - ROUTER_LEVELS.reduce((n, l) => n + readout.ratedByLevel[l], 0)
}

/** labelTally counts the labelled sessions: the level right, harder than the label (too hard), or easier (too easy). */
export function labelTally(cells: ModelRouterReadout['labels']['byLevel']): { right: number; tooHard: number; tooEasy: number } {
  const tally = { right: 0, tooHard: 0, tooEasy: 0 }
  for (const { level, label, count } of cells) {
    const by = ROUTER_LEVELS.indexOf(level) - ROUTER_LEVELS.indexOf(label)
    if (by === 0) tally.right += count
    else if (by > 0) tally.tooHard += count
    else tally.tooEasy += count
  }
  return tally
}

/** grouped is a count with its thousands separated. */
export function grouped(n: number): string {
  return n.toLocaleString('en-US')
}

function counted(n: number, one: string, many = `${one}s`): string {
  return `${grouped(n)} ${n === 1 ? one : many}`
}

/** What the readout needs of the router beside it: the trigger, since when, and whether the version read is the active one. */
export interface ReadoutSetting {
  mode: RouterMode
  /** When the trigger was set to mode; null when it never changed. */
  changedAt: string | null
  versionActive: boolean
}

/** steady reports whether the trigger read the same over all the readout counts: only then can a sentence say what every turn did. */
function steady(readout: ModelRouterReadout, setting: ReadoutSetting): boolean {
  return setting.changedAt === null || Date.parse(setting.changedAt) <= Date.parse(readout.since)
}

/**
 * readoutSentences is what the numbers mean: the lead, then which way the
 * router was wrong and what the trigger changed. What the turns did is said
 * of the trigger only when it read the same over the whole window; otherwise
 * the counts are said, and that the trigger changed.
 */
export function readoutSentences(readout: ModelRouterReadout, setting: ReadoutSetting): { lead: string; more: string } {
  if (readout.sessions.total === 0) {
    const next = !setting.versionActive
      ? 'It is not the active version: activate it to have sessions decided under it.'
      : setting.mode === 'off'
        ? 'The trigger is off: no session is decided.'
        : 'The next pi session that names no model will be the first.'
    return { lead: 'No session has been decided under this version yet.', more: next }
  }
  const { withPick, ranPick } = readout.turns
  const another = withPick - ranPick
  const whole = steady(readout, setting)
  const { right, tooHard, tooEasy } = labelTally(readout.labels.byLevel)
  const labels = readout.labels.count

  let turns: string
  if (withPick === 0) turns = 'No turn has a pick to compare with what it ran yet'
  else if (setting.mode === 'enforcing') turns = `${grouped(ranPick)} of ${counted(withPick, 'turn')} ran on the model the router picked`
  else if (whole) turns = `Had it been deciding, the router would have run ${grouped(another)} of ${counted(withPick, 'turn')} on another model`
  else turns = `${grouped(another)} of ${counted(withPick, 'turn')} ran another model than the router’s pick`
  const checked = labels === 0 ? '. Nobody has checked a level yet, so whether it is right is not known.' : `, and it found the right level for ${grouped(right)} of the ${counted(labels, 'session')} an administrator labelled.`

  const more: string[] = []
  const hard = `too hard ${counted(tooHard, 'time')}, so a stronger model than needed`
  const easy = `too easy ${counted(tooEasy, 'time')}, so a model that may fall short`
  if (tooHard > 0 && tooEasy > 0) more.push(`When it was wrong, it rated the work ${hard}, and ${easy}.`)
  else if (tooHard > 0 || tooEasy > 0) more.push(`When it was wrong, it rated the work ${tooHard > 0 ? hard : easy}.`)
  else if (labels > 0) more.push('It was wrong on none of them.')
  else more.push('Label a session from its chip, in the Session view. About 80 labels is a useful start.')
  if (setting.mode === 'enforcing') {
    if (another > 0) more.push(`The other ${grouped(another)} ran what they would have run without it: their session was decided while the trigger was at shadow, or a person’s own key was added since.`)
  } else if (!whole) more.push(`The trigger changed to ${setting.mode} within this time, so some of these turns may have run on its pick.`)
  else if (setting.mode === 'shadow') more.push('The trigger is at shadow: none of this changed what ran.')
  else if (setting.mode === 'off') more.push('The trigger is off: nothing more is rated.')
  return { lead: `${turns}${checked}`, more: more.join(' ') }
}

/** sourceNote is where a pick came from, under its name. */
export function sourceNote(source: ModelRouterReadoutPickCount['source']): string {
  switch (source) {
    case 'level':
      return 'the level’s model'
    case 'fallback':
      return 'the level’s fallback: its model could not be picked'
    case 'default':
      return 'the model it runs without the router: none could be picked'
    default:
      return String(source)
  }
}

/** raterSays reads a suggested factor: under 1, the rater says the level more often than the labels do. */
export function raterSays(factor: number, labels: number): string {
  if (labels === 0) return 'not known: no label'
  const off = Math.abs(factor - 1)
  if (off < 0.05) return 'about right'
  return `${off < 0.15 ? 'a little ' : ''}too ${factor < 1 ? 'often' : 'rarely'}`
}

/** seconds is a latency: "0.64 s". */
function seconds(ms: number): string {
  return `${(ms / 1000).toFixed(2)} s`
}

/** ratingTime is how long the rating calls took, or null when none ended. */
export function ratingTime(ratings: ModelRouterReadout['ratings']): string | null {
  if (ratings.latencyMedianMs === null) return null
  return `${seconds(ratings.latencyMedianMs)} for half${ratings.latencyP95Ms === null ? '' : `, under ${seconds(ratings.latencyP95Ms)} for 95%`}`
}

/** withSuggestedFactors is the version read, its factors replaced by the ones its labels suggest. */
export function withSuggestedFactors(p: ModelRouterParameters, factors: ModelRouterCalibration, labels: number): CreateModelRouterVersionRequest {
  return { parameters: { ...p, calibration: factors }, note: `factors from ${counted(labels, 'label')}` }
}

// -- two versions -----------------------------------------------------------

/** decidedByLevel is the levels the version's sessions were decided at, the ones without a usable rating at the level its version sets: what a replay's levels count too. */
export function decidedByLevel(readout: ModelRouterReadout, noRatingLevel: RouterLevel): Record<RouterLevel, number> {
  const out = { XS: 0, S: 0, M: 0, L: 0, XL: 0 }
  for (const l of ROUTER_LEVELS) out[l] = readout.ratedByLevel[l] + (l === noRatingLevel ? unrated(readout) : 0)
  return out
}

/** replaySentences is what the second version would have changed. */
export function replaySentences(replay: ModelRouterReadoutReplay, decided: Record<RouterLevel, number>): { lead: string; more: string } {
  const lead = `On the same ${counted(replay.sessions, 'session')}, ${replay.version.version} would have given ${grouped(replay.levelDiffers)} another level and ${grouped(replay.pickDiffers)} another model or effort.`
  const moves = ROUTER_LEVELS.map((l) => ({ l, by: replay.levels[l] - decided[l] }))
  const most = moves.reduce((a, b) => (b.by > a.by ? b : a))
  const least = moves.reduce((a, b) => (b.by < a.by ? b : a))
  const direction = most.by > 0 && least.by < 0 ? `It sends more work to ${most.l} and less to ${least.l}. ` : ''
  return { lead, more: `${direction}Each session is decided again from the rating it had, with the models that can be picked today, so a pick can change where the level does not.` }
}

/** notComparable says why two versions cannot be compared. */
export function notComparable(why: ModelRouterReadoutReplay['notComparable']): string {
  const rest = 'so each answered another question, and one’s ratings cannot be read under the other’s limits and factors. To compare, save a version with the same rater.'
  switch (why) {
    case 'rater_model':
      return `Their sessions are rated by two different models, ${rest}`
    case 'instruction':
      return `Their raters were given different instructions, ${rest}`
    case 'input_cap':
      return `Their raters were shown a different share of a long request, ${rest}`
    default:
      return `Their raters differ${why === null ? '' : ` (${String(why)})`}, ${rest}`
  }
}

/** mergedPicks lines up the picks as decided with the picks decided again, the most frequent first. */
export function mergedPicks(decided: readonly ModelRouterReadoutPickCount[], again: readonly ModelRouterReadoutPickCount[]): { key: string; model: string; source: string; decided: number; again: number }[] {
  const rows = new Map<string, { key: string; model: string; source: string; decided: number; again: number }>()
  const add = (picks: readonly ModelRouterReadoutPickCount[], column: 'decided' | 'again') => {
    for (const p of picks) {
      const key = JSON.stringify([p.model, p.effort, p.source])
      const row = rows.get(key) ?? { key, model: modelAt(p.model, p.effort), source: sourceNote(p.source), decided: 0, again: 0 }
      row[column] += p.count
      rows.set(key, row)
    }
  }
  add(decided, 'decided')
  add(again, 'again')
  return [...rows.values()].sort((a, b) => Math.max(b.decided, b.again) - Math.max(a.decided, a.again))
}
