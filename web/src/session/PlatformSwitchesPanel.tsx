// PlatformSwitchesPanel.tsx -- Settings → General's platform switches card
// (technical plan §40.2's amendment), below the autonomy freeze card: the
// deployment's own surfaces -- Slack, Linear and GitHub ingress, GitHub
// outbound, the MCP surface and its two client-registration mechanisms --
// each of which an administrator can turn off at runtime during an
// incident, with no restart, and clear later.
//
// Every role sees every switch (GET /api/platform-switches, authz.
// ActionViewSessions: anyone can see why a surface is quiet); an
// administrator also sees Turn off, with a required reason, on a line that
// is on, and Clear on a line an administrator turned off (authz.
// ActionManagePlatformSwitches, admin only). The server is the authority: a
// non-admin's controls are hidden here and refused there. Nothing here
// turns a surface on: a line is on only when the server reads it on
// (platformSwitchesFormat.ts), and clearing returns a switch to its
// configured value, never beyond it.
//
// # Rendering safety
//
// A switch's reason (an administrator's free text) and the display name of
// whoever turned it off render through the plain-text T component
// (truncateForDisplay), never dangerouslySetInnerHTML; the reason textarea
// binds to a controlled input's value, which React never interprets as
// markup.
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'

import type { PlatformSwitch, PlatformSwitches } from '@narvi/contracts/rest-dtos'

import { getPlatformSwitches, postClearPlatformSwitch, postTurnPlatformSwitchOff } from '../api/endpoints'
import { ApiError } from '../api/http'
import { decisionInboxQueryKeys, platformSwitchQueryKeys } from '../api/queryKeys'
import { MAX_SWITCH_REASON_CHARS, chipClass, clearOutcomeText, mcpInactive, reasonProblem, switchLabel, switchLines, turnOffEffectText, type SwitchLine } from './platformSwitchesFormat'
import { truncateForDisplay } from './textSafety'
import { LocalDateTime } from './Timestamp'

const MAX_FIELD_CHARS = 500

function T({ text }: { text: string }) {
  return <>{truncateForDisplay(text, MAX_FIELD_CHARS)}</>
}

const SMALL_BTN = { padding: '2px 9px', fontSize: 'var(--text-label)' } as const

/** The confirmation a line has open: Turn off's reason form, or Clear's confirmation. */
type Open = { name: PlatformSwitch['name']; action: 'off' | 'clear' } | null

/**
 * PlatformSwitchLine renders one switch: its name, what it covers, its
 * state, and -- for an administrator -- its one action. Exported for
 * direct render-safety testing (__tests__/platformSwitchesPanel.test.tsx).
 */
export function PlatformSwitchLine({ line, inactive }: { line: SwitchLine; inactive: boolean }) {
  return (
    // An inactive mechanism reads in --muted, its words saying why: text has
    // two colors, never a faded third (mockups decision 65).
    <div style={{ minWidth: 0, flex: '1 1 auto', color: inactive ? 'var(--muted)' : undefined }}>
      <b>{line.label}</b>{' '}
      <span className={`chip ${chipClass(line.kind)}`}>
        <span className="dot" />
        {line.chip}
      </span>
      {line.runtimeOff !== undefined && (
        <span style={{ fontSize: 'var(--text-body)' }}>
          {' '}
          since {line.runtimeOff.at !== null ? <LocalDateTime value={line.runtimeOff.at} /> : line.runtimeOff.since} by <T text={line.runtimeOff.by} />: <T text={line.runtimeOff.reason} />
          {line.runtimeOff.alsoOffInConfiguration ? ' (also off in configuration)' : ''}
        </span>
      )}
      {(line.covers !== '' || inactive) && (
        <div className="ph">
          {line.covers}
          {inactive ? `${line.covers !== '' ? ' · ' : ''}inactive while the MCP surface is off` : ''}
        </div>
      )}
    </div>
  )
}

/**
 * PlatformSwitchesPanel is the card itself. role is the signed-in caller's
 * (GET /api/me); only an administrator is offered Turn off and Clear, each
 * behind a confirmation. Both answer every switch, written straight into
 * the cache, and the decision inbox is refetched, since GitHub outbound
 * decides what it can read of a pull request. A 409 means another
 * administrator acted first, so the cached list is stale: it is refetched,
 * the confirmation closes, and the card shows the state the server holds
 * beside the server's own message. Either action's success clears the other's error.
 */
