package opencodelive

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/adapters/outbound/opencode"
	"github.com/narvidev/narvi/internal/adapters/outbound/treeexport"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/evalbench"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/opencodeproc"
	"github.com/narvidev/narvi/internal/sandboxagent/reviewtools"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// KeyEnv names the variable the executor reads each provider's key from,
// in its own environment: the live workflow's secrets (docs/DECISIONS.md,
// named once for pi-live and the live run). Each reaches OpenCode's
// process only, under the variable OpenCode reads
// (providercredential.EnvVarNames).
var KeyEnv = map[providercredential.Provider]string{
	providercredential.ProviderAnthropic: "LIVE_ANTHROPIC_API_KEY",
	providercredential.ProviderOpenAI:    "LIVE_OPENAI_API_KEY",
}

// disableSwitches are the OpenCode switches every case runs with: no
// share link, no model catalogue fetch (prices come from the pinned
// binary's own snapshot), no self-update, no language-server download,
// no default plugin.
var disableSwitches = []string{
	"OPENCODE_DISABLE_AUTOUPDATE=1",
	"OPENCODE_DISABLE_DEFAULT_PLUGINS=1",
	"OPENCODE_DISABLE_LSP_DOWNLOAD=1",
	"OPENCODE_DISABLE_MODELS_FETCH=1",
	"OPENCODE_DISABLE_SHARE=1",
}

// runtimeConfigNames are the entries of a tree's root OpenCode reads as
// its own configuration, which would merge over the overlay: a case
// whose head holds one is not run (evalbench.ErrRuntimeConfig).
var runtimeConfigNames = []string{"opencode.json", "opencode.jsonc", ".opencode"}

// runtime is what a case's review runs on: OpenCode, booted for the case
// (*opencode.Adapter over `opencode serve`).
type runtime interface {
	StartTurn(ctx context.Context, cmd sandboxws.Prompt, sink ports.EventSink, onConversationID ports.ConversationIDReporter) (string, error)
	Stop(ctx context.Context, cmd sandboxws.Stop) error
	Agents(ctx context.Context) ([]opencode.AgentInfo, error)
	MCPServers(ctx context.Context) (map[string]opencode.MCPServerStatus, error)
	Paths(ctx context.Context) (opencode.RuntimePaths, error)
}

// bootFunc starts the runtime for one case from runDir, an empty
// directory outside the case's tree, with workspace as its project and
// exactly env, and returns it, the version it reports and the function
// that stops it and everything it started.
type bootFunc func(ctx context.Context, runDir, workspace string, env []string) (rt runtime, version string, stop func(), err error)

// sessionTitle is the title every case's session is created with, so
// OpenCode never calls a model to write one: that call would report no
// step, and the meter would never see it.
const sessionTitle = "Narvi review bench case"

// Executor runs a review case live on OpenCode, read-only (the
// evalbench.Executor for runtime opencode). Per case it exports the
// head's tree, writes the overlay, boots `opencode serve` with the keys
// and nothing else of the job's environment, proves the read-only
// profile on the running binary, sends production's review prompt with
// the recorder's credentials, charges every step to the run's meter,
// collects the passes, and stops and deletes everything it started.
type Executor struct {
	repoDir  string
	timeouts platform.Timeouts
	keys     map[providercredential.Provider]string
	path     string
	boot     bootFunc
	lookPath func() (string, error)
	// export and diff read a case's commits (treeexport.Export,
	// treeexport.Diff); initRoot makes the exported tree its project's
	// root (treeexport.InitProjectRoot).
	export   func(ctx context.Context, repoDir, commit, dest string) error
	diff     func(ctx context.Context, repoDir, base, head string) (string, error)
	initRoot func(ctx context.Context, dir string) error

	// mu guards what Preflight learns from the target: the small model
	// and the runtime version a case's runtime must report.
	mu             sync.Mutex
	smallModel     string
	runtimeVersion string
}

var _ evalbench.Executor = (*Executor)(nil)

