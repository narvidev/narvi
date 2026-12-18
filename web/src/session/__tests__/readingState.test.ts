// readingState.test.ts -- which reading the Session view shows (§12.2 item
// 1; mockups decisions 69 and 70): the URL names the reading and an
// anchored event, the reader's choice is kept in this browser and read back
// after a reload, Details only while the rail's content is under it, and a
// line's link sets both the reading and the event.
import { describe, expect, it } from 'vitest'

import { backStep, lineNavigation, READING_STORAGE_KEY, rememberReading, shownReading, storedReading, validateSessionSearch } from '../readingState'

/** A browser's localStorage, as far as the reading goes: it outlives the page. */
function storage(): Storage {
  const kept = new Map<string, string>()
  return {
    getItem: (k: string) => kept.get(k) ?? null,
    setItem: (k: string, v: string) => void kept.set(k, v),
    removeItem: (k: string) => void kept.delete(k),
    clear: () => kept.clear(),
    key: () => null,
    get length() {
      return kept.size
    },
  }
}

describe('the route search parameters', () => {
  it.each([
    [{}, {}],
    [{ reading: 'timeline', event: 'step-12' }, { reading: 'timeline', event: 'step-12' }],
    [{ reading: 'details' }, { reading: 'details' }],
    [{ reading: 'summary', event: 'call-call_e1a7t02_5' }, { reading: 'summary', event: 'call-call_e1a7t02_5' }],
    [{ reading: 'everything', event: 'turn-3' }, { event: 'turn-3' }],
    [{ reading: 'timeline', event: '<script>' }, { reading: 'timeline' }],
    [{ reading: 'timeline', event: 'step-' }, { reading: 'timeline' }],
    [{ reading: 42, event: 7 }, {}],
  ])('%j reads as %j', (raw, kept) => {
    expect(validateSessionSearch(raw)).toEqual(kept)
  })
})

describe('the reading, remembered per browser', () => {
  // MUTATION TEST: make rememberReading write nothing (or storedReading
  // always answer summary) and re-run -- the reading is not kept.
  it('is the Summary by default, and the Timeline after a reload once the reader chose it', () => {
    const browser = storage()
    expect(storedReading(browser)).toBe('summary')
    expect(shownReading({}, storedReading(browser), false)).toBe('summary')
    rememberReading(browser, 'timeline')
    expect(browser.getItem(READING_STORAGE_KEY)).toBe('timeline')
    // A reload reads the browser's choice afresh.
    expect(shownReading({}, storedReading(browser), false)).toBe('timeline')
    rememberReading(browser, 'summary')
    expect(shownReading({}, storedReading(browser), false)).toBe('summary')
  })

  it('reads the Summary when storage cannot be read, and keeps going when it cannot be written', () => {
    const broken = { getItem: () => { throw new Error('denied') }, setItem: () => { throw new Error('denied') } }
    expect(storedReading(broken)).toBe('summary')
    expect(() => rememberReading(broken, 'timeline')).not.toThrow()
    expect(storedReading(undefined)).toBe('summary')
  })

  it('shows the reading the URL names over the remembered one', () => {
    expect(shownReading({ reading: 'timeline' }, 'summary', false)).toBe('timeline')
    expect(shownReading({ reading: 'summary' }, 'timeline', false)).toBe('summary')
  })

  it('shows Details only while the rail is under it, the remembered reading otherwise', () => {
    expect(shownReading({ reading: 'details' }, 'timeline', true)).toBe('details')
    expect(shownReading({ reading: 'details' }, 'timeline', false)).toBe('timeline')
    expect(shownReading({ reading: 'details' }, 'summary', false)).toBe('summary')
  })
})

describe("a line's link and Back to the summary", () => {
  it('a link names the line in the Summary entry, then opens the Timeline on its event: it sets both', () => {
    expect(lineNavigation('step-44')).toEqual({ replace: { reading: 'summary', event: 'step-44' }, push: { reading: 'timeline', event: 'step-44' } })
  })

  it('Back to the summary steps back to the line the reader came from, and otherwise opens the Summary on that line', () => {
    expect(backStep('step-44', 'step-44')).toEqual({ kind: 'history_back' })
    expect(backStep('step-44', null)).toEqual({ kind: 'replace', search: { reading: 'summary', event: 'step-44' } })
    expect(backStep('step-44', 'step-12')).toEqual({ kind: 'replace', search: { reading: 'summary', event: 'step-44' } })
  })
})
