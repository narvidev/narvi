import { readFileSync } from 'node:fs'

import { describe, expect, it } from 'vitest'

import type { WorkflowStepDefinition } from '@narvi/contracts/rest-dtos'

import { autoPositionForOrder, EDGE_LABEL_RADIUS, EDGE_MARKER, EDGE_STROKE_WIDTH, edgeTargetsForStep, FLOWTAG, stepOrders, stepsToEdges, stepsToNodes, usedOnStatusesForStep } from '../workflowGraphModel'

function baseStep(overrides: Partial<WorkflowStepDefinition> = {}): WorkflowStepDefinition {
  return {
    id: 's1',
    order: 1,
    kind: 'agent',
    modelId: null,
    effort: null,
    promptTemplate: 'do the thing',
    executionScope: 'same_session',
    conversationContinuity: 'continue',
    hitlBefore: false,
    hitlAfter: false,
    edges: [],
    ...overrides,
  }
}

describe('autoPositionForOrder', () => {
  it('lays steps out left to right by order, matching the engine\'s own default advance-in-order semantics', () => {
    const p1 = autoPositionForOrder(1)
    const p2 = autoPositionForOrder(2)
    const p3 = autoPositionForOrder(3)
    expect(p1.x).toBeLessThan(p2.x)
    expect(p2.x).toBeLessThan(p3.x)
    expect(p1.y).toBe(p2.y)
    expect(p2.y).toBe(p3.y)
  })
})

describe('stepsToNodes', () => {
  it('uses a step\'s own canvasPosition when present', () => {
    const step = baseStep({ canvasPosition: { x: 500, y: 250 } })
    const [node] = stepsToNodes([step], null, false)
    expect(node.position).toEqual({ x: 500, y: 250 })
  })

  it('falls back to autoPositionForOrder when canvasPosition is null (never saved) -- WITHOUT writing anything back onto the step', () => {
    const step = baseStep({ order: 2, canvasPosition: null })
    const [node] = stepsToNodes([step], null, false)
    expect(node.position).toEqual(autoPositionForOrder(2))
    expect(step.canvasPosition).toBeNull()
  })

  it('marks the node selected/draggable/readOnly from the caller\'s own flags', () => {
    const step = baseStep({ id: 'sX' })
    const [selected] = stepsToNodes([step], 'sX', false)
    expect(selected.data.selected).toBe(true)
    expect(selected.draggable).toBe(true)

    const [readOnly] = stepsToNodes([step], null, true)
    expect(readOnly.data.selected).toBe(false)
    expect(readOnly.data.readOnly).toBe(true)
    expect(readOnly.draggable).toBe(false)
  })
})

describe('stepsToEdges -- the Member.identities/WorkflowStepDefinition.edges DTO trap', () => {
  it('never throws when a step\'s own edges field is null (a Go nil slice marshaled as `null`, despite the schema requiring a non-nullable array)', () => {
    // Cast through unknown: the generated TS type says `edges: WorkflowEdge[]`
    // (never null), but the wire trap this guards against is precisely a
    // server response that violates its own schema -- see this module's own
    // top comment.
    const step = { ...baseStep(), edges: null } as unknown as WorkflowStepDefinition
    expect(() => stepsToEdges([step])).not.toThrow()
    expect(stepsToEdges([step])).toEqual([])
  })

  it('renders one edge per (fromStep, onStatus, toStep), colored by onStatus', () => {
    const step = baseStep({ id: 's1', edges: [{ fromStepId: 's1', onStatus: 'ok', toStepId: 's2' }] })
    const [edge] = stepsToEdges([step])
    expect(edge.id).toBe('s1:ok:s2')
    expect(edge.source).toBe('s1')
    expect(edge.target).toBe('s2')
    expect(edge.label).toBe('ok')
  })
})

