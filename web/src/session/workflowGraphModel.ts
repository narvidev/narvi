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
/** closeTo is whether two boxes lie within d of each other: the prefilter every clearance check runs first. */
const closeTo = (a: Box, b: Box, d: number) => a.left - d <= b.right && b.left - d <= a.right && a.top - d <= b.bottom && b.top - d <= a.bottom
function boxOfPoints(ps: readonly Point[]): Box {
  const b = { left: Infinity, top: Infinity, right: -Infinity, bottom: -Infinity }
  for (const p of ps) {
    if (p.x < b.left) b.left = p.x
    if (p.x > b.right) b.right = p.x
    if (p.y < b.top) b.top = p.y
    if (p.y > b.bottom) b.bottom = p.y
  }
  return b
}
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
  const a = u * u * u
  const b = 3 * u * u * t
  const d = 3 * u * t * t
  const e = t * t * t
  return { x: a * c[0].x + b * c[1].x + d * c[2].x + e * c[3].x, y: a * c[0].y + b * c[1].y + d * c[2].y + e * c[3].y }
}

/** sampleCount is how many steps samples takes along the cubic c: an even number, so its middle is one of them, and enough for points at most about 4 units apart. */
function sampleCount(c: readonly Point[]): number {
  const reach = Math.hypot(c[1].x - c[0].x, c[1].y - c[0].y) + Math.hypot(c[2].x - c[1].x, c[2].y - c[1].y) + Math.hypot(c[3].x - c[2].x, c[3].y - c[2].y)
  return 2 * Math.min(200, Math.max(16, Math.ceil(reach / 8)))
}

