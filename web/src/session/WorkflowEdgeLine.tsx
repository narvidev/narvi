// WorkflowEdgeLine.tsx -- the workflow canvas's edges (§25.12): every edge
// of a definition routed together among the cards as React Flow holds them
// (workflowGraphModel.ts's definitionGeometry), and the component that draws
// one of them. Split from WorkflowCanvas.tsx so the canvas's edge types
// (workflowEdgeTypes.ts) can name the component without a circular import.
import { createContext, useContext } from 'react'
import type { ReactNode } from 'react'
import { BaseEdge, useInternalNodes, useNodes } from '@xyflow/react'
import type { EdgeProps } from '@xyflow/react'

import type { EdgeGeometry, WorkflowFlowEdge } from './workflowGraphModel'
import { cardsOf, definitionGeometry } from './workflowGraphModel'

const EdgeGeometryContext = createContext<ReadonlyMap<string, EdgeGeometry>>(new Map())

/**
 * EdgeGeometryProvider routes every edge of the definition once per render
 * (workflowGraphModel.ts's definitionGeometry), among the cards as they
 * stand now (their measured size, their position mid-drag included), and
 * hands each edge its own route. Every edge is routed with the others, so
 * none runs over another's label. Exported for direct rendering in a test.
 */
export function EdgeGeometryProvider({ edges, children }: { edges: readonly WorkflowFlowEdge[]; children: ReactNode }) {
  const cards = cardsOf(useInternalNodes(useNodes().map((n) => n.id)))
  return <EdgeGeometryContext.Provider value={definitionGeometry(cards, edges)}>{children}</EdgeGeometryContext.Provider>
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
