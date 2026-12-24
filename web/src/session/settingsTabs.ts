// settingsTabs.ts -- the Settings screen's tabs (SettingsView.tsx), in the
// mockup's order, and the check the route reads its `tab` search parameter
// through (routes/settings.tsx), so a link can open one: the decision
// inbox's held-automation row links to Settings → Models.

export type SettingsTab = 'general' | 'environments' | 'secrets' | 'members' | 'integrations' | 'models' | 'prompt-templates' | 'image-builds'

export const SETTINGS_TABS: { id: SettingsTab; label: string }[] = [
  { id: 'general', label: 'General' },
  { id: 'environments', label: 'Environments' },
  { id: 'secrets', label: 'Secrets' },
  { id: 'members', label: 'Members & access' },
  { id: 'integrations', label: 'Integrations' },
  { id: 'models', label: 'Models' },
  { id: 'prompt-templates', label: 'Prompt templates' },
  { id: 'image-builds', label: 'Image builds' },
]

/** The second page of a tab that has one: Models → Model router (mockups decision 84). A tab's first page has no name. */
export type SettingsPage = 'router'

/** isSettingsPage reports whether value names a second page of tab. */
export function isSettingsPage(tab: SettingsTab | undefined, value: unknown): value is SettingsPage {
  return tab === 'models' && value === 'router'
}

/** isSettingsTab reports whether value names one of the tabs. */
export function isSettingsTab(value: unknown): value is SettingsTab {
  return typeof value === 'string' && SETTINGS_TABS.some((t) => t.id === value)
}
