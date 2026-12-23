// Narvi's loader of pi's MCP support (docs/DECISIONS.md "How pi is given
// the agent configuration"). A process given MCP servers loads it by path
// (`--extension`, after index.ts), never pi's built-in `builtin:mcp`,
// which --no-extensions and --no-mcp both keep off. It runs pi's own MCP
// extension, the code `builtin:mcp` names (createMcpExtension, pi's
// package export), with two changes. The API it is given registers no
// command: pi runs an extension's command for any prompt that starts with
// `/<name>`, so pi's `/mcp` would take a turn whose text starts with
// `/mcp`, or a sub-agent's prompt the model wrote, and the model would
// never see it. With this loader, as with index.ts, no extension of a
// Narvi process registers a command, and every prompt reaches the model as
// written. `/mcp` only manages servers by hand (sign-in, reconnect,
// enable), which a sandbox has no one to do.
//
// It also gives pi an empty store of MCP sign-ins. pi takes any url server
// without an Authorization header for one that may need a sign-in, and
// reads its store before every request; its own store creates
// mcp-auth.json in the agent directory, which nobody may write in a
// sandbox, so a server with another header, or none, would fail before its
// first request. No one signs in in a sandbox: there is nothing to store,
// and a server that asks for a sign-in is reported as asking for one.
//
// Before every run it reports, as its status, how many tools of each server
// are declared to the model once pi's own handler waited for them, and how
// many pi leaves out (a parameter name model providers refuse): the sandbox
// agent logs each configured server's state from it and tells the turn of a
// server with tools left out, a server's name and counts, never a value. A
// server with neither failed, is still connecting or offers none; pi's
// notice, which the sandbox agent reads, says which.
//
// It is the one file of the extension that imports pi's package: pi
// resolves that import to itself, the pinned package, never to another
// copy, so it adds no dependency.

import { createMcpExtension } from "@earendil-works/pi-coding-agent";

// The status key, as the sandbox agent reads it
// (internal/adapters/outbound/pi, mcpStatusKey).
const STATUS_KEY = "narvi.mcp";

interface Namespace {
	name: string;
	aliases?: string[];
}

interface Context {
	ui: { setStatus(key: string, text: string | undefined): void };
}

interface API {
	registerCommand(name: string, options: unknown): void;
	on(event: "before_agent_start", handler: (event: unknown, ctx: Context) => void): void;
	getAllTools(): { exposure: string; namespace?: Namespace }[];
}

// NO_SIGN_INS is pi's MCP credential store (McpOAuthCredentialStore) with
// nothing in it, and nothing kept.
const NO_SIGN_INS = {
	forServer: () => ({
		load: () => undefined,
		save: () => {},
		withRefreshLock: <T>(refresh: () => Promise<T>): Promise<T> => refresh(),
	}),
	tokens: () => undefined,
	remove: () => false,
};

const mcp: (pi: API) => unknown = createMcpExtension({ credentials: NO_SIGN_INS });

// serverOf is the configured server a tool's namespace is: pi names it
// mcp__<server>, with the server's own name as its one alias.
function serverOf(namespace: Namespace | undefined): string | undefined {
	return namespace?.name.startsWith("mcp__") ? namespace.aliases?.[0] : undefined;
}

export default function narviMCP(pi: API): unknown {
	const loaded = mcp({ ...pi, registerCommand: () => {} });
	// Registered after pi's own, so it runs once pi waited for the servers.
	pi.on("before_agent_start", (_event, ctx) => {
		const tools: Record<string, number> = {};
		const left: Record<string, number> = {};
		for (const tool of pi.getAllTools()) {
			const server = serverOf(tool.namespace);
			// pi hides a tool its server no longer offers.
			if (server === undefined || tool.exposure === "hidden") {
				continue;
			}
			// Every server is configured direct (piruntime/mcp.go): pi gives a
			// tool another exposure only when it leaves it out.
			const count = tool.exposure === "direct" ? tools : left;
			count[server] = (count[server] ?? 0) + 1;
		}
		ctx.ui.setStatus(STATUS_KEY, JSON.stringify({ tools, left }));
	});
	return loaded;
}
