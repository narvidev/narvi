// workflowStepOutcome.test.tsx -- the step panel's "Requires an outcome
// report" toggle (WorkflowStepEditor.tsx, technical plan §36.2): what it
// reads from a step's optional requiresOutcome, what a click writes, that
// the click reaches the whole-document PUT the editor's own Save sends and
// comes back on from the server's answer, and that it stays locked off on
// a built-in definition, with the reason shown.
//
// The suite runs in plain Node (vitest.config.ts: no DOM). A click is the
// checkbox's real onChange, taken from the element tree WorkflowStepEditor
// renders. Save is the editor's own: useMutation is wrapped, never
// replaced, and its options are recorded as WorkflowEditorView renders, so
// the PUT is built by the view's own mutationFn and sent through a stubbed
// fetch. The draft between the click and the save, and the one loaded from
// the server's answer, are made by the functions the view edits and loads
// its draft with (patchStep, draftFromDefinition).
//
// Not covered: the rail's one-line wiring -- it hands WorkflowStepEditor
// onChange={(patch) => updateStep(...)} and isBuiltIn={selectedDefinition
// .isBuiltIn} -- because the rail renders only once an effect has selected
// a definition, and a static render runs no effects. The type check holds
// that a flag is passed; a built-in definition is also read-only through
// its edit refusal, which disables the toggle on its own.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { isValidElement, type ReactElement, type ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactQuery from '@tanstack/react-query'

import type { WorkflowDefinition, WorkflowStepDefinition } from '@narvi/contracts/rest-dtos'

import { WorkflowEditorView } from '../WorkflowEditorView'
import { WorkflowStepEditor, type WorkflowStepEditorProps } from '../WorkflowStepEditor'
import { BUILT_IN_REQUIRES_OUTCOME_REASON, REQUIRES_OUTCOME_HELP, draftFromDefinition, patchStep, type WorkflowDraft } from '../workflowFormat'

// The options of every useMutation call, in call order.
const captured = vi.hoisted(() => ({ mutations: [] as unknown[] }))

vi.mock('@tanstack/react-query', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactQuery>()
  const useMutation = ((...args: Parameters<typeof actual.useMutation>) => {
    captured.mutations.push(args[0])
    return actual.useMutation(...args)
  }) as typeof actual.useMutation
  return { ...actual, useMutation }
})

beforeEach(() => {
  captured.mutations.length = 0
})

afterEach(() => {
  vi.unstubAllGlobals()
})

const TOGGLE_LABEL = 'Requires an outcome report'

function step(id: string, order: number, overrides: Partial<WorkflowStepDefinition> = {}): WorkflowStepDefinition {
  return {
    id,
    order,
    kind: 'agent',
    modelId: null,
    effort: null,
    promptTemplate: `step ${order}`,
    executionScope: 'same_session',
    conversationContinuity: 'continue',
    hitlBefore: false,
    hitlAfter: false,
    edges: [],
    ...overrides,
  }
}

function definition(steps: WorkflowDefinition['steps'], overrides: Partial<WorkflowDefinition> = {}): WorkflowDefinition {
  return {
    id: 'def/1',
    lane: 'request',
    name: 'Ship with a report',
    isBuiltIn: false,
    editRefusal: null,
    version: 1,
    steps,
    createdAt: '2026-12-01T00:00:00Z',
    updatedAt: '2026-12-01T00:00:00Z',
    ...overrides,
  }
}

function editorProps(s: WorkflowStepDefinition, overrides: Partial<WorkflowStepEditorProps> = {}): WorkflowStepEditorProps {
  return {
    step: s,
    allSteps: [s],
    readOnly: false,
    isBuiltIn: false,
    canDelete: false,
    onChange: () => {},
    onDelete: () => {},
    onMove: () => {},
    onAddEdge: () => {},
    onRemoveEdge: () => {},
    ...overrides,
  }
}

// -- The element tree, without a DOM --

type Element = ReactElement<Record<string, unknown> & { children?: ReactNode }>

// editorTree is what WorkflowStepEditor renders for props, called inside a
// real render so any hook it uses has one. Child components stay elements.
function editorTree(props: WorkflowStepEditorProps): ReactNode {
  let tree: ReactNode = null
  function Capture() {
    tree = WorkflowStepEditor(props)
    return null
  }
  renderToStaticMarkup(<Capture />)
  return tree
}

