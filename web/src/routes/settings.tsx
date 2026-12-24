// The Settings view (§12.2 item 5) -- /settings, a top-level route
// (mirrors automations.tsx's own precedent: settings belong to no single
// session).
import { createFileRoute } from '@tanstack/react-router'

import { requireAuth } from '../auth/requireAuth'
import { SettingsView } from '../session/SettingsView'
import { isSettingsPage, isSettingsTab, type SettingsPage, type SettingsTab } from '../session/settingsTabs'
import '../styles/session.css'

/** The open tab, in the URL so a link can open one (?tab=models); absent means Environments, and an unknown value is dropped. */
export interface SettingsSearch {
  tab?: SettingsTab
  /** The tab's second page (?tab=models&page=router); absent means its first, and a page the tab does not have is dropped. */
  page?: SettingsPage
}

export const Route = createFileRoute('/settings')({
  beforeLoad: requireAuth,
  validateSearch: (search: Record<string, unknown>): SettingsSearch => {
    if (!isSettingsTab(search.tab)) return {}
    return isSettingsPage(search.tab, search.page) ? { tab: search.tab, page: search.page } : { tab: search.tab }
  },
  component: SettingsRoute,
})

function SettingsRoute() {
  const { tab, page } = Route.useSearch()
  const navigate = Route.useNavigate()
  return (
    <SettingsView
      tab={tab}
      page={page}
      onTabChange={(next) => void navigate({ search: next === 'environments' ? {} : { tab: next }, replace: true })}
      onPageChange={(next) => void navigate({ search: next === undefined ? { tab } : { tab, page: next }, replace: true })}
    />
  )
}
