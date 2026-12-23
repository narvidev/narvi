// Package modelprovider sends the model relay's calls to the providers it
// serves (technical plan §45.5), one implementation of ports.ModelProvider
// per provider.
package modelprovider

import (
	"bytes"
	"context"
	"fmt"
	"mime"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"

	"github.com/narvidev/narvi/internal/app/ports"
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
func NewAnthropic() *Anthropic {
	return newAnthropic(anthropicOrigin)
}

func newAnthropic(origin string) *Anthropic {
	transport := http.DefaultTransport.(*http.Transport).Clone()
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
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.origin+anthropicPath, bytes.NewReader(r.Body))
	if err != nil {
		return ports.ModelResponse{}, fmt.Errorf("modelprovider: build the call: %w: %w", ports.ErrModelNotSent, err)
	}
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