function elementsIn(node: ReactNode): Element[] {
  if (Array.isArray(node)) return node.flatMap((child: ReactNode) => elementsIn(child))
  if (!isValidElement(node)) return []
  const element = node as Element
  return [element, ...elementsIn(element.props.children)]
}

function textOf(node: ReactNode): string {
  if (typeof node === 'string' || typeof node === 'number') return String(node)
  if (Array.isArray(node)) return node.map((child: ReactNode) => textOf(child)).join('')
  if (!isValidElement(node)) return ''
  return textOf((node as Element).props.children)
}

type Checkbox = { checked: boolean; disabled: boolean; onChange: (event: { target: { checked: boolean } }) => void }

// outcomeToggle is the one checkbox labelled "Requires an outcome report".
function outcomeToggle(props: WorkflowStepEditorProps): Checkbox {
  const labels = elementsIn(editorTree(props)).filter((e) => e.type === 'label' && textOf(e.props.children).trim() === TOGGLE_LABEL)
  expect(labels, 'one label carries the toggle').toHaveLength(1)
  const inputs = elementsIn(labels[0]?.props.children).filter((e) => e.type === 'input' && e.props.type === 'checkbox')
  expect(inputs, 'the label holds one checkbox').toHaveLength(1)
  return inputs[0]?.props as unknown as Checkbox
}

// -- The step panel --

describe('the outcome-report toggle reads the step\'s requiresOutcome', () => {
  const cases: { name: string; overrides: Partial<WorkflowStepDefinition>; checked: boolean }[] = [
    { name: 'absent reads as off', overrides: {}, checked: false },
    { name: 'false reads as off', overrides: { requiresOutcome: false }, checked: false },
    { name: 'true reads as on', overrides: { requiresOutcome: true }, checked: true },
  ]
  for (const c of cases) {
    it(c.name, () => {
      expect(outcomeToggle(editorProps(step('s1', 1, c.overrides))).checked).toBe(c.checked)
    })
  }

  it('the help line says what it does, in the operator\'s terms', () => {
    const text = textOf(editorTree(editorProps(step('s1', 1))))
    expect(text).toContain(REQUIRES_OUTCOME_HELP)
    expect(REQUIRES_OUTCOME_HELP).toMatch(/report the step's outcome/)
    expect(REQUIRES_OUTCOME_HELP).toMatch(/reminded once/)
    expect(REQUIRES_OUTCOME_HELP).toMatch(/marked blocked/)
  })
})

describe('a click writes requiresOutcome through the panel\'s onChange', () => {
  const cases: { name: string; from: Partial<WorkflowStepDefinition>; click: boolean }[] = [
    { name: 'off (absent) to on', from: {}, click: true },
    { name: 'on to off', from: { requiresOutcome: true }, click: false },
  ]
  for (const c of cases) {
    it(c.name, () => {
      const patches: Partial<WorkflowStepDefinition>[] = []
      const toggle = outcomeToggle(editorProps(step('s1', 1, c.from), { onChange: (patch) => patches.push(patch) }))
      expect(toggle.disabled).toBe(false)
      toggle.onChange({ target: { checked: c.click } })
      expect(patches).toEqual([{ requiresOutcome: c.click }])
    })
  }
})

describe('the built-in lock', () => {
  // A built-in is always read-only too (its edit refusal), but the lock is
  // the server's own separate rule (ValidateDefinition refuses a built-in
  // step that requires the report), so it holds whatever readOnly says.
  const cases: { readOnly: boolean; isBuiltIn: boolean; disabled: boolean; reason: boolean }[] = [
    { readOnly: false, isBuiltIn: false, disabled: false, reason: false },
    { readOnly: true, isBuiltIn: false, disabled: true, reason: false },
    { readOnly: true, isBuiltIn: true, disabled: true, reason: true },
    { readOnly: false, isBuiltIn: true, disabled: true, reason: true },
  ]
  for (const c of cases) {
    it(`readOnly ${String(c.readOnly)}, built-in ${String(c.isBuiltIn)}: ${c.disabled ? 'disabled' : 'enabled'}, ${c.reason ? 'with' : 'without'} the built-in reason`, () => {
      const props = editorProps(step('s1', 1, { requiresOutcome: false }), { readOnly: c.readOnly, isBuiltIn: c.isBuiltIn })
      const toggle = outcomeToggle(props)
      expect(toggle.disabled).toBe(c.disabled)
      expect(toggle.checked).toBe(false)
      const text = textOf(editorTree(props))
      expect(text.includes(BUILT_IN_REQUIRES_OUTCOME_REASON)).toBe(c.reason)
      expect(text).toContain(REQUIRES_OUTCOME_HELP)
    })
  }

  it('the reason names the way out: a duplicate', () => {
    expect(BUILT_IN_REQUIRES_OUTCOME_REASON).toMatch(/built-in/)
    expect(BUILT_IN_REQUIRES_OUTCOME_REASON).toMatch(/Duplicate/)
  })
})

// -- Through Save --

type Call = { url: string; method: string; body?: { name: string; steps: WorkflowStepDefinition[] } }

// stubSave records each request and answers a PUT as the server does: the
// saved document at the next version, every step carrying requiresOutcome.
function stubSave(saved: WorkflowDefinition): Call[] {
  const calls: Call[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init?: RequestInit) => {
      const method = init?.method ?? 'GET'
      if (typeof init?.body !== 'string') {
        calls.push({ url: String(url), method })
        return new Response('{}', { status: 200, headers: { 'content-type': 'application/json' } })
      }
      const body = JSON.parse(init.body) as NonNullable<Call['body']>
      calls.push({ url: String(url), method, body })
      const answer: WorkflowDefinition = { ...saved, name: body.name, version: saved.version + 1, steps: body.steps.map((s) => ({ ...s, requiresOutcome: s.requiresOutcome === true })) as WorkflowDefinition['steps'] }
      return new Response(JSON.stringify(answer), { status: 200, headers: { 'content-type': 'application/json' } })
    }),
  )
  return calls
}

