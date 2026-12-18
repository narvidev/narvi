// A pull-request row whose dismissed findings hold it (technical plan
// §26.1, mockups decision 80): its line names them, its Merge is offered
// on the server's own answer (dismissedMergeable), and Merge opens a
// confirmation listing each dismissed finding -- its file, its text, the
// rebuttal and who made it -- whose one button merges naming every one.
// Without a DOM, a Driver renders the row by calling its components
// inline, as decisionInboxMergeRefusal.test.tsx's does, and useMutation
// runs its mutationFn on mutate, so the request the click sends is read.
import { isValidElement, useState, type ReactElement, type ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactQuery from '@tanstack/react-query'

import type { DecisionInboxItem, DismissedFinding, MergeCriterion, MergePullRequestRequest } from '@narvi/contracts/rest-dtos'

import { ApiError } from '../../api/http'
import { decisionInboxQueryKeys } from '../../api/queryKeys'
import { DecisionInboxRow } from '../DecisionInboxView'

const sent: MergePullRequestRequest[] = []
// settledError, when set, is the error every useMutation in a render answers
// with: the merge's POST refused.
let settledError: unknown = null

vi.mock('../../api/endpoints', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../api/endpoints')>()
  return {
    ...actual,
    mergePullRequest: (body: MergePullRequestRequest) => {
      sent.push(body)
      return new Promise(() => undefined)
    },
  }
})

vi.mock('@tanstack/react-query', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactQuery>()
  return {
    ...actual,
    useMutation: ((options: { mutationFn: () => unknown; onError?: (error: unknown) => void }) => ({
      mutate: () => {
        void options.mutationFn()
        if (settledError !== null) options.onError?.(settledError)
      },
      isPending: false,
      isError: settledError !== null,
      error: settledError,
    })) as unknown as typeof actual.useMutation,
  }
})

afterEach(() => {
  sent.length = 0
  settledError = null
})

const XSS_IMG = '<img src=x onerror=alert(1)>'
const DISMISSED = 'this pull request has a dismissed review finding the merge does not name'

function dismissed(identityHash: string, overrides: Partial<DismissedFinding> = {}): DismissedFinding {
  return {
    identityHash,
    filePath: `internal/auth/${identityHash}.go`,
    description: `Logs the refresh token (${identityHash}).`,
    rebuttalText: 'The value is redacted before this call.',
    rebuttedBy: '00000000-0000-0000-0000-000000000001',
    rebuttedByName: 'Ana Ruiz',
    ...overrides,
  }
}

function prItem(overrides: Partial<DecisionInboxItem> = {}): DecisionInboxItem {
  return {
    kind: 'needs_review',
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
    unmetCriteria: [{ criterion: 'dismissed_findings', kind: 'needs_person', subject: null, reason: DISMISSED, waived: false } as MergeCriterion],
    dismissedFindings: [dismissed('h1'), dismissed('h2', { rebuttalText: null, rebuttedBy: null, rebuttedByName: null })],
    dismissedMergeable: true,
    ...overrides,
  }
}

function render(node: ReactNode): string {
  return renderToStaticMarkup(<QueryClientProvider client={new QueryClient()}>{node}</QueryClientProvider>)
}

// The Driver: its first render clicks Merge through the button's own
// onClick; React renders it again, confirming.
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

function ConfirmDriver({ item, run }: { item: DecisionInboxItem; run: { last: Resolved[] } }) {
  const [clicked, setClicked] = useState(false)
  const tree = resolve(<DecisionInboxRow item={item} canMerge={true} lead />)
  run.last = tree
  if (!clicked) {
    const merge = find(tree, (n) => n.tag === 'button' && textOf(n) === 'Merge')
    if (merge.length !== 1 || merge[0]!.props.onClick === undefined) throw new Error('no single Merge button to click')
    merge[0]!.props.onClick()
    setClicked(true)
  }
  return null
}

function confirming(item: DecisionInboxItem, client: QueryClient = new QueryClient()): Resolved[] {
  const run = { last: [] as Resolved[] }
  renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <ConfirmDriver item={item} run={run} />
    </QueryClientProvider>,
  )
  return run.last
}

