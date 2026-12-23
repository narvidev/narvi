/* eslint-disable */
/**
 * This file was automatically generated from /contracts JSON Schemas by
 * json-schema-to-typescript (contracts/scripts/generate-ts.mjs).
 * DO NOT EDIT IT BY HAND — edit the source .schema.json file and re-run
 * `npm run generate` instead.
 */

/**
 * sandbox-agent -> control-plane WS events (technical plan §6.1). Every event carries the common envelope (type, messageId, sessionId, gen). The 6 CRITICAL types (execution_complete, error, snapshot_ready, push_complete, push_error, sub_task_finish) additionally require ackId, deterministically formatted '{type}:{messageId}' (enforced here via both a description and a per-type 'pattern' anchored on the literal type prefix) so the ack protocol (§6.1: sender buffers 1000 events, evicts oldest non-critical, re-sends on reconnect until acked; receiver dedupes by upsert-on-messageId) can redeliver them exactly once. sub_task_finish (§7.1) joins the critical set because it closes an 'active' state the UI tracks (a live sub-lane count) exactly like execution_complete does at the turn level — a dropped, never-redelivered sub_task_finish would leave a sub-lane stuck active forever. prompt_received (technical plan §3.3, prompt receipts) is deliberately not among them: a lost receipt is answered again by the next copy of its prompt, which the control plane re-sends after the gen's next reconnect. Field nullability convention: a property documented as 'nullable' is a REQUIRED key whose value may be JSON null, EXCEPT step_finish's cost.tokens.cached and cost.usd — §6.1 only specifies that 'tokens is an object, not a number'; the {input, output, cached?, usd?} breakdown and which of those sub-fields are optional is this contract's own invention, not literally specified by the technical plan.
 */
export type SandboxEvent =
  | Ready
  | Heartbeat
  | BootProgress
  | Token
  | ToolCall
  | ToolResult
  | StepStart
  | StepFinish
  | GitSync
  | BootTiming
  | Artifact
  | ExecutionComplete
  | PushComplete
  | PushError
  | SessionTitle
  | Warning
  | SandboxErrorEvent
  | SnapshotReady
  | SubTaskStart
  | SubTaskFinish
  | PromptReceived
  | CheckoutResult
  | StepManifest
  | RequestSegment;

/**
 * First event on a fresh WS connection, once the agent is ready to receive commands.
 */
export interface Ready {
  type: 'ready';
  messageId: string;
  sessionId: string;
  gen: number;
  timestamp: string;
  /**
   * §5.3's boot fingerprint (sandboxboot.BootFingerprint.AgentVersion), shown by §12.2 item 1's rail: this gen's sandbox-agent binary version, compiled into the binary by the image build (the commit it builds, deploy/sandbox-image/Dockerfile) and never read from the sandbox's environment. 'dev' for a binary built without that stamp, never omitted. The control plane decides nothing from it; a capability is advertised in capabilities, never inferred from a version (technical plan §3.3).
   */
  agentVersion: string;
  /**
   * §5.3's boot fingerprint (sandboxboot.BootFingerprint.ImageDigest), shown by §12.2 item 1's rail: the digest of the image this gen booted, as SESSION_CONFIG's imageDigest states it, the digest named by the image reference the control plane handed the provider. 'unknown' when SESSION_CONFIG states none: a restore, a reference that names no digest, or an older control plane. Never omitted, never read from the sandbox's environment.
   */
  imageDigest: string;
  /**
   * What this gen's sandbox-agent supports beyond the base protocol, sent on every ready. Absent on an agent that predates it, which the control plane reads as no capability. Never inferred from agentVersion (technical plan §3.3, prompt receipts).
   */
  capabilities?: {
    /**
     * True when the agent answers every prompt that sets receiptRequested with a prompt_received event, a duplicate included, and runs a prompt messageId at most once for its gen, across a restart of the agent process too.
     */
    promptReceipt?: boolean;
    /**
     * The largest message, in bytes, this agent reads. The control plane records it against the gen, the latest ready deciding, and never writes that gen a prompt frame longer than it, nor longer than its own MaxPromptFrameBytes. Absent: the gen is held to MaxPromptFrameBytes when this ready advertises promptReceipt, and otherwise to the WebSocket library's default read limit, 32768 bytes (technical plan §3.3, §6.1).
     */
    maxFrameBytes?: number;
    /**
     * True when the agent runs the checkout command, answering each with a checkout_result (technical plan §21.1, §30.4). Absent: the agent does not know the command, and skips it as an unknown one.
     */
    reviewCheckout?: boolean;
    /**
     * True when the agent honours SESSION_CONFIG's skipRepoHooks in every boot mode, booting without the repository's hooks when it is true (technical plan §6.4, §27.1, §30.4). Absent: the agent predates the key and runs the hooks whatever it says, so the control plane sends this gen no turn of a session whose SESSION_CONFIG sets it.
     */
    skipRepoHooks?: boolean;
    /**
     * True when the agent pushes a repo through the control plane's push endpoint when a push command sets viaControlPlane, authenticating with its sandbox credential, and asks scm-credentials only for a read-only credential scoped to one repository (technical plan §30.4). The control plane records it against the gen and keeps it for the gen once recorded, whatever a later ready of the gen says. Absent: the agent predates it, and pushes to the repository's own remote.
     */
    controlPlanePush?: boolean;
    /**
     * True when the agent declares a prompt's models (Prompt.models) to pi through the models file of each pi process it starts for the turn, prices their steps from it, and sets execution_complete's refusal when pi refuses the turn's model or does not apply its effort (technical plan §45.3, contracts 1.44.0). Advertised only by an agent whose runtime is pi. Absent: the agent predates it or runs another runtime, and a prompt's models would be ignored, so the control plane sends this gen none.
     */
    modelsFile?: boolean;
    /**
     * True when the agent, advertising modelsFile, also reads a prompt's models entry whose provider is one opened after anthropic, google and openai, or whose id holds a slash or a capital. Absent: the agent predates them and would drop the whole prompt, so the control plane sends this gen no such entry, and refuses the turn naming why (technical plan §45.3).
     */
    modelsFileOpened?: boolean;
  };
  /**
   * Whole seconds, counted when this event was written, that the sandbox's provider will still let this sandbox run, as the provider stated it to the sandbox. Never negative. Absent when the provider stated nothing. The control plane keeps the earlier of now plus this and its own estimate (technical plan §35.2).
   */
  lifetimeRemainingSeconds?: number;
  /**
   * The name of the agent runtime this gen's sandbox-agent built its adapter for, as that adapter names it: "opencode" or "pi" (technical plan §45.3), sent on every ready of an agent that knows the key. A fact of the agent, never echoed from SESSION_CONFIG.agentRuntime: an agent that predates the key omits it and runs OpenCode whatever the document says. The control plane reads it on its own, leniently, and treats a value outside the pattern as not reported.
   */
  runtimeName?: string;
}
/**
 * §6.1: every 30s; carries conversation id + last_boot_phase so liveness (last_seen_at, §3.2) and turn-resume state stay current even with no other traffic.
 */
