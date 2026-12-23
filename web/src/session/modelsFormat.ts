// modelsFormat.ts -- pure helpers for Settings → Models (ModelsPanel.tsx,
// technical plan §45.3, mockups.html decision 62): what a model added in
// Settings reads as (its chip, the reason under it, its efforts, prices and
// last probe), which row actions the server would accept, and the add and
// edit form's own checks. No I/O, no rendering.
//
// # The form refuses what the server refuses, and no more
//
// draftErrors mirrors internal/domain/addedmodel.Validate field for field,
// in the request body's order and with the server's own wording ("modelId:
// must be 1 to 128 characters ..."), plus the one rule the server reads
// from the JSON literal itself (at most six decimals, addedmodel.ParseUSD).
// It cannot know the band (the generated catalogue is the server's) nor
// whether the generated catalogue lists the id: those come back from the
// server, its text shown as written.
import type { AddedModel, AddedModelPriceOutsideBand, AddedModelProbe, CreateAddedModelRequest, UpdateAddedModelRequest } from '@narvi/contracts/rest-dtos'

import type { ChipTone } from './reviewFormat'

/** pi's thinking levels, in pi's order: a model's efforts are a non-empty subset kept in this order. */
export const EFFORT_LEVELS = ['off', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max'] as const

/** The providers a model can be added under: those Narvi stores keys for, less the ones pi serves through more than one API (fireworks and openrouter), which the server refuses since the added model's own API is not known. modelsFormat.test.ts reads both facts from the generated catalogue. */
export const ADDED_MODEL_PROVIDERS = ['anthropic', 'baseten', 'cerebras', 'deepseek', 'google', 'groq', 'huggingface', 'minimax', 'minimax-cn', 'mistral', 'moonshotai', 'openai', 'together', 'vercel-ai-gateway', 'xai', 'xiaomi'] as const

export const MIN_CONTEXT_WINDOW = 1_024
export const MAX_CONTEXT_WINDOW = 10_000_000
const MAX_NAME_CHARS = 200
const MAX_PRICE = 999_999.999999

const MAX_MODEL_ID_CHARS = 128
const MODEL_ID_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._:-]*(\/[A-Za-z0-9][A-Za-z0-9._:-]*)*$/
const PRICE_LITERAL = /^\d+(\.\d+)?$/
// A control character (Go's unicode.IsControl: the Cc category), which the server refuses in a name.
const CONTROL_CHAR = /\p{Cc}/u

/** wireModelId is how a turn names an added model: "<provider>/<model id>". */
export function wireModelId(model: Pick<AddedModel, 'provider' | 'modelId'>): string {
  return `${model.provider}/${model.modelId}`
}

// -- status ---------------------------------------------------------------

const REASON_LABEL: Record<string, string> = {
  retired: 'retired',
  superseded: 'superseded',
  unpriced: 'unpriced',
  awaiting_confirmation: 'awaiting confirmation',
  probe_pending: 'probe pending',
  probe_running: 'probe running',
  runtime_changed: 'runtime changed',
  probe_failed: 'probe failed',
  probe_inconclusive: 'probe inconclusive',
  default_removed: 'default removed',
}

const REASON_TONE: Record<string, ChipTone> = {
  awaiting_confirmation: 'warn',
  probe_pending: 'warn',
  probe_running: 'warn',
  runtime_changed: 'warn',
  default_removed: 'warn',
  probe_failed: 'crit',
  probe_inconclusive: 'crit',
  unpriced: 'crit',
  superseded: 'neutral',
  retired: 'neutral',
}

/** inactiveReasonLabel names an inactive reason (AddedModel.inactiveReason, Automation.heldReason) in words; a reason this client predates reads as the server wrote it. */
export function inactiveReasonLabel(reason: string): string {
  return REASON_LABEL[reason] ?? reason.replaceAll('_', ' ')
}

