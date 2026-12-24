package modelprovider

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/platform"
)

const key = "sk-ant-the-deployments-own-key"

// TestAnthropic_AddressIsThePinnedPis holds the address and the protocol's
// version to those the pinned pi calls, as recorded
// (piruntime/relay/record.mjs): the relay's rules were written for that
// protocol.
func TestAnthropic_AddressIsThePinnedPis(t *testing.T) {
	t.Parallel()

	paths, err := filepath.Glob("../../../domain/modelrelay/testdata/pi-*.json")
	if err != nil {
		t.Fatal(err)
	}
	type recorded struct {
		Path    string `json:"path"`
		Version string `json:"anthropic-version"`
	}
	seen := 0
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		all := map[string]recorded{}
		if filepath.Base(p) == "pi-models.json" {
			err = json.Unmarshal(raw, &all)
		} else {
			var r recorded
			err = json.Unmarshal(raw, &r)
			all[p] = r
		}
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		for name, r := range all {
			seen++
			if want := (recorded{anthropicPath, anthropicVersion}); r != want {
				t.Errorf("%s: pi calls %+v, the relay %+v", name, r, want)
			}
		}
	}
	if seen < 2 {
		t.Errorf("%d recordings read: nothing is compared", seen)
	}
	if u, err := url.Parse(NewAnthropic(platform.DefaultTimeouts()).origin); err != nil || u.Scheme != "https" || u.Host != "api.anthropic.com" {
		t.Errorf("the provider is called at %v (%v)", u, err)
	}
}

func TestAnthropic_Send(t *testing.T) {
	t.Parallel()

	var got *http.Request
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		body, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Retry-After", "7")
		w.Header().Set("X-Should-Retry", "true")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: ping\n\n")
	}))
	defer srv.Close()

	resp, err := newAnthropic(srv.URL, platform.DefaultTimeouts()).Send(context.Background(), ports.ModelRequest{Key: key, Body: []byte(`{"a":1}`), Features: []string{"one", "two"}})
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	resp.Body = nil
	want := http.Header{
		"X-Api-Key": {key}, "Anthropic-Version": {anthropicVersion}, "Anthropic-Beta": {"one,two"},
		"Content-Type": {"application/json"}, "Accept": {"text/event-stream"}, "User-Agent": {"narvi-model-relay"}, "Content-Length": {"7"},
	}
	if got.Method != http.MethodPost || got.URL.RequestURI() != anthropicPath || string(body) != `{"a":1}` || !reflect.DeepEqual(got.Header, want) {
		t.Errorf("sent %s %s %v %s, want the admitted call and these headers alone: %v", got.Method, got.URL, got.Header, body, want)
	}
	if want := (ports.ModelResponse{Status: 200, Stream: true, RetryAfter: "7", ShouldRetry: "true"}); resp != want || string(answer) != "event: ping\n\n" {
		t.Errorf("answered %+v %q, want %+v", resp, answer, want)
	}
}

// TestAnthropic_FollowsNoRedirect: the key goes to the provider alone.
func TestAnthropic_FollowsNoRedirect(t *testing.T) {
	t.Parallel()

	elsewhere := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("the redirect was followed, with the key %q", r.Header.Get("X-Api-Key"))
	}))
	defer elsewhere.Close()
	srv := httptest.NewServer(http.RedirectHandler(elsewhere.URL, http.StatusTemporaryRedirect))
	defer srv.Close()
	resp, err := newAnthropic(srv.URL, platform.DefaultTimeouts()).Send(context.Background(), ports.ModelRequest{Key: key, Body: []byte("{}")})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.Status != http.StatusTemporaryRedirect || resp.Stream {
		t.Errorf("answered %+v, want the redirect itself", resp)
	}
}

