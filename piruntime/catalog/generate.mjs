// Generates pi's model catalogue (technical plan §45.3; its shape is
// recorded in docs/DECISIONS.md) from the bundled model data of the pi-ai
// package pinned in piruntime/package-lock.json, with no network.
//
// Run by `make pi-catalog` on the pinned Node, after
// `npm ci --ignore-scripts` in piruntime/:
//
//   node piruntime/catalog/generate.mjs internal/app/modelcatalog/snapshot.json
//
// CI regenerates the file and fails on any difference, so the catalogue is
// never edited by hand. The levels come from pi-ai's own functions, never a
// copy of its rules: `variants` is getSupportedThinkingLevels, in pi's
// order, and `defaultLevel` is clampThinkingLevel(model, "medium"), since
// pi's data records no default and set_model otherwise keeps the session's
// current level. A model whose input or output price is not strictly
// positive is unpriced, `cost: null`, never 0, so it never reads as free.
// Each provider records `api`, the one API its chat models are served
// through, or null when they are served through more than one, and
// `keyEnvNames`, the variables pi-ai reads its API key from. The output
// is stable: providers and models sorted by id, object keys sorted, the
// `source` header first.

import { readFileSync, writeFileSync } from "node:fs";
import { findEnvKeys } from "@earendil-works/pi-ai/compat";
import { clampThinkingLevel, getSupportedThinkingLevels } from "@earendil-works/pi-ai/models";
import { getBuiltinModelDataGeneratedAt, getBuiltinModels } from "@earendil-works/pi-ai/providers/all";

const PACKAGE = "@earendil-works/pi-ai";

// The providers pi runs a model of: the three Narvi delivers an API key
// for (technical plan §25.1); openai-codex, pi-ai's provider for the
// models a linked ChatGPT account serves, run on the session's openai
// credential when it is the ChatGPT link (§29, docs/DECISIONS.md); and the
// providers OpenCode ran on a key from a sandbox secret that one deployment
// key in one variable authenticates at an endpoint fixed in pi's data,
// with a priced chat model, confirmed against the pinned OpenCode's bundled
// catalogue (docs/DECISIONS.md, the opened providers). pi-ai's ids.
const PROVIDERS = [
  "anthropic",
  "google",
  "openai",
  "openai-codex",
  "baseten",
  "cerebras",
  "deepseek",
  "fireworks",
  "groq",
  "huggingface",
  "minimax",
  "minimax-cn",
  "mistral",
  "moonshotai",
  "openrouter",
  "together",
  "vercel-ai-gateway",
  "xai",
  "xiaomi",
];

// The level a turn runs at when it names none, before clamping to the
// model's own levels.
const DEFAULT_LEVEL = "medium";

function fail(message) {
  throw new Error(`pi-catalog: ${message}`);
}

function isPositive(n) {
  return Number.isFinite(n) && n > 0;
}

function isPrice(n) {
  return Number.isFinite(n) && n >= 0;
}

// The installed package's own version: the lockfile's, after `npm ci`.
function installedVersion() {
  const manifest = JSON.parse(readFileSync(new URL("../package.json", import.meta.resolve(PACKAGE)), "utf8"));
  if (manifest.name !== PACKAGE || typeof manifest.version !== "string") {
    fail(`resolved ${manifest.name}@${manifest.version}, want ${PACKAGE}`);
  }
  return manifest.version;
}

function dataGeneratedAt() {
  const ms = getBuiltinModelDataGeneratedAt();
  if (!Number.isFinite(ms)) {
    fail("the bundled model data records no generation time");
  }
  return new Date(ms).toISOString();
}

function tier(model, t) {
  if (!Number.isInteger(t.inputTokensAbove) || t.inputTokensAbove <= 0) {
    fail(`${model.provider}/${model.id}: a tier starts at ${t.inputTokensAbove} input tokens`);
  }
  if (!isPositive(t.input) || !isPositive(t.output) || !isPrice(t.cacheRead) || !isPrice(t.cacheWrite)) {
    fail(`${model.provider}/${model.id}: the tier above ${t.inputTokensAbove} tokens is not priced`);
  }
  return {
    inputTokensAbove: t.inputTokensAbove,
    input: t.input,
    output: t.output,
    cacheRead: t.cacheRead,
    cacheWrite: t.cacheWrite,
  };
}

function cost(model) {
  const c = model.cost ?? {};
  if (!isPositive(c.input) || !isPositive(c.output)) {
    return null;
  }
  if (!isPrice(c.cacheRead) || !isPrice(c.cacheWrite)) {
    fail(`${model.provider}/${model.id}: cache prices ${c.cacheRead} and ${c.cacheWrite}`);
  }
  const out = { input: c.input, output: c.output, cacheRead: c.cacheRead, cacheWrite: c.cacheWrite };
  const tiers = (c.tiers ?? []).map((t) => tier(model, t));
  if (tiers.length > 0) {
    out.tiers = tiers.sort((a, b) => a.inputTokensAbove - b.inputTokensAbove);
  }
  return out;
}

