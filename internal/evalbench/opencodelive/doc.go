// Package opencodelive is the review bench's live executor for runtime
// opencode (technical plan §21.5, evals/README.md): it runs one review
// case on the pinned OpenCode, read-only, and catches the verdict its
// reviewer posts on loopback.
//
// Why read-only. A review never runs code in any host (D-15), and a turn
// with a shell while a provider key is in the runtime's environment was
// refused (docs/DECISIONS.md). Production's reviewer posts its verdict
// itself, through an HTTP request it makes with a shell; a live review
// instead runs under the read-only profile (Overlay): every agent denies
// every permission but the reading tools, its sub-agents, its to-do list
// and one MCP tool, served by the bench on loopback, which makes the two
// requests the prompt asks for (the verdict post and the cost-budget
// read) and refuses any other. The prompt is production's, byte for byte,
// with production's review sub-agents; what the reviewer reads besides it
// (the overlay, the tool's name, description and schema) is hashed into
// the stamp beside the prompts (Profile).
//
// The profile is proven per case, on the running binary: after `opencode
// serve` boots and before the prompt, the executor reads every agent's
// effective permissions, the MCP servers and the project's root (GET
// /agent, GET /mcp, GET /path) and refuses the case unless CheckProfile
// accepts them.
//
// Per case, everything is fresh and deleted at the end: the head's tree
// exported from the repository's objects (internal/adapters/outbound/
// treeexport: no attribute applied), made the root of a repository that
// holds one empty commit and none of the case's history, so a path
// outside the tree is outside the project; an isolated HOME and XDG
// directories; the recorder and the tool server on their own loopback
// ports; the runtime process. A head holding OpenCode's own
// configuration is not run (evalbench.ErrRuntimeConfig). The provider
// keys reach the runtime's process only; the frame scans every output
// for them before anything is written (Executor.Secrets).
package opencodelive
