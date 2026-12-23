// workflowEdgeRouting.test.ts -- how the canvas routes each edge
// (workflowGraphModel.ts's EdgeRoute and edgeGeometry): a forward edge, an
// edge back to an earlier step, a pair between the same two steps in both
// directions, several edges from one step to the same step, and a loop on
// one step. jsdom lays nothing out, so the geometry is checked on the cards'
// boxes here, and measured in the browser on the demo.
import { readFileSync } from 'node:fs'

import { describe, expect, it } from 'vitest'

import type { WorkflowStepDefinition } from '@narvi/contracts/rest-dtos'

import { WorkflowState } from '../../demo/workflows'
import type { CanvasBox, EdgeGeometry, EdgeRoute } from '../workflowGraphModel'
import { autoPositionForOrder, BACK_EDGE_BOW, createRouter, definitionBounds, definitionGeometry, EDGE_LABEL_GAP, edgeGeometry, edgeLabelSize, framing, routingWork, stepsToEdges, WORKFLOW_EDGE_TYPE } from '../workflowGraphModel'

type Edges = [onStatus: string, toStepId: string][]

function step(id: string, order: number, edges: Edges = []): WorkflowStepDefinition {
  return {
    id,
    order,
    kind: 'agent',
    modelId: null,
    effort: null,
    promptTemplate: `step ${id}`,
    executionScope: 'same_session',
    conversationContinuity: 'continue',
    hitlBefore: false,
    hitlAfter: false,
    edges: edges.map(([onStatus, toStepId]) => ({ fromStepId: id, onStatus, toStepId }) as WorkflowStepDefinition['edges'][number]),
  }
}

describe('stepsToEdges -- each edge routed by the steps\' order', () => {
  // One row per shape the brief of this canvas names: the route each edge
  // takes, and its lane among the edges from its step to the same step.
  const cases: { name: string; steps: WorkflowStepDefinition[]; want: Record<string, { route: EdgeRoute; lanes: string[]; lane: number }> }[] = [
    {
      name: 'a forward edge',
      steps: [step('a', 1, [['ok', 'b']]), step('b', 2)],
      want: { 'a:ok:b': { route: 'forward', lanes: ['ok'], lane: 0 } },
    },
    {
      name: 'an edge back to an earlier step',
      steps: [step('a', 1), step('b', 2, [['needs_fix', 'a']])],
      want: { 'b:needs_fix:a': { route: 'back', lanes: ['needs_fix'], lane: 0 } },
    },
    {
      name: 'a pair between the same two steps, both directions',
      steps: [step('a', 1, [['needs_fix', 'b']]), step('b', 2, [['ok', 'a']])],
      want: { 'a:needs_fix:b': { route: 'forward', lanes: ['needs_fix'], lane: 0 }, 'b:ok:a': { route: 'back', lanes: ['ok'], lane: 0 } },
    },
    {
      name: 'two edges from one step to the same step',
      steps: [step('a', 1, [['ok', 'b'], ['blocked', 'b'], ['needs_fix', 'c']]), step('b', 2), step('c', 3)],
      want: {
        'a:ok:b': { route: 'forward', lanes: ['ok', 'blocked'], lane: 0 },
        'a:blocked:b': { route: 'forward', lanes: ['ok', 'blocked'], lane: 1 },
        'a:needs_fix:c': { route: 'forward', lanes: ['needs_fix'], lane: 0 },
      },
    },
    {
      name: 'a loop on one step (the model allows it: edgeTargetsForStep offers the step itself)',
      steps: [step('a', 1, [['needs_fix', 'a']])],
      want: { 'a:needs_fix:a': { route: 'self', lanes: ['needs_fix'], lane: 0 } },
    },
    {
      name: 'the order decides, not the position in the list',
      steps: [step('b', 2, [['ok', 'a']]), step('a', 1, [['ok', 'b']])],
      want: { 'b:ok:a': { route: 'back', lanes: ['ok'], lane: 0 }, 'a:ok:b': { route: 'forward', lanes: ['ok'], lane: 0 } },
    },
    {
      name: 'an edge to a step the definition does not hold',
      steps: [step('a', 2, [['ok', 'gone']])],
      want: { 'a:ok:gone': { route: 'forward', lanes: ['ok'], lane: 0 } },
    },
  ]
  for (const c of cases) {
    it(c.name, () => {
      const edges = stepsToEdges(c.steps)
      expect(Object.fromEntries(edges.map((e) => [e.id, { route: e.data!.route, lanes: e.data!.lanes, lane: e.data!.lane }]))).toEqual(c.want)
      for (const e of edges) expect(e.type).toBe(WORKFLOW_EDGE_TYPE)
    })
  }
  it('carries its step\'s order and how many steps it spans, for the canonical routing order', () => {
    const edges = stepsToEdges([step('a', 1, [['ok', 'c'], ['blocked', 'a']]), step('b', 2), step('c', 3, [['needs_fix', 'b']]), step('d', 4, [['ok', 'gone']])])
    expect(Object.fromEntries(edges.map((e) => [e.id, [e.data!.fromOrder, e.data!.span]]))).toEqual({ 'a:ok:c': [1, 2], 'a:blocked:a': [1, 0], 'c:needs_fix:b': [3, 1], 'd:ok:gone': [4, Number.MAX_SAFE_INTEGER - 4] })
  })
})

interface Point {
  x: number
  y: number
}

interface Box {
  left: number
  top: number
  right: number
  bottom: number
}

const card = (x: number, y: number, height = 120, width = 168): CanvasBox => ({ x, y, width, height })
const edgesOf = (b: CanvasBox): Box => ({ left: b.x, top: b.y, right: b.x + b.width, bottom: b.y + b.height })

/** The points of a path the geometry writes: `M x,y L x,y` or `M x,y C x,y x,y x,y`. */
function controlPoints(d: string): Point[] {
  const n = [...d.matchAll(/-?\d+(?:\.\d+)?/g)].map((m) => Number(m[0]))
  const out: Point[] = []
  for (let i = 0; i + 1 < n.length; i += 2) out.push({ x: n[i], y: n[i + 1] })
  return out
}

function sample(d: string, steps = 400): Point[] {
  const p = controlPoints(d)
  const out: Point[] = []
  for (let i = 0; i <= steps; i++) {
    const t = i / steps
    if (p.length === 2) {
      out.push({ x: p[0].x + (p[1].x - p[0].x) * t, y: p[0].y + (p[1].y - p[0].y) * t })
    } else {
      const u = 1 - t
      const k = [u * u * u, 3 * u * u * t, 3 * u * t * t, t * t * t]
      out.push({ x: k.reduce((s, w, j) => s + w * p[j].x, 0), y: k.reduce((s, w, j) => s + w * p[j].y, 0) })
    }
  }
  return out
}

const strictlyInside = (p: Point, b: Box, margin = 0.5) => p.x > b.left + margin && p.x < b.right - margin && p.y > b.top + margin && p.y < b.bottom - margin
const overlap = (a: Box, b: Box) => Math.min(a.right, b.right) > Math.max(a.left, b.left) && Math.min(a.bottom, b.bottom) > Math.max(a.top, b.top)
const distance = (p: Point, b: Box) => Math.hypot(Math.max(b.left - p.x, 0, p.x - b.right), Math.max(b.top - p.y, 0, p.y - b.bottom))
const onBorder = (p: Point, b: Box) => {
  const inX = p.x >= b.left - 0.01 && p.x <= b.right + 0.01
  const inY = p.y >= b.top - 0.01 && p.y <= b.bottom + 0.01
  return inX && inY && Math.min(Math.abs(p.x - b.left), Math.abs(p.x - b.right), Math.abs(p.y - b.top), Math.abs(p.y - b.bottom)) < 0.01
}

