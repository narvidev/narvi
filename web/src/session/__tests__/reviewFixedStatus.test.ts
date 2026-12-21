import { describe, expect, it } from 'vitest'

import { findingStandingChip, findingStatusLabel, findingStatusText, findingStatusTone, holdsForAuthor } from '../reviewFormat'

// Technical plan §22.1.2: a finding a later whole review
// confirmed fixed reads as fixed, "fixed at" the confirming review's short
// head, in the ok tone, holding nothing.
describe('a finding confirmed fixed', () => {
  it('says fixed at the short head of the review that confirmed it', () => {
    expect(findingStatusText({ status: 'fixed', fixedHeadSha: '9f3c2a1b7e5d4c6a8b0e2f4a6c8e0a2c4e6a8c0e' })).toBe('fixed at 9f3c2a1')
  })

  it('says fixed alone when the server sent no head', () => {
    expect(findingStatusText({ status: 'fixed' })).toBe('fixed')
    expect(findingStatusText({ status: 'fixed', fixedHeadSha: null })).toBe('fixed')
    expect(findingStatusLabel('fixed')).toBe('fixed')
  })

  it('reads every other status by its label, a head sent or not', () => {
    expect(findingStatusText({ status: 'open', fixedHeadSha: '9f3c2a1b7e5d' })).toBe('open')
    expect(findingStatusText({ status: 'fix_applied' })).toBe('fix applied')
  })

  it('is in the ok tone and holds nothing', () => {
    expect(findingStatusTone('fixed')).toBe('ok')
    expect(holdsForAuthor({ status: 'fixed', standing: 'resolved' })).toBe(false)
    expect(findingStandingChip({ status: 'fixed', standing: 'resolved' })).toBeNull()
  })
})
