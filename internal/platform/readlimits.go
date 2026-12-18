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

// MaxTurnStepsListed is the most step manifests GET
// /api/sessions/{sessionID}/turns/{turnID}/steps returns for one turn
// (technical plan §52.3): the first this many, in lane and step order, with
// the response's truncated set when the turn has more. The first and not
// the last, because a step's listing is folded from its lane's rebased
// step and every delta after it: dropping the start would leave the rest
// incomplete. A count, not a size: a delta step is about a kilobyte of
// JSON (the units that entered, the decision's actions); a rebased step
// lists its whole context, and a lane rebases at its start and at each
// compaction. A turn's model steps are bounded long before this by its
// spend cap and its deadline (§40.1, §5.4).
const MaxTurnStepsListed = 1000
