// Timestamp.tsx -- a timestamp kept whole by markup (decision 66: a date or a
// time is never broken inside itself): its date and its time each in a span
// that does not wrap (.nw), the separator between them left a break, so a
// narrow column may put the time under its date. The text is the
// formatter's own, character for character, so a timestamp a person copies
// carries no invisible character.
import { formatDateTime } from './settingsFormat'

// Whole renders text as date, separator and time when text is exactly that,
// and as one unbroken span otherwise (an invalid instant, a locale that
// writes the time first).
function Whole({ text, date, time }: { text: string; date: string; time: string }) {
  const timeAt = text.length - time.length
  if (date === '' || time === '' || !text.startsWith(date) || !text.endsWith(time) || timeAt < date.length) return <span className="nw">{text}</span>
  return (
    <>
      <span className="nw">{date}</span>
      {text.slice(date.length, timeAt)}
      <span className="nw">{time}</span>
    </>
  )
}

/** LocalDateTime renders an instant as toLocaleString writes it, its date and its time each kept whole. */
export function LocalDateTime({ value }: { value: string | number | Date }) {
  const d = new Date(value)
  return <Whole text={d.toLocaleString()} date={d.toLocaleDateString()} time={d.toLocaleTimeString()} />
}

/** LocalTime renders an instant as toLocaleTimeString writes it, kept whole. */
export function LocalTime({ value }: { value: string | number | Date }) {
  return <span className="nw">{new Date(value).toLocaleTimeString()}</span>
}

/** IsoDateTime renders an ISO timestamp as formatDateTime writes it, its date and its time each kept whole. */
export function IsoDateTime({ value }: { value: string }) {
  const text = formatDateTime(value)
  const space = text.indexOf(' ')
  if (space < 0) return <span className="nw">{text}</span>
  return <Whole text={text} date={text.slice(0, space)} time={text.slice(space + 1)} />
}
