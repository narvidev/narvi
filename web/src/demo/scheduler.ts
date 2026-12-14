// The demo's one source of time. Every delay the fake backend takes (a
// scripted event, a socket opening, a reply) goes through a DemoScheduler,
// so the browser runs on real timers while tests drive a manual clock and
// replay a whole scripted session in milliseconds.
export interface DemoScheduler {
  now(): number
  /** Runs fn after ms; returns a function that cancels it. */
  later(ms: number, fn: () => void): () => void
}

export const browserScheduler: DemoScheduler = {
  now: () => Date.now(),
  later(ms, fn) {
    const handle = setTimeout(fn, ms)
    return () => clearTimeout(handle)
  },
}
