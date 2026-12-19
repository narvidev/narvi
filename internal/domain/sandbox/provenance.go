package sandbox

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/narvidev/narvi/internal/domain/agentruntime"
)

// A restore brings back the sandbox-agent binary and the agent runtime the
// snapshot holds, whatever the control plane would boot today (technical
// plan §35.5b): a fresh start date does not make a snapshot's contents
// current. So a restore is decided on what the snapshot holds, as the
// agent that minted it reported it, in three states that are never
// collapsed -- compatible restores, incompatible is refused, and unknown
// is its own state, restored but never counted as compatible.

// The restore floors (technical plan §35.5b). Raising one is the one-line
// "refuse snapshots older than X"; a floor only ever rises, which is why a
// refused snapshot is cleared rather than kept for later.
const (
	// MinRestorableAgentProtocol is the oldest sandbox-agent protocol, the
	// contracts VERSION an agent was compiled with, whose snapshots a
	// restore accepts. 1.31.0 is the first protocol whose agents push a
	// session's branch through the control plane's push endpoint
	// (technical plan §30.4): no sandbox is served a write-capable
	// repository credential any more, so an older agent could not push,
	// and a restore of one would only be replaced at its next turn by the
	// control-plane push gate (internal/app/sessionactor's
	// controlplanepushgate.go). The floor refuses more than the gate would
	// replace: a review session's, a shadow session's and a no-branch
	// session's pre-1.31.0 snapshot is refused too, and its restorable
	// context lost, though the gate never holds those sessions. That is
	// deliberate: such a snapshot's credential cache may hold a creator
	// token written before this floor. Narvi is not deployed anywhere yet,
	// so no live lineage is affected today. 1.25.0, the first protocol
	// whose agents report it at all, was the floor before.
	MinRestorableAgentProtocol = "1.31.0"
	// MinRestorableRuntimeVersion is the oldest agent runtime version whose
	// snapshots a restore accepts; empty for no floor, as now.
	MinRestorableRuntimeVersion = ""
	// RestoreWhenProvenanceUnknown says what a restore of a snapshot whose
	// provenance is unknown does: restore. Every snapshot minted before the
	// agents that report it is unknown, and refusing them all would cost
	// every such session its context at once. Whether to refuse them is
	// decided once a fresh lineage carries a recap (technical plan §35.5),
	// from how many are restored (sandbox_snapshot_restore_total) and how
	// old they are (sandboxes.snapshot_minted_at).
	RestoreWhenProvenanceUnknown = true
)

// SnapshotProvenance is what a sandbox row records of the agent that
// minted its snapshot. Recorded is false when the row records nothing for
// this snapshot -- it predates the record, or the previous control-plane
// binary recorded the snapshot; AgentProtocol, RuntimeVersion and
// RuntimeName are then empty. A recorded snapshot whose agent reported
// nothing has Recorded true and all three empty.
//
// RuntimeName is the name of the agent runtime the minting agent reported
// it spawned (technical plan §45.3), keyed to the snapshot on its own:
// empty when the agent reported none, or one ValidRuntimeName refuses, and
// when the binary that recorded the snapshot recorded no name, even with
// Recorded true. A restore reads it through ranUnder: empty is OpenCode,
// the runtime every agent ran before it stated one.
type SnapshotProvenance struct {
	Recorded       bool
	AgentProtocol  string
	RuntimeVersion string
	RuntimeName    string
}

// RuntimeNamePattern is what an agent runtime's name a snapshot records
// must match: contracts 1.37.0's SnapshotReady.provenance.runtimeName
// pattern, a lower-case letter, then at most 31 lower-case letters, digits
// and hyphens.
const RuntimeNamePattern = `^[a-z][a-z0-9-]{0,31}$`

var runtimeNameRE = regexp.MustCompile(RuntimeNamePattern)