/** The four points of a path's cubic: a straight path's two inner points are its thirds. */
function cubicOf(d: string): Point[] {
  const p = controlPoints(d)
  if (p.length === 4) return p
  const at = (k: number) => ({ x: p[0].x + ((p[1].x - p[0].x) * k) / 3, y: p[0].y + ((p[1].y - p[0].y) * k) / 3 })
  return [p[0], at(1), at(2), p[1]]
}

const inBox = (p: Point, b: Box) => p.x > b.left && p.x < b.right && p.y > b.top && p.y < b.bottom
const toward = (from: Point, to: Point, k: number): Point => {
  const l = Math.hypot(to.x - from.x, to.y - from.y) || 1
  return { x: from.x + ((to.x - from.x) * k) / l, y: from.y + ((to.y - from.y) * k) / l }
}

/** arrowHolds is the arrow's invariant: the line starts on its step's card and ends on its target's, its first control point outside the one and its last outside the other, leaving the one outward and entering the other inward (just before the start and just past the end lie inside the cards), so the arrowhead is drawn outside its target, pointing in. */
function arrowHolds(path: string, source: CanvasBox, target: CanvasBox): boolean {
  const [p0, c1, c2, p3] = cubicOf(path)
  const [s, t] = [edgesOf(source), edgesOf(target)]
  return onBorder(p0, s) && onBorder(p3, t) && !strictlyInside(c1, s) && !strictlyInside(c2, t) && inBox(toward(p0, c1, -0.75), s) && inBox(toward(p3, c2, -0.75), t)
}

interface Drawn {
  id: string
  path: string
  line: Point[]
  at: Point
  label: Box
}

/** draw routes every edge as the canvas does (definitionGeometry): all together, among every card. */
function draw(steps: WorkflowStepDefinition[], boxes: Record<string, CanvasBox>): Drawn[] {
  const routed = definitionGeometry(new Map(Object.entries(boxes)), stepsToEdges(steps))
  return stepsToEdges(steps).map((e) => {
    const g = routed.get(e.id)!
    const size = edgeLabelSize(String(e.label))
    return { id: e.id, path: g.path, line: sample(g.path), at: { x: g.labelX, y: g.labelY }, label: { left: g.labelX - size.width / 2, top: g.labelY - size.height / 2, right: g.labelX + size.width / 2, bottom: g.labelY + size.height / 2 } }
  })
}

/** Every rule a drawn definition keeps: no line under any card, each line from its card's border to the other's, each label beside its own line (under two gaps from it) and clear of every card, every other label and every other line (two gaps or more), and the canvas's frame (definitionBounds) holding every card, line and label. */
function expectApart(steps: WorkflowStepDefinition[], boxes: Record<string, CanvasBox>) {
  const drawn = draw(steps, boxes)
  const cards = Object.entries(boxes).map(([id, b]) => [id, edgesOf(b)] as const)
  const edges = stepsToEdges(steps)
  const frame = definitionBounds(new Map(Object.entries(boxes)), edges)!
  const inFrame = (p: Point) => p.x >= frame.x - 0.01 && p.x <= frame.x + frame.width + 0.01 && p.y >= frame.y - 0.01 && p.y <= frame.y + frame.height + 0.01
  for (const [id, c] of cards) expect([c.left, c.right].flatMap((x) => [c.top, c.bottom].map((y) => inFrame({ x, y }))), `card ${id} in the frame`).not.toContain(false)
  for (const [i, e] of drawn.entries()) {
    expect(e.line.filter((p) => !inFrame(p)), `${e.id}: its line in the frame`).toEqual([])
    expect([inFrame({ x: e.label.left, y: e.label.top }), inFrame({ x: e.label.right, y: e.label.bottom })], `${e.id}: its label in the frame`).toEqual([true, true])
    for (const [id, c] of cards) {
      expect(e.line.filter((p) => strictlyInside(p, c)), `${e.id}: its line runs under card ${id}`).toEqual([])
      expect(overlap(e.label, c), `${e.id}: its label overlaps card ${id}`).toBe(false)
    }
    expect(arrowHolds(e.path, boxes[edges[i].source], boxes[edges[i].target]), `${e.id}: leaves its step outward and enters its target inward (${e.path})`).toBe(true)
    expect(onBorder(e.line[0], edgesOf(boxes[edges[i].source])), `${e.id}: starts on its step's card`).toBe(true)
    expect(onBorder(e.line[e.line.length - 1], edgesOf(boxes[edges[i].target])), `${e.id}: ends on its target's card`).toBe(true)
    expect(e.line.filter((p) => strictlyInside(p, e.label, 0)), `${e.id}: its own line runs through its label`).toEqual([])
    const own = Math.min(...e.line.map((p) => distance(p, e.label)))
    // one gap from a straight line or a curve's outermost point; a loop's
    // label, set past its corner, is nearest the loop at a corner of its own
    expect(own, `${e.id}: its label sits beside its own line`).toBeGreaterThanOrEqual(EDGE_LABEL_GAP - 0.01)
    expect(own, `${e.id}: its label sits beside its own line`).toBeLessThan(2 * EDGE_LABEL_GAP)
    for (const o of drawn) {
      if (o === e) continue
      expect(overlap(e.label, o.label), `${e.id}: its label overlaps ${o.id}'s`).toBe(false)
      expect(e.at, `${e.id}: shares its label position with ${o.id}`).not.toEqual(o.at)
      const other = Math.min(...o.line.map((p) => distance(p, e.label)))
      expect(other, `${e.id}: ${o.id}'s line comes within two gaps of its label`).toBeGreaterThanOrEqual(2 * EDGE_LABEL_GAP - 0.01)
    }
  }
}

