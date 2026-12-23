// review.ts fakes the code review readout, its finding actions, the
// repository's false-positive patterns, and the release review screen
// (technical plan §26.1, §22, §15.2): one fully reviewed pull request with
// every panel the readout draws, one reviewed clean, one release whose
// composition review waits on a decision, and the rules the server applies
// to each action (who may act, which status may change to which). A session
// is associated with a pull request as the server associates it: the one
// its review or release record names, else the first one it opened; any
// other session gets the server's 400. A re-run review plays a review turn
// on the session and posts a fresh verdict when it ends.
import type { FalsePositivePattern, ReleaseManifestReadout, ReviewReadout, ReviewReadoutFinding, ReviewReadoutVerdict } from '@narvi/contracts/rest-dtos'

import type { DemoBackend } from './backend'
import { body, caller, fail, forbidden, now, ok, route, type DemoRoute, type Reply, type RouteContext } from './routing'
import { FOLDED_HEAD, SESSION_IDS } from './sessions'

const HOUR = 3_600_000
const DAY = 24 * HOUR

const NO_PULL_REQUEST = 'this session has no associated GitHub pull request'

/** What the demo keeps of one pull request's review: the readout's stored half, which the server reads from its tables. */
type StoredReview = Omit<ReviewReadout, 'sessionReuse'> & { sessionReuse: ReviewReadout['sessionReuse'] }

/** A release review: the release pull request's manifest check, as release_manifest_checks holds it. */
type StoredRelease = ReleaseManifestReadout

const REVIEW_HEAD = '7c41e9a2b85d03f6e1a9c4d72b0e85f3a6c19d40'
const DONE_HEAD = 'c4e7a1d9b2f5083e6a9c2d5f8b1e4a7d0c3f6e92'
const RELEASE_HEAD = '1f0a8c3e6b9d24a7f5c1e8b03d6a9f2c4e7b1d58'

function finding(fields: Partial<ReviewReadoutFinding> & Pick<ReviewReadoutFinding, 'identityHash' | 'severity' | 'filePath' | 'line' | 'description' | 'status'>): ReviewReadoutFinding {
  const line = fields.line ?? 1
  return { sentinelKind: null, suggestedFix: null, rebuttalText: null, startLine: line, endLine: line, source: 'primary', additionCheck: null, standing: demoStanding(fields.status), ...fields }
}

/**
 * demoStanding is the demo's stand-in for the server's standing of a
 * finding with no sentinel kind, no could-not-read field and no rubric
 * version: an open finding blocks, a rebutted one is dismissed (technical
 * plan §26.1), any other status is resolved.
 */
function demoStanding(status: ReviewReadoutFinding['status']): ReviewReadoutFinding['standing'] {
  if (status === 'rebutted') return 'dismissed'
  return status === 'open' || status === 'fix_recorded' ? 'blocking' : 'resolved'
}

