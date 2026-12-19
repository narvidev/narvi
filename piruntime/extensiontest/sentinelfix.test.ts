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
import { chmodSync, copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, realpathSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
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
// A directory the check may not search, made searchable again before the
// scratch tree is removed.
const locked = join(scratch, "ws", "repo", "locked");
after(() => {
	chmodSync(locked, 0o755);
	rmSync(scratch, { recursive: true, force: true });
});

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

// The workspace check decides on: <scratch>/ws, holding the repository
// repo, a repository named docs (its .git a file, as a worktree's is), a
// repository casey holding Docs/, and notrepo, a directory that is no
// repository; <scratch>/outside beside it.
const ws = join(scratch, "ws");
const outside = join(scratch, "outside");
for (const dir of [
	join(ws, "repo", ".git"),
	join(ws, "repo", "src"),
	join(ws, "repo", "pkg"),
	join(ws, "repo", "docs"),
	join(ws, "repo", "cmd", "app"),
	join(ws, "docs", "src"),
	join(ws, "casey", ".git"),
	join(ws, "casey", "Docs"),
	join(ws, "notrepo", "pkg"),
	join(outside, "dir"),
	join(outside, "a", "b"),
	locked,
]) {
	mkdirSync(dir, { recursive: true });
}
writeFileSync(join(ws, "repo", "src", "main.go"), "package main\n");
writeFileSync(join(ws, "repo", "pkg", "foo_test.go"), "package pkg\n");
writeFileSync(join(ws, "repo", "cmd", "main.go"), "package main\n");
writeFileSync(join(ws, "repo", "docs", "main.go"), "package decoy\n");
writeFileSync(join(ws, "docs", ".git"), "gitdir: /elsewhere\n");
writeFileSync(join(ws, "docs", "src", "main.go"), "package main\n");
writeFileSync(join(outside, "target.md"), "outside\n");
symlinkSync(join(outside, "target.md"), join(ws, "repo", "notes.md"));
symlinkSync(join(outside, "dir"), join(ws, "repo", "linkdocs"));
symlinkSync(join(outside, "nothing.md"), join(ws, "repo", "dangling.md"));
symlinkSync(join(ws, "repo", "src", "main.go"), join(ws, "repo", "alias_test.go"));
symlinkSync(join(outside, "target.md"), join(ws, "repo", "a b.md"));
symlinkSync("loop.md", join(ws, "loop.md"));
symlinkSync("loopb", join(ws, "repo", "docs", "loopa"));
symlinkSync("loopa", join(ws, "repo", "docs", "loopb"));
// Chained links whose target's ".." follows the link before it: the
// kernel resolves D to repo/cmd, D2 to outside, D3 to outside/a, where a
// lexical "S/.." would cancel S and land in repo/docs.
symlinkSync("../cmd/app", join(ws, "repo", "docs", "S"));
symlinkSync("S/..", join(ws, "repo", "docs", "D"));
symlinkSync(join(outside, "a", "b"), join(ws, "repo", "docs", "S2"));
symlinkSync("S2/../..", join(ws, "repo", "docs", "D2"));
symlinkSync("S2/..", join(ws, "repo", "docs", "D3"));
chmodSync(locked, 0o000);

// <scratch>/plain is a workspace whose docs/ is no repository, beside its
// repository repo.
const plain = join(scratch, "plain");
for (const dir of [join(plain, "docs"), join(plain, "repo", ".git"), join(plain, "repo", "docs")]) {
	mkdirSync(dir, { recursive: true });
}

// <scratch>/lw/W is a workspace reached through a chained link: the
// kernel resolves W to lw/real; a lexical "S/.." resolves it to lw, where
// a repository repo sits beside the workspace.
const lw = join(scratch, "lw");
for (const dir of [join(lw, "real", "sub"), join(lw, "real", "repo", ".git"), join(lw, "real", "repo", "pkg"), join(lw, "repo", ".git"), join(lw, "repo", "pkg")]) {
	mkdirSync(dir, { recursive: true });
}
symlinkSync("real/sub", join(lw, "S"));
symlinkSync("S/..", join(lw, "W"));

// Whether this filesystem folds case, as macOS's does by default: there
// casey/docs is casey/Docs, and a path is judged on the name on disk.
const foldsCase = existsSync(join(ws, "casey", "docs"));

type Want = "allow" | "throw" | RegExp;

const cases: { name: string; tool?: string; input: unknown; cwd?: string; want: Want }[] = [
	{ name: "a test file", input: { path: "repo/pkg/foo_test.go" }, want: "allow" },
	{ name: "a test file, by edit", tool: "edit", input: { path: "repo/pkg/foo_test.go", edits: [] }, want: "allow" },
	{ name: "a doc under the repository's docs/", input: { path: "repo/docs/guide.txt" }, want: "allow" },
	{ name: "a new markdown file", input: { path: "repo/README.md" }, want: "allow" },
	{ name: "a new file under directories that do not exist yet", input: { path: "repo/new/deeper/x_test.go" }, want: "allow" },
	{ name: "an absolute test path inside", input: { path: join(ws, "repo", "pkg", "bar_test.go") }, want: "allow" },
	{ name: "@-prefixed, allowed once stripped", input: { path: "@repo/docs/guide.txt" }, want: "allow" },
	{ name: "a source file", input: { path: "repo/src/main.go" }, want: /\(src\/main\.go in the repository repo\) matches none of/ },
	{ name: "a source file, by edit", tool: "edit", input: { path: "repo/src/main.go", edits: [] }, want: /matches none of/ },
	{ name: "a new source file under a new directory", input: { path: "repo/new/main.go" }, want: /matches none of/ },
	{ name: "a repository named docs: its source", input: { path: "docs/src/main.go" }, want: /\(src\/main\.go in the repository docs\) matches none of/ },
	{ name: "a repository named docs: its docs/", input: { path: "docs/docs/x.md" }, want: "allow" },
	{ name: "a repository named docs: a markdown file", input: { path: "docs/README.md" }, want: "allow" },
	{ name: "a file at the workspace's root", input: { path: "Makefile" }, want: /not inside a repository/ },
	{ name: "a repository itself", input: { path: "repo" }, want: /not inside a repository/ },
	{ name: "a directory that is no repository", input: { path: "notrepo/pkg/x_test.go" }, want: /not inside a repository/ },
	{ name: "a new directory at the workspace's root", input: { path: "newrepo/x_test.go" }, want: /not inside a repository/ },
	{ name: "no repository: a markdown file at the root", input: { path: "x.md" }, cwd: plain, want: /not inside a repository/ },
	{ name: "no repository: docs/ at the root", input: { path: "docs/x.md" }, cwd: plain, want: /not inside a repository/ },
	{ name: "no repository: the repository beside it still allowed", input: { path: "repo/docs/x.md" }, cwd: plain, want: "allow" },
	{ name: "a chained link: a new file lands in cmd/", input: { path: "repo/docs/D/backdoor.go" }, want: /\(cmd\/backdoor\.go in the repository repo\) matches none of/ },
	{ name: "a chained link: the decoy itself", input: { path: "repo/docs/main.go" }, want: "allow" },
	{ name: "a chained link: past the decoy, cmd/main.go", input: { path: "repo/docs/D/main.go" }, want: /\(cmd\/main\.go in the repository repo\) matches none of/ },
	{ name: "a chained link: out of the workspace", input: { path: "repo/docs/D2/evil.md" }, want: /outside the workspace/ },
	{ name: "a chained link: out of the workspace, any name", input: { path: "repo/docs/D3/any.go" }, want: /outside the workspace/ },
	{ name: "a workspace through a chained link: a test file inside", input: { path: "repo/pkg/x_test.go" }, cwd: join(lw, "W"), want: "allow" },
	{ name: "a workspace through a chained link: .. to the repository beside it", input: { path: "../repo/pkg/x_test.go" }, cwd: join(lw, "W"), want: /outside the workspace/ },
	{
		name: "a directory whose name on disk differs in case",
		input: { path: "casey/docs/x.go" },
		want: foldsCase ? /\(Docs\/x\.go in the repository casey\) matches none of/ : "allow",
	},
	{ name: "a markdown file under it", input: { path: "casey/docs/x.md" }, want: "allow" },
	{ name: "a file used as a directory", input: { path: "repo/pkg/foo_test.go/x_test.go" }, want: "throw" },
	{ name: "a symlink loop as a directory", input: { path: "repo/docs/loopa/x.md" }, want: "throw" },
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
			const run = () => check(c.tool ?? "write", c.input, c.cwd ?? ws, patterns);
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
	test("a directory it may not search throws", { skip: process.getuid?.() === 0 ? "root searches every directory" : false }, () => {
		assert.throws(() => check("write", { path: "repo/locked/x_test.go" }, ws, patterns), { code: "EACCES" });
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
	test("sentinel_fix: a path the kernel does not resolve blocks the call, with the kernel's reason", () => {
		const r = load(narvi as (pi: unknown) => void, "sentinel_fix");
		blocked(toolCall(r, "write", { path: "repo/dangling.md", content: "x" }), /could not decide .*does not resolve/);
		blocked(toolCall(r, "write", { path: "repo/pkg/foo_test.go/x_test.go", content: "x" }), /could not decide .*ENOTDIR/);
		blocked(toolCall(r, "write", { path: "repo/docs/loopa/x.md", content: "x" }), /could not decide .*ELOOP/);
		blocked(toolCall(r, "write", { path: "loop.md", content: "x" }), /could not decide .*ELOOP/);
		if (process.getuid?.() !== 0) {
			blocked(toolCall(r, "write", { path: "repo/locked/x_test.go", content: "x" }), /could not decide .*EACCES/);
		}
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
	// The extension's code copied beside a list that cannot be used:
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
			for (const file of ["index.ts", "sentinelfix.ts", "trace.ts"]) {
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
