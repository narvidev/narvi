// SettingsView.tsx -- §12.2 item 5's own Settings screen:
// Environments, Secrets, Members & access, Prompt templates, plus the
// §27 enterprise-glue surfaces the row's own text calls out (cloud
// identity & cluster bindings, per-Environment docker/egress display,
// OpenCode config editor) folded into the Environments panel, since each
// of those sub-resources is itself keyed by environments.id.
//
// # Where this screen draws the line against per-repository settings
//
// The per-repository surface (RepoSettingsView.tsx, routes/repo-settings.tsx)
// owns the four automation toggles (auto_merge_enabled/
// auto_retrigger_review_enabled/sentinel_autofix_enabled/
// description_autofix_enabled), block_on_high_risk, review-depth/
// cost-budget config, and sensitive_blast_radius_tags (§21, §26.7, §26.8,
// §4.1.2) -- none of that lives here, including the per-repo auto-merge/
// auto-retrigger-review toggles. This screen owns ORG-LEVEL configuration
// only: Environments, Secrets (repo/environment/global scoped, but the
// SCOPE PICKER lives here, not a per-repo settings page), Members &
// access, Prompt templates.
//
// # A nav tab for every mockup entry, real content behind only some
//
// mockups.html's own Settings nav draws 8 entries (General, Environments,
// Secrets, Members & access, Integrations, Models, Prompt templates,
// Image builds). One of those has no backing surface: Image builds names
// no §-cited data model anywhere in this screen's own scope (§14.1, §14.2,
// §21, §24, §27), and building one would be inventing scope, not
// implementing it. Models lists the models an administrator added beside
// pi's generated catalogue (technical plan §45.3, mockups.html decision
// 62, ModelsPanel.tsx), and holds the model router on a second page (§50.7,
// decisions 84 to 86, ModelRouterPanel.tsx). General hosts the platform-wide settings
// (technical plan §40.2): the autonomy freeze card (platform_settings' one
// row, AutonomyFreezePanel.tsx) and, below it, the platform switches card
// (platform_switch_off, PlatformSwitchesPanel.tsx). Integrations (Slack/Linear/GitHub
// ingress, ChatGPT-account linking, cloud-identity signing-key rotation --
// §12.5, §29.3/§29.9, §27.3/§27.8) DOES have a real surface, on its own
// screen (IntegrationsPanel.tsx), because those surfaces share one shape
// -- connect, verify, show liveness, disconnect -- that nothing else on
// this Settings screen claims. All 8 tabs are still drawn (visual parity
// with the mockup, which the UI phase's own screenshot-review exit
// criterion requires), but the one without a real surface renders an
// explicit, honest "not built here" notice -- never a fabricated panel.
//
// The open tab is the route's `tab` search parameter (routes/settings.tsx),
// so a link can open one: the decision inbox's held-automation row links
// to Settings → Models. Its `page` parameter opens a tab's second page.
import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'

import { meQueryOptions } from '../auth/session'
import { AutonomyFreezePanel } from './AutonomyFreezePanel'
import { EnvironmentsPanel } from './EnvironmentsPanel'
import { IntegrationsPanel } from './IntegrationsPanel'
import { MembersPanel } from './MembersPanel'
import { ModelRouterPage } from './ModelRouterPanel'
import { ModelsPanel } from './ModelsPanel'
import { PlatformSwitchesPanel } from './PlatformSwitchesPanel'
import { PromptTemplatesPanel } from './PromptTemplatesPanel'
import { SecretsPanel } from './SecretsPanel'
import { SETTINGS_TABS, type SettingsPage, type SettingsTab } from './settingsTabs'

/**
 * NotBuiltYet is what a tab with no real surface behind it renders.
 *
 * It used to say "Not part of this Step." and then cite a row of the
 * project's own build schedule by filename. Both halves were written for a
 * developer reading the repository, not for the operator who actually
 * reaches this screen: an operator has no Step, and cannot open a planning
 * document being cited at them. The honest thing to tell them is what is
 * missing and whether it is coming.
 */
function NotBuiltYet({ note }: { note: string }) {
  return (
    <div className="panel">
      <p className="notavailable">
        <b>Nothing to configure here yet.</b> {note}
      </p>
    </div>
  )
}

/** GeneralTab is Settings → General: the platform-wide settings -- the autonomy freeze, then the platform switches (§40.2) -- every role reading them and an administrator changing them. */
function GeneralTab() {
  const meQuery = useQuery(meQueryOptions)
  return (
    <>
      <AutonomyFreezePanel role={meQuery.data?.role} />
      <PlatformSwitchesPanel role={meQuery.data?.role} />
    </>
  )
}

/** ModelsTab is Settings → Models, in two pages: the models added in Settings (technical plan §45.3), and the model router (§50.7). Every role reads both; an administrator changes them. */
function ModelsTab({ page, onPageChange }: { page: SettingsPage | undefined; onPageChange: (page: SettingsPage | undefined) => void }) {
  const meQuery = useQuery(meQueryOptions)
  const entry = (to: SettingsPage | undefined, label: string) => (
    <button type="button" className={page === to ? 'on' : ''} aria-current={page === to ? 'page' : undefined} onClick={() => onPageChange(to)}>
      {label}
    </button>
  )
  return (
    <>
      <nav className="appnav" aria-label="Models">
        {entry(undefined, 'Added models')}
        {entry('router', 'Model router')}
      </nav>
      {page === 'router' ? <ModelRouterPage role={meQuery.data?.role} /> : <ModelsPanel role={meQuery.data?.role} userId={meQuery.data?.id} />}
    </>
  )
}

/** SettingsView renders tab, Environments when none is given, on its second page when page names one; onTabChange and onPageChange, when given, are told of a click (the route writes it into the URL), and without them the view keeps its own. */
export function SettingsView({ tab: shownTab, page: shownPage, onTabChange, onPageChange }: { tab?: SettingsTab; page?: SettingsPage; onTabChange?: (tab: SettingsTab) => void; onPageChange?: (page: SettingsPage | undefined) => void }) {
  const [ownTab, setOwnTab] = useState<SettingsTab>('environments')
  const tab = onTabChange ? (shownTab ?? 'environments') : ownTab
  const setTab = onTabChange ?? setOwnTab
  const [ownPage, setOwnPage] = useState<SettingsPage | undefined>(undefined)

  return (
    <div className="app one">
      <section className="main">
        <div className="settings">
          <nav className="setnav" aria-label="Settings sections">
            {SETTINGS_TABS.map((t) => (
              <button key={t.id} type="button" className={tab === t.id ? 'on' : ''} onClick={() => setTab(t.id)} aria-current={tab === t.id ? 'page' : undefined}>
                {t.label}
              </button>
            ))}
          </nav>
          <div className="setbody">
            {tab === 'general' && <GeneralTab />}
            {tab === 'environments' && <EnvironmentsPanel />}
            {tab === 'secrets' && <SecretsPanel />}
            {tab === 'members' && <MembersPanel />}
            {tab === 'integrations' && <IntegrationsPanel />}
            {tab === 'models' && <ModelsTab page={onPageChange ? shownPage : ownPage} onPageChange={onPageChange ?? setOwnPage} />}
            {tab === 'prompt-templates' && <PromptTemplatesPanel />}
            {tab === 'image-builds' && <NotBuiltYet note="Image-build history for each environment — fingerprint, duration and retry backoff — is not recorded anywhere yet, so there is nothing to show." />}
          </div>
        </div>
      </section>
    </div>
  )
}
