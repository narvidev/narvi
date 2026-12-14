// installDemo puts the fake backend under the real SPA before it boots:
// the global fetch (every REST call, through api/http.ts) and the global
// WebSocket (the session stream, through ws/transport.ts) are replaced,
// and the demo bar (the permanent "fictional data" marker and the persona
// switcher) is mounted outside the app's own root. Nothing in the app is
// forked or told it runs in a demo.
import { DemoBackend } from './backend'
import { makeDemoFetch } from './fakeFetch'
import { demoWebSocketConstructor } from './fakeWebSocket'
import { DEMO_ROLES, readPersonaChoice, writePersonaChoice } from './personas'
import { browserScheduler } from './scheduler'

/** How long each REST answer takes in the browser: long enough for the screens' loading states to show, as they do against a server. */
const REST_LATENCY_MS = 140

/** The query parameter that opens the demo as one persona (`/?persona=viewer`): stored as the choice, then removed from the address before the app reads it. */
const PERSONA_PARAM = 'persona'

function takePersonaParam(): void {
  const url = new URL(window.location.href)
  const asked = url.searchParams.get(PERSONA_PARAM)
  if (asked === null) return
  const role = DEMO_ROLES.find((r) => r === asked)
  if (role) writePersonaChoice(window.localStorage, role)
  url.searchParams.delete(PERSONA_PARAM)
  window.history.replaceState(window.history.state, '', url)
}

export function installDemo(): DemoBackend {
  takePersonaParam()
  const persona = readPersonaChoice(window.localStorage)
  const backend = new DemoBackend({ scheduler: browserScheduler, persona, startLive: true })
  const origin = window.location.origin
  window.fetch = makeDemoFetch(backend, { origin, passThrough: window.fetch.bind(window), scheduler: browserScheduler, latencyMs: REST_LATENCY_MS })
  window.WebSocket = demoWebSocketConstructor(window.WebSocket, backend, browserScheduler, origin)
  return backend
}
