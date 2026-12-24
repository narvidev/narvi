// Package modelprovider sends the model relay's calls to the providers it
// serves (technical plan §45.5), one implementation of ports.ModelProvider
// per provider.
package modelprovider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/platform"
)

const (
	// anthropicOrigin and anthropicPath are where a call goes, the address
	// the pinned pi calls. No request and no setting changes either.
	anthropicOrigin = "https://api.anthropic.com"
	anthropicPath   = "/v1/messages?beta=true"
	// anthropicVersion is the version of the protocol the pinned pi speaks,
	// and so the one the relay's rules are written for.
	anthropicVersion = "2023-06-01"
)

// Anthropic sends a call to Anthropic's Messages API.
type Anthropic struct {
	client *http.Client
	origin string
}

var _ ports.ModelProvider = (*Anthropic)(nil)

// NewAnthropic builds an Anthropic on a transport of its own.
func NewAnthropic(timeouts platform.Timeouts) *Anthropic {
	return newAnthropic(anthropicOrigin, timeouts)
}

func newAnthropic(origin string, timeouts platform.Timeouts) *Anthropic {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = timeouts.ModelRelayIdleTimeout
	// Every call shares one HTTP/2 connection. When it dies in silence, the
	// calls on it are lost; these find it out, so the next one opens another.
	transport.HTTP2 = &http.HTTP2Config{SendPingTimeout: timeouts.ModelRelayPingInterval, PingTimeout: timeouts.ModelRelayPingTimeout}
	// Go asks for gzip by itself, and a compressed stream reaches its reader
	// in blocks, not as each event is written.
	transport.DisableCompression = true
	return &Anthropic{origin: origin, client: &http.Client{
		Transport: transport,
		// A redirect is the answer, never an address to send the key to.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Send implements ports.ModelProvider.
func (a *Anthropic) Send(ctx context.Context, r ports.ModelRequest) (ports.ModelResponse, error) {
	// A call given up before it began. On a connection already open, the
	// transport would say it got one all the same.
	if err := ctx.Err(); err != nil {
		return ports.ModelResponse{}, fmt.Errorf("modelprovider: %w: %w", ports.ErrModelNotSent, err)
	}
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.origin+anthropicPath, nil)
	if err != nil {
		return ports.ModelResponse{}, fmt.Errorf("modelprovider: build the call: %w: %w", ports.ErrModelNotSent, err)
	}
	payload := &payload{bytes: r.Body}
	defer payload.drop()
	req.ContentLength = int64(len(r.Body))
	req.Body, _ = payload.reader()
	req.GetBody = payload.reader
	req.Header.Set("X-Api-Key", r.Key)
	req.Header.Set("Anthropic-Version", anthropicVersion)
	if len(r.Features) > 0 {
		req.Header.Set("Anthropic-Beta", strings.Join(r.Features, ","))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("User-Agent", "narvi-model-relay")
	resp, err := a.client.Do(req)
	if err != nil {
		if !connected.Load() {
			return ports.ModelResponse{}, fmt.Errorf("modelprovider: %w: %w", ports.ErrModelNotSent, err)
		}
		return ports.ModelResponse{}, fmt.Errorf("modelprovider: call the provider: %w", err)
	}
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return ports.ModelResponse{
		Status:      resp.StatusCode,
		Stream:      media == "text/event-stream",
		RetryAfter:  resp.Header.Get("Retry-After"),
		ShouldRetry: resp.Header.Get("X-Should-Retry"),
		Body:        resp.Body,
	}, nil
}

// payload is a call's body, held no longer than it is needed. net/http keeps
// a request, and so its body, until the answer has been read to its end:
// minutes, for a stream. So the bytes are let go apart from it, the reader's
// too, once the provider has begun its answer: nothing sends them again, and
// a provider that answers before it has read them all has no use for the
// rest.
// Until then the transport may ask for them anew (GetBody), to repeat on
// another connection a call the provider said it did not take.
type payload struct {
	mu    sync.Mutex
	bytes []byte
	last  *payloadReader
}

var errBodyGone = errors.New("modelprovider: the call's body is gone")

func (p *payload) drop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bytes = nil
	if p.last != nil {
		_ = p.last.Close()
	}
}

func (p *payload) reader() (io.ReadCloser, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.bytes == nil {
		return nil, errBodyGone
	}
	p.last = &payloadReader{rest: p.bytes}
	return p.last, nil
}

// payloadReader reads the bytes once. The transport can close it while
// another of its goroutines reads. Closed before its end, it fails rather
// than ends: over HTTP/2, the transport would send an end as the body's own,
// and the provider would take half a call for a whole one.
type payloadReader struct {
	mu   sync.Mutex
	rest []byte
	cut  bool
}

func (r *payloadReader) Read(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cut {
		return 0, errBodyGone
	}
	if len(r.rest) == 0 {
		return 0, io.EOF
	}
	n := copy(b, r.rest)
	r.rest = r.rest[n:]
	return n, nil
}

func (r *payloadReader) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cut = r.cut || len(r.rest) > 0
	r.rest = nil
	return nil
}
