import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import type { ReviewReadoutFinding } from '@narvi/contracts/rest-dtos'

import { FindingCard, FindingsAppendix } from '../CodeReviewView'
import { askedRepairScope, defectClassLabel, endOfPath } from '../reviewFormat'

// Technical plan §26.1, mockups decision 83: what the Code review view says
// of a finding's repair -- its defect class beside its location, the search
// of a pattern, and a rethink with why the server asks for it.
function finding(overrides: Partial<ReviewReadoutFinding> = {}): ReviewReadoutFinding {
  return {
    identityHash: 'b0b1b2b3b4b5b6b7',
    sentinelKind: null,
    severity: 'medium',
    filePath: 'internal/webhooks/verify.go',
    line: 58,
    description: 'The timestamp tolerance accepts any past value.',
    suggestedFix: null,
    status: 'open',
    rebuttalText: null,
    startLine: 58,
    endLine: 58,
    source: 'primary',
    additionCheck: null,
    standing: 'blocking',
    defectClass: 'input_validation',
    repairScope: 'local',
    reportedRepairScope: 'local',
    ...overrides,
  }
}

const EARLIER = finding({ identityHash: 'a0a1a2a3a4a5a6a7', filePath: 'internal/webhooks/routes.go', status: 'fixed', standing: 'resolved', fixedHeadSha: '7c41e9a2b85d03f6' })
const ESCALATED = { repairScope: 'rethink', rethinkAfter: { identityHash: EARLIER.identityHash, headSha: '7c41e9a2b85d03f6' } } as const

/** The card's text, tags dropped and entities read, with code spans marked. */
function text(node: React.ReactNode): string {
  return renderToStaticMarkup(<QueryClientProvider client={new QueryClient()}>{node}</QueryClientProvider>)
    .replace(/<\/?code>/g, '`')
    .replace(/<\/(p|span|div)>/g, '\n')
    .replace(/<[^>]*>/g, '')
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&#x27;/g, "'")
    .replace(/&quot;/g, '"')
    .replace(/&amp;/g, '&')
}

const card = (f: ReviewReadoutFinding, earlier?: ReviewReadoutFinding) => text(<FindingCard finding={f} earlier={earlier} canAct={false} sessionId="s1" />)
const lines = (out: string) => out.split('\n').map((l) => l.trim())

