package automation

import "github.com/narvidev/narvi/internal/domain/agentruntime"

// ModelHold is why an automation's launch is held rather than refused
// (technical plan §45.3 and §3.5): the model its runs would name, added
// in Settings, is not active at this binary's pin. A held launch records
// no run and no strike; its invocation waits, and fans out once the model
// reads active again. One open hold is one inactive spell
// (automation_model_holds), told once to the automation's creator and to
// administrators.
type ModelHold struct {
	// Model is the model the hold read, "<provider>/<model id>".
	Model string
	// Reason is why it is not active: addedmodel.Status's reason
	// (probe_pending, runtime_changed, probe_failed, ...).
	Reason string
}

// HoldsLaunch is whether facts -- what the model resolver read of the
// model every run of an automation would name, its own or its runtime's
// default -- hold the automation's launch: a model added in Settings that
// is not active. It holds nothing else: a model no catalogue lists, one
// the runtime does not run, a credential of a kind it refuses, and every
// other launch refusal stay the launch check's, each a failed run and a
// strike.
func HoldsLaunch(facts agentruntime.ModelFacts) (ModelHold, bool) {
	if facts.Added == nil || facts.Added.Active {
		return ModelHold{}, false
	}
	return ModelHold{Model: facts.Model, Reason: facts.Added.Inactive}, true
}