export interface Heartbeat {
  type: 'heartbeat';
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * Null before the first turn has started a conversation.
   */
  conversationId: string | null;
  /**
   * Null once boot has completed (no more boot phases to report).
   */
  lastBootPhase: string | null;
  timestamp: string;
  /**
   * Whole seconds, counted when this event was written, that the sandbox's provider will still let this sandbox run, as the provider stated it to the sandbox. Never negative. Absent when the provider stated nothing. The control plane keeps the earlier of now plus this and its own estimate (technical plan §35.2).
   */
  lifetimeRemainingSeconds?: number;
}
/**
 * Named boot phase report; re-arms the connecting deadline during long boots (§3.2).
 */
export interface BootProgress {
  type: 'boot_progress';
  messageId: string;
  sessionId: string;
  gen: number;
  phase: string;
  timestamp: string;
}
/**
 * §6.1: text is CUMULATIVE, not a delta. Consumers MUST treat this as a full replacement of the streamed text keyed by messageId (upsert-by-messageId), never append the text onto a running buffer.
 */
export interface Token {
  type: 'token';
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * The full cumulative text so far for this messageId — replace, do not append.
   */
  text: string;
  /**
   * §6.1/§7.1 sub-task fan-out: OPTIONAL — absent or null means this event belongs to the turn's main lane; a non-null value is the subTaskId (same id sub_task_start/sub_task_finish carry) of the sub-task lane this event belongs to.
   */
  subTaskId?: string | null;
  /**
   * Set only on a frame the sandbox-agent cut to fit what the control plane's connection reads (technical plan §6.1); absent on a whole frame. text was shortened at a UTF-8 boundary and ends with a line of its own, '[text cut at <kept> of <total> bytes on its way from the sandbox]'. kept is the bytes of the original string kept and total its whole length, both counted in UTF-8 bytes of the unescaped string, kept below total. Readers learn a cut only from this property, never from the text: a marker-shaped line in a frame without it is the agent's own text, and a frame with it yields to the stored whole text it was taken from (exactly total bytes, starting with the bytes kept) and to a cut of that text keeping more.
   */
  cut?: {
    kept: number;
    total: number;
  };
}
export interface ToolCall {
  type: 'tool_call';
  messageId: string;
  sessionId: string;
  gen: number;
  callId: string;
  toolName: string;
  /**
   * Freeform, tool-specific input.
   */
  input: {
    [k: string]: unknown;
  };
  /**
   * §6.1/§7.1 sub-task fan-out: OPTIONAL — absent or null means this event belongs to the turn's main lane; a non-null value is the subTaskId (same id sub_task_start/sub_task_finish carry) of the sub-task lane this event belongs to.
   */
  subTaskId?: string | null;
  /**
   * Set only on a frame the sandbox-agent cut to fit what the control plane's connection reads (technical plan §6.1); absent on a whole frame. The longest string anywhere in input was shortened at a UTF-8 boundary and ends with a line of its own, '[text cut at <kept> of <total> bytes on its way from the sandbox]'. kept is the bytes of the original string kept and total its whole length, both counted in UTF-8 bytes of the unescaped string, kept below total. Readers learn a cut only from this property, never from the text: a marker-shaped line in a frame without it is the agent's own text, and a frame with it yields to the stored whole text it was taken from (exactly total bytes, starting with the bytes kept) and to a cut of that text keeping more.
   */
  cut?: {
    kept: number;
    total: number;
  };
}
export interface ToolResult {
  type: 'tool_result';
  messageId: string;
  sessionId: string;
  gen: number;
  callId: string;
  /**
   * Freeform, tool-specific output.
   */
  output: {
    [k: string]: unknown;
  };
  isError: boolean;
  /**
   * §6.1/§7.1 sub-task fan-out: OPTIONAL — absent or null means this event belongs to the turn's main lane; a non-null value is the subTaskId (same id sub_task_start/sub_task_finish carry) of the sub-task lane this event belongs to.
   */
  subTaskId?: string | null;
  /**
   * Set only on a frame the sandbox-agent cut to fit what the control plane's connection reads (technical plan §6.1); absent on a whole frame. The longest string anywhere in output was shortened at a UTF-8 boundary and ends with a line of its own, '[text cut at <kept> of <total> bytes on its way from the sandbox]'. kept is the bytes of the original string kept and total its whole length, both counted in UTF-8 bytes of the unescaped string, kept below total. Readers learn a cut only from this property, never from the text: a marker-shaped line in a frame without it is the agent's own text, and a frame with it yields to the stored whole text it was taken from (exactly total bytes, starting with the bytes kept) and to a cut of that text keeping more.
   */
  cut?: {
    kept: number;
    total: number;
  };
}
export interface StepStart {
  type: 'step_start';
  messageId: string;
  sessionId: string;
  gen: number;
  stepId: string;
  /**
   * §6.1/§7.1 sub-task fan-out: OPTIONAL — absent or null means this event belongs to the turn's main lane; a non-null value is the subTaskId (same id sub_task_start/sub_task_finish carry) of the sub-task lane this event belongs to.
   */
  subTaskId?: string | null;
}
/**
 * THE CRITICAL SCHEMA (§6.1 / §9.1 dedicated test): cost.tokens is an OBJECT, never a bare number. A number-vs-object mismatch here silently zeroes cost tracking downstream, so this shape is pinned by a dedicated round-trip + rejection test in contracts/contractstest.
 */
