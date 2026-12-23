package decisiontrace

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
)

// The stored request (technical plan §52.4): a step's provider request,
// kept where every repository of its session opted in, cut at its spans'
// byte ranges into segments that a turn holds once each, and laid out by
// the step's ordered list of parts. Concatenated in order, the parts are
// the request, byte for byte: every labelled span is a part of its own
// kind, and each run of bytes between two spans (the request's frame:
// punctuation, keys, parameters) a part of kind FrameKind.

// FrameKind is the kind of a part no span labels.
const FrameKind = "frame"

// MaxRequestParts bounds a layout's parts: about as many of the shortest
// parts as one step_manifest carries within the event bound
// (platform.MaxEventFrameBytes; the contract tests hold the two together).
const MaxRequestParts = 10 * 1024

// MaxRequestBytes bounds the length a layout announces, the sum of its
// parts: what a read of a stored request may build. At most what one turn
// stores (platform.MaxTurnRequestStoreBytes, pinned by its tests), so a
// layout that cites a held segment many times reads no more than a turn
// may hold.
const MaxRequestBytes = 64 << 20

// RequestPart is one part of a stored request: the segment it is, by the
// sha256 of its bytes and their length, and the label of the span it
// holds (FrameKind and no ref for the bytes between spans).
type RequestPart struct {
	SHA256 string
	Bytes  int64
	Kind   string
	Ref    string
}

// RequestLayout is a step's stored request: its sha256, its length, and
// its parts in order.
type RequestLayout struct {
	SHA256 string
	Bytes  int64
	Parts  []RequestPart
}

// RequestSpan is a labelled byte range of a request, [Start, End).
type RequestSpan struct {
	Kind  string
	Ref   string
	Start int64
	End   int64
}

// RequestSegment is the bytes of one part, by their sha256.
type RequestSegment struct {
	SHA256 string
	Data   []byte
}

// InvalidLayoutError says why a layout or a cut was refused.
type InvalidLayoutError struct {
	Reason string
}

func (e *InvalidLayoutError) Error() string {
	return "decisiontrace: invalid request layout: " + e.Reason
}

func invalidLayout(format string, args ...any) error {
	return &InvalidLayoutError{Reason: fmt.Sprintf(format, args...)}
}

// Validate checks l: a hex sha256, a length of at most MaxRequestBytes,
// at most MaxRequestParts parts, each a non-empty segment named by its hex
// sha256 with a kind and an optional identifier ref, frame parts
// unlabelled, one length for each segment however often it is cited, and
// lengths that sum to the request's.
func (l RequestLayout) Validate() error {
	switch {
	case !digestPattern.MatchString(l.SHA256):
		return invalidLayout("the request's sha256 is not a hex sha256")
	case l.Bytes < 1:
		return invalidLayout("the request is empty")
	case l.Bytes > MaxRequestBytes:
		return invalidLayout("the request's %d bytes pass the bound of %d", l.Bytes, MaxRequestBytes)
	case len(l.Parts) == 0 || len(l.Parts) > MaxRequestParts:
		return invalidLayout("%d parts, want 1 to %d", len(l.Parts), MaxRequestParts)
	}
	var total int64
	sizes := make(map[string]int64, len(l.Parts))
	for i, p := range l.Parts {
		switch {
		case !digestPattern.MatchString(p.SHA256):
			return invalidLayout("part %d: sha256 is not a hex sha256", i)
		case p.Bytes < 1:
			return invalidLayout("part %d is empty", i)
		// Each part is bounded before it is summed: a length near the
		// largest int64 would wrap the sum.
		case p.Bytes > l.Bytes:
			return invalidLayout("part %d runs past the request's %d bytes", i, l.Bytes)
		case !kindPattern.MatchString(p.Kind):
			return invalidLayout("part %d: kind %q is not a kind", i, p.Kind)
		case p.Ref != "" && !stepIDPattern.MatchString(p.Ref):
			return invalidLayout("part %d: ref is not an identifier", i)
		case p.Kind == FrameKind && p.Ref != "":
			return invalidLayout("part %d: a frame part carries no ref", i)
		}
		if size, seen := sizes[p.SHA256]; seen && size != p.Bytes {
			return invalidLayout("part %d: its segment is cited with %d bytes and %d", i, size, p.Bytes)
		}
		sizes[p.SHA256] = p.Bytes
		total += p.Bytes
		if total > l.Bytes {
			return invalidLayout("the parts run past the request's %d bytes", l.Bytes)
		}
	}
	if total != l.Bytes {
		return invalidLayout("the parts hold %d bytes, the request %d", total, l.Bytes)
	}
	return nil
}

