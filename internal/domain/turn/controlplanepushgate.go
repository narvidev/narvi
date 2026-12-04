package turn

// ControlPlanePushGateAction is what DecideControlPlanePushGate tells the
// dispatch evaluation to do with a turn about to be sent to a sandbox gen.
type ControlPlanePushGateAction string

const (
	// ControlPlanePushProceed means: send the turn, as far as how its
	// branch will be pushed is concerned.
	ControlPlanePushProceed ControlPlanePushGateAction = "proceed"
	// ControlPlanePushWait means: send nothing yet; the gen has sent no
	// ready, so whether its agent pushes through the control plane is not
	// known. Its ready evaluates the turn again.
	ControlPlanePushWait ControlPlanePushGateAction = "wait"
	// ControlPlanePushRetireGen means: retire the gen and clear the
	// sandbox's snapshot, so the next gen boots fresh from the sandbox
	// image rather than restoring an agent that cannot push through the
	// control plane.
	ControlPlanePushRetireGen ControlPlanePushGateAction = "retire_gen"
	// ControlPlanePushRefuse means: refuse the turn; the gen's agent cannot
	// push through the control plane and no snapshot is left to discard,
	// so the sandbox image needs rebuilding with a current agent.
	ControlPlanePushRefuse ControlPlanePushGateAction = "refuse"
)

// ControlPlanePushGateFacts are what DecideControlPlanePushGate reads.
type ControlPlanePushGateFacts struct {
	// Review is true for a pull request's review session, which never
	// pushes.
	Review bool
	// Shadow is true when the session resolves shadow now
	// (OutboxStore.ResolveEffectiveMode): its push is suppressed, never
	// sent.
	Shadow bool
	// PushesABranch is true when at least one of the session's repos names
	// an explicit branch: a completed turn of a session with none pushes
	// nothing.
	PushesABranch bool
	// AwaitingReady is true when the live gen has sent no ready yet.
	AwaitingReady bool
	// GenCapable is true when the live gen advertised, in a ready,
	// capabilities.controlPlanePush (sandboxes.control_plane_push_gen =
	// gen).
	GenCapable bool
	// HasSnapshot is true when the sandbox has a snapshot.
	HasSnapshot bool
}

// DecideControlPlanePushGate decides whether a turn may be sent to its
// sandbox's live gen, as far as pushing its branch goes (technical plan
// §30.4). No sandbox is served a write-capable repository credential, so a
// completed turn's branch reaches the code host only through the control
// plane's push endpoint, which only an agent that advertised
// capabilities.controlPlanePush pushes to. A session whose turns push
// nothing -- a review session, a shadow session, one with no repo naming
// a branch -- is never held. Otherwise a gen that advertised the
// capability is sent its turn; one that has sent no ready yet is waited
// for, never read as lacking it. A gen without it is retired once while a
// snapshot could bring its agent back, so the next gen boots fresh from
// the image; a fresh gen that lacks it too is never retired, since a
// fresh spawn would boot the same image: its turn is refused naming the
// remedy, rebuild the sandbox image.
func DecideControlPlanePushGate(f ControlPlanePushGateFacts) ControlPlanePushGateAction {
	switch {
	case f.Review, f.Shadow, !f.PushesABranch:
		return ControlPlanePushProceed
	case f.AwaitingReady:
		return ControlPlanePushWait
	case f.GenCapable:
		return ControlPlanePushProceed
	case f.HasSnapshot:
		return ControlPlanePushRetireGen
	default:
		return ControlPlanePushRefuse
	}
}
