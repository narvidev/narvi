// workflowEdgeLine.test.tsx -- the canvas's edge component draws the route
// edgeGeometry gives for the two cards as React Flow holds them (their
// position and measured size), with the look stepsToEdges gives the edge.
// Rendered with react-dom/server inside a provider whose nodes are already
// measured: jsdom lays nothing out, so the cards' sizes are given.
import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { Position, ReactFlowProvider } from '@xyflow/react'
import type { Node } from '@xyflow/react'

import type { WorkflowStepDefinition } from '@narvi/contracts/rest-dtos'

import { WorkflowEdgeLine } from '../WorkflowCanvas'
import type { CanvasBox, WorkflowFlowEdge } from '../workflowGraphModel'
import { edgeGeometry, stepsToEdges } from '../workflowGraphModel'

function step(id: string, order: number, edges: [string, string][] = []): WorkflowStepDefinition {
  return { id, order, kind: 'agent', modelId: null, effort: null, promptTemplate: `step ${id}`, executionScope: 'same_session', conversationContinuity: 'continue', hitlBefore: false, hitlAfter: false, edges: edges.map(([onStatus, toStepId]) => ({ fromStepId: id, onStatus, toStepId }) as WorkflowStepDefinition['edges'][number]) }
}

const boxes: Record<string, CanvasBox> = { a: { x: 40, y: 20, width: 168, height: 120 }, b: { x: 40, y: 340, width: 168, height: 150 } }
const nodes: Node[] = Object.entries(boxes).map(([id, b]) => ({ id, position: { x: b.x, y: b.y }, data: {}, width: b.width, height: b.height, measured: { width: b.width, height: b.height } }))

function render(edge: WorkflowFlowEdge): string {
  return renderToStaticMarkup(
    <ReactFlowProvider initialNodes={nodes} initialEdges={[edge]}>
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
    </ReactFlowProvider>,
  )
}

describe('WorkflowEdgeLine', () => {
  const steps = [step('a', 1, [['needs_fix', 'b']]), step('b', 2, [['ok', 'a'], ['blocked', 'b']])]
  for (const edge of stepsToEdges(steps)) {
    it(`draws ${edge.id} (${edge.data!.route}) on the cards' boxes, in its own look`, () => {
      const html = render(edge)
      const want = edgeGeometry(edge.data!, boxes[edge.source], boxes[edge.target])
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