/** addedModelChip is a model's status chip: ok while active; warn while it waits for something that brings it back by itself or by one action; crit (the mockup's err) when its probe failed or stayed inconclusive; neutral when superseded, retired, or a reason this client does not know. */
export function addedModelChip(model: Pick<AddedModel, 'status' | 'inactiveReason'>): { tone: ChipTone; label: string } {
  if (model.status === 'active') return { tone: 'ok', label: 'active' }
  const reason = model.inactiveReason ?? ''
  if (reason === '') return { tone: 'neutral', label: model.status }
  return { tone: REASON_TONE[reason] ?? 'neutral', label: inactiveReasonLabel(reason) }
}

const PROBE_REASON_TEXT: Record<string, string> = {
  refused: 'the provider or pi refused the model',
  unpriced: 'its turns completed with no priced step, so pi computed no cost from these prices',
  no_tool_call: 'the first turn made no tool call that succeeded',
  no_runtime_version: 'a turn recorded no runtime version',
  no_deployment_credential: 'the probe repository resolves no deployment credential pi accepts for this provider; no session was created',
  repository_refused: 'this deployment does not serve the probe repository; no session was created',
  turn_inconclusive: 'a turn ended without a verdict (cancelled, interrupted or never started)',
  mixed_runtime_versions: 'its turns ran on two runtime versions',
  deadline: 'it did not finish before its deadline',
  session_not_created: 'its session could not be created',
}

/** probeReasonText says why a probe failed or was inconclusive (AddedModelProbe.reason), the reason itself first; a reason this client predates reads as the server wrote it. */
export function probeReasonText(reason: string): string {
  const text = PROBE_REASON_TEXT[reason]
  return text === undefined ? reason : `${reason}: ${text}`
}

/** oneAdministrator reports whether the deployment has exactly one enabled administrator, when that is known; null when it is not (the list could not be read). */
export function oneAdministrator(adminCount: number | null): boolean {
  return adminCount === 1
}

/** ONE_ADMIN_NOTICE is decision 10's line: a price outside the band needs an administrator other than the one who set it, so a deployment with one can never activate such a model. */
export const ONE_ADMIN_NOTICE = 'This deployment has one administrator, so a price outside the band can never be confirmed: such a model cannot be activated until its prices are in the band or a second administrator joins.'

export const CONFIRM_NEEDED_NOTICE = 'Another administrator must confirm these prices before the model is probed.'

/** READ_ONLY_NOTICE is what every role but an administrator reads in place of the form and the row actions. */
export const READ_ONLY_NOTICE = 'Admin only. Your role can see the models but not add or change them, enforced by the server, not merely hidden on this screen.'

/** adminCountOf counts the enabled administrators GET /api/members lists. */
export function adminCountOf(members: { role: string; disabled: boolean }[]): number {
  return members.filter((m) => m.role === 'admin' && !m.disabled).length
}

/** outsideBandText names one out-of-band price and its band, as the server computed it. */
export function outsideBandText(p: AddedModelPriceOutsideBand): string {
  const kind = PRICE_KIND_LABEL[p.kind] ?? p.kind
  if (p.bandMin === null || p.bandMax === null) return `${kind} ${formatUsd(p.price)} has no band: pi's catalogue prices no ${kind} for this provider`
  return `${kind} ${formatUsd(p.price)} is outside ${formatUsd(p.bandMin)} to ${formatUsd(p.bandMax)}`
}

/**
 * addedModelReasonText is the line under a model's chip: what its state
 * means and what brings it back (technical plan §45.3's reasons, the table
 * of the spec's 2.3). Null for an active model.
 */