function seedReviews(startMs: number): Map<string, StoredReview> {
  const iso = (agoMs: number) => new Date(startMs - agoMs).toISOString()
  const reviewVerdict: ReviewReadoutVerdict = {
    riskLevel: 'high',
    premise: 'ok',
    blastRadius: ['auth', 'public_api'],
    filesChanged: 6,
    testsCoverage: 'adequate',
    docsDrift: 'none',
    proposedShippable: 'needs_human',
    shippable: 'needs_human',
    digest: {
      summary: 'Moves webhook signature checks into one verifier shared by the three webhook routes, and adds a timestamp header so a stale delivery is refused. The direction is right; two details of the check itself leave the endpoint replayable and the comparison timing-dependent.',
      archDecisions: [
        { decision: 'One verifier module shared by every webhook route', rejectedAlternative: 'A check inlined in each handler, as before', conventionConformance: 'Matches how src/auth already centralises token checks' },
      ],
      stackRisks: 'The verifier now runs before body parsing: any route that read a parsed body for logging must read the raw one instead.',
      unverifiedLimits: 'Delivery retries from the payment provider were not exercised: no sandbox credentials for it.',
      descriptionAdequacy: 'drift',
      adequacyExplanation: 'The description says deliveries older than five minutes are refused; the code allows twenty-four hours.',
      proposedBody: '## What\nOne verifier for every webhook route, with a timestamp check.\n\n## Why\nThe three routes checked signatures three different ways.\n\n## Notes\nThe tolerance is 24 hours in this revision; the review asks for 5 minutes.',
      contestedPoints: null,
    },
    reviewPath: 'deep',
    counterReview: 'done',
    factCheck: 'done',
    factCheckKilled: 1,
    additionsFactCheck: 'done',
    additionsFactCheckKilled: 0,
    additionsCheck: 'checked',
    headSha: REVIEW_HEAD,
    postedAt: iso(25 * HOUR),
    sessionId: SESSION_IDS.review,
    // §26.1 item 1: the reviewer's why-line, and what the server named
    // for the class -- the reviewer reported medium, and two findings are
    // open (the high one raised the risk).
    whyLine: 'The direction is right, but the signature comparison leaks timing and the timestamp window lets a captured delivery be replayed for a day.',
    blockers: [
      { input: 'risk_level', value: 'medium', level: 'needs_human' },
      { input: 'open_findings', value: '1 high, 1 medium', level: 'needs_human' },
      { input: 'could_not_read', value: '1 high', level: 'needs_human' },
    ],
  }
  const doneVerdict: ReviewReadoutVerdict = {
    riskLevel: 'low',
    premise: 'ok',
    blastRadius: ['dependencies'],
    filesChanged: 2,
    testsCoverage: 'adequate',
    docsDrift: 'none',
    proposedShippable: 'auto',
    shippable: 'auto',
    digest: {
      summary: 'Bumps pgx from v5.5 to v5.6 in go.mod and go.sum. The changelog between the two lists no breaking change for the APIs this service calls, and every suite passes.',
      descriptionAdequacy: 'ok',
      adequacyExplanation: 'The description says what changed and that the suites pass, which is what the diff shows.',
    },
    reviewPath: 'light',
    counterReview: null,
    factCheck: 'done',
    factCheckKilled: 0,
    headSha: DONE_HEAD,
    postedAt: iso(4 * HOUR),
    sessionId: SESSION_IDS.done,
    whyLine: 'A patch-level bump: nothing this service calls changed, and every suite passes.',
    blockers: [],
  }
  // The folded session's pull request: its code review asks for a person, and no decision inbox lists it.
  const foldedVerdict: ReviewReadoutVerdict = {
    riskLevel: 'medium',
    premise: 'ok',
    blastRadius: ['public_api'],
    filesChanged: 2,
    testsCoverage: 'adequate',
    docsDrift: 'none',
    proposedShippable: 'needs_human',
    shippable: 'needs_human',
    digest: {
      summary: 'Retries a timed-out export call once, with the idempotency key of the first call, and tests a timeout followed by a success and two timeouts in a row.',
      descriptionAdequacy: 'ok',
      adequacyExplanation: 'The description names the retry, its bound and the key it reuses, which is what the diff does.',
    },
    reviewPath: 'light',
    counterReview: null,
    factCheck: 'done',
    factCheckKilled: 0,
    headSha: FOLDED_HEAD,
    postedAt: iso(70 * 60_000),
    sessionId: SESSION_IDS.folded,
    whyLine: 'A retry on a money path: it reads right, and a person should confirm the provider honours a reused key.',
    blockers: [{ input: 'risk_level', value: 'medium', level: 'needs_human' }],
  }
  return new Map<string, StoredReview>([
    [
      SESSION_IDS.folded,
      {
        repoFullName: 'acme/payroll-api',
        prNumber: 1221,
        prTitle: 'retry the payroll export on a provider timeout',
        prState: 'open',
        latestVerdict: foldedVerdict,
        findings: [],
        history: [{ postedAt: foldedVerdict.postedAt, riskLevel: 'medium', shippable: 'needs_human', headSha: FOLDED_HEAD }],
        epistemicOutcome: null,
        sessionReuse: { mentionCount: 1, claimedAt: iso(80 * 60_000) },
        visualQa: null,
        sentinelFix: null,
        handoffReadiness: null,
      },
    ],
    [
      SESSION_IDS.review,
      {
        repoFullName: 'acme/storefront-web',
        prNumber: 1187,
        prTitle: 'harden webhook signature validation',
        prState: 'open',
        latestVerdict: reviewVerdict,
        findings: [
          finding({
            identityHash: '9a1f4c7e2b80',
            severity: 'medium',
            filePath: 'src/webhooks/handler.ts',
            line: 31,
            description: 'The raw signature header was logged at debug level, which writes a valid signature for this body to the logs.',
            sentinelKind: null,
            status: 'fix_merged',
          }),
          // §22.1.2: a finding a later whole review confirmed fixed, after the
          // file under it changed since the head where it was raised.
          finding({
            identityHash: 'a2f6c8e0d317',
            severity: 'medium',
            filePath: 'src/webhooks/routes.ts',
            line: 44,
            description: 'A delivery with no signature header was treated as unsigned instead of being refused.',
            status: 'fixed',
            fixedHeadSha: REVIEW_HEAD,
            defectClass: 'input_validation',
            repairScope: 'local',
            reportedRepairScope: 'local',
          }),
          finding({
            identityHash: '3e5b0d9a6c21',
            severity: 'low',
            filePath: 'src/webhooks/verify.test.ts',
            line: 12,
            description: 'The test fixture holds what looks like a live webhook secret.',
            status: 'rebutted',
            rebuttalText: 'It is the provider\'s documented test secret, valid only against their sandbox.',
          }),
          finding({
            identityHash: 'b7d2e8f1a043',
            severity: 'high',
            filePath: 'src/webhooks/verify.ts',
            line: 2,
            description: 'The signature comparison uses ===, which returns as soon as one character differs: the time it takes leaks how much of a forged signature is right.',
            suggestedFix: '-  return sig === hmac(body, secret)\n+  return timingSafeEqual(Buffer.from(sig), Buffer.from(hmac(body, secret)))',
            status: 'open',
            // §26.1: the same cause shows elsewhere, and the search finds it.
            defectClass: 'authorization_identity',
            repairScope: 'pattern',
            reportedRepairScope: 'pattern',
            repairLocator: "rg -n 'sig(nature)? ===' src/webhooks",
          }),
          finding({
            identityHash: 'c4a9f6b3e518',
            severity: 'medium',
            filePath: 'src/webhooks/handler.ts',
            line: 18,
            description: 'The timestamp tolerance accepts a delivery up to 24 hours old, so a captured request can be replayed all day. Five minutes is the usual bound.',
            suggestedFix: '-const MAX_SKEW_SECONDS = 24 * 60 * 60\n+const MAX_SKEW_SECONDS = 5 * 60',
            status: 'open',
            source: 'counter_review',
            additionCheck: 'checked',
            // §26.1: the class of the missing header this review confirmed
            // fixed, raised again by it: the server asks for a rethink.
            defectClass: 'input_validation',
            repairScope: 'rethink',
            reportedRepairScope: 'local',
            rethinkAfter: { identityHash: 'a2f6c8e0d317', headSha: REVIEW_HEAD },
          }),
          // §26.1: a finding resting on what the reviewer could not read keeps
          // its severity and waits on a person, not the author.
          finding({
            identityHash: 'e81c5a7d3f92',
            severity: 'high',
            filePath: 'src/webhooks/verify.ts',
            line: 7,
            description: 'The check trusts the signing library to refuse an empty secret. If it does not, a deployment with no secret set accepts any signature.',
            status: 'open',
            standing: 'could_not_read',
            defectClass: 'authorization_identity',
            repairScope: 'local',
            reportedRepairScope: 'local',
            couldNotRead: { kind: 'dependency_source', reference: '@acme/signing 3.2.0, src/hmac.ts' },
          }),
        ],
        history: [
          { postedAt: reviewVerdict.postedAt, riskLevel: 'high', shippable: 'needs_human', headSha: REVIEW_HEAD },
          { postedAt: iso(2 * DAY), riskLevel: 'medium', shippable: 'needs_human', headSha: '0d3b7f9e1a5c4682b0e7d9f3a1c5b8e2d4f6a037' },
        ],
        epistemicOutcome: null,
        sessionReuse: { mentionCount: 2, claimedAt: iso(26 * HOUR) },
        visualQa: 'pass',
        sentinelFix: { status: 'fix_merged', fixPrNumber: 1189, stackRegistered: true },
        handoffReadiness: null,
      },
    ],
    [
      SESSION_IDS.done,
      {
        repoFullName: 'acme/payroll-api',
        prNumber: 1198,
        prTitle: 'bump pgx to v5.6 across services',
        prState: 'open',
        latestVerdict: doneVerdict,
        findings: [],
        history: [{ postedAt: doneVerdict.postedAt, riskLevel: 'low', shippable: 'auto', headSha: DONE_HEAD }],
        epistemicOutcome: 'minor',
        sessionReuse: { mentionCount: 1, claimedAt: iso(5 * HOUR) },
        visualQa: null,
        sentinelFix: null,
        handoffReadiness: null,
      },
    ],
  ])
}

