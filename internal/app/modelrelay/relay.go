package modelrelay

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/modelrelay"
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/platform"
)

// The bounds on what one replica holds for the calls it relays, whoever
// makes them.
const (
	// MaxBodyBytes is the longest request body the relay reads.
	MaxBodyBytes = 16 << 20
	// maxCalls is how many calls a replica relays at once.
	maxCalls = 16
	// maxHeldBytes bounds the bodies a replica holds at once, from their
	// first byte until the provider has begun its answer. A body is held
	// twice while it is admitted, as it came and as it leaves, and counts so:
	// 16 of the longest kind would be the whole memory a replica is given.
	maxHeldBytes = 64 << 20
	// maxErrorBytes bounds what is read of a provider's error.
	maxErrorBytes = 64 << 10
)

// Incoming is one request to relay.
type Incoming struct {
	Token string
	// Length is the body's announced length, below 0 when none was.
	Length int64
	// Body reads the body, once, when the relay has room for it. It returns
	// ErrBodyTooLarge past MaxBodyBytes and ErrBodySlow when it did not come
	// in time.
	Body func() ([]byte, error)
	// Features are the optional features the request asks for, as received.
	Features []string
}

// The errors of Incoming.Body the relay tells apart.
var (
	ErrBodyTooLarge = errors.New("modelrelay: the request body is too large")
	ErrBodySlow     = errors.New("modelrelay: the request body did not come in time")
)

// Host is the way back to whoever made the call. The relay uses it from one
// goroutine.
type Host interface {
	// Answer gives an answer that is no stream. Nothing else follows it.
	Answer(Answer)
	// Stream begins a stream of events.
	Stream() error
	// Write sends whole events, at once. An error means the host is gone. It
	// must not block for ever.
	Write(events []byte) error
}

// Relay makes the calls of review attempts (technical plan §45.5): Do is one
// call, from its token to its last event.
type Relay struct {
	ledger   *Service
	keys     Keys
	models   modelcatalog.Resolver
	added    modelcatalog.AddedReader
	provider ports.ModelProvider
	timeouts platform.Timeouts

	places, held *semaphore.Weighted
	// draining is set once this process shuts down, and cutting done once
	// Drain ends the calls in progress.
	draining atomic.Bool
	cutting  context.Context
	cut      context.CancelFunc
}

// NewRelay builds a Relay that calls anthropic.
func NewRelay(ledger *Service, keys Keys, models modelcatalog.Resolver, added modelcatalog.AddedReader, anthropic ports.ModelProvider, timeouts platform.Timeouts) *Relay {
	r := &Relay{
		ledger: ledger, keys: keys, models: models, added: added, provider: anthropic, timeouts: timeouts,
		places: semaphore.NewWeighted(maxCalls), held: semaphore.NewWeighted(maxHeldBytes),
	}
	r.cutting, r.cut = context.WithCancel(context.Background())
	return r
}

// Drain has every new call sent back, gives those in progress
// ModelRelayDrainGrace to finish, then ends them: each is recorded and its
// host told, instead of staying open in the ledger. Run it when the
// process's shutdown begins.
func (r *Relay) Drain() {
	r.draining.Store(true)
	time.Sleep(r.timeouts.ModelRelayDrainGrace)
	r.cut()
}

