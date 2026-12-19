// Narvi's pi extension (technical plan §45.3, docs/DECISIONS.md, Step 210).
// pi loads it only because Narvi passes it by path (`--extension`), never
// by discovery. It imports Node's built-ins and its own sentinelfix.ts,
// never pi's package or any other: the types it needs are the few below,
// so it adds no dependency, and every byte of it, the data file beside it
// included, is inside the pin's digest. It registers no command, since pi
// runs an extension's command for any prompt that starts with `/<name>`.
//
// What it does:
//   - `--narvi-mode plan|build|sentinel_fix` is its flag. The process's
//     tool allowlist (`--tools`) decides its tools; the mode decides this
//     extension's behaviour. Once the session starts it reports
//     `ready:<mode>` as its status, which the sandbox agent waits for
//     before it sends anything: the handshake proves the extension loaded
//     with that mode. A missing or unknown mode reports nothing, so the
//     process never becomes ready, and blocks every tool call.
//   - In `sentinel_fix` mode, every `edit` and `write` goes through the
//     sentinel fix's path check (sentinelfix.ts): §17.2's test and doc
//     patterns, the Go list rendered beside this file, matched relative
//     to the workspace's repository holding the path, symlinks followed
//     as the kernel follows them. A sentinel fix's sub-agents run in its
//     mode, so the check holds them too. The check fails closed: anything
//     it cannot decide, an unreadable list included, blocks the call with
//     a reason. Build and plan mode are not restricted by it; bash stays
//     allowed in every mode, as on OpenCode.
//   - Prompt-cache warming is stopped, always: pi's default spends during
//     a run and for up to 30 minutes after one, outside any turn's cost.
//     The handler returns a constant and cannot throw, since a handler
//     that throws falls back to pi's own decision.
//   - `narvi_task` lets a turn fan out to a sub-agent (technical plan
//     §7.1). It only asks: its execute sends the request as the
//     placeholder of a `narvi.subagent.v1` input dialog and returns the
//     answer. The sandbox agent, which owns every process, checks the
//     request as untrusted input, starts the sub-agent with a fresh session
//     in this process's mode, tools no wider than the mode and never
//     `narvi_task` itself, and answers with `{ok, text}`: the sub-agent's
//     last text, or why it failed or was refused. A dialog answered
//     cancelled, or aborted with the turn, is an error result. Only a
//     primary process's allowlist names the tool; a sub-agent's never does,
//     and its dialogs are answered cancelled.
//   - Every provider request is traced (trace.ts, technical plan §52.2): at
//     `before_provider_request` it is serialised as the provider client
//     sends it, its spans labelled, and one `narvi.trace.v1` entry appended
//     with no text in it; the payload is never changed. A sub-agent runs
//     the same extension, so its requests are traced in its lane.

import { block, check, guards, loadPatterns, patternsFile } from "./sentinelfix.ts";
import { registerTrace } from "./trace.ts";

type Mode = "plan" | "build" | "sentinel_fix";

const MODES: readonly string[] = ["plan", "build", "sentinel_fix"];

// The status key and the prefix the sandbox agent's readiness check reads
// (internal/sandboxagent/piproc).
const STATUS_KEY = "narvi";
const READY_PREFIX = "ready:";

// The sub-agent channel, as piruntime declares it (piruntime/subagent.go;
// a Go test reads these lines): the tool, the dialog it asks through, the
// closed list of types, and the request's bounds, the description in
// characters and the prompt in UTF-8 bytes, which the sandbox agent checks
// again.
const SUBAGENT_TOOL = "narvi_task";
const SUBAGENT_DIALOG = "narvi.subagent.v1";
const SUBAGENT_TYPES: readonly string[] = ["general", "explore"];
const MAX_DESCRIPTION = 200;
const MAX_PROMPT = 65536;

interface DialogOptions {
	signal?: AbortSignal;
}

interface UI {
	setStatus(key: string, text: string | undefined): void;
	input(title: string, placeholder?: string, options?: DialogOptions): Promise<string | undefined>;
}

interface Context {
	ui: UI;
	cwd: string;
}

interface ToolCallEvent {
	toolName: string;
	input: unknown;
}

interface TextContent {
	type: "text";
	text: string;
}

interface ToolResult {
	content: TextContent[];
	details: undefined;
	isError?: boolean;
}

interface SubAgentParams {
	type: string;
	description: string;
	prompt: string;
}

interface ToolDefinition {
	name: string;
	label: string;
	description: string;
	promptSnippet?: string;
	parameters: Record<string, unknown>;
	execute(
		toolCallId: string,
		params: SubAgentParams,
		signal: AbortSignal | undefined,
		onUpdate: unknown,
		ctx: Context,
	): Promise<ToolResult>;
}

interface FlagOptions {
	description?: string;
	type: "string" | "boolean";
	default?: string | boolean;
}

interface ToolCallBlock {
	block: true;
	reason: string;
}