function seedRelease(startMs: number): StoredRelease {
  const iso = (agoMs: number) => new Date(startMs - agoMs).toISOString()
  const pr = (number: number, title: string, fields: Partial<ReleaseManifestReadout['mergedPrs'][number]> = {}): ReleaseManifestReadout['mergedPrs'][number] => ({
    number,
    title,
    hasApprovingReview: true,
    mergedViaAdminOverride: false,
    ciConclusion: 'success',
    wasReverted: false,
    revertReviewState: 'unknown',
    revertedAfterMergeSeconds: null,
    hadManualConflictResolution: false,
    highRiskFlagged: false,
    ...fields,
  })
  return {
    repoFullName: 'acme/payroll-api',
    prNumber: 1213,
    baseRef: 'release/2026.12.01',
    headRef: 'release/2026.12.15',
    computed: true,
    computedAt: iso(6.8 * HOUR),
    constituentPrCount: 9,
    coveragePartial: false,
    aggregateReviewTriggered: true,
    aggregateReviewTriggerReasons: ['a constituent pull request was merged with a red check', 'two constituents touch the same migration sequence'],
    findings: [
      { kind: 'red_at_merge', prNumber: 1201, prTitle: 'payout retries: idempotency keys', detail: 'Merged by an administrator override while the integration suite was red.' },
      { kind: 'unreviewed_merge', prNumber: 1203, prTitle: 'docs: payout states', detail: 'Merged by an administrator override with no approving review.' },
    ],
    mergedPrs: [
      pr(1192, 'tax tables for 2027'),
      pr(1194, 'export: stream CSV instead of buffering'),
      pr(1196, 'scheduler: drop the legacy cron parser'),
      pr(1198, 'bump pgx to v5.6 across services'),
      pr(1199, 'migrations: index payouts by tenant', { highRiskFlagged: true }),
      pr(1201, 'payout retries: idempotency keys', { mergedViaAdminOverride: true, ciConclusion: 'failure', hasApprovingReview: true }),
      pr(1203, 'docs: payout states', { hasApprovingReview: false, mergedViaAdminOverride: true }),
      pr(1204, 'scheduler: exponential backoff on recovery sweep', { hadManualConflictResolution: true }),
      pr(1206, 'revert: payout webhooks v2', { wasReverted: true, revertReviewState: 'reviewed', revertedAfterMergeSeconds: 5_400 }),
    ],
    compositionReviewedAt: iso(6.5 * HOUR),
    compositionFindings: [
      { kind: 'conflict', detail: 'Pull requests 1199 and 1201 both add migration 000212; whichever runs second fails on a fresh database.' },
      { kind: 'invalidated_assumption', detail: 'Pull request 1204 backs off on the recovery sweep assuming the legacy cron parser, which pull request 1196 removes.' },
    ],
    compositionHeadSha: RELEASE_HEAD,
    compositionDiffTruncated: false,
    compositionDecision: 'pending',
    compositionDecisionBy: null,
    compositionDecisionAt: null,
  }
}