// Do makes the call in asks for and gives host its answer. It returns once
// the call has ended and its cost is recorded. Whatever the outcome, the
// host sees the call's end only after that record: its last event, or the
// error in its place.
//
// ctx is the host's: when it ends, so does the call.
func (r *Relay) Do(ctx context.Context, in Incoming, host Host) {
	const provider = providercredential.ProviderAnthropic
	grant, err := r.ledger.Authenticate(ctx, in.Token)
	if err != nil {
		host.Answer(r.refusal(ctx, err))
		return
	}

	if in.Length > MaxBodyBytes {
		host.Answer(r.refusal(ctx, ErrBodyTooLarge))
		return
	}
	size := in.Length
	if size < 0 {
		size = MaxBodyBytes
	}
	if !r.places.TryAcquire(1) {
		host.Answer(busy)
		return
	}
	defer r.places.Release(1)
	counted := 2 * size
	if !r.held.TryAcquire(counted) {
		host.Answer(busy)
		return
	}
	release := func(n int64) { r.held.Release(n); counted -= n }
	defer func() { release(counted) }()

	admitted, err := r.admit(ctx, in, grant, string(provider))
	if err != nil {
		host.Answer(r.refusal(ctx, err))
		return
	}
	release(size) // the body as it came: admit let it go
	// The key before the reservation: a call that cannot be made for want of
	// one costs nothing.
	key, err := r.keys.Key(ctx, grant.SessionID, provider)
	if err != nil {
		host.Answer(r.refusal(ctx, err))
		return
	}
	if r.draining.Load() {
		host.Answer(busy)
		return
	}
	call, err := r.ledger.Reserve(ctx, in.Token, string(provider), admitted)
	if err != nil {
		host.Answer(r.refusal(ctx, err))
		return
	}

	out := r.run(ctx, call, ports.ModelRequest{Key: key, Body: admitted.Body, Features: admitted.Betas}, func() { release(counted) }, host)
	switch {
	case ctx.Err() != nil:
		// The host is gone: there is no one to tell.
	case out.answer != nil:
		host.Answer(*out.answer)
	default:
		_ = host.Write(out.last)
	}
}

// admit reads the body and holds it to the provider's rules. The body as it
// came is let go here: what leaves is Admitted's.
func (r *Relay) admit(ctx context.Context, in Incoming, grant Grant, provider string) (modelrelay.Admitted, error) {
	body, err := in.Body()
	if err != nil {
		return modelrelay.Admitted{}, err
	}
	var allowed []modelrelay.Model
	for _, name := range grant.Models {
		if !strings.HasPrefix(name, provider+"/") {
			continue
		}
		m, err := r.models.RelayModel(ctx, r.added, name)
		if err != nil {
			return modelrelay.Admitted{}, err
		}
		allowed = append(allowed, m)
	}
	return modelrelay.AdmitAnthropic(body, in.Features, allowed)
}

// ended is what a host is told once its call is recorded: an answer when no
// stream had begun, or the last events of the one that had.
type ended struct {
	answer *Answer
	last   []byte
}

// run makes call, reserved, and records how it ended before it returns, a
// panic included. sent is called once the provider has the request.
func (r *Relay) run(ctx context.Context, call Call, req ports.ModelRequest, sent func(), host Host) (out ended) {
	started := time.Now()
	var end modelrelay.Ending
	defer func() {
		// The host's context ends with the host; the record is made without
		// it.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.timeouts.ModelRelaySettleTimeout)
		defer cancel()
		cost, err := r.ledger.Settle(ctx, call, end)
		log := platform.Logger(ctx).With("model", call.model.ID, "http_status", end.HTTPStatus,
			"answered", end.Usage != nil, "duration", time.Since(started).String())
		if err != nil {
			countCall(ctx, call.name, "unrecorded")
			log.Error("modelrelay: the call's end could not be recorded: its reservation stays charged", "error", err)
			if end.Usage != nil {
				// The answer was whole, and is not in the ledger: the host
				// must not take it for one that counts.
				out.last = failedEvent("the call could not be recorded")
			}
			return
		}
		countCall(ctx, call.name, outcomeOf(end))
		log.Info("modelrelay: call ended", "cost_micros", int64(cost))
	}()

	ctx, cancel := context.WithTimeout(ctx, r.timeouts.ModelRelayCallTimeout)
	defer cancel()
	defer context.AfterFunc(r.cutting, cancel)()

	resp, err := r.provider.Send(ctx, req)
	sent()
	if err != nil {
		end.Unbilled = errors.Is(err, ports.ErrModelNotSent)
		platform.Logger(ctx).Warn("modelrelay: the provider could not be called", "error", err, "sent", !end.Unbilled)
		return ended{answer: &unreachable}
	}
	defer func() { _ = resp.Body.Close() }()
	end.HTTPStatus = resp.Status
	if resp.Status != http.StatusOK || !resp.Stream {
		silent := time.AfterFunc(r.timeouts.ModelRelayIdleTimeout, cancel)
		defer silent.Stop()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
		end.Unbilled = modelrelay.AnthropicUnbilled(resp.Status, body)
		answer := r.providerAnswer(ctx, resp, body)
		return ended{answer: &answer}
	}

	usage, last, err := r.stream(ctx, cancel, resp.Body, host)
	if err != nil {
		platform.Logger(ctx).Warn("modelrelay: the call was cut", "error", err)
		var failed *modelrelay.StreamError
		if errors.As(err, &failed) && failed.Type != "" {
			return ended{last: modelrelay.AnthropicErrorEvent(failed.Type, "model relay: the provider failed")}
		}
		return ended{last: failedEvent("the answer was cut short")}
	}
	end.Usage = usage
	return ended{last: last}
}

