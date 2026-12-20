package decisiontrace

import (
	"cmp"
	"errors"
	"slices"
	"time"
)

// Aggregated reports whether the aggregate of units' presence (technical
// plan §52.7) counts units of kind: the kinds whose origin names something
// that outlives one request (pi's and Narvi's own text, a tool's
// declaration, a skill, a repository's file) and whose version is public,
// a git id or a sha256 of platform text. The other kinds are positions in
// one request: a turn's prompt, a tool's or a sub-agent's result, the
// assistant's text, its thinking and background spans, whose origin is a
// call id or a position and whose version is keyed content. They are never
// aggregated, nor is a kind this release does not know, so the aggregate
// serves no keyed digest of content.
func Aggregated(kind UnitKind) bool { return publicVersion[kind] }

// StepPresence is one step's manifest as the aggregate reads it: its lane
// and index, whether its request was seen and segmented, its presence as
// stored (a delta, or the full listing when Rebased), and when it was
// recorded.
type StepPresence struct {
	StepID     string
	Lane       string
	Index      int
	Capture    Capture
	Segmented  bool
	Rebased    bool
	Entered    []Unit
	Left       []int
	RecordedAt time.Time
}

// TurnPresence is one turn as the aggregate reads it: its session, its id,
// the manifests read of it, and how many of its steps have a manifest
// (Traced) and how many have none (Untraced: every step of a turn on a
// runtime that records none, OpenCode's, and any step of a pi turn whose
// manifest never landed). Traced may exceed len(Steps) when the read of the
// turn's manifests was bounded.
type TurnPresence struct {
	Session  string
	Turn     string
	Traced   int
	Untraced int
	Steps    []StepPresence
}

// OriginKey is a unit's origin key: its kind, the repository a file belongs
// to, and its origin (a path, a skill's name, a section's name, a tool's
// name).
type OriginKey struct {
	Kind   UnitKind
	Repo   string
	Origin string
}

// Presence is where a unit was over the steps folded: how many steps,
// turns and sessions held it in their context, at how many steps it
// entered, and when it was first and last seen (the recording time of
// those steps). Entered counts only the steps whose previous step's
// listing is known: a unit in a lane's first step entered there, and one
// that appears after a step whose request was not seen may have entered at
// either, so it is not counted as entering.
type Presence struct {
	Steps     int
	Turns     int
	Sessions  int
	Entered   int
	FirstSeen time.Time
	LastSeen  time.Time
}

// VersionPresence is one version of an origin and its presence.
type VersionPresence struct {
	Version string
	Presence
}

// OriginPresence is one origin's presence, over all its versions, and the
// presence of each version: the most recently seen first, at most the
// bound Result was given, out of VersionCount.
type OriginPresence struct {
	OriginKey
	Presence
	Versions     []VersionPresence
	VersionCount int
}

// Coverage is what the presence counts are over: every step of the turns
// read, on any runtime (Steps), those with a manifest (Traced), and those
// whose listing the fold read (Folded: its request recorded and segmented,
// its listing complete). A manifest whose capture is missing, whose
// request was not segmented, or whose listing cannot be rebuilt says
// nothing of its units, so it is traced and not folded.
type Coverage struct {
	Steps  int
	Traced int
	Folded int
}

// Share is the share of steps whose listing the presence counts read,
// Folded over Steps; false when there is no step.
func (c Coverage) Share() (float64, bool) {
	if c.Steps == 0 {
		return 0, false
	}
	return float64(c.Folded) / float64(c.Steps), true
}

// Aggregate is the presence of every unit over the turns folded: the
// coverage, the origins (the most present first, at most the bound Result
// was given) and how many origins there are in all.
type Aggregate struct {
	Coverage    Coverage
	Origins     []OriginPresence
	OriginCount int
}

// ErrSessionNotGrouped is Add's answer to a turn of a session whose turns
// were already added and left: the sessions a unit was in are counted on
// the assumption that each session's turns come together.
var ErrSessionNotGrouped = errors.New("decisiontrace: a session's turns are added together")