// ValidRuntimeName reports whether name is an agent runtime's name a
// snapshot may record (RuntimeNamePattern). The control plane records any
// other reported value as not reported, never as the snapshot's runtime.
func ValidRuntimeName(name string) bool {
	return runtimeNameRE.MatchString(name)
}

// RestoreFloor is what a snapshot's provenance is measured against: the
// floors above, the control plane's own protocol, whose MAJOR a
// restorable agent must share, and the agent runtime the restoring session
// runs (sessions.agent_runtime), which the snapshot's must be.
type RestoreFloor struct {
	AgentProtocol        string
	RuntimeVersion       string
	ControlPlaneProtocol string
	SessionRuntime       agentruntime.Name
}

// ProvenanceState is a restore's state.
type ProvenanceState string

const (
	// ProvenanceCompatible means the snapshot's agent speaks a protocol of the
	// control plane's MAJOR, at or above the floor, and its runtime is at
	// or above the runtime floor, when one is set.
	ProvenanceCompatible ProvenanceState = "compatible"
	// ProvenanceIncompatible means the snapshot's recorded provenance is one the
	// control plane does not restore.
	ProvenanceIncompatible ProvenanceState = "incompatible"
	// ProvenanceUnknown means nothing readable was recorded to decide on.
	ProvenanceUnknown ProvenanceState = "unknown"
)

// ProvenanceReason says why a restore's state is what it is: empty for
// compatible.
type ProvenanceReason string

const (
	// ReasonNotRecorded means the row records no provenance for this snapshot.
	ReasonNotRecorded ProvenanceReason = "not_recorded"
	// ReasonNotReported means the minting agent reported no protocol.
	ReasonNotReported ProvenanceReason = "not_reported"
	// ReasonUnreadable means the reported protocol is not MAJOR.MINOR.PATCH.
	ReasonUnreadable ProvenanceReason = "unreadable"
	// ReasonRuntimeUnknown means a runtime floor is set, and the reported
	// runtime version is absent or not MAJOR.MINOR.PATCH.
	ReasonRuntimeUnknown ProvenanceReason = "runtime_unknown"
	// ReasonMajor means the agent's protocol has another MAJOR than the control
	// plane's.
	ReasonMajor ProvenanceReason = "major"
	// ReasonBelowFloor means the agent's protocol is below the floor.
	ReasonBelowFloor ProvenanceReason = "below_floor"
	// ReasonRuntimeBelowFloor means the agent runtime's version is below the
	// runtime floor.
	ReasonRuntimeBelowFloor ProvenanceReason = "runtime_below_floor"
	// ReasonRuntimeOther means the snapshot was minted under another agent
	// runtime than the one the restoring session runs, a snapshot recording
	// none read as OpenCode's.
	ReasonRuntimeOther ProvenanceReason = "runtime_other"
)

// ranUnder is the agent runtime a snapshot or a session names, read as a
// gen's stated runtime is read (turn.RuntimeGateFacts.Ran): an unstated one
// is OpenCode, the runtime every agent ran before it stated one, so a
// snapshot is never read as minted under pi unless its agent said so.
func ranUnder(name string) agentruntime.Name {
	if name == "" {
		return agentruntime.OpenCode
	}
	return agentruntime.Name(name)
}

// SnapshotRuntime is the agent runtime p's snapshot was minted under, as a
// restore reads it (ranUnder): OpenCode when nothing names one.
func (p SnapshotProvenance) SnapshotRuntime() agentruntime.Name {
	return ranUnder(p.RuntimeName)
}

// RestoreVerdict is EvaluateSnapshotRestore's answer: the state, whether
// the snapshot is restored, and why the state is what it is.
type RestoreVerdict struct {
	State   ProvenanceState
	Restore bool
	Reason  ProvenanceReason
}

