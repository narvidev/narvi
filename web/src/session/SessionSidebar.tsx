// SessionSidebar.tsx -- decision 1 ("Statuses that tell the truth") +
// decision 31 ("The source stays attached to the session"): the session
// workspace's own left rail (mockups.html's own `.sidebar` in the Session
// view) -- status chips, session-source icons, the My sessions/All
// creator filter (§12.2 item 1: "'My sessions' = created or joined /
// 'All sessions'; no 'Team' option"), and the boot's progression as a
// row's bar (decision 2). Every row is drawn by sessionRowView
// (sessionStatus.ts), the header's chip over the row's status read
// (§12.2 item 1): the open session's row over the Session view's own
// read (openRead, openRowView), its bar from that answer's sandbox status,
// read again at each turn's end and after its suggestedDelaySeconds; every
// other row over the activity GET /api/sessions serves with it
// (Session.activity, §43.20) and the list's sandbox status, as of the
// list's last read, every 15 s. No row reads Session.status. A row's meta
// line is two groups that wrap as the mockups draw them: the chip and the
// time, then the source and the repository.
import { useState } from 'react'
import { Link, useParams } from '@tanstack/react-router'
import { useQuery } from '@tanstack/react-query'

import { listSessions } from '../api/endpoints'
import { sessionListQueryKeys } from '../api/queryKeys'
import { listedStatusRead, openRowView, sessionRowView, type ViewStatusRead } from './sessionStatus'
import { formatRelativeTime } from './relativeTime'
import { SourceIcon } from './SourceIcon'

type Filter = 'mine' | 'all'

export function SessionSidebar({ openRead = null }: { /** The open session's status read, the header's own (§12.2 item 1); null when no session is open. */ openRead?: ViewStatusRead | null } = {}) {
  const [filter, setFilter] = useState<Filter>('mine')
  const params = useParams({ strict: false })
  const activeSessionId = params.sessionId

  const query = useQuery({
    queryKey: sessionListQueryKeys.list(filter),
    queryFn: ({ signal }) => listSessions(filter, signal),
    // The list is a background-refreshed convenience, not this Step's own
    // live-update mechanism (a session's OWN open view gets live updates
    // via the WS pipeline, useSessionStream) -- refetch on an interval
    // generous enough to notice another session finishing/booting without
    // hammering the endpoint on every render.
    refetchInterval: 15_000,
  })

  return (
    <nav className="sidebar" aria-label="Sessions">
      <div className="side-head">
        <button type="button" className="newbtn" disabled title="Not available yet">
          New session
        </button>
      </div>
      <div className="side-label">
        Sessions
        <select
          className="sel sidebar-filter"
          aria-label="Filter sessions"
          value={filter}
          onChange={(e) => setFilter(e.target.value === 'all' ? 'all' : 'mine')}
        >
          <option value="mine">My sessions</option>
          <option value="all">All sessions</option>
        </select>
      </div>

      {query.isPending && (
        <p className="sidebar-notice" aria-live="polite">
          Loading sessions…
        </p>
      )}
      {query.isError && (
        <p className="sidebar-notice" role="alert">
          Couldn't load sessions.{' '}
          <button type="button" className="fold" onClick={() => void query.refetch()}>
            Retry
          </button>
        </p>
      )}
      {query.isSuccess && query.data.sessions.length === 0 && <p className="sidebar-notice">No sessions yet.</p>}

      {query.isSuccess &&
        query.data.sessions.map((session) => {
          const { chip, boot } = session.id === activeSessionId && openRead !== null ? openRowView(openRead) : sessionRowView(listedStatusRead(session), session.sandboxStatus)
          const primaryRepo = session.repos[0]
          return (
            <Link
              key={session.id}
              to="/session/$sessionId"
              params={{ sessionId: session.id }}
              className={`sess${session.id === activeSessionId ? ' active' : ''}`}
            >
              <span className="t">{session.title ?? '(untitled session)'}</span>
              <span className="m">
                <span className="mg">
                  <span className={`chip ${chip.tone}`}>
                    <span className="dot" />
                    {chip.label}
                  </span>
                  <span>{formatRelativeTime(session.updatedAt)}</span>
                </span>
                <span className="mg">
                  <SourceIcon source={session.spawnSource} />
                  <span className="rp">{primaryRepo ? primaryRepo.name : ''}</span>
                </span>
              </span>
              {boot !== null && (
                <div className="boot-mini" role="progressbar" aria-label="Sandbox boot" title={`Sandbox boot: stage ${boot.index} of ${boot.total}`} aria-valuenow={boot.index} aria-valuemin={0} aria-valuemax={boot.total}>
                  <i style={{ width: `${Math.round((boot.index / boot.total) * 100)}%` }} />
                </div>
              )}
            </Link>
          )
        })}
    </nav>
  )
}
