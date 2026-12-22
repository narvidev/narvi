package piproc

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/piruntime"
)

func TestCommandEnv_Golden(t *testing.T) {
	got, err := commandEnv("/home/run'time", []string{"API_TOKEN=s3cr'et", "https_proxy=http://proxy:3128", "MULTI=a\nb"})
	if err != nil {
		t.Fatal(err)
	}
	want := `# Written by the sandbox agent before pi starts; every bash pi runs reads it through BASH_ENV.
if [ -z "${NARVI_PI_COMMAND_ENV:-}" ]; then
export NARVI_PI_COMMAND_ENV=1
unset AI_GATEWAY_API_KEY BASETEN_API_KEY CEREBRAS_API_KEY DEEPSEEK_API_KEY FIREWORKS_API_KEY GROQ_API_KEY HF_TOKEN MINIMAX_API_KEY MINIMAX_CN_API_KEY MISTRAL_API_KEY MOONSHOT_API_KEY OPENROUTER_API_KEY TOGETHER_API_KEY XAI_API_KEY XIAOMI_API_KEY
export API_TOKEN='s3cr'\''et'
export https_proxy='http://proxy:3128'
export MULTI='a
b'
export HOME='/home/run'\''time'
unset TMPDIR
unset ANTHROPIC_API_KEY GEMINI_API_KEY OPENAI_API_KEY
fi
`
	if string(got) != want {
		t.Errorf("commandEnv =\n%s\nwant\n%s", got, want)
	}
}

func TestCommandEnv_Refuses(t *testing.T) {
	tests := []struct {
		name, entry, want string
	}{
		{"no =", "NAME", "NAME=VALUE"},
		{"a name bash cannot export", "A-B=x", "NAME=VALUE"},
		{"a name starting with a digit", "1A=x", "NAME=VALUE"},
		{"the guard", "NARVI_PI_COMMAND_ENV=", "sets itself"},
		{"HOME", "HOME=/tmp", "sets itself"},
		{"TMPDIR", "TMPDIR=/tmp/x", "sets itself"},
		{"a NUL", "A=x\x00y", "NUL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := commandEnv("/home/runtime", []string{tt.entry})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("commandEnv(%q) error = %v, want one naming %q", tt.entry, err, tt.want)
			}
		})
	}
	if _, err := commandEnv("/home/runtime", []string{"A-B=topsecret"}); err == nil || strings.Contains(err.Error(), "topsecret") {
		t.Errorf("a refusal leaks the value: %v", err)
	}
	for _, home := range []string{"", "home", "/home/../etc"} {
		if _, err := commandEnv(home, nil); err == nil {
			t.Errorf("commandEnv accepted the runtime home %q", home)
		}
	}
}

// TestCommandEnv_BashReadsIt runs the file the way pi's commands do, a bash
// started with BASH_ENV naming it: every value arrives byte for byte, pi's
// own provider keys are gone, each provider's in pi's generated catalogue;
// an entry under a variable the credential table reserves is gone too,
// while one under an admitted provider's (HF_TOKEN, from a sandbox
// secret) reaches the command until the credential table reserves it;
// and a nested bash keeps what a script changed.
func TestCommandEnv_BashReadsIt(t *testing.T) {
	bash, err := exec.LookPath("/bin/bash")
	if err != nil {
		t.Skip("no /bin/bash")
	}
	values := map[string]string{
		"QUOTE":       `it's "quoted" $HOME ` + "`id`" + ` \n`,
		"https_proxy": "http://127.0.0.1:9",
		"LINES2":      "one\ntwo",
	}
	var entries []string
	for _, name := range []string{"QUOTE", "https_proxy", "LINES2"} {
		entries = append(entries, name+"="+values[name])
	}
	// keyEnv is pi's own environment, one key per provider pi takes one
	// for, as piruntime.Env sets them.
	var keyEnv, keyNames []string
	for _, p := range modelcatalog.PiCatalog().Providers {
		if name, ok := piruntime.KeyEnvName(p.ID); ok {
			keyEnv = append(keyEnv, name+"=key-of-"+p.ID)
			keyNames = append(keyNames, name)
		}
	}
	if len(keyNames) < 4 {
		t.Fatalf("only %d providers with a key variable in pi's catalogue", len(keyNames))
	}
	entries = append(entries, "HF_TOKEN=a-sandbox-secret", "ANTHROPIC_API_KEY=an-entry")
	entered := map[string]string{"HF_TOKEN": "a-sandbox-secret"}
	path := filepath.Join(t.TempDir(), "command-env.sh")
	if err := WriteCommandEnv(path, "/home/runtime", entries, testOwnership()); err != nil {
		t.Fatal(err)
	}
	// bare is the file for a session with no entry, where no entry can
	// mask a key variable left set.
	bare := filepath.Join(t.TempDir(), "command-env.sh")
	if err := WriteCommandEnv(bare, "/home/runtime", nil, testOwnership()); err != nil {
		t.Fatal(err)
	}
	runWith := func(file, script string) string {
		t.Helper()
		cmd := exec.Command(bash, "-c", script)
		cmd.Env = append([]string{"PATH=/usr/bin:/bin", "HOME=/run/narvi/pi/home", "TMPDIR=/run/narvi/pi/tmp", "BASH_ENV=" + file}, keyEnv...)
		var out, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("bash -c %q: %v: %s", script, err, stderr.String())
		}
		return out.String()
	}
	run := func(script string) string {
		t.Helper()
		return runWith(path, script)
	}
	for name, want := range values {
		if got := run(`printf %s "$` + name + `"`); got != want {
			t.Errorf("$%s = %q, want %q", name, got, want)
		}
	}
	for _, name := range keyNames {
		want, ok := entered[name]
		if !ok {
			want = "unset"
		}
		if got := run(`printf %s "${` + name + `-unset}"`); got != want {
			t.Errorf("a command's %s = %q, want %q", name, got, want)
		}
		if got := runWith(bare, `printf %s "${`+name+`-unset}"`); got != "unset" {
			t.Errorf("with no entry, a command sees pi's key %s: %q", name, got)
		}
	}
	if got := run(`printf %s "$HOME"`); got != "/home/runtime" {
		t.Errorf("a command's HOME = %q, want the runtime's home", got)
	}
	if got := run(`printf %s "${TMPDIR-unset}"`); got != "unset" {
		t.Errorf("a command's TMPDIR = %q, want pi's unset", got)
	}
	if got := run(`export QUOTE=changed; bash -c 'printf %s "$QUOTE"'`); got != "changed" {
		t.Errorf("a nested bash reset a script's own change: %q", got)
	}
}

func TestWriteCommandEnv_OwnerAndMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "command-env.sh")
	if err := WriteCommandEnv(path, "/home/runtime", []string{"A=b"}, testOwnership()); err != nil {
		t.Fatal(err)
	}
	if err := checkRootReadable("command environment file", path, testOwnership()); err != nil {
		t.Error(err)
	}
	if err := WriteCommandEnv(path, "/home/runtime", []string{"bad name=x"}, testOwnership()); err == nil {
		t.Error("WriteCommandEnv wrote an entry bash cannot export")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte("export A='b'")) {
		t.Errorf("a refused write replaced the previous file: %s", raw)
	}
}
