// railPlacement.ts -- where the Session view's rail goes (§12.2 item 1;
// mockups decision 70; a default, docs/DECISIONS.md): beside the centre
// column while keeping it leaves that column at least 760 px wide, and under
// a third entry of the reading switch, Details, whenever it would not; the
// sessions list is kept on both sides of that width, and hidden only under
// the 981 px breakpoint every view uses. The rule is the centre column's,
// so it is measured on the view itself, never read from the window: the
// view's grid is as wide as the page leaves it, and the list as wide as it
// is drawn (none once the breakpoint hides it).
import { useCallback, useRef, useState } from 'react'

/** The narrowest centre column the rail may leave beside it (mockups decisions 67 and 70). */
export const CENTRE_MIN_PX = 760

/** The rail's track in the view's grid (session.css's `.app`, mockups decision 70). */
export const RAIL_PX = 272

/** railUnderDetails says whether keeping the rail would leave the centre column under CENTRE_MIN_PX, the view's grid gridWidth wide and its list listWidth. */
export function railUnderDetails(gridWidth: number, listWidth: number): boolean {
  return gridWidth - listWidth - RAIL_PX < CENTRE_MIN_PX
}

/** What the measure reads of the view: its grid's width and its list's, as drawn. */
export interface MeasuredView {
  getBoundingClientRect(): { width: number }
  querySelector(selector: string): { getBoundingClientRect(): { width: number } } | null
}

/** The sessions list inside the view's grid. */
export const LIST_SELECTOR = ':scope > .sidebar'

/**
 * measureRailPlacement reads the view's grid and its list as they are drawn
 * and says whether the rail goes under Details; null while the grid is not
 * laid out (zero wide: not on screen yet), when nothing moves.
 */
export function measureRailPlacement(view: MeasuredView): boolean | null {
  const gridWidth = view.getBoundingClientRect().width
  if (!(gridWidth > 0)) return null
  const list = view.querySelector(LIST_SELECTOR)
  const listWidth = list === null ? 0 : list.getBoundingClientRect().width
  return railUnderDetails(gridWidth, listWidth)
}

/** The few members of a ResizeObserver the view uses. */
export interface ResizeWatch {
  observe(target: Element): void
  disconnect(): void
}

export type ResizeWatchFactory = (onResize: () => void) => ResizeWatch | null

/** The browser's ResizeObserver, or none where there is none (a static render, a test). */
export const browserResizeWatch: ResizeWatchFactory = (onResize) => (typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(onResize))

/**
 * watchRailPlacement measures the view now and again whenever the grid or
 * its list changes size, telling `onChange` each measured placement; it
 * returns what stops it. A view not laid out yet tells nothing until it is.
 */
export function watchRailPlacement(view: MeasuredView & Element, onChange: (underDetails: boolean) => void, watch: ResizeWatchFactory = browserResizeWatch): () => void {
  const measure = () => {
    const placed = measureRailPlacement(view)
    if (placed !== null) onChange(placed)
  }
  measure()
  const observer = watch(measure)
  if (observer === null) return () => {}
  observer.observe(view)
  const list = view.querySelector(LIST_SELECTOR)
  if (list !== null) observer.observe(list as unknown as Element)
  return () => observer.disconnect()
}

/**
 * useRailPlacement measures the view's grid through the ref it returns: the
 * grid is measured as it is attached, before it paints, and again whenever
 * it or its list changes size; underDetails stays false until a measure says
 * otherwise, so a grid never laid out (a static render) keeps the rail
 * beside the centre column.
 */
export function useRailPlacement(watch: ResizeWatchFactory = browserResizeWatch): { ref: (el: (MeasuredView & Element) | null) => void; underDetails: boolean } {
  const [underDetails, setUnderDetails] = useState(false)
  const stop = useRef<(() => void) | null>(null)
  const ref = useCallback(
    (el: (MeasuredView & Element) | null) => {
      stop.current?.()
      stop.current = el === null ? null : watchRailPlacement(el, setUnderDetails, watch)
    },
    [watch],
  )
  return { ref, underDetails }
}
