// platformSwitchesPanel.test.tsx -- Settings → General's platform switches
// card (PlatformSwitchesPanel.tsx, technical plan §40.2's amendment),
// rendered whole: every role sees every switch in its state, only an
// administrator is offered Turn off (on a line that is on) and Clear (on a
// line an administrator turned off), each behind a confirmation, and each
// button, clicked, sends exactly its request.
//
// # Clicks without a DOM
//
// The suite runs in plain Node (vitest.config.ts), as connectedAppsWiring.
// test.tsx does: drive() renders a Driver whose render calls the card and
// every component in it inline, so the card's hooks -- its query, its two
// mutations, its open confirmation and its reason -- are the Driver's own.
// Each step clicks a button's real onClick, or types into the reason
// field through its real onChange, during a render; React then renders
// the Driver again, and the next step acts in that render. A click on a
// button that sends a request runs the real mutation, through the real
// endpoint helper, to a stubbed fetch.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { isValidElement, useState, type ReactElement, type ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactQuery from '@tanstack/react-query'

import type { PlatformSwitch, PlatformSwitches } from '@narvi/contracts/rest-dtos'

import { ApiError } from '../../api/http'
import { decisionInboxQueryKeys, platformSwitchQueryKeys } from '../../api/queryKeys'
import { PlatformSwitchLine, PlatformSwitchesPanel } from '../PlatformSwitchesPanel'
import { switchLines } from '../platformSwitchesFormat'
import { formatLocalDateTime } from '../localTime'

// A result the next useQuery reports instead of its own, when set: a
// failed read never happens in a synchronous render.
const hooks = vi.hoisted(() => ({ forcedQuery: undefined as object | undefined }))

vi.mock('@tanstack/react-query', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactQuery>()
  const useQuery = ((...args: Parameters<typeof actual.useQuery>) => {
    const result = actual.useQuery(...args)
    return hooks.forcedQuery === undefined ? result : { ...result, ...hooks.forcedQuery }
  }) as typeof actual.useQuery
  return { ...actual, useQuery }
})

afterEach(() => {
  hooks.forcedQuery = undefined
  vi.unstubAllGlobals()
})

const KEY = platformSwitchQueryKeys.list()
const INBOX = decisionInboxQueryKeys.list()
const NAMES: PlatformSwitch['name'][] = ['ingress_slack', 'ingress_linear', 'ingress_github', 'outbound_github', 'mcp', 'mcp_cimd', 'mcp_dcr']
const LABELS: Record<PlatformSwitch['name'], string> = {
  ingress_slack: 'Slack ingress',
  ingress_linear: 'Linear ingress',
  ingress_github: 'GitHub ingress',
  outbound_github: 'GitHub outbound',
  mcp: 'MCP surface',
  mcp_cimd: 'Client metadata documents',
  mcp_dcr: 'Dynamic registration',
}
const ROLES = ['admin', 'maintainer', 'member', 'viewer', undefined] as const

function on(name: PlatformSwitch['name']): PlatformSwitch {
  return { name, configured: true, turnedOff: false, effective: true, impliedOffBy: null, turnedOffAt: null, turnedOffByUserId: null, turnedOffByDisplayName: null, reason: null }
}

function configOff(name: PlatformSwitch['name']): PlatformSwitch {
  return { ...on(name), configured: false, effective: false }
}

function turnedOff(name: PlatformSwitch['name'], overrides: Partial<PlatformSwitch> = {}): PlatformSwitch {
  return {
    ...on(name),
    turnedOff: true,
    effective: false,
    turnedOffAt: '2026-12-04T09:30:00Z',
    turnedOffByUserId: '7d1f2a3b-4c5d-4e6f-8a7b-9c0d1e2f3a4b',
    turnedOffByDisplayName: 'Ada Admin',
    reason: `incident on ${name}`,
    ...overrides,
  }
}

function all(make: (name: PlatformSwitch['name']) => PlatformSwitch): PlatformSwitches {
  return { switches: NAMES.map(make) }
}

// One list with every state a line can show: Slack on, Linear off in
// configuration, GitHub outbound turned off (so GitHub ingress implied
// off), the MCP surface turned off while its configuration has it off too,
// client metadata documents on (under an inactive MCP surface), dynamic
// registration off in configuration.
function mixed(): PlatformSwitches {
  return {
    switches: [
      on('ingress_slack'),
      configOff('ingress_linear'),
      { ...on('ingress_github'), effective: false, impliedOffBy: 'outbound_github' },
      turnedOff('outbound_github'),
      turnedOff('mcp', { configured: false }),
      on('mcp_cimd'),
      configOff('mcp_dcr'),
    ],
  }
}