export interface StepFinish {
  type: 'step_finish';
  messageId: string;
  sessionId: string;
  gen: number;
  stepId: string;
  /**
   * §6.1/§7.1 sub-task fan-out: OPTIONAL — absent or null means this event belongs to the turn's main lane; a non-null value is the subTaskId (same id sub_task_start/sub_task_finish carry) of the sub-task lane this event belongs to.
   */
  subTaskId?: string | null;
  cost: {
    /**
     * NOTE: tokens is an object, not a number (§6.1 explicit warning).
     */
    tokens: {
      input: number;
      output: number;
      cached?: number | null;
    };
    usd?: number | null;
  };
}
/**
 * §3.4 stash -> checkout -> pop sequence, reported as it happens. NOTE on "repo" in required: this tightens an already-merged def (repo did not exist at all in the earlier scaffolding-only shape) rather than staying purely additive. That is deliberate and safe here, not an oversight: git_sync had zero real producers or consumers before the same Step that added "repo" also wired the one producer that sets it (cmd/sandbox-agent) and the field is read nowhere else, so no already-running wire party could have been depending on its absence. Tightening a field that is actually in use elsewhere would need a BREAKING marker instead.
 */
export interface GitSync {
  type: 'git_sync';
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * §3.4: repos are always a list -- names which repo (SessionConfig.repos[].name) this phase is about, so a multi-repo session reconciling several repos concurrently/sequentially can be disambiguated.
   */
  repo: string;
  status: 'stash' | 'checkout' | 'pop';
  branch: string;
}
/**
 * §33.3: best-effort relay of ONE sandbox_agent_*_duration_seconds data point sandbox-agent has ALREADY measured (its own time.Since bracket) -- the control plane records it into the matching histogram (internal/app/sessionactor/opsmetrics.go) instead of sandbox-agent recording it locally and risking losing it to the ephemeral sandbox's own bounded-shutdown-flush/SIGKILL exposure (§33.1). NOT critical (no ackId): telemetry never earns a place among §6.1's critical acked types, and its loss must never fail a boot or a turn (§33.3 point 1). 'metric' selects which of the four sandbox-emitted histograms (§33.1) this data point belongs to; 'seconds' is the exact already-measured value, never re-derived control-plane-side (§33.2 records why control-plane derivation was tried and rejected for all four). Every property below 'seconds' is that instrument's own low-cardinality tag set -- only the subset naming this event's own 'metric' applies, per each property's own description -- EXCEPT 'repo', which rides this event for per-session debugging (the events log) only and is deliberately NEVER treated as a metric attribute: an unbounded-cardinality value (§33.3 point 3), the identical repo-is-log-only split GitSync's own 'repo' property note above already documents for a sibling event.
 */
