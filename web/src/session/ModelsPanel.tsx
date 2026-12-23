// ModelsPanel.tsx -- Settings → Models (technical plan §45.3, mockups.html
// decision 62): the models an administrator added beside pi's generated
// catalogue, which is never edited, as GET /api/models/added reads them at
// the answering replica's pin.
//
// Every role reads the table: each model's efforts, its base prices per
// million tokens, a status chip with the reason under it, and its last
// probe. Only an administrator is offered the "Add a model" form and the
// row actions (Edit, Confirm prices, Pick default, Probe again, Retire or
// Restore), and only the actions the server accepts in the row's state
// (modelsFormat.ts's rowActions); anyone else reads, in their place, that
// the server enforces it. The server stays the authority: every refusal it
// answers is shown as it wrote it.
//
// A price outside the band needs a second administrator (decision 10): the
// one who set this revision's prices is told so and never offered Confirm
// prices, and a deployment with one administrator is told it cannot
// activate such a model. Counting the administrators reads GET
// /api/members, which only an administrator may read, so only they are
// told; a count that could not be read says nothing either way.
//
// A cache price of 0 is accepted, in band, and makes those tokens cost
// nothing: the form fills none in, and a row where it looks like a mistake
// (freeCacheKinds) says so to every role, active or not (decision 88).
//
// Model ids, names and the probe repository are administrator-typed free
// text; each renders as React text, never markup, and no href is built
// from any of it. The one link is to a probe's session, by its
// server-issued id.
import { useState, type ReactNode } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'

import type { AddedModel } from '@narvi/contracts/rest-dtos'

import { confirmAddedModelPrices, createAddedModel, listAddedModels, listMembers, probeAddedModel, restoreAddedModel, retireAddedModel, setAddedModelDefault, updateAddedModel } from '../api/endpoints'
import { ApiError } from '../api/http'
import { addedModelQueryKeys, memberQueryKeys, modelCatalogQueryKeys } from '../api/queryKeys'
import {
  ADDED_MODEL_PROVIDERS,
  EFFORT_LEVELS,
  EMPTY_DRAFT,
  ONE_ADMIN_NOTICE,
  READ_ONLY_NOTICE,
  type AddedModelDraft,
  addedModelChip,
  adminCountOf,
  addedModelReasonText,
  draftErrors,
  draftFromModel,
  draftToCreateRequest,
  draftToUpdateRequest,
  formatTokens,
  formatUsd,
  freeCacheKinds,
  freeCacheText,
  lastProbeLines,
  oneAdministrator,
  orderEfforts,
  outsideKinds,
  removedEfforts,
  rowActions,
  submitUnlessRefused,
  toggleEffort,
  wireModelId,
} from './modelsFormat'
import { truncateForDisplay } from './textSafety'

const MAX_FIELD_CHARS = 300

function T({ text }: { text: string }) {
  return <>{truncateForDisplay(text, MAX_FIELD_CHARS)}</>
}

function ServerError({ error }: { error: unknown }) {
  return (
    <p className="sidebar-notice" role="alert">
      {error instanceof ApiError ? <T text={error.message} /> : 'The request failed. Try again.'}
    </p>
  )
}

const small = { padding: '2px 9px', fontSize: 'var(--text-label)' } as const

/** useModelWrite runs one write to an added model; a success or a 409 (the row moved meanwhile) refreshes the list and the catalogue's settingsModels, and a 409 is told to onConflict. */
function useModelWrite<T>(write: (arg: T) => Promise<AddedModel>, onSuccess?: () => void, onConflict?: () => void) {
  const queryClient = useQueryClient()
  const refresh = () => void queryClient.invalidateQueries({ queryKey: modelCatalogQueryKeys.all() })
  return useMutation({
    mutationFn: write,
    onSuccess: () => {
      refresh()
      onSuccess?.()
    },
    onError: (error) => {
      if (error instanceof ApiError && error.status === 409) {
        refresh()
        onConflict?.()
      }
    },
  })
}

// -- the form ---------------------------------------------------------------