/** samples is points along the cubic c, its two ends and its middle (t = 1/2) included, at most about 4 units apart. */
function samples(c: readonly Point[]): Point[] {
  const count = sampleCount(c)
  routingWork.samples += count + 1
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

/** routingWork counts the work routing does, which a test bounds on a fixed definition: the point-against-box checks it makes and the points of curves it works out. It counts too the lanes that found no clearing route and fell back (a test holds that at none on seeded rows and columns of up to five steps; cards dragged into each other's way can still get there), and what a router kept from its last routing once a card moved: whole groups (reused) and single probes of a search (probesKept). */
export const routingWork = { checks: 0, samples: 0, fallbacks: 0, reused: 0, probesKept: 0 }

/** within is whether p lies within d of b, counted in routingWork. */
function within(p: Point, b: Box, d: number): boolean {
  routingWork.checks++
  return distanceTo(p, b) < d
}

/**
 * Reads is what routing one group read, recorded while it routes so the
 * router can tell, once a card has moved, whether routing the group again
 * would read anything different: every lookup among the cards, the labels
 * and the lines routed before (each looked-up box and its distance, five
 * numbers apiece), and every bound worked out over all of them
 * (limitFor's farthest extent, arcLimit's need). A group none of whose
 * reads a move changes routes the same (createRouter).
 */
interface Reads {
  cards: number[]
  labels: number[]
  lines: number[]
  farthest: { n: Point; value: number }[]
  arcs: { arc: ArcSpan; cardGap: number; otherGap: number; value: number }[]
}

const noReads = (): Reads => ({ cards: [], labels: [], lines: [], farthest: [], arcs: [] })

/** reading is the reads of the group being routed, while the router records them; undefined otherwise (definitionGeometry records nothing). */
let reading: Reads | undefined

/**
 * Witness is one breach a lane that does not clear runs into: a card, a
 * label or a line's chunk routed before, by its box; or one of its own two
 * cards or of its step's earlier lanes (fixed), which stay as they were
 * whenever the router asks the probe again. While the witness stays where
 * it was, the lane still does not clear, whatever else moved.
 */
type Witness = { kind: 'fixed' } | { kind: 'cards' | 'labels' | 'lines'; box: Box }

/** witness is the first breach of the probe being checked, while watching (the router's probes); undefined otherwise. */
let witness: Witness | undefined
let watching = false

/** breach notes the first breach of a watched probe. */
function breach(w: Witness) {
  if (watching && !witness) witness = w
}

/** INDEX_CELL is the side of a cell of BoxIndex, in canvas units: about a card's width. */
const INDEX_CELL = 160

/** BoxIndex is a uniform grid over boxes: what lies near a box is found from the cells it covers, not by measuring every box on the canvas. */
class BoxIndex<T extends { box: Box }> {
  /** what it holds, for the reads it records: the cards, the labels or the lines' chunks */
  private readonly kind: 'cards' | 'labels' | 'lines'
  /** each cell's items, by their place in all */
  private readonly cells = new Map<number, number[]>()
  /** the lookup each item was last found by, so a lookup lists it once */
  private readonly foundBy: number[] = []
  private lookups = 0
  readonly all: T[] = []
  constructor(kind: 'cards' | 'labels' | 'lines') {
    this.kind = kind
  }
  add(item: T) {
    const i = this.all.length
    this.all.push(item)
    this.foundBy.push(0)
    const b = item.box
    for (let ix = Math.floor(b.left / INDEX_CELL); ix <= Math.floor(b.right / INDEX_CELL); ix++) {
      for (let iy = Math.floor(b.top / INDEX_CELL); iy <= Math.floor(b.bottom / INDEX_CELL); iy++) {
        const cell = this.cells.get(ix * 65536 + iy)
        if (cell) cell.push(i)
        else this.cells.set(ix * 65536 + iy, [i])
      }
    }
  }
  /** near is every item whose box comes within d of b. */
  near(b: Box, d: number): T[] {
    return this.nearAny([b], d)
  }
  /** nearAny is every item whose box comes within d of any of boxes, each once: a line is looked up chunk by chunk, never by the box round the whole of it. */
  nearAny(boxes: readonly Box[], d: number): T[] {
    const found: T[] = []
    const lookup = ++this.lookups
    const record = reading?.[this.kind]
    for (const b of boxes) {
      record?.push(b.left, b.top, b.right, b.bottom, d)
      for (let ix = Math.floor((b.left - d) / INDEX_CELL); ix <= Math.floor((b.right + d) / INDEX_CELL); ix++) {
        for (let iy = Math.floor((b.top - d) / INDEX_CELL); iy <= Math.floor((b.bottom + d) / INDEX_CELL); iy++) {
          const cell = this.cells.get(ix * 65536 + iy)
          if (!cell) continue
          for (let j = 0; j < cell.length; j++) {
            const i = cell[j]
            if (this.foundBy[i] === lookup || !closeTo(this.all[i].box, b, d)) continue
            this.foundBy[i] = lookup
            found.push(this.all[i])
          }
        }
      }
    }
    return found
  }
}

/** A card on the canvas, by its step's id. */
interface Card {
  id: string
  box: Box
}

/** The cards an edge is drawn among: its own two (it may start and end on their border, never run inside them) and every other card on the canvas (it keeps a gap from them). */
interface Scene {
  own: Box[]
  ownIds: readonly string[]
  cards: BoxIndex<Card>
}

/** othersNear is every card but the edge's own two within d of any of boxes. */
function othersNear(scene: Scene, boxes: readonly Box[], d: number): Box[] {
  const out: Box[] = []
  for (const c of scene.cards.nearAny(boxes, d)) if (!scene.ownIds.includes(c.id)) out.push(c.box)
  return out
}
const othersAll = (scene: Scene): Box[] => scene.cards.all.filter((c) => !scene.ownIds.includes(c.id)).map((c) => c.box)

/** CHUNK is how many points of a line one of its chunks holds: a line is checked chunk by chunk, each against what lies near the chunk's own box. */
const CHUNK = 12

/** A run of a line's points, with the box round them. */
interface Chunk {
  line: number
  box: Box
  points: Point[]
}

function chunksOf(points: readonly Point[], line: number): Chunk[] {
  const out: Chunk[] = []
  for (let i = 0; i < points.length - 1; i += CHUNK) {
    const run = points.slice(i, i + CHUNK + 1)
    out.push({ line, box: boxOfPoints(run), points: run })
  }
  return out
}

/** CHUNK_SLACK widens the box curveChunks gives a chunk past rounding: the box only decides which points are checked. */
const CHUNK_SLACK = 0.001

/** A chunk of a curve whose points (samples' from..to of count) are worked out the first time they are asked for. */
class CurveChunk implements Chunk {
  readonly line = -1
  readonly box: Box
  private readonly curve: readonly Point[]
  private readonly from: number
  private readonly to: number
  private readonly count: number
  private sampled: Point[] | undefined
  constructor(box: Box, curve: readonly Point[], from: number, to: number, count: number) {
    this.box = box
    this.curve = curve
    this.from = from
    this.to = to
    this.count = count
  }
  get points(): Point[] {
    if (!this.sampled) {
      routingWork.samples += this.to - this.from + 1
      this.sampled = []
      for (let i = this.from; i <= this.to; i++) this.sampled.push(cubicAt(this.curve, i / this.count))
    }
    return this.sampled
  }
}

/**
 * curveChunks is chunksOf the cubic c's samples, each chunk boxed without
 * sampling it and its points worked out only when a check gets past that
 * box: most of a candidate route lies far from anything. The box is the
 * one round the run's two ends, widened along each axis by how far a
 * cubic can stray from the straight line between two of its points h
 * apart in t: h^2 / 8 times the most its second derivative reaches, which
 * is 6 times the larger second difference of its control points. Every
 * sample of the run lies in it.
 */
function curveChunks(c: readonly Point[]): Chunk[] {
  const count = sampleCount(c)
  const bend = (a: (p: Point) => number) => 0.75 * Math.max(Math.abs(a(c[2]) - 2 * a(c[1]) + a(c[0])), Math.abs(a(c[3]) - 2 * a(c[2]) + a(c[1])))
  const [bendX, bendY] = [bend((p) => p.x), bend((p) => p.y)]
  const out: Chunk[] = []
  let start = cubicAt(c, 0)
  for (let i = 0; i < count; i += CHUNK) {
    const last = Math.min(i + CHUNK, count)
    const end = cubicAt(c, last / count)
    const h2 = ((last - i) / count) ** 2
    const [dx, dy] = [bendX * h2 + CHUNK_SLACK, bendY * h2 + CHUNK_SLACK]
    out.push(new CurveChunk({ left: Math.min(start.x, end.x) - dx, top: Math.min(start.y, end.y) - dy, right: Math.max(start.x, end.x) + dx, bottom: Math.max(start.y, end.y) + dy }, c, i, last, count))
    start = end
  }
  return out
}

/** What the groups routed before hold: their labels and their lines' chunks, each indexed. */
interface Placed {
  labels: BoxIndex<{ box: Box }>
  lines: BoxIndex<Chunk>
  lineBoxes: Box[]
}

const nothingPlaced = (): Placed => ({ labels: new BoxIndex('labels'), lines: new BoxIndex('lines'), lineBoxes: [] })

/** One lane laid out on one candidate route. Its points are sampled only when a check needs them. */
interface Laid {
  curve: Point[]
  readonly points: Point[]
  readonly chunks: Chunk[]
  at: Point
  label: Box
  straight: boolean
  /** the box round the curve's control points (which holds the curve) and its label */
  box: Box
  bow: number
  /** its line's chunks and box as place last added them, under that line's number */
  placedAs?: { line: number; chunks: Chunk[]; box: Box }
}

/** A candidate route for a lane: the curve at a bow, the side its label goes (n), the largest bow its search tries (worked out only when the search goes past a bow of 0), and, for an arc, the largest bow searchFar tries. */
interface Candidate {
  curveAt: (bow: number) => Point[]
  n: Point
  straight: boolean
  limit: () => number
  far?: () => number
}

/** once is f, worked out the first time it is asked for. */
function once(f: () => number): () => number {
  let value: number | undefined
  return () => (value ??= f())
}

function layOut(c: Candidate, bow: number, text: string): Laid {
  const curve = c.curveAt(bow)
  const size = edgeLabelSize(text)
  const at = beside(outermost(curve, c.n), c.n, size)
  const label = boxAround(at, size)
  let points: Point[] | undefined
  let chunks: Chunk[] | undefined
  return {
    curve,
    get points() {
      return (points ??= samples(curve))
    },
    get chunks() {
      return (chunks ??= curveChunks(curve))
    },
    at,
    label,
    straight: c.straight,
    box: union(boxOfPoints(curve), label),
    bow,
  }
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
  const label = labelBreaches(l, scene, placed, mine)
  const line = lineBreaches(l, scene, placed, mine)
  return { total: label.total + line.total, mine: label.mine + line.mine }
}

/** labelBreaches is what a lane's label runs into: a card within LABEL_CARD_GAP, a label within a gap, a line within two gaps. It needs none of the lane's own points. */
function labelBreaches(l: Laid, scene: Scene, placed: Placed, mine: readonly Laid[]): { total: number; mine: number } {
  const lineGap = 2 * EDGE_LABEL_GAP + SAMPLE_SLACK
  const nearLabel = (chunks: readonly Chunk[]) => chunks.find((c) => closeTo(c.box, l.label, lineGap) && c.points.some((p) => within(p, l.label, lineGap)))
  let total = 0
  let own = 0
  const hit = (w: Witness) => {
    total++
    breach(w)
  }
  for (const b of scene.own) if (boxDistance(l.label, b) < LABEL_CARD_GAP) hit({ kind: 'fixed' })
  for (const b of othersNear(scene, [l.label], LABEL_CARD_GAP)) if (boxDistance(l.label, b) < LABEL_CARD_GAP) hit({ kind: 'cards', box: b })
  for (const { box: b } of placed.labels.near(l.label, EDGE_LABEL_GAP)) if (boxDistance(l.label, b) < EDGE_LABEL_GAP) hit({ kind: 'labels', box: b })
  const lines = new Map<number, Chunk[]>()
  for (const c of placed.lines.near(l.label, lineGap)) {
    const chunks = lines.get(c.line)
    if (chunks) chunks.push(c)
    else lines.set(c.line, [c])
  }
  for (const chunks of lines.values()) {
    const c = nearLabel(chunks)
    if (c) hit({ kind: 'lines', box: c.box })
  }
  for (const m of mine) {
    const hits = (boxDistance(l.label, m.label) < EDGE_LABEL_GAP ? 1 : 0) + (nearLabel(m.chunks) ? 1 : 0)
    if (hits > 0) breach({ kind: 'fixed' })
    total += hits
    own += hits
  }
  return { total, mine: own }
}

/** lineBreaches is what a lane's line runs into: inside a card of its own, within a gap of another card, within two gaps of a label. points are the line's points it checks: the lane's own, or a few of them for a quick look (clearOf). */
function lineBreaches(l: Laid, scene: Scene, placed: Placed, mine: readonly Laid[], chunks: readonly Chunk[] = l.chunks): { total: number; mine: number } {
  const lineGap = 2 * EDGE_LABEL_GAP + SAMPLE_SLACK
  const cardGap = EDGE_LABEL_GAP + SAMPLE_SLACK
  const lineNear = (b: Box, d: number) => chunks.some((c) => closeTo(c.box, b, d) && c.points.some((p) => within(p, b, d)))
  let total = 0
  let own = 0
  const hit = (w: Witness) => {
    total++
    breach(w)
  }
  for (const b of scene.own) if (closeTo(b, l.box, 0) && chunks.some((c) => closeTo(c.box, b, 0) && c.points.some((p) => strictlyInside(p, b)))) hit({ kind: 'fixed' })
  const reach = chunks.map((c) => c.box)
  for (const b of othersNear(scene, reach, cardGap)) if (lineNear(b, cardGap)) hit({ kind: 'cards', box: b })
  for (const { box: b } of placed.labels.nearAny(reach, lineGap)) if (lineNear(b, lineGap)) hit({ kind: 'labels', box: b })
  for (const m of mine) {
    if (lineNear(m.label, lineGap)) {
      hit({ kind: 'fixed' })
      own++
    }
  }
  return { total, mine: own }
}

/** QUICK_POINTS is how many of a curve's points a quick look checks before its line is sampled in full: a breach among them is a breach of the line. */
const QUICK_POINTS = 24

/** clearOf is whether a lane runs into nothing: its label first, then a quick look at a few of its line's points (any breach there is one of the line), then the whole line. */
function clearOf(l: Laid, scene: Scene, placed: Placed, mine: readonly Laid[]): boolean {
  if (labelBreaches(l, scene, placed, mine).total > 0) return false
  routingWork.samples += QUICK_POINTS + 1
  const quick = Array.from({ length: QUICK_POINTS + 1 }, (_, i): Chunk => {
    const p = cubicAt(l.curve, i / QUICK_POINTS)
    return { line: -1, box: { left: p.x, top: p.y, right: p.x, bottom: p.y }, points: [p] }
  })
  if (lineBreaches(l, scene, placed, mine, quick).total > 0) return false
  return lineBreaches(l, scene, placed, mine).total === 0
}

/** endsBlocked is whether a route's ends lie where no bow can take them clear: within a gap of another card, or inside the other card of their own (cards dragged onto each other). */
function endsBlocked(l: Laid, scene: Scene): boolean {
  const [start, end] = [l.curve[0], l.curve[3]]
  const reach = EDGE_LABEL_GAP + SAMPLE_SLACK
  return othersNear(scene, [boxOfPoints([start]), boxOfPoints([end])], reach).some((b) => distanceTo(start, b) < reach || distanceTo(end, b) < reach) || strictlyInside(start, scene.own[1]) || strictlyInside(end, scene.own[0])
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
    if (clears(laid)) return narrow(at, low, laid, clears)
    low = high
  }
  return undefined
}

