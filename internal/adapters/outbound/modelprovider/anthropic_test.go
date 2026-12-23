package modelprovider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/app/ports"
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
	if u, err := url.Parse(NewAnthropic().origin); err != nil || u.Scheme != "https" || u.Host != "api.anthropic.com" {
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

	resp, err := newAnthropic(srv.URL).Send(context.Background(), ports.ModelRequest{Key: key, Body: []byte(`{"a":1}`), Features: []string{"one", "two"}})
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
	resp, err := newAnthropic(srv.URL).Send(context.Background(), ports.ModelRequest{Key: key, Body: []byte("{}")})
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
			_, err := newAnthropic(tc.origin).Send(ctx, ports.ModelRequest{Key: key, Body: []byte("{}")})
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
	resp, err := newAnthropic(srv.URL).Send(ctx, ports.ModelRequest{Key: key, Body: []byte("{}")})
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
