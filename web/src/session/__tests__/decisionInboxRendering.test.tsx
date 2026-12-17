// decisionInboxRendering.test.tsx -- DecisionInboxView.tsx's own defining
// risk, proven at the RENDER boundary: item.title (a PR/plan/session/
// automation title), repoFullName, provenanceRepoFullName/
// provenancePattern (a CODEOWNERS pattern), failureReason, artifactSummary,
// and lastError are ALL third-party or model-influenced free text --
// authored by a GitHub PR's own author, a repo's own CODEOWNERS file, or
// upstream error text this codebase does not control. Mirrors
// reviewRendering.test.tsx/membersRendering.test.tsx's own established
// pattern exactly: renderToStaticMarkup, no jsdom needed, proving React's
// default escaping is actually in effect.
import { isValidElement, useState, type ReactElement, type ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'

import type { AutonomyFreeze, DecisionInboxHeldWorkflowAdvance, DecisionInboxItem } from '@narvi/contracts/rest-dtos'

import { AutonomyFreezeBanner, DecisionInboxRow, HeldWorkflowAdvancesSection, RequiredChecksNotReadNotice, ScmStatusBanner } from '../DecisionInboxView'
import { cutReason } from '../tokenCut'
import { isSafeHref } from '../urlSafety'

// withoutTags is rendered markup's text: a timestamp's date and time are each a span (Timestamp.tsx).
const withoutTags = (html: string) => html.replace(/<[^>]*>/g, '')

// A plan row links to its plan ("Open"), a TanStack Router <Link>, and a
// static render has no router: Link renders as a bare anchor with no href
// (workflowRunsViewWiring.test.tsx's own stand-in), so the plan row can be
// rendered. No test below reads an href a Link would have built.
vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  const { createElement } = await import('react')
  return { ...actual, Link: ({ children }: { children?: ReactNode }) => createElement('a', null, children) }
})

const XSS_IMG = '<img src=x onerror=alert(1)>'
const XSS_SCRIPT = '<script>alert(document.cookie)</script>'
const JS_URL = 'javascript:alert(document.cookie)'

function withQueryClient(node: React.ReactNode) {
  const client = new QueryClient()
  return renderToStaticMarkup(<QueryClientProvider client={client}>{node}</QueryClientProvider>)
}

function baseItem(overrides: Partial<DecisionInboxItem> = {}): DecisionInboxItem {
  return {
    kind: 'ready_to_merge',
    heldByFreeze: false,
    heldModelId: null,
    heldReason: null,
    title: 'A normal title',
    enteredQueueAt: '2026-08-20T00:00:00Z',
    ageSeconds: 3600,
    stale: false,
    repoFullName: null,
    prNumber: null,
    htmlUrl: null,
    headSha: null,
    provenanceKind: null,
    provenanceRepoFullName: null,
    provenancePattern: null,
    riskLabel: null,
    ciGreen: null,
    findings: null,
    isHandoff: null,
    hasApprovingReview: null,
    hasChangesRequested: null,
    verdictId: null,
    acceptanceId: null,
    acceptanceJustification: null,
    acceptanceMergeable: null,
    acceptanceMergeBlockedReason: null,
    acceptedAt: null,
    acceptedBy: null,
    isRelease: null,
    manifestFindingsCount: null,
    manifestCoveragePartial: null,
    aggregateReviewTriggered: null,
    planId: null,
    planCutKept: null,
    planCutTotal: null,
    sessionId: null,
    failureReason: null,
    automationId: null,
    artifactSummary: null,
    outboxId: null,
    outboxKind: null,
    lastError: null,
    ...overrides,
  }
}

function prItem(overrides: Partial<DecisionInboxItem> = {}): DecisionInboxItem {
  return baseItem({
    repoFullName: 'acme/widgets',
    prNumber: 100,
    htmlUrl: 'https://github.com/acme/widgets/pull/100',
    isHandoff: false,
    ciGreen: true,
    hasChangesRequested: false,
    hasApprovingReview: true,
    findings: 0,
    ...overrides,
  })
}

describe('DecisionInboxRow -- adversarial PR title stays text, never markup', () => {
  it('a hostile title renders as text, in every row shape that can be rendered outside a real router', () => {
    // The plan shape (kind=awaiting_approval, planId set) is deliberately
    // excluded from this sweep -- ApprovePlanButton always renders a
    // TanStack Router <Link>, which requires a real RouterProvider/router
    // context (this codebase has no precedent for unit-rendering a
    // <Link>-bearing component outside the real app -- see
    // automationRendering.test.tsx's own identical note on RunRow's
    // "session ->" link). The plan shape's own title goes through the
    // exact SAME shared <T text={item.title} /> call at the top of
    // DecisionInboxRow every shape below already proves safe -- there is
    // no shape-specific title-rendering logic left unproven by excluding
    // it here.
    const shapes: DecisionInboxItem[] = [
      prItem({ kind: 'ready_to_merge', title: `fix: bug ${XSS_IMG}` }),
      prItem({ kind: 'needs_review', title: `fix: bug ${XSS_SCRIPT}` }),
      baseItem({ kind: 'needs_attention', sessionId: 's1', title: `session: ${XSS_SCRIPT}` }),
      baseItem({ kind: 'needs_attention', automationId: 'a1', title: `automation: ${XSS_IMG}` }),
    ]
    for (const item of shapes) {
      const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
      expect(html).not.toContain('<img')
      expect(html).not.toContain('<script>')
    }
  })
})

describe('DecisionInboxRow -- adversarial provenance/repo content stays text', () => {
  it('a hostile provenanceRepoFullName (requested_reviewer) renders as text', () => {
    const item = prItem({ kind: 'needs_review', provenanceKind: 'requested_reviewer', provenanceRepoFullName: `evil/${XSS_IMG}` })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain('<img')
    expect(html).toContain('&lt;img')
  })

  it('a hostile CODEOWNERS provenancePattern (codeowners) renders as text', () => {
    const item = prItem({ kind: 'ready_to_merge', provenanceKind: 'codeowners', provenancePattern: `internal/**/${XSS_SCRIPT}` })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain('<script>')
    expect(html).toContain('&lt;script&gt;')
  })
})

