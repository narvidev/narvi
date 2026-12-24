// ModelRouterVersionForm.tsx -- a new version of the model router's
// parameters (technical plan §50.2, §50.7; mockups.html decision 85),
// started from another or from nothing. Saving activates nothing.
//
// What a version may name comes from GET /api/model-router/choices, by the
// check that saves it. A deployment offers about a thousand models, so a
// model is a field that searches them, not a list to scroll; a name it does
// not offer can still be typed, and the server says what it thinks of it.
// The form judges nothing but that a number is one: the first field the
// server refuses shows the server's words under it, and nothing was saved.
import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'

import type { CreateModelRouterVersionRequest, ModelRouter, ModelRouterChoice, ModelRouterChoices, ModelRouterVersion } from '@narvi/contracts/rest-dtos'

import { createModelRouterVersion, getModelRouterChoices } from '../api/endpoints'
import { ApiError } from '../api/http'
import { modelRouterQueryKeys } from '../api/queryKeys'
import { draftFrom, draftRequest, effortsOffered, fieldPlace, firstDraft, isLimitLevel, raterChoices, refusedField, withFactors, withModel, type FieldProblem, type LevelDraft, type VersionDraft } from './modelRouterFormat'
import { ROUTER_LEVELS, type RouterLevel } from './routerFormat'
import { truncateForDisplay } from './textSafety'

/** The words of a level row's refused column, as the table heads it. */
const COLUMN_WORDS: Readonly<Record<string, string>> = { model: 'model', effort: 'starts at', effortMin: 'from', effortMax: 'to', fallback: 'if it cannot be picked', limit: 'limit', factor: 'factor' }

const MAX_WORDS = 600

/**
 * ModelRouterVersionForm loads what a version may name, then shows the form:
 * the first version starts from the server's instruction, so it waits for
 * it. When the choices could not be read the form still works, its models
 * typed.
 */
export function ModelRouterVersionForm({ from, onCancel, onSaved }: { from: ModelRouterVersion | null; onCancel: () => void; onSaved: (version: ModelRouterVersion) => void }) {
  const choices = useQuery({ queryKey: modelRouterQueryKeys.choices(), queryFn: ({ signal }) => getModelRouterChoices(signal) })
  if (choices.isPending) return <p className="rail-empty">Reading what a version may name…</p>
  return <VersionFields from={from} choices={choices.data} onCancel={onCancel} onSaved={onSaved} />
}

