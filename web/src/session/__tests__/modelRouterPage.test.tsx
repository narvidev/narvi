// modelRouterPage.test.tsx -- the model router's page (technical plan §50.7;
// mockups decisions 84 to 86): who is offered its writes, what each sends
// and when it asks first, where a refusal shows, and what each part says
// when it could not be read. The sentences are modelRouterFormat.test.ts's.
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
import type { ModelRouter } from '@narvi/contracts/rest-dtos'
import { activateModelRouterVersion, createModelRouterVersion, getModelRouter, getModelRouterReadout, setModelRouterMode } from '../../api/endpoints'
import { ApiError } from '../../api/http'
import { modelRouterQueryKeys } from '../../api/queryKeys'
import { ModelRouterPage, ParametersCard, TriggerCard } from '../ModelRouterPanel'
import { ActivateVersion } from '../ModelRouterParts'
import { Comparison, ModelRouterReadoutPanel, Readout } from '../ModelRouterReadoutPanel'
import { VersionFields } from '../ModelRouterVersionForm'
import { isSettingsPage } from '../settingsTabs'
import { buttonNamed, click, headlessContainer, nodesIn, resolve, textOf, type Host, type Resolved } from './fixtures/headless'
import { CHOICES, PARAMETERS, readout, replay, router, SECOND, version } from './fixtures/modelRouter'

vi.mock('../../api/endpoints', async (importOriginal) => {
  const actual = await importOriginal<typeof Endpoints>()
  return { ...actual, getModelRouter: vi.fn(), getModelRouterChoices: vi.fn(), getModelRouterReadout: vi.fn(), setModelRouterMode: vi.fn(), createModelRouterVersion: vi.fn(), activateModelRouterVersion: vi.fn() }
})