describe('DecisionInboxRow -- adversarial failureReason/artifactSummary/lastError stay text', () => {
  it('a hostile failureReason renders as text on a needs_attention session row', () => {
    const item = baseItem({ kind: 'needs_attention', sessionId: 's1', failureReason: `timeout ${XSS_SCRIPT}` })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain('<script>')
    expect(html).toContain('&lt;script&gt;')
  })

  it('a hostile artifactSummary renders as text on a needs_attention automation row', () => {
    const item = baseItem({ kind: 'needs_attention', automationId: 'a1', artifactSummary: `paused: ${XSS_IMG}` })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain('<img')
    expect(html).toContain('&lt;img')
  })

  it('a hostile lastError renders as text on a needs_attention outbox row', () => {
    const item = baseItem({ kind: 'needs_attention', outboxId: 'o1', outboxKind: 'slack_delivery', lastError: `500: ${XSS_SCRIPT}` })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain('<script>')
    expect(html).toContain('&lt;script&gt;')
  })

  it('does not hang or break layout on a 200KB title', () => {
    const item = prItem({ kind: 'needs_review', title: 'x'.repeat(200_000) })
    const start = Date.now()
    let html = ''
    expect(() => {
      html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    }).not.toThrow()
    expect(Date.now() - start).toBeLessThan(2000)
    expect(html.length).toBeLessThan(200_000)
    expect(html).toContain('more characters truncated')
  })
})

describe('DecisionInboxRow -- htmlUrl is the ONLY field that becomes an href, and only when isSafeHref accepts it', () => {
  it('a well-formed GitHub htmlUrl on a needs_review row renders a real, safe anchor', () => {
    const item = prItem({ kind: 'needs_review', htmlUrl: 'https://github.com/acme/widgets/pull/100' })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('href="https://github.com/acme/widgets/pull/100"')
  })

  it('a javascript:-scheme htmlUrl never renders as a live href -- "link unavailable" instead', () => {
    const item = prItem({ kind: 'needs_review', htmlUrl: JS_URL })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain(`href="${JS_URL}"`)
    expect(html).toContain('link unavailable')
  })

  it('a handoff PR row (awaiting_approval) uses the same htmlUrl guard', () => {
    const item = prItem({ kind: 'awaiting_approval', isHandoff: true, htmlUrl: JS_URL })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain(`href="${JS_URL}"`)
    expect(html).toContain('link unavailable')
  })

  it('a null htmlUrl renders "link unavailable", never a broken empty href', () => {
    const item = prItem({ kind: 'needs_review', htmlUrl: null })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain('href=""')
    expect(html).toContain('link unavailable')
  })
})

// OpenReviewLink/OpenReleaseReviewLink both render a TanStack Router
// <Link>, which -- like ApprovePlanButton's own identical <Link> above --
// needs a real RouterProvider/router context this file's own
// renderToStaticMarkup harness does not provide (this file's own top
// comment on the adversarial-title sweep explains why the plan shape is
// excluded for the identical reason). Every case below therefore holds
// sessionId at its default null, which is exactly the branch that must
// NEVER attempt to render either Link: a null sessionId means the server
// found no review session for this PR, and DecisionInboxRow falls back to
// OpenOnGitHubLink instead -- proving that fallback fires (and no Link
// is attempted) is exactly what CAN be proven at this render layer
// without a router; that a REAL sessionId instead renders a working
// review link is covered by decisionInboxFormat.test.ts's own rowKind
// coverage and by the backend's own wire-level tests (aggregate_
// integration_test.go, decisioninbox_integration_test.go).
describe('DecisionInboxRow -- a PR-shaped row with no resolvable review session falls back to the external GitHub link', () => {
  it('a needs_review PR row with sessionId=null renders "Open on GitHub", never attempts the review-screen Link', () => {
    const item = prItem({ kind: 'needs_review', sessionId: null, htmlUrl: 'https://github.com/acme/widgets/pull/100' })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('Open on GitHub')
    expect(html).not.toContain('Open review')
  })

  it('a release-cut row with sessionId=null ALSO falls back to the external GitHub link', () => {
    const item = prItem({ kind: 'needs_review', isRelease: true, sessionId: null, htmlUrl: 'https://github.com/acme/widgets/pull/200' })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('Open on GitHub')
    expect(html).not.toContain('Open release review')
  })

  it('a release-cut row renders its own manifest chip, never the ordinary PR risk/CI chips', () => {
    const item = prItem({ kind: 'needs_review', isRelease: true, manifestFindingsCount: 2, riskLabel: 'review:high-risk', ciGreen: true })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('manifest: 2 flags')
    expect(html).not.toContain('review: high risk')
  })
})

describe('DecisionInboxRow -- hasChangesRequested, not hasApprovingReview, gates the Merge button', () => {
  it('pre-disables Merge and explains why when hasChangesRequested is true', () => {
    const item = prItem({ kind: 'ready_to_merge', hasChangesRequested: true, hasApprovingReview: false })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('<button')
    expect(html).toMatch(/<button[^>]*disabled/)
  })

  // hasApprovingReview is display-only: DecisionInboxItem's own schema says it
  // is "NEVER what kind=ready_to_merge's own 'approved' means", while
  // hasChangesRequested "DOES gate an action". These two cases pin exactly
  // that asymmetry by holding hasChangesRequested fixed at false and flipping
  // hasApprovingReview across both values -- the earlier single case set it to
  // false and so never touched the field it was named for.
  //
  // The assertion must also be able to SEE a disabled button. A /<button[^>]*>/
  // pattern cannot: [^>]* swallows the whole attribute list, `disabled` included,
  // so it matches either way. Asserting on the absence of the disabled attribute
  // is what makes gating on the wrong field fail this test.
  it('a false hasApprovingReview does not disable Merge -- display only', () => {
    const item = prItem({ kind: 'ready_to_merge', hasChangesRequested: false, hasApprovingReview: false })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('Merge')
    expect(html).not.toMatch(/<button[^>]*disabled/)
  })

  it('a true hasApprovingReview does not enable Merge on its own either -- hasChangesRequested is the gate', () => {
    const displayOnly = prItem({ kind: 'ready_to_merge', hasChangesRequested: false, hasApprovingReview: true })
    const html = withQueryClient(<DecisionInboxRow item={displayOnly} canMerge={true} />)
    expect(html).toContain('Merge')
    expect(html).not.toMatch(/<button[^>]*disabled/)

    // The gate is hasChangesRequested, and it wins regardless of an approving
    // review being present.
    const blocked = prItem({ kind: 'ready_to_merge', hasChangesRequested: true, hasApprovingReview: true })
    const blockedHtml = withQueryClient(<DecisionInboxRow item={blocked} canMerge={true} />)
    expect(blockedHtml).toMatch(/<button[^>]*disabled/)
  })
})

