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

/** BACK_EDGE_LANE_STEP is how much further apart each further lane of back edges leaves and enters its two sides, so two arrowheads never meet. */
const BACK_EDGE_LANE_STEP = 16

/** BOW_STEP is the coarse step of the search for the smallest bow that clears (bowSearch), which then narrows the last step down to a unit. */
const BOW_STEP = 8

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

/** samples is points along the cubic c, its two ends and its middle (t = 1/2) included, at most about 4 units apart. */
function samples(c: readonly Point[]): Point[] {
  const reach = Math.hypot(c[1].x - c[0].x, c[1].y - c[0].y) + Math.hypot(c[2].x - c[1].x, c[2].y - c[1].y) + Math.hypot(c[3].x - c[2].x, c[3].y - c[2].y)
  const count = 2 * Math.min(200, Math.max(16, Math.ceil(reach / 8)))
  const out: Point[] = []
  for (let i = 0; i <= count; i++) {
    const t = i / count
    const u = 1 - t
    const [a, b, d, e] = [u * u * u, 3 * u * u * t, 3 * u * t * t, t * t * t]
    out.push({ x: a * c[0].x + b * c[1].x + d * c[2].x + e * c[3].x, y: a * c[0].y + b * c[1].y + d * c[2].y + e * c[3].y })
  }
  return out
}

const distanceTo = (p: Point, b: Box) => Math.hypot(Math.max(b.left - p.x, 0, p.x - b.right), Math.max(b.top - p.y, 0, p.y - b.bottom))
const boxDistance = (a: Box, b: Box) => Math.hypot(Math.max(b.left - a.right, 0, a.left - b.right), Math.max(b.top - a.bottom, 0, a.top - b.bottom))
const strictlyInside = (p: Point, b: Box) => p.x > b.left + 0.5 && p.x < b.right - 0.5 && p.y > b.top + 0.5 && p.y < b.bottom - 0.5

/** outermost is the point of points farthest along n: the middle of the run of points that far, so a straight line's (every point as far) is its midpoint. */
function outermost(points: readonly Point[], n: Point): Point {
  const far = Math.max(...points.map((p) => dot(p, n)))
  const first = points.findIndex((p) => dot(p, n) >= far - 0.01)
  const last = points.findLastIndex((p) => dot(p, n) >= far - 0.01)
  return { x: (points[first].x + points[last].x) / 2, y: (points[first].y + points[last].y) / 2 }
}

/** LABEL_CARD_GAP is the least space between a label and any card. */
const LABEL_CARD_GAP = EDGE_LABEL_GAP / 2

/** SAMPLE_SLACK is added to every distance a line keeps: a line is checked at points about 4 units apart, and may pass a box a little nearer between two of them. */
const SAMPLE_SLACK = 0.5

/** The cards an edge is drawn among: its own two (it may start and end on their border, never run inside them) and every other card on the canvas (it keeps a gap from them). */
interface Scene {
  own: Box[]
  others: Box[]
  /** how far along n the farthest card reaches: no bow needs to go past it and a label */
  farthest: (n: Point) => number
}

function sceneOf(source: CanvasBox, target: CanvasBox, others: readonly CanvasBox[]): Scene {
  const all = [source, target, ...others]
  return {
    own: [edgesOf(source), edgesOf(target)],
    others: others.map(edgesOf),
    farthest: (n) => Math.max(...all.map((b) => dot(centerOf(b), n) + halfExtent(b, n))),
  }
}

/** What earlier edges already hold: their labels and their lines (as points). */
interface Laidout {
  labels: Box[]
  lines: Point[][]
}

interface Laid {
  curve: Point[]
  points: Point[]
  at: Point
  label: Box
  straight: boolean
}

/**
 * layLanes lays out the edges from one step to the same step, its lanes in
 * order, every lane's label past its own curve's outermost point along n
 * (so no part of the curve reaches it). curveFor(k, bow, earlier) gives
 * lane k's curve at a bow along n; earlier is the labels of the lanes
 * before it. Each lane takes the smallest bow at which it clears: its line
 * runs inside neither of its own cards, keeps a gap from every other card
 * and two gaps from every label laid before it (an earlier lane's, or an
 * earlier edge's); its label keeps clear of every card, a gap from every
 * label and two gaps from every line laid before it, so each label stays
 * nearer its own line than any other. The bow is searched in BOW_STEP
 * steps, then narrowed to a unit, up to past the farthest card; a lane
 * that cannot clear (cards touching) keeps its smallest bow, never the
 * search's limit.
 */
