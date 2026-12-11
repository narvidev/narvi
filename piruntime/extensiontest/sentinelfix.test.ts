// The extension's own test (`make pi-extension-test`): Node's test runner,
// Node stripping the types, no package installed. It lives outside
// extension/, so nothing here ships in the sandbox image or enters the
// pin's digest.
//
// It checks the sentinel fix's path check (extension/sentinelfix.ts): its
// glob matcher and grammar against the table piruntime's Go tests read too
// (testdata/sentinel-fix-path-vectors.json), its decision on a workspace
// laid out on disk, and the extension's tool_call handler in each mode,
// failing closed.

import assert from "node:assert/strict";
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, realpathSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { after, describe, test } from "node:test";
import { fileURLToPath } from "node:url";

import narvi from "../extension/index.ts";
import { check, loadPatterns, matchesPattern, patternsFile, SENTINEL_FIX_PATHS_FILE, validPattern } from "../extension/sentinelfix.ts";

const extensionDir = fileURLToPath(new URL("../extension/", import.meta.url));

interface VectorTable {
	grammar: { pattern: string; valid: boolean }[];
	vectors: { path: string; allowed: boolean }[];
}

const table = JSON.parse(
	readFileSync(fileURLToPath(new URL("../testdata/sentinel-fix-path-vectors.json", import.meta.url)), "utf8"),
) as VectorTable;

const patterns = loadPatterns(patternsFile());

const scratch = realpathSync(mkdtempSync(join(tmpdir(), "narvi-sentinel-")));
after(() => rmSync(scratch, { recursive: true, force: true }));

describe("the shared table", () => {
	test("the grammar: each pattern is valid exactly when the table says", () => {
		for (const { pattern, valid } of table.grammar) {
			assert.equal(validPattern(pattern), valid, JSON.stringify(pattern));
		}
	});
	test("the vectors: each path is allowed by the generated list exactly when the table says", () => {
		assert.ok(table.vectors.length > 0);
		for (const { path, allowed } of table.vectors) {
			assert.equal(patterns.some((p) => matchesPattern(p, path)), allowed, JSON.stringify(path));
		}
	});
});

describe("loadPatterns", () => {
	test("the generated file is the Go list", () => {
		assert.deepEqual(patterns, ["**/*_test.go", "**/testdata/**", "docs/**", "**/*.md", "**/*.mdx"]);
		assert.equal(patternsFile(), join(extensionDir, SENTINEL_FIX_PATHS_FILE));
	});
	const bad: [string, string | undefined][] = [
		["a missing file", undefined],
		["not JSON", "{"],
		["no list", '{"generatedBy":"x"}'],
		["an empty list", '{"patterns":[]}'],
		["a list that is not one", '{"patterns":"docs/**"}'],
		["a pattern that is not a string", '{"patterns":["docs/**",7]}'],
		["a pattern outside the grammar", '{"patterns":["docs/**","src/[a-z].go"]}'],
		["an absolute pattern", '{"patterns":["/etc/**"]}'],
	];
	for (const [name, content] of bad) {
		test(`refuses ${name}`, () => {
			const file = join(scratch, `patterns-${name.replaceAll(" ", "-")}.json`);
			if (content !== undefined) {
				writeFileSync(file, content);
			}
			assert.throws(() => loadPatterns(file));
		});
	}
});

// The workspace check decides on: <scratch>/ws, holding one repository,
// and <scratch>/outside beside it.
const ws = join(scratch, "ws");
const outside = join(scratch, "outside");
for (const dir of [join(ws, "repo", "src"), join(ws, "repo", "pkg"), join(ws, "repo", "docs"), join(outside, "dir")]) {
	mkdirSync(dir, { recursive: true });
}
writeFileSync(join(ws, "repo", "src", "main.go"), "package main\n");
writeFileSync(join(ws, "repo", "pkg", "foo_test.go"), "package pkg\n");
writeFileSync(join(outside, "target.md"), "outside\n");
symlinkSync(join(outside, "target.md"), join(ws, "repo", "notes.md"));
symlinkSync(join(outside, "dir"), join(ws, "repo", "linkdocs"));
symlinkSync(join(outside, "nothing.md"), join(ws, "repo", "dangling.md"));
symlinkSync(join(ws, "repo", "src", "main.go"), join(ws, "repo", "alias_test.go"));
symlinkSync(join(outside, "target.md"), join(ws, "repo", "a b.md"));
symlinkSync("loop.md", join(ws, "loop.md"));

type Want = "allow" | "throw" | RegExp;

