// workflowGraphModel.ts -- pure functions turning a WorkflowDefinition's own
// steps/edges (§25.10) into @xyflow/react's node/edge shapes, and back for
// the canvasPosition half of a save. No React, no I/O: WorkflowCanvas.tsx is
// the thin rendering shell around this; every branch here is unit-testable
// without mounting anything (mirrors timelineModel.ts's own identical split
// from Timeline.tsx).
//
// # The DTO trap this module defends against
//
// WorkflowStepDefinition.edges is schema-required and non-nullable
// (contracts/rest/v1/dtos.schema.json), but the wire trap workflowdefinitions
// .go's own doc comment documents (a Go nil slice marshals as `null`) means a
// hostile or buggy server response could still send `edges: null` for a step
// -- and this codebase has already paid for the identical assumption twice
// (Member.identities, this same field). stepsToEdges/stepsToNodes below never
// index `step.edges` without a defensive `?? []` first.
import type { Edge, InternalNode, Node } from '@xyflow/react'

import type { WorkflowEdge, WorkflowStepDefinition } from '@narvi/contracts/rest-dtos'

import type { EdgeStatusLook } from './workflowFormat'
import { EDGE_STATUSES, edgeStatusLook } from './workflowFormat'

/** AUTO_LAYOUT_X_GAP/AUTO_LAYOUT_Y are the fallback grid this canvas lays a step out on when it has never had a canvasPosition saved (every built-in, and every definition until a canvas first drags one of its nodes -- WorkflowStepDefinition.canvasPosition's own doc comment). */
export const AUTO_LAYOUT_X_GAP = 260
export const AUTO_LAYOUT_Y = 90

/**
 * autoPositionForOrder computes a deterministic DISPLAY-ONLY fallback
 * position for a step with no saved canvasPosition -- left to right by
 * `order`, matching the engine's own default "with no explicit edge, ok
 * advances to the next step in order" semantics (§25.4), so an unlaid-out
 * graph still reads left-to-right in actual execution order. This is never
 * written back onto the step's own canvasPosition unless the operator
 * actually drags that node -- WorkflowEditorView.tsx's own onNodeDragStop is
 * the only writer, so a definition nobody has ever repositioned still saves
 * with canvasPosition null/absent on every step, exactly as before.
 */
export function autoPositionForOrder(order: number): { x: number; y: number } {
  return { x: (order - 1) * AUTO_LAYOUT_X_GAP + 40, y: AUTO_LAYOUT_Y }
}

export interface StepNodeData extends Record<string, unknown> {
  step: WorkflowStepDefinition
  selected: boolean
  readOnly: boolean
}

export type StepNode = Node<StepNodeData, 'workflowStep'>

/** stepsToNodes converts a definition's own steps into React Flow nodes, one per step, positioned from canvasPosition when present or autoPositionForOrder as a display-only fallback otherwise. */
export function stepsToNodes(steps: readonly WorkflowStepDefinition[], selectedStepId: string | null, readOnly: boolean): StepNode[] {
  return steps.map((step) => ({
    id: step.id,
    type: 'workflowStep',
    position: step.canvasPosition ?? autoPositionForOrder(step.order),
    data: { step, selected: step.id === selectedStepId, readOnly },
    draggable: !readOnly,
    connectable: false,
    selectable: true,
  }))
}

/** EDGE_STROKE_WIDTH is the width of every edge's line, the mockups' `.wfedges path` stroke-width. */
export const EDGE_STROKE_WIDTH = 2

/**
 * EDGE_MARKER is the mockups' own arrowhead (`wf-arrow-ok`, `wf-arrow-fix`):
 * a filled triangle 6 units long and 6 wide whose tip (refX 6, refY 3) sits
 * on the end of the line, in an 8 by 8 box. It has no viewBox, so its units
 * are SVG's default markerUnits, the stroke width of the line it ends: at
 * EDGE_STROKE_WIDTH the triangle is 12 px. React Flow's built-in closed arrow
 * is another shape (5 long and 8 wide with round joins, in a 20-unit
 * viewBox), so WorkflowCanvas draws this one once per look and every edge
 * names its own by id (edgeMarkerId).
 */
export const EDGE_MARKER = { width: 8, height: 8, refX: 6, refY: 3, path: 'M0,0 L6,3 L0,6 Z' } as const

/** edgeMarkerId is the id of the arrowhead drawn in tone's colour. */
export function edgeMarkerId(tone: EdgeStatusLook['tone']): string {
  return `wf-arrow-${tone}`
}

/** EDGE_MARKER_LOOKS is every look an edge can take, one arrowhead each: the closed vocabulary's three and the neutral one an unknown status falls back to ('' stands for any such status). */
export const EDGE_MARKER_LOOKS: readonly EdgeStatusLook[] = [...EDGE_STATUSES, ''].map(edgeStatusLook)

/**
 * The edge's label is the mockups' `.flowtag`: monospace at --text-label in
 * the regular weight, padding 2px 7px, radius 6px, a 1px --line border, and
 * the canvas's own level, --surface, as its background ("an edge's label
 * masks the edge with the canvas's own level, never a tint"), opaque. The
 * text takes the edge's tone.
 *
 * React Flow draws the background as an SVG rect around the text's own box
 * (getBBox, measured once when the label mounts), which differs from the
 * .flowtag's box twice over. A stroke straddles the rect's edge where a CSS
 * border lies outside the padding, so half the border is added to each
 * padding. And SVG text has no line box: the .flowtag's text sits in an
 * 18 px line (the page's line-height of 1.5 at 12 px), 4 px taller than the
 * 14 px box of the glyphs, so half of that is added above and below. The
 * label's text is drawn with geometricPrecision: hinted, its box depended on
 * the zoom the canvas had when the label mounted (15.5 px at zoom 0.32,
 * 13.5 px at 0.74), and so did the label's height; unhinted, it is 14 px at
 * every zoom. The rect then has the .flowtag's outer size, 24 px
 * high and 16 px wider than its text.
 */