function layLanes(lanes: readonly string[], n: Point, scene: Scene, before: Laidout, curveFor: (k: number, bow: number, earlier: readonly Box[]) => Point[]): Laid[] {
  const laid: Laid[] = []
  for (let k = 0; k < lanes.length; k++) {
    const size = edgeLabelSize(lanes[k])
    const ownLabels = laid.map((l) => l.label)
    const labels = [...before.labels, ...ownLabels]
    const lines = [...before.lines, ...laid.map((l) => l.points)]
    const lay = (bow: number): Laid => {
      const curve = curveFor(k, bow, ownLabels)
      const points = samples(curve)
      const at = beside(outermost(points, n), n, size)
      return { curve, points, at, label: boxAround(at, size), straight: bow === 0 }
    }
    const clears = (l: Laid) =>
      l.points.every((p) => scene.own.every((b) => !strictlyInside(p, b)) && scene.others.every((b) => distanceTo(p, b) >= EDGE_LABEL_GAP + SAMPLE_SLACK) && labels.every((b) => distanceTo(p, b) >= 2 * EDGE_LABEL_GAP + SAMPLE_SLACK)) &&
      [...scene.own, ...scene.others].every((b) => boxDistance(l.label, b) >= LABEL_CARD_GAP) &&
      labels.every((b) => boxDistance(l.label, b) >= EDGE_LABEL_GAP) &&
      lines.every((line) => line.every((p) => distanceTo(p, l.label) >= 2 * EDGE_LABEL_GAP + SAMPLE_SLACK))
    const base = lay(0)
    const limit = Math.max(0, scene.farthest(n) - Math.min(dot(base.curve[0], n), dot(base.curve[3], n))) / 0.75 + 4 * (halfExtent(size, n) + 3 * EDGE_LABEL_GAP) * (k + 1)
    let found: Laid | undefined = clears(base) ? base : undefined
    for (let bow = BOW_STEP; !found && bow <= limit + BOW_STEP; bow += BOW_STEP) {
      const l = lay(bow)
      if (!clears(l)) continue
      // narrow the last step down to a unit: the smallest bow that clears
      let [low, high, best] = [bow - BOW_STEP, bow, l]
      while (high - low > 1) {
        const mid = (low + high) / 2
        const m = lay(mid)
        if (clears(m)) [high, best] = [mid, m]
        else low = mid
      }
      found = best
    }
    laid.push(found ?? base)
  }
  return laid
}

function geometryOf(l: Laid): EdgeGeometry {
  const [p0, p1, p2, p3] = l.curve
  const xs = [...l.points.map((p) => p.x), l.label.left, l.label.right]
  const ys = [...l.points.map((p) => p.y), l.label.top, l.label.bottom]
  const [left, top] = [Math.min(...xs), Math.min(...ys)]
  return {
    path: l.straight ? `M${fmt(p0)} L${fmt(p3)}` : `M${fmt(p0)} C${fmt(p1)} ${fmt(p2)} ${fmt(p3)}`,
    labelX: l.at.x,
    labelY: l.at.y,
    bounds: { x: left, y: top, width: Math.max(...xs) - left, height: Math.max(...ys) - top },
  }
}

/**
 * forwardLanes is the mockups' forward edge: a straight line between the
 * two cards, on the line joining their centres, so a card side by side is
 * joined side to side and a stacked one bottom to top, and the line never
 * crosses either card. Its label sits beside it: above a line that runs
 * more across than down (the mockups' `top:84px` over a line at y 110),
 * right of one that runs more down (`left:562px` beside a line at x 554);
 * that side is n, away from the back edges (below a row, left of a
 * column). A line that would run by another card or an earlier label, or a
 * further lane from the same step to the same step, bows out along n until
 * it clears (layLanes): its two ends leave each card on the ray from the
 * card's centre to the curve's nearer control point, so the curve leaves
 * each card outward, and further lanes fan out past the earlier lanes'
 * labels.
 */