/**
 * ModelForm adds a model (create) or edits one as a new revision (edit).
 * It refuses to send what the server would refuse (draftErrors), naming
 * each field as the server does: a field's problem shows once it was
 * touched, and every one shows when Add or Save is pressed with any left.
 * What only the server can judge (the band, an id pi's catalogue lists, a
 * stale revision) comes back as the server's own text. Exported for
 * render tests; a test's initialDraft starts with every problem shown.
 *
 * An edit is sent at the revision its draft was read at, never the row's
 * latest: a row another administrator changed meanwhile, which a refetch
 * may already show above the open form, answers 409 instead of being
 * overwritten with the older figures. After a 409 the draft is read again
 * from the row once its fresh revision arrives, beside the server's text.
 */
export function ModelForm({ model, adminCount, onDone, initialDraft }: { model?: AddedModel; adminCount: number | null; onDone: () => void; initialDraft?: AddedModelDraft }) {
  const forEdit = model !== undefined
  const start = initialDraft ?? (model ? draftFromModel(model) : EMPTY_DRAFT)
  const [draft, setDraft] = useState<AddedModelDraft>(start)
  const [touched, setTouched] = useState<ReadonlySet<string>>(new Set())
  const [showAll, setShowAll] = useState(initialDraft !== undefined)
  const [readRevision, setReadRevision] = useState(model?.revision)
  const [rereadOnFreshRevision, setRereadOnFreshRevision] = useState(false)
  if (rereadOnFreshRevision && model !== undefined && model.revision !== readRevision) {
    setRereadOnFreshRevision(false)
    setReadRevision(model.revision)
    setDraft(draftFromModel(model))
    setTouched(new Set())
    setShowAll(false)
  }
  const errors = draftErrors(draft, { forEdit })
  const shown = showAll ? errors : errors.filter((e) => touched.has(e.field))
  const reset = () => {
    setDraft(start)
    setTouched(new Set())
    setShowAll(false)
  }
  const save = useModelWrite(
    (d: AddedModelDraft) => (model ? updateAddedModel(model.id, draftToUpdateRequest(d, readRevision ?? model.revision)) : createAddedModel(draftToCreateRequest(d))),
    () => {
      reset()
      onDone()
    },
    () => setRereadOnFreshRevision(true),
  )
  const touch = (...fields: string[]) => setTouched((t) => new Set([...t, ...fields]))
  const set = (field: string, patch: Partial<AddedModelDraft>) => {
    touch(field)
    setDraft((d) => ({ ...d, ...patch }))
  }
  const setPrice = (kind: keyof AddedModelDraft['prices'], value: string) => {
    touch(`prices.${kind}`)
    setDraft((d) => ({ ...d, prices: { ...d.prices, [kind]: value } }))
  }
  const submit = () =>
    submitUnlessRefused(
      errors,
      () => save.mutate(draft),
      () => setShowAll(true),
    )
  const idPrefix = model ? `added-model-${model.id}` : 'added-model-new'

  return (
    <div className="modelform">
      {!forEdit && (
        <div className="fieldrow">
          <label htmlFor={`${idPrefix}-provider`}>Provider</label>
          <select id={`${idPrefix}-provider`} className="sel-select" value={draft.provider} onChange={(e) => set('provider', { provider: e.target.value })}>
            {ADDED_MODEL_PROVIDERS.map((p) => (
              <option key={p} value={p}>
                {p}
              </option>
            ))}
          </select>
        </div>
      )}
      {!forEdit && (
        <div className="fieldrow">
          <label htmlFor={`${idPrefix}-id`}>Model id</label>
          <input id={`${idPrefix}-id`} className="inp" value={draft.modelId} placeholder="claude-next-2" onChange={(e) => set('modelId', { modelId: e.target.value })} />
          <span className="hint">
            <T text={`the provider’s id, no prefix: a turn names it ${draft.provider}/${draft.modelId === '' ? '<model id>' : draft.modelId}`} />
          </span>
        </div>
      )}
      <div className="fieldrow">
        <label htmlFor={`${idPrefix}-name`}>Name (optional)</label>
        <input id={`${idPrefix}-name`} className="inp" value={draft.name} onChange={(e) => set('name', { name: e.target.value })} />
      </div>
      <div className="fieldrow">
        <label>Efforts, in pi&rsquo;s order</label>
        <span className="cbs" role="group" aria-label="Declared efforts">
          {EFFORT_LEVELS.map((level) => {
            const on = draft.efforts.includes(level)
            return (
              <button key={level} type="button" className={`cb${on ? ' on' : ''}`} aria-pressed={on} onClick={() => {
                  touch('declaredEfforts', 'defaultEffort')
                  setDraft((d) => toggleEffort(d, level))
                }}>
                <i>{on ? '✓' : ''}</i>
                {level}
              </button>
            )
          })}
        </span>
      </div>
      <div className="fieldrow">
        <label htmlFor={`${idPrefix}-default`}>Default effort</label>
        <select id={`${idPrefix}-default`} className="sel-select" value={draft.defaultEffort} disabled={draft.efforts.length === 0} onChange={(e) => set('defaultEffort', { defaultEffort: e.target.value })}>
          {orderEfforts(draft.efforts).map((level) => (
            <option key={level} value={level}>
              {level}
            </option>
          ))}
        </select>
      </div>
      <div className="fieldrow">
        <label htmlFor={`${idPrefix}-cw`}>Context window (tokens)</label>
        <input id={`${idPrefix}-cw`} className="inp" inputMode="numeric" value={draft.contextWindow} onChange={(e) => set('contextWindow', { contextWindow: e.target.value })} />
        <span className="hint">from 1,024 to 10,000,000</span>
      </div>
      <div className="fieldrow">
        <label>Prices (USD per million tokens)</label>
        {(
          [
            ['input', 'input'],
            ['output', 'output'],
            ['cacheRead', 'cache read'],
            ['cacheWrite', 'cache write'],
          ] as const
        ).map(([kind, label]) => (
          <span key={kind} className="priceinp">
            {label}
            <input aria-label={`${label} price`} className="inp" inputMode="decimal" value={draft.prices[kind]} onChange={(e) => setPrice(kind, e.target.value)} />
          </span>
        ))}
        <span className="hint">a cache price of 0 means free: enter it only if the provider charges nothing for it</span>
      </div>
      <div className="fieldrow">
        <label htmlFor={`${idPrefix}-repo`}>Probe repository</label>
        <input id={`${idPrefix}-repo`} className="inp wide" value={draft.probeRepoUrl} placeholder="https://github.com/acme/narvi" onChange={(e) => set('probeRepoUrl', { probeRepoUrl: e.target.value })} />
        <span className="hint">the probe runs there, on the deployment&rsquo;s credentials only</span>
      </div>
      <p className="formnote">
        Input and output must be above 0, cache prices 0 or more, at most six decimals; these are base prices, with no tiers. A price outside the band (from a tenth of the provider&rsquo;s lowest to ten times its highest price in pi&rsquo;s
        catalogue) waits for a second administrator&rsquo;s confirmation, and the model is never probed until then.{forEdit && ' Any change is a new revision, probed again before the model serves; changing a price voids an earlier confirmation.'}
      </p>
      {oneAdministrator(adminCount) && <p className="formnote warn">{ONE_ADMIN_NOTICE}</p>}
      {shown.length > 0 && (
        <ul className="formerrors" aria-label="What the server would refuse">
          {shown.map((e) => (
            <li key={e.field}>{e.message}</li>
          ))}
        </ul>
      )}
      <div className="btnrow">
        <button type="button" className="btn primary" disabled={save.isPending} onClick={submit}>
          {save.isPending ? 'Saving…' : forEdit ? 'Save as a new revision' : 'Add model'}
        </button>
        <button
          type="button"
          className="btn"
          onClick={() => {
            reset()
            save.reset()
            onDone()
          }}
        >
          Cancel
        </button>
      </div>
      {save.isError && <ServerError error={save.error} />}
    </div>
  )
}

