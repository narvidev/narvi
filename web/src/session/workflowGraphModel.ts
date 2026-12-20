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
import type { Edge, Node } from '@xyflow/react'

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

/** WorkflowEdgeData is what WorkflowCanvas's edge needs to route one edge: its route, and its lane among every edge from the same step to the same step (`lanes`, their labels in the step's own edge order; this edge is `lanes[lane]`). */
export interface WorkflowEdgeData extends Record<string, unknown> {
  route: EdgeRoute
  lanes: readonly string[]
  lane: number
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
        data: { route: edgeRoute(edge, orderOf), lanes, lane: lanes.indexOf(edge.onStatus) },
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

/** BACK_EDGE_BOW is how far a back edge's control points lie past the side it leaves and enters: the mockups' `C 410,300 410,150` 60 units left of the cards' x 470. */
export const BACK_EDGE_BOW = 60

/** SELF_LOOP is the loop on a step's own top-right corner: it leaves the top side `reach` in from the corner, enters the right side `reach` down from it, its control points `bow` out; each further lane reaches `laneStep` further. */
const SELF_LOOP = { reach: 24, bow: 72, laneStep: 12 } as const

/** BACK_EDGE_LANE_STEP is how much further apart each further lane of back edges leaves and enters its two sides, so the outer curve starts and ends outside the inner one. */
const BACK_EDGE_LANE_STEP = 16

/** EdgeGeometry is one edge as the canvas draws it: its SVG path and its label's centre (React Flow's EdgeText centres the label there). */
export interface EdgeGeometry {
  path: string
  labelX: number
  labelY: number
}

interface LabelBox {
  left: number
  top: number
  right: number
  bottom: number
}

const centerOf = (b: CanvasBox): Point => ({ x: b.x + b.width / 2, y: b.y + b.height / 2 })
const along = (p: Point, d: Point, k: number): Point => ({ x: p.x + d.x * k, y: p.y + d.y * k })
const dot = (p: Point, d: Point) => p.x * d.x + p.y * d.y
const fmt = (p: Point) => `${+p.x.toFixed(2)},${+p.y.toFixed(2)}`
const curvePath = (c: readonly Point[]) => `M${fmt(c[0])} C${fmt(c[1])} ${fmt(c[2])} ${fmt(c[3])}`

/** halfExtent is half a w-by-h box's extent along the unit vector n. */
const halfExtent = (size: { width: number; height: number }, n: Point) => (Math.abs(n.x) * size.width + Math.abs(n.y) * size.height) / 2

/** beside is the centre of a label whose nearest point lies EDGE_LABEL_GAP past p along n. */
const beside = (p: Point, n: Point, label: { width: number; height: number }): Point => along(p, n, EDGE_LABEL_GAP + halfExtent(label, n))

const boxAround = (c: Point, size: { width: number; height: number }): LabelBox => ({ left: c.x - size.width / 2, top: c.y - size.height / 2, right: c.x + size.width / 2, bottom: c.y + size.height / 2 })

/** laneOffsets is how far along n each lane's line lies past the first lane's: a lane's label sits one gap past its own line, and the next lane two gaps past that label, so each label is nearer its own line than any other. */
function laneOffsets(lanes: readonly string[], n: Point): number[] {
  const out = [0]
  for (let i = 1; i < lanes.length; i++) out.push(out[i - 1] + 3 * EDGE_LABEL_GAP + 2 * halfExtent(edgeLabelSize(lanes[i - 1]), n))
  return out
}

/** exitPoint is where a ray from p (inside box) along the unit vector d leaves box. */
function exitPoint(box: CanvasBox, p: Point, d: Point): Point {
  const tx = d.x > 0 ? (box.x + box.width - p.x) / d.x : d.x < 0 ? (box.x - p.x) / d.x : Infinity
  const ty = d.y > 0 ? (box.y + box.height - p.y) / d.y : d.y < 0 ? (box.y - p.y) / d.y : Infinity
  return along(p, d, Math.min(tx, ty))
}

/** samples is 129 points along the cubic c, its two ends included. */
function samples(c: readonly Point[]): Point[] {
  const out: Point[] = []
  for (let i = 0; i <= 128; i++) {
    const t = i / 128
    const u = 1 - t
    const [a, b, d, e] = [u * u * u, 3 * u * u * t, 3 * u * t * t, t * t * t]
    out.push({ x: a * c[0].x + b * c[1].x + d * c[2].x + e * c[3].x, y: a * c[0].y + b * c[1].y + d * c[2].y + e * c[3].y })
  }
  return out
}

const distanceTo = (p: Point, b: LabelBox) => Math.hypot(Math.max(b.left - p.x, 0, p.x - b.right), Math.max(b.top - p.y, 0, p.y - b.bottom))
const boxDistance = (a: LabelBox, b: LabelBox) => Math.hypot(Math.max(b.left - a.right, 0, a.left - b.right), Math.max(b.top - a.bottom, 0, a.top - b.bottom))

/**
 * nestedCurve draws lane `lane` of the curves from one step to the same
 * step, each lane's label past its own curve's outermost point along n
 * (so no part of the curve reaches it): every further lane, from
 * curveFor(k, 0), bows out until it keeps two gaps from every earlier
 * lane's label, which so stays nearer its own curve than any other, and
 * its own label keeps a gap from theirs.
 */
function nestedCurve(lanes: readonly string[], lane: number, n: Point, curveFor: (k: number, grow: number) => Point[]): EdgeGeometry {
  const labels: LabelBox[] = []
  let drawn: EdgeGeometry = { path: '', labelX: 0, labelY: 0 }
  for (let k = 0; k <= lane; k++) {
    const size = edgeLabelSize(lanes[k])
    const lay = (grow: number) => {
      const curve = curveFor(k, grow)
      const points = samples(curve)
      const at = beside(points.reduce((best, p) => (dot(p, n) > dot(best, n) ? p : best)), n, size)
      const label = boxAround(at, size)
      const clear = labels.every((b) => points.every((p) => distanceTo(p, b) >= 2 * EDGE_LABEL_GAP) && boxDistance(label, b) >= EDGE_LABEL_GAP)
      return { curve, at, label, clear }
    }
    let laid = lay(0)
    for (let grow = 2; grow <= 1000 && !laid.clear; grow += 2) laid = lay(grow)
    labels.push(laid.label)
    drawn = { path: curvePath(laid.curve), labelX: laid.at.x, labelY: laid.at.y }
  }
  return drawn
}

/**
 * forwardEdge is the mockups' forward edge: a straight line between the two
 * cards, on the line joining their centres, so a card side by side is
 * joined side to side and a stacked one bottom to top, and the line never
 * crosses either card. Its label sits beside it: above a line that runs
 * more across than down (the mockups' `top:84px` over a line at y 110),
 * right of one that runs more down (`left:562px` beside a line at x 554).
 * Several edges from one step to the same step are parallel lines, each
 * past the previous one's label, so none shares a midpoint.
 */
function forwardEdge(s: CanvasBox, t: CanvasBox, lanes: readonly string[], lane: number): EdgeGeometry {
  const a = centerOf(s)
  const b = centerOf(t)
  const length = Math.hypot(b.x - a.x, b.y - a.y) || 1
  const u = { x: (b.x - a.x) / length, y: (b.y - a.y) / length }
  const across = Math.abs(u.x) >= Math.abs(u.y)
  const p = { x: u.y, y: -u.x }
  const n = (across ? p.y > 0 : p.x < 0) ? { x: -p.x, y: -p.y } : p
  const offsets = laneOffsets(lanes, n)
  const limit = Math.max(0, Math.min(halfExtent(s, n), halfExtent(t, n)) - EDGE_LABEL_GAP)
  const offset = Math.max(-limit, Math.min(limit, offsets[lane] - offsets[offsets.length - 1] / 2))
  const start = exitPoint(s, along(a, n, offset), u)
  const end = exitPoint(t, along(b, n, offset), { x: -u.x, y: -u.y })
  const label = beside({ x: (start.x + end.x) / 2, y: (start.y + end.y) / 2 }, n, edgeLabelSize(lanes[lane]))
  return { path: `M${fmt(start)} L${fmt(end)}`, labelX: label.x, labelY: label.y }
}

/**
 * backEdge is the mockups' edge back to an earlier step (`M470,300 C
 * 410,300 410,150 464,150`): it leaves the later card's side, curves out
 * past both cards and enters the earlier card's same side, away from the
 * forward path between them. Stacked cards use their left side, as the
 * mockups do; cards side by side use their bottom side, since a row's left
 * side faces the cards before it. It leaves and enters a quarter of the
 * side from its middle, toward the other card (the mockups' y 300 and 150
 * on cards centred near 315 and 125), so it never meets a forward edge at
 * a side's middle. Its label sits past the curve's outermost point, outside
 * it (the mockups' `needs_fix` left of the curve). Further lanes start and
 * end further apart and bow out past the earlier lanes' labels.
 */
function backEdge(s: CanvasBox, t: CanvasBox, lanes: readonly string[], lane: number): EdgeGeometry {
  const a = centerOf(s)
  const b = centerOf(t)
  const sideBySide = Math.abs(b.x - a.x) >= Math.abs(b.y - a.y)
  const n = sideBySide ? { x: 0, y: 1 } : { x: -1, y: 0 }
  const tangent = { x: Math.abs(n.y), y: Math.abs(n.x) }
  const toward = dot({ x: b.x - a.x, y: b.y - a.y }, tangent) >= 0 ? 1 : -1
  return nestedCurve(lanes, lane, n, (k, grow) => {
    const sideOf = (box: CanvasBox, c: Point, dir: number) => along(along(c, n, halfExtent(box, n)), tangent, dir * (halfExtent(box, tangent) / 2 - k * BACK_EDGE_LANE_STEP))
    const start = sideOf(s, a, toward)
    const end = sideOf(t, b, -toward)
    const out = Math.max(dot(start, n), dot(end, n)) + BACK_EDGE_BOW + grow
    return [start, along(start, n, out - dot(start, n)), along(end, n, out - dot(end, n)), end]
  })
}

/**
 * selfLoop is an edge to its own step: a loop round the card's top-right
 * corner, out of the top side and into the right side, where no forward or
 * back edge leaves or enters (they use a side's middle, the left side and
 * the bottom side). Its label sits past the loop's outermost point, up and
 * right of the corner. Further lanes reach further along both sides and
 * bow out past the earlier lanes' labels.
 */
function selfLoop(s: CanvasBox, lanes: readonly string[], lane: number): EdgeGeometry {
  const corner = { x: s.x + s.width, y: s.y }
  return nestedCurve(lanes, lane, { x: Math.SQRT1_2, y: -Math.SQRT1_2 }, (k, grow) => {
    const reach = Math.min(SELF_LOOP.reach + k * SELF_LOOP.laneStep, s.width, s.height)
    const bow = SELF_LOOP.bow + grow
    return [
      { x: corner.x - reach, y: corner.y },
      { x: corner.x - reach, y: corner.y - bow },
      { x: corner.x + bow, y: corner.y + reach },
      { x: corner.x, y: corner.y + reach },
    ]
  })
}

/** edgeGeometry routes one edge between its two cards as the mockups draw its route (forwardEdge, backEdge, selfLoop). */
export function edgeGeometry(data: WorkflowEdgeData, source: CanvasBox, target: CanvasBox): EdgeGeometry {
  const lanes = data.lanes.length > 0 ? data.lanes : ['']
  const lane = Math.max(0, Math.min(lanes.length - 1, data.lane))
  switch (data.route) {
    case 'self':
      return selfLoop(source, lanes, lane)
    case 'back':
      return backEdge(source, target, lanes, lane)
    default:
      return forwardEdge(source, target, lanes, lane)
  }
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
