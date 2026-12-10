package turn

import "github.com/narvidev/narvi/internal/domain/agentruntime"

// RuntimeGateAction is what DecideRuntimeGate tells the dispatch
// evaluation to do with a turn about to be sent to a sandbox gen.
type RuntimeGateAction string

const (
	// RuntimeProceed means: send the turn, as far as which runtime runs it
	// is concerned.
	RuntimeProceed RuntimeGateAction = "proceed"
	// RuntimeWait means: send nothing yet; the gen has sent no ready, so
	// which runtime its agent built is not known. Its ready evaluates the
	// turn again.
	RuntimeWait RuntimeGateAction = "wait"
	// RuntimeRetireGen means: retire the gen and clear the sandbox's
	// snapshot, so the next gen boots fresh from the sandbox image rather
	// than restoring an agent that runs another runtime.
	RuntimeRetireGen RuntimeGateAction = "retire_gen"
	// RuntimeRefuse means: refuse the turn; the gen's agent runs another
	// runtime and no snapshot is left to discard, so the sandbox image
	// needs rebuilding with a current agent.
	RuntimeRefuse RuntimeGateAction = "refuse"
)

// RuntimeGateFacts are what DecideRuntimeGate reads.
type RuntimeGateFacts struct {
	// Session is the runtime the session names (sessions.agent_runtime),
	// OpenCode for a session created before the column.
	Session agentruntime.Name
	// AwaitingReady is true when the live gen has sent no ready yet.
	AwaitingReady bool
	// Stated is the runtime the live gen's agent stated in its ready
	// (sandboxes.ready_runtime_name for ready_runtime_name_gen = gen), ""
	// when it stated none or has sent no ready.
	Stated agentruntime.Name
	// HasSnapshot is true when the sandbox has a snapshot.
	HasSnapshot bool
}

// Ran is the runtime a gen's agent runs, from what its ready stated: an
// agent that states none predates the statement, and every such agent runs
// OpenCode, so a gen is never read as running pi unless its agent said so.
func (f RuntimeGateFacts) Ran() agentruntime.Name {
	if f.Stated == "" {
		return agentruntime.OpenCode
	}
	return f.Stated
}

// DecideRuntimeGate decides whether a turn may be sent to its sandbox's
// live gen, as far as which agent runtime runs it goes (technical plan
// §45.3, docs/DECISIONS.md). A session's runtime
// reaches the sandbox in SESSION_CONFIG, which an agent built before the
// key ignores while it runs OpenCode, so what the session asked for proves
// nothing: what the gen's agent stated in its ready does (Ran). A gen whose
// agent runs the session's runtime is sent its turn. An OpenCode session
// is therefore never held, not even for a gen that has sent no ready,
// since every agent, old or new, runs OpenCode unless told otherwise; any
// other session's turn waits for the ready. A gen that runs another
// runtime is retired once while a snapshot could bring its agent back, so
// the next gen boots fresh from the image; a fresh gen that runs another
// runtime is never retired, since a fresh spawn would boot the same image:
// its turn is refused naming the remedy, rebuild the sandbox image. The
// shape of DecideControlPlanePushGate's.
func DecideRuntimeGate(f RuntimeGateFacts) RuntimeGateAction {
	switch {
	case f.Ran() == f.Session:
		return RuntimeProceed
	case f.AwaitingReady:
		return RuntimeWait
	case f.HasSnapshot:
		return RuntimeRetireGen
	default:
		return RuntimeRefuse
	}
}
