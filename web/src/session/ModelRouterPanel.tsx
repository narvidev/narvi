// ModelRouterPanel.tsx -- Settings → Models → Model router (technical plan
// §50.7; mockups.html decisions 84 to 86): the trigger, the parameters and
// their versions, and what the router decided. What each says is
// modelRouterFormat.ts's; the form of a version and the readout are in their
// own files (ModelRouterVersionForm.tsx, ModelRouterReadoutPanel.tsx), and what they
// share in ModelRouterParts.tsx.
//
// Every role reads the page; only an administrator is offered its writes,
// each audited by the server, which stays the authority: a refusal is shown
// as it wrote it. Turning enforcing on asks first, and so does activating a
// version while it enforces, since both change what the next sessions run;
// going back to shadow or off opens a reason in its row, with no dialog in
// the way. Saving a version activates nothing.
//
// A reason, a note, an instruction and a person's name are free text, and a
// model id an administrator typed: each renders as React text, never markup.
import { useEffect, useId, useRef, useState, type KeyboardEvent } from 'react'
import { useQuery } from '@tanstack/react-query'

import type { ModelRouter, ModelRouterVersion } from '@narvi/contracts/rest-dtos'

import { getModelRouter, setModelRouterMode } from '../api/endpoints'
import { modelRouterQueryKeys } from '../api/queryKeys'
import { activeVersion, changeEffect, grouped, isLimitLevel, levelRuns, limitText, modelAt, times, TRIGGER_MODES, type RouterMode } from './modelRouterFormat'
import { ActivateVersion, Note, RouterRefusal, SavedVersion, T } from './ModelRouterParts'
import { ModelRouterReadoutPanel } from './ModelRouterReadoutPanel'
import { ModelRouterVersionForm } from './ModelRouterVersionForm'
import { MAX_SWITCH_REASON_CHARS, reasonProblem } from './platformSwitchesFormat'
import { LEVEL_WORK, ROUTER_LEVELS, shortModel } from './routerFormat'
import { truncateForDisplay } from './textSafety'
import { LocalDateTime } from './Timestamp'
import { useRouterWrite } from './useRouterWrite'

const READ_ONLY = 'enforced by the server, not merely hidden on this screen.'

// -- the trigger ------------------------------------------------------------

function ReasonField({ value, onChange }: { value: string; onChange: (reason: string) => void }) {
  const id = useId()
  const problem = reasonProblem(value)
  return (
    <>
      <label className="rlab" htmlFor={id}>
        Reason (required, at most {MAX_SWITCH_REASON_CHARS} characters)
      </label>
      <textarea id={id} className="inp" rows={2} value={value} onChange={(e) => onChange(e.target.value)} />
      {value !== '' && problem !== null && (
        <p className="rerr" role="alert">
          {problem}
        </p>
      )}
    </>
  )
}

function TriggerSince({ change }: { change: ModelRouter['modeChange'] }) {
  if (change === null) return <span className="rw">the default: nobody has changed it</span>
  return (
    <span className="rw">
      since <LocalDateTime value={change.changedAt} />, set by <T text={change.changedByDisplayName ?? 'someone who is no longer a member'} />: “<T text={change.reason} />”
    </span>
  )
}

