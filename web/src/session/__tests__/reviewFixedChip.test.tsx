import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import type { ReviewReadoutFinding } from '@narvi/contracts/rest-dtos'

import { FindingCard } from '../CodeReviewView'

// Technical plan §22.1.2: the Code review view's finding card passes the
// readout's fixedHeadSha to its status chip, so a finding a later whole
// review confirmed fixed reads "fixed at" that review's short head.
function render(finding: ReviewReadoutFinding): string {
  return renderToStaticMarkup(
    <QueryClientProvider client={new QueryClient()}>
      <FindingCard finding={finding} canAct={false} sessionId="s1" />
    </QueryClientProvider>,
  )
}

function confirmedFinding(overrides: Partial<ReviewReadoutFinding> = {}): ReviewReadoutFinding {
  return {
    identityHash: 'h1',
    sentinelKind: null,
    severity: 'high',
    filePath: 'internal/webhooks/routes.go',
    line: 10,
    description: 'A delivery with no signature header is treated as unsigned.',
    suggestedFix: null,
    status: 'fixed',
    rebuttalText: null,
    startLine: 10,
    endLine: 10,
    source: null,
    additionCheck: null,
    standing: 'resolved',
    fixedHeadSha: '9f3c2a1b7e5d4c6a8b0e2f4a6c8e0a2c4e6a8c0e',
    ...overrides,
  }
}

describe('the finding card of a confirmed fix', () => {
  it('reads fixed at the short head the readout sent', () => {
    expect(render(confirmedFinding())).toContain('fixed at 9f3c2a1')
  })

  it('reads fixed alone when the readout sent no head', () => {
    const html = render(confirmedFinding({ fixedHeadSha: null }))
    expect(html).toContain('fixed')
    expect(html).not.toContain('fixed at')
  })
})
