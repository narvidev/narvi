// ModelOptions.tsx -- what a model select and its effort select list
// (Composer.tsx, AutomationsView.tsx), from the catalogue GET /api/models
// serves. The list changes under a choice already made: the deployment's
// default runtime moves, a provider's credential goes, a model added in
// Settings is retired. The choice stays what the select shows, marked "not
// listed", until the person changes it: a select whose value has no option
// shows its first one, and would send another model than the one it shows.
import type { ModelCatalog } from '@narvi/contracts/rest-dtos'

import { modelGroups, type SelectableModel } from './composerModels'

/** ModelOptions is a model select's options after its default: one group per provider, then the models added in Settings; and value, the choice made, when none of them is it. */
export function ModelOptions({ catalog, runtime, value }: { catalog: ModelCatalog | undefined; runtime: string; value: string }) {
  const groups = modelGroups(catalog, runtime)
  const listed = value === '' || groups.some((g) => g.options.some((o) => o.value === value))
  return (
    <>
      {!listed && <option value={value}>{catalog ? `${value} (not listed)` : value}</option>}
      {groups.map((g) => (
        <optgroup key={g.label} label={g.label}>
          {g.options.map((o) => (
            <option key={o.value} value={o.value}>
              {o.label}
            </option>
          ))}
        </optgroup>
      ))}
    </>
  )
}

/** EffortSelect offers the efforts the chosen model serves, value null being its default; an effort chosen that it does not serve stays shown, and can be dropped. */
export function EffortSelect({ model, value, onChange }: { model: SelectableModel | undefined; value: string | null; onChange: (effort: string | null) => void }) {
  const efforts = model?.variants ?? []
  const defaultEffort = model?.defaultEffort ?? null
  return (
    <select className="sel-select" aria-label="Reasoning effort" value={value ?? ''} disabled={efforts.length === 0 && value === null} onChange={(e) => onChange(e.target.value === '' ? null : e.target.value)}>
      <option value="">{model?.reasoning ? (defaultEffort !== null ? `Default effort (${defaultEffort})` : 'Default effort') : 'Effort · default'}</option>
      {value !== null && !efforts.includes(value) && <option value={value}>{`${value} (not listed)`}</option>}
      {efforts.map((v) => (
        <option key={v} value={v}>
          {v}
        </option>
      ))}
    </select>
  )
}