// finding F5 (adversarial review): the aggregate stays DELIBERATELY
// acceptance-blind (an accepted PR still classifies needs_review, never
// ready_to_merge -- decisioninbox.Item.AcceptanceID's own doc comment,
// server-side), which used to mean this row rendered NO way to act on it
// beyond "Open review" -- even though the acceptance's own justification
// was already sitting in the API response. These cases pin that the
// Merge button and the justification text now BOTH render for exactly
// that row shape, and NEITHER renders for an ordinary, never-accepted
// needs_review row.
//
// Round 3, finding R1 (adversarial review, corrected): the Merge button
// itself must ALSO gate on acceptanceMergeable, the server's own answer
// to "does this acceptance actually unblock a merge right now" -- never
// on acceptanceId's own presence alone, which is true the instant a
// maintainer+ accepts a verdict regardless of whether some OTHER,
// mandatory criterion (an open finding, changes requested...) still
// blocks it. Both directions are pinned below: a mergeable acceptance
// still shows the button (unchanged from before this fix), and a
// non-mergeable one shows neither the button nor a false "still stuck"
// silence -- an honest "Still blocked: <reason>" line instead.
describe('DecisionInboxRow -- an accepted-but-refused PR (§21.1b) gets a real surface, not just "Open review"', () => {
  it('a needs_review row with a MERGEABLE active acceptance renders the Merge button', () => {
    const item = prItem({ kind: 'needs_review', acceptanceId: 'acceptance-1', acceptanceJustification: 'Reviewed offline; risk accepted.', acceptanceMergeable: true })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('>Merge<')
  })

  it("a needs_review row with an active acceptance renders the maintainer's own justification as text", () => {
    const item = prItem({ kind: 'needs_review', acceptanceId: 'acceptance-1', acceptanceJustification: 'Reviewed offline; risk accepted.', acceptanceMergeable: true })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('Reviewed offline; risk accepted.')
    expect(html).toContain('accepted override')
  })

  // Round 3, finding R7 (adversarial review): round 2 added acceptedBy/
  // acceptedAt to the wire (Item.AcceptedByUserID's own doc comment: "the
  // missing 'by whom'") specifically so a maintainer scanning needs_review
  // could see who authorised a refusal and when -- but nothing here ever
  // rendered either field, so the row still read as anonymous and
  // undated. Both must now actually appear.
  it("a needs_review row with an active acceptance renders WHO accepted it and WHEN", () => {
    const item = prItem({
      kind: 'needs_review',
      acceptanceId: 'acceptance-1',
      acceptanceJustification: 'Reviewed offline; risk accepted.',
      acceptanceMergeable: true,
      acceptedBy: '11111111-1111-1111-1111-111111111111',
      acceptedAt: '2026-08-20T10:00:00Z',
    })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('11111111-1111-1111-1111-111111111111')
    expect(withoutTags(html)).toContain(new Date('2026-08-20T10:00:00Z').toLocaleString())
  })

  it('a hostile acceptedBy renders as text, never markup (defense in depth -- a raw user id, never actually attacker-authored)', () => {
    const item = prItem({
      kind: 'needs_review',
      acceptanceId: 'acceptance-1',
      acceptanceJustification: 'Reviewed offline; risk accepted.',
      acceptanceMergeable: true,
      acceptedBy: XSS_SCRIPT,
      acceptedAt: null,
    })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain('<script>')
    expect(html).toContain('&lt;script&gt;')
  })

  it('a null acceptedBy (the accepting user was since deleted) renders no "by" clause, never a broken/empty one', () => {
    const item = prItem({
      kind: 'needs_review',
      acceptanceId: 'acceptance-1',
      acceptanceJustification: 'Reviewed offline; risk accepted.',
      acceptanceMergeable: true,
      acceptedBy: null,
      acceptedAt: '2026-08-20T10:00:00Z',
    })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain(' by ')
    expect(withoutTags(html)).toContain(new Date('2026-08-20T10:00:00Z').toLocaleString())
  })

  it('a hostile justification renders as text, never markup', () => {
    const item = prItem({ kind: 'needs_review', acceptanceId: 'acceptance-1', acceptanceJustification: XSS_IMG, acceptanceMergeable: true })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain('<img')
  })

  it('an ordinary needs_review row (never accepted) renders NEITHER the Merge button NOR any acceptance text', () => {
    const item = prItem({ kind: 'needs_review', acceptanceId: null, acceptanceJustification: null, acceptanceMergeable: null })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain('>Merge<')
    expect(html).not.toContain('accepted override')
  })

  // finding R1's own decisive case: an acceptance exists (the chip and
  // justification still render -- a maintainer must still be able to SEE
  // it was accepted), but the server reports it does NOT currently
  // unblock a merge (an open finding, changes requested, or any other
  // mandatory criterion). Before this fix, hasAcceptedOverride alone
  // gated the button, so this exact row shape rendered an ENABLED Merge
  // button that RevalidateForMerge would unconditionally 409 on click.
  it('a needs_review row with an acceptance that is NOT currently mergeable renders NO Merge button, and explains why', () => {
    const item = prItem({
      kind: 'needs_review',
      acceptanceId: 'acceptance-1',
      acceptanceJustification: 'Reviewed offline; risk accepted.',
      acceptanceMergeable: false,
      acceptanceMergeBlockedReason: 'this pull request has an open, unresolved review finding',
    })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain('>Merge<')
    // The acceptance itself must still be visible -- never silently
    // indistinguishable from "never accepted at all".
    expect(html).toContain('accepted override')
    expect(html).toContain('Reviewed offline; risk accepted.')
    expect(html).toContain('Still blocked')
    expect(html).toContain('this pull request has an open, unresolved review finding')
  })

  it('a hostile acceptanceMergeBlockedReason renders as text, never markup', () => {
    const item = prItem({
      kind: 'needs_review',
      acceptanceId: 'acceptance-1',
      acceptanceJustification: 'Reviewed offline; risk accepted.',
      acceptanceMergeable: false,
      acceptanceMergeBlockedReason: XSS_SCRIPT,
    })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain('<script>')
    expect(html).toContain('&lt;script&gt;')
  })

  // The OTHER direction, named explicitly by finding R1 itself: a client
  // that hid the button whenever the server WOULD permit the merge is
  // just as much a defect as one that shows a button that 409s. Ready_to_
  // merge's own gate is unaffected by acceptanceMergeable (that field is
  // only ever meaningful for the needs_review+acceptance combination),
  // so a ready_to_merge row with acceptanceMergeable left null/false must
  // still show the button, exactly as it always has.
  it('a ready_to_merge row shows the Merge button regardless of acceptanceMergeable (a different row shape entirely)', () => {
    const item = prItem({ kind: 'ready_to_merge', acceptanceId: null, acceptanceMergeable: null })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('>Merge<')
  })

  // T5 (round 4, adversarial review): acceptanceMergeBlockedReason carries
  // `omitempty,omitzero` server-side (restdtos.DecisionInboxItem) -- an
  // EMPTY reason is OMITTED from the JSON entirely, arriving here as
  // `undefined`, never `null`. The OLD guard (`item.
  // acceptanceMergeBlockedReason !== null`) does not exclude `undefined`
  // (`undefined !== null` is `true` in JS), so that exact combination --
  // acceptanceMergeable=false with the reason omitted, a combination the
  // server DOES produce (see the handoff/ready_to_merge cases T6 fixed
  // server-side) -- rendered the literal text "Still blocked: undefined".
  it('acceptanceMergeBlockedReason=undefined (the server omitted it) renders NO "Still blocked" text -- never "Still blocked: undefined"', () => {
    const item = prItem({
      kind: 'needs_review',
      acceptanceId: 'acceptance-1',
      acceptanceJustification: 'Reviewed offline; risk accepted.',
      acceptanceMergeable: false,
      acceptanceMergeBlockedReason: undefined,
    })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain('undefined')
    expect(html).not.toContain('Still blocked')
    // The acceptance itself must still be visible -- an absent reason is
    // not the same fact as "never accepted at all".
    expect(html).toContain('accepted override')
  })
})