// -- one row ----------------------------------------------------------------

function PickDefault({ model }: { model: AddedModel }) {
  const kept = orderEfforts(model.lastProbe?.keptEfforts ?? [])
  const [effort, setEffort] = useState(kept[kept.length - 1] ?? '')
  const pick = useModelWrite((value: string) => setAddedModelDefault(model.id, { revision: model.revision, defaultEffort: value }))
  return (
    <span className="pickdefault">
      <select className="sel-select" aria-label="New default effort" value={effort} onChange={(e) => setEffort(e.target.value)}>
        {kept.map((level) => (
          <option key={level} value={level}>
            {level}
          </option>
        ))}
      </select>
      <button type="button" className="btn" style={small} disabled={pick.isPending || effort === ''} onClick={() => pick.mutate(effort)}>
        {pick.isPending ? 'Saving…' : 'Pick default'}
      </button>
      {pick.isError && <ServerError error={pick.error} />}
    </span>
  )
}

// A row action is a secondary button: in a table the rows take secondary
// buttons, and a destructive one takes --crit on its edge and words
// (mockups decision 65).
function RowButton({ label, pending, tone, write }: { label: string; pending: string; tone?: 'danger'; write: () => Promise<AddedModel> }) {
  const mutation = useModelWrite(() => write())
  return (
    <>
      <button type="button" className={`btn${tone ? ` ${tone}` : ''}`} style={small} disabled={mutation.isPending} onClick={() => mutation.mutate(undefined)}>
        {mutation.isPending ? pending : label}
      </button>
      {mutation.isError && <ServerError error={mutation.error} />}
    </>
  )
}

