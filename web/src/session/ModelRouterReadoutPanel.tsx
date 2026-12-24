// ModelRouterReadoutPanel.tsx -- what the model router decided under one
// version, and what another would have (technical plan §50.6, §50.7;
// mockups.html decision 86): one sentence first, then one drawing per
// question. Counts only: the server sends no request's text and no session's
// id. Every role reads it; saving the suggested factors is an
// administrator's, and saves a version that activates nothing.
//
// What the server does not have is said, never drawn: the picks' cost, and
// whether the second version would agree better with the labels.
import { useState, type ReactNode } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'

import type { CreateModelRouterVersionRequest, ModelRouter, ModelRouterReadout, ModelRouterVersion } from '@narvi/contracts/rest-dtos'

import { createModelRouterVersion, getModelRouterReadout } from '../api/endpoints'
import { modelRouterQueryKeys } from '../api/queryKeys'
import {
  activeVersion,
  decidedByLevel,
  grouped,
  labelTally,
  mergedPicks,
  modelAt,
  notComparable,
  raterSays,
  ratingTime,
  readoutSentences,
  reasonGroups,
  replaySentences,
  sourceNote,
  times,
  unrated,
  withSuggestedFactors,
} from './modelRouterFormat'
import { Note, RouterRefusal, SavedVersion } from './ModelRouterParts'
import { formatUsd } from './money'
import { ROUTER_LEVELS, type RouterLevel } from './routerFormat'
import { LocalDateTime } from './Timestamp'

const DAY_MS = 86_400_000
/** The windows offered beside the server's own, the longest it counts. */
const SHORTER_WINDOWS = [14, 7, 1] as const

/** Each level in a few words, where its full meaning does not fit. */
const LEVEL_SHORT: Readonly<Record<RouterLevel, string>> = { XS: 'a question', S: 'a small change', M: 'a feature, with tests', L: 'across packages, risky', XL: 'a redesign' }

const lastDays = (days: number) => `last ${days} day${days === 1 ? '' : 's'}`

export function ModelRouterReadoutPanel({ router, isAdmin }: { router: ModelRouter; isAdmin: boolean }) {
  const [versionId, setVersionId] = useState<string | null>(null)
  const [compareId, setCompareId] = useState<string | null>(null)
  const [days, setDays] = useState<number | null>(null)
  const active = activeVersion(router)
  const version = router.versions.find((v) => v.id === versionId) ?? active
  const compared = version !== null && compareId !== version.id ? compareId : null
  const query = useQuery({
    queryKey: modelRouterQueryKeys.readout(version?.id ?? null, compared, days),
    queryFn: ({ signal }) => getModelRouterReadout({ parameters: version?.id, compare: compared ?? undefined, since: days === null ? undefined : new Date(Date.now() - days * DAY_MS).toISOString() }, signal),
    enabled: version !== null,
  })
  return (
    <div className="panel rpanel rread">
      <h4>{router.mode === 'enforcing' ? 'What it did' : 'What it would do'}</h4>
      <p className="ph">
        counts only, never a request&rsquo;s text · every role reads it
        {query.data !== undefined && (
          <>
            {' '}
            · since <LocalDateTime value={query.data.since} />
          </>
        )}
      </p>
      {router.versions.length > 0 && (
        <div className="agfilters">
          <label>
            Version{' '}
            <select className="sel-select" value={version?.id ?? ''} onChange={(e) => setVersionId(e.target.value === '' ? null : e.target.value)}>
              {version === null && <option value="">none active</option>}
              {router.versions.map((v) => (
                <option key={v.id} value={v.id}>
                  {v.version}
                  {v.id === router.activeVersionId ? ' · active' : ''}
                </option>
              ))}
            </select>
          </label>
          <label>
            Compared with{' '}
            <select className="sel-select" value={compared ?? ''} disabled={version === null} onChange={(e) => setCompareId(e.target.value === '' ? null : e.target.value)}>
              <option value="">none</option>
              {router.versions
                .filter((v) => v.id !== version?.id)
                .map((v) => (
                  <option key={v.id} value={v.id}>
                    {v.version}
                  </option>
                ))}
            </select>
          </label>
          <label>
            Since{' '}
            <select className="sel-select" value={days ?? ''} disabled={version === null} onChange={(e) => setDays(e.target.value === '' ? null : Number(e.target.value))}>
              <option value="">{query.data === undefined ? 'as far back as it reads' : lastDays(query.data.windowDays)}</option>
              {SHORTER_WINDOWS.map((d) => (
                <option key={d} value={d}>
                  {lastDays(d)}
                </option>
              ))}
            </select>
          </label>
        </div>
      )}
      {version === null ? (
        <Note head="Nothing to read yet.">No version is active.{router.versions.length > 0 && ' Activate one, or pick a saved version above to read what it decided.'}</Note>
      ) : query.isPending ? (
        <p className="rail-empty">Loading the readout…</p>
      ) : query.data === undefined ? (
        <Note head="Couldn’t load the readout.">
          The router goes on deciding and recording.{' '}
          <button type="button" className="linklike" onClick={() => void query.refetch()}>
            Try again
          </button>
        </Note>
      ) : query.data.compare !== null ? (
        <Comparison readout={query.data} version={version} />
      ) : (
        <Readout readout={query.data} version={version} router={router} isAdmin={isAdmin} onCompare={setCompareId} />
      )}
    </div>
  )
}

