// Package githarden supplies the flags and the environment every git
// command sandbox-agent runs as itself, root in production, must carry.
//
// Those commands are the network ones, and they run on a repository of
// sandbox-agent's own (Store, technical plan §30.5): bare, outside the
// workspace, its configuration written by sandbox-agent alone, so nothing
// they read was ever written by the runtime. The runtime owns its own
// repositories, each one's .git included, and every git command that opens
// one of them runs as the runtime (internal/sandboxagent/gitdir.Runtime).
// That separation is the guarantee. The flags here are defense in depth
// behind it, kept because they cost nothing: were a command of
// sandbox-agent's ever to read a configuration it did not write, no hook,
// credential helper, pager, proxy or transport that configuration names
// would run or be used.
//
// hardeningFlags remains the ONE list every hardened invocation shares,
// never duplicated per call site -- nothing sandbox-agent does with git
// ever wants a repository-authored hook or a repository-authored
// configuration value; those exist for humans working in their own
// checkouts.
package githarden

import (
	"os"
	"strings"
)

// noHooksPath points git at a location that holds no hooks and cannot be
// made to hold any. /dev/null is not a directory, so every hook lookup
// under it simply finds nothing -- no directory to create, no directory
// anyone could later write into, and no ordering question about who
// created it first.
const noHooksPath = "/dev/null"