function seedPatterns(startMs: number): FalsePositivePattern[] {
  const iso = (agoMs: number) => new Date(startMs - agoMs).toISOString()
  return [
    { id: '6b2e9d01-0001-4c3f-8a7e-5d1c9b3f2a01', repoFullName: 'acme/storefront-web', reason: 'Provider test secrets in *.test.ts fixtures are documented sandbox values, never live ones.', createdAt: iso(12 * DAY), hitCount: 7, lastHitAt: iso(25 * HOUR), retiredAt: null },
    { id: '6b2e9d02-0002-4c3f-8a7e-5d1c9b3f2a02', repoFullName: 'acme/storefront-web', reason: 'Generated GraphQL types under src/gql/ are never edited by hand.', createdAt: iso(30 * DAY), hitCount: 3, lastHitAt: iso(9 * DAY), retiredAt: null },
    { id: '6b2e9d03-0003-4c3f-8a7e-5d1c9b3f2a03', repoFullName: 'acme/storefront-web', reason: 'console.debug in src/dev/ only runs in local builds.', createdAt: iso(60 * DAY), hitCount: 1, lastHitAt: iso(50 * DAY), retiredAt: iso(20 * DAY) },
    { id: '6b2e9d04-0004-4c3f-8a7e-5d1c9b3f2a04', repoFullName: 'acme/payroll-api', reason: 'SQL built in internal/report/ is assembled from constants only.', createdAt: iso(45 * DAY), hitCount: 11, lastHitAt: iso(3 * DAY), retiredAt: null },
  ]
}