export const FLOWTAG = { paddingX: 7, paddingY: 2, border: 1, lineBox: 18, glyphBox: 14 } as const
export const EDGE_LABEL_PADDING: [number, number] = [FLOWTAG.paddingX + FLOWTAG.border / 2, FLOWTAG.paddingY + FLOWTAG.border / 2 + (FLOWTAG.lineBox - FLOWTAG.glyphBox) / 2]
export const EDGE_LABEL_RADIUS = 6

/**
 * EdgeRoute is how an edge is drawn, from the steps' order (the order the
 * engine runs them in, §25.4): `forward` to a later step, `back` to an
 * earlier one (the fix-to-audit loop, WorkflowEdge.toStepId's own doc
 * comment), `self` to its own step (a same-step retry, edgeTargetsForStep).
 */
export type EdgeRoute = 'forward' | 'back' | 'self'

/** WorkflowEdgeData is what WorkflowCanvas's edge needs to route one edge: its route, its lane among every edge from the same step to the same step (`lanes`, their labels in the step's own edge order; this edge is `lanes[lane]`), and where it sits in the steps' order (the order of its step, and how many steps it spans) so every definition routes its edges in one canonical order. */
export interface WorkflowEdgeData extends Record<string, unknown> {
  route: EdgeRoute
  lanes: readonly string[]
  lane: number
  fromOrder: number
  span: number
}

export type WorkflowFlowEdge = Edge<WorkflowEdgeData, 'workflowEdge'>

/** WORKFLOW_EDGE_TYPE is the one edge type the canvas draws every edge with (WorkflowCanvas.tsx's WorkflowEdgeLine). */
export const WORKFLOW_EDGE_TYPE = 'workflowEdge'

function edgeRoute(edge: WorkflowEdge, orderOf: ReadonlyMap<string, number>): EdgeRoute {
  if (edge.toStepId === edge.fromStepId) return 'self'
  const from = orderOf.get(edge.fromStepId)
  const to = orderOf.get(edge.toStepId)
  return from !== undefined && to !== undefined && to < from ? 'back' : 'forward'
}

/** stepsToEdges converts every step's own outgoing edges into React Flow edges, drawn by onStatus as the mockups draw them (workflowFormat.ts's edgeStatusLook: colour and dash pattern; EDGE_MARKER; the `.flowtag` label) and routed by the steps' order (EdgeRoute, edgeGeometry) -- see this file's own top comment for why `step.edges ?? []` guards every read. */
export function stepsToEdges(steps: readonly WorkflowStepDefinition[]): WorkflowFlowEdge[] {
  const orderOf = new Map(steps.map((s) => [s.id, s.order]))
  const out: WorkflowFlowEdge[] = []
  for (const step of steps) {
    const edges = step.edges ?? []
    for (const edge of edges) {
      const look = edgeStatusLook(edge.onStatus)
      const lanes = edges.filter((e) => e.toStepId === edge.toStepId).map((e) => e.onStatus)
      out.push({
        id: `${edge.fromStepId}:${edge.onStatus}:${edge.toStepId}`,
        source: edge.fromStepId,
        target: edge.toStepId,
        type: WORKFLOW_EDGE_TYPE,
        data: { route: edgeRoute(edge, orderOf), lanes, lane: lanes.indexOf(edge.onStatus), fromOrder: step.order, span: Math.abs((orderOf.get(edge.toStepId) ?? Number.MAX_SAFE_INTEGER) - step.order) },
        label: edge.onStatus,
        style: { stroke: look.colorVar, strokeWidth: EDGE_STROKE_WIDTH, strokeDasharray: look.dashArray },
        markerEnd: edgeMarkerId(look.tone),
        labelStyle: { fill: look.colorVar, fontFamily: 'var(--mono)', fontSize: 'var(--text-label)', fontWeight: 400, textRendering: 'geometricPrecision' },
        labelBgStyle: { fill: 'var(--surface)', stroke: 'var(--line)', strokeWidth: 1 },
        labelBgPadding: EDGE_LABEL_PADDING,
        labelBgBorderRadius: EDGE_LABEL_RADIUS,
      })
    }
  }
  return out
}

/** CanvasBox is a node's card on the canvas, in the canvas's own coordinates: where React Flow placed it and the size it measured. */
export interface CanvasBox {
  x: number
  y: number
  width: number
  height: number
}

interface Point {
  x: number
  y: number
}

/** EDGE_LABEL_GAP is the space between a label and its own line: the label's nearest point lies this far from the line, on the label's side of it. */
export const EDGE_LABEL_GAP = 6

/** EDGE_LABEL_CHAR_WIDTH is the width of one character of a label's text: the mono stack's advance, 0.6 em, at --text-label's 12 px (an `ok` label's text measures 14.45 px in the browser). A label is placed from its size before the browser measures it. */
export const EDGE_LABEL_CHAR_WIDTH = 7.2

