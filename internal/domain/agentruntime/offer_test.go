package agentruntime

import (
	"errors"
	"reflect"
	"testing"
)

func TestOffer(t *testing.T) {
	t.Parallel()
	pi, _ := Declared(Pi)
	openCode, _ := Declared(OpenCode)
	const piModel = "anthropic/claude-haiku-4-5"
	both := map[Name]Offered{OpenCode: {Capabilities: openCode}, Pi: {Capabilities: pi, DefaultModel: piModel}}
	openCodeOnly := map[Name]Offered{OpenCode: {Capabilities: openCode}}

	t.Run("new", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			def     Name
			offered map[Name]Offered
			wantErr error
		}{
			{"opencode default, both offered", OpenCode, both, nil},
			{"pi default, both offered", Pi, both, nil},
			{"the default must be offered", Pi, openCodeOnly, ErrRuntimeNotOffered},
			{"no default", "", both, ErrRuntimeNotOffered},
			{"an unknown runtime offered", OpenCode, map[Name]Offered{OpenCode: {}, "claude": {}}, ErrUnknownRuntime},
		} {
			o, err := NewOffer(tc.def, tc.offered)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("%s: NewOffer error = %v, want %v", tc.name, err, tc.wantErr)
				continue
			}
			if err == nil && o.Default() != tc.def {
				t.Errorf("%s: Default() = %q, want %q", tc.name, o.Default(), tc.def)
			}
		}
	})

	t.Run("resolve", func(t *testing.T) {
		t.Parallel()
		withPi, err := NewOffer(OpenCode, both)
		if err != nil {
			t.Fatal(err)
		}
		withoutPi, err := NewOffer(OpenCode, openCodeOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name      string
			offer     Offer
			requested Name
			want      Name
			wantErr   error
		}{
			{"none named gives the default", withPi, "", OpenCode, nil},
			{"pi named, offered", withPi, Pi, Pi, nil},
			{"opencode named", withPi, OpenCode, OpenCode, nil},
			{"pi named, not offered", withoutPi, Pi, "", ErrRuntimeNotOffered},
			{"an unknown name", withPi, "claude", "", ErrUnknownRuntime},
			{"the zero offer offers nothing", Offer{}, OpenCode, "", ErrRuntimeNotOffered},
			{"the zero offer has no default", Offer{}, "", "", ErrUnknownRuntime},
		} {
			got, err := tc.offer.Resolve(tc.requested)
			if got != tc.want || !errors.Is(err, tc.wantErr) {
				t.Errorf("%s: Resolve(%q) = %q, %v; want %q, %v", tc.name, tc.requested, got, err, tc.want, tc.wantErr)
			}
		}
	})

	t.Run("offered", func(t *testing.T) {
		t.Parallel()
		withPi, err := NewOffer(Pi, both)
		if err != nil {
			t.Fatal(err)
		}
		withoutPi, err := NewOffer(OpenCode, openCodeOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name  string
			offer Offer
			want  []Name
		}{
			{"both, sorted whatever the default", withPi, []Name{OpenCode, Pi}},
			{"opencode alone", withoutPi, []Name{OpenCode}},
			{"the zero offer offers nothing", Offer{}, []Name{}},
		} {
			if got := tc.offer.Offered(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s: Offered() = %v, want %v", tc.name, got, tc.want)
			}
		}
	})

	t.Run("effective model", func(t *testing.T) {
		t.Parallel()
		o, err := NewOffer(OpenCode, both)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name      string
			offer     Offer
			runtime   Name
			turnModel string
			want      string
		}{
			{"a pi turn naming none runs on the default", o, Pi, "", piModel},
			{"a pi turn naming one runs on it", o, Pi, "openai/gpt-5.4", "openai/gpt-5.4"},
			{"an opencode turn naming none: opencode picks", o, OpenCode, "", ""},
			{"an opencode turn naming one", o, OpenCode, "openai/gpt-5.4", "openai/gpt-5.4"},
			{"a runtime not offered knows no default", Offer{}, Pi, "", ""},
		} {
			if got := tc.offer.EffectiveModel(tc.runtime, tc.turnModel); got != tc.want {
				t.Errorf("%s: EffectiveModel = %q, want %q", tc.name, got, tc.want)
			}
		}
	})

	t.Run("lookup is a copy", func(t *testing.T) {
		t.Parallel()
		// A declaration of its own: the parallel subtests share pi's.
		ownPi, _ := Declared(Pi)
		want, _ := Declared(Pi)
		offered := map[Name]Offered{Pi: {Capabilities: ownPi, DefaultModel: piModel}}
		o, err := NewOffer(Pi, offered)
		if err != nil {
			t.Fatal(err)
		}
		// Neither the declaration handed to NewOffer nor a looked-up copy
		// reaches the offer, written through in its slices' elements
		// (Allow, each provider's kinds) as well as its map.
		scribble(offered[Pi].Capabilities)
		got, ok := o.Lookup(Pi)
		if !ok || got.DefaultModel != piModel || !reflect.DeepEqual(got.Capabilities, want) {
			t.Fatalf("after an edit of the declaration handed to NewOffer, Lookup(pi) = %+v, %v; want %+v", got, ok, want)
		}
		scribble(got.Capabilities)
		if again, _ := o.Lookup(Pi); !reflect.DeepEqual(again.Capabilities, want) {
			t.Errorf("after an edit of a looked-up copy, Lookup(pi) = %+v, want %+v", again.Capabilities, want)
		}
		if _, ok := o.Lookup("claude"); ok {
			t.Error("Lookup(claude) = true, want false")
		}
	})
}
