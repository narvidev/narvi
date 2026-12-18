// Package decisiontrace holds the pure rules of a step's manifest
// (technical plan §52.3): what was in a model call's context, unit by unit,
// and the decision the call took, recorded with no text.
//
// A step is one model call of a pi turn. Its manifest lists the units of
// its request that entered at that step and those that left, a full
// listing (rebased) whenever the request is not the previous one plus a
// suffix; Fold turns a lane's deltas back into each step's listing. Its
// decision is the multiset of the step's tool calls, each normalised by
// Normalize to a class and a target: paths are kept in clear, and every
// free text a call carried (a command line, an edit's text, a write's
// content, a search pattern, a sub-agent's prompt) only as a digest, which
// the control plane replaces by an HMAC under the deployment's trace key
// (Keyer) before anything is stored, or drops when no key is configured.
// No function here reads a file, a clock or a random source.
package decisiontrace