// EvaluateSnapshotRestore decides the restore of a snapshot whose recorded
// provenance is p (technical plan §35.5b):
//
//   - incompatible, refused, first: a snapshot minted under another agent
//     runtime than the session runs (floor.SessionRuntime), each read
//     through ranUnder, so a snapshot recording no runtime is OpenCode's
//     and is refused to a pi session whatever else it records. A pi agent
//     on an OpenCode snapshot's filesystem would run with OpenCode's
//     leftovers in its workspace and home, and the conversation the
//     snapshot holds is one the session's runtime cannot resume; the
//     session starts a fresh lineage instead;
//   - unknown, restored (RestoreWhenProvenanceUnknown): nothing recorded,
//     no protocol reported, or one that does not parse;
//   - incompatible, refused: a protocol of another MAJOR than the control
//     plane's -- an agent newer than the control plane with the same MAJOR
//     is compatible, which covers a control-plane rollback -- or one below
//     the floor;
//   - then, with no runtime floor set, compatible; with one, unknown when
//     the runtime version is absent or does not parse, incompatible when
//     it is below the floor, and compatible otherwise.
//
// A floor or a control-plane protocol that does not parse checks nothing:
// TestRestoreFloors pins that the ones the control plane passes parse.
func EvaluateSnapshotRestore(p SnapshotProvenance, floor RestoreFloor) RestoreVerdict {
	unknown := func(reason ProvenanceReason) RestoreVerdict {
		return RestoreVerdict{State: ProvenanceUnknown, Restore: RestoreWhenProvenanceUnknown, Reason: reason}
	}
	refused := func(reason ProvenanceReason) RestoreVerdict {
		return RestoreVerdict{State: ProvenanceIncompatible, Restore: false, Reason: reason}
	}
	switch {
	case p.SnapshotRuntime() != ranUnder(string(floor.SessionRuntime)):
		return refused(ReasonRuntimeOther)
	case !p.Recorded:
		return unknown(ReasonNotRecorded)
	case p.AgentProtocol == "":
		return unknown(ReasonNotReported)
	}
	protocol, ok := ParseVersion(p.AgentProtocol)
	if !ok {
		return unknown(ReasonUnreadable)
	}
	if cp, ok := ParseVersion(floor.ControlPlaneProtocol); ok && protocol.Major != cp.Major {
		return refused(ReasonMajor)
	}
	if lowest, ok := ParseVersion(floor.AgentProtocol); ok && protocol.Less(lowest) {
		return refused(ReasonBelowFloor)
	}
	runtimeFloor, ok := ParseVersion(floor.RuntimeVersion)
	if !ok {
		return RestoreVerdict{State: ProvenanceCompatible, Restore: true}
	}
	runtime, ok := ParseVersion(p.RuntimeVersion)
	if !ok {
		return unknown(ReasonRuntimeUnknown)
	}
	if runtime.Less(runtimeFloor) {
		return refused(ReasonRuntimeBelowFloor)
	}
	return RestoreVerdict{State: ProvenanceCompatible, Restore: true}
}

// Version is a parsed MAJOR.MINOR.PATCH version.
type Version struct {
	Major, Minor, Patch int
}

var versionRE = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)$`)

// ParseVersion parses a strict MAJOR.MINOR.PATCH version, surrounding
// space aside, with no prefix, pre-release or build metadata: the shape of
// contracts/VERSION. A copy of tools/contractscompat/compat's ParseSemVer,
// the repository's "duplicate small helpers" convention keeping this
// package free of a dependency on a tool. False for anything else, a
// component past an int included.
func ParseVersion(s string) (Version, bool) {
	m := versionRE.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return Version{}, false
	}
	var parts [3]int
	for i, digits := range m[1:] {
		n, err := strconv.Atoi(digits)
		if err != nil {
			return Version{}, false
		}
		parts[i] = n
	}
	return Version{Major: parts[0], Minor: parts[1], Patch: parts[2]}, true
}

// Less reports whether v sorts strictly before o.
func (v Version) Less(o Version) bool {
	if v.Major != o.Major {
		return v.Major < o.Major
	}
	if v.Minor != o.Minor {
		return v.Minor < o.Minor
	}
	return v.Patch < o.Patch
}
