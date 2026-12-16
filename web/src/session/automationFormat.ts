// automationFormat.ts -- small, pure formatting/mapping helpers for
// AutomationsView.tsx, mirroring reviewFormat.ts/planFormat.ts's own
// "closed-enum -> chip-tone/label mappings, no I/O, no rendering" shape.
import type { AgentRuntimesResponse, Automation, AutomationRun, CreateAutomationRequest, ModelCatalog } from '@narvi/contracts/rest-dtos'

import { inactiveReasonLabel } from './modelsFormat'
import type { ChipTone } from './reviewFormat'

/** AUTO_PAUSE_THRESHOLD mirrors internal/domain/automation.AutoPauseThreshold (strike.go) exactly -- "3" is a structural fact of the domain's own auto-pause rule (§3.5: "auto-pause after 3 consecutive failed invocations"), not fetched from any endpoint (no GET route exposes it, and it is a compile-time Go constant, not configuration) -- named here, verbatim, rather than silently duplicated as a bare literal. */
export const AUTO_PAUSE_THRESHOLD = 3

export function automationStatusTone(status: Automation['status']): ChipTone {
  return status === 'active' ? 'ok' : 'neutral'
}

export function lastRunTone(status: Automation['lastRunStatus']): ChipTone {
  if (status === 'succeeded') return 'ok'
  if (status === 'failed') return 'crit'
  return 'neutral'
}

export function runStatusTone(status: AutomationRun['status']): ChipTone {
  if (status === 'succeeded') return 'ok'
  if (status === 'failed') return 'crit'
  return 'neutral' // starting/running
}

/** targetsSummary mirrors the mockup's own "3 repos" / "payroll-api" convention: the single repo's own name when there is exactly one, otherwise a count. */
export function targetsSummary(repos: Automation['repos']): string {
  if (repos.length === 1) return repos[0]!.name
  return `${repos.length} repos`
}

/** triggerSummary renders triggerType plus its own type-specific config, read directly from the already-typed automation.domain.*TriggerConfig shapes (internal/domain/automation/trigger.go) -- triggerConfig itself is opaque JSON on the wire (Automation.triggerConfig's own schema doc comment: "validated at the application layer, not in the schema"), so this function defensively checks each field's own runtime type rather than assuming a shape. */
export function triggerSummary(triggerType: Automation['triggerType'], cfg: Record<string, unknown>): string {
  switch (triggerType) {
    case 'cron':
      return typeof cfg.schedule === 'string' ? `cron · ${cfg.schedule}` : 'cron'
    case 'github': {
      const parts = [typeof cfg.event === 'string' ? cfg.event : null, typeof cfg.action === 'string' ? cfg.action : null].filter((v): v is string => v !== null)
      return `github · ${parts.length > 0 ? parts.join('.') : 'event'}`
    }
    case 'linear': {
      const parts = [typeof cfg.eventType === 'string' ? cfg.eventType : null, typeof cfg.action === 'string' ? cfg.action : null].filter((v): v is string => v !== null)
      return `linear · ${parts.length > 0 ? parts.join('.') : 'event'}`
    }
    case 'webhook':
      return 'webhook'
    case 'manual':
    default:
      return 'manual'
  }
}

/**
 * nextRunSummary renders the mockup's own "Next" column honestly: there is
 * no "next scheduled fire" computation anywhere in this codebase (only
 * automations.last_cron_fired_at, a CAS guard, not a prediction -- grepped
 * directly under internal/app/automation and internal/domain/automation).
 * A cron automation shows its own real schedule expression (real data,
 * already shown once in the Trigger column too, but repeated here since
 * "next" genuinely has no other honest content); an event-triggered
 * automation (github/linear) shows "on event" (structurally true: it has
 * no schedule at all); manual/webhook, or a PAUSED automation of any
 * trigger type, show "—" (a paused automation will not fire next,
 * regardless of trigger type -- never a countdown mockups.html's own
 * static "in 11 h" example would otherwise mislead this view into
 * fabricating).
 */
/**
 * runHealthLabel renders §12.2 item 4's own health-ratio text
 * (mockups.html's own "12/12 ok" / "47/48 ok") from Automation.runHealth
 * -- null when this automation has never had a terminal run (the field
 * itself is null/undefined on the wire), rendered by the caller as
 * whatever it already shows for "no data yet" rather than a fabricated
 * ratio (AutomationsView.tsx's own existing plain status chip).
 */
