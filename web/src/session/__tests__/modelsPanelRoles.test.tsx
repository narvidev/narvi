// modelsPanelRoles.test.tsx -- every role reads the models added in
// Settings; only an administrator is offered the "Add a model" form and the
// row actions (technical plan §45.3: administrators only add and change a
// model, authz.ActionManageAddedModels). Anyone else reads, in their place,
// that the server enforces it; and only an administrator's screen asks the
// members list, which only an administrator may read.
import { createElement, type ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'
import type * as ReactQuery from '@tanstack/react-query'

import { addedModelQueryKeys, memberQueryKeys } from '../../api/queryKeys'
import { ModelsPanel } from '../ModelsPanel'
import { READ_ONLY_NOTICE } from '../modelsFormat'
import { ADMIN_ID, NOW_MS, OTHER_ADMIN_ID, addedModel, awaitingConfirmation } from './fixtures/addedModel'

// A probe's session link is a TanStack Router <Link>, which a static render
// cannot build without a router: it renders as a bare anchor.
vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  return { ...actual, Link: ({ children }: { children?: ReactNode }) => createElement('a', null, children) }
})

// The options of every useQuery call, to see which reads a role's screen asks.
const hooks = vi.hoisted(() => ({ queries: [] as { queryKey?: readonly unknown[]; enabled?: unknown }[] }))

vi.mock('@tanstack/react-query', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactQuery>()
  const useQuery = ((...args: Parameters<typeof actual.useQuery>) => {
    hooks.queries.push(args[0] as { queryKey?: readonly unknown[]; enabled?: unknown })
    return actual.useQuery(...args)
  }) as typeof actual.useQuery
  return { ...actual, useQuery }
})

function render(role: string | undefined): string {
  hooks.queries.length = 0
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(addedModelQueryKeys.list(), { models: [addedModel(), awaitingConfirmation(OTHER_ADMIN_ID)] })
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <ModelsPanel role={role} userId={ADMIN_ID} nowMs={NOW_MS} />
    </QueryClientProvider>,
  )
}

const WRITES = ['Add a model', 'Add model', '>Edit</button>', '>Confirm prices</button>', '>Probe again</button>', '>Retire</button>', '>Restore</button>', '>Pick default</button>']

describe('ModelsPanel -- by role', () => {
  it('an administrator is offered the form and the row actions, and no read-only line', () => {
    const html = render('admin')
    for (const control of ['Add a model', 'Add model', '>Edit</button>', '>Confirm prices</button>', '>Probe again</button>', '>Retire</button>']) expect(html).toContain(control)
    expect(html).not.toContain(READ_ONLY_NOTICE)
  })

  for (const role of ['maintainer', 'member', 'viewer', undefined]) {
    it(`a ${role ?? 'not yet known'} role reads the table, and in place of every control, that the server enforces it`, () => {
      const html = render(role)
      expect(html).toContain('anthropic/claude-next-1')
      expect(html).toContain('awaiting confirmation')
      expect(html).toContain(READ_ONLY_NOTICE)
      for (const control of WRITES) expect(html).not.toContain(control)
    })
  }

  it('asks the members list on an administrator screen alone', () => {
    const membersRead = () => hooks.queries.find((q) => JSON.stringify(q.queryKey) === JSON.stringify(memberQueryKeys.list()))
    render('admin')
    expect(membersRead()?.enabled).toBe(true)
    render('maintainer')
    expect(membersRead()?.enabled).toBe(false)
  })
})
