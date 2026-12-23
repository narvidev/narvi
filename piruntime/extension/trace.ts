// Narvi's capture of a step's request (technical plan §52.2): what was in
// the model's context when it took a decision, span by span, with no text.
//
// pi fires `before_provider_request` once a provider payload is built,
// before the HTTP call and so before the assistant message's
// `message_start` (pi-coding-agent dist/core/extensions/runner.js,
// emitBeforeProviderRequest; pi-ai dist/api/anthropic-messages.js, the
// onPayload call in the send loop). This handler serialises the payload
// exactly as the provider client does, `JSON.stringify` of the body it
// sends, records the byte range of every span with one origin, and appends
// one `narvi.trace.v1` custom entry (`pi.appendEntry`), which pi's RPC
// stream carries to the sandbox agent as `entry_appended` and which never
// reaches the model. It returns nothing and never writes to the payload:
// the request pi sends is byte for byte the one it sends without this
// handler. Anything it cannot do ends the capture silently, with no entry:
// the sandbox agent then records the step as `capture: missing`, and the
// turn goes on, as pi catches a handler that throws anyway.
//
// The entry carries no text: each span is its kind, its byte range, a
// reference that is not content (a section's name, a skill's name, a tool
// call's id, a tool's name) and a sha256 of what it holds, for its version
// and for telling a span seen before from a new one. Bytes no span covers
// are the request's frame: JSON punctuation, keys and request parameters
// (the model, the token limit, the thinking settings), declared background
// by this format.
//
// One provider API family is labelled: Anthropic's Messages API, the one
// pi-ai sends through the Anthropic SDK, whose body is the payload less the
// three fields the SDK takes out before `JSON.stringify` (`betas`,
// `user_profile_id`, `workspace_id`; @anthropic-ai/sdk
// resources/beta/messages/messages.js, create). Any other family is
// recorded as one unsegmented request, with no digest: this file does not
// know the bytes its client sends.

