/* eslint-disable */
/**
 * This file was automatically generated from /contracts JSON Schemas by
 * json-schema-to-typescript (contracts/scripts/generate-ts.mjs).
 * DO NOT EDIT IT BY HAND — edit the source .schema.json file and re-run
 * `npm run generate` instead.
 */

/**
 * Control-plane -> sandbox-agent WS commands (technical plan §6.1). Every command carries the common envelope (type, messageId, sessionId, gen) so per-message gen-fencing (§3.2 'stale-gen inputs are rejected') does not rely solely on the connection-level X-Sandbox-Gen header. Field nullability convention used throughout /contracts: a property documented as 'nullable' is a REQUIRED key whose value may be JSON null (always sent, may carry no value); the sole exception is Prompt.conversationId, which is additionally OPTIONAL (both absence and null mean 'start a fresh conversation') per §6.1/§3.3.
 */
export type SandboxCommand = Prompt | Stop | Push | Snapshot | Shutdown | Ack | GitSyncComplete | Checkout;

/**
 * Dispatch a turn. Carries author identity (scmName/scmEmail) for git commit attribution (§6.1) and the plan-mode toggle (§8.1).
 */
export interface Prompt {
  type: 'prompt';
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * OpenCode conversation id to resume. Absent or null both mean 'start a fresh conversation' (§3.3) — this is the one field in /contracts where omission and explicit null are deliberately synonymous.
   */
  conversationId?: string | null;
  /**
   * The prompt text.
   */
  text: string;
  /**
   * Model override for this turn; null means use the session/plan default.
   */
  model: string | null;
  /**
   * Reasoning-effort override for this turn; null means use the default.
   */
  effort: string | null;
  /**
   * Git author name for commit attribution.
   */
  scmName: string;
  /**
   * Git author email for commit attribution.
   */
  scmEmail: string;
  /**
   * §8.1: dispatch into plan mode instead of direct execution.
   */
  planMode?: boolean;
  /**
   * Technical plan §3.3, prompt receipts: true asks the agent to answer this prompt, and every later copy of it, with a prompt_received event whose messageId is 'prompt_received:{this messageId}', and never to run a copy twice. Sent only to a gen whose ready advertised capabilities.promptReceipt. Absent or false: no receipt is asked.
   */
  receiptRequested?: boolean;
  /**
   * Technical plan §45.3, contracts 1.44.0: the models added in Settings that this turn's pi may select beside its generated catalogue, each declared to pi as an entry of the models file the agent writes, root-owned and read-only, into the agent directory of every pi process it starts for the turn, its sub-agents' included. The set is the turn's whole set, never a change to an earlier one: a turn carrying another set, or none, restarts pi on the same session before it runs, as a key rotation does, and a step on one of these models is priced at its entry's prices. Sent only to a gen whose ready advertised capabilities.modelsFile, and only on a session whose runtime is pi. Absent: no model is declared, pi selects only what its generated catalogue lists, and the agent writes no models file. Never empty when present. A turn whose set the agent cannot declare ends failed before pi is asked anything.
   *
   * @minItems 1
   */
  models?: [ModelsFileEntry, ...ModelsFileEntry[]];
  /**
   * Technical plan §52.4, contracts 1.72.0: true when this turn stores its steps' exact provider requests, decided when the control plane sends it: every repository of its session has the request store on (repo_settings.request_store_enabled) and the deployment has a trace key; a session with no repository never stores. The agent then sends, for each step of the turn, the segments of its request the turn has not sent yet as request_segment events, then the step's layout as its step_manifest's requestParts. Sent only as true, and only on a turn that stores: absent on every other turn, which sends neither, its prompt byte for byte what it was before. Absent too when the frame carrying it would be longer than the agent reads: the prompt is then sent without it. An agent that predates it ignores the key and sends neither, and the turn's steps then read not stored.
   */
  requestStore?: boolean;
}
/**
 * Technical plan §45.3, contracts 1.44.0: one model added in Settings, as the agent declares it to pi. The closed set of facts its models-file entry is built from: the agent derives the entry's chat API from its own generated catalogue's provider, hides every level not in efforts, and writes nothing else, so no key, header, base URL or command can reach pi through it. An entry whose id the agent's generated catalogue lists for the provider is left out, never declared, since a models-file entry with a built-in id would replace that model: the catalogue's model serves a turn naming it, at the catalogue's prices. The agent refuses (the turn ends failed before pi is asked anything) input and output not above 0, contextWindow above 10000000, and a set whose models file would exceed 4 MiB.
 */