// Aggregator folds turns, one at a time, into each unit's presence
// (technical plan §52.7). It reads only what it is given, holds each
// lane's listing while it folds that lane and each origin's tallies, and
// never a step's units once the step is folded.
//
// Its work is bounded by its input: a step costs at most its delta and its
// listing, each at most MaxUnitsPerStep units (Manifest.Validate bounds a
// stored manifest's units, and a lane whose listing would pass that bound
// is treated as unknown until its next full listing).
type Aggregator struct {
	kind       UnitKind
	coverage   Coverage
	origins    map[OriginKey]*originTally
	turn       int
	sessionSeq int
	session    string
	left       map[string]bool
}

// tally is a Presence being counted, with the last turn and session it
// was counted in.
type tally struct {
	Presence
	turn, session int
}

type originTally struct {
	tally
	versions map[string]*tally
}

// NewAggregator is an Aggregator counting every aggregated kind, or only
// kind when it is not empty.
func NewAggregator(kind UnitKind) *Aggregator {
	return &Aggregator{kind: kind, origins: map[OriginKey]*originTally{}, left: map[string]bool{}}
}

// counts reports whether the aggregator counts units of kind.
func (a *Aggregator) counts(kind UnitKind) bool {
	return Aggregated(kind) && (a.kind == "" || a.kind == kind)
}

// Add folds one turn: its coverage, then each lane's steps in index order.
// A session's turns must be added together: a turn of a session already
// left is refused with ErrSessionNotGrouped, and nothing of it is counted.
func (a *Aggregator) Add(t TurnPresence) error {
	if a.sessionSeq == 0 || t.Session != a.session {
		if a.left[t.Session] {
			return ErrSessionNotGrouped
		}
		if a.sessionSeq > 0 {
			a.left[a.session] = true
		}
		a.session = t.Session
		a.sessionSeq++
	}
	a.turn++
	traced := max(t.Traced, len(t.Steps))
	a.coverage.Steps += traced + max(t.Untraced, 0)
	a.coverage.Traced += traced

	steps := slices.Clone(t.Steps)
	slices.SortStableFunc(steps, func(x, y StepPresence) int {
		return cmp.Or(cmp.Compare(x.Lane, y.Lane), cmp.Compare(x.Index, y.Index), cmp.Compare(x.StepID, y.StepID))
	})
	var lane *laneFold
	for i, s := range steps {
		if i == 0 || s.Lane != steps[i-1].Lane {
			lane = &laneFold{a: a, present: map[int]Unit{}}
		}
		lane.step(s)
	}
	return nil
}

// versionKey is one version of one origin.
type versionKey struct {
	origin  OriginKey
	version string
}

// laneFold is one lane's listing while its steps are folded: the counted
// units present by ordinal, whether the listing is known, the index of the
// lane's last step read and of its last step folded, and the origins and
// versions that step held.
type laneFold struct {
	a            *Aggregator
	present      map[int]Unit
	complete     bool
	last         int
	observed     int
	prevOrigins  map[OriginKey]bool
	prevVersions map[versionKey]bool
}

// step reads one step of the lane. A step whose request was not seen
// (capture missing) or not segmented says nothing of its units: it is not
// folded, and the listing is kept for the step after, as the adapter keeps
// each unit's ordinal across it. A full listing replaces the listing; a
// delta applies to it only when it is known, with no step missing since.
func (lf *laneFold) step(s StepPresence) {
	if s.Index != lf.last+1 {
		lf.complete = false
	}
	lf.last = s.Index
	if s.Capture != CaptureRecorded || !s.Segmented {
		return
	}
	switch {
	case s.Rebased:
		clear(lf.present)
		lf.complete = true
	case !lf.complete:
		return
	default:
		for _, o := range s.Left {
			delete(lf.present, o)
		}
	}
	for _, u := range s.Entered {
		if lf.a.counts(u.Kind) {
			lf.present[u.Ordinal] = u
		}
	}
	if len(lf.present) > MaxUnitsPerStep {
		clear(lf.present)
		lf.complete = false
		return
	}
	lf.fold(s)
}

