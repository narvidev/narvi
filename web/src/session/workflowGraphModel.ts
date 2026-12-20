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

import type { WorkflowStepDefinition } from '@narvi/contracts/rest-dtos'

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

/** stepsToEdges converts every step's own outgoing edges into React Flow edges, drawn by onStatus as the mockups draw them (workflowFormat.ts's edgeStatusLook: colour and dash pattern; EDGE_MARKER; the `.flowtag` label) -- see this file's own top comment for why `step.edges ?? []` guards every read. */
export function stepsToEdges(steps: readonly WorkflowStepDefinition[]): Edge[] {
  const out: Edge[] = []
  for (const step of steps) {
    const edges = step.edges ?? []
    for (const edge of edges) {
      const look = edgeStatusLook(edge.onStatus)
      out.push({
        id: `${edge.fromStepId}:${edge.onStatus}:${edge.toStepId}`,
        source: edge.fromStepId,
        target: edge.toStepId,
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
