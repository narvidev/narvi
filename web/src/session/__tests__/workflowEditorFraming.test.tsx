// workflowEditorFraming.test.tsx -- the workflow editor frames each
// definition when it is shown. The canvas frames its graph once, when it
// mounts (WorkflowCanvas's FramedControls), so the editor mounts one canvas per
// definition: the canvas element is keyed on the definition its draft was
// loaded from. A switch changes that key (a new canvas, framed on the new
// steps), going back changes it again (framed again), and nothing done to
// the definition on screen -- a drag, a step edit, a step added or deleted,
// a save, a refetch -- changes it (the camera stays where the operator left
// it). The view is resolved inline in a probe (fixtures/headless.tsx), the
// canvas kept opaque with its key and props, so every committed render's
// canvas element is read back as React received it.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

vi.hoisted(() => {
  const g = globalThis as { window?: object }
  g.window ??= { addEventListener() {}, removeEventListener() {} }
})

import { act, useEffect } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { notifyManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'

import type * as Endpoints from '../../api/endpoints'
import type { CreateWorkflowDefinitionRequest, Member, UpdateWorkflowDefinitionRequest, WorkflowDefinition, WorkflowStepDefinition } from '@narvi/contracts/rest-dtos'
import { createWorkflowDefinition, getMe, listWorkflowBindings, listWorkflowDefinitions, putWorkflowDefinition } from '../../api/endpoints'
import { ApiError } from '../../api/http'
import { WorkflowCanvas } from '../WorkflowCanvas'
import { WorkflowEditorView } from '../WorkflowEditorView'
import { WorkflowStepEditor } from '../WorkflowStepEditor'
import { buttonNamed, click, headlessContainer, nodesIn, resolve, textOf, type Host, type Resolved } from './fixtures/headless'

vi.mock('../../api/endpoints', async (importOriginal) => {
  const actual = await importOriginal<typeof Endpoints>()
  return { ...actual, getMe: vi.fn(), listWorkflowDefinitions: vi.fn(), listWorkflowBindings: vi.fn(), putWorkflowDefinition: vi.fn(), createWorkflowDefinition: vi.fn() }
})

function step(id: string, order: number, overrides: Partial<WorkflowStepDefinition> = {}): WorkflowStepDefinition {
  return { id, order, kind: 'agent', modelId: null, effort: null, promptTemplate: `step ${id}`, executionScope: 'same_session', conversationContinuity: 'continue', hitlBefore: false, hitlAfter: false, edges: [], ...overrides }
}

function definition(id: string, name: string, steps: WorkflowStepDefinition[], version = 1): WorkflowDefinition {
  return { id, lane: 'request', name, isBuiltIn: false, editRefusal: null, version, steps: steps as WorkflowDefinition['steps'], createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:00:00Z' }
}

const ALPHA = definition('def-a', 'Alpha', [step('alpha-1', 1, { edges: [{ fromStepId: 'alpha-1', onStatus: 'ok', toStepId: 'alpha-2' }], canvasPosition: { x: 0, y: 0 } }), step('alpha-2', 2, { canvasPosition: { x: 900, y: 600 } })])
const BETA = definition('def-b', 'Beta', [step('beta-1', 1)])

/** ownerOf names the definition a step id belongs to, across every document this test serves. */
const ownerOf = (stepId: string) => (stepId.startsWith('alpha-') ? 'def-a' : stepId.startsWith('beta-') ? 'def-b' : 'added')

const host = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean; window?: object }
let root: Root
let client: QueryClient
let served: WorkflowDefinition[]

// Every committed render's tree, in order. The canvas and the parts with
// hooks of their own that render conditionally stay opaque, so the probe's
// hooks are the view's own and always the same ones.
const OPAQUE = new Set<unknown>([WorkflowCanvas, WorkflowStepEditor, 'WorkflowBindingsSection', 'NewDefinitionForm', 'DuplicateForm'])
let commits: Resolved[][] = []
function EditorProbe() {
  const tree = resolve(<WorkflowEditorView />, OPAQUE)
  useEffect(() => {
    commits.push(tree)
  })
  return null
}

beforeEach(() => {
  vi.useFakeTimers()
  notifyManager.setScheduler((cb) => setTimeout(cb, 0))
  const { container, view } = headlessContainer()
  host.IS_REACT_ACT_ENVIRONMENT = true
  host.window = view
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  root = createRoot(container)
  commits = []
  served = [ALPHA, BETA]
  vi.mocked(getMe).mockResolvedValue({ id: 'm1', email: 'm@example.test', displayName: 'M', role: 'admin', disabled: false, createdAt: '2026-12-01T00:00:00Z', identities: [] } as Member)
  vi.mocked(listWorkflowDefinitions).mockImplementation(async () => ({ definitions: structuredClone(served) }))
  vi.mocked(listWorkflowBindings).mockResolvedValue({ bindings: [] })
  vi.mocked(putWorkflowDefinition).mockReset()
  vi.mocked(createWorkflowDefinition).mockReset()
})

afterEach(async () => {
  await act(async () => root.unmount())
  client.clear()
  delete host.window
  delete host.IS_REACT_ACT_ENVIRONMENT
  vi.useRealTimers()
})

async function settle(): Promise<void> {
  for (let i = 0; i < 4; i++) {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0)
    })
  }
}