/** TriggerCard is the trigger's three rows. Exported for render tests. */
export function TriggerCard({ router, isAdmin }: { router: ModelRouter; isAdmin: boolean }) {
  const [asking, setAsking] = useState<RouterMode | null>(null)
  const [reason, setReason] = useState('')
  const ask = (mode: RouterMode | null) => {
    setAsking(mode)
    setReason('')
  }
  const change = useRouterWrite((mode: RouterMode) => setModelRouterMode({ mode, reason: reason.trim() }), () => ask(null))
  const active = activeVersion(router)
  const ready = reasonProblem(reason) === null && !change.isPending
  const known = TRIGGER_MODES.some((m) => m.mode === router.mode)
  const dialog = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (asking === 'enforcing') dialog.current?.focus()
  }, [asking])
  const cancel = (
    <button type="button" className="btn" disabled={change.isPending} onClick={() => ask(null)}>
      Cancel
    </button>
  )
  return (
    <div className="panel rpanel">
      <h4>Model router</h4>
      <p className="ph">one trigger for this deployment · audited · read at each decision, so a change needs no restart</p>
      <p className="rtext">When nobody chose a model, the router rates how hard a pi session&rsquo;s first request is, once, and picks a model and an effort for the whole session. The trigger says whether that pick runs.</p>
      <div className="rmodes" role="list" aria-label="The trigger’s three states">
        {TRIGGER_MODES.map((m) => {
          const on = m.mode === router.mode
          const open = asking === m.mode && !on
          return (
            <div key={m.mode} className={`rmode${on ? ' on' : ''}`} role="listitem" aria-current={on ? 'true' : undefined}>
              <b>{m.label}</b>
              <span className="rd">{m.does}</span>
              {on && <span className="rnow">now</span>}
              {on && <TriggerSince change={router.modeChange} />}
              {!on && isAdmin && !open && (
                <button type="button" className="btn sm" disabled={change.isPending} onClick={() => ask(m.mode)}>
                  {m.mode === 'enforcing' ? `${m.action}…` : m.action}
                </button>
              )}
              {open && m.mode !== 'enforcing' && (
                <div className="rform">
                  <p className="rtext">{changeEffect(router.mode, m.mode)}</p>
                  <ReasonField value={reason} onChange={setReason} />
                  <div className="btnrow">
                    <button type="button" className="btn" disabled={!ready} onClick={() => change.mutate(m.mode)}>
                      {change.isPending ? 'Saving…' : m.action}
                    </button>
                    {cancel}
                  </div>
                </div>
              )}
            </div>
          )
        })}
      </div>
      {!known && <Note head={`The trigger reads “${String(router.mode)}”.`}>This page does not know that state.</Note>}
      {asking === 'enforcing' && router.mode !== 'enforcing' && (
        <div
          ref={dialog}
          className="dialog"
          role="dialog"
          tabIndex={-1}
          aria-label="Turn on enforcing?"
          onKeyDown={(e: KeyboardEvent) => {
            if (e.key === 'Escape' && !change.isPending) ask(null)
          }}
        >
          <div className="dlg-head">
            <b>Turn on enforcing?</b>
          </div>
          <p className="rtext ink">{changeEffect(router.mode, 'enforcing')}</p>
          {active === null ? (
            <Note head="No version is active.">Turning enforcing on changes no session until one is.</Note>
          ) : (
            <dl className="ikv">
              <div>
                <dt>version</dt>
                <dd>
                  <span className="num">{active.version}</span>
                  <span className="rn">not measured by a live run</span>
                </dd>
              </div>
              {levelRuns(active.parameters).map((g) => (
                <div key={g.levels}>
                  <dt>{g.levels}</dt>
                  <dd>{g.runs}</dd>
                </div>
              ))}
            </dl>
          )}
          <ReasonField value={reason} onChange={setReason} />
          <div className="btnrow">
            <button type="button" className="btn primary" disabled={!ready} onClick={() => change.mutate('enforcing')}>
              {change.isPending ? 'Turning on…' : 'Turn on enforcing'}
            </button>
            {cancel}
          </div>
          <p className="ph">Setting it back to shadow or off applies at every session&rsquo;s next turn.</p>
        </div>
      )}
      {change.isError && <RouterRefusal error={change.error} />}
      {!isAdmin && <p className="ph rfoot">Admin only. Your role can see the trigger but not change it, {READ_ONLY}</p>}
    </div>
  )
}

// -- the parameters ---------------------------------------------------------

function SavedBy({ version }: { version: ModelRouterVersion }) {
  return <T text={version.createdByDisplayName ?? 'someone who is no longer a member'} />
}

/** ActiveParameters is the active version, read as a table: what each level runs, and what decides the level. */
function ActiveParameters({ version }: { version: ModelRouterVersion }) {
  const p = version.parameters
  return (
    <>
      <div className="rvh">
        <b className="rv">{version.version}</b>
        <span className="chip ok">
          <span className="dot" />
          active
        </span>
        <span className="rn">
          {version.note !== null && (
            <>
              <T text={version.note} /> ·{' '}
            </>
          )}
          saved by <SavedBy version={version} />, <LocalDateTime value={version.createdAt} />
        </span>
      </div>
      <p className="rtext">
        Every session is decided under the active version. Its rater, <code>{shortModel(p.rater.model)}</code>, reads the first {grouped(p.rater.maxInputChars)} characters of the request and says how likely each level is. The router then
        takes the first level whose chance that the work is <i>harder</i> is at most that level&rsquo;s limit. Without a usable rating, a session is taken at level {p.noRatingLevel}
        {p.calibration === null ? '; this version has no factors, so that is every session.' : '.'}
      </p>
      <table className="agt">
        <thead>
          <tr>
            <th>Level</th>
            <th className="tx">Runs</th>
            <th className="tx">Effort range</th>
            <th className="tx">If it cannot be picked</th>
            <th>Limit</th>
            <th>Factor</th>
          </tr>
        </thead>
        <tbody>
          {ROUTER_LEVELS.map((level) => {
            const pick = p.levels[level]
            return (
              <tr key={level}>
                <td>
                  <b>{level}</b> <span className="ak">{LEVEL_WORK[level]}</span>
                </td>
                <td className="wide rl tx" data-l="runs">
                  {pick === undefined ? 'no model: as without the router' : modelAt(pick.model, pick.effort)}
                </td>
                <td className="wide tx" data-l="effort range">
                  {pick === undefined ? 'none' : `${pick.effortMin} to ${pick.effortMax}`}
                </td>
                <td className="wide tx" data-l="fallback">
                  {pick === undefined || pick.fallback === null ? 'the model it would have run' : shortModel(pick.fallback)}
                </td>
                <td data-l="limit">{isLimitLevel(level) ? limitText(p.thresholds[level]) : 'none'}</td>
                <td data-l="factor">{p.calibration === null ? 'none' : times(p.calibration[level])}</td>
              </tr>
            )
          })}
        </tbody>
      </table>
      <details className="rins">
        <summary className="fold">The rater&rsquo;s instruction</summary>
        <div className="snippet">{truncateForDisplay(p.rater.instruction, 8000)}</div>
      </details>
      <Note head="Not measured by a live run.">
        The router works without one. A live run made elsewhere carries this version&rsquo;s name, <code>{version.version}</code>, in its stamp.
      </Note>
    </>
  )
}