interface CacheWarmingAction {
	action: "warm" | "stop";
}

interface ProviderRequestEvent {
	payload: unknown;
}

interface ProviderRequestContext {
	model?: { api?: unknown };
}

interface ExtensionAPI {
	registerFlag(name: string, options: FlagOptions): void;
	getFlag(name: string): string | boolean | undefined;
	on(event: "session_start", handler: (event: unknown, ctx: Context) => void): void;
	on(event: "cache_warming_decision", handler: () => CacheWarmingAction): void;
	on(event: "tool_call", handler: (event: ToolCallEvent, ctx: Context) => ToolCallBlock | undefined): void;
	on(event: "before_provider_request", handler: (event: ProviderRequestEvent, ctx: ProviderRequestContext) => undefined): void;
	registerTool(tool: ToolDefinition): void;
	appendEntry(customType: string, data?: unknown): void;
}

function modeOf(value: string | boolean | undefined): Mode | undefined {
	return typeof value === "string" && MODES.includes(value) ? (value as Mode) : undefined;
}

function textResult(text: string, isError: boolean): ToolResult {
	return { content: [{ type: "text", text }], details: undefined, isError };
}

// subAgentResult is narvi_task's result from the sandbox agent's answer:
// undefined is a dialog answered cancelled or aborted with the turn; any
// other answer is {ok, text}, an error result unless ok is true.
function subAgentResult(answer: string | undefined): ToolResult {
	if (answer === undefined) {
		return textResult("narvi_task: the sub-agent was cancelled", true);
	}
	let parsed: unknown;
	try {
		parsed = JSON.parse(answer);
	} catch {
		return textResult("narvi_task: the sandbox agent's answer was not understood", true);
	}
	const { ok, text } = (typeof parsed === "object" && parsed !== null ? parsed : {}) as {
		ok?: unknown;
		text?: unknown;
	};
	if (typeof text !== "string") {
		return textResult("narvi_task: the sandbox agent's answer was not understood", true);
	}
	return textResult(text, ok !== true);
}

export default function narvi(pi: ExtensionAPI): void {
	pi.registerFlag("narvi-mode", {
		description: "Narvi's mode for this process: plan, build or sentinel_fix",
		type: "string",
	});

	// Unset until the session starts with a known mode: every tool call is
	// blocked until then, and for good with an unknown one.
	let mode: Mode | undefined;

	pi.on("session_start", (_event, ctx) => {
		mode = modeOf(pi.getFlag("narvi-mode"));
		if (mode !== undefined) {
			ctx.ui.setStatus(STATUS_KEY, READY_PREFIX + mode);
		}
	});

	pi.on("cache_warming_decision", () => ({ action: "stop" }));

	registerTrace(pi);

	// The sentinel fix's patterns, read at the first edit or write a
	// sentinel_fix process checks, and again after a failed read.
	let patterns: string[] | undefined;

	pi.on("tool_call", (event, ctx) => {
		if (mode === undefined) {
			return { block: true, reason: "narvi: this process has no valid --narvi-mode; every tool is blocked" };
		}
		if (mode !== "sentinel_fix") {
			return undefined;
		}
		try {
			if (!guards(event.toolName)) {
				return undefined;
			}
			patterns ??= loadPatterns(patternsFile());
			return check(event.toolName, event.input, ctx.cwd, patterns);
		} catch (err) {
			return block(`the path check could not decide (${err instanceof Error ? err.message : String(err)}), so the call is blocked`);
		}
	});

	pi.registerTool({
		name: SUBAGENT_TOOL,
		label: "Sub-agent",
		description:
			"Run a self-contained task in a sub-agent with a fresh context, and get its final answer as the result. " +
			"Type general may use this turn's tools; type explore only reads and searches (read, grep, find, ls). " +
			"A sub-agent never has a tool this turn does not have, and cannot start another sub-agent.",
		promptSnippet: "Run a self-contained task in a sub-agent and get its final answer",
		parameters: {
			type: "object",
			additionalProperties: false,
			required: ["type", "description", "prompt"],
			properties: {
				type: {
					type: "string",
					enum: [...SUBAGENT_TYPES],
					description: "general: this turn's tools; explore: read, grep, find and ls only",
				},
				description: {
					type: "string",
					minLength: 1,
					maxLength: MAX_DESCRIPTION,
					description: "A short label for the task, shown to the people following the session",
				},
				prompt: {
					type: "string",
					minLength: 1,
					maxLength: MAX_PROMPT,
					description: "Everything the sub-agent needs to do the task, at most 65536 bytes: it sees nothing else of this conversation",
				},
			},
		},
		async execute(toolCallId, params, signal, _onUpdate, ctx) {
			const request = JSON.stringify({
				callId: toolCallId,
				type: params.type,
				description: params.description,
				prompt: params.prompt,
			});
			return subAgentResult(await ctx.ui.input(SUBAGENT_DIALOG, request, { signal }));
		},
	});
}