describe('edgeGeometry -- every edge beside its own line, apart from every other', () => {
  const stacked = { a: card(0, 0), b: card(0, 300) }
  const sideBySide = { a: card(0, 0), b: card(360, 0) }
  const row = { a: card(autoPositionForOrder(1).x, autoPositionForOrder(1).y), b: card(autoPositionForOrder(2).x, autoPositionForOrder(2).y), c: card(autoPositionForOrder(3).x, autoPositionForOrder(3).y) }
  const cases: { name: string; steps: WorkflowStepDefinition[]; boxes: Record<string, CanvasBox> }[] = [
    { name: 'a forward edge between stacked steps', steps: [step('a', 1, [['ok', 'b']]), step('b', 2)], boxes: stacked },
    { name: 'an edge back between stacked steps', steps: [step('a', 1), step('b', 2, [['needs_fix', 'a']])], boxes: stacked },
    { name: 'a pair between stacked steps, both directions', steps: [step('a', 1, [['needs_fix', 'b']]), step('b', 2, [['ok', 'a']])], boxes: stacked },
    { name: 'a pair between steps side by side, both directions', steps: [step('a', 1, [['needs_fix', 'b']]), step('b', 2, [['ok', 'a']])], boxes: sideBySide },
    { name: 'every status from one step to the same stacked step', steps: [step('a', 1, [['ok', 'b'], ['needs_fix', 'b'], ['blocked', 'b']]), step('b', 2)], boxes: stacked },
    { name: 'every status from one step to the same step side by side', steps: [step('a', 1, [['ok', 'b'], ['needs_fix', 'b'], ['blocked', 'b']]), step('b', 2)], boxes: sideBySide },
    { name: 'two edges back between the same stacked steps', steps: [step('a', 1), step('b', 2, [['needs_fix', 'a'], ['blocked', 'a']])], boxes: stacked },
    { name: 'two edges back between the same steps side by side', steps: [step('a', 1), step('b', 2, [['needs_fix', 'a'], ['blocked', 'a']])], boxes: sideBySide },
    { name: 'a loop on one step', steps: [step('a', 1, [['needs_fix', 'a']])], boxes: { a: card(0, 0) } },
    { name: 'every status looping on one step', steps: [step('a', 1, [['ok', 'a'], ['needs_fix', 'a'], ['blocked', 'a']])], boxes: { a: card(0, 0) } },
    { name: 'a forward edge, an edge back and a loop on two stacked steps', steps: [step('a', 1, [['ok', 'b']]), step('b', 2, [['needs_fix', 'a'], ['blocked', 'b']])], boxes: stacked },
    { name: 'a row laid out by order, the last step back to the first', steps: [step('a', 1, [['ok', 'b']]), step('b', 2, [['ok', 'c']]), step('c', 3, [['needs_fix', 'a']])], boxes: row },
    {
      // the mockups' workflow view: four cards 168 wide, three forward edges
      // and needs_fix from the fourth back to the third
      name: 'the mockups\' workflow view',
      steps: [step('s1', 1, [['ok', 's2']]), step('s2', 2, [['ok', 's3']]), step('s3', 3, [['ok', 's4']]), step('s4', 4, [['needs_fix', 's3']])],
      boxes: { s1: card(30, 70, 110), s2: card(250, 70, 110), s3: card(470, 70, 110), s4: card(470, 250, 110) },
    },
  ]
  for (const c of cases) it(c.name, () => expectApart(c.steps, c.boxes))

  // Every definition the demo seeds, on its own canvas positions, with the
  // card heights Chrome measured in the demo (`vite --mode demo`, /workflows,
  // 1440 wide, each .react-flow__node's offsetHeight; every card is 168
  // wide): "Build, audit, fix" 159, 309, 222 and 243, "Two-pass review" 135
  // and 219, each built-in's one card 159.
  const measured: Record<string, number> = {
    '7d3a1e11-1001-4b2f-9c8d-1e2f3a4b5c11': 159,
    '7d3a1e12-1002-4b2f-9c8d-1e2f3a4b5c12': 309,
    '7d3a1e13-1003-4b2f-9c8d-1e2f3a4b5c13': 222,
    '7d3a1e14-1004-4b2f-9c8d-1e2f3a4b5c14': 243,
    '7d3a1e21-1101-4b2f-9c8d-1e2f3a4b5c21': 135,
    '7d3a1e22-1102-4b2f-9c8d-1e2f3a4b5c22': 219,
  }
  const demo = new WorkflowState(0).definitions
  it('the demo seeds "Build, audit, fix" with its pair between audit and fix', () => {
    const routes = stepsToEdges(demo.find((d) => d.name === 'Build, audit, fix')!.steps).map((e) => e.data!.route)
    expect(routes.sort()).toEqual(['back', 'forward', 'forward'])
  })
  for (const d of demo) {
    it(`the demo's "${d.name}"`, () => {
      const boxes = Object.fromEntries(d.steps.map((s) => {
        const at = s.canvasPosition ?? autoPositionForOrder(s.order)
        return [s.id, card(at.x, at.y, measured[s.id] ?? 159)]
      }))
      expectApart(d.steps, boxes)
    })
  }
})

/** SMALLEST is the smallest card the demo draws: "Two-pass review"'s first step, 168 by 135 (measured as above). */
const SMALLEST = { width: 168, height: 135 }
const small = (x: number, y: number) => card(x, y, SMALLEST.height, SMALLEST.width)

/** Every ordering of every non-empty subset of statuses: each lane count, in every order the rail can add them. */
function orderings(statuses: readonly string[]): string[][] {
  if (statuses.length === 0) return [[]]
  const out: string[][] = []
  for (const [i, first] of statuses.entries()) {
    const rest = [...statuses.slice(0, i), ...statuses.slice(i + 1)]
    out.push([first])
    for (const tail of orderings(rest)) if (tail.length > 0) out.push([first, ...tail])
  }
  return out
}

describe('edgeGeometry -- several edges from one step to the same step, in every order and number', () => {
  // the auto layout's 92-unit gap side by side, 180 stacked, and a diagonal
  const layouts: Record<string, Record<string, CanvasBox>> = {
    stacked: { a: small(0, 0), b: small(0, SMALLEST.height + 180) },
    'side by side': { a: small(autoPositionForOrder(1).x, 0), b: small(autoPositionForOrder(2).x, 0) },
    diagonal: { a: small(0, 0), b: small(300, 260) },
  }
  const all = orderings(['ok', 'needs_fix', 'blocked'])
  it('tries every lane count in every order', () => {
    expect(all).toHaveLength(15)
  })
  for (const [layout, boxes] of Object.entries(layouts)) {
    for (const statuses of all) {
      const pairs = statuses.map((s) => [s, 'b'] as [string, string])
      it(`${layout}: forward ${statuses.join(', ')}`, () => expectApart([step('a', 1, pairs), step('b', 2)], boxes))
      it(`${layout}: back ${statuses.join(', ')}`, () => expectApart([step('a', 1), step('b', 2, statuses.map((s) => [s, 'a']))], boxes))
    }
  }
  for (const statuses of all) {
    it(`loops ${statuses.join(', ')}`, () => expectApart([step('a', 1, statuses.map((s) => [s, 'a']))], { a: small(0, 0) }))
  }
})

describe('edgeGeometry -- every route clear of every card, not only its own two', () => {
  const at = (order: number, height = 160) => card(autoPositionForOrder(order).x, autoPositionForOrder(order).y, height)
  const cases: { name: string; steps: WorkflowStepDefinition[]; boxes: Record<string, CanvasBox> }[] = [
    {
      // a new definition is laid out as a row; a longer prompt makes the
      // middle card taller than both ends
      name: 'a row whose middle card is taller than both ends: needs_fix 3 back to 1, blocked 1 on to 3',
      steps: [step('a', 1, [['blocked', 'c']]), step('b', 2), step('c', 3, [['needs_fix', 'a']])],
      boxes: { a: at(1), b: at(2, 300), c: at(3) },
    },
    {
      name: 'a column whose middle card is wider than both ends: ok 1 on to 3, needs_fix 3 back to 1',
      steps: [step('a', 1, [['ok', 'c']]), step('b', 2), step('c', 3, [['needs_fix', 'a']])],
      boxes: { a: card(0, 0, 160), b: card(-116, 260, 160, 400), c: card(0, 520, 160) },
    },
    {
      name: 'a row of five: the last back to the first, the first on to the last',
      steps: [step('a', 1, [['blocked', 'e']]), step('b', 2), step('c', 3), step('d', 4), step('e', 5, [['needs_fix', 'a']])],
      boxes: { a: at(1), b: at(2), c: at(3), d: at(4), e: at(5) },
    },
    {
      name: 'a row of five with every edge a definition might wire along it',
      steps: [step('a', 1, [['ok', 'b'], ['blocked', 'e']]), step('b', 2, [['ok', 'c']]), step('c', 3, [['ok', 'd'], ['needs_fix', 'a']]), step('d', 4, [['ok', 'e']]), step('e', 5, [['needs_fix', 'a'], ['blocked', 'e']])],
      boxes: { a: at(1), b: at(2, 300), c: at(3), d: at(4, 220), e: at(5) },
    },
    {
      name: 'a loop with a card past its corner',
      steps: [step('a', 1, [['needs_fix', 'a']]), step('b', 2)],
      boxes: { a: card(0, 100), b: card(190, 0, 80) },
    },
  ]
  for (const c of cases) it(c.name, () => expectApart(c.steps, c.boxes))
})

