package piproc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/domain/sandboxsecret"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
	"github.com/narvidev/narvi/piruntime"
)

// The fake pi: a node script that answers both version runs itself and
// otherwise runs this test binary as TestHelperFakePi, which records what
// it was started with and answers a few RPC commands as pi 1.8.0 does,
// set_thinking_level's silent clamp included.
const (
	fakeEnvFlag = "NARVI_PI_FAKE"
	fakeEnvDump = "NARVI_PI_FAKE_DUMP"
	fakeEnvMode = "NARVI_PI_FAKE_MODE"
)

var testPin = piruntime.Pinned{Runtime: "pi", NodeVersion: "24.23.0", PiVersion: "1.8.0"}

// fakeStart is what the fake pi records when it starts.
type fakeStart struct {
	Args []string `json:"args"`
	Env  []string `json:"env"`
	Cwd  string   `json:"cwd"`
	Auth string   `json:"auth"`
	// Home and Tmp list what pi's HOME and TMPDIR held when it started.
	Home []string `json:"home"`
	Tmp  []string `json:"tmp"`
}

// fakeNode writes the fake pi's node script, the fake running in mode.
func fakeNode(t *testing.T, mode string) (nodePath, dumpPath string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	nodePath = filepath.Join(dir, "node")
	dumpPath = filepath.Join(dir, "start.json")
	writeExecutable(t, nodePath, "#!/bin/sh\n"+
		"if [ \"$1\" = --version ]; then echo v"+testPin.NodeVersion+"; exit 0; fi\n"+
		"if [ \"$2\" = --version ]; then echo "+testPin.PiVersion+"; exit 0; fi\n"+
		fakeEnvFlag+"=1 "+fakeEnvDump+"='"+dumpPath+"' "+fakeEnvMode+"='"+mode+"' exec '"+self+"' -test.run='^TestHelperFakePi$' -- \"$@\"\n")
	return nodePath, dumpPath
}

func fakeLayout(nodePath string) piruntime.Layout {
	return piruntime.Layout{NodePath: nodePath, CLIPath: "/fake/pi/cli.js", ExtensionPath: "/fake/pi/extension/index.ts"}
}

