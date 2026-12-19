// activityChip.test.ts -- the status chip's one derivation (§12.2 item 1;
// mockups decision 1 as decision 71 amends it): its words come from the
// session's activity and its last run's outcome and reason, in decision 1's
// list, and from nothing else; until the status read answers, or when it
// fails, the chip claims no state.
import { describe, expect, it } from 'vitest'

import type { SessionActivity } from '@narvi/contracts/rest-dtos'

import { deriveActivityChip, headerChip, READING_STATUS_CHIP, STATUS_NOT_READ_CHIP, type ActivityChipInputs } from '../sessionStatus'

function inputs(activity: SessionActivity['activity'], lastRun: ActivityChipInputs['lastRun'] = null, awaiting: ActivityChipInputs['awaiting'] = null): ActivityChipInputs {
  return { activity, awaiting, lastRun }
}

describe("deriveActivityChip -- decision 1's words, from the activity alone", () => {
  it.each([
    ['queued', 'warn', 'queued'],
    ['running', 'run', 'running'],
    ['delivering', 'warn', 'delivering'],
    ['scheduled', 'neutral', 'scheduled'],
    ['awaiting_approval', 'warn', 'awaiting'],
    ['idle', 'neutral', 'idle'],
  ] as const)('%s reads %s "%s"', (activity, tone, label) => {
    expect(deriveActivityChip(inputs(activity))).toEqual({ tone, label })
  })

  it('a finished session says how its last run ended: completed, cancelled, failed with its reason', () => {
    expect(deriveActivityChip(inputs('finished', { outcome: 'completed', failureReason: null }))).toEqual({ tone: 'ok', label: 'completed' })
    expect(deriveActivityChip(inputs('finished', { outcome: 'cancelled', failureReason: 'cancelled' }))).toEqual({ tone: 'neutral', label: 'cancelled' })
    expect(deriveActivityChip(inputs('finished', { outcome: 'failed', failureReason: 'timeout' }))).toEqual({ tone: 'crit', label: 'failed · timeout' })
    expect(deriveActivityChip(inputs('finished', { outcome: 'failed', failureReason: 'never_started' }))).toEqual({ tone: 'crit', label: 'failed · never_started' })
  })

  it('a failed run whose reason the session cannot attribute to it reads failed, never a reason guessed for it', () => {
    expect(deriveActivityChip(inputs('finished', { outcome: 'failed', failureReason: null }))).toEqual({ tone: 'crit', label: 'failed' })
    expect(deriveActivityChip(inputs('finished', { outcome: 'failed', failureReason: 'failed' }))).toEqual({ tone: 'crit', label: 'failed' })
  })

  it('a last run outcome it does not know is said as sent, never failed', () => {
    expect(deriveActivityChip(inputs('finished', { outcome: 'abandoned' as never, failureReason: null }))).toEqual({ tone: 'neutral', label: 'abandoned' })
  })

  it('a finished session with no run reads finished', () => {
    expect(deriveActivityChip(inputs('finished', null))).toEqual({ tone: 'neutral', label: 'finished' })
  })

  it('reads no chip word from the gate yet: the open question adds one (§49.2)', () => {
    expect(deriveActivityChip(inputs('running', null, { kind: 'plan' }))).toEqual(deriveActivityChip(inputs('running')))
    expect(deriveActivityChip(inputs('awaiting_approval', null, { kind: 'workflow_step' }))).toEqual({ tone: 'warn', label: 'awaiting' })
  })

  it('says an activity it does not know as the server sent it', () => {
    expect(deriveActivityChip(inputs('rehearsing' as SessionActivity['activity']))).toEqual({ tone: 'neutral', label: 'rehearsing' })
  })

  it('takes a whole status answer, reading only the four fields', () => {
    const answer: SessionActivity = {
      sessionId: 's1',
      activity: 'running',
      settled: false,
      pendingTurns: 0,
      inFlightTurn: { turnId: 't1', state: 'processing', dispatchedAt: '2026-12-18T10:00:00Z' },
      awaiting: null,
      escalation: null,
      lastRun: { turnId: 't0', outcome: 'completed', failureReason: null, finishedAt: '2026-12-18T09:00:00Z' },
      sandboxStatus: 'booting',
      archived: false,
      suggestedDelaySeconds: 5,
      observedAt: '2026-12-18T10:00:05Z',
    }
    expect(deriveActivityChip(answer)).toEqual({ tone: 'run', label: 'running' })
  })
})

describe('headerChip -- no state claimed until the status read answers', () => {
  // MUTATION TEST: return a chip from Session.status when the read has not
  // answered and re-run -- the pending and failed reads claim a state.
  it('says reading status until the read answers, and status not read when it failed', () => {
    expect(headerChip({ state: 'pending' })).toEqual(READING_STATUS_CHIP)
    expect(headerChip({ state: 'failed' })).toEqual(STATUS_NOT_READ_CHIP)
    expect(READING_STATUS_CHIP.label).toBe('reading status')
    expect(STATUS_NOT_READ_CHIP.label).toBe('status not read')
    expect(READING_STATUS_CHIP.tone).toBe('neutral')
    expect(STATUS_NOT_READ_CHIP.tone).toBe('neutral')
  })

  it("is the activity's chip once the read answers", () => {
    expect(headerChip({ state: 'answered', activity: inputs('queued') })).toEqual({ tone: 'warn', label: 'queued' })
  })
})
