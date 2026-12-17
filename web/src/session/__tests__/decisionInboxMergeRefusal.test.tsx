// A pull-request row's line of what remains, and a refused Merge listing
// every criterion that refused it (technical plan §21.2, mockups decision
// 64), at the render boundary. MergeButton's refusal is reached as a person
// reaches it: Merge, then Confirm merge, the merge's mutation answering a 409
// whose body carries the list. Without a DOM, a Driver renders the row by
// calling its components inline, as decisionInboxRendering.test.tsx's
// ConfirmDriver does, and useMutation answers as the settled mutation.
import { isValidElement, useState, type ReactElement, type ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactQuery from '@tanstack/react-query'

import type { DecisionInboxItem, MergeCriterion } from '@narvi/contracts/rest-dtos'

import { ApiError } from '../../api/http'
import { DecisionInboxRow, MergeRefusal } from '../DecisionInboxView'

// settledMutation, when set, is what every useMutation in a render answers:
// the merge's mutation after its POST settled. Unset, useMutation is the
// library's own.
let settledMutation: { error: unknown } | null = null

vi.mock('@tanstack/react-query', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactQuery>()
  return {
    ...actual,
    useMutation: ((options: Parameters<typeof actual.useMutation>[0]) => {
      if (settledMutation === null) return actual.useMutation(options)
      return { mutate: () => undefined, isPending: false, isError: true, error: settledMutation.error }
    }) as typeof actual.useMutation,
  }
})

afterEach(() => {
  settledMutation = null
})

const XSS_IMG = '<img src=x onerror=alert(1)>'

function entry(criterion: string, kind: string, reason: string, extra: Partial<MergeCriterion> = {}): MergeCriterion {
  return { criterion, kind, subject: null, reason, waived: false, ...extra } as MergeCriterion
}

const CHANGES = 'this pull request has changes requested by a reviewer'
const FINDING = 'this pull request has an open, unresolved review finding'
const CI_PENDING = 'CI is still running at the current head'
const ERROR = `this pull request does not meet the merge criteria: ${CHANGES}; ${FINDING}; ${CI_PENDING}`
const LIST = [entry('changes_requested', 'needs_person', CHANGES), entry('open_findings', 'review', FINDING), entry('ci', 'waiting', CI_PENDING)]

function prItem(overrides: Partial<DecisionInboxItem> = {}): DecisionInboxItem {
  return {
    kind: 'ready_to_merge',
    heldByFreeze: false,
    heldModelId: null,
    heldReason: null,
    title: 'A pull request',
    enteredQueueAt: '2026-12-17T00:00:00Z',
    ageSeconds: 3600,
    stale: false,
    repoFullName: 'acme/widgets',
    prNumber: 100,
    htmlUrl: 'https://github.com/acme/widgets/pull/100',
    headSha: null,
    provenanceKind: 'assigned_directly',
    provenanceRepoFullName: null,
    provenancePattern: null,
    riskLabel: null,
    ciGreen: true,
    findings: 0,
    isHandoff: false,
    hasApprovingReview: true,
    hasChangesRequested: false,
    verdictId: null,
    acceptanceId: null,
    acceptanceJustification: null,
    acceptanceMergeable: null,
    acceptanceMergeBlockedReason: null,
    acceptedAt: null,
    acceptedBy: null,
    isRelease: false,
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
    unmetCriteria: [],
    ...overrides,
  }
}

function render(node: ReactNode): string {
  return renderToStaticMarkup(<QueryClientProvider client={new QueryClient()}>{node}</QueryClientProvider>)
}