// T6 (round 4, adversarial review): AcceptanceMergeable/
// AcceptanceMergeBlockedReason are now computed server-side for a handoff
// row too (aggregate.go's own isHandoffPR branch), so this view must
// actually render what they carry -- before this fix, a handoff row's own
// "accepted override" chip (prChipData, already rendered for
// `kind === 'pr' || kind === 'handoff'`) had nothing beneath it: no
// justification, no accepter, no reason. The Merge button itself is
// deliberately NOT part of this pair -- a handoff row never offers one
// (mockups.html's own distinct "Assign to engineering" action, not built
// by this Step), and RevalidateForMerge refuses a handoff item
// unconditionally regardless of any acceptance (revalidate.go).
describe('DecisionInboxRow -- a handoff row (awaiting_approval) with an acceptance gets the same explanation a needs_review row does', () => {
  function handoffItem(overrides: Partial<DecisionInboxItem> = {}): DecisionInboxItem {
    return prItem({
      kind: 'awaiting_approval',
      isHandoff: true,
      htmlUrl: 'https://github.com/acme/widgets/pull/101',
      ...overrides,
    })
  }

  it('renders the justification and accepter, exactly like a needs_review row does', () => {
    const item = handoffItem({
      acceptanceId: 'acceptance-1',
      acceptanceJustification: 'Reviewed offline; risk accepted.',
      acceptedBy: '11111111-1111-1111-1111-111111111111',
      acceptedAt: '2026-08-20T10:00:00Z',
      acceptanceMergeable: false,
      acceptanceMergeBlockedReason: 'this pull request is a handoff item, not an ordinary code-review merge decision',
    })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('accepted override')
    expect(html).toContain('Reviewed offline; risk accepted.')
    expect(html).toContain('11111111-1111-1111-1111-111111111111')
  })

  it('renders "Still blocked: <reason>", never a Merge button', () => {
    const item = handoffItem({
      acceptanceId: 'acceptance-1',
      acceptanceJustification: 'Reviewed offline; risk accepted.',
      acceptanceMergeable: false,
      acceptanceMergeBlockedReason: 'this pull request is a handoff item, not an ordinary code-review merge decision',
    })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('Still blocked')
    expect(html).toContain('this pull request is a handoff item, not an ordinary code-review merge decision')
    expect(html).not.toContain('>Merge<')
  })

  it('an ordinary handoff row (never accepted) renders neither the chip nor any acceptance text', () => {
    const item = handoffItem({ acceptanceId: null, acceptanceJustification: null, acceptanceMergeBlockedReason: null })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain('accepted override')
    expect(html).not.toContain('Still blocked')
  })
})

