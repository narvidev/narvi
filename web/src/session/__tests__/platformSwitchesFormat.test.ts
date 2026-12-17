// platformSwitchesFormat.test.ts -- the one reading of each platform
// switch's state (platformSwitchesFormat.ts, technical plan §40.2's
// amendment): a line is on only when the server reads it on, every other
// answer is a kind of off, Clear's confirmation names what clearing
// returns to, and a reason is sendable only within the server's bounds.
import { describe, expect, it } from 'vitest'

import type { PlatformSwitch, PlatformSwitches } from '@narvi/contracts/rest-dtos'

import { chipClass, clearOutcomeText, mcpInactive, reasonProblem, switchLines, turnOffEffectText, type SwitchLineKind } from '../platformSwitchesFormat'
import { formatLocalDateTime } from '../localTime'

const NAMES: PlatformSwitch['name'][] = ['ingress_slack', 'ingress_linear', 'ingress_github', 'outbound_github', 'mcp', 'mcp_cimd', 'mcp_dcr']

function on(name: PlatformSwitch['name']): PlatformSwitch {
  return { name, configured: true, turnedOff: false, effective: true, impliedOffBy: null, turnedOffAt: null, turnedOffByUserId: null, turnedOffByDisplayName: null, reason: null }
}

function turnedOff(name: PlatformSwitch['name'], overrides: Partial<PlatformSwitch> = {}): PlatformSwitch {
  return {
    ...on(name),
    turnedOff: true,
    effective: false,
    turnedOffAt: '2026-12-04T09:30:00Z',
    turnedOffByUserId: '7d1f2a3b-4c5d-4e6f-8a7b-9c0d1e2f3a4b',
    turnedOffByDisplayName: 'Ada Admin',
    reason: 'a webhook storm',
    ...overrides,
  }
}

function list(...switches: PlatformSwitch[]): PlatformSwitches {
  return { switches }
}

function lineOf(data: PlatformSwitches | undefined, name: string) {
  const line = switchLines(data).find((l) => l.name === name)
  if (line === undefined) throw new Error(`no line for ${name}`)
  return line
}

describe('switchLines -- one state per line, on only when the server reads it on', () => {
  const cases: { name: string; sw: PlatformSwitch; kind: SwitchLineKind; chip: string }[] = [
    { name: 'effective', sw: on('ingress_slack'), kind: 'on', chip: 'On' },
    { name: 'off in configuration', sw: { ...on('ingress_slack'), configured: false, effective: false }, kind: 'off_configuration', chip: 'Off in configuration' },
    { name: 'turned off at runtime', sw: turnedOff('ingress_slack'), kind: 'off_runtime', chip: 'Off' },
    { name: 'turned off at runtime, and off in configuration', sw: turnedOff('ingress_slack', { configured: false }), kind: 'off_runtime', chip: 'Off' },
    { name: 'implied off by GitHub outbound', sw: { ...on('ingress_github'), effective: false, impliedOffBy: 'outbound_github' }, kind: 'off_implied', chip: 'Off: GitHub outbound is off' },
    { name: 'off in configuration and implied off', sw: { ...on('ingress_github'), configured: false, effective: false, impliedOffBy: 'outbound_github' }, kind: 'off_configuration', chip: 'Off in configuration' },
    { name: 'not effective for a reason the card cannot name', sw: { ...on('mcp'), effective: false }, kind: 'off', chip: 'Off' },
    // The server's effective is the one authority: a switch it reads off
    // is off here, whatever the other fields say.
    { name: 'configured, not turned off, not implied, yet not effective', sw: { ...on('mcp_dcr'), effective: false }, kind: 'off', chip: 'Off' },
  ]
  for (const c of cases) {
    it(`${c.name}: ${c.kind}, "${c.chip}"`, () => {
      const line = lineOf(list(c.sw), c.sw.name)
      expect(line.kind).toBe(c.kind)
      expect(line.chip).toBe(c.chip)
      expect(chipClass(line.kind)).toBe(c.kind === 'on' ? 'ok' : c.kind === 'off_configuration' ? 'neutral' : 'warn')
    })
  }

  it('a runtime off names when, by whom and why, and says when the configuration has it off too', () => {
    const line = lineOf(list(turnedOff('ingress_linear')), 'ingress_linear')
    expect(line.runtimeOff).toEqual({ since: formatLocalDateTime('2026-12-04T09:30:00Z'), by: 'Ada Admin', reason: 'a webhook storm', alsoOffInConfiguration: false })
    expect(lineOf(list(turnedOff('ingress_linear', { configured: false })), 'ingress_linear').runtimeOff?.alsoOffInConfiguration).toBe(true)
  })

  it('a runtime off with no one on record says so, never that a user was deleted', () => {
    const line = lineOf(list(turnedOff('mcp', { turnedOffByUserId: null, turnedOffByDisplayName: null })), 'mcp')
    expect(line.runtimeOff?.by).toBe('someone not on record')
  })

  it('a list that could not be read reads every switch off, none on', () => {
    const lines = switchLines(undefined)
    expect(lines.map((l) => l.name)).toEqual(NAMES)
    for (const line of lines) {
      expect(line.kind).toBe('off_unread')
      expect(line.chip).toBe('Off: could not be read')
    }
  })

  it('a switch the server did not report reads off, not on', () => {
    const line = lineOf(list(...NAMES.filter((n) => n !== 'mcp_cimd').map(on)), 'mcp_cimd')
    expect(line.kind).toBe('off_unread')
    expect(line.chip).toBe('Off: not reported by the server')
  })

  it('lists every switch in display order, the two mechanisms nested under the MCP surface, and a switch it does not know last, as the server spells it', () => {
    const unknown = { ...on('mcp'), name: 'ingress_chat' } as unknown as PlatformSwitch
    const lines = switchLines(list(unknown, ...[...NAMES].reverse().map(on)))
    expect(lines.map((l) => l.name)).toEqual([...NAMES, 'ingress_chat'])
    expect(lines.map((l) => l.label)).toEqual(['Slack ingress', 'Linear ingress', 'GitHub ingress', 'GitHub outbound', 'MCP surface', 'Client metadata documents', 'Dynamic registration', 'ingress_chat'])
    expect(lines.filter((l) => l.nested).map((l) => l.name)).toEqual(['mcp_cimd', 'mcp_dcr'])
    expect(lines[7]?.kind).toBe('on')
  })

  it('the mechanisms are inactive whenever the MCP surface is anything but on', () => {
    expect(mcpInactive(switchLines(list(...NAMES.map(on))))).toBe(false)
    expect(mcpInactive(switchLines(list(...NAMES.map((n) => (n === 'mcp' ? turnedOff(n) : on(n))))))).toBe(true)
    expect(mcpInactive(switchLines(list(...NAMES.map((n) => (n === 'mcp' ? { ...on(n), configured: false, effective: false } : on(n))))))).toBe(true)
    expect(mcpInactive(switchLines(undefined))).toBe(true)
  })
})