// hardeningFlags is the ONE list, used by every entry point below.
//
// It was two lists, and that is a defect waiting to happen: a key added
// to one and forgotten in the other leaves a live hole reachable through
// whichever call site was missed. The phase audit found credential.helper
// missing from both, which is the cheaper version of the same mistake.
//
// Every entry names a git config key that makes git run a command, or
// redirects the one transport git may use, and that a repository's own
// configuration can set. The list is not complete for all time: git adds
// config keys, and a filter or merge driver has no fixed key an
// enumeration could cover. Those classes are closed by where the command
// runs (this package's own doc comment), not by a flag.
func hardeningFlags() []string {
	return []string{
		// A repository-authored hook must never execute as this process.
		// Kept as defense in depth: the store has no hooks directory, and
		// its own configuration names the same path.
		"-c", "core.hooksPath=" + noHooksPath,

		// credential.helper is the most dangerous of these, and it was
		// missed until the phase audit. It names a command git runs, AND
		// git hands that command the credential over its own protocol --
		// so a value planted in a configuration git reads both executes as
		// this process and exfiltrates the SCM token in one step.
		//
		// The empty value is load-bearing and is not a stylistic reset:
		// credential.helper is MULTI-VALUED, so adding Narvi's own helper
		// without this would APPEND it to whatever the repository already
		// configured rather than replacing it. An empty value discards
		// every earlier helper, which is git's own documented behaviour.
		// The caller's own -c credential.helper=... then lands after this
		// one and is the only survivor.
		"-c", "credential.helper=",

		// core.sshCommand names the program git runs for every ssh
		// transport operation.
		"-c", "core.sshCommand=",

		// diff.external replaces git's own diff with a named command.
		"-c", "diff.external=",

		// core.pager runs a command over git's output. cat, not empty: an
		// empty pager makes git fall back to its built-in default rather
		// than disabling paging.
		"-c", "core.pager=cat",

		// core.fsmonitor names a command git runs on ordinary operations.
		"-c", "core.fsmonitor=",

		// A fetch recurses into the submodules of its work tree by
		// default ("on-demand"), running git again in each submodule's
		// own repository, which the runtime owns; a push does when
		// submodule.recurse is set. Nothing sandbox-agent fetches or
		// pushes is ever a submodule's. Set on the command line, these
		// two keys turn recursion off whatever a config file says, and a
		// fetch with recursion off never reads a .gitmodules entry's own
		// fetchRecurseSubmodules at all (verified against real git:
		// TestArgs_FetchNeverRecursesIntoSubmodules).
		"-c", "fetch.recurseSubmodules=false",
		"-c", "submodule.recurse=false",

		// -- transport class: which underlying connection mechanism git
		// uses to reach a remote at all.
		//
		// This used to be closed by protocol.<name>.allow ALONE, enumerated
		// one fixed name at a time (https/http/file/git/ssh/ext). That
		// enumeration is NOT this class's actual guarantee any more, and a
		// two-round adversarial audit is why: git also supports an
		// ARBITRARY remote helper named "<anything>::" (git-remote-<name>,
		// resolved from PATH at run time) plus ftp/ftps (git ships
		// git-remote-ftp(s) by default) -- neither has a name this list can
		// enumerate in advance, because the attacker chooses the name.
		// Verified directly: a .git/config naming remote
		// "foo::whatever", with "protocol.foo.allow=always" and an
		// "alias.remote-foo" shell-out planted alongside it, EXECUTES that
		// alias under every -c flag this list used to rely on alone --
		// there is no "protocol.foo.allow=never" to add, because "foo" is
		// not a name anyone enumerated ahead of time. Same story for a
		// planted "protocol.ftp.allow=always": git-remote-ftp reaches the
		// network under the same enumerated flags.
		//
		// What actually closes this now is GIT_ALLOW_PROTOCOL (see Env,
		// below) set in the SPAWNED PROCESS'S OWN ENVIRONMENT, never in
		// .git/config: it is a positive allowlist of transport names git
		// will ever consider at all, and unlike every -c/config-sourced
		// key in this file, no repository-level config can widen it back
		// open -- a repository can set "protocol.foo.allow=always" all it
		// wants; git still refuses "foo" outright if GIT_ALLOW_PROTOCOL
		// does not name it, before ever consulting protocol.allow or any
		// per-name policy. Verified directly: the exact "foo::" alias RCE
		// above, and the exact ftp reachability above, both stop
		// ("transport 'foo' not allowed" / "transport 'ftp' not allowed")
		// the moment GIT_ALLOW_PROTOCOL=https is added to the child's
		// environment -- with no other change.
		//
		// The -c protocol.<name>.allow flags below are KEPT, not replaced:
		// defense in depth for the fixed, enumerable names that DO have
		// one (https/http/file/git/ssh/ext/ftp/ftps), consistent with
		// every other key in hardeningFlags. But the guarantee this class
		// now rests on is GIT_ALLOW_PROTOCOL, precisely because it is the
		// one mechanism here that does not depend on the attacker's
		// namespace already being known.
		//
		// sandbox-agent only ever legitimately speaks https:
		// reposource.ValidateRepoURL (internal/domain/reposource) accepts
		// nothing but an absolute "https://" URL, with a non-empty host,
		// at session-config time -- every other scheme (including a bare
		// local path, "ssh://", "git://", "ext::", "http://", "ftp://",
		// or an arbitrary "<name>::" helper) is rejected before it ever
		// reaches a git subprocess. This allowlist is not a guess at what
		// SHOULD be permitted after that; it is exactly, and only, what
		// this codebase's own clone/fetch/push/ls-remote call sites
		// already use -- and exactly what GIT_ALLOW_PROTOCOL's own single
		// value (AllowedProtocol, "https") states again, in the one place
		// a repository-owned config can never reach.
		//
		// protocol.allow alone is NOT sufficient: it is a DEFAULT policy
		// for protocols with no policy of their own name
		// (protocol.<name>.allow), so a repository-authored
		// "protocol.ssh.allow = always" in the .git/config git reads
		// outranks a command-line "-c protocol.allow=never" entirely --
		// verified directly against real git: the general fallback does
		// NOT override a specific per-protocol policy set anywhere else.
		// Every dangerous protocol WITH A FIXED NAME is therefore still
		// named here explicitly, so the SAME key the runtime could set is
		// the one this list resets on the command line, which command-line
		// -c always wins for (verified: an explicit
		// "-c protocol.file.allow=never" DOES override a
		// repository-configured "protocol.file.allow=always").
		"-c", "protocol.allow=never",
		"-c", "protocol.https.allow=always",
		"-c", "protocol.http.allow=never",
		"-c", "protocol.file.allow=never",
		"-c", "protocol.git.allow=never",
		"-c", "protocol.ssh.allow=never",
		"-c", "protocol.ext.allow=never",
		"-c", "protocol.ftp.allow=never",
		"-c", "protocol.ftps.allow=never",

		// core.gitProxy names a command git runs (as "command host port")
		// instead of connecting directly, but ONLY for the "git://" protocol
		// -- already denied above by protocol.git.allow=never, which is what
		// ACTUALLY closes this key: verified directly against real git that
		// "-c core.gitProxy=none" (or an empty value) does NOT, on its own,
		// override a repository-configured core.gitProxy. Unlike
		// credential.helper, whose empty value is documented to discard
		// every earlier entry, core.gitProxy is multi-valued with "first
		// match wins" semantics and no reset behaviour of its own -- a
		// file-sourced entry is consulted before anything the command line
		// adds, so it wins regardless of what a later "-c core.gitProxy=..."
		// says. Set anyway, harmlessly, as declared intent and defense in
		// depth for the (today nonexistent) case where no repository-level
		// value is present at all: "none" is git's own documented value for
		// "use no proxy", applied with no trailing "for <domain>" so it
		// matches every host git might ever try it against.
		"-c", "core.gitProxy=none",

		// http.proxy reroutes the one transport still permitted (https)
		// through a proxy of the repository's choosing -- a
		// redirection/exfiltration primitive for the surviving transport,
		// not a command by itself.
		//
		// This does NOT "force a direct connection", and an earlier
		// version of this comment claimed it did -- verified directly
		// against real git that the claim was false. http.proxy is a
		// urlmatch-scored config family: http.<url>.proxy and
		// remote.<name>.proxy are BOTH more specific than the general
		// http.proxy this line resets, and git prefers the most specific
		// match regardless of which config SOURCE it came from. A
		// repository-authored "http.<the-exact-clone-url>.proxy" or
		// "remote.origin.proxy" therefore still wins over this reset alone
		// -- confirmed by routing a real fetch, with only this flag
		// applied, through a proxy address nothing was listening on: the
		// fetch failed via the proxy, not via a direct connection.
		//
		// remote.<name>.proxy is closed here for the one remote name every
		// call site in this codebase uses, "origin": the store configures
		// no other (gitdir.EnsureStore), and git-clone(1) names a fresh
		// clone's remote so. This is a literal, non-urlmatch config key, so
		// a command-line -c unconditionally wins the same way
		// protocol.file.allow does above -- verified directly:
		// "-c remote.origin.proxy=" DOES override a repository-configured
		// "remote.origin.proxy" pointed at an address nothing listens on,
		// and it covers every command that contacts origin by name (the
		// fetches, ls-remote, a push to origin), whatever url
		// remote.origin.url resolves to
		// (TestTransportClass_RemoteOriginProxyClosesRewrittenURL).
		//
		// A command that contacts a url of its own command line instead --
		// gitclone.probeRemoteHead's bare clone, a push to a remote only the
		// runtime configured or to the control plane's push endpoint
		// (cmd/sandbox-agent's pushOneRepo) -- adds RepoURLProxyArg, below,
		// for that exact url: http.<url>.proxy is not covered by this list.
		"-c", "http.proxy=",
		"-c", "remote.origin.proxy=",
	}
}