export interface BootTiming {
  type: 'boot_timing';
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * Which of §33.1's four sandbox-emitted histograms (sandbox_agent_boot_duration_seconds, sandbox_agent_hook_rerun_duration_seconds, sandbox_agent_git_fetch_duration_seconds, sandbox_agent_git_checkout_duration_seconds) this data point belongs to.
   */
  metric: 'boot_duration' | 'hook_rerun_duration' | 'git_fetch_duration' | 'git_checkout_duration';
  /**
   * The already-measured wall-clock duration, in seconds -- the SAME time.Since bracket the deleted sandbox-side histogram used to record locally. Never recomputed control-plane-side.
   */
  seconds: number;
  /**
   * hook_rerun_duration/git_fetch_duration/git_checkout_duration only: which repo (SessionConfig.repos[].name) this data point is about. Null/absent for boot_duration, a whole-boot measurement with no single repo. See this definition's own top-level description for why this rides the event log only and is never a metric attribute.
   */
  repo?: string | null;
  /**
   * hook_rerun_duration only: the hook script name (sandboxboot.Hook -- setup.sh/start.sh). Null/absent for every other metric.
   */
  hook?: string | null;
  /**
   * boot_duration and hook_rerun_duration only: the sandboxboot.BootMode this data point ran under. Null/absent for git_fetch_duration/git_checkout_duration.
   */
  bootMode?: string | null;
  /**
   * hook_rerun_duration only (§19.4). Null/absent for every other metric.
   */
  workspaceMoved?: boolean | null;
  /**
   * boot_duration/hook_rerun_duration/git_checkout_duration only: whether the measured operation itself failed. Null/absent for git_fetch_duration, which uses 'degraded' instead -- a boot-time fetch failure the §19.3 degrade policy allowed to proceed is a distinct fact from a hard failure.
   */
  failed?: boolean | null;
  /**
   * git_fetch_duration only (§19.3's own degrade policy). Null/absent for every other metric.
   */
  degraded?: boolean | null;
}
/**
 * artifactType MUST match the Postgres artifact_type enum (migrations/000012_artifacts.up.sql) exactly. status/failureReason (§28.6) are additive and OPTIONAL: absent status means "ready" (the same zero-producers-today additive reasoning SnapshotReady.commandMessageId used) -- every pr/preview artifact event emitted before this Step, and every future one that never sets them, stays a valid, unchanged shape. Both fields are CP-SYNTHESIZED ONLY (mirrors GitSync's own "repo" field note above and the general subTaskId-population convention this file's own top-level description states): the sandbox never emits an artifact event for an upload at all -- the control plane already owns the row before any bytes exist, so a sandbox-reported completion would be a second writer over a fact Postgres already owns (§5.1). failureReason MUST match the Postgres artifact_failure_reason enum (migrations/000060_artifacts_upload_lifecycle.up.sql) exactly, and is only ever non-null when status is "failed".
 */
export interface Artifact {
  type: 'artifact';
  messageId: string;
  sessionId: string;
  gen: number;
  artifactType: 'pr' | 'preview' | 'upload';
  /**
   * format is deliberately "uri-reference", not the stricter "uri" (§8.6 relaxation -- backward compatible: every absolute URL a plain "uri" ever accepted still validates, so no pr/preview producer's existing behavior changes). pr/preview artifacts always carry an ABSOLUTE external link (a GitHub PR/preview URL); upload artifacts carry the artifacts row's own STABLE, RELATIVE /api/sessions/{id}/uploads/{uploadId}/content path (§28.5: "the artifact row's url column stores this stable /api/... content path, never a presigned URL") -- a relative reference a browser client resolves against its own current origin, which "uri" alone would have rejected.
   */
  url: string;
  metadata: {
    [k: string]: unknown;
  };
  /**
   * Absent means "ready" -- see this definition's own top-level description for the additive/CP-synthesized-only contract.
   */
  status?: 'ready' | 'failed';
  /**
   * Matches Postgres artifact_failure_reason exactly. Null/absent except when status is "failed".
   */
  failureReason?: 'size_exceeded' | 'quota_exceeded' | 'verification_failed' | 'abandoned' | null;
}
/**
 * CRITICAL (requires ackId). outcome MUST match the turn_status terminal states (migrations/000005_turns.up.sql).
 */
