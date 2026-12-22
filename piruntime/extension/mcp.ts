// Narvi's loader of pi's MCP support (docs/DECISIONS.md "How pi is given
// the agent configuration"). A process given MCP servers loads it by path
// (`--extension`, after index.ts), never pi's built-in `builtin:mcp`,
// which --no-extensions and --no-mcp both keep off. It runs pi's own MCP
// extension, the code `builtin:mcp` names (createMcpExtension, pi's
// package export), with one change: the API it is given registers no
// command. pi runs an extension's command for any prompt that starts with
// `/<name>`, so pi's `/mcp` would take a turn whose text starts with
// `/mcp`, or a sub-agent's prompt the model wrote, and the model would
// never see it. With this loader, as with index.ts, no extension of a
// Narvi process registers a command, and every prompt reaches the model as
// written. `/mcp` only manages servers by hand (sign-in, reconnect,
// enable), which a sandbox has no one to do.
//
// It is the one file of the extension that imports pi's package: pi
// resolves that import to itself, the pinned package, never to another
// copy, so it adds no dependency.

import { createMcpExtension } from "@earendil-works/pi-coding-agent";

interface API {
	registerCommand(name: string, options: unknown): void;
}

const mcp: (pi: API) => unknown = createMcpExtension();

export default function narviMCP(pi: API): unknown {
	return mcp({ ...pi, registerCommand: () => {} });
}
