// Package pi implements ports.AgentRuntime on pi, the agent runtime that
// replaces OpenCode (technical plan §45.3, D-14), behind the same
// anti-corruption contract (§7): pi's RPC records in, the same AgentEvent
// vocabulary out. Its choices are recorded in docs/DECISIONS.md.
//
// A turn:
//
//  1. resolves its conversation: the prompt's conversation id, which is
//     pi's session id, or a fresh UUID; it is reported at once;
//  2. picks its mode (plan for a plan-mode turn, sentinel_fix for a
//     capability-restricted session, build otherwise) and refuses, before
//     anything is sent, a turn needing a capability this runtime does not
//     declare (a backstop to the dispatch refusal);
//  3. fetches the session's provider credentials again (its API keys and
//     the ChatGPT link's access token), and starts a new pi process on the
//     same session when there is none, or its mode, session, credentials or
//     declared models (the prompt's models, written to its models file,
//     technical plan §45.3) differ: the previous one is stopped, its exit confirmed,
//     first. A
//     fresh process's get_state tells whether the session was resumed,
//     new, or named but not held (pi creates a missing one silently); the
//     resolution is logged and counted;
//  4. selects its model and effort through set_model and
//     set_thinking_level, confirmed by get_state (the session's default
//     model when the turn names none, the catalogue's default level, or a
//     declared model's own, when it names no effort); a refusal ends the
//     turn failed, its refusal model_refused or effort_not_applied;
//  5. sends its prompt, and translates pi's events until agent_settled,
//     never agent_end, which retries and compaction follow;
//  6. emits every step_finish of the turn, then its one
//     execution_complete.
//
// pi's records reach this package on piproc's reading goroutine, which
// only queues them; one consumer per process translates them, so nothing
// pi writes ever calls the sink on the reading goroutine. Cost is per
// message (one step_finish per assistant message_end, per successful
// compaction, per usage entry inside a turn), never a cumulative session
// total, so nothing is re-anchored after a resume or a replacement; an
// unpriced model, or one neither the catalogue lists nor the turn
// declares, reports usd null, never 0. Prompt-cache
// warming is stopped by Narvi's extension; a usage entry outside a turn is
// a breach, the process stopped, warned about and counted. pi's own
// retries and overflow compaction stand; this adapter retries nothing, and
// has no inactivity fallback: pi's exit is seen directly, and
// turn_deadline bounds a turn.
package pi
