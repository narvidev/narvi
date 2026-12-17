// platformSwitchesFormat.ts -- the platform switches' wording and the one
// reading of each switch's state (technical plan §40.2's amendment), for
// Settings → General's card (PlatformSwitchesPanel.tsx).
//
// A line reads as on only when the server says the switch is effective:
// every other answer -- off in configuration, turned off, implied off, a
// switch the server did not report, a list that could not be read -- is a
// kind of off, so nothing here can show a surface as on that the server's
// own gates read as off.
import type { PlatformSwitch, PlatformSwitches } from '@narvi/contracts/rest-dtos'

type SwitchName = PlatformSwitch['name']

/** MAX_SWITCH_REASON_CHARS is the longest reason an off keeps, after trimming; the server refuses a longer one with a 400 that says so. */
export const MAX_SWITCH_REASON_CHARS = 500

type SwitchCopy = { label: string; covers: string; nested: boolean }

// SWITCH_COPY is every switch this card knows, in display order: what it is
// called, and what turning it off stops, in the words of a person who uses
// it. The two client-registration mechanisms sit under the MCP surface.
const SWITCH_COPY: Record<SwitchName, SwitchCopy> = {
  ingress_slack: { label: 'Slack ingress', covers: 'Slack events, commands and buttons, and the messages Narvi posts in Slack', nested: false },
  ingress_linear: { label: 'Linear ingress', covers: 'Linear webhooks and installation, and the updates Narvi posts in Linear', nested: false },
  ingress_github: { label: 'GitHub ingress', covers: 'GitHub webhooks: mentions, labels, pushes and pull request events', nested: false },
  outbound_github: { label: 'GitHub outbound', covers: 'everything Narvi does on GitHub as its bot: comments, reviews, checks, pull requests, merges and the reads behind them', nested: false },
  mcp: { label: 'MCP surface', covers: 'agents connecting to Narvi over MCP, and their sign-in', nested: false },
  mcp_cimd: { label: 'Client metadata documents', covers: 'MCP clients identified by a metadata document URL', nested: true },
  mcp_dcr: { label: 'Dynamic registration', covers: 'MCP clients registering themselves', nested: true },
}

const DISPLAY_ORDER = Object.keys(SWITCH_COPY) as SwitchName[]

// IMPLIES mirrors internal/domain/platformswitch's implication: GitHub
// ingress needs GitHub outbound, so turning outbound off turns ingress off
// with it, and clearing outbound brings ingress back.
const IMPLIES: Partial<Record<SwitchName, SwitchName[]>> = {
  outbound_github: ['ingress_github'],
}

/** switchLabel names a switch; a name this card does not know (an open enum: a newer server's switch) is shown as the server spells it. */
export function switchLabel(name: string): string {
  return (SWITCH_COPY as Record<string, SwitchCopy | undefined>)[name]?.label ?? name
}

/**
 * SwitchLineKind is what a line shows:
 *   - on: the server reads it on;
 *   - off_configuration: the deployment has it off; nothing here turns it on;
 *   - off_runtime: an administrator turned it off; it can be cleared;
 *   - off_implied: another switch's off turns it off with it;
 *   - off_unread: the list could not be read, or the server did not report it;
 *   - off: off for a reason this card cannot name.
 */
export type SwitchLineKind = 'on' | 'off_configuration' | 'off_runtime' | 'off_implied' | 'off_unread' | 'off'

/** RuntimeOff is who turned a switch off, when and why, as a line shows it: since in words, at the instant itself when the server has one, for a view that renders it. */
export type RuntimeOff = { since: string; at: string | null; by: string; reason: string; alsoOffInConfiguration: boolean }

export type SwitchLine = {
  name: SwitchName
  label: string
  covers: string
  nested: boolean
  kind: SwitchLineKind
  // The line's state, in its chip.
  chip: string
  // For off_runtime: when, by whom and why, after the chip.
  runtimeOff?: RuntimeOff
  // The switch as the server reported it; undefined when it was not.
  reported?: PlatformSwitch
}

function lineKind(sw: PlatformSwitch | undefined): SwitchLineKind {
  if (sw === undefined) return 'off_unread'
  if (sw.effective) return 'on'
  if (sw.turnedOff) return 'off_runtime'
  if (!sw.configured) return 'off_configuration'
  if (sw.impliedOffBy !== null) return 'off_implied'
  return 'off'
}

/** turnedOffByText names who turned a switch off, or says no one is on record -- that user no longer exists, or the off was written by hand. */
export function turnedOffByText(sw: Pick<PlatformSwitch, 'turnedOffByDisplayName'>): string {
  return sw.turnedOffByDisplayName ?? 'someone not on record'
}