describe('clearOutcomeText -- what clearing returns to, never beyond the configuration', () => {
  const cases: { name: string; sw: PlatformSwitch; all?: PlatformSwitch[]; want: string }[] = [
    { name: 'configured: back on', sw: turnedOff('ingress_slack'), want: 'Clearing turns Slack ingress back on.' },
    { name: 'off in configuration: stays off', sw: turnedOff('ingress_slack', { configured: false }), want: 'Slack ingress stays off: it is off in configuration, and turning it on is a deployment change.' },
    { name: 'implied off: stays off', sw: turnedOff('ingress_github', { impliedOffBy: 'outbound_github' }), want: 'GitHub ingress stays off: GitHub outbound is off.' },
    {
      name: 'GitHub outbound brings GitHub ingress back with it',
      sw: turnedOff('outbound_github'),
      all: [turnedOff('outbound_github'), { ...on('ingress_github'), effective: false, impliedOffBy: 'outbound_github' }],
      want: 'Clearing turns GitHub outbound back on. GitHub ingress comes back with it.',
    },
    {
      name: 'GitHub outbound does not bring back an ingress with its own off',
      sw: turnedOff('outbound_github'),
      all: [turnedOff('outbound_github'), turnedOff('ingress_github', { impliedOffBy: 'outbound_github' })],
      want: 'Clearing turns GitHub outbound back on.',
    },
    {
      name: 'GitHub outbound does not bring back an ingress off in configuration',
      sw: turnedOff('outbound_github'),
      all: [turnedOff('outbound_github'), { ...on('ingress_github'), configured: false, effective: false, impliedOffBy: 'outbound_github' }],
      want: 'Clearing turns GitHub outbound back on.',
    },
    {
      name: 'GitHub outbound off in configuration brings nothing back',
      sw: turnedOff('outbound_github', { configured: false }),
      all: [turnedOff('outbound_github', { configured: false }), { ...on('ingress_github'), effective: false, impliedOffBy: 'outbound_github' }],
      want: 'GitHub outbound stays off: it is off in configuration, and turning it on is a deployment change.',
    },
  ]
  for (const c of cases) {
    it(c.name, () => {
      expect(clearOutcomeText(c.sw, c.all ?? [c.sw])).toBe(c.want)
    })
  }
})

describe('turnOffEffectText -- what Turn off does, said before it is confirmed', () => {
  it('names the surface, and GitHub ingress with GitHub outbound', () => {
    expect(turnOffEffectText('ingress_slack')).toBe('Slack ingress stops at once, on every replica, as if the deployment had it off, until an administrator clears it.')
    expect(turnOffEffectText('outbound_github')).toContain('GitHub ingress turns off with it.')
    expect(turnOffEffectText('ingress_github')).not.toContain('turns off with it')
  })
})

describe('reasonProblem -- a reason is sendable only within the server\'s bounds', () => {
  const cases: { name: string; reason: string; ok: boolean }[] = [
    { name: 'empty', reason: '', ok: false },
    { name: 'blank', reason: ' \n\t ', ok: false },
    { name: 'one character', reason: 'x', ok: true },
    { name: '500 characters, padded', reason: `  ${'x'.repeat(500)}  `, ok: true },
    { name: '501 characters', reason: 'x'.repeat(501), ok: false },
    // The server counts runes: 500 characters outside the BMP are 1000
    // UTF-16 units, and still within the bound.
    { name: '500 astral characters', reason: '\u{1D11E}'.repeat(500), ok: true },
    { name: '501 astral characters', reason: '\u{1D11E}'.repeat(501), ok: false },
    { name: 'a NUL character', reason: 'a\u0000b', ok: false },
  ]
  for (const c of cases) {
    it(`${c.name}: ${c.ok ? 'sendable' : 'refused'}`, () => {
      expect(reasonProblem(c.reason) === null).toBe(c.ok)
    })
  }
})
