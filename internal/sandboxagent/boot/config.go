package boot

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/domain/sandboxboot"
	"github.com/narvidev/narvi/piruntime"
)

// The environment variables Load reads. bootModeEnvVar is the only one
// §6.4 explicitly pins a delivery mechanism for today ("Delivered to the
// sandbox as the NARVI_BOOT_MODE env var" -- see
// contracts/gen/go/sessionconfig's own doc comment on SessionConfig.
// BootMode); the rest are this Step's own invented plumbing, since no
// other SESSION_CONFIG delivery mechanism is pinned yet.
//
// SessionConfigEnvVar (NARVI_SESSION_CONFIG) is §6.4's own answer to
// that gap: an OPTIONAL env var carrying the full SESSION_CONFIG document
// as JSON. Its absence remains a fully valid, correct state (see Config.
// SessionConfig's own doc comment) -- dev/CI environments have no live
// session and are not required to set it. Exported (this Step's own env-
// leak remediation) so it is the single source of truth for the literal
// "NARVI_SESSION_CONFIG" string everywhere a caller outside this package
// needs to name it (e.g. as an argument to
// internal/sandboxagent/supervisor.EnvWithout, to keep a spawned child
// from inheriting the sandbox's own plaintext bearer token) instead of
// duplicating the literal.
const (
	bootModeEnvVar           = "NARVI_BOOT_MODE"
	workspaceDirEnvVar       = "NARVI_WORKSPACE_DIR"
	logLevelEnvVar           = "NARVI_LOG_LEVEL"
	SessionConfigEnvVar      = "NARVI_SESSION_CONFIG"
	credentialCacheDirEnvVar = "NARVI_CREDENTIAL_CACHE_DIR"
	sandboxIDEnvVar          = "NARVI_SANDBOX_ID"

	// runtimeUIDEnvVar/runtimeGIDEnvVar (TECHNICAL_PLAN.md §30.5, "OS-level
	// isolation between sandbox-agent and the agent runtime") name the
	// uid/gid cmd/sandbox-agent/main.go drops the agent runtime
	// (opencodeproc.Spawn's `opencode serve`) to, via a
	// *syscall.Credential built from Config.RuntimeUID/RuntimeGID below.
	// This package deliberately stops at plain uint32s -- no `syscall`
	// import here -- leaving the *syscall.Credential construction to the
	// one call site that actually needs it (see Config.RuntimeUID's own
	// doc comment).
	runtimeUIDEnvVar = "NARVI_RUNTIME_UID"
	runtimeGIDEnvVar = "NARVI_RUNTIME_GID"

	// gitDirRootEnvVar (§30.5) names the sandbox-wide root
	// internal/sandboxagent/gitdir seeds every repo's own AGENT-OWNED
	// git-dir under (gitdir.Layout.Root) -- deliberately OUTSIDE
	// WorkspaceDir (the agent-visible /workspace tree the isolated runtime
	// owns after §30.5's own chown): a git-dir living inside the runtime's
	// own tree would defeat the entire point of splitting it out in the
	// first place. See gitdir's own package doc comment for the full
	// shape.
	gitDirRootEnvVar = "NARVI_GIT_DIR_ROOT"

	// agentStateDirEnvVar names the directory sandbox-agent keeps its own
	// durable state in (Config.AgentStateDir): today, the prompt journal
	// technical plan §3.3's prompt receipts dedup on.
	agentStateDirEnvVar = "NARVI_AGENT_STATE_DIR"

	// sandboxDeadlineEnvVar names the instant, RFC 3339, the sandbox's
	// provider stated it will end this sandbox (Config.SandboxDeadline):
	// the one source of the lifetimeRemainingSeconds every ready and
	// heartbeat reports (technical plan §35.2). HONEST GAP: no provider
	// sets it today -- neither adapter's create or restore request can put
	// an arbitrary variable into a sandbox's environment -- so every agent
	// reports nothing and the
	// control plane's own estimate stands, until a provider that states a
	// deadline sets it.
	sandboxDeadlineEnvVar = "NARVI_SANDBOX_DEADLINE"

	// piSubAgentsAtOnceEnvVar and piSubAgentsPerTurnEnvVar bound a pi
	// turn's sub-agents (Config.PiSubAgents). No provider sets them today:
	// every sandbox runs piruntime.DefaultSubAgentBounds.
	piSubAgentsAtOnceEnvVar  = "NARVI_PI_SUB_AGENTS_AT_ONCE"
	piSubAgentsPerTurnEnvVar = "NARVI_PI_SUB_AGENTS_PER_TURN"
)

