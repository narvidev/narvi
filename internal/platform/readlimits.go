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

// The bounds of GET /api/decision-trace/units (technical plan §52.7), the
// aggregate of each unit's presence across a deployment's sessions. It is
// recomputed on each request from the step manifests, so these bound the
// work one request can do rather than page a stored result.
//
// MaxDecisionTraceTurnsFolded is the most turns it reads: the newest of its
// scope, whole, on any runtime. MaxDecisionTraceStepsFolded is the most
// step manifests it reads among them: it stops before a turn whose
// manifests (each turn's first MaxTurnStepsListed at most) would pass it,
// and says older turns were left out. A manifest holds at most
// decisiontrace.MaxUnitsPerStep units (its validation at write), and the
// fold touches each step's delta and its listing once, so a request does
// at most MaxDecisionTraceStepsFolded times three times that many unit
// operations, and on the shape pi's adapter sends (§52.3: tens of units a
// step) a few hundred thousand. 10,000 manifests are some 300 turns of 30
// model steps.
const (
	MaxDecisionTraceTurnsFolded = 1000
	MaxDecisionTraceStepsFolded = 10000
)

// MaxDecisionTraceOriginsListed is the most origins GET
// /api/decision-trace/units serves, the most present first, and
// MaxDecisionTraceVersionsListed the most versions it serves of each, the
// most recently seen first; each origin says how many versions it has, and
// the response how many origins. Together they keep a response under some
// 3 MB even with paths at their 1000-byte bound.
const (
	MaxDecisionTraceOriginsListed  = 500
	MaxDecisionTraceVersionsListed = 20
)

// The bounds of GET /api/model-router/readout (technical plan §50.6), on
// top of its window (Timeouts.ModelRouterReadoutWindow). It is recomputed
// on each request from session_routing, so these bound the work one
// request can do, as the decision trace's aggregate bounds its own.
//
// MaxModelRouterReadoutSessions is the most sessions it counts of the
// version it reads: the newest of the window, read through
// session_routing's (parameters_id, considered_at) index, the response's
// truncated set when the window holds more. The replay decides the same
// sessions again, so it is bounded by the same count. A session is a
// handful of short columns and a five-level distribution, and the replay
// one pure decision each: a readout of 10,000 sessions and 10,000 labels,
// replayed, answers in about half a second with the race detector on
// (TestModelRouterReadout_Bounds logs it), and 10,000 are more than a month
// of a deployment's sessions at the hundreds a day the router is designed
// for.
//
// MaxModelRouterReadoutLabels is the most labelled sessions the suggested
// factors read: the newest of the window, whichever version decided them,
// through the labelled sessions' own partial index, the suggestion's
// truncated set when there are more. A label is an administrator's, one
// session at a time, and about 80 are a useful start: the bound is reached
// only by a deployment labelling far past what calibration needs.
const (
	MaxModelRouterReadoutSessions = 10000
	MaxModelRouterReadoutLabels   = 10000
)
