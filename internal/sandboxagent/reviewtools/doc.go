// Package reviewtools holds the parts of a review turn's two tools that
// run next to the agent runtime rather than in the control plane: the
// substitution of the placeholders a review prompt carries for its
// verdict-posting tool and its cost-budget tool, and the loopback
// cost-budget server the second one names. They lived in cmd/sandbox-agent
// and moved here unchanged, byte for byte, so a caller other than that
// main package can import them.
//
// Two callers use them:
//
//   - cmd/sandbox-agent, in production. At boot it starts one
//     ReviewCostBudgetServer per sandbox, from the agent runtime's own
//     turn spend, and runs every prompt through RenderVerdictToolPromptText
//     and RenderReviewCostBudgetToolPromptText just before handing it to
//     the runtime (commandHandler.HandlePrompt). Its other prompt
//     substitutions (uploads, the epistemic outcome, composition findings)
//     and its control-plane git URL derive their base URL from the same
//     ControlPlaneHTTPBase and IsLoopbackHost, so every agent-to-control-
//     plane URL keeps one derivation and one plaintext guard.
//   - the review bench's live run (internal/evalbench), which reviews a case
//     outside any sandbox. It substitutes the same placeholders with the
//     values of its own loopback recorder (a ws:// loopback
//     SessionConfig.ControlPlaneWsUrl resolves to an http:// loopback
//     verdict URL, ReviewVerdictToolURL), so the reviewer reads the text
//     production would hand it, and serves the cost-budget read from the
//     case's metered spend, through StartReviewCostBudgetServer or by
//     mounting ReviewCostBudgetHandler on a server of its own.
//
// What the cost-budget server answers changes a review without moving a
// prompt hash, so a recorded review result is bound to it:
// .github/workflows/ci.yml's eval-recorded job lists
// reviewcostbudgetserver.go among the stamp-bound paths, and
// internal/evalbench's TestEvalRecordedStampPaths fails when a listed path
// no longer exists.
package reviewtools
