// StatePanel.tsx -- the Session view's state panel (§12.2 item 1;
// mockups decision 67), above the conversation on the raised level, and
// Stop session (decision 68), which the panel and the rail share. The
// panel's words and actions are statePanelModel.ts's model, and the actions
// that write run in useSessionActions.ts; this file renders them, a
// refusal, a 403 or a 409, with the server's text.
import { useEffect, useRef } from 'react'
import { Link } from '@tanstack/react-router'

import { COMPOSER_FIELD_ID, STOP_CONFIRM_TEXT, STOP_CONFIRM_TITLE, type PanelAction, type PanelModel, type Seg } from './statePanelModel'
import { isSafeHref } from './urlSafety'
import type { PanelActionsState, StopPlace, StopSessionState } from './useSessionActions'

function reveal(id: string | null): void {
  if (id === null) return
  const el = document.getElementById(id)
  if (el === null) return
  el.scrollIntoView({ block: 'center' })
  if (el instanceof HTMLElement) el.focus({ preventScroll: true })
}

/** StopConfirm is the confirmation Stop session asks first (decision 68): it says it also stops every session this one started. */
export function StopConfirm({ pending, onCancel, onConfirm }: { pending: boolean; onCancel: () => void; onConfirm: () => void }) {
  const cancelRef = useRef<HTMLButtonElement | null>(null)
  useEffect(() => cancelRef.current?.focus(), [])
  return (
    <div className="dialog" role="alertdialog" aria-labelledby="stop-confirm-title" aria-describedby="stop-confirm-text">
      <div className="dlg-head">
        <b id="stop-confirm-title">{STOP_CONFIRM_TITLE}</b>
      </div>
      <p className="ph" id="stop-confirm-text">
        {STOP_CONFIRM_TEXT}
      </p>
      <div className="btnrow">
        <button type="button" className="btn" ref={cancelRef} onClick={onCancel}>
          Cancel
        </button>
        <button type="button" className="btn danger" disabled={pending} onClick={onConfirm}>
          {pending ? 'Stopping…' : 'Stop session'}
        </button>
      </div>
    </div>
  )
}

/** StopOutcome says, where the stop was asked, what the request answered, or why it was refused. */
function StopOutcome({ stop, place }: { stop: StopSessionState; place: StopPlace }) {
  if (stop.askedAt !== place) return null
  if (stop.refusal !== null) {
    return (
      <p className="sp-refusal" role="alert">
        {stop.refusal}
      </p>
    )
  }
  if (stop.reached !== null) {
    return (
      <p className="sp-note" role="status">
        Stop requested: {stop.reached === 1 ? 'this session' : `this session and ${stop.reached - 1} it started`}.
      </p>
    )
  }
  return null
}

/** StopSessionControl is the rail's Stop session: the button, then its confirmation, then what the server answered. */
export function StopSessionControl({ stop }: { stop: StopSessionState }) {
  return (
    <>
      {stop.confirming === 'rail' ? (
        <StopConfirm pending={stop.pending} onCancel={stop.cancel} onConfirm={stop.confirm} />
      ) : (
        <div className="btnrow">
          <button type="button" className="btn danger" onClick={() => stop.ask('rail')}>
            Stop session
          </button>
        </div>
      )}
      <StopOutcome stop={stop} place="rail" />
    </>
  )
}

function Segs({ segs }: { segs: readonly Seg[] }) {
  return (
    <>
      {segs.map((s, i) =>
        typeof s === 'string' ? (
          s
        ) : (
          <span key={i} className="nw">
            {s.nw}
          </span>
        ),
      )}
    </>
  )
}

/** Where the panel's actions that go somewhere in the view lead. */
export interface PanelTargets {
  /** The open turn's card, for Jump to live and Open turn. */
  liveTurnId: string | null
  /** The open call, for Open call. */
  openCallId: string | null
  /** The failed run's card, for Open failure. */
  failureId: string | null
  /** The plan awaiting approval, for Approve & build. */
  planId: string | null
}

export interface StatePanelViewProps {
  sessionId: string
  model: PanelModel
  targets: PanelTargets
  actions: PanelActionsState
  stop: StopSessionState
  onReadAgain: () => void
  /** Opens the Timeline on an element (Jump to live, Open call, Open turn, Open failure); the panel scrolls to it in place when none is given. */
  onOpen?: (elementId: string) => void
}

