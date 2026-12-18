// timelineTurnRuntimeWiring.test.tsx -- each turn's runtime line (technical
// plan §45.3) from the session route to the timeline, rendered whole: the
// route folds the stream's events into turn cards, the timeline reads GET
// /api/sessions/:id/turns from the cache it shares with the route, joins
// each card to its turn and draws its line. turnRuntime.test.ts pins the
// keys and the line; this pins the hand-offs, through the real route
// component, with a turns read as the control plane writes it (JSON text).
//
// The suite runs in plain Node (vitest.config.ts: no DOM). The route's own
// hooks are the real ones, against a QueryClient whose cache holds the
// session and its turns read; what a static render cannot have is
// replaced: the router (the route's params, and <Link>) and the session's
// WebSocket stream, which here holds a fixed log.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'

import type { ListSessionTurnsResponse, Session } from '@narvi/contracts/rest-dtos'

import { sessionQueryKeys } from '../../api/queryKeys'
// Types only: the route's createFileRoute call needs the route tree's
// FileRoutesByPath, which only the app's own program includes otherwise.
import type {} from '../../routeTree.gen'
import { Route } from '../../routes/session/$sessionId'
import type { SessionStreamSnapshot } from '../../ws/sessionStream'
import type { EventEnvelope } from '../../ws/types'

const SESSION = vi.hoisted(() => 'sess-turns')

// The route's search parameters (readingState.ts): none, the Summary by default, unless a test names a reading.
const routeSearch = vi.hoisted(() => ({ value: {} as { reading?: 'summary' | 'timeline' | 'details'; event?: string }, navigate: (() => Promise.resolve()) as (options: unknown) => Promise<void> }))

vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  const { createElement } = await import('react')
  return {
    ...actual,
    createFileRoute: () => (options: object) => ({ options, useParams: () => ({ sessionId: SESSION }), useSearch: () => routeSearch.value, useNavigate: () => routeSearch.navigate }),
    useParams: () => ({ sessionId: SESSION }),
    Link: ({ children }: { children?: ReactNode }) => createElement('a', null, children),
  }
})

// The log the stream holds: turn 1 sent once and ended by its agent,
// naming its prompt; turn 2 sent twice, to two sandboxes, and ended by the
// agent that ran the second; turn 3 ended by the control plane; turn 4, on
// another runtime and so a new generation's sandbox, ended by an agent built
// before its end named the prompt; turn 5, live, sent twice, its second
// receipt in. Without the new generation, turn 3's agent could still be
// running and no receipt would key a card (timelineModel.ts,
// receiptsNameNoCard).
const LOG = vi.hoisted(() => {
  let id = 0
  const env = (type: string, payload: unknown) => ({ id: ++id, type, payload, createdAt: '2026-12-14T09:00:00Z' })
  const receipt = (promptMessageId: string) => env('prompt_received', { messageId: `prompt_received:${promptMessageId}`, promptMessageId, duplicate: false })
  const call = (callId: string) => env('tool_call', { messageId: `m-${callId}`, callId, toolName: 'Read', input: {} })
  return [
    receipt('p1'),
    call('c1'),
    env('execution_complete', { messageId: 'end-1', outcome: 'completed', reason: null, promptMessageId: 'p1' }),
    receipt('p2a'),
    call('c2'),
    receipt('p2b'),
    call('c3'),
    env('execution_complete', { messageId: 'end-2', outcome: 'completed', reason: null, promptMessageId: 'p2b' }),
    call('c4'),
    env('execution_complete', { turn_id: 't3', synthetic: true, dispatched: true, reason: 'timeout' }),
    env('ready', { messageId: 'ready-2', gen: 2 }),
    receipt('p4'),
    call('c5'),
    env('execution_complete', { messageId: 'end-4', outcome: 'completed', reason: null }),
    receipt('p5a'),
    call('c6'),
    receipt('p5b'),
    call('c7'),
  ]
})

vi.mock('../useSessionStream', async () => {
  const { initialSessionActivityState } = await import('../../ws/reducer')
  const snapshot: SessionStreamSnapshot = {
    connectionStatus: 'open',
    syncState: 'complete',
    events: LOG as EventEnvelope[],
    activity: initialSessionActivityState,
    lastError: null,
    sandboxState: null,
    serverReportsSandbox: false,
    correlationIdState: null,
    participantsState: [],
  }
  return { useSessionStream: () => snapshot }
})