describe('stepsToEdges -- every edge drawn as the mockups draw it', () => {
  // One row per onStatus, and one outside the closed vocabulary: a 2 px
  // line, solid for ok, dashed 5/4 for needs_fix, dotted 2/4 for blocked,
  // ending on the arrowhead of its own tone; the label a .flowtag in that
  // tone. The unknown status keeps the neutral tone and a solid line.
  const cases = [
    { onStatus: 'ok', color: 'var(--ok)', dash: undefined, marker: 'wf-arrow-ok' },
    { onStatus: 'needs_fix', color: 'var(--warn)', dash: '5 4', marker: 'wf-arrow-warn' },
    { onStatus: 'blocked', color: 'var(--crit)', dash: '2 4', marker: 'wf-arrow-crit' },
    { onStatus: 'retry_later', color: 'var(--neutral)', dash: undefined, marker: 'wf-arrow-neutral' },
  ]
  for (const c of cases) {
    it(`draws ${c.onStatus}`, () => {
      const step = baseStep({ id: 's1', edges: [{ fromStepId: 's1', onStatus: c.onStatus, toStepId: 's2' } as WorkflowStepDefinition['edges'][number]] })
      const [edge] = stepsToEdges([step])
      expect(edge.style).toEqual({ stroke: c.color, strokeWidth: 2, strokeDasharray: c.dash })
      expect(edge.style?.strokeDasharray).toBe(c.dash)
      // the arrowhead under that id is drawn by the canvas:
      // workflowCanvasMarkers.test.tsx reads it from the canvas's render
      expect(edge.markerEnd).toBe(c.marker)
      expect(edge.labelStyle).toEqual({ fill: c.color, fontFamily: 'var(--mono)', fontSize: 'var(--text-label)', fontWeight: 400, textRendering: 'geometricPrecision' })
      // the canvas's own level, opaque: never a tint
      expect(edge.labelBgStyle).toEqual({ fill: 'var(--surface)', stroke: 'var(--line)', strokeWidth: 1 })
      // .flowtag's padding 2px 7px, plus half the 1px border (a stroke
      // straddles the rect's edge) and, vertically, half the 4 px between
      // its 18 px line and the glyphs' 14 px box
      expect(edge.labelBgPadding).toEqual([7.5, 4.5])
      expect(edge.labelBgBorderRadius).toBe(6)
    })
  }

})

// The mockups' own rules, read from docs/design/mockups.html: the canvas
// matches them rather than a copy of their numbers. Every value read from
// the mockups is checked to be there before it is compared, so a rule
// renamed or removed fails instead of comparing undefined with undefined;
// each expectation names the mockups' declaration it compares with.
describe('the edges against the mockups\' workflow view', () => {
  const mockups = readFileSync(new URL('../../../../docs/design/mockups.html', import.meta.url), 'utf8')
  const css = mockups.slice(mockups.indexOf('<style>'), mockups.indexOf('</style>')).replace(/\/\*[\s\S]*?\*\//g, '')
  // Every rule of the mockups' stylesheet as [selector, body]; the inner
  // rules of an @media block are matched on their own.
  const rules = [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].map((m) => [m[1].trim(), m[2]] as const)
  const decl = (body: string, name: string) => new RegExp(`(?:^|[;\\s])${name}:([^;]+)`).exec(body)?.[1].trim()
  /** The value of name in the one rule whose selector is exactly selector; fails when the rule or the declaration is missing. */
  const declared = (selector: string, name: string): string => {
    const found = rules.filter(([sel]) => sel === selector)
    expect(found, `one rule ${selector}`).toHaveLength(1)
    const value = decl(found[0][1], name)
    expect(value, `${selector} { ${name} }`).toBeDefined()
    return value as string
  }
  /** Every value of name in any rule whose selector names cls, with the rules found. */
  const everywhere = (cls: string, name: string) => {
    const found = rules.filter(([sel]) => new RegExp(`\\.${cls}(?![\\w-])`).test(sel))
    return { rules: found.length, values: found.map(([, body]) => decl(body, name)).filter((v): v is string => v !== undefined) }
  }
  const edgeOf = (onStatus: string) => stepsToEdges([baseStep({ id: 's1', edges: [{ fromStepId: 's1', onStatus, toStepId: 's2' } as WorkflowStepDefinition['edges'][number]] })])[0]

  it('has the stroke width of .wfedges path', () => {
    expect(String(EDGE_STROKE_WIDTH), '.wfedges path { stroke-width }').toBe(declared('.wfedges path', 'stroke-width'))
    expect(edgeOf('ok').style?.strokeWidth).toBe(EDGE_STROKE_WIDTH)
  })

  it('draws ok solid, as no rule naming e-ok gives it a dash', () => {
    const okRules = everywhere('e-ok', 'stroke-dasharray')
    expect(okRules.rules, 'rules naming .e-ok').toBeGreaterThan(0)
    expect(okRules.values, 'stroke-dasharray of any rule naming .e-ok').toEqual([])
    expect(edgeOf('ok').style?.strokeDasharray).toBeUndefined()
  })

  it('draws needs_fix and blocked with the one dash pattern the rules naming e-fix and e-blocked give', () => {
    for (const [onStatus, cls] of [
      ['needs_fix', 'e-fix'],
      ['blocked', 'e-blocked'],
    ] as const) {
      const { values } = everywhere(cls, 'stroke-dasharray')
      expect(values, `stroke-dasharray of every rule naming .${cls}`).toHaveLength(1)
      expect(edgeOf(onStatus).style?.strokeDasharray, `.${cls} { stroke-dasharray }`).toBe(values[0])
    }
  })

  it('ends on the mockups\' arrowhead: its box, its tip and its triangle, in the stroke\'s units', () => {
    const marker = /<marker (id="wf-arrow-ok"[^>]*)><path d="([^"]+)"/.exec(mockups)
    expect(marker, 'the mockups\' <marker id="wf-arrow-ok">').not.toBeNull()
    const attrs = Object.fromEntries([...marker![1].matchAll(/([\w-]+)="([^"]*)"/g)].map((m) => [m[1], m[2]]))
    // no viewBox and no markerUnits: the marker is in the stroke's units,
    // which the canvas writes out (workflowCanvasMarkers.test.tsx)
    expect(attrs, '<marker id="wf-arrow-ok">').toEqual({ id: 'wf-arrow-ok', markerWidth: String(EDGE_MARKER.width), markerHeight: String(EDGE_MARKER.height), refX: String(EDGE_MARKER.refX), refY: String(EDGE_MARKER.refY), orient: 'auto' })
    expect(EDGE_MARKER.path, '<marker id="wf-arrow-ok"><path d>').toBe(marker![2])
  })

  it('labels the edge as a .flowtag: font, size, weight, padding, radius, border and background', () => {
    const edge = edgeOf('ok')
    expect(edge.labelStyle?.fontFamily, '.flowtag { font-family }').toBe(declared('.flowtag', 'font-family'))
    expect(edge.labelStyle?.fontSize, '.flowtag { font-size }').toBe(declared('.flowtag', 'font-size'))
    expect(`${EDGE_LABEL_RADIUS}px`, '.flowtag { border-radius }').toBe(declared('.flowtag', 'border-radius'))
    expect(edge.labelBgBorderRadius).toBe(EDGE_LABEL_RADIUS)
    expect(`${edge.labelBgStyle?.strokeWidth}px solid ${edge.labelBgStyle?.stroke}`, '.flowtag { border }').toBe(declared('.flowtag', 'border'))
    expect(edge.labelBgStyle?.strokeWidth, '.flowtag { border } width').toBe(FLOWTAG.border)
    expect(edge.labelBgStyle?.fill, '.flowtag { background }').toBe(declared('.flowtag', 'background'))
    // the canvas's padding is derived from FLOWTAG (the table above checks
    // the result): its padding is the .flowtag's
    expect(`${FLOWTAG.paddingY}px ${FLOWTAG.paddingX}px`, '.flowtag { padding }').toBe(declared('.flowtag', 'padding'))
    // its line box is the page's line-height at --text-label
    expect(FLOWTAG.lineBox, 'body { line-height } x :root { --text-label }').toBe(Number(declared('body', 'line-height')) * parseFloat(/--text-label:([\d.]+)px/.exec(css)?.[1] ?? 'NaN'))
    // neither .flowtag nor body sets a weight: the label's is CSS's initial
    // normal, 400, which the canvas writes out
    expect(decl(rules.find(([sel]) => sel === '.flowtag')?.[1] ?? '', 'font-weight'), '.flowtag { font-weight }').toBeUndefined()
    expect(decl(rules.find(([sel]) => sel === 'body')?.[1] ?? '', 'font-weight'), 'body { font-weight }').toBeUndefined()
    expect(edge.labelStyle?.fontWeight).toBe(400)
  })
})

