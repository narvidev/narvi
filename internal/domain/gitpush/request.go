package gitpush

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
)

// MaxShallowLines bounds the "shallow <oid>" lines a receive-pack request
// may open with: a push from a shallow clone names its shallow commits,
// and nothing legitimate names more than this many.
const MaxShallowLines = 1000

// MaxCommands bounds the commands a request may carry before the parser
// stops reading. DecideReceivePack lets exactly one through; the bound
// only keeps a request that names many from being buffered whole.
const MaxCommands = 64

// MaxRequestPkts is the most pkt-lines a request's command section can
// span, its flush included: the most a caller buffers before it gives up.
const MaxRequestPkts = MaxShallowLines + MaxCommands + 1

// Command is one ref update: the ref's old and new object ids, as the
// pushing client states them, and the ref's full name.
type Command struct {
	Old string
	New string
	Ref string
}

// ReceivePackRequest is the command section of a git-receive-pack
// request, everything before its packfile.
type ReceivePackRequest struct {
	// Shallow is every "shallow <oid>" line, in order.
	Shallow []string
	// Commands is every ref update, in order.
	Commands []Command
	// Capabilities is what the client asked for, from the first
	// command's NUL-separated tail, in order.
	Capabilities []string
	// PushCert reports that the request opens a signed push certificate
	// rather than a command list.
	PushCert bool
	// FlushOnly reports that the section is a single flush: git's own
	// probe before a chunked push, which updates nothing.
	FlushOnly bool
}

// ErrMalformedRequest reports a command section that is not one git
// writes.
var ErrMalformedRequest = errors.New("gitpush: malformed receive-pack request")

// ParseReceivePackRequest parses the command section that opens prefix,
// up to and including its flush, and reports how many bytes it spans;
// prefix's remaining bytes are the packfile, which this never reads.
// ErrShortPkt means prefix ends before the flush. A request that opens a
// push certificate is reported (PushCert) as soon as its first pkt-line
// is read, without reading the certificate.
func ParseReceivePackRequest(prefix []byte) (ReceivePackRequest, int, error) {
	var req ReceivePackRequest
	off := 0
	for pkts := 0; ; pkts++ {
		if pkts >= MaxRequestPkts {
			return ReceivePackRequest{}, 0, fmt.Errorf("%w: more than %d pkt-lines before the flush", ErrMalformedRequest, MaxRequestPkts)
		}
		payload, kind, n, err := NextPkt(prefix[off:])
		if err != nil {
			return ReceivePackRequest{}, 0, err
		}
		off += n
		switch kind {
		case PktFlush:
			req.FlushOnly = pkts == 0
			return req, off, nil
		case PktData:
		default:
			return ReceivePackRequest{}, 0, fmt.Errorf("%w: a protocol v2 pkt-line", ErrMalformedRequest)
		}
		line := bytes.TrimSuffix(payload, []byte("\n"))

		if oid, ok := bytes.CutPrefix(line, []byte("shallow ")); ok {
			if len(req.Commands) > 0 {
				return ReceivePackRequest{}, 0, fmt.Errorf("%w: a shallow line after a command", ErrMalformedRequest)
			}
			if len(req.Shallow) >= MaxShallowLines {
				return ReceivePackRequest{}, 0, fmt.Errorf("%w: more than %d shallow lines", ErrMalformedRequest, MaxShallowLines)
			}
			req.Shallow = append(req.Shallow, string(oid))
			continue
		}

		if len(req.Commands) == 0 {
			if head, _, _ := bytes.Cut(line, []byte{0}); bytes.Equal(head, []byte("push-cert")) {
				req.PushCert = true
				return req, off, nil
			}
		}
		if len(req.Commands) >= MaxCommands {
			return ReceivePackRequest{}, 0, fmt.Errorf("%w: more than %d commands", ErrMalformedRequest, MaxCommands)
		}

		cmdPart, capPart, hasCaps := bytes.Cut(line, []byte{0})
		if hasCaps {
			if len(req.Commands) > 0 {
				return ReceivePackRequest{}, 0, fmt.Errorf("%w: capabilities on a command other than the first", ErrMalformedRequest)
			}
			req.Capabilities = strings.Fields(string(capPart))
		}
		fields := strings.Split(string(cmdPart), " ")
		if len(fields) != 3 || fields[0] == "" || fields[1] == "" || fields[2] == "" {
			return ReceivePackRequest{}, 0, fmt.Errorf("%w: a command that is not \"<old> <new> <ref>\"", ErrMalformedRequest)
		}
		req.Commands = append(req.Commands, Command{Old: fields[0], New: fields[1], Ref: fields[2]})
	}
}