// Round-5 finding V4: a release-cut row (isRelease=true, kind=needs_review)
// carrying an active, applicable acceptance used to render NO trace of it
// at all -- not the "accepted override" chip (releaseChipData never called
// acceptedOverrideChipData), not the justification/accepter text (gated on
// `kind === 'pr' || kind === 'handoff'`, and rowKind returns 'release', not
// 'pr', whenever isRelease is true), not even a "Still blocked" reason
// (aggregate.go's own isReleaseCut branch left AcceptanceMergeBlockedReason
// uncomputed). Indistinguishable, on this screen, from "no acceptance was
// ever granted" -- the exact condition round 4's own T6 fix (the handoff
// describe block immediately above) declared unacceptable for a DIFFERENT
// row kind. Mirrors that block's own cases, for 'release' instead of
// 'handoff'.
describe('DecisionInboxRow -- a release-cut row (needs_review, isRelease) with an acceptance is visible, never mergeable', () => {
  function releaseItem(overrides: Partial<DecisionInboxItem> = {}): DecisionInboxItem {
    return prItem({
      kind: 'needs_review',
      isRelease: true,
      htmlUrl: 'https://github.com/acme/widgets/pull/201',
      ...overrides,
    })
  }

  it('renders the "accepted override" chip alongside its own manifest chip, never in place of it', () => {
    const item = releaseItem({
      manifestFindingsCount: 0,
      acceptanceId: 'acceptance-1',
      acceptanceJustification: 'Reviewed offline; risk accepted.',
      acceptanceMergeable: false,
      acceptanceMergeBlockedReason:
        'this pull request is a release cut, subject to the separate release-manifest check (§15) -- an accepted override authorises past the code-review engine\'s own refusal only, and has no effect on that check',
    })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('accepted override')
    expect(html).toContain('manifest: 0 flags')
  })

  it('renders the justification and accepter, exactly like a needs_review or handoff row does', () => {
    const item = releaseItem({
      acceptanceId: 'acceptance-1',
      acceptanceJustification: 'Reviewed offline; risk accepted.',
      acceptedBy: '11111111-1111-1111-1111-111111111111',
      acceptedAt: '2026-08-20T10:00:00Z',
      acceptanceMergeable: false,
      acceptanceMergeBlockedReason: 'this pull request is a release cut, subject to the separate release-manifest check (§15)',
    })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('accepted override')
    expect(html).toContain('Reviewed offline; risk accepted.')
    expect(html).toContain('11111111-1111-1111-1111-111111111111')
  })

  it('renders "Still blocked: <reason>", never a Merge button -- an acceptance never bypasses §15\'s manifest check', () => {
    const item = releaseItem({
      acceptanceId: 'acceptance-1',
      acceptanceJustification: 'Reviewed offline; risk accepted.',
      acceptanceMergeable: false,
      acceptanceMergeBlockedReason: 'this pull request is a release cut, subject to the separate release-manifest check (§15)',
    })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('Still blocked')
    expect(html).toContain('release-manifest check')
    expect(html).not.toContain('>Merge<')
  })

  it('an ordinary release-cut row (never accepted) renders neither the chip nor any acceptance text', () => {
    const item = releaseItem({ acceptanceId: null, acceptanceJustification: null, acceptanceMergeBlockedReason: null })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain('accepted override')
    expect(html).not.toContain('Still blocked')
  })
})

// T8 (round 4, adversarial review): replacing acceptanceJustification/
// acceptedBy/acceptanceMergeBlockedReason's own `<T text=…>` renders with
// bare interpolations passes every OTHER test in this file (React escapes
// either way, which is all the hostile-content cases above actually
// prove) -- nothing previously pinned that these three go through T's own
// 500-character bound (MAX_FIELD_CHARS, DecisionInboxView.tsx) rather
// than textSafety.ts's default 4000, or through T at all. A string well
// over 500 characters but under React's own rendering limits is the
// probe: it passes only if truncateForDisplay's own marker text appears
// and the full string does not.
describe('DecisionInboxRow -- acceptance justification/accepter/blocked-reason are bounded through T, not bare interpolations', () => {
  const LONG = 'x'.repeat(600) // over MAX_FIELD_CHARS (500), under textSafety's own MAX_DISPLAY_CHARS (4000)

  it('a long acceptanceJustification is truncated at 500 characters', () => {
    const item = prItem({ kind: 'needs_review', acceptanceId: 'acceptance-1', acceptanceJustification: LONG, acceptanceMergeable: true })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('more characters truncated')
    expect(html).not.toContain(LONG)
  })

  it('a long acceptedBy is truncated at 500 characters', () => {
    const item = prItem({
      kind: 'needs_review',
      acceptanceId: 'acceptance-1',
      acceptanceJustification: 'short',
      acceptanceMergeable: true,
      acceptedBy: LONG,
      acceptedAt: '2026-08-20T10:00:00Z',
    })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('more characters truncated')
    expect(html).not.toContain(LONG)
  })

  it('a long acceptanceMergeBlockedReason is truncated at 500 characters', () => {
    const item = prItem({
      kind: 'needs_review',
      acceptanceId: 'acceptance-1',
      acceptanceJustification: 'short',
      acceptanceMergeable: false,
      acceptanceMergeBlockedReason: LONG,
    })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('more characters truncated')
    expect(html).not.toContain(LONG)
  })
})

describe('DecisionInboxRow -- viewer role sees a read-only queue (§16.2)', () => {
  it('canMerge=false on a ready_to_merge row renders no Merge button at all', () => {
    const item = prItem({ kind: 'ready_to_merge' })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={false} />)
    expect(html).not.toContain('>Merge<')
    expect(html).toContain('read-only')
  })
})

describe('mutation guard: isSafeHref actually called on decision-inbox htmlUrl', () => {
  it('isSafeHref(javascript:...) is false -- if this ever flips true, DecisionInboxRow\'s own guard silently stops working', () => {
    expect(isSafeHref(JS_URL)).toBe(false)
  })
})