async function show(): Promise<void> {
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <EditorProbe />
      </QueryClientProvider>,
    )
  })
  await settle()
}

async function run(fn: () => void): Promise<void> {
  await act(async () => fn())
  await settle()
}

const latestTree = () => commits[commits.length - 1] ?? []

/** The canvas element of the latest committed render: its key, and the steps it was handed. */
function canvas(tree: Resolved[] = latestTree()): Host {
  const found = nodesIn(tree, 'WorkflowCanvas')
  if (found.length !== 1) throw new Error(`expected one canvas, found ${found.length}`)
  return found[0] as Host
}
const canvasSteps = (tree?: Resolved[]) => canvas(tree).props.steps as WorkflowStepDefinition[]
const canvasProp = <T,>(name: string) => canvas().props[name] as T

function rowNamed(name: string): Host {
  const rows = nodesIn(latestTree(), 'div').filter((d) => String(d.props.className ?? '').split(' ').includes('wfitem') && textOf(d).includes(name))
  if (rows.length !== 1) throw new Error(`expected one row "${name}", found ${rows.length}`)
  return rows[0] as Host
}

function stepEditor(): Host {
  const found = nodesIn(latestTree(), 'WorkflowStepEditor')
  if (found.length !== 1) throw new Error(`expected one step editor, found ${found.length}`)
  return found[0] as Host
}

/** Every committed canvas so far, as (key, owners of its steps). */
const everyCanvas = () => commits.filter((t) => nodesIn(t, 'WorkflowCanvas').length === 1).map((t) => ({ key: canvas(t).key, owners: [...new Set(canvasSteps(t).map((s) => ownerOf(s.id)))] }))

