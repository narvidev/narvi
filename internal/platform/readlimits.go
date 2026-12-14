package platform

// MaxTurnsListed is the most turns GET /api/sessions/{sessionID}/turns
// returns for one session (technical plan §45.3): the newest this many,
// oldest first, with the response's truncated set when the session has
// more. A count, not a size: the read is one indexed query on the
// session's turns, and each turn it serves is a handful of short columns
// (ids, timestamps, a model id, an effort, a runtime and its version),
// about 400 bytes of JSON, so the bound keeps the response near 200 KB.
//
// Why newest and not oldest: the web timeline joins this read to its turn
// cards to show each turn's runtime line, and it refreshes the read as a
// running session's turns end, so the turns that must never fall out are
// the latest ones, the live turn's included. Past the bound, the oldest
// turns of the session show no runtime line; nothing else reads this
// route.
//
// Why 500 is enough: the timeline mounts only a session's newest 30 turn
// cards (Timeline.tsx's MAX_RENDERED_TURNS), and a card exists only for a
// turn that reached a sandbox, so the newest 500 turns cover every mounted
// card unless more than 470 of the newest turns ended without running
// (refused or cancelled while pending). A session's turns are its prompts, plan builds, review attempts
// and reminders, and its actor already reads every one of them on each
// round (ListTurnsForSession). Raise it, rather than paginate, if the
// timeline ever mounts more: one read per refresh is what keeps the
// timeline at one request.
const MaxTurnsListed = 500