// Defaults for every optional env var above.
const (
	// defaultAgentVersion is the version a binary built without the image
	// build's stamp reports (AgentVersion, stampedAgentVersion).
	defaultAgentVersion = "dev"

	// defaultImageDigest is the digest a gen reports when SESSION_CONFIG
	// states none (Config.ImageDigest): a restore, a reference that names
	// no digest, a document an older control plane wrote, or no
	// SESSION_CONFIG at all.
	defaultImageDigest = "unknown"

	// defaultWorkspaceDir is used when NARVI_WORKSPACE_DIR is unset (§6.4:
	// "Multi-repo ordered clones under /workspace/{name}").
	defaultWorkspaceDir = "/workspace"

	// defaultLogLevelValue is used when NARVI_LOG_LEVEL is unset.
	defaultLogLevelValue = "info"

	// defaultCredentialCacheDir is used when NARVI_CREDENTIAL_CACHE_DIR is
	// unset. Deliberately OUTSIDE defaultWorkspaceDir (the agent-visible
	// /workspace tree, §6.4) so a coding agent operating there never sees
	// the raw credential cache file (§5.2).
	defaultCredentialCacheDir = "/tmp/narvi-credentials"

	// defaultSandboxID is used when NARVI_SANDBOX_ID is unset AND no
	// SessionConfig is present at all (the dev/CI-with-no-live-session
	// case -- see Config.SandboxID's own doc comment for the real,
	// production path). This remains a correct, valid state on that path:
	// nothing production-relevant is running with no live session to begin
	// with.
	defaultSandboxID = ""

	// defaultRuntimeUID/defaultRuntimeGID are used when
	// NARVI_RUNTIME_UID/NARVI_RUNTIME_GID are unset: the traditional
	// "nobody"/"nogroup" numeric ids (present as raw kernel ids on
	// virtually every Linux system -- no /etc/passwd or /etc/group entry
	// required, since a Credential's Uid/Gid are plain kernel-level
	// numbers, not names). This is a deliberately image-agnostic default:
	// the base sandbox image's real build definition does not live in
	// this repo (TECHNICAL_PLAN.md §27.7 -- "its real build definition is
	// where these land", not here), so this package cannot assume any
	// SPECIFIC provisioned account exists in it. An operator whose image
	// already provisions a dedicated low-privilege account can override
	// either var to that account's own uid/gid instead.
	defaultRuntimeUID uint32 = 65534
	defaultRuntimeGID uint32 = 65534

	// defaultGitDirRoot is used when NARVI_GIT_DIR_ROOT is unset --
	// deliberately root-owned and NOT world-writable, matching gitdir.
	// EnsureRoot's own default and doc comment exactly (this literal is
	// this Step's own single source of truth for it; gitdir itself takes
	// the root as a plain parameter, never re-deriving a default of its
	// own).
	defaultGitDirRoot = "/var/lib/narvi/gitdirs"

	// defaultAgentStateDir is used when NARVI_AGENT_STATE_DIR is unset:
	// beside defaultCredentialCacheDir, and like it OUTSIDE
	// defaultWorkspaceDir, the tree the agent runtime owns (§30.5). Under
	// /tmp so it survives a restart of the agent process within one
	// sandbox -- a Kubernetes container restart keeps the pod's /tmp
	// emptyDir -- and goes with the sandbox.
	defaultAgentStateDir = "/tmp/narvi-agent-state"
)

// stampedAgentVersion is the commit the image build compiled this binary
// from, set by the linker and by nothing else: the Dockerfile's builder
// stage passes -ldflags "-X <AgentVersionLinkerSymbol>=<commit>" from its
// NARVI_COMMIT build argument (technical plan §5.3). Empty in a
// binary built without it, a test binary included.
var stampedAgentVersion string

// AgentVersionLinkerSymbol is the linker's name for stampedAgentVersion,
// the symbol the image build's -X flag sets. A test reads the Dockerfile's
// builder stage against it, and another builds this binary with that
// flag and reads the version back, since the linker silently ignores an
// -X naming a symbol that does not exist.
const AgentVersionLinkerSymbol = "github.com/narvidev/narvi/internal/sandboxagent/boot.stampedAgentVersion"

// AgentVersion is this binary's version, as its boot fingerprint and its
// ready report it: the commit the image build stamped into it, or "dev"
// for a binary built without the stamp. It is the binary's own and never
// read from the environment, since a value a sandbox is told is not one
// its binary holds (technical plan §35.5b). Nothing in the control plane
// decides from it (§3.3).
func AgentVersion() string {
	if stampedAgentVersion == "" {
		return defaultAgentVersion
	}
	return stampedAgentVersion
}

