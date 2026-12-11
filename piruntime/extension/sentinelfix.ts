// The sentinel fix's path check (technical plan §17.2, §45.3,
// docs/DECISIONS.md): in `--narvi-mode sentinel_fix`, the primary's and every
// sub-agent's, an `edit` or `write` is held to §17.2's test and doc
// patterns inside the workspace. It imports Node's built-ins only.
//
// The patterns are piruntime.SentinelFixEditPatterns, the one Go list,
// rendered beside this file as sentinel-fix-paths.json by
// `make pi-extension-data`: nothing here copies them. Their grammar is
// closed: "/"-separated, a segment "**" any number of whole segments (none
// included), "*" within a segment any run of characters but "/", every
// other character itself. A file holding anything else is refused, and
// with it every edit and write.
//
// A call is blocked when its path argument is missing or not a string,
// holds a NUL, or (after pi's own normalisation: Unicode spaces turned to
// plain ones, then one leading "@" stripped, as pi's resolveToCwd does)
// begins with "~" or "file:", forms Narvi never needs, refused rather than
// expanded as pi would. Otherwise the path is resolved against the
// workspace (pi's cwd) as pi resolves it, lexically, and its deepest
// existing ancestor through the kernel's realpath(3), symlinks followed
// the way pi's write will follow them: Node's own realpathSync is not
// used, since it applies a link target's ".." before following the link
// that precedes it, where the kernel follows that link first. A path
// whose real place is outside the workspace is blocked, and so is one
// whose ancestor exists but does not resolve (a dangling symlink, a loop,
// a file used as a directory, a directory it may not search). A path
// inside is allowed only when it lies inside a repository, a directory
// <workspace>/<name> holding .git (every repository is cloned there), and
// a pattern matches its real path relative to that repository, the path
// §17.4's merge gate checks; a path anywhere else in the workspace is
// blocked. Every reason names the call's path.
//
// This is a guard in the agent's own process, and check-then-write: a
// bash call running beside the edit can swap a symlink between the check
// and the write. bash itself stays allowed, as on OpenCode. §17.4's merge
// gate re-checks the fix's diff and stays the authority.

import { lstatSync, readFileSync, realpathSync, statSync } from "node:fs";
import { basename, dirname, isAbsolute, join, relative, resolve, sep } from "node:path";
import { fileURLToPath } from "node:url";

// SENTINEL_FIX_PATHS_FILE is piruntime.SentinelFixPathsFile.
export const SENTINEL_FIX_PATHS_FILE = "sentinel-fix-paths.json";

// patternsFile is SENTINEL_FIX_PATHS_FILE beside this file.
export function patternsFile(): string {
	return fileURLToPath(new URL(SENTINEL_FIX_PATHS_FILE, import.meta.url));
}

// The tools whose path the check holds.
const GUARDED_TOOLS: readonly string[] = ["edit", "write"];

// guards reports whether the check holds a call of toolName.
export function guards(toolName: unknown): boolean {
	return typeof toolName === "string" && GUARDED_TOOLS.includes(toolName);
}

// pi's own set of Unicode spaces (pi-coding-agent's dist/utils/paths.js),
// each turned into a plain space before the path is resolved.
const UNICODE_SPACES = /[  -   　]/g;

export interface Block {
	block: true;
	reason: string;
}

// block is a refusal naming why; every refusal reads the same way.
export function block(why: string): Block {
	return {
		block: true,
		reason: `narvi: a sentinel fix edits only test and documentation files inside the workspace: ${why}`,
	};
}

// validPattern is piruntime.ValidSentinelFixPattern.
export function validPattern(pattern: string): boolean {
	if (pattern === "") {
		return false;
	}
	for (const segment of pattern.split("/")) {
		if (segment === "**") {
			continue;
		}
		if (segment === "" || segment === "." || segment === ".." || segment.includes("**") || /[?[\]{}\\!]/.test(segment)) {
			return false;
		}
	}
	return true;
}

// loadPatterns reads the patterns from file, throwing unless it holds a
// non-empty list of patterns, each within the grammar.
export function loadPatterns(file: string): string[] {
	const parsed: unknown = JSON.parse(readFileSync(file, "utf8"));
	const patterns = typeof parsed === "object" && parsed !== null ? (parsed as { patterns?: unknown }).patterns : undefined;
	if (!Array.isArray(patterns) || patterns.length === 0) {
		throw new Error(`${file} holds no list of patterns`);
	}
	for (const pattern of patterns) {
		if (typeof pattern !== "string" || !validPattern(pattern)) {
			throw new Error(`${file} holds ${JSON.stringify(pattern)}, outside the patterns' grammar`);
		}
	}
	return patterns as string[];
}