// TestAnthropic_Errors: only a call that found no connection says it was not
// sent, and no error names the key.
func TestAnthropic_Errors(t *testing.T) {
	t.Parallel()

	closed := httptest.NewServer(nil)
	closed.Close()
	hangsUp := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer hangsUp.Close()
	silent := make(chan struct{})
	never := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-silent }))
	defer never.Close()
	defer close(silent)
	for _, tc := range []struct {
		name, origin string
		notSent      bool
	}{
		{"no one listens", closed.URL, true},
		{"no such address", "http://relay.invalid:1", true},
		{"hung up on", hangsUp.URL, false},
		{"never answered", never.URL, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, err := newAnthropic(tc.origin, platform.DefaultTimeouts()).Send(ctx, ports.ModelRequest{Key: key, Body: []byte("{}")})
			if err == nil || errors.Is(err, ports.ErrModelNotSent) != tc.notSent {
				t.Errorf("Send = %v, want an error, not sent: %v", err, tc.notSent)
			}
			if err != nil && strings.Contains(err.Error(), key) {
				t.Errorf("%q names the key", err)
			}
		})
	}
}

// TestAnthropic_StreamsAsItComes: an event is read when the provider writes
// it, not when a buffer or a compressed block is full, and a cancelled call
// stops the provider's answer.
func TestAnthropic_StreamsAsItComes(t *testing.T) {
	t.Parallel()

	read, gone := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []string{"one", "two"} {
			_, _ = io.WriteString(w, event)
			_ = http.NewResponseController(w).Flush()
			<-read
		}
		<-r.Context().Done()
		close(gone)
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp, err := newAnthropic(srv.URL, platform.DefaultTimeouts()).Send(ctx, ports.ModelRequest{Key: key, Body: []byte("{}")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	for _, want := range []string{"one", "two"} {
		buf := make([]byte, 64)
		if n, err := resp.Body.Read(buf); string(buf[:n]) != want {
			t.Fatalf("read %q, %v; want %q on its own", buf[:n], err, want)
		}
		read <- struct{}{}
	}
	cancel()
	select {
	case <-gone:
	case <-time.After(10 * time.Second):
		t.Fatal("the provider still answers a call that was cancelled")
	}
}

// serveTLS serves handler as the provider does, over HTTP/2 when h2 is set,
// and returns an Anthropic that calls it at address, "" for the server's own.
func serveTLS(t *testing.T, h2 bool, address string, timeouts platform.Timeouts, handler http.HandlerFunc) (*httptest.Server, *Anthropic) {
	t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	srv.EnableHTTP2 = h2
	srv.StartTLS()
	t.Cleanup(srv.Close)
	if address == "" {
		address = srv.URL
	}
	a := newAnthropic(address, timeouts)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	transport := a.client.Transport.(*http.Transport)
	transport.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	transport.TLSClientConfig.RootCAs = roots
	transport.TLSClientConfig.NextProtos = nil
	t.Cleanup(transport.CloseIdleConnections)
	return srv, a
}

// TestAnthropic_LetsTheBodyGo: once the provider has begun its answer,
// nothing here holds the call's body, however long the answer lasts, whether
// the provider has read it or not: the relay's bound on the bodies a replica
// holds rests on it.
func TestAnthropic_LetsTheBodyGo(t *testing.T) {
	const size = 16 << 20
	for name, h2 := range map[string]bool{"HTTP/2": true, "HTTP/1.1": false} {
		for when, early := range map[string]bool{"read whole": false, "not read": true} {
			t.Run(name+", "+when, func(t *testing.T) {
				finish := make(chan struct{})
				var got atomic.Int64
				_, a := serveTLS(t, h2, "", platform.DefaultTimeouts(), func(w http.ResponseWriter, r *http.Request) {
					if (r.ProtoMajor == 2) != h2 {
						t.Errorf("called over %s", r.Proto)
					}
					if early {
						// Over HTTP/1.1, the server would else read it first.
						_ = http.NewResponseController(w).EnableFullDuplex()
					} else {
						n, _ := io.Copy(io.Discard, r.Body)
						got.Store(n)
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "event: ping\n\n")
					_ = http.NewResponseController(w).Flush()
					<-finish
				})
				body := make([]byte, size)
				held := weak.Make(&body[0])
				resp, err := a.Send(context.Background(), ports.ModelRequest{Key: key, Body: body})
				if err != nil {
					t.Fatal(err)
				}
				body = nil
				defer func() {
					close(finish)
					_ = resp.Body.Close()
				}()
				for range 20 {
					runtime.GC()
					if held.Value() == nil {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				if !early && got.Load() != size {
					t.Fatalf("the provider read %d bytes, want %d", got.Load(), size)
				}
				if held.Value() != nil {
					t.Error("the body is still held while the provider answers")
				}
			})
		}
	}
}

// TestPayload: the body is read whole as often as it is asked for, until the
// provider has answered, and a reader closed halfway never passes for one
// that has reached the end.
func TestPayload(t *testing.T) {
	p := &payload{bytes: []byte("the call")}
	for range 2 {
		whole, err := p.reader()
		if err != nil {
			t.Fatalf("the body is gone before the provider answered: %v", err)
		}
		if got, _ := io.ReadAll(whole); string(got) != "the call" {
			t.Fatalf("read %q", got)
		}
		_ = whole.Close()
		if n, err := whole.Read(make([]byte, 3)); n != 0 || err != io.EOF {
			t.Errorf("read to its end and closed, it reads %d bytes, %v, want its end", n, err)
		}
	}
	half := func() *payloadReader {
		r, err := p.reader()
		if err != nil {
			t.Fatal(err)
		}
		_, _ = r.Read(make([]byte, 3))
		return r.(*payloadReader)
	}
	closed, dropped := half(), half()
	_ = closed.Close()
	p.drop()
	for how, r := range map[string]*payloadReader{"closed": closed, "dropped": dropped} {
		_ = r.Close() // as the transport does, whoever closed it before
		if n, err := r.Read(make([]byte, 3)); n != 0 || err == nil || err == io.EOF || r.rest != nil {
			t.Errorf("%s halfway, it reads %d bytes, %v, and holds %q, want an error", how, n, err, r.rest)
		}
	}
	if _, err := p.reader(); err == nil {
		t.Error("the body is read again once the provider has answered")
	}
}

// TestAnthropic_RepeatsACallNotTaken: a call the provider has read whole, then
// says it did not process, as it does when it closes a connection, is sent
// again whole, is one call, and is held no longer than another.
func TestAnthropic_RepeatsACallNotTaken(t *testing.T) {
	for name, refuse := range map[string]func(*http2.Framer, uint32) error{
		"the connection closes": func(f *http2.Framer, _ uint32) error { return f.WriteGoAway(0, http2.ErrCodeNo, nil) },
		"the call is refused": func(f *http2.Framer, stream uint32) error {
			return f.WriteRSTStream(stream, http2.ErrCodeRefusedStream)
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, received := serveFrames(t, refuse)
			want := bytes.Repeat([]byte("the call"), 1<<17) // 1 MiB, many frames
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			body := bytes.Clone(want)
			held := weak.Make(&body[0])
			resp, err := a.Send(ctx, ports.ModelRequest{Key: key, Body: body})
			if err != nil {
				t.Fatalf("Send = %v, want the call sent again", err)
			}
			body = nil
			_ = resp.Body.Close()
			if resp.Status != http.StatusOK {
				t.Errorf("status %d", resp.Status)
			}
			for i := range 2 {
				select {
				case got := <-received:
					if !bytes.Equal(got, want) {
						t.Errorf("sending %d came as %d bytes, want the %d of the call", i+1, len(got), len(want))
					}
				default:
					t.Errorf("the provider was sent the call %d times, want 2", i)
				}
			}
			if len(received) != 0 {
				t.Error("the call was sent more than twice")
			}
			for range 20 {
				runtime.GC()
				if held.Value() == nil {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			t.Error("the body is still held once the call has ended")
		})
	}
}

// serveFrames serves HTTP/2 frame by frame, since net/http's own server takes
// every call it has read. It reads each call whole and hands its body over,
// then turns the first away with refuse and answers the others 200.
func serveFrames(t *testing.T, refuse func(f *http2.Framer, stream uint32) error) (*Anthropic, <-chan []byte) {
	t.Helper()
	srv, a := serveTLS(t, true, "", platform.DefaultTimeouts(), nil)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: srv.TLS.Certificates, NextProtos: []string{"h2"}})
	if err != nil {
		t.Fatal(err)
	}
	a.origin = "https://" + ln.Addr().String()
	received := make(chan []byte, 8)
	var refused atomic.Bool
	serve := func(conn net.Conn) error {
		if _, err := io.ReadFull(conn, make([]byte, len(http2.ClientPreface))); err != nil {
			return err
		}
		f := http2.NewFramer(conn, conn)
		// Room for every body at once, so none waits for this side to say so.
		if err := errors.Join(f.WriteSettings(http2.Setting{ID: http2.SettingInitialWindowSize, Val: 1 << 30}), f.WriteWindowUpdate(0, 1<<30)); err != nil {
			return err
		}
		bodies := map[uint32][]byte{}
		for {
			frame, err := f.ReadFrame()
			if err != nil {
				return err
			}
			stream := frame.Header().StreamID
			switch frame := frame.(type) {
			case *http2.SettingsFrame:
				if !frame.IsAck() {
					err = f.WriteSettingsAck()
				}
			case *http2.DataFrame:
				bodies[stream] = append(bodies[stream], frame.Data()...)
				if !frame.StreamEnded() {
					continue
				}
				received <- bodies[stream]
				if refused.CompareAndSwap(false, true) {
					err = refuse(f, stream)
					break
				}
				var fields bytes.Buffer
				_ = hpack.NewEncoder(&fields).WriteField(hpack.HeaderField{Name: ":status", Value: "200"})
				err = f.WriteHeaders(http2.HeadersFrameParam{StreamID: stream, BlockFragment: fields.Bytes(), EndHeaders: true, EndStream: true})
			}
			if err != nil {
				return err
			}
		}
	}
	var group errgroup.Group
	group.Go(func() error {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return nil
			}
			context.AfterFunc(t.Context(), func() { _ = conn.Close() })
			group.Go(func() error {
				defer func() { _ = conn.Close() }()
				_ = serve(conn) // ends with its connection
				return nil
			})
		}
	})
	t.Cleanup(func() {
		_ = ln.Close()
		_ = group.Wait()
	})
	return a, received
}

// mutable is a relay of TCP connections that can stop passing anything on
// those it has, without closing them: what a dead path looks like from here.
type mutable struct {
	ln     net.Listener
	target atomic.Pointer[string]
	group  errgroup.Group
	mu     sync.Mutex
	muted  chan struct{} // closed: the connections made under it are dead
	opened int
}

func newMutable(t *testing.T) *mutable {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m := &mutable{ln: ln, muted: make(chan struct{})}
	t.Cleanup(func() {
		_ = ln.Close()
		_ = m.group.Wait()
	})
	pass := func(dst, src net.Conn, muted <-chan struct{}) error {
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			select {
			case <-muted: // read, acknowledged by the system, and lost
			default:
				_, _ = dst.Write(buf[:n])
			}
			if err != nil {
				_ = dst.Close()
				return nil
			}
		}
	}
	m.group.Go(func() error {
		for {
			client, err := ln.Accept()
			if err != nil {
				return nil
			}
			server, err := net.Dial("tcp", *m.target.Load())
			if err != nil {
				_ = client.Close()
				continue
			}
			m.mu.Lock()
			m.opened++
			muted := m.muted
			m.mu.Unlock()
			m.group.Go(func() error { return pass(server, client, muted) })
			m.group.Go(func() error { return pass(client, server, muted) })
		}
	})
	return m
}