// git-lfs is itself implemented as a content filter, and
// deploy/sandbox-image/Dockerfile installs `git`, never `git-lfs`: a
// repository using LFS gets pointer files, not real blobs, from
// sandbox-agent's clone and sync. If git-lfs is ever added to the image,
// that will need its own deliberate decision, not a silent regression
// discovered later.

// ArgsForClone returns the hardening flags for a `git clone` invocation
// whose target directory does not exist yet, followed by rest (the
// caller's own top-level overrides, then its "clone" subcommand and its
// arguments, in full, e.g. ["-c", "credential.helper=...", "clone", "--",
// url, dir]) -- dir itself is one of rest's own trailing positionals, never
// a parameter of this function. A credential helper must be one of those
// top-level overrides, before "clone": as clone's own "-c" it is written
// into the new repository's config, which git reads before the command
// line, so hardeningFlags' empty "credential.helper=" reset discards it and
// a clone that needs a credential is never given one. Its one caller is
// gitclone.probeRemoteHead's bare clone, into a directory of
// sandbox-agent's own. Nothing else is added: a fresh `git clone` creates
// its own pristine repository, so there is no git-dir to point at and no
// "-C <dir>"/--git-dir/--work-tree to add at all. No safe.directory entry
// is added either: the clone's repository is owned by this process
// itself, so there is nothing dubious about its ownership.
func ArgsForClone(rest ...string) []string {
	return append(hardeningFlags(), rest...)
}