// -- Rendering without a DOM --

type HostProps = {
  onClick?: () => void
  onChange?: (event: { target: { value: string } }) => void
  disabled?: boolean
  className?: string
  id?: string
  value?: string
}
type Host = { tag: string; props: HostProps; children: Resolved[] }
type Resolved = string | Host

// resolve calls every function component in node inline, down to host
// elements; called during the Driver's render, their hooks are its own.
function resolve(node: ReactNode): Resolved[] {
  if (node === null || node === undefined || typeof node === 'boolean') return []
  if (typeof node === 'string' || typeof node === 'number' || typeof node === 'bigint') return [String(node)]
  if (Array.isArray(node)) return node.flatMap((child: ReactNode) => resolve(child))
  if (!isValidElement(node)) throw new Error('resolve: a node that is neither text, a list nor an element')
  const { type, props } = node as ReactElement<Record<string, unknown> & { children?: ReactNode }>
  if (typeof type === 'function') return resolve((type as (p: typeof props) => ReactNode)(props))
  if (typeof type === 'string') return [{ tag: type, props: props as HostProps, children: resolve(props.children) }]
  return resolve(props.children) // a fragment
}

function textOf(node: Resolved): string {
  return typeof node === 'string' ? node : node.children.map(textOf).join('')
}

function hostsIn(nodes: Resolved[], match: (h: Host) => boolean): Host[] {
  return nodes.flatMap((n) => (typeof n === 'string' ? [] : [...(match(n) ? [n] : []), ...hostsIn(n.children, match)]))
}

// rowOf is the one line whose name, in bold, is label.
function rowOf(tree: Resolved[], label: string): Host {
  const rows = hostsIn(tree, (h) => h.props.className === 'tplrow').filter((r) => textOf(hostsIn([r], (h) => h.tag === 'b')[0] ?? '') === label)
  const [row] = rows
  if (row === undefined || rows.length !== 1) throw new Error(`expected one line named "${label}", found ${rows.length}`)
  return row
}

// buttonsOf is each button in node, as "label" or "label (disabled)".
function buttonsOf(node: Host | Resolved[]): string[] {
  return hostsIn(Array.isArray(node) ? node : [node], (h) => h.tag === 'button').map((b) => `${textOf(b)}${b.props.disabled === true ? ' (disabled)' : ''}`)
}

// A step: a click on the one button so labelled in the line named `row`,
// or typing `type` into that line's reason field.
type Step = { row: string; click: string } | { row: string; type: string }

function act(tree: Resolved[], step: Step): void {
  const row = rowOf(tree, step.row)
  if ('type' in step) {
    const [field] = hostsIn([row], (h) => h.tag === 'textarea')
    if (field?.props.onChange === undefined) throw new Error(`no reason field in "${step.row}"`)
    field.props.onChange({ target: { value: step.type } })
    return
  }
  const buttons = hostsIn([row], (h) => h.tag === 'button' && textOf(h) === step.click)
  const [button] = buttons
  if (button === undefined || buttons.length !== 1) throw new Error(`no single "${step.click}" in "${step.row}"; it offers ${JSON.stringify(buttonsOf(row))}`)
  if (button.props.disabled === true || button.props.onClick === undefined) throw new Error(`"${step.click}" in "${step.row}" cannot be clicked`)
  button.props.onClick()
}

type Run = { applied: number; last: Resolved[] }

// rendered records a render in run, and returns the step to take in it.
function rendered(run: Run, tree: Resolved[], steps: readonly Step[]): Step | undefined {
  run.last = tree
  const step = steps[run.applied]
  if (step !== undefined) run.applied += 1
  return step
}

function Driver({ role, steps, run }: { role: string | undefined; steps: readonly Step[]; run: Run }) {
  const [, rerender] = useState(0)
  const tree = resolve(<PlatformSwitchesPanel role={role} />)
  const step = rendered(run, tree, steps)
  if (step !== undefined) {
    act(tree, step)
    rerender((n) => n + 1)
  }
  return null
}

