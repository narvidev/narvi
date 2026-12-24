// RouterChip.tsx -- what the model router decided for this session
// (technical plan §50.7; mockups.html decision 87): a chip that closes the
// Session view's header line, for every reader of the session, and the
// detail it opens under the header. What both say is routerFormat.ts's.
//
// The decision comes with the session and the turns' records with the turns
// read, both of which the route already holds; opening the detail reads one
// more thing, the version's limits (GET /api/model-router), and says so when
// it could not. An administrator, and only one, also labels a session whose
// rater stated a distribution. The server stays the authority: a refusal is
// shown as it wrote it, and the label on record stays pressed.
//
// Model ids, a version's name and the server's words render as React text,
// never markup.
import { useEffect, useId, useRef, useState, type KeyboardEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'

import type { Session, SessionRoutingDecision } from '@narvi/contracts/rest-dtos'

import { getModelRouter, labelModelRouterSession } from '../api/endpoints'
import { ApiError } from '../api/http'
import { modelRouterQueryKeys, sessionQueryKeys } from '../api/queryKeys'
import { ROUTER_LEVELS, routerChip, routerDetail, type RoutedTurns, type RouterChipView, type RouterLevel } from './routerFormat'
import { truncateForDisplay } from './textSafety'

const MAX_FIELD_CHARS = 300

/** RouterChip renders nothing for a session the router did not route. key it by the session: an open detail never outlives the session it is about. */
export function RouterChip({ sessionId, routing, turns, isAdmin }: { sessionId: string; routing: SessionRoutingDecision | null | undefined; turns: RoutedTurns; isAdmin: boolean }) {
  const view = routerChip(routing, turns)
  if (!routing || view === null) return null
  if (view.kind === 'rating') {
    return (
      <span className="chip neutral">
        <span className="dot" />
        Router · rating the request
      </span>
    )
  }
  return <DecidedChip sessionId={sessionId} routing={routing} view={view} turns={turns} isAdmin={isAdmin} />
}

function DecidedChip({ sessionId, routing, view, turns, isAdmin }: { sessionId: string; routing: SessionRoutingDecision; view: Extract<RouterChipView, { kind: 'decided' }>; turns: RoutedTurns; isAdmin: boolean }) {
  const [open, setOpen] = useState(false)
  const id = useId()
  const chip = useRef<HTMLButtonElement>(null)
  const detail = useRef<HTMLElement>(null)
  useEffect(() => {
    if (open) detail.current?.focus()
  }, [open])
  const close = () => {
    setOpen(false)
    chip.current?.focus()
  }
  const onKeyDown = (e: KeyboardEvent) => {
    if (open && e.key === 'Escape') close()
  }
  return (
    <>
      <button ref={chip} type="button" className={`chip rchip ${view.tone}`} aria-expanded={open} aria-controls={open ? id : undefined} onClick={() => (open ? close() : setOpen(true))} onKeyDown={onKeyDown}>
        <span className="dot" />
        {view.head}
        {view.offPick !== null && <span>· {view.offPick}</span>}
        {view.model !== null && <span className="rm">· {view.model}</span>}
      </button>
      {open && (
        <section ref={detail} id={id} className="dialog rpop" tabIndex={-1} aria-label="What the model router decided" onKeyDown={onKeyDown}>
          <RouterDetailBody sessionId={sessionId} routing={routing} turns={turns} isAdmin={isAdmin} onClose={close} />
        </section>
      )}
    </>
  )
}

/** RouterDetailBody is the detail's content. Exported for render tests. */
export function RouterDetailBody({ sessionId, routing, turns, isAdmin, onClose }: { sessionId: string; routing: SessionRoutingDecision; turns: RoutedTurns; isAdmin: boolean; onClose: () => void }) {
  const router = useQuery({ queryKey: modelRouterQueryKeys.detail(), queryFn: ({ signal }) => getModelRouter(signal) })
  const thresholds = router.data?.versions.find((v) => v.version === routing.parametersVersion)?.parameters.thresholds ?? null
  const limitsUnread = thresholds === null && !router.isPending && routing.calibrated !== null
  const detail = routerDetail(routing, turns, thresholds)
  return (
    <>
      <div className="dlg-head">
        <b>{detail.title}</b>
        <span className="spacer" />
        <button type="button" className="btn sm" onClick={onClose}>
          Close
        </button>
      </div>
      <p className="rwhy">{detail.why}</p>
      {detail.chances !== null && (
        <div className="rsec">
          <h5 className="lbl">How hard it looked</h5>
          <div className="rdist" role="img" aria-label={`Chance of each level: ${detail.chances.map((c) => `${c.level} ${c.words}`).join(', ')}`}>
            {detail.chances.map((c) => (
              <div key={c.level} className={`rd5${c.on ? ' on' : ''}`}>
                <b>{c.level}</b>
                <span className="track">
                  <i style={{ width: `${Math.max(1, Math.min(100, c.p * 100))}%` }} />
                </span>
                <span>{c.words}</span>
              </div>
            ))}
          </div>
          {detail.harder !== null && <p className="rn">{detail.harder}</p>}
        </div>
      )}
      <dl className="ikv">
        {detail.rows.map((row, i) => (
          <div key={`${i} ${row.term}`}>
            <dt>{row.term}</dt>
            <dd>
              {row.lines.map((line) => (
                <span key={line}>{line}</span>
              ))}
            </dd>
          </div>
        ))}
        {routing.parametersVersion !== null && (
          <div>
            <dt>version</dt>
            <dd>
              <span className="num">{routing.parametersVersion}</span>
              {limitsUnread && <span className="rn">couldn&rsquo;t read its limits</span>}
            </dd>
          </div>
        )}
      </dl>
      {isAdmin && routing.rated ? (
        <SessionLabel sessionId={sessionId} routing={routing} />
      ) : (
        routing.label !== null && <p className="rn">Labelled {routing.label} by an administrator.</p>
      )}
    </>
  )
}

/** SessionLabel is an administrator's say on how hard the work truly was. It changes no turn. */
function SessionLabel({ sessionId, routing }: { sessionId: string; routing: SessionRoutingDecision }) {
  const queryClient = useQueryClient()
  const detailKey = sessionQueryKeys.detail(sessionId)
  const save = useMutation({
    mutationFn: (level: RouterLevel) => labelModelRouterSession(sessionId, { level }),
    // The answer is the decision with its label: a read of the session
    // already in flight would put the older one back over it.
    onSuccess: async (decision) => {
      await queryClient.cancelQueries({ queryKey: detailKey, exact: true })
      queryClient.setQueryData<Session>(detailKey, (session) => (session === undefined ? session : { ...session, routing: decision }))
      void queryClient.invalidateQueries({ queryKey: modelRouterQueryKeys.readouts() })
    },
    // A request with no answer may have been written: the session says.
    onError: () => void queryClient.invalidateQueries({ queryKey: detailKey, exact: true }),
  })
  const pressed = save.isPending ? save.variables : routing.label
  const failed = save.isError && save.variables !== routing.label ? save.error : null
  const refusal = failed instanceof ApiError && failed.status < 500 ? truncateForDisplay(failed.message, MAX_FIELD_CHARS) : null
  const note = 'Your label changes no turn. It tells the readout whether the router was right.'
  return (
    <div className="rsec">
      <h5 className="lbl">
        How hard was it really? <span className="raw">admin only</span>
      </h5>
      <span className="themeseg" role="group" aria-label="Your label">
        {ROUTER_LEVELS.map((level) => (
          <button
            key={level}
            type="button"
            aria-pressed={pressed === level}
            onClick={() => {
              if (!save.isPending && level !== routing.label) save.mutate(level)
            }}
          >
            {level}
          </button>
        ))}
      </span>
      <p className="rn" role="status">
        {save.isPending ? `Saving ${save.variables}…` : failed === null && routing.label !== null ? `Saved. ${note}` : failed === null && routing.reason === 'rating_late' ? 'Its rating still came, so it can be labelled.' : note}
      </p>
      {failed !== null && (
        <p className="rerr" role="alert">
          {refusal ?? `Couldn’t save the label. ${routing.label === null ? 'None is on record.' : `${routing.label} is still the one on record.`}`}
        </p>
      )}
    </div>
  )
}