export function PlatformSwitchesPanel({ role }: { role: string | undefined }) {
  const queryClient = useQueryClient()
  const [open, setOpen] = useState<Open>(null)
  const [reason, setReason] = useState('')
  const isAdmin = role === 'admin'

  const query = useQuery({
    queryKey: platformSwitchQueryKeys.list(),
    queryFn: ({ signal }) => getPlatformSwitches(signal),
  })

  const settle = (updated: PlatformSwitches) => {
    queryClient.setQueryData(platformSwitchQueryKeys.list(), updated)
    void queryClient.invalidateQueries({ queryKey: decisionInboxQueryKeys.list() })
    setOpen(null)
    setReason('')
  }
  const refetchIfStale = (error: unknown) => {
    if (error instanceof ApiError && error.status === 409) {
      void queryClient.invalidateQueries({ queryKey: platformSwitchQueryKeys.list() })
      setOpen(null)
      setReason('')
    }
  }

  const turnOff = useMutation({
    mutationFn: ({ name, reason: why }: { name: PlatformSwitch['name']; reason: string }) => postTurnPlatformSwitchOff(name, { reason: why }),
    onSuccess: (updated) => {
      settle(updated)
      clear.reset()
    },
    onError: refetchIfStale,
  })

  const clear = useMutation({
    mutationFn: (name: PlatformSwitch['name']) => postClearPlatformSwitch(name),
    onSuccess: (updated) => {
      settle(updated)
      turnOff.reset()
    },
    onError: refetchIfStale,
  })

  const pending = turnOff.isPending || clear.isPending
  const lines = switchLines(query.isSuccess ? query.data : undefined)
  const inactiveMCP = mcpInactive(lines)
  const problem = reasonProblem(reason)

  const toggle = (name: PlatformSwitch['name'], action: 'off' | 'clear') => {
    setOpen(open?.name === name && open.action === action ? null : { name, action })
    setReason('')
  }

  return (
    <div className="panel">
      <h4>Platform switches</h4>
      <p className="ph">platform-wide · audited · turned off and cleared here, never on beyond the deployment's configuration</p>
      <p className="ph">
        Turning a surface off stops it at once, on every replica, as if the deployment had it off, with no restart. Its webhooks are refused, and the messages Narvi queues for it wait and are sent once the switch is cleared; an automatic re-review that falls due meanwhile is dropped, so re-run it after clearing. Clearing returns
        a surface to its configured value, never beyond it.
      </p>
      {query.isPending && <p className="rail-empty">Loading…</p>}
      {query.isError && <p className="sidebar-notice">The switches could not be read. Whenever the server cannot read them, it reads every surface below as off.</p>}
      {!query.isPending && (
        <div>
          {lines.map((line) => {
            const sw = line.reported
            const canTurnOff = isAdmin && line.kind === 'on'
            const canClear = isAdmin && line.kind === 'off_runtime' && sw !== undefined
            const offOpen = canTurnOff && open?.name === line.name && open.action === 'off'
            const clearOpen = canClear && open?.name === line.name && open.action === 'clear'
            const reasonId = `platform-switch-reason-${line.name}`
            return (
              <div key={line.name} className="tplrow" style={line.nested ? { paddingLeft: 24 } : undefined}>
                <PlatformSwitchLine line={line} inactive={line.nested && inactiveMCP} />
                {canTurnOff && !offOpen && (
                  <button type="button" className="btn" style={SMALL_BTN} disabled={pending} onClick={() => toggle(line.name, 'off')}>
                    Turn off
                  </button>
                )}
                {canClear && !clearOpen && (
                  <button type="button" className="btn" style={SMALL_BTN} disabled={pending} onClick={() => toggle(line.name, 'clear')}>
                    Clear
                  </button>
                )}
                {offOpen && (
                  <div style={{ display: 'flex', flexDirection: 'column', gap: 8, flexBasis: '100%' }}>
                    <p className="ph">{turnOffEffectText(line.name)}</p>
                    <label className="ph" htmlFor={reasonId}>
                      Reason (required, at most {MAX_SWITCH_REASON_CHARS} characters)
                    </label>
                    <textarea id={reasonId} value={reason} rows={2} onChange={(e) => setReason(e.target.value)} />
                    {reason !== '' && problem !== null && (
                      <p className="ph" role="alert">
                        {problem}
                      </p>
                    )}
                    <div className="btnrow">
                      <button type="button" className="btn danger" disabled={pending || problem !== null} onClick={() => turnOff.mutate({ name: line.name, reason: reason.trim() })}>
                        {turnOff.isPending ? 'Turning off…' : `Turn off ${line.label}`}
                      </button>
                      <button type="button" className="btn" disabled={pending} onClick={() => toggle(line.name, 'off')}>
                        Cancel
                      </button>
                    </div>
                  </div>
                )}
                {clearOpen && sw !== undefined && query.isSuccess && (
                  <div style={{ display: 'flex', flexDirection: 'column', gap: 8, flexBasis: '100%' }}>
                    <p className="ph">{clearOutcomeText(sw, query.data.switches)}</p>
                    <div className="btnrow">
                      <button type="button" className="btn danger" disabled={pending} onClick={() => clear.mutate(line.name)}>
                        {clear.isPending ? 'Clearing…' : 'Confirm clear'}
                      </button>
                      <button type="button" className="btn" disabled={pending} onClick={() => toggle(line.name, 'clear')}>
                        Cancel
                      </button>
                    </div>
                  </div>
                )}
              </div>
            )
          })}
        </div>
      )}
      {query.isSuccess && !isAdmin && (
        <p className="ph" style={{ marginTop: 4 }}>
          Admin only. Your role can see the switches but not turn one off or clear it -- enforced by the server, not merely hidden on this screen.
        </p>
      )}
      {turnOff.isError && <MutationError label={switchLabel(turnOff.variables.name)} error={turnOff.error} />}
      {clear.isError && <MutationError label={switchLabel(clear.variables)} error={clear.error} />}
      <p className="ph" style={{ marginTop: 8 }}>
        The configured value is the one of the server that answered this page. Turning a surface on beyond its configuration is a deployment change, not a switch here.
      </p>
    </div>
  )
}

function MutationError({ label, error }: { label: string; error: unknown }) {
  return (
    <p className="sidebar-notice" role="alert">
      {label}: {error instanceof ApiError ? <T text={error.message} /> : 'the change failed. Try again.'}
    </p>
  )
}