export function addedModelReasonText(model: AddedModel, opts: { adminCount: number | null; userId?: string } = { adminCount: null }): string | null {
  if (model.status === 'active') return null
  const probe = model.lastProbe
  switch (model.inactiveReason) {
    case 'retired':
      return `Retired${model.retiredAt ? ` ${model.retiredAt.slice(0, 10)}` : ''}. Restoring it is a new revision, probed before it serves.`
    case 'superseded':
      return "pi's generated catalogue now lists this id, so the generated model serves; this row never does."
    case 'unpriced':
      return 'An input or output price is not above 0, so it is never probed or served.'
    case 'awaiting_confirmation': {
      const prices = model.pricesOutsideBand.map(outsideBandText).join('; ')
      // Alone on the deployment, the administrator who set these prices can
      // never see them confirmed; any other administrator, alone or not, can
      // confirm them (addedmodel.CanConfirm compares the price setter only).
      const setByCaller = opts.userId !== undefined && opts.userId === model.pricesSetByUserId
      const who = oneAdministrator(opts.adminCount) && setByCaller ? ONE_ADMIN_NOTICE : CONFIRM_NEEDED_NOTICE
      return prices === '' ? who : `${prices}. ${who}`
    }
    case 'probe_pending':
      return probe?.status === 'inconclusive' ? `Its last probe was inconclusive (${probeReasonText(probe.reason ?? 'unknown')}); a retry is due.` : 'Waiting for its probe at this revision.'
    case 'probe_running':
      return 'Its probe at this revision is running: one short turn per declared effort.'
    case 'runtime_changed':
      return 'The runtime version changed since its last passing probe; it is probed again automatically.'
    case 'probe_failed':
      return `${probeReasonText(probe?.reason ?? 'unknown')}. Edit it, or probe it again.`
    case 'probe_inconclusive':
      return `Its probes stayed inconclusive (${probeReasonText(probe?.reason ?? 'unknown')}) up to the retry cap. Probe it again.`
    case 'default_removed': {
      const kept = probe?.keptEfforts ?? []
      return `The probe did not keep ${model.defaultEffort}, the default.${kept.length > 0 ? ` Pick one of ${kept.join(', ')}.` : ''}`
    }
    default:
      return model.inactiveReason === null ? null : `Not active: ${model.inactiveReason}.`
  }
}

// -- what the server would accept from this caller ---------------------------

export interface RowActions {
  edit: boolean
  confirmPrices: boolean
  /** The price setter's own row awaiting confirmation: told another administrator must confirm, never offered the button. */
  confirmBySomeoneElse: boolean
  pickDefault: boolean
  probeAgain: boolean
  retire: boolean
  restore: boolean
}

const NO_ACTIONS: RowActions = { edit: false, confirmPrices: false, confirmBySomeoneElse: false, pickDefault: false, probeAgain: false, retire: false, restore: false }

/**
 * rowActions is which row actions an administrator is offered: only those
 * the server accepts in the row's state (a retired model takes restore
 * alone; a superseded one is never edited or probed; "Probe again" is
 * refused while prices await confirmation, and pointless while a probe
 * runs). Confirm prices is offered only to an administrator other than the
 * one who set this revision's prices, the server's 403 otherwise. Any
 * other role is offered nothing.
 */
export function rowActions(model: AddedModel, caller: { isAdmin: boolean; userId: string | undefined }): RowActions {
  if (!caller.isAdmin) return NO_ACTIONS
  const reason = model.status === 'active' ? null : model.inactiveReason
  if (reason === 'retired') return { ...NO_ACTIONS, restore: true }
  if (reason === 'superseded') return { ...NO_ACTIONS, retire: true }
  const awaiting = reason === 'awaiting_confirmation'
  const setThesePrices = caller.userId !== undefined && caller.userId === model.pricesSetByUserId
  return {
    edit: true,
    confirmPrices: awaiting && !setThesePrices,
    confirmBySomeoneElse: awaiting && setThesePrices,
    pickDefault: reason === 'default_removed' && (model.lastProbe?.keptEfforts?.length ?? 0) > 0,
    probeAgain: !awaiting && reason !== 'unpriced' && reason !== 'probe_running',
    retire: true,
    restore: false,
  }
}

// -- display --------------------------------------------------------------

const PRICE_KIND_LABEL: Record<string, string> = { input: 'input', output: 'output', cacheRead: 'cache read', cacheWrite: 'cache write' }

