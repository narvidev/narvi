// routerChip.test.tsx -- the model router's chip and its detail as the
// Session view draws them (technical plan §50.7; mockups decision 87):
// where the chip sits, what the detail reads and says when it could not,
// who may label a session, and what a label sends, keeps and shows when it
// is refused. The words themselves are routerFormat.test.ts's.
//
// Plain Node: renders are static, and the interactions mount a probe with
// react-dom's client renderer (fixtures/headless.tsx).
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

vi.hoisted(() => {
  const g = globalThis as { window?: object }
  g.window ??= { addEventListener() {}, removeEventListener() {} }
})

import { act, useEffect, type ReactNode } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { notifyManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'

import type * as Endpoints from '../../api/endpoints'
import type { Session, SessionRoutingDecision } from '@narvi/contracts/rest-dtos'
import { getModelRouter, labelModelRouterSession } from '../../api/endpoints'
import { ApiError } from '../../api/http'
import { modelRouterQueryKeys, sessionQueryKeys } from '../../api/queryKeys'
import { buildCostRollup } from '../costRollup'
import { RouterChip, RouterDetailBody } from '../RouterChip'
import type { RoutedTurns } from '../routerFormat'
import { SessionHeader } from '../SessionHeader'
import { READING_STATUS_CHIP } from '../sessionStatus'
import { buildTimelineModel } from '../timelineModel'
import { buttonNamed, click, headlessContainer, nodesIn, resolve, textOf, type Host, type Resolved } from './fixtures/headless'
import { modelRouter, routing, turnThat, VERSION } from './fixtures/routing'

vi.mock('../../api/endpoints', async (importOriginal) => {
  const actual = await importOriginal<typeof Endpoints>()
  return { ...actual, getModelRouter: vi.fn(), labelModelRouterSession: vi.fn() }
})

const SESSION = 'sess-routed'
const UNREAD = 'couldn’t read its limits'
const ON_PICK: RoutedTurns = { state: 'answered', turns: [turnThat.ranThePick()], truncated: false }

function session(decision?: SessionRoutingDecision | null): Session {
  return {
    id: SESSION,
    title: 'Split the ledger rounding helper',
    status: 'completed',
    failureReason: null,
    archived: false,
    spawnSource: 'web',
    createdBy: null,
    createdAt: '2026-12-23T09:00:00Z',
    updatedAt: '2026-12-23T09:00:00Z',
    repos: [{ name: 'acme/payroll', url: 'https://github.example/acme/payroll', branch: 'agent/rounding' }],
    sandboxStatus: null,
    buildModelId: null,
    buildEffort: null,
    runtime: 'pi',
    ...(decision === undefined ? {} : { routing: decision }),
  }
}

let client: QueryClient
beforeEach(() => {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
})

const provided = (node: ReactNode) => <QueryClientProvider client={client}>{node}</QueryClientProvider>

describe('the chip in the header', () => {
  const header = (decision?: SessionRoutingDecision | null, turns: RoutedTurns = ON_PICK) =>
    renderToStaticMarkup(provided(<SessionHeader chip={READING_STATUS_CHIP} session={session(decision)} model={buildTimelineModel([])} cost={buildCostRollup([])} participants={[]} turns={turns} />))

  it('closes the header line, a closed button with its model apart from its level', () => {
    expect(header(routing())).toMatch(
      /<button type="button" class="chip rchip ink" aria-expanded="false"><span class="dot"><\/span>Routed · M<span class="rm">· claude-sonnet-5 medium<\/span><\/button><\/div><\/header>$/,
    )
  })

  it('keeps "not turn 1" out of what a phone drops', () => {
    expect(header(routing(), { state: 'answered', turns: [turnThat.namedItsModel()], truncated: false })).toContain('Routed · M<span>· not turn 1</span></button>')
  })

  it('opens nothing while the request is rated', () => {
    const html = header(routing({ reason: null, level: null, calibrated: null }))
    expect(html).toContain('<span class="chip neutral"><span class="dot"></span>Router · rating the request</span>')
    expect(html).not.toContain('<button')
  })

  it.each<[string, SessionRoutingDecision | null | undefined]>([
    ['never considered', null],
    ['absent from the read', undefined],
    ['not routed', routing({ reason: 'child_session', level: null, calibrated: null })],
  ])('shows none: %s', (_name, decision) => {
    expect(header(decision)).not.toContain('Rout')
  })

  it('draws a model id as text, never markup', () => {
    const html = header(routing({ pickModel: 'anthropic/<img src=x>' }))
    expect(html).toContain('&lt;img src=x&gt; medium')
    expect(html).not.toContain('<img')
  })
})

describe('the detail', () => {
  function detail(decision: SessionRoutingDecision, options: { isAdmin?: boolean; router?: 'read' | 'other version' } = {}): string {
    if (options.router === 'read') client.setQueryData(modelRouterQueryKeys.detail(), modelRouter())
    if (options.router === 'other version') client.setQueryData(modelRouterQueryKeys.detail(), modelRouter('rp-000000000000'))
    return renderToStaticMarkup(provided(<RouterDetailBody sessionId={SESSION} routing={decision} turns={ON_PICK} isAdmin={options.isAdmin ?? false} onClose={() => undefined} />))
  }

  it('reads the limit of the version the session was decided under', () => {
    const html = detail(routing(), { router: 'read' })
    expect(html).toContain('This version stops at M when that is 25.5% or less.')
    expect(html).toContain(`<span class="num">${VERSION}</span>`)
    expect(html).not.toContain(UNREAD)
  })

  it('leaves the limit out and says so when the read holds no such version', () => {
    const html = detail(routing(), { router: 'other version' })
    expect(html).toContain('11% chance that it is harder than M.')
    expect(html).not.toContain('This version stops')
    expect(html).toContain(UNREAD)
  })

  it('says nothing of the limit while it is being read, nor where no chance is drawn', () => {
    expect(detail(routing())).not.toContain(UNREAD)
    expect(detail(routing({ reason: 'rating_failed', calibrated: null, rated: false }), { router: 'other version' })).not.toContain(UNREAD)
  })

  it('gives the chances to a screen reader in one sentence', () => {
    expect(detail(routing())).toContain('role="img" aria-label="Chance of each level: XS 1%, S 20%, M 68%, L 9%, XL 2%"')
  })

  // MUTATION TEST: drop isAdmin, or routing.rated, from the condition the
  // label is drawn under, and re-run.
  it.each<[string, SessionRoutingDecision, boolean, boolean]>([
    ['an administrator, a rated session', routing(), true, true],
    ['an administrator, a rating that came late', routing({ reason: 'rating_late', late: true, calibrated: null }), true, true],
    ['an administrator, a rater that stated nothing', routing({ reason: 'rating_failed', calibrated: null, rated: false }), true, false],
    ['any other role', routing(), false, false],
  ])('offers the label to %s: %s', (_name, decision, isAdmin, offered) => {
    expect(detail(decision, { isAdmin }).includes('How hard was it really?')).toBe(offered)
  })

  it('tells anyone else the label on record as a fact', () => {
    expect(detail(routing({ label: 'S' }))).toContain('Labelled S by an administrator.')
    expect(detail(routing())).not.toContain('Labelled')
  })
})

describe('opening, closing and labelling', () => {
  const host = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean; window?: object }
  let root: Root
  const drawn: { tree: Resolved[] } = { tree: [] }

  beforeEach(() => {
    vi.useFakeTimers()
    notifyManager.setScheduler((cb) => setTimeout(cb, 0))
    const { container, view } = headlessContainer()
    host.IS_REACT_ACT_ENVIRONMENT = true
    host.window = view
    root = createRoot(container)
    vi.mocked(getModelRouter).mockReset().mockResolvedValue(modelRouter())
    vi.mocked(labelModelRouterSession).mockReset()
  })
  afterEach(async () => {
    await act(async () => root.unmount())
    client.clear()
    delete host.window
    delete host.IS_REACT_ACT_ENVIRONMENT
    vi.useRealTimers()
  })

  async function settle(): Promise<void> {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0)
    })
  }
  async function mount(Probe: () => null): Promise<void> {
    await act(async () => root.render(provided(<Probe />)))
    await settle()
  }
  async function press(node: Host): Promise<void> {
    await act(async () => click(node))
    await settle()
  }
  const chip = () => nodesIn(drawn.tree, 'button').find((b) => String(b.props.className).includes('rchip')) as Host
  const section = () => nodesIn(drawn.tree, 'section')[0]

  it('opens the detail it controls; Escape, Close and the chip each close it', async () => {
    const body: { onClose?: () => void } = {}
    await mount(function ChipProbe() {
      const tree = resolve(<RouterChip sessionId={SESSION} routing={routing()} turns={ON_PICK} isAdmin={false} />, new Set(['RouterDetailBody']))
      useEffect(() => {
        drawn.tree = tree
        body.onClose = nodesIn(tree, 'RouterDetailBody')[0]?.props.onClose as (() => void) | undefined
      })
      return null
    })
    expect(section()).toBeUndefined()

    await press(chip())
    expect(chip().props['aria-expanded']).toBe(true)
    expect(section()?.props.id).toBe(chip().props['aria-controls'])

    const onKeyDown = section()?.props.onKeyDown as (e: { key: string }) => void
    await act(async () => onKeyDown({ key: 'a' }))
    expect(section()).toBeDefined()
    await act(async () => onKeyDown({ key: 'Escape' }))
    expect(section()).toBeUndefined()

    await press(chip())
    await act(async () => body.onClose?.())
    expect(section()).toBeUndefined()

    await press(chip())
    await press(chip())
    expect(section()).toBeUndefined()
    expect(chip().props['aria-expanded']).toBe(false)
  })

  /** The label as the route feeds it: the decision read back from the session's cache. */
  async function mountLabel(decision: SessionRoutingDecision): Promise<void> {
    client.setQueryData<Session>(sessionQueryKeys.detail(SESSION), session(decision))
    await mount(function LabelProbe() {
      const held = client.getQueryData<Session>(sessionQueryKeys.detail(SESSION))?.routing ?? decision
      const tree = resolve(<RouterDetailBody sessionId={SESSION} routing={held} turns={ON_PICK} isAdmin onClose={() => undefined} />)
      useEffect(() => {
        drawn.tree = tree
      })
      return null
    })
  }
  const pressed = () => nodesIn(drawn.tree, 'button').filter((b) => b.props['aria-pressed'] === true).map(textOf)
  const said = (role: string) => nodesIn(drawn.tree, 'p').filter((p) => p.props.role === role).map(textOf)
  const NOTE = 'Your label changes no turn. It tells the readout whether the router was right.'

  it('sends the level, shows it while it saves, and keeps the answer in the session', async () => {
    let answer!: (d: SessionRoutingDecision) => void
    vi.mocked(labelModelRouterSession).mockReturnValue(new Promise((r) => (answer = r)))
    await mountLabel(routing())
    expect([pressed(), said('status')]).toEqual([[], [NOTE]])

    await press(buttonNamed(drawn.tree, 'S'))
    expect([pressed(), said('status')]).toEqual([['S'], ['Saving S…']])
    // A second press waits for the first: one write at a time.
    await press(buttonNamed(drawn.tree, 'L'))
    expect(vi.mocked(labelModelRouterSession).mock.calls).toEqual([[SESSION, { level: 'S' }]])

    await act(async () => answer(routing({ label: 'S' })))
    await settle()
    expect(client.getQueryData<Session>(sessionQueryKeys.detail(SESSION))?.routing?.label).toBe('S')
    expect([pressed(), said('status')]).toEqual([['S'], [`Saved. ${NOTE}`]])
  })

  it('sends nothing for the label already on record', async () => {
    await mountLabel(routing({ label: 'S' }))
    await press(buttonNamed(drawn.tree, 'S'))
    expect(labelModelRouterSession).not.toHaveBeenCalled()
  })

  // MUTATION TEST: keep the pressed level at save.variables whatever the
  // write's end, and re-run -- a refused label reads as the one on record.
  it.each<[string, unknown, SessionRoutingDecision['label'], string]>([
    ['refused, in the server’s words', new ApiError(409, 'the model router has no stated distribution for this session to label', null), 'S', 'the model router has no stated distribution for this session to label'],
    ['an error of the server’s own', new ApiError(500, 'internal error', null), 'S', 'Couldn’t save the label. S is still the one on record.'],
    ['not sent', new TypeError('Failed to fetch'), null, 'Couldn’t save the label. None is on record.'],
  ])('a label that was not saved leaves the one on record pressed: %s', async (_name, error, label, alert) => {
    vi.mocked(labelModelRouterSession).mockRejectedValue(error)
    await mountLabel(routing({ label }))
    await press(buttonNamed(drawn.tree, 'M'))
    expect(pressed()).toEqual(label === null ? [] : [label])
    expect([said('alert'), said('status')]).toEqual([[alert], [NOTE]])
    // It may have been written all the same: the session is read again.
    expect(client.getQueryState(sessionQueryKeys.detail(SESSION))?.isInvalidated).toBe(true)
  })

  it('leaves the limit out and says so when the router could not be read', async () => {
    vi.mocked(getModelRouter).mockRejectedValue(new ApiError(500, 'internal error', null))
    await mountLabel(routing())
    const text = drawn.tree.map(textOf).join('')
    expect(text).toContain('11% chance that it is harder than M.')
    expect(text).not.toContain('This version stops')
    expect(text).toContain(UNREAD)
  })

  it('says a late rating can still be labelled', async () => {
    await mountLabel(routing({ reason: 'rating_late', late: true, calibrated: null }))
    expect(said('status')).toEqual(['Its rating still came, so it can be labelled.'])
  })
})
