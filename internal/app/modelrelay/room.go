package modelrelay

import (
	"sync"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/domain/modelrelay"
)

// The bounds on what one replica holds for the calls it relays, whoever
// makes them.
const (
	// maxCalls is how many calls a replica relays at once.
	maxCalls = 16
	// maxHeldBytes bounds the bodies a replica holds at once, from their
	// first byte until the provider has begun its answer. A body is held
	// twice while it is admitted, as it came and as it leaves, and counts so:
	// 16 of the longest kind would be the whole memory a replica is given.
	maxHeldBytes = 64 << 20
	// runPart is the part of both that one run takes at most: one in so
	// many. A call takes its place before its body has come and before
	// anything is reserved for it, so without it one host that sends slowly
	// would keep every other review out, at no cost. Half is what one body of
	// the longest kind takes.
	runPart = 2
)

// The reasons of a replica that sends a call back, whoever made it: another
// replica, or this one later, can take it.
const (
	reasonReplicaFull  modelrelay.Reason = "replica_full"
	reasonShuttingDown modelrelay.Reason = "shutting_down"
)

// run is an attempt under one issuance of its tokens. What an earlier
// issuance still holds is not the next one's.
type run struct {
	scopeID  pgtype.UUID
	issuance int32
}

// share is some calls and the bytes held for them.
type share struct {
	calls int
	bytes int64
}

func (s share) plus(o share) share { return share{s.calls + o.calls, s.bytes + o.bytes} }

// over says whether s is more than one part in so many of the replica's room.
func (s share) over(part int) bool {
	return s.calls > maxCalls/part || s.bytes > int64(maxHeldBytes/part)
}

// room is what a replica has left for the calls it relays.
type room struct {
	mu    sync.Mutex
	taken share
	runs  map[run]share
}

// take gives a call of by its place, and bytes for its body, or a *Denial:
// ReasonCallsInFlight for a run at its part of the room, whose own calls are
// too many, reasonReplicaFull when all of them are.
func (r *room) take(by run, bytes int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	call := share{1, bytes}
	own, all := r.runs[by].plus(call), r.taken.plus(call)
	if own.over(runPart) {
		return &Denial{Reason: modelrelay.ReasonCallsInFlight}
	}
	if all.over(1) {
		return &Denial{Reason: reasonReplicaFull}
	}
	if r.runs == nil {
		r.runs = map[run]share{}
	}
	r.runs[by], r.taken = own, all
	return nil
}

// give returns part of what by has taken.
func (r *room) give(by run, part share) {
	r.mu.Lock()
	defer r.mu.Unlock()
	back := share{-part.calls, -part.bytes}
	r.taken = r.taken.plus(back)
	if left := r.runs[by].plus(back); left != (share{}) {
		r.runs[by] = left
	} else {
		delete(r.runs, by)
	}
}