// ScmStatusBanner's own three-way SCM state (§16.2, this file's own top
// comment): the two wire fields, scmAsOf and scmFetchFailed, are NOT
// mutually exclusive (ListDecisionInboxResponse.scmFetchFailed's own doc
// comment) -- a partial-but-real fetch carries a real as-of instant AND
// the "may be incomplete" flag together. Before this suite, none of the
// three states had a render test at all.
describe('ScmStatusBanner -- the three-way SCM state, never collapsed', () => {
  it('no GitHub linked (scmAsOf null, scmFetchFailed false) renders the honest empty-link state, not a warning', () => {
    const html = renderToStaticMarkup(<ScmStatusBanner scmAsOf={null} scmFetchFailed={false} />)
    expect(html).toContain('No GitHub account linked')
    expect(html).not.toContain('sync-banner-warn')
  })

  it('a real, complete fetch (scmAsOf set, scmFetchFailed false) renders only the as-of staleness marker, no warning', () => {
    const html = renderToStaticMarkup(<ScmStatusBanner scmAsOf="2026-08-20T10:00:00Z" scmFetchFailed={false} />)
    expect(html).toContain('Pull requests as of')
    expect(html).not.toContain('sync-banner-warn')
    expect(html).not.toContain('Temporarily unable')
  })

  it('a fetch that failed outright (scmAsOf null, scmFetchFailed true) renders the warning with no staleness marker -- no fetch was even attempted', () => {
    const html = renderToStaticMarkup(<ScmStatusBanner scmAsOf={null} scmFetchFailed={true} />)
    expect(html).toContain('sync-banner-warn')
    expect(html).toContain('Temporarily unable to load your pull requests')
    expect(html).not.toContain('Pull-request rows shown are as of')
  })

  // The genuine partial-fetch state this Step exists to cover: BOTH
  // fields carried together, proving the two are read as independent
  // signals rather than as an if/else pair that could only ever show
  // one or the other.
  it('a genuine partial fetch (scmAsOf set AND scmFetchFailed true) renders the warning WITH the as-of marker, distinctly from either field alone', () => {
    const html = renderToStaticMarkup(<ScmStatusBanner scmAsOf="2026-08-20T10:00:00Z" scmFetchFailed={true} />)
    expect(html).toContain('sync-banner-warn')
    expect(html).toContain('Temporarily unable to load your pull requests')
    expect(html).toContain('Pull-request rows shown are as of')
    expect(html).toContain('may be incomplete')
    // Distinct from the "failed outright" case above: this specific
    // combination adds the staleness clause the outright-failure case
    // must never show (no fetch to be stale from, in that case).
    expect(html).not.toBe(renderToStaticMarkup(<ScmStatusBanner scmAsOf={null} scmFetchFailed={true} />))
  })
})

// mergeableIfRequiredChecksPass (technical plan §21.2): with GitHub outbound
// off, a row that meets everything but its base's unread requirements
// stays needs_review and still offers Merge, saying the click reads them.
describe('DecisionInboxRow -- with GitHub outbound off, Merge stays offered where only the required checks are unread', () => {
  it('a needs_review row the server marks mergeable if its required checks pass renders Merge, and says the checks are read on merge', () => {
    const item = prItem({ kind: 'needs_review', mergeableIfRequiredChecksPass: true })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('>Merge<')
    expect(html).toContain('required checks are read when you merge')
  })

  it('an accepted row blocked only by the unread required checks renders Merge, never "Still blocked"', () => {
    const item = prItem({
      kind: 'needs_review',
      acceptanceId: 'acceptance-1',
      acceptanceJustification: 'Reviewed offline; risk accepted.',
      acceptanceMergeable: false,
      acceptanceMergeBlockedReason: "the checks this pull request's base branch requires are not read in the inbox while this deployment's GitHub outbound is off",
      mergeableIfRequiredChecksPass: true,
    })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('>Merge<')
    expect(html).not.toContain('Still blocked')
    expect(html).toContain('accepted override')
  })

  it('a needs_review row the server does not mark renders no Merge', () => {
    const item = prItem({ kind: 'needs_review', mergeableIfRequiredChecksPass: false })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain('>Merge<')
    expect(html).not.toContain('required checks are read when you merge')
  })

  it('a viewer sees the row read-only, as on any other mergeable row', () => {
    const item = prItem({ kind: 'needs_review', mergeableIfRequiredChecksPass: true })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={false} />)
    expect(html).not.toContain('>Merge<')
    expect(html).toContain('read-only')
  })

  it('a handoff row never offers Merge from it', () => {
    const item = prItem({ kind: 'awaiting_approval', isHandoff: true, mergeableIfRequiredChecksPass: true })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain('>Merge<')
  })
})

// RequiredChecksNotReadNotice (technical plan §21.2): GitHub outbound off is
// a configuration the inbox states plainly -- never the "temporarily
// unable" warning ScmStatusBanner keeps for a failed read.
describe('RequiredChecksNotReadNotice -- outbound off is a stable notice, not a failure', () => {
  it('renders nothing while the requirements are read', () => {
    expect(renderToStaticMarkup(<RequiredChecksNotReadNotice requiredChecksNotRead={false} />)).toBe('')
  })

  it('says why nothing is ready to merge when outbound is off, without the warning style', () => {
    const html = renderToStaticMarkup(<RequiredChecksNotReadNotice requiredChecksNotRead={true} />)
    expect(html).toContain('GitHub outbound is off')
    expect(html).toContain('No pull request is shown ready to merge here')
    expect(html).toContain('Merge is still offered on a pull request that meets everything else')
    expect(html).not.toContain('sync-banner-warn')
    expect(html).not.toContain('Temporarily unable')
  })
})

// A plan whose text was cut on its way from the sandbox (planCutKept/
// planCutTotal, technical plan §6.1) is one the server refuses to approve:
// its row shows the reason in place of "Approve & build", and keeps Open.
describe('DecisionInboxRow -- a cut plan', () => {
  function planItem(overrides: Partial<DecisionInboxItem> = {}): DecisionInboxItem {
    return baseItem({ kind: 'awaiting_approval', title: 'A plan', planId: 'p1', sessionId: 's1', ...overrides })
  }

  it('the reason replaces "Approve & build", and Open stays', () => {
    const html = withQueryClient(<DecisionInboxRow item={planItem({ planCutKept: 4096, planCutTotal: 40960 })} canMerge={false} />)
    expect(html).not.toContain('Approve &amp; build')
    expect(html).toContain(cutReason({ kept: 4096, total: 40960 }))
    expect(html).toContain('>Open<')
  })

  it('a cut the server could not read is still a cut', () => {
    const html = withQueryClient(<DecisionInboxRow item={planItem({ planCutKept: -1, planCutTotal: -1 })} canMerge={false} />)
    expect(html).not.toContain('Approve &amp; build')
    expect(html).toContain(cutReason({ kept: -1, total: -1 }))
  })

  it('a whole plan offers "Approve & build" and no cut reason', () => {
    const html = withQueryClient(<DecisionInboxRow item={planItem()} canMerge={false} />)
    expect(html).toContain('Approve &amp; build')
    expect(html).not.toContain('No approval for this plan')
    expect(html).toContain('>Open<')
  })
})