/** edgeLabelSize is the outer box of a label of text: its text, the .flowtag padding on each side (EDGE_LABEL_PADDING) and the border, 24 px high. */
export function edgeLabelSize(text: string): { width: number; height: number } {
  return {
    width: text.length * EDGE_LABEL_CHAR_WIDTH + 2 * EDGE_LABEL_PADDING[0] + FLOWTAG.border,
    height: FLOWTAG.glyphBox + 2 * EDGE_LABEL_PADDING[1] + FLOWTAG.border,
  }
}

/** BACK_EDGE_BOW is how far an arc's control points lie past the side it leaves and enters: the mockups' `C 410,300 410,150` 60 units left of the cards' x 470. */
export const BACK_EDGE_BOW = 60

/** SELF_LOOP is the loop on a step's own corner: it leaves one side `reach` in from the corner, enters the other side `reach` from it, its control points `bow` out; each further lane reaches `laneStep` further. */
const SELF_LOOP = { reach: 24, bow: 72, laneStep: 12 } as const

/** LANE_STEP is how much further apart each further lane of arcs leaves and enters its two sides, so two arrowheads never meet. */
const LANE_STEP = 16

/** BOW_STEP is the step of the search for the smallest bow that clears (searchBow), up to BOW_LINEAR; past it the step doubles. The last step is narrowed down to a unit. */
const BOW_STEP = 8
const BOW_LINEAR = 64

/** LABEL_CARD_GAP is the least space between a label and any card. */
const LABEL_CARD_GAP = EDGE_LABEL_GAP / 2

/** SAMPLE_SLACK is added to every distance a line keeps: a line is checked at points about 4 units apart, and may pass a box a little nearer between two of them. */
const SAMPLE_SLACK = 0.5

/** EdgeGeometry is one edge as the canvas draws it: its SVG path, its label's centre (React Flow's EdgeText centres the label there), and the box holding the whole line and its label (the canvas frames a definition on every card and every such box). */
export interface EdgeGeometry {
  path: string
  labelX: number
  labelY: number
  bounds: CanvasBox
}

interface Box {
  left: number
  top: number
  right: number
  bottom: number
}

const centerOf = (b: CanvasBox): Point => ({ x: b.x + b.width / 2, y: b.y + b.height / 2 })
const along = (p: Point, d: Point, k: number): Point => ({ x: p.x + d.x * k, y: p.y + d.y * k })
const dot = (p: Point, d: Point) => p.x * d.x + p.y * d.y
const unit = (d: Point): Point => {
  const length = Math.hypot(d.x, d.y) || 1
  return { x: d.x / length, y: d.y / length }
}
const fmt = (p: Point) => `${+p.x.toFixed(2)},${+p.y.toFixed(2)}`
const edgesOf = (b: CanvasBox): Box => ({ left: b.x, top: b.y, right: b.x + b.width, bottom: b.y + b.height })
const widen = (b: Box, d: number): Box => ({ left: b.left - d, top: b.top - d, right: b.right + d, bottom: b.bottom + d })
/** near is whether two boxes lie within d of each other: the prefilter every clearance check runs first. */
const near = (a: Box, b: Box, d: number) => a.left - d <= b.right && b.left - d <= a.right && a.top - d <= b.bottom && b.top - d <= a.bottom
const boxOfPoints = (ps: readonly Point[]): Box => ({ left: Math.min(...ps.map((p) => p.x)), top: Math.min(...ps.map((p) => p.y)), right: Math.max(...ps.map((p) => p.x)), bottom: Math.max(...ps.map((p) => p.y)) })
const union = (a: Box, b: Box): Box => ({ left: Math.min(a.left, b.left), top: Math.min(a.top, b.top), right: Math.max(a.right, b.right), bottom: Math.max(a.bottom, b.bottom) })
/** extent is how far along the unit vector n a box reaches. */
const extent = (b: Box, n: Point) => Math.max(dot({ x: b.left, y: b.top }, n), dot({ x: b.right, y: b.top }, n), dot({ x: b.left, y: b.bottom }, n), dot({ x: b.right, y: b.bottom }, n))

/** halfExtent is half a w-by-h box's extent along the unit vector n. */
const halfExtent = (size: { width: number; height: number }, n: Point) => (Math.abs(n.x) * size.width + Math.abs(n.y) * size.height) / 2

/** beside is the centre of a label whose nearest point lies EDGE_LABEL_GAP past p along n. */
const beside = (p: Point, n: Point, label: { width: number; height: number }): Point => along(p, n, EDGE_LABEL_GAP + halfExtent(label, n))

const boxAround = (c: Point, size: { width: number; height: number }): Box => ({ left: c.x - size.width / 2, top: c.y - size.height / 2, right: c.x + size.width / 2, bottom: c.y + size.height / 2 })

/** exitPoint is where a ray from p (inside box) along the unit vector d leaves box; p itself for no direction. */
function exitPoint(box: CanvasBox, p: Point, d: Point): Point {
  const tx = d.x > 0 ? (box.x + box.width - p.x) / d.x : d.x < 0 ? (box.x - p.x) / d.x : Infinity
  const ty = d.y > 0 ? (box.y + box.height - p.y) / d.y : d.y < 0 ? (box.y - p.y) / d.y : Infinity
  const k = Math.min(tx, ty)
  return Number.isFinite(k) ? along(p, d, k) : p
}

const cubicAt = (c: readonly Point[], t: number): Point => {
  const u = 1 - t
  const [a, b, d, e] = [u * u * u, 3 * u * u * t, 3 * u * t * t, t * t * t]
  return { x: a * c[0].x + b * c[1].x + d * c[2].x + e * c[3].x, y: a * c[0].y + b * c[1].y + d * c[2].y + e * c[3].y }
}

