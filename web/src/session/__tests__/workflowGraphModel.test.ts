import { readFileSync } from 'node:fs'

import { describe, expect, it } from 'vitest'

import type { WorkflowStepDefinition } from '@narvi/contracts/rest-dtos'

import { autoPositionForOrder, EDGE_MARKER, EDGE_MARKER_LOOKS, edgeMarkerId, edgeTargetsForStep, stepOrders, stepsToEdges, stepsToNodes, usedOnStatusesForStep } from '../workflowGraphModel'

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
  const drawn = new Set(EDGE_MARKER_LOOKS.map((look) => edgeMarkerId(look.tone)))

  for (const c of cases) {
    it(`draws ${c.onStatus}`, () => {
      const step = baseStep({ id: 's1', edges: [{ fromStepId: 's1', onStatus: c.onStatus, toStepId: 's2' } as WorkflowStepDefinition['edges'][number]] })
      const [edge] = stepsToEdges([step])
      expect(edge.style).toEqual({ stroke: c.color, strokeWidth: 2, strokeDasharray: c.dash })
      expect(edge.style?.strokeDasharray).toBe(c.dash)
      expect(edge.markerEnd).toBe(c.marker)
      // the canvas draws an arrowhead under that id
      expect(drawn.has(c.marker)).toBe(true)
      expect(edge.labelStyle).toEqual({ fill: c.color, fontFamily: 'var(--mono)', fontSize: 'var(--text-label)', fontWeight: 400 })
      // the canvas's own level, opaque: never a tint
      expect(edge.labelBgStyle).toEqual({ fill: 'var(--surface)', stroke: 'var(--line)', strokeWidth: 1 })
      // .flowtag's padding 2px 7px, plus half the 1px border (a stroke
      // straddles the rect's edge) and, vertically, half the 4.5 px between
      // its 18 px line and the glyphs' 13.5 px SVG box
      expect(edge.labelBgPadding).toEqual([7.5, 4.75])
      expect(edge.labelBgBorderRadius).toBe(6)
    })
  }

  it('draws one arrowhead per tone, each in its tone\'s colour', () => {
    expect(EDGE_MARKER_LOOKS.map((look) => [look.tone, look.colorVar])).toEqual([
      ['ok', 'var(--ok)'],
      ['warn', 'var(--warn)'],
      ['crit', 'var(--crit)'],
      ['neutral', 'var(--neutral)'],
    ])
  })
})

// The mockups' own rules, read from docs/design/mockups.html: the canvas
// matches them rather than a copy of their numbers.
describe('the edges against the mockups\' workflow view', () => {
  const mockups = readFileSync(new URL('../../../../docs/design/mockups.html', import.meta.url), 'utf8')
  const rule = (selector: string) => {
    const at = mockups.indexOf(`${selector}{`)
    if (at < 0) throw new Error(`no rule for ${selector}`)
    return mockups.slice(at + selector.length + 1, mockups.indexOf('}', at))
  }
  const decl = (body: string, name: string) => new RegExp(`(?:^|[;\\s])${name}:([^;]+)`).exec(body)?.[1].trim()
  const edgeOf = (onStatus: string) => stepsToEdges([baseStep({ id: 's1', edges: [{ fromStepId: 's1', onStatus, toStepId: 's2' } as WorkflowStepDefinition['edges'][number]] })])[0]

  it('has the stroke width and the dash pattern of .wfedges path, e-ok, e-fix and e-blocked', () => {
    expect(String(edgeOf('ok').style?.strokeWidth)).toBe(decl(rule('.wfedges path'), 'stroke-width'))
    expect(edgeOf('ok').style?.strokeDasharray).toBe(decl(rule('.wfedges path.e-ok'), 'stroke-dasharray'))
    expect(edgeOf('needs_fix').style?.strokeDasharray).toBe(decl(rule('.wfedges path.e-fix'), 'stroke-dasharray'))
    expect(edgeOf('blocked').style?.strokeDasharray).toBe(decl(rule('.wfedges path.e-blocked'), 'stroke-dasharray'))
  })

  it('ends on the mockups\' arrowhead: its box, its tip and its triangle', () => {
    const marker = /<marker id="wf-arrow-ok" markerWidth="(\d+)" markerHeight="(\d+)" refX="(\d+)" refY="(\d+)" orient="auto"><path d="([^"]+)"/.exec(mockups)
    expect(marker).not.toBeNull()
    const [, width, height, refX, refY, path] = marker!
    expect({ width: String(EDGE_MARKER.width), height: String(EDGE_MARKER.height), refX: String(EDGE_MARKER.refX), refY: String(EDGE_MARKER.refY), path: EDGE_MARKER.path }).toEqual({ width, height, refX, refY, path })
  })

  it('labels the edge as a .flowtag: the same font, size, radius, border and background', () => {
    const tag = rule('.flowtag')
    const edge = edgeOf('ok')
    expect(edge.labelStyle?.fontFamily).toBe(decl(tag, 'font-family'))
    expect(edge.labelStyle?.fontSize).toBe(decl(tag, 'font-size'))
    expect(`${edge.labelBgBorderRadius}px`).toBe(decl(tag, 'border-radius'))
    expect(decl(tag, 'border')).toBe(`${edge.labelBgStyle?.strokeWidth}px solid ${edge.labelBgStyle?.stroke}`)
    expect(decl(tag, 'background')).toBe(edge.labelBgStyle?.fill)
    expect(decl(tag, 'padding')).toBe('2px 7px')
    expect(decl(tag, 'font-weight')).toBeUndefined()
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