describe('edgeGeometry -- a curve that cannot clear stays bounded', () => {
  // two cards side by side 13 apart, 135 and 219 high (the demo's
  // "Two-pass review" dragged together), two edges back; then touching
  const twoBack = [step('a', 1), step('b', 2, [['needs_fix', 'a'], ['blocked', 'a']])]
  const cases: { name: string; boxes: Record<string, CanvasBox> }[] = [
    { name: 'cards 13 apart', boxes: { a: card(0, 0, 135), b: card(181, 0, 219) } },
    { name: 'cards touching', boxes: { a: card(0, 0, 135), b: card(168, 0, 219) } },
  ]
  for (const c of cases) {
    it(`${c.name}: every lane within 300 units of the cards`, () => {
      for (const d of draw(twoBack, c.boxes)) {
        for (const p of controlPoints(d.path)) {
          expect(p.y, `${d.id}: ${d.path}`).toBeLessThan(219 + 300)
          expect(Number.isFinite(p.x) && Number.isFinite(p.y), d.path).toBe(true)
        }
        expect(d.label.bottom, `${d.id}: its label`).toBeLessThan(219 + 300)
      }
    })
  }
  it('cards 13 apart: apart as any other', () => expectApart(twoBack, cases[0].boxes))
  it('two cards on one spot: every route finite', () => {
    const boxes = { a: card(0, 0), b: card(0, 0) }
    for (const d of draw([step('a', 1, [['ok', 'b'], ['blocked', 'a']]), step('b', 2, [['needs_fix', 'a']])], boxes)) {
      expect(controlPoints(d.path).every((p) => Number.isFinite(p.x) && Number.isFinite(p.y)), `${d.id}: ${d.path}`).toBe(true)
      expect([d.at.x, d.at.y].every(Number.isFinite), `${d.id}: its label`).toBe(true)
    }
  })
  it('a lane its own side cannot clear takes the other side', () => {
    // a third card over the later card's bottom side, where the edge back
    // leaves it: no bow takes the line out of that card, so it goes above
    const boxes = { a: card(0, 0), b: card(360, 0), c: card(300, 100) }
    const edges = stepsToEdges([step('a', 1), step('b', 2, [['needs_fix', 'a']]), step('c', 3)])
    expect(definitionGeometry(new Map(Object.entries(boxes)), edges).get(edges[0].id)?.path).toBe(`M402,0 C402,${-BACK_EDGE_BOW} 126,${-BACK_EDGE_BOW} 126,0`)
  })
  it('a lane no side can clear keeps the route with the fewest breaches, bounded, its own lanes apart', () => {
    // third cards over the later card's bottom and top sides, where either
    // arc would leave it
    const boxes = { a: card(0, 0), b: card(360, 0), c: card(300, 100), d: card(300, -100) }
    const steps = [step('a', 1), step('b', 2, [['needs_fix', 'a'], ['blocked', 'a']]), step('c', 3), step('d', 4)]
    const drawn = draw(steps, boxes)
    for (const d of drawn) for (const p of controlPoints(d.path)) expect(Math.abs(p.y), `${d.id}: ${d.path}`).toBeLessThan(600)
    expect(overlap(drawn[0].label, drawn[1].label), 'the step\'s own two labels').toBe(false)
    const own = (i: number, j: number) => Math.min(...drawn[i].line.map((p) => distance(p, drawn[j].label)))
    expect(own(1, 0), 'the second lane\'s line off the first lane\'s label').toBeGreaterThanOrEqual(2 * EDGE_LABEL_GAP - 0.01)
  })
})

describe('edgeLabelSize -- the label the browser draws', () => {
  // Chrome, demo, 1440 dark: the needs_fix label's rect measures 80.0 by
  // 23.0 units (its text, 65.0 wide and 14 high, and the padding); its 1 px
  // border straddles the rect's edge, so its outer box is 81.0 by 24.0.
  it('sizes the longest status as the browser does, within a unit', () => {
    const size = edgeLabelSize('needs_fix')
    expect(Math.abs(size.width - 81.0)).toBeLessThanOrEqual(1)
    expect(Math.abs(size.height - 24.0)).toBeLessThanOrEqual(1)
  })
})

describe('edgeGeometry -- the sides each route leaves and enters', () => {
  // cards 168 by 120: a at the origin, b stacked 180 below or 192 to its right
  const size = (s: string) => edgeLabelSize(s)
  const cases: { name: string; steps: WorkflowStepDefinition[]; boxes: Record<string, CanvasBox>; path: string; label: Point }[] = [
    {
      name: 'forward, side by side: right side to left side, the label above the line',
      steps: [step('a', 1, [['ok', 'b']]), step('b', 2)],
      boxes: { a: card(0, 0), b: card(360, 0) },
      path: 'M168,60 L360,60',
      label: { x: 264, y: 60 - EDGE_LABEL_GAP - size('ok').height / 2 },
    },
    {
      name: 'forward, stacked: bottom side to top side, the label right of the line',
      steps: [step('a', 1, [['ok', 'b']]), step('b', 2)],
      boxes: { a: card(0, 0), b: card(0, 300) },
      path: 'M84,120 L84,300',
      label: { x: 84 + EDGE_LABEL_GAP + size('ok').width / 2, y: 210 },
    },
    {
      name: 'back, stacked: out of the later card\'s left side, curving left, into the earlier card\'s left side',
      steps: [step('a', 1), step('b', 2, [['needs_fix', 'a']])],
      boxes: { a: card(0, 0), b: card(0, 300) },
      path: `M0,330 C${-BACK_EDGE_BOW},330 ${-BACK_EDGE_BOW},90 0,90`,
      label: { x: -0.75 * BACK_EDGE_BOW - EDGE_LABEL_GAP - size('needs_fix').width / 2, y: 210 },
    },
    {
      name: 'back, side by side: out of the later card\'s bottom side, curving down, into the earlier card\'s bottom side',
      steps: [step('a', 1), step('b', 2, [['needs_fix', 'a']])],
      boxes: { a: card(0, 0), b: card(360, 0) },
      path: `M402,120 C402,${120 + BACK_EDGE_BOW} 126,${120 + BACK_EDGE_BOW} 126,120`,
      label: { x: 264, y: 120 + 0.75 * BACK_EDGE_BOW + EDGE_LABEL_GAP + size('needs_fix').height / 2 },
    },
    {
      name: 'a loop: out of the top side, round the top-right corner, into the right side',
      steps: [step('a', 1, [['needs_fix', 'a']])],
      boxes: { a: card(0, 0) },
      path: 'M144,0 C144,-72 240,24 168,24',
      label: { x: 168 + 15 + (EDGE_LABEL_GAP + (size('needs_fix').width + size('needs_fix').height) / 2 * Math.SQRT1_2) * Math.SQRT1_2, y: -15 - (EDGE_LABEL_GAP + (size('needs_fix').width + size('needs_fix').height) / 2 * Math.SQRT1_2) * Math.SQRT1_2 },
    },
  ]
  for (const c of cases) {
    it(c.name, () => {
      const [e] = stepsToEdges(c.steps)
      const g = edgeGeometry(e.data!, c.boxes[e.source], c.boxes[e.target])
      expect(g.path).toBe(c.path)
      expect(g.labelX).toBeCloseTo(c.label.x, 1)
      expect(g.labelY).toBeCloseTo(c.label.y, 1)
    })
  }

  it('bows a back edge as far past its cards as the mockups\' does', () => {
    const mockups = readFileSync(new URL('../../../../docs/design/mockups.html', import.meta.url), 'utf8')
    const back = /<path class="e-fix" d="M(\d+),(\d+) C ?(\d+),(\d+) (\d+),(\d+) (\d+),(\d+)"/.exec(mockups)
    expect(back, 'the mockups\' e-fix path').not.toBeNull()
    const [startX, , control1X, , control2X] = back!.slice(1).map(Number)
    // it leaves a card's left side (a .wfnode at left:470px) and both its
    // control points lie the same distance left of it
    expect(mockups).toContain(`class="wfnode selected" style="left:${startX}px`)
    expect(control1X).toBe(control2X)
    expect(BACK_EDGE_BOW, 'the e-fix path\'s control points, left of the card it leaves').toBe(startX - control1X)
  })
})

