// composerModels.ts -- what the composer's model and effort selects and an
// automation's model select offer (ModelOptions.tsx): the catalogue GET
// /api/models serves, and on a pi session or automation the models added in
// Settings and active at the answering replica's pin (settingsModels,
// technical plan §45.3). Pure: no I/O, no rendering.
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

/** One group of a model select: its label, and its models by the name a turn gives them. */
export interface ModelGroup {
  label: string
  options: { value: string; label: string }[]
}

/** providerLabel is a provider's group label: its catalogue id, and for the models a person's linked ChatGPT account serves, the account they run on. */
function providerLabel(providerId: string): string {
  return providerId === 'openai-codex' ? `${providerId} · your ChatGPT account` : providerId
}

/** modelGroups is what a model select offers on runtime beside its default: the catalogue's models by provider, since two providers can sell one model under one name, then the models added in Settings (settingsModelsFor), each marked so. A name both hold is offered once, as the added one: the one a turn naming it runs. */
export function modelGroups(catalog: ModelCatalog | undefined, runtime: string): ModelGroup[] {
  if (!catalog) return []
  const added = settingsModelsFor(catalog, runtime).map((m) => ({ value: modelWireId(m.provider, m.id), label: `${m.name} (added in Settings)` }))
  const addedValues = new Set(added.map((o) => o.value))
  const groups = catalog.providers.map((p) => ({
    label: providerLabel(p.id),
    options: p.models.map((m) => ({ value: modelWireId(p.id, m.id), label: m.name })).filter((o) => !addedValues.has(o.value)),
  }))
  return [...groups, { label: 'Added in Settings', options: added }].filter((g) => g.options.length > 0)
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

