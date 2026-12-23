/* eslint-disable */
/**
 * This file was automatically generated from /contracts JSON Schemas by
 * json-schema-to-typescript (contracts/scripts/generate-ts.mjs).
 * DO NOT EDIT IT BY HAND — edit the source .schema.json file and re-run
 * `npm run generate` instead.
 */

/**
 * The SESSION_CONFIG document (§4.1: 'sandbox env passed as one SESSION_CONFIG JSON document — the provider never assembles env fragments'). This shape is NOT fully enumerated anywhere in the technical plan; it is built here from what §4.1/§3.4/§5.2/§5.3/§6.4 explicitly reference. It is expected to GROW when PR-12 (Modal provider) actually consumes it — treat this as the honest floor, not a final shape. Field nullability convention: 'nullable' means a required key whose value may be JSON null.
 */
export interface SessionConfig {
  sessionId: string;
  /**
   * This sandbox instance's own stable identity (sandboxes.id), delivered to sandbox-agent so it can present itself correctly as the X-Sandbox-ID header on the sandbox WS handshake (§6.1).
   */
  sandboxId: string;
  /**
   * Spawn generation (§3.2 fencing).
   */
  gen: number;
  /**
   * §5.2: sandbox tokens are hashed at rest control-plane-side; one per gen. This is the plaintext bearer value handed to the sandbox at spawn time.
   */
  sandboxToken: string;
  /**
   * §6.4. Delivered to the sandbox as the NARVI_BOOT_MODE env var.
   */
  bootMode: 'build' | 'fresh' | 'repo_image' | 'snapshot_restore';
  /**
   * Where sandbox-agent connects back for the sandbox WS (§6.1).
   */
  controlPlaneWsUrl: string;
  /**
   * §3.4: position 0 = primary; repos are always a list, never a scalar single-repo mirror.
   *
   * @minItems 1
   */
  repos: [
    {
      name: string;
      url: string;
      /**
       * Null means create the session branch from the repo's default base branch.
       */
      branch: string | null;
      /**
       * Technical plan §21.1, §30.4: present on a pull request's review session only, when url names the pull request's base repository, which keeps every pull request's head as refs/pull/<number>/head. When set, the sandbox clones url and checks out this ref's tip, detached; branch is then never checked out. The control plane derives it from the session's pull request each time it assembles this document; it is never stored. Genuinely OPTIONAL: absent or null is the behavior from before this field existed, and an agent that predates it ignores it and clones as before.
       */
      ref?: string | null;
    },
    ...{
      name: string;
      url: string;
      /**
       * Null means create the session branch from the repo's default base branch.
       */
      branch: string | null;
      /**
       * Technical plan §21.1, §30.4: present on a pull request's review session only, when url names the pull request's base repository, which keeps every pull request's head as refs/pull/<number>/head. When set, the sandbox clones url and checks out this ref's tip, detached; branch is then never checked out. The control plane derives it from the session's pull request each time it assembles this document; it is never stored. Genuinely OPTIONAL: absent or null is the behavior from before this field existed, and an agent that predates it ignores it and clones as before.
       */
      ref?: string | null;
    }[]
  ];
  /**
   * §5.3 propagation chain: webhook -> CP -> provider -> sandbox-agent -> OpenCode wrapper -> back. Null only when no upstream correlation id exists (e.g. session created without an ingress webhook).
   */
  correlationId: string | null;
  /**
   * §14.1: the session's own Environment.path_scope, when one is attached -- the sparse-checkout glob patterns internal/sandboxagent/gitclone.CloneAll passes to `git sparse-checkout set` for each repo, immediately after that repo's own clone succeeds. Genuinely OPTIONAL (may be absent from the document entirely), NOT required-nullable like the fields above: absent or null both mean unscoped, today's exact unchanged full-access behavior -- the overwhelming common case, and every SessionConfig document produced before this field existed remains valid as-is.
   */
  pathScope?: string[] | null;
  /**
   * §8.2 (§17.2): true exactly for a sentinel-auto-fix child session (sessions.provenance_tag == 'sentinel_auto_fix') -- sandbox-agent writes a glob-restricted 'sentinel-fix' OpenCode custom agent config (edit permission allowed only for test/doc path patterns) into the workspace BEFORE spawning `opencode serve`, and every build-mode turn dispatched on this session selects that agent instead of the ordinary 'build' one. A second, independent layer alongside §17.4's own post-hoc diff-scope check -- restricts the edit TOOL specifically, never bash (see internal/adapters/outbound/opencode's own sentinelfixagent.go doc comment for the full mechanism and its own honest, named limits). Genuinely OPTIONAL, like pathScope above: absent/false is today's exact unchanged behavior for every session created before this field existed.
   */
  capabilityRestricted?: boolean;
  /**
   * §26.4 (§26.4): the counter-review sub-task's own opposing-model-family override, a "provider/model" string (internal/app/reviewtriage.ResolveCounterReviewerModel), resolved server-side ONCE per spawn/restore/resume from this session's own GitHub PR association's authoring-model provenance, when one exists. Null/absent means no override at all -- the OVERWHELMING common case (a human-authored PR, or any non-review session, has no authoring model to oppose in the first place) -- sandbox-agent then registers the 'counter-reviewer' custom OpenCode agent (internal/adapters/outbound/opencode/reviewsubagents.go) with no 'model' field of its own, so it simply inherits whatever model the deep-path turn's own dispatch already resolved. Genuinely OPTIONAL, like pathScope/capabilityRestricted above: absent is today's exact unchanged behavior for every session created before this field existed. The three review sub-agent definitions themselves (architecture-scribe/counter-reviewer/fact-check) are registered UNCONDITIONALLY for every session, never gated by a session-level flag the way capabilityRestricted gates 'sentinel-fix' -- see reviewsubagents.go's own doc comment for why (a review turn's own prompt, never agent-config presence, is what actually decides whether any of them is ever invoked).
   */
  reviewCounterReviewerModel?: string | null;
  /**
   * §27.5 (§27.5): this session's own Environment.docker_required. Carried here AND, deliberately, as a top-level ports.CreateSpec field (the SAME 'duplicate-with-Validate' discipline Gen already documents on that type) -- the provider must act on this flag without ever parsing this opaque document. When true, sandbox-agent supervises dockerd as one more entry in its own process-supervision table (§14.2); the daemon simply never starts when this is false. Genuinely OPTIONAL, like capabilityRestricted above: absent/false is today's exact unchanged behavior for every session created before this field existed.
   */
  docker?: boolean;
  /**
   * §27.5 (§27.6): this session's own Environment.egress_policy, enforced at the provider substrate (Modal's own sandbox network controls). Carried here AND, like docker above, also as a top-level ports.CreateSpec field. When mode is "allowlist", allowlist ALWAYS already includes the non-negotiable, server-appended floor (the control plane's own WS/API host plus this session's own actual git hosts, internal/domain/environment.AppendAllowlistFloor) -- appended fresh at assembly time, every time, never merely validated once at input, so a customer allowlist that omits either can never reach the wire without both being added back in. Genuinely OPTIONAL (may be absent from the document entirely), NOT required-nullable like most fields above, matching pathScope's own convention exactly: absent or null both mean no egress policy is attached to this Environment -- today's exact unchanged, unrestricted behavior.
   */
  egressPolicy?: {
    mode: 'open' | 'allowlist';
    allowlist: string[];
  } | null;
  /**
   * Technical plan §6.4, §27.1, §30.4: true when the sandbox boots without the repository's hooks -- a pull request's review session whose head is not known to be a branch of its base repository, so code the pull request brings never runs at boot. The sandbox-agent then runs, in every boot mode, none of setup.sh, sync.sh and start.sh, and starts none of the services .narvi/services.yml declares, for every repo. The control plane decides it from the session's pull request claim each time it assembles the document for a spawn or a restore; a later change reaches the next boot. Genuinely OPTIONAL: absent/false is today's unchanged behavior -- the hooks run -- for every session that is not such a review session, and for every document an older control plane writes. An agent that predates it ignores the key, so the control plane sends no turn of such a session to a gen whose ready did not advertise capabilities.skipRepoHooks.
   */
  skipRepoHooks?: boolean;
  /**
   * §46.2: the skills this session loads, each by its name and the git tree id of its directory, read from the default branch of the session's primary repository (the first of repos) at the commit recorded on the session, never from the session's branch or a pull request's head. The sandbox agent writes each one read-only outside the repository's tree and passes each to the runtime explicitly. Genuinely OPTIONAL: absent or empty means the session loads no skill. A name appears at most once in the list, which the control plane holds to when it assembles the document, not this schema. A review session never carries a skill: for it the list is absent or empty.
   */
  skills?: {
    /**
     * The skill's name: lowercase letters, digits and single inner hyphens, equal to its directory's name (§46.3). The pattern admits at most 64 letters and digits; the 64-character limit itself is the linter's (§46.3), since the keyword set /contracts accepts has no maxLength.
     */
    name: string;
    /**
     * The git tree id of the skill's directory at the recorded commit: 40 lowercase hexadecimal digits, or 64 in a SHA-256 repository.
     */
    treeId: string;
  }[];
  /**
   * Technical plan §45.3: the agent runtime this session runs on, resolved once when the session was created and never changed for it. Genuinely OPTIONAL: absent means OpenCode, the runtime every session ran on before this key, and every document an older control plane writes. An agent that predates the key ignores it and runs OpenCode, which is why the control plane reads the runtime each gen actually built from its ready (Ready.runtimeName), never from this document.
   */
  agentRuntime?: {
    /**
     * The runtime's name, as its adapter names it. Closed: an agent that does not know the name refuses to boot rather than run another runtime in its place.
     */
    name: 'opencode' | 'pi';
    /**
     * The "provider/model" a turn runs on when it names no model, its provider ending at the first slash, for a runtime that has no default of its own to fall back on: required for pi, whose agent refuses to boot without one or with one pi's generated catalogue does not list, and absent for OpenCode. A turn that names no effort runs at the catalogue's default level for its model. An OPEN pattern (manifest.json's openPatterns): a later version may accept more, never less, and an agent that predates it refuses to boot on such a value.
     */
    defaultModel?: string;
  };
  /**
   * Technical plan §5.3, §6.4: the digest named by the image reference the control plane handed the provider for this gen (ports.CreateSpec.Image, "name@sha256:..."), which the agent reports as its fingerprint's and its ready's imageDigest. An image cannot carry its own digest, since a value written into it changes the digest it would name, so the control plane states it. Genuinely OPTIONAL: absent for a restore, since a snapshot is not the image it was spawned from, for a reference that names no digest (a tag, or a provider's own image id), and in every document an older control plane writes; the agent then reports 'unknown', never a guessed digest or the base image's.
   */
  imageDigest?: string;
}
