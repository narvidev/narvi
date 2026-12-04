package gitpush

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
)

// AllowedCapabilities is every receive-pack capability the endpoint lets
// a client see and ask for. Each is one the endpoint can forward without
// reading past the command section: status reporting, side-band
// progress, delta encoding, atomicity of a one-command push, and the
// informational agent, object-format and session-id. Dropped, among
// others: push-options (free-form strings the code host acts on),
// push-cert (a signed certificate section), delete-refs (a deletion is
// never the session's delivery), and any capability this list does not
// know, so a capability the code host adds later stays off until it is
// judged.
var AllowedCapabilities = []string{
	"report-status",
	"report-status-v2",
	"side-band-64k",
	"quiet",
	"ofs-delta",
	"atomic",
	"agent",
	"object-format",
	"session-id",
}

// capabilityAllowed reports whether a capability's name (the part
// before any "=") is in AllowedCapabilities.
func capabilityAllowed(name string) bool {
	return slices.Contains(AllowedCapabilities, name)
}

// FilterCapabilities keeps the space-separated capabilities in caps
// whose name is in AllowedCapabilities, in order.
func FilterCapabilities(caps string) string {
	kept := make([]string, 0, len(AllowedCapabilities))
	for _, c := range strings.Fields(caps) {
		name, _, _ := strings.Cut(c, "=")
		if capabilityAllowed(name) {
			kept = append(kept, c)
		}
	}
	return strings.Join(kept, " ")
}

// serviceLine is the first pkt-line of a smart-HTTP receive-pack
// advertisement.
const serviceLine = "# service=git-receive-pack\n"

// FilterAdvertisementHead rewrites the head of a receive-pack ref
// advertisement: its service pkt-line, the flush after it, and the first
// ref pkt-line, which carries the capabilities after a NUL. It returns
// the same three pkt-lines with the capabilities narrowed to
// AllowedCapabilities, and how many bytes of head they span; every byte
// after them, every other ref included, is the caller's to forward
// unchanged. ErrShortPkt means head ends before the first ref pkt-line
// does. An advertisement that is not of that shape is refused: the
// endpoint never forwards one it could not narrow.
func FilterAdvertisementHead(head []byte) (out []byte, n int, err error) {
	payload, kind, used, err := NextPkt(head)
	if err != nil {
		return nil, 0, err
	}
	if kind != PktData || string(payload) != serviceLine {
		return nil, 0, fmt.Errorf("%w: the advertisement does not open with %q", ErrMalformedPkt, strings.TrimSpace(serviceLine))
	}
	n += used
	_, kind, used, err = NextPkt(head[n:])
	if err != nil {
		return nil, 0, err
	}
	if kind != PktFlush {
		return nil, 0, fmt.Errorf("%w: no flush after the service line", ErrMalformedPkt)
	}
	n += used
	payload, kind, used, err = NextPkt(head[n:])
	if err != nil {
		return nil, 0, err
	}
	if kind != PktData {
		return nil, 0, fmt.Errorf("%w: the advertisement has no first ref", ErrMalformedPkt)
	}
	ref, caps, ok := bytes.Cut(bytes.TrimSuffix(payload, []byte("\n")), []byte{0})
	if !ok {
		return nil, 0, fmt.Errorf("%w: the first ref carries no capabilities", ErrMalformedPkt)
	}
	n += used

	out = append(out, head[:n-used]...)
	line := append(append(append([]byte{}, ref...), 0), FilterCapabilities(string(caps))...)
	line = append(line, '\n')
	out, err = AppendPkt(out, line)
	if err != nil {
		return nil, 0, err
	}
	return out, n, nil
}