// New is the executor for the repository at repoDir, which holds every
// case's commits. getenv reads the executor's own environment: each
// provider's key (KeyEnv) and PATH, the one other variable the runtime
// gets, to find itself, the Node it runs on and the tools it calls.
func New(repoDir string, timeouts platform.Timeouts, getenv func(string) string) *Executor {
	e := &Executor{
		repoDir:  repoDir,
		timeouts: timeouts,
		keys:     map[providercredential.Provider]string{},
		path:     getenv("PATH"),
		lookPath: opencodeproc.LookPath,
		export:   treeexport.Export,
		diff:     treeexport.Diff,
		initRoot: treeexport.InitProjectRoot,
	}
	for p, name := range KeyEnv {
		if v := getenv(name); v != "" {
			e.keys[p] = v
		}
	}
	e.boot = e.bootOpenCode
	return e
}

// Runtime implements evalbench.Executor.
func (e *Executor) Runtime() string { return string(agentruntime.OpenCode) }

// Preflight refuses a run this executor cannot carry out, before any
// model call: a target on another runtime or another OpenCode version
// than this build pins (the binary CI installs), a model the pinned
// catalogue does not price, a model of a provider it holds no key for,
// and no runtime binary on PATH.
func (e *Executor) Preflight(cur evalbench.CurrentValues) error {
	if cur.Stamp.RuntimeName != e.Runtime() {
		return fmt.Errorf("opencodelive: the target runs %s, not %s", cur.Stamp.RuntimeName, e.Runtime())
	}
	if pinned := platform.DefaultOpenCodeRuntimeVersion(); cur.Stamp.RuntimeVersion != pinned {
		return fmt.Errorf("opencodelive: the target names OpenCode %s; this build runs %s", cur.Stamp.RuntimeVersion, pinned)
	}
	if err := evalbench.RequirePricedTarget(cur); err != nil {
		return err
	}
	for _, model := range []string{cur.Stamp.LightModel, cur.Stamp.DeepModel, cur.Stamp.CounterReviewerModel} {
		if model == evalbench.NoCounterReviewer {
			continue
		}
		provider, _, _ := strings.Cut(model, "/")
		name, known := KeyEnv[providercredential.Provider(provider)]
		switch {
		case !known:
			return fmt.Errorf("opencodelive: the target names %s, and a live run holds no key for provider %q", model, provider)
		case e.keys[providercredential.Provider(provider)] == "":
			return fmt.Errorf("opencodelive: the target names %s, and %s is not set", model, name)
		}
	}
	if _, err := e.lookPath(); err != nil {
		return fmt.Errorf("opencodelive: no OpenCode binary on PATH: %w", err)
	}
	// OpenCode's glob, grep and list run ripgrep, which it downloads from
	// its release host when the runtime's PATH holds none.
	if findExecutable(cleanPath(e.path, ""), "rg") == "" {
		return errors.New("opencodelive: no ripgrep (rg) on the runtime's PATH; OpenCode would download it, so a live run does not start")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.smallModel, e.runtimeVersion = cur.Stamp.LightModel, cur.Stamp.RuntimeVersion
	return nil
}

// Secrets implements evalbench.Executor: the provider keys, which reach
// OpenCode's process and nothing else, and which no output may hold.
func (e *Executor) Secrets() [][]byte {
	providers := make([]string, 0, len(e.keys))
	for p := range e.keys {
		providers = append(providers, string(p))
	}
	sort.Strings(providers)
	out := make([][]byte, 0, len(providers))
	for _, p := range providers {
		out = append(out, []byte(e.keys[providercredential.Provider(p)]))
	}
	return out
}

// registryEnv are the variables the runtime's package manager reads its
// registry from. OpenCode installs its plugin package into its
// configuration directory at every start, which an isolated HOME makes
// empty each case; pointed at the recorder's loopback refusal, the
// install fails at once and reaches no package registry.
var registryEnv = []string{"BUN_CONFIG_REGISTRY", "NPM_CONFIG_REGISTRY", "npm_config_registry"}

// gitEnv is how every git the runtime runs reads its configuration: no
// system file, an empty global one. The workspace is a repository's
// root, and OpenCode may run git there; a filter the runner's own git
// configuration names must never run on a case's tree.
var gitEnv = []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}

