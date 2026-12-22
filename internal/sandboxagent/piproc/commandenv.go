package piproc

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/narvidev/narvi/internal/domain/sandboxsecret"
	"github.com/narvidev/narvi/piruntime"
)

// commandEnvGuard is exported by the command environment file the first
// time a bash reads it, so a nested bash, which reads BASH_ENV again, keeps
// whatever a script changed. It is in the reserved NARVI_ namespace, which
// no sandbox secret or automation env var can take.
const commandEnvGuard = "NARVI_PI_COMMAND_ENV"

// shellName is a name bash can export. Automation env vars may be
// lowercase; sandbox secrets are uppercase.
var shellName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// WriteCommandEnv writes the file BASH_ENV names in pi's environment
// (piruntime.CommandEnvPath in the image): entries, "NAME=VALUE" each, as
// the commands pi runs see them, HOME set back to runtimeHome, the runtime's
// own home (pi's process runs with an empty one of its own), TMPDIR unset
// so they use the system's temporary directory rather than pi's, and pi's
// own provider keys unset (keyNames): a key variable no session entry can
// hold after the entries, whatever they hold; one a sandbox secret or an
// automation env var can still take before them, so pi's own key never
// reaches a command while an entry of that name still does, as before pi
// took a key under it (docs/DECISIONS.md). entries
// is what reached OpenCode's commands before pi (automation env vars, then
// sandbox secrets, cloud identity and kubeconfig, a later entry winning),
// without OpenCode's config. The file is root-owned and readable by the
// runtime's group only. It is a guard against a command printing a key,
// not a boundary: pi and its commands share a user (docs/DECISIONS.md).
func WriteCommandEnv(path, runtimeHome string, entries []string, own Ownership) error {
	data, err := commandEnv(runtimeHome, entries)
	if err != nil {
		return err
	}
	return writeRootFile(path, data, own)
}

// commandEnv renders the command environment file.
func commandEnv(runtimeHome string, entries []string) ([]byte, error) {
	if !filepath.IsAbs(runtimeHome) || filepath.Clean(runtimeHome) != runtimeHome {
		return nil, fmt.Errorf("piproc: the runtime's home %q is not a clean absolute path", runtimeHome)
	}
	open, reserved := keyNames()
	var b strings.Builder
	b.WriteString("# Written by the sandbox agent before pi starts; every bash pi runs reads it through BASH_ENV.\n")
	fmt.Fprintf(&b, "if [ -z \"${%s:-}\" ]; then\n", commandEnvGuard)
	fmt.Fprintf(&b, "export %s=1\n", commandEnvGuard)
	if len(open) > 0 {
		fmt.Fprintf(&b, "unset %s\n", strings.Join(open, " "))
	}
	for _, entry := range entries {
		name, value, ok := strings.Cut(entry, "=")
		switch {
		case !ok || !shellName.MatchString(name):
			return nil, fmt.Errorf("piproc: command environment entry %q is not NAME=VALUE with a name bash can export", redactEntry(entry))
		case name == commandEnvGuard || name == "HOME" || name == "TMPDIR":
			return nil, fmt.Errorf("piproc: command environment entry names %s, which this file sets itself", name)
		case strings.ContainsRune(value, 0):
			return nil, fmt.Errorf("piproc: command environment entry %s holds a NUL", name)
		}
		fmt.Fprintf(&b, "export %s=%s\n", name, shellQuote(value))
	}
	fmt.Fprintf(&b, "export HOME=%s\n", shellQuote(runtimeHome))
	b.WriteString("unset TMPDIR\n")
	fmt.Fprintf(&b, "unset %s\n", strings.Join(reserved, " "))
	b.WriteString("fi\n")
	return []byte(b.String()), nil
}

// keyNames splits piruntime.KeyEnvNames, sorted, by whether a session
// entry can hold the name: reserved, a name no sandbox secret or
// automation env var can take (sandboxsecret.ValidateNotReserved, §27.1:
// the credential table's), and open, every other: the admitted providers'
// variables, until the change that adds those providers to the credential
// table reserves them, which moves them to reserved (docs/DECISIONS.md).
func keyNames() (open, reserved []string) {
	for _, name := range piruntime.KeyEnvNames() {
		if sandboxsecret.ValidateNotReserved(name) != nil {
			reserved = append(reserved, name)
		} else {
			open = append(open, name)
		}
	}
	return open, reserved
}

// shellQuote quotes s for bash: inside single quotes nothing is special
// but the single quote itself, closed, escaped and reopened.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// redactEntry keeps an entry's name and drops its value, which may be a
// secret, from an error.
func redactEntry(entry string) string {
	name, _, _ := strings.Cut(entry, "=")
	return name + "=..."
}