// ---------------------------------------------------------------------------
// The cases a second look at this routing turned up, each named, and a
// seeded property test over every layout family the editor produces.

const NINE_HEIGHTS = Array.from({ length: 9 }, (_, i) => 135 + (i * (315 - 135)) / 8)
const rowOf = (heights: readonly number[]) => Object.fromEntries(heights.map((h, i) => [`s${i + 1}`, card(autoPositionForOrder(i + 1).x, autoPositionForOrder(i + 1).y, h)]))

describe('edgeGeometry -- the cases a second look turned up', () => {
  it('needs_fix from a 135-high card to a 282-high card beside it enters the card, its arrowhead outside', () => {
    expectApart([step('s1', 1, [['needs_fix', 's2']]), step('s2', 2)], rowOf([135, 282]))
  })
  it('one edge on to the card beside it, over 81 pairs of card heights', () => {
    for (const h1 of NINE_HEIGHTS) for (const h2 of NINE_HEIGHTS) expectApart([step('s1', 1, [['needs_fix', 's2']]), step('s2', 2)], rowOf([h1, h2]))
  })
  it('two loops on a card with another card to its right, over 81 pairs of card heights', () => {
    for (const lanes of [['needs_fix', 'blocked'], ['blocked', 'ok']]) {
      for (const h1 of NINE_HEIGHTS) for (const h2 of NINE_HEIGHTS) expectApart([step('s1', 1, lanes.map((l) => [l, 's1'])), step('s2', 2)], rowOf([h1, h2]))
    }
  })
  it('a row of five whose end cards are 313 high: blocked from the first on to the last', () => {
    expectApart([step('s1', 1, [['blocked', 's5']]), step('s2', 2), step('s3', 3), step('s4', 4), step('s5', 5)], rowOf([313, 160, 160, 160, 313]))
  })
  it('a dense row of five whose fourth card holds a seven-line prompt: every edge clear, none falling back', () => {
    // prompts of 1, 1, 1, 7 and 1 lines: the fourth card 347 high
    routingWork.fallbacks = 0
    expectApart([step('s1', 1, [['blocked', 's3'], ['needs_fix', 's4']]), step('s2', 2), step('s3', 3, [['blocked', 's1'], ['ok', 's5']]), step('s4', 4), step('s5', 5, [['needs_fix', 's2']])], rowOf([135, 135, 135, 347, 135]))
    expect(routingWork.fallbacks).toBe(0)
  })
  it('a row of five whose third card holds a seven-line prompt, seven edges: every edge clear, none falling back', () => {
    // prompts of 1, 1, 7, 3 and 4 lines. blocked from the fourth step back
    // to the first clears on neither side within ARC_REACH of its span: it
    // clears further out (searchFar), not under the third card
    routingWork.fallbacks = 0
    const steps = [step('s1', 1, [['blocked', 's4']]), step('s2', 2, [['ok', 's5'], ['needs_fix', 's5'], ['blocked', 's3']]), step('s3', 3, [['needs_fix', 's5']]), step('s4', 4, [['blocked', 's1']]), step('s5', 5, [['blocked', 's3']])]
    expectApart(steps, rowOf([135, 135, 347, 219, 240]))
    expect(routingWork.fallbacks).toBe(0)
  })
  it('bows as far as it takes to pass a card, past its own span and 40 more', () => {
    // an edge back between cards side by side, under which a narrow card
    // 240 high stands: it clears below that card, on its own side, at a bow
    // (about 370) past its own span (176) and 40 more
    const boxes = { a: card(0, 0), b: card(260, 0), c: card(180, 160, 240, 70) }
    const [d] = draw([step('a', 1), step('b', 2, [['needs_fix', 'a']]), step('c', 3)], boxes)
    const [, c1] = controlPoints(d.path)
    expect(c1.y - 120 - BACK_EDGE_BOW, d.path).toBeGreaterThan(176 + 40)
    expect(Math.max(...d.line.map((p) => p.y)), d.path).toBeGreaterThan(400 + EDGE_LABEL_GAP)
  })
  it('takes the smallest bow that clears, to a unit, not the next coarse step', () => {
    // an edge back whose arc has to pass under a third card between the
    // two: at the smallest bow, its line keeps a gap (and the half unit a
    // sampled line keeps over it) from that card, and a unit more bow
    // takes it at most about a unit further
    const boxes = { a: card(0, 0), b: card(360, 0), c: card(200, 160, 40, 128) }
    const [d] = draw([step('a', 1), step('b', 2, [['needs_fix', 'a']]), step('c', 3)], boxes)
    const gap = Math.min(...d.line.map((p) => distance(p, edgesOf(boxes.c))))
    expect(gap, d.path).toBeGreaterThanOrEqual(EDGE_LABEL_GAP)
    expect(gap, d.path).toBeLessThan(EDGE_LABEL_GAP + 0.5 + 1.5)
  })
})

describe('framing -- what the canvas frames', () => {
  it('frames every card, line and label (definitionBounds) at React Flow\'s own 5% margin', () => {
    const boxes = new Map(Object.entries(rowOf([135, 282, 160])))
    const edges = stepsToEdges([step('s1', 1, [['ok', 's2'], ['blocked', 's1']]), step('s2', 2, [['needs_fix', 's1']]), step('s3', 3)])
    expect(framing(boxes, edges)).toEqual({ bounds: definitionBounds(boxes, edges), options: { padding: '5%' } })
  })
  it('frames nothing before the cards are measured', () => {
    const boxes = new Map([['s1', card(0, 0, 0, 0)]])
    expect(definitionGeometry(boxes, stepsToEdges([step('s1', 1, [['blocked', 's1']])])).size).toBe(0)
  })
})

/** mulberry32 is a small seeded generator: the same seed, the same cases. */
function mulberry32(seed: number): () => number {
  let a = seed >>> 0
  return () => {
    a = (a + 0x6d2b79f5) >>> 0
    let t = a
    t = Math.imul(t ^ (t >>> 15), t | 1)
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61)
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296
  }
}

interface Case {
  family: string
  steps: WorkflowStepDefinition[]
  boxes: Record<string, CanvasBox>
}

const STATUSES = ['ok', 'needs_fix', 'blocked']

/** randomEdges wires each status of each step, with probability p, to any step, itself included. */
function randomEdges(rnd: () => number, n: number, p: number): WorkflowStepDefinition[] {
  return Array.from({ length: n }, (_, i) => step(`s${i + 1}`, i + 1, STATUSES.filter(() => rnd() < p).map((st) => [st, `s${1 + Math.floor(rnd() * n)}`])))
}
/** height is a card's height over the demo's range: a one-line prompt's 135 to a seven-line prompt's 350. */
const height = (rnd: () => number) => 135 + rnd() * (350 - 135)

function family(name: string, count: number, seed: number, make: (rnd: () => number) => Case): Case[] {
  const rnd = mulberry32(seed)
  return Array.from({ length: count }, () => ({ ...make(rnd), family: name }))
}