export interface ExecutionComplete {
  type: 'execution_complete';
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * Deterministic ackId = 'execution_complete:{messageId}' (§6.1).
   */
  ackId: string;
  outcome: 'completed' | 'failed' | 'cancelled';
  reason: string | null;
  /**
   * Technical plan §35.4: present only when the turn did not end on its own account but because the sandbox running it is stopping -- the agent's process was told to stop while the turn ran. Set only on the turn's own end (subTaskId absent or null), never on a sub-task's; outcome is then failed or cancelled, never completed, and reason is the runtime's own. A control plane keeps the turn processing and sends it again to the sandbox that replaces this one. Absent: the turn ended on its own account. An OPEN enum (manifest.json's openEnums): a control plane reads any value as an interruption and never refuses a frame over one it does not know.
   */
  interruption?: 'sandbox_stopping';
  /**
   * §6.1/§7.1 sub-task fan-out: OPTIONAL — absent or null means this event belongs to the turn's main lane; a non-null value is the subTaskId (same id sub_task_start/sub_task_finish carry) of the sub-task lane this event belongs to.
   */
  subTaskId?: string | null;
  /**
   * Technical plan §45.3, contracts 1.44.0: present only when the turn ended before its prompt was sent because the runtime would not run it on the model and effort it names: model_refused, the runtime refused the model or holds another one after selecting it (a model it does not know, a models-file entry it did not take); effort_not_applied, the runtime took the model but refused the effort or holds another one after setting it (a level the model does not offer, which pi moves to one it does). Set only on the turn's own end (subTaskId absent or null); outcome is then failed, and reason is the agent's own text. Absent: no such refusal, whatever the outcome. An OPEN enum (manifest.json's openEnums): a control plane never refuses a frame over a value it does not know, and reads one as no refusal it can name. A plain string, never null: absence is its one spelling of no value.
   */
  refusal?: 'model_refused' | 'effort_not_applied';
  /**
   * Technical plan §6.1, contracts 1.42.0: the messageId of the prompt command whose turn this event ends, as prompt_received's promptMessageId names the prompt it answers -- the key a reader joins this end to its turn by (turns.dispatched_message_id). An agent sets it on the turn's own end (subTaskId absent or null) whatever the outcome, an interrupted end included, and never on a sub-task's. Absent from an agent built before this version: a control plane never refuses a frame that lacks it, and a reader treats an end without it as one it cannot join. A plain string, never null: absence is its one spelling of no value.
   */
  promptMessageId?: string;
  /**
   * §7.3 ("a retry decision is not a diagnosis"): the allowlisted, size-capped provider-failure record retained when outcome is "failed" AND the agent runtime (OpenCode) reported a real tagged-union error -- absent for every other outcome, and absent even for a failed outcome when no such error was ever observed (e.g. a turn that produced no output at all). Every property is OPTIONAL: OpenCode is free to omit any of these from its own error payload, and not every tagged-union member defines all of them. NEVER an input to any retry/classification decision -- that stays on OpenCode's own typed discriminator alone; this object exists purely for a human (or an operator's own correlation-id-scoped diagnostic path) to read once retries are exhausted.
   */
  diagnostic?: {
    /**
     * OpenCode's own human-readable error message, size-capped. Never the raw provider response body -- that is where credentials and prompt content live, and is never retained at all.
     */
    message?: string;
    /**
     * OpenCode's own tagged-union error-kind name, e.g. "APIError" -- purely descriptive, never itself a classification input.
     */
    unionMember?: string;
    /**
     * The HTTP status OpenCode itself already decoded from the upstream provider, when present. Corroborating detail only.
     */
    statusCode?: number;
    /**
     * An identifier that locates this request with whoever operates the failing endpoint, extracted from a small, named, priority-ordered allowlist of response-header keys (x-request-id, request-id, cf-ray -- never the full headers map, which is where credentials can also live). Not guaranteed to be the upstream provider's own application-level request id: a real provider APIError has been observed carrying none of its own (its response body's own request_id null), with only cf-ray -- Cloudflare's edge-level per-request identifier -- present; when a provider's own request id IS present under one of the other two header names, that one wins.
     */
    providerRequestId?: string;
    /**
     * "providerID/modelID" this turn actually dispatched with. Sourced from the agent runtime's own dispatch record, never from OpenCode's error payload.
     */
    model?: string;
    /**
     * The pinned OpenCode binary version this sandbox actually ran -- the same value the boot fingerprint records.
     */
    runtimeVersion?: string;
    /**
     * The sandbox this turn ran on.
     */
    sandboxId?: string;
  };
}
/**
 * CRITICAL (requires ackId).
 */
export interface PushComplete {
  type: 'push_complete';
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * Deterministic ackId = 'push_complete:{messageId}' (§6.1).
   */
  ackId: string;
  repos: {
    name: string;
    branch: string;
    sha: string;
  }[];
}
/**
 * CRITICAL (requires ackId).
 */
export interface PushError {
  type: 'push_error';
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * Deterministic ackId = 'push_error:{messageId}' (§6.1).
   */
  ackId: string;
  error: string;
}
export interface SessionTitle {
  type: 'session_title';
  messageId: string;
  sessionId: string;
  gen: number;
  title: string;
}
export interface Warning {
  type: 'warning';
  messageId: string;
  sessionId: string;
  gen: number;
  message: string;
  /**
   * What the warning is about, for a reader that groups warnings. 'continuity': the agent's working context was lost or rewound (technical plan §35.5). Absent on every other warning. A reader treats a value it does not know as absent.
   */
  scope?: string;
}
/**
 * CRITICAL (requires ackId). Named SandboxErrorEvent rather than Error in this schema — a $def literally named Error generates a TS interface that shadows the built-in Error class for any consumer that imports it unaliased.
 */
export interface SandboxErrorEvent {
  type: 'error';
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * Deterministic ackId = 'error:{messageId}' (§6.1).
   */
  ackId: string;
  message: string;
  fatal: boolean;
}
/**
 * CRITICAL (requires ackId).
 */
export interface SnapshotReady {
  type: 'snapshot_ready';
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * Deterministic ackId = 'snapshot_ready:{messageId}' (§6.1).
   */
  ackId: string;
  snapshotId: string;
  /**
   * Echoes the messageId of the Snapshot command this event is completing (sandbox-agent sets this to the exact MessageId of the Snapshot command it received). Optional and additive: this event has zero real production consumers before its own first implementation, so adding this field now is not a breaking wire-contract change. Exists so the control plane can correlate a snapshot_ready back to the specific attempt it answers -- gen alone cannot, since neither the snapshot-start nor snapshot-complete transition is gen-fenced (a snapshot cycle happens within the same gen). Absent/omitted on any producer that predates this field.
   */
  commandMessageId?: string;
  /**
   * What the sandbox being snapshotted holds, as its own sandbox-agent reports it (technical plan §35.5b): the protocol its binary was compiled with, and the name and version of the agent runtime it spawned. Never a value the control plane supplied. Absent on an agent that predates it, which the control plane records as provenance unknown.
   */
  provenance?: {
    /**
     * The contracts VERSION the sandbox-agent binary was compiled with.
     */
    agentProtocol?: string;
    /**
     * The agent runtime's version, as the sandbox-agent discovered it when it spawned the runtime. Absent or null when it discovered none.
     */
    runtimeVersion?: string | null;
    /**
     * The name of the agent runtime the sandbox-agent spawned, as its adapter for that runtime names it: "opencode" on every agent until sessions move to pi (technical plan §45.3). Absent on an agent that predates it, and absent or null when it reports none. The control plane records a value that does not match the pattern as not reported, never as the snapshot's runtime.
     */
    runtimeName?: string | null;
  };
}
/**
 * §7.1: brackets a spawned sub-task's lifetime. NOT critical (no ackId) — only sub_task_finish closes an 'active' state the ack protocol must guarantee delivery of.
 */