export interface ModelsFileEntry {
  /**
   * The built-in provider pi adds the model to, keeping that provider's own endpoint and authentication. An OPEN enum (manifest.json's openEnums): a later version may add a provider, which an agent that predates it refuses with the whole command.
   */
  provider:
    | 'anthropic'
    | 'baseten'
    | 'cerebras'
    | 'deepseek'
    | 'fireworks'
    | 'google'
    | 'groq'
    | 'huggingface'
    | 'minimax'
    | 'minimax-cn'
    | 'mistral'
    | 'moonshotai'
    | 'openai'
    | 'openrouter'
    | 'together'
    | 'vercel-ai-gateway'
    | 'xai'
    | 'xiaomi';
  /**
   * The model's id at the provider, the one a turn names after 'provider/', slashes included where the provider names a maker's model ('<maker>/<model>'): the agent refuses one with a segment that is empty or does not start with a letter or a digit. One the agent's generated catalogue lists for the provider leaves the entry out, the catalogue's model serving instead. An OPEN pattern (manifest.json's openPatterns): a later version may accept more, never less, and an agent that predates it refuses such a value with the whole command.
   */
  id: string;
  /**
   * The model's display name. Empty: the agent declares its id as its name.
   */
  name: string;
  /**
   * The thinking levels pi offers the model at, in pi's order (off, minimal, low, medium, high, xhigh, max), each once. Every other level is hidden from pi; xhigh and max, when listed, are declared under their own name. ['off'] alone declares a model without reasoning.
   *
   * @minItems 1
   */
  efforts: [
    'off' | 'minimal' | 'low' | 'medium' | 'high' | 'xhigh' | 'max',
    ...('off' | 'minimal' | 'low' | 'medium' | 'high' | 'xhigh' | 'max')[]
  ];
  /**
   * The level a turn on this model runs at when it names no effort: one of efforts.
   */
  defaultLevel: 'off' | 'minimal' | 'low' | 'medium' | 'high' | 'xhigh' | 'max';
  /**
   * The model's context window in tokens, from 1024 to 10000000.
   */
  contextWindow: number;
  /**
   * The model's base prices, in USD per million tokens, from which pi computes the cost of every step on it. No tiers.
   */
  cost: {
    /**
     * Above 0.
     */
    input: number;
    /**
     * Above 0.
     */
    output: number;
    cacheRead: number;
    cacheWrite: number;
  };
}
/**
 * Cancel the in-flight turn. No fields beyond the common envelope.
 */
export interface Stop {
  type: 'stop';
  messageId: string;
  sessionId: string;
  gen: number;
}
/**
 * Push one or more repos. §6.1: CP awaits push_complete within 360s (that timeout lives in a later PR's platform/timeouts.go, not here).
 */
export interface Push {
  type: 'push';
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * True when the agent pushes each repo to the control plane's push endpoint for that repo, /sessions/{sessionId}/git/{name}, authenticating with its sandbox credential, rather than to the repo's own remote (technical plan §30.4). The endpoint accepts an update of exactly that repo's branch, during the delivery the control plane started. Set only for a gen whose ready advertised capabilities.controlPlanePush; a repo naming a remote other than null is then refused. Absent or false: the agent pushes to the repo's own remote.
   */
  viaControlPlane?: boolean;
  /**
   * Per-repo push spec (§6.1). Repos are always a list (§3.4) — no scalar single-repo mirror.
   *
   * @minItems 1
   */
  repos: [
    {
      name: string;
      branch: string;
      /**
       * Remote name override; null means use the repo's configured default remote.
       */
      remote: string | null;
    },
    ...{
      name: string;
      branch: string;
      /**
       * Remote name override; null means use the repo's configured default remote.
       */
      remote: string | null;
    }[]
  ];
}
/**
 * Request a filesystem snapshot. No fields beyond the common envelope.
 */
export interface Snapshot {
  type: 'snapshot';
  messageId: string;
  sessionId: string;
  gen: number;
}
/**
 * Request an orderly sandbox shutdown. No fields beyond the common envelope.
 */
export interface Shutdown {
  type: 'shutdown';
  messageId: string;
  sessionId: string;
  gen: number;
}
/**
 * Acknowledge one of the 6 critical event types by its deterministic ackId (§6.1 ack protocol), or a request_segment whose chunks' fate is settled (§52.4).
 */
export interface Ack {
  type: 'ack';
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * The ackId being acknowledged, formatted '{type}:{messageId}' (§6.1).
   */
  ackId: string;
}
/**
 * Acknowledge completion of the CP-side half of a git_sync step (stash/checkout/pop, §3.4). No fields beyond the common envelope.
 */
export interface GitSyncComplete {
  type: 'git_sync_complete';
  messageId: string;
  sessionId: string;
  gen: number;
}
/**
 * Technical plan §21.1, §30.4: check out, in each repo named, the commit a review turn records, read from its pull request's ref in the base repository. The agent fetches ref, checks out sha detached and forced, removes untracked files (ignored files are kept), and answers with one checkout_result whose messageId is 'checkout_result:{this messageId}'. Sent only to a gen whose ready advertised capabilities.reviewCheckout; an agent that predates it skips it as an unknown command.
 */
export interface Checkout {
  type: 'checkout';
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * Per-repo checkout spec. Repos are always a list (§3.4); each name is a SessionConfig.repos[].name.
   *
   * @minItems 1
   */
  repos: [
    {
      name: string;
      /**
       * The pull request's head ref in the base repository.
       */
      ref: string;
      /**
       * The commit the turn records: a full SHA-1 name, 40 lowercase hex characters. SHA-256 repositories are not supported.
       */
      sha: string;
    },
    ...{
      name: string;
      /**
       * The pull request's head ref in the base repository.
       */
      ref: string;
      /**
       * The commit the turn records: a full SHA-1 name, 40 lowercase hex characters. SHA-256 repositories are not supported.
       */
      sha: string;
    }[]
  ];
}