/**
 * AddedModelRow renders one model, and its row actions for an
 * administrator. Exported for render tests: the chip and the reason under
 * it, which actions show for whom, and every administrator-typed string
 * as text.
 */
export function AddedModelRow({ model, isAdmin, userId, adminCount, nowMs }: { model: AddedModel; isAdmin: boolean; userId: string | undefined; adminCount: number | null; nowMs?: number }) {
  const [editing, setEditing] = useState(false)
  const chip = addedModelChip(model)
  const reason = addedModelReasonText(model, { adminCount, userId })
  const actions = rowActions(model, { isAdmin, userId })
  const outside = outsideKinds(model)
  const free = new Set<string>(freeCacheKinds(model))
  const freeCache = freeCacheText(model)
  const removed = removedEfforts(model.lastProbe)
  const probe = lastProbeLines(model.lastProbe, nowMs)
  const price = (kind: 'input' | 'output' | 'cacheRead' | 'cacheWrite', label: string) => (
    <span className={outside.has(kind) ? 'outband' : free.has(kind) ? 'warntext' : undefined}>{`${label} ${formatUsd(model.prices[kind])}`}</span>
  )
  const anyAction = actions.edit || actions.confirmPrices || actions.pickDefault || actions.probeAgain || actions.retire || actions.restore

  return (
    <>
      <tr data-model={wireModelId(model)}>
        <td className="modelcell">
          <T text={wireModelId(model)} />
          <div className="idline">
            <T text={[model.name, formatTokens(model.contextWindow), `revision ${model.revision}`].filter((part) => part !== null).join(' · ')} />
          </div>
          {anyAction && (
            <div className="btnrow rowactions">
              {actions.pickDefault && <PickDefault model={model} />}
              {actions.confirmPrices && <RowButton label="Confirm prices" pending="Confirming…" write={() => confirmAddedModelPrices(model.id, { revision: model.revision })} />}
              {actions.edit && (
                <button type="button" className="btn" style={small} onClick={() => setEditing((v) => !v)}>
                  {editing ? 'Close' : 'Edit'}
                </button>
              )}
              {actions.probeAgain && <RowButton label="Probe again" pending="Queueing…" write={() => probeAddedModel(model.id)} />}
              {actions.retire && <RowButton label="Retire" pending="Retiring…" tone="danger" write={() => retireAddedModel(model.id)} />}
              {actions.restore && <RowButton label="Restore" pending="Restoring…" write={() => restoreAddedModel(model.id)} />}
            </div>
          )}
        </td>
        <td className="num">
          {orderEfforts(model.declaredEfforts).map((level, i) => {
            // the dot and its effort kept whole, the space before the dot a break
            const whole = (effort: ReactNode) => (
              <span key={level}>
                {i > 0 ? ' ' : ''}
                <span className="nw">
                  {i > 0 ? '· ' : ''}
                  {effort}
                </span>
              </span>
            )
            if (removed.some((r) => r.effort === level)) return whole(<s>{level}</s>)
            if (level === model.defaultEffort) return whole(<b>{level}</b>)
            return whole(level)
          })}
          {removed.map((r) => (
            <div key={r.effort} className="warntext">
              <T text={`${r.effort} removed: ${r.verdict}`} />
            </div>
          ))}
        </td>
        <td className="num">
          <div className="nowrap">
            {price('input', 'in')}
            {' · '}
            {price('output', 'out')}
          </div>
          <div className="nowrap">{price('cacheRead', 'cache read')}</div>
          <div className="nowrap">{price('cacheWrite', 'cache write')}</div>
        </td>
        <td>
          <span className={`chip ${chip.tone}`}>
            <span className="dot" />
            {chip.label}
          </span>
          {reason !== null && <div className="idline">{reason}</div>}
          {freeCache !== null && <div className="idline warntext">{freeCache}</div>}
          {actions.confirmBySomeoneElse && <div className="idline">You set these prices, so another administrator must confirm them.</div>}
        </td>
        <td className="num">
          <div className="nowrap">{probe.head}</div>
          {(probe.when !== null || model.lastProbe?.sessionId) && (
            <div className="nowrap">
              {probe.when}
              {model.lastProbe?.sessionId && (
                <>
                  {probe.when !== null && ' · '}
                  <Link to="/session/$sessionId" params={{ sessionId: model.lastProbe.sessionId }} className="textlink">
                    session →
                  </Link>
                </>
              )}
            </div>
          )}
        </td>
      </tr>
      {editing && (
        <tr className="editrow">
          <td colSpan={5}>
            <ModelForm model={model} adminCount={adminCount} onDone={() => setEditing(false)} />
          </td>
        </tr>
      )}
    </>
  )
}