describe('the workflow editor frames each definition when it is shown', () => {
  // MUTATION TEST: drop key={draftDefinitionId} from <WorkflowCanvas> -- the
  // key stays null across the switch, so the mounted canvas (framed on the
  // first definition) draws the second in the first one's viewport.
  it('a switch mounts a canvas keyed on the other definition, holding that definition\'s steps; going back mounts one again', async () => {
    await show()
    expect(canvas().key).toBe('def-a')
    expect(canvasSteps().map((s) => s.id)).toEqual(['alpha-1', 'alpha-2'])

    await run(() => click(rowNamed('Beta')))
    expect(canvas().key).toBe('def-b')
    expect(canvasSteps().map((s) => s.id)).toEqual(['beta-1'])

    await run(() => click(rowNamed('Alpha')))
    expect(canvas().key).toBe('def-a')
    expect(canvasSteps().map((s) => s.id)).toEqual(['alpha-1', 'alpha-2'])

    // The key changed on each switch, so React mounted a new canvas each
    // time; and at no commit did a canvas hold steps of a definition other
    // than its key's -- a canvas never mounts on, nor frames, the previous
    // definition's graph.
    const keys = everyCanvas().map((c) => c.key)
    expect(keys.filter((k, i) => i === 0 || k !== keys[i - 1])).toEqual(['def-a', 'def-b', 'def-a'])
    for (const c of everyCanvas()) expect(c.owners).toEqual([c.key])
  })

  // MUTATION TEST: key the canvas on the draft's content as well (for
  // instance `${draftDefinitionId}:${draft.steps.map((s) => s.promptTemplate)}`)
  // -- a step edit then remounts the canvas, which reframes it.
  it('a drag, a step edit, a step added or deleted, a save and a refetch of the same definition never change the key', async () => {
    await show()
    const key = canvas().key
    expect(key).toBe('def-a')

    await run(() => canvasProp<(id: string, p: { x: number; y: number }) => void>('onPositionChange')('alpha-2', { x: 640, y: 420 }))
    expect(canvasSteps().find((s) => s.id === 'alpha-2')?.canvasPosition).toEqual({ x: 640, y: 420 })
    expect(canvas().key).toBe(key)

    await run(() => canvasProp<(id: string | null) => void>('onSelectStep')('alpha-1'))
    await run(() => (stepEditor().props.onChange as (p: Partial<WorkflowStepDefinition>) => void)({ promptTemplate: 'edited prompt' }))
    expect(canvasSteps().find((s) => s.id === 'alpha-1')?.promptTemplate).toBe('edited prompt')
    expect(canvas().key).toBe(key)

    await run(() => click(buttonNamed(latestTree(), '+ Add step')))
    expect(canvasSteps()).toHaveLength(3)
    expect(canvas().key).toBe(key)

    await run(() => (stepEditor().props.onDelete as () => void)())
    expect(canvasSteps().map((s) => s.id)).toEqual(['alpha-1', 'alpha-2'])
    expect(canvas().key).toBe(key)

    // A save answers the next version; the list then refetches it.
    vi.mocked(putWorkflowDefinition).mockImplementation(async (id, body) => {
      const saved = definition(id, body.name, body.steps, 2)
      served = [saved, BETA]
      return structuredClone(saved)
    })
    const save = buttonNamed(latestTree(), 'Save')
    expect(save.props.disabled).toBe(false)
    await run(() => click(save))
    expect(putWorkflowDefinition).toHaveBeenCalledTimes(1)
    expect(textOf({ tag: 'root', props: {}, children: latestTree() })).toContain('v2')
    expect(canvas().key).toBe(key)

    // A background refetch of the same document.
    await run(() => void client.invalidateQueries())
    expect(canvas().key).toBe(key)

    expect(new Set(everyCanvas().map((c) => c.key))).toEqual(new Set([key]))
  })

  it('a switch keeps today\'s draft rules: the other definition shows its saved document with no step selected, and coming back shows the saved document again', async () => {
    await show()
    await run(() => canvasProp<(id: string | null) => void>('onSelectStep')('alpha-1'))
    await run(() => (stepEditor().props.onChange as (p: Partial<WorkflowStepDefinition>) => void)({ promptTemplate: 'unsaved edit' }))
    expect(canvasSteps().find((s) => s.id === 'alpha-1')?.promptTemplate).toBe('unsaved edit')

    await run(() => click(rowNamed('Beta')))
    // Nothing of Alpha's draft is carried to Beta: its own saved steps, no
    // step selected.
    expect(canvasSteps()).toEqual(BETA.steps)
    expect(canvasProp<string | null>('selectedStepId')).toBeNull()
    expect(nodesIn(latestTree(), 'WorkflowStepEditor')).toHaveLength(0)

    // There is no unsaved-changes prompt: the switch dropped Alpha's draft,
    // as it did before the canvas was keyed, and Alpha opens as saved.
    await run(() => click(rowNamed('Alpha')))
    expect(canvasSteps()).toEqual(ALPHA.steps)
    expect(canvasProp<string | null>('selectedStepId')).toBeNull()
  })
})