export interface SubTaskStart {
  type: 'sub_task_start';
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * Stable correlator for this sub-task's lifetime (§7.1), derived from whatever correlator the engine itself exposes: OpenCode's own nested-task id; on pi (technical plan §45.3), the sub-agent's own session id.
   */
  subTaskId: string;
  /**
   * Human-readable sub-task label (e.g. OpenCode's own subtask part 'description' field).
   */
  label: string;
  /**
   * The messageId of the enclosing main-lane message whose invocation spawned this sub-task.
   */
  parentMessageId: string;
  /**
   * The callId of the main-lane tool_call whose invocation spawned this sub-task (technical plan §6.1, §7.1). parentMessageId names a message, which may hold several tool calls, and the sub_task_start may reach the control plane before or after its tool_call, so a reader pairs the two by this property, whichever arrives first. Optional and additive: absent on any producer that predates it, and on the legacy subtask-part translation path, which has no tool call to name; a reader without it falls back to a task tool call of parentMessageId's message.
   */
  parentCallId?: string;
  /**
   * §26.4 (§26.4/§7.1): the task tool's own 'subagent_type' dispatch parameter -- the literal named sub-agent (e.g. 'counter-reviewer', 'architecture-scribe', 'fact-check') the engine was actually told to invoke, VERIFIED LIVE as one of the task tool's own real input fields ({"description","prompt","subagent_type"}). Unlike label above (freeform, explicitly documented there as 'not a correctness-bearing value'), this is the engine's own reliable dispatch parameter, which is why post-hoc sub-task corroboration (reviewverdict.CounterReviewCorroborated) keys off this field, never off label. Optional and additive: this event has real, already-shipped production consumers that predate this field, so adding it now is not a breaking wire-contract change. Absent/omitted on any producer that predates this field, and always absent on the legacy/unverified-live subtaskPart fallback translation path (translateSubTaskStart), which has no task-tool input to extract this from at all. On pi (technical plan §45.3), it is narvi_task's own 'type', one of a closed list: 'general' (the turn's own tools without narvi_task) or 'explore' (read, grep, find and ls), either intersected with the turn's mode; never a review sub-agent's name, so a pi sub-task corroborates no counter-review or fact-check.
   */
  subAgentType?: string;
}
/**
 * CRITICAL (requires ackId). §7.1: closes an 'active' state the UI tracks (a live sub-lane count), the same criticality reasoning as execution_complete at the turn level.
 */
export interface SubTaskFinish {
  type: 'sub_task_finish';
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * Deterministic ackId = 'sub_task_finish:{messageId}' (§6.1).
   */
  ackId: string;
  /**
   * Same subTaskId this sub-task's own sub_task_start carried.
   */
  subTaskId: string;
  /**
   * Reuses the turn's own outcome taxonomy (§3.3, §7.1).
   */
  outcome: 'completed' | 'failed' | 'cancelled';
}
/**
 * Technical plan §3.3, prompt receipts: the agent holds the prompt promptMessageId names. Sent for every prompt that set receiptRequested, a duplicate included. NOT critical (no ackId): a lost receipt is answered again when the control plane re-sends the prompt after the gen's next reconnect. messageId is deterministic, so every copy of one prompt's receipt is stored once, whichever control-plane binary stores it, and is found by that key.
 */
export interface PromptReceived {
  type: 'prompt_received';
  /**
   * 'prompt_received:{promptMessageId}'.
   */
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * The messageId of the prompt command this answers.
   */
  promptMessageId: string;
  /**
   * True when this gen's agent had already received promptMessageId and did not run it again.
   */
  duplicate: boolean;
}
/**
 * Technical plan §21.1, §30.4: what the agent holds after a checkout command, one entry per repo it named. NOT critical (no ackId): a lost result is asked for again by the next checkout. messageId is deterministic, so every copy of one command's result is stored once, whichever control-plane binary stores it, and is found by that key.
 */
