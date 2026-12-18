// reviewRendering.test.tsx -- the review views' own defining risk, proven at the
// RENDER boundary: every field the code-review/release-review views draw
// (digest summary, architecture-decision prose, stack-risk text, a
// finding's own description/filePath/suggestedFix/rebuttalText, a
// manifest PR's own title, an aggregate-review trigger reason) is
// authored by a model or by the PR's own author -- i.e. by an attacker in
// the threat model that matters. Mirrors timelineRendering.test.tsx's own
// established pattern exactly: renderToStaticMarkup, no jsdom needed,
// proving React's default escaping is actually in effect (a raw `<img`
// would appear in the markup if any of these components ever started
// using dangerouslySetInnerHTML -- which is precisely the mutation the
// "guard" tests below arm against).
import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import type { ReleaseManifestPR, ReleaseManifestReadout, ReviewReadoutFinding, ReviewReadoutVerdict, ShippableBlocker } from '@narvi/contracts/rest-dtos'

import { BLOCKERS_LEAD_IN, DigestSections, FindingCard, FindingsAppendix, HandoffReadinessCard, NOT_RECORDED, PrGitHubLink, ReviewSessionPanel, SentinelAutoFixPanel, SentinelsPanel, SuggestedFix, VerdictHeader } from '../CodeReviewView'
import { ReleaseManifestBody, isAdmin, isMaintainerPlus } from '../ReleaseReviewView'
import { isSafeHref } from '../urlSafety'

const XSS_IMG = '<img src=x onerror=alert(1)>'
const XSS_SCRIPT = '<script>alert(document.cookie)</script>'
const JS_URL = 'javascript:alert(document.cookie)'

function withQueryClient(node: React.ReactNode) {
  const client = new QueryClient()
  return renderToStaticMarkup(<QueryClientProvider client={client}>{node}</QueryClientProvider>)
}

function baseVerdict(overrides: Partial<ReviewReadoutVerdict> = {}): ReviewReadoutVerdict {
  return {
    riskLevel: 'medium',
    premise: 'ok',
    blastRadius: [],
    filesChanged: 3,
    testsCoverage: 'adequate',
    docsDrift: 'none',
    proposedShippable: 'needs_human',
    shippable: 'needs_human',
    digest: {
      summary: 'A normal summary.',
      archDecisions: [],
      stackRisks: null,
      unverifiedLimits: null,
      descriptionAdequacy: 'ok',
      adequacyExplanation: 'Matches the diff.',
      proposedBody: null,
      contestedPoints: null,
    },
    reviewPath: null,
    counterReview: null,
    factCheck: 'done',
    factCheckKilled: 0,
    headSha: 'abc123',
    postedAt: '2026-08-20T10:00:00Z',
    sessionId: 's1',
    whyLine: null,
    blockers: null,
    ...overrides,
  }
}

function baseFinding(overrides: Partial<ReviewReadoutFinding> = {}): ReviewReadoutFinding {
  return {
    identityHash: 'h1',
    sentinelKind: null,
    severity: 'medium',
    filePath: 'internal/foo.go',
    line: 10,
    description: 'A normal finding.',
    suggestedFix: null,
    status: 'open',
    rebuttalText: null,
    startLine: 10,
    endLine: 10,
    source: null,
    additionCheck: null,
    standing: 'blocking',
    ...overrides,
  }
}

function baseManifestPR(overrides: Partial<ReleaseManifestPR> = {}): ReleaseManifestPR {
  return {
    number: 100,
    title: 'A normal PR title',
    hasApprovingReview: true,
    mergedViaAdminOverride: false,
    ciConclusion: 'success',
    wasReverted: false,
    revertReviewState: 'unknown',
    revertedAfterMergeSeconds: null,
    hadManualConflictResolution: false,
    highRiskFlagged: false,
    ...overrides,
  }
}

function baseManifestReadout(overrides: Partial<ReleaseManifestReadout> = {}): ReleaseManifestReadout {
  return {
    repoFullName: 'acme/widgets',
    prNumber: 200,
    baseRef: 'main',
    headRef: 'release/2026.08',
    computed: true,
    computedAt: '2026-08-20T10:00:00Z',
    constituentPrCount: 1,
    coveragePartial: false,
    aggregateReviewTriggered: false,
    aggregateReviewTriggerReasons: [],
    findings: [],
    mergedPrs: [baseManifestPR()],
    compositionFindings: [],
    compositionDecision: 'pending',
    ...overrides,
  }
}