const rows = family('row', 300, 1, (rnd) => {
  const n = 2 + Math.floor(rnd() * 3)
  return { family: '', steps: randomEdges(rnd, n, 0.4), boxes: rowOf(Array.from({ length: n }, () => height(rnd))) }
})
/** columnOf stacks n cards, 80 to 300 apart. */
function columnOf(rnd: () => number, n: number): Record<string, CanvasBox> {
  let y = 0
  const boxes: Record<string, CanvasBox> = {}
  for (let i = 0; i < n; i++) {
    const h = height(rnd)
    boxes[`s${i + 1}`] = card(0, y, h)
    y += h + 80 + rnd() * 220
  }
  return boxes
}
const columns = family('column', 250, 2, (rnd) => {
  const n = 2 + Math.floor(rnd() * 3)
  const boxes = columnOf(rnd, n)
  return { family: '', steps: randomEdges(rnd, n, 0.4), boxes }
})
const fives = family('row of five', 250, 3, (rnd) => ({ family: '', steps: randomEdges(rnd, 5, 0.35), boxes: rowOf(Array.from({ length: 5 }, () => height(rnd))) }))
/** dense: rows of five with tall middle cards (prompts of up to seven lines), five edges or more and every status among them. */
const dense = family('dense row of five', 300, 5, (rnd) => {
  for (;;) {
    const steps = randomEdges(rnd, 5, 0.55)
    const all = steps.flatMap((st) => st.edges)
    if (all.length >= 5 && STATUSES.every((s) => all.some((e) => e.onStatus === s))) return { family: '', steps, boxes: rowOf([height(rnd), 135 + rnd() * 215, 250 + rnd() * 100, 135 + rnd() * 215, height(rnd)]) }
  }
})
/** full: rows and columns of five with all three statuses wired on every step, the most edges five steps take. Each seed's cases hold some that clear only past ARC_REACH (searchFar). */
const fullRows = family('full row of five', 300, 6, (rnd) => ({ family: '', steps: randomEdges(rnd, 5, 1), boxes: rowOf(Array.from({ length: 5 }, () => height(rnd))) }))
const fullColumns = family('full column of five', 300, 8, (rnd) => ({ family: '', steps: randomEdges(rnd, 5, 1), boxes: columnOf(rnd, 5) }))
const dragged = family('dragged', 300, 4, (rnd) => {
  const n = 2 + Math.floor(rnd() * 4)
  const placed: CanvasBox[] = []
  while (placed.length < n) {
    const b = card(Math.round(rnd() * 1100), Math.round(rnd() * 800), height(rnd))
    if (placed.every((o) => b.x + b.width + 24 <= o.x || o.x + o.width + 24 <= b.x || b.y + b.height + 24 <= o.y || o.y + o.height + 24 <= b.y)) placed.push(b)
  }
  return { family: '', steps: randomEdges(rnd, n, 0.35), boxes: Object.fromEntries(placed.map((b, i) => [`s${i + 1}`, b])) }
})

interface Tally {
  edges: number
  underCard: number
  labelOverCard: number
  labelOverLabel: number
  lineNearLabel: number
  arrow: number
  offOwnLine: number
  unbounded: number
}

/** defects counts, edge by edge, every rule a drawn definition can break. */
function defects(c: Case, t: Tally): string[] {
  const drawn = draw(c.steps, c.boxes)
  const edges = stepsToEdges(c.steps)
  const cards = Object.values(c.boxes).map(edgesOf)
  const span = cards.reduce((a, b) => ({ left: Math.min(a.left, b.left), top: Math.min(a.top, b.top), right: Math.max(a.right, b.right), bottom: Math.max(a.bottom, b.bottom) }))
  const found: string[] = []
  const note = (key: keyof Tally, what: string) => {
    t[key]++
    found.push(what)
  }
  for (const [i, e] of drawn.entries()) {
    t.edges++
    if (cards.some((b) => e.line.some((p) => strictlyInside(p, b)))) note('underCard', `${e.id} runs under a card`)
    if (cards.some((b) => overlap(e.label, b))) note('labelOverCard', `${e.id}'s label over a card`)
    if (drawn.some((o) => o !== e && overlap(e.label, o.label))) note('labelOverLabel', `${e.id}'s label over a label`)
    if (drawn.some((o) => o !== e && Math.min(...o.line.map((p) => distance(p, e.label))) < 2 * EDGE_LABEL_GAP - 0.01)) note('lineNearLabel', `a line within two gaps of ${e.id}'s label`)
    if (!arrowHolds(e.path, c.boxes[edges[i].source], c.boxes[edges[i].target])) note('arrow', `${e.id}'s arrow out of its target: ${e.path}`)
    const own = Math.min(...e.line.map((p) => distance(p, e.label)))
    if (own < EDGE_LABEL_GAP - 0.01 || own >= 2 * EDGE_LABEL_GAP) note('offOwnLine', `${e.id}'s label ${own.toFixed(1)} from its line`)
    if (controlPoints(e.path).some((p) => p.x < span.left - 2000 || p.x > span.right + 2000 || p.y < span.top - 2000 || p.y > span.bottom + 2000)) note('unbounded', `${e.id} unbounded: ${e.path}`)
  }
  return found
}

const tally = (): Tally => ({ edges: 0, underCard: 0, labelOverCard: 0, labelOverLabel: 0, lineNearLabel: 0, arrow: 0, offOwnLine: 0, unbounded: 0 })
const rate = (t: Tally, k: keyof Tally) => `${k} ${((100 * t[k]) / Math.max(1, t.edges)).toFixed(2)} %`

describe('definitionGeometry -- a seeded property test over every layout family', () => {
  // the layouts the editor makes: rows as autoPositionForOrder lays them
  // out, columns, rows of five, dense rows of five with tall middle cards,
  // rows and columns of five with every status of every step wired
  for (const cases of [rows, columns, fives, dense, fullRows, fullColumns]) {
    it(`${cases[0].family}s: ${cases.length} definitions, no rule broken and no lane falling back`, () => {
      const t = tally()
      routingWork.fallbacks = 0
      const failures = cases.flatMap((c, i) => defects(c, t).map((f) => `${c.family} #${i}: ${f}`))
      console.log(`${cases[0].family}s: ${cases.length} definitions, ${t.edges} edges, ${failures.length} breaches, ${routingWork.fallbacks} lanes falling back`)
      expect(failures.slice(0, 5), `${failures.length} breaches over ${t.edges} edges`).toEqual([])
      expect(routingWork.fallbacks, 'lanes that found no clearing route').toBe(0)
      expect(t.edges).toBeGreaterThan(cases.length)
    })
  }
  it(`cards dragged anywhere, apart: ${dragged.length} definitions, every arrow into its target, every curve bounded, no label over a label`, () => {
    const t = tally()
    routingWork.fallbacks = 0
    for (const c of dragged) defects(c, t)
    const kinds = ['underCard', 'labelOverCard', 'labelOverLabel', 'lineNearLabel', 'offOwnLine'] as const
    console.log(`dragged layouts, ${dragged.length} definitions, ${t.edges} edges, ${routingWork.fallbacks} lanes falling back: ${kinds.map((k) => `${rate(t, k)} (${t[k]})`).join(', ')}`)
    expect(t.arrow, 'arrows out of their target').toBe(0)
    expect(t.unbounded, 'unbounded curves').toBe(0)
    // where no route clears (cards dragged into each other's way), the lane
    // keeps the route with the fewest breaches: labels stay off each other,
    // and the defects stay at today's count, not the base curve's
    expect(t.labelOverLabel, 'labels over labels').toBe(0)
    expect(kinds.reduce((n, k) => n + t[k], 0), 'defects, every kind').toBeLessThanOrEqual(13)
  })

  it('routes a definition the same whatever order its steps and edges were added in', () => {
    const differ: string[] = []
    for (const c of [...rows.slice(0, 150), ...fives.slice(0, 100)]) {
      const a = definitionGeometry(new Map(Object.entries(c.boxes)), stepsToEdges(c.steps))
      const b = definitionGeometry(new Map(Object.entries(c.boxes)), stepsToEdges([...c.steps].reverse()))
      for (const [id, g] of a) if (b.get(id)?.path !== g.path || b.get(id)?.labelX !== g.labelX || b.get(id)?.labelY !== g.labelY) differ.push(`${c.family}: ${id}`)
    }
    expect(differ.slice(0, 5)).toEqual([])
  })

  it('removing an edge moves another\'s label only when the removed edge, or an edge it moved, was in its way', () => {
    let removals = 0
    let moved = 0
    let far = 0
    const unexplained: string[] = []
    const widen = (b: CanvasBox, d: number): Box => ({ left: b.x - d, top: b.y - d, right: b.x + b.width + d, bottom: b.y + b.height + d })
    for (const c of [...rows.slice(0, 200), ...columns.slice(0, 150), ...fives.slice(0, 150)]) {
      const edges = stepsToEdges(c.steps)
      if (edges.length < 2) continue
      const cards = new Map(Object.entries(c.boxes))
      const before = definitionGeometry(cards, edges)
      const gone = edges[Math.floor(edges.length / 2)]
      const after = definitionGeometry(cards, stepsToEdges(c.steps.map((st) => ({ ...st, edges: st.edges.filter((e) => `${e.fromStepId}:${e.onStatus}:${e.toStepId}` !== gone.id) }))))
      removals++
      const changed = [...after.keys()].filter((id) => Math.hypot(after.get(id)!.labelX - before.get(id)!.labelX, after.get(id)!.labelY - before.get(id)!.labelY) > 0.5)
      for (const id of changed) {
        moved++
        if (Math.hypot(after.get(id)!.labelX - before.get(id)!.labelX, after.get(id)!.labelY - before.get(id)!.labelY) > 150) far++
        const region = [widen(before.get(id)!.bounds, 0), widen(after.get(id)!.bounds, 0)]
        const near = (b: CanvasBox) => region.some((r) => overlap(widen(b, 2 * EDGE_LABEL_GAP + 1), r))
        const explained = near(before.get(gone.id)!.bounds) || changed.some((o) => o !== id && (near(before.get(o)!.bounds) || near(after.get(o)!.bounds)))
        if (!explained) unexplained.push(`${c.family}: ${id} after removing ${gone.id}`)
      }
    }
    console.log(`edge removals: ${removals}, labels moved: ${moved}, moved over 150 units: ${far}`)
    expect(unexplained.slice(0, 5)).toEqual([])
  })
})