// drive renders the card for role over a cache holding data, takes each
// step in turn, one per render, and returns the render after the last.
function drive(role: string | undefined, data: PlatformSwitches | undefined, steps: readonly Step[] = []) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  if (data !== undefined) client.setQueryData(KEY, data)
  client.setQueryData(INBOX, { items: [] })
  const run: Run = { applied: 0, last: [] }
  renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <Driver role={role} steps={steps} run={run} />
    </QueryClientProvider>,
  )
  expect(run.applied).toBe(steps.length)
  return { client, tree: run.last, text: run.last.map(textOf).join('') }
}

type Call = { url: string; method: string; body?: unknown }

// stubFetch records every request -- path, method, JSON body -- and answers
// each with answer: a status and a body.
function stubFetch(answer: { status: number; body: unknown }): Call[] {
  const calls: Call[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init?: RequestInit) => {
      calls.push({ url: String(url), method: init?.method ?? 'GET', ...(typeof init?.body === 'string' ? { body: JSON.parse(init.body) as unknown } : {}) })
      return new Response(JSON.stringify(answer.body), { status: answer.status, headers: { 'content-type': 'application/json' } })
    }),
  )
  return calls
}

async function settled(client: QueryClient): Promise<void> {
  await vi.waitFor(() => expect(client.isMutating()).toBe(0), { interval: 1 })
}

// -- States and roles --

describe('PlatformSwitchesPanel -- every line in its state, for every role', () => {
  for (const role of ROLES) {
    it(`a ${role ?? 'not yet known'} role sees every switch in its state`, () => {
      const { tree, text } = drive(role, mixed())
      const chip = (label: string) => textOf(hostsIn([rowOf(tree, label)], (h) => (h.props.className ?? '').startsWith('chip '))[0] ?? '')
      expect(chip('Slack ingress')).toBe('On')
      expect(chip('Linear ingress')).toBe('Off in configuration')
      expect(chip('GitHub ingress')).toBe('Off: GitHub outbound is off')
      expect(chip('GitHub outbound')).toBe('Off')
      expect(textOf(rowOf(tree, 'GitHub outbound'))).toContain(`since ${formatLocalDateTime('2026-12-04T09:30:00Z')} by Ada Admin: incident on outbound_github`)
      expect(textOf(rowOf(tree, 'MCP surface'))).toContain('incident on mcp (also off in configuration)')
      expect(chip('Client metadata documents')).toBe('On')
      expect(textOf(rowOf(tree, 'Client metadata documents'))).toContain('inactive while the MCP surface is off')
      expect(chip('Dynamic registration')).toBe('Off in configuration')
      expect(text).toContain('Turning a surface on beyond its configuration is a deployment change')
      expect(text.includes('Admin only.')).toBe(role !== 'admin')
    })
  }

  it('an admin is offered Turn off on a line that is on, Clear on a line turned off, and nothing on any other line', () => {
    const { tree } = drive('admin', mixed())
    const offered = Object.fromEntries(Object.values(LABELS).map((label) => [label, buttonsOf(rowOf(tree, label))]))
    expect(offered).toEqual({
      'Slack ingress': ['Turn off'],
      'Linear ingress': [],
      'GitHub ingress': [],
      'GitHub outbound': ['Clear'],
      'MCP surface': ['Clear'],
      'Client metadata documents': ['Turn off'],
      'Dynamic registration': [],
    })
  })

  for (const role of ROLES.filter((r) => r !== 'admin')) {
    for (const [name, data] of [['all on', all(on)], ['all turned off', all((n) => turnedOff(n))], ['mixed', mixed()]] as const) {
      it(`a ${role ?? 'not yet known'} role is offered no button (${name})`, () => {
        expect(buttonsOf(drive(role, data).tree)).toEqual([])
      })
    }
  }

  it('the mechanisms are not inactive while the MCP surface is on', () => {
    expect(drive('admin', all(on)).text).not.toContain('inactive while the MCP surface is off')
  })

  it('a failed read says so, reads every line off, never on, and offers no button', () => {
    hooks.forcedQuery = { status: 'error', fetchStatus: 'idle', isPending: false, isError: true, isSuccess: false, data: undefined, error: new ApiError(500, 'internal error', null) }
    const { tree, text } = drive('admin', all(on))
    expect(text).toContain('The switches could not be read. Whenever the server cannot read them, it reads every surface below as off.')
    for (const label of Object.values(LABELS)) {
      expect(textOf(rowOf(tree, label))).toContain('Off: could not be read')
    }
    expect(text).not.toMatch(/\bOn\b/)
    expect(buttonsOf(tree)).toEqual([])
  })

  it('while loading, shows no line and no button', () => {
    const { tree, text } = drive('admin', undefined)
    expect(text).toContain('Loading…')
    expect(hostsIn(tree, (h) => h.props.className === 'tplrow')).toEqual([])
  })

  it('an adversarial reason and display name stay text, never markup', () => {
    const data = all((n) => (n === 'ingress_slack' ? turnedOff(n, { reason: '<script>alert(1)</script>', turnedOffByDisplayName: '<img src=x onerror=alert(1)>' }) : on(n)))
    const [line] = switchLines(data)
    const html = renderToStaticMarkup(<PlatformSwitchLine line={line!} inactive={false} />)
    expect(html).not.toContain('<script>')
    expect(html).not.toContain('<img')
    expect(html).toContain('&lt;script&gt;')
  })
})