// Config is sandbox-agent's own typed, boot-time-validated configuration,
// following the same fail-fast named-error convention as
// platform/config.go.
type Config struct {
	BootMode sandboxboot.BootMode

	// AgentVersion is AgentVersion(): the binary's own version.
	AgentVersion string

	// ImageDigest is the digest SESSION_CONFIG's imageDigest states, the
	// one named by the image reference the control plane handed the
	// provider for this gen, since an image cannot carry its own digest
	// (technical plan §5.3, §6.4); "unknown" when it states none.
	ImageDigest string

	WorkspaceDir string
	LogLevel     slog.Level

	// CredentialCacheDir is where the git credential helper
	// (internal/sandboxagent/credentials) caches minted credentials on
	// disk (§5.2: "caches to disk with flock"). Deliberately OUTSIDE
	// WorkspaceDir -- see defaultCredentialCacheDir's own doc comment.
	CredentialCacheDir string

	// RuntimeUID/RuntimeGID (TECHNICAL_PLAN.md §30.5) are the uid/gid the
	// agent runtime (opencodeproc.Spawn's `opencode serve`, and every
	// process it forks) runs as -- a KERNEL-ENFORCED boundary from
	// sandbox-agent's own identity, distinct from and strictly stronger
	// than CredentialCacheDir's own placement-based discipline above (see
	// that field's own doc comment: "outside WorkspaceDir" is a
	// convention a same-uid shell can trivially defeat; a different uid
	// cannot read the cache at all, regardless of where it sits).
	// Plain uint32s, never a *syscall.Credential, deliberately: this
	// package has no other reason to import "syscall", and the one call
	// site that builds a Credential from these two values
	// (cmd/sandbox-agent/main.go) is also the one place that decides
	// NoSetGroups/Groups, which are a spawn-time concern, not a boot-time
	// config concern.
	//
	// Resolved by Load from NARVI_RUNTIME_UID/NARVI_RUNTIME_GID, each
	// independently: unset (or empty) uses defaultRuntimeUID/
	// defaultRuntimeGID; set to a non-numeric value is a fail-fast
	// *InvalidRuntimeUIDError/*InvalidRuntimeGIDError; set to exactly "0"
	// (root) is ALSO a fail-fast *RuntimeUIDIsRootError/
	// *RuntimeGIDIsRootError -- a Credential naming uid/gid 0 would not
	// drop any privilege at all, silently defeating this Step's entire
	// purpose, exactly the "operator mistake becomes a loud fail-closed,
	// never a quiet regression" posture §30.4's own scope-introspection
	// requirement already establishes for a different credential.
	RuntimeUID uint32
	RuntimeGID uint32

	// GitDirRoot (§30.5) is the sandbox-wide root
	// internal/sandboxagent/gitdir keeps every repo's own private
	// repository under -- gitdir.Layout.Root, gitdir.EnsureRoot's own
	// argument. Resolved by Load from NARVI_GIT_DIR_ROOT: unset uses
	// defaultGitDirRoot; set to anything empty, non-absolute, or nested
	// UNDER WorkspaceDir is a fail-fast *InvalidGitDirRootError -- a
	// private repository living inside the runtime-owned workspace tree
	// would defeat the entire structural guarantee this Step exists to
	// provide (the runtime could then reach it via an ordinary path
	// inside its own tree).
	GitDirRoot string

	// AgentStateDir is where sandbox-agent keeps state that must survive a
	// restart of its own process within one sandbox gen: the prompt journal
	// (internal/sandboxagent/wsbridge's EnablePromptReceipts, technical plan
	// §3.3's prompt receipts), which records every prompt messageId this
	// gen has run so a copy re-sent after a reconnect is never run twice.
	// Resolved by Load from NARVI_AGENT_STATE_DIR: unset or empty uses
	// defaultAgentStateDir; set to a non-absolute path, one nested under
	// (or equal to) WorkspaceDir, or one containing WorkspaceDir is a
	// fail-fast *InvalidAgentStateDirError -- the agent runtime owns
	// WorkspaceDir (§30.5), and a journal it can reach is one it can edit
	// into running a prompt twice, or never. Like CredentialCacheDir, the
	// directory itself is checked when it is opened: it must be this
	// process's own, and writable by no one else.
	AgentStateDir string

	// SandboxID is the value internal/sandboxagent/wsbridge.New sends as
	// the sandbox WS connection's X-Sandbox-ID header (§6.1). Resolved by
	// Load in this priority order:
	//
	//  1. NARVI_SANDBOX_ID, if explicitly non-empty -- a deliberate dev/
	//     test override, always wins.
	//  2. Otherwise, when SessionConfig is present, SessionConfig.
	//     SandboxId -- the real, control-plane-assigned identity
	//     (sandboxes.id, populated by internal/app/sessionactor.
	//     assembleSessionConfig from the sandbox row's own already-known
	//     id, BEFORE CreateSandbox is ever called). This is the real
	//     production path: NARVI_SESSION_CONFIG is the one existing
	//     channel into the sandbox's own environment, so this is how
	//     sandbox-agent learns its own identity for the handshake without
	//     any new provider-level plumbing.
	//  3. Otherwise (no env var override, no SessionConfig at all --
	//     the dev/CI-with-no-live-session case), defaultSandboxID ("") --
	//     a correct, valid state on that path.
	//
	// If NARVI_SANDBOX_ID is explicitly set AND SessionConfig is present
	// AND SessionConfig.SandboxId is also non-empty, but the two disagree,
	// Load returns a *SandboxIDMismatchError instead of silently picking
	// one -- the same fail-fast reconciliation ModeMismatchError already
	// applies to a diverging NARVI_BOOT_MODE/SessionConfig.BootMode pair.
	SandboxID string

	// SandboxDeadline is the instant the sandbox's provider stated it will
	// end this sandbox, read by Load from NARVI_SANDBOX_DEADLINE as RFC
	// 3339 (technical plan §35.2): every ready and heartbeat reports the
	// whole seconds left until it (wsbridge.Bridge.SetLifetimeDeadline).
	// Nil when the variable is unset -- every sandbox today, see
	// sandboxDeadlineEnvVar -- and when it is set but is not an RFC 3339
	// instant, which never fails the boot: the deadline is an optional
	// refinement of the control plane's own estimate, which stands without
	// it. SandboxDeadlineMalformed then holds the value, for one WARN once
	// logging is set up (Load runs before it is).
	SandboxDeadline *time.Time
	// SandboxDeadlineMalformed is NARVI_SANDBOX_DEADLINE's value when it is
	// set but not an RFC 3339 instant, and empty otherwise.
	SandboxDeadlineMalformed string

	// PiSubAgents bounds a pi turn's sub-agents: how many run at once, how
	// many one turn starts (docs/DECISIONS.md). Resolved by Load from
	// NARVI_PI_SUB_AGENTS_AT_ONCE and NARVI_PI_SUB_AGENTS_PER_TURN, each
	// unset or empty taking piruntime.DefaultSubAgentBounds' value (4 and
	// 16); a value that is not a decimal integer, or bounds
	// piruntime.SubAgentBounds.Validate refuses, is a fail-fast
	// *InvalidPiSubAgentBoundsError. Read whatever the session's runtime:
	// a bad value fails every boot, not only a pi session's.
	PiSubAgents piruntime.SubAgentBounds

	// SessionConfig is the full SESSION_CONFIG document (§6.4), parsed
	// from NARVI_SESSION_CONFIG when present -- nil when that env var is
	// unset. This is intentionally NOT a forced requirement: dev/CI
	// environments have no live session, and nil here (with a nil Repos
	// slice, exactly today's boot behavior) remains a fully valid,
	// correct state. When present, its own BootMode field is
	// cross-checked against the separately-read NARVI_BOOT_MODE (see
	// ModeMismatchError) -- a real, fail-fast reconciliation, the
	// same shape as ports.CreateSpec.Validate's Gen/SessionConfig.Gen
	// check.
	SessionConfig *sessionconfig.SessionConfig
}