export interface CheckoutResult {
  type: 'checkout_result';
  /**
   * 'checkout_result:{commandMessageId}'.
   */
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * The messageId of the checkout command this answers.
   */
  commandMessageId: string;
  /**
   * @minItems 1
   */
  repos: [
    {
      name: string;
      /**
       * checked_out: the worktree holds headSha. sha_absent: the ref was fetched, and the commit asked for is not in the repository; the worktree is untouched. fetch_failed: the ref could not be fetched. busy: a turn or the boot was running, so nothing was done. failed: anything else, named in error. An open enum: a reader treats a value it does not know as failed.
       */
      outcome: 'checked_out' | 'sha_absent' | 'fetch_failed' | 'busy' | 'failed';
      /**
       * HEAD after a checked_out outcome; null otherwise.
       */
      headSha: string | null;
      /**
       * The tip of ref as fetched, whatever the outcome; null when it was never read.
       */
      refSha: string | null;
      /**
       * Why the outcome is not checked_out, at most 4096 bytes; null on checked_out.
       */
      error: string | null;
    },
    ...{
      name: string;
      /**
       * checked_out: the worktree holds headSha. sha_absent: the ref was fetched, and the commit asked for is not in the repository; the worktree is untouched. fetch_failed: the ref could not be fetched. busy: a turn or the boot was running, so nothing was done. failed: anything else, named in error. An open enum: a reader treats a value it does not know as failed.
       */
      outcome: 'checked_out' | 'sha_absent' | 'fetch_failed' | 'busy' | 'failed';
      /**
       * HEAD after a checked_out outcome; null otherwise.
       */
      headSha: string | null;
      /**
       * The tip of ref as fetched, whatever the outcome; null when it was never read.
       */
      refSha: string | null;
      /**
       * Why the outcome is not checked_out, at most 4096 bytes; null on checked_out.
       */
      error: string | null;
    }[]
  ];
}
/**
 * Technical plan §52.2, §52.3: one model step's manifest -- what was in its request, unit by unit, and the decision it took, with no text. Sent by the pi adapter after the step's step_finish, keyed by the same stepId. The control plane consumes it into turn_step_manifests on §25.15's key and attribution (the turn processing when it lands, idempotent on (sessionId, stepId)) and never stores it in the session's events nor relays it to a page; a control plane that predates it stores it as a raw event, which nothing reads. Every digest it carries is a hex sha256 of text the sandbox read, never the text: the control plane keys each with an HMAC under the deployment's trace key before storing it, or drops it when no key is configured. Not critical: it carries no ackId.
 */
export interface StepManifest {
  type: 'step_manifest';
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * The step's id, as the step's step_start and step_finish carry it.
   */
  stepId: string;
  /**
   * §6.1/§7.1 sub-task fan-out: OPTIONAL -- absent or null means this step belongs to the turn's main lane; a non-null value is the sub-task lane's id. Units are numbered per lane.
   */
  subTaskId?: string | null;
  /**
   * The step's position in its lane of the turn, from 1. Presence is folded in this order; a gap makes the listings after it incomplete until a rebased one.
   */
  index: number;
  /**
   * recorded: the step's request was seen; missing: the runtime opened the step with no request recorded for it, so entered and left are empty and the listing is never guessed. A pattern, not an enum: a later value is read, never refused.
   */
  capture: string;
  /**
   * Whether the request was cut into labelled spans; false for a provider API the extension does not label, whose request is one background unit.
   */
  segmented: boolean;
  /**
   * True when entered is the step's full listing (the lane's first step, after a compaction or a fresh process): left is then empty. False when entered and left are a delta against the lane's previous step.
   */
  rebased: boolean;
  /**
   * The units that entered at this step, or the full listing when rebased.
   */
  entered: TraceUnit[];
  /**
   * The ordinals of the units that left at this step.
   */
  left: number[];
  /**
   * The step's decision: one action per tool call, normalised, as a multiset; one respond action when the step called no tool.
   */
  decision: TraceAction[];
  /**
   * The model that answered, as the response named it.
   */
  responseModel?: string | null;
  /**
   * The effort the provider applied, as the response named it.
   */
  effort?: string | null;
  /**
   * Why the response stopped.
   */
  stopReason?: string | null;
  /**
   * The provider reported transforming the request's input: the request recorded is not exactly what the model read. Absent reads as false.
   */
  inputTransformed?: boolean;
  /**
   * The request declared a tool the provider executes itself. Absent reads as false.
   */
  serverTools?: boolean;
  /**
   * The hex sha256 of the request's bytes as the provider client sends them.
   */
  payloadSha256?: string | null;
  /**
   * The request's size in bytes.
   */
  payloadBytes?: number | null;
  /**
   * Technical plan §52.4, contracts 1.72.0: the step's request laid out in parts, in order, on a turn whose prompt set requestStore: each labelled span of the request one part, each run of bytes between two spans a part of kind frame. Concatenated in order the parts are the request, whose sha256 and length are payloadSha256 and payloadBytes, both then set. The control plane records the layout, sealed, as the step's stored request once every segment it cites is held whole (each sent before this event as request_segment), and otherwise records why it is not stored. Absent on every other turn, on a step whose request was not cut into spans (segmented false), and when the manifest with it would pass the event bound: the step's request then reads not stored. A layout over 10240 parts (about what the event bound carries of the shortest ones), or announcing more than 64 MiB, is refused and the step reads not stored, as it does when the layout does not decode; the manifest is recorded either way.
   *
   * @minItems 1
   */
  requestParts?: [RequestPart, ...RequestPart[]];
}
/**
 * Technical plan §52.3: one span of a step's request with one origin. Its kind is one of runtime_prompt, narvi_instructions, tool_declarations, skill_listing, skill_body, skill_file, instruction_file, adr, file, turn_prompt, tool_result, subagent_result, assistant, thinking or background; a pattern, not an enum, so a later kind is read, never refused.
 */
