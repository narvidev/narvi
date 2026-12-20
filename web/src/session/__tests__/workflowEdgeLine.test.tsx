// workflowEdgeLine.test.tsx -- the canvas's edge component draws the route
// definitionGeometry gives for the cards as React Flow holds them (their
// position and measured size), with the look stepsToEdges gives the edge;
// and every edge type stepsToEdges gives is one the canvas draws.
// Rendered with react-dom/server inside a provider whose nodes are already
// measured: no DOM lays anything out here, so the cards' sizes are given.
import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { Position, ReactFlowProvider } from '@xyflow/react'
import type { Node } from '@xyflow/react'

import type { WorkflowStepDefinition } from '@narvi/contracts/rest-dtos'

import { EdgeGeometryProvider, WorkflowEdgeLine } from '../WorkflowEdgeLine'
import { EDGE_TYPES } from '../workflowEdgeTypes'
import type { CanvasBox, WorkflowFlowEdge } from '../workflowGraphModel'
import { definitionGeometry, stepsToEdges } from '../workflowGraphModel'

function step(id: string, order: number, edges: [string, string][] = []): WorkflowStepDefinition {
  return { id, order, kind: 'agent', modelId: null, effort: null, promptTemplate: `step ${id}`, executionScope: 'same_session', conversationContinuity: 'continue', hitlBefore: false, hitlAfter: false, edges: edges.map(([onStatus, toStepId]) => ({ fromStepId: id, onStatus, toStepId }) as WorkflowStepDefinition['edges'][number]) }
}

const boxes: Record<string, CanvasBox> = { a: { x: 40, y: 20, width: 168, height: 120 }, b: { x: 40, y: 340, width: 168, height: 150 } }
const nodes: Node[] = Object.entries(boxes).map(([id, b]) => ({ id, position: { x: b.x, y: b.y }, data: {}, width: b.width, height: b.height, measured: { width: b.width, height: b.height } }))

function render(edge: WorkflowFlowEdge, edges: WorkflowFlowEdge[]): string {
  return renderToStaticMarkup(
    <ReactFlowProvider initialNodes={nodes} initialEdges={edges}>
      <EdgeGeometryProvider edges={edges}>
        <svg>
          <WorkflowEdgeLine
            id={edge.id}
            source={edge.source}
            target={edge.target}
            data={edge.data}
            style={edge.style}
            markerEnd={`url('#${String(edge.markerEnd)}')`}
            label={edge.label}
            labelStyle={edge.labelStyle}
            labelBgStyle={edge.labelBgStyle}
            labelBgPadding={edge.labelBgPadding}
            labelBgBorderRadius={edge.labelBgBorderRadius}
            // the handles' own position, which the route does not use
            sourceX={0}
            sourceY={0}
            targetX={0}
            targetY={0}
            sourcePosition={Position.Right}
            targetPosition={Position.Left}
          />
        </svg>
      </EdgeGeometryProvider>
    </ReactFlowProvider>,
  )
}

describe('WorkflowEdgeLine', () => {
  const steps = [step('a', 1, [['needs_fix', 'b']]), step('b', 2, [['ok', 'a'], ['blocked', 'b']])]
  const edges = stepsToEdges(steps)
  const routed = definitionGeometry(new Map(Object.entries(boxes)), edges)
  for (const edge of edges) {
    it(`draws ${edge.id} (${edge.data!.route}) on the cards' boxes, in its own look`, () => {
      const html = render(edge, edges)
      const want = routed.get(edge.id)!
      const path = /<path[^>]*class="react-flow__edge-path"[^>]*>/.exec(html)?.[0] ?? ''
      expect(path, 'the edge\'s path').toContain(`d="${want.path}"`)
      expect(path).toContain(`marker-end="url(&#x27;#${String(edge.markerEnd)}&#x27;)"`)
      expect(path).toContain(`stroke:${String(edge.style?.stroke)}`)
      // React Flow's EdgeText centres the label on labelX/labelY
      expect(html, 'the label\'s text').toMatch(new RegExp(`<text class="react-flow__edge-text"[^>]*>${String(edge.label)}</text>`))
      expect(/translate\(([-\d.]+) ([-\d.]+)\)/.exec(html)?.slice(1).map(Number), 'the label centred on its own spot').toEqual([want.labelX, want.labelY])
    })
  }
})

describe('EDGE_TYPES', () => {
  it('draws every edge type stepsToEdges gives with WorkflowEdgeLine', () => {
    const types = new Set(stepsToEdges([step('a', 1, [['ok', 'b'], ['blocked', 'a']]), step('b', 2, [['needs_fix', 'a']])]).map((e) => e.type))
    expect(types.size).toBeGreaterThan(0)
    for (const type of types) expect(EDGE_TYPES[String(type)], `edge type ${String(type)}`).toBe(WorkflowEdgeLine)
  })
})