/** A promise the test settles when it chooses: a request still in flight until then. */
function deferred<T>(): { promise: Promise<T>; resolve: (v: T) => void; reject: (e: unknown) => void } {
  let resolve!: (v: T) => void
  let reject!: (e: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

const nameField = () => {
  const found = nodesIn(latestTree(), 'input').filter((i) => String(i.props.className ?? '').includes('wfdefname-input'))
  if (found.length !== 1) throw new Error(`expected one name field, found ${found.length}`)
  return found[0] as Host
}
const rootText = () => textOf({ tag: 'root', props: {}, children: latestTree() })

describe('an answer that lands after a switch never lands on the definition switched to', () => {
  /** Alpha edited and saved, the save held in flight, then a switch to Beta. */
  async function saveAlphaThenSwitch(): Promise<{ id: string; body: UpdateWorkflowDefinitionRequest; reply: ReturnType<typeof deferred<WorkflowDefinition>> }[]> {
    const puts: { id: string; body: UpdateWorkflowDefinitionRequest; reply: ReturnType<typeof deferred<WorkflowDefinition>> }[] = []
    vi.mocked(putWorkflowDefinition).mockImplementation((id, body) => {
      const reply = deferred<WorkflowDefinition>()
      puts.push({ id, body, reply })
      return reply.promise
    })
    await show()
    await run(() => canvasProp<(id: string | null) => void>('onSelectStep')('alpha-1'))
    await run(() => (stepEditor().props.onChange as (p: Partial<WorkflowStepDefinition>) => void)({ promptTemplate: 'saved prompt' }))
    await run(() => click(buttonNamed(latestTree(), 'Save')))
    expect(puts.map((p) => p.id)).toEqual(['def-a'])
    await run(() => click(rowNamed('Beta')))
    expect(canvas().key).toBe('def-b')
    return puts
  }

  function expectBetaAsSaved() {
    expect(canvas().key).toBe('def-b')
    expect(canvasSteps()).toEqual(BETA.steps)
    expect(nameField().props.value).toBe('Beta')
    expect(rootText()).not.toContain('Read-only.')
    // at no commit did a canvas hold another definition's steps
    for (const c of everyCanvas()) expect(c.owners).toEqual([c.key])
  }

  // MUTATION TEST: drop the definition check from saveMutation's onSuccess
  // (always load the answer into the draft) -- Beta's canvas then holds
  // Alpha's steps and the next Save PUTs Alpha's document onto Beta.
  it('a save\'s success: Beta keeps its own document, the next Save sends Beta\'s, and Alpha opens at its saved version', async () => {
    const puts = await saveAlphaThenSwitch()
    const saved = definition('def-a', 'Alpha', [step('alpha-1', 1, { ...ALPHA.steps[0], promptTemplate: 'saved prompt' }), ALPHA.steps[1]], 2)
    served = [saved, BETA]
    await run(() => puts[0].reply.resolve(structuredClone(saved)))
    expectBetaAsSaved()

    await run(() => click(buttonNamed(latestTree(), 'Save')))
    expect(puts.map((p) => p.id)).toEqual(['def-a', 'def-b'])
    expect(puts[1].body).toEqual({ name: 'Beta', steps: BETA.steps })

    await run(() => click(rowNamed('Alpha')))
    expect(canvas().key).toBe('def-a')
    expect(canvasSteps().find((s) => s.id === 'alpha-1')?.promptTemplate).toBe('saved prompt')
    expect(rootText()).toContain('v2')
  })

  // MUTATION TEST: drop the definition check from saveMutation's onError --
  // Alpha's 409 then makes Beta read-only.
  it('a save\'s conflict (409): Beta does not become read-only and keeps its own document', async () => {
    const puts = await saveAlphaThenSwitch()
    await run(() => puts[0].reply.reject(new ApiError(409, 'This definition is bound now.', null)))
    expectBetaAsSaved()
    expect(rootText()).not.toContain('This definition is bound now.')
    expect(buttonNamed(latestTree(), 'Save').props.disabled).toBe(false)
  })

  // MUTATION TEST: show the save error whatever definition it concerns --
  // Alpha's failure then reads as Beta's.
  it('a save\'s error: Beta shows no error of Alpha\'s and keeps its own document', async () => {
    const puts = await saveAlphaThenSwitch()
    await run(() => puts[0].reply.reject(new ApiError(500, 'Alpha could not be saved.', null)))
    expectBetaAsSaved()
    expect(rootText()).not.toContain('Alpha could not be saved.')
  })

  /** A duplicate of Alpha asked for and held in flight. */
  async function duplicateAlpha(): Promise<ReturnType<typeof deferred<WorkflowDefinition>>> {
    const reply = deferred<WorkflowDefinition>()
    vi.mocked(createWorkflowDefinition).mockImplementation((_body: CreateWorkflowDefinitionRequest) => reply.promise)
    await show()
    await run(() => click(buttonNamed(latestTree(), 'Duplicate')))
    const form = nodesIn(latestTree(), 'DuplicateForm')
    expect(form).toHaveLength(1)
    await run(() => (form[0].props.onSubmit as (name: string) => void)('Alpha copy'))
    expect(createWorkflowDefinition).toHaveBeenCalledTimes(1)
    return reply
  }
  const COPY = definition('def-c', 'Alpha copy', [step('copy-1', 1)])

  it('a create answered with nothing switched in between opens the new definition', async () => {
    const reply = await duplicateAlpha()
    served = [ALPHA, BETA, COPY]
    await run(() => reply.resolve(structuredClone(COPY)))
    expect(canvas().key).toBe('def-c')
  })

  // MUTATION TEST: open the created definition whatever is shown -- the
  // answer then switches away from Beta and drops its draft.
  it('a create answered after a switch leaves the definition switched to, and its draft, as they are', async () => {
    const reply = await duplicateAlpha()
    await run(() => click(rowNamed('Beta')))
    await run(() => canvasProp<(id: string | null) => void>('onSelectStep')('beta-1'))
    await run(() => (stepEditor().props.onChange as (p: Partial<WorkflowStepDefinition>) => void)({ promptTemplate: 'beta draft' }))
    served = [ALPHA, BETA, COPY]
    await run(() => reply.resolve(structuredClone(COPY)))
    expect(canvas().key).toBe('def-b')
    expect(canvasSteps().find((s) => s.id === 'beta-1')?.promptTemplate).toBe('beta draft')
    expect(rowNamed('Alpha copy')).toBeDefined()
  })
})