func (m *mutable) connections() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.opened
}

// mute kills the connections made so far.
func (m *mutable) mute() {
	m.mu.Lock()
	defer m.mu.Unlock()
	close(m.muted)
	m.muted = make(chan struct{})
}

// TestAnthropic_ADeadConnectionLosesOneCall: calls share a connection. When
// it dies without a word, the call on it is lost, within the pings' time, and
// the next one opens another.
func TestAnthropic_ADeadConnectionLosesOneCall(t *testing.T) {
	timeouts := platform.DefaultTimeouts()
	timeouts.ModelRelayPingInterval, timeouts.ModelRelayPingTimeout = 100*time.Millisecond, 100*time.Millisecond
	path := newMutable(t)
	var served atomic.Int64
	srv, a := serveTLS(t, true, "https://"+path.ln.Addr().String(), timeouts, func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("called over %s, want HTTP/2: nothing is proven", r.Proto)
		}
		served.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
	})
	address := srv.Listener.Addr().String()
	path.target.Store(&address)
	call := func() (time.Duration, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		began := time.Now()
		resp, err := a.Send(ctx, ports.ModelRequest{Key: key, Body: []byte("{}")})
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
		return time.Since(began), err
	}
	for range 2 {
		if _, err := call(); err != nil {
			t.Fatal(err)
		}
	}
	if n := path.connections(); n != 1 {
		t.Fatalf("%d connections for two calls, want one shared: nothing is proven", n)
	}
	path.mute()
	if took, err := call(); err == nil || errors.Is(err, ports.ErrModelNotSent) || took > 5*time.Second {
		t.Errorf("the call on the dead connection = %v after %v, want it lost in the pings' time, and taken for sent", err, took)
	}
	for range 2 {
		if took, err := call(); err != nil || took > 5*time.Second {
			t.Errorf("the call after it = %v after %v, want an answer on a new connection", err, took)
		}
	}
	if served.Load() != 4 {
		t.Errorf("the provider served %d calls, want 4 of the 5", served.Load())
	}
}