describe('CodeReviewView rendering -- adversarial digest content stays text, never markup', () => {
  it('a digest summary containing <img onerror=...> renders as text', () => {
    const verdict = baseVerdict({ digest: { ...baseVerdict().digest, summary: `What this PR does: ${XSS_IMG}` } })
    const html = renderToStaticMarkup(<DigestSections verdict={verdict} />)
    expect(html).not.toContain('<img')
    expect(html).toContain('&lt;img')
  })

  it('a hostile architecture-decision string renders as text', () => {
    const verdict = baseVerdict({
      digest: { ...baseVerdict().digest, archDecisions: [{ decision: XSS_SCRIPT, rejectedAlternative: XSS_IMG, conventionConformance: 'n/a' }] },
    })
    const html = renderToStaticMarkup(<DigestSections verdict={verdict} />)
    expect(html).not.toContain('<script>')
    expect(html).not.toContain('<img')
    expect(html).toContain('&lt;script&gt;')
    expect(html).toContain('&lt;img')
  })

  it('a hostile stackRisks/unverifiedLimits/contestedPoints string renders as text', () => {
    const verdict = baseVerdict({
      digest: { ...baseVerdict().digest, stackRisks: XSS_IMG, unverifiedLimits: XSS_SCRIPT, contestedPoints: XSS_IMG },
    })
    const html = renderToStaticMarkup(<DigestSections verdict={verdict} />)
    expect(html).not.toContain('<img')
    expect(html).not.toContain('<script>')
  })

  it('a finding description containing a script tag renders as text', () => {
    const finding = baseFinding({ description: `Timing leak. ${XSS_SCRIPT}` })
    const html = withQueryClient(<FindingCard finding={finding} canAct={false} sessionId="s1" />)
    expect(html).not.toContain('<script>')
    expect(html).toContain('&lt;script&gt;')
  })

  it('a file path containing markup renders as text', () => {
    const finding = baseFinding({ filePath: `internal/${XSS_IMG}/verify.go` })
    const html = withQueryClient(<FindingCard finding={finding} canAct={false} sessionId="s1" />)
    expect(html).not.toContain('<img')
    expect(html).toContain('&lt;img')
  })

  it('a suggestedFix diff renders inside a <pre>, as text, never as markup', () => {
    const finding = baseFinding({ suggestedFix: `-old\n+new ${XSS_SCRIPT}` })
    const html = withQueryClient(<FindingCard finding={finding} canAct={false} sessionId="s1" />)
    expect(html).toContain('<pre')
    expect(html).not.toContain('<script>')
    expect(html).toContain('&lt;script&gt;')
  })

  it('a rebuttal text containing markup renders as text', () => {
    const finding = baseFinding({ status: 'rebutted', rebuttalText: XSS_IMG })
    const html = withQueryClient(<FindingCard finding={finding} canAct={false} sessionId="s1" />)
    expect(html).not.toContain('<img')
    expect(html).toContain('&lt;img')
  })

  it('a hostile finding severity/sentinelKind string never becomes an unescaped class or attribute value', () => {
    // severity/sentinelKind drive className concatenation directly
    // (`chip ${finding.severity === 'high' ? ...}`) -- this proves an
    // out-of-vocabulary value can't inject extra attributes/markup via
    // that path either, since React only ever writes className as a
    // plain, escaped attribute string.
    const finding = baseFinding({ severity: 'medium', description: 'ok', filePath: '"><svg onload=alert(1)>' })
    const html = withQueryClient(<FindingCard finding={finding} canAct={false} sessionId="s1" />)
    expect(html).not.toContain('<svg')
    expect(html).not.toMatch(/"\s*>\s*<svg/)
  })

  it('does not hang or break layout on a 200KB finding description', () => {
    const finding = baseFinding({ description: 'x'.repeat(200_000) })
    const start = Date.now()
    let html = ''
    expect(() => {
      html = withQueryClient(<FindingCard finding={finding} canAct={false} sessionId="s1" />)
    }).not.toThrow()
    expect(Date.now() - start).toBeLessThan(2000)
    // truncateForDisplay caps what actually reaches the DOM -- the full
    // 200,000 raw characters must never appear verbatim.
    expect(html.length).toBeLessThan(200_000)
    expect(html).toContain('more characters truncated')
  })

  it('a snippet with no line breaks does not break the appendix render', () => {
    const finding = baseFinding({ description: 'x'.repeat(5000), suggestedFix: 'y'.repeat(5000) })
    expect(() => withQueryClient(<FindingsAppendix findings={[finding]} canAct={false} sessionId="s1" />)).not.toThrow()
  })

  it('deeply nested contested points (a long, un-nested string standing in for pathological input) does not hang', () => {
    const verdict = baseVerdict({ digest: { ...baseVerdict().digest, contestedPoints: 'nested: '.repeat(20_000) } })
    const start = Date.now()
    expect(() => renderToStaticMarkup(<DigestSections verdict={verdict} />)).not.toThrow()
    expect(Date.now() - start).toBeLessThan(2000)
  })
})

describe('PrGitHubLink -- the ONE href this view builds from review-adjacent content', () => {
  it('a well-formed repoFullName/prNumber renders a real, safe anchor', () => {
    const html = renderToStaticMarkup(<PrGitHubLink repoFullName="acme/widgets" prNumber={42} />)
    expect(html).toContain('<a ')
    expect(html).toContain('href="https://github.com/acme/widgets/pull/42"')
  })

  it('a hostile repoFullName can never move the rendered href off github.com -- the fixed "https://github.com/" prefix, not isSafeHref, is what actually prevents scheme/host injection here', () => {
    // This link is built as a FIXED trusted prefix + untrusted suffix,
    // never as untrusted content standing in for the whole URL -- so no
    // value repoFullName could ever hold (a `javascript:` payload, an
    // "@evil.example" authority-confusion attempt, a bare scheme) can
    // change the URL's own origin. Verified for real, not assumed: every
    // case below still resolves to the github.com origin. isSafeHref is
    // still called (defense in depth / consistency with this codebase's
    // blanket "every review-derived URL goes through urlSafety.ts" rule)
    // but is NOT the primitive doing the real work for this specific
    // call site -- see PrGitHubLink's own doc comment.
    for (const hostile of [JS_URL, '@evil.example', 'evil.example#', XSS_IMG]) {
      const html = renderToStaticMarkup(<PrGitHubLink repoFullName={hostile} prNumber={1} />)
      expect(html).toContain('href="https://github.com/')
      expect(html).not.toMatch(/href="(?!https:\/\/github\.com\/)/)
    }
  })
})

describe('mutation guard: isSafeHref actually called on a genuinely free-form review URL', () => {
  // PrGitHubLink's own href is safe by construction regardless of
  // isSafeHref (proven above) -- SessionRail.tsx's ArtifactRow is this
  // codebase's own real example of a genuinely free-form, server-supplied
  // URL (Artifact.url) gated by isSafeHref, where the check is NOT dead
  // code: a `javascript:`-scheme artifact URL, if isSafeHref's own call
  // in ArtifactRow were ever removed, WOULD render as a live href. This
  // is that guard, re-proven here as this Step's own named mutation test
  // (bypassing it must fail this exact assertion).
  it('ArtifactRow never renders javascript:-scheme artifact URLs as a live href', async () => {
    const { ArtifactRow } = await import('../SessionRail')
    const html = renderToStaticMarkup(
      <ArtifactRow artifact={{ id: 'a1', type: 'pr', url: JS_URL, createdAt: '2026-08-20T10:00:00Z', status: 'ready', failureReason: null, filename: null, sizeBytes: null, contentType: null, metadata: {} }} />,
    )
    expect(html).not.toContain(`href="${JS_URL}"`)
    expect(html).toContain('link unavailable')
  })
})

describe('ReleaseReviewView rendering -- adversarial manifest content stays text, never markup', () => {
  it('a hostile constituent-PR title renders as text', () => {
    const readout = baseManifestReadout({ mergedPrs: [baseManifestPR({ title: `fix: bug ${XSS_IMG}` })] })
    const html = renderToStaticMarkup(<ReleaseManifestBody readout={readout} sessionId="s1" />)
    expect(html).not.toContain('<img')
    expect(html).toContain('&lt;img')
  })

  it('a hostile aggregate-review trigger reason renders as text', () => {
    const readout = baseManifestReadout({ aggregateReviewTriggered: true, aggregateReviewTriggerReasons: [XSS_SCRIPT] })
    const html = renderToStaticMarkup(<ReleaseManifestBody readout={readout} sessionId="s1" />)
    expect(html).not.toContain('<script>')
    expect(html).toContain('&lt;script&gt;')
  })

  it('a hostile composition finding detail renders as text', () => {
    const readout = baseManifestReadout({
      aggregateReviewTriggered: true,
      compositionReviewedAt: '2026-08-20T11:00:00Z',
      compositionFindings: [{ kind: 'conflict', detail: `two PRs collide ${XSS_SCRIPT}` }],
    })
    const html = renderToStaticMarkup(<ReleaseManifestBody readout={readout} sessionId="s1" />)
    expect(html).not.toContain('<script>')
    expect(html).toContain('&lt;script&gt;')
  })

  it('does not hang on a 200KB constituent-PR title', () => {
    const readout = baseManifestReadout({ mergedPrs: [baseManifestPR({ title: 'x'.repeat(200_000) })] })
    const start = Date.now()
    expect(() => renderToStaticMarkup(<ReleaseManifestBody readout={readout} sessionId="s1" />)).not.toThrow()
    expect(Date.now() - start).toBeLessThan(2000)
  })

  it('renders "not applicable" when the composition criteria were never met, never a fabricated result', () => {
    const readout = baseManifestReadout()
    const html = renderToStaticMarkup(<ReleaseManifestBody readout={readout} sessionId="s1" />)
    expect(html).not.toContain('Composition findings')
    expect(html).toContain('None of the composition criteria were met')
  })

  // Fixed for the right reason (coordinator-flagged regression): this
  // test used to pass `aggregateReviewTriggered: true` ALONE, with no
  // compositionHeadSha -- which is the EXACT wire shape a genuinely
  // DECLINED dispatch produces (dispatchCompositionReview's own template/
  // diff-fetch failure never gets this far, and never records
  // composition_head_sha), not the "genuinely dispatched, awaiting
  // completion" state its own name claims. It was passing for the wrong
  // reason: "Pending" text happened to render for BOTH states, back when
  // this file could not tell them apart at all. compositionHeadSha now
  // added so this test actually exercises the "pending" branch of
  // compositionPassState, not the "declined" one.
  it('renders "pending", never an empty findings list, while the composition pass has been genuinely dispatched and is awaiting completion', () => {
    const readout = baseManifestReadout({ aggregateReviewTriggered: true, compositionHeadSha: 'deadbeefcafe0102030405060708090a0b0c0d0e' })
    const html = renderToStaticMarkup(<ReleaseManifestBody readout={readout} sessionId="s1" />)
    expect(html).toContain('Pending')
    expect(html).toContain('check back shortly')
    expect(html).not.toContain('No composition findings')
    expect(html).not.toContain('will not be retried automatically')
  })

  // New coverage for the state the fixed test above no longer covers:
  // triggered, but compositionHeadSha is STILL null -- the pass was
  // never actually dispatched (a declined template/diff fetch, or a
  // failed turn insert) and never will be (no retry). This must render
  // as an honest terminal state, never the "Pending... check back
  // shortly" text that promises a completion this system will never
  // deliver.
  it('renders an honest "declined, will not retry" state when the pass was never actually dispatched (compositionHeadSha null)', () => {
    const readout = baseManifestReadout({ aggregateReviewTriggered: true })
    const html = renderToStaticMarkup(<ReleaseManifestBody readout={readout} sessionId="s1" />)
    expect(html).toContain('could not be dispatched')
    expect(html).toContain('will not be retried automatically')
    expect(html).not.toContain('has been dispatched but has not completed yet')
    expect(html).not.toContain('check back shortly')
    expect(html).not.toContain('No composition findings')
  })

  it('renders an honest "no findings" result once the pass has actually completed clean', () => {
    const readout = baseManifestReadout({ aggregateReviewTriggered: true, compositionReviewedAt: '2026-08-20T11:00:00Z' })
    const html = renderToStaticMarkup(<ReleaseManifestBody readout={readout} sessionId="s1" />)
    expect(html).toContain('No composition findings')
    expect(html).not.toContain('Pending')
  })

  it('renders real composition findings once the pass has completed with something to report', () => {
    const readout = baseManifestReadout({
      aggregateReviewTriggered: true,
      compositionReviewedAt: '2026-08-20T11:00:00Z',
      compositionFindings: [{ kind: 'duplication', detail: 'PR #1 and #2 both add the same migration' }],
    })
    const html = renderToStaticMarkup(<ReleaseManifestBody readout={readout} sessionId="s1" />)
    expect(html).toContain('duplication')
    expect(html).toContain('PR #1 and #2 both add the same migration')
  })

  // Test-integrity fix: the two tests below now DERIVE canBlock/
  // canAcknowledge from a REAL role string via the exported isMaintainerPlus/
  // isAdmin -- the SAME functions ReleaseReviewView itself calls on the
  // authenticated caller's own role -- rather than hand-passing booleans
  // directly. A prior version of this suite hand-passed
  // canBlock={true}/canAcknowledge={false} etc. straight into
  // ReleaseManifestBody, which proved the RENDER gate works but never
  // actually exercised isMaintainerPlus/isAdmin at all: an inverted
  // `role === 'viewer'` typo in either function would have passed every
  // test in this file unnoticed.
  it.each(['viewer', 'member'] as const)('never renders Block/Acknowledge actions for a %s (isMaintainerPlus/isAdmin both false for this role)', (role) => {
    const readout = baseManifestReadout({
      aggregateReviewTriggered: true,
      compositionReviewedAt: '2026-08-20T11:00:00Z',
      compositionFindings: [{ kind: 'other', detail: 'something worth a human look' }],
    })
    expect(isMaintainerPlus(role)).toBe(false)
    expect(isAdmin(role)).toBe(false)
    const html = renderToStaticMarkup(<ReleaseManifestBody readout={readout} sessionId="s1" canBlock={isMaintainerPlus(role)} canAcknowledge={isAdmin(role)} />)
    expect(html).not.toContain('Block release')
    expect(html).not.toContain('Acknowledge & ship')
  })

  it('renders only Block for a "maintainer" role, and both for an "admin" role -- derived from the real role string, mirroring server RBAC', () => {
    const readout = baseManifestReadout({
      aggregateReviewTriggered: true,
      compositionReviewedAt: '2026-08-20T11:00:00Z',
      compositionFindings: [{ kind: 'other', detail: 'something worth a human look' }],
    })

    expect(isMaintainerPlus('maintainer')).toBe(true)
    expect(isAdmin('maintainer')).toBe(false)
    const maintainerHtml = withQueryClient(<ReleaseManifestBody readout={readout} sessionId="s1" canBlock={isMaintainerPlus('maintainer')} canAcknowledge={isAdmin('maintainer')} />)
    expect(maintainerHtml).toContain('Block release')
    expect(maintainerHtml).not.toContain('Acknowledge &amp; ship')

    expect(isMaintainerPlus('admin')).toBe(true)
    expect(isAdmin('admin')).toBe(true)
    const adminHtml = withQueryClient(<ReleaseManifestBody readout={readout} sessionId="s1" canBlock={isMaintainerPlus('admin')} canAcknowledge={isAdmin('admin')} />)
    expect(adminHtml).toContain('Block release')
    expect(adminHtml).toContain('Acknowledge &amp; ship')
  })

  it('never renders Block/Acknowledge once a decision has already been made', () => {
    const readout = baseManifestReadout({
      aggregateReviewTriggered: true,
      compositionReviewedAt: '2026-08-20T11:00:00Z',
      compositionFindings: [{ kind: 'other', detail: 'something worth a human look' }],
      compositionDecision: 'blocked',
      compositionDecisionAt: '2026-08-20T12:00:00Z',
    })
    const html = withQueryClient(<ReleaseManifestBody readout={readout} sessionId="s1" canBlock={true} canAcknowledge={true} />)
    expect(html).not.toContain('<button')
    expect(html).toContain('Blocked')
  })

  // Blocking-finding fix: compositionDecision is a CLOSED, three-value
  // server enum ('pending' | 'blocked' | 'acknowledged') -- a prior
  // version of this component matched with `!== 'pending'` and then
  // picked 'blocked' vs. an "acknowledged & shipped" FALLBACK for
  // anything else, which is fail-OPEN in exactly the wrong direction: an
  // out-of-enum value (this exact regression happening again, a
  // transport bug, or -- before the readout-population fix this Step
  // also lands -- the server's own unpopulated zero value "") rendered a
  // green "acknowledged & shipped" chip. Reproduced here with the
  // byte-for-byte "" value the unfixed server used to actually send, to
  // prove the CLIENT half of the fix independently of the server half.
  it('an out-of-enum compositionDecision (e.g. "", the server\'s own former unpopulated zero value) never renders as acknowledged & shipped', () => {
    const readout = baseManifestReadout({
      aggregateReviewTriggered: true,
      compositionReviewedAt: '2026-08-20T11:00:00Z',
      compositionFindings: [],
      // @ts-expect-error -- deliberately out-of-enum, proving the runtime default branch (a real ApiError-shaped server response would fail contract validation before this component ever saw it; this test proves the component's own defense-in-depth independent of that).
      compositionDecision: '',
    })
    const html = renderToStaticMarkup(<ReleaseManifestBody readout={readout} sessionId="s1" />)
    expect(html).not.toContain('acknowledged &amp; shipped')
    expect(html).not.toContain('acknowledged & shipped')
  })

  // Test-integrity fix: compositionDecisionSummaryText (the SECOND half
  // of the closed-enum fix, alongside compositionDecisionChip immediately
  // above) was never actually exercised with its own fail-open path
  // reachable -- the out-of-enum test above never sets compositionDecisionAt,
  // and `compositionDecisionSummaryText(...) && readout.compositionDecisionAt`
  // short-circuits false regardless of what the function itself returns
  // whenever decisionAt is absent, which baseManifestReadout's own
  // defaults never set. This reproduces the SAME out-of-enum value WITH
  // decisionAt populated (the shape that actually reaches this branch),
  // proving the function's own default case, not just the chip's.
  it('an out-of-enum compositionDecision with compositionDecisionAt SET never renders a fabricated summary line', () => {
    const readout = baseManifestReadout({
      aggregateReviewTriggered: true,
      compositionReviewedAt: '2026-08-20T11:00:00Z',
      compositionFindings: [],
      // @ts-expect-error -- deliberately out-of-enum, see the test immediately above.
      compositionDecision: 'garbled',
      compositionDecisionAt: '2026-08-20T12:00:00Z',
    })
    const html = renderToStaticMarkup(<ReleaseManifestBody readout={readout} sessionId="s1" />)
    expect(html).not.toContain('Acknowledged &amp; shipped')
    expect(html).not.toContain('Acknowledged & shipped')
    expect(html).not.toContain('Blocked')
  })

  // Minor fix: coveragePartial describes §15.2's own CONSTITUENT-PR
  // LISTING completeness (ListMergedBetween's own truncated return) --
  // NEVER the composition diff itself (that is compositionDiffTruncated,
  // a separate field). A prior version of this caveat's own wording
  // conflated the two ("treat the composition result below as run over a
  // possibly-incomplete diff"), blaming the wrong artifact.
  it('the coveragePartial caveat names the constituent-PR listing, never the composition diff', () => {
    const readout = baseManifestReadout({ coveragePartial: true, aggregateReviewTriggered: true })
    const html = renderToStaticMarkup(<ReleaseManifestBody readout={readout} sessionId="s1" />)
    expect(html).toContain('constituent-PR listing')
    expect(html).not.toContain('possibly-incomplete diff')
  })

  it('renders no coveragePartial caveat at all when coveragePartial is false', () => {
    const readout = baseManifestReadout({ coveragePartial: false, aggregateReviewTriggered: true })
    const html = renderToStaticMarkup(<ReleaseManifestBody readout={readout} sessionId="s1" />)
    expect(html).not.toContain('constituent-PR listing')
  })

  // Minor fix: the head-sha anchor line (compositionHeadSha, §15.3's own
  // auditability fix) had no render test at all -- deletable with the
  // suite green.
  it('renders the reviewed-against head-sha anchor line once the pass has completed, including the truncated-diff caveat when set', () => {
    const readout = baseManifestReadout({
      aggregateReviewTriggered: true,
      compositionReviewedAt: '2026-08-20T11:00:00Z',
      compositionHeadSha: 'deadbeefcafe0102030405',
      compositionDiffTruncated: true,
    })
    const html = renderToStaticMarkup(<ReleaseManifestBody readout={readout} sessionId="s1" />)
    expect(html).toContain('Reviewed against')
    expect(html).toContain('deadbeefcafe')
    expect(html).toContain('truncated at its own fetch size cap')
  })

  it('omits the truncated-diff caveat on the anchor line when compositionDiffTruncated is false', () => {
    const readout = baseManifestReadout({
      aggregateReviewTriggered: true,
      compositionReviewedAt: '2026-08-20T11:00:00Z',
      compositionHeadSha: 'deadbeefcafe0102030405',
      compositionDiffTruncated: false,
    })
    const html = renderToStaticMarkup(<ReleaseManifestBody readout={readout} sessionId="s1" />)
    expect(html).toContain('Reviewed against')
    expect(html).not.toContain('truncated at its own fetch size cap')
  })

  // Minor fix: the Unblock button (the confirmed-major "unblock path"
  // fix's own UI half) had no render test at all -- deletable with the
  // suite green.
  it('renders the Unblock button only when compositionDecision is blocked AND canUnblock is true', () => {
    const blockedReadout = baseManifestReadout({
      aggregateReviewTriggered: true,
      compositionReviewedAt: '2026-08-20T11:00:00Z',
      compositionFindings: [{ kind: 'other', detail: 'something worth a human look' }],
      compositionDecision: 'blocked',
      compositionDecisionAt: '2026-08-20T12:00:00Z',
    })

    const withUnblock = withQueryClient(<ReleaseManifestBody readout={blockedReadout} sessionId="s1" canUnblock={true} />)
    expect(withUnblock).toContain('Unblock')

    const withoutUnblock = withQueryClient(<ReleaseManifestBody readout={blockedReadout} sessionId="s1" canUnblock={false} />)
    expect(withoutUnblock).not.toContain('Unblock')

    const pendingReadout = baseManifestReadout({
      aggregateReviewTriggered: true,
      compositionReviewedAt: '2026-08-20T11:00:00Z',
      compositionDecision: 'pending',
    })
    const pendingWithCanUnblock = withQueryClient(<ReleaseManifestBody readout={pendingReadout} sessionId="s1" canUnblock={true} />)
    expect(pendingWithCanUnblock).not.toContain('Unblock')
  })

  // Minor fix: an Unblock reopens compositionDecision back to 'pending'
  // (internal/domain/review.CompositionDecisionActionUnblock) but WITH
  // compositionDecisionAt populated (every transition sets it, including
  // this one) -- before this fix that combination rendered byte-for-byte
  // identically to a release nobody had ever decided on, leaving a prior
  // Block with no trace on this screen at all.
  it('a reopened (pending, but compositionDecisionAt set) release renders a distinct "Reopened" note, never identical to never-decided', () => {
    const neverDecided = baseManifestReadout({
      aggregateReviewTriggered: true,
      compositionReviewedAt: '2026-08-20T11:00:00Z',
      compositionDecision: 'pending',
      compositionDecisionAt: null,
    })
    const neverDecidedHtml = renderToStaticMarkup(<ReleaseManifestBody readout={neverDecided} sessionId="s1" />)
    expect(neverDecidedHtml).not.toContain('Reopened')

    const reopened = baseManifestReadout({
      aggregateReviewTriggered: true,
      compositionReviewedAt: '2026-08-20T11:00:00Z',
      compositionDecision: 'pending',
      compositionDecisionAt: '2026-08-20T12:00:00Z',
    })
    const reopenedHtml = renderToStaticMarkup(<ReleaseManifestBody readout={reopened} sessionId="s1" />)
    expect(reopenedHtml).toContain('Reopened')
    expect(reopenedHtml).not.toEqual(neverDecidedHtml)
  })
})

describe('mutation guard: urlSafety must actually reject a javascript: URL', () => {
  it('isSafeHref(javascript:...) is false -- if this ever flips true, PrGitHubLink\'s own guard silently stops working', () => {
    expect(isSafeHref(JS_URL)).toBe(false)
  })
})

// §12.2 item 2's own four gap fields -- ReviewSessionPanel/SentinelAutoFixPanel/
// HandoffReadinessCard/SentinelsPanel's own visualQa row. sentinelFix.status
// (sentinel_fixes.status, an unconstrained TEXT column, dtos.schema.json's own
// comment on it) and visualQa (a human-applied GitHub label suffix) are the
// two genuinely free-form, externally-authored strings among these four
// fields -- mentionCount/claimedAt/contractDriftFlagged/todoCount/flaggedAt
// are all server-computed, never attacker text, so there is nothing to prove
// adversarially for ReviewSessionPanel/HandoffReadinessCard beyond an honest
// render of both states.
describe('ReviewSessionPanel -- coalesced-mention/session-reuse info (§12.2 item 2)', () => {
  it('a single, un-reused claim renders "single @mention" / "new"', () => {
    const html = renderToStaticMarkup(<ReviewSessionPanel sessionReuse={{ mentionCount: 1, claimedAt: '2026-08-20T10:00:00Z' }} />)
    expect(html).toContain('single @mention')
    expect(html).toContain('new')
    expect(html).not.toContain('coalesced')
  })

  it('a reused claim renders the real coalesced count, never a fabricated one', () => {
    const html = renderToStaticMarkup(<ReviewSessionPanel sessionReuse={{ mentionCount: 4, claimedAt: '2026-08-20T10:00:00Z' }} />)
    expect(html).toContain('@mention ×4 → coalesced')
    expect(html).toContain('reused (same PR)')
  })
})

describe('SentinelAutoFixPanel -- sentinel auto-fix PR link with merge-gated state (§12.2 item 2, §17)', () => {
  it('renders nothing at all when no sentinel-fix was ever triggered, an honest absence rather than an empty panel', () => {
    const html = renderToStaticMarkup(<SentinelAutoFixPanel sentinelFix={null} repoFullName="acme/widgets" />)
    expect(html).toBe('')
  })

  it('a known in-flight status renders its label and no fix-PR link yet (fixPrNumber still null)', () => {
    const html = renderToStaticMarkup(<SentinelAutoFixPanel sentinelFix={{ status: 'spawned', fixPrNumber: null, stackRegistered: true }} repoFullName="acme/widgets" />)
    expect(html).toContain('fix session started')
    expect(html).not.toContain('View fix PR on GitHub')
  })

  it('once a fix PR has actually opened, renders the distinctly-labeled link to it', () => {
    const html = renderToStaticMarkup(<SentinelAutoFixPanel sentinelFix={{ status: 'fix_open', fixPrNumber: 77, stackRegistered: true }} repoFullName="acme/widgets" />)
    expect(html).toContain('View fix PR on GitHub')
    expect(html).toContain('href="https://github.com/acme/widgets/pull/77"')
  })

  it('an out-of-vocabulary status string (sentinel_fixes.status is an unconstrained TEXT column) renders as text, never markup', () => {
    const hostile = `weird-status ${XSS_IMG}`
    const html = renderToStaticMarkup(<SentinelAutoFixPanel sentinelFix={{ status: hostile, fixPrNumber: null, stackRegistered: false }} repoFullName="acme/widgets" />)
    expect(html).not.toContain('<img')
    expect(html).toContain('&lt;img')
  })
})

describe('HandoffReadinessCard -- handoff-readiness display (§12.2 item 2, §14.4)', () => {
  it('renders nothing at all when this PR was never a scoped-Environment prototype', () => {
    const html = renderToStaticMarkup(<HandoffReadinessCard handoffReadiness={null} />)
    expect(html).toBe('')
  })

  it('a clean run (no drift, no TODOs) renders both as honestly clean', () => {
    const html = renderToStaticMarkup(<HandoffReadinessCard handoffReadiness={{ contractDriftFlagged: false, todoCount: 0, flaggedAt: '2026-08-20T10:00:00Z' }} />)
    expect(html).toContain('none')
    expect(html).not.toContain('drifted')
  })

  it('a flagged run renders the real drift/TODO facts, never suppressed', () => {
    const html = renderToStaticMarkup(<HandoffReadinessCard handoffReadiness={{ contractDriftFlagged: true, todoCount: 3, flaggedAt: '2026-08-20T10:00:00Z' }} />)
    expect(html).toContain('drifted')
    expect(html).toContain('3 found')
  })
})

describe('SentinelsPanel -- visual-QA sentinel status (§12.2 item 2)', () => {
  it('renders "not set" when no visual-qa label exists (or the live fetch degraded) -- never a fabricated pass/fail', () => {
    const html = withQueryClient(<SentinelsPanel verdict={null} visualQa={null} />)
    expect(html).toContain('not set')
  })

  it('a real pass/fail/skip label renders as its own chip', () => {
    const html = withQueryClient(<SentinelsPanel verdict={null} visualQa="pass" />)
    expect(html).toContain('pass')
  })

  it('a hostile visual-qa label suffix (human-applied GitHub label text, never Narvi-validated) renders as text, never markup', () => {
    const html = withQueryClient(<SentinelsPanel verdict={null} visualQa={XSS_SCRIPT} />)
    expect(html).not.toContain('<script>')
    expect(html).toContain('&lt;script&gt;')
  })
})

// §26.6's amendment: a finding the counter-reviewer adds is fact-checked,
// or published marked unverified and counted apart. The readout carries
// the server's resolution (source/additionCheck); these prove the view
// marks it and never counts an unverified addition with the findings.
describe('CodeReviewView -- counter-review additions (§26.6)', () => {
  it('an unverified addition is marked, with the server reason', () => {
    const html = withQueryClient(<FindingCard finding={baseFinding({ source: 'counter_review', additionCheck: 'not_found' })} canAct={false} sessionId="s1" />)
    expect(html).toContain('unverified addition')
    expect(html).toContain('Added by the counter-review and not fact-checked')
    expect(html).toContain('none that started after the counter-review and completed was found')
  })

  it('an addition whose check could not be confirmed says so, never what the trace shows', () => {
    const html = withQueryClient(<FindingCard finding={baseFinding({ source: 'counter_review', additionCheck: 'unconfirmed' })} canAct={false} sessionId="s1" />)
    expect(html).toContain('could not be confirmed')
    expect(html).not.toContain('was found in')
  })

  it('an addition with no resolution, or one this client does not know, is unverified -- never upgraded to checked', () => {
    for (const additionCheck of [null, 'CHECKED', 'later-value']) {
      const html = withQueryClient(<FindingCard finding={baseFinding({ source: 'counter_review', additionCheck })} canAct={false} sessionId="s1" />)
      expect(html).toContain('unverified addition')
    }
  })

  it('a checked addition is labeled as the counter-review\'s and not marked unverified', () => {
    const html = withQueryClient(<FindingCard finding={baseFinding({ source: 'counter_review', additionCheck: 'checked' })} canAct={false} sessionId="s1" />)
    expect(html).toContain('counter-review addition, checked')
    expect(html).not.toContain('unverified')
  })

  it('a primary finding, or one with no source recorded, carries no addition marker', () => {
    for (const source of ['primary', null]) {
      const html = withQueryClient(<FindingCard finding={baseFinding({ source })} canAct={false} sessionId="s1" />)
      expect(html).not.toContain('addition')
      expect(html).not.toContain('unverified')
    }
  })

  it('the appendix counts unverified additions apart from the total and the blocking count', () => {
    const findings = [
      baseFinding({ identityHash: 'p1', source: 'primary' }),
      baseFinding({ identityHash: 'p2', source: null, status: 'rebutted', standing: 'resolved' }),
      baseFinding({ identityHash: 'c1', source: 'counter_review', additionCheck: 'checked' }),
      baseFinding({ identityHash: 'u1', source: 'counter_review', additionCheck: 'not_run' }),
      baseFinding({ identityHash: 'u2', source: 'counter_review', additionCheck: 'unconfirmed' }),
    ]
    const html = withQueryClient(<FindingsAppendix findings={findings} canAct={false} sessionId="s1" />)
    expect(html).toContain('Findings (3 total, 2 blocking) · 2 unverified, counted apart')
  })

  it('the appendix shows no unverified count when there is none', () => {
    const html = withQueryClient(<FindingsAppendix findings={[baseFinding({ source: 'primary' })]} canAct={false} sessionId="s1" />)
    expect(html).toContain('Findings (1 total, 1 blocking)')
    expect(html).not.toContain('unverified')
  })

  it('the Sentinels panel reports the second fact-check run apart from the first', () => {
    const html = renderToStaticMarkup(
      <SentinelsPanel verdict={baseVerdict({ factCheck: 'done', factCheckKilled: 2, additionsFactCheck: 'done', additionsFactCheckKilled: 1, additionsCheck: 'not_found' })} visualQa={null} />,
    )
    expect(html).toContain('fact check (additions)')
    expect(html).toContain('done (1 killed) · additions unverified')
  })

  it('the Sentinels panel shows a dash when there was no second run to resolve', () => {
    const html = renderToStaticMarkup(<SentinelsPanel verdict={baseVerdict()} visualQa={null} />)
    expect(html).toContain('<dt>fact check (additions)</dt><dd>—</dd>')
  })

  it('the Sentinels panel never calls additions unverified when the second run removed every one', () => {
    const html = renderToStaticMarkup(
      <SentinelsPanel verdict={baseVerdict({ factCheck: 'done', factCheckKilled: 0, additionsFactCheck: 'done', additionsFactCheckKilled: 2, additionsCheck: null })} visualQa={null} />,
    )
    expect(html).toContain('<dt>fact check (additions)</dt><dd>done (2 killed) · no addition published</dd>')
    expect(html).not.toContain('additions unverified')
  })

  it('the Sentinels panel never says no addition was published while a finding has no recorded source', () => {
    const html = renderToStaticMarkup(
      <SentinelsPanel verdict={baseVerdict({ additionsFactCheck: 'done', additionsFactCheckKilled: 0, additionsCheck: null })} visualQa={null} hasUnsourcedFinding />,
    )
    expect(html).toContain('<dt>fact check (additions)</dt><dd>done (0 killed) · not resolved -- a finding has no recorded source</dd>')
    expect(html).not.toContain('no addition published')
  })

  // The expanded appendix: unverified additions are listed apart, under
  // their own heading after the other findings, and never repeated among
  // them.
  it('the expanded appendix lists unverified additions apart, after the other findings, once each', () => {
    const findings = [
      baseFinding({ identityHash: 'u1', description: 'Unverified one.', source: 'counter_review', additionCheck: 'not_run' }),
      baseFinding({ identityHash: 'p1', description: 'Primary one.', source: 'primary' }),
      baseFinding({ identityHash: 'n1', description: 'No source one.', source: null }),
      baseFinding({ identityHash: 'c1', description: 'Checked addition.', source: 'counter_review', additionCheck: 'checked' }),
      baseFinding({ identityHash: 'u2', description: 'Unverified two.', source: 'counter_review', additionCheck: 'unconfirmed' }),
    ]
    const html = withQueryClient(<FindingsAppendix findings={findings} canAct={false} sessionId="s1" defaultOpen />)
    const heading = '<h3>Unverified -- added by the counter-review and not fact-checked (2)</h3>'
    expect(html.split(heading).length - 1).toBe(1)
    const [listedPart, unverifiedPart] = html.split(heading)
    for (const listed of ['Primary one.', 'No source one.', 'Checked addition.']) {
      expect(listedPart).toContain(listed)
      expect(unverifiedPart).not.toContain(listed)
    }
    // A card can render its description more than once (its text and a
    // title); each unverified addition must appear exactly as often as one
    // card of its own renders it -- listed once, never repeated.
    for (const finding of findings.filter((f) => f.source === 'counter_review' && f.additionCheck !== 'checked')) {
      const perCard = withQueryClient(<FindingCard finding={finding} canAct={false} sessionId="s1" />).split(finding.description).length - 1
      expect(perCard).toBeGreaterThan(0)
      expect(listedPart).not.toContain(finding.description)
      expect(unverifiedPart.split(finding.description).length - 1).toBe(perCard)
    }
  })

  it('the expanded appendix has no unverified section when there is no unverified addition', () => {
    const html = withQueryClient(<FindingsAppendix findings={[baseFinding({ source: 'primary', description: 'Primary one.' })]} canAct={false} sessionId="s1" defaultOpen />)
    expect(html).toContain('Primary one.')
    expect(html).not.toContain('<h3>Unverified')
  })
})

// §26.1 item 1: the readout header's verdict line. The why-line is
// reviewer text, shown as plain text through the display bound; the
// blockers are the server's, after a lead-in saying so; an auto verdict
// shows none; a verdict with neither recorded says so.
describe('VerdictHeader -- the why-line beside the risk, the blockers under the class', () => {
  const coverageGap = { input: 'tests_coverage', value: 'insufficient', level: 'needs_human' } as const
  const html = (overrides: Partial<ReviewReadoutVerdict>) => renderToStaticMarkup(<VerdictHeader verdict={baseVerdict(overrides)} />)
  const leadIn = BLOCKERS_LEAD_IN

  it('a verdict held above auto by a coverage gap shows its why-line and the coverage gap, after the lead-in', () => {
    const out = html({ shippable: 'needs_human', riskLevel: 'low', whyLine: 'Coverage is thin: the retry path has no test.', blockers: [coverageGap] })
    expect(out).toContain('Coverage is thin: the retry path has no test.')
    expect(out).toContain(leadIn)
    expect(out).toContain('decided by the server, not asserted by the reviewer')
    expect(out).toContain('test coverage <code>insufficient</code>')
    expect(out).toContain('needs human review')
    expect(out.indexOf(leadIn)).toBeLessThan(out.indexOf('test coverage'))
    expect(out).not.toContain(NOT_RECORDED)
  })

  it('lists every blocker in the order the server gives, with the uncorroborated counter-review explained', () => {
    const out = html({
      shippable: 'needs_human',
      whyLine: 'Two reasons.',
      blockers: [
        { input: 'counter_review', value: 'uncorroborated', level: 'needs_human' },
        { input: 'open_findings', value: '1 high', level: 'needs_human' },
        // An open enum: a value a later server adds, which this build's type does not list.
        { input: 'a_later_input' as ShippableBlocker['input'], value: '', level: 'block' },
      ],
    })
    expect(out).toContain('counter-review <code>uncorroborated</code> (reported done, but the server could not confirm it')
    expect(out.indexOf('counter-review')).toBeLessThan(out.indexOf('open findings <code>1 high</code>'))
    expect(out).toContain('a_later_input <code>unset</code>')
    expect(out).toContain('blocked')
    expect((out.match(/<li>/g) ?? []).length).toBe(3)
  })

  it('an auto verdict shows its why-line and no blocker', () => {
    const out = html({ shippable: 'auto', riskLevel: 'low', whyLine: 'A patch-level bump.', blockers: [] })
    expect(out).toContain('A patch-level bump.')
    expect(out).toContain('ready to merge')
    expect(out).not.toContain(leadIn)
    expect(out).not.toContain('<li>')
    expect(out).not.toContain(NOT_RECORDED)
  })

  it('an auto verdict never shows a blocker, whatever the wire holds: the class is authoritative', () => {
    const out = html({ shippable: 'auto', whyLine: 'Fine.', blockers: [coverageGap] })
    expect(out).not.toContain(leadIn)
    expect(out).not.toContain('test coverage')
  })

  it('a verdict stored before the columns shows neither and says it was not recorded', () => {
    for (const unset of [null, undefined]) {
      const out = html({ shippable: 'needs_human', riskLevel: 'medium', whyLine: unset, blockers: unset })
      expect(out).toContain(NOT_RECORDED)
      expect(out).not.toContain(leadIn)
      expect(out).not.toContain('vh-why-line')
      expect(out).toContain('needs human review')
      expect(out).toContain('medium risk')
    }
  })

  it('the why-line is plain text, never markdown or markup', () => {
    const out = html({ whyLine: `**Bold** and _italic_ and [a link](https://example.com) ${XSS_IMG}`, blockers: [coverageGap] })
    expect(out).toContain('**Bold** and _italic_ and [a link](https://example.com)')
    expect(out).not.toContain('<strong>')
    expect(out).not.toContain('<em>')
    expect(out).not.toContain('<a ')
    expect(out).not.toContain('<img')
    expect(out).toContain('&lt;img src=x onerror=alert(1)&gt;')
  })

  it('the why-line goes through the display bound', () => {
    const out = html({ whyLine: 'x'.repeat(10_000), blockers: [] })
    expect(out).toContain('more characters truncated')
    expect(out).not.toContain('x'.repeat(4_001))
  })

  it('a hostile blocker value renders as text', () => {
    const out = html({ shippable: 'needs_human', whyLine: 'w', blockers: [{ input: 'tests_coverage', value: XSS_SCRIPT, level: 'needs_human' }] })
    expect(out).not.toContain('<script>')
    expect(out).toContain('&lt;script&gt;')
  })
})

// Mockups decision 65: a diff line is marked in its gutter, a 3px bar and
// its sign in ok or crit with the code in ink, never a tinted line.
describe('SuggestedFix -- a diff is marked in its gutter', () => {
  it('marks each added and removed line with its sign, and leaves a context line unmarked', () => {
    const html = renderToStaticMarkup(<SuggestedFix text={'-old\n+new\n same'} />)
    expect(html).toBe('<pre class="snippet diff"><span class="dl del"><b>-</b>old</span><span class="dl add"><b>+</b>new</span><span class="dl"> same</span></pre>')
  })

  it('leaves a file header unmarked, and a removed line that starts with dashes marked', () => {
    const html = renderToStaticMarkup(<SuggestedFix text={'--- a/x.sql\n+++ b/x.sql\n--- old comment\n+-- new comment\n'} />)
    expect(html).toContain('<span class="dl">--- a/x.sql</span><span class="dl">+++ b/x.sql</span>')
    expect(html).toContain('<span class="dl del"><b>-</b>-- old comment</span><span class="dl add"><b>+</b>-- new comment</span>')
    expect(html.match(/class="dl/g)).toHaveLength(4)
  })

  it('renders a fix that is not a diff as a plain snippet, as text', () => {
    expect(renderToStaticMarkup(<SuggestedFix text={'const MAX = 5 <b>'} />)).toBe('<pre class="snippet">const MAX = 5 &lt;b&gt;</pre>')
  })
})

// Mockups decision 65: one filled button per area -- in a list the rows take
// secondary buttons, and only the list's first item carries its action filled.
describe('FindingsAppendix -- only the first open finding carries Apply filled', () => {
  it('fills the first open finding\'s Apply, and no other', () => {
    const findings = [
      baseFinding({ identityHash: 'h0', status: 'rebutted', rebuttalText: 'Not real.' }),
      baseFinding({ identityHash: 'h1', description: 'First open.', suggestedFix: '+fix' }),
      baseFinding({ identityHash: 'h2', description: 'Second open.', suggestedFix: '+fix' }),
    ]
    const html = withQueryClient(<FindingsAppendix findings={findings} canAct={true} sessionId="s1" defaultOpen />)
    expect(html.match(/>Apply suggestion</g)).toHaveLength(2)
    expect(html.match(/class="btn primary"[^>]*>Apply suggestion</g)).toHaveLength(1)
    expect(html.indexOf('class="btn primary"')).toBeGreaterThan(html.indexOf('First open.'))
    expect(html.indexOf('class="btn primary"')).toBeLessThan(html.indexOf('Second open.'))
  })
})

// §26.1 (mockups decision 72): what a finding holds comes from the server's
// standing, never from its status: the appendix counts the author's
// findings by it, and each card says whom a non-blocking finding is for.
describe("a finding's standing -- whether it holds the pull request, and for whom", () => {
  const couldNotRead = { kind: 'dependency_source' as const, reference: '@acme/signing 3.2.0, src/hmac.ts' }

  it('the appendix counts "N blocking" by standing, and those a person decides apart', () => {
    const findings = [
      baseFinding({ identityHash: 'b1', standing: 'blocking' }),
      baseFinding({ identityHash: 'o1', severity: 'low', standing: 'optional' }),
      baseFinding({ identityHash: 's1', severity: 'low', sentinelKind: 'coverage', standing: 'suggestion' }),
      baseFinding({ identityHash: 'c1', severity: 'high', standing: 'could_not_read', couldNotRead }),
      baseFinding({ identityHash: 'r1', status: 'rebutted', standing: 'resolved' }),
    ]
    const html = withQueryClient(<FindingsAppendix findings={findings} canAct={false} sessionId="s1" />)
    expect(html).toContain('Findings (5 total, 1 blocking, 1 for a person)')
  })

  it('with a server that sends no standing, the appendix counts the open findings, and no card carries a standing chip', () => {
    const older = [baseFinding({ identityHash: 'a' }), baseFinding({ identityHash: 'b', status: 'rebutted' })].map(({ standing: _standing, ...f }) => f as ReviewReadoutFinding)
    const html = withQueryClient(<FindingsAppendix findings={older} canAct={false} sessionId="s1" defaultOpen />)
    expect(html).toContain('Findings (2 total, 1 blocking)')
    for (const text of ['optional', 'test suggestion', 'a person decides']) expect(html).not.toContain(text)
  })

  const chipRows: [string, Partial<ReviewReadoutFinding>, string | null][] = [
    ['optional', { severity: 'low', standing: 'optional' }, 'optional'],
    ['a test suggestion', { severity: 'low', sentinelKind: 'coverage', standing: 'suggestion' }, 'test suggestion'],
    ['a person decides', { severity: 'high', standing: 'could_not_read', couldNotRead }, 'a person decides'],
    ['an unknown standing, as it arrives', { standing: 'held_for_a_later_reason' as ReviewReadoutFinding['standing'] }, 'held_for_a_later_reason'],
    ['blocking keeps its look', { standing: 'blocking' }, null],
    ['a rebutted finding, dismissed: it holds auto-merge', { status: 'rebutted', standing: 'dismissed' }, 'dismissed: holds auto-merge'],
    ['resolved says it by its status', { status: 'rebutted', standing: 'resolved' }, null],
  ]
  it.each(chipRows)('FindingCard: %s', (_name, overrides, chip) => {
    const html = withQueryClient(<FindingCard finding={baseFinding(overrides)} canAct={false} sessionId="s1" />)
    const chips = [...html.matchAll(/<span class="chip [a-z]+"[^>]*><span class="dot"><\/span>([^<]*)<\/span>/g)].map((m) => m[1])
    const standingChips = chips.slice(2)
    expect(standingChips).toEqual(chip === null ? [] : [chip])
  })

  it('a could-not-read finding names what the reviewer could not read, and its kind, as text', () => {
    const html = withQueryClient(<FindingCard finding={baseFinding({ standing: 'could_not_read', couldNotRead: { kind: 'runtime_setting', reference: `WEBHOOK_SECRET ${XSS_IMG}` } })} canAct={false} sessionId="s1" />)
    expect(html).toContain('Rests on <code>WEBHOOK_SECRET &lt;img src=x onerror=alert(1)&gt;</code> (a runtime setting), which the reviewer could not read: a person decides, not the author.')
    expect(html).not.toContain(XSS_IMG)
  })

  it('a kind this build does not know is shown as it arrives', () => {
    const html = withQueryClient(<FindingCard finding={baseFinding({ standing: 'could_not_read', couldNotRead: { kind: 'generated_code' as 'other_repository', reference: 'gen/api.pb.go' } })} canAct={false} sessionId="s1" />)
    expect(html).toContain('(generated_code)')
  })
})