// ModeMismatchError is returned by Load when NARVI_SESSION_CONFIG is
// present but its own bootMode field disagrees with the separately-read
// NARVI_BOOT_MODE env var. The two are a deliberate duplicate (NARVI_
// BOOT_MODE is §6.4's own pinned delivery mechanism; SessionConfig.
// BootMode travels inside the larger, optional SESSION_CONFIG document)
// with nothing structurally keeping them in sync -- a caller-side bug
// that sets one and forgets the other must be caught before either value
// is trusted, exactly like ports.CreateSpec.Validate's GenMismatchError
// catches a diverging Gen/SessionConfig.Gen pair.
type ModeMismatchError struct {
	EnvValue           string
	SessionConfigValue string
}

func (e *ModeMismatchError) Error() string {
	return fmt.Sprintf(
		"boot: %s=%q does not match NARVI_SESSION_CONFIG's bootMode=%q",
		bootModeEnvVar, e.EnvValue, e.SessionConfigValue,
	)
}

// SandboxIDMismatchError is returned by Load when NARVI_SANDBOX_ID is
// explicitly set to a non-empty value AND NARVI_SESSION_CONFIG is present
// with its own non-empty sandboxId field, but the two disagree -- the same
// shape and reasoning as ModeMismatchError: a caller-side bug (something
// set both, inconsistently) must be caught before either value is
// trusted, rather than silently preferring one over the other.
type SandboxIDMismatchError struct {
	EnvValue           string
	SessionConfigValue string
}

func (e *SandboxIDMismatchError) Error() string {
	return fmt.Sprintf(
		"boot: %s=%q does not match NARVI_SESSION_CONFIG's sandboxId=%q",
		sandboxIDEnvVar, e.EnvValue, e.SessionConfigValue,
	)
}

// InvalidLogLevelError is returned by Load when NARVI_LOG_LEVEL is set to
// a value that is not (case-insensitively) one of debug, info, warn, or
// error. Same shape and reasoning as platform/config.go's own
// InvalidLogLevelError -- deliberately re-implemented rather than shared,
// since sandbox-agent's config is otherwise entirely disjoint from
// control-plane's.
type InvalidLogLevelError struct {
	Value string
}

func (e *InvalidLogLevelError) Error() string {
	return fmt.Sprintf("boot: invalid %s=%q: must be one of %q, %q, %q, %q (case-insensitive)",
		logLevelEnvVar, e.Value, "debug", "info", "warn", "error")
}

// parseLogLevel validates raw (already defaulted to defaultLogLevelValue
// if the env var was unset) against the four accepted spellings,
// case-insensitively -- an explicit switch, not slog.Level.UnmarshalText,
// for the same reason platform/config.go's own parseLogLevel uses one:
// UnmarshalText also accepts numeric offset suffixes like "error-8", more
// than this env var is specified to take.
func parseLogLevel(raw string) (slog.Level, error) {
	switch strings.ToLower(raw) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, &InvalidLogLevelError{Value: raw}
	}
}

