// The Settings view (§12.2 item 5) -- /settings, a top-level route
// (mirrors automations.tsx's own precedent: settings belong to no single
// session).
import { createFileRoute } from '@tanstack/react-router'

import { requireAuth } from '../auth/requireAuth'
import { SettingsView } from '../session/SettingsView'
import { isSettingsTab, type SettingsTab } from '../session/settingsTabs'
import '../styles/session.css'

/** The open tab, in the URL so a link can open one (?tab=models); absent means Environments, and an unknown value is dropped. */
export interface SettingsSearch {
  tab?: SettingsTab
}

export const Route = createFileRoute('/settings')({
  beforeLoad: requireAuth,
  validateSearch: (search: Record<string, unknown>): SettingsSearch => (isSettingsTab(search.tab) ? { tab: search.tab } : {}),
  component: SettingsRoute,
})

function SettingsRoute() {
  const { tab } = Route.useSearch()
  const navigate = Route.useNavigate()
  return <SettingsView tab={tab} onTabChange={(next) => void navigate({ search: next === 'environments' ? {} : { tab: next }, replace: true })} />
}
