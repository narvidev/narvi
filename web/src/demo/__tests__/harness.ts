// Puts a fresh demo backend behind the global fetch for one test, on a
// manual clock, exactly as installDemo does in the browser; a request the
// demo does not answer fails the test instead of reaching the network.
import { DemoBackend } from '../backend'
import { makeDemoFetch } from '../fakeFetch'
import type { DemoRole } from '../personas'
import { ManualScheduler } from './manualScheduler'

export const ORIGIN = 'http://demo.test'

export interface DemoHarness {
  scheduler: ManualScheduler
  backend: DemoBackend
  restore: () => void
}

export function startDemo(persona: DemoRole, options: { startLive?: boolean } = {}): DemoHarness {
  const scheduler = new ManualScheduler()
  const backend = new DemoBackend({ scheduler, persona, startLive: options.startLive ?? false })
  const realFetch = globalThis.fetch
  globalThis.fetch = makeDemoFetch(backend, {
    origin: ORIGIN,
    passThrough: (input) => Promise.reject(new Error(`demo test: a request left the demo: ${String(input)}`)),
    scheduler,
    latencyMs: 0,
  })
  return {
    scheduler,
    backend,
    restore: () => {
      globalThis.fetch = realFetch
    },
  }
}