// InvalidRuntimeUIDError is returned by Load when NARVI_RUNTIME_UID is set
// to a non-empty value that does not parse as a uint32. Same fail-fast
// shape as InvalidLogLevelError above; see InvalidRuntimeGIDError just
// below for the gid counterpart.
type InvalidRuntimeUIDError struct {
	Value string
}

func (e *InvalidRuntimeUIDError) Error() string {
	return fmt.Sprintf("boot: invalid %s=%q: must be a non-negative integer", runtimeUIDEnvVar, e.Value)
}

// InvalidRuntimeGIDError is InvalidRuntimeUIDError's own gid counterpart,
// returned by Load when NARVI_RUNTIME_GID is set to a non-empty value
// that does not parse as a uint32.
type InvalidRuntimeGIDError struct {
	Value string
}

func (e *InvalidRuntimeGIDError) Error() string {
	return fmt.Sprintf("boot: invalid %s=%q: must be a non-negative integer", runtimeGIDEnvVar, e.Value)
}

// RuntimeUIDIsRootError is returned by Load when NARVI_RUNTIME_UID is
// explicitly set to "0" -- a Credential naming uid 0 drops no privilege
// at all, silently defeating §30.5's entire purpose. See
// Config.RuntimeUID's own doc comment for why this is a loud fail-closed,
// never a quiet regression, mirroring §30.4's own scope-introspection
// posture for a different credential; see RuntimeGIDIsRootError just
// below for the gid counterpart.
type RuntimeUIDIsRootError struct{}

func (e *RuntimeUIDIsRootError) Error() string {
	return fmt.Sprintf("boot: %s=0 (root) would not drop any privilege; refusing to boot", runtimeUIDEnvVar)
}

// RuntimeGIDIsRootError is RuntimeUIDIsRootError's own gid counterpart,
// returned by Load when NARVI_RUNTIME_GID is explicitly set to "0".
type RuntimeGIDIsRootError struct{}

func (e *RuntimeGIDIsRootError) Error() string {
	return fmt.Sprintf("boot: %s=0 (root) would not drop any privilege; refusing to boot", runtimeGIDEnvVar)
}

// InvalidWorkspaceDirError is returned by Load when NARVI_WORKSPACE_DIR is
// set to a non-absolute path.
//
// (round-2 review, R5): validateGitDirRoot's own two-direction check
// (below) is purely lexical, via filepath.Rel -- which returns an error
// whenever one argument is absolute and the other is relative.
// isPathUnderOrEqual treated that error as "definitely not under",
// failing OPEN in both directions at once for a relative WorkspaceDir: a
// NARVI_WORKSPACE_DIR left relative (e.g. "srv/narvi/workspace") against
// an absolute NARVI_GIT_DIR_ROOT (e.g. "/srv/narvi") would satisfy
// neither the forward nor the reverse check, silently accepting a
// configuration where a session repo literally named "workspace" resolves
// the repo's private repository to WorkspaceDir itself --
// gitdir.EnsureStore, which removes whatever is not a private repository
// at that path (os.RemoveAll), would then delete the entire workspace. GitDirRoot was already required absolute; WorkspaceDir was
// not. Failing closed here -- rejecting a relative WorkspaceDir outright,
// before validateGitDirRoot's own relationship checks ever run -- removes
// the mismatched-operand case that made filepath.Rel error in the first
// place. isPathUnderOrEqual is ALSO hardened to fail closed on any
// remaining Rel error (defense in depth), rather than relying solely on
// this check.
type InvalidWorkspaceDirError struct {
	Value  string
	Reason string
}

func (e *InvalidWorkspaceDirError) Error() string {
	return fmt.Sprintf("boot: invalid %s=%q: %s", workspaceDirEnvVar, e.Value, e.Reason)
}

// validateWorkspaceDir enforces Config.WorkspaceDir's own one requirement
// checked here: absolute. Required so validateGitDirRoot's own two-way
// nesting check (isPathUnderOrEqual, below) always compares two absolute
// paths -- see InvalidWorkspaceDirError's own doc comment for why a
// relative WorkspaceDir made that check fail open in both directions at
// once.
func validateWorkspaceDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return &InvalidWorkspaceDirError{Value: dir, Reason: "must be an absolute path"}
	}
	return nil
}

// InvalidGitDirRootError is returned by Load when NARVI_GIT_DIR_ROOT is
// set to an empty value, a non-absolute path, or a path nested under
// WorkspaceDir. See Config.GitDirRoot's own doc comment for why the
// under-WorkspaceDir case specifically is refused, not merely
// discouraged.
type InvalidGitDirRootError struct {
	Value  string
	Reason string
}

func (e *InvalidGitDirRootError) Error() string {
	return fmt.Sprintf("boot: invalid %s=%q: %s", gitDirRootEnvVar, e.Value, e.Reason)
}