export function runHealthLabel(runHealth: Automation['runHealth']): string | null {
  if (runHealth == null) return null
  return `${runHealth.succeededRuns}/${runHealth.terminalRuns} ok`
}

/**
 * creatorUnauthorizedLabel renders W7 audit fix's own required surfacing
 * (confirmed MEDIUM finding: "the column added to end a silent failure is
 * itself unread") of Automation.creatorUnauthorizedSince: null when this
 * automation's own machine-origin creator authorization has never been
 * denied, or has since recovered (the field itself is null/undefined on
 * the wire) -- rendered by the caller as a distinct warning, never folded
 * into the ordinary status/health chip, because an automation can be
 * 'active' and structurally incapable of ever firing at the SAME time
 * this field is set.
 */
export function creatorUnauthorizedLabel(creatorUnauthorizedSince: Automation['creatorUnauthorizedSince']): string | null {
  if (creatorUnauthorizedSince == null) return null
  return 'creator unauthorized'
}

export function nextRunSummary(automation: Automation): string {
  if (automation.status === 'paused') return '—'
  if (automation.heldModelId !== null) return 'held'
  if (automation.triggerType === 'cron') {
    return typeof automation.triggerConfig.schedule === 'string' ? automation.triggerConfig.schedule : 'scheduled'
  }
  if (automation.triggerType === 'github' || automation.triggerType === 'linear') return 'on event'
  return '—'
}

/** newAutomationRequest is the create the new-automation form sends (technical plan §45.3): runtime is named only when it is not the deployment's default, so naming none -- the default -- needs no more than creating an automation does, and a non-admin's create never names one. */
export function newAutomationRequest(fields: { name: string; repoName: string; repoUrl: string; prompt: string; runtime: string; modelId?: string }, runtimes: AgentRuntimesResponse | undefined): CreateAutomationRequest {
  const body: CreateAutomationRequest = {
    name: fields.name,
    prompt: fields.prompt.trim().length > 0 ? fields.prompt : null,
    repos: [{ name: fields.repoName, url: fields.repoUrl, branch: null }],
    triggerType: 'manual',
  }
  if (runtimes && fields.runtime !== '' && fields.runtime !== runtimes.defaultRuntime) {
    body.runtime = fields.runtime
  }
  if (fields.modelId !== undefined && fields.modelId !== '') {
    body.modelId = fields.modelId
  }
  return body
}

/** A model an automation's form offers: its value is the "<provider>/<model id>" a turn names it by. */
export interface AutomationModelOption {
  value: string
  label: string
}

/**
 * automationModelOptions is what the automation forms offer as a model,
 * besides the runtime's default (no model named): the catalogue's models,
 * as the composer offers them, and, on pi alone, the models added in
 * Settings and active at the answering replica's pin, marked "added in
 * Settings" (technical plan §45.3). The server checks the choice against
 * the automation's runtime and answers 422 naming why it cannot run it.
 */
export function automationModelOptions(catalog: ModelCatalog | undefined, runtime: string): { catalogue: AutomationModelOption[]; added: AutomationModelOption[] } {
  if (!catalog) return { catalogue: [], added: [] }
  const added = runtime === 'pi' ? catalog.settingsModels.filter((m) => m.runtime === runtime).map((m) => ({ value: `${m.provider}/${m.id}`, label: `${m.name} (added in Settings)` })) : []
  const addedValues = new Set(added.map((o) => o.value))
  const catalogue = catalog.providers.flatMap((p) => p.models.map((m) => ({ value: `${p.id}/${m.id}`, label: m.name }))).filter((o) => !addedValues.has(o.value))
  return { catalogue, added }
}

/** heldText is the Health line of a held automation (Automation.heldModelId): the model its runs would name, why it is not active, and that nothing is struck. */
export function heldText(automation: Pick<Automation, 'heldModelId' | 'heldReason'>): string | null {
  if (automation.heldModelId === null) return null
  return `${automation.heldModelId} · ${inactiveReasonLabel(automation.heldReason ?? 'not active')} · no run, no strike`
}
