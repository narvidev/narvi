// railPlacement.test.ts -- where the rail goes (§12.2 item 1; mockups
// decision 70; a default, docs/DECISIONS.md): under Details whenever keeping
// it would leave the centre column under 760 px, measured on the view's
// grid and its list as drawn, never read from the window.
import { afterEach, describe, expect, it } from 'vitest'

import { CENTRE_MIN_PX, measureRailPlacement, RAIL_PX, railUnderDetails, watchRailPlacement, type MeasuredView, type ResizeWatchFactory } from '../railPlacement'

const host = globalThis as { innerWidth?: number; window?: object }

afterEach(() => {
  delete host.innerWidth
  delete host.window
})

/** A view's grid gridWidth wide with its list listWidth wide (null: no list drawn), both changeable. */
function view(gridWidth: number, listWidth: number | null): MeasuredView & Element & { grid: number; list: number | null } {
  const v = {
    grid: gridWidth,
    list: listWidth,
    getBoundingClientRect: () => ({ width: v.grid }),
    querySelector: (selector: string) => (selector === ':scope > .sidebar' && v.list !== null ? { getBoundingClientRect: () => ({ width: v.list ?? 0 }) } : null),
  }
  return v as unknown as MeasuredView & Element & { grid: number; list: number | null }
}

describe('the 760 px rule, on the centre column', () => {
  it('is the list, a centre column of 760 px and the rail: 1300 px of grid with the 268 px list', () => {
    expect(268 + CENTRE_MIN_PX + RAIL_PX).toBe(1300)
  })

  // MUTATION TEST: compare with <= instead of < and re-run -- the rail
  // leaves at exactly 760 px of centre column.
  it.each([
    [1440, 268, false],
    [1300, 268, false],
    [1299, 268, true],
    [1280, 268, true],
    [1032, 0, false],
    [1031, 0, true],
    [390, 0, true],
  ])('a %i px grid with a %i px list: under Details %s', (grid, list, under) => {
    expect(railUnderDetails(grid, list)).toBe(under)
    expect(measureRailPlacement(view(grid, list === 0 ? null : list))).toBe(under)
  })

  // MUTATION TEST: read the window's innerWidth in measureRailPlacement and
  // re-run -- a 1440 px window holding a 1250 px grid keeps the rail.
  it("measures the grid, not the window: a 1440 px window whose page leaves the view 1250 px puts the rail under Details, and the reverse keeps it", () => {
    host.innerWidth = 1440
    host.window = { innerWidth: 1440 }
    expect(measureRailPlacement(view(1250, 268))).toBe(true)
    host.innerWidth = 1100
    host.window = { innerWidth: 1100 }
    expect(measureRailPlacement(view(1340, 268))).toBe(false)
  })

  it('measures the list as drawn: hidden under the breakpoint, it takes no width', () => {
    expect(measureRailPlacement(view(1100, null))).toBe(false)
    expect(measureRailPlacement(view(1100, 268))).toBe(true)
  })

  it('moves nothing while the grid is not laid out', () => {
    expect(measureRailPlacement(view(0, 268))).toBeNull()
  })
})

describe('watchRailPlacement: again whenever the grid or its list changes size', () => {
  it('measures at once, then at each resize, watching both, and stops', () => {
    const v = view(1440, 268)
    const watched: unknown[] = []
    let fire = () => {}
    let disconnected = false
    const watch: ResizeWatchFactory = (onResize) => {
      fire = onResize
      return { observe: (t) => void watched.push(t), disconnect: () => void (disconnected = true) }
    }
    const seen: boolean[] = []
    const stop = watchRailPlacement(v, (u) => seen.push(u), watch)
    expect(seen).toEqual([false])
    expect(watched).toHaveLength(2)
    v.grid = 1280
    fire()
    v.grid = 1300
    fire()
    expect(seen).toEqual([false, true, false])
    stop()
    expect(disconnected).toBe(true)
  })

  it('measures once where the browser has no ResizeObserver', () => {
    const seen: boolean[] = []
    watchRailPlacement(view(1280, 268), (u) => seen.push(u), () => null)()
    expect(seen).toEqual([true])
  })
})