describe("UnmetCriteriaLine -- a pull-request row's one line of what remains", () => {
  const needsReview = prItem({
    kind: 'needs_review',
    ciGreen: false,
    findings: 1,
    unmetCriteria: [entry('open_findings', 'review', FINDING), entry('ci', 'waiting', CI_PENDING)],
  })

  it('lists every entry under the provenance line, each with its sentence as the tooltip', () => {
    const html = render(<DecisionInboxRow item={needsReview} canMerge={true} />)
    expect(html).toContain(`<span title="${FINDING}">1 open finding</span>`)
    expect(html).toContain(`<span title="${CI_PENDING}">CI running</span>`)
    expect(html.indexOf('assigned to you directly')).toBeLessThan(html.indexOf('1 open finding'))
  })

  it('draws the CI chip from the ci entry', () => {
    expect(render(<DecisionInboxRow item={needsReview} canMerge={true} />)).toContain('<span class="chip neutral"><span class="dot"></span>CI running</span>')
  })

  it('renders no line on a ready row, nor for a server that sends no list', () => {
    const lines = (item: DecisionInboxItem) => (render(<DecisionInboxRow item={item} canMerge={true} />).match(/class="qwhy"/g) ?? []).length
    expect(lines(prItem())).toBe(1)
    expect(lines(prItem({ kind: 'needs_review', ciGreen: false, unmetCriteria: undefined }))).toBe(1)
  })

  it('renders no line on a handoff row, whose kind tag already says why', () => {
    const handoff = prItem({ kind: 'awaiting_approval', isHandoff: true, unmetCriteria: [entry('handoff', 'needs_person', 'this pull request is a handoff item')] })
    expect(render(<DecisionInboxRow item={handoff} canMerge={true} />)).not.toContain('this pull request is a handoff item')
  })

  it("keeps a check's name and an unknown criterion's reason as text", () => {
    const hostile = prItem({
      kind: 'needs_review',
      unmetCriteria: [entry('required_check', 'failed', `required check ${XSS_IMG} failed`, { subject: XSS_IMG }), entry('unresolved_conversations', 'needs_person', `open: ${XSS_IMG}`)],
    })
    const html = render(<DecisionInboxRow item={hostile} canMerge={true} />)
    expect(html).not.toContain('<img')
    expect(html).toContain('required check &lt;img src=x onerror=alert(1)&gt; failed')
    expect(html).toContain('open: &lt;img')
  })
})

describe('MergeRefusal -- what a failed Merge says', () => {
  it('lists every criterion that refused, a line each, in place of the one sentence', () => {
    const html = render(<MergeRefusal error={new ApiError(409, ERROR, { error: ERROR, unmetCriteria: LIST })} />)
    expect(html).toBe(`<span>Not merged. What remains:</span><span>${CHANGES}</span><span>${FINDING}</span><span>${CI_PENDING}</span>`)
  })

  it("shows the error text when the refusal carries no list: an older server, or a pull request no longer open", () => {
    const text = 'this pull request is no longer open, or no longer assigned to you'
    expect(render(<MergeRefusal error={new ApiError(409, text, { error: text })} />)).toBe(text)
  })

  it('says the merge failed for anything but an API error', () => {
    expect(render(<MergeRefusal error={new TypeError('network down')} />)).toBe('Merge failed. Try again.')
  })

  it("keeps a reason as text", () => {
    const html = render(<MergeRefusal error={new ApiError(409, ERROR, { error: ERROR, unmetCriteria: [entry('ci', 'waiting', XSS_IMG)] })} />)
    expect(html).not.toContain('<img')
  })
})

// The Driver: its first render clicks Merge through the button's own
// onClick; React renders it again, confirming, with the settled mutation.
type Host = { tag: string; props: Record<string, unknown> & { onClick?: () => void }; children: Resolved[] }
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
const find = (nodes: Resolved[], match: (n: Host) => boolean): Host[] =>
  nodes.flatMap((n) => (typeof n === 'string' ? [] : [...(match(n) ? [n] : []), ...find(n.children, match)]))

// recorded keeps a render's tree in run, as decisionInboxRendering.test.tsx's
// own does, and returns it.
function recorded(run: { last: Resolved[] }, tree: Resolved[]): Resolved[] {
  run.last = tree
  return tree
}

function MergeDriver({ item, run }: { item: DecisionInboxItem; run: { last: Resolved[] } }) {
  const [clicked, setClicked] = useState(false)
  const tree = recorded(run, resolve(<DecisionInboxRow item={item} canMerge={true} lead />))
  if (!clicked) {
    const merge = find(tree, (n) => n.tag === 'button' && textOf(n) === 'Merge')
    if (merge.length !== 1 || merge[0]!.props.onClick === undefined) throw new Error('no single Merge button to click')
    merge[0]!.props.onClick()
    setClicked(true)
  }
  return null
}

/** refusedMerge clicks Merge on a ready row whose merge settled with error, and returns the alert under the buttons, as text, a line per child. */
function refusedMerge(error: unknown): string[] {
  settledMutation = { error }
  const run = { last: [] as Resolved[] }
  render(<MergeDriver item={prItem()} run={run} />)
  const alerts = find(run.last, (n) => n.props.role === 'alert')
  if (alerts.length !== 1) throw new Error(`expected one alert, found ${alerts.length}`)
  return alerts[0]!.children.map(textOf)
}

describe('MergeButton -- a refused Merge lists what remains under the buttons', () => {
  it('lists each criterion the 409 carries, a line each', () => {
    expect(refusedMerge(new ApiError(409, ERROR, { error: ERROR, unmetCriteria: LIST }))).toEqual(['Not merged. What remains:', CHANGES, FINDING, CI_PENDING])
  })

  it('shows the error text for a 409 without the list', () => {
    expect(refusedMerge(new ApiError(409, ERROR, { error: ERROR }))).toEqual([ERROR])
  })
})