function chipText(kind: SwitchLineKind, sw: PlatformSwitch | undefined, listRead: boolean): string {
  switch (kind) {
    case 'on':
      return 'On'
    case 'off_configuration':
      return 'Off in configuration'
    case 'off_implied':
      return `Off: ${switchLabel((sw as PlatformSwitch).impliedOffBy as string)} is off`
    case 'off_unread':
      return listRead ? 'Off: not reported by the server' : 'Off: could not be read'
    case 'off_runtime':
    case 'off':
      return 'Off'
  }
}

/** chipClass is the chip's colour: on is ok, off in configuration is neutral (the deployment's own choice), every other off is a warning. */
export function chipClass(kind: SwitchLineKind): 'ok' | 'neutral' | 'warn' {
  if (kind === 'on') return 'ok'
  if (kind === 'off_configuration') return 'neutral'
  return 'warn'
}

function runtimeOffOf(sw: PlatformSwitch): RuntimeOff {
  return {
    since: sw.turnedOffAt ? new Date(sw.turnedOffAt).toLocaleString() : 'a time not on record',
    at: sw.turnedOffAt ?? null,
    by: turnedOffByText(sw),
    reason: sw.reason ?? '',
    alsoOffInConfiguration: !sw.configured,
  }
}

/**
 * switchLines is the card's lines, in display order: every switch this card
 * knows, then any the server reported that it does not, as the server
 * spells them. data undefined is a list that could not be read: every line
 * is then off_unread, never on.
 */
export function switchLines(data: PlatformSwitches | undefined): SwitchLine[] {
  const reported = new Map((data?.switches ?? []).map((sw) => [sw.name as string, sw]))
  const names: SwitchName[] = [...DISPLAY_ORDER, ...[...reported.keys()].filter((n) => !DISPLAY_ORDER.includes(n as SwitchName)).map((n) => n as SwitchName)]
  return names.map((name) => {
    const sw = reported.get(name)
    const kind = lineKind(sw)
    const copy = (SWITCH_COPY as Record<string, SwitchCopy | undefined>)[name]
    return {
      name,
      label: switchLabel(name),
      covers: copy?.covers ?? '',
      nested: copy?.nested ?? false,
      kind,
      chip: chipText(kind, sw, data !== undefined),
      ...(kind === 'off_runtime' && sw !== undefined ? { runtimeOff: runtimeOffOf(sw) } : {}),
      ...(sw === undefined ? {} : { reported: sw }),
    }
  })
}

/** mcpInactive reports whether the MCP surface's own line is anything but on: the two mechanisms nested under it then reach no one. */
export function mcpInactive(lines: readonly SwitchLine[]): boolean {
  return lines.find((l) => l.name === 'mcp')?.kind !== 'on'
}

/**
 * clearOutcomeText is what Clear's confirmation says the switch returns
 * to: on, or still off, and why -- a clear returns a switch to its
 * configured value and never beyond it. Clearing GitHub outbound also says
 * GitHub ingress comes back with it, when nothing else holds it off.
 */
export function clearOutcomeText(sw: PlatformSwitch, all: readonly PlatformSwitch[]): string {
  const label = switchLabel(sw.name)
  let outcome: string
  if (!sw.configured) {
    outcome = `${label} stays off: it is off in configuration, and turning it on is a deployment change.`
  } else if (sw.impliedOffBy !== null) {
    outcome = `${label} stays off: ${switchLabel(sw.impliedOffBy)} is off.`
  } else {
    outcome = `Clearing turns ${label} back on.`
  }
  const back = (IMPLIES[sw.name] ?? []).map((n) => all.find((s) => s.name === n)).filter((s): s is PlatformSwitch => s !== undefined && s.configured && !s.turnedOff && s.impliedOffBy === sw.name)
  if (sw.configured && back.length > 0) {
    outcome += ` ${back.map((s) => switchLabel(s.name)).join(' and ')} comes back with it.`
  }
  return outcome
}

/** turnOffEffectText is what Turn off's form says will happen, before the administrator confirms: the surface stops at once, and any switch it implies stops with it. */
export function turnOffEffectText(name: SwitchName): string {
  const label = switchLabel(name)
  const implied = IMPLIES[name] ?? []
  const withIt = implied.length > 0 ? ` ${implied.map(switchLabel).join(' and ')} turns off with it.` : ''
  return `${label} stops at once, on every replica, as if the deployment had it off, until an administrator clears it.${withIt}`
}

/**
 * reasonProblem is why a reason cannot be sent yet, or null when it can:
 * after trimming, 1 to 500 characters, counted as the server counts them
 * (code points, not UTF-16 units), and no NUL character.
 */
export function reasonProblem(reason: string): string | null {
  const trimmed = reason.trim()
  if (trimmed.length === 0) return 'Give a reason.'
  if ([...trimmed].length > MAX_SWITCH_REASON_CHARS) return `The reason is longer than ${MAX_SWITCH_REASON_CHARS} characters.`
  if (trimmed.includes('\u0000')) return 'The reason cannot contain a NUL character.'
  return null
}