// Spans returns the labelled parts of l as byte ranges of the request,
// frame parts left out.
func (l RequestLayout) Spans() []RequestSpan {
	spans := make([]RequestSpan, 0, len(l.Parts))
	var at int64
	for _, p := range l.Parts {
		if p.Kind != FrameKind {
			spans = append(spans, RequestSpan{Kind: p.Kind, Ref: p.Ref, Start: at, End: at + p.Bytes})
		}
		at += p.Bytes
	}
	return spans
}

// Cut lays request out at spans, which must be in order, apart, non-empty
// and inside the request: each span a part, each gap between two a frame
// part. It returns the layout and the distinct segments in the order they
// first appear.
func Cut(request []byte, spans []RequestSpan) (RequestLayout, []RequestSegment, error) {
	size := int64(len(request))
	if size == 0 {
		return RequestLayout{}, nil, invalidLayout("the request is empty")
	}
	layout := RequestLayout{SHA256: hexSHA256(request), Bytes: size}
	var segments []RequestSegment
	seen := make(map[string]bool)
	add := func(data []byte, kind, ref string) {
		sum := hexSHA256(data)
		layout.Parts = append(layout.Parts, RequestPart{SHA256: sum, Bytes: int64(len(data)), Kind: kind, Ref: ref})
		if !seen[sum] {
			seen[sum] = true
			segments = append(segments, RequestSegment{SHA256: sum, Data: data})
		}
	}
	var at int64
	for i, s := range spans {
		if s.Start < at || s.End <= s.Start || s.End > size {
			return RequestLayout{}, nil, invalidLayout("span %d [%d, %d) is out of order, empty or outside %d bytes", i, s.Start, s.End, size)
		}
		if s.Kind == FrameKind {
			return RequestLayout{}, nil, invalidLayout("span %d is labelled %s", i, FrameKind)
		}
		if s.Start > at {
			add(request[at:s.Start], FrameKind, "")
		}
		add(request[s.Start:s.End], s.Kind, s.Ref)
		at = s.End
	}
	if at < size {
		add(request[at:], FrameKind, "")
	}
	if err := layout.Validate(); err != nil {
		return RequestLayout{}, nil, err
	}
	return layout, segments, nil
}

// ErrSegmentMissing is returned by Reconstitute when a part's segment is
// not held.
var ErrSegmentMissing = errors.New("decisiontrace: a segment of the request is not stored")

// ErrRequestCorrupt is returned by Reconstitute when the bytes it read do
// not match the request's sha256, or a segment's length its part's.
var ErrRequestCorrupt = errors.New("decisiontrace: the stored request does not match its digests")

// Reconstitute concatenates l's parts, reading each segment through
// segment, and checks the whole request's sha256: the bytes it returns
// are the request's, or it returns an error. Every segment's length is
// checked against its part's before the request is built, so what is
// allocated is what was read, never only what the layout announced; a
// segment's own digest is not checked apart: any changed or misplaced
// segment changes the whole request's.
func Reconstitute(l RequestLayout, segment func(sha256 string) ([]byte, bool)) ([]byte, error) {
	if err := l.Validate(); err != nil {
		return nil, err
	}
	parts := make([][]byte, len(l.Parts))
	for i, p := range l.Parts {
		data, ok := segment(p.SHA256)
		if !ok {
			return nil, ErrSegmentMissing
		}
		if int64(len(data)) != p.Bytes {
			return nil, ErrRequestCorrupt
		}
		parts[i] = data
	}
	out := make([]byte, 0, l.Bytes)
	for _, data := range parts {
		out = append(out, data...)
	}
	if hexSHA256(out) != l.SHA256 {
		return nil, ErrRequestCorrupt
	}
	return out, nil
}

func hexSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
