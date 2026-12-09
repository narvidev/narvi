// Package agentruntime is the one declaration of what each agent runtime
// can do (technical plan §4.2, §45.2): the capabilities it declares as an
// ALLOW list, the model providers it can run and the credential kinds it
// accepts for each, and what a turn needs from it. The control plane reads
// it at dispatch, where it cannot build an adapter; each adapter returns
// its own row from ports.AgentRuntime.Capabilities, and a test pins the
// two equal. A turn needing a capability its runtime does not declare is
// refused, never silently degraded (docs/DECISIONS.md, Step 210). Pure:
// no I/O, no clock.
package agentruntime