/** samples is points along the cubic c, its two ends and its middle (t = 1/2) included, at most about 4 units apart. */
function samples(c: readonly Point[]): Point[] {
  const reach = Math.hypot(c[1].x - c[0].x, c[1].y - c[0].y) + Math.hypot(c[2].x - c[1].x, c[2].y - c[1].y) + Math.hypot(c[3].x - c[2].x, c[3].y - c[2].y)
  const count = 2 * Math.min(200, Math.max(16, Math.ceil(reach / 8)))
  return Array.from({ length: count + 1 }, (_, i) => cubicAt(c, i / count))
}

const distanceTo = (p: Point, b: Box) => Math.hypot(Math.max(b.left - p.x, 0, p.x - b.right), Math.max(b.top - p.y, 0, p.y - b.bottom))
const boxDistance = (a: Box, b: Box) => Math.hypot(Math.max(b.left - a.right, 0, a.left - b.right), Math.max(b.top - a.bottom, 0, a.top - b.bottom))
const strictlyInside = (p: Point, b: Box) => p.x > b.left + 0.5 && p.x < b.right - 0.5 && p.y > b.top + 0.5 && p.y < b.bottom - 0.5

/** outermost is the point of the cubic c farthest along n, found exactly (where the derivative along n is zero, or an end); a line square to n (every point as far) gives its midpoint. */
function outermost(c: readonly Point[], n: Point): Point {
  const [a0, a1, a2, a3] = c.map((p) => dot(p, n))
  if (Math.max(a0, a1, a2, a3) - Math.min(a0, a1, a2, a3) < 0.01) return cubicAt(c, 0.5)
  // f'(t)/3 = A t^2 + B t + C
  const [A, B, C] = [a1 - a0 - 2 * (a2 - a1) + (a3 - a2), 2 * (a2 - a1) - 2 * (a1 - a0), a1 - a0]
  const ts = [0, 1]
  if (Math.abs(A) < 1e-9) {
    if (Math.abs(B) > 1e-9) ts.push(-C / B)
  } else {
    const disc = B * B - 4 * A * C
    if (disc >= 0) ts.push((-B + Math.sqrt(disc)) / (2 * A), (-B - Math.sqrt(disc)) / (2 * A))
  }
  return ts
    .filter((t) => t >= 0 && t <= 1)
    .map((t) => cubicAt(c, t))
    .reduce((best, p) => (dot(p, n) > dot(best, n) ? p : best))
}

/** The cards an edge is drawn among: its own two (it may start and end on their border, never run inside them) and every other card on the canvas (it keeps a gap from them). */
interface Scene {
  own: Box[]
  others: Box[]
}

/** A line laid out: its points and the box round them. */
interface Line {
  box: Box
  points: Point[]
}

/** What the groups routed before hold: their labels and their lines. */
interface Placed {
  labels: Box[]
  lines: Line[]
}

/** One lane laid out on one candidate route. */
interface Laid {
  curve: Point[]
  points: Point[]
  at: Point
  label: Box
  straight: boolean
  /** the box round the curve's control points (which holds the curve) and its label */
  box: Box
  bow: number
}

/** A candidate route for a lane: the curve at a bow, the side its label goes (n), and the largest bow its search tries (worked out only when the search goes past a bow of 0). */
interface Candidate {
  curveAt: (bow: number) => Point[]
  n: Point
  straight: boolean
  limit: () => number
}

/** once is f, worked out the first time it is asked for. */
function once(f: () => number): () => number {
  let value: number | undefined
  return () => (value ??= f())
}

function layOut(c: Candidate, bow: number, text: string): Laid {
  const curve = c.curveAt(bow)
  const points = samples(curve)
  const size = edgeLabelSize(text)
  const at = beside(outermost(curve, c.n), c.n, size)
  const label = boxAround(at, size)
  return { curve, points, at, label, straight: c.straight, box: union(boxOfPoints(curve), label), bow }
}

/**
 * breaches counts what a laid lane runs into, each obstacle once: a card
 * of its own it runs inside, another card its line comes within a gap of,
 * a label its line comes within two gaps of, a card its label comes within
 * LABEL_CARD_GAP of, a label its label comes within a gap of, a line its
 * label comes within two gaps of. `mine` counts those that are the same
 * step's earlier lanes to the same step. Each check first meets the boxes,
 * so a line is only measured against what lies near it.
 */
function breaches(l: Laid, scene: Scene, placed: Placed, mine: readonly Laid[]): { total: number; mine: number } {
  let total = 0
  let own = 0
  const lineNear = (b: Box, d: number) => near(b, l.box, d) && l.points.some((p) => distanceTo(p, b) < d)
  const labelNearLine = (line: Line) => near(line.box, l.label, 2 * EDGE_LABEL_GAP + SAMPLE_SLACK) && line.points.some((p) => distanceTo(p, l.label) < 2 * EDGE_LABEL_GAP + SAMPLE_SLACK)
  for (const b of scene.own) {
    if (near(b, l.box, 0) && l.points.some((p) => strictlyInside(p, b))) total++
    if (boxDistance(l.label, b) < LABEL_CARD_GAP) total++
  }
  for (const b of scene.others) {
    if (lineNear(b, EDGE_LABEL_GAP + SAMPLE_SLACK)) total++
    if (boxDistance(l.label, b) < LABEL_CARD_GAP) total++
  }
  for (const b of placed.labels) {
    if (lineNear(b, 2 * EDGE_LABEL_GAP + SAMPLE_SLACK)) total++
    if (boxDistance(l.label, b) < EDGE_LABEL_GAP) total++
  }
  for (const line of placed.lines) if (labelNearLine(line)) total++
  for (const m of mine) {
    const hits = (lineNear(m.label, 2 * EDGE_LABEL_GAP + SAMPLE_SLACK) ? 1 : 0) + (boxDistance(l.label, m.label) < EDGE_LABEL_GAP ? 1 : 0) + (labelNearLine(m) ? 1 : 0)
    total += hits
    own += hits
  }
  return { total, mine: own }
}