let client: QueryClient
beforeEach(() => {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
})
const provided = (node: ReactNode) => <QueryClientProvider client={client}>{node}</QueryClientProvider>
const html = (node: ReactNode) => renderToStaticMarkup(provided(node))
const buttons = (markup: string) => [...markup.matchAll(/<button[^>]*>([\s\S]*?)<\/button>/g)].map((m) => (m[1] ?? '').replace(/<[^>]*>/g, ''))
const words = (markup: string) => markup.replace(/<[^>]*>/g, '').replace(/&#x27;/g, "'").replace(/&quot;/g, '"')

describe('who is offered what', () => {
  function page(role: string | undefined, r: ModelRouter = router()): string {
    client.setQueryData(modelRouterQueryKeys.detail(), r)
    client.setQueryData(modelRouterQueryKeys.readout('v-active', null, null), readout())
    return html(<ModelRouterPage role={role} />)
  }

  // MUTATION TEST: drop isAdmin from any button's condition, and re-run.
  it.each(['maintainer', 'member', 'viewer', undefined])('%s reads all of it and is offered no write', (role) => {
    const markup = page(role)
    expect(buttons(markup)).toEqual([])
    expect(markup.match(/Admin only\./g)).toHaveLength(2)
    for (const read of ['wait for the labels', 'rp-655209c4d2a0', 'Rate how hard the work is.', 'What the labels suggest']) expect(markup).toContain(read)
  })

  it('an administrator is offered each write, and activating only what is not active', () => {
    expect(buttons(page('admin'))).toEqual(['Turn off', 'Turn on enforcing…', 'Activate', 'New from this one', 'New from this one', 'Use these factors'])
    expect(buttons(page('admin', router({ mode: 'enforcing' }))).slice(0, 2)).toEqual(['Turn off', 'Set to shadow'])
    expect(buttons(html(<ParametersCard router={router({ activeVersionId: null, versions: [] })} isAdmin />))).toEqual(['Create the first version'])
  })
})

describe('what the trigger and the versions say', () => {
  it('marks the state in force, who set it and why, or that it is the default', () => {
    const markup = html(<TriggerCard router={router()} isAdmin={false} />)
    expect(markup).toMatch(/<div class="rmode on" role="listitem" aria-current="true"><b>Shadow<\/b>/)
    expect(words(markup)).toContain('set by Mira Tanaka: “wait for the labels”')
    expect(words(html(<TriggerCard router={router({ modeChange: null })} isAdmin={false} />))).toContain('the default: nobody has changed it')
  })

  it('says a state it does not know, and marks none', () => {
    const markup = html(<TriggerCard router={router({ mode: 'canary' as ModelRouter['mode'] })} isAdmin={false} />)
    expect(markup).not.toContain('rmode on')
    expect(markup).toContain('The trigger reads “canary”.')
  })

  it('says a level left without a model, and a version without factors', () => {
    const markup = words(html(<ParametersCard router={router({ versions: [version({ parameters: { ...PARAMETERS, calibration: null } })] })} isAdmin={false} />))
    expect(markup).toContain('no model: as without the router')
    expect(markup).toContain('this version has no factors, so that is every session.')
    expect(markup).toContain('25.5%')
  })

  it('draws a reason, a note and an instruction as text, never markup', () => {
    const evil = '<img src=x>'
    const change = { changedAt: '2026-12-01T00:00:00Z', changedByUserId: null, changedByDisplayName: evil, reason: evil }
    const v = version({ note: evil, createdByDisplayName: evil, parameters: { ...PARAMETERS, rater: { ...PARAMETERS.rater, instruction: evil, model: `anthropic/${evil}` } } })
    const markup = html(<TriggerCard router={router({ modeChange: change })} isAdmin />) + html(<ParametersCard router={router({ versions: [v] })} isAdmin />)
    expect(markup).not.toContain('<img')
    expect(markup.match(/&lt;img src=x&gt;/g)?.length).toBeGreaterThanOrEqual(7)
  })
})

describe('the readout', () => {
  const read = (overrides = {}, r = router()) => html(<Readout readout={readout(overrides)} version={version()} router={r} isAdmin onCompare={() => undefined} />)

  it('says what is not known instead of drawing it', () => {
    expect(words(read())).toContain('not measured. No turn’s tokens are recorded yet to price them.')
    const none = read({ labels: { count: 0, byLevel: [] }, suggestion: { ...readout().suggestion, factors: null } })
    expect(none).not.toContain('class="lgrid"')
    expect(words(none)).toContain('Not known: no session is labelled yet.')
    expect(none).not.toContain('What the labels suggest')
  })

  it('says beside what it cuts that older sessions and labels are left out', () => {
    const cut = words(read({ truncated: true, suggestion: { ...readout().suggestion, truncated: true } }))
    expect(cut).toContain('every count below is over the newest 40.')
    expect(cut).toContain('These factors read the newest 9.')
    expect(words(read())).not.toContain('left out')
  })

  it('draws nothing for a version nothing was decided under', () => {
    const markup = read({ sessions: { total: 0, undecided: 0, byReason: [] } })
    expect(markup).toContain('No session has been decided under this version yet.')
    expect(markup).not.toContain('class="tile"')
  })

  it('compares two versions, or says why it cannot', () => {
    const both = html(<Comparison readout={readout({ compare: replay() })} version={version()} />)
    expect(words(both)).toContain('Both count the 3 sessions without a usable rating')
    expect(words(both)).toContain('is not shown: the server counts labels against the levels sessions were decided at')
    const not = html(<Comparison readout={readout({ compare: replay({ comparable: false, notComparable: 'instruction', sessions: 0 }) })} version={version()} />)
    expect(words(not)).toContain('These two cannot be compared. Their raters were given different instructions')
    expect(not).not.toContain('hbars')
  })

})

describe('writing', () => {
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
    for (const fn of [getModelRouter, getModelRouterReadout, setModelRouterMode, createModelRouterVersion, activateModelRouterVersion]) vi.mocked(fn).mockReset()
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
  /** Mounts node resolved inline, the named components kept whole: their hooks come and go with what is open. */
  async function mount(node: () => ReactNode, opaque: string[] = []): Promise<void> {
    function Probe() {
      const tree = resolve(node(), new Set(opaque))
      useEffect(() => {
        drawn.tree = tree
      })
      return null
    }
    await act(async () => root.render(provided(<Probe />)))
    await settle()
  }
  async function press(name: string): Promise<void> {
    await act(async () => click(buttonNamed(drawn.tree, name)))
    await settle()
  }
  const alerts = () => nodesIn(drawn.tree, 'p').concat(nodesIn(drawn.tree, 'span')).filter((n) => n.props.role === 'alert').map(textOf)
  const dialogs = () => nodesIn(drawn.tree, 'div').filter((d) => d.props.role === 'dialog')
  const keep = (r: ModelRouter) => client.setQueryData(modelRouterQueryKeys.detail(), r)
  const held = () => client.getQueryData<ModelRouter>(modelRouterQueryKeys.detail())

  describe('the trigger', () => {
    const trigger = (r: ModelRouter) => mount(() => <TriggerCard router={held() ?? r} isAdmin />, ['ReasonField'])
    async function giveReason(reason: string): Promise<void> {
      const field = nodesIn(drawn.tree, 'ReasonField')[0] as Host
      await act(async () => (field.props.onChange as (r: string) => void)(reason))
    }

    it('asks before enforcing, says what it will run, and sends nothing without a reason', async () => {
      keep(router())
      vi.mocked(setModelRouterMode).mockResolvedValue(router({ mode: 'enforcing' }))
      await trigger(router())
      await press('Turn on enforcing…')
      expect(setModelRouterMode).not.toHaveBeenCalled()
      expect(dialogs()).toHaveLength(1)
      expect(textOf(dialogs()[0] as Host)).toContain('XS, Sclaude-haiku-4-5 at low, high')
      expect(buttonNamed(drawn.tree, 'Turn on enforcing').props.disabled).toBe(true)

      await giveReason('  the levels agree  ')
      await press('Turn on enforcing')
      expect(vi.mocked(setModelRouterMode).mock.calls).toEqual([[{ mode: 'enforcing', reason: 'the levels agree' }]])
      expect(held()?.mode).toBe('enforcing')
      expect(dialogs()).toHaveLength(0)
    })

    it('Escape closes the question, and nothing was sent', async () => {
      await trigger(router())
      await press('Turn on enforcing…')
      await act(async () => ((dialogs()[0] as Host).props.onKeyDown as (e: { key: string }) => void)({ key: 'Escape' }))
      expect(dialogs()).toHaveLength(0)
      expect(setModelRouterMode).not.toHaveBeenCalled()
    })

    it('goes back to shadow from its row, with no dialog in the way', async () => {
      const enforcing = router({ mode: 'enforcing' })
      keep(enforcing)
      vi.mocked(setModelRouterMode).mockResolvedValue(router())
      await trigger(enforcing)
      await press('Set to shadow')
      expect(dialogs()).toHaveLength(0)
      expect(drawn.tree.map(textOf).join('')).toContain('At its next turn, every session goes back to the model it would run without the router.')
      await giveReason('two sessions stalled')
      await press('Set to shadow')
      expect(vi.mocked(setModelRouterMode).mock.calls).toEqual([[{ mode: 'shadow', reason: 'two sessions stalled' }]])
    })

    it('shows the server’s words when someone else changed it first, and reads it again', async () => {
      keep(router())
      vi.mocked(setModelRouterMode).mockRejectedValue(new ApiError(409, 'the model router is already enforcing', null))
      await trigger(router())
      await press('Turn on enforcing…')
      await giveReason('now')
      await press('Turn on enforcing')
      expect(alerts()).toEqual(['the model router is already enforcing'])
      expect(client.getQueryState(modelRouterQueryKeys.detail())?.isInvalidated).toBe(true)
      expect(dialogs()).toHaveLength(0)
    })

    it('keeps the question open when the change failed', async () => {
      vi.mocked(setModelRouterMode).mockRejectedValue(new TypeError('Failed to fetch'))
      await trigger(router())
      await press('Turn on enforcing…')
      await giveReason('now')
      await press('Turn on enforcing')
      expect(alerts()).toEqual(['The change could not be made. Try again.'])
      expect(dialogs()).toHaveLength(1)
    })
  })

  describe('activating a version', () => {
    // MUTATION TEST: activate at the first press whatever the trigger, and re-run.
    it.each<[ModelRouter['mode'], number]>([
      ['shadow', 0],
      ['off', 0],
      ['enforcing', 1],
    ])('at %s, asks %i time(s) first', async (mode, asks) => {
      vi.mocked(activateModelRouterVersion).mockResolvedValue(router({ activeVersionId: SECOND.id }))
      await mount(() => <ActivateVersion version={SECOND} mode={mode} />)
      await press('Activate')
      expect(activateModelRouterVersion).toHaveBeenCalledTimes(1 - asks)
      if (asks > 0) await press('Activate it')
      expect(vi.mocked(activateModelRouterVersion).mock.calls).toEqual([[SECOND.id]])
      expect(held()?.activeVersionId).toBe(SECOND.id)
    })

    it('shows why a version can no longer be activated', async () => {
      const why = 'this version can no longer be activated: parameters.levels.XL.model: anthropic/claude-next-1 is not active: probe_pending'
      vi.mocked(activateModelRouterVersion).mockRejectedValue(new ApiError(422, why, null))
      await mount(() => <ActivateVersion version={SECOND} mode="shadow" />)
      await press('Activate')
      expect(alerts()).toEqual([why])
    })
  })

  describe('the form of a version', () => {
    const onSaved = vi.fn()
    beforeEach(() => onSaved.mockReset())
    const form = (choices: typeof CHOICES | undefined = CHOICES) => mount(() => <VersionFields from={version()} choices={choices} onCancel={() => undefined} onSaved={onSaved} />)
    const control = (label: string) => [...nodesIn(drawn.tree, 'input'), ...nodesIn(drawn.tree, 'select')].find((n) => n.props['aria-label'] === label) as Host
    async function set(label: string, value: string): Promise<void> {
      await act(async () => (control(label).props.onChange as (e: { target: { value: string } }) => void)({ target: { value } }))
    }
    async function save(): Promise<void> {
      await act(async () => ((nodesIn(drawn.tree, 'form')[0] as Host).props.onSubmit as (e: { preventDefault: () => void }) => void)({ preventDefault() {} }))
      await settle()
    }
    const rowOf = (level: string) => {
      const rows = nodesIn(drawn.tree, 'tr')
      const i = rows.findIndex((r) => textOf(r.children[0] ?? '') === level)
      return { row: rows[i] as Host, next: rows[i + 1] as Host }
    }

    it('saves what it holds, and activates nothing', async () => {
      const created = version({ id: 'v-new', active: false })
      vi.mocked(createModelRouterVersion).mockResolvedValue(created)
      keep(router())
      await form()
      await set('Level M, limit', '0.2')
      await save()
      expect(vi.mocked(createModelRouterVersion).mock.calls).toEqual([[{ parameters: { ...PARAMETERS, thresholds: { ...PARAMETERS.thresholds, M: 0.2 } }, note: null }]])
      expect(onSaved).toHaveBeenCalledWith(created)
      expect([held()?.versions[0]?.id, held()?.activeVersionId]).toEqual(['v-new', 'v-active'])
      expect(activateModelRouterVersion).not.toHaveBeenCalled()
    })

    it('puts the server’s words under the field it refused, until something changes', async () => {
      vi.mocked(createModelRouterVersion).mockRejectedValue(new ApiError(422, "parameters.levels.M.effortMax: must not be below the effort, in pi's order: off, low, medium", null))
      await form()
      await set('Level M, to', 'low')
      await save()
      const { row, next } = rowOf('M')
      expect([row.props.className, control('Level M, to').props['aria-invalid'], control('Level M, from').props['aria-invalid']]).toEqual(['bad', true, false])
      expect(textOf(next)).toBe("to: must not be below the effort, in pi's order: off, low, medium")
      expect(alerts()).toHaveLength(1)
      expect(onSaved).not.toHaveBeenCalled()

      await set('Level M, to', 'high')
      expect(alerts()).toEqual([])
    })

    it.each<[string, unknown, string]>([
      ['content already saved', new ApiError(409, 'these parameters are already saved as version rp-655209c4d2a0', null), 'these parameters are already saved as version rp-655209c4d2a0'],
      ['a field the form does not draw', new ApiError(422, 'parameters.levels.M.someFutureField: is required', null), 'parameters.levels.M.someFutureField: is required'],
      ['no answer', new TypeError('Failed to fetch'), 'The version could not be saved. Try again.'],
    ])('says above Save what has no field of its own: %s', async (_name, error, said) => {
      vi.mocked(createModelRouterVersion).mockRejectedValue(error)
      await form()
      await save()
      expect(alerts()).toEqual([said])
    })

    it('sends nothing while a number is not one, and says which', async () => {
      await form()
      await set('Level S, factor', 'half')
      await save()
      expect(createModelRouterVersion).not.toHaveBeenCalled()
      expect(textOf(rowOf('S').next)).toBe('factor: must be a number')
    })

    it('offers each level the efforts its model serves', async () => {
      const offered = () => nodesIn([control('Level XS, starts at')], 'option').map(textOf)
      await form()
      expect(offered()).toEqual(['off', 'low', 'medium', 'high'])
      await set('Level XS, model', 'openai/gpt-5.5')
      expect(offered()).toEqual(['low', 'medium'])
      expect(control('Level XS, starts at').props.value).toBe('low')
    })

    it('still works when what it may name could not be read', async () => {
      await mount(() => <VersionFields from={version()} choices={undefined} onCancel={() => undefined} onSaved={onSaved} />)
      expect(drawn.tree.map(textOf).join('')).toContain('type them as provider/model, and the server checks them.')
      expect(nodesIn([control('Level XS, starts at')], 'option').map(textOf)).toEqual(['low'])
    })
  })

  describe('what the readout asks for', () => {
    const panel = (r: ModelRouter) => mount(() => <ModelRouterReadoutPanel router={r} isAdmin={false} />, ['Readout', 'Comparison'])
    const asked = () => vi.mocked(getModelRouterReadout).mock.calls.map((c) => c[0])
    async function choose(filter: number, value: string): Promise<void> {
      await act(async () => ((nodesIn(drawn.tree, 'select')[filter] as Host).props.onChange as (e: { target: { value: string } }) => void)({ target: { value } }))
      await settle()
    }
    const text = () => drawn.tree.map(textOf).join('')

    it('nothing while no version is active, until one is picked', async () => {
      vi.mocked(getModelRouterReadout).mockResolvedValue(readout())
      await panel(router({ activeVersionId: null }))
      expect(asked()).toEqual([])
      expect(text()).toContain('Nothing to read yet. No version is active. Activate one, or pick a saved version above')
      await choose(0, SECOND.id)
      expect(asked()).toEqual([{ parameters: SECOND.id, compare: undefined, since: undefined }])
    })

    it('the active version over the whole window, then what the filters say', async () => {
      vi.setSystemTime(new Date('2026-12-23T18:00:00Z'))
      vi.mocked(getModelRouterReadout).mockResolvedValue(readout())
      await panel(router())
      await choose(1, SECOND.id)
      await choose(2, '7')
      expect(asked()).toEqual([
        { parameters: 'v-active', compare: undefined, since: undefined },
        { parameters: 'v-active', compare: SECOND.id, since: undefined },
        { parameters: 'v-active', compare: SECOND.id, since: '2026-12-16T18:00:00.000Z' },
      ])
      // The version compared with is never the one read.
      await choose(0, SECOND.id)
      expect(asked().at(-1)).toMatchObject({ parameters: SECOND.id, compare: undefined })
    })

    it('says when it could not be read, and reads again when asked', async () => {
      vi.mocked(getModelRouterReadout).mockRejectedValue(new ApiError(500, 'internal error', null))
      await panel(router())
      expect(text()).toContain('Couldn’t load the readout. The router goes on deciding and recording.')
      vi.mocked(getModelRouterReadout).mockResolvedValue(readout())
      await press('Try again')
      expect(nodesIn(drawn.tree, 'Readout')).toHaveLength(1)
    })
  })

  it('says when the router itself could not be read, and offers nothing else', async () => {
    vi.mocked(getModelRouter).mockRejectedValue(new ApiError(500, 'internal error', null))
    await mount(() => <ModelRouterPage role="admin" />, ['TriggerCard', 'ParametersCard', 'ModelRouterReadoutPanel'])
    expect(drawn.tree.map(textOf).join('')).toContain('Couldn’t read the model router. Each decision reads the trigger itself, and a read that fails is never taken as enforcing.')
    expect(nodesIn(drawn.tree, 'TriggerCard')).toHaveLength(0)
  })

  it('saves the suggested factors as a version of the one read, then offers to compare the two', async () => {
    const created = version({ id: 'v-new', version: 'rp-fcab40c7bcc6', active: false })
    vi.mocked(createModelRouterVersion).mockResolvedValue(created)
    keep(router())
    const onCompare = vi.fn()
    await mount(() => <Readout readout={readout()} version={version()} router={held() ?? router()} isAdmin onCompare={onCompare} />, ['ActivateVersion'])
    await press('Use these factors')
    expect(vi.mocked(createModelRouterVersion).mock.calls).toEqual([[{ parameters: { ...PARAMETERS, calibration: readout().suggestion.factors }, note: 'factors from 9 labels' }]])
    expect(drawn.tree.map(textOf).join('')).toContain('Sessions are still decided under rp-a8ff3034d395.')
    await press('Compare the two')
    expect(onCompare).toHaveBeenCalledWith('v-new')
  })
})

describe('the page in the URL', () => {
  it('is Models’ second page, and no other tab’s', () => {
    expect([isSettingsPage('models', 'router'), isSettingsPage('models', 'nope'), isSettingsPage('general', 'router'), isSettingsPage(undefined, 'router')]).toEqual([true, false, false, false])
  })
})