function forwardLanes(s: CanvasBox, t: CanvasBox, lanes: readonly string[], scene: Scene, before: Laidout): Laid[] {
  const a = centerOf(s)
  const b = centerOf(t)
  const u = unit({ x: b.x - a.x, y: b.y - a.y })
  const across = Math.abs(u.x) >= Math.abs(u.y)
  const p = { x: u.y, y: -u.x }
  const n = (across ? p.y > 0 : p.x < 0) ? { x: -p.x, y: -p.y } : p
  const chord = { x: b.x - a.x, y: b.y - a.y }
  return layLanes(lanes, n, scene, before, (_k, bow) => {
    const c1 = along(along(a, chord, 1 / 3), n, bow)
    const c2 = along(along(a, chord, 2 / 3), n, bow)
    return [exitPoint(s, a, unit({ x: c1.x - a.x, y: c1.y - a.y })), c1, c2, exitPoint(t, b, unit({ x: c2.x - b.x, y: c2.y - b.y }))]
  })
}

/**
 * backLanes is the mockups' edge back to an earlier step (`M470,300 C
 * 410,300 410,150 464,150`): it leaves the later card's side, curves out
 * past both cards and enters the earlier card's same side, away from the
 * forward path between them. Stacked cards use their left side, as the
 * mockups do; cards side by side use their bottom side, since a row's left
 * side faces the cards before it. It leaves and enters a quarter of the
 * side from its middle, toward the other card (the mockups' y 300 and 150
 * on cards centred near 315 and 125), so it never meets a forward edge at
 * a side's middle. Its label sits past the curve's outermost point, outside
 * it (the mockups' `needs_fix` left of the curve). It bows past every card
 * and earlier label it would run by (layLanes). Further lanes leave and
 * enter further apart, outside the earlier lanes' labels, and bow out past
 * them.
 */
function backLanes(s: CanvasBox, t: CanvasBox, lanes: readonly string[], scene: Scene, before: Laidout): Laid[] {
  const a = centerOf(s)
  const b = centerOf(t)
  const sideBySide = Math.abs(b.x - a.x) >= Math.abs(b.y - a.y)
  const n = sideBySide ? { x: 0, y: 1 } : { x: -1, y: 0 }
  const tangent = { x: Math.abs(n.y), y: Math.abs(n.x) }
  const toward = dot({ x: b.x - a.x, y: b.y - a.y }, tangent) >= 0 ? 1 : -1
  /** where lane k leaves or enters box: a quarter of the side from its middle toward the other card, further out for each lane and outside the earlier lanes' labels, never past the side's ends */
  const attach = (box: CanvasBox, c: Point, dir: number, k: number, earlier: readonly Box[]) => {
    const half = halfExtent(box, tangent)
    let at = dot(c, tangent) + dir * (half / 2 - k * BACK_EDGE_LANE_STEP)
    for (const l of earlier) {
      const [lo, hi] = [dot({ x: l.left, y: l.top }, tangent), dot({ x: l.right, y: l.bottom }, tangent)]
      // three gaps: the two a line keeps from a label, and one for the arm's
      // curl toward the other card as it runs past the label
      at = dir > 0 ? Math.min(at, lo - 3 * EDGE_LABEL_GAP) : Math.max(at, hi + 3 * EDGE_LABEL_GAP)
    }
    at = Math.max(dot(c, tangent) - half + EDGE_LABEL_GAP, Math.min(dot(c, tangent) + half - EDGE_LABEL_GAP, at))
    return along(along(c, n, halfExtent(box, n)), tangent, at - dot(c, tangent))
  }
  const laid = layLanes(lanes, n, scene, before, (k, bow, earlier) => {
    const start = attach(s, a, toward, k, earlier)
    const end = attach(t, b, -toward, k, earlier)
    const out = Math.max(dot(start, n), dot(end, n)) + BACK_EDGE_BOW + bow
    return [start, along(start, n, out - dot(start, n)), along(end, n, out - dot(end, n)), end]
  })
  return laid.map((l) => ({ ...l, straight: false }))
}

/**
 * loopLanes is an edge to its own step: a loop round the card's top-right
 * corner, out of the top side and into the right side, where no forward or
 * back edge leaves or enters (they use a side's middle, the left side and
 * the bottom side). Its label sits past the loop's outermost point, up and
 * right of the corner. It bows past any card or earlier label there
 * (layLanes); further lanes reach further along both sides and bow out
 * past the earlier lanes' labels.
 */
