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
import type { CanvasBox, EdgeRoute } from '../workflowGraphModel'
import { autoPositionForOrder, BACK_EDGE_BOW, definitionBounds, definitionGeometry, EDGE_LABEL_GAP, edgeGeometry, edgeLabelSize, stepsToEdges, WORKFLOW_EDGE_TYPE } from '../workflowGraphModel'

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
      expect(Object.fromEntries(edges.map((e) => [e.id, e.data]))).toEqual(c.want)
      for (const e of edges) expect(e.type).toBe(WORKFLOW_EDGE_TYPE)
    })
  }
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
  it('a lane no bow can clear keeps its smallest bow, never the search\'s limit', () => {
    // a third card over the later card's bottom side, where the edge back
    // leaves it: no bow takes the line out of that card
    const boxes = { a: card(0, 0), b: card(360, 0), c: card(300, 100) }
    const edges = stepsToEdges([step('a', 1), step('b', 2, [['needs_fix', 'a']]), step('c', 3)])
    expect(definitionGeometry(new Map(Object.entries(boxes)), edges).get(edges[0].id)?.path).toBe(`M402,120 C402,${120 + BACK_EDGE_BOW} 126,${120 + BACK_EDGE_BOW} 126,120`)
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
