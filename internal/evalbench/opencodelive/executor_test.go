package opencodelive

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/adapters/outbound/opencode"
	"github.com/narvidev/narvi/internal/adapters/outbound/treeexport"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/reviewcontext"
	"github.com/narvidev/narvi/internal/domain/evallive"
	"github.com/narvidev/narvi/internal/domain/evalscore"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/evalbench"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/reviewtools"
)

const (
	anthropicKey = "sk-ant-test-0123456789"
	openaiKey    = "sk-oai-test-0123456789"
	testDiff     = "diff --git a/a/b.go b/a/b.go\n--- a/a/b.go\n+++ b/a/b.go\n@@ -1 +1,2 @@\n package b\n+var X = 1\n"
)

var testCase = evalbench.Case{
	ID:     "case-one",
	Title:  "fix(b): set X",
	Base:   strings.Repeat("1", 40),
	Head:   strings.Repeat("2", 40),
	Triage: evalbench.Triage{ChangedPaths: []string{"a/b.go"}},
}

// charge is one step the fake meter was charged.
type charge struct {
	input, output int
	usd           *float64
}

// fakeMeter stands in for the run's meter: it records each charge and,
// at its stopAt-th, stops the run the way the frame does, cancelling the
// case before answering.
type fakeMeter struct {
	mu      sync.Mutex
	charges []charge
	stopAt  int
	cancel  context.CancelFunc
}

// count is how many steps were charged.
func (m *fakeMeter) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.charges)
}

func (m *fakeMeter) Charge(input, output int, usd *float64) evallive.Decision {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.charges = append(m.charges, charge{input, output, usd})
	if m.stopAt > 0 && len(m.charges) >= m.stopAt {
		m.cancel()
		return evallive.StopCeiling
	}
	return evallive.Continue
}

// standIn stands in for `opencode serve` and its adapter: it reports
// read-only agents (unless told otherwise) and its MCP servers as
// OpenCode would, by connecting to the one the overlay names and listing
// its tools, and runs a scripted turn.
type standIn struct {
	t       *testing.T
	agents  []opencode.AgentInfo
	paths   *opencode.RuntimePaths
	version string
	script  func(ctx context.Context, s *standIn, cmd sandboxws.Prompt, sink ports.EventSink) error

	mu        sync.Mutex
	workspace string
	env       []string
	files     []string
	gitRoot   bool
	overlay   map[string]any
	prompts   []sandboxws.Prompt
	stops     int
	stopped   bool
	session   *mcp.ClientSession
	stopOnce  sync.Once
	stopCh    chan struct{}
	// runDir is where the runtime was started; runDirEntries what it
	// held then.
	runDir        string
	runDirEntries int
	// afterCheck and beforeSession, when set, run once the profile check
	// has read the MCP servers and as a turn resolves its session.
	afterCheck    func()
	beforeSession func()
	turnCalls     int
}

func (s *standIn) boot(_ context.Context, runDir, workspace string, env []string) (runtime, string, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.workspace, s.env, s.runDir = workspace, env, runDir
	entries, _ := os.ReadDir(runDir)
	s.runDirEntries = len(entries)
	_ = filepath.WalkDir(workspace, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
		case d.IsDir() && d.Name() == ".git":
			s.gitRoot = true
			return filepath.SkipDir
		case !d.IsDir():
			rel, _ := filepath.Rel(workspace, p)
			s.files = append(s.files, filepath.ToSlash(rel))
		}
		return nil
	})
	if raw, err := os.ReadFile(filepath.Join(workspace, "opencode.json")); err == nil {
		_ = json.Unmarshal(raw, &s.overlay)
	}
	return s, s.version, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.stopped = true
		if s.session != nil {
			_ = s.session.Close()
		}
	}, nil
}

func (s *standIn) Agents(context.Context) ([]opencode.AgentInfo, error) {
	if s.agents != nil {
		return s.agents, nil
	}
	var out []opencode.AgentInfo
	for _, name := range []string{"build", "plan", "general", review.FactCheckAgentName} {
		out = append(out, opencode.AgentInfo{Name: name, Permission: readOnlyRulesIn(filepath.Dir(s.workspace))})
	}
	return out, nil
}

// Paths reports the workspace as the project's root, as OpenCode does
// for a workspace that is a repository's root, unless told otherwise.
func (s *standIn) Paths(context.Context) (opencode.RuntimePaths, error) {
	if s.paths != nil {
		return *s.paths, nil
	}
	return opencode.RuntimePaths{Directory: s.workspace, Worktree: s.workspace}, nil
}