/** ReviewState is the review tables the demo holds: readouts by session, the release check, and every repository's false-positive patterns. */
export class ReviewState {
  private readonly reviews: Map<string, StoredReview>
  private readonly releases: Map<string, StoredRelease>
  readonly patterns: FalsePositivePattern[]

  constructor(startMs: number) {
    this.reviews = seedReviews(startMs)
    this.releases = new Map([[SESSION_IDS.release, seedRelease(startMs)]])
    this.patterns = seedPatterns(startMs)
  }

  release(sessionId: string): StoredRelease | null {
    return this.releases.get(sessionId) ?? null
  }

  /** pullRequestOf is the pull request the server associates with the session, or null. */
  pullRequestOf(backend: DemoBackend, sessionId: string): { repoFullName: string; prNumber: number } | null {
    const stored = this.reviews.get(sessionId) ?? this.releases.get(sessionId)
    if (stored) return { repoFullName: stored.repoFullName, prNumber: stored.prNumber }
    return backend.openedPullRequest(sessionId)
  }

  /** readout is GET /api/sessions/:id/review: the stored review, or a pull request no verdict was ever posted for. */
  readout(backend: DemoBackend, sessionId: string): ReviewReadout | null {
    const stored = this.reviews.get(sessionId)
    if (stored) return { ...stored, findings: stored.findings.map((f) => ({ ...f })), history: [...stored.history] }
    const pr = this.pullRequestOf(backend, sessionId)
    if (pr === null) return null
    const session = backend.session(sessionId)
    return {
      ...pr,
      prTitle: session?.title ?? null,
      prState: 'open',
      latestVerdict: null,
      findings: [],
      history: [],
      epistemicOutcome: null,
      sessionReuse: { mentionCount: 1, claimedAt: session?.createdAt ?? new Date(0).toISOString() },
      visualQa: null,
      sentinelFix: null,
      handoffReadiness: null,
    }
  }

  stored(sessionId: string): StoredReview | null {
    return this.reviews.get(sessionId) ?? null
  }

  /**
   * postVerdict records a re-run review's verdict at iso: the latest one
   * again, on the same head, now posted, its reviewer reporting low risk.
   * As the server computes it, the author's open findings raise the risk
   * and hold the class, those a person decides hold it apart without
   * raising the risk, and an auto verdict has no blocker. The re-run
   * writes its own why-line, which says what it found: a verdict never
   * shows the reasons of the one before it.
   */
  postVerdict(sessionId: string, iso: string): void {
    const stored = this.reviews.get(sessionId)
    if (!stored?.latestVerdict) return
    // §26.1: the author's findings and those a person decides are counted
    // apart, by their standing; only the author's raise the risk.
    const blocking = stored.findings.filter((f) => f.standing === 'blocking')
    const forPerson = stored.findings.filter((f) => f.standing === 'could_not_read')
    const risk = blocking.some((f) => f.severity === 'high') ? 'high' : blocking.some((f) => f.severity === 'medium') ? 'medium' : 'low'
    const shippable = blocking.length === 0 && forPerson.length === 0 ? 'auto' : 'needs_human'
    const counts = (findings: ReviewReadoutFinding[]) =>
      (['high', 'medium', 'low'] as const)
        .map((severity) => [findings.filter((f) => f.severity === severity).length, severity] as const)
        .filter(([n]) => n > 0)
        .map(([n, severity]) => `${n} ${severity}`)
        .join(', ')
    const blockers: ReviewReadoutVerdict['blockers'] = [
      ...(blocking.length === 0 ? [] : [{ input: 'open_findings' as const, value: counts(blocking), level: 'needs_human' as const }]),
      ...(forPerson.length === 0 ? [] : [{ input: 'could_not_read' as const, value: counts(forPerson), level: 'needs_human' as const }]),
    ]
    const whyLine =
      blocking.length > 0
        ? `This pass found nothing new, but findings of the earlier review are still open (${counts(blocking)}).`
        : forPerson.length > 0
          ? `This pass found nothing new; a person decides the findings resting on what the reviewer could not read (${counts(forPerson)}).`
          : 'Every finding of the earlier review is answered, and this pass found nothing new.'
    const verdict: ReviewReadoutVerdict = { ...stored.latestVerdict, riskLevel: risk, shippable, proposedShippable: shippable, postedAt: iso, blockers, whyLine }
    this.reviews.set(sessionId, { ...stored, latestVerdict: verdict, history: [{ postedAt: iso, riskLevel: risk, shippable, headSha: verdict.headSha }, ...stored.history] })
  }
}