// AllowedProtocol is the one git transport scheme sandbox-agent's own git
// invocations are ever allowed to use, and the value every hardened git
// invocation's own GIT_ALLOW_PROTOCOL is set to (see Env, below).
// reposource.ValidateRepoURL enforces the SAME restriction at
// session-config time (an absolute "https://" URL only) -- this constant
// is the identical restriction re-stated at the one layer a
// runtime-owned .git/config can never reach.
const AllowedProtocol = "https"

// gitAllowProtocolEnv is the literal "NAME=VALUE" environment entry Env
// appends -- GIT_ALLOW_PROTOCOL is a colon-separated ALLOWLIST git
// consults before it ever opens a transport, checked by git itself, not
// by any config value: a repository can set
// "protocol.<anything>.allow=always" for a name of its own choosing (an
// arbitrary "<name>::" remote helper resolved from PATH, or ftp/ftps,
// which this package's own -c protocol.<name>.allow flags can only ever
// enumerate one FIXED name at a time), and GIT_ALLOW_PROTOCOL still
// refuses it -- verified directly (see githarden_test.go): a runtime-armed
// "foo::" remote helper with a shell-executing git alias, and a
// runtime-armed ftp:// remote, both stop cold the moment this is added to
// the child's own environment, with no other change.
const gitAllowProtocolEnv = "GIT_ALLOW_PROTOCOL=" + AllowedProtocol

// Env returns base with GIT_ALLOW_PROTOCOL set to AllowedProtocol,
// appended LAST so it wins over anything base already carries
// (exec.Cmd's own documented "last duplicate key wins" Env behavior). A
// nil base becomes this process's own os.Environ() first -- Spec.Env's
// own "nil means inherit everything" default cannot be preserved AND
// have one variable added to it at the same time (there is no way to ask
// exec.Cmd to "inherit, plus this one thing"; the only way to add one
// entry is to build the full slice), so every hardened git invocation
// that used to leave Spec.Env at its nil zero value now calls Env(nil)
// instead, and every one that already built an explicit slice (LC_ALL=C,
// supervisor.EnvWithout(...), ...) wraps it in Env(...) rather than
// appending the literal itself, so this is the one place the value can
// ever drift.
//
// This is not optional the way the -c protocol.<name>.allow flags in
// hardeningFlags are effectively optional defense-in-depth for a FIXED
// name: GIT_ALLOW_PROTOCOL is the actual guarantee for the class neither
// hardeningFlags nor any -c flag can enumerate in advance. See
// hardeningFlags' own "transport class" doc comment above for the
// verified "foo::"/ftp findings this closes that the -c flags alone do
// not.
func Env(base []string) []string {
	if base == nil {
		base = os.Environ()
	}
	return append(base, gitAllowProtocolEnv)
}

// LoopbackHTTPArgs and EnvAllowingLoopbackHTTP together allow plain http
// for one invocation, beside https: the push to a loopback control
// plane's own push endpoint (cmd/sandbox-agent's pushOneRepo, technical
// plan §30.4), which a local development control plane serves over
// ws:// and so over http. The args come after hardeningFlags' own
// "protocol.http.allow=never" (Store.Args appends them later, and the later -c
// wins), and the environment's GIT_ALLOW_PROTOCOL is appended after Env's.
// The caller has established that the URL is loopback; nothing else uses
// them, and every other invocation stays https only.
func LoopbackHTTPArgs() []string {
	return []string{"-c", "protocol.http.allow=always"}
}