type SaveMutation = { mutationFn: (variables: { id: string; body: WorkflowDraft }) => Promise<WorkflowDefinition> }

// editorSave is the Save mutation WorkflowEditorView declares: the first of
// its two (save, then create; the bindings section, with its own, renders
// only once a definition is selected).
function editorSave(): SaveMutation {
  renderToStaticMarkup(
    <QueryClientProvider client={new QueryClient()}>
      <WorkflowEditorView />
    </QueryClientProvider>,
  )
  expect(captured.mutations).toHaveLength(2)
  return captured.mutations[0] as SaveMutation
}

describe('the toggle round-trips through Save', () => {
  const cases: { name: string; first: Partial<WorkflowStepDefinition>; click: boolean }[] = [
    { name: 'turned on, a step saved without the field goes out and comes back requiring the report', first: {}, click: true },
    { name: 'turned off, a step saved requiring the report goes out and comes back not requiring it', first: { requiresOutcome: true }, click: false },
  ]
  for (const c of cases) {
    it(c.name, async () => {
      const saved = definition([step('s1', 1, c.first), step('s2', 2, { requiresOutcome: false })])
      // Stubbed before the view renders, so a request it made would show.
      const calls = stubSave(saved)
      const save = editorSave()

      // Load the document, then click the first step's toggle.
      let draft = draftFromDefinition(saved)
      const first = draft.steps[0]
      if (first === undefined) throw new Error('the draft lost its first step')
      outcomeToggle(editorProps(first, { allSteps: draft.steps, onChange: (patch) => {
          draft = patchStep(draft, first.id, patch)
        } })).onChange({ target: { checked: c.click } })

      const answer = await save.mutationFn({ id: saved.id, body: draft })

      expect(calls.map((call) => `${call.method} ${call.url}`)).toEqual(['PUT /api/workflow-definitions/def%2F1'])
      const sent = calls[0]?.body
      expect(sent?.name).toBe(saved.name)
      expect(sent?.steps.map((s) => [s.id, s.requiresOutcome])).toEqual([
        ['s1', c.click],
        ['s2', false],
      ])
      // Nothing else about the step changed on the way out.
      expect(sent?.steps[0]).toEqual({ ...saved.steps[0], requiresOutcome: c.click })

      // The server's answer, loaded the way the view loads it, shows the
      // toggle as saved.
      const reloaded = draftFromDefinition(answer)
      expect(reloaded.steps.map((s) => outcomeToggle(editorProps(s, { allSteps: reloaded.steps })).checked)).toEqual([c.click, false])
    })
  }
})
