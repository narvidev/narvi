// useSessionTurns.test.tsx -- the timeline's turns read (technical plan
// §45.3) reads again when a card gains its key or ends, so the live turn's
// line appears without a reload. renderToStaticMarkup runs no effect, so
// this suite mounts the real hook with react-dom's client renderer, whose
// effects run.
//
// The suite runs in plain Node (vitest.config.ts: no DOM). The hook's
// component renders nothing, so the renderer only needs a container to
// mount into: the few properties react-dom reads of one, its document and
// window, stand in for a browser's. The turns read is the one module
// replaced.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import type { ListSessionTurnsResponse, SessionTurn } from '@narvi/contracts/rest-dtos'

import { listSessionTurns } from '../../api/endpoints'
import type { EventEnvelope } from '../../ws/types'
import { buildTimelineModel, type TurnNode } from '../timelineModel'
import { useSessionTurns } from '../useSessionTurns'

vi.mock('../../api/endpoints', () => ({ listSessionTurns: vi.fn() }))

const SESSION = 'sess-refresh'

let nextId = 1
function env(type: string, payload: unknown): EventEnvelope {
  return { id: nextId++, type, payload, createdAt: '2026-12-14T09:00:00Z' }
}
const receipt = (promptMessageId: string) => env('prompt_received', { messageId: `prompt_received:${promptMessageId}`, promptMessageId, duplicate: false })
const call = (callId: string) => env('tool_call', { messageId: `m-${callId}`, callId, toolName: 'Read', input: {} })

function sessionTurn(id: string, dispatchedMessageId: string): SessionTurn {
  return {
    id,
    status: 'processing',
    createdAt: '2026-12-14T09:00:00Z',
    dispatchedAt: '2026-12-14T09:00:01Z',
    dispatchedMessageId,
    modelId: 'anthropic/claude-haiku-4-5',
    effort: 'high',
    planMode: false,
    runtimeName: 'pi',
    runtimeVersion: '1.8.0',
  }
}

// What react-dom reads of a container it mounts nothing into, and of the
// window it runs in: the window is set for the test's time only.
function headlessContainer(): { container: Element; view: object } {
  const listeners = { addEventListener() {}, removeEventListener() {} }
  const view = { HTMLIFrameElement: class {}, document: null as unknown, event: undefined, ...listeners }
  const document = { nodeType: 9, nodeName: '#document', defaultView: view, activeElement: null, body: null, ...listeners }
  view.document = document
  const container = { nodeType: 1, nodeName: 'DIV', tagName: 'DIV', namespaceURI: 'http://www.w3.org/1999/xhtml', ownerDocument: document, textContent: '', ...listeners }
  return { container: container as unknown as Element, view }
}

describe('useSessionTurns -- the turns read follows the cards, effects run', () => {
  const read = vi.mocked(listSessionTurns)
  let root: Root
  let client: QueryClient
  // Each render's lines, card by card.
  let rendered: (string | null)[][]

  function Probe({ turns }: { turns: TurnNode[] }) {
    const lineOf = useSessionTurns(SESSION, turns)
    rendered.push(turns.map(lineOf))
    return null
  }

  async function show(events: EventEnvelope[]): Promise<void> {
    const turns = buildTimelineModel(events).turns
    await act(async () => {
      root.render(
        <QueryClientProvider client={client}>
          <Probe turns={turns} />
        </QueryClientProvider>,
      )
    })
  }

  const host = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean; window?: object }

  beforeEach(() => {
    const { container, view } = headlessContainer()
    host.IS_REACT_ACT_ENVIRONMENT = true
    host.window = view
    read.mockReset()
    rendered = []
    client = new QueryClient()
    root = createRoot(container)
  })

  afterEach(async () => {
    await act(async () => root.unmount())
    client.clear()
    delete host.window
    delete host.IS_REACT_ACT_ENVIRONMENT
  })

  // MUTATION TEST: remove the invalidateQueries call in useSessionTurns and
  // re-run -- the turns are read once, and the live turn's line never
  // appears without a reload.
  it('reads again when the live card gains its key, and shows the live turn\'s line', async () => {
    const before: ListSessionTurnsResponse = { turns: [], truncated: false }
    const after: ListSessionTurnsResponse = { turns: [sessionTurn('t1', 'p1')], truncated: false }
    read.mockResolvedValueOnce(before).mockResolvedValueOnce(after)

    const first = [call('c1')]
    await show(first)
    expect(read).toHaveBeenCalledTimes(1)
    expect(rendered.at(-1)).toEqual([null])

    await show([...first, receipt('p1')])
    expect(read).toHaveBeenCalledTimes(2)
    expect(rendered.at(-1)).toEqual(['pi 1.8.0 · anthropic/claude-haiku-4-5 · high'])
  })

  it('does not read again for an event that changes no card\'s key', async () => {
    read.mockResolvedValue({ turns: [sessionTurn('t1', 'p1')], truncated: false })
    const log = [receipt('p1'), call('c1')]
    await show(log)
    await show([...log, call('c2')])
    expect(read).toHaveBeenCalledTimes(1)
    expect(rendered.at(-1)).toEqual(['pi 1.8.0 · anthropic/claude-haiku-4-5 · high'])
  })
})
