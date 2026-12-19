// demoSessionList.test.ts -- the demo's sessions list carries each session's
// activity (Session.activity, technical plan §43.20, §12.2 item 1): every
// listed row's activity, gate kind and last run are what the session's
// status route answers at the same moment, for every session the demo
// holds, as each persona reads them, and at every moment of the live
// session's script, queued on its booting sandbox, running and finished.
import { afterEach, describe, expect, it } from 'vitest'

import type { Session, SessionActivity, SessionListActivity } from '@narvi/contracts/rest-dtos'

import * as endpoints from '../../api/endpoints'
import { deriveBootProgress } from '../../session/sessionStatus'
import type { DemoRole } from '../personas'
import { SESSION_IDS } from '../sessions'
import { startDemo, type DemoHarness } from './harness'

let demo: DemoHarness | null = null
afterEach(() => {
  demo?.restore()
  demo = null
})

function open(persona: DemoRole, startLive = false): DemoHarness {
  demo = startDemo(persona, { startLive })
  return demo
}

/** The four inputs a status answer gives the chip, as SessionListActivity names them. */
function fourInputs(status: SessionActivity): SessionListActivity {
  return {
    activity: status.activity,
    awaiting: status.awaiting === null ? null : { kind: status.awaiting.kind },
    lastRun: status.lastRun === null ? null : { outcome: status.lastRun.outcome, failureReason: status.lastRun.failureReason },
  }
}

/** Reads each row's status route and checks the row says what it answers. */
async function expectRowsAgree(rows: Session[]): Promise<void> {
  for (const row of rows) {
    const status = await endpoints.getSessionActivity(row.id)
    expect(row.activity, row.id).toEqual(fourInputs(status))
    expect(row.sandboxStatus, row.id).toBe(status.sandboxStatus)
  }
}

describe("the demo's sessions list, each row as its status route answers", () => {
  // MUTATION TEST: have DemoBackend.listSessions compute each row's
  // activity by a table of its own (from Session.status) and re-run -- the
  // live session's queued first turn, the plan awaiting approval and the
  // failed session's reason disagree with the status route.
  it.each<DemoRole>(['admin', 'member', 'viewer'])('%s: every session the demo lists carries what its status route serves', async (persona) => {
    open(persona)
    const all = (await endpoints.listSessions('all')).sessions
    // Every session the demo holds, none hand-picked.
    expect(new Set(all.map((s) => s.id))).toEqual(new Set(Object.values(SESSION_IDS)))
    await expectRowsAgree(all)
    await expectRowsAgree((await endpoints.listSessions('mine')).sessions)
  })

  it("agrees at every moment of the live session's script: queued on its booting sandbox, running, then finished", async () => {
    const harness = open('admin', true)
    const seen = new Set<string>()
    for (let elapsed = 0; elapsed <= 90_000; elapsed += 500) {
      const rows = (await endpoints.listSessions('all')).sessions
      await expectRowsAgree(rows)
      const live = rows.find((s) => s.id === SESSION_IDS.live)
      const state = live?.activity?.activity ?? 'absent'
      seen.add(state === 'queued' && deriveBootProgress(live?.sandboxStatus ?? null) !== null ? 'queued, booting' : state)
      await harness.scheduler.advance(500)
    }
    expect(seen).toContain('queued, booting')
    expect(seen).toContain('running')
    expect(seen).toContain('finished')
    expect(seen).not.toContain('absent')
  })

  it('the single read and the create leave the activity out, as the server does', async () => {
    open('admin')
    expect(await endpoints.getSession(SESSION_IDS.done)).not.toHaveProperty('activity')
    const created = await endpoints.createSession({ spawnSource: 'web', title: 'Tidy the README', prompt: 'Tidy the README', repos: [{ name: 'acme/narvi', url: 'https://github.example/acme/narvi', branch: null }], modelId: null, effort: null, planMode: false })
    expect(created).not.toHaveProperty('activity')
    const listed = (await endpoints.listSessions('all')).sessions.find((s) => s.id === created.id)
    expect(listed?.activity).toEqual(fourInputs(await endpoints.getSessionActivity(created.id)))
  })
})