// EnvAllowingLoopbackHTTP is Env with http allowed beside AllowedProtocol;
// see LoopbackHTTPArgs.
func EnvAllowingLoopbackHTTP(base []string) []string {
	return append(Env(base), "GIT_ALLOW_PROTOCOL="+AllowedProtocol+":http")
}

// Store names sandbox-agent's private repository for one session repo
// (technical plan §30.5): a bare repository under the git-dir
// root, written and read by sandbox-agent alone, which the runtime's uid
// cannot reach. Every network git command runs against it, never against
// the runtime's tree, and objects cross between the two only through
// internal/sandboxagent/gitdir.Transfer.
type Store struct {
	GitDir string
}

// Args returns git's arguments for a command against the store:
// --git-dir naming it, then hardeningFlags, then rest. The store's own
// config is sandbox-agent's, so the flags are defense in depth; they are
// still the one list every root git invocation carries. A caller passes
// what it would have passed anyway: git requires its -c options before the
// subcommand, so the flags come first.
func (s Store) Args(rest ...string) []string {
	args := append([]string{"--git-dir=" + s.GitDir}, hardeningFlags()...)
	return append(args, rest...)
}

// BridgeProtocol is the one transport the two ends of
// internal/sandboxagent/gitdir.Transfer may use: git's "fd" remote helper,
// which speaks git's protocol over file descriptors the caller hands it.
const BridgeProtocol = "fd"

// EnvBridge is Env with GIT_ALLOW_PROTOCOL replaced by BridgeProtocol
// alone, appended last so it wins (exec.Cmd keeps the last value of a
// duplicated key). A bridge command reaches no network: with https alone
// it fails ("transport 'fd' not allowed"), and with anything beside fd a
// runtime-written url.<x>.insteadOf could rewrite "fd::3" into another
// transport. GIT_ALLOW_PROTOCOL overrides every protocol.<name>.allow
// value, hardeningFlags' included.
func EnvBridge(base []string) []string {
	return append(Env(base), "GIT_ALLOW_PROTOCOL="+BridgeProtocol)
}

// RepoURLProxyArg returns the -c override that closes http.<repoURL>.proxy
// for the EXACT url this invocation will contact, or nil if repoURL is
// empty or unsafe to embed (see below) -- there is no fixed key
// hardeningFlags itself can carry for this, because the key's own name is
// the url, which varies per repo/call.
//
// http.<url>.proxy is urlmatch-scored: git prefers the MOST SPECIFIC
// matching entry, regardless of which config SOURCE (file vs command
// line) it came from, and a repository can set an entry at ANY
// specificity up to and including the exact request url. The exact
// request url is therefore the most specific match ANY entry can ever
// have for this request -- an attacker cannot register something MORE
// specific than the literal url git is about to use -- so a command-line
// entry for that SAME exact url is guaranteed to tie, at worst, any
// repository-authored entry, and verified directly: git resolves that tie
// in the command line's favor (a repository-set http.<the-exact-url>.
// proxy, "neutralised" by a command-line entry for that same exact url,
// stops routing through the planted address; a repository-set entry for
// a LESS specific prefix of the same url loses outright, as expected).
//
// repoURL must be the literal string this invocation's own command line
// contacts, so the two never diverge. A command that contacts a remote by
// name needs no such override: hardeningFlags' "remote.origin.proxy="
// covers it.
//
// A repoURL containing "=" is rejected (returns nil) rather than risking
// a corrupted override: git's own "-c key=value" parsing splits on the
// FIRST "=" in the whole argument, so a url containing one would split
// the intended http.<url>.proxy key itself in two, silently producing an
// inert, wrong config entry instead of the intended override.
// reposource.ValidateRepoURL does not forbid "=" (query strings are legal
// URL syntax), so this is checked here, defensively, rather than assumed
// impossible upstream.
func RepoURLProxyArg(repoURL string) []string {
	if repoURL == "" || strings.Contains(repoURL, "=") {
		return nil
	}
	return []string{"-c", "http." + repoURL + ".proxy="}
}
