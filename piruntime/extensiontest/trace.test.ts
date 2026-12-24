// The trace capture's own test (`make pi-extension-test`; technical plan
// §52.2): the serialiser writes what JSON.stringify writes, the capture
// never writes to the payload, the spans tile the body the provider client
// sends and each holds what its kind says, and the capture fails closed,
// with no entry. The real pi runs this capture in the Go real-binary tests
// (internal/adapters/outbound/pi, TestTrace_*), against the bytes a
// loopback fake received.

import assert from "node:assert/strict";
import { Buffer } from "node:buffer";
import { createHash } from "node:crypto";
import { existsSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import process from "node:process";
import { describe, test } from "node:test";

import { capture, LABELLED_APIS, MAX_SPANS, registerTrace, sectionsOf, serialise, skillEntriesOf, type Span, tiled, TRACE_ENTRY, type TraceEntry } from "../extension/trace.ts";

const sha256 = (s: string) => createHash("sha256").update(s, "utf8").digest("hex");

function deepFreeze<T>(v: T): T {
	if (typeof v === "object" && v !== null && !Object.isFrozen(v)) {
		Object.freeze(v);
		for (const k of Object.keys(v)) {
			deepFreeze((v as Record<string, unknown>)[k]);
		}
	}
	return v;
}

// SYSTEM is a system prompt shaped as pi 1.10.0 renders it: a preamble,
// then tagged sections, Narvi's instructions in addendum and two skills.
const SYSTEM = [
	"You are a coding assistant running inside pi, a coding agent harness.",
	"<tools>\n- read: Read file contents\n\nAdditional tools may be available.\n</tools>",
	"<rules>\n- Be concise in your responses\n</rules>",
	"<addendum>\nNarvi's instructions: a line with </addendum> inside, and \"quotes\" and \\ backslashes.\n</addendum>",
	"<skills>\nThe following skills provide specialized instructions for specific tasks.\nUse the read tool to load a skill's file when the task matches its description.\n\n<available_skills>\n  <skill>\n    <name>tidy &amp; lint</name>\n    <description>Tidies.</description>\n    <location>/skills/tidy/SKILL.md</location>\n  </skill>\n  <skill>\n    <name>release</name>\n    <description>Releases été 🚀.</description>\n    <location>/skills/release/SKILL.md</location>\n  </skill>\n</available_skills>\n</skills>",
	"<cwd>\n/workspace\n</cwd>",
].join("\n\n");

// payload is an Anthropic Messages request as pi-ai builds it (key order
// included), with a betas field the SDK sends as a header.
function payload(): Record<string, unknown> {
	return {
		model: "claude-haiku-4-5",
		messages: [
			{ role: "user", content: "read the fixture, PROMPT-MARKER" },
			{
				role: "assistant",
				content: [
					{ type: "thinking", thinking: "THINKING-MARKER", signature: "sig" },
					{ type: "text", text: "Reading it." },
					{ type: "tool_use", id: "toolu_01", name: "read", input: { path: "docs/adr/0001.md", note: "INPUT-MARKER" } },
				],
			},
			{
				role: "user",
				content: [{ type: "tool_result", tool_use_id: "toolu_01", content: [{ type: "text", text: "FILE-MARKER   \u0001 \ud800" }], is_error: false }],
			},
			{ role: "assistant", content: [{ type: "tool_use", id: "toolu_02", name: "narvi_task", input: { prompt: "TASK-MARKER" } }] },
			{
				role: "user",
				content: [
					{ type: "tool_result", tool_use_id: "toolu_02", content: "SUBAGENT-MARKER", is_error: false },
					{ type: "image", source: { type: "base64", media_type: "image/png", data: "IMAGE-MARKER" } },
					{ type: "text", text: "and now? NEXT-MARKER", cache_control: { type: "ephemeral" } },
				],
			},
		],
		max_tokens: 32000,
		stream: true,
		betas: ["fine-grained-tool-streaming-2025-05-14"],
		system: [{ type: "text", text: SYSTEM, cache_control: { type: "ephemeral" } }],
		tools: [
			{ name: "read", description: "Read a file", eager_input_streaming: true, input_schema: { type: "object", properties: { path: { type: "string" } }, required: ["path"] } },
			{ name: "narvi_task", description: "Sub-agent", input_schema: { type: "object", properties: {}, required: [] }, cache_control: { type: "ephemeral" } },
		],
	};
}

// sent is the body the Anthropic SDK serialises for p.
function sent(p: Record<string, unknown>): string {
	const { betas: _betas, user_profile_id: _u, workspace_id: _w, ...body } = { ...p, stream: true };
	return JSON.stringify(body);
}

function slice(text: string, sp: Span): string {
	return Buffer.from(text, "utf8").subarray(sp.s, sp.e).toString("utf8");
}

function captured(p: Record<string, unknown>): TraceEntry {
	const entry = capture("anthropic-messages", p, 1);
	assert.ok(entry !== undefined);
	return entry;
}

describe("serialise", () => {
	const cases: [string, unknown][] = [
		["nested", { a: [1, "two", { three: null }], b: true, c: { d: [] , e: {} } }],
		["left out and null", { u: undefined, f: () => 1, s: Symbol("x"), arr: [undefined, () => 1, Symbol("y"), 4] }],
		["integer-like keys first, in order", { b: 1, 2: 2, 1: 3, a: 4, "-1": 5, "01": 6 }],
		["numbers", [0, -0, 1.5, 1e21, 1e-7, Number.NaN, Number.POSITIVE_INFINITY, Number.MAX_SAFE_INTEGER]],
		["strings", ["", "\"quoted\" \\ back", "\u0000\u0001\u001f\u007f", "\n\r\t\b\f", "  ", "\ud800 lone", "\udc00 lone", "🚀 pair", "été"]],
		["toJSON and boxes", { d: new Date(0), n: new Number(3), s: new String("x"), b: new Boolean(false), t: { toJSON: (k: string) => `key:${k}` } }],
		["array toJSON keys", [{ toJSON: (k: string) => k }, { toJSON: (k: string) => k }]],
	];
	for (const [name, value] of cases) {
		test(name, () => {
			assert.equal(serialise(value, () => false), JSON.stringify(value));
		});
	}
	test("a visit sees each value at its byte", () => {
		const value = { a: "é", b: ["x", { c: 1 }] };
		const text = serialise(value, (path, v, start) => {
			if (path.join(".") === "b.1.c") {
				assert.equal(Buffer.from(JSON.stringify(value), "utf8").subarray(start, start + 1).toString(), "1");
			}
			void v;
			return false;
		});
		assert.equal(text, JSON.stringify(value));
	});
});

describe("capture", () => {
	test("records the body the SDK sends, never writing to the payload", () => {
		const p = deepFreeze(payload());
		const before = JSON.stringify(p);
		const entry = captured(p);
		assert.equal(JSON.stringify(p), before);
		const body = sent(p);
		assert.equal(entry.segmented, true);
		assert.equal(entry.sha256, sha256(body));
		assert.equal(entry.bytes, Buffer.byteLength(body, "utf8"));
		assert.ok(!body.includes("fine-grained-tool-streaming"), "betas is a header, never in the body");
		assert.equal(entry.serverTools, false);
	});

	test("spans tile the body and hold what their kind says", () => {
		const p = payload();
		const entry = captured(p);
		const body = sent(p);
		assert.ok(tiled(entry.spans, entry.bytes as number));
		const kinds = entry.spans.map((sp) => `${sp.k}${sp.r === undefined ? "" : ":" + sp.r}${sp.t === undefined ? "" : "/" + sp.t}`);
		assert.deepEqual(kinds, [
			"turn_prompt",
			"thinking",
			"assistant",
			"assistant:toolu_01",
			"tool_result:toolu_01/read",
			"assistant:toolu_02",
			"tool_result:toolu_02/narvi_task",
			"background:image",
			"turn_prompt",
			"runtime_prompt:preamble",
			"runtime_prompt:tools",
			"runtime_prompt:rules",
			"narvi_instructions:instructions",
			"runtime_prompt:skills",
			"skill_listing:tidy & lint",
			"skill_listing:release",
			"runtime_prompt:skills",
			"runtime_prompt:cwd",
			"tool_declarations:read",
			"tool_declarations:narvi_task",
		]);
		for (const sp of entry.spans) {
			const bytes = slice(body, sp);
			switch (sp.k) {
				case "tool_declarations":
					assert.equal((JSON.parse(bytes) as { name: string }).name, sp.r);
					break;
				case "tool_result":
					assert.equal((JSON.parse(bytes) as { tool_use_id: string }).tool_use_id, sp.r);
					break;
				case "runtime_prompt":
				case "narvi_instructions":
				case "skill_listing": {
					const text = JSON.parse(`"${bytes}"`) as string;
					assert.equal(sp.h, sha256(text));
					if (sp.r !== "preamble" && sp.k !== "skill_listing" && !(sp.r === "skills" && !text.startsWith("\n\n"))) {
						assert.ok(text.startsWith("\n\n<"), `${sp.k} ${sp.r} starts its section: ${JSON.stringify(text.slice(0, 20))}`);
					}
					break;
				}
				default:
					JSON.parse(bytes);
			}
		}
		// The sections join back into the system text.
		const system = entry.spans.filter((sp) => ["runtime_prompt", "narvi_instructions", "skill_listing"].includes(sp.k));
		assert.equal(system.map((sp) => JSON.parse(`"${slice(body, sp)}"`)).join(""), SYSTEM);
	});

	test("no content lies outside a span", () => {
		const p = payload();
		const entry = captured(p);
		const buf = Buffer.from(sent(p), "utf8");
		let frame = "";
		let at = 0;
		for (const sp of entry.spans) {
			frame += buf.subarray(at, sp.s).toString("utf8");
			at = sp.e;
		}
		frame += buf.subarray(at).toString("utf8");
		for (const marker of ["MARKER", "Reading it", "Narvi's instructions", "Read a file", "toolu_"]) {
			assert.ok(!frame.includes(marker), `the frame holds ${marker}: ${frame}`);
		}
	});

	test("the entry holds no text of the request", () => {
		const entry = JSON.stringify(captured(payload()));
		for (const marker of ["MARKER", "Reading it", "Narvi's instructions", "Read a file", "Tidies", "/workspace"]) {
			assert.ok(!entry.includes(marker), `the entry holds ${marker}`);
		}
	});

	test("a span keeps its digest when the cache marker moves and a block becomes a string", () => {
		const first = payload();
		const msgs = first.messages as Record<string, unknown>[];
		const second = payload();
		const next = second.messages as Record<string, unknown>[];
		// The next request: the last user text loses its marker and goes as
		// a string, and a new user message carries the marker.
		next[4] = { role: "user", content: [(msgs[4].content as unknown[])[0], (msgs[4].content as unknown[])[1], { type: "text", text: "and now? NEXT-MARKER" }] };
		next.push({ role: "assistant", content: [{ type: "text", text: "ok" }] }, { role: "user", content: [{ type: "text", text: "again", cache_control: { type: "ephemeral" } }] });
		const a = captured(first).spans.filter((sp) => sp.k !== "runtime_prompt");
		const b = captured(second).spans;
		for (let i = 0; i < 9; i++) {
			assert.equal(b[i].h, a[i].h, `span ${i} (${a[i].k}) kept its digest`);
		}
		// pi marks the last block of the last user message, a tool result
		// as often as a text: the result that loses its marker in the next
		// request keeps its digest.
		const marked = payload();
		const markedMsgs = marked.messages as Record<string, unknown>[];
		markedMsgs.length = 3;
		const result = (markedMsgs[2].content as Record<string, unknown>[])[0];
		markedMsgs[2] = { role: "user", content: [{ ...result, cache_control: { type: "ephemeral" } }] };
		const unmarked = payload();
		const unmarkedMsgs = unmarked.messages as Record<string, unknown>[];
		unmarkedMsgs.length = 3;
		unmarkedMsgs.push({ role: "assistant", content: [{ type: "text", text: "ok" }] }, { role: "user", content: [{ type: "text", text: "next", cache_control: { type: "ephemeral" } }] });
		const resultSpan = (e: TraceEntry) => e.spans.find((sp) => sp.k === "tool_result" && sp.r === "toolu_01");
		assert.equal(resultSpan(captured(unmarked))?.h, resultSpan(captured(marked))?.h);
		assert.notEqual(slice(sent(marked), resultSpan(captured(marked)) as Span), slice(sent(unmarked), resultSpan(captured(unmarked)) as Span));
		const asString = payload();
		(asString.messages as Record<string, unknown>[])[0] = { role: "user", content: [{ type: "text", text: "read the fixture, PROMPT-MARKER", cache_control: { type: "ephemeral" } }] };
		assert.equal(captured(asString).spans[0].h, captured(payload()).spans[0].h);
	});

	test("a server tool is declared", () => {
		const p = payload();
		(p.tools as unknown[]).push({ type: "web_search_20250305", name: "web_search", max_uses: 2 });
		const entry = captured(p);
		assert.equal(entry.serverTools, true);
		assert.equal(entry.spans.at(-1)?.r, "web_search");
	});

	test("a system prompt not shaped as pi's sections is one span", () => {
		const p = payload();
		p.system = [{ type: "text", text: "plain prompt\n\nno sections" }];
		const entry = captured(p);
		assert.deepEqual(entry.spans.filter((sp) => sp.k === "runtime_prompt").map((sp) => sp.r), ["system"]);
		assert.ok(tiled(entry.spans, entry.bytes as number));
	});

	test("an output_format is moved as the SDK moves it", () => {
		const p = payload();
		p.output_format = { type: "json_schema", schema: {} };
		const entry = captured(p);
		const { output_format: format, ...rest } = { ...p, stream: true };
		const { betas: _b, ...body } = { ...rest, output_config: { format } };
		assert.equal(entry.sha256, sha256(JSON.stringify(body)));
	});

	test("another API family is recorded unsegmented, with no digest", () => {
		for (const api of ["openai-responses", "google-generative-ai", undefined]) {
			const entry = capture(api, payload(), 1);
			assert.deepEqual(entry, { v: 1, n: 1, api: api ?? "unknown", segmented: false, serverTools: false, spans: [] });
		}
		assert.deepEqual(LABELLED_APIS, ["anthropic-messages"]);
	});

	test("too many spans is recorded unsegmented, with its digest", () => {
		const p = payload();
		const msgs = p.messages as unknown[];
		for (let i = 0; i <= MAX_SPANS; i++) {
			msgs.push({ role: "user", content: `m${i}` });
		}
		const entry = captured(p);
		assert.equal(entry.segmented, false);
		assert.equal(entry.spans.length, 0);
		assert.equal(entry.sha256, sha256(sent(p)));
	});

	test("a payload that is not an object records nothing", () => {
		assert.equal(capture("anthropic-messages", "text", 1), undefined);
		assert.equal(capture("anthropic-messages", null, 1), undefined);
	});
});

describe("registerTrace", () => {
	function install(dir?: string) {
		const entries: [string, unknown][] = [];
		let handler: ((event: { payload: unknown }, ctx: unknown) => unknown) | undefined;
		registerTrace({
			on: (event: string, h: (event: { payload: unknown }, ctx: unknown) => unknown) => {
				assert.equal(event, "before_provider_request");
				handler = h;
			},
			appendEntry: (customType: string, data?: unknown) => entries.push([customType, data]),
		} as never, dir);
		assert.ok(handler !== undefined);
		return { entries, handler };
	}

	test("appends one entry per request and returns nothing", () => {
		const { entries, handler } = install();
		const p = deepFreeze(payload());
		assert.equal(handler({ payload: p }, { model: { api: "anthropic-messages" } }), undefined);
		assert.equal(handler({ payload: p }, { model: { api: "anthropic-messages" } }), undefined);
		assert.deepEqual(entries.map(([t, d]) => [t, (d as TraceEntry).n, (d as TraceEntry).segmented]), [
			[TRACE_ENTRY, 1, true],
			[TRACE_ENTRY, 2, true],
		]);
	});

	test("writes each request's body where the spool is, the bytes its entry describes", () => {
		const dir = mkdtempSync(join(tmpdir(), "narvi-spool-"));
		try {
			const { entries, handler } = install(dir);
			const p = deepFreeze(payload());
			writeFileSync(join(dir, "2.json"), "planted");
			for (const api of ["anthropic-messages", "anthropic-messages", "other-api"]) {
				assert.equal(handler({ payload: p }, { model: { api } }), undefined);
			}
			const [first, second, other] = entries.map(([, d]) => d as TraceEntry);
			const body = readFileSync(join(dir, "1.json"));
			assert.equal(sha256(body.toString("utf8")), first.sha256);
			assert.equal(body.length, first.bytes);
			assert.equal(statSync(join(dir, "1.json")).mode & 0o777, 0o600);
			// A file already there is left as it is, and an unlabelled
			// request, whose bytes are not known, has none.
			assert.equal(readFileSync(join(dir, "2.json"), "utf8"), "planted");
			assert.equal(second.segmented, true);
			assert.equal(other.segmented, false);
			assert.deepEqual(readdirSync(dir).sort(), ["1.json", "2.json"]);
		} finally {
			rmSync(dir, { recursive: true });
		}
	});

	test("with no spool the entry is the same, and nothing is written", () => {
		const dir = join(tmpdir(), `narvi-no-spool-${process.pid}`);
		const p = deepFreeze(payload());
		const { entries, handler } = install(dir);
		assert.equal(handler({ payload: p }, { model: { api: "anthropic-messages" } }), undefined);
		assert.deepEqual(entries, [[TRACE_ENTRY, capture("anthropic-messages", p, 1)]]);
		assert.equal(existsSync(dir), false);
	});

	test("a capture that fails appends nothing and returns nothing", () => {
		const { entries, handler } = install();
		const p = payload();
		(p.messages as unknown[]).push({ role: "user", content: [{ type: "text", text: "x", big: 1n }] });
		assert.equal(handler({ payload: p }, { model: { api: "anthropic-messages" } }), undefined);
		assert.equal(entries.length, 0);
	});

	test("a model that cannot be read leaves the request unsegmented", () => {
		const { entries, handler } = install();
		const ctx = {
			get model(): unknown {
				throw new Error("stale context");
			},
		};
		assert.equal(handler({ payload: payload() }, ctx), undefined);
		assert.equal((entries[0][1] as TraceEntry).segmented, false);
	});
});

describe("sections", () => {
	test("pi's sections, a closing tag inside one", () => {
		const parts = sectionsOf(SYSTEM);
		assert.deepEqual(parts?.map(([name]) => name), ["preamble", "tools", "rules", "addendum", "skills", "cwd"]);
		assert.equal(parts?.map(([, text]) => text).join(""), SYSTEM);
	});
	test("text that is not pi's sections", () => {
		assert.equal(sectionsOf("no sections at all"), undefined);
		assert.equal(sectionsOf("preamble\n\n<open>\nnever closed"), undefined);
		assert.equal(sectionsOf("preamble\n\n<a>\nx\n</a>trailing"), undefined);
	});
	test("skill entries, names unescaped", () => {
		const skills = sectionsOf(SYSTEM)?.find(([name]) => name === "skills")?.[1] ?? "";
		const parts = skillEntriesOf(skills);
		assert.deepEqual(parts?.map(([name]) => name), [undefined, "tidy & lint", "release", undefined]);
		assert.equal(parts?.map(([, text]) => text).join(""), skills);
	});
});

// The lane the Go tests walk (internal/adapters/outbound/pi,
// TestTrace_LaneForTheInfluenceMeasure): its entries are what this file's
// capture gives for its bodies, so those tests read real ranges. With
// UPDATE_TRACED_LANE set, the entries are written again.
test("the traced lane's entries are this capture's", () => {
	const path = new URL("../../internal/adapters/outbound/pi/testdata/traced_lane.jsonl", import.meta.url);
	const lines = readFileSync(path, "utf8").trimEnd().split("\n");
	const again = lines.map((line, i) => {
		const { body } = JSON.parse(line) as { body: unknown };
		return JSON.stringify({ entry: capture("anthropic-messages", body, i + 1), body });
	});
	if (process.env.UPDATE_TRACED_LANE !== undefined) {
		writeFileSync(path, `${again.join("\n")}\n`);
		return;
	}
	assert.deepEqual(lines, again);
});
