// anchorFocus.ts -- landing on an element of the Session view's readings
// (§12.2 item 1; mockups decision 69): a Summary line's link opens the
// Timeline on its event with the focus on it, and Back to the summary, or
// the browser's back button, returns the focus to the line it left. A
// landing happens once per element asked: the reading is scrolled to it
// when it is drawn, and never again while it stays asked, so a live event
// arriving while the reader is on an anchored event moves nothing.
import { useEffect, useRef } from 'react'

/** What a landing needs of an element: focus without a scroll of its own, then the one scroll. */
export interface FocusTarget {
  focus(options?: { preventScroll?: boolean }): void
  scrollIntoView(options?: { block?: 'start' | 'center' | 'end' | 'nearest' }): void
}

/** What a landing needs of the document. */
export interface FocusDocument {
  getElementById(id: string): FocusTarget | null
}

/** The browser's document, or none in a static render. */
export function browserDocument(): FocusDocument | undefined {
  return typeof document === 'undefined' ? undefined : (document as unknown as FocusDocument)
}

/** landOn scrolls the element with this id into the middle of its reading and puts the focus on it; false when it is not drawn. */
export function landOn(doc: FocusDocument | undefined, id: string): boolean {
  const el = doc?.getElementById(id) ?? null
  if (el === null) return false
  el.scrollIntoView({ block: 'center' })
  el.focus({ preventScroll: true })
  return true
}

/**
 * useLandOnce lands on the element `id` once it is drawn, and once only:
 * it tries after each render until it lands (the history may still be
 * loading), then never again for the same id, whatever arrives after. A new
 * id lands anew; null lands nowhere.
 */
export function useLandOnce(id: string | null, doc: () => FocusDocument | undefined = browserDocument): void {
  const landed = useRef<string | null>(null)
  useEffect(() => {
    if (id === null) {
      landed.current = null
      return
    }
    if (landed.current === id) return
    if (landOn(doc(), id)) landed.current = id
  })
}
