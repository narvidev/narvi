// localTime.test.ts: a local timestamp reads as toLocaleString and
// toLocaleTimeString write it, its date and its time each kept whole
// (decision 66): no plain space inside either, the separator between the
// two left a break.
import { describe, expect, it } from 'vitest'

import { formatLocalDateTime, formatLocalTime } from '../localTime'

const plainSpaces = (s: string) => s.split(' ').length - 1

describe('formatLocalDateTime', () => {
  it.each(['2026-12-17T13:30:53Z', '2026-01-02T00:05:09Z', '2026-07-15T23:59:59Z'])('reads %s as toLocaleString does, with one break left, between the date and the time', (iso) => {
    const out = formatLocalDateTime(iso)
    expect(out.replace(/ /g, ' ')).toBe(new Date(iso).toLocaleString())
    expect(plainSpaces(out)).toBe(1)
  })

  it('reads an invalid instant as toLocaleString does', () => {
    expect(formatLocalDateTime('not a date')).toBe(new Date('not a date').toLocaleString())
  })
})

describe('formatLocalTime', () => {
  it.each(['2026-12-17T13:30:53Z', '2026-12-17T00:05:09Z'])('reads %s as toLocaleTimeString does, with no break at all', (iso) => {
    const out = formatLocalTime(iso)
    expect(out.replace(/ /g, ' ')).toBe(new Date(iso).toLocaleTimeString())
    expect(plainSpaces(out)).toBe(0)
  })
})
