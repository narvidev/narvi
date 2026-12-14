package automation

// LaunchRefusal is why an automation run's launch check refused it before
// any session or sandbox existed for it (technical plan §3.5 and §45.3,
// docs/DECISIONS.md decision 13): recorded on the failed run as
// automation_runs.failure_reason and served as AutomationRun.failureReason,
// an open enum later Steps add to (a model the deployment's settings
// deactivated, an automation moved at OpenCode's removal). A run refused
// for one of these reasons fails like any run whose session could not be
// created, so its invocation fails and the failure counts as one strike.
type LaunchRefusal string

// The launch check's refusals, in the order it checks them.
const (
	// LaunchRuntimeUnknown: the automation's runtime is not one this
	// release knows (agentruntime.Known).
	LaunchRuntimeUnknown LaunchRefusal = "runtime_unknown"
	// LaunchRuntimeUnconfigured: a runtime this release knows that the
	// deployment does not offer -- pi while no pi default model is set.
	LaunchRuntimeUnconfigured LaunchRefusal = "runtime_unconfigured"
	// LaunchRuntimeCapability: the runtime does not declare what the run's
	// turn needs (agentruntime.Needs).
	LaunchRuntimeCapability LaunchRefusal = "runtime_capability"
	// LaunchRuntimeModel: the runtime cannot run the model the run's turn
	// would run on (agentruntime.CheckModel, every arm).
	LaunchRuntimeModel LaunchRefusal = "runtime_model"
)

// LaunchRefusals is every LaunchRefusal, in the order the launch check
// checks them.
var LaunchRefusals = []LaunchRefusal{LaunchRuntimeUnknown, LaunchRuntimeUnconfigured, LaunchRuntimeCapability, LaunchRuntimeModel}