import { Buffer } from "node:buffer";
import { createHash } from "node:crypto";
import { writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import process from "node:process";

export const TRACE_ENTRY = "narvi.trace.v1";

// The provider API families whose requests are cut into spans.
export const LABELLED_APIS: readonly string[] = ["anthropic-messages"];

// The top-level fields the Anthropic SDK takes out of a Messages request
// before it serialises the body.
const ANTHROPIC_UNSENT_FIELDS: ReadonlySet<string> = new Set(["betas", "user_profile_id", "workspace_id"]);

// A request with more spans than this is recorded unsegmented: the sandbox
// agent bounds a step's units, and the entry stays small.
export const MAX_SPANS = 8192;

// The prefixes pi gives a summary it puts in place of earlier messages
// (pi-coding-agent dist/core/messages.js): history, not a person's prompt.
const SUMMARY_PREFIXES: readonly string[] = [
	"The conversation history before this point was compacted into the following summary:",
	"The following is a summary of a branch that this conversation came back from:",
];

// Span is one labelled byte range of a request: its kind (technical plan
// §52.3's table, as far as the request alone tells), start and end (end
// excluded), a reference, the sha256 of what it holds, and for a tool
// result the tool its call named.
export interface Span {
	k: string;
	s: number;
	e: number;
	r?: string;
	h?: string;
	t?: string;
}

// TraceEntry is the custom entry's data.
export interface TraceEntry {
	v: 1;
	n: number;
	api: string;
	segmented: boolean;
	sha256?: string;
	bytes?: number;
	serverTools: boolean;
	spans: Span[];
}

function sha256(text: string): string {
	return createHash("sha256").update(text, "utf8").digest("hex");
}

function isObject(v: unknown): v is Record<string, unknown> {
	return typeof v === "object" && v !== null && !Array.isArray(v);
}

// withoutCacheMarkers is v's JSON with every cache_control left out: pi
// moves its cache marker from one block to the next between requests, and
// a span that only lost its marker is the same span.
function withoutCacheMarkers(v: unknown): string {
	return JSON.stringify(v, (key, value) => (key === "cache_control" ? undefined : value)) ?? "";
}

// textDigest identifies a text whether pi sends it as a string or as a text
// block: the newest user message goes as a block carrying the cache marker,
// the same message as a string in the next request.
function textDigest(text: string): string {
	return sha256(JSON.stringify({ type: "text", text }));
}

// Writer accumulates a serialisation and its length in UTF-8 bytes.
class Writer {
	private readonly parts: string[] = [];
	bytes = 0;

	push(s: string): void {
		this.parts.push(s);
		this.bytes += Buffer.byteLength(s, "utf8");
	}

	text(): string {
		return this.parts.join("");
	}
}

// A visit is told each value before it is written, with its path and the
// byte it starts at; it returns true when it wrote the value itself, false
// to have it written (and its members visited in turn).
type Visit = (path: readonly (string | number)[], value: unknown, start: number, w: Writer) => boolean;

// prepare is what JSON.stringify writes for the property key holding v:
// v.toJSON(key) when it has one, a boxed primitive unboxed.
function prepare(key: string, v: unknown): unknown {
	if ((typeof v === "object" && v !== null) || typeof v === "bigint") {
		const toJSON = (v as { toJSON?: unknown }).toJSON;
		if (typeof toJSON === "function") {
			v = toJSON.call(v, key);
		}
	}
	if (v instanceof Number) return Number(v);
	if (v instanceof String) return String(v);
	if (v instanceof Boolean) return v.valueOf();
	return v;
}

// skipped is a prepared value JSON.stringify writes nothing for: left out
// of an object, null in an array.
function skipped(v: unknown): boolean {
	return v === undefined || typeof v === "function" || typeof v === "symbol";
}

// writeValue writes the prepared value v as JSON.stringify does, visiting
// every value on the way. A primitive is JSON.stringify's own text (a
// bigint throws, as it does for the provider client).
function writeValue(w: Writer, v: unknown, path: (string | number)[], visit: Visit): void {
	if (visit(path, v, w.bytes, w)) {
		return;
	}
	if (typeof v !== "object" || v === null) {
		w.push(JSON.stringify(v) as string);
		return;
	}
	if (Array.isArray(v)) {
		w.push("[");
		for (let i = 0; i < v.length; i++) {
			if (i > 0) w.push(",");
			const e = prepare(String(i), v[i]);
			if (skipped(e)) {
				w.push("null");
				continue;
			}
			path.push(i);
			writeValue(w, e, path, visit);
			path.pop();
		}
		w.push("]");
		return;
	}
	w.push("{");
	let first = true;
	for (const k of Object.keys(v)) {
		const e = prepare(k, (v as Record<string, unknown>)[k]);
		if (skipped(e)) {
			continue;
		}
		w.push((first ? "" : ",") + JSON.stringify(k) + ":");
		first = false;
		path.push(k);
		writeValue(w, e, path, visit);
		path.pop();
	}
	w.push("}");
}

// serialise is JSON.stringify(body) with visit called for every value.
export function serialise(body: unknown, visit: Visit): string | undefined {
	const v = prepare("", body);
	if (skipped(v)) {
		return undefined;
	}
	const w = new Writer();
	writeValue(w, v, [], visit);
	return w.text();
}

// sectionsOf cuts pi's structured system prompt into its sections, as
// pi-coding-agent renders them (dist/core/system-prompt.js,
// buildSystemPromptSections, joined by pi-ai's getSystemMessageText): an
// untagged preamble, then each section as `\n\n<name>\n...\n</name>`.
// Each returned part is [name, text], their texts joining back into the
// whole; undefined when the text is not shaped so.
export function sectionsOf(text: string): [string, string][] | undefined {
	const opener = /\n\n<([a-z][a-z0-9_-]*)>\n/g;
	const parts: [string, string][] = [];
	let pos = 0;
	opener.lastIndex = 0;
	let m = opener.exec(text);
	if (m === null) {
		return undefined;
	}
	parts.push(["preamble", text.slice(0, m.index)]);
	pos = m.index;
	while (pos < text.length) {
		opener.lastIndex = pos;
		m = opener.exec(text);
		if (m === null || m.index !== pos) {
			return undefined;
		}
		const name = m[1];
		const closer = `\n</${name}>`;
		let search = m.index + m[0].length - 1;
		let end = -1;
		for (;;) {
			const at = text.indexOf(closer, search);
			if (at < 0) break;
			const after = at + closer.length;
			if (after === text.length || /^\n\n<[a-z]/.test(text.slice(after, after + 4))) {
				end = after;
				break;
			}
			search = at + 1;
		}
		if (end < 0) {
			return undefined;
		}
		parts.push([name, text.slice(pos, end)]);
		pos = end;
	}
	return parts;
}

// skillEntriesOf cuts pi's skills section into its header, each skill's
// entry by the skill's name, and its trailer (pi-coding-agent
// dist/core/skills.js, formatSkillsForPrompt); undefined when the section is
// not shaped so.
export function skillEntriesOf(section: string): [string | undefined, string][] | undefined {
	const entry = /\n {2}<skill>\n {4}<name>([^<\n]*)<\/name>\n[^]*?\n {2}<\/skill>/g;
	const parts: [string | undefined, string][] = [];
	let pos = 0;
	for (let m = entry.exec(section); m !== null; m = entry.exec(section)) {
		if (m.index > pos) {
			parts.push([undefined, section.slice(pos, m.index)]);
		}
		parts.push([unescapeXml(m[1]), m[0]]);
		pos = m.index + m[0].length;
	}
	if (parts.length === 0) {
		return undefined;
	}
	if (pos < section.length) {
		parts.push([undefined, section.slice(pos)]);
	}
	return parts;
}

function unescapeXml(s: string): string {
	return s
		.replace(/&lt;/g, "<")
		.replace(/&gt;/g, ">")
		.replace(/&quot;/g, '"')
		.replace(/&apos;/g, "'")
		.replace(/&amp;/g, "&");
}

// escapedBytes is the length in bytes of text as it sits inside a JSON
// string. Text is cut only at a newline, never inside a surrogate pair, so
// the escapes of its parts add up to the escape of the whole.
function escapedBytes(text: string): number {
	return Buffer.byteLength(JSON.stringify(text), "utf8") - 2;
}

// systemTextSpans labels the text of a system block, starting at start, the
// byte after its opening quote.
function systemTextSpans(text: string, start: number): Span[] {
	const sections = sectionsOf(text);
	if (sections === undefined) {
		return [{ k: "runtime_prompt", r: "system", s: start, e: start + escapedBytes(text), h: sha256(text) }];
	}
	const spans: Span[] = [];
	let at = start;
	const add = (k: string, r: string, part: string) => {
		const n = escapedBytes(part);
		if (n > 0) {
			spans.push({ k, r, s: at, e: at + n, h: sha256(part) });
		}
		at += n;
	};
	for (const [name, part] of sections) {
		if (name === "addendum") {
			add("narvi_instructions", "instructions", part);
			continue;
		}
		const skills = name === "skills" ? skillEntriesOf(part) : undefined;
		if (skills === undefined) {
			add("runtime_prompt", name, part);
			continue;
		}
		for (const [skill, piece] of skills) {
			if (skill === undefined) {
				add("runtime_prompt", "skills", piece);
			} else {
				add("skill_listing", skill, piece);
			}
		}
	}
	return spans;
}

// REF bounds a reference the entry carries: a call id or a name, never
// free text.
const REF = /^[A-Za-z0-9._:\/@+-]{1,256}$/;

function ref(v: unknown): string | undefined {
	return typeof v === "string" && REF.test(v) ? v : undefined;
}

// userTextKind is the kind of the text of a user message: a summary pi
// wrote in place of earlier messages is background, anything else a
// person's prompt.
function userTextKind(text: string): [string, string | undefined] {
	return SUMMARY_PREFIXES.some((p) => text.startsWith(p)) ? ["background", "summary"] : ["turn_prompt", undefined];
}

// anthropicVisitor labels an Anthropic Messages body as it is written:
// the system text by section, each tool declaration, and each message's
// content, block by block. A tool result carries the name its call gave
// the tool, from the tool_use block earlier in the same request.
function anthropicVisitor(spans: Span[]): Visit {
	const roles = new Map<number, string>();
	const toolNames = new Map<string, string>();
	const whole = (w: Writer, start: number, value: unknown, span: Omit<Span, "s" | "e">) => {
		const text = JSON.stringify(value) as string;
		spans.push({ ...span, s: start, e: start + Buffer.byteLength(text, "utf8") });
		w.push(text);
		return true;
	};
	return (path, value, start, w) => {
		const depth = path.length;
		const top = path[0];
		if (top === "tools" && depth === 2) {
			const tool = isObject(value) ? value : {};
			return whole(w, start, value, { k: "tool_declarations", r: ref(tool.name) ?? ref(tool.type), h: sha256(withoutCacheMarkers(value)) });
		}
		if (top === "system" && typeof value === "string" && (depth === 1 || (depth === 3 && path[2] === "text"))) {
			spans.push(...systemTextSpans(value, start + 1));
			w.push(JSON.stringify(value));
			return true;
		}
		if (top !== "messages") {
			return false;
		}
		if (depth === 2) {
			if (isObject(value) && typeof value.role === "string") {
				roles.set(path[1] as number, value.role);
			}
			return false;
		}
		if (depth === 3 && path[2] === "content" && typeof value === "string") {
			const role = roles.get(path[1] as number);
			const h = textDigest(value);
			if (role === "assistant") {
				return whole(w, start, value, { k: "assistant", h });
			}
			if (role === "system") {
				return whole(w, start, value, { k: "runtime_prompt", r: "update", h });
			}
			const [k, r] = userTextKind(value);
			return whole(w, start, value, { k, r, h });
		}
		if (depth !== 4 || path[2] !== "content") {
			return false;
		}
		const role = roles.get(path[1] as number);
		const block = isObject(value) ? value : {};
		const type = typeof block.type === "string" ? block.type : "";
		const isText = type === "text" && typeof block.text === "string";
		const h = isText ? textDigest(block.text as string) : sha256(withoutCacheMarkers(value));
		if (role === "system") {
			return whole(w, start, value, { k: "runtime_prompt", r: "update", h });
		}
		if (type === "tool_result") {
			const id = ref(block.tool_use_id);
			return whole(w, start, value, { k: "tool_result", r: id, t: id === undefined ? undefined : toolNames.get(id), h });
		}
		if (role === "assistant") {
			if (type === "thinking" || type === "redacted_thinking") {
				return whole(w, start, value, { k: "thinking", h });
			}
			if (type === "tool_use") {
				const id = ref(block.id);
				const name = ref(block.name);
				if (id !== undefined && name !== undefined) {
					toolNames.set(id, name);
				}
				return whole(w, start, value, { k: "assistant", r: id, h });
			}
			return whole(w, start, value, { k: "assistant", h });
		}
		if (isText) {
			const [k, r] = userTextKind(block.text as string);
			return whole(w, start, value, { k, r, h });
		}
		return whole(w, start, value, { k: "background", r: ref(type), h });
	};
}

// capture labels payload, the request pi built for a provider of API
// family api. It returns the entry to append: segmented when api is a
// labelled family, one whose body this file serialises exactly; otherwise
// unsegmented, with no digest. keep is given the body a segmented entry
// describes, the bytes its digest and its ranges are of.
export function capture(api: string | undefined, payload: unknown, n: number, keep?: (body: string) => void): TraceEntry | undefined {
	if (!isObject(payload)) {
		return undefined;
	}
	const tools = Array.isArray(payload.tools) ? payload.tools : [];
	const serverTools = tools.some((t) => isObject(t) && typeof t.type === "string" && t.type !== "custom" && !("input_schema" in t));
	if (api === undefined || !LABELLED_APIS.includes(api) || !Array.isArray(payload.messages)) {
		return { v: 1, n, api: ref(api) ?? "unknown", segmented: false, serverTools, spans: [] };
	}
	const body = sentBody(payload);
	const spans: Span[] = [];
	const text = serialise(body, anthropicVisitor(spans));
	// The check that makes "exactly as JSON.stringify" hold whatever the
	// payload holds: the provider client's own serialisation of the body.
	const sent = JSON.stringify(body);
	if (sent === undefined) {
		return undefined;
	}
	const bytes = Buffer.byteLength(sent, "utf8");
	const digest = sha256(sent);
	if (text !== sent || spans.length > MAX_SPANS || !tiled(spans, bytes)) {
		return { v: 1, n, api, segmented: false, sha256: digest, bytes, serverTools, spans: [] };
	}
	keep?.(sent);
	return { v: 1, n, api, segmented: true, sha256: digest, bytes, serverTools, spans };
}

// spoolDir is the slot's spool directory, beside pi's own TMPDIR
// (piruntime/launch.go, Slot.Spool), which the sandbox agent sets.
function spoolDir(): string | undefined {
	const tmp = process.env.TMPDIR;
	return tmp === undefined || tmp === "" ? undefined : join(dirname(tmp), "spool");
}

// spool writes the n-th request's body into dir, which exists only while
// the turn stores its requests (technical plan §52.4): without it, or when
// the write fails, nothing is stored and the turn goes on. The sandbox
// agent checks the file against the entry, so one cut short is never read
// as the request.
function spool(dir: string | undefined, n: number, body: string): void {
	if (dir === undefined) {
		return;
	}
	try {
		writeFileSync(join(dir, `${n}.json`), body, { flag: "wx", mode: 0o600 });
	} catch {
		// The turn does not store, or the disk refused the write.
	}
}

// sentBody is the body the Anthropic SDK serialises for payload, built as
// pi-ai and the SDK build it, from shallow copies: pi-ai sets stream on the
// payload its handlers return (pi-ai dist/api/anthropic-messages.js, after
// the onPayload call), and the SDK moves a deprecated output_format into
// output_config and takes betas, user_profile_id and workspace_id out
// (@anthropic-ai/sdk resources/beta/messages/messages.js, create and
// transformOutputFormat). payload itself is never changed.
function sentBody(payload: Record<string, unknown>): Record<string, unknown> {
	let params: Record<string, unknown> = { ...payload, stream: true };
	if (params.output_format) {
		const { output_format: format, ...rest } = params;
		const config = isObject(params.output_config) ? params.output_config : {};
		params = { ...rest, output_config: { ...config, format } };
	}
	return withoutFields(params, ANTHROPIC_UNSENT_FIELDS);
}

// withoutFields is a shallow copy of body without fields, its other keys in
// their order: what the SDK's rest destructuring leaves. body itself is
// never changed.
function withoutFields(body: Record<string, unknown>, fields: ReadonlySet<string>): Record<string, unknown> {
	const out: Record<string, unknown> = {};
	for (const k of Object.keys(body)) {
		if (!fields.has(k)) {
			out[k] = body[k];
		}
	}
	return out;
}

// tiled reports whether spans are in order, apart and inside the request.
export function tiled(spans: readonly Span[], bytes: number): boolean {
	let at = 0;
	for (const sp of spans) {
		if (!(Number.isInteger(sp.s) && Number.isInteger(sp.e)) || sp.s < at || sp.e <= sp.s || sp.e > bytes) {
			return false;
		}
		at = sp.e;
	}
	return true;
}

interface ModelInfo {
	api?: unknown;
}

interface TraceContext {
	model?: ModelInfo;
}

interface TraceAPI {
	on(event: "before_provider_request", handler: (event: { payload: unknown }, ctx: TraceContext) => undefined): void;
	appendEntry(customType: string, data?: unknown): void;
}

// registerTrace installs the capture, each request's body written into dir
// before its entry is appended. The handler returns undefined on every path,
// so pi keeps the payload it built.
export function registerTrace(pi: TraceAPI, dir: string | undefined = spoolDir()): void {
	let n = 0;
	pi.on("before_provider_request", (event, ctx) => {
		try {
			n++;
			let api: string | undefined;
			try {
				const a = ctx.model?.api;
				api = typeof a === "string" ? a : undefined;
			} catch {
				api = undefined;
			}
			const entry = capture(api, event.payload, n, (body) => spool(dir, n, body));
			if (entry !== undefined) {
				pi.appendEntry(TRACE_ENTRY, entry);
			}
		} catch {
			// No entry: the step reads capture missing.
		}
		return undefined;
	});
}
