// composerStatus.ts -- the composer's status line, above its field (mockups
// decision 5 as decision 71 amends it, §12.2 item 1).
import { HISTORY_NOT_READ_IN_FULL } from './statePanelModel'

/**
 * composerStatusLine is the one thing the composer's status line says, above
 * its field (mockups decision 5 as decision 71 amends it), in this order:
 * sending, a refusal with the server's text, who may write when this reader
 * may not (the panel's own line), the history still loading or its read
 * stopped short of its end (the panel's and the Summary's words), why Send is
 * locked (a turn queued or open, Send unlocking when it ends since the
 * server refuses a second open turn; or the session's state read again
 * after an action), or the sandbox's warmth.
 */
export function composerStatusLine(state: {
  sending: boolean
  refusal: string | null
  /** Who may write, when the view offers this reader no reply (sessionRights.ts's whoMayLine); null when it does. */
  mayNotWrite: string | null
  historyLoading: boolean
  /** True when the history, never read to its end, stopped being read short of it. */
  historyFailed: boolean
  hasOpenTurn: boolean
  /** Why Send is locked, in the line's words; null for a plain one. */
  lockLine: string | null
  sandboxStatus: string | null
}): { text: string; alert: boolean } {
  if (state.sending) return { text: 'Sending…', alert: false }
  if (state.refusal !== null) return { text: state.refusal, alert: true }
  if (state.mayNotWrite !== null) return { text: state.mayNotWrite, alert: false }
  if (state.historyLoading) return { text: "The session's history is still loading", alert: false }
  if (state.historyFailed) return { text: HISTORY_NOT_READ_IN_FULL, alert: false }
  if (state.hasOpenTurn) return { text: state.lockLine ?? 'Send unlocks when the open turn ends', alert: false }
  return { text: warmIndicator(state.sandboxStatus), alert: false }
}

/** warmIndicator says the sandbox's warmth as the server reports it (decision 5): it never fakes a warm-up. */
function warmIndicator(sandboxStatus: string | null): string {
  if (sandboxStatus === 'ready') return 'sandbox warm · 0s to dispatch'
  if (sandboxStatus === null) return 'sandbox will start when you send'
  if (sandboxStatus === 'pending' || sandboxStatus === 'spawning' || sandboxStatus === 'connecting' || sandboxStatus === 'booting') return 'sandbox warming up…'
  return `sandbox ${sandboxStatus}`
}