// The autonomy freeze (technical plan §40.2): one banner for every role
// while frozen, an unread state that never reads "not frozen", a held chip
// on a row whose automatic merge the freeze holds -- with Merge still
// offered, since a person is never held -- and the held workflow advances.
const NOT_FROZEN: AutonomyFreeze = { frozen: false, frozenAt: null, frozenByUserId: null, frozenByDisplayName: null, reason: null }

function frozen(overrides: Partial<AutonomyFreeze> = {}): AutonomyFreeze {
  return {
    frozen: true,
    frozenAt: '2026-10-07T09:30:00Z',
    frozenByUserId: '7d1f2a3b-4c5d-4e6f-8a7b-9c0d1e2f3a4b',
    frozenByDisplayName: 'Ada Admin',
    reason: 'an incident: hold every automatic action',
    ...overrides,
  }
}

describe('AutonomyFreezeBanner -- one banner while frozen, and an unread freeze is never "not frozen"', () => {
  it('renders nothing while autonomy is not frozen and the freeze was read', () => {
    expect(renderToStaticMarkup(<AutonomyFreezeBanner freeze={NOT_FROZEN} unread={false} />)).toBe('')
  })

  it('renders nothing for a replica that predates the freeze (no field at all)', () => {
    expect(renderToStaticMarkup(<AutonomyFreezeBanner freeze={undefined} unread={undefined} />)).toBe('')
  })

  it('names when, by whom and why, that nothing automatic starts, and that your own actions still work', () => {
    const html = renderToStaticMarkup(<AutonomyFreezeBanner freeze={frozen()} unread={false} />)
    expect(html).toContain('role="status"')
    expect(html).toContain('sync-banner-warn')
    expect(html).toContain('Autonomy is frozen since')
    expect(withoutTags(html)).toContain(new Date('2026-10-07T09:30:00Z').toLocaleString())
    expect(html).toContain('Ada Admin')
    expect(html).toContain('an incident: hold every automatic action')
    expect(html).toContain('Nothing automatic starts: no auto-merge, auto-fix, automatic re-review, automation run or workflow advance.')
    expect(html).toContain('Your own actions still work.')
  })

  it('a freeze with no one on record -- a deleted user, or one written by hand -- says so, never that a user was deleted', () => {
    const html = renderToStaticMarkup(<AutonomyFreezeBanner freeze={frozen({ frozenByUserId: null, frozenByDisplayName: null })} unread={false} />)
    expect(html).toContain('by someone not on record: an incident: hold every automatic action.')
    expect(html).not.toContain('no longer exists')
  })

  it('an unread freeze says the state is unknown -- in the warning style -- and never that autonomy runs', () => {
    const html = renderToStaticMarkup(<AutonomyFreezeBanner freeze={NOT_FROZEN} unread={true} />)
    expect(html).toContain('sync-banner-warn')
    expect(html).toContain('Temporarily unable to read whether autonomy is frozen')
    expect(html).not.toBe('')
    expect(html).not.toContain('Autonomy is frozen since')
    expect(html).not.toContain('not frozen')
  })

  it('an adversarial reason and display name stay text, never markup', () => {
    const html = renderToStaticMarkup(<AutonomyFreezeBanner freeze={frozen({ reason: XSS_SCRIPT, frozenByDisplayName: XSS_IMG })} unread={false} />)
    expect(html).not.toContain('<script>')
    expect(html).not.toContain('<img')
    expect(html).toContain('&lt;script&gt;')
    expect(html).toContain('&lt;img')
  })
})

describe('DecisionInboxRow -- a row the freeze holds is marked held and keeps its Merge button', () => {
  it('a held ready_to_merge row carries the held chip and still offers Merge, enabled', () => {
    const item = prItem({ kind: 'ready_to_merge', heldByFreeze: true, hasChangesRequested: false })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).toContain('held · autonomy frozen')
    expect(html).toContain('>Merge<')
    expect(html).not.toMatch(/<button[^>]*disabled/)
  })

  it('a row the freeze does not hold carries no held chip', () => {
    const item = prItem({ kind: 'ready_to_merge', heldByFreeze: false })
    const html = withQueryClient(<DecisionInboxRow item={item} canMerge={true} />)
    expect(html).not.toContain('held · autonomy frozen')
    expect(html).toContain('>Merge<')
  })
})