/** endsBlocked is whether a route's ends lie where no bow can take them clear: within a gap of another card, or inside the other card of their own (cards dragged onto each other). */
function endsBlocked(l: Laid, scene: Scene): boolean {
  const [start, end] = [l.curve[0], l.curve[3]]
  return scene.others.some((b) => distanceTo(start, b) < EDGE_LABEL_GAP + SAMPLE_SLACK || distanceTo(end, b) < EDGE_LABEL_GAP + SAMPLE_SLACK) || strictlyInside(start, scene.own[1]) || strictlyInside(end, scene.own[0])
}

/**
 * searchBow finds the smallest bow at which a candidate clears: every
 * BOW_STEP up to BOW_LINEAR, then doubling up to its limit, and the last
 * step narrowed down to a unit. A candidate whose ends no bow can clear
 * (endsBlocked) is not searched past its bow of 0.
 */
function searchBow(c: Candidate, text: string, clears: (l: Laid) => boolean, scene: Scene): Laid | undefined {
  const at = (bow: number) => layOut(c, bow, text)
  let low = 0
  let laid = at(0)
  if (clears(laid)) return laid
  if (endsBlocked(laid, scene)) return undefined
  for (let bow = BOW_STEP; low < c.limit(); bow = bow < BOW_LINEAR ? bow + BOW_STEP : bow * 2) {
    const high = Math.min(bow, c.limit())
    laid = at(high)
    if (clears(laid)) {
      let [lo, hi, best] = [low, high, laid]
      while (hi - lo > 1) {
        const mid = (lo + hi) / 2
        const m = at(mid)
        if (clears(m)) [hi, best] = [mid, m]
        else lo = mid
      }
      return best
    }
    low = high
  }
  return undefined
}

/**
 * layGroup lays out the edges from one step to the same step, its lanes in
 * order. Each lane takes its first candidate route (in the route's order of
 * preference) that clears at some bow, at the smallest such bow; a lane
 * that clears on no candidate (cards touching or overlapping) takes the
 * route it tried with the fewest breaches among those that clear the same
 * step's earlier lanes, so its own lanes never overlap.
 */
function layGroup(lanes: readonly string[], scene: Scene, placed: Placed, candidatesFor: (k: number, mine: readonly Laid[]) => Candidate[]): Laid[] {
  const mine: Laid[] = []
  for (let k = 0; k < lanes.length; k++) {
    const candidates = candidatesFor(k, mine)
    // every route tried, with what it runs into, for the fallback
    const scored: { l: Laid; b: { total: number; mine: number } }[] = []
    const clears = (l: Laid) => {
      const b = breaches(l, scene, placed, mine)
      scored.push({ l, b })
      return b.total === 0
    }
    let laid: Laid | undefined
    for (const c of candidates) {
      laid = searchBow(c, lanes[k], clears, scene)
      if (laid) break
    }
    if (!laid) {
      const own = scored.filter((x) => x.b.mine === 0).sort((x, y) => x.b.total - y.b.total || x.l.bow - y.l.bow)
      laid = own[0]?.l
      // no tried route clears the earlier lanes: bow the first candidate
      // out until it does, a bounded way further
      for (let bow = candidates[0].limit() + BOW_STEP; !laid && bow <= candidates[0].limit() + 2 * ARC_REACH; bow *= 2) {
        const l = layOut(candidates[0], bow, lanes[k])
        if (breaches(l, scene, placed, mine).mine === 0) laid = l
      }
      laid ??= scored[0].l
    }
    mine.push(laid)
  }
  return mine
}

/** limitFor is, for a loop, a bow at which a curve whose outermost point lies at least 3/4 of the way from its ends to its control points passes every card and label along n, with its own label and the gaps. */
function limitFor(n: Point, ends: readonly Point[], base: number, scene: Scene, placed: Placed, mine: readonly Laid[], text: string): number {
  const farthest = Math.max(...[...scene.own, ...scene.others, ...placed.labels, ...placed.lines.map((l) => l.box), ...mine.map((m) => m.box)].map((b) => extent(b, n)))
  const near = Math.min(...ends.map((p) => dot(p, n)))
  const far = Math.max(...ends.map((p) => dot(p, n)))
  const needed = farthest + 2 * halfExtent(edgeLabelSize(text), n) + 4 * EDGE_LABEL_GAP
  return Math.max(0, (needed - near / 4) / 0.75 - far - base)
}

/**
 * arcLimit is the bow at which an arc passes beyond every card and label
 * it runs by, with the gaps: the search reaches a bow that clears, when
 * one does. Both of the arc's control points lie at one distance O along
 * n, so at t its point lies at (1-t)^3 a0 + t^3 a3 + 3t(1-t) O along n
 * (a0, a3 its ends') and at x0 + (x3 - x0)(3t^2 - 2t^3) across, whatever
 * O: for each obstacle, the O that puts the arc past it wherever the arc
 * runs across it follows. An obstacle across an end no bow passes, and one
 * near an end only a bow out of proportion does: the limit stops at
 * ARC_REACH past the arc's own span, where the search fails on this side
 * and the next side, or the fallback, takes the lane.
 */