// -- Confirmations --

describe('PlatformSwitchesPanel -- Turn off asks for a reason, Clear says what clearing returns to', () => {
  it('Turn off opens a form naming its effect, its confirm button disabled until a reason is given', () => {
    const { tree } = drive('admin', all(on), [{ row: 'GitHub outbound', click: 'Turn off' }])
    const row = rowOf(tree, 'GitHub outbound')
    expect(textOf(row)).toContain('GitHub outbound stops at once, on every replica, as if the deployment had it off, until an administrator clears it. GitHub ingress turns off with it.')
    expect(textOf(row)).toContain('Reason (required, at most 500 characters)')
    expect(buttonsOf(row)).toEqual(['Turn off GitHub outbound (disabled)', 'Cancel'])
    // Only the line clicked opens.
    expect(buttonsOf(rowOf(tree, 'Slack ingress'))).toEqual(['Turn off'])
  })

  const reasons: { name: string; reason: string; problem: string | null }[] = [
    { name: 'blank', reason: '   ', problem: 'Give a reason.' },
    { name: 'over 500 characters', reason: 'x'.repeat(501), problem: 'The reason is longer than 500 characters.' },
    { name: 'a NUL character', reason: 'a\u0000b', problem: 'The reason cannot contain a NUL character.' },
    { name: 'within the bounds', reason: '  a webhook storm  ', problem: null },
  ]
  for (const r of reasons) {
    it(`a reason ${r.name}: ${r.problem === null ? 'can be sent' : 'cannot be sent, and says why'}`, () => {
      const { tree } = drive('admin', all(on), [
        { row: 'Slack ingress', click: 'Turn off' },
        { row: 'Slack ingress', type: r.reason },
      ])
      const row = rowOf(tree, 'Slack ingress')
      expect(buttonsOf(row)).toEqual([r.problem === null ? 'Turn off Slack ingress' : 'Turn off Slack ingress (disabled)', 'Cancel'])
      const alerts = hostsIn([row], (h) => h.tag === 'p' && (h.props as { role?: string }).role === 'alert').map(textOf)
      expect(alerts).toEqual(r.problem === null ? [] : [r.problem])
    })
  }

  const outcomes: { name: string; data: PlatformSwitches; row: string; want: string }[] = [
    { name: 'back on', data: all((n) => turnedOff(n)), row: 'Slack ingress', want: 'Clearing turns Slack ingress back on.' },
    { name: 'stays off: configuration', data: all((n) => turnedOff(n, { configured: false })), row: 'Slack ingress', want: 'Slack ingress stays off: it is off in configuration, and turning it on is a deployment change.' },
    {
      name: 'stays off: GitHub outbound',
      data: all((n) => turnedOff(n, n === 'ingress_github' ? { impliedOffBy: 'outbound_github' } : {})),
      row: 'GitHub ingress',
      want: 'GitHub ingress stays off: GitHub outbound is off.',
    },
    { name: 'GitHub ingress comes back with GitHub outbound', data: mixed(), row: 'GitHub outbound', want: 'Clearing turns GitHub outbound back on. GitHub ingress comes back with it.' },
  ]
  for (const o of outcomes) {
    it(`Clear asks for confirmation, naming what clearing returns to (${o.name})`, () => {
      const { tree } = drive('admin', o.data, [{ row: o.row, click: 'Clear' }])
      const row = rowOf(tree, o.row)
      expect(textOf(row)).toContain(o.want)
      expect(buttonsOf(row)).toEqual(['Confirm clear', 'Cancel'])
    })
  }

  for (const [action, data] of [['Turn off', all(on)], ['Clear', all((n) => turnedOff(n))]] as const) {
    it(`Cancel closes ${action}'s confirmation and sends nothing`, async () => {
      const calls = stubFetch({ status: 200, body: data })
      const { client, tree } = drive('admin', data, [
        { row: 'Linear ingress', click: action },
        { row: 'Linear ingress', click: 'Cancel' },
      ])
      expect(buttonsOf(rowOf(tree, 'Linear ingress'))).toEqual([action])
      await settled(client)
      expect(calls).toEqual([])
    })
  }
})

