// ModelRouterParts.tsx -- what the model router's page draws in more than
// one place (ModelRouterPanel.tsx, ModelRouterReadoutPanel.tsx): a note, a
// refusal in the server's words, activating a version, and a version just
// saved.
import { useState, type ReactNode } from 'react'

import type { ModelRouter, ModelRouterVersion } from '@narvi/contracts/rest-dtos'

import { activateModelRouterVersion } from '../api/endpoints'
import { ApiError } from '../api/http'
import { activeVersion, type RouterMode } from './modelRouterFormat'
import { truncateForDisplay } from './textSafety'
import { useRouterWrite } from './useRouterWrite'

const MAX_FIELD_CHARS = 500

export function T({ text }: { text: string }) {
  return <>{truncateForDisplay(text, MAX_FIELD_CHARS)}</>
}

/** RouterRefusal is a write that failed: the server's own words when it refused, or that nothing was changed. */
export function RouterRefusal({ error }: { error: unknown }) {
  return (
    <p className="rerr" role="alert">
      {error instanceof ApiError && error.status < 500 ? <T text={error.message} /> : 'The change could not be made. Try again.'}
    </p>
  )
}

/** Note is a card with the neutral bar: what a state means, its first words in ink. */
export function Note({ head, children }: { head: string; children?: ReactNode }) {
  return (
    <p className="notavailable rnote">
      <b>{head}</b> {children}
    </p>
  )
}

/** ActivateVersion makes a version the active one: one press while the trigger is at shadow or off, asked first while it enforces. */
export function ActivateVersion({ version, mode, label = 'Activate', small = true }: { version: ModelRouterVersion; mode: RouterMode; label?: string; small?: boolean }) {
  const [asking, setAsking] = useState(false)
  const activate = useRouterWrite(() => activateModelRouterVersion(version.id), () => setAsking(false))
  const size = small ? 'btn sm' : 'btn'
  return (
    <span className="rform">
      {asking ? (
        <>
          <span className="rtext">The next sessions are decided under this version; a session already decided keeps its pick.</span>
          <span className="btnrow">
            <button type="button" className={size} disabled={activate.isPending} onClick={() => activate.mutate(undefined)}>
              {activate.isPending ? 'Activating…' : 'Activate it'}
            </button>
            <button type="button" className={size} disabled={activate.isPending} onClick={() => setAsking(false)}>
              Cancel
            </button>
          </span>
        </>
      ) : (
        <button type="button" className={size} disabled={activate.isPending} onClick={() => (mode === 'enforcing' ? setAsking(true) : activate.mutate(undefined))}>
          {activate.isPending ? 'Activating…' : label}
        </button>
      )}
      {activate.isError && <RouterRefusal error={activate.error} />}
    </span>
  )
}

/** SavedVersion says a version was saved and nothing else moved, and offers what comes next. */
export function SavedVersion({ version, router, children }: { version: ModelRouterVersion; router: ModelRouter; children?: ReactNode }) {
  const active = activeVersion(router)
  return (
    <div className="rsaved" role="status">
      <div className="rvh">
        <span className="chip neutral">
          <span className="dot" />
          saved, not active
        </span>
        <b className="rv">{version.version}</b>
        {version.note !== null && (
          <span className="rn">
            <T text={version.note} />
          </span>
        )}
      </div>
      <p className="rtext">{active === null ? 'No version is active yet: activate it to have sessions decided under it.' : `Sessions are still decided under ${active.version}.`}</p>
      <div className="btnrow">
        {children}
        <ActivateVersion version={version} mode={router.mode} small={false} />
      </div>
    </div>
  )
}
