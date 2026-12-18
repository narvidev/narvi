// sessionSearchRouter.test.ts -- the Session view's search parameters as the
// router really hands them to the view (§12.2 item 1): the route's own
// validateSearch on a router with a memory history. The router lays the
// validated search over the raw one it parsed, so a key the validator
// leaves out would keep its raw value: a reading or an event the view does
// not know reaches it as undefined, never as the raw string.
import { describe, expect, it } from 'vitest'
import { createMemoryHistory, createRootRoute, createRoute, createRouter } from '@tanstack/react-router'

// Types only: the route's createFileRoute call needs the route tree's
// FileRoutesByPath, which only the app's own program includes otherwise.
import type {} from '../../routeTree.gen'
import { Route } from '../../routes/session/$sessionId'
import type { SessionSearch } from '../readingState'

async function searchAt(href: string): Promise<Record<string, unknown>> {
  const validateSearch = Route.options.validateSearch as (search: Record<string, unknown>) => SessionSearch
  const root = createRootRoute()
  const session = createRoute({ getParentRoute: () => root, path: '/session/$sessionId', validateSearch })
  const router = createRouter({ routeTree: root.addChildren([session]), history: createMemoryHistory({ initialEntries: [href] }) })
  // The matches the router builds for the location, each with the search
  // its route's validateSearch laid over the raw one.
  const match = router.matchRoutes(router.parseLocation(router.history.location)).find((m) => m.routeId === '/session/$sessionId')
  if (match === undefined) throw new Error(`no session match at ${href}`)
  return match.search as Record<string, unknown>
}

describe("the route's search, through the router", () => {
  // MUTATION TEST: leave the rejected keys out of validateSessionSearch's
  // answer (rather than naming them undefined) and re-run -- the router
  // keeps ?reading=foo and ?event=<script> as they came.
  it('drops a reading and an event the view does not know', async () => {
    const search = await searchAt('/session/s1?reading=foo&event=%3Cscript%3E')
    expect(search.reading).toBeUndefined()
    expect(search.event).toBeUndefined()
  })

  it('keeps a known reading and a well-formed anchor', async () => {
    expect(await searchAt('/session/s1?reading=timeline&event=step-44')).toMatchObject({ reading: 'timeline', event: 'step-44' })
    expect(await searchAt('/session/s1?reading=details')).toMatchObject({ reading: 'details' })
  })

  it('drops the event alone when the reading is known', async () => {
    const search = await searchAt('/session/s1?reading=summary&event=turn-')
    expect(search.reading).toBe('summary')
    expect(search.event).toBeUndefined()
  })
})
