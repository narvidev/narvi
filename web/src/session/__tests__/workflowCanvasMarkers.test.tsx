// workflowCanvasMarkers.test.tsx -- the arrowheads the canvas itself draws.
// Every edge names its arrowhead by id (workflowGraphModel.ts's
// stepsToEdges); the <marker> elements behind those ids are drawn by
// WorkflowCanvas, so they are read here from the canvas's own render
// (react-dom/server, no DOM needed): one per tone, each the mockups'
// arrowhead in its tone's colour, and every status's edge names one that is
// there.
import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'

import type { WorkflowStepDefinition } from '@narvi/contracts/rest-dtos'

import { WorkflowCanvas } from '../WorkflowCanvas'
import { stepsToEdges } from '../workflowGraphModel'

function step(id: string, order: number, edges: WorkflowStepDefinition['edges'] = []): WorkflowStepDefinition {
  return { id, order, kind: 'agent', modelId: null, effort: null, promptTemplate: `step ${id}`, executionScope: 'same_session', conversationContinuity: 'continue', hitlBefore: false, hitlAfter: false, edges }
}

const attributes = (tag: string) => Object.fromEntries([...tag.matchAll(/([\w-]+)="([^"]*)"/g)].map((m) => [m[1], m[2]]))

/** Every <marker> the canvas renders, by id, with its attributes and its one path's. */
function renderedMarkers(): Map<string, { marker: Record<string, string>; path: Record<string, string> }[]> {
  const html = renderToStaticMarkup(<WorkflowCanvas steps={[step('s1', 1), step('s2', 2)]} selectedStepId={null} readOnly={false} onSelectStep={() => {}} onPositionChange={() => {}} />)
  const out = new Map<string, { marker: Record<string, string>; path: Record<string, string> }[]>()
  for (const m of html.matchAll(/<marker ([^>]*)>([\s\S]*?)<\/marker>/g)) {
    const marker = attributes(m[1])
    const paths = [...m[2].matchAll(/<path ([^>]*?)\/?>/g)]
    expect(paths, `marker ${marker.id} draws one path`).toHaveLength(1)
    out.set(marker.id, [...(out.get(marker.id) ?? []), { marker, path: attributes(paths[0][1]) }])
  }
  return out
}

describe('the arrowheads the canvas draws', () => {
  const markers = renderedMarkers()

  // The mockups' wf-arrow marker (mockups.html, workflow view), one per tone:
  // an 8 by 8 box with no viewBox, so in the stroke's units, the tip at
  // refX 6 / refY 3, oriented along the line, the 6 by 6 triangle filled in
  // the tone's token.
  for (const [tone, token] of [
    ['ok', '--ok'],
    ['warn', '--warn'],
    ['crit', '--crit'],
    ['neutral', '--neutral'],
  ] as const) {
    it(`draws one ${tone} arrowhead, the mockups' marker in ${token}`, () => {
      const found = markers.get(`wf-arrow-${tone}`) ?? []
      expect(found).toHaveLength(1)
      expect(found[0].marker).toEqual({ id: `wf-arrow-${tone}`, markerWidth: '8', markerHeight: '8', refX: '6', refY: '3', orient: 'auto', markerUnits: 'strokeWidth' })
      expect(found[0].path).toEqual({ d: 'M0,0 L6,3 L0,6 Z', style: `fill:var(${token})` })
    })
  }

  it('draws no other marker', () => {
    expect([...markers.keys()].sort()).toEqual(['wf-arrow-crit', 'wf-arrow-neutral', 'wf-arrow-ok', 'wf-arrow-warn'])
  })

  for (const onStatus of ['ok', 'needs_fix', 'blocked', 'retry_later']) {
    it(`an edge on ${onStatus} ends on an arrowhead the canvas draws, in the edge's own colour`, () => {
      const [edge] = stepsToEdges([step('s1', 1, [{ fromStepId: 's1', onStatus, toStepId: 's2' } as WorkflowStepDefinition['edges'][number]])])
      const found = markers.get(String(edge.markerEnd)) ?? []
      expect(found, `no marker drawn for ${String(edge.markerEnd)}`).toHaveLength(1)
      expect(found[0].path.style).toBe(`fill:${String(edge.style?.stroke)}`)
    })
  }
})

describe('the fit button', () => {
  // React Flow's own fit button frames the cards alone, and a handler added
  // to it runs before its own fit lands: the canvas hides it and draws one
  // that frames every card, line and label (FramedControls, framing). What
  // the button does is shown in the demo; this pins that it is the only one.
  it('is the canvas\'s own, and the only one', () => {
    const html = renderToStaticMarkup(<WorkflowCanvas steps={[step('s1', 1), step('s2', 2)]} selectedStepId={null} readOnly={false} onSelectStep={() => {}} onPositionChange={() => {}} />)
    const fits = [...html.matchAll(/<button[^>]*aria-label="Fit View"[^>]*>/g)].map((m) => m[0])
    expect(fits).toHaveLength(1)
    // React Flow's own carries this class; the canvas's does not
    expect(fits[0]).not.toContain('react-flow__controls-fitview')
    expect(fits[0]).toContain('react-flow__controls-button')
    expect(fits[0]).toContain('title="Fit View"')
  })
})