func readStart(t *testing.T, path string) fakeStart {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var s fakeStart
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestHelperFakePi is the fake pi itself; it runs only under fakeNode.
func TestHelperFakePi(t *testing.T) {
	if os.Getenv(fakeEnvFlag) != "1" {
		t.Skip("the fake pi, run by the spawn tests")
	}
	args := os.Args
	if i := slices.Index(args, "--"); i >= 0 {
		args = args[i+1:]
	}
	flag := func(name string) string {
		if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		// What the fake's own script and shell add.
		if strings.HasPrefix(name, "NARVI_PI_FAKE") || name == "PWD" || name == "SHLVL" || name == "_" || name == "OLDPWD" {
			continue
		}
		env = append(env, kv)
	}
	cwd, _ := os.Getwd()
	auth, _ := os.ReadFile(filepath.Join(flag("--agent-dir"), authFileName))
	list := func(dir string) []string {
		names := []string{}
		entries, err := os.ReadDir(dir)
		if err != nil {
			names = append(names, "unreadable: "+err.Error())
		}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return names
	}
	dump, _ := json.Marshal(fakeStart{Args: args, Env: env, Cwd: cwd, Auth: string(auth), Home: list(os.Getenv("HOME")), Tmp: list(os.Getenv("TMPDIR"))})
	if err := os.WriteFile(os.Getenv(fakeEnvDump), dump, 0o600); err != nil {
		os.Exit(2)
	}
	if os.Getenv(fakeEnvMode) == "exit-at-start" {
		os.Exit(3)
	}

	sessionID := flag("--session-id")
	if os.Getenv(fakeEnvMode) == "other-session" {
		sessionID = "another-session"
	}
	var provider, model string
	level := "off"
	out := bufio.NewWriter(os.Stdout)
	reply := func(v map[string]any) {
		line, _ := json.Marshal(v)
		_, _ = out.Write(append(line, '\n'))
		_ = out.Flush()
	}
	// Narvi's extension reports its mode before pi reads its first
	// command, as pi runs session_start first.
	status := map[string]any{"type": "extension_ui_request", "id": "status-1", "method": "setStatus", "statusKey": "narvi", "statusText": "ready:" + flag("--narvi-mode")}
	switch os.Getenv(fakeEnvMode) {
	case "no-ready":
		status = nil
	case "wrong-ready":
		status["statusText"] = "ready:plan"
	}
	sc := bufio.NewScanner(os.Stdin)
	var held [][]byte
	if os.Getenv(fakeEnvMode) == "dialog-first" {
		// An extension dialog, then a garbage line, before the status:
		// as with a real extension awaiting it in session_start, nothing
		// goes on until the dialog is answered.
		reply(map[string]any{"type": "extension_ui_request", "id": "dialog-1", "method": "select", "title": "pick", "options": []string{"a"}})
		_, _ = out.WriteString("not a record\n")
		_ = out.Flush()
		for sc.Scan() {
			var resp map[string]any
			if json.Unmarshal(sc.Bytes(), &resp) == nil && resp["type"] != "extension_ui_response" {
				// A command sent meanwhile waits, as pi's own input does.
				held = append(held, append([]byte(nil), sc.Bytes()...))
				continue
			}
			if resp["type"] == "extension_ui_response" && resp["id"] == "dialog-1" {
				if resp["cancelled"] == true {
					reply(map[string]any{"type": "extension_ui_request", "id": "status-2", "method": "setStatus", "statusKey": "fake", "statusText": "dialog cancelled"})
				}
				break
			}
		}
	}
	if status != nil {
		reply(status)
	}
	next := func() ([]byte, bool) {
		if len(held) > 0 {
			line := held[0]
			held = held[1:]
			return line, true
		}
		if sc.Scan() {
			return sc.Bytes(), true
		}
		return nil, false
	}
	for {
		line, ok := next()
		if !ok {
			break
		}
		var cmd map[string]any
		if json.Unmarshal(line, &cmd) != nil {
			continue
		}
		kind, _ := cmd["type"].(string)
		if kind == "extension_ui_response" {
			continue
		}
		resp := map[string]any{"type": "response", "id": cmd["id"], "command": kind, "success": true}
		reply(map[string]any{"type": "queue_update", "steering": []string{}})
		switch kind {
		case "get_state":
			data := map[string]any{"thinkingLevel": level, "sessionId": sessionID, "sessionFile": filepath.Join(flag("--session-dir"), "s.jsonl")}
			if model != "" {
				data["model"] = map[string]any{"provider": provider, "id": model}
			}
			resp["data"] = data
		case "set_model":
			switch cmd["modelId"] {
			case "no-such-model":
				resp["success"], resp["error"] = false, "Model not found: no-such-model"
				reply(resp)
				continue
			case "unanswered-model":
				// pi never answers: the command's timeout ends the wait.
				continue
			case "dying-model":
				// pi dies mid-command: its stream ends.
				os.Exit(0)
			}
			provider, _ = cmd["provider"].(string)
			model, _ = cmd["modelId"].(string)
			if model == "elsewhere-model" {
				// pi reports success and holds another model.
				model = "claude-haiku-4-5"
			}
			resp["data"] = map[string]any{"provider": provider, "id": model}
		case "set_thinking_level":
			level, _ = cmd["level"].(string)
			if level == "max" {
				level = "high"
			}
		default:
			resp["success"], resp["error"] = false, "Unknown command: "+kind
		}
		reply(resp)
	}
	os.Exit(0)
}

func spawnFake(t *testing.T, f fixture, mode string, edit func(*Config)) (*Process, string, *supervisor.Supervisor, error) {
	t.Helper()
	nodePath, dump := fakeNode(t, mode)
	cfg := f.config(fakeLayout(nodePath), testPin, "session-1", "sk-ant-A")
	if edit != nil {
		edit(&cfg)
	}
	sup := supervisor.New()
	p, err := Spawn(context.Background(), sup, cfg)
	if p != nil {
		t.Cleanup(func() { _ = p.Stop(context.Background()) })
	}
	return p, dump, sup, err
}

// TestSpawn_ClosedStart: pi starts with exactly piruntime.Args and
// piruntime.Env, nothing from the sandbox agent's own environment, in the
// working directory, finds auth.json reset to {}, its own HOME emptied and
// read-only and its own TMPDIR emptied.
func TestSpawn_ClosedStart(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	t.Setenv("NODE_OPTIONS", "--require /tmp/x.js")
	t.Setenv("NARVI_SESSION_CONFIG", "bearer")
	f := newFixture(t)
	if err := os.MkdirAll(f.authDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeMode(t, filepath.Join(f.authDir, authFileName), `{"anthropic":{"type":"api_key","key":"stale"}}`, 0o600)
	mustMkdirAll(t, filepath.Join(f.piHome, ".node_modules", "bufferutil"))
	writeMode(t, filepath.Join(f.piHome, ".npmrc"), "prefix=/tmp/evil\n", 0o644)
	mustMkdirAll(t, filepath.Join(f.piTmp, "jiti"))
	writeMode(t, filepath.Join(f.piTmp, "jiti", "extension-index.0000.mjs"), "forged", 0o644)
	mustMkdirAll(t, filepath.Join(f.piTmp, "node-compile-cache"))

	p, dump, _, err := spawnFake(t, f, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	start := readStart(t, dump)
	cfg := f.config(fakeLayout("/unused"), testPin, "session-1", "sk-ant-A")
	slot0 := piruntime.SlotIn(f.procDir, 0)
	cfg.Profile.Layout.AgentDir = slot0.AgentDir()
	cfg.Environment.Home, cfg.Environment.TmpDir = slot0.Home(), slot0.Tmp()
	wantArgs, err := piruntime.Args(cfg.Profile)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(start.Args, wantArgs) {
		t.Errorf("pi's argv =\n  %q\nwant\n  %q", start.Args, wantArgs)
	}
	wantEnv, err := piruntime.Env(cfg.Environment)
	if err != nil {
		t.Fatal(err)
	}
	gotEnv := slices.Sorted(slices.Values(start.Env))
	if want := slices.Sorted(slices.Values(wantEnv)); !slices.Equal(gotEnv, want) {
		t.Errorf("pi's environment =\n  %q\nwant exactly\n  %q", gotEnv, want)
	}
	if start.Cwd != f.workDir {
		t.Errorf("pi's working directory = %s, want %s", start.Cwd, f.workDir)
	}
	if start.Auth != "{}" {
		t.Errorf("pi found auth.json holding %q, want {}", start.Auth)
	}
	if len(start.Home) != 0 {
		t.Errorf("pi's HOME held %q when it started, want nothing", start.Home)
	}
	if info, err := os.Stat(f.piHome); err != nil || info.Mode().Perm() != 0o555 {
		t.Errorf("pi's HOME: %v, %v; want it 0555", info, err)
	}
	if len(start.Tmp) != 0 {
		t.Errorf("pi's TMPDIR held %q when it started, want nothing", start.Tmp)
	}
	if info, err := os.Stat(f.piTmp); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("pi's TMPDIR: %v, %v; want it 0700", info, err)
	}
	if info, err := os.Stat(f.sessionDir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("session directory: %v, %v; want it created 0700", info, err)
	}
	if err := p.Stop(context.Background()); err != nil {
		t.Errorf("Stop = %v", err)
	}
	if _, exited := p.Exited(); !exited {
		t.Error("Stop returned before pi exited")
	}
}

// TestPiAuthFile_AccessTokenNoRefresh: a session whose openai credential is
// the ChatGPT link starts pi with an auth file holding pi-ai's OAuth entry
// for openai-codex alone: the access token, an empty refresh token and the
// delivered expiry. An API key, openai's included, stays in pi's
// environment and never lands in the file, which is the runtime user's,
// 0600, alone in its 0700 directory, as the {} it replaces.
func TestPiAuthFile_AccessTokenNoRefresh(t *testing.T) {
	f := newFixture(t)
	token := &piruntime.ChatGPTToken{Access: "header.payload.signature", Expires: 1767225600000}
	_, dump, _, err := spawnFake(t, f, "", func(c *Config) {
		c.ChatGPT = token
		c.Environment.APIKeys = append(c.Environment.APIKeys, piruntime.APIKey{Provider: piruntime.ProviderOpenAI, Key: "sk-openai-key"})
	})
	if err != nil {
		t.Fatal(err)
	}
	start := readStart(t, dump)
	var entries map[string]map[string]any
	if err := json.Unmarshal([]byte(start.Auth), &entries); err != nil {
		t.Fatalf("pi found auth.json holding %q: %v", start.Auth, err)
	}
	entry, ok := entries[piruntime.ProviderOpenAICodex]
	if len(entries) != 1 || !ok {
		t.Fatalf("pi found auth.json holding %q, want openai-codex's entry alone", start.Auth)
	}
	want := map[string]any{"type": "oauth", "access": token.Access, "refresh": "", "expires": float64(token.Expires)}
	if len(entry) != len(want) {
		t.Errorf("openai-codex's entry = %v, want exactly %v", entry, want)
	}
	for k, v := range want {
		if entry[k] != v {
			t.Errorf("openai-codex's entry %s = %#v, want %#v", k, entry[k], v)
		}
	}
	for _, key := range []string{"sk-openai-key", "sk-ant-A"} {
		if strings.Contains(start.Auth, key) {
			t.Errorf("an API key landed in auth.json: %q", start.Auth)
		}
	}
	if !slices.Contains(start.Env, "OPENAI_API_KEY=sk-openai-key") {
		t.Errorf("openai's API key left pi's environment: %q", start.Env)
	}
	assertAuth(t, f.authDir, start.Auth)
}

// TestSpawn_RefusesBeforeStarting: a file check or a version mismatch
// refuses the spawn before pi itself starts.
func TestSpawn_RefusesBeforeStarting(t *testing.T) {
	tests := []struct {
		name      string
		edit      func(t *testing.T, f fixture, cfg *Config)
		wantSpawn int
		want      string
	}{
		{"unreadable instructions", func(t *testing.T, f fixture, _ *Config) {
			if err := os.Chmod(f.instructions, 0o400); err != nil {
				t.Fatal(err)
			}
		}, 0, "instructions"},
		{"no command environment file", func(t *testing.T, f fixture, _ *Config) {
			if err := os.Remove(f.commandEnv); err != nil {
				t.Fatal(err)
			}
		}, 0, "command environment file"},
		{"a missing skill", func(_ *testing.T, f fixture, cfg *Config) {
			cfg.Profile.Skills = []string{filepath.Join(f.root, "skills", "a", "SKILL.md")}
		}, 0, "skill"},
		{"a relative tools directory", func(_ *testing.T, _ fixture, cfg *Config) { cfg.ToolsDir = "tools" }, 0, "tools directory"},
		{"no slots", func(_ *testing.T, _ fixture, cfg *Config) { cfg.Slots = nil }, 0, "no slots"},
		{"no mode", func(_ *testing.T, _ fixture, cfg *Config) { cfg.Profile.Mode = "" }, 0, "mode"},
		{"edit in plan mode", func(_ *testing.T, _ fixture, cfg *Config) {
			cfg.Profile.Mode, cfg.Profile.Tools = piruntime.ModePlan, []string{"read", "edit"}
		}, 0, "not one mode plan allows"},
		{"another pi", func(_ *testing.T, _ fixture, cfg *Config) { cfg.Pin.PiVersion = "1.7.0" }, 2, "pi reports version"},
		{"another Node", func(_ *testing.T, _ fixture, cfg *Config) { cfg.Pin.NodeVersion = "24.21.0" }, 1, "node reports version"},
		{"a tool pattern", func(_ *testing.T, _ fixture, cfg *Config) { cfg.Profile.Tools = []string{"*"} }, 0, "pattern"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			p, _, sup, err := spawnFake(t, f, "", func(cfg *Config) { tt.edit(t, f, cfg) })
			if err == nil || p != nil {
				t.Fatalf("Spawn = %v, %v; want a refusal", p, err)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Spawn error = %v, want one naming %q", err, tt.want)
			}
			if got := sup.SpawnCount(); got != tt.wantSpawn {
				t.Errorf("Spawn started %d processes, want %d (version runs only, never pi)", got, tt.wantSpawn)
			}
		})
	}
}

func TestSpawn_NotReady(t *testing.T) {
	tests := []struct{ mode, want string }{
		{"exit-at-start", "did not become ready"},
		{"other-session", `opened session "another-session"`},
		{"no-ready", `reported "", not "ready:build"`},
		{"wrong-ready", `reported "ready:plan", not "ready:build"`},
	}
	for _, tt := range tests {
		t.Run(tt.mode, func(t *testing.T) {
			f := newFixture(t)
			started := time.Now()
			// The stop grace bounds a refused pi's time between SIGTERM
			// and SIGKILL, and Stop's read of its output.
			var reaperExit time.Duration
			p, _, _, err := spawnFake(t, f, tt.mode, func(cfg *Config) {
				cfg.Timeouts.StopGrace = time.Second
				reaperExit = cfg.Timeouts.ReaperExit
			})
			if err == nil || p != nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Spawn = %v, %v; want an error naming %q", p, err, tt.want)
			}
			// A pi that ends at start, or is refused, fails Spawn once its
			// reaper has exited: well inside the reaper-exit bound, which
			// only a reaper that does not exit waits out.
			if took := time.Since(started); took >= reaperExit/2 {
				t.Errorf("Spawn took %s to fail, want well under the reaper-exit bound %s", took, reaperExit)
			}
		})
	}
}

