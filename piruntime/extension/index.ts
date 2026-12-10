// Narvi's pi extension (technical plan §45.3, docs/DECISIONS.md, Step 210).
// pi loads it only because Narvi passes it by path (`--extension`), never
// by discovery. It imports nothing, not even pi's package: the types it
// needs are the few below, so it adds no dependency and every byte of it
// is inside the pin's digest. It registers no command, since pi runs an
// extension's command for any prompt that starts with `/<name>`.
//
// What it does:
//   - `--narvi-mode plan|build|sentinel_fix` is its flag. The process's
//     tool allowlist (`--tools`) decides its tools; the mode decides this
//     extension's behaviour. Once the session starts it reports
//     `ready:<mode>` as its status, which the sandbox agent waits for
//     before it sends anything: the handshake proves the extension loaded
//     with that mode. A missing or unknown mode reports nothing, so the
//     process never becomes ready, and blocks every tool call.
//   - Prompt-cache warming is stopped, always: pi's default spends during
//     a run and for up to 30 minutes after one, outside any turn's cost.
//     The handler returns a constant and cannot throw, since a handler
//     that throws falls back to pi's own decision.

type Mode = "plan" | "build" | "sentinel_fix";

const MODES: readonly string[] = ["plan", "build", "sentinel_fix"];

// The status key and the prefix the sandbox agent's readiness check reads
// (internal/sandboxagent/piproc).
const STATUS_KEY = "narvi";
const READY_PREFIX = "ready:";

interface UI {
	setStatus(key: string, text: string | undefined): void;
}

interface Context {
	ui: UI;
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

interface ExtensionAPI {
	registerFlag(name: string, options: FlagOptions): void;
	getFlag(name: string): string | boolean | undefined;
	on(event: "session_start", handler: (event: unknown, ctx: Context) => void): void;
	on(event: "cache_warming_decision", handler: () => CacheWarmingAction): void;
	on(event: "tool_call", handler: () => ToolCallBlock | undefined): void;
}

function modeOf(value: string | boolean | undefined): Mode | undefined {
	return typeof value === "string" && MODES.includes(value) ? (value as Mode) : undefined;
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

	pi.on("tool_call", () =>
		mode === undefined
			? { block: true, reason: "narvi: this process has no valid --narvi-mode; every tool is blocked" }
			: undefined,
	);
}