/** findingWrite runs one maintainer's write to a finding of the session's pull request: the server's 404, 403 and 400 first, then write's answer. */
function findingWrite<T>(ctx: RouteContext, write: (f: ReviewReadoutFinding) => Reply<T>): Reply<T> {
  const sessionId = ctx.params.sessionId ?? ''
  if (ctx.backend.session(sessionId) === null) return fail(404, 'session not found')
  const refused = forbidden(ctx, 'edit_review_verdict')
  if (refused) return refused
  if (ctx.backend.reviews.pullRequestOf(ctx.backend, sessionId) === null) return fail(400, NO_PULL_REQUEST)
  const stored = ctx.backend.reviews.stored(sessionId)
  const f = stored?.findings.find((x) => x.identityHash === ctx.params.identityHash)
  if (!stored || !f) return fail(404, 'no finding with this identity hash on this pull request')
  return write(f)
}

function compositionDecision(ctx: RouteContext, action: 'edit_review_verdict' | 'acknowledge_release_composition' | 'unblock_release_composition', from: ReleaseManifestReadout['compositionDecision'], to: ReleaseManifestReadout['compositionDecision'], auditAction: string) {
  const sessionId = ctx.params.sessionId ?? ''
  if (ctx.backend.session(sessionId) === null) return fail(404, 'session not found')
  const refused = forbidden(ctx, action)
  if (refused) return refused
  const release = ctx.backend.reviews.release(sessionId)
  if (release === null) return fail(400, 'this session has no release manifest check on record')
  if (!release.compositionReviewedAt) return fail(400, "this release's composition review has not completed yet -- nothing to decide on")
  if (release.compositionDecision !== from) return fail(409, `this release's composition decision is already ${release.compositionDecision}`)
  const me = caller(ctx)
  const at = now(ctx)
  release.compositionDecision = to
  release.compositionDecisionBy = me.id
  release.compositionDecisionAt = at
  ctx.backend.patchInboxRows((item) => item.sessionId === sessionId && item.isRelease === true, { compositionDecision: to })
  ctx.backend.audit(me.id, auditAction, 'session', sessionId, { compositionDecision: to })
  return ok({ sessionId, compositionDecision: to, compositionDecisionBy: me.id, compositionDecisionAt: at })
}