function loopLanes(s: CanvasBox, lanes: readonly string[], scene: Scene, before: Laidout): Laid[] {
  const corner = { x: s.x + s.width, y: s.y }
  const laid = layLanes(lanes, { x: Math.SQRT1_2, y: -Math.SQRT1_2 }, scene, before, (k, grow) => {
    const reach = Math.min(SELF_LOOP.reach + k * SELF_LOOP.laneStep, s.width, s.height)
    const bow = SELF_LOOP.bow + grow
    return [
      { x: corner.x - reach, y: corner.y },
      { x: corner.x - reach, y: corner.y - bow },
      { x: corner.x + bow, y: corner.y + reach },
      { x: corner.x, y: corner.y + reach },
    ]
  })
  return laid.map((l) => ({ ...l, straight: false }))
}

function lanesOf(route: EdgeRoute, source: CanvasBox, target: CanvasBox, lanes: readonly string[], scene: Scene, before: Laidout): Laid[] {
  switch (route) {
    case 'self':
      return loopLanes(source, lanes, scene, before)
    case 'back':
      return backLanes(source, target, lanes, scene, before)
    default:
      return forwardLanes(source, target, lanes, scene, before)
  }
}

/**
 * definitionGeometry routes every edge of a definition among all its cards
 * (cards maps a step's id to its card), as the mockups draw each route
 * (forwardLanes, backLanes, loopLanes): the edges from one step to the same
 * step together, in their lanes, and each such group clear of every card
 * and of the labels and lines of the groups before it, in the edges'
 * order. An edge whose step or target has no card is left out, as React
 * Flow leaves it out.
 */
export function definitionGeometry(cards: ReadonlyMap<string, CanvasBox>, edges: readonly WorkflowFlowEdge[]): Map<string, EdgeGeometry> {
  const out = new Map<string, EdgeGeometry>()
  const before: Laidout = { labels: [], lines: [] }
  const groups = new Map<string, WorkflowFlowEdge[]>()
  for (const e of edges) {
    const key = `${e.source}>${e.target}`
    groups.set(key, [...(groups.get(key) ?? []), e])
  }
  for (const group of groups.values()) {
    const first = group[0]
    const [s, t] = [cards.get(first.source), cards.get(first.target)]
    if (!s || !t || !first.data) continue
    const lanes = first.data.lanes.length > 0 ? first.data.lanes : ['']
    const laid = lanesOf(first.data.route, s, t, lanes, sceneOf(s, t, othersOf(cards, first.source, first.target)), before)
    for (const e of group) out.set(e.id, geometryOf(laid[Math.max(0, Math.min(laid.length - 1, e.data?.lane ?? 0))]))
    before.labels.push(...laid.map((l) => l.label))
    before.lines.push(...laid.map((l) => l.points))
  }
  return out
}

/** edgeGeometry routes one edge, with the other lanes from its step to its target, among its own two cards and others, as definitionGeometry does with no earlier edge. */
export function edgeGeometry(data: WorkflowEdgeData, source: CanvasBox, target: CanvasBox, others: readonly CanvasBox[] = []): EdgeGeometry {
  const lanes = data.lanes.length > 0 ? data.lanes : ['']
  const laid = lanesOf(data.route, source, target, lanes, sceneOf(source, target, others), { labels: [], lines: [] })
  return geometryOf(laid[Math.max(0, Math.min(laid.length - 1, data.lane))])
}

/** definitionBounds is the box the canvas frames a definition on: every card, and every edge's line and label as definitionGeometry routes them. */
export function definitionBounds(cards: ReadonlyMap<string, CanvasBox>, edges: readonly WorkflowFlowEdge[]): CanvasBox | null {
  const boxes = [...cards.values(), ...[...definitionGeometry(cards, edges).values()].map((g) => g.bounds)]
  if (boxes.length === 0) return null
  const [left, top] = [Math.min(...boxes.map((b) => b.x)), Math.min(...boxes.map((b) => b.y))]
  return { x: left, y: top, width: Math.max(...boxes.map((b) => b.x + b.width)) - left, height: Math.max(...boxes.map((b) => b.y + b.height)) - top }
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