export interface PanelActionButtonProps {
  action: PanelAction
  sessionId: string
  targets: PanelTargets
  actions: PanelActionsState
  stop: StopSessionState
  onReadAgain: () => void
  onOpen?: (elementId: string) => void
}

/**
 * PanelActionButton is one of the panel's actions, as the panel offers it:
 * a link for what opens another view, a button for the rest, those that
 * write run through usePanelActions, so the Summary's For you, which offers
 * the panel's own actions, sends and reads back exactly as the panel does.
 */
export function PanelActionButton({ action: a, sessionId, targets, actions, stop, onReadAgain, onOpen }: PanelActionButtonProps) {
  const cls = a.kind === 'stop' ? 'btn danger' : a.filled ? 'btn primary' : 'btn'
  const open = (id: string | null): void => {
    if (id === null) return
    if (onOpen !== undefined) onOpen(id)
    else reveal(id)
  }
  switch (a.kind) {
    case 'open_plan':
      return (
        <Link to="/session/$sessionId/plan" params={{ sessionId }} className={cls}>
          {a.label}
        </Link>
      )
    case 'open_runs':
      return (
        <Link to="/session/$sessionId/runs" params={{ sessionId }} className={cls}>
          {a.label}
        </Link>
      )
    case 'open_pr':
      return a.href !== undefined && isSafeHref(a.href) ? (
        <a className={cls} href={a.href} target="_blank" rel="noreferrer noopener">
          {a.label}
        </a>
      ) : null
    case 'stop':
      return stop.confirming === 'panel' ? null : (
        <button type="button" className={cls} onClick={() => stop.ask('panel')}>
          {a.label}
        </button>
      )
    default: {
      const run = (): void => {
        if (a.kind === 'approve' && targets.planId !== null) actions.approve(targets.planId)
        else if (a.kind === 'resume') actions.resume()
        else if (a.kind === 'read_again') onReadAgain()
        else if (a.kind === 'reply') reveal(COMPOSER_FIELD_ID)
        else if (a.kind === 'open_call') open(targets.openCallId ?? targets.liveTurnId)
        else if (a.kind === 'open_failure') open(targets.failureId)
        else open(targets.liveTurnId)
      }
      const writes = a.kind === 'approve' || a.kind === 'resume'
      return (
        <button type="button" className={cls} disabled={writes && actions.pending} onClick={run}>
          {writes && actions.pending ? `${a.label}…` : a.label}
        </button>
      )
    }
  }
}

/** StatePanelView renders the panel's model: what happened, then what happens next, who may act and the actions on one row, one filled at most. */
export function StatePanelView({ sessionId, model, targets, actions, stop, onReadAgain, onOpen }: StatePanelViewProps) {
  function button(a: PanelAction) {
    return <PanelActionButton key={a.kind} action={a} sessionId={sessionId} targets={targets} actions={actions} stop={stop} onReadAgain={onReadAgain} onOpen={onOpen} />
  }

  return (
    <section className="spanel" aria-label="Where the session stands">
      <div className="sp">
        <div className="sp-what">
          <span className={`overline ${model.tone}`}>
            {model.mark === null ? (
              <span className="smark spk" aria-hidden="true">
                <i className="sdot" />
              </span>
            ) : (
              <span className="smark" aria-hidden="true">
                {model.mark}
              </span>
            )}
            {model.overline}
          </span>
          <p className="sp-fact">
            <Segs segs={model.fact} />
          </p>
          {model.when !== null && (
            <span className="sp-when">
              <Segs segs={model.when} />
            </span>
          )}
        </div>
        <div className="sp-next">
          {model.next !== null && (
            <p>
              <Segs segs={model.next} />
            </p>
          )}
          {model.who !== null && <span className="sp-who">{model.who}</span>}
          {model.actions.length > 0 && <div className="btnrow">{model.actions.map(button)}</div>}
          {stop.confirming === 'panel' && model.actions.some((a) => a.kind === 'stop') && <StopConfirm pending={stop.pending} onCancel={stop.cancel} onConfirm={stop.confirm} />}
          {actions.refusal !== null && (
            <p className="sp-refusal" role="alert">
              {actions.refusal}
            </p>
          )}
          <StopOutcome stop={stop} place="panel" />
        </div>
      </div>
    </section>
  )
}