// fold counts the step's listing: each origin and each version it holds,
// once per step, entering when the lane's previous step was folded and did
// not hold it, or when this is the lane's first step.
func (lf *laneFold) fold(s StepPresence) {
	a := lf.a
	a.coverage.Folded++
	known := s.Index == 1 || lf.observed == s.Index-1
	origins := make(map[OriginKey]bool, len(lf.present))
	versions := make(map[versionKey]bool, len(lf.present))
	for _, u := range lf.present {
		o := OriginKey{Kind: u.Kind, Repo: u.Repo, Origin: u.Origin}
		origins[o] = true
		versions[versionKey{origin: o, version: u.Version}] = true
	}
	for o := range origins {
		a.originTally(o).count(a.turn, a.sessionSeq, s.RecordedAt, known && !lf.prevOrigins[o])
	}
	for v := range versions {
		ot := a.originTally(v.origin)
		vt := ot.versions[v.version]
		if vt == nil {
			vt = &tally{}
			ot.versions[v.version] = vt
		}
		vt.count(a.turn, a.sessionSeq, s.RecordedAt, known && !lf.prevVersions[v])
	}
	lf.prevOrigins, lf.prevVersions = origins, versions
	lf.observed = s.Index
}

func (a *Aggregator) originTally(o OriginKey) *originTally {
	t := a.origins[o]
	if t == nil {
		t = &originTally{versions: map[string]*tally{}}
		a.origins[o] = t
	}
	return t
}

// count adds one step, of turn and session, recorded at at.
func (t *tally) count(turn, session int, at time.Time, entered bool) {
	t.Steps++
	if t.turn != turn {
		t.Turns++
		t.turn = turn
	}
	if t.session != session {
		t.Sessions++
		t.session = session
	}
	if entered {
		t.Entered++
	}
	if t.FirstSeen.IsZero() || at.Before(t.FirstSeen) {
		t.FirstSeen = at
	}
	if at.After(t.LastSeen) {
		t.LastSeen = at
	}
}

// Result is the aggregate so far: the origins ordered by the steps they
// were in (most first), then by when they were last seen (latest first),
// then by kind, repository and origin, at most maxOrigins of them; each
// origin's versions by when they were last seen (latest first), then by
// steps, then by version, at most maxVersions of them.
func (a *Aggregator) Result(maxOrigins, maxVersions int) Aggregate {
	out := Aggregate{Coverage: a.coverage, OriginCount: len(a.origins)}
	origins := make([]OriginPresence, 0, len(a.origins))
	for o, t := range a.origins {
		op := OriginPresence{OriginKey: o, Presence: t.Presence, VersionCount: len(t.versions)}
		op.Versions = make([]VersionPresence, 0, len(t.versions))
		for v, vt := range t.versions {
			op.Versions = append(op.Versions, VersionPresence{Version: v, Presence: vt.Presence})
		}
		slices.SortFunc(op.Versions, func(x, y VersionPresence) int {
			return cmp.Or(y.LastSeen.Compare(x.LastSeen), cmp.Compare(y.Steps, x.Steps), cmp.Compare(x.Version, y.Version))
		})
		op.Versions = op.Versions[:min(len(op.Versions), max(maxVersions, 0))]
		origins = append(origins, op)
	}
	slices.SortFunc(origins, func(x, y OriginPresence) int {
		return cmp.Or(cmp.Compare(y.Steps, x.Steps), y.LastSeen.Compare(x.LastSeen),
			cmp.Compare(x.Kind, y.Kind), cmp.Compare(x.Repo, y.Repo), cmp.Compare(x.Origin, y.Origin))
	})
	out.Origins = origins[:min(len(origins), max(maxOrigins, 0))]
	return out
}
