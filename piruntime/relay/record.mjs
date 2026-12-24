// Records the Messages requests the pinned pi-ai sends (technical plan
// §45.5, docs/DECISIONS.md), for the tests of the model relay, which refuses
// a field it does not know. No network: the answer is a fixed one.
//
// Run by `make pi-relay-requests` on the pinned Node, after
// `npm ci --ignore-scripts` in piruntime/:
//
//   node piruntime/relay/record.mjs internal/domain/modelrelay/testdata
//
// CI records them again and fails on any difference, so a pi bump that adds a
// field to a request meets the relay's tests in the pull request that bumps
// it. A pi-<scenario>.json holds the address called, the anthropic-version and
// anthropic-beta headers and the body, as sent but for the white space; pi-models.json holds the same for one
// conversation on every Anthropic model pi-ai lists, by the model's id, one a
// line, so a model pi adds is met there too. The conversations are written to
// reach every part of a request pi-ai builds: each thinking protocol, tools
// defined and removed midway, images, fallbacks and the two cache lifetimes.

import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { streamSimple } from "@earendil-works/pi-ai/compat";
import { getBuiltinModels } from "@earendil-works/pi-ai/providers/all";

function fail(message) {
  throw new Error(`pi-relay-requests: ${message}`);
}

// pi-ai reads the cache lifetime from the environment when a call names none.
delete process.env.PI_CACHE_RETENTION;

const PIXEL =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==";

const image = { type: "image", mimeType: "image/png", data: PIXEL };
const text = (t) => ({ type: "text", text: t });
const tool = (name, properties) => ({
  name,
  description: `The ${name} tool.`,
  parameters: { type: "object", properties, required: Object.keys(properties), additionalProperties: false },
});
const read = tool("read", { path: { type: "string" } });
const grep = tool("grep", { pattern: { type: "string" }, limit: { type: "integer", minimum: 1 } });
const verdict = { ...tool("verdict", { risk: { type: "string", enum: ["low", "high"] } }), constrainedSampling: { type: "json_schema", strict: "prefer" } };

const usage = {
  input: 1,
  output: 1,
  cacheRead: 0,
  cacheWrite: 0,
  totalTokens: 2,
  cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
};

// conversation is a review a few turns in, as model answered it.
function conversation(model, effort) {
  const answer = (content, stopReason) => ({
    role: "assistant",
    content,
    api: model.api,
    provider: model.provider,
    model: model.id,
    providerThinkingLevel: effort,
    usage,
    stopReason,
    timestamp: 0,
  });
  return [
    { role: "system", content: "You review pull requests.", toolsAdded: [read, grep], timestamp: 0 },
    { role: "user", content: [text("Review this change."), image], timestamp: 0 },
    answer(
      [
        { type: "thinking", thinking: "I should read the file.", thinkingSignature: "c2lnbmF0dXJl" },
        { type: "thinking", thinking: "", thinkingSignature: "cmVkYWN0ZWQ=", redacted: true },
        text("Reading."),
        { type: "toolCall", id: "toolu_1", name: "read", arguments: { path: "a.go" } },
        { type: "toolCall", id: "toolu_2", name: "read", arguments: { path: "a.png" } },
        { type: "toolCall", id: "toolu_3", name: "grep", arguments: { pattern: "x", limit: 1 } },
      ],
      "toolUse",
    ),
    { role: "toolResult", toolCallId: "toolu_1", toolName: "read", content: [text("package a")], isError: false, timestamp: 0 },
    { role: "toolResult", toolCallId: "toolu_2", toolName: "read", content: [image], isError: false, timestamp: 0 },
    { role: "toolResult", toolCallId: "toolu_3", toolName: "grep", content: [text("no match"), image], isError: true, timestamp: 0 },
    { role: "system", content: "Give your verdict.", toolsAdded: [verdict], toolsRemoved: [{ name: "grep" }], timestamp: 0 },
  ];
}

const opening = () => [
  { role: "system", content: "You review pull requests.", toolsAdded: [read], timestamp: 0 },
  { role: "user", content: "Review this change.", timestamp: 0 },
];

// Every scenario beside the conversation on each model: the file it writes,
// the model, the messages and the call's options.
const SCENARIOS = [
  ["opening", "claude-sonnet-5", opening, { reasoning: "medium" }],
  ["temperature", "claude-haiku-4-5", opening, { temperature: 0, maxTokens: 4096 }],
  ["no-cache", "claude-sonnet-5", opening, { reasoning: "low", cacheRetention: "none" }],
  ["cache-one-hour", "claude-sonnet-5", opening, { reasoning: "low", cacheRetention: "long" }],
];

const ANSWER = [
  ["message_start", { message: { id: "msg_1", type: "message", role: "assistant", model: "m", content: [], usage: { input_tokens: 1, output_tokens: 1 } } }],
  ["message_delta", { delta: { stop_reason: "end_turn", stop_sequence: null }, usage: { output_tokens: 1 } }],
  ["message_stop", {}],
]
  .map(([type, data]) => `event: ${type}\ndata: ${JSON.stringify({ type, ...data })}\n\n`)
  .join("");

async function record(id, messages, options) {
  const model = getBuiltinModels("anthropic").find((m) => m.id === id) ?? fail(`pi-ai lists no anthropic/${id}`);
  const sent = [];
  const answer = await streamSimple(
    // A base URL that is not the provider's, as under the relay: pi-ai
    // sends message threads to the provider's own alone.
    { ...model, baseUrl: "http://relay.invalid" },
    { messages: messages(model, options.reasoning) },
    {
      ...options,
      apiKey: "none",
      maxRetries: 0,
      fetch: async (url, init) => {
        const request = new Request(url, init);
        const { pathname, search } = new URL(request.url);
        sent.push({
          path: pathname + search,
          "anthropic-version": request.headers.get("anthropic-version"),
          "anthropic-beta": request.headers.get("anthropic-beta"),
          body: JSON.parse(await request.text()),
        });
        return new Response(ANSWER, { headers: { "content-type": "text/event-stream" } });
      },
    },
  ).result();
  if (sent.length !== 1 || answer.stopReason !== "stop") {
    fail(`${id}: ${sent.length} requests, ${answer.stopReason}: ${answer.errorMessage}`);
  }
  return sent[0];
}

const output = process.argv[2];
if (!output) {
  fail("usage: node piruntime/relay/record.mjs <output directory>");
}
for (const [name, id, messages, options] of SCENARIOS) {
  const request = await record(id, messages, options);
  writeFileSync(join(output, `pi-${name}.json`), `${JSON.stringify(request, null, 2)}\n`);
}

const lines = [];
for (const { id } of getBuiltinModels("anthropic").toSorted((a, b) => (a.id < b.id ? -1 : 1))) {
  lines.push(`${JSON.stringify(id)}: ${JSON.stringify(await record(id, conversation, { reasoning: "high" }))}`);
}
writeFileSync(join(output, "pi-models.json"), `{\n${lines.join(",\n")}\n}\n`);
