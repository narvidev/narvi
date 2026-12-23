// Package modelrelay is the model relay's rules (technical plan §45.5): what
// a model call an engine run makes through the control plane may ask, what
// it can cost at most, and what it has cost once the provider has answered.
//
// The relay speaks the provider's own protocol, one family at a time. For
// Anthropic's Messages API this package holds:
//
//   - AdmitAnthropic, which reads a request against closed lists of fields,
//     refuses what it does not know by the field's name, never its value,
//     and returns the body to forward with the call's maximum cost;
//   - AnthropicStream, which reads the answer's events and knows the final
//     usage only when the provider has finished its message;
//   - Model.Cost, the price of that usage, and AnthropicUnbilled, the error
//     answers that cost nothing.
//
// Whatever the provider, it also holds the rules of an attempt's ledger:
// Ceilings, the most its calls may cost; Attempt.CheckCall, whether one more
// may be made; and Model.Settle, what a call that ended is charged.
//
// The rule every one of them keeps: what is not certain costs the
// reservation. A call's cost is known from a complete usage this package can
// price, or from an answer the provider says it does not bill, and from
// nothing else.
//
// Every function here is pure per §11: no I/O, no clock, no randomness. The
// facts about the provider they rest on are recorded, each with its source,
// in docs/DECISIONS.md.
//
// internal/app/modelrelay keeps the ledger. The relay's routes, which will
// call both, come with the rest of the relay.
package modelrelay