/**
 * freeCacheKinds is the cache prices of 0 that look like a mistake, in
 * display order: the server accepts them, always in band, and every token of
 * that kind then costs nothing. Beside a paid input, a cache read of 0 looks
 * wrong for any provider; a cache write of 0 only for Anthropic, the one
 * provider whose every model in pi's catalogue prices it (no Google model
 * does, nor most OpenAI ones).
 */
export function freeCacheKinds(model: Pick<AddedModel, 'provider' | 'prices'>): ('cacheRead' | 'cacheWrite')[] {
  const { provider, prices } = model
  if (prices.input <= 0) return []
  return (provider === 'anthropic' ? (['cacheRead', 'cacheWrite'] as const) : (['cacheRead'] as const)).filter((kind) => prices[kind] === 0)
}

/** freeCacheText warns of freeCacheKinds under a model's chip, whatever its state; null when there is none. */
export function freeCacheText(model: Pick<AddedModel, 'provider' | 'prices'>): string | null {
  const kinds = freeCacheKinds(model)
  if (kinds.length === 0) return null
  const [are, them] = kinds.length === 1 ? ['is', 'it'] : ['are', 'them']
  return `${kinds.map((kind) => PRICE_KIND_LABEL[kind]).join(' and ')} ${are} ${formatUsd(0)}, which counts as free: if the provider charges for ${them}, this model's recorded cost is too low.`
}

/** formatUsd renders a price per million tokens: at least two decimals, at most six, grouped thousands. */
export function formatUsd(value: number): string {
  return `$${value.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 6 })}`
}

/** formatTokens renders a context window: "200,000 tokens", the number and its unit joined by a no-break space (decision 66). */
export function formatTokens(value: number): string {
  return `${value.toLocaleString('en-US')}\u00a0tokens`
}

/** outsideKinds is the set of price kinds the server reported outside the band. */
export function outsideKinds(model: Pick<AddedModel, 'pricesOutsideBand'>): Set<string> {
  return new Set(model.pricesOutsideBand.map((p) => p.kind))
}

/** removedEfforts lists a passed probe's removed efforts with their verdicts, in pi's order. */
export function removedEfforts(probe: AddedModelProbe | undefined): { effort: string; verdict: string }[] {
  const removed = probe?.removedEfforts ?? {}
  return orderEfforts(Object.keys(removed)).map((effort) => ({ effort, verdict: removed[effort] ?? '' }))
}

/** lastProbeLines is the Last probe cell: its status and pin, then when, dated against nowMs (the clock's when absent). */
export function lastProbeLines(probe: AddedModelProbe | undefined, nowMs: number = Date.now()): { head: string; when: string | null } {
  if (probe === undefined) return { head: 'none at this revision', when: null }
  const pin = probe.runtimeVersion !== null ? ` · ${probe.runtimeName ?? 'pi'} ${probe.runtimeVersion}` : ''
  if (probe.status === 'queued') return { head: `queued${probe.trigger === 'retry' ? ' (retry)' : ''}`, when: `since ${ago(probe.queuedAt, nowMs)}` }
  if (probe.status === 'running') return { head: 'running', when: `since ${ago(probe.queuedAt, nowMs)}` }
  return { head: `${probe.status}${pin}`, when: probe.finishedAt !== null ? `${ago(probe.finishedAt, nowMs)} ago` : null }
}

/** ago joins the number and its unit with a no-break space: an age is never broken inside itself (decision 66). */
function ago(iso: string, nowMs: number): string {
  const seconds = Math.max(0, Math.round((nowMs - Date.parse(iso)) / 1000))
  if (seconds < 60) return `${seconds}\u00a0s`
  const minutes = Math.round(seconds / 60)
  if (minutes < 60) return `${minutes}\u00a0min`
  const hours = Math.round(minutes / 60)
  if (hours < 24) return `${hours}\u00a0h`
  return `${Math.round(hours / 24)}\u00a0d`
}

/** orderEfforts keeps the known levels of efforts in pi's order, unique; an unknown one is dropped. */
export function orderEfforts(efforts: readonly string[]): string[] {
  return EFFORT_LEVELS.filter((level) => efforts.includes(level))
}