// -- Each button, clicked through to its request --

describe('PlatformSwitchesPanel -- each button, clicked, sends exactly its request', () => {
  for (const name of NAMES) {
    it(`Turn off, a reason, then "Turn off ${LABELS[name]}" sends POST .../${name}/off with the trimmed reason, and writes the answer into the cache`, async () => {
      const answer = all((n) => (n === name ? turnedOff(n) : on(n)))
      const calls = stubFetch({ status: 200, body: answer })
      const { client, tree } = drive('admin', all(on), [
        { row: LABELS[name], click: 'Turn off' },
        { row: LABELS[name], type: '  a webhook storm  ' },
        { row: LABELS[name], click: `Turn off ${LABELS[name]}` },
      ])
      // In flight: the line's button says so, and every action is locked.
      expect(buttonsOf(rowOf(tree, LABELS[name]))).toEqual(['Turning off… (disabled)', 'Cancel (disabled)'])
      expect(buttonsOf(tree).filter((b) => b === 'Turn off')).toEqual([])
      await settled(client)
      expect(calls).toEqual([{ url: `/api/platform-switches/${name}/off`, method: 'POST', body: { reason: 'a webhook storm' } }])
      expect(client.getQueryData(KEY)).toEqual(answer)
      expect(client.getQueryState(INBOX)?.isInvalidated).toBe(true)
    })

    it(`Clear, then "Confirm clear", sends POST .../${name}/clear with no body, and writes the answer into the cache`, async () => {
      const answer = all((n) => (n === name ? on(n) : turnedOff(n)))
      const calls = stubFetch({ status: 200, body: answer })
      const { client, tree } = drive('admin', all((n) => turnedOff(n)), [
        { row: LABELS[name], click: 'Clear' },
        { row: LABELS[name], click: 'Confirm clear' },
      ])
      expect(buttonsOf(rowOf(tree, LABELS[name]))).toEqual(['Clearing… (disabled)', 'Cancel (disabled)'])
      await settled(client)
      expect(calls).toEqual([{ url: `/api/platform-switches/${name}/clear`, method: 'POST' }])
      expect(client.getQueryData(KEY)).toEqual(answer)
      expect(client.getQueryState(INBOX)?.isInvalidated).toBe(true)
    })
  }

  for (const [action, steps, data] of [
    ['Turn off', [{ row: 'Slack ingress', click: 'Turn off' }, { row: 'Slack ingress', type: 'why' }, { row: 'Slack ingress', click: 'Turn off Slack ingress' }], all(on)],
    ['Clear', [{ row: 'Slack ingress', click: 'Clear' }, { row: 'Slack ingress', click: 'Confirm clear' }], all((n) => turnedOff(n))],
  ] as const) {
    it(`${action} refused with 409 marks the cached list stale, to be read again`, async () => {
      stubFetch({ status: 409, body: { error: 'another administrator acted first' } })
      const { client } = drive('admin', data, steps)
      await settled(client)
      expect(client.getQueryState(KEY)?.isInvalidated).toBe(true)
      expect(client.getQueryData(KEY)).toEqual(data)
    })

    it(`${action} failing otherwise leaves the cached list as it is`, async () => {
      stubFetch({ status: 500, body: { error: 'internal error' } })
      const { client } = drive('admin', data, steps)
      await settled(client)
      expect(client.getQueryState(KEY)?.isInvalidated).toBe(false)
      expect(client.getQueryData(KEY)).toEqual(data)
    })
  }
})
