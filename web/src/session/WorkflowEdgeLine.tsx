// WorkflowEdgeLine.tsx -- the workflow canvas's edges (§25.12): every edge
// of a definition routed together among the cards as React Flow holds them
// (workflowGraphModel.ts's definitionGeometry), and the component that draws
// one of them. Split from WorkflowCanvas.tsx so the canvas's edge types
// (workflowEdgeTypes.ts) can name the component without a circular import.
import { createContext, useContext, useMemo } from 'react'
import type { ReactNode } from 'react'
import { BaseEdge, useInternalNodes, useNodes } from '@xyflow/react'
import type { EdgeProps } from '@xyflow/react'

import type { CanvasBox, EdgeGeometry, WorkflowFlowEdge } from './workflowGraphModel'
import { cardsOf, definitionGeometry } from './workflowGraphModel'

/** routingKey is everything a definition's routes depend on: each card's box and each edge's own and route data. Two renders with the same key route the same. */
function routingKey(cards: ReadonlyMap<string, CanvasBox>, edges: readonly WorkflowFlowEdge[]): string {
  const boxes = [...cards].map(([id, b]) => `${id}:${b.x},${b.y},${b.width},${b.height}`)
  const routes = edges.map((e) => `${e.id}:${e.data?.route}:${e.data?.lane}/${e.data?.lanes.join(',')}:${e.data?.fromOrder}:${e.data?.span}`)
  return `${boxes.join('|')}#${routes.join('|')}`
}

const EdgeGeometryContext = createContext<ReadonlyMap<string, EdgeGeometry>>(new Map())

/**
 * EdgeGeometryProvider routes every edge of the definition
 * (workflowGraphModel.ts's definitionGeometry), among the cards as they
 * stand now (their measured size, their position mid-drag included), and
 * hands each edge its own route. Every edge is routed with the others, so
 * none runs over another's label. It routes again only when a card's box
 * or an edge changes (routingKey): a hover or a selection does not, and
 * nothing is routed before the cards are measured. Exported for direct
 * rendering in a test.
 */
export function EdgeGeometryProvider({ edges, children }: { edges: readonly WorkflowFlowEdge[]; children: ReactNode }) {
  const cards = cardsOf(useInternalNodes(useNodes().map((n) => n.id)))
  const key = routingKey(cards, edges)
  // key stands in for cards and edges: it holds every value they route on
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const geometry = useMemo(() => definitionGeometry(cards, edges), [key])
  return <EdgeGeometryContext.Provider value={geometry}>{children}</EdgeGeometryContext.Provider>
}

/**
 * WorkflowEdgeLine draws one edge as EdgeGeometryProvider routes it: a
 * straight line to a later step, a curve out of a side and back into the
 * same side of an earlier step, a loop on its own step, each bowing round
 * any card or label in its way. The cards' handles only anchor the edge
 * for React Flow; the route picks the sides. The line and its label keep
 * the look stepsToEdges gives every edge, through React Flow's own
 * BaseEdge. Exported for direct rendering in a test, as WorkflowStepNode
 * is.
 */
export function WorkflowEdgeLine({ id, style, markerEnd, interactionWidth, label, labelStyle, labelShowBg, labelBgStyle, labelBgPadding, labelBgBorderRadius }: EdgeProps<WorkflowFlowEdge>) {
  const geometry = useContext(EdgeGeometryContext).get(id)
  if (!geometry) return null
  const { path, labelX, labelY } = geometry
  return (
    <BaseEdge
      path={path}
      style={style}
      markerEnd={markerEnd}
      interactionWidth={interactionWidth}
      label={label}
      labelX={labelX}
      labelY={labelY}
      labelStyle={labelStyle}
      labelShowBg={labelShowBg}
      labelBgStyle={labelBgStyle}
      labelBgPadding={labelBgPadding}
      labelBgBorderRadius={labelBgBorderRadius}
    />
  )
}