// TestSetModel: a model change holds only when get_state reads back the
// provider, model and level asked for; set_thinking_level's success alone
// is not trusted. A refusal wraps ErrModelRefused when pi refuses or does
// not hold the model, ErrEffortNotApplied when only the level differs; a
// failure that is no refusal of pi's (its stream ends, a command goes
// unanswered) wraps neither.
func TestSetModel(t *testing.T) {
	tests := []struct {
		name, provider, model, level string
		want                         string
		// refusal is the refusal the error wraps, nil for a failure that
		// is no refusal of pi's.
		refusal error
	}{
		{"held", "anthropic", "claude-haiku-4-5", "high", "", nil},
		{"the catalogue's default level", "anthropic", "claude-haiku-4-5", "", "", nil},
		{"a level the model lacks", "anthropic", "claude-haiku-4-5", "max", "holds anthropic/claude-haiku-4-5@high", ErrEffortNotApplied},
		{"a model pi does not know", "anthropic", "no-such-model", "high", "Model not found", ErrModelRefused},
		{"no level for a model outside the catalogue", "anthropic", "no-such-model", "", "not in pi's catalogue", ErrModelRefused},
		{"another model held after set_model", "anthropic", "elsewhere-model", "high", "holds anthropic/claude-haiku-4-5@high", ErrModelRefused},
		{"pi's stream ending during set_model", "anthropic", "dying-model", "high", "RPC stream ended", nil},
		{"set_model unanswered", "anthropic", "unanswered-model", "high", "no answer", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			p, _, _, err := spawnFake(t, f, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tt.model == "unanswered-model" {
				// A command pi never answers ends at the RPC command
				// timeout, shortened once pi is up.
				p.timeouts.RPCCommand = 300 * time.Millisecond
			}
			err = p.SetModel(context.Background(), tt.provider, tt.model, tt.level)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("SetModel = %v", err)
				}
				s, err := p.State(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				if s.ModelID != tt.model || s.ThinkingLevel == "" {
					t.Errorf("pi holds %+v", s)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("SetModel = %v, want an error naming %q", err, tt.want)
			}
			for _, refusal := range []error{ErrModelRefused, ErrEffortNotApplied} {
				if errors.Is(err, refusal) != (refusal == tt.refusal) {
					t.Errorf("SetModel = %v: errors.Is(%v) = %v, want it to wrap %v alone", err, refusal, errors.Is(err, refusal), tt.refusal)
				}
			}
		})
	}
}

