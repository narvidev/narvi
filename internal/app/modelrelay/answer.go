package modelrelay

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/modelrelay"
	"github.com/narvidev/narvi/internal/platform"
)

// Answer is an answer that is no stream: an error, in the provider's own
// shape, which the host's client reads as the provider's.
type Answer struct {
	Status int
	// RetryAfter and ShouldRetry are the headers that tell the client whether
	// and when to try again, "" for none. pi reads ShouldRetry first, then
	// the status, then the error's text.
	RetryAfter, ShouldRetry string
	Body                    []byte
}

// final is an answer that trying again cannot change.
func final(status int, kind, message string) Answer {
	return Answer{Status: status, ShouldRetry: "false", Body: modelrelay.AnthropicError(kind, "model relay: "+message)}
}

// passing is an answer worth another try, after so many seconds.
func passing(status int, after, kind, message string) Answer {
	return Answer{Status: status, RetryAfter: after, ShouldRetry: "true", Body: modelrelay.AnthropicError(kind, "model relay: "+message)}
}

var unreachable = passing(http.StatusServiceUnavailable, "", modelrelay.AnthropicAPIError, "the provider could not be reached")

// refusal is the answer to a call the relay does not make. It names the
// field or the bound at fault, never a value of the request, and says of a
// token only that it is refused.
func (r *Relay) refusal(ctx context.Context, err error) Answer {
	log := platform.Logger(ctx)
	var (
		refused *modelrelay.Refusal
		denied  *Denial
	)
	switch {
	case errors.As(err, &refused):
		countRefusal(ctx, refused.Reason)
		log.Warn("modelrelay: request refused", "reason", string(refused.Reason), "field", refused.Field)
		return final(http.StatusBadRequest, modelrelay.AnthropicInvalidRequest, string(refused.Reason)+": "+refused.Field)
	case errors.As(err, &denied):
		countRefusal(ctx, denied.Reason)
		log.Warn("modelrelay: call denied", "reason", string(denied.Reason))
		switch denied.Reason {
		case reasonReplicaFull, reasonShuttingDown:
			return passing(http.StatusServiceUnavailable, "2", modelrelay.AnthropicOverloaded, "too many calls at once")
		case modelrelay.ReasonCallsInFlight, modelrelay.ReasonCeilingHeld:
			return passing(http.StatusTooManyRequests, "5", modelrelay.AnthropicRateLimit, "too many calls of this review at once")
		case modelrelay.ReasonCeiling:
			// "out of budget" is what pi takes for an error no retry lifts.
			return final(http.StatusPaymentRequired, modelrelay.AnthropicBilling, fmt.Sprintf(
				"out of budget: this review is charged %s of its %s, and this call could cost %s",
				dollars(denied.Charged), dollars(denied.Ceiling), dollars(denied.Reservation)))
		case modelrelay.ReasonCallLimit:
			return final(http.StatusPaymentRequired, modelrelay.AnthropicBilling, "out of budget: this review has made every call it may")
		case modelrelay.ReasonModelNotAllowed:
			return final(http.StatusBadRequest, modelrelay.AnthropicInvalidRequest, string(denied.Reason)+": model")
		default:
			return final(http.StatusUnauthorized, modelrelay.AnthropicAuthentication, "the token is refused")
		}
	case errors.Is(err, ErrBodyTooLarge):
		return final(http.StatusRequestEntityTooLarge, modelrelay.AnthropicTooLarge, "the request is too large")
	case errors.Is(err, ErrBodySlow):
		return passing(http.StatusRequestTimeout, "", modelrelay.AnthropicTimeout, "the request did not come in time")
	case errors.Is(err, ErrBodyBroken):
		return final(http.StatusBadRequest, modelrelay.AnthropicInvalidRequest, "the request's body did not come whole")
	case errors.Is(err, ErrNoKey):
		log.Error("modelrelay: no API key of the deployment serves this review's provider", "error", err)
		return final(http.StatusForbidden, modelrelay.AnthropicPermission, "this deployment has no API key a review can use for this provider")
	default:
		if ctx.Err() == nil {
			log.Error("modelrelay: the call could not be prepared", "error", err)
		}
		return passing(http.StatusInternalServerError, "", modelrelay.AnthropicAPIError, "internal error")
	}
}

// providerAnswer is what the host is told of an answer of the provider's
// that is no stream: its status and its type, in the relay's own words. The
// provider's could quote the request, name the deployment's account or repeat
// its key. The few that pi acts on, on a request refused for what it holds,
// are said again from a closed list (modelrelay.ReadableRefusal). A failure on the provider's side is a 503 here,
// whatever its status: it is not this control plane's, and its alert on
// server errors counts every other 5xx.
func (r *Relay) providerAnswer(ctx context.Context, resp ports.ModelResponse, body []byte) Answer {
	kind, message := modelrelay.ReadAnthropicError(body)
	platform.Logger(ctx).Warn("modelrelay: the provider did not answer the call", "http_status", resp.Status, "type", kind)
	switch s := resp.Status; {
	case s == http.StatusBadRequest || s == http.StatusRequestEntityTooLarge:
		if kind == "" {
			kind = modelrelay.AnthropicInvalidRequest
		}
		says := "the provider refused the request"
		if part := modelrelay.ReadableRefusal(message); part != "" {
			says += ": " + part
		}
		return final(s, kind, says)
	case s == http.StatusUnauthorized || s == http.StatusForbidden:
		return final(http.StatusForbidden, modelrelay.AnthropicPermission, "the provider refused the deployment's API key")
	case s == http.StatusPaymentRequired:
		return final(s, modelrelay.AnthropicBilling, "the provider refused the deployment's account")
	case s == http.StatusNotFound:
		return final(s, modelrelay.AnthropicNotFound, "the provider does not know this model")
	case s == http.StatusTooManyRequests:
		return Answer{
			Status: s, RetryAfter: resp.RetryAfter, ShouldRetry: resp.ShouldRetry,
			Body: modelrelay.AnthropicError(modelrelay.AnthropicRateLimit, "model relay: the provider limits the deployment's calls"),
		}
	case s >= 500 || s == http.StatusOK || s == http.StatusRequestTimeout || s == http.StatusConflict:
		if kind == "" {
			kind = modelrelay.AnthropicAPIError
		}
		return Answer{
			Status: http.StatusServiceUnavailable, RetryAfter: resp.RetryAfter, ShouldRetry: resp.ShouldRetry,
			Body: modelrelay.AnthropicError(kind, "model relay: the provider failed"),
		}
	default:
		return final(http.StatusBadRequest, modelrelay.AnthropicInvalidRequest, fmt.Sprintf("the provider answered with status %d", s))
	}
}

// dollars writes m for a person, to the cent above.
func dollars(m modelrelay.MicroUSD) string {
	cents := (int64(m) + 9_999) / 10_000
	return fmt.Sprintf("$%d.%02d", cents/100, cents%100)
}