// validateGitDirRoot enforces Config.GitDirRoot's own four requirements:
// non-empty, absolute, not nested under (or equal to) workspaceDir, and
// not itself containing (or equal to) workspaceDir.
//
// (Correction, review): the original version of this function only ever
// checked the first direction (root under-or-equal workspaceDir). It
// never checked the REVERSE -- workspaceDir under-or-equal root -- which
// is exactly as dangerous: gitdir.Layout.Store names a repo's private
// repository filepath.Join(Root, name), and gitdir.EnsureStore removes
// whatever is not one at that path (os.RemoveAll). An operator who sets
// GitDirRoot to WorkspaceDir's own parent directory (e.g.
// WorkspaceDir=/srv/narvi/workspace, GitDirRoot=/srv/narvi) makes a session
// repo NAMED "workspace" resolve its private repository to WorkspaceDir
// itself (filepath.Join("/srv/narvi", "workspace") ==
// "/srv/narvi/workspace") -- reposource.ValidateRepoName accepts
// "workspace" as an ordinary identifier -- so EnsureStore deletes the
// entire workspace, every repo in it, not just that one. Both directions
// are checked here, symmetrically, against CLEANED paths (filepath.Clean
// -- so a trailing slash or a "GitDirRoot/.." style value cannot dodge
// either check).
func validateGitDirRoot(root, workspaceDir string) error {
	if root == "" {
		return &InvalidGitDirRootError{Value: root, Reason: "must not be empty"}
	}
	if !filepath.IsAbs(root) {
		return &InvalidGitDirRootError{Value: root, Reason: "must be an absolute path"}
	}
	cleanRoot := filepath.Clean(root)
	cleanWorkspace := filepath.Clean(workspaceDir)
	if isPathUnderOrEqual(cleanRoot, cleanWorkspace) {
		return &InvalidGitDirRootError{Value: root, Reason: fmt.Sprintf("must not be nested under WorkspaceDir (%s) -- a private repository inside the runtime-owned workspace tree defeats the structural guarantee §30.5 provides", workspaceDir)}
	}
	if isPathUnderOrEqual(cleanWorkspace, cleanRoot) {
		return &InvalidGitDirRootError{Value: root, Reason: fmt.Sprintf("must not contain WorkspaceDir (%s) -- a session repo name could then resolve GitDirRoot/<name> to WorkspaceDir itself, which gitdir.EnsureStore would then delete", workspaceDir)}
	}
	return nil
}

// InvalidAgentStateDirError is returned by Load when NARVI_AGENT_STATE_DIR
// is set to a non-absolute path, or to one nested under, equal to, or
// containing WorkspaceDir. See Config.AgentStateDir's own doc comment for
// why.
type InvalidAgentStateDirError struct {
	Value  string
	Reason string
}

func (e *InvalidAgentStateDirError) Error() string {
	return fmt.Sprintf("boot: invalid %s=%q: %s", agentStateDirEnvVar, e.Value, e.Reason)
}

// validateAgentStateDir enforces Config.AgentStateDir's requirements:
// non-empty, absolute, neither nested under (or equal to) workspaceDir nor
// containing it -- the same two-direction check validateGitDirRoot makes,
// on cleaned paths, for the same reason: the runtime owns workspaceDir.
func validateAgentStateDir(dir, workspaceDir string) error {
	if dir == "" {
		return &InvalidAgentStateDirError{Value: dir, Reason: "must not be empty"}
	}
	if !filepath.IsAbs(dir) {
		return &InvalidAgentStateDirError{Value: dir, Reason: "must be an absolute path"}
	}
	cleanDir := filepath.Clean(dir)
	cleanWorkspace := filepath.Clean(workspaceDir)
	if isPathUnderOrEqual(cleanDir, cleanWorkspace) {
		return &InvalidAgentStateDirError{Value: dir, Reason: fmt.Sprintf("must not be nested under WorkspaceDir (%s) -- the agent runtime owns that tree, and could then edit the prompt journal", workspaceDir)}
	}
	if isPathUnderOrEqual(cleanWorkspace, cleanDir) {
		return &InvalidAgentStateDirError{Value: dir, Reason: fmt.Sprintf("must not contain WorkspaceDir (%s) -- the agent runtime owns that tree", workspaceDir)}
	}
	return nil
}