export const REVIEW_ROUTES: readonly DemoRoute[] = [
  route('getReviewReadout', 'GET', '/api/sessions/:sessionId/review', (ctx) => {
    const sessionId = ctx.params.sessionId ?? ''
    if (ctx.backend.session(sessionId) === null) return fail(404, 'session not found')
    const readout = ctx.backend.reviews.readout(ctx.backend, sessionId)
    return readout === null ? fail(400, NO_PULL_REQUEST) : ok(readout)
  }),
  route('retriggerReview', 'POST', '/api/sessions/:sessionId/review/retrigger', (ctx) => {
    const sessionId = ctx.params.sessionId ?? ''
    if (ctx.backend.session(sessionId) === null) return fail(404, 'session not found')
    const refused = forbidden(ctx, 'retrigger_review')
    if (refused) return refused
    if (ctx.backend.reviews.pullRequestOf(ctx.backend, sessionId) === null) return fail(400, `${NO_PULL_REQUEST} to review`)
    return ok({ id: ctx.backend.startReviewTurn(sessionId), status: 'pending' }, 201)
  }),
  route('rebutReviewFinding', 'POST', '/api/sessions/:sessionId/review/findings/:identityHash/rebut', (ctx) =>
    findingWrite(ctx, (f) => {
      const text = body<{ rebuttalText: string }>(ctx).rebuttalText
      if (typeof text !== 'string' || text.trim() === '') return fail(400, 'rebuttalText is required')
      f.status = 'rebutted'
      f.standing = demoStanding(f.status)
      f.rebuttalText = text.trim()
      return ok({ identityHash: f.identityHash, sentinelKind: f.sentinelKind, severity: f.severity, filePath: f.filePath, line: f.line, description: f.description, suggestedFix: f.suggestedFix, status: f.status, rebuttalText: f.rebuttalText })
    }),
  ),
  route('applySuggestion', 'POST', '/api/sessions/:sessionId/review/findings/:identityHash/apply-suggestion', (ctx) =>
    findingWrite(ctx, (f) => {
      if (f.suggestedFix === null) return fail(400, 'this finding has no suggested fix to apply')
      if (f.status !== 'open') return fail(409, `this finding's own status (${f.status}) is not eligible for manual apply-suggestion -- its remediation is already owned by another path`)
      f.status = 'fix_applied'
      f.standing = demoStanding(f.status)
      const commitSha = ctx.backend.nextId().replace(/-/g, '').padEnd(40, 'a').slice(0, 40)
      return ok({ identityHash: f.identityHash, commitSha, applied: true, message: `Committed the suggested fix to ${f.filePath} on the pull request's branch.` })
    }),
  ),
  route('listFalsePositivePatterns', 'GET', '/api/repos/:owner/:repo/false-positive-patterns', (ctx) => {
    const refused = forbidden(ctx, 'manage_false_positive_patterns')
    if (refused) return refused
    const repoFullName = `${ctx.params.owner}/${ctx.params.repo}`
    return ok({ patterns: ctx.backend.reviews.patterns.filter((p) => p.repoFullName === repoFullName).map((p) => ({ ...p })) })
  }),
  route('retireFalsePositivePattern', 'POST', '/api/repos/:owner/:repo/false-positive-patterns/:patternId/retire', (ctx) => {
    const refused = forbidden(ctx, 'manage_false_positive_patterns')
    if (refused) return refused
    const repoFullName = `${ctx.params.owner}/${ctx.params.repo}`
    const pattern = ctx.backend.reviews.patterns.find((p) => p.id === ctx.params.patternId && p.repoFullName === repoFullName)
    if (!pattern) return fail(404, 'no false-positive pattern with this id')
    if (pattern.retiredAt !== null) return fail(409, 'this pattern is already retired')
    pattern.retiredAt = now(ctx)
    return ok({ ...pattern })
  }),
  route('getReleaseManifestReadout', 'GET', '/api/sessions/:sessionId/release-manifest', (ctx) => {
    const sessionId = ctx.params.sessionId ?? ''
    if (ctx.backend.session(sessionId) === null) return fail(404, 'session not found')
    const release = ctx.backend.reviews.release(sessionId)
    if (release) return ok({ ...release, findings: [...release.findings], mergedPrs: [...release.mergedPrs], compositionFindings: [...release.compositionFindings] })
    const pr = ctx.backend.reviews.pullRequestOf(ctx.backend, sessionId)
    if (pr === null) return fail(400, NO_PULL_REQUEST)
    // Never computed for this pull request: the server's computed=false answer.
    return ok({ ...pr, computed: false, constituentPrCount: 0, coveragePartial: false, aggregateReviewTriggered: false, aggregateReviewTriggerReasons: [], findings: [], mergedPrs: [], compositionFindings: [], compositionDecision: 'pending' })
  }),
  route('blockReleaseComposition', 'POST', '/api/sessions/:sessionId/release-manifest/block', (ctx) => compositionDecision(ctx, 'edit_review_verdict', 'pending', 'blocked', 'release_composition.blocked')),
  route('acknowledgeReleaseComposition', 'POST', '/api/sessions/:sessionId/release-manifest/acknowledge', (ctx) => compositionDecision(ctx, 'acknowledge_release_composition', 'pending', 'acknowledged', 'release_composition.acknowledged')),
  route('unblockReleaseComposition', 'POST', '/api/sessions/:sessionId/release-manifest/unblock', (ctx) => compositionDecision(ctx, 'unblock_release_composition', 'blocked', 'pending', 'release_composition.unblocked')),
]