var (
	errIdle = errors.New("the provider went silent")
	errCut  = errors.New("the provider's answer ended before its message did")
)

// keepAlive is a comment of the event stream, which its reader ignores.
var keepAlive = []byte(": keep-alive\n\n")

// stream gives the host the provider's events as they come, whole, until the
// message is finished, and returns its usage and its last event, not given
// yet. cancel ends the provider's answer. A finished message is returned as
// such even when the host has gone: its cost is known.
func (r *Relay) stream(ctx context.Context, cancel context.CancelFunc, body io.Reader, host Host) (*modelrelay.Usage, []byte, error) {
	chunks, wait := readChunks(ctx, body)
	defer func() {
		cancel() // frees the reader wait waits for
		_ = wait()
	}()

	if err := host.Stream(); err != nil {
		return nil, nil, err
	}
	idle, alive := time.NewTimer(r.timeouts.ModelRelayIdleTimeout), time.NewTicker(r.timeouts.ModelRelayKeepAliveInterval)
	defer idle.Stop()
	defer alive.Stop()
	var events modelrelay.AnthropicStream
	for {
		select {
		case chunk, more := <-chunks:
			if !more {
				return nil, nil, errors.Join(errCut, wait())
			}
			idle.Reset(r.timeouts.ModelRelayIdleTimeout)
			whole, err := events.Feed(chunk)
			if len(whole) > 0 {
				alive.Reset(r.timeouts.ModelRelayKeepAliveInterval)
				err = errors.Join(err, host.Write(whole))
			}
			if usage, last, ok := events.Final(); ok {
				return &usage, slices.Clone(last), nil
			}
			if err != nil {
				return nil, nil, err
			}
		case <-alive.C:
			// Always between two events: only whole ones are given.
			if err := host.Write(keepAlive); err != nil {
				return nil, nil, err
			}
		case <-idle.C:
			return nil, nil, errIdle
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
}

// failedEvent ends a stream the host must take for a failed call.
func failedEvent(why string) []byte {
	return modelrelay.AnthropicErrorEvent(modelrelay.AnthropicAPIError, "model relay: "+why)
}

// readChunks reads body in the background until it ends or ctx does, and
// closes the channel then. wait returns why it ended, once it has.
func readChunks(ctx context.Context, body io.Reader) (chunks <-chan []byte, wait func() error) {
	out := make(chan []byte)
	var group errgroup.Group
	group.Go(func() error {
		defer close(out)
		buf := make([]byte, 32<<10)
		for {
			n, err := body.Read(buf)
			if n > 0 {
				select {
				case out <- bytes.Clone(buf[:n]):
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
		}
	})
	return out, group.Wait
}