/**
 * ModelsPanel is the tab itself. role and userId are the signed-in
 * caller's (GET /api/me). nowMs dates the last probes, the clock's when
 * absent; a test passes a fixed one.
 */
export function ModelsPanel({ role, userId, nowMs }: { role: string | undefined; userId: string | undefined; nowMs?: number }) {
  const isAdmin = role === 'admin'
  const query = useQuery({ queryKey: addedModelQueryKeys.list(), queryFn: ({ signal }) => listAddedModels(signal) })
  const members = useQuery({ queryKey: memberQueryKeys.list(), queryFn: ({ signal }) => listMembers(signal), enabled: isAdmin })
  const adminCount = isAdmin && members.isSuccess ? adminCountOf(members.data.members) : null

  return (
    <>
      <div className="panel">
        <h4>Models added in Settings</h4>
        <p className="ph">pi only · audited · the generated catalogue is never edited</p>
        <p className="ph prose">
          A model pi&rsquo;s catalogue does not list yet can be added here, for pi sessions only. It serves once a probe has run a turn on it with a price, on a deployment credential, at the runtime version this server pins; until then a
          turn naming it is refused, naming why. Every change is one audited write and a new revision, probed again before it serves.
        </p>
        {query.isPending && <p className="rail-empty">Loading…</p>}
        {query.isError && <p className="rail-empty">Couldn&rsquo;t read the models added in Settings. A turn naming one is still checked by the server at dispatch.</p>}
        {query.isSuccess && query.data.models.length === 0 && <p className="notavailable">No model has been added. Every model pi&rsquo;s generated catalogue lists is offered as it is.</p>}
        {query.isSuccess && query.data.models.length > 0 && (
          <table className="sectable modelstable">
            <thead>
              <tr>
                <th>Model</th>
                <th>Efforts</th>
                <th>Prices per million tokens</th>
                <th>Status</th>
                <th>Last probe</th>
              </tr>
            </thead>
            <tbody>
              {query.data.models.map((m) => (
                <AddedModelRow key={m.id} model={m} isAdmin={isAdmin} userId={userId} adminCount={adminCount} nowMs={nowMs} />
              ))}
            </tbody>
          </table>
        )}
        {!isAdmin && <p className="ph" style={{ margin: '10px 0 0' }}>{READ_ONLY_NOTICE}</p>}
      </div>
      {isAdmin && (
        <div className="panel">
          <h4>Add a model</h4>
          <p className="ph">a new row beside pi&rsquo;s catalogue, never inside it · base prices, no tiers</p>
          <ModelForm adminCount={adminCount} onDone={() => undefined} />
        </div>
      )}
    </>
  )
}
