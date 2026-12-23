package environment_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/narvidev/narvi/internal/domain/environment"
)

func TestRefusedCapability(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		err    error
		want   environment.Capability
		wantOK bool
	}{
		{"docker", environment.CheckSubstrateCapabilities(true, false, false, false), "docker", true},
		{"egress enforcement", environment.CheckSubstrateCapabilities(false, true, false, false), "egress_policy", true},
		{"both, docker first", environment.CheckSubstrateCapabilities(true, true, false, false), "docker", true},
		{"wrapped", fmt.Errorf("spawn: %w", environment.ErrEgressEnforcementUnsupported), "egress_policy", true},
		{"supported", environment.CheckSubstrateCapabilities(true, true, true, true), "", false},
		{"another error", errors.New("another"), "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got, ok := environment.RefusedCapability(tt.err); got != tt.want || ok != tt.wantOK {
				t.Errorf("RefusedCapability = (%q, %v), want (%q, %v)", got, ok, tt.want, tt.wantOK)
			}
		})
	}
}
