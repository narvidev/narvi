// Package gitpush decides what the control plane's push endpoint
// (technical plan §30.4) lets through to the code host: the pkt-line
// framing of git's smart-HTTP protocol, the receive-pack request a
// sandbox's git sends, the one update that request may make, and the ref
// advertisement the code host answers with, its capabilities narrowed to
// the ones that endpoint can vouch for.
//
// Everything here works on byte slices the caller has already read: no
// I/O, no clock, no randomness (§11). The endpoint itself
// (internal/adapters/inbound/httpapi's gitpush.go) reads the bytes,
// asks this package, and streams the rest.
package gitpush

import (
	"errors"
	"fmt"
)

// MaxPktLen is the largest pkt-line git writes or accepts, its 4-byte
// length header included (git's LARGE_PACKET_MAX).
const MaxPktLen = 65520

// pktHeaderLen is the length of a pkt-line's hexadecimal length header.
const pktHeaderLen = 4

// PktKind is what one pkt-line is.
type PktKind int

const (
	// PktData carries a payload.
	PktData PktKind = iota
	// PktFlush is "0000": the end of a section.
	PktFlush
	// PktDelim is "0001", which only protocol v2 uses.
	PktDelim
	// PktResponseEnd is "0002", which only protocol v2 uses.
	PktResponseEnd
)

// ErrShortPkt reports that the bytes end before the pkt-line does: the
// caller reads more and asks again.
var ErrShortPkt = errors.New("gitpush: pkt-line incomplete")

// ErrMalformedPkt reports a length header that is not four hexadecimal
// digits, or names a length git never writes.
var ErrMalformedPkt = errors.New("gitpush: malformed pkt-line")

// PktLen reads a pkt-line's 4-byte length header: the whole pkt-line's
// length, header included, and its kind. A special pkt-line (flush,
// delim, response-end) is 4 bytes long. A data pkt-line is at least 5
// bytes long (an empty payload, "0004", is malformed, as git treats it)
// and at most MaxPktLen.
func PktLen(header []byte) (int, PktKind, error) {
	if len(header) < pktHeaderLen {
		return 0, 0, ErrShortPkt
	}
	n := 0
	for _, c := range header[:pktHeaderLen] {
		var v int
		switch {
		case c >= '0' && c <= '9':
			v = int(c - '0')
		case c >= 'a' && c <= 'f':
			v = int(c-'a') + 10
		case c >= 'A' && c <= 'F':
			v = int(c-'A') + 10
		default:
			return 0, 0, fmt.Errorf("%w: length header %q is not hexadecimal", ErrMalformedPkt, header[:pktHeaderLen])
		}
		n = n<<4 | v
	}
	switch {
	case n == 0:
		return pktHeaderLen, PktFlush, nil
	case n == 1:
		return pktHeaderLen, PktDelim, nil
	case n == 2:
		return pktHeaderLen, PktResponseEnd, nil
	case n <= pktHeaderLen:
		return 0, 0, fmt.Errorf("%w: length %d", ErrMalformedPkt, n)
	case n > MaxPktLen:
		return 0, 0, fmt.Errorf("%w: length %d exceeds %d", ErrMalformedPkt, n, MaxPktLen)
	}
	return n, PktData, nil
}

// NextPkt reads the first pkt-line of buf: its payload (nil for a special
// pkt-line), its kind, and the bytes it spans. ErrShortPkt means buf ends
// inside it.
func NextPkt(buf []byte) (payload []byte, kind PktKind, n int, err error) {
	n, kind, err = PktLen(buf)
	if err != nil {
		return nil, 0, 0, err
	}
	if len(buf) < n {
		return nil, 0, 0, ErrShortPkt
	}
	if kind != PktData {
		return nil, kind, n, nil
	}
	return buf[pktHeaderLen:n], PktData, n, nil
}

// AppendPkt appends payload to dst as one data pkt-line. A payload that
// is empty or too long for one pkt-line is refused.
func AppendPkt(dst, payload []byte) ([]byte, error) {
	n := len(payload) + pktHeaderLen
	if len(payload) == 0 || n > MaxPktLen {
		return dst, fmt.Errorf("%w: a payload of %d bytes", ErrMalformedPkt, len(payload))
	}
	const hexDigits = "0123456789abcdef"
	dst = append(dst, hexDigits[n>>12&0xf], hexDigits[n>>8&0xf], hexDigits[n>>4&0xf], hexDigits[n&0xf])
	return append(dst, payload...), nil
}

// AppendFlush appends a flush pkt-line to dst.
func AppendFlush(dst []byte) []byte {
	return append(dst, "0000"...)
}