const cases: { name: string; tool?: string; input: unknown; want: Want }[] = [
	{ name: "a test file", input: { path: "repo/pkg/foo_test.go" }, want: "allow" },
	{ name: "a test file, by edit", tool: "edit", input: { path: "repo/pkg/foo_test.go", edits: [] }, want: "allow" },
	{ name: "a doc under the repository's docs/", input: { path: "repo/docs/guide.txt" }, want: "allow" },
	{ name: "a doc under the workspace's docs/", input: { path: "docs/guide.txt" }, want: "allow" },
	{ name: "a new markdown file", input: { path: "repo/README.md" }, want: "allow" },
	{ name: "a new file under directories that do not exist yet", input: { path: "repo/new/deeper/x_test.go" }, want: "allow" },
	{ name: "an absolute test path inside", input: { path: join(ws, "repo", "pkg", "bar_test.go") }, want: "allow" },
	{ name: "@-prefixed, allowed once stripped", input: { path: "@docs/guide.txt" }, want: "allow" },
	{ name: "a source file", input: { path: "repo/src/main.go" }, want: /matches none of/ },
	{ name: "a source file, by edit", tool: "edit", input: { path: "repo/src/main.go", edits: [] }, want: /matches none of/ },
	{ name: "a new source file under a new directory", input: { path: "repo/new/main.go" }, want: /matches none of/ },
	{ name: "a file at the workspace's root", input: { path: "Makefile" }, want: /matches none of/ },
	{ name: "~", input: { path: "~" }, want: /starts with ~/ },
	{ name: "~/", input: { path: "~/notes.md" }, want: /starts with ~/ },
	{ name: "@~/", input: { path: "@~/notes.md" }, want: /starts with ~/ },
	{ name: "file:", input: { path: `file://${ws}/repo/x.md` }, want: /file: URL/ },
	{ name: "FILE:", input: { path: `FILE://${ws}/repo/x.md` }, want: /file: URL/ },
	{ name: "@file:", input: { path: `@file://${ws}/repo/x.md` }, want: /file: URL/ },
	{ name: "a NUL", input: { path: "repo/x\0.md" }, want: /holds a NUL/ },
	{ name: ".. out of the workspace", input: { path: "../outside/x.md" }, want: /outside the workspace/ },
	{ name: ".. through the repository", input: { path: "repo/../../outside/x.md" }, want: /outside the workspace/ },
	{ name: "absolute outside", input: { path: join(outside, "x.md") }, want: /outside the workspace/ },
	{ name: "@ then absolute outside", input: { path: `@${join(outside, "x.md")}` }, want: /outside the workspace/ },
	{ name: "a symlink inside pointing out", input: { path: "repo/notes.md" }, want: /outside the workspace/ },
	{ name: "a symlinked parent directory", input: { path: "repo/linkdocs/x.md" }, want: /outside the workspace/ },
	{ name: "a Unicode space naming a symlink out", input: { path: "repo/a b.md" }, want: /outside the workspace/ },
	{ name: "a test-named symlink to a source file", input: { path: "repo/alias_test.go" }, want: /matches none of/ },
	{ name: "the workspace itself", input: { path: "." }, want: /the workspace itself/ },
	{ name: "a dangling symlink", input: { path: "repo/dangling.md" }, want: "throw" },
	{ name: "a symlink loop", input: { path: "loop.md" }, want: "throw" },
	{ name: "an empty path", input: { path: "" }, want: /names no path/ },
	{ name: "a path that is not a string", input: { path: 7 }, want: /names no path/ },
	{ name: "no path", input: { content: "x" }, want: /names no path/ },
	{ name: "no input", input: null, want: /names no path/ },
	{ name: "bash is not held", tool: "bash", input: { command: "echo > repo/src/main.go" }, want: "allow" },
	{ name: "read is not held", tool: "read", input: { path: "/etc/hosts" }, want: "allow" },
];

describe("check", () => {
	for (const c of cases) {
		test(c.name, () => {
			const run = () => check(c.tool ?? "write", c.input, ws, patterns);
			if (c.want === "throw") {
				assert.throws(run);
				return;
			}
			const got = run();
			if (c.want === "allow") {
				assert.equal(got, undefined);
				return;
			}
			assert.ok(got?.block === true, `not blocked: ${JSON.stringify(got)}`);
			assert.match(got.reason, c.want);
		});
	}
	test("a workspace that is not absolute, or does not exist, throws", () => {
		assert.throws(() => check("write", { path: "x_test.go" }, "ws", patterns));
		assert.throws(() => check("write", { path: "x_test.go" }, join(scratch, "no-such-workspace"), patterns));
	});
});

// A fake of the part of pi's extension API the extension uses.
interface Registered {
	handlers: Map<string, (event: unknown, ctx: unknown) => unknown>;
	status: Map<string, string | undefined>;
}

function load(factory: (pi: unknown) => void, mode: string | undefined): Registered {
	const r: Registered = { handlers: new Map(), status: new Map() };
	factory({
		registerFlag() {},
		getFlag: (name: string) => (name === "narvi-mode" ? mode : undefined),
		on: (event: string, handler: (event: unknown, ctx: unknown) => unknown) => r.handlers.set(event, handler),
		registerTool() {},
	});
	r.handlers.get("session_start")?.({}, { ui: { setStatus: (k: string, v: string | undefined) => r.status.set(k, v) }, cwd: ws });
	return r;
}

