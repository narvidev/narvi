// resume.ts -- Resume, the one-click continuation a failed or stopped turn
// offers (mockups decision 3, §12.2 item 1): the prompt it sends, and what
// the view says it does, the failed turn's card, the state panel and the
// decision inbox alike.

// The composer is what lets a person type their own follow-up; the
// "one-click Resume" here (decision 3) has no text box to draw
// a prompt from, so it sends this fixed, honestly-generic continuation
// instead -- CreateTurnRequest.prompt is required/non-null (unlike
// CreateSessionRequest.prompt), and the OpenCode conversation itself is
// what actually carries context forward on a live or restored sandbox
// (sessions.opencode_conversation_id, threaded automatically server-side,
// CreateTurnRequest's own doc comment), or, on a sandbox spawned fresh, the
// recap of the session's earlier turns the server prepends (technical plan
// §35.5) -- this string only needs to nudge the model to continue, not
// restate anything. Exported so DecisionInboxView.tsx's own needs_attention
// "Resume" action (a failed-session row, decision inbox §16.1) sends the
// exact same createTurn call the failed turn's card (Timeline.tsx) does, rather than
// a second, independently-drifting copy of this string.
export const RESUME_PROMPT = 'Resume — continue exactly where the previous turn left off.'

// RESUME_EXPLANATION is what Resume does, said alike for every reason a
// turn fails or is stopped, and so never "on a fresh sandbox": Resume sends
// a new turn (POST /api/sessions/{sessionID}/turns), which the session's
// actor dispatches to its sandbox while that sandbox can take it, and to a
// new one, restored or spawned fresh, otherwise (technical plan §3.3).
// After a timeout the sandbox generation is retired only when the timed-out
// turn had been re-sent to it (retireGenOfResentTurn, internal/app/
// sessionactor/timerfired.go): a turn its first dispatch's generation ran
// to its deadline leaves that sandbox live, and the next turn runs there. A
// stop retires the generation only when the agent did not confirm the
// turn's end within its grace (§3.3). Nor does it promise the conversation
// or the branch intact: a fresh sandbox clones the repository again and
// opens an empty conversation, its first prompt carrying a recap of the
// earlier turns, and the work not pushed is gone (§35.5,
// internal/app/sessionactor/continuity.go).
export const RESUME_EXPLANATION = "Resume sends a new turn asking the agent to continue where the last turn left off, on the session's sandbox if it can still take the turn, on a new one otherwise."
