// Fixtures for the sessions list's rows (§12.2 item 1): a listed session,
// and the cases every row is tested on, each with a Session.status that
// says something else, so a row that read it would show it.
import type { Session, SessionListActivity } from '@narvi/contracts/rest-dtos'

/** A session as GET /api/sessions serves it: no creator, which only the single read carries. */
export function listed(overrides: Partial<Session> = {}): Session {
  return {
    id: 'sess-row',
    title: 'Add retry with backoff',
    status: 'created',
    failureReason: null,
    archived: false,
    spawnSource: 'web',
    createdBy: 'u-ana',
    createdAt: '2026-12-18T14:02:00Z',
    updatedAt: '2026-12-18T14:02:00Z',
    repos: [{ name: 'acme/narvi', url: 'https://github.example/acme/narvi', branch: 'agent/backoff' }],
    sandboxStatus: 'ready',
    buildModelId: null,
    buildEffort: null,
    runtime: 'pi',
    ...overrides,
  }
}

export interface RowCase {
  name: string
  /** What the list serves for the row; status is Session.status, which the row must not show. */
  status: Session['status']
  failureReason?: Session['failureReason']
  sandboxStatus: Session['sandboxStatus']
  activity: SessionListActivity
  /** The chip the row shows: its tone and its words. */
  chip: { tone: string; label: string }
  /** The row's boot bar: the stage reached, or null for no bar. */
  boot: number | null
  /** Words the row must never show in its chip. */
  never: string[]
}

export const ROW_CASES: RowCase[] = [
  {
    name: 'a first turn running is shown running, never created',
    status: 'created',
    sandboxStatus: 'ready',
    activity: { activity: 'running', awaiting: null, lastRun: null },
    chip: { tone: 'run', label: 'running' },
    boot: null,
    never: ['created'],
  },
  {
    name: 'a later turn running after a completed one is shown running',
    status: 'completed',
    sandboxStatus: 'ready',
    activity: { activity: 'running', awaiting: null, lastRun: { outcome: 'completed', failureReason: null } },
    chip: { tone: 'run', label: 'running' },
    boot: null,
    never: ['completed'],
  },
  {
    name: 'a queued turn is shown queued',
    status: 'completed',
    sandboxStatus: 'ready',
    activity: { activity: 'queued', awaiting: null, lastRun: { outcome: 'completed', failureReason: null } },
    chip: { tone: 'warn', label: 'queued' },
    boot: null,
    never: ['completed'],
  },
  {
    name: 'a plan awaiting approval is shown awaiting',
    status: 'completed',
    sandboxStatus: 'ready',
    activity: { activity: 'awaiting_approval', awaiting: { kind: 'plan' }, lastRun: { outcome: 'completed', failureReason: null } },
    chip: { tone: 'warn', label: 'awaiting' },
    boot: null,
    never: ['completed'],
  },
  {
    name: 'a failed last run is shown failed with its reason',
    status: 'active',
    sandboxStatus: 'stopped',
    activity: { activity: 'finished', awaiting: null, lastRun: { outcome: 'failed', failureReason: 'timeout' } },
    chip: { tone: 'crit', label: 'failed · timeout' },
    boot: null,
    never: ['active', 'running'],
  },
  {
    name: 'a cancelled last run is shown cancelled',
    status: 'active',
    sandboxStatus: 'stopped',
    activity: { activity: 'finished', awaiting: null, lastRun: { outcome: 'cancelled', failureReason: 'cancelled' } },
    chip: { tone: 'neutral', label: 'cancelled' },
    boot: null,
    never: ['active', 'running', 'failed'],
  },
  {
    name: 'a session with no turn is shown idle',
    status: 'created',
    sandboxStatus: null,
    activity: { activity: 'idle', awaiting: null, lastRun: null },
    chip: { tone: 'neutral', label: 'idle' },
    boot: null,
    never: ['created'],
  },
  {
    name: 'a turn queued on a sandbox still booting is shown queued, its boot progression the bar',
    status: 'created',
    sandboxStatus: 'connecting',
    activity: { activity: 'queued', awaiting: null, lastRun: null },
    chip: { tone: 'warn', label: 'queued' },
    boot: 2,
    never: ['created', 'booting', 'booting 2/4'],
  },
  {
    name: 'a turn running on a sandbox the list still reads booting draws no bar',
    status: 'active',
    sandboxStatus: 'booting',
    activity: { activity: 'running', awaiting: null, lastRun: null },
    chip: { tone: 'run', label: 'running' },
    boot: null,
    never: ['active', 'booting', 'booting 3/4'],
  },
]

export function rowSession(c: RowCase, overrides: Partial<Session> = {}): Session {
  return listed({ status: c.status, failureReason: c.failureReason ?? null, sandboxStatus: c.sandboxStatus, activity: c.activity, ...overrides })
}

/** Every chip in html, its tone and its words, in document order. */
export function chipsIn(html: string): { tone: string; label: string }[] {
  return [...html.matchAll(/<span class="chip ([a-z]+)"><span class="dot"><\/span>([^<]*)<\/span>/g)].map((m) => ({ tone: m[1] ?? '', label: m[2] ?? '' }))
}

/** The stage the row's boot bar reports, or null when it draws none. */
export function bootIn(html: string): number | null {
  if (!html.includes('role="progressbar"')) return null
  const value = /aria-valuenow="(\d+)"/.exec(html)?.[1]
  return value === undefined ? Number.NaN : Number(value)
}