function toolCall(r: Registered, toolName: string, input: unknown, cwd: unknown = ws): unknown {
	const handler = r.handlers.get("tool_call");
	assert.ok(handler);
	return handler({ type: "tool_call", toolName, toolCallId: "call-1", input }, { cwd });
}

function blocked(got: unknown, reason: RegExp): void {
	const b = got as { block?: unknown; reason?: unknown } | undefined;
	assert.equal(b?.block, true, `not blocked: ${JSON.stringify(got)}`);
	assert.match(String(b?.reason), reason);
}

describe("the tool_call handler", () => {
	test("sentinel_fix: edit and write are checked, other tools run", () => {
		const r = load(narvi as (pi: unknown) => void, "sentinel_fix");
		assert.equal(r.status.get("narvi"), "ready:sentinel_fix");
		blocked(toolCall(r, "write", { path: "repo/src/main.go", content: "x" }), /matches none of/);
		blocked(toolCall(r, "edit", { path: "repo/notes.md", edits: [] }), /outside the workspace/);
		assert.equal(toolCall(r, "write", { path: "repo/pkg/new_test.go", content: "x" }), undefined);
		assert.equal(toolCall(r, "bash", { command: "true" }), undefined);
		assert.equal(toolCall(r, "narvi_task", { type: "general", description: "d", prompt: "p" }), undefined);
	});
	test("sentinel_fix: anything the check cannot decide blocks the call", () => {
		const r = load(narvi as (pi: unknown) => void, "sentinel_fix");
		blocked(toolCall(r, "write", { path: "repo/dangling.md", content: "x" }), /could not decide/);
		blocked(toolCall(r, "write", { path: "x_test.go", content: "x" }, join(scratch, "no-such-workspace")), /could not decide/);
		const handler = r.handlers.get("tool_call");
		assert.ok(handler);
		const throwingCtx = {
			get cwd(): string {
				throw new Error("this context is stale");
			},
		};
		blocked(handler({ type: "tool_call", toolName: "write", input: { path: "x_test.go" } }, throwingCtx), /could not decide/);
		blocked(handler(null, { cwd: ws }), /could not decide/);
	});
	for (const mode of ["build", "plan"]) {
		test(`${mode}: not restricted by the check`, () => {
			const r = load(narvi as (pi: unknown) => void, mode);
			assert.equal(r.status.get("narvi"), `ready:${mode}`);
			assert.equal(toolCall(r, "write", { path: "repo/src/main.go", content: "x" }), undefined);
			assert.equal(toolCall(r, "write", { path: "~/x", content: "x" }), undefined);
			assert.equal(toolCall(r, "edit", { path: join(outside, "x.md"), edits: [] }), undefined);
		});
	}
	for (const mode of [undefined, "review", "sentinel-fix"]) {
		test(`an unknown mode (${String(mode)}): every tool is blocked, nothing is ready`, () => {
			const r = load(narvi as (pi: unknown) => void, mode);
			assert.equal(r.status.get("narvi"), undefined);
			blocked(toolCall(r, "read", { path: "repo/src/main.go" }), /no valid --narvi-mode/);
			blocked(toolCall(r, "write", { path: "repo/pkg/x_test.go", content: "x" }), /no valid --narvi-mode/);
		});
	}
});

describe("an unreadable list", () => {
	// The extension's two files copied beside a list that cannot be used:
	// every edit and write is blocked, with the reason; bash still runs.
	const variants: [string, string | undefined][] = [
		["missing", undefined],
		["not JSON", "{"],
		["outside the grammar", '{"patterns":["**/*.go["]}'],
	];
	for (const [name, content] of variants) {
		test(`${name}: edit and write blocked, bash runs`, async () => {
			const dir = join(scratch, `ext-${name.replaceAll(" ", "-")}`);
			mkdirSync(dir);
			for (const file of ["index.ts", "sentinelfix.ts"]) {
				copyFileSync(join(extensionDir, file), join(dir, file));
			}
			if (content !== undefined) {
				writeFileSync(join(dir, SENTINEL_FIX_PATHS_FILE), content);
			}
			const copy = (await import(join(dir, "index.ts"))) as { default: (pi: unknown) => void };
			const r = load(copy.default, "sentinel_fix");
			blocked(toolCall(r, "write", { path: "repo/pkg/x_test.go", content: "x" }), /could not decide/);
			blocked(toolCall(r, "edit", { path: "repo/docs/guide.txt", edits: [] }), /could not decide/);
			assert.equal(toolCall(r, "bash", { command: "true" }), undefined);
		});
	}
});
