package ports

import (
	"context"
	"errors"
	"io"
)

// ErrModelNotSent is what a ModelProvider's error wraps when no connection to
// the provider was obtained: nothing of the call left, so nothing is billed.
var ErrModelNotSent = errors.New("ports: the model call was not sent")

// ModelProvider sends one model call the model relay admitted (technical plan
// §45.5) and gives its answer back unread. An implementation is one
// provider's transport: it holds the provider's address, which no request
// chooses, follows no redirect, and sends nothing but what ModelRequest
// carries and its own fixed headers. It never retries a call that may have
// been received, and it never logs a key or a body.
//
// The call ends with ctx: a cancelled one stops the provider's answer.
type ModelProvider interface {
	Send(ctx context.Context, r ModelRequest) (ModelResponse, error)
}

// ModelRequest is a call as it leaves.
type ModelRequest struct {
	// Key is the deployment's credential for the provider.
	Key string
	// Body is the request. An implementation keeps no hold of it once Send
	// has returned and the provider has it: the relay bounds the bodies a
	// replica holds, and an answer lasts minutes.
	Body []byte
	// Features are the provider's optional features to turn on, by name.
	Features []string
}

// ModelResponse is the provider's answer. The caller closes Body.
type ModelResponse struct {
	Status int
	// Stream is set when the answer is a stream of events.
	Stream bool
	// RetryAfter and ShouldRetry are the provider's own words on trying
	// again, "" when it says nothing.
	RetryAfter, ShouldRetry string
	Body                    io.ReadCloser
}