const SESSION_ROW: Session = {
  id: SESSION,
  title: 'A session',
  status: 'active',
  failureReason: null,
  archived: false,
  spawnSource: 'web',
  createdBy: null,
  createdAt: '2026-12-14T08:00:00Z',
  updatedAt: '2026-12-14T08:00:00Z',
  repos: [],
  sandboxStatus: null,
  buildModelId: null,
  buildEffort: null,
  runtime: 'pi',
}

// The turns read as ListSessionTurns writes it: turn 0 never dispatched
// (refused), turn 1 dispatched before its runtime was recorded, turn 2 on
// pi with its last prompt's messageId, turn 3 on opencode, turn 4 on pi,
// turn 5 live on pi.
const TURNS = `{"turns": [
  {"id": "t0", "status": "failed", "createdAt": "2026-12-14T08:59:00Z", "dispatchedAt": null, "dispatchedMessageId": null, "modelId": "anthropic/claude-nonexistent-9", "effort": null, "planMode": false, "runtimeName": null, "runtimeVersion": null},
  {"id": "t1", "status": "completed", "createdAt": "2026-12-14T09:00:00Z", "dispatchedAt": "2026-12-14T09:00:01Z", "dispatchedMessageId": "p1", "modelId": null, "effort": "medium", "planMode": false, "runtimeName": null, "runtimeVersion": null},
  {"id": "t2", "status": "completed", "createdAt": "2026-12-14T09:01:00Z", "dispatchedAt": "2026-12-14T09:01:01Z", "dispatchedMessageId": "p2b", "modelId": "anthropic/claude-haiku-4-5", "effort": "high", "planMode": false, "runtimeName": "pi", "runtimeVersion": "1.8.0"},
  {"id": "t3", "status": "failed", "createdAt": "2026-12-14T09:02:00Z", "dispatchedAt": "2026-12-14T09:02:01Z", "dispatchedMessageId": "p3", "modelId": "openai/gpt-5.4", "effort": "low", "planMode": false, "runtimeName": "opencode", "runtimeVersion": "1.17.99"},
  {"id": "t4", "status": "completed", "createdAt": "2026-12-14T09:03:00Z", "dispatchedAt": "2026-12-14T09:03:01Z", "dispatchedMessageId": "p4", "modelId": "anthropic/claude-haiku-4-5", "effort": "low", "planMode": false, "runtimeName": "pi", "runtimeVersion": "1.8.0"},
  {"id": "t5", "status": "processing", "createdAt": "2026-12-14T09:04:00Z", "dispatchedAt": "2026-12-14T09:04:01Z", "dispatchedMessageId": "p5b", "modelId": "anthropic/claude-haiku-4-5", "effort": null, "planMode": true, "runtimeName": "pi", "runtimeVersion": "1.8.0"}
], "truncated": false}`

function renderSession(turns: ListSessionTurnsResponse | undefined): string {
  const client = new QueryClient()
  client.setQueryData(sessionQueryKeys.detail(SESSION), SESSION_ROW)
  if (turns) client.setQueryData(sessionQueryKeys.turns(SESSION), turns)
  const Workspace = Route.options.component
  if (!Workspace) throw new Error('the session route has no component')
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <Workspace />
    </QueryClientProvider>,
  )
}

// Each turn block's runtime line, in order, "" for a block without one.
function lines(html: string): string[] {
  return html
    .split(/<div class="turn-block"[^>]*>/)
    .slice(1)
    .map((block) => /^<div class="turn-runtime">([^<]*)<\/div>/.exec(block)?.[1] ?? '')
}

describe('the session route -- one runtime line per turn, from the turns read', () => {
  // The lines are the Timeline's: the reader has chosen that reading.
  beforeEach(() => {
    routeSearch.value = { reading: 'timeline' }
  })
  afterEach(() => {
    routeSearch.value = {}
  })
  // MUTATION TEST: render the line from the first turn of the read, or
  // join a card on its first receipt, and re-run -- the lines no longer
  // follow the cards.
  it('joins each card to its turn: by the prompt its agent end names, by the synthetic end, and the live turn by its last receipt', () => {
    expect(lines(renderSession(JSON.parse(TURNS) as ListSessionTurnsResponse))).toEqual([
      'runtime not recorded · medium',
      'pi 1.8.0 · anthropic/claude-haiku-4-5 · high',
      'opencode 1.17.99 · openai/gpt-5.4 · low',
      // An agent end naming no prompt: no line, never one taken from the
      // turn's receipt.
      '',
      'pi 1.8.0 · anthropic/claude-haiku-4-5',
    ])
  })

  it('draws no line before the read answers', () => {
    expect(lines(renderSession(undefined))).toEqual(['', '', '', '', ''])
  })
})
