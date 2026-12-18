// sessionRights.ts -- who may act on the open session, as the Session
// view offers it (technical plan §13.3, §12.2 item 1, mockups
// decisions 67 and 68). Every action is a route's own and refused by the
// server whatever this module says: it decides only what the view offers,
// from three reads and nothing else -- the reader's role (GET /api/me), the
// session's creator (Session.creator, §13.3) and whether the session is
// a pull request's review session (SessionOutcome.reviewedPullRequest, the
// result read). The matrix it mirrors is internal/domain/authz/
// authorize.go's: approving a plan, prompting (Resume, Reply) and stopping
// are an administrator's or a maintainer's on any session and a member's on
// a session they created or joined, never a viewer's; stopping a pull
// request's review session takes an administrator or a maintainer whoever
// created it (isPRReviewSession, internal/adapters/inbound/httpapi/
// stop.go). The view knows who started a session, not who joined it, so it
// offers a member these actions on a session they started only; a null
// creator (no person started it, or the creator was deleted) gives a
// member none.
import type { Member, Session, SessionOutcome } from '@narvi/contracts/rest-dtos'

export type Role = Member['role']

/** The reader as GET /api/me answers: who they are and their role. */
export interface Reader {
  id: string
  role: Role
}

/** What the view knows of the result read, as far as rights go: not answered, failed, or its answer. */
export type ResultReadState = { state: 'pending' } | { state: 'failed' } | { state: 'answered'; outcome: Pick<SessionOutcome, 'reviewedPullRequest'> }

/** Whether the session is a pull request's review session: known only once the result read has answered. */
export type ReviewSessionKnowledge = 'review_session' | 'not_review_session' | 'unknown'

export function reviewSessionKnowledge(result: ResultReadState): ReviewSessionKnowledge {
  if (result.state !== 'answered') return 'unknown'
  return result.outcome.reviewedPullRequest === null ? 'not_review_session' : 'review_session'
}

export interface SessionRights {
  /** Resume and Reply: POST /api/sessions/{sessionID}/turns (authz.ActionPromptSession). */
  prompt: boolean
  /** Approve & build: POST /api/sessions/{sessionID}/plans/{planId}/approve (authz.ActionApprovePlan). */
  approvePlan: boolean
  /** Stop session: POST /api/sessions/{sessionID}/stop (authz.ActionStopSession). */
  stop: boolean
  /** Whether the reader is the session's creator, Session.creator. */
  readerStarted: boolean
}

const NO_RIGHTS: SessionRights = { prompt: false, approvePlan: false, stop: false, readerStarted: false }

/**
 * deriveSessionRights says what the view offers the reader. A reader not
 * read yet is offered nothing. A member is offered Stop only when the
 * result read has said the session reviews no pull request: until it
 * answers, or when it failed, whether the session is one is unknown, a
 * closed zero value that leaves administrators and maintainers unaffected.
 */
export function deriveSessionRights(reader: Reader | null, creator: Session['creator'], review: ReviewSessionKnowledge): SessionRights {
  if (reader === null) return NO_RIGHTS
  const readerStarted = creator !== null && creator !== undefined && creator.userId === reader.id
  switch (reader.role) {
    case 'admin':
    case 'maintainer':
      return { prompt: true, approvePlan: true, stop: true, readerStarted }
    case 'member':
      return { prompt: readerStarted, approvePlan: readerStarted, stop: readerStarted && review === 'not_review_session', readerStarted }
    default:
      // A viewer, or a role this client predates: offered nothing that writes.
      return { ...NO_RIGHTS, readerStarted }
  }
}

/** The verb a "who may" line names. */
export type WhoVerb = 'act' | 'write' | 'approve' | 'resume' | 'answer' | 'decide'

const VERB_OBJECT: Record<WhoVerb, string> = {
  act: 'act on it',
  write: 'write to it',
  approve: 'approve it',
  resume: 'resume it',
  answer: 'answer it',
  decide: 'decide it',
}

/** The people §13.3 lets act on a session, the creator named when the session has one. */
function people(creatorName: string | null, readerStarted: boolean): string {
  if (readerStarted) return 'you, who started it, members who joined it, maintainers and admins'
  if (creatorName !== null) return `${creatorName}, who started it, members who joined it, maintainers and admins`
  return 'members who joined it, maintainers and admins'
}

function capitalized(text: string): string {
  return text.charAt(0).toUpperCase() + text.slice(1)
}

/**
 * whoMayLine is the panel's line saying who may take the action it offers
 * (decision 67): the reader's own rights first, then the rule. A member who
 * did not start the session is told the view offers it to the member who
 * did; a viewer that they can read it; a session with no creator names
 * none. `readerMay` is whether the view offers the reader the action.
 */
export function whoMayLine(verb: WhoVerb, reader: Reader | null, creatorName: string | null, rights: Pick<SessionRights, 'readerStarted'>, readerMay: boolean): string {
  const who = people(creatorName, rights.readerStarted && readerMay)
  if (reader?.role === 'viewer') return `You can read this session. ${capitalized(who)} may ${VERB_OBJECT[verb]}.`
  if (reader?.role === 'member' && !readerMay) {
    const offered = creatorName === null ? 'maintainers and admins' : 'the member who started it'
    return `Who may ${verb}: ${who}; this view offers it to ${offered}`
  }
  return `Who may ${verb}: ${who}`
}

/**
 * whoMayStopLine is the line beside Stop session (decision 68): §13.3's
 * rule, a pull request's review session a maintainer's or an admin's, and,
 * for a member while the result read has not said whether the session is
 * one, why the view does not offer it yet.
 */
export function whoMayStopLine(reader: Reader | null, creatorName: string | null, rights: SessionRights, review: ReviewSessionKnowledge, resultFailed: boolean): string {
  if (review === 'review_session') {
    if (reader?.role === 'viewer') return 'You can read this session. Maintainers and admins may stop it.'
    if (reader?.role === 'member') return "Stopping a pull request's review session is a maintainer's or an admin's"
    return 'Who may stop it: maintainers and admins'
  }
  if (review === 'unknown' && reader?.role === 'member' && rights.readerStarted) {
    return resultFailed
      ? "Stop is not offered: the session's result could not be read, so whether it reviews a pull request, which a maintainer or an admin stops, is not known"
      : "Stop is offered once the session's result is read: a pull request's review session is a maintainer's or an admin's to stop"
  }
  const who = people(creatorName, rights.readerStarted && rights.stop)
  if (reader?.role === 'viewer') return `You can read this session. ${capitalized(who)} may stop it.`
  if (reader?.role === 'member' && !rights.stop) {
    const offered = creatorName === null ? 'maintainers and admins' : 'the member who started it'
    return `Who may stop it: ${who}; this view offers it to ${offered}`
  }
  return `Who may stop it: ${who}`
}