// stopped returns a channel closed at the first Stop.
func (s *standIn) stopSignal() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopCh == nil {
		s.stopCh = make(chan struct{})
	}
	return s.stopCh
}

// mcpSession connects to the MCP server the overlay names, as OpenCode
// does at boot.
func (s *standIn) mcpSession(ctx context.Context) (*mcp.ClientSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session != nil {
		return s.session, nil
	}
	raw, err := os.ReadFile(filepath.Join(s.workspace, "opencode.json"))
	if err != nil {
		return nil, err
	}
	var cfg struct {
		MCP map[string]struct {
			URL string `json:"url"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "stand-in", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: cfg.MCP[MCPServerName].URL}, nil)
	if err != nil {
		return nil, err
	}
	s.session = session
	return session, nil
}

func (s *standIn) MCPServers(ctx context.Context) (map[string]opencode.MCPServerStatus, error) {
	session, err := s.mcpSession(ctx)
	if err != nil {
		return map[string]opencode.MCPServerStatus{MCPServerName: {Status: "failed", Error: err.Error()}}, nil
	}
	tools, err := session.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != ToolName {
		return map[string]opencode.MCPServerStatus{MCPServerName: {Status: "failed"}}, nil
	}
	if s.afterCheck != nil {
		s.afterCheck()
	}
	return map[string]opencode.MCPServerStatus{MCPServerName: {Status: "connected"}}, nil
}

// StartTurn resolves its session, reports it, and posts the prompt only
// while its context lives, as the adapter does.
func (s *standIn) StartTurn(ctx context.Context, cmd sandboxws.Prompt, sink ports.EventSink, onSession ports.ConversationIDReporter) (string, error) {
	s.mu.Lock()
	s.turnCalls++
	s.mu.Unlock()
	if s.beforeSession != nil {
		s.beforeSession()
	}
	if onSession != nil {
		onSession("conversation")
	}
	if ctx.Err() != nil {
		return "conversation", ctx.Err()
	}
	s.mu.Lock()
	s.prompts = append(s.prompts, cmd)
	s.mu.Unlock()
	if s.script == nil {
		return "", nil
	}
	return "conversation", s.script(ctx, s, cmd, sink)
}

// Stop is the adapter's abort: a request that a context already ended
// never sends.
func (s *standIn) Stop(ctx context.Context, _ sandboxws.Stop) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	ch := s.stopSignal()
	s.mu.Lock()
	s.stops++
	s.mu.Unlock()
	s.stopOnce.Do(func() { close(ch) })
	return nil
}

// call makes one request through the bench's tool, as the reviewer does.
func (s *standIn) call(ctx context.Context, args map[string]any) (string, error) {
	session, err := s.mcpSession(ctx)
	if err != nil {
		return "", err
	}
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: ToolName, Arguments: args})
	if err != nil {
		return "", err
	}
	if res.IsError {
		return "", errors.New(toolText(res))
	}
	return toolText(res), nil
}

// promptValues are the request lines the prompt gives the reviewer.
type promptValues struct {
	verdictURL, bearer, gen, messageID, budgetURL string
}

var (
	postLine    = regexp.MustCompile(`(?m)^POST (\S+)$`)
	bearerLine  = regexp.MustCompile(`(?m)^Authorization: Bearer (\S+)$`)
	genLine     = regexp.MustCompile(`(?m)^X-Sandbox-Gen: (\S+)$`)
	messageLine = regexp.MustCompile(`(?m)^X-Sandbox-Dispatch-Message-Id: (\S+)$`)
	budgetLine  = regexp.MustCompile(`(?m)^GET (\S+)\?ceilingUsd=`)
)

func readPrompt(t *testing.T, text string) promptValues {
	t.Helper()
	get := func(re *regexp.Regexp) string {
		m := re.FindStringSubmatch(text)
		if m == nil {
			t.Fatalf("the prompt has no line matching %s", re)
		}
		return m[1]
	}
	return promptValues{verdictURL: get(postLine), bearer: get(bearerLine), gen: get(genLine), messageID: get(messageLine), budgetURL: get(budgetLine)}
}

func usd(v float64) sandboxws.StepFinishCostUsd { return &v }

func step(sub string, cost float64) sandboxws.StepFinish {
	e := sandboxws.StepFinish{Type: "step_finish", StepId: "step", Cost: sandboxws.StepFinishCost{
		Tokens: sandboxws.StepFinishCostTokens{Input: 100, Output: 20}, Usd: usd(cost)}}
	if sub != "" {
		e.SubTaskId = &sub
	}
	return e
}

func newTestExecutor(t *testing.T, s *standIn) *Executor {
	t.Helper()
	// The job's PATH, with entries that would resolve in the case's tree,
	// and a ripgrep.
	dirtyPath := "/runtime/bin:.:" + ripgrepDir(t) + ":/usr/bin::bin:/bin"
	env := map[string]string{"LIVE_ANTHROPIC_API_KEY": anthropicKey, "LIVE_OPENAI_API_KEY": openaiKey, "PATH": dirtyPath, "GITHUB_TOKEN": "ghs-must-not-reach"}
	e := New("/repo", platform.DefaultTimeouts(), func(name string) string { return env[name] })
	e.lookPath = func() (string, error) { return "/runtime/bin/opencode", nil }
	e.export = func(_ context.Context, repoDir, commit, dest string) error {
		if repoDir != "/repo" || commit != testCase.Head {
			t.Errorf("export(%s, %s)", repoDir, commit)
		}
		if err := os.MkdirAll(filepath.Join(dest, "a"), 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dest, "a", "b.go"), []byte("package b\n\nvar X = 1\n"), 0o644)
	}
	e.initRoot = treeexport.InitProjectRoot
	e.diff = func(_ context.Context, _, base, head string) (string, error) {
		if base != testCase.Base || head != testCase.Head {
			t.Errorf("diff(%s, %s)", base, head)
		}
		return testDiff, nil
	}
	if s != nil {
		s.t = t
		if s.version == "" {
			s.version = platform.DefaultOpenCodeRuntimeVersion()
		}
		e.boot = s.boot
	} else {
		e.boot = func(context.Context, string, string, []string) (runtime, string, func(), error) {
			t.Error("the runtime was booted")
			return nil, "", nil, errors.New("not booted")
		}
	}
	if err := e.Preflight(targetValues()); err != nil {
		t.Fatal(err)
	}
	return e
}

// ripgrepDir is a directory holding an executable named rg, for the
// runtime's PATH.
func ripgrepDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "rg"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// notExecutableRipgrep is a directory holding a file named rg that is
// not executable.
func notExecutableRipgrep(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "rg"), []byte("not a program\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// targetValues are the owner's target (evals/target.json).
func targetValues() evalbench.CurrentValues {
	return evalbench.CurrentValues{Stamp: evalscore.Stamp{
		RuntimeName: "opencode", RuntimeVersion: platform.DefaultOpenCodeRuntimeVersion(),
		LightModel: "anthropic/claude-sonnet-5", LightEffort: "medium",
		DeepModel: "anthropic/claude-opus-5", DeepEffort: "high", CounterReviewerModel: "openai/gpt-5.5",
	}}
}

func lightItem() evalbench.LiveItem {
	return evalbench.LiveItem{Case: testCase, Depth: reviewtriage.DepthLight, Model: "anthropic/claude-sonnet-5", Effort: "medium"}
}

func deepItem() evalbench.LiveItem {
	return evalbench.LiveItem{Case: testCase, Depth: reviewtriage.DepthDeep, Model: "anthropic/claude-opus-5", Effort: "high", CounterReviewer: "openai/gpt-5.5"}
}

// reviewerScript is a reviewer that spends, spawns a fact-check, reads
// its budget and posts its verdict through the bench's tool.
func reviewerScript(verdict string, budgetRead *string) func(ctx context.Context, s *standIn, cmd sandboxws.Prompt, sink ports.EventSink) error {
	return func(ctx context.Context, s *standIn, cmd sandboxws.Prompt, sink ports.EventSink) error {
		emit := func(p any) { sink(ports.AgentEvent{Payload: p}) }
		v := readPrompt(s.t, cmd.Text)
		emit(step("", 0.10))
		fc := review.FactCheckAgentName
		call := "call-1"
		emit(sandboxws.SubTaskStart{Type: "sub_task_start", SubTaskId: "st-1", ParentCallId: &call, SubAgentType: &fc, Label: "check"})
		sub := "st-1"
		emit(sandboxws.Token{Type: "token", SubTaskId: &sub, MessageId: "part-1", Text: "kept"})
		emit(sandboxws.Token{Type: "token", SubTaskId: &sub, MessageId: "part-1", Text: "kept all"})
		emit(step(sub, 0.05))
		emit(sandboxws.ToolResult{Type: "tool_result", CallId: call, Output: sandboxws.ToolResultOutput{"output": "fact-check: kept all findings"}})
		read, err := s.call(ctx, map[string]any{"method": "GET", "url": v.budgetURL + "?ceilingUsd=0.50"})
		if err != nil {
			return err
		}
		*budgetRead = read
		if _, err := s.call(ctx, map[string]any{"method": "POST", "url": v.verdictURL, "body": verdict, "headers": map[string]string{
			"Authorization": "Bearer " + v.bearer, "X-Sandbox-Gen": v.gen, "X-Sandbox-Dispatch-Message-Id": v.messageID, "Content-Type": "application/json",
		}}); err != nil {
			return err
		}
		emit(sandboxws.ExecutionComplete{Type: "execution_complete", Outcome: "completed"})
		return nil
	}
}

func dialable(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// TestOpenCodeExecutor_WithAStandIn wires the executor end to end on a
// stand-in runtime: the reviewer's verdict reaches the recorder through
// the tool, every step is charged, the passes are collected, the runtime
// gets the keys and nothing else of the environment, and at the end the
// runtime is stopped, the servers closed and the workspace and HOME
// deleted. A stop cancels the case: the runtime is told to stop.
func TestOpenCodeExecutor_WithAStandIn(t *testing.T) {
	t.Run("a review", func(t *testing.T) {
		var budgetRead string
		s := &standIn{script: reviewerScript(lightPayload("live"), &budgetRead)}
		e := newTestExecutor(t, s)
		meter := &fakeMeter{}
		exec, err := e.Execute(context.Background(), lightItem(), meter)
		if err != nil {
			t.Fatal(err)
		}
		if string(exec.Verdict) != lightPayload("live") || !exec.Started {
			t.Errorf("execution %+v, want the posted verdict, started", exec)
		}
		if want := []evalbench.PassOutput{{Name: review.FactCheckAgentName, Output: "fact-check: kept all findings"}}; !reflect.DeepEqual(exec.Passes, want) {
			t.Errorf("passes %+v, want %+v", exec.Passes, want)
		}
		if len(meter.charges) != 2 || *meter.charges[0].usd != 0.10 || *meter.charges[1].usd != 0.05 || meter.charges[1].input != 100 {
			t.Errorf("charges %+v, want the turn's step and the sub-task's", meter.charges)
		}
		if !strings.Contains(budgetRead, `"spentUSD":0.15`) && !strings.Contains(budgetRead, `"spentUSD":0.15000000000000002`) {
			t.Errorf("budget read %q, want the case's spend", budgetRead)
		}

		if len(s.prompts) != 1 || *s.prompts[0].Model != "anthropic/claude-sonnet-5" || *s.prompts[0].Effort != "medium" {
			t.Fatalf("prompts %+v, want one at the item's model and effort", s.prompts)
		}
		scratch := filepath.Dir(s.workspace)
		home := filepath.Join(scratch, "home")
		want := []string{
			"ANTHROPIC_API_KEY=" + anthropicKey, "HOME=" + home,
			"OPENAI_API_KEY=" + openaiKey,
			"OPENCODE_DISABLE_AUTOUPDATE=1", "OPENCODE_DISABLE_DEFAULT_PLUGINS=1", "OPENCODE_DISABLE_LSP_DOWNLOAD=1",
			"OPENCODE_DISABLE_MODELS_FETCH=1", "OPENCODE_DISABLE_SHARE=1",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"PATH=" + cleanPath(e.path, ""), "TMPDIR=" + filepath.Join(scratch, "tmp"),
			"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"), "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
			"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"), "XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		}
		v := readPrompt(t, s.prompts[0].Text)
		registry := strings.SplitN(v.verdictURL, "/sessions/", 2)[0] + registryPath
		for _, name := range registryEnv {
			want = append(want, name+"="+registry)
		}
		sort.Strings(want)
		if got := cleanPath(e.path, ""); strings.Contains(got, ".:") || strings.Contains(got, "::") || !strings.HasPrefix(got, "/runtime/bin:") {
			t.Errorf("the runtime's PATH %q kept a relative entry", got)
		}
		if !reflect.DeepEqual(s.env, want) {
			t.Errorf("the runtime's environment\n%q\nwant exactly\n%q", s.env, want)
		}
		if s.runDir != filepath.Join(scratch, "run") || s.runDirEntries != 0 {
			t.Errorf("the runtime started in %q holding %d entries, want the empty %s outside the tree", s.runDir, s.runDirEntries, filepath.Join(scratch, "run"))
		}
		if got := []string{"a/b.go", "opencode.json"}; !reflect.DeepEqual(s.files, got) || !s.gitRoot {
			t.Errorf("the workspace held %v (a repository's root: %v), want the export and the overlay at the root of a repository", s.files, s.gitRoot)
		}

		if !s.stopped {
			t.Error("the runtime was not stopped at the end of the case")
		}
		for _, dir := range []string{scratch, s.workspace, home} {
			if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s left behind (%v)", dir, err)
			}
		}
		host := strings.TrimPrefix(strings.SplitN(v.verdictURL, "/sessions/", 2)[0], "http://")
		if dialable(host) {
			t.Errorf("the recorder at %s still listens after the case", host)
		}
	})

	t.Run("a stop tells the runtime to stop and drains the turn's last steps", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s := &standIn{script: func(turnCtx context.Context, s *standIn, _ sandboxws.Prompt, sink ports.EventSink) error {
			sink(ports.AgentEvent{Payload: step("", 2)})
			select {
			case <-s.stopSignal():
			case <-turnCtx.Done():
				return turnCtx.Err()
			}
			// The step in flight when the runtime was told to stop ends a
			// little later, and the turn with it, if the turn still lives.
			time.Sleep(30 * time.Millisecond)
			if turnCtx.Err() != nil {
				return turnCtx.Err()
			}
			sink(ports.AgentEvent{Payload: step("", 0.25)})
			sink(ports.AgentEvent{Payload: sandboxws.ExecutionComplete{Type: "execution_complete", Outcome: "cancelled"}})
			return nil
		}}
		e := newTestExecutor(t, s)
		e.timeouts.EvalLiveStopDrain = 2 * time.Second
		meter := &fakeMeter{stopAt: 1, cancel: cancel}
		exec, err := e.Execute(ctx, lightItem(), meter)
		if err != nil {
			t.Fatalf("Execute = %v, want no error for a case its context ended", err)
		}
		if !exec.Started || exec.Verdict != nil {
			t.Errorf("execution %+v, want started with no verdict", exec)
		}
		if meter.count() != 2 || *meter.charges[1].usd != 0.25 {
			t.Errorf("charges %+v, want the step reported after the stop too", meter.charges)
		}
		if s.stops != 1 || !s.stopped {
			t.Errorf("Stop called %d times, stopped %v; want the runtime told to stop, then stopped", s.stops, s.stopped)
		}
		if _, err := os.Lstat(filepath.Dir(s.workspace)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the scratch directory was left behind after a stop (%v)", err)
		}
	})

	t.Run("a turn that does not end after a stop is cut at the drain's bound", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s := &standIn{script: func(turnCtx context.Context, _ *standIn, _ sandboxws.Prompt, sink ports.EventSink) error {
			sink(ports.AgentEvent{Payload: step("", 2)})
			<-turnCtx.Done()
			return turnCtx.Err()
		}}
		e := newTestExecutor(t, s)
		e.timeouts.EvalLiveStopDrain = 50 * time.Millisecond
		meter := &fakeMeter{stopAt: 1, cancel: cancel}
		done := make(chan struct{})
		var exec evalbench.Execution
		var err error
		var g errgroup.Group
		g.Go(func() error {
			defer close(done)
			exec, err = e.Execute(ctx, lightItem(), meter)
			return nil
		})
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("Execute did not return after the drain's bound")
		}
		_ = g.Wait()
		if err != nil || !exec.Started || s.stops != 1 || !s.stopped {
			t.Errorf("Execute = %+v, %v; stops %d, stopped %v", exec, err, s.stops, s.stopped)
		}
	})

	t.Run("a case stopped before its turn starts sends no prompt", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s := &standIn{afterCheck: cancel}
		e := newTestExecutor(t, s)
		exec, err := e.Execute(ctx, lightItem(), &fakeMeter{})
		if err != nil || exec.Started || s.turnCalls != 0 || len(s.prompts) != 0 {
			t.Errorf("Execute = %+v, %v; turns %d, prompts %d; want no turn", exec, err, s.turnCalls, len(s.prompts))
		}
	})

	t.Run("a case stopped before its session is known is cut before its prompt", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s := &standIn{beforeSession: cancel}
		e := newTestExecutor(t, s)
		exec, err := e.Execute(ctx, lightItem(), &fakeMeter{})
		if err != nil || exec.Started || s.turnCalls != 1 || len(s.prompts) != 0 {
			t.Errorf("Execute = %+v, %v; turns %d, prompts %d; want the turn cut before its prompt", exec, err, s.turnCalls, len(s.prompts))
		}
	})

	t.Run("a deep case runs at the deep model, effort and counter-reviewer", func(t *testing.T) {
		var budgetRead string
		s := &standIn{script: reviewerScript(lightPayload("live"), &budgetRead)}
		e := newTestExecutor(t, s)
		if _, err := e.Execute(context.Background(), deepItem(), &fakeMeter{}); err != nil {
			t.Fatal(err)
		}
		if len(s.prompts) != 1 || *s.prompts[0].Model != "anthropic/claude-opus-5" || *s.prompts[0].Effort != "high" {
			t.Fatalf("prompts %+v, want one at the deep model and effort", s.prompts)
		}
		agents, _ := s.overlay["agent"].(map[string]any)
		counter, _ := agents[review.CounterReviewerAgentName].(map[string]any)
		if counter["model"] != "openai/gpt-5.5" {
			t.Errorf("the counter-reviewer runs %v, want the deep item's", counter["model"])
		}
		if s.overlay["small_model"] != "anthropic/claude-sonnet-5" {
			t.Errorf("small_model = %v, want the target's light model", s.overlay["small_model"])
		}
	})

	t.Run("a turn with no model step did not start", func(t *testing.T) {
		s := &standIn{script: func(_ context.Context, _ *standIn, _ sandboxws.Prompt, sink ports.EventSink) error {
			sink(ports.AgentEvent{Payload: sandboxws.ExecutionComplete{Type: "execution_complete", Outcome: "failed"}})
			return nil
		}}
		e := newTestExecutor(t, s)
		meter := &fakeMeter{}
		exec, err := e.Execute(context.Background(), lightItem(), meter)
		if err != nil || exec.Started || len(meter.charges) != 0 {
			t.Errorf("Execute = %+v, %v, charges %d; want a turn that never started", exec, err, len(meter.charges))
		}
	})

	t.Run("an unpriced step reaches the meter as it came", func(t *testing.T) {
		s := &standIn{script: func(_ context.Context, _ *standIn, _ sandboxws.Prompt, sink ports.EventSink) error {
			noCost := step("", 0)
			noCost.Cost.Usd = nil
			sink(ports.AgentEvent{Payload: noCost})
			sink(ports.AgentEvent{Payload: step("", 0)})
			sink(ports.AgentEvent{Payload: sandboxws.ExecutionComplete{Type: "execution_complete", Outcome: "completed"}})
			return nil
		}}
		e := newTestExecutor(t, s)
		meter := &fakeMeter{}
		exec, err := e.Execute(context.Background(), lightItem(), meter)
		if err != nil || !exec.Started {
			t.Fatalf("Execute = %+v, %v", exec, err)
		}
		if len(meter.charges) != 2 || meter.charges[0].usd != nil || meter.charges[0].input != 100 ||
			meter.charges[1].usd == nil || *meter.charges[1].usd != 0 {
			t.Errorf("charges %+v, want a step with no cost and one at zero, each with its tokens", meter.charges)
		}
	})

	t.Run("a turn that fails before its context ends is an error", func(t *testing.T) {
		s := &standIn{script: func(context.Context, *standIn, sandboxws.Prompt, ports.EventSink) error {
			return errors.New("the runtime went away")
		}}
		e := newTestExecutor(t, s)
		if _, err := e.Execute(context.Background(), lightItem(), &fakeMeter{}); err == nil || !strings.Contains(err.Error(), "went away") {
			t.Errorf("Execute = %v, want the turn's error", err)
		}
	})
}

// TestExecutor_RefusesATreeWithRuntimeConfig: a head holding OpenCode's
// own configuration is not run, and the runtime never boots.
func TestExecutor_RefusesATreeWithRuntimeConfig(t *testing.T) {
	for _, name := range []string{"opencode.json", "opencode.jsonc", ".opencode"} {
		t.Run(name, func(t *testing.T) {
			e := newTestExecutor(t, nil)
			var workspace string
			e.export = func(_ context.Context, _, _, dest string) error {
				workspace = dest
				if err := os.Mkdir(dest, 0o755); err != nil {
					return err
				}
				if name == ".opencode" {
					return os.MkdirAll(filepath.Join(dest, name, "tool"), 0o755)
				}
				return os.WriteFile(filepath.Join(dest, name), []byte(`{"tools":{"bash":true}}`), 0o644)
			}
			_, err := e.Execute(context.Background(), lightItem(), &fakeMeter{})
			if !errors.Is(err, evalbench.ErrRuntimeConfig) {
				t.Fatalf("Execute = %v, want ErrRuntimeConfig", err)
			}
			if _, err := os.Lstat(filepath.Dir(workspace)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the refused case's scratch directory was left behind (%v)", err)
			}
		})
	}
}

// TestExecutor_RefusesARuntimeOffTheProfile: a runtime that is not
// read-only, or not the pinned version, never gets the prompt.
func TestExecutor_RefusesARuntimeOffTheProfile(t *testing.T) {
	bashAllowed := []opencode.AgentInfo{{Name: "build", Permission: []rule{{Permission: "*", Pattern: "*", Action: "allow"}}}}
	for _, tc := range []struct {
		name string
		s    *standIn
		want error
	}{
		{"an agent with bash", &standIn{agents: bashAllowed}, ErrNotReadOnly},
		{"the project root above the workspace", &standIn{paths: &opencode.RuntimePaths{Directory: "/", Worktree: "/"}}, ErrNotReadOnly},
		{"another version", &standIn{version: "0.0.1"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestExecutor(t, tc.s)
			exec, err := e.Execute(context.Background(), lightItem(), &fakeMeter{})
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("Execute = %v, want a refusal", err)
			}
			if len(tc.s.prompts) != 0 || exec.Started {
				t.Errorf("the runtime got %d prompts, want none", len(tc.s.prompts))
			}
			if !tc.s.stopped {
				t.Error("the refused runtime was not stopped")
			}
		})
	}
}

// TestExecutorPrompt_IsTheHashedComposition: the prompt a case is sent
// is, before its placeholders are filled, the composition every review
// lane makes (no block, the mention's base text, the case's context at
// its depth under the default triage configuration), the one
// TestPromptHashes hashes; the placeholders are filled with the
// recorder's values, as sandbox-agent fills them.
func TestExecutorPrompt_IsTheHashedComposition(t *testing.T) {
	for _, item := range []evalbench.LiveItem{lightItem(), deepItem()} {
		t.Run(string(item.Depth), func(t *testing.T) {
			s := &standIn{}
			e := newTestExecutor(t, s)
			if _, err := e.Execute(context.Background(), item, &fakeMeter{}); err != nil {
				t.Fatal(err)
			}
			if len(s.prompts) != 1 {
				t.Fatalf("%d prompts", len(s.prompts))
			}
			cmd := s.prompts[0]
			ctx := review.PreFetchedContext{Diff: testDiff, HeadSHA: testCase.Head, BaseSHA: testCase.Base, Title: testCase.Title,
				ChangedPaths: []string{"a/b.go"}, InputRead: review.InputReadComplete}
			composed := reviewcontext.ComposeReviewTurnPrompt(reviewcontext.ReviewPromptBlocks{}, "Please review this pull request.",
				reviewcontext.ApplyReviewDepth(ctx, reviewtriage.DefaultConfig(), item.Depth))
			if composed != evalbench.ReviewPrompt(evalbench.CaseReviewContext(testCase, testDiff), item.Depth) {
				t.Fatal("evalbench.ReviewPrompt is not the lanes' composition of the case's context")
			}
			v := readPrompt(t, cmd.Text)
			host := strings.TrimPrefix(strings.SplitN(v.verdictURL, "/sessions/", 2)[0], "http://")
			gen, _ := strconv.Atoi(v.gen)
			cfg := &sessionconfig.SessionConfig{ControlPlaneWsUrl: "ws://" + host + "/sessions/" + cmd.SessionId + "/ws?type=sandbox",
				SessionId: cmd.SessionId, SandboxToken: v.bearer, Gen: gen}
			want := reviewtools.RenderReviewCostBudgetToolPromptText(reviewtools.RenderVerdictToolPromptText(composed, cfg, cmd.MessageId), v.budgetURL)
			if cmd.Text != want {
				t.Errorf("the prompt sent is not the hashed composition with the recorder's values")
			}
			if strings.Contains(cmd.Text, "{{") || v.messageID != cmd.MessageId || cmd.Gen != gen || v.bearer == "" {
				t.Errorf("placeholders left or values inconsistent: message %q/%q, gen %d/%d", v.messageID, cmd.MessageId, cmd.Gen, gen)
			}
			if (item.Depth == reviewtriage.DepthDeep) != strings.Contains(cmd.Text, review.CounterReviewerAgentName) {
				t.Errorf("the %s prompt and the counter-reviewer disagree", item.Depth)
			}
		})
	}
}

// TestPreflight refuses, before any model call, a run this executor
// cannot carry out.
func TestPreflight(t *testing.T) {
	rg := ripgrepDir(t)
	keys := map[string]string{"LIVE_ANTHROPIC_API_KEY": anthropicKey, "LIVE_OPENAI_API_KEY": openaiKey, "PATH": "/usr/bin:" + rg}
	for _, tc := range []struct {
		name    string
		mutate  func(*evalbench.CurrentValues)
		env     map[string]string
		noBin   bool
		wantErr string
	}{
		{name: "the owner's target", env: keys},
		{name: "another runtime", mutate: func(c *evalbench.CurrentValues) { c.Stamp.RuntimeName = "pi" }, env: keys, wantErr: "runs pi"},
		{name: "another version", mutate: func(c *evalbench.CurrentValues) { c.Stamp.RuntimeVersion = "1.0.0" }, env: keys, wantErr: "names OpenCode 1.0.0"},
		{name: "an unpriced model", mutate: func(c *evalbench.CurrentValues) { c.Stamp.LightModel = "anthropic/not-a-model" }, env: keys, wantErr: "does not price"},
		{name: "no anthropic key", env: map[string]string{"LIVE_OPENAI_API_KEY": openaiKey}, wantErr: "LIVE_ANTHROPIC_API_KEY is not set"},
		{name: "no openai key", env: map[string]string{"LIVE_ANTHROPIC_API_KEY": anthropicKey}, wantErr: "LIVE_OPENAI_API_KEY is not set"},
		{name: "no counter-reviewer needs no openai key", mutate: func(c *evalbench.CurrentValues) { c.Stamp.CounterReviewerModel = evalbench.NoCounterReviewer },
			env: map[string]string{"LIVE_ANTHROPIC_API_KEY": anthropicKey, "PATH": rg}},
		{name: "no binary", env: keys, noBin: true, wantErr: "no OpenCode binary"},
		{name: "no ripgrep", env: map[string]string{"LIVE_ANTHROPIC_API_KEY": anthropicKey, "LIVE_OPENAI_API_KEY": openaiKey, "PATH": t.TempDir()}, wantErr: "no ripgrep"},
		{name: "an rg that is not executable", env: map[string]string{"LIVE_ANTHROPIC_API_KEY": anthropicKey, "LIVE_OPENAI_API_KEY": openaiKey, "PATH": notExecutableRipgrep(t)}, wantErr: "no ripgrep"},
		{name: "a ripgrep only on a relative entry", env: map[string]string{"LIVE_ANTHROPIC_API_KEY": anthropicKey, "LIVE_OPENAI_API_KEY": openaiKey, "PATH": "rgdir"}, wantErr: "no ripgrep"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "a ripgrep only on a relative entry" {
				// A real rg under the relative entry, from the working
				// directory: only a lookup on the uncleaned PATH finds it.
				dir := t.TempDir()
				if err := os.MkdirAll(filepath.Join(dir, "rgdir"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "rgdir", "rg"), []byte("#!/bin/sh\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				t.Chdir(dir)
			}
			e := New("/repo", platform.DefaultTimeouts(), func(name string) string { return tc.env[name] })
			e.lookPath = func() (string, error) {
				if tc.noBin {
					return "", errors.New("not found")
				}
				return "/bin/opencode", nil
			}
			cur := targetValues()
			if tc.mutate != nil {
				tc.mutate(&cur)
			}
			err := e.Preflight(cur)
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("Preflight = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

// TestSecrets are the keys, every one the executor holds.
func TestSecrets(t *testing.T) {
	e := New("/repo", platform.DefaultTimeouts(), func(name string) string {
		return map[string]string{"LIVE_ANTHROPIC_API_KEY": anthropicKey, "LIVE_OPENAI_API_KEY": openaiKey}[name]
	})
	got := e.Secrets()
	if len(got) != 2 || string(got[0]) != anthropicKey || string(got[1]) != openaiKey {
		t.Errorf("Secrets() = %q", got)
	}
	if got := New("/repo", platform.DefaultTimeouts(), func(string) string { return "" }).Secrets(); len(got) != 0 {
		t.Errorf("Secrets() with no key = %q", got)
	}
}