/** VersionFields is the form itself. Exported for render tests. */
export function VersionFields({ from, choices, onCancel, onSaved }: { from: ModelRouterVersion | null; choices: ModelRouterChoices | undefined; onCancel: () => void; onSaved: (version: ModelRouterVersion) => void }) {
  const queryClient = useQueryClient()
  const id = useId()
  const head = useRef<HTMLHeadingElement>(null)
  useEffect(() => head.current?.focus(), [])
  const [draft, setDraft] = useState<VersionDraft>(() => (from === null ? firstDraft(choices) : draftFrom(from.parameters)))
  const [notNumbers, setNotNumbers] = useState<FieldProblem[]>([])
  const save = useMutation({
    mutationFn: (request: CreateModelRouterVersionRequest) => createModelRouterVersion(request),
    onSuccess: (version) => {
      queryClient.setQueryData<ModelRouter>(modelRouterQueryKeys.detail(), (router) => (router === undefined || router.versions.some((v) => v.id === version.id) ? router : { ...router, versions: [version, ...router.versions] }))
      void queryClient.invalidateQueries({ queryKey: modelRouterQueryKeys.detail() })
      onSaved(version)
    },
  })

  // A changed draft is another request: what was said of the last one no longer holds.
  const edit = (patch: Partial<VersionDraft>) => {
    setDraft((d) => ({ ...d, ...patch }))
    if (notNumbers.length > 0) setNotNumbers([])
    if (save.isError) save.reset()
  }
  const editLevel = (level: RouterLevel, patch: LevelDraft) => edit({ levels: { ...draft.levels, [level]: patch } })
  const submit = () => {
    const built = draftRequest(draft)
    if ('problems' in built) {
      setNotNumbers(built.problems)
      return
    }
    setNotNumbers([])
    save.mutate(built.request)
  }

  const refusal = save.isError && save.error instanceof ApiError && save.error.status < 500 ? save.error.message : null
  const named = refusal === null ? null : refusedField(refusal)
  const placed = named !== null && fieldPlace(named.field) !== null ? named : null
  const problems = placed === null ? notNumbers : [placed]
  const onLevel = (level: RouterLevel) =>
    problems.flatMap((p) => {
      const place = fieldPlace(p.field)
      return place !== null && 'level' in place && place.level === level ? [{ column: place.column, problem: p.problem }] : []
    })
  const onField = (field: string) =>
    problems.find((p) => {
      const place = fieldPlace(p.field)
      return place !== null && 'field' in place && place.field === field
    })?.problem ?? null

  const byName = new Map((choices?.models ?? []).map((m) => [m.model, m]))
  const own = (field: string, label: string, control: (props: { id: string; className: string; 'aria-invalid': boolean }) => ReactNode, hint?: string) => {
    const problem = onField(field)
    return (
      <div className="rf">
        <label className="rlab" htmlFor={`${id}-${field}`}>
          {label}
        </label>
        {control({ id: `${id}-${field}`, className: problem === null ? 'inp' : 'inp bad', 'aria-invalid': problem !== null })}
        {hint !== undefined && <span className="rn">{hint}</span>}
        {problem !== null && <Refused problem={problem} />}
      </div>
    )
  }

  return (
    <form
      className="rnew"
      aria-labelledby={`${id}-head`}
      noValidate
      onSubmit={(e) => {
        e.preventDefault()
        if (!save.isPending) submit()
      }}
    >
      <div className="rvh">
        <h5 id={`${id}-head`} ref={head} tabIndex={-1}>
          {from === null ? 'The first version' : `New version, from ${from.version}`}
        </h5>
        <span className="rn">{from === null ? 'nothing is chosen for you but level L without a usable rating, and the instruction' : 'every field starts at that version’s value'}</span>
      </div>
      {choices === undefined && <p className="rn">Couldn&rsquo;t read the models a version may name: type them as provider/model, and the server checks them.</p>}
      <datalist id={`${id}-models`}>
        {choices?.models.map((m) => (
          <option key={m.model} value={m.model}>
            {m.name}
          </option>
        ))}
      </datalist>
      <datalist id={`${id}-raters`}>
        {choices !== undefined &&
          raterChoices(choices).map((m) => (
            <option key={m.model} value={m.model}>
              {m.name}
            </option>
          ))}
      </datalist>
      <h5 className="lbl">What each level runs</h5>
      <table className="agt rfm">
        <thead>
          <tr>
            <th>Level</th>
            <th>Model</th>
            <th>Starts at</th>
            <th>From</th>
            <th>To</th>
            <th>If it cannot be picked</th>
            <th>Limit</th>
            {draft.calibrated && <th>Factor</th>}
          </tr>
        </thead>
        <tbody>
          {ROUTER_LEVELS.map((level) => (
            <LevelRow
              key={level}
              level={level}
              draft={draft}
              choice={byName.get(draft.levels[level].model)}
              problems={onLevel(level)}
              listId={`${id}-models`}
              onModel={(model) => editLevel(level, withModel(draft.levels[level], model, byName.get(model)))}
              onLevel={(patch) => editLevel(level, { ...draft.levels[level], ...patch })}
              onLimit={(text) => isLimitLevel(level) && edit({ limits: { ...draft.limits, [level]: text } })}
              onFactor={(text) => edit({ factors: { ...draft.factors, [level]: text } })}
            />
          ))}
        </tbody>
      </table>
      <p className="rn">
        Models: the priced ones pi runs, and those added in Settings and active; each effort list is that model&rsquo;s. A level with no model runs its sessions as today. A limit is above 0 and below 1: 0.25 stops at a level when the chance of
        harder work is 25% or less.
      </p>
      <div className="rcols">
        <div className="rfs">
          <div className="rf">
            <span className="rlab">Factors</span>
            <button type="button" className={`cb${draft.calibrated ? '' : ' on'}`} aria-pressed={!draft.calibrated} onClick={() => edit(withFactors(draft, !draft.calibrated))}>
              <i>{draft.calibrated ? '' : '✓'}</i>
              none yet: every session is then taken at the level below
            </button>
          </div>
          {own('noRatingLevel', 'Without a usable rating, take level', (props) => (
            <select {...props} className="sel-select" value={draft.noRatingLevel} onChange={(e) => edit({ noRatingLevel: e.target.value as RouterLevel })}>
              {ROUTER_LEVELS.map((l) => (
                <option key={l} value={l}>
                  {l}
                </option>
              ))}
            </select>
          ))}
          {own(
            'raterModel',
            'Rater',
            (props) => <input {...props} list={`${id}-raters`} autoComplete="off" spellCheck={false} placeholder="provider/model" value={draft.raterModel} onChange={(e) => edit({ raterModel: e.target.value })} />,
            choices === undefined ? undefined : `a model of ${choices.raterProviders.join(', ')}, called on the deployment’s key`,
          )}
          {own('maxInputChars', 'Characters of the request it reads', (props) => <input {...props} inputMode="numeric" value={draft.maxInputChars} onChange={(e) => edit({ maxInputChars: e.target.value })} />, 'at most 32,000')}
          {own('note', 'Note (optional)', (props) => <textarea {...props} rows={2} value={draft.note} onChange={(e) => edit({ note: e.target.value })} />)}
        </div>
        <div className="rfs">{own('instruction', 'Instruction, at most 8,000 characters', (props) => <textarea {...props} rows={10} value={draft.instruction} onChange={(e) => edit({ instruction: e.target.value })} />)}</div>
      </div>
      {save.isError && placed === null && (
        <p className="rerr" role="alert">
          {refusal === null ? 'The version could not be saved. Try again.' : truncateForDisplay(refusal, MAX_WORDS)}
        </p>
      )}
      <div className="btnrow">
        <button type="submit" className="btn primary" disabled={save.isPending}>
          {save.isPending ? 'Saving…' : 'Save version'}
        </button>
        <button type="button" className="btn" disabled={save.isPending} onClick={onCancel}>
          Cancel
        </button>
        <span className="rn">saving activates nothing · the server names the first field it refuses, and nothing was saved</span>
      </div>
    </form>
  )
}