// caseEnv is the whole environment OpenCode runs a case with: PATH (its
// absolute entries outside the case's scratch directory, cleanPath), an
// isolated HOME and XDG directories under the scratch directory, TMPDIR
// there too, the five OPENCODE_DISABLE_* switches, git's configuration
// (gitEnv), the package registry
// pointed at registry (registryEnv), and each key under the variable
// OpenCode reads. Nothing else from the job's environment reaches it: no
// GITHUB_TOKEN, no LIVE_* name.
func caseEnv(path, scratch, home, tmp, registry string, keys map[providercredential.Provider]string) []string {
	env := []string{
		"HOME=" + home,
		"PATH=" + cleanPath(path, scratch),
		"TMPDIR=" + tmp,
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
	}
	env = append(env, disableSwitches...)
	env = append(env, gitEnv...)
	for _, name := range registryEnv {
		env = append(env, name+"="+registry)
	}
	for p, key := range keys {
		for _, name := range providercredential.EnvVarNames(p) {
			env = append(env, name+"="+key)
		}
	}
	sort.Strings(env)
	return env
}

// cleanPath keeps the entries of path that are absolute and outside
// scratch, in order. A relative or empty entry resolves against the
// runtime's working directory, the case's tree, whose files keep their
// executable bit: a tree's own `rg` must never run in place of the
// system's, with the keys in its environment.
func cleanPath(path, scratch string) string {
	var keep []string
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) || scratch != "" && (dir == scratch || strings.HasPrefix(dir, strings.TrimSuffix(scratch, "/")+"/")) {
			continue
		}
		keep = append(keep, dir)
	}
	return strings.Join(keep, string(filepath.ListSeparator))
}

// findExecutable returns the first executable regular file named name in
// the directories of path, as a lookup by name on that PATH finds it; ""
// when there is none.
func findExecutable(path, name string) string {
	for _, dir := range filepath.SplitList(path) {
		full := filepath.Join(dir, name)
		if info, err := os.Stat(full); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return full
		}
	}
	return ""
}

// Execute implements evalbench.Executor.
func (e *Executor) Execute(ctx context.Context, item evalbench.LiveItem, meter evalbench.StepMeter) (exec evalbench.Execution, err error) {
	scratch, err := os.MkdirTemp("", "narvi-eval-live-")
	if err != nil {
		return evalbench.Execution{}, fmt.Errorf("opencodelive: create the case's scratch directory: %w", err)
	}
	defer func() {
		if rmErr := removeAll(scratch); rmErr != nil {
			err = errors.Join(err, rmErr)
		}
	}()
	workspace := filepath.Join(scratch, "workspace")
	if err := e.export(ctx, e.repoDir, item.Case.Head, workspace); err != nil {
		return evalbench.Execution{}, err
	}
	if name := runtimeConfigIn(workspace); name != "" {
		return evalbench.Execution{}, fmt.Errorf("%w: its tree holds %s", evalbench.ErrRuntimeConfig, name)
	}
	diff, err := e.diff(ctx, e.repoDir, item.Case.Base, item.Case.Head)
	if err != nil {
		return evalbench.Execution{}, err
	}
	return e.review(ctx, scratch, workspace, item, diff, meter)
}

// runtimeConfigIn names the first entry of runtimeConfigNames the tree at
// dir holds, "" when none.
func runtimeConfigIn(dir string) string {
	for _, name := range runtimeConfigNames {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			return name
		}
	}
	return ""
}

// caseIDs are a case's credentials for the recorder, fresh and random.
type caseIDs struct {
	sessionID, bearer, dispatchMessageID string
	gen                                  int
}

func newCaseIDs() (caseIDs, error) {
	var ids caseIDs
	for _, p := range []*string{&ids.sessionID, &ids.bearer, &ids.dispatchMessageID} {
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			return caseIDs{}, fmt.Errorf("opencodelive: %w", err)
		}
		*p = hex.EncodeToString(b)
	}
	ids.gen = 1
	return ids, nil
}

