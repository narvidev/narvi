package addedmodel

import (
	"fmt"
	"slices"
	"time"
)

// ProbeState is one state of a probe of an added model
// (added_model_probes.status, migrations/000201).
type ProbeState string

// The probe's states: queued -> running -> passed | failed | inconclusive,
// and queued or running -> superseded.
const (
	// ProbeQueued: waiting for the runner of its pin, past its not_before.
	ProbeQueued ProbeState = "queued"
	// ProbeRunning: its session and turns exist; the runner reads them
	// each tick until every turn ended or the deadline passed.
	ProbeRunning ProbeState = "running"
	// ProbePassed: the model may serve at the pin its turns ran on, at
	// the efforts it kept.
	ProbePassed ProbeState = "passed"
	// ProbeFailed: its turns proved the model cannot serve; its reason is
	// the verdict.
	ProbeFailed ProbeState = "failed"
	// ProbeInconclusive: its turns proved nothing either way; retried
	// after a backoff, up to a cap.
	ProbeInconclusive ProbeState = "inconclusive"
	// ProbeSuperseded: a newer revision, or a retire, made it moot. Status
	// never reads one.
	ProbeSuperseded ProbeState = "superseded"
)

// IsOpen reports whether s is queued or running: the states the open
// index (added_model_probes_one_open_idx) holds one of per revision and
// pin.
func (s ProbeState) IsOpen() bool { return s == ProbeQueued || s == ProbeRunning }

// ProbeTrigger is an event applied to the probe machine.
type ProbeTrigger string

// The probe machine's triggers.
const (
	// ProbeStart: the runner created its session (queued -> running).
	ProbeStart ProbeTrigger = "start"
	// ProbePass, ProbeFail and ProbeEndInconclusive: the runner wrote its
	// verdict (running -> passed, failed, inconclusive).
	ProbePass            ProbeTrigger = "pass"
	ProbeFail            ProbeTrigger = "fail"
	ProbeEndInconclusive ProbeTrigger = "inconclusive"
	// ProbeSupersede: a newer revision or a retire (queued or running ->
	// superseded).
	ProbeSupersede ProbeTrigger = "supersede"
)

// probeTransitions is the probe machine: every edge, and nothing else.
var probeTransitions = map[ProbeState]map[ProbeTrigger]ProbeState{
	ProbeQueued: {
		ProbeStart:     ProbeRunning,
		ProbeSupersede: ProbeSuperseded,
	},
	ProbeRunning: {
		ProbePass:            ProbePassed,
		ProbeFail:            ProbeFailed,
		ProbeEndInconclusive: ProbeInconclusive,
		ProbeSupersede:       ProbeSuperseded,
	},
}

// ProbeTransition is the state trigger takes a probe at from to, or an
// error naming the forbidden edge.
func ProbeTransition(from ProbeState, trigger ProbeTrigger) (ProbeState, error) {
	to, ok := probeTransitions[from][trigger]
	if !ok {
		return "", fmt.Errorf("addedmodel: probe transition %s on %s is not an edge of the probe machine", trigger, from)
	}
	return to, nil
}

// ProbeCause is why a probe was queued (added_model_probes.trigger).
type ProbeCause string

// The causes. Added, edited and requested are a person's write; the
// runner's own, runtime_changed and retry, are automatic and held by the
// autonomy freeze (technical plan §40.2).
const (
	CauseAdded          ProbeCause = "added"
	CauseEdited         ProbeCause = "edited"
	CauseRequested      ProbeCause = "requested"
	CauseRuntimeChanged ProbeCause = "runtime_changed"
	CauseRetry          ProbeCause = "retry"
)

// Automatic reports whether c starts without a person asking right then:
// the autonomy freeze holds such a probe queued.
func (c ProbeCause) Automatic() bool { return c == CauseRuntimeChanged || c == CauseRetry }

// CauseForRevision is the cause of the probe a person's write queues for a
// row at revision: added for the first revision, edited for any later one
// (an edit, a default picked, a restore, or a confirmation of an edit's
// prices).
func CauseForRevision(revision int32) ProbeCause {
	if revision <= 1 {
		return CauseAdded
	}
	return CauseEdited
}

// ProbeEfforts is the order a probe runs the row's efforts in, one turn
// each: the default first -- the turn that also makes the read-only tool
// call -- then every other declared effort in pi's order.
func ProbeEfforts(declared []string, defaultEffort string) []string {
	out := make([]string, 0, len(declared))
	out = append(out, defaultEffort)
	for _, e := range efforts {
		if e != defaultEffort && slices.Contains(declared, e) {
			out = append(out, e)
		}
	}
	return out
}

// Probe is what Status reads of one stored probe of the row's current
// revision.
type Probe struct {
	State ProbeState
	// QueuedFor is the pin of the binary that queued it
	// (queued_for_version), the pin an open probe is at.
	QueuedFor string
	// RuntimeVersion is the pin its turns ran on, "" until its verdict
	// and for a verdict with no single version (no turn ran, or a turn
	// recorded none, or two).
	RuntimeVersion string
	// Reason is a failed probe's verdict or why it was inconclusive.
	Reason string
	// Kept is a passed probe's kept efforts.
	Kept []string
	// FinishedAt is when its verdict was written, zero while open: a
	// retry after an inconclusive probe waits a backoff from it.
	FinishedAt time.Time
}

// At reports whether p is a probe at pin: a finished one whose turns ran
// at pin; an open one, or a finished one with no single version of its
// turns (one that failed before any turn, say), queued at pin.
func (p Probe) At(pin string) bool {
	if p.State.IsOpen() || p.RuntimeVersion == "" {
		return p.QueuedFor == pin
	}
	return p.RuntimeVersion == pin
}