describe("a finding's repair on its card", () => {
  it('names the class beside the location, and nothing more for a local fix', () => {
    const out = card(finding())
    expect(lines(out)).toContain('internal/webhooks/verify.go:58 · input validation')
    expect(out).not.toMatch(/rethink|[Rr]epair/)
  })

  it('names no class when the server sent none', () => {
    expect(lines(card(finding({ defectClass: undefined, repairScope: undefined, reportedRepairScope: undefined })))).toContain('internal/webhooks/verify.go:58')
  })

  it("shows a pattern's search as it was written", () => {
    const out = card(finding({ repairScope: 'pattern', reportedRepairScope: 'pattern', repairLocator: "rg -n '<-done' internal" }))
    expect(lines(out)).toContain("Repair every place the same cause shows: `rg -n '<-done' internal`")
    expect(lines(out)).not.toContain('rethink')
  })

  it("shows the reviewer's own rethink with its chip, naming no earlier finding", () => {
    const out = card(finding({ repairScope: 'rethink', reportedRepairScope: 'rethink' }))
    expect(lines(out)).toContain('rethink')
    expect(lines(out)).toContain('Repair: rethink the approach, not this place.')
  })

  it.each([
    ['local', {}, 'at `7c41e9a`; the review said local.'],
    ['pattern', { reportedRepairScope: 'pattern', repairLocator: 'verifyTimestamp' }, 'at `7c41e9a`; the review said pattern: `verifyTimestamp`'],
    ['nothing', { reportedRepairScope: undefined }, 'at `7c41e9a`.'],
    ['local, the head not recorded', { rethinkAfter: { identityHash: EARLIER.identityHash, headSha: null } }, '(head not recorded); the review said local.'],
  ] as const)('says why the server asks for a rethink when the review said %s', (_, overrides, end) => {
    const out = card(finding({ ...ESCALATED, ...overrides }), EARLIER)
    expect(lines(out)).toContain('rethink')
    expect(lines(out)).toContain(`Repair: rethink the approach, not this place. Its class, input validation, came back after finding \`a0a1a2a3a4a5\` (\`internal/webhooks/routes.go\`) was fixed ${end}`)
  })

  it("keeps the end of a long path, which names the earlier finding's file", () => {
    const path = `${'d'.repeat(600)}/verify.go`
    expect(card(finding(ESCALATED), { ...EARLIER, filePath: path })).toContain(`(\`…${path.slice(-160)}\`) was fixed`)
  })

  it('takes the earlier finding from the readout, whichever list each is in', () => {
    const unverified = { source: 'counter_review', additionCheck: 'not_run' } as const
    for (const earlier of [EARLIER, { ...EARLIER, ...unverified }]) {
      for (const f of [finding(ESCALATED), finding({ ...ESCALATED, ...unverified })]) {
        const out = text(<FindingsAppendix findings={[earlier, f]} canAct={false} sessionId="s1" defaultOpen />)
        expect(out).toContain('came back after finding `a0a1a2a3a4a5` (`internal/webhooks/routes.go`) was fixed')
      }
    }
    expect(text(<FindingsAppendix findings={[finding(ESCALATED)]} canAct={false} sessionId="s1" defaultOpen />)).toContain('came back after finding `a0a1a2a3a4a5` was fixed')
  })

  // The server answers the scope: a web build never raises it on its own.
  it("reads the server's scope, not why it was asked", () => {
    for (const repairScope of ['local', 'pattern'] as const) {
      expect(card(finding({ ...ESCALATED, repairScope }), EARLIER)).not.toMatch(/rethink|came back/)
    }
  })

  it('asks nothing of a finding that is fixed or dismissed, and keeps its class', () => {
    for (const settled of [
      { status: 'fixed', standing: 'resolved' },
      { status: 'rebutted', standing: 'dismissed' },
      { status: 'rebutted', standing: 'optional', severity: 'low' },
    ] as const) {
      const out = card(finding({ ...ESCALATED, ...settled }), EARLIER)
      expect(out).not.toMatch(/rethink|came back/)
      expect(out).toContain('· input validation')
    }
  })

  it('shows a class and a scope this build does not know as they arrive, and hostile text as text', () => {
    const hostile = '<img src=x onerror=alert(1)>'
    const f = finding({ repairLocator: hostile, repairScope: 'pattern', reportedRepairScope: 'pattern', defectClass: 'supply_chain' as never })
    expect(card(f)).toContain('· supply_chain')
    const html = renderToStaticMarkup(
      <QueryClientProvider client={new QueryClient()}>
        <FindingCard finding={f} earlier={undefined} canAct={false} sessionId="s1" />
      </QueryClientProvider>,
    )
    expect(html).not.toContain('<img')
    expect(html).toContain('<code>&lt;img src=x onerror=alert(1)&gt;</code>')
    expect(lines(card(finding({ repairScope: 'module' as never })))).toContain('Repair: module.')
  })
})

describe('askedRepairScope', () => {
  it.each([
    ['blocking', 'open', 'rethink', 'rethink'],
    ['could_not_read', 'open', 'pattern', 'pattern'],
    ['optional', 'open', 'pattern', 'pattern'],
    ['blocking', 'open', 'local', null],
    ['blocking', 'open', undefined, null],
    ['resolved', 'fix_open', 'rethink', null],
    ['dismissed', 'rebutted', 'rethink', null],
    ['optional', 'rebutted', 'rethink', null],
    ['suggestion', 'rebutted', 'pattern', null],
    [undefined, 'open', 'rethink', 'rethink'],
    [undefined, 'fixed', 'rethink', null],
  ])('standing %s, status %s, scope %s: %s', (standing, status, repairScope, want) => {
    expect(askedRepairScope({ standing, status, repairScope })).toBe(want)
  })
})

describe('endOfPath', () => {
  it("shows a path of 160 characters whole, and a longer one's end", () => {
    const path = `${'é😀'.repeat(75)}/verify.go`
    expect(endOfPath(path)).toBe(path)
    expect(endOfPath(`ab${path}`)).toBe(`…${path}`)
  })
})

describe('defectClassLabel', () => {
  it("names the eight classes in the posted comment's words", () => {
    const classes = ['input_validation', 'error_path', 'concurrency_ordering', 'authorization_identity', 'resource_bounds', 'data_integrity', 'contract_compatibility', 'test_only']
    expect(classes.map(defectClassLabel)).toEqual(['input validation', 'error path', 'concurrency and ordering', 'authorization and identity', 'resource bounds', 'data integrity', 'contract and compatibility', 'test only'])
  })
})
