// composerModels.ts -- what the composer's model and effort selects offer
// (Composer.tsx): the catalogue GET /api/models serves, and on a pi session
// the models added in Settings and active at the answering replica's pin
// (settingsModels, technical plan §45.3). Pure: no I/O, no rendering.
import type { ModelCatalog, ModelCatalogSettingsModel } from '@narvi/contracts/rest-dtos'

/** modelWireId is how a turn names a model: "<provider>/<model id>". */
export function modelWireId(providerId: string, modelId: string): string {
  return `${providerId}/${modelId}`
}

/** The runtime the models added in Settings run on (ModelCatalogSettingsModel.runtime). */
const ADDED_MODELS_RUNTIME = 'pi'

/** settingsModelsFor is the models added in Settings a session on runtime may name: on pi, every active one the catalogue answered; on any other runtime, none. */
export function settingsModelsFor(catalog: ModelCatalog | undefined, runtime: string): ModelCatalogSettingsModel[] {
  if (runtime !== ADDED_MODELS_RUNTIME || !catalog) return []
  return catalog.settingsModels.filter((m) => m.runtime === runtime)
}

/** The model the selects offer: whether it reasons, and the efforts a turn on it may name. */
export interface SelectableModel {
  reasoning: boolean
  variants: string[]
  defaultEffort: string | null
}

/** selectableModel finds wireId among what the selects offer: an added model first, since on pi it is the one a turn naming it runs. */
export function selectableModel(catalog: ModelCatalog | undefined, runtime: string, wireId: string | null): SelectableModel | undefined {
  if (wireId === null || !catalog) return undefined
  const added = settingsModelsFor(catalog, runtime).find((m) => modelWireId(m.provider, m.id) === wireId)
  if (added) return { reasoning: added.variants.length > 0, variants: added.variants, defaultEffort: added.defaultEffort }
  for (const provider of catalog.providers) {
    const found = provider.models.find((m) => modelWireId(provider.id, m.id) === wireId)
    if (found) return { reasoning: found.reasoning, variants: found.variants, defaultEffort: null }
  }
  return undefined
}

