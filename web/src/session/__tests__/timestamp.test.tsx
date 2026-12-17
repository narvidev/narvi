// timestamp.test.tsx: a timestamp is kept whole by markup, never by a
// character in its text (decision 66): its date and its time are each a span
// that does not wrap, its text is the formatter's own, character for
// character, and nothing invisible is added for a person to copy.
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'

import { formatDateTime } from '../settingsFormat'
import { IsoDateTime, LocalDateTime, LocalTime } from '../Timestamp'

const textOf = (html: string) => html.replace(/<[^>]*>/g, '')
const INVISIBLE = /[ ⁠ ​﻿]/

describe('LocalDateTime', () => {
  it.each(['2026-12-17T13:30:53Z', '2026-01-02T00:05:09Z', '2026-07-15T23:59:59Z'])('renders %s as toLocaleString writes it, its date and its time each a whole span', (iso) => {
    const d = new Date(iso)
    const html = renderToStaticMarkup(<LocalDateTime value={iso} />)
    expect(textOf(html)).toBe(d.toLocaleString())
    expect(textOf(html)).not.toMatch(INVISIBLE)
    expect(html.startsWith(`<span class="nw">${d.toLocaleDateString()}</span>`)).toBe(true)
    expect(html.endsWith(`<span class="nw">${d.toLocaleTimeString()}</span>`)).toBe(true)
  })

  it('renders an invalid instant as toLocaleString does, in one span', () => {
    expect(renderToStaticMarkup(<LocalDateTime value="not a date" />)).toBe(`<span class="nw">${new Date('not a date').toLocaleString()}</span>`)
  })
})

describe('LocalTime', () => {
  it('renders toLocaleTimeString in one whole span', () => {
    expect(renderToStaticMarkup(<LocalTime value="2026-12-17T13:30:53Z" />)).toBe(`<span class="nw">${new Date('2026-12-17T13:30:53Z').toLocaleTimeString()}</span>`)
  })
})

describe('IsoDateTime', () => {
  it('renders formatDateTime, its date and its time each a whole span, a plain space between', () => {
    const html = renderToStaticMarkup(<IsoDateTime value="2026-08-20T02:03:04Z" />)
    expect(html).toBe('<span class="nw">2026-08-20</span> <span class="nw">02:03:04Z</span>')
    expect(textOf(html)).toBe(formatDateTime('2026-08-20T02:03:04Z'))
  })

  it('renders a value formatDateTime cannot read as it is, in one span', () => {
    expect(renderToStaticMarkup(<IsoDateTime value="not-a-date" />)).toBe('<span class="nw">not-a-date</span>')
  })
})
