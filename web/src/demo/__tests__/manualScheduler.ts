// A DemoScheduler on a hand-driven clock: a test plays a scripted session
// to its end in milliseconds, and its promises (the real SessionStream's
// round-trips) settle between two ticks.
import type { DemoScheduler } from '../scheduler'

interface Task {
  at: number
  seq: number
  fn: () => void
  cancelled: boolean
}

export class ManualScheduler implements DemoScheduler {
  private t: number
  private seq = 0
  private tasks: Task[] = []

  constructor(start = Date.UTC(2026, 11, 14, 9, 0, 0)) {
    this.t = start
  }

  now(): number {
    return this.t
  }

  later(ms: number, fn: () => void): () => void {
    const task: Task = { at: this.t + Math.max(0, ms), seq: this.seq++, fn, cancelled: false }
    this.tasks.push(task)
    return () => {
      task.cancelled = true
    }
  }

  private nextDue(until: number): Task | undefined {
    this.tasks = this.tasks.filter((task) => !task.cancelled)
    this.tasks.sort((a, b) => a.at - b.at || a.seq - b.seq)
    const next = this.tasks[0]
    return next !== undefined && next.at <= until ? next : undefined
  }

  /** advance runs every task due in the next ms, in time order, settling pending promises after each. */
  async advance(ms: number): Promise<void> {
    const end = this.t + ms
    for (;;) {
      // A promise settling (a token minted, a reply read) can schedule a
      // task inside the window: settle before deciding nothing is due.
      await settle()
      const next = this.nextDue(end)
      if (next === undefined) break
      this.tasks.shift()
      this.t = next.at
      next.fn()
    }
    this.t = end
    await settle()
  }
}

/** settle lets every promise already resolved run its continuations. */
export async function settle(): Promise<void> {
  for (let i = 0; i < 5; i += 1) await new Promise<void>((resolve) => setImmediate(resolve))
}