function LeftOut({ readout }: { readout: ModelRouterReadout }) {
  if (!readout.truncated) return null
  return (
    <Note head="Older sessions are left out.">
      More were decided under this version in this time than the readout reads: every count below is over the newest {grouped(readout.sessions.total)}.
    </Note>
  )
}

/** Bars is one bar per row, its length against the longest of the group. */
function Bars({ rows, max, quiet = false }: { rows: { key: string; label: ReactNode; count: number }[]; max: number; quiet?: boolean }) {
  return (
    <div className="hbars">
      {rows.map((r) => (
        <div className="hbar" key={r.key}>
          <span className="hl">{r.label}</span>
          <span className="track">
            <span className={quiet ? 'fill nr' : 'fill'} style={{ width: `${max === 0 ? 0 : (r.count / max) * 100}%` }} />
          </span>
          <span className="hv">{grouped(r.count)}</span>
        </div>
      ))}
    </div>
  )
}

function Tile({ head, big, note }: { head: string; big: string; note: string }) {
  return (
    <div className="tile">
      <span className="tl">{head}</span>
      <span className="big">{big}</span>
      <span className="delta">{note}</span>
    </div>
  )
}

/** Readout is one version read. Exported for render tests. */
export function Readout({ readout, version, router, isAdmin, onCompare }: { readout: ModelRouterReadout; version: ModelRouterVersion; router: ModelRouter; isAdmin: boolean; onCompare: (versionId: string) => void }) {
  const sentences = readoutSentences(readout, { mode: router.mode, changedAt: router.modeChange?.changedAt ?? null, versionActive: version.id === router.activeVersionId })
  if (readout.sessions.total === 0) {
    return (
      <>
        <p className="rlead">{sentences.lead}</p>
        <p className="rtext">{sentences.more}</p>
      </>
    )
  }
  const { routed, notRouted, unknown } = reasonGroups(readout.sessions.byReason)
  const longest = Math.max(...[...routed.rows, ...notRouted.rows, ...unknown.rows].map((r) => r.count), 0)
  const rated = ROUTER_LEVELS.reduce((n, l) => n + readout.ratedByLevel[l], 0)
  const tally = labelTally(readout.labels.byLevel)
  const { withPick, ranPick } = readout.turns
  const { ratings, sessions } = readout
  const time = ratingTime(ratings)
  const rows = (group: typeof routed) => group.rows.map((r) => ({ key: r.label, ...r }))
  return (
    <>
      <LeftOut readout={readout} />
      <p className="rlead">{sentences.lead}</p>
      <p className="rtext">{sentences.more}</p>
      <div className="kpis">
        <Tile head="Routed" big={grouped(routed.total)} note={`of ${grouped(sessions.total)} sessions considered${sessions.undecided > 0 ? `, ${grouped(sessions.undecided)} still being rated` : ''}`} />
        <Tile head="Right level" big={readout.labels.count === 0 ? 'not known' : `${grouped(tally.right)} of ${grouped(readout.labels.count)}`} note={readout.labels.count === 0 ? 'no session is labelled yet' : 'labelled by an administrator'} />
        <Tile head="Another model" big={`${grouped(withPick - ranPick)} of ${grouped(withPick)}`} note="turns whose pick is not what they ran" />
        <Tile head="No usable rating" big={grouped(unrated(readout))} note={`taken at level ${version.parameters.noRatingLevel}`} />
      </div>
      <div className="cards2">
        <section className="rs">
          <h5>Which sessions it routed</h5>
          <p className="rk">Routed · {grouped(routed.total)}</p>
          <Bars rows={rows(routed)} max={longest} />
          {notRouted.total > 0 && (
            <>
              <p className="rk">Not routed, run as today · {grouped(notRouted.total)}</p>
              <Bars rows={rows(notRouted)} max={longest} quiet />
            </>
          )}
          {unknown.total > 0 && (
            <>
              <p className="rk">For a reason this page does not know · {grouped(unknown.total)}</p>
              <Bars rows={rows(unknown)} max={longest} quiet />
            </>
          )}
        </section>
        <section className="rs">
          <h5>How hard it found the work</h5>
          <p className="rk">The {grouped(rated)} rated in time, by level</p>
          <Bars
            rows={ROUTER_LEVELS.map((l) => ({
              key: l,
              label: (
                <>
                  <b>{l}</b> {LEVEL_SHORT[l]}
                </>
              ),
              count: readout.ratedByLevel[l],
            }))}
            max={Math.max(...ROUTER_LEVELS.map((l) => readout.ratedByLevel[l]))}
          />
          <h5>The rating calls</h5>
          <dl className="ikv">
            <div>
              <dt>answered</dt>
              <dd>
                {grouped(ratings.answered)}
                {ratings.answeredLate > 0 && `, ${grouped(ratings.answeredLate)} of them too late to count`}
              </dd>
            </div>
            <div>
              <dt>failed</dt>
              <dd>{grouped(ratings.failed)}</dd>
            </div>
            {time !== null && (
              <div>
                <dt>time</dt>
                <dd>{time}</dd>
              </div>
            )}
            <div>
              <dt>cost</dt>
              <dd>
                {formatUsd(ratings.costUsd)} in all, paid by the deployment, in no session&rsquo;s spend
                {ratings.unpricedCalls > 0 && `; ${grouped(ratings.unpricedCalls)} call${ratings.unpricedCalls === 1 ? '' : 's'} with no price left out`}
              </dd>
            </div>
          </dl>
        </section>
        <LabelGrid readout={readout} />
        <section className="rs">
          <h5>What it picked</h5>
          <table className="agt rpk">
            <thead>
              <tr>
                <th>Model · effort</th>
                <th>sessions</th>
              </tr>
            </thead>
            <tbody>
              {readout.picks.map((p) => (
                <tr key={JSON.stringify([p.model, p.effort, p.source])}>
                  <td>
                    <span className="ao">{modelAt(p.model, p.effort)}</span>
                    <span className="ak">{sourceNote(p.source)}</span>
                  </td>
                  <td className="agc" data-l="sessions">
                    {grouped(p.count)}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          <p className="rn">
            What these picks would have cost:{' '}
            {readout.estimatedPickCost.usd !== null ? (
              formatUsd(readout.estimatedPickCost.usd)
            ) : (
              <>
                <b>not measured</b>. No turn&rsquo;s tokens are recorded yet to price them.
              </>
            )}
          </p>
        </section>
      </div>
      <Suggestion readout={readout} version={version} router={router} isAdmin={isAdmin} onCompare={onCompare} />
    </>
  )
}

/** LabelGrid sets the level the router took against the one an administrator gave: right on the diagonal, too easy right of it, too hard left. */
function LabelGrid({ readout }: { readout: ModelRouterReadout }) {
  const { right, tooEasy, tooHard } = labelTally(readout.labels.byLevel)
  const count = (level: RouterLevel, label: RouterLevel) => readout.labels.byLevel.find((c) => c.level === level && c.label === label)?.count ?? 0
  return (
    <section className="rs">
      <h5>Was the level right?</h5>
      {readout.labels.count === 0 ? (
        <p className="rtext">Not known: no session is labelled yet.</p>
      ) : (
        <>
          <table className="lgrid">
            <caption>how hard an administrator says it was</caption>
            <thead>
              <tr>
                <th scope="col">router</th>
                {ROUTER_LEVELS.map((l) => (
                  <th key={l} scope="col">
                    {l}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {ROUTER_LEVELS.map((level) => (
                <tr key={level}>
                  <th scope="row">{level}</th>
                  {ROUTER_LEVELS.map((label) => {
                    const n = count(level, label)
                    return (
                      <td key={label} className={[level === label ? 'dg' : '', n === 0 ? 'z' : ''].join(' ').trim() || undefined}>
                        {n === 0 ? '·' : grouped(n)}
                      </td>
                    )
                  })}
                </tr>
              ))}
            </tbody>
          </table>
          <ul className="rkey">
            <li>
              <b>{grouped(right)} right</b>, on the outlined diagonal
            </li>
            <li>
              <b>{grouped(tooEasy)} too easy</b>, right of it: the work was harder than the router said
            </li>
            <li>
              <b>{grouped(tooHard)} too hard</b>, left of it: the work was easier than the router said
            </li>
          </ul>
        </>
      )}
      <p className="rn">An administrator labels a session from its chip, in the Session view.</p>
    </section>
  )
}

/** Suggestion is the factors the labels suggest, and saving them as a version: the one read, its factors replaced. */
function Suggestion({ readout, version, router, isAdmin, onCompare }: { readout: ModelRouterReadout; version: ModelRouterVersion; router: ModelRouter; isAdmin: boolean; onCompare: (versionId: string) => void }) {
  const queryClient = useQueryClient()
  const [savedId, setSavedId] = useState<string | null>(null)
  const { suggestion } = readout
  const factors = suggestion.factors
  const save = useMutation({
    mutationFn: (request: CreateModelRouterVersionRequest) => createModelRouterVersion(request),
    onSuccess: (created) => {
      queryClient.setQueryData<ModelRouter>(modelRouterQueryKeys.detail(), (r) => (r === undefined || r.versions.some((v) => v.id === created.id) ? r : { ...r, versions: [created, ...r.versions] }))
      void queryClient.invalidateQueries({ queryKey: modelRouterQueryKeys.detail() })
      setSavedId(created.id)
    },
  })
  const saved = router.versions.find((v) => v.id === savedId && v.id !== router.activeVersionId)
  if (factors === null) return null
  const now = version.parameters.calibration
  return (
    <section className="rs">
      <h5>What the labels suggest</h5>
      <p className="rtext">
        A factor corrects a rater that says a level too often or too rarely: under 1 makes the level less likely, over 1 more likely. These come from {grouped(suggestion.labels)} labelled session{suggestion.labels === 1 ? '' : 's'} this rater
        rated, under any version; about 80 is a useful start.
      </p>
      {suggestion.truncated && <Note head="Older labels are left out.">These factors read the newest {grouped(suggestion.labels)}.</Note>}
      <table className="agt rft">
        <thead>
          <tr>
            <th>Level</th>
            <th>Labels</th>
            <th className="tx">The rater says it</th>
            <th>Now</th>
            <th>Suggested</th>
          </tr>
        </thead>
        <tbody>
          {ROUTER_LEVELS.map((l) => (
            <tr key={l}>
              <td>
                <b>{l}</b>
              </td>
              <td data-l="labels">{grouped(suggestion.labelsByLevel[l])}</td>
              <td className="wide tx" data-l="the rater says it">
                {raterSays(factors[l], suggestion.labelsByLevel[l])}
              </td>
              <td data-l="now">{now === null ? 'none' : times(now[l])}</td>
              <td className="agc" data-l="suggested">
                {times(factors[l])}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {isAdmin && saved === undefined && (
        <div className="btnrow">
          <button type="button" className="btn" disabled={save.isPending} onClick={() => save.mutate(withSuggestedFactors(version.parameters, factors, suggestion.labels))}>
            {save.isPending ? 'Saving…' : 'Use these factors'}
          </button>
          <span className="rn">saves a new version, {version.version} with these factors, and activates nothing</span>
        </div>
      )}
      {save.isError && <RouterRefusal error={save.error} />}
      {saved !== undefined && (
        <SavedVersion version={saved} router={router}>
          <button type="button" className="btn" onClick={() => onCompare(saved.id)}>
            Compare the two
          </button>
        </SavedVersion>
      )}
    </section>
  )
}

/** Comparison is a second version replayed over the first one's sessions, or why it cannot be. Exported for render tests. */
export function Comparison({ readout, version }: { readout: ModelRouterReadout; version: ModelRouterVersion }) {
  const replay = readout.compare
  if (replay === null) return null
  if (!replay.comparable) return <Note head="These two cannot be compared.">{notComparable(replay.notComparable)}</Note>
  if (replay.sessions === 0) return <p className="rlead">No session has been routed under {version.version} in this time, so there is nothing to decide again.</p>
  const decided = decidedByLevel(readout, version.parameters.noRatingLevel)
  const { lead, more } = replaySentences(replay, decided)
  const longest = Math.max(...ROUTER_LEVELS.flatMap((l) => [decided[l], replay.levels[l]]))
  const none = unrated(readout)
  return (
    <>
      <LeftOut readout={readout} />
      <p className="rlead">{lead}</p>
      <p className="rtext">{more}</p>
      <div className="cards2">
        <section className="rs">
          <h5>Levels</h5>
          <div className="legend">
            <span>
              <i className="s-a" />
              as decided, {version.version}
            </span>
            <span>
              <i className="s-b" />
              decided again, {replay.version.version}
            </span>
          </div>
          <div className="hbars two">
            {ROUTER_LEVELS.map((l) => (
              <div className="hbar" key={l}>
                <span className="hl">
                  <b>{l}</b>
                </span>
                <span className="track">
                  <span className="fill s-a" style={{ width: `${(decided[l] / longest) * 100}%` }} />
                  <span className="fill nr" style={{ width: `${(replay.levels[l] / longest) * 100}%` }} />
                </span>
                <span className="hv">
                  {grouped(decided[l])}
                  <br />
                  {grouped(replay.levels[l])}
                </span>
              </div>
            ))}
          </div>
          {none > 0 && (
            <p className="rn">
              Both count the {grouped(none)} session{none === 1 ? '' : 's'} without a usable rating, each at the level its version sets for that.
            </p>
          )}
        </section>
        <section className="rs">
          <h5>Picks</h5>
          <table className="agt rpk">
            <thead>
              <tr>
                <th>Model · effort</th>
                <th>as decided</th>
                <th>again</th>
              </tr>
            </thead>
            <tbody>
              {mergedPicks(readout.picks, replay.picks).map((p) => (
                <tr key={p.key}>
                  <td>
                    <span className="ao">{p.model}</span>
                    <span className="ak">{p.source}</span>
                  </td>
                  <td className="agc" data-l="as decided">
                    {grouped(p.decided)}
                  </td>
                  <td className="agc" data-l="again">
                    {grouped(p.again)}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      </div>
      <p className="rn">Whether {replay.version.version} would agree better with the labels is not shown: the server counts labels against the levels sessions were decided at, never against a replay.</p>
    </>
  )
}
