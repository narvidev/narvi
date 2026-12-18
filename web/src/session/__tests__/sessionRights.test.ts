// sessionRights.test.ts -- who the Session view offers each action to
// (technical plan §13.3): from GET /api/me's role,
// Session.creator and SessionOutcome.reviewedPullRequest, and nothing else.
import { describe, expect, it } from 'vitest'

import type { Session } from '@narvi/contracts/rest-dtos'

import { deriveSessionRights, reviewSessionKnowledge, whoMayLine, whoMayStopLine, type Reader, type ReviewSessionKnowledge } from '../sessionRights'

const ANA = { userId: 'u-ana', displayName: 'Ana Ruiz' }
const reader = (role: Reader['role'], id = 'u-ana'): Reader => ({ id, role })
const creator = (c: Session['creator']) => c

describe('reviewSessionKnowledge -- whether the session reviews a pull request, from the result read', () => {
  it('is unknown until the result read answers, and when it failed', () => {
    expect(reviewSessionKnowledge({ state: 'pending' })).toBe('unknown')
    expect(reviewSessionKnowledge({ state: 'failed' })).toBe('unknown')
  })

  it('is told by a non-null reviewedPullRequest', () => {
    expect(reviewSessionKnowledge({ state: 'answered', outcome: { reviewedPullRequest: null } })).toBe('not_review_session')
    const reviewed = { repoFullName: 'acme/narvi', number: 7, review: { state: 'absent', verdict: null, supersededVerdict: null, freshness: { state: 'not_applicable', reason: null } } } as const
    expect(reviewSessionKnowledge({ state: 'answered', outcome: { reviewedPullRequest: reviewed } })).toBe('review_session')
  })
})

describe('deriveSessionRights', () => {
  const ALL: ReviewSessionKnowledge[] = ['review_session', 'not_review_session', 'unknown']

  it.each(ALL)("offers a viewer nothing that writes (%s)", (review) => {
    expect(deriveSessionRights(reader('viewer'), creator(ANA), review)).toEqual({ prompt: false, approvePlan: false, stop: false, readerStarted: true })
  })

  it.each(['admin', 'maintainer'] as const)('offers an %s every action, on any session, a review session included, whatever the result read says', (role) => {
    for (const review of ALL) {
      expect(deriveSessionRights(reader(role, 'u-other'), creator(ANA), review)).toEqual({ prompt: true, approvePlan: true, stop: true, readerStarted: false })
    }
  })

  it('offers a member who started the session Resume, Reply, Approve & build, and Stop when it reviews no pull request', () => {
    expect(deriveSessionRights(reader('member'), creator(ANA), 'not_review_session')).toEqual({ prompt: true, approvePlan: true, stop: true, readerStarted: true })
  })

  // MUTATION TEST: drop `review === 'not_review_session'` from the member's
  // stop and re-run -- a member is offered Stop on a pull request's review
  // session, and while the result read is pending or failed.
  it("offers a member no Stop on their own pull request's review session", () => {
    expect(deriveSessionRights(reader('member'), creator(ANA), 'review_session').stop).toBe(false)
  })

  it('offers a member no Stop while the result read has not answered or failed, administrators and maintainers unaffected', () => {
    expect(deriveSessionRights(reader('member'), creator(ANA), 'unknown').stop).toBe(false)
    expect(deriveSessionRights(reader('admin', 'u-x'), creator(ANA), 'unknown').stop).toBe(true)
    expect(deriveSessionRights(reader('maintainer', 'u-x'), creator(ANA), 'unknown').stop).toBe(true)
  })

  it('offers a member on a session another member started no action that writes', () => {
    expect(deriveSessionRights(reader('member', 'u-kofi'), creator(ANA), 'not_review_session')).toEqual({ prompt: false, approvePlan: false, stop: false, readerStarted: false })
  })

  it("gives a member no creator's rights on a session with no creator (none started it, or the creator was deleted)", () => {
    expect(deriveSessionRights(reader('member'), creator(null), 'not_review_session')).toEqual({ prompt: false, approvePlan: false, stop: false, readerStarted: false })
    expect(deriveSessionRights(reader('member'), undefined, 'not_review_session')).toEqual({ prompt: false, approvePlan: false, stop: false, readerStarted: false })
  })

  it('offers nothing before GET /api/me answers', () => {
    expect(deriveSessionRights(null, creator(ANA), 'not_review_session')).toEqual({ prompt: false, approvePlan: false, stop: false, readerStarted: false })
  })
})

describe('whoMayLine -- the panel names the creator and the rule', () => {
  it('tells the member who started it that they may act', () => {
    const r = reader('member')
    expect(whoMayLine('act', r, 'Ana Ruiz', deriveSessionRights(r, ANA, 'unknown'), true)).toBe('Who may act: you, who started it, members who joined it, maintainers and admins')
  })

  it('tells another member who may, and that this view offers it to the member who started it', () => {
    const r = reader('member', 'u-kofi')
    expect(whoMayLine('approve', r, 'Ana Ruiz', deriveSessionRights(r, ANA, 'unknown'), false)).toBe(
      'Who may approve: Ana Ruiz, who started it, members who joined it, maintainers and admins; this view offers it to the member who started it',
    )
  })

  it('tells a viewer they can read it', () => {
    const r = reader('viewer', 'u-lea')
    expect(whoMayLine('resume', r, 'Ana Ruiz', deriveSessionRights(r, ANA, 'unknown'), false)).toBe(
      'You can read this session. Ana Ruiz, who started it, members who joined it, maintainers and admins may resume it.',
    )
  })

  it('names no creator when the session has none, and says the view offers it to maintainers and admins', () => {
    const r = reader('member')
    expect(whoMayLine('write', r, null, deriveSessionRights(r, null, 'unknown'), false)).toBe(
      'Who may write: members who joined it, maintainers and admins; this view offers it to maintainers and admins',
    )
    const admin = reader('admin', 'u-x')
    expect(whoMayLine('act', admin, null, deriveSessionRights(admin, null, 'unknown'), true)).toBe('Who may act: members who joined it, maintainers and admins')
  })
})

describe('whoMayStopLine -- a review session is a maintainer\'s or an admin\'s to stop', () => {
  it("tells a member a pull request's review session is a maintainer's or an admin's", () => {
    const r = reader('member')
    expect(whoMayStopLine(r, 'Ana Ruiz', deriveSessionRights(r, ANA, 'review_session'), 'review_session', false)).toBe("Stopping a pull request's review session is a maintainer's or an admin's")
  })

  it('tells a maintainer who may stop a review session', () => {
    const r = reader('maintainer', 'u-sam')
    expect(whoMayStopLine(r, 'Ana Ruiz', deriveSessionRights(r, ANA, 'review_session'), 'review_session', false)).toBe('Who may stop it: maintainers and admins')
  })

  it('tells the member who started it why Stop waits on the result read, pending or failed', () => {
    const r = reader('member')
    const rights = deriveSessionRights(r, ANA, 'unknown')
    expect(whoMayStopLine(r, 'Ana Ruiz', rights, 'unknown', false)).toContain("Stop is offered once the session's result is read")
    expect(whoMayStopLine(r, 'Ana Ruiz', rights, 'unknown', true)).toContain("the session's result could not be read")
  })

  it('tells the member who started a session that reviews nothing that they may stop it', () => {
    const r = reader('member')
    expect(whoMayStopLine(r, 'Ana Ruiz', deriveSessionRights(r, ANA, 'not_review_session'), 'not_review_session', false)).toBe(
      'Who may stop it: you, who started it, members who joined it, maintainers and admins',
    )
  })
})