function escapeRegExp(text: string): string {
	return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

// segmentMatches matches one pattern segment, "*" any run but "/".
function segmentMatches(pattern: string, segment: string): boolean {
	return new RegExp("^" + pattern.split("*").map(escapeRegExp).join("[^/]*") + "$").test(segment);
}

function segmentsMatch(pattern: readonly string[], segments: readonly string[]): boolean {
	if (pattern.length === 0) {
		return segments.length === 0;
	}
	if (pattern[0] === "**") {
		for (let i = 0; i <= segments.length; i++) {
			if (segmentsMatch(pattern.slice(1), segments.slice(i))) {
				return true;
			}
		}
		return false;
	}
	return segments.length > 0 && segmentMatches(pattern[0], segments[0]) && segmentsMatch(pattern.slice(1), segments.slice(1));
}

// matchesPattern reports whether a "/"-separated relative path matches
// one pattern of the grammar.
export function matchesPattern(pattern: string, path: string): boolean {
	return segmentsMatch(pattern.split("/"), path.split("/"));
}

function errorCode(err: unknown): string | undefined {
	return typeof err === "object" && err !== null ? (err as { code?: unknown }).code as string | undefined : undefined;
}

// realPlace is where a write to the absolute, lexically resolved path p
// lands: its deepest existing ancestor through the kernel's realpath(3)
// (realpathSync.native: each symlink followed before any ".." after it is
// applied, as an open of p resolves it), joined with the rest. The rest
// holds no "." or ".." (p is resolved) and none of it exists, so pi's
// write creates it as plain directories and a file under that ancestor;
// lstat, which tells "does not exist" from "does not resolve", is the
// kernel's too. It throws when an ancestor exists but does not resolve (a
// dangling symlink, a loop, a file used as a directory) or cannot be
// read, so the caller blocks.
function realPlace(p: string): string {
	const rest: string[] = [];
	let current = p;
	for (;;) {
		try {
			return join(realpathSync.native(current), ...rest);
		} catch (err) {
			if (errorCode(err) !== "ENOENT") {
				throw err;
			}
		}
		let exists = true;
		try {
			lstatSync(current);
		} catch (err) {
			if (errorCode(err) !== "ENOENT") {
				throw err;
			}
			exists = false;
		}
		if (exists) {
			throw new Error(`${current} exists but does not resolve`);
		}
		const parent = dirname(current);
		if (parent === current) {
			throw new Error(`no ancestor of ${p} exists`);
		}
		rest.unshift(basename(current));
		current = parent;
	}
}

// check is the sentinel fix's decision on one tool call: undefined lets it
// run, a Block refuses it. cwd is the workspace, pi's working directory.
// It throws on anything it cannot decide (an unreadable workspace), and
// its caller blocks the call then.
export function check(toolName: string, input: unknown, cwd: string, patterns: readonly string[]): Block | undefined {
	if (!guards(toolName)) {
		return undefined;
	}
	const raw = typeof input === "object" && input !== null ? (input as { path?: unknown }).path : undefined;
	if (typeof raw !== "string" || raw === "") {
		return block(`the ${toolName} call names no path`);
	}
	const quoted = JSON.stringify(raw);
	if (raw.includes("\0")) {
		return block(`the path ${quoted} holds a NUL`);
	}
	let normalized = raw.replace(UNICODE_SPACES, " ");
	if (normalized.startsWith("@")) {
		normalized = normalized.slice(1);
	}
	if (normalized.startsWith("~")) {
		return block(`the path ${quoted} starts with ~; name it from the workspace`);
	}
	if (/^file:/i.test(normalized)) {
		return block(`the path ${quoted} is a file: URL; name it from the workspace`);
	}
	if (typeof cwd !== "string" || !isAbsolute(cwd)) {
		throw new Error(`the workspace ${JSON.stringify(cwd)} is not an absolute path`);
	}
	// The workspace's real place, resolved the same way as the target's.
	const root = realpathSync.native(cwd);
	const target = realPlace(isAbsolute(normalized) ? resolve(normalized) : resolve(cwd, normalized));
	const rel = relative(root, target);
	if (rel === "") {
		return block(`the path ${quoted} names the workspace itself`);
	}
	if (rel === ".." || rel.startsWith(".." + sep) || isAbsolute(rel)) {
		return block(`the path ${quoted} is outside the workspace (it lands at ${target})`);
	}
	const [repository, ...inside] = rel.split(sep);
	if (inside.length === 0 || !isRepository(join(root, repository))) {
		return block(`the path ${quoted} (${rel}) is not inside a repository of the workspace`);
	}
	const inRepository = inside.join("/");
	for (const pattern of patterns) {
		if (matchesPattern(pattern, inRepository)) {
			return undefined;
		}
	}
	return block(`the path ${quoted} (${inRepository} in the repository ${repository}) matches none of ${patterns.join(", ")}`);
}

// isRepository reports whether dir, a directory directly under the
// workspace, is a repository: it holds .git, a directory or a file, as
// the sandbox's boot fingerprint reads one. It throws when that cannot be
// told, so the caller blocks.
function isRepository(dir: string): boolean {
	try {
		statSync(join(dir, ".git"));
		return true;
	} catch (err) {
		const code = errorCode(err);
		if (code === "ENOENT" || code === "ENOTDIR") {
			return false;
		}
		throw err;
	}
}