// TestAnthropic_ACallGivenUpIsNotSent: a call whose host has gone before it
// began is not taken for one the provider may have billed, on a connection
// already open too.
func TestAnthropic_ACallGivenUpIsNotSent(t *testing.T) {
	var served atomic.Int64
	_, a := serveTLS(t, true, "", platform.DefaultTimeouts(), func(http.ResponseWriter, *http.Request) { served.Add(1) })
	resp, err := a.Send(context.Background(), ports.ModelRequest{Key: key, Body: []byte("{}")})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	gone, leave := context.WithCancel(context.Background())
	leave()
	if _, err := a.Send(gone, ports.ModelRequest{Key: key, Body: []byte("{}")}); !errors.Is(err, ports.ErrModelNotSent) || !errors.Is(err, context.Canceled) {
		t.Errorf("Send = %v, want a call not sent", err)
	}
	if served.Load() != 1 {
		t.Errorf("the provider served %d calls, want the first alone", served.Load())
	}
}

// TestAnthropic_AnAnswerThatNeverBegins is given up after the time the relay
// waits for the provider, over HTTP/2 and HTTP/1.1.
func TestAnthropic_AnAnswerThatNeverBegins(t *testing.T) {
	timeouts := platform.DefaultTimeouts()
	timeouts.ModelRelayIdleTimeout = 200 * time.Millisecond
	for name, h2 := range map[string]bool{"HTTP/2": true, "HTTP/1.1": false} {
		t.Run(name, func(t *testing.T) {
			_, a := serveTLS(t, h2, "", timeouts, func(_ http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				<-r.Context().Done()
			})
			began := time.Now()
			_, err := a.Send(context.Background(), ports.ModelRequest{Key: key, Body: []byte("{}")})
			if took := time.Since(began); err == nil || errors.Is(err, ports.ErrModelNotSent) || took > 5*time.Second {
				t.Errorf("Send = %v after %v, want it given up, and taken for sent", err, took)
			}
		})
	}
}