/**
 * drag walks one card at a time of a definition across the canvas, as a
 * drag does, from a seeded generator: a few small moves of one card, then
 * another card's; now and then a jump anywhere (onto another card too) or
 * a new height, as a card measured again has. It gives the cards at every
 * step.
 */
function drag(boxes: Record<string, CanvasBox>, rnd: () => number, steps: number): Map<string, CanvasBox>[] {
  const cards = new Map(Object.entries(boxes))
  const ids = [...cards.keys()]
  const out: Map<string, CanvasBox>[] = []
  let id = ids[0]
  for (let i = 0; i < steps; i++) {
    if (i % 6 === 0) id = ids[Math.floor(rnd() * ids.length)]
    const b = cards.get(id)!
    const roll = rnd()
    const next = roll < 0.08 ? { ...b, x: Math.round(rnd() * 1100), y: Math.round(rnd() * 800) } : roll < 0.12 ? { ...b, height: height(rnd) } : { ...b, x: b.x + Math.round(rnd() * 16 - 8), y: b.y + Math.round(rnd() * 16 - 8) }
    cards.set(id, next)
    out.push(new Map(cards))
  }
  return out
}

describe('createRouter -- a drag routes again only the groups it touches, as definitionGeometry routes them', () => {
  const same = (a: EdgeGeometry, b: EdgeGeometry) => a.path === b.path && a.labelX === b.labelX && a.labelY === b.labelY && a.bounds.x === b.bounds.x && a.bounds.y === b.bounds.y && a.bounds.width === b.bounds.width && a.bounds.height === b.bounds.height
  /**
   * walk drags each case's cards and checks every step against
   * definitionGeometry, and that an edge whose route did not move is handed
   * the very geometry object it had (React draws it again only otherwise);
   * it gives the groups routed and the share of them the router kept.
   */
  function walk(cases: readonly Case[], seed: number, steps: number) {
    const rnd = mulberry32(seed)
    const differ: string[] = []
    let groups = 0
    routingWork.reused = 0
    for (const [n, c] of cases.entries()) {
      const edges = stepsToEdges(c.steps)
      const route = createRouter()
      let last = route(new Map(Object.entries(c.boxes)), edges)
      for (const [i, cards] of drag(c.boxes, rnd, steps).entries()) {
        const got = route(cards, edges)
        const want = definitionGeometry(cards, edges)
        groups += new Set(edges.map((e) => `${e.source}>${e.target}`)).size
        if (got.size !== want.size) differ.push(`${c.family} #${n} step ${i}: ${got.size} edges routed, not ${want.size}`)
        for (const [id, g] of want) if (!got.has(id) || !same(got.get(id)!, g)) differ.push(`${c.family} #${n} step ${i}: ${id}`)
        for (const [id, g] of got) if (last.has(id) && same(last.get(id)!, g) && last.get(id) !== g) differ.push(`${c.family} #${n} step ${i}: ${id} did not move, yet is a new object`)
        last = got
      }
    }
    return { differ, groups, kept: routingWork.reused / Math.max(1, groups) }
  }
  for (const [cases, count, seed] of [[rows, 30, 11], [columns, 25, 12], [fives, 25, 13], [dense, 20, 14], [fullRows, 10, 16], [fullColumns, 10, 17], [dragged, 30, 15]] as const) {
    it(`${cases[0].family}s: every step of a drag routes as from scratch`, () => {
      const { differ, groups, kept } = walk(cases.slice(0, count), seed, 14)
      console.log(`${cases[0].family}s dragged: ${groups} groups, ${(100 * kept).toFixed(1)} % kept, ${differ.length} routed otherwise`)
      expect(differ.slice(0, 5), `${differ.length} edges routed otherwise`).toEqual([])
      expect(kept, 'groups kept').toBeGreaterThan(0.1)
    })
  }
  it('keeps its own copy of the cards: a caller that changes its map after routing still gets the routes of the cards as they stand', () => {
    const { cards, edges } = formOf('long', 6)
    const live = new Map(cards)
    const route = createRouter()
    route(live, edges)
    // step 3's card moved over step 2's loop, which is routed before any
    // edge of step 3's and must now go round it
    const [b2, b3] = [live.get('s2')!, live.get('s3')!]
    live.set('s3', { ...b3, x: b2.x + b2.width - 40, y: b2.y - b3.height - 30 })
    const got = route(new Map(live), edges)
    const want = definitionGeometry(live, edges)
    expect(want.get('s2:ok:s2')!.path, 'step 2\'s loop goes round the moved card').not.toBe(definitionGeometry(cards, edges).get('s2:ok:s2')!.path)
    const differ = [...want].filter(([id, g]) => !same(got.get(id)!, g)).map(([id]) => id)
    expect(differ).toEqual([])
  })
  // moves whose only trace in what an edge's routing read is how far its
  // search may bow: no lookup comes near the moved card, before or after,
  // but it, or the label or line of an edge it takes along, set that limit
  // or sets it now (untouched's two bounds: an arc's, a loop's)
  const bounds: { name: string; edge: string; steps: WorkflowStepDefinition[]; boxes: Record<string, CanvasBox>; moved: Record<string, CanvasBox> }[] = [
    {
      name: 'a card moved to where it sets how far an arc may bow',
      edge: 's2:needs_fix:s3',
      steps: [step('s1', 1), step('s2', 2, [['needs_fix', 's3']]), step('s3', 3)],
      boxes: { s1: card(-59, 43, 306), s2: card(329, -115, 253), s3: card(560, 90, 322) },
      moved: { s1: card(256, 492, 306) },
    },
    {
      name: 'a card and the label of its edge moved from where the label set how far an arc may bow',
      edge: 's3:blocked:s1',
      steps: [step('s1', 1), step('s2', 2), step('s3', 3, [['needs_fix', 's2'], ['blocked', 's1']])],
      boxes: { s1: card(172, -123, 209), s2: card(520, 451, 342), s3: card(258, 39, 170) },
      moved: { s2: card(289, 380, 179) },
    },
    {
      name: 'a card with no edge moved from where it set how far a loop may grow',
      edge: 's1:ok:s1',
      steps: [step('s1', 1, [['ok', 's1']]), step('s2', 2), step('s3', 3)],
      boxes: { s1: card(0, 0), s2: card(208, -200, 160), s3: card(-768, -1300) },
      moved: { s3: card(-768, -1190) },
    },
    {
      name: 'a card and its loop moved from where the loop set how far another loop may grow',
      edge: 's3:blocked:s3',
      steps: [step('s1', 1), step('s2', 2, [['blocked', 's2']]), step('s3', 3, [['needs_fix', 's3'], ['blocked', 's3']])],
      boxes: { s1: card(471, 266, 138), s2: card(202, 34, 243), s3: card(299, 402, 156) },
      moved: { s2: card(188, 45, 243) },
    },
  ]
  for (const c of bounds) {
    it(`${c.name}: routes as from scratch`, () => {
      const edges = stepsToEdges(c.steps)
      const [before, after] = [new Map(Object.entries(c.boxes)), new Map(Object.entries({ ...c.boxes, ...c.moved }))]
      const route = createRouter()
      const first = route(before, edges).get(c.edge)!.path
      const got = route(after, edges)
      const want = definitionGeometry(after, edges)
      expect(want.get(c.edge)!.path, 'the move changes the edge\'s route').not.toBe(first)
      for (const [id, g] of want) expect(got.get(id), id).toEqual(g)
    })
  }
  it('the long form of 12 steps, each card dragged in four directions: as from scratch, most groups kept', () => {
    const { cards, edges } = formOf('long', 12)
    const route = createRouter()
    route(cards, edges)
    routingWork.reused = 0
    let groups = 0
    const differ: string[] = []
    for (const id of ['s1', 's6', 's12']) {
      for (const [dx, dy] of [[1, 0], [-1, 0], [0, 1], [0, -1]]) {
        for (let k = 1; k <= 6; k++) {
          const moved = new Map(cards)
          const b = cards.get(id)!
          moved.set(id, { ...b, x: b.x + 5 * dx * k, y: b.y + 5 * dy * k })
          const got = route(moved, edges)
          groups += new Set(edges.map((e) => `${e.source}>${e.target}`)).size
          for (const [e, g] of definitionGeometry(moved, edges)) if (!same(got.get(e)!, g)) differ.push(`${id} ${dx},${dy} ${k}: ${e}`)
        }
      }
    }
    console.log(`long form dragged: ${groups} groups, ${((100 * routingWork.reused) / groups).toFixed(1)} % kept`)
    expect(differ.slice(0, 5)).toEqual([])
    expect(routingWork.reused / groups, 'groups kept').toBeGreaterThan(0.3)
  })
})

