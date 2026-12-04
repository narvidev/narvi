package gitpush

import (
	"fmt"
	"strings"
)

// RefusalError says why DecideReceivePack refused a request. Its text
// names the rule, never a credential, and is fit for a log line; the
// endpoint answers the client with a generic body.
type RefusalError struct {
	Reason string
}

func (e *RefusalError) Error() string { return "gitpush: refused: " + e.Reason }

func refuse(format string, args ...any) error {
	return &RefusalError{Reason: fmt.Sprintf(format, args...)}
}

// hashHexLen is the length of an object id, in hexadecimal digits, for
// each object format git knows.
var hashHexLen = map[string]int{"sha1": 40, "sha256": 64}

// DecideReceivePack decides whether req may reach the code host when the
// session's branch is branch: nil lets it through. The one update a
// sandbox's push may make is the fast path of a session's own delivery
// (technical plan §30.4): exactly one command, to exactly
// refs/heads/<branch>, that does not delete it, with well-formed object
// ids, asking only for capabilities in AllowedCapabilities, and no
// signed push certificate. A flush-only request (git's probe before a
// chunked push) updates nothing and passes.
//
// Whether the update is a fast-forward is not decided here: a command
// carries only the old and new ids, and ancestry would need the pack's
// commits. The pushing agent never forces, and the endpoint forwards the
// code host's advertisement unchanged, so git itself refuses a push
// behind its remote; a forced update of the session's own branch by
// another client holding the sandbox's bearer is the stated residual.
func DecideReceivePack(req ReceivePackRequest, branch string) error {
	if req.PushCert {
		return refuse("a signed push certificate")
	}
	if req.FlushOnly {
		return nil
	}
	if len(req.Commands) != 1 {
		return refuse("%d commands, want exactly one", len(req.Commands))
	}
	if branch == "" {
		return refuse("no session branch")
	}
	cmd := req.Commands[0]
	if want := "refs/heads/" + branch; cmd.Ref != want {
		return refuse("ref %q is not the session's branch %q", cmd.Ref, want)
	}

	format := "sha1"
	for _, c := range req.Capabilities {
		name, value, _ := strings.Cut(c, "=")
		if !capabilityAllowed(name) {
			return refuse("capability %q is not allowed", name)
		}
		if name == "object-format" {
			format = value
		}
	}
	n, ok := hashHexLen[format]
	if !ok {
		return refuse("object format %q", format)
	}
	for _, s := range req.Shallow {
		if !isHex(s, n) {
			return refuse("a shallow object id that is not %d hexadecimal digits", n)
		}
	}
	if !isHex(cmd.Old, n) || !isHex(cmd.New, n) {
		return refuse("an object id that is not %d hexadecimal digits", n)
	}
	if strings.Trim(cmd.New, "0") == "" {
		return refuse("a deletion of the session's branch")
	}
	return nil
}

// isHex reports whether s is exactly n lowercase hexadecimal digits, as
// git writes an object id.
func isHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