function arcLimit(n: Point, start: Point, end: Point, scene: Scene, placed: Placed, mine: readonly Laid[], text: string): number {
  const tangent = { x: Math.abs(n.y), y: Math.abs(n.x) }
  const [a0, a3, x0, x3] = [dot(start, n), dot(end, n), dot(start, tangent), dot(end, tangent)]
  const reach = (b: Box) => [Math.min(dot({ x: b.left, y: b.top }, tangent), dot({ x: b.right, y: b.bottom }, tangent)), Math.max(dot({ x: b.left, y: b.top }, tangent), dot({ x: b.right, y: b.bottom }, tangent))]
  const label = 2 * halfExtent(edgeLabelSize(text), n) + 2 * EDGE_LABEL_GAP
  const obstacles: [Box, number][] = [
    ...scene.others.map((b): [Box, number] => [b, EDGE_LABEL_GAP + SAMPLE_SLACK + label]),
    ...[...placed.labels, ...mine.map((m) => m.label)].map((b): [Box, number] => [b, 2 * EDGE_LABEL_GAP + SAMPLE_SLACK + label]),
    ...placed.lines.map((l): [Box, number] => [l.box, 2 * EDGE_LABEL_GAP + SAMPLE_SLACK + label]),
  ]
  let needed = Math.max(a0, a3) + BACK_EDGE_BOW
  for (const [b, gap] of obstacles) {
    const [lo, hi] = reach(widen(b, gap))
    if (Math.max(lo, Math.min(x0, x3)) > Math.min(hi, Math.max(x0, x3))) continue
    for (let i = 1; i < 64; i++) {
      const t = i / 64
      const x = x0 + (x3 - x0) * (3 * t * t - 2 * t * t * t)
      if (x < lo || x > hi) continue
      needed = Math.max(needed, (extent(b, n) + gap - (1 - t) ** 3 * a0 - t ** 3 * a3) / (3 * t * (1 - t)))
    }
  }
  return Math.min(Math.abs(x3 - x0) + ARC_REACH, Math.max(0, Math.ceil(needed - Math.max(a0, a3) - BACK_EDGE_BOW) + BOW_STEP))
}

/** ARC_REACH is how much further than its own span an arc may bow before its side gives way to another. */
const ARC_REACH = 360

/** The sides an arc takes away from the edges back: above a row, right of a column (the edges back take the other: below, left). */
const UP = { x: 0, y: -1 }
const RIGHT = { x: 1, y: 0 }
const neg = (p: Point): Point => ({ x: -p.x, y: -p.y })

/**
 * arc is a curve out of one side of the source card and into the same side
 * of the target card, n that side's outward normal: it leaves and enters a
 * quarter of the side from its middle toward the other card (the mockups'
 * y 300 and 150 on cards centred near 315 and 125), further out for each
 * lane and outside the same step's earlier labels, never past the side's
 * ends; both control points lie along n, past the farther end by
 * BACK_EDGE_BOW and the bow, so the curve leaves the source outward and
 * enters the target inward, its arrowhead outside the card pointing in.
 */
function arc(s: CanvasBox, t: CanvasBox, n: Point, k: number, mine: readonly Laid[], scene: Scene, placed: Placed, text: string): Candidate {
  const a = centerOf(s)
  const b = centerOf(t)
  const tangent = { x: Math.abs(n.y), y: Math.abs(n.x) }
  const toward = dot({ x: b.x - a.x, y: b.y - a.y }, tangent) >= 0 ? 1 : -1
  const attach = (box: CanvasBox, c: Point, dir: number) => {
    const half = halfExtent(box, tangent)
    let at = dot(c, tangent) + dir * (half / 2 - k * LANE_STEP)
    for (const m of mine) {
      const [lo, hi] = [dot({ x: m.label.left, y: m.label.top }, tangent), dot({ x: m.label.right, y: m.label.bottom }, tangent)]
      // three gaps: the two a line keeps from a label, and one for the
      // arm's curl toward the other card as it runs past the label
      at = dir > 0 ? Math.min(at, lo - 3 * EDGE_LABEL_GAP) : Math.max(at, hi + 3 * EDGE_LABEL_GAP)
    }
    at = Math.max(dot(c, tangent) - half + EDGE_LABEL_GAP, Math.min(dot(c, tangent) + half - EDGE_LABEL_GAP, at))
    return along(along(c, n, halfExtent(box, n)), tangent, at - dot(c, tangent))
  }
  const start = attach(s, a, toward)
  const end = attach(t, b, -toward)
  const curveAt = (bow: number) => {
    const out = Math.max(dot(start, n), dot(end, n)) + BACK_EDGE_BOW + bow
    return [start, along(start, n, out - dot(start, n)), along(end, n, out - dot(end, n)), end]
  }
  return { curveAt, n, straight: false, limit: once(() => arcLimit(n, start, end, scene, placed, mine, text)) }
}

/**
 * The forward line: straight between the two cards, on the line joining
 * their centres, so cards side by side are joined side to side and stacked
 * ones bottom to top, and the line leaves one card and enters the other
 * along it. Its label sits beside it: above a line that runs more across
 * than down (the mockups' `top:84px` over a line at y 110), right of one
 * that runs more down (`left:562px` beside a line at x 554).
 */
