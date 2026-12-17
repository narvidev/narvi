// localTime.ts -- an instant in the reader's own locale and time zone,
// written as toLocaleString and toLocaleTimeString write it, with every
// space inside the date and inside the time made a no-break space: a date or
// a time is never broken inside itself (decision 66). The separator between
// the date and the time stays a break opportunity, so a narrow column may
// put the time under its date. An invalid instant reads as toLocaleString
// reads it ("Invalid Date").

const NBSP = '\u00a0'

// joinWhole joins the formatted parts, turning each space of a literal
// (a plain one, or the narrow no-break space some engines put before AM and
// PM, which toLocaleString writes as a plain one) into a no-break space of a
// plain space's width, except in the literal just before the time's first
// part when a date precedes it.
function joinWhole(parts: Intl.DateTimeFormatPart[]): string {
  const timeStart = parts.findIndex((p) => p.type === 'hour' || p.type === 'minute' || p.type === 'second' || p.type === 'dayPeriod')
  return parts.map((p, i) => (p.type === 'literal' && !(timeStart > 0 && i === timeStart - 1) ? p.value.replace(/[ \u202f]/g, NBSP) : p.value)).join('')
}

/** formatLocalDateTime is Date.prototype.toLocaleString with the date and the time each kept whole. */
export function formatLocalDateTime(value: string | number | Date): string {
  const d = new Date(value)
  if (Number.isNaN(d.getTime())) return d.toLocaleString()
  return joinWhole(new Intl.DateTimeFormat(undefined, { year: 'numeric', month: 'numeric', day: 'numeric', hour: 'numeric', minute: 'numeric', second: 'numeric' }).formatToParts(d))
}

/** formatLocalTime is Date.prototype.toLocaleTimeString with the time kept whole. */
export function formatLocalTime(value: string | number | Date): string {
  const d = new Date(value)
  if (Number.isNaN(d.getTime())) return d.toLocaleTimeString()
  return joinWhole(new Intl.DateTimeFormat(undefined, { hour: 'numeric', minute: 'numeric', second: 'numeric' }).formatToParts(d))
}
