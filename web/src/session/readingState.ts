// readingState.ts -- which reading the Session view shows (§12.2 item 1;
// mockups decisions 69 and 70): the Summary, by default, or the Timeline,
// one gesture away, and Details, the rail's content, when the rail does not
// fit beside the centre column (railPlacement.ts). The reading and an
// anchored event are named in the route's search parameters, so a link opens
// the Timeline on its event and the browser's back button returns to the
// Summary's line; the reader's choice of Summary or Timeline is remembered
// in this browser (a default, docs/DECISIONS.md), Details never, since it
// exists only at some widths.

/** A reading of the Session view. */
export type Reading = 'summary' | 'timeline' | 'details'

/** The readings a reader's choice is remembered as: Details is a width's, never a choice kept. */
export type RememberedReading = 'summary' | 'timeline'

/** The route's search parameters: the reading, and the anchored event (an element of the Timeline, by its id). */
export interface SessionSearch {
  reading?: Reading | undefined
  event?: string | undefined
}

/** The localStorage key the reader's choice is kept under, per browser. */
export const READING_STORAGE_KEY = 'narvi:session-reading'

/** The Timeline's anchors: a turn, a step and a call, each by the id its element carries (Timeline.tsx). */
const ANCHOR = /^(turn|step|call)-[A-Za-z0-9_.:-]{1,200}$/

export function isAnchor(value: unknown): value is string {
  return typeof value === 'string' && ANCHOR.test(value)
}

export function isReading(value: unknown): value is Reading {
  return value === 'summary' || value === 'timeline' || value === 'details'
}

/**
 * validateSessionSearch keeps a known reading and a well-formed anchor, and
 * drops anything else. It names both keys, a rejected value as undefined:
 * the router lays the validated search over the raw one it parsed
 * (router-core's `{ ...parentSearch, ...strictSearch }`), so a key left out
 * would keep its raw value.
 */
export function validateSessionSearch(search: Record<string, unknown>): SessionSearch {
  return { reading: isReading(search.reading) ? search.reading : undefined, event: isAnchor(search.event) ? search.event : undefined }
}

/** storedReading is the reader's remembered choice in this browser: the Summary when none is kept or storage cannot be read. */
export function storedReading(storage: Pick<Storage, 'getItem'> | undefined): RememberedReading {
  try {
    return storage?.getItem(READING_STORAGE_KEY) === 'timeline' ? 'timeline' : 'summary'
  } catch {
    return 'summary'
  }
}

/** rememberReading keeps the reader's choice in this browser; storage that cannot be written keeps it for this page only. */
export function rememberReading(storage: Pick<Storage, 'setItem'> | undefined, reading: RememberedReading): void {
  try {
    storage?.setItem(READING_STORAGE_KEY, reading)
  } catch {
    // Storage unavailable: the choice lasts until the page is left.
  }
}

/**
 * shownReading is the reading the view shows: the one the URL names, else
 * the remembered one; Details only while the rail's content is under it
 * (detailsOffered), the remembered reading otherwise.
 */
export function shownReading(search: SessionSearch, remembered: RememberedReading, detailsOffered: boolean): Reading {
  const asked = isReading(search.reading) ? search.reading : remembered
  if (asked === 'details' && !detailsOffered) return remembered
  return asked
}

/**
 * lineNavigation is what a Summary line's link does to the route's search
 * parameters: it first rewrites the Summary's own entry to name the line
 * (`replace`), so the browser's back button returns to it, then opens the
 * Timeline on the line's event (`push`): a link sets both the reading and
 * the event.
 */
export function lineNavigation(anchor: string): { replace: SessionSearch; push: SessionSearch } {
  return { replace: { reading: 'summary', event: anchor }, push: { reading: 'timeline', event: anchor } }
}

/** What Back to the summary does: the browser's own step back, when the Timeline was opened from that line, else the Summary named with the line, in place of the Timeline's entry. */
export type BackStep = { kind: 'history_back' } | { kind: 'replace'; search: SessionSearch }

/** backStep says how Back to the summary returns to the line of the anchored event: the step back when the reader came from that line, the Summary with the line otherwise (a link opened in a new tab, a reload). */
export function backStep(anchored: string, cameFromLine: string | null): BackStep {
  return cameFromLine === anchored ? { kind: 'history_back' } : { kind: 'replace', search: { reading: 'summary', event: anchored } }
}

/**
 * switchStep is what choosing a reading in the switch does: on the Timeline
 * anchored on an event, choosing the Summary is Back to the summary (the
 * step back when the reader came from that line, so no entry is left
 * behind; the Summary on that line otherwise); any other choice names the
 * reading in place of the current entry.
 */
export function switchStep(next: Reading, anchored: string | null, cameFromLine: string | null): BackStep {
  if (next === 'summary' && anchored !== null) return backStep(anchored, cameFromLine)
  return { kind: 'replace', search: { reading: next } }
}

/** The browser's localStorage, or undefined where there is none (a test, a sandboxed frame). */
export function browserStorage(): Storage | undefined {
  try {
    return typeof window === 'undefined' ? undefined : window.localStorage
  } catch {
    return undefined
  }
}