// caseRun is one case's loopback servers and runtime, up and checked.
type caseRun struct {
	ids        caseIDs
	cfg        *sessionconfig.SessionConfig
	budgetURL  string
	collector  *collector
	recorder   *recorder
	rt         runtime
	stop       func()
	serveGroup *errgroup.Group
	servers    []*http.Server
}

// start brings a case up: the recorder and the tool server on loopback,
// the overlay in workspace, the runtime booted with the case's
// environment, its version and its read-only profile checked. On error,
// everything it started is stopped.
func (e *Executor) start(ctx context.Context, scratch, workspace string, item evalbench.LiveItem, meter evalbench.StepMeter) (cr *caseRun, err error) {
	e.mu.Lock()
	smallModel, version := e.smallModel, e.runtimeVersion
	e.mu.Unlock()
	ids, err := newCaseIDs()
	if err != nil {
		return nil, err
	}
	cr = &caseRun{ids: ids, collector: newCollector(meter)}
	defer func() {
		if err != nil {
			cr.close(e.timeouts)
		}
	}()
	if err := e.initRoot(ctx, workspace); err != nil {
		return cr, err
	}

	recLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return cr, fmt.Errorf("opencodelive: listen for the recorder: %w", err)
	}
	toolLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = recLn.Close()
		return cr, fmt.Errorf("opencodelive: listen for the request tool: %w", err)
	}
	cr.cfg = &sessionconfig.SessionConfig{
		ControlPlaneWsUrl: "ws://" + recLn.Addr().String() + "/sessions/" + ids.sessionID + "/ws?type=sandbox",
		SessionId:         ids.sessionID,
		SandboxToken:      ids.bearer,
		Gen:               ids.gen,
	}
	verdictRaw, err := reviewtools.ReviewVerdictToolURL(cr.cfg.ControlPlaneWsUrl, ids.sessionID)
	if err != nil {
		_, _ = recLn.Close(), toolLn.Close()
		return cr, err
	}
	verdictURL, err := url.Parse(verdictRaw)
	if err != nil {
		_, _ = recLn.Close(), toolLn.Close()
		return cr, err
	}
	cr.budgetURL = "http://" + recLn.Addr().String() + budgetPath
	budgetURL, _ := url.Parse(cr.budgetURL)
	cr.recorder = &recorder{verdictPath: verdictURL.Path, bearer: ids.bearer, dispatchMessageID: ids.dispatchMessageID,
		gen: ids.gen, depth: item.Depth, spent: cr.collector.spent}
	tool := &requestTool{verdictURL: verdictURL, budgetURL: budgetURL, recorder: cr.recorder.handler()}

	g, gctx := errgroup.WithContext(ctx)
	cr.serveGroup = g
	for _, s := range []struct {
		ln net.Listener
		h  http.Handler
	}{{recLn, cr.recorder.handler()}, {toolLn, tool.handler()}} {
		srv := &http.Server{Handler: s.h, ReadHeaderTimeout: e.timeouts.ReviewCostBudgetServerReadHeaderTimeout,
			BaseContext: func(net.Listener) context.Context { return gctx }}
		cr.servers = append(cr.servers, srv)
		ln := s.ln
		g.Go(func() error {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		})
	}

	counter := item.CounterReviewer
	if counter == evalbench.NoCounterReviewer {
		counter = ""
	}
	overlay, err := Overlay(counter, smallModel, "http://"+toolLn.Addr().String()+"/mcp")
	if err != nil {
		return cr, err
	}
	if err := os.WriteFile(filepath.Join(workspace, "opencode.json"), overlay, 0o644); err != nil {
		return cr, fmt.Errorf("opencodelive: write the overlay: %w", err)
	}
	home, tmp, runDir := filepath.Join(scratch, "home"), filepath.Join(scratch, "tmp"), filepath.Join(scratch, "run")
	for _, d := range []string{home, tmp, runDir} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return cr, fmt.Errorf("opencodelive: %w", err)
		}
	}
	rt, got, stop, err := e.boot(ctx, runDir, workspace, caseEnv(e.path, scratch, home, tmp, "http://"+recLn.Addr().String()+registryPath, e.keys))
	if err != nil {
		return cr, fmt.Errorf("opencodelive: boot OpenCode: %w", err)
	}
	cr.rt, cr.stop = rt, stop
	if got != version {
		return cr, fmt.Errorf("opencodelive: the runtime reports version %q; the target names %s", got, version)
	}
	if err := e.checkProfile(ctx, rt, scratch, workspace); err != nil {
		return cr, err
	}
	return cr, nil
}