/** ParametersCard is the active version, every version, and the form of a new one. Exported for render tests. */
export function ParametersCard({ router, isAdmin }: { router: ModelRouter; isAdmin: boolean }) {
  /** The version the open form starts from; 'first' for none, null while it is closed. */
  const [from, setFrom] = useState<ModelRouterVersion | 'first' | null>(null)
  const [savedId, setSavedId] = useState<string | null>(null)
  const active = activeVersion(router)
  const saved = router.versions.find((v) => v.id === savedId && v.id !== router.activeVersionId)
  const open = (start: ModelRouterVersion | 'first') => {
    setSavedId(null)
    setFrom(start)
  }
  return (
    <div className="panel rpanel">
      <h4>Parameters</h4>
      <p className="ph">versions are never edited, and each is named by its content · saving one activates nothing · audited</p>
      {active !== null ? (
        <ActiveParameters version={active} />
      ) : (
        <Note head="No version is active.">The router has nothing to decide with: it records that, and calls nothing. Turning enforcing on would change no session.</Note>
      )}
      {router.versions.length > 0 && (
        <>
          <h5 className="lbl">
            Every version <span className="raw">the newest first</span>
          </h5>
          <table className="agt">
            <thead>
              <tr>
                <th>Version</th>
                <th className="tx">Saved</th>
                <th className="tx">Factors</th>
                <th aria-label="Actions" />
              </tr>
            </thead>
            <tbody>
              {router.versions.map((v) => (
                <tr key={v.id}>
                  <td>
                    <b className="rv">{v.version}</b>{' '}
                    {v.id === router.activeVersionId && (
                      <span className="chip ok">
                        <span className="dot" />
                        active
                      </span>
                    )}
                    {v.note !== null && (
                      <span className="ak">
                        <T text={v.note} />
                      </span>
                    )}
                  </td>
                  <td className="wide tx" data-l="saved">
                    <LocalDateTime value={v.createdAt} />
                    <br />
                    <SavedBy version={v} />
                  </td>
                  <td className="wide tx" data-l="factors">
                    {v.parameters.calibration === null ? 'none' : 'yes'}
                  </td>
                  <td className="acts2">
                    {isAdmin && v.id !== router.activeVersionId && <ActivateVersion version={v} mode={router.mode} />}
                    {isAdmin && (
                      <button type="button" className="btn sm" onClick={() => open(v)}>
                        New from this one
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
      {isAdmin && router.versions.length === 0 && from === null && (
        <div className="btnrow">
          <button type="button" className="btn primary" onClick={() => open('first')}>
            Create the first version
          </button>
          <span className="rn">nothing is chosen for you but level L without a usable rating, and the rater&rsquo;s instruction</span>
        </div>
      )}
      {saved !== undefined && <SavedVersion version={saved} router={router} />}
      {isAdmin && from !== null && (
        <ModelRouterVersionForm
          key={from === 'first' ? 'first' : from.id}
          from={from === 'first' ? null : from}
          onCancel={() => setFrom(null)}
          onSaved={(version) => {
            setFrom(null)
            setSavedId(version.id)
          }}
        />
      )}
      {!isAdmin && <p className="ph rfoot">Admin only. Your role can see the versions but not save or activate one, {READ_ONLY}</p>}
    </div>
  )
}

// -- the page ---------------------------------------------------------------

/** ModelRouterPage is the page itself; role is the signed-in caller's (GET /api/me). */
export function ModelRouterPage({ role }: { role: string | undefined }) {
  const isAdmin = role === 'admin'
  const query = useQuery({ queryKey: modelRouterQueryKeys.detail(), queryFn: ({ signal }) => getModelRouter(signal) })
  if (query.isPending) {
    return (
      <div className="panel rpanel">
        <h4>Model router</h4>
        <p className="rail-empty">Loading…</p>
      </div>
    )
  }
  if (query.data === undefined) {
    return (
      <div className="panel rpanel">
        <h4>Model router</h4>
        <Note head="Couldn’t read the model router.">
          Each decision reads the trigger itself, and a read that fails is never taken as enforcing.{' '}
          <button type="button" className="linklike" onClick={() => void query.refetch()}>
            Try again
          </button>
        </Note>
      </div>
    )
  }
  return (
    <>
      <TriggerCard router={query.data} isAdmin={isAdmin} />
      <ParametersCard router={query.data} isAdmin={isAdmin} />
      <ModelRouterReadoutPanel router={query.data} isAdmin={isAdmin} />
    </>
  )
}