function Refused({ problem, column }: { problem: string; column?: string }) {
  return (
    <span className="rerr" role="alert">
      {column === undefined ? '' : `${COLUMN_WORDS[column] ?? column}: `}
      {truncateForDisplay(problem, MAX_WORDS)}
    </span>
  )
}

function LevelRow({
  level,
  draft,
  choice,
  problems,
  listId,
  onModel,
  onLevel,
  onLimit,
  onFactor,
}: {
  level: RouterLevel
  draft: VersionDraft
  choice: ModelRouterChoice | undefined
  problems: { column: string; problem: string }[]
  listId: string
  onModel: (model: string) => void
  onLevel: (patch: Partial<LevelDraft>) => void
  onLimit: (text: string) => void
  onFactor: (text: string) => void
}) {
  const d = draft.levels[level]
  const bad = (column: string) => problems.some((p) => p.column === column)
  const field = (column: string, base: string) => ({ className: bad(column) ? `${base} bad` : base, 'aria-invalid': bad(column), 'aria-label': `Level ${level}, ${COLUMN_WORDS[column] ?? column}` })
  const effort = (column: 'effort' | 'effortMin' | 'effortMax') => (
    <select {...field(column, 'sel-select')} value={d[column]} disabled={d.model === ''} onChange={(e) => onLevel({ [column]: e.target.value })}>
      {d[column] === '' && <option value="">none</option>}
      {effortsOffered(choice, d[column]).map((e) => (
        <option key={e} value={e}>
          {e}
        </option>
      ))}
    </select>
  )
  return (
    <>
      <tr className={problems.length > 0 ? 'bad' : undefined}>
        <td>
          <b>{level}</b>
        </td>
        <td className="wide" data-l="model">
          <input {...field('model', 'inp')} list={listId} autoComplete="off" spellCheck={false} placeholder="no model" value={d.model} onChange={(e) => onModel(e.target.value)} />
        </td>
        <td data-l="starts at">{effort('effort')}</td>
        <td data-l="from">{effort('effortMin')}</td>
        <td data-l="to">{effort('effortMax')}</td>
        <td className="wide" data-l="if it cannot be picked">
          <input {...field('fallback', 'inp')} list={listId} autoComplete="off" spellCheck={false} placeholder="none" disabled={d.model === ''} value={d.fallback} onChange={(e) => onLevel({ fallback: e.target.value })} />
        </td>
        <td data-l="limit">{isLimitLevel(level) ? <input {...field('limit', 'inp num')} inputMode="decimal" value={draft.limits[level]} onChange={(e) => onLimit(e.target.value)} /> : <span className="rn">none</span>}</td>
        {draft.calibrated && (
          <td data-l="factor">
            <input {...field('factor', 'inp num')} inputMode="decimal" value={draft.factors[level]} onChange={(e) => onFactor(e.target.value)} />
          </td>
        )}
      </tr>
      {problems.length > 0 && (
        <tr className="rerrw">
          <td />
          <td colSpan={draft.calibrated ? 7 : 6} className="wide">
            {problems.map((p) => (
              <Refused key={p.column} column={p.column} problem={p.problem} />
            ))}
          </td>
        </tr>
      )}
    </>
  )
}