// isPathUnderOrEqual reports whether path is base itself, or nested
// anywhere under it -- checked via filepath.Rel: a relative result of "."
// (equal) or one with no leading ".." segment (a strict descendant) both
// count. Both arguments are expected already-cleaned (filepath.Clean);
// this function does not clean them itself.
//
// (round-2 review, R5): fails CLOSED (returns true -- "treat as
// overlapping") when filepath.Rel itself errors, rather than open
// (returning false -- "definitely not under"). Rel errors only when the
// two operands cannot be related at all under lexical rules (e.g. one
// absolute, one relative) -- validateGitDirRoot's own caller now
// guarantees both sides are absolute (validateWorkspaceDir, GitDirRoot's
// own filepath.IsAbs check), so this branch should not be reachable in
// practice; it exists as defense in depth, not as this bug's own primary
// fix -- see InvalidWorkspaceDirError's own doc comment for why an
// "err == nil -> false" default here made BOTH of validateGitDirRoot's
// directional checks pass simultaneously for a relative WorkspaceDir,
// silently accepting an overlapping root/workspace configuration.
func isPathUnderOrEqual(path, base string) bool {
	rel, err := filepath.Rel(base, path)
	if err != nil {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// parseRuntimeID parses raw (the env var's own raw string value, "" when
// unset) as a uint32, applying fallback when raw is empty and rejecting 0
// unconditionally (see RuntimeUIDIsRootError/RuntimeGIDIsRootError's own
// doc comment) -- shared by both NARVI_RUNTIME_UID and NARVI_RUNTIME_GID,
// which validate identically apart from which named error each returns.
func parseRuntimeID(raw string, fallback uint32) (uint32, bool, error) {
	if raw == "" {
		return fallback, false, nil
	}
	parsed, err := strconv.ParseUint(raw, 10, 32)
	if err != nil {
		return 0, false, err
	}
	return uint32(parsed), parsed == 0, nil
}

// Load reads and validates sandbox-agent's process configuration,
// fail-fast, from environment variables. NARVI_BOOT_MODE is required (§6.4,
// explicit); everything else is optional with a documented default.
func Load() (Config, error) {
	mode, err := sandboxboot.ParseBootMode(os.Getenv(bootModeEnvVar))
	if err != nil {
		return Config{}, fmt.Errorf("boot: %s: %w", bootModeEnvVar, err)
	}

	workspaceDir := os.Getenv(workspaceDirEnvVar)
	if workspaceDir == "" {
		workspaceDir = defaultWorkspaceDir
	}
	if err := validateWorkspaceDir(workspaceDir); err != nil {
		return Config{}, err
	}

	rawLogLevel := os.Getenv(logLevelEnvVar)
	if rawLogLevel == "" {
		rawLogLevel = defaultLogLevelValue
	}
	logLevel, err := parseLogLevel(rawLogLevel)
	if err != nil {
		return Config{}, err
	}

	credentialCacheDir := os.Getenv(credentialCacheDirEnvVar)
	if credentialCacheDir == "" {
		credentialCacheDir = defaultCredentialCacheDir
	}

	runtimeUID, uidIsZero, err := parseRuntimeID(os.Getenv(runtimeUIDEnvVar), defaultRuntimeUID)
	if err != nil {
		return Config{}, &InvalidRuntimeUIDError{Value: os.Getenv(runtimeUIDEnvVar)}
	}
	if uidIsZero {
		return Config{}, &RuntimeUIDIsRootError{}
	}

	runtimeGID, gidIsZero, err := parseRuntimeID(os.Getenv(runtimeGIDEnvVar), defaultRuntimeGID)
	if err != nil {
		return Config{}, &InvalidRuntimeGIDError{Value: os.Getenv(runtimeGIDEnvVar)}
	}
	if gidIsZero {
		return Config{}, &RuntimeGIDIsRootError{}
	}

	gitDirRoot := os.Getenv(gitDirRootEnvVar)
	if gitDirRoot == "" {
		gitDirRoot = defaultGitDirRoot
	}
	if err := validateGitDirRoot(gitDirRoot, workspaceDir); err != nil {
		return Config{}, err
	}

	agentStateDir := os.Getenv(agentStateDirEnvVar)
	if agentStateDir == "" {
		agentStateDir = defaultAgentStateDir
	}
	if err := validateAgentStateDir(agentStateDir, workspaceDir); err != nil {
		return Config{}, err
	}

	// sessionConfig is resolved BEFORE sandboxID below -- sandboxID's own
	// resolution needs to know whether a SessionConfig is present (and,
	// if so, its own SandboxId) to pick the right value/detect a mismatch.
	sessionConfig, err := loadSessionConfig(mode)
	if err != nil {
		return Config{}, err
	}

	imageDigest := defaultImageDigest
	if sessionConfig != nil && sessionConfig.ImageDigest != nil && *sessionConfig.ImageDigest != "" {
		imageDigest = *sessionConfig.ImageDigest
	}

	sandboxID, err := resolveSandboxID(os.Getenv(sandboxIDEnvVar), sessionConfig)
	if err != nil {
		return Config{}, err
	}

	sandboxDeadline, sandboxDeadlineMalformed := parseSandboxDeadline(os.Getenv(sandboxDeadlineEnvVar))

	piSubAgents, err := parsePiSubAgentBounds(os.Getenv(piSubAgentsAtOnceEnvVar), os.Getenv(piSubAgentsPerTurnEnvVar))
	if err != nil {
		return Config{}, err
	}

	return Config{
		BootMode:           mode,
		AgentVersion:       AgentVersion(),
		ImageDigest:        imageDigest,
		WorkspaceDir:       workspaceDir,
		LogLevel:           logLevel,
		CredentialCacheDir: credentialCacheDir,
		RuntimeUID:         runtimeUID,
		RuntimeGID:         runtimeGID,
		GitDirRoot:         gitDirRoot,
		AgentStateDir:      agentStateDir,
		SandboxID:          sandboxID,
		SessionConfig:      sessionConfig,

		SandboxDeadline:          sandboxDeadline,
		SandboxDeadlineMalformed: sandboxDeadlineMalformed,

		PiSubAgents: piSubAgents,
	}, nil
}

// InvalidPiSubAgentBoundsError is NARVI_PI_SUB_AGENTS_AT_ONCE and
// NARVI_PI_SUB_AGENTS_PER_TURN refused (Config.PiSubAgents).
type InvalidPiSubAgentBoundsError struct {
	AtOnce, PerTurn string
	Err             error
}

func (e *InvalidPiSubAgentBoundsError) Error() string {
	return fmt.Sprintf("boot: invalid %s=%q, %s=%q: %v", piSubAgentsAtOnceEnvVar, e.AtOnce, piSubAgentsPerTurnEnvVar, e.PerTurn, e.Err)
}

func (e *InvalidPiSubAgentBoundsError) Unwrap() error { return e.Err }

// parsePiSubAgentBounds reads Config.PiSubAgents from the two variables'
// values: each empty takes the default's value; both must then be decimal
// integers that piruntime.SubAgentBounds.Validate accepts.
func parsePiSubAgentBounds(atOnce, perTurn string) (piruntime.SubAgentBounds, error) {
	bounds := piruntime.DefaultSubAgentBounds()
	for _, v := range []struct {
		raw string
		dst *int
	}{{atOnce, &bounds.AtOnce}, {perTurn, &bounds.PerTurn}} {
		if v.raw == "" {
			continue
		}
		n, err := strconv.Atoi(v.raw)
		if err != nil {
			return piruntime.SubAgentBounds{}, &InvalidPiSubAgentBoundsError{AtOnce: atOnce, PerTurn: perTurn, Err: err}
		}
		*v.dst = n
	}
	if err := bounds.Validate(); err != nil {
		return piruntime.SubAgentBounds{}, &InvalidPiSubAgentBoundsError{AtOnce: atOnce, PerTurn: perTurn, Err: err}
	}
	return bounds, nil
}

// parseSandboxDeadline reads raw, NARVI_SANDBOX_DEADLINE's value, as an
// RFC 3339 instant (Config.SandboxDeadline). An empty raw states no
// deadline. A value that does not parse states none either, and is
// returned as malformed so the caller can say so; it is never an error.
func parseSandboxDeadline(raw string) (deadline *time.Time, malformed string) {
	if raw == "" {
		return nil, ""
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, raw
	}
	return &parsed, ""
}

// resolveSandboxID implements Config.SandboxID's own documented priority
// order: envValue (NARVI_SANDBOX_ID), if explicitly non-empty, always
// wins over sessionConfig -- but a non-empty, DISAGREEING pair of the two
// is a fail-fast *SandboxIDMismatchError, never a silent preference.
// Otherwise, sessionConfig's own SandboxId is used when sessionConfig is
// present; otherwise defaultSandboxID.
func resolveSandboxID(envValue string, sessionConfig *sessionconfig.SessionConfig) (string, error) {
	if envValue != "" && sessionConfig != nil && sessionConfig.SandboxId != "" && sessionConfig.SandboxId != envValue {
		return "", &SandboxIDMismatchError{
			EnvValue:           envValue,
			SessionConfigValue: sessionConfig.SandboxId,
		}
	}

	if envValue != "" {
		return envValue, nil
	}

	if sessionConfig != nil {
		return sessionConfig.SandboxId, nil
	}

	return defaultSandboxID, nil
}

// loadSessionConfig reads and parses NARVI_SESSION_CONFIG when present,
// cross-checking its bootMode field against mode (the already-resolved
// NARVI_BOOT_MODE value). Returns (nil, nil) when the env var is unset --
// a fully valid, correct state (see Config.SessionConfig's own doc
// comment). A malformed JSON document is a wrapped, propagated error
// (fail-fast, matching every other Load() failure mode); a document
// missing a required SessionConfig field surfaces the generated
// UnmarshalJSON's own error UNWRAPPED and un-rehashed, per this Step's own
// scope (SessionConfig's generated json.Unmarshal already validates every
// required field is present).
func loadSessionConfig(mode sandboxboot.BootMode) (*sessionconfig.SessionConfig, error) {
	raw := os.Getenv(SessionConfigEnvVar)
	if raw == "" {
		return nil, nil
	}

	var sc sessionconfig.SessionConfig
	if err := json.Unmarshal([]byte(raw), &sc); err != nil {
		return nil, fmt.Errorf("boot: %s: %w", SessionConfigEnvVar, err)
	}

	if string(sc.BootMode) != string(mode) {
		return nil, &ModeMismatchError{
			EnvValue:           string(mode),
			SessionConfigValue: string(sc.BootMode),
		}
	}

	return &sc, nil
}