// checkProfile reads the running runtime's agents, MCP servers and
// paths, and refuses it unless CheckProfile accepts them. The MCP server
// connects as the runtime starts; a status other than connected or
// failed is read again until the readiness timeout.
func (e *Executor) checkProfile(ctx context.Context, rt runtime, scratch, workspace string) error {
	agents, err := rt.Agents(ctx)
	if err != nil {
		return fmt.Errorf("opencodelive: read the runtime's agents: %w", err)
	}
	paths, err := rt.Paths(ctx)
	if err != nil {
		return fmt.Errorf("opencodelive: read the runtime's paths: %w", err)
	}
	readyCtx, cancel := context.WithTimeout(ctx, e.timeouts.OpenCodeReadinessTimeout)
	defer cancel()
	for {
		servers, err := rt.MCPServers(readyCtx)
		if err != nil {
			return fmt.Errorf("opencodelive: read the runtime's MCP servers: %w", err)
		}
		st, ok := servers[MCPServerName]
		if ok && (st.Status == "connected" || st.Status == "failed") || len(servers) > 1 {
			return CheckProfile(agents, servers, paths, scratch, workspace)
		}
		if err := sleep(readyCtx, e.timeouts.OpenCodeReadinessPollInterval); err != nil {
			return CheckProfile(agents, servers, paths, scratch, workspace)
		}
	}
}

// close stops the case's runtime and its loopback servers and waits for
// them.
func (cr *caseRun) close(t platform.Timeouts) {
	if cr.stop != nil {
		cr.stop()
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), t.SupervisorShutdownTimeout)
	defer cancel()
	for _, srv := range cr.servers {
		if err := srv.Shutdown(shutdownCtx); err != nil {
			_ = srv.Close()
		}
	}
	if cr.serveGroup != nil {
		_ = cr.serveGroup.Wait()
	}
}

// review runs the case's turn (runTurn): production's prompt for the
// case, its placeholders filled with the recorder's values, sent with the
// item's model and effort. It returns what the reviewer posted and the
// passes once the turn has ended and everything is stopped.
func (e *Executor) review(ctx context.Context, scratch, workspace string, item evalbench.LiveItem, diff string, meter evalbench.StepMeter) (evalbench.Execution, error) {
	cr, err := e.start(ctx, scratch, workspace, item, meter)
	if err != nil {
		return evalbench.Execution{}, err
	}
	defer cr.close(e.timeouts)

	text := evalbench.ReviewPrompt(evalbench.CaseReviewContext(item.Case, diff), item.Depth)
	text = reviewtools.RenderVerdictToolPromptText(text, cr.cfg, cr.ids.dispatchMessageID)
	text = reviewtools.RenderReviewCostBudgetToolPromptText(text, cr.budgetURL)
	model, effort := item.Model, item.Effort
	prompt := sandboxws.Prompt{Type: "prompt", MessageId: cr.ids.dispatchMessageID, SessionId: cr.ids.sessionID, Gen: cr.ids.gen,
		Text: text, Model: &model, Effort: &effort}

	turnErr := e.runTurn(ctx, cr, prompt)
	exec := evalbench.Execution{Verdict: cr.recorder.payload(), Passes: cr.collector.passes(), Started: cr.collector.started()}
	if turnErr != nil {
		return exec, fmt.Errorf("opencodelive: the turn: %w", turnErr)
	}
	return exec, nil
}