describe('stepOrders', () => {
  it('extracts every step\'s own order value, in array order', () => {
    expect(stepOrders([baseStep({ order: 3 }), baseStep({ order: 1 })])).toEqual([3, 1])
  })
})

describe('edgeTargetsForStep', () => {
  it('returns every step in this definition, sorted by order -- including the step itself (a same-step retry loop is a legal target)', () => {
    const steps = [baseStep({ id: 'a', order: 2 }), baseStep({ id: 'b', order: 1 })]
    const targets = edgeTargetsForStep(steps)
    expect(targets.map((t) => t.id)).toEqual(['b', 'a'])
  })
})

describe('usedOnStatusesForStep', () => {
  it('is empty for a step with no explicit edges', () => {
    expect(usedOnStatusesForStep(baseStep())).toEqual(new Set())
  })

  it('collects every onStatus this step already has an outgoing edge for', () => {
    const step = baseStep({
      edges: [
        { fromStepId: 's1', onStatus: 'ok', toStepId: 's2' },
        { fromStepId: 's1', onStatus: 'blocked', toStepId: 's3' },
      ],
    })
    expect(usedOnStatusesForStep(step)).toEqual(new Set(['ok', 'blocked']))
  })

  it('never throws when edges is null (the same DTO trap stepsToEdges guards against)', () => {
    const step = { ...baseStep(), edges: null } as unknown as WorkflowStepDefinition
    expect(() => usedOnStatusesForStep(step)).not.toThrow()
    expect(usedOnStatusesForStep(step)).toEqual(new Set())
  })
})