describe('HeldWorkflowAdvancesSection -- the workflow runs the freeze holds', () => {
  const advance: DecisionInboxHeldWorkflowAdvance = {
    workflowRunId: 'run-1',
    sessionId: 'session-1',
    sessionTitle: 'the owner\'s build',
    workflowName: 'build then test',
    heldAt: '2026-10-07T09:45:00Z',
  }

  it('renders nothing when no advance is held', () => {
    expect(withQueryClient(<HeldWorkflowAdvancesSection held={[]} />)).toBe('')
  })

  it('lists each held run with its session, its workflow and a link to the session', () => {
    const html = withQueryClient(<HeldWorkflowAdvancesSection held={[advance, { ...advance, workflowRunId: 'run-2', sessionTitle: null }]} />)
    expect(html).toContain('Held by the freeze')
    expect(html).toContain('2 · workflow runs whose next step starts once autonomy is unfrozen')
    expect(html).toContain('the owner&#x27;s build')
    expect(html).toContain('held · build then test')
    expect(html).toContain('untitled session')
    expect(html).toContain('Open session')
  })

  it('a list the 100 bound cut says how many are held, and that the oldest are shown', () => {
    const shown = Array.from({ length: 100 }, (_, i) => ({ ...advance, workflowRunId: `run-${i}` }))
    const html = withQueryClient(<HeldWorkflowAdvancesSection held={shown} total={250} />)
    expect(html).toContain('250 held · the oldest 100 shown')
    expect(html).not.toContain('100 · workflow runs')
  })

  it('a list the bound did not cut, or from a server without the total, counts what it shows', () => {
    for (const total of [2, undefined]) {
      const html = withQueryClient(<HeldWorkflowAdvancesSection held={[advance, { ...advance, workflowRunId: 'run-2' }]} total={total} />)
      expect(html).toContain('2 · workflow runs whose next step starts once autonomy is unfrozen')
      expect(html).not.toContain('shown')
    }
  })

  it('a hold under a minute old reads "held just now", never "just now ago"', () => {
    const html = withQueryClient(<HeldWorkflowAdvancesSection held={[{ ...advance, heldAt: new Date(Date.now() - 20_000).toISOString() }]} />)
    expect(html).toContain('held just now')
    expect(html).not.toContain('just now ago')
  })

  it('an adversarial session title and workflow name stay text, never markup', () => {
    const html = withQueryClient(<HeldWorkflowAdvancesSection held={[{ ...advance, sessionTitle: XSS_SCRIPT, workflowName: XSS_IMG }]} />)
    expect(html).not.toContain('<script>')
    expect(html).not.toContain('<img')
  })
})

// Mockups decision 65: one filled button per area. In the queue the rows
// take secondary buttons, and only the first row (lead) carries its action
// filled.
describe('DecisionInboxRow -- only the lead row carries its action filled', () => {
  const rows: [string, DecisionInboxItem, string][] = [
    ['a ready-to-merge PR', prItem(), 'Merge'],
    ['a plan awaiting approval', baseItem({ kind: 'awaiting_approval', title: 'A plan', planId: 'p1', sessionId: 's1' }), 'Approve &amp; build'],
    ['a failed session', baseItem({ kind: 'needs_attention', sessionId: 's1' }), 'Resume'],
    ['a paused automation', baseItem({ kind: 'needs_attention', automationId: 'a1' }), 'Resume'],
  ]
  it.each(rows)('%s: filled as the lead, secondary otherwise', (_name, item, label) => {
    const action = (html: string) => html.match(new RegExp(`<button type="button" class="([^"]*)"[^>]*>${label}</button>`))?.[1]
    expect(action(withQueryClient(<DecisionInboxRow item={item} canMerge={true} lead />))).toBe('btn primary')
    expect(action(withQueryClient(<DecisionInboxRow item={item} canMerge={true} />))).toBe('btn')
  })
})

// Confirm merge appears only after Merge is clicked, so a static render never
// shows it. Clicks without a DOM, as platformSwitchesPanel.test.tsx does: a
// Driver renders the row by calling every component in it inline, so the
// row's hooks are the Driver's own; its first render clicks Merge through
// the button's real onClick, and React renders the Driver again.
type Host = { tag: string; props: { onClick?: () => void; className?: string }; children: Resolved[] }
type Resolved = string | Host

function resolve(node: ReactNode): Resolved[] {
  if (node === null || node === undefined || typeof node === 'boolean') return []
  if (typeof node === 'string' || typeof node === 'number' || typeof node === 'bigint') return [String(node)]
  if (Array.isArray(node)) return node.flatMap((child: ReactNode) => resolve(child))
  if (!isValidElement(node)) throw new Error('resolve: a node that is neither text, a list nor an element')
  const { type, props } = node as ReactElement<Record<string, unknown> & { children?: ReactNode }>
  if (typeof type === 'function') return resolve((type as (p: typeof props) => ReactNode)(props))
  if (typeof type === 'string') return [{ tag: type, props: props as Host['props'], children: resolve(props.children) }]
  return resolve(props.children)
}
const textOf = (node: Resolved): string => (typeof node === 'string' ? node : node.children.map(textOf).join(''))
const buttonsIn = (nodes: Resolved[]): Host[] => nodes.flatMap((n) => (typeof n === 'string' ? [] : [...(n.tag === 'button' ? [n] : []), ...buttonsIn(n.children)]))

// confirmClass clicks Merge on a ready-to-merge row and returns the class
// of the Confirm merge button it opens.
type ConfirmRun = { last: Resolved[] }

// recorded keeps a render's tree in run, as platformSwitchesPanel.test.tsx's
// rendered does, and returns it.
function recorded(run: ConfirmRun, tree: Resolved[]): Resolved[] {
  run.last = tree
  return tree
}

function ConfirmDriver({ lead, run }: { lead: boolean; run: ConfirmRun }) {
  const [clicked, setClicked] = useState(false)
  const tree = recorded(run, resolve(<DecisionInboxRow item={prItem()} canMerge={true} lead={lead} />))
  if (!clicked) {
    const merge = buttonsIn(tree).filter((b) => textOf(b) === 'Merge')
    if (merge.length !== 1 || merge[0]!.props.onClick === undefined) throw new Error('no single Merge button to click')
    merge[0]!.props.onClick()
    setClicked(true)
  }
  return null
}

function confirmClass(lead: boolean): string | undefined {
  const run: ConfirmRun = { last: [] }
  renderToStaticMarkup(
    <QueryClientProvider client={new QueryClient()}>
      <ConfirmDriver lead={lead} run={run} />
    </QueryClientProvider>,
  )
  const confirm = buttonsIn(run.last).filter((b) => textOf(b) === 'Confirm merge')
  if (confirm.length !== 1) throw new Error(`expected one Confirm merge, found ${confirm.length}`)
  return confirm[0]!.props.className
}

describe('DecisionInboxRow -- Confirm merge is filled only on the lead row', () => {
  it('fills Confirm merge on the queue\'s first row', () => {
    expect(confirmClass(true)).toBe('btn primary')
  })

  it('keeps Confirm merge secondary on any other row, so the queue never shows two filled buttons', () => {
    expect(confirmClass(false)).toBe('btn')
  })
})