export interface TraceUnit {
  /**
   * The unit's number in its lane's listing, kept for the whole lane.
   */
  ordinal: number;
  kind: string;
  /**
   * The unit's origin: a path relative to its repository, a skill's name, a section's name, a tool's name and call id. A path is kept in clear (the owner's decision of 2026-12-18); at most 1000 bytes, no control character.
   */
  origin?: string;
  /**
   * The repository a file belongs to.
   */
  repo?: string;
  /**
   * A git blob or tree id, a hex sha256 of pi's or Narvi's own text, or, for content (a tool's result, a sub-agent's answer, the turn's prompt), a hex sha256 the control plane keys before storing it.
   */
  version?: string;
  /**
   * Only part of the file was read.
   */
  partial?: boolean;
  /**
   * Recognised in a bash command by the read heuristic, not read by the read tool.
   */
  heuristic?: boolean;
}
/**
 * Technical plan §52.3: one tool call of a step, normalised by its class (read, search, list, edit, write, execute, delegate, other, or respond for a step with no call; a pattern, not an enum) and its target. Free text is never carried: digest is the hex sha256 of the call's command line, edit, content, search pattern, sub-agent prompt or other input.
 */
export interface TraceAction {
  class: string;
  /**
   * The path the call named, relative to the workspace when inside it.
   */
  path?: string;
  /**
   * An executed command's program, or other.
   */
  program?: string;
  /**
   * A sub-agent's type, or another tool's name, or other.
   */
  tool?: string;
  /**
   * A read recognised in a bash command.
   */
  heuristic?: boolean;
  digest?: string;
}
/**
 * Technical plan §52.4, contracts 1.72.0: one part of a step's request, as step_manifest's requestParts lays it out: the segment it is, by the hex sha256 of its bytes and their length, and the span it holds. No text: a segment's bytes travel only in request_segment. A segment cited more than once is cited with one length.
 */
export interface RequestPart {
  sha256: string;
  /**
   * The segment's length in bytes: at most 67108864 (64 MiB), which the control plane checks.
   */
  bytes: number;
  /**
   * The span's kind, as a TraceUnit's, or frame for the bytes between two spans. A pattern, not an enum: a later kind is read, never refused.
   */
  kind: string;
  /**
   * The span's identifier (a message's or a tool call's), when it has one; never on a frame part.
   */
  ref?: string;
}
/**
 * Technical plan §52.4, contracts 1.72.0: one chunk of one segment of a step's request, on a turn whose prompt set requestStore (sent only then). An agent writes one only on a connection whose handshake response carries X-Request-Segments: 2, which every control plane that reads more and acks the event sends: on any other connection, a control plane built before the event among them, the agent writes none. It never keeps one to replay: a chunk no ack answered is sent again with the turn's next step whose request holds its segment. A segment is the bytes of one part of the request (step_manifest's requestParts), as the agent cut them at the spans' byte ranges; the turn sends each segment until it is acked, before each step_manifest that cites it, in chunks. A request is hundreds of short segments, so one event carries as many chunks as fit: the first in the event's own fields, the others in more. An event carries at most 1024 chunks, its own included, and at most 524288 bytes of data, all of them together, so every frame stays under the event bound; the agent writes none on a connection that reads less. The control plane checks both bounds before it decodes anything, drops an event past either one whole, and acks it, since it would never be stored. The control plane consumes it into the turn's stored segments, encrypted, each (segment, chunk) held once per turn, a replay stored once; it never stores it in the session's events nor relays it to a page. Nothing is stored for a stale gen, for a prompt that is not the turn processing, for a turn that does not store, once one of the turn's repositories turned the store off, or past the turn's 64 MiB bound. Not one of the critical types: it is acked by its ackId once the fate of every chunk it carries is settled (held, or never to be), never when the store did not answer, and a chunk still missing leaves the steps citing its segment not stored (incomplete) until it arrives.
 */
export interface RequestSegment {
  type: 'request_segment';
  messageId: string;
  sessionId: string;
  gen: number;
  /**
   * The messageId of the prompt command whose turn this segment belongs to, the key the control plane joins it to its turn by (turns.dispatched_message_id): a chunk naming another prompt than the turn processing when it lands, a late replay of an ended turn's, is dropped.
   */
  promptMessageId: string;
  /**
   * The hex sha256 of the whole segment, every chunk's bytes in order.
   */
  sha256: string;
  /**
   * This chunk's place in the segment, from 0, below chunks.
   */
  chunk: number;
  /**
   * How many chunks the segment is sent in, the same on each of them: at most 129, a turn's 64 MiB bound in chunks of 512 KiB plus one, which the control plane checks.
   */
  chunks: number;
  /**
   * 'request_segment:{messageId}', the id the control plane acks the event by (contracts 1.75.0). Absent, it is never acked.
   */
  ackId?: string;
  /**
   * Other chunks the event carries, each of any segment of the same turn's requests: at most 1023 (contracts 1.75.0).
   */
  more?: RequestSegmentChunk[];
  /**
   * The chunk's bytes, in standard base64 with padding: with every chunk of more, at most 524288 bytes, which the control plane checks before it decodes them.
   */
  data: string;
}
/**
 * Technical plan §52.4, contracts 1.75.0: one more chunk a request_segment carries, its fields those of the event's own.
 */
export interface RequestSegmentChunk {
  /**
   * The hex sha256 of the whole segment.
   */
  sha256: string;
  /**
   * This chunk's place in the segment, from 0, below chunks.
   */
  chunk: number;
  /**
   * How many chunks the segment is sent in.
   */
  chunks: number;
  /**
   * The chunk's bytes, in standard base64 with padding: they count in the event's 524288 bytes.
   */
  data: string;
}