describe('a row held by its dismissed findings', () => {
  it("names them on the row's line and offers Merge on the server's answer", () => {
    const html = render(<DecisionInboxRow item={prItem()} canMerge={true} />)
    expect(html).toContain(`<span title="${DISMISSED}">2 dismissed findings</span>`)
    expect(html).toContain('>Merge</button>')
  })

  it('offers no Merge when the server says naming them is not enough', () => {
    const html = render(<DecisionInboxRow item={prItem({ dismissedMergeable: false })} canMerge={true} />)
    expect(html).not.toContain('>Merge</button>')
    expect(render(<DecisionInboxRow item={prItem({ dismissedMergeable: null })} canMerge={true} />)).not.toContain('>Merge</button>')
  })

  it('opens a confirmation listing each dismissed finding, its rebuttal and its author, with one button', () => {
    const tree = confirming(prItem())
    const dialog = find(tree, (n) => n.tag === 'div' && n.props.role === 'dialog')
    expect(dialog).toHaveLength(1)
    const items = find(dialog, (n) => n.tag === 'li').map(textOf)
    expect(items).toEqual([
      'internal/auth/h1.go Logs the refresh token (h1).rebutted by Ana Ruiz: The value is redacted before this call.',
      'internal/auth/h2.go Logs the refresh token (h2).rebutted by an unrecorded author',
    ])
    const buttons = find(dialog, (n) => n.tag === 'button').map(textOf)
    expect(buttons).toEqual(['Cancel', 'Merge with these 2 findings dismissed'])
    const head = find(dialog, (n) => n.props.className === 'dlg-head')
    expect(find(head, (n) => n.props.className === 'chip warn').map(textOf)).toEqual(['auto-merge held'])
    expect(find(tree, (n) => n.tag === 'button' && textOf(n) === 'Confirm merge')).toHaveLength(0)
  })

  it("names every dismissed finding's hash on the click, and none on an ordinary row", () => {
    const tree = confirming(prItem())
    const confirm = find(tree, (n) => n.tag === 'button' && textOf(n) === 'Merge with these 2 findings dismissed')
    confirm[0]!.props.onClick?.()
    expect(sent).toEqual([{ repoFullName: 'acme/widgets', prNumber: 100, dismissedFindings: ['h1', 'h2'] }])

    sent.length = 0
    const ready = prItem({ kind: 'ready_to_merge', unmetCriteria: [], dismissedFindings: null, dismissedMergeable: null })
    const plain = find(confirming(ready), (n) => n.tag === 'button' && textOf(n) === 'Confirm merge')
    plain[0]!.props.onClick?.()
    expect(sent).toEqual([{ repoFullName: 'acme/widgets', prNumber: 100 }])
  })

  it('says one finding in the singular', () => {
    const one = confirming(prItem({ dismissedFindings: [dismissed('h1')] }))
    expect(find(one, (n) => n.tag === 'button').map(textOf)).toContain('Merge with this finding dismissed')
  })

  it("keeps every server string as text: a path, a finding, a rebuttal, a name", () => {
    const hostile = prItem({ dismissedFindings: [dismissed('h1', { filePath: XSS_IMG, description: XSS_IMG, rebuttalText: XSS_IMG, rebuttedByName: XSS_IMG })] })
    const tree = confirming(hostile)
    expect(find(tree, (n) => n.tag === 'img')).toHaveLength(0)
    expect(find(tree, (n) => n.props.dangerouslySetInnerHTML !== undefined)).toHaveLength(0)
    expect(find(tree, (n) => n.tag === 'li').map(textOf)[0]).toBe(`${XSS_IMG} ${XSS_IMG}rebutted by ${XSS_IMG}: ${XSS_IMG}`)
  })
})

describe('a refused confirmation', () => {
  it('lists, inside the confirmation, every criterion the 409 names, and re-reads the inbox', () => {
    const still = 'this pull request has a dismissed review finding the merge does not name'
    settledError = new ApiError(409, `this pull request does not meet the merge criteria: ${still}`, {
      error: `this pull request does not meet the merge criteria: ${still}`,
      unmetCriteria: [{ criterion: 'dismissed_findings', kind: 'needs_person', subject: null, reason: still, waived: false }],
    })
    const client = new QueryClient()
    const invalidated = vi.spyOn(client, 'invalidateQueries')
    const tree = confirming(prItem(), client)
    const dialog = find(tree, (n) => n.tag === 'div' && n.props.role === 'dialog')
    const alert = find(dialog, (n) => n.props.role === 'alert').map(textOf)
    expect(alert).toEqual([`Not merged. What remains:${still}`])

    // The refused click re-reads the inbox, so a finding rebutted meanwhile
    // reaches the row and the next confirmation names it.
    find(dialog, (n) => n.tag === 'button' && textOf(n) === 'Merge with these 2 findings dismissed')[0]!.props.onClick?.()
    expect(invalidated).toHaveBeenCalledWith({ queryKey: decisionInboxQueryKeys.list() })
  })
})