/** The two forms of a large definition: adjacent (each step on to the next, back to the one before, a loop on itself) and long (each step back to the first, on to the next, a loop on itself). */
const FORMS = {
  adjacent: (n: number) => Array.from({ length: n }, (_, i) => step(`s${i + 1}`, i + 1, [...(i < n - 1 ? [['ok', `s${i + 2}`] as [string, string]] : []), ...(i > 0 ? [['needs_fix', `s${i}`] as [string, string]] : []), ['blocked', `s${i + 1}`]])),
  long: (n: number) => Array.from({ length: n }, (_, i) => step(`s${i + 1}`, i + 1, [...(i > 0 ? [['blocked', 's1'] as [string, string]] : []), ...(i < n - 1 ? [['needs_fix', `s${i + 2}`] as [string, string]] : []), ['ok', `s${i + 1}`]])),
}
const formOf = (form: keyof typeof FORMS, n: number) => ({ cards: new Map(Object.entries(rowOf(Array.from({ length: n }, (_, i) => 135 + ((i * 37) % 180))))), edges: stepsToEdges(FORMS[form](n)) })

describe('definitionGeometry -- the work it does', () => {
  // the work counted, not timed: the point-against-box checks routing the
  // long form of 40 steps makes (6619 when written), under a ceiling the
  // routing without its prefilter far exceeds
  it('checks a line only against what lies near it', () => {
    const { cards, edges } = formOf('long', 40)
    routingWork.checks = 0
    definitionGeometry(cards, edges)
    console.log(`long form, 40 steps, ${edges.length} edges: ${routingWork.checks} checks`)
    expect(routingWork.checks).toBeLessThan(12000)
  })
  // the points of curves worked out on the same definition (49993 when
  // written): a candidate's line is sampled only where it comes near
  // something, under a ceiling sampling every candidate in full (158399)
  // far exceeds
  it('samples a line only where it comes near something', () => {
    const { cards, edges } = formOf('long', 40)
    routingWork.samples = 0
    definitionGeometry(cards, edges)
    console.log(`long form, 40 steps, ${edges.length} edges: ${routingWork.samples} points sampled`)
    expect(routingWork.samples).toBeLessThan(80000)
  })
  for (const form of ['adjacent', 'long'] as const) {
    it(`routes 40 steps of three statuses each, ${form} form, and prints how long it takes`, () => {
      // the median of nine runs, printed: the budget is a frame, 16 ms, on
      // a developer's machine at rest (the PR gives the numbers). Wall time
      // depends on the machine and its load, so the work is bounded by the
      // counters above; this only stops a routing gone pathological
      const { cards, edges } = formOf(form, 40)
      definitionGeometry(cards, edges)
      const times: number[] = []
      for (let i = 0; i < 9; i++) {
        const t0 = performance.now()
        definitionGeometry(cards, edges)
        times.push(performance.now() - t0)
      }
      const median = times.sort((a, b) => a - b)[4]
      console.log(`${form} form, 40 steps, ${edges.length} edges: median ${median.toFixed(2)} ms`)
      expect(median).toBeLessThan(400)
    })
  }
})

describe('createRouter -- routes again only when the geometry changes', () => {
  const { cards, edges } = formOf('adjacent', 4)
  const counted = () => {
    let calls = 0
    const route = createRouter(() => calls++)
    return { route, calls: () => calls }
  }
  it('routes once for renders with the same boxes, a selection\'s new node objects included', () => {
    const r = counted()
    const first = r.route(cards, edges)
    // a selection replaces the nodes: new objects, the same boxes
    const again = r.route(new Map([...cards].map(([id, b]) => [id, { ...b }])), edges.map((e) => ({ ...e })))
    expect(again).toBe(first)
    expect(r.calls()).toBe(1)
  })
  it('keeps the last routes while a card is measured again, and routes when a box moves', () => {
    const r = counted()
    const first = r.route(cards, edges)
    const unmeasured = new Map([...cards].map(([id, b], i) => [id, i === 0 ? { ...b, width: 0, height: 0 } : b]))
    expect(r.route(unmeasured, edges)).toBe(first)
    expect(r.calls()).toBe(1)
    const moved = new Map([...cards].map(([id, b], i) => [id, i === 0 ? { ...b, y: b.y + 40 } : b]))
    expect(r.route(moved, edges)).not.toBe(first)
    expect(r.calls()).toBe(2)
  })
  it('keeps the geometry object of every edge a moved box leaves where it was, so only the edges it moves are redrawn', () => {
    const r = counted()
    const first = r.route(cards, edges)
    const moved = r.route(new Map([...cards].map(([id, b]) => [id, id === 's4' ? { ...b, y: b.y + 40 } : b])), edges)
    const kept = [...moved].filter(([id, g]) => g.path === first.get(id)!.path && g.labelX === first.get(id)!.labelX && g.labelY === first.get(id)!.labelY)
    expect(kept.length, 'edges the move left alone').toBeGreaterThan(0)
    expect(kept.length, 'edges the move took along').toBeLessThan(moved.size)
    for (const [id, g] of moved) expect(g === first.get(id), id).toBe(kept.some(([k]) => k === id))
  })
})