/** narrow is the smallest bow that clears between low, which does not, and laid, which does, to a unit. */
function narrow(at: (bow: number) => Laid, low: number, laid: Laid, clears: (l: Laid) => boolean): Laid {
  let [lo, hi, best] = [low, laid.bow, laid]
  while (hi - lo > 1) {
    const mid = (lo + hi) / 2
    const m = at(mid)
    if (clears(m)) [hi, best] = [mid, m]
    else lo = mid
  }
  return best
}

/**
 * searchFar searches every arc again from where searchBow stopped, every
 * FAR_STEP up to its far limit, and gives the one that clears at the
 * smallest bow: this far out, the box the canvas frames grows with the bow,
 * so that counts more than the side. It runs only for a lane none of whose
 * candidates cleared, so a lane that clears within ARC_REACH keeps the
 * route it has.
 */
function searchFar(candidates: readonly Candidate[], text: string, clears: (l: Laid) => boolean, scene: Scene): Laid | undefined {
  let best: Laid | undefined
  for (const c of candidates) {
    const at = (bow: number) => layOut(c, bow, text)
    if (!c.far || endsBlocked(at(0), scene)) continue
    for (let low = c.limit(); low < c.far(); low += FAR_STEP) {
      const laid = at(Math.min(low + FAR_STEP, c.far()))
      if (!clears(laid)) continue
      const found = narrow(at, low, laid, clears)
      if (!best || found.bow < best.bow) best = found
      break
    }
  }
  return best
}