func TestCall_RefusedAndAfterStop(t *testing.T) {
	f := newFixture(t)
	p, _, _, err := spawnFake(t, f, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var rpcErr *RPCError
	if _, err := p.Call(context.Background(), map[string]any{"type": "bogus"}); !errors.As(err, &rpcErr) || rpcErr.Command != "bogus" {
		t.Errorf("Call(bogus) = %v, want an *RPCError", err)
	}
	if err := p.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Call(context.Background(), map[string]any{"type": "get_state"}); err == nil {
		t.Error("Call after Stop succeeded")
	}
}

// TestKeyProvidersAreTheCredentialProviders: piruntime's key table and
// Narvi's credential table hold one set of providers. Each one's key
// variable is among those the credential table owns for it, so it is
// reserved (sandboxsecret.ValidateNotReserved): no sandbox secret or
// automation env var can take a name pi's environment holds a key under,
// which the commands pi runs have unset.
func TestKeyProvidersAreTheCredentialProviders(t *testing.T) {
	if keys, providers := len(piruntime.KeyEnvNames()), len(providercredential.AllProviders); keys != providers {
		t.Errorf("piruntime holds %d key variables, one per provider, and the credential table %d providers", keys, providers)
	}
	for _, p := range providercredential.AllProviders {
		name, ok := piruntime.KeyEnvName(string(p))
		if !ok {
			t.Errorf("provider %s has no key variable", p)
			continue
		}
		if !slices.Contains(providercredential.EnvVarNames(p), name) {
			t.Errorf("pi reads %s's key from %s, which the credential table does not own for it: %v", p, name, providercredential.EnvVarNames(p))
		}
		if err := sandboxsecret.ValidateNotReserved(name); !errors.Is(err, sandboxsecret.ErrNameReservedProviderCredential) {
			t.Errorf("%s, %s's key variable, is not reserved for the credential: %v", name, p, err)
		}
		if _, err := piruntime.Env(piruntime.Environment{Home: "/h", TmpDir: "/t", CommandEnvPath: "/c", APIKeys: []piruntime.APIKey{{Provider: string(p), Key: "k"}}}); err != nil {
			t.Errorf("provider %s: %v", p, err)
		}
	}
}

func mustMkdirAll(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

// TestSpawn_UnknownDialogIsCancelled: a dialog request no handler claims
// is answered cancelled at once, so the extension that asked goes on and
// pi becomes ready; a line that is not a record is dropped and counted;
// a claimed dialog is left to its handler.
func TestSpawn_UnknownDialogIsCancelled(t *testing.T) {
	f := newFixture(t)
	var events []string
	var mu sync.Mutex
	p, _, _, err := spawnFake(t, f, "dialog-first", func(cfg *Config) {
		cfg.OnEvent = func(raw json.RawMessage) {
			mu.Lock()
			events = append(events, string(raw))
			mu.Unlock()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.State(context.Background()); err != nil {
		t.Fatal(err)
	}
	dropped, cancelled := p.Counts()
	if dropped != 1 || cancelled != 1 {
		t.Errorf("Counts() = %d dropped, %d dialogs cancelled; want 1 and 1", dropped, cancelled)
	}
	if got, _ := p.rpc.status("fake"); got != "dialog cancelled" {
		t.Errorf("the fake saw %q, want its dialog answered cancelled", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) == 0 || !strings.Contains(events[0], `"method":"select"`) {
		t.Errorf("OnEvent saw %q, want the dialog request first", events)
	}

	claimed := 0
	f2 := newFixture(t)
	if _, _, _, err := spawnFake(t, f2, "dialog-first", func(cfg *Config) {
		cfg.OnDialog = func(_, _ string, _ json.RawMessage) bool { claimed++; return true }
		cfg.Timeouts.Readiness = 2 * time.Second
		cfg.Timeouts.StopGrace = time.Second
	}); err == nil || claimed != 1 {
		t.Errorf("a claimed dialog left unanswered: Spawn = %v, claimed %d; want the fake never ready and one claim", err, claimed)
	}
}

// TestKill_EndsTheReaper: Kill SIGKILLs a running reaper's process group at
// once, without the stop grace; Stop then confirms the exit, and a later
// Kill, the reaper seen exited, signals nothing.
func TestKill_EndsTheReaper(t *testing.T) {
	f := newFixture(t)
	p, _, _, err := spawnFake(t, f, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Kill(); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, exited := p.Exited(); exited {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the reaper still runs after Kill")
		}
		time.Sleep(10 * time.Millisecond)
	}
	res, _ := p.Exited()
	if res.ExitCode == 0 && res.Err == nil {
		t.Errorf("the reaper exited %+v, want killed", res)
	}
	_ = p.Stop(context.Background())
	if err := p.Kill(); err != nil {
		t.Errorf("Kill after the exit: %v", err)
	}
}

// TestStop_ReaperExitsOnItsOwn: a reaper that exits on its own after Stop
// saw it running, before the supervisor stops it, ends Stop at its exit,
// well inside the reaper-exit bound the supervisor otherwise waits out for
// a leader it finds already gone.
func TestStop_ReaperExitsOnItsOwn(t *testing.T) {
	tests := []struct {
		name string
		// exit makes the reaper exit without Stop.
		exit func(p *Process)
	}{
		{"pi ends at its input's end", func(p *Process) { _ = p.stdin.Close() }},
		{"Kill lands", func(p *Process) { _ = p.Kill() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			p, _, _, err := spawnFake(t, f, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			bound := p.timeouts.ReaperExit
			exitedFirst := false
			previous := beforeReaperStop
			t.Cleanup(func() { beforeReaperStop = previous })
			beforeReaperStop = func(p *Process) {
				tt.exit(p)
				ctx, cancel := context.WithTimeout(context.Background(), bound/2)
				defer cancel()
				_, err := p.proc.Wait(ctx)
				exitedFirst = err == nil
			}
			started := time.Now()
			if err := p.Stop(context.Background()); err != nil {
				t.Errorf("Stop = %v", err)
			}
			took := time.Since(started)
			if !exitedFirst {
				t.Fatal("the reaper did not exit on its own before the supervisor's stop")
			}
			if took >= bound/2 {
				t.Errorf("Stop took %s, want well under the reaper-exit bound %s", took, bound)
			}
		})
	}
}