function straight(s: CanvasBox, t: CanvasBox): Candidate {
  const a = centerOf(s)
  const b = centerOf(t)
  const u = unit({ x: b.x - a.x, y: b.y - a.y })
  const p = { x: u.y, y: -u.x }
  const n = (Math.abs(u.x) >= Math.abs(u.y) ? p.y > 0 : p.x < 0) ? neg(p) : p
  const start = exitPoint(s, a, u)
  const end = exitPoint(t, b, neg(u))
  const third = (k: number) => ({ x: start.x + ((end.x - start.x) * k) / 3, y: start.y + ((end.y - start.y) * k) / 3 })
  return { curveAt: () => [start, third(1), third(2), end], n, straight: true, limit: () => 0 }
}

/**
 * corner is a loop round one corner of a card, (sx, sy) that corner's
 * outward directions: out of its horizontal side and into its vertical
 * one, both control points along the sides' outward normals, so it leaves
 * the card outward and enters it inward. Its label sits past the loop's
 * outermost point, diagonally out of the corner.
 */
function corner(s: CanvasBox, sx: number, sy: number, k: number, mine: readonly Laid[], scene: Scene, placed: Placed, text: string): Candidate {
  const cx = sx > 0 ? s.x + s.width : s.x
  const cy = sy < 0 ? s.y : s.y + s.height
  const reach = Math.min(SELF_LOOP.reach + k * SELF_LOOP.laneStep, s.width - EDGE_LABEL_GAP, s.height - EDGE_LABEL_GAP)
  const n = { x: sx * Math.SQRT1_2, y: sy * Math.SQRT1_2 }
  const curveAt = (grow: number) => {
    const bow = SELF_LOOP.bow + grow
    return [
      { x: cx - sx * reach, y: cy },
      { x: cx - sx * reach, y: cy + sy * bow },
      { x: cx + sx * bow, y: cy - sy * reach },
      { x: cx, y: cy - sy * reach },
    ]
  }
  return { curveAt, n, straight: false, limit: once(() => limitFor(n, [{ x: cx, y: cy }], 0, scene, placed, mine, text) * 1.5) }
}

/**
 * candidates gives a lane's routes in their order of preference.
 * - forward: the straight line (the first lane only), then an arc on the
 *   label's side, away from the edges back (above a row, right of a
 *   column), then an arc on the other side;
 * - back: an arc out of the later card's side and into the earlier card's
 *   same side, below a row and left of a column as the mockups draw it
 *   (`M470,300 C 410,300 410,150 464,150`; a row's left side faces the
 *   cards before it), then the other side;
 * - self: a loop round the card's top-right corner, where no line leaves or
 *   enters (they use a side's middle or a quarter from it), then the other
 *   corners.
 * Rows and columns are told apart by the cards' centres.
 */
function candidates(route: EdgeRoute, s: CanvasBox, t: CanvasBox, k: number, mine: readonly Laid[], scene: Scene, placed: Placed, text: string): Candidate[] {
  if (route === 'self') {
    return [
      [1, -1],
      [-1, -1],
      [1, 1],
      [-1, 1],
    ].map(([sx, sy]) => corner(s, sx, sy, k, mine, scene, placed, text))
  }
  const a = centerOf(s)
  const b = centerOf(t)
  const row = Math.abs(b.x - a.x) >= Math.abs(b.y - a.y)
  const away = row ? UP : RIGHT
  const sides = route === 'back' ? [neg(away), away] : [away, neg(away)]
  const arcs = sides.map((n) => arc(s, t, n, k, mine, scene, placed, text))
  return route === 'forward' && k === 0 ? [straight(s, t), ...arcs] : arcs
}

function geometryOf(l: Laid): EdgeGeometry {
  const [p0, p1, p2, p3] = l.curve
  const box = union(boxOfPoints(l.points), l.label)
  return {
    path: l.straight ? `M${fmt(p0)} L${fmt(p3)}` : `M${fmt(p0)} C${fmt(p1)} ${fmt(p2)} ${fmt(p3)}`,
    labelX: l.at.x,
    labelY: l.at.y,
    bounds: { x: box.left, y: box.top, width: box.right - box.left, height: box.bottom - box.top },
  }
}

function sceneOf(source: CanvasBox, target: CanvasBox, others: readonly CanvasBox[]): Scene {
  return { own: [edgesOf(source), edgesOf(target)], others: others.map(edgesOf) }
}

function layEdges(route: EdgeRoute, s: CanvasBox, t: CanvasBox, lanes: readonly string[], scene: Scene, placed: Placed): Laid[] {
  return layGroup(lanes, scene, placed, (k, mine) => candidates(route, s, t, k, mine, scene, placed, lanes[k]))
}

/**
 * definitionGeometry routes every edge of a definition among all its cards
 * (cards maps a step's id to its card): the edges from one step to the
 * same step together, in their lanes (layGroup), each group clear of every
 * card and of the labels and lines of the groups before it. The groups go
 * in one canonical order, whatever the order the edges were added in:
 * loops first, then the shorter spans of the steps' order before the
 * longer, then by the step's order, so arcs nest and an edge is only moved
 * by one in its way. Nothing is routed before every card is measured. An
 * edge whose step or target has no card is left out, as React Flow leaves
 * it out.
 */