/**
 * layGroup lays out the edges from one step to the same step, its lanes in
 * order. Each lane takes its first candidate route (in the route's order of
 * preference) that clears at some bow, at the smallest such bow; when none
 * does, the arc that clears further out (searchFar). A lane that clears on
 * neither (cards touching or overlapping) takes the route it tried within
 * its candidates' limits with the fewest breaches among those that clear
 * the same step's earlier lanes, so its own lanes never overlap.
 */
function layGroup(lanes: readonly string[], scene: Scene, placed: Placed, candidatesFor: (k: number, mine: readonly Laid[]) => Candidate[], probe?: Probing): Laid[] {
  const mine: Laid[] = []
  for (let k = 0; k < lanes.length; k++) {
    const candidates = candidatesFor(k, mine)
    const clears = (l: Laid) => {
      const check = () => clearOf(l, scene, placed, mine)
      return probe ? probe(l, mine, check) : check()
    }
    // every route tried within the candidates' limits, for the fallback
    const tried: Laid[] = []
    const tries = (l: Laid) => {
      tried.push(l)
      return clears(l)
    }
    let laid: Laid | undefined
    for (const c of candidates) {
      laid = searchBow(c, lanes[k], tries, scene)
      if (laid) break
    }
    laid ??= searchFar(candidates, lanes[k], clears, scene)
    if (!laid) {
      routingWork.fallbacks++
      const scored = tried.map((l) => ({ l, b: breaches(l, scene, placed, mine) }))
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
  const farthest = Math.max(...[...scene.own, ...othersAll(scene), ...placed.labels.all.map((l) => l.box), ...placed.lineBoxes, ...mine.map((m) => m.box)].map((b) => extent(b, n)))
  reading?.farthest.push({ n, value: farthest })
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
 * near an end only a bow out of proportion does: arc stops the search at
 * ARC_REACH past the arc's own span, where this side fails and the next
 * takes the lane, and searchFar at FAR_REACH past it.
 */
function arcLimit(n: Point, start: Point, end: Point, scene: Scene, placed: Placed, mine: readonly Laid[], text: string): number {
  const tangent = { x: Math.abs(n.y), y: Math.abs(n.x) }
  const arc: ArcSpan = { n, tangent, a0: dot(start, n), a3: dot(end, n), x0: dot(start, tangent), x3: dot(end, tangent) }
  const label = 2 * halfExtent(edgeLabelSize(text), n) + 2 * EDGE_LABEL_GAP
  const [cardGap, otherGap] = [EDGE_LABEL_GAP + SAMPLE_SLACK + label, 2 * EDGE_LABEL_GAP + SAMPLE_SLACK + label]
  let needed = Math.max(arc.a0, arc.a3) + BACK_EDGE_BOW
  for (const b of othersAll(scene)) needed = Math.max(needed, arcNeed(arc, b, cardGap))
  for (const b of [...placed.labels.all.map((l) => l.box), ...mine.map((m) => m.label), ...placed.lineBoxes]) needed = Math.max(needed, arcNeed(arc, b, otherGap))
  reading?.arcs.push({ arc, cardGap, otherGap, value: needed })
  return Math.max(0, Math.ceil(needed - Math.max(arc.a0, arc.a3) - BACK_EDGE_BOW) + BOW_STEP)
}

/** ArcSpan is an arc as arcLimit measures it: its side's normal n and the tangent across it, its ends along n (a0, a3) and across (x0, x3). */
interface ArcSpan {
  n: Point
  tangent: Point
  a0: number
  a3: number
  x0: number
  x3: number
}

/** arcNeed is the distance along n an arc's control points must reach to pass the box b with gap wherever the arc runs across it; -Infinity when the arc never runs across it. */
function arcNeed(arc: ArcSpan, b: Box, gap: number): number {
  const { n, tangent, a0, a3, x0, x3 } = arc
  const w = widen(b, gap)
  const [lo, hi] = [Math.min(dot({ x: w.left, y: w.top }, tangent), dot({ x: w.right, y: w.bottom }, tangent)), Math.max(dot({ x: w.left, y: w.top }, tangent), dot({ x: w.right, y: w.bottom }, tangent))]
  if (Math.max(lo, Math.min(x0, x3)) > Math.min(hi, Math.max(x0, x3))) return -Infinity
  let needed = -Infinity
  for (let i = 1; i < 32; i++) {
    const t = i / 32
    const x = x0 + (x3 - x0) * (3 * t * t - 2 * t * t * t)
    if (x < lo || x > hi) continue
    needed = Math.max(needed, (extent(b, n) + gap - (1 - t) ** 3 * a0 - t ** 3 * a3) / (3 * t * (1 - t)))
  }
  return needed
}

/** ARC_REACH is how much further than its own span an arc may bow before its side gives way to another. */
const ARC_REACH = 360

/** FAR_REACH is how much further than its own span an arc may bow when no candidate clears within ARC_REACH, before the fallback takes the lane; FAR_STEP is how far apart the bows tried on the way are. */
const FAR_REACH = 2000
const FAR_STEP = 64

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
 * ends. Where a label routed before stands out from the side in front of
 * that point (an arc spanning the card put it there), the end moves along
 * the side to the nearest point clear of it, so its arm runs out past the
 * label instead of into it. Both control points lie along n, past the
 * farther end by BACK_EDGE_BOW and the bow, so the curve leaves the source
 * outward and enters the target inward, its arrowhead outside the card
 * pointing in.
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
    const [first, last] = [dot(c, tangent) - half + EDGE_LABEL_GAP, dot(c, tangent) + half - EDGE_LABEL_GAP]
    at = Math.max(first, Math.min(last, at))
    // the labels standing out from this side, as spans across it
    const side = along(c, n, halfExtent(box, n))
    const front = edgesOf({ x: Math.min(side.x, side.x + n.x * 4000) - (n.y !== 0 ? half : 0), y: Math.min(side.y, side.y + n.y * 4000) - (n.x !== 0 ? half : 0), width: n.y !== 0 ? 2 * half : 4000, height: n.x !== 0 ? 2 * half : 4000 })
    const spans = placed.labels
      .near(front, 0)
      .filter(({ box: l }) => extent(l, n) > dot(side, n))
      .map(({ box: l }) => [Math.min(dot({ x: l.left, y: l.top }, tangent), dot({ x: l.right, y: l.bottom }, tangent)) - 3 * EDGE_LABEL_GAP, Math.max(dot({ x: l.left, y: l.top }, tangent), dot({ x: l.right, y: l.bottom }, tangent)) + 3 * EDGE_LABEL_GAP])
    const free = (x: number) => spans.every(([lo, hi]) => x <= lo || x >= hi)
    if (!free(at)) {
      const choices = spans.flatMap(([lo, hi]) => [lo, hi]).filter((x) => x >= first && x <= last && free(x))
      if (choices.length > 0) at = choices.reduce((best, x) => (Math.abs(x - at) < Math.abs(best - at) ? x : best))
    }
    return along(side, tangent, at - dot(c, tangent))
  }
  const start = attach(s, a, toward)
  const end = attach(t, b, -toward)
  const curveAt = (bow: number) => {
    const out = Math.max(dot(start, n), dot(end, n)) + BACK_EDGE_BOW + bow
    return [start, along(start, n, out - dot(start, n)), along(end, n, out - dot(end, n)), end]
  }
  const needed = once(() => arcLimit(n, start, end, scene, placed, mine, text))
  const span = Math.abs(dot(end, tangent) - dot(start, tangent))
  return { curveAt, n, straight: false, limit: () => Math.min(needed(), span + ARC_REACH), far: () => Math.min(needed(), span + FAR_REACH) }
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

function cardIndex(cards: ReadonlyMap<string, CanvasBox>): BoxIndex<Card> {
  const index = new BoxIndex<Card>('cards')
  for (const [id, b] of cards) index.add({ id, box: edgesOf(b) })
  return index
}

function sceneOf(index: BoxIndex<Card>, source: string, target: string, sourceBox: CanvasBox, targetBox: CanvasBox): Scene {
  return { own: [edgesOf(sourceBox), edgesOf(targetBox)], ownIds: [source, target], cards: index }
}

/** place adds a group's lanes to what later groups route round. */
function place(placed: Placed, laid: readonly Laid[]) {
  for (const l of laid) {
    const line = placed.lineBoxes.length
    if (l.placedAs?.line !== line) l.placedAs = { line, chunks: chunksOf(l.points, line), box: boxOfPoints(l.points) }
    placed.labels.add({ box: l.label })
    for (const c of l.placedAs.chunks) placed.lines.add(c)
    placed.lineBoxes.push(l.placedAs.box)
  }
}

function layEdges(route: EdgeRoute, s: CanvasBox, t: CanvasBox, lanes: readonly string[], scene: Scene, placed: Placed, probe?: Probing): Laid[] {
  return layGroup(lanes, scene, placed, (k, mine) => candidates(route, s, t, k, mine, scene, placed, lanes[k]), probe)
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
  return routeDefinition(cards, edges).out
}

/** Probing checks one lane laid at one bow for the search (clearOf, as check does): a router may answer from the probe it made last time (routeDefinition). mine is the same step's lanes laid before it. */
type Probing = (l: Laid, mine: readonly Laid[], check: () => boolean) => boolean

/** Probe is one check of a lane laid at one bow, as the router last made it: the lane's curve and label, and whether it cleared; for a lane that cleared, what checking it read, for one that did not, a breach it ran into. */
type Probe = { curve: readonly Point[]; label: Box; straight: boolean } & ({ clear: true; reads: Reads } | { clear: false; witness: Witness | undefined })

/** persists is whether a probe answers as it did: a lane that cleared still does when nothing that changed touches what checking it read; one that did not still does not while its witness stays where it was. */
function persists(probe: Probe, changes: Changes): boolean {
  if (probe.clear) return untouched(probe.reads, changes)
  const w = probe.witness
  if (!w) return false
  if (w.kind === 'fixed') return true
  const moved = w.kind === 'cards' ? changes.cards : w.kind === 'labels' ? changes.labels : changes.chunks
  return !moved.some((b) => b.left === w.box.left && b.top === w.box.top && b.right === w.box.right && b.bottom === w.box.bottom)
}

/** RoutedGroup is one group as the router last routed it: its own two cards, its lanes and their geometry, every probe its search made, in order, and what routing it read besides them. */
interface RoutedGroup {
  s: CanvasBox
  t: CanvasBox
  laid: Laid[]
  geometry: EdgeGeometry[]
  probes: Probe[]
  reads: Reads
}

/** sameLane is whether two lanes lie on the same curve with the same label: they read and draw the same. */
const sameLane = (a: { curve: readonly Point[]; label: Box; straight: boolean }, b: { curve: readonly Point[]; label: Box; straight: boolean }) =>
  a.straight === b.straight && a.curve.every((p, i) => p.x === b.curve[i].x && p.y === b.curve[i].y) && a.label.left === b.label.left && a.label.top === b.label.top && a.label.right === b.label.right && a.label.bottom === b.label.bottom

/** Routed is the router's last routing: the cards it routed among, the edges (edgesKey), and each group by its source and target. */
interface Routed {
  cards: ReadonlyMap<string, CanvasBox>
  edgesKey: string
  groups: Map<string, RoutedGroup>
}

/** Changes is what differs from the last routing, each as its box before and its box after: the cards that moved, and the labels, line chunks and lines of the groups routed again whose lanes moved. */
interface Changes {
  cards: Box[]
  labels: Box[]
  chunks: Box[]
  lines: Box[]
}

const sameBox = (a: CanvasBox, b: CanvasBox) => a.x === b.x && a.y === b.y && a.width === b.width && a.height === b.height

/** movedCards is the cards whose box differs between two routings, before and after; undefined when the cards themselves differ. */
function movedCards(before: ReadonlyMap<string, CanvasBox>, cards: ReadonlyMap<string, CanvasBox>): Changes | undefined {
  if (before.size !== cards.size) return undefined
  const changes: Changes = { cards: [], labels: [], chunks: [], lines: [] }
  for (const [id, b] of cards) {
    const was = before.get(id)
    if (!was) return undefined
    if (!sameBox(was, b)) changes.cards.push(edgesOf(was), edgesOf(b))
  }
  return changes
}

/** noteMoved adds to changes every lane of a group routed again that does not lie where it lay: its label, its line's chunks and its line, before and after. Only cards moved since, so it has the lanes it had. */
function noteMoved(before: readonly Laid[] | undefined, laid: readonly Laid[], changes: Changes) {
  const add = (l: Laid) => {
    changes.labels.push(l.label)
    for (const c of chunksOf(l.points, -1)) changes.chunks.push(c.box)
    changes.lines.push(boxOfPoints(l.points))
  }
  laid.forEach((l, k) => {
    const was = before?.[k]
    if (was && sameLane(was, l)) return
    if (was) add(was)
    add(l)
  })
}

/**
 * untouched is whether routing a group again would read what it read: no
 * change lies within the distance of any box it looked up among the same
 * items (a card, a label, a line's chunk), and none reaches a bound it
 * worked out over all of them (limitFor's farthest extent, arcLimit's
 * need), before or after it changed. Equal reaches count as reached.
 */
function untouched(reads: Reads, changes: Changes): boolean {
  const looked = (record: readonly number[], boxes: readonly Box[]) =>
    boxes.some((b) => {
      for (let i = 0; i < record.length; i += 5) {
        const d = record[i + 4]
        if (b.left - d <= record[i + 2] && record[i] - d <= b.right && b.top - d <= record[i + 3] && record[i + 1] - d <= b.bottom) return true
      }
      return false
    })
  if (looked(reads.cards, changes.cards) || looked(reads.labels, changes.labels) || looked(reads.lines, changes.chunks)) return false
  const others = [...changes.labels, ...changes.lines]
  for (const f of reads.farthest) if ([...changes.cards, ...others].some((b) => extent(b, f.n) >= f.value)) return false
  for (const a of reads.arcs) if (changes.cards.some((b) => arcNeed(a.arc, b, a.cardGap) >= a.value) || others.some((b) => arcNeed(a.arc, b, a.otherGap) >= a.value)) return false
  return true
}

/**
 * routeDefinition is definitionGeometry; given the router's last routing
 * (before) and the edges' key, it records what each group reads and
 * returns this routing for the next. When only cards moved since before,
 * a group whose own two cards did not move and whose reads nothing that
 * changed touches (untouched: neither a moved card, nor a lane of a group
 * routed again before it that moved) keeps its lanes: routing it again
 * would read the same and lay the same. The groups are placed in the same
 * order either way, so the routes are those definitionGeometry gives.
 */
function routeDefinition(cards: ReadonlyMap<string, CanvasBox>, edges: readonly WorkflowFlowEdge[], before?: Routed, edgesKey?: string): { out: Map<string, EdgeGeometry>; routed?: Routed } {
  const out = new Map<string, EdgeGeometry>()
  if ([...cards.values()].some((b) => !(b.width > 0 && b.height > 0))) return { out }
  const index = cardIndex(cards)
  const placed = nothingPlaced()
  const groups = new Map<string, WorkflowFlowEdge[]>()
  for (const e of edges) {
    const key = `${e.source}>${e.target}`
    groups.set(key, [...(groups.get(key) ?? []), e])
  }
  const rank = (g: WorkflowFlowEdge[]) => [g[0].data?.span ?? Number.MAX_SAFE_INTEGER, g[0].data?.fromOrder ?? 0, g[0].source, g[0].target] as const
  const ordered = [...groups.entries()].sort(([, x], [, y]) => {
    const [a, b] = [rank(x), rank(y)]
    return a[0] - b[0] || a[1] - b[1] || a[2].localeCompare(b[2]) || a[3].localeCompare(b[3])
  })
  const changes = before && edgesKey !== undefined && before.edgesKey === edgesKey ? movedCards(before.cards, cards) : undefined
  // its own copy of the cards: a caller may change its map after
  const routed: Routed | undefined = edgesKey === undefined ? undefined : { cards: new Map(cards), edgesKey, groups: new Map() }
  // the reads of the probe being checked, kept only for a probe that clears
  const scratch = noReads()
  for (const [key, group] of ordered) {
    const first = group[0]
    const [s, t] = [cards.get(first.source), cards.get(first.target)]
    if (!s || !t || !first.data) continue
    const lanes = first.data.lanes.length > 0 ? first.data.lanes : ['']
    const was = changes && before?.groups.get(key)
    // the last routing of this group, when its own two cards did not move
    const still = changes && was && sameBox(was.s, s) && sameBox(was.t, t) ? was : undefined
    let kept: RoutedGroup
    if (still && changes && untouched(still.reads, changes) && still.probes.every((pr) => persists(pr, changes))) {
      routingWork.reused++
      kept = still
    } else {
      const reads = noReads()
      const probes: Probe[] = []
      // the search asks its probes in the same order as last time until one
      // answers otherwise; a probe of the same lane, after the same lanes of
      // this step, answers as it did while it persists
      let next = 0
      const probe: Probing | undefined = routed
        ? (l, mine, check) => {
            const prev = still && changes && mine.every((m, i) => still.laid[i] !== undefined && sameLane(m, still.laid[i])) ? still.probes[next] : undefined
            next++
            if (prev && sameLane(prev, l) && persists(prev, changes!)) {
              routingWork.probesKept++
              probes.push(prev)
              return prev.clear
            }
            const own = scratch
            for (const list of [own.cards, own.labels, own.lines, own.farthest, own.arcs]) list.length = 0
            reading = own
            witness = undefined
            watching = true
            let clear: boolean
            try {
              clear = check()
            } finally {
              reading = reads
              watching = false
            }
            probes.push(clear ? { curve: l.curve, label: l.label, straight: l.straight, clear, reads: { cards: own.cards.slice(), labels: own.labels.slice(), lines: own.lines.slice(), farthest: own.farthest.slice(), arcs: own.arcs.slice() } } : { curve: l.curve, label: l.label, straight: l.straight, clear, witness })
            return clear
          }
        : undefined
      reading = routed ? reads : undefined
      let laid: Laid[]
      try {
        laid = layEdges(first.data.route, s, t, lanes, sceneOf(index, first.source, first.target, s, t), placed, probe)
      } finally {
        reading = undefined
      }
      if (changes) noteMoved(was?.laid, laid, changes)
      // a lane laid where it lay keeps its points and geometry
      const lanesKept = laid.map((l, k) => (was && was.laid[k] && sameLane(was.laid[k], l) ? was.laid[k] : l))
      kept = { s, t, laid: lanesKept, geometry: lanesKept.map((l, k) => (was && l === was.laid[k] ? was.geometry[k] : geometryOf(l))), probes, reads }
    }
    for (const e of group) out.set(e.id, kept.geometry[Math.max(0, Math.min(kept.laid.length - 1, e.data?.lane ?? 0))])
    place(placed, kept.laid)
    routed?.groups.set(key, kept)
  }
  return { out, routed }
}

/** edgeGeometry routes one edge, with the other lanes from its step to its target, among its own two cards and others, as definitionGeometry does with no earlier edge. */
export function edgeGeometry(data: WorkflowEdgeData, source: CanvasBox, target: CanvasBox, others: readonly CanvasBox[] = []): EdgeGeometry {
  const lanes = data.lanes.length > 0 ? data.lanes : ['']
  const cards = new Map<string, CanvasBox>([['source', source], ['target', target], ...others.map((b, i): [string, CanvasBox] => [`other${i}`, b])])
  const laid = layEdges(data.route, source, target, lanes, sceneOf(cardIndex(cards), 'source', 'target', source, target), nothingPlaced())
  return geometryOf(laid[Math.max(0, Math.min(laid.length - 1, data.lane))])
}

/** routingKey is every value a definition's routes depend on: each card's box and each edge's route data. Two calls with the same key route the same. */
export function routingKey(cards: ReadonlyMap<string, CanvasBox>, edges: readonly WorkflowFlowEdge[]): string {
  const boxes = [...cards].map(([id, b]) => `${id}:${b.x},${b.y},${b.width},${b.height}`)
  return `${boxes.join('|')}#${edgesKeyOf(edges)}`
}

/** edgesKeyOf is the edges' half of routingKey: each edge's route data. */
function edgesKeyOf(edges: readonly WorkflowFlowEdge[]): string {
  return edges.map((e) => `${e.id}:${e.data?.route}:${e.data?.lane}/${e.data?.lanes.join(',')}:${e.data?.fromOrder}:${e.data?.span}`).join('|')
}

/**
 * createRouter keeps the routes it last worked out and the key they were
 * worked out for (routingKey): it routes again only when a card's box or
 * an edge changes. A render whose cards are not all measured (React Flow
 * measures again a node the canvas replaced, as a selection does) keeps the
 * last routes rather than routing nothing, so a selection reroutes nothing.
 * When only cards moved, it routes again only what the move touches
 * (routeDefinition), and an edge whose lane lies where it lay keeps the
 * very geometry object it had: a drag redraws only the edges it moves.
 * onRoute is told of every routing (a test counts them).
 */
export function createRouter(onRoute?: () => void): (cards: ReadonlyMap<string, CanvasBox>, edges: readonly WorkflowFlowEdge[]) => Map<string, EdgeGeometry> {
  let lastKey: string | undefined
  let last = new Map<string, EdgeGeometry>()
  let routed: Routed | undefined
  return (cards, edges) => {
    if ([...cards.values()].some((b) => !(b.width > 0 && b.height > 0))) return last
    const key = routingKey(cards, edges)
    if (key !== lastKey) {
      onRoute?.()
      const next = routeDefinition(cards, edges, routed, edgesKeyOf(edges))
      last = next.out
      routed = next.routed
      lastKey = key
    }
    return last
  }
}

/**
 * EdgeRoutes holds the routes of the last routing, for each edge to read
 * its own: route works them out (createRouter: again only when a card's box
 * or an edge changes, an edge whose route did not move keeping the very
 * geometry object it had), and notify tells the edges they may have
 * changed. An edge reads its route through useSyncExternalStore, so it is
 * drawn again only when its own route changes: a drag redraws the edges it
 * moves, not every edge. WorkflowEdgeLine.tsx's EdgeGeometryProvider holds
 * one.
 */
export interface EdgeRoutes {
  route: (cards: ReadonlyMap<string, CanvasBox>, edges: readonly WorkflowFlowEdge[]) => ReadonlyMap<string, EdgeGeometry>
  get: (id: string) => EdgeGeometry | undefined
  subscribe: (listener: () => void) => () => void
  notify: () => void
}

export function createEdgeRoutes(): EdgeRoutes {
  const router = createRouter()
  let current: ReadonlyMap<string, EdgeGeometry> = new Map()
  const listeners = new Set<() => void>()
  return {
    route: (cards, edges) => (current = router(cards, edges)),
    get: (id) => current.get(id),
    subscribe: (listener) => {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    notify: () => {
      for (const listener of listeners) listener()
    },
  }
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