// runTurn runs prompt as the case's turn and returns once it has ended.
// A turn does not start once ctx has ended, and one whose session is
// resolved after ctx ended is cut before its prompt is sent: the runtime
// can only be told to stop once it holds a session. When ctx ends during
// the turn, the runtime is told to stop and the turn gets
// EvalLiveStopDrain to end, under a context of its own so the steps it
// reports as it stops still reach the meter; past that bound it is cut.
// The returned error is the turn's own; one that follows ctx's end is
// not the bench's failure.
func (e *Executor) runTurn(ctx context.Context, cr *caseRun, prompt sandboxws.Prompt) error {
	if ctx.Err() != nil {
		return nil
	}
	turnCtx, cancelTurn := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelTurn()
	onSession := func(string) {
		if ctx.Err() != nil {
			cancelTurn()
		}
	}
	turnDone := make(chan struct{})
	var turnErr error
	g, gctx := errgroup.WithContext(turnCtx)
	g.Go(func() error {
		defer close(turnDone)
		_, turnErr = cr.rt.StartTurn(gctx, prompt, cr.collector.sink, onSession)
		return nil
	})
	g.Go(func() error {
		select {
		case <-turnDone:
			return nil
		case <-ctx.Done():
		}
		drainCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), e.timeouts.EvalLiveStopDrain)
		defer cancel()
		_ = cr.rt.Stop(drainCtx, sandboxws.Stop{Type: "stop", MessageId: cr.ids.dispatchMessageID, SessionId: cr.ids.sessionID, Gen: cr.ids.gen})
		select {
		case <-turnDone:
		case <-drainCtx.Done():
			cancelTurn()
		}
		return nil
	})
	_ = g.Wait()
	if ctx.Err() != nil {
		return nil
	}
	return turnErr
}

// sleep waits d, or until ctx ends.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// removeAll deletes dir and everything under it, first giving the owner
// write access to every directory: the runtime may leave read-only files
// in its caches.
func removeAll(dir string) error {
	if err := os.RemoveAll(dir); err == nil {
		return nil
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("opencodelive: delete the case's scratch directory: %w", err)
	}
	return nil
}

// bootOpenCode starts `opencode serve` in runDir with exactly env, and
// connects the adapter to it with workspace as the project every request
// names: the runtime reads nothing from the case's tree at start (a
// standalone Bun binary may load a .env or a bunfig.toml from its working
// directory), and every session is created with sessionTitle.
func (e *Executor) bootOpenCode(ctx context.Context, runDir, workspace string, env []string) (runtime, string, func(), error) {
	sup := supervisor.New()
	stopProcess := func() {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), e.timeouts.SupervisorShutdownTimeout)
		defer cancel()
		_ = sup.StopAll(stopCtx, e.timeouts.ProcessStopGracePeriod)
	}
	stderr := &tailBuffer{}
	res, err := opencodeproc.SpawnWithEnv(ctx, sup, runDir, env, stderr, e.timeouts.OpenCodeReadinessTimeout, e.timeouts.OpenCodeReadinessPollInterval)
	if err != nil {
		stopProcess()
		if tail := stderr.String(); tail != "" {
			return nil, "", nil, fmt.Errorf("%w; its standard error ends: %s", err, tail)
		}
		return nil, "", nil, err
	}
	a := opencode.NewWithOptions(res.BaseURL, e.timeouts.SSEInactivityTimeout, e.timeouts.OpenCodeSSEReconnectInterval, e.timeouts.OpenCodeRequestTimeout,
		e.timeouts.OpenCodeSummarizeTimeout, e.timeouts.OpenCodeTransientRetryBackoff, res.Version, "",
		opencode.Options{Directory: workspace, SessionTitle: sessionTitle})
	return a, res.Version, func() { a.Close(); stopProcess() }, nil
}

// tailBuffer keeps the last maxTail bytes written to it; the process's
// standard error is copied into it from the process's own goroutine.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

const maxTail = 2048

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > maxTail {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-maxTail:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(string(b.buf))
}