// -- the add and edit form ----------------------------------------------------

export interface AddedModelDraft {
  provider: string
  modelId: string
  name: string
  efforts: string[]
  defaultEffort: string
  contextWindow: string
  prices: { input: string; output: string; cacheRead: string; cacheWrite: string }
  probeRepoUrl: string
}

/** EMPTY_DRAFT is the add form's starting point. No price is filled in, a cache price included: one of 0 is a claim that the provider charges nothing, which only the administrator can make. */
export const EMPTY_DRAFT: AddedModelDraft = {
  provider: 'anthropic',
  modelId: '',
  name: '',
  efforts: ['low', 'medium', 'high'],
  defaultEffort: 'medium',
  contextWindow: '200000',
  prices: { input: '', output: '', cacheRead: '', cacheWrite: '' },
  probeRepoUrl: '',
}

/** draftFromModel is the edit form's starting point: the row as it reads now. */
export function draftFromModel(model: AddedModel): AddedModelDraft {
  return {
    provider: model.provider,
    modelId: model.modelId,
    name: model.name ?? '',
    efforts: orderEfforts(model.declaredEfforts),
    defaultEffort: model.defaultEffort,
    contextWindow: String(model.contextWindow),
    prices: { input: String(model.prices.input), output: String(model.prices.output), cacheRead: String(model.prices.cacheRead), cacheWrite: String(model.prices.cacheWrite) },
    probeRepoUrl: model.probeRepoUrl,
  }
}

/** toggleEffort adds or removes one level, the result kept in pi's order; the default follows when it was the level removed. */
export function toggleEffort(draft: AddedModelDraft, level: string): AddedModelDraft {
  const on = draft.efforts.includes(level)
  const efforts = orderEfforts(on ? draft.efforts.filter((e) => e !== level) : [...draft.efforts, level])
  const defaultEffort = efforts.includes(draft.defaultEffort) ? draft.defaultEffort : (efforts[0] ?? '')
  return { ...draft, efforts, defaultEffort }
}

export interface DraftError {
  field: string
  message: string
}

/** submitUnlessRefused sends a draft nothing in which the server would refuse; otherwise it sends nothing and shows every problem. */
export function submitUnlessRefused(errors: readonly DraftError[], send: () => void, showProblems: () => void): void {
  if (errors.length > 0) {
    showProblems()
    return
  }
  send()
}

const PRICE_FIELDS = [
  ['input', 'prices.input', true],
  ['output', 'prices.output', true],
  ['cacheRead', 'prices.cacheRead', false],
  ['cacheWrite', 'prices.cacheWrite', false],
] as const

function priceError(text: string, field: string, aboveZero: boolean): DraftError | null {
  const t = text.trim()
  if (t === '') return { field, message: `${field}: is required` }
  if (!PRICE_LITERAL.test(t)) return { field, message: `${field}: must be a number of US dollars per million tokens` }
  if ((t.split('.')[1] ?? '').length > 6) return { field, message: `${field}: has more than six decimals` }
  const value = Number(t)
  if (aboveZero && value <= 0) return { field, message: `${field}: must be above 0` }
  if (value > MAX_PRICE) return { field, message: `${field}: must be at most 999999.999999` }
  return null
}

function isHttpsCloneUrl(text: string): boolean {
  try {
    const url = new URL(text)
    return url.protocol === 'https:' && url.hostname !== '' && url.username === '' && url.password === ''
  } catch {
    return false
  }
}

/**
 * draftErrors is every rule of the draft the server would refuse with 422,
 * each named as the request body names its field, in that order; empty
 * when the server's own checks are the only ones left (the band, whether
 * the generated catalogue lists the id, the repository's entitlement).
 * forEdit leaves the provider and the model id out: an edit never changes
 * them.
 */
