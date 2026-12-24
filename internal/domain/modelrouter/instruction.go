package modelrouter

// DefaultInstruction is the rater's instruction the first version starts
// from (§50.4): the five levels, as the constants of Level define them, and
// what is rated, the work and not the number of tool calls. It is offered,
// never applied: no version ships, and a version holds the instruction it
// was saved with. The shape of the answer is code (the rating's response
// schema), so the instruction does not describe it.
const DefaultInstruction = `Rate how hard the requested work is, not how many tool calls it might take.
XS: a question, or a trivial edit in one place.
S: a small, well-located change in one or two files.
M: a feature or a fix over a few files, with tests.
L: work across packages, a migration, concurrency, authentication or security, or a cause not yet known.
XL: an ambiguous goal, or a redesign that needs a plan.`