function entry(provider, model) {
  if (model.type !== "chat") {
    fail(`${provider}/${model.id} is a ${model.type} model, want chat models only`);
  }
  if (model.provider !== provider) {
    fail(`${provider}/${model.id} names provider ${model.provider}`);
  }
  if (typeof model.id !== "string" || model.id === "" || typeof model.name !== "string") {
    fail(`${provider}: a model without an id or a name`);
  }
  if (!Number.isInteger(model.contextWindow) || model.contextWindow <= 0) {
    fail(`${provider}/${model.id}: context window ${model.contextWindow}`);
  }
  if (!Number.isInteger(model.maxTokens) || model.maxTokens <= 0) {
    fail(`${provider}/${model.id}: at most ${model.maxTokens} output tokens`);
  }
  return {
    id: model.id,
    name: model.name,
    contextWindow: model.contextWindow,
    maxTokens: model.maxTokens,
    reasoning: model.reasoning === true,
    toolCall: true,
    variants: getSupportedThinkingLevels(model),
    defaultLevel: clampThinkingLevel(model, DEFAULT_LEVEL),
    cost: cost(model),
  };
}

// chatAPI is the one API every chat model of a provider is served through:
// the `api` a models-file entry Narvi writes for a model added in Settings
// names (technical plan §45.3), since pi otherwise takes the provider's
// first chat model's, or openai-completions. It is null for a provider
// whose chat models use two or more APIs, whose generated models still
// run, each on its own: which one an added model would speak is a guess,
// so none is recorded.
function chatAPI(id, models) {
  const apis = [...new Set(models.map((m) => m.api))];
  if (apis.some((api) => typeof api !== "string" || api === "")) {
    fail(`${id} has a chat model with no API`);
  }
  if (apis.length === 0) {
    fail(`${id} has no chat model`);
  }
  return apis.length === 1 ? apis[0] : null;
}

// everyVariableSet is an environment in which every variable is set, so
// findEnvKeys, which answers the variables it reads that are set, answers
// every one it reads.
const everyVariableSet = new Proxy({}, { get: (_, name) => (typeof name === "string" ? "set" : undefined) });

// keyEnvNames is the environment variables pi-ai reads provider's API key
// from, in the order it reads them (its findEnvKeys), or null for a
// provider it reads none for (openai-codex, whose credential is the
// ChatGPT link). The agent's key table is held to it, so a variable pi-ai
// renames fails a test rather than a turn. pi-ai exports findEnvKeys from
// its compat entry point alone; a version without it fails this import in
// the pull request that moves the pin.
function keyEnvNames(id) {
  const names = findEnvKeys(id, everyVariableSet);
  if (names === undefined) {
    return null;
  }
  if (!Array.isArray(names) || names.length === 0 || names.some((n) => typeof n !== "string" || n === "")) {
    fail(`${id}: pi-ai's key variables ${JSON.stringify(names)}`);
  }
  return names;
}

function providers() {
  if (new Set(PROVIDERS).size !== PROVIDERS.length) {
    fail("a provider is listed twice");
  }
  return [...PROVIDERS].sort().map((id) => {
    const builtin = getBuiltinModels(id);
    const models = builtin.map((m) => entry(id, m));
    if (models.length === 0) {
      fail(`${id} has no chat model`);
    }
    models.sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
    for (let i = 1; i < models.length; i++) {
      if (models[i].id === models[i - 1].id) {
        fail(`${id}/${models[i].id} is listed twice`);
      }
    }
    return { id, api: chatAPI(id, builtin), keyEnvNames: keyEnvNames(id), models };
  });
}

// sortKeys returns value with every object's keys in sorted order; arrays
// keep theirs.
function sortKeys(value) {
  if (Array.isArray(value)) {
    return value.map(sortKeys);
  }
  if (value !== null && typeof value === "object") {
    return Object.fromEntries(
      Object.keys(value)
        .sort()
        .map((k) => [k, sortKeys(value[k])]),
    );
  }
  return value;
}

const output = process.argv[2];
if (!output) {
  fail("usage: node piruntime/catalog/generate.mjs <output path>");
}
const catalogue = {
  source: sortKeys({ package: PACKAGE, version: installedVersion(), dataGeneratedAt: dataGeneratedAt() }),
  providers: sortKeys(providers()),
};
writeFileSync(output, `${JSON.stringify(catalogue, null, 2)}\n`);