export function draftErrors(draft: AddedModelDraft, opts: { forEdit?: boolean } = {}): DraftError[] {
  const errors: DraftError[] = []
  if (!opts.forEdit) {
    if (!(ADDED_MODEL_PROVIDERS as readonly string[]).includes(draft.provider)) errors.push({ field: 'provider', message: `provider: must be one of ${ADDED_MODEL_PROVIDERS.join(', ')}` })
    if (draft.modelId.length > MAX_MODEL_ID_CHARS || !MODEL_ID_PATTERN.test(draft.modelId)) {
      errors.push({ field: 'modelId', message: "modelId: must be 1 to 128 characters: letters, digits, '.', '_', ':' or '-', in segments split by '/', each starting with a letter or digit" })
    }
  }
  if (draft.name !== '') {
    if (draft.name !== draft.name.trim()) errors.push({ field: 'name', message: 'name: must not start or end with a space' })
    else if ([...draft.name].length > MAX_NAME_CHARS) errors.push({ field: 'name', message: `name: must be at most ${MAX_NAME_CHARS} characters` })
    else if (CONTROL_CHAR.test(draft.name)) errors.push({ field: 'name', message: 'name: must not contain a control character' })
  }
  // The default is checked only against a valid set of efforts, as the
  // server reads them in that order.
  if (draft.efforts.length === 0) {
    errors.push({ field: 'declaredEfforts', message: 'declaredEfforts: must name at least one effort' })
  } else if (draft.efforts.join(',') !== orderEfforts(draft.efforts).join(',') || draft.efforts.length !== new Set(draft.efforts).size) {
    errors.push({ field: 'declaredEfforts', message: `declaredEfforts: must be unique and in pi's order: ${EFFORT_LEVELS.join(', ')}` })
  } else if (!draft.efforts.includes(draft.defaultEffort)) {
    errors.push({ field: 'defaultEffort', message: 'defaultEffort: must be one of the declared efforts' })
  }
  const cw = draft.contextWindow.trim()
  if (!/^\d+$/.test(cw) || Number(cw) < MIN_CONTEXT_WINDOW || Number(cw) > MAX_CONTEXT_WINDOW) {
    errors.push({ field: 'contextWindow', message: `contextWindow: must be from ${MIN_CONTEXT_WINDOW} to ${MAX_CONTEXT_WINDOW} tokens` })
  }
  for (const [key, field, aboveZero] of PRICE_FIELDS) {
    const error = priceError(draft.prices[key], field, aboveZero)
    if (error !== null) errors.push(error)
  }
  if (!isHttpsCloneUrl(draft.probeRepoUrl.trim())) errors.push({ field: 'probeRepoUrl', message: 'probeRepoUrl: must be an https clone URL with a host' })
  return errors
}

function draftPrices(draft: AddedModelDraft) {
  // JSON.stringify writes each of these back as the literal typed (at most
  // six decimals, never an exponent), which the server reads exactly.
  return { input: Number(draft.prices.input.trim()), output: Number(draft.prices.output.trim()), cacheRead: Number(draft.prices.cacheRead.trim()), cacheWrite: Number(draft.prices.cacheWrite.trim()) }
}

export function draftToCreateRequest(draft: AddedModelDraft): CreateAddedModelRequest {
  return {
    provider: draft.provider,
    modelId: draft.modelId,
    name: draft.name === '' ? null : draft.name,
    declaredEfforts: orderEfforts(draft.efforts),
    defaultEffort: draft.defaultEffort,
    contextWindow: Number(draft.contextWindow.trim()),
    prices: draftPrices(draft),
    probeRepoUrl: draft.probeRepoUrl.trim(),
  }
}

export function draftToUpdateRequest(draft: AddedModelDraft, revision: number): UpdateAddedModelRequest {
  const create = draftToCreateRequest(draft)
  return {
    revision,
    name: create.name,
    declaredEfforts: create.declaredEfforts,
    defaultEffort: create.defaultEffort,
    contextWindow: create.contextWindow,
    prices: create.prices,
    probeRepoUrl: create.probeRepoUrl,
  }
}