export function definitionGeometry(cards: ReadonlyMap<string, CanvasBox>, edges: readonly WorkflowFlowEdge[]): Map<string, EdgeGeometry> {
  const out = new Map<string, EdgeGeometry>()
  if ([...cards.values()].some((b) => !(b.width > 0 && b.height > 0))) return out
  const placed: Placed = { labels: [], lines: [] }
  const groups = new Map<string, WorkflowFlowEdge[]>()
  for (const e of edges) {
    const key = `${e.source}>${e.target}`
    groups.set(key, [...(groups.get(key) ?? []), e])
  }
  const rank = (g: WorkflowFlowEdge[]) => [g[0].data?.span ?? Number.MAX_SAFE_INTEGER, g[0].data?.fromOrder ?? 0, g[0].source, g[0].target] as const
  const ordered = [...groups.values()].sort((x, y) => {
    const [a, b] = [rank(x), rank(y)]
    return a[0] - b[0] || a[1] - b[1] || a[2].localeCompare(b[2]) || a[3].localeCompare(b[3])
  })
  for (const group of ordered) {
    const first = group[0]
    const [s, t] = [cards.get(first.source), cards.get(first.target)]
    if (!s || !t || !first.data) continue
    const lanes = first.data.lanes.length > 0 ? first.data.lanes : ['']
    const laid = layEdges(first.data.route, s, t, lanes, sceneOf(s, t, othersOf(cards, first.source, first.target)), placed)
    for (const e of group) out.set(e.id, geometryOf(laid[Math.max(0, Math.min(laid.length - 1, e.data?.lane ?? 0))]))
    placed.labels.push(...laid.map((l) => l.label))
    placed.lines.push(...laid.map((l) => ({ box: boxOfPoints(l.points), points: l.points })))
  }
  return out
}

/** edgeGeometry routes one edge, with the other lanes from its step to its target, among its own two cards and others, as definitionGeometry does with no earlier edge. */
export function edgeGeometry(data: WorkflowEdgeData, source: CanvasBox, target: CanvasBox, others: readonly CanvasBox[] = []): EdgeGeometry {
  const lanes = data.lanes.length > 0 ? data.lanes : ['']
  const laid = layEdges(data.route, source, target, lanes, sceneOf(source, target, others), { labels: [], lines: [] })
  return geometryOf(laid[Math.max(0, Math.min(laid.length - 1, data.lane))])
}

/** definitionBounds is the box the canvas frames a definition on: every card, and every edge's line and label as definitionGeometry routes them. */
export function definitionBounds(cards: ReadonlyMap<string, CanvasBox>, edges: readonly WorkflowFlowEdge[]): CanvasBox | null {
  const boxes = [...cards.values(), ...[...definitionGeometry(cards, edges).values()].map((g) => g.bounds)]
  if (boxes.length === 0) return null
  const [left, top] = [Math.min(...boxes.map((b) => b.x)), Math.min(...boxes.map((b) => b.y))]
  return { x: left, y: top, width: Math.max(...boxes.map((b) => b.x + b.width)) - left, height: Math.max(...boxes.map((b) => b.y + b.height)) - top }
}

/** FRAME_PADDING is the margin round a framed definition on each side, as a share of the canvas: React Flow's own fitView default (a bare number would be pixels). */
export const FRAME_PADDING = '5%'

/** framing is what the canvas frames a definition on: the box (definitionBounds) and the margin, as fitBounds takes them. */
export function framing(cards: ReadonlyMap<string, CanvasBox>, edges: readonly WorkflowFlowEdge[]): { bounds: CanvasBox; options: { padding: typeof FRAME_PADDING } } | null {
  const bounds = definitionBounds(cards, edges)
  return bounds ? { bounds, options: { padding: FRAME_PADDING } } : null
}

/** cardsOf is every card on the canvas by step id, as React Flow holds it: where it is (mid-drag included) and the size it measured. */
export const cardsOf = (nodes: readonly InternalNode[]): Map<string, CanvasBox> => new Map(nodes.map((n) => [n.id, { x: n.internals.positionAbsolute.x, y: n.internals.positionAbsolute.y, width: n.measured.width ?? 0, height: n.measured.height ?? 0 }]))

/** othersOf is every card but an edge's own two. */
export function othersOf(cards: ReadonlyMap<string, CanvasBox>, source: string, target: string): CanvasBox[] {
  return [...cards].filter(([id]) => id !== source && id !== target).map(([, b]) => b)
}

/** stepOrders extracts every step's own `order` -- the input nextStepOrder (workflowFormat.ts) needs, kept here since callers already have a steps array on hand and this is a one-line map. */
export function stepOrders(steps: readonly WorkflowStepDefinition[]): number[] {
  return steps.map((s) => s.order)
}

/**
 * edgeTargetsForStep lists which OTHER steps a given step's own outgoing
 * edge is allowed to target -- every step in the SAME definition, including
 * itself (a same-step retry loop) and an earlier step (a backward loop,
 * WorkflowEdge.toStepId's own doc comment) -- i.e. every step, no
 * exclusions. Named as its own function (rather than inlined at the one call
 * site) because "which targets are legal" is exactly the kind of rule this
 * module exists to make impossible to get wrong a second time.
 */
export function edgeTargetsForStep(steps: readonly WorkflowStepDefinition[]): WorkflowStepDefinition[] {
  return [...steps].sort((a, b) => a.order - b.order)
}

/** usedOnStatusesForStep returns the onStatus values step already has an outgoing edge for -- workflow_edges_from_status_uniq (migration 000057) allows at most one edge per onStatus per step, so the "add edge" control offers only what remains. */
export function usedOnStatusesForStep(step: WorkflowStepDefinition): Set<string> {
  return new Set((step.edges ?? []).map((e) => e.onStatus))
}
